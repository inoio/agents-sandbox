package catalog

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func execCatalogSQL(t *testing.T, databasePath string, statements ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(databasePath), 0o700); err != nil {
		t.Fatalf("create catalog directory: %v", err)
	}
	db, err := sql.Open("sqlite", fileURI(databasePath))
	if err != nil {
		t.Fatalf("open seeded catalog: %v", err)
	}
	defer func() { _ = db.Close() }()
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("exec catalog statement %q: %v", statement, err)
		}
	}
}

func newReadDatabasePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "db", "msb.db")
}

func withOpenReadOnlyCatalog(t *testing.T, db *sql.DB) {
	t.Helper()
	original := openReadOnlyCatalog
	openReadOnlyCatalog = func(string) (*Database, error) {
		return &Database{DB: db}, nil
	}
	t.Cleanup(func() { openReadOnlyCatalog = original })
}

var registerShapeRowErrorDrivers sync.Once

const (
	sandboxRowErrorDriverName = "catalog-sandbox-row-error"
	volumeRowErrorDriverName  = "catalog-volume-row-error"
)

func ensureShapeRowErrorDrivers() {
	registerShapeRowErrorDrivers.Do(func() {
		sql.Register(sandboxRowErrorDriverName, shapeRowErrorDriver{
			columns: []string{"name", "status", "created_at", "updated_at", "key", "value"},
		})
		sql.Register(volumeRowErrorDriverName, shapeRowErrorDriver{
			columns: []string{"name", "kind", "quota_mib", "capacity_bytes", "created_at"},
		})
	})
}

type shapeRowErrorDriver struct {
	columns []string
}

func (d shapeRowErrorDriver) Open(string) (driver.Conn, error) {
	return shapeRowErrorConn(d), nil
}

type shapeRowErrorConn struct {
	columns []string
}

func (c shapeRowErrorConn) Prepare(string) (driver.Stmt, error) {
	return shapeRowErrorStmt(c), nil
}
func (shapeRowErrorConn) Close() error              { return nil }
func (shapeRowErrorConn) Begin() (driver.Tx, error) { return nil, errors.New("begin unsupported") }

type shapeRowErrorStmt struct {
	columns []string
}

func (shapeRowErrorStmt) Close() error  { return nil }
func (shapeRowErrorStmt) NumInput() int { return -1 }
func (shapeRowErrorStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("exec unsupported")
}

func (s shapeRowErrorStmt) Query([]driver.Value) (driver.Rows, error) {
	return shapeRowErrorRows(s), nil
}

type shapeRowErrorRows struct {
	columns []string
}

func (r shapeRowErrorRows) Columns() []string { return r.columns }
func (shapeRowErrorRows) Close() error        { return nil }
func (shapeRowErrorRows) Next([]driver.Value) error {
	return errors.New("iteration failed")
}

func openRowErrorDB(t *testing.T, driverName string) *sql.DB {
	t.Helper()
	ensureShapeRowErrorDrivers()
	db, err := sql.Open(driverName, "")
	if err != nil {
		t.Fatalf("sql.Open(%s) error = %v", driverName, err)
	}
	return db
}

func TestReadSandboxesMissingAndOpenErrors(t *testing.T) {
	missing := newReadDatabasePath(t)
	result, err := ReadSandboxes(context.Background(), missing)
	if err != nil {
		t.Fatalf("ReadSandboxes(missing) error = %v", err)
	}
	if result != nil {
		t.Errorf("ReadSandboxes(missing) = %+v, want nil", result)
	}

	dirPath := newReadDatabasePath(t)
	if err := os.MkdirAll(dirPath, 0o700); err != nil {
		t.Fatalf("create directory at catalog path: %v", err)
	}
	result, err = ReadSandboxes(context.Background(), dirPath)
	if err == nil {
		t.Fatal("ReadSandboxes(directory) error = nil, want error")
	}
	if result != nil {
		t.Errorf("ReadSandboxes(directory) = %+v, want nil", result)
	}
}

func TestReadSandboxesQueryError(t *testing.T) {
	databasePath := newReadDatabasePath(t)
	execCatalogSQL(t, databasePath, `CREATE TABLE unrelated (x TEXT)`)

	result, err := ReadSandboxes(context.Background(), databasePath)
	if err == nil {
		t.Fatal("ReadSandboxes() error = nil, want query error")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("ReadSandboxes() error = %v, want wrapped query cause", err)
	}
	if result != nil {
		t.Errorf("ReadSandboxes() = %+v, want nil", result)
	}
}

