package view

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
)

func marshal(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(data)
}

func TestListHeadersMatchMsbOrder(t *testing.T) {
	tests := []struct {
		name string
		got  []string
		want []string
	}{
		{"sandbox", SandboxPrinter{}.Headers(), []string{"NAME", "IMAGE", "STATUS", "CREATED"}},
		{"image", ImagePrinter{}.Headers(), []string{"REFERENCE", "DIGEST", "SIZE", "CREATED"}},
		{"volume", VolumePrinter{}.Headers(), []string{"NAME", "KIND", "SIZE", "CREATED"}},
	}
	for _, tt := range tests {
		if !slices.Equal(tt.got, tt.want) {
			t.Errorf("%s headers = %v, want %v", tt.name, tt.got, tt.want)
		}
	}
}

func TestSandboxPrinterCellsAndJSON(t *testing.T) {
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	info := sandbox.Info{
		Name: "vm1", Image: "img", Status: msb.SandboxStatusStopped,
		CreatedAt: created, UpdatedAt: created, Labels: map[string]string{"k": "v"},
	}
	cells := SandboxPrinter{}.Cells(info)
	if len(cells) != 4 || cells[0] != "vm1" || cells[1] != "img" || cells[3] != "2026-01-02 03:04:05" {
		t.Errorf("cells = %q", cells)
	}
	want := `[{"name":"vm1","status":"stopped","image":"img","created":"2026-01-02T03:04:05Z",` +
		`"updated":"2026-01-02T03:04:05Z","labels":{"k":"v"}}]`
	if got := marshal(t, SandboxPrinter{}.JSON([]sandbox.Info{info})); got != want {
		t.Errorf("JSON = %s, want %s", got, want)
	}
	if got, want := cells[2], "\x1b[2mstopped\x1b[0m"; got != want {
		t.Errorf("status cell = %q, want %q", got, want)
	}
}

func TestSandboxPrinterZeroTimeAndUnknownStatus(t *testing.T) {
	info := sandbox.Info{Name: "vm", Image: "img", Status: msb.SandboxStatus("rebooting")}
	cells := SandboxPrinter{}.Cells(info)
	if got := cells[2]; got != "rebooting" {
		t.Errorf("unknown status cell = %q, want unchanged", got)
	}
	if got := cells[3]; got != "" {
		t.Errorf("zero created cell = %q, want empty", got)
	}
	want := `[{"name":"vm","status":"rebooting","image":"img","created":"0001-01-01T00:00:00Z",` +
		`"updated":"0001-01-01T00:00:00Z","labels":null}]`
	if got := marshal(t, SandboxPrinter{}.JSON([]sandbox.Info{info})); got != want {
		t.Errorf("JSON = %s, want %s", got, want)
	}
}

func TestStatusStyling(t *testing.T) {
	cases := []struct {
		status msb.SandboxStatus
		want   string
	}{
		{msb.SandboxStatusRunning, "\x1b[1;32mrunning\x1b[0m"},
		{msb.SandboxStatusStopped, "\x1b[2mstopped\x1b[0m"},
		{msb.SandboxStatusCreated, "\x1b[2mcreated\x1b[0m"},
		{msb.SandboxStatusStarting, "\x1b[1;33mstarting\x1b[0m"},
		{msb.SandboxStatusPaused, "\x1b[1;33mpaused\x1b[0m"},
		{msb.SandboxStatusDraining, "\x1b[1;33mdraining\x1b[0m"},
		{msb.SandboxStatusCrashed, "\x1b[1;31mcrashed\x1b[0m"},
		{msb.SandboxStatus("rebooting"), "rebooting"},
	}
	for _, tc := range cases {
		if got := styleStatus(tc.status); got != tc.want {
			t.Errorf("styleStatus(%q) = %q, want %q", tc.status, got, tc.want)
		}
	}
}

func TestImagePrinterTruncatesDigestInCellsOnly(t *testing.T) {
	full := "sha256:c9b7a85bcbd83f0eab313d091efe933c1608e952a082def11eb038841cb66375"
	size := int64(1024 * 1024 * 1024)
	created := time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC)
	info := image.Info{Reference: "ref", Digest: full, SizeBytes: &size, CreatedAt: created}
	cells := ImagePrinter{}.Cells(info)
	if !slices.Equal(cells, []string{"ref", "sha256:c9b7a85bcbd8", "1 GiB", "2026-08-17 10:42:36"}) {
		t.Errorf("cells = %q", cells)
	}
	want := `[{"reference":"ref","digest":"` + full + `","size":"1 GiB","created":"2026-08-17 10:42:36"}]`
	if got := marshal(t, ImagePrinter{}.JSON([]image.Info{info})); got != want {
		t.Errorf("JSON = %s, want %s", got, want)
	}
}

