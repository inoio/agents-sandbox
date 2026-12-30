package catalog

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"modernc.org/sqlite/vfs"
)

func fileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: path}).String()
}

const seedCatalogReference = "proj-1mjusbm3wikhb0:opencode-latest"

func seedCatalog(t *testing.T, databasePath string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(databasePath), 0o700); err != nil {
		t.Fatalf("create catalog directory: %v", err)
	}
	db, err := sql.Open("sqlite", fileURI(databasePath))
	if err != nil {
		t.Fatalf("open seeded catalog: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE image_ref (reference TEXT NOT NULL)`); err != nil {
		t.Fatalf("create image_ref table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO image_ref (reference) VALUES (?)`, seedCatalogReference); err != nil {
		t.Fatalf("insert image ref: %v", err)
	}
}

func TestOpenReadOnlyReadsWithoutSidecarsAcrossPathCharacters(t *testing.T) {
	for _, dirName := range []string{"hash#home", "query?home", "percent%23home"} {
		t.Run(dirName, func(t *testing.T) {
			parent := t.TempDir()
			databasePath := filepath.Join(parent, dirName, "db", "msb.db")
			seedCatalog(t, databasePath)
			beforeParent := listDir(t, parent)
			beforeDB := listDir(t, filepath.Dir(databasePath))

			database, err := OpenReadOnly(databasePath)
			if err != nil {
				t.Fatalf("OpenReadOnly() error = %v", err)
			}
			if got := database.DB.Stats().MaxOpenConnections; got != 1 {
				_ = database.Close()
				t.Fatalf("MaxOpenConnections = %d, want 1", got)
			}
			var reference string
			if err := database.DB.QueryRowContext(
				context.Background(),
				`SELECT reference FROM image_ref`,
			).Scan(&reference); err != nil {
				_ = database.Close()
				t.Fatalf("query catalog: %v", err)
			}
			if err := database.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}
			if reference != seedCatalogReference {
				t.Errorf("reference = %q", reference)
			}
			if after := listDir(t, parent); !slices.Equal(beforeParent, after) {
				t.Errorf("parent entries after read = %v, want %v", after, beforeParent)
			}
			if after := listDir(t, filepath.Dir(databasePath)); !slices.Equal(beforeDB, after) {
				t.Errorf("catalog entries after read = %v, want %v", after, beforeDB)
			}
		})
	}
}

