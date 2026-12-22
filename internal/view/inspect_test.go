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

func hasRow(lines []string, prefix string) bool {
	for _, line := range lines {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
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

func TestRenderVolumeInspectNilOptionalValues(t *testing.T) {
	ui := &termiotest.Mock{}
	RenderVolumeInspect(ui, volume.VolumeDetail{Name: "vol", Kind: "dir"})
	want := []string{
		"name:        vol",
		"kind:        dir",
		"path:        ",
		"quota:       -",
		"used:        0 B",
		"capacity:    -",
		"disk format:  -",
		"disk fstype:  -",
		"labels:      -",
		"created:     -",
	}
	if strings.Join(ui.OutCalls, "\n") != strings.Join(want, "\n") {
		t.Errorf("RenderVolumeInspect rows = %#v, want %#v", ui.OutCalls, want)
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
		if !hasRow(ui.OutCalls, "created:") {
			t.Fatalf("missing created row in %#v", ui.OutCalls)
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
		if !hasRow(ui.OutCalls, "created:") {
			t.Fatalf("missing created row in %#v", ui.OutCalls)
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

func TestRenderVolumeInspectRowsAndAlignment(t *testing.T) {
	quota := uint32(10240)
	capacity := uint64(20 * 1024 * 1024 * 1024)
	diskFormat := "raw"
	diskFstype := "ext4"
	ui := &termiotest.Mock{}
	RenderVolumeInspect(ui, volume.VolumeDetail{
		Name:          "vol",
		Kind:          "disk",
		Path:          "/vol/path",
		QuotaMiB:      &quota,
		UsedBytes:     1024 * 1024 * 1024,
		CapacityBytes: &capacity,
		DiskFormat:    &diskFormat,
		DiskFstype:    &diskFstype,
		Labels:        map[string]string{"b": "2", "a": "1"},
		CreatedAt:     time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC),
	})
	want := []string{
		"name:        vol",
		"kind:        disk",
		"path:        /vol/path",
		"quota:       10 GiB",
		"used:        1 GiB",
		"capacity:    20 GiB",
		"disk format:  raw",
		"disk fstype:  ext4",
		"labels:      a=1, b=2",
		"created:     2026-08-17 10:42:36",
	}
	if strings.Join(ui.OutCalls, "\n") != strings.Join(want, "\n") {
		t.Errorf("OutCalls = %#v, want %#v", ui.OutCalls, want)
	}
}

func TestRenderImageInspectRows(t *testing.T) {
	ui := &termiotest.Mock{}
	size := int64(2 * 1024 * 1024 * 1024)
	RenderImageInspect(ui, image.ImageDetail{
		Reference:    "ref",
		Digest:       "sha256:abc",
		Architecture: "arm64",
		OS:           "linux",
		SizeBytes:    &size,
		CreatedAt:    time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC),
		WorkingDir:   "/workspace",
		User:         "dev",
		StopSignal:   "SIGTERM",
		Env:          []string{"A=1", "B=2"},
		Cmd:          []string{"run"},
		Labels:       map[string]string{"k": "v"},
	})
	want := []string{
		"reference:    ref",
		"digest:       sha256:abc",
		"architecture:  arm64",
		"os:           linux",
		"size:         2 GiB",
		"created:      2026-08-17 10:42:36",
		"working dir:  /workspace",
		"user:         dev",
		"stop signal:  SIGTERM",
		"env:          A=1, B=2",
		"cmd:          run",
		"entrypoint:   -",
		"labels:       k=v",
	}
	if strings.Join(ui.OutCalls, "\n") != strings.Join(want, "\n") {
		t.Errorf("OutCalls = %#v, want %#v", ui.OutCalls, want)
	}
}

func TestRenderSandboxInspectRows(t *testing.T) {
	ui := &termiotest.Mock{}
	RenderSandboxInspect(ui, sandbox.SandboxDetail{
		Name:         "sb",
		ID:           "sbx-1",
		Status:       msb.SandboxStatusRunning,
		Image:        "img",
		Backend:      "local",
		CreatedAt:    time.Date(2026, 8, 17, 10, 30, 0, 0, time.UTC),
		UpdatedAt:    time.Date(2026, 8, 17, 11, 0, 0, 0, time.UTC),
		MemoryMiB:    4096,
		CPUs:         4,
		MaxMemoryMiB: 8192,
		MaxCPUs:      8,
		Labels:       map[string]string{"project": "proj"},
	})
	want := []string{
		"name:       sb",
		"id:         sbx-1",
		"status:     running",
		"image:      img",
		"backend:    local",
		"created:    2026-08-17 10:30:00",
		"updated:    2026-08-17 11:00:00",
		"memory:     4 GiB",
		"cpus:       4",
		"max memory:  8 GiB",
		"max cpus:   8",
		"labels:     project=proj",
	}
	if strings.Join(ui.OutCalls, "\n") != strings.Join(want, "\n") {
		t.Errorf("OutCalls = %#v, want %#v", ui.OutCalls, want)
	}
}

func TestNewVolumeInspectJSON(t *testing.T) {
	quota := uint32(10240)
	capacity := uint64(20 * 1024 * 1024 * 1024)
	diskFormat := "raw"
	diskFstype := "ext4"
	got := NewVolumeInspectJSON(volume.VolumeDetail{
		Name:          "vol",
		Kind:          "disk",
		Path:          "/p",
		QuotaMiB:      &quota,
		UsedBytes:     1024,
		CapacityBytes: &capacity,
		DiskFormat:    &diskFormat,
		DiskFstype:    &diskFstype,
		Labels:        map[string]string{"k": "v"},
		CreatedAt:     time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC),
	})
	want := `{"name":"vol","kind":"disk","path":"/p","quota":"10 GiB","used":"1 KiB",` +
		`"capacity":"20 GiB","disk_format":"raw","disk_fstype":"ext4","labels":{"k":"v"},` +
		`"created":"2026-08-17 10:42:36"}`
	if got := marshal(t, got); got != want {
		t.Errorf("JSON = %s, want %s", got, want)
	}

	empty := marshal(t, NewVolumeInspectJSON(volume.VolumeDetail{Name: "vol"}))
	for _, want := range []string{
		`"quota":"-"`, `"used":"0 B"`, `"capacity":"-"`, `"disk_format":"-"`,
		`"disk_fstype":"-"`, `"labels":null`, `"created":"-"`,
	} {
		if !strings.Contains(empty, want) {
			t.Errorf("empty JSON missing %s: %s", want, empty)
		}
	}
}

func TestNewImageInspectJSON(t *testing.T) {
	size := int64(2 * 1024 * 1024 * 1024)
	compressed := int64(2 * 1024 * 1024)
	erofs := int64(1024 * 1024)
	got := marshal(t, NewImageInspectJSON(image.ImageDetail{
		Reference:    "ref",
		Digest:       "sha256:abc",
		Architecture: "arm64",
		OS:           "linux",
		SizeBytes:    &size,
		CreatedAt:    time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC),
		Env:          []string{"A=1"},
		Cmd:          []string{"run"},
		Entrypoint:   []string{"/entry"},
		WorkingDir:   "/workspace",
		User:         "dev",
		Labels:       map[string]string{"k": "v"},
		StopSignal:   "SIGTERM",
		Layers: []image.LayerInfo{{
			Position:            2,
			DiffID:              "sha256:diff",
			BlobDigest:          "sha256:blob",
			MediaType:           "application/vnd.oci.image.layer.v1.tar",
			CompressedSizeBytes: &compressed,
			ErofsSizeBytes:      &erofs,
		}},
	}))
	want := `{"reference":"ref","digest":"sha256:abc","architecture":"arm64","os":"linux",` +
		`"size":"2 GiB","created":"2026-08-17 10:42:36","env":["A=1"],"cmd":["run"],` +
		`"entrypoint":["/entry"],"working_dir":"/workspace","user":"dev","labels":{"k":"v"},` +
		`"stop_signal":"SIGTERM","layers":[{"position":2,"diff_id":"sha256:diff",` +
		`"blob_digest":"sha256:blob","media_type":"application/vnd.oci.image.layer.v1.tar",` +
		`"compressed_size":"2 MiB","erofs_size":"1 MiB"}]}`
	if got != want {
		t.Errorf("JSON = %s, want %s", got, want)
	}

	empty := marshal(t, NewImageInspectJSON(image.ImageDetail{Reference: "img"}))
	for _, want := range []string{
		`"env":[]`, `"cmd":[]`, `"entrypoint":[]`, `"labels":null`, `"layers":[]`,
	} {
		if !strings.Contains(empty, want) {
			t.Errorf("empty JSON missing %s: %s", want, empty)
		}
	}
}

func TestNewSandboxInspectJSON(t *testing.T) {
	got := marshal(t, NewSandboxInspectJSON(sandbox.SandboxDetail{
		Name:         "sb",
		ID:           "sbx-1",
		Status:       msb.SandboxStatusRunning,
		Image:        "img",
		Backend:      "local",
		CreatedAt:    time.Date(2026, 8, 17, 10, 30, 0, 0, time.UTC),
		UpdatedAt:    time.Date(2026, 8, 17, 11, 0, 0, 0, time.UTC),
		Labels:       map[string]string{"project": "proj"},
		Mounts:       []sandbox.MountDetail{{GuestPath: "/workspace", Kind: "bind", Source: "/host", Readonly: true}},
		MemoryMiB:    4096,
		CPUs:         4,
		MaxMemoryMiB: 8192,
		MaxCPUs:      8,
	}))
	want := `{"name":"sb","id":"sbx-1","status":"running","image":"img","backend":"local",` +
		`"created":"2026-08-17 10:30:00","updated":"2026-08-17 11:00:00",` +
		`"labels":{"project":"proj"},"mounts":[{"guest_path":"/workspace","kind":"bind",` +
		`"source":"/host","readonly":true}],"memory":"4 GiB","cpus":4,` +
		`"max_memory":"8 GiB","max_cpus":8}`
	if got != want {
		t.Errorf("JSON = %s, want %s", got, want)
	}

	empty := marshal(t, NewSandboxInspectJSON(sandbox.SandboxDetail{Name: "sb"}))
	for _, want := range []string{
		`"labels":null`, `"mounts":[]`, `"memory":"0 B"`, `"cpus":0`, `"max_memory":"0 B"`, `"max_cpus":0`,
	} {
		if !strings.Contains(empty, want) {
			t.Errorf("empty JSON missing %s: %s", want, empty)
		}
	}
}
