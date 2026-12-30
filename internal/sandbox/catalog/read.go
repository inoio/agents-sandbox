package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"time"
)

// Sandbox is one persisted sandbox row from the private catalog.
type Sandbox struct {
	Name      string
	Status    string
	Labels    map[string]string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Volume is one persisted named volume row from the private catalog.
type Volume struct {
	Name          string
	Kind          string
	QuotaMiB      *uint32
	CapacityBytes *uint64
	CreatedAt     time.Time
}

// openReadOnlyCatalog is a seam so tests can drive scan and row-iteration error
// branches with a fake driver.
var openReadOnlyCatalog = OpenReadOnly

// ReadSandboxes lists the sandboxes in the private catalog read-only. A missing
// catalog is an empty list; sidecar files are never created.
func ReadSandboxes(ctx context.Context, databasePath string) ([]Sandbox, error) {
	database, err := openReadOnlyCatalog(databasePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = database.Close() }()

	rows, err := database.DB.QueryContext(ctx, `
		SELECT s.name, s.status, COALESCE(s.created_at, ''), COALESCE(s.updated_at, ''),
		       COALESCE(l.key, ''), COALESCE(l.value, '')
		FROM sandbox s
		LEFT JOIN sandbox_labels l ON l.sandbox_id = s.id
		ORDER BY s.name, l.key`)
	if err != nil {
		return nil, fmt.Errorf("query private sandbox catalog: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var result []Sandbox
	index := map[string]int{}
	for rows.Next() {
		var (
			name, status, createdAt, updatedAt string
			labelKey, labelValue               string
		)
		if scanErr := rows.Scan(&name, &status, &createdAt, &updatedAt, &labelKey, &labelValue); scanErr != nil {
			return nil, fmt.Errorf("scan private sandbox row: %w", scanErr)
		}
		position, ok := index[name]
		if !ok {
			position = len(result)
			index[name] = position
			result = append(result, Sandbox{
				Name:      name,
				Status:    status,
				Labels:    map[string]string{},
				CreatedAt: parseCatalogTime(createdAt),
				UpdatedAt: parseCatalogTime(updatedAt),
			})
		}
		if labelKey != "" {
			result[position].Labels[labelKey] = labelValue
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read private sandbox rows: %w", err)
	}
	return result, nil
}

// ReadVolumes lists the named volumes in the private catalog read-only. A
// missing catalog is an empty list; sidecar files are never created.
func ReadVolumes(ctx context.Context, databasePath string) ([]Volume, error) {
	database, err := openReadOnlyCatalog(databasePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = database.Close() }()

	rows, err := database.DB.QueryContext(ctx, `
		SELECT name, COALESCE(kind, 'dir'), quota_mib, capacity_bytes,
		       COALESCE(created_at, '')
		FROM volume
		ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("query private volume catalog: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var result []Volume
	for rows.Next() {
		var (
			name, kind, createdAt string
			quotaMiB              sql.NullInt64
			capacityBytes         sql.NullInt64
		)
		if scanErr := rows.Scan(&name, &kind, &quotaMiB, &capacityBytes, &createdAt); scanErr != nil {
			return nil, fmt.Errorf("scan private volume row: %w", scanErr)
		}
		volume := Volume{
			Name:          name,
			Kind:          kind,
			QuotaMiB:      nil,
			CapacityBytes: nil,
			CreatedAt:     parseCatalogTime(createdAt),
		}
		if quotaMiB.Valid && quotaMiB.Int64 >= 0 && quotaMiB.Int64 <= math.MaxUint32 {
			value := uint32(quotaMiB.Int64)
			volume.QuotaMiB = &value
		}
		if capacityBytes.Valid && capacityBytes.Int64 >= 0 {
			value := uint64(capacityBytes.Int64)
			volume.CapacityBytes = &value
		}
		result = append(result, volume)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read private volume rows: %w", err)
	}
	return result, nil
}

func parseCatalogTime(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed
		}
	}
	return time.Time{}
}
