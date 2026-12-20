package volume

import (
	"context"
	"fmt"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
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
