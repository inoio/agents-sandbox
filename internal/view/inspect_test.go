package view

import (
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/humanize"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func valueAfterPrefix(lines []string, prefix string) string {
	for _, line := range lines {
		if value, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func TestPrintKeyValuesAlignsToWidestKey(t *testing.T) {
	ui := &termiotest.Mock{}
	printKeyValues(ui, [][2]string{
		{"a", "1"},
		{"longer", "2"},
	})
	want := []string{"a:      1", "longer:  2"}
	if len(ui.OutCalls) != len(want) {
		t.Fatalf("OutCalls = %#v, want %#v", ui.OutCalls, want)
	}
	for i := range want {
		if ui.OutCalls[i] != want[i] {
			t.Errorf("OutCalls[%d] = %q, want %q", i, ui.OutCalls[i], want[i])
		}
	}
}

func TestMibStringPinsMebibyteFactor(t *testing.T) {
	if got, want := mibString(1), humanize.FormatBytes(1024*1024); got != want {
		t.Errorf("mibString(1) = %q, want %q", got, want)
	}
	if got := mibString(2); got != humanize.FormatBytes(2*1024*1024) {
		t.Errorf("mibString(2) = %q, want %q", got, humanize.FormatBytes(2*1024*1024))
	}
	if got := mibString(1023); got != "1023 MiB" {
		t.Errorf("mibString(1023) = %q, want %q", got, "1023 MiB")
	}
}

func TestJoinOrDash(t *testing.T) {
	if got := joinOrDash(nil); got != "-" {
		t.Errorf("joinOrDash(nil) = %q, want %q", got, "-")
	}
	if got := joinOrDash([]string{"a", "b"}); got != "a, b" {
		t.Errorf("joinOrDash([a b]) = %q, want %q", got, "a, b")
	}
}

func TestNonNilStringsReturnsInput(t *testing.T) {
	got := nonNilStrings([]string{"a", "b"})
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("nonNilStrings([a b]) = %v, want [a b]", got)
	}
	if nonNilStrings(nil) == nil {
		t.Error("nonNilStrings(nil) = nil, want an empty non-nil slice")
	}
}

func TestJoinLabelsSortsAndFallsBack(t *testing.T) {
	if got := joinLabels(nil); got != "-" {
		t.Errorf("joinLabels(nil) = %q, want -", got)
	}
	if got := joinLabels(map[string]string{}); got != "-" {
		t.Errorf("joinLabels(empty) = %q, want -", got)
	}
	if got, want := joinLabels(map[string]string{"b": "2", "a": "1"}), "a=1, b=2"; got != want {
		t.Errorf("joinLabels = %q, want %q", got, want)
	}
}

func TestRenderVolumeInspect(t *testing.T) {
	ui := &termiotest.Mock{}
	quota := uint32(10)
	capacity := uint64(20 * 1024 * 1024 * 1024)
	format := "raw"
	fstype := "ext4"
	RenderVolumeInspect(ui, volume.VolumeDetail{
		Name: "vol", Kind: "disk", Path: "/path", QuotaMiB: &quota, UsedBytes: 1024,
		CapacityBytes: &capacity, DiskFormat: &format, DiskFstype: &fstype,
		Labels:    map[string]string{"b": "2", "a": "1"},
		CreatedAt: time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC),
	})
	want := []string{
		"name:        vol",
		"kind:        disk",
		"path:        /path",
		"quota:       10 MiB",
		"used:        1 KiB",
		"capacity:    20 GiB",
		"disk format:  raw",
		"disk fstype:  ext4",
		"labels:      a=1, b=2",
		"created:     2026-08-17 10:42:36",
	}
	if strings.Join(ui.OutCalls, "\n") != strings.Join(want, "\n") {
		t.Errorf("RenderVolumeInspect rows =\n%q\nwant\n%q", ui.OutCalls, want)
	}
}