func TestReadSandboxesScanError(t *testing.T) {
	databasePath := newReadDatabasePath(t)
	execCatalogSQL(t, databasePath,
		`CREATE TABLE sandbox (id INTEGER, name TEXT, status TEXT, created_at TEXT, updated_at TEXT)`,
		`CREATE TABLE sandbox_labels (sandbox_id INTEGER, key TEXT, value TEXT)`,
		`INSERT INTO sandbox VALUES (1, NULL, 'Running', NULL, NULL)`,
	)

	result, err := ReadSandboxes(context.Background(), databasePath)
	if err == nil {
		t.Fatal("ReadSandboxes() error = nil, want scan error")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("ReadSandboxes() error = %v, want wrapped scan cause", err)
	}
	if result != nil {
		t.Errorf("ReadSandboxes() = %+v, want nil", result)
	}
}

func TestReadSandboxesReadsRowsLabelsAndTimestamps(t *testing.T) {
	databasePath := newReadDatabasePath(t)
	execCatalogSQL(t, databasePath,
		`CREATE TABLE sandbox (id INTEGER, name TEXT, status TEXT, created_at TEXT, updated_at TEXT)`,
		`CREATE TABLE sandbox_labels (sandbox_id INTEGER, key TEXT, value TEXT)`,
		`INSERT INTO sandbox VALUES
			(1, 'b-sandbox', 'Running', '2026-12-01T10:00:00Z', '2026-12-02 03:04:05.123'),
			(2, 'a-sandbox', 'Stopped', NULL, 'not-a-time')`,
		`INSERT INTO sandbox_labels VALUES
			(1, 'org.agents-sandbox.slug', 'proj-1mjusbm3wikhb0'),
			(1, 'org.agents-sandbox.agent', 'opencode')`,
	)

	result, err := ReadSandboxes(context.Background(), databasePath)
	if err != nil {
		t.Fatalf("ReadSandboxes() error = %v", err)
	}
	if len(result) != 2 {
		t.Fatalf("ReadSandboxes() returned %d rows, want 2: %+v", len(result), result)
	}
	first := result[0]
	if first.Name != "a-sandbox" || first.Status != "Stopped" {
		t.Errorf("first row = %+v, want a-sandbox/Stopped", first)
	}
	if len(first.Labels) != 0 {
		t.Errorf("first row Labels = %+v, want empty", first.Labels)
	}
	if !first.CreatedAt.IsZero() || !first.UpdatedAt.IsZero() {
		t.Errorf("first row timestamps = %v/%v, want zero", first.CreatedAt, first.UpdatedAt)
	}
	second := result[1]
	if second.Name != "b-sandbox" || second.Status != "Running" {
		t.Errorf("second row = %+v, want b-sandbox/Running", second)
	}
	if second.Labels["org.agents-sandbox.slug"] != "proj-1mjusbm3wikhb0" ||
		second.Labels["org.agents-sandbox.agent"] != "opencode" {
		t.Errorf("second row Labels = %+v, want both labels", second.Labels)
	}
	if want := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC); !second.CreatedAt.Equal(want) {
		t.Errorf("second row CreatedAt = %v, want %v", second.CreatedAt, want)
	}
	wantUpdated := time.Date(2026, 12, 2, 3, 4, 5, 123000000, time.UTC)
	if !second.UpdatedAt.Equal(wantUpdated) {
		t.Errorf("second row UpdatedAt = %v, want %v", second.UpdatedAt, wantUpdated)
	}
}

func TestReadSandboxesRowIterationError(t *testing.T) {
	withOpenReadOnlyCatalog(t, openRowErrorDB(t, sandboxRowErrorDriverName))
	result, err := ReadSandboxes(context.Background(), newReadDatabasePath(t))
	if err == nil {
		t.Fatal("ReadSandboxes() error = nil, want row iteration error")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("ReadSandboxes() error = %v, want wrapped row iteration cause", err)
	}
	if result != nil {
		t.Errorf("ReadSandboxes() = %+v, want nil", result)
	}
}