func TestOpenReadOnlyReadsUncheckpointedWALWithoutCreatingSidecars(t *testing.T) {
	dir := t.TempDir()
	databasePath := filepath.Join(dir, "msb.db")
	db, err := sql.Open("sqlite", fileURI(databasePath))
	if err != nil {
		t.Fatalf("open seeded catalog: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatalf("enable WAL: %v", err)
	}
	if _, err := db.Exec(`PRAGMA wal_autocheckpoint=0`); err != nil {
		t.Fatalf("disable autocheckpoint: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE image_ref (reference TEXT)`); err != nil {
		t.Fatalf("create image_ref table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO image_ref VALUES ('wal-1mjusbm3wikhb0:latest')`); err != nil {
		t.Fatalf("insert image ref: %v", err)
	}
	if _, err := os.Stat(databasePath + "-wal"); err != nil {
		t.Fatalf("WAL missing before read: %v", err)
	}
	before := listDir(t, dir)

	database, err := OpenReadOnly(databasePath)
	if err != nil {
		t.Fatalf("OpenReadOnly() error = %v", err)
	}
	var reference string
	if err := database.DB.QueryRow(`SELECT reference FROM image_ref`).Scan(&reference); err != nil {
		_ = database.Close()
		t.Fatalf("query WAL-resident row: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if reference != "wal-1mjusbm3wikhb0:latest" {
		t.Errorf("reference = %q, want WAL-resident row", reference)
	}
	if after := listDir(t, dir); !slices.Equal(before, after) {
		t.Errorf("catalog entries after WAL read = %v, want unchanged %v", after, before)
	}
}

// TestOpenReadOnlyRefusesSidecarsWhenWALDisappears reproduces the race where
// the WAL is present when its existence is checked but gone when SQLite opens
// the catalog: the read-only VFS refuses to recreate it, no sidecar appears,
// and the open or query fails instead of leaving files behind.
func TestOpenReadOnlyRefusesSidecarsWhenWALDisappears(t *testing.T) {
	dir := t.TempDir()
	databasePath := filepath.Join(dir, "msb.db")
	db, err := sql.Open("sqlite", fileURI(databasePath))
	if err != nil {
		t.Fatalf("open seeded catalog: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatalf("enable WAL: %v", err)
	}
	if _, err := db.Exec(`PRAGMA wal_autocheckpoint=0`); err != nil {
		t.Fatalf("disable autocheckpoint: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE image_ref (reference TEXT)`); err != nil {
		t.Fatalf("create image_ref table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO image_ref VALUES ('wal-1mjusbm3wikhb0:latest')`); err != nil {
		t.Fatalf("insert image ref: %v", err)
	}
	if _, err := os.Stat(databasePath + "-wal"); err != nil {
		t.Fatalf("WAL missing before open: %v", err)
	}
	// Open while the WAL exists so the connection selects the WAL read path,
	// then remove the WAL and SHM before the first query, reproducing the
	// stat-to-open race.
	database, openErr := OpenReadOnly(databasePath)
	if openErr != nil {
		t.Fatalf("OpenReadOnly() error = %v", openErr)
	}
	if err := os.Remove(databasePath + "-wal"); err != nil {
		t.Fatalf("remove WAL: %v", err)
	}
	if err := os.Remove(databasePath + "-shm"); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("remove SHM: %v", err)
	}
	before := listDir(t, dir)

	var reference string
	if queryErr := database.DB.QueryRow(`SELECT reference FROM image_ref`).Scan(&reference); queryErr == nil {
		t.Fatalf("query succeeded with reference %q, want a failure without the WAL", reference)
	}
	if err := database.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if after := listDir(t, dir); !slices.Equal(before, after) {
		t.Errorf("catalog entries after failed read = %v, want unchanged %v (no sidecars)", after, before)
	}
}

func TestCatalogDSNSetsReadOnlyAndWALSelection(t *testing.T) {
	tests := []struct {
		name          string
		hasWAL        bool
		wantImmutable bool
		wantLocking   bool
	}{
		{name: "without WAL opens immutable", hasWAL: false, wantImmutable: true},
		{name: "with WAL reads in-memory shared memory", hasWAL: true, wantLocking: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := url.Parse(catalogDSN("test-vfs", test.hasWAL))
			if err != nil {
				t.Fatalf("url.Parse(catalogDSN) error = %v", err)
			}
			query := parsed.Query()
			if got := query.Get("vfs"); got != "test-vfs" {
				t.Errorf("vfs = %q, want test-vfs", got)
			}
			if got := query.Get("mode"); got != "ro" {
				t.Errorf("mode = %q, want ro", got)
			}
			if got := query.Get("immutable") == "1"; got != test.wantImmutable {
				t.Errorf("immutable set = %v, want %v", got, test.wantImmutable)
			}
			if got := slices.Contains(query["_pragma"], "locking_mode(EXCLUSIVE)"); got != test.wantLocking {
				t.Errorf("locking_mode pragma set = %v, want %v", got, test.wantLocking)
			}
		})
	}
}

func TestOpenReadOnlyMissingAndNonRegularErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "db", "msb.db")
	if _, err := OpenReadOnly(missing); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("OpenReadOnly(missing) error = %v, want wrapped not-exist", err)
	}

	dirPath := filepath.Join(t.TempDir(), "db", "msb.db")
	if err := os.MkdirAll(dirPath, 0o700); err != nil {
		t.Fatalf("create directory at catalog path: %v", err)
	}
	if _, err := OpenReadOnly(dirPath); err == nil {
		t.Fatal("OpenReadOnly(directory) error = nil, want non-regular error")
	}
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read directory %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return names
}

func swapSeam[T any](t *testing.T, target *T, replacement T) {
	t.Helper()
	original := *target
	*target = replacement
	t.Cleanup(func() { *target = original })
}

func TestOpenReadOnlyVFSRegistrationFailure(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "db", "msb.db")
	seedCatalog(t, databasePath)
	sentinel := errors.New("vfs registration failed")
	swapSeam(t, &newCatalogVFS, func(fs.FS) (string, *vfs.FS, error) {
		return "", nil, sentinel
	})

	_, err := OpenReadOnly(databasePath)
	if !errors.Is(err, sentinel) {
		t.Fatalf("OpenReadOnly() error = %v, want wrapped %v", err, sentinel)
	}
}

func TestOpenReadOnlySQLOpenFailure(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "db", "msb.db")
	seedCatalog(t, databasePath)
	sentinel := errors.New("sql open failed")
	swapSeam(t, &openCatalogSQL, func(string, string) (*sql.DB, error) {
		return nil, sentinel
	})

	_, err := OpenReadOnly(databasePath)
	if !errors.Is(err, sentinel) {
		t.Fatalf("OpenReadOnly() error = %v, want wrapped %v", err, sentinel)
	}
}

