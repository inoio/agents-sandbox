package volume

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

func TestListVolumesShowsBothSchemes(t *testing.T) {
	// A non-home volume comes first, so a filter that stopped the scan is caught.
	mock := &msbtest.MockMsbClient{Volumes: []msb.VolumeHandle{
		&msbtest.MockVolumeHandle{Name_: "some-other-volume"},
		&msbtest.MockVolumeHandle{Name_: "agents-sandbox-home-myproj-1mjusbm3wikhb0-opencode-20260812T123456"},
		&msbtest.MockVolumeHandle{Name_: "myproj-1mjusbm3wikhb0-opencode-20260812T123457"},
	}}
	msbtest.WithMsbMock(t, mock)

	got, err := ListVolumes(context.Background())
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, "myproj-1mjusbm3wikhb0-opencode-20260812T123457", got[1].Name)
}

func TestListVolumes_ReturnsOnlyHomeVolumes(t *testing.T) {
	mockClient := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{
				Name_: "agents-sandbox-home-proj-aBc1234D",
				Path_: "/mnt/volumes/agents-sandbox-home-proj-aBc1234D",
				Kind_: "project-home",
			},
			&msbtest.MockVolumeHandle{
				Name_: "agents-sandbox-clone-proj-aBc1234D-1719432000",
				Path_: "/mnt/volumes/agents-sandbox-clone-proj-aBc1234D-1719432000",
				Kind_: "project-clone",
			},
			&msbtest.MockVolumeHandle{Name_: "other-volume", Path_: "/mnt/volumes/other-volume", Kind_: "project-data"},
		},
	}
	msbtest.WithMsbMock(t, mockClient)

	result, err := ListVolumes(context.Background())
	if err != nil {
		t.Fatalf("ListVolumes returned error: %v", err)
	}

	if len(result) != 1 {
		t.Fatalf("expected 1 home volume, got %d", len(result))
	}
	if result[0].Name != "agents-sandbox-home-proj-aBc1234D" {
		t.Errorf("expected name agents-sandbox-home-proj-aBc1234D, got %q", result[0].Name)
	}
	if result[0].Kind != "project-home" {
		t.Errorf("expected kind project-home, got %q", result[0].Kind)
	}
}

func TestListVolumes_ErrorFromMsb(t *testing.T) {
	mockClient := &msbtest.MockMsbClient{
		ListVolumesErr: context.Canceled,
	}
	msbtest.WithMsbMock(t, mockClient)

	_, err := ListVolumes(context.Background())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ListVolumes error = %v, want it to wrap %v", err, context.Canceled)
	}
}

func TestListVolumes_EmptyReturnsNil(t *testing.T) {
	mockClient := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, mockClient)

	result, err := ListVolumes(context.Background())
	if err != nil {
		t.Fatalf("ListVolumes returned error: %v", err)
	}
	if result != nil {
		t.Errorf("expected nil for empty result, got %d volumes", len(result))
	}
}

func TestListVolumes_PopulatesMetadata(t *testing.T) {
	quota := uint32(1024)
	var capacity uint64 = 2 * 1024 * 1024 * 1024
	created := time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC)
	mockClient := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{
				Name_:          "agents-sandbox-home-proj",
				Kind_:          "disk",
				QuotaMiB_:      &quota,
				CapacityBytes_: &capacity,
				CreatedAt_:     created,
			},
		},
	}
	msbtest.WithMsbMock(t, mockClient)

	result, err := ListVolumes(context.Background())
	if err != nil {
		t.Fatalf("ListVolumes returned error: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("expected 1 volume, got %d", len(result))
	}
	v := result[0]
	if v.QuotaMiB == nil || *v.QuotaMiB != quota {
		t.Errorf("QuotaMiB = %v, want %d", v.QuotaMiB, quota)
	}
	if v.CapacityBytes == nil || *v.CapacityBytes != capacity {
		t.Errorf("CapacityBytes = %v, want %d", v.CapacityBytes, capacity)
	}
	if !v.CreatedAt.Equal(created) {
		t.Errorf("CreatedAt = %v, want %v", v.CreatedAt, created)
	}
}