func TestImagePrinterUnknownAndZeroValues(t *testing.T) {
	zero := int64(0)
	negative := int64(-5)
	tests := []struct {
		name string
		size *int64
		want string
	}{
		{"nil", nil, "unknown"},
		{"negative", &negative, "unknown"},
		{"zero", &zero, "0 B"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info := image.Info{Reference: "ref", SizeBytes: tt.size}
			cells := ImagePrinter{}.Cells(info)
			if cells[2] != tt.want || cells[3] != "" {
				t.Errorf("cells = %q, want size %q and empty created", cells, tt.want)
			}
			got := marshal(t, ImagePrinter{}.JSON([]image.Info{info}))
			want := `[{"reference":"ref","digest":"","size":"` + tt.want + `","created":""}]`
			if got != want {
				t.Errorf("JSON = %s, want %s", got, want)
			}
		})
	}
}

func TestFormatImageSize(t *testing.T) {
	tests := []struct {
		name string
		in   *int64
		want string
	}{
		{"nil", nil, "unknown"},
		{"negative", int64Ptr(-1), "unknown"},
		{"zero", int64Ptr(0), "0 B"},
		{"bytes", int64Ptr(512), "512 B"},
		{"kib", int64Ptr(1024), "1 KiB"},
		{"gib", int64Ptr(2 * 1024 * 1024 * 1024), "2 GiB"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatImageSize(tt.in); got != tt.want {
				t.Errorf("formatImageSize(%v) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestTruncateDigestKeepsShortDigest(t *testing.T) {
	if got := truncateDigest("sha256:abc"); got != "sha256:abc" {
		t.Errorf("truncateDigest(short) = %q, want unchanged", got)
	}
}

func TestVolumePrinterCellsAndJSON(t *testing.T) {
	quota := uint32(2)
	created := time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC)
	info := volume.VolumeInfo{Name: "vol", Kind: "directory", QuotaMiB: &quota, CreatedAt: created}
	cells := VolumePrinter{}.Cells(info)
	if !slices.Equal(cells, []string{"vol", "directory", volumeSize("directory", &quota, nil), "2026-08-17 10:42:36"}) {
		t.Errorf("cells = %q", cells)
	}
	got := marshal(t, VolumePrinter{}.JSON([]volume.VolumeInfo{info}))
	want := `[{"name":"vol","kind":"directory","size":"` + cells[2] + `","created":"2026-08-17 10:42:36"}]`
	if got != want {
		t.Errorf("JSON = %s, want %s", got, want)
	}
}

func TestVolumePrinterZeroTimeRendersDash(t *testing.T) {
	info := volume.VolumeInfo{Name: "vol", Kind: "directory"}
	cells := VolumePrinter{}.Cells(info)
	if cells[3] != "-" {
		t.Errorf("zero created cell = %q, want -", cells[3])
	}
	want := `[{"name":"vol","kind":"directory","size":"-","created":"-"}]`
	if got := marshal(t, VolumePrinter{}.JSON([]volume.VolumeInfo{info})); got != want {
		t.Errorf("JSON = %s, want %s", got, want)
	}
}

func TestVolumeSize(t *testing.T) {
	quota := uint32(1)
	capacity := uint64(2048)
	tests := []struct {
		name     string
		kind     string
		quota    *uint32
		capacity *uint64
		wantDash bool
	}{
		{"disk with capacity", "disk", nil, &capacity, false},
		{"disk without capacity", "disk", &quota, nil, true},
		{"directory with quota", "directory", &quota, nil, false},
		{"directory without quota", "directory", nil, &capacity, true},
	}
	for _, tt := range tests {
		got := volumeSize(tt.kind, tt.quota, tt.capacity)
		if (got == "-") != tt.wantDash {
			t.Errorf("%s: volumeSize = %q, wantDash %v", tt.name, got, tt.wantDash)
		}
	}
}

func int64Ptr(n int64) *int64 { return new(n) }
