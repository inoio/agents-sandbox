package volume

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/catalog"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtime"
)

// VolumeInfo describes a persistent volume.
type VolumeInfo struct {
	Name          string
	Kind          string
	QuotaMiB      *uint32
	CapacityBytes *uint64
	CreatedAt     time.Time
}

// ListVolumes returns a list of home volumes managed by agents-sandbox.
func ListVolumes(ctx context.Context) ([]VolumeInfo, error) {
	handles, err := msb.Get().ListVolumes(ctx)
	if err != nil {
		return nil, fmt.Errorf("list volumes: %w", err)
	}
	var result []VolumeInfo
	for _, h := range handles {
		name := h.Name()
		if naming.ParseHomeVolumeName(name).Slug == "" {
			continue
		}
		result = append(result, VolumeInfo{
			Name:          name,
			Kind:          string(h.Kind()),
			QuotaMiB:      h.QuotaMiB(),
			CapacityBytes: h.CapacityBytes(),
			CreatedAt:     h.CreatedAt(),
		})
	}
	return result, nil
}

// ListVolumesReadOnly lists the home volumes recorded in the private
// microsandbox catalog without loading the SDK or creating SQLite sidecar
// files. A missing catalog is an empty list.
func ListVolumesReadOnly(ctx context.Context) ([]VolumeInfo, error) {
	databasePath := filepath.Join(runtime.PrivateHome(), "db", "msb.db")
	records, err := catalog.ReadVolumes(ctx, databasePath)
	if err != nil {
		return nil, fmt.Errorf("list volumes: %w", err)
	}
	var result []VolumeInfo
	for _, record := range records {
		if naming.ParseHomeVolumeName(record.Name).Slug == "" {
			continue
		}
		result = append(result, VolumeInfo{
			Name:          record.Name,
			Kind:          record.Kind,
			QuotaMiB:      record.QuotaMiB,
			CapacityBytes: record.CapacityBytes,
			CreatedAt:     record.CreatedAt,
		})
	}
	return result, nil
}
