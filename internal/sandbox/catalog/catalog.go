// Package catalog opens the private microsandbox catalog read-only without
// loading the SDK or creating SQLite sidecar files.
package catalog

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"strings"

	_ "modernc.org/sqlite" // pure-Go sqlite driver, so a read-only catalog scan needs no CGO
	"modernc.org/sqlite/vfs"
)

const catalogFileName = "catalog.db"

// Seams for tests so VFS registration and sql.Open failure paths are exercised
// without depending on process-level resource exhaustion or a bad driver.
var (
	newCatalogVFS  = vfs.New
	openCatalogSQL = sql.Open
)

// Database is an open read-only catalog connection.
type Database struct {
	DB   *sql.DB
	fsys *vfs.FS
}

// Close closes the database connection and unregisters its read-only VFS.
func (d *Database) Close() error {
	if d == nil {
		return nil
	}
	var errs []error
	if d.DB != nil {
		if err := d.DB.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if d.fsys != nil {
		if err := d.fsys.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// OpenReadOnly opens databasePath through a read-only SQLite VFS that refuses
// creation of the database, journals, WAL, and shared-memory files. The VFS
// presents the catalog under a fixed relative name so a data directory
// containing URI-significant characters never appears in the DSN.
//
// When a WAL file exists, the connection uses exclusive locking mode so the
// WAL's uncheckpointed entries are read through in-memory shared memory without
// touching disk. Without a WAL file the database opens immutable, which avoids
// creating sidecars. Any failure, including a WAL file disappearing between the
// stat and open, is returned without creating files.
func OpenReadOnly(databasePath string) (*Database, error) {
	info, err := os.Stat(databasePath)
	if err != nil {
		return nil, fmt.Errorf("inspect private catalog: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("private catalog %s is not a regular file", databasePath)
	}

	vfsName, fsys, err := newCatalogVFS(catalogFileSystem{databasePath: databasePath})
	if err != nil {
		return nil, fmt.Errorf("register read-only catalog VFS: %w", err)
	}
	database, err := openCatalogSQL("sqlite", catalogDSN(vfsName, catalogHasLiveWAL(databasePath)))
	if err != nil {
		_ = fsys.Close()
		return nil, fmt.Errorf("open private catalog: %w", err)
	}
	database.SetMaxOpenConns(1)
	return &Database{DB: database, fsys: fsys}, nil
}

func catalogHasLiveWAL(databasePath string) bool {
	info, err := os.Stat(databasePath + "-wal")
	return err == nil && info.Mode().IsRegular()
}

func catalogDSN(vfsName string, hasWAL bool) string {
	query := url.Values{}
	query.Set("vfs", vfsName)
	query.Set("mode", "ro")
	if hasWAL {
		query.Set("_pragma", "locking_mode(EXCLUSIVE)")
	} else {
		query.Set("immutable", "1")
	}
	return "file:" + catalogFileName + "?" + query.Encode()
}

// catalogFileSystem maps SQLite's fixed catalog name and its sidecar suffixes
// to the real catalog path, confining every open to the catalog directory.
type catalogFileSystem struct {
	databasePath string
}

func (f catalogFileSystem) Open(name string) (fs.File, error) {
	suffix, ok := strings.CutPrefix(name, catalogFileName)
	if !ok {
		return nil, fs.ErrNotExist
	}
	switch suffix {
	case "", "-wal", "-shm", "-journal":
		return os.Open(f.databasePath + suffix)
	default:
		return nil, fs.ErrNotExist
	}
}
