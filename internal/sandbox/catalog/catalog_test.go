package catalog

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func fileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func seedCatalog(t *testing.T, databasePath, reference string) {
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
	if _, err := db.Exec(`INSERT INTO image_ref (reference) VALUES (?)`, reference); err != nil {
		t.Fatalf("insert image ref: %v", err)
	}
}

func TestOpenReadOnlyReadsWithoutSidecarsAcrossPathCharacters(t *testing.T) {
	for _, dirName := range []string{"hash#home", "query?home", "percent%23home"} {
		t.Run(dirName, func(t *testing.T) {
			parent := t.TempDir()
			databasePath := filepath.Join(parent, dirName, "db", "msb.db")
			seedCatalog(t, databasePath, "proj-1mjusbm3wikhb0:opencode-latest")
			beforeParent := listDir(t, parent)
			beforeDB := listDir(t, filepath.Dir(databasePath))

			database, err := OpenReadOnly(databasePath)
			if err != nil {
				t.Fatalf("OpenReadOnly() error = %v", err)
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
			if reference != "proj-1mjusbm3wikhb0:opencode-latest" {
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
