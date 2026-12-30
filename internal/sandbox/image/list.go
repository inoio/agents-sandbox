package image

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // pure-Go sqlite driver, so a read-only catalog scan needs no CGO

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtime"
)

// Info represents a single runner image.
type Info struct {
	Reference string
	Digest    string
	SizeBytes *int64
	CreatedAt time.Time
}

// ListImages returns the cached runner images. Ownership is positional: the
// private runtime home holds only objects agents-sandbox created, so a reference
// is a runner image when its parsed slug embeds the launcher's 14-character
// slug hash (naming.IsRunnerImageRef); a repository reference (a slash) or a
// single-segment reference without that hash — a manually loaded image — is
// excluded, matching the removal guard.
func ListImages(ctx context.Context) ([]Info, error) {
	handles, err := msb.Get().ImageList(ctx)
	if err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	var result []Info
	for _, h := range handles {
		ref := h.Reference()
		if !naming.IsRunnerImageRef(ref) {
			continue
		}
		result = append(result, Info{
			Reference: ref,
			Digest:    h.ManifestDigest(),
			SizeBytes: h.SizeBytes(),
			CreatedAt: h.CreatedAt(),
		})
	}
	return result, nil
}

// openCatalogDatabase opens the read-only SQLite catalog. It is a seam so a
// test can drive the open-failure branch: sql.Open defers the connection.
var openCatalogDatabase = func(dsn string) (*sql.DB, error) {
	return sql.Open("sqlite", dsn)
}

// ListImagesReadOnly lists the runner images recorded in the private
// microsandbox home's catalog without loading the microsandbox SDK. It opens
// the catalog read-only and never writes: when the home has no live WAL it
// opens immutable, and when a WAL and its shared-memory file already exist it
// allows SQLite to see the uncheckpointed entries without creating either file.
// A missing catalog is an empty image list; any other read failure is returned
// so the caller can fall back to no candidates.
func ListImagesReadOnly(ctx context.Context) ([]Info, error) {
	databasePath := filepath.Join(runtime.PrivateHome(), "db", "msb.db")
	info, err := os.Stat(databasePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect private image catalog: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("private image catalog %s is not a regular file", databasePath)
	}
	db, err := openCatalogDatabase(privateCatalogDSN(databasePath))
	if err != nil {
		return nil, fmt.Errorf("open private image catalog: %w", err)
	}
	defer func() { _ = db.Close() }()

	rows, err := db.QueryContext(ctx, `SELECT reference FROM image_ref ORDER BY reference`)
	if err != nil {
		return nil, fmt.Errorf("query private image catalog: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var result []Info
	for rows.Next() {
		var ref string
		if scanErr := rows.Scan(&ref); scanErr != nil {
			return nil, fmt.Errorf("scan private image reference: %w", scanErr)
		}
		if !naming.IsRunnerImageRef(ref) {
			continue
		}
		result = append(result, Info{
			Reference: ref,
			Digest:    "",
			SizeBytes: nil,
			CreatedAt: time.Time{},
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read private image references: %w", err)
	}
	return result, nil
}

// privateCatalogDSN selects a read-only SQLite URI that creates no files. A
// live WAL with its shared-memory file already present is read through SQLite's
// normal read-only WAL path; otherwise immutable mode avoids creating one.
func privateCatalogDSN(databasePath string) string {
	_, walErr := os.Stat(databasePath + "-wal")
	_, shmErr := os.Stat(databasePath + "-shm")
	if walErr == nil && shmErr == nil {
		return "file:" + databasePath + "?mode=ro"
	}
	return "file:" + databasePath + "?mode=ro&immutable=1"
}