func seedVolumeCatalog(t *testing.T) string {
	t.Helper()
	databasePath := filepath.Join(configpaths.MSBHome(), "db", "msb.db")
	if err := os.MkdirAll(filepath.Dir(databasePath), 0o700); err != nil {
		t.Fatalf("create catalog directory: %v", err)
	}
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatalf("open seeded catalog: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE volume (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL UNIQUE,
		quota_mib INTEGER,
		capacity_bytes INTEGER,
		created_at TEXT,
		kind TEXT NOT NULL DEFAULT 'dir'
	)`); err != nil {
		t.Fatalf("create volume table: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO volume (name, quota_mib, capacity_bytes, created_at, kind) VALUES (?, ?, ?, ?, ?)`,
		"aaa-other-volume",
		nil,
		nil,
		"2026-12-01 00:00:00",
		"dir",
	); err != nil {
		t.Fatalf("insert foreign volume: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO volume (name, quota_mib, capacity_bytes, created_at, kind) VALUES (?, ?, ?, ?, ?)`,
		"agents-sandbox-home-proj-1mjusbm3wikhb0-opencode-20260812T123456",
		uint32(1024),
		uint64(2*1024*1024*1024),
		"2026-12-02 03:04:05",
		"disk",
	); err != nil {
		t.Fatalf("insert home volume: %v", err)
	}
	return databasePath
}

func TestListVolumesReadOnlyMissingCatalogIsEmpty(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	result, err := ListVolumesReadOnly(context.Background())
	if err != nil {
		t.Fatalf("ListVolumesReadOnly() error = %v", err)
	}
	if result != nil {
		t.Errorf("ListVolumesReadOnly() = %+v, want nil", result)
	}
}

func TestListVolumesReadOnlyReadsPrivateCatalog(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	seedVolumeCatalog(t)

	result, err := ListVolumesReadOnly(context.Background())
	if err != nil {
		t.Fatalf("ListVolumesReadOnly() error = %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("ListVolumesReadOnly() returned %d volumes, want 1", len(result))
	}
	got := result[0]
	if got.Name != "agents-sandbox-home-proj-1mjusbm3wikhb0-opencode-20260812T123456" {
		t.Errorf("Name = %q", got.Name)
	}
	if got.Kind != "disk" {
		t.Errorf("Kind = %q, want disk", got.Kind)
	}
	if got.QuotaMiB == nil || *got.QuotaMiB != 1024 {
		t.Errorf("QuotaMiB = %v, want 1024", got.QuotaMiB)
	}
	if got.CapacityBytes == nil || *got.CapacityBytes != 2*1024*1024*1024 {
		t.Errorf("CapacityBytes = %v, want 2 GiB", got.CapacityBytes)
	}
	if got.CreatedAt.Format("2006-01-02 15:04:05") != "2026-12-02 03:04:05" {
		t.Errorf("CreatedAt = %v, want catalog timestamp", got.CreatedAt)
	}
}

func TestListVolumesReadOnlyPropagatesCatalogError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	databasePath := filepath.Join(configpaths.MSBHome(), "db", "msb.db")
	if err := os.MkdirAll(filepath.Dir(databasePath), 0o700); err != nil {
		t.Fatalf("create catalog directory: %v", err)
	}
	if err := os.WriteFile(databasePath, []byte("not a database"), 0o600); err != nil {
		t.Fatalf("write corrupt catalog: %v", err)
	}

	result, err := ListVolumesReadOnly(context.Background())
	if err == nil {
		t.Fatal("ListVolumesReadOnly() error = nil, want catalog error")
	}
	if !strings.Contains(err.Error(), "list volumes:") {
		t.Errorf("ListVolumesReadOnly() error = %v, want list volumes wrap", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("ListVolumesReadOnly() error = %v, want wrapped catalog cause", err)
	}
	if result != nil {
		t.Errorf("ListVolumesReadOnly() = %+v, want nil", result)
	}
}
