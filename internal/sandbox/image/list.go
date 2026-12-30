package image

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/catalog"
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
var openCatalogDatabase = catalog.OpenReadOnly

// ListImagesReadOnly lists the runner images recorded in the private
// microsandbox home's catalog without loading the microsandbox SDK. It opens
// the catalog through the read-only catalog VFS, which refuses to create
// SQLite sidecars, and reads uncheckpointed WAL entries through in-memory
// shared memory when a WAL is present. A missing catalog is an empty image
// list; any other read failure is returned so the caller can fall back to no
// candidates.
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
	database, err := openCatalogDatabase(databasePath)
	if err != nil {
		return nil, fmt.Errorf("open private image catalog: %w", err)
	}
	defer func() { _ = database.Close() }()

	rows, err := database.DB.QueryContext(ctx, `SELECT reference FROM image_ref ORDER BY reference`)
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