func TestReadVolumesMissingAndOpenErrors(t *testing.T) {
	missing := newReadDatabasePath(t)
	result, err := ReadVolumes(context.Background(), missing)
	if err != nil {
		t.Fatalf("ReadVolumes(missing) error = %v", err)
	}
	if result != nil {
		t.Errorf("ReadVolumes(missing) = %+v, want nil", result)
	}

	dirPath := newReadDatabasePath(t)
	if err := os.MkdirAll(dirPath, 0o700); err != nil {
		t.Fatalf("create directory at catalog path: %v", err)
	}
	result, err = ReadVolumes(context.Background(), dirPath)
	if err == nil {
		t.Fatal("ReadVolumes(directory) error = nil, want error")
	}
	if result != nil {
		t.Errorf("ReadVolumes(directory) = %+v, want nil", result)
	}
}

func TestReadVolumesQueryError(t *testing.T) {
	databasePath := newReadDatabasePath(t)
	execCatalogSQL(t, databasePath, `CREATE TABLE unrelated (x TEXT)`)

	result, err := ReadVolumes(context.Background(), databasePath)
	if err == nil {
		t.Fatal("ReadVolumes() error = nil, want query error")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("ReadVolumes() error = %v, want wrapped query cause", err)
	}
	if result != nil {
		t.Errorf("ReadVolumes() = %+v, want nil", result)
	}
}

func TestReadVolumesScanError(t *testing.T) {
	databasePath := newReadDatabasePath(t)
	execCatalogSQL(t, databasePath,
		`CREATE TABLE volume (name TEXT, kind TEXT, quota_mib INTEGER, capacity_bytes INTEGER, created_at TEXT)`,
		`INSERT INTO volume VALUES (NULL, 'dir', NULL, NULL, NULL)`,
	)

	result, err := ReadVolumes(context.Background(), databasePath)
	if err == nil {
		t.Fatal("ReadVolumes() error = nil, want scan error")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("ReadVolumes() error = %v, want wrapped scan cause", err)
	}
	if result != nil {
		t.Errorf("ReadVolumes() = %+v, want nil", result)
	}
}

func TestReadVolumesReadsRowsAndBounds(t *testing.T) {
	databasePath := newReadDatabasePath(t)
	execCatalogSQL(t, databasePath,
		`CREATE TABLE volume (name TEXT, kind TEXT, quota_mib INTEGER, capacity_bytes INTEGER, created_at TEXT)`,
		`INSERT INTO volume VALUES
			('valid', 'disk', 1024, 2048, '2026-12-01T10:00:00Z'),
			('nulls', NULL, NULL, NULL, NULL),
			('negative', 'dir', -1, -5, 'bad-time'),
			('too-large', 'dir', 4294967296, 0, '2026-12-02 03:04:05'),
			('fractional', 'disk', 7, 8, '2026-12-02 03:04:05.123')`,
	)

	result, err := ReadVolumes(context.Background(), databasePath)
	if err != nil {
		t.Fatalf("ReadVolumes() error = %v", err)
	}
	if len(result) != 5 {
		t.Fatalf("ReadVolumes() returned %d rows, want 5: %+v", len(result), result)
	}
	byName := map[string]Volume{}
	for _, volume := range result {
		byName[volume.Name] = volume
	}

	valid := byName["valid"]
	if valid.Kind != "disk" || valid.QuotaMiB == nil || *valid.QuotaMiB != 1024 ||
		valid.CapacityBytes == nil || *valid.CapacityBytes != 2048 {
		t.Errorf("valid volume = %+v, want disk/1024/2048", valid)
	}
	if want := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC); !valid.CreatedAt.Equal(want) {
		t.Errorf("valid CreatedAt = %v, want %v", valid.CreatedAt, want)
	}

	nulls := byName["nulls"]
	if nulls.Kind != "dir" || nulls.QuotaMiB != nil || nulls.CapacityBytes != nil || !nulls.CreatedAt.IsZero() {
		t.Errorf("nulls volume = %+v, want dir with nil bounds and zero time", nulls)
	}

	negative := byName["negative"]
	if negative.QuotaMiB != nil || negative.CapacityBytes != nil || !negative.CreatedAt.IsZero() {
		t.Errorf("negative volume = %+v, want nil bounds and zero time", negative)
	}

	tooLarge := byName["too-large"]
	if tooLarge.QuotaMiB != nil {
		t.Errorf("too-large QuotaMiB = %v, want nil", *tooLarge.QuotaMiB)
	}
	if tooLarge.CapacityBytes == nil || *tooLarge.CapacityBytes != 0 {
		t.Errorf("too-large CapacityBytes = %v, want pointer to 0", tooLarge.CapacityBytes)
	}
	if want := time.Date(2026, 12, 2, 3, 4, 5, 0, time.UTC); !tooLarge.CreatedAt.Equal(want) {
		t.Errorf("too-large CreatedAt = %v, want %v", tooLarge.CreatedAt, want)
	}

	fractional := byName["fractional"]
	if want := time.Date(2026, 12, 2, 3, 4, 5, 123000000, time.UTC); !fractional.CreatedAt.Equal(want) {
		t.Errorf("fractional CreatedAt = %v, want %v", fractional.CreatedAt, want)
	}
}

