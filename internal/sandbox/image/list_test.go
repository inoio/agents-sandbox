package image

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/catalog"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtime"
)

func TestListImagesIncludesBothSchemes(t *testing.T) {
	mockClient := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			msbtest.MockImageHandle{
				Reference_:      "agents-sandbox/runner-proj-1mjusbm3wikhb0:opencode-latest",
				ManifestDigest_: "sha256:abc123",
				SizeBytes_:      int64Ptr(1024 * 1024 * 1024),
				CreatedAt_:      time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC),
			},
			msbtest.MockImageHandle{
				Reference_:      "otherproj-1mjusbm3wikhb0:opencode-latest",
				ManifestDigest_: "sha256:def789",
			},
			msbtest.MockImageHandle{
				Reference_:      "docker.io/library/foo:1",
				ManifestDigest_: "sha256:foreign",
			},
		},
	}
	msbtest.WithMsbMock(t, mockClient)

	result, err := ListImages(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	created := time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC)
	expected := []Info{
		{
			Reference: "agents-sandbox/runner-proj-1mjusbm3wikhb0:opencode-latest",
			Digest:    "sha256:abc123",
			SizeBytes: int64Ptr(1024 * 1024 * 1024),
			CreatedAt: created,
		},
		{
			Reference: "otherproj-1mjusbm3wikhb0:opencode-latest",
			Digest:    "sha256:def789",
			SizeBytes: nil,
			CreatedAt: time.Time{},
		},
	}
	if len(result) != len(expected) {
		t.Fatalf("expected %d images, got %d (%+v)", len(expected), len(result), result)
	}
	if diff := cmp.Diff(expected, result); diff != "" {
		t.Errorf("ListImages() mismatch\n  got:  %+v\n  want: %+v (-want +got):\n%s", result, expected, diff)
	}
}

// TestListImagesPreservesRawSizes pins that nil, negative, and zero size
// pointers pass through unchanged.
func TestListImagesPreservesRawSizes(t *testing.T) {
	mockClient := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			msbtest.MockImageHandle{Reference_: "nil-1mjusbm3wikhb0:latest", SizeBytes_: nil},
			msbtest.MockImageHandle{Reference_: "negative-1mjusbm3wikhb0:latest", SizeBytes_: int64Ptr(-1)},
			msbtest.MockImageHandle{Reference_: "zero-1mjusbm3wikhb0:latest", SizeBytes_: int64Ptr(0)},
		},
	}
	msbtest.WithMsbMock(t, mockClient)

	result, err := ListImages(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []Info{
		{Reference: "nil-1mjusbm3wikhb0:latest", SizeBytes: nil},
		{Reference: "negative-1mjusbm3wikhb0:latest", SizeBytes: int64Ptr(-1)},
		{Reference: "zero-1mjusbm3wikhb0:latest", SizeBytes: int64Ptr(0)},
	}
	if diff := cmp.Diff(want, result); diff != "" {
		t.Errorf("ListImages() = %+v, want raw sizes preserved %+v (-want +got):\n%s", result, want, diff)
	}
}

func TestListImagesExcludesRepositoryRefs(t *testing.T) {
	mockClient := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			msbtest.MockImageHandle{Reference_: "docker.io/library/foo:1", ManifestDigest_: "sha256:foo"},
			msbtest.MockImageHandle{Reference_: "ghcr.io/acme/app:v2", ManifestDigest_: "sha256:app"},
		},
	}
	msbtest.WithMsbMock(t, mockClient)

	result, err := ListImages(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 0 {
		t.Errorf("expected 0 images, got %+v", result)
	}
}