func TestRenderVolumeInspectOptionalFieldsAndZeroTime(t *testing.T) {
	ui := &termiotest.Mock{}
	RenderVolumeInspect(ui, volume.VolumeDetail{Name: "vol", Kind: "directory"})
	for _, prefixWant := range [][2]string{
		{"quota:", "quota:         -"},
		{"capacity:", "capacity:      -"},
		{"disk format:", "disk format:   -"},
		{"disk fstype:", "disk fstype:   -"},
		{"labels:", "labels:        -"},
		{"created:", "created:       -"},
	} {
		if got := valueAfterPrefix(
			ui.OutCalls,
			prefixWant[0],
		); got != strings.TrimSpace(
			strings.TrimPrefix(prefixWant[1], prefixWant[0]),
		) {
			t.Errorf(
				"%s value = %q, want %q",
				prefixWant[0],
				got,
				strings.TrimSpace(strings.TrimPrefix(prefixWant[1], prefixWant[0])),
			)
		}
	}
}

func TestRenderImageInspectLayerSection(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		ui := &termiotest.Mock{}
		RenderImageInspect(ui, image.ImageDetail{Reference: "img"})
		for _, line := range ui.OutCalls {
			if strings.HasPrefix(line, "layers (") {
				t.Errorf("unexpected layer header for an empty layer list: %q", line)
			}
		}
		if got := valueAfterPrefix(ui.OutCalls, "size:"); got != "unknown" {
			t.Errorf("size value = %q, want unknown", got)
		}
		if got := valueAfterPrefix(ui.OutCalls, "created:"); got != "" {
			t.Errorf("created value = %q, want empty for zero time", got)
		}
	})
	t.Run("one layer", func(t *testing.T) {
		ui := &termiotest.Mock{}
		compressed := int64(2 * 1024 * 1024)
		erofs := int64(1024 * 1024)
		size := int64(2 * 1024 * 1024 * 1024)
		RenderImageInspect(ui, image.ImageDetail{
			Reference: "img", SizeBytes: &size,
			CreatedAt: time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC),
			Layers: []image.LayerInfo{{
				Position:            1,
				DiffID:              "sha256:diff",
				BlobDigest:          "sha256:blob",
				CompressedSizeBytes: &compressed,
				ErofsSizeBytes:      &erofs,
				MediaType:           "application/vnd.oci.image.layer.v1.tar",
			}},
		})
		joined := strings.Join(ui.OutCalls, "\n")
		if !strings.Contains(joined, "layers (1):") {
			t.Errorf("missing layer header: %q", joined)
		}
		want := "  1  sha256:diff  sha256:blob  2 MiB  erofs 1 MiB  application/vnd.oci.image.layer.v1.tar"
		if !strings.Contains(joined, want) {
			t.Errorf("missing exact layer row %q in:\n%s", want, joined)
		}
		if got := valueAfterPrefix(ui.OutCalls, "size:"); got != "2 GiB" {
			t.Errorf("size value = %q, want 2 GiB", got)
		}
		if got := valueAfterPrefix(ui.OutCalls, "created:"); got != "2026-08-17 10:42:36" {
			t.Errorf("created value = %q", got)
		}
	})
}

func TestRenderSandboxInspectMountsAndCPUs(t *testing.T) {
	t.Run("no mounts", func(t *testing.T) {
		ui := &termiotest.Mock{}
		RenderSandboxInspect(
			ui,
			sandbox.SandboxDetail{Name: "sb", Status: msb.SandboxStatusRunning, CPUs: 10, MaxCPUs: 11},
		)
		joined := strings.Join(ui.OutCalls, "\n")
		for _, line := range ui.OutCalls {
			if strings.HasPrefix(line, "mounts (") {
				t.Errorf("unexpected mount header for an empty mount list: %q", line)
			}
		}
		if got := valueAfterPrefix(ui.OutCalls, "cpus:"); got != "10" {
			t.Errorf("cpus value = %q, want %q; all:\n%s", got, "10", joined)
		}
		if got := valueAfterPrefix(ui.OutCalls, "max cpus:"); got != "11" {
			t.Errorf("max cpus value = %q, want %q; all:\n%s", got, "11", joined)
		}
		if got := valueAfterPrefix(ui.OutCalls, "status:"); got != "running" {
			t.Errorf("status value = %q, want plain running", got)
		}
		if got := valueAfterPrefix(ui.OutCalls, "created:"); got != "" {
			t.Errorf("created value = %q, want empty", got)
		}
	})
	t.Run("one read-only mount", func(t *testing.T) {
		ui := &termiotest.Mock{}
		RenderSandboxInspect(ui, sandbox.SandboxDetail{
			Name:   "sb",
			Mounts: []sandbox.MountDetail{{GuestPath: "/workspace", Kind: "bind", Source: "/host", Readonly: true}},
		})
		joined := strings.Join(ui.OutCalls, "\n")
		if !strings.Contains(joined, "mounts (1):") {
			t.Errorf("missing mount header: %q", joined)
		}
		if !strings.Contains(joined, "  /workspace  bind  /host  (read-only)") {
			t.Errorf("missing read-only mount row in:\n%s", joined)
		}
	})
}