func TestReadVolumesBoundaryValues(t *testing.T) {
	databasePath := newReadDatabasePath(t)
	execCatalogSQL(t, databasePath,
		`CREATE TABLE volume (name TEXT, kind TEXT, quota_mib INTEGER, capacity_bytes INTEGER, created_at TEXT)`,
		`INSERT INTO volume VALUES
			('bounds-zero', 'dir', 0, 0, NULL),
			('bounds-max-quota', 'dir', 4294967295, 0, NULL),
			('bounds-min-capacity', 'dir', 0, -1, NULL)`,
	)

	result, err := ReadVolumes(context.Background(), databasePath)
	if err != nil {
		t.Fatalf("ReadVolumes() error = %v", err)
	}
	byName := map[string]Volume{}
	for _, volume := range result {
		byName[volume.Name] = volume
	}

	zero := byName["bounds-zero"]
	if zero.QuotaMiB == nil || *zero.QuotaMiB != 0 ||
		zero.CapacityBytes == nil || *zero.CapacityBytes != 0 {
		t.Errorf("bounds-zero bounds = %+v, want pointer to 0 for both", zero)
	}

	maxQuota := byName["bounds-max-quota"]
	if maxQuota.QuotaMiB == nil || *maxQuota.QuotaMiB != 4294967295 {
		t.Errorf("bounds-max-quota QuotaMiB = %v, want 4294967295", maxQuota.QuotaMiB)
	}

	minCapacity := byName["bounds-min-capacity"]
	if minCapacity.QuotaMiB == nil || *minCapacity.QuotaMiB != 0 {
		t.Errorf("bounds-min-capacity QuotaMiB = %v, want pointer to 0", minCapacity.QuotaMiB)
	}
	if minCapacity.CapacityBytes != nil {
		t.Errorf("bounds-min-capacity CapacityBytes = %v, want nil for -1", *minCapacity.CapacityBytes)
	}
}

func TestReadVolumesRowIterationError(t *testing.T) {
	withOpenReadOnlyCatalog(t, openRowErrorDB(t, volumeRowErrorDriverName))
	result, err := ReadVolumes(context.Background(), newReadDatabasePath(t))
	if err == nil {
		t.Fatal("ReadVolumes() error = nil, want row iteration error")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("ReadVolumes() error = %v, want wrapped row iteration cause", err)
	}
	if result != nil {
		t.Errorf("ReadVolumes() = %+v, want nil", result)
	}
}

func TestParseCatalogTime(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want time.Time
	}{
		{name: "empty", raw: "", want: time.Time{}},
		{
			name: "RFC3339",
			raw:  "2026-12-01T10:00:00Z",
			want: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		},
		{
			name: "RFC3339Nano",
			raw:  "2026-12-01T10:00:00.123456789Z",
			want: time.Date(2026, 12, 1, 10, 0, 0, 123456789, time.UTC),
		},
		{
			name: "SQLite fractional",
			raw:  "2026-12-02 03:04:05.123",
			want: time.Date(2026, 12, 2, 3, 4, 5, 123000000, time.UTC),
		},
		{
			name: "SQLite seconds",
			raw:  "2026-12-02 03:04:05",
			want: time.Date(2026, 12, 2, 3, 4, 5, 0, time.UTC),
		},
		{name: "malformed", raw: "not-a-time", want: time.Time{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := parseCatalogTime(test.raw)
			if !got.Equal(test.want) {
				t.Errorf("parseCatalogTime(%q) = %v, want %v", test.raw, got, test.want)
			}
		})
	}
}