// TestListImagesOmitsSingleSegmentRefsWithoutHash pins the tightened ownership
// filter: a single-segment reference without the launcher's slug hash (a
// manually loaded image) is not reported, while a hash-bearing runner image is.
func TestListImagesOmitsSingleSegmentRefsWithoutHash(t *testing.T) {
	mockClient := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			msbtest.MockImageHandle{Reference_: "manualimage:opencode-latest", ManifestDigest_: "sha256:manual"},
			msbtest.MockImageHandle{
				Reference_:      "agents-sandbox/runner-manualimage:latest",
				ManifestDigest_: "sha256:legacy-manual",
			},
			msbtest.MockImageHandle{Reference_: "proj-1mjusbm3wikhb0:opencode-latest", ManifestDigest_: "sha256:owned"},
		},
	}
	msbtest.WithMsbMock(t, mockClient)

	result, err := ListImages(context.Background())
	if err != nil {
		t.Fatalf("ListImages() = %v", err)
	}
	want := []Info{{
		Reference: "proj-1mjusbm3wikhb0:opencode-latest",
		Digest:    "sha256:owned",
		SizeBytes: nil,
		CreatedAt: time.Time{},
	}}
	if diff := cmp.Diff(want, result); diff != "" {
		t.Errorf(
			"ListImages() = %+v, want only the hash-bearing runner image %+v (-want +got):\n%s",
			result,
			want,
			diff,
		)
	}
}

func TestListImagesReturnsErrorFromMsB(t *testing.T) {
	wantMsg := "connection refused"
	mockClient := &msbtest.MockMsbClient{
		ListImagesErr: errors.New(wantMsg),
	}
	msbtest.WithMsbMock(t, mockClient)

	_, err := ListImages(context.Background())
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "list images:") {
		t.Errorf("expected error to contain 'list images:', got %v", err)
	}
	if !strings.Contains(err.Error(), wantMsg) {
		t.Errorf("expected error to contain %q, got %v", wantMsg, err)
	}
}

func TestListImagesEmptyReturnsNil(t *testing.T) {
	mockClient := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, mockClient)

	result, err := ListImages(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result != nil {
		t.Errorf("expected nil for empty list, got %+v", result)
	}
}

func int64Ptr(n int64) *int64 { return new(n) }

func seedImageCatalog(t *testing.T, references []string) string {
	t.Helper()
	databasePath := filepath.Join(runtime.PrivateHome(), "db", "msb.db")
	if err := os.MkdirAll(filepath.Dir(databasePath), 0o700); err != nil {
		t.Fatalf("create catalog directory: %v", err)
	}
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatalf("open seeded catalog: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(
		`CREATE TABLE image_ref (id INTEGER PRIMARY KEY AUTOINCREMENT, reference TEXT NOT NULL UNIQUE)`,
	); err != nil {
		t.Fatalf("create image_ref table: %v", err)
	}
	for _, ref := range references {
		if _, err := db.Exec(`INSERT INTO image_ref (reference) VALUES (?)`, ref); err != nil {
			t.Fatalf("insert image ref %q: %v", ref, err)
		}
	}
	return databasePath
}

func TestListImagesReadOnlyReadsRunnerRefsFromPrivateHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	seedImageCatalog(t, []string{
		"proj-1mjusbm3wikhb0:opencode-latest",
		"docker.io/library/foreign:1",
		"manualimage:opencode-latest",
	})

	result, err := ListImagesReadOnly(context.Background())
	if err != nil {
		t.Fatalf("ListImagesReadOnly() error = %v", err)
	}
	want := []Info{{Reference: "proj-1mjusbm3wikhb0:opencode-latest"}}
	if diff := cmp.Diff(want, result); diff != "" {
		t.Errorf("ListImagesReadOnly() mismatch (-want +got):\n%s", diff)
	}
}

func TestListImagesReadOnlyMissingCatalogIsEmpty(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	result, err := ListImagesReadOnly(context.Background())
	if err != nil {
		t.Fatalf("ListImagesReadOnly() error = %v", err)
	}
	if result != nil {
		t.Errorf("ListImagesReadOnly() = %+v, want nil", result)
	}
	if _, err := os.Stat(filepath.Join(runtime.PrivateHome(), "db")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("catalog directory stat error = %v, want not-exist", err)
	}
}