func TestInspectJSONDTOs(t *testing.T) {
	quota := uint32(10)
	format := "raw"
	volumeJSON := NewVolumeInspectJSON(volume.VolumeDetail{
		Name: "vol", Kind: "disk", Path: "/path", QuotaMiB: &quota, UsedBytes: 1024,
		DiskFormat: &format, Labels: map[string]string{"k": "v"},
		CreatedAt: time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC),
	})
	wantVolume := `{"name":"vol","kind":"disk","path":"/path","quota":"10 MiB","used":"1 KiB",` +
		`"capacity":"-","disk_format":"raw","disk_fstype":"-","labels":{"k":"v"},"created":"2026-08-17 10:42:36"}`
	if got := marshal(t, volumeJSON); got != wantVolume {
		t.Errorf("volume JSON = %s, want %s", got, wantVolume)
	}

	volumeZero := NewVolumeInspectJSON(volume.VolumeDetail{Name: "vol"})
	if volumeZero.Created != "-" || volumeZero.Quota != "-" || volumeZero.Used != "0 B" {
		t.Errorf("zero volume JSON = %+v", volumeZero)
	}

	imageJSON := NewImageInspectJSON(image.ImageDetail{
		Reference: "img",
		Layers:    []image.LayerInfo{{Position: 1, DiffID: "d", BlobDigest: "b", MediaType: "m"}},
	})
	wantImage := `{"reference":"img","digest":"","architecture":"","os":"","size":"unknown","created":"",` +
		`"env":[],"cmd":[],"entrypoint":[],"working_dir":"","user":"","labels":null,"stop_signal":"",` +
		`"layers":[{"position":1,"diff_id":"d","blob_digest":"b","media_type":"m","compressed_size":"unknown","erofs_size":"unknown"}]}`
	if got := marshal(t, imageJSON); got != wantImage {
		t.Errorf("image JSON = %s, want %s", got, wantImage)
	}
	emptyImage := NewImageInspectJSON(image.ImageDetail{Reference: "img"})
	if got := marshal(t, emptyImage); !strings.Contains(got, `"layers":[]`) {
		t.Errorf("empty image layers JSON = %s, want []", got)
	}

	sandboxJSON := NewSandboxInspectJSON(sandbox.SandboxDetail{
		Name: "sb", ID: "id", Status: msb.SandboxStatusRunning, Image: "img", Backend: "local",
		CreatedAt: time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC),
		UpdatedAt: time.Date(2026, 8, 17, 11, 42, 36, 0, time.UTC),
		Labels:    map[string]string{"k": "v"},
		Mounts:    []sandbox.MountDetail{{GuestPath: "/w", Kind: "bind", Source: "/h", Readonly: true}},
		MemoryMiB: 1024, CPUs: 4, MaxMemoryMiB: 2048, MaxCPUs: 8,
	})
	wantSandbox := `{"name":"sb","id":"id","status":"running","image":"img","backend":"local",` +
		`"created":"2026-08-17 10:42:36","updated":"2026-08-17 11:42:36","labels":{"k":"v"},` +
		`"mounts":[{"guest_path":"/w","kind":"bind","source":"/h","readonly":true}],` +
		`"memory":"1 GiB","cpus":4,"max_memory":"2 GiB","max_cpus":8}`
	if got := marshal(t, sandboxJSON); got != wantSandbox {
		t.Errorf("sandbox JSON = %s, want %s", got, wantSandbox)
	}
	emptySandbox := NewSandboxInspectJSON(sandbox.SandboxDetail{Name: "sb"})
	if got := marshal(t, emptySandbox); !strings.Contains(got, `"mounts":[]`) {
		t.Errorf("empty sandbox mounts JSON = %s, want []", got)
	}
}