func TestDatabaseCloseHandlesNilParts(t *testing.T) {
	var nilDatabase *Database
	if err := nilDatabase.Close(); err != nil {
		t.Fatalf("nil Database.Close() error = %v", err)
	}
	if err := (&Database{}).Close(); err != nil {
		t.Fatalf("empty Database.Close() error = %v", err)
	}
}

var (
	registerCloseErrorDriver sync.Once
	errCatalogClose          = errors.New("database close failed")
)

const closeErrorDriverName = "catalog-close-error"

func TestDatabaseClosePropagatesDBCloseError(t *testing.T) {
	registerCloseErrorDriver.Do(func() {
		sql.Register(closeErrorDriverName, closeErrorDriver{})
	})
	db, err := sql.Open(closeErrorDriverName, "")
	if err != nil {
		t.Fatalf("sql.Open(close error driver) error = %v", err)
	}
	if err := db.PingContext(context.Background()); err != nil {
		t.Fatalf("PingContext() error = %v", err)
	}
	database := &Database{DB: db}
	err = database.Close()
	if !errors.Is(err, errCatalogClose) {
		t.Fatalf("Database.Close() error = %v, want wrapped %v", err, errCatalogClose)
	}
}

type closeErrorDriver struct{}

func (closeErrorDriver) Open(string) (driver.Conn, error) { return closeErrorConn{}, nil }

type closeErrorConn struct{}

func (closeErrorConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare unsupported")
}
func (closeErrorConn) Close() error              { return errCatalogClose }
func (closeErrorConn) Begin() (driver.Tx, error) { return nil, errors.New("begin unsupported") }

func TestDatabaseClosePropagatesVFSCloseError(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "db", "msb.db")
	seedCatalog(t, databasePath)
	vfsName, fsys, err := vfs.New(catalogFileSystem{databasePath: databasePath})
	if err != nil {
		t.Fatalf("vfs.New() error = %v", err)
	}
	t.Cleanup(func() { _ = fsys.Close() })
	db, err := sql.Open("sqlite", catalogDSN(vfsName, false))
	if err != nil {
		t.Fatalf("sql.Open() error = %v", err)
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(context.Background()); err != nil {
		t.Fatalf("PingContext() error = %v", err)
	}

	// DB nil skips closing the connection so the VFS still has an open file.
	database := &Database{fsys: fsys}
	err = database.Close()
	if !errors.Is(err, vfs.ErrInUse) {
		t.Fatalf("Database.Close() error = %v, want wrapped %v", err, vfs.ErrInUse)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("sql.DB.Close() error = %v", err)
	}
}

func TestCatalogFileSystemOpenConfinesCatalogFiles(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "db", "msb.db")
	seedCatalog(t, databasePath)
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if err := os.WriteFile(databasePath+suffix, []byte("sidecar"+suffix), 0o600); err != nil {
			t.Fatalf("write sidecar %s: %v", suffix, err)
		}
	}
	filesystem := catalogFileSystem{databasePath: databasePath}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		file, err := filesystem.Open(catalogFileName + suffix)
		if err != nil {
			t.Fatalf("Open(%q) error = %v", catalogFileName+suffix, err)
		}
		if _, err := io.ReadAll(file); err != nil {
			_ = file.Close()
			t.Fatalf("ReadAll(%q) error = %v", catalogFileName+suffix, err)
		}
		if err := file.Close(); err != nil {
			t.Fatalf("Close(%q) error = %v", catalogFileName+suffix, err)
		}
	}
	for _, name := range []string{"", "other.db", "catalog.db-other", "catalog.db-mj123"} {
		if _, err := filesystem.Open(name); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Open(%q) error = %v, want fs.ErrNotExist", name, err)
		}
	}
	missing := catalogFileSystem{databasePath: filepath.Join(t.TempDir(), "missing.db")}
	if _, err := missing.Open(catalogFileName + "-journal"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Open(missing journal) error = %v, want not-exist", err)
	}
}

func TestCatalogHasLiveWALIgnoresNonRegularWAL(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "db", "msb.db")
	if err := os.MkdirAll(databasePath+"-wal", 0o700); err != nil {
		t.Fatalf("create directory at WAL path: %v", err)
	}
	if catalogHasLiveWAL(databasePath) {
		t.Error("catalogHasLiveWAL() = true for a non-regular WAL path")
	}
}