func TestListImagesReadOnlyReadsLiveWALWithoutCreatingFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	databasePath := filepath.Join(runtime.PrivateHome(), "db", "msb.db")
	if err := os.MkdirAll(filepath.Dir(databasePath), 0o700); err != nil {
		t.Fatalf("create catalog directory: %v", err)
	}
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatalf("open seeded catalog: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatalf("enable WAL: %v", err)
	}
	if _, err := db.Exec(
		`CREATE TABLE image_ref (id INTEGER PRIMARY KEY AUTOINCREMENT, reference TEXT NOT NULL UNIQUE)`,
	); err != nil {
		t.Fatalf("create image_ref table: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO image_ref (reference) VALUES (?)`,
		"proj-1mjusbm3wikhb0:opencode-latest",
	); err != nil {
		t.Fatalf("insert image ref: %v", err)
	}
	if _, err := os.Stat(databasePath + "-wal"); err != nil {
		t.Fatalf("WAL file missing before read: %v", err)
	}
	if _, err := os.Stat(databasePath + "-shm"); err != nil {
		t.Fatalf("shared-memory file missing before read: %v", err)
	}
	before := catalogFiles(t, filepath.Dir(databasePath))

	result, err := ListImagesReadOnly(context.Background())
	if err != nil {
		t.Fatalf("ListImagesReadOnly() error = %v", err)
	}
	if len(result) != 1 || result[0].Reference != "proj-1mjusbm3wikhb0:opencode-latest" {
		t.Errorf("ListImagesReadOnly() = %+v, want the WAL-resident runner image", result)
	}
	if after := catalogFiles(t, filepath.Dir(databasePath)); !slices.Equal(before, after) {
		t.Errorf("catalog files after read = %v, want unchanged %v", after, before)
	}
}

func TestListImagesReadOnlyWithoutWALCreatesNoSidecarFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	databasePath := seedImageCatalog(t, []string{"proj-1mjusbm3wikhb0:opencode-latest"})
	before := catalogFiles(t, filepath.Dir(databasePath))

	if _, err := ListImagesReadOnly(context.Background()); err != nil {
		t.Fatalf("ListImagesReadOnly() error = %v", err)
	}
	if after := catalogFiles(t, filepath.Dir(databasePath)); !slices.Equal(before, after) {
		t.Errorf("catalog files after read = %v, want unchanged %v", after, before)
	}
}

func TestListImagesReadOnlyRejectsUnreadableCatalog(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	databasePath := filepath.Join(runtime.PrivateHome(), "db", "msb.db")
	openCalls := 0
	swapImageSeam(t, &openCatalogDatabase, func(path string) (*catalog.Database, error) {
		openCalls++
		return catalog.OpenReadOnly(path)
	})
	if err := os.MkdirAll(databasePath, 0o700); err != nil {
		t.Fatalf("create catalog directory at file path: %v", err)
	}
	_, err := ListImagesReadOnly(context.Background())
	if err == nil {
		t.Fatal("ListImagesReadOnly() error = nil, want error for non-regular catalog")
	}
	if !strings.Contains(err.Error(), "is not a regular file") {
		t.Errorf("ListImagesReadOnly() error = %v, want non-regular catalog error", err)
	}
	if openCalls != 0 {
		t.Errorf("openCatalogDatabase called %d times for non-regular catalog, want 0", openCalls)
	}
	if err := os.Remove(databasePath); err != nil {
		t.Fatalf("remove directory: %v", err)
	}

	// A symlink loop makes Stat fail with an error other than not-exist.
	if err := os.Symlink(databasePath, databasePath); err != nil {
		t.Fatalf("create symlink loop: %v", err)
	}
	_, err = ListImagesReadOnly(context.Background())
	if err == nil {
		t.Fatal("ListImagesReadOnly() error = nil, want error for unreadable catalog stat")
	}
	if _, ok := errors.AsType[*os.PathError](err); !ok {
		t.Errorf("ListImagesReadOnly() error = %v, want wrapped stat error", err)
	}
	if openCalls != 0 {
		t.Errorf("openCatalogDatabase called %d times for unreadable catalog, want 0", openCalls)
	}
	if err := os.Remove(databasePath); err != nil {
		t.Fatalf("remove symlink loop: %v", err)
	}

	if err := os.WriteFile(databasePath, []byte("not a database"), 0o600); err != nil {
		t.Fatalf("write corrupt catalog: %v", err)
	}
	_, err = ListImagesReadOnly(context.Background())
	if err == nil {
		t.Fatal("ListImagesReadOnly() error = nil, want error for corrupt catalog")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("ListImagesReadOnly() error = %v, want wrapped query failure cause", err)
	}
	if openCalls != 1 {
		t.Errorf("openCatalogDatabase called %d times, want 1", openCalls)
	}
}

func TestListImagesReadOnlyOpenFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	seedImageCatalog(t, nil)
	openErr := errors.New("open failed")
	swapImageSeam(t, &openCatalogDatabase, func(string) (*catalog.Database, error) {
		return nil, openErr
	})
	_, err := ListImagesReadOnly(context.Background())
	if err == nil {
		t.Fatal("ListImagesReadOnly() error = nil, want open failure")
	}
	if !errors.Is(err, openErr) {
		t.Errorf("ListImagesReadOnly() error = %v, want wrapped %v", err, openErr)
	}
}

func TestListImagesReadOnlyScanFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	databasePath := filepath.Join(runtime.PrivateHome(), "db", "msb.db")
	if err := os.MkdirAll(filepath.Dir(databasePath), 0o700); err != nil {
		t.Fatalf("create catalog directory: %v", err)
	}
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatalf("open seeded catalog: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE image_ref (reference TEXT)`); err != nil {
		t.Fatalf("create image_ref table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO image_ref (reference) VALUES (NULL)`); err != nil {
		t.Fatalf("insert NULL reference: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close seeded catalog: %v", err)
	}
	_, err = ListImagesReadOnly(context.Background())
	if err == nil {
		t.Fatal("ListImagesReadOnly() error = nil, want scan failure")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("ListImagesReadOnly() error = %v, want wrapped scan failure cause", err)
	}
}

var registerRowErrorDriver sync.Once

func TestListImagesReadOnlyRowIterationFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	seedImageCatalog(t, nil)
	const driverName = "image-row-error"
	registerRowErrorDriver.Do(func() {
		sql.Register(driverName, rowErrorDriver{})
	})
	swapImageSeam(t, &openCatalogDatabase, func(string) (*catalog.Database, error) {
		db, err := sql.Open(driverName, "")
		if err != nil {
			return nil, err
		}
		return &catalog.Database{DB: db}, nil
	})
	_, err := ListImagesReadOnly(context.Background())
	if err == nil {
		t.Fatal("ListImagesReadOnly() error = nil, want row iteration failure")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("ListImagesReadOnly() error = %v, want wrapped row iteration cause", err)
	}
}

type rowErrorDriver struct{}

func (rowErrorDriver) Open(string) (driver.Conn, error) { return rowErrorConn{}, nil }

type rowErrorConn struct{}

func (rowErrorConn) Prepare(string) (driver.Stmt, error) { return rowErrorStmt{}, nil }
func (rowErrorConn) Close() error                        { return nil }
func (rowErrorConn) Begin() (driver.Tx, error)           { return nil, errors.New("transactions unsupported") }

type rowErrorStmt struct{}

func (rowErrorStmt) Close() error  { return nil }
func (rowErrorStmt) NumInput() int { return -1 }
func (rowErrorStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("exec unsupported")
}
func (rowErrorStmt) Query([]driver.Value) (driver.Rows, error) { return rowErrorRows{}, nil }

type rowErrorRows struct{}

func (rowErrorRows) Columns() []string         { return []string{"reference"} }
func (rowErrorRows) Close() error              { return nil }
func (rowErrorRows) Next([]driver.Value) error { return errors.New("iteration failed") }

func swapImageSeam[T any](t *testing.T, seam *T, replacement T) {
	t.Helper()
	original := *seam
	*seam = replacement
	t.Cleanup(func() { *seam = original })
}

func catalogFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read catalog directory: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return names
}
