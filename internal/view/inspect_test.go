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

func assertLines(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("OutCalls = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("OutCalls[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestPrintKeyValuesAlignsToWidestKey pins the key/value alignment: the width
// must grow across all rows (a range break would stop at the first), and the
// width is taken from the row key.
func TestPrintKeyValuesAlignsToWidestKey(t *testing.T) {
	ui := &termiotest.Mock{}
	printKeyValues(ui, [][2]string{
		{"a", "1"},
		{"longer", "2"},
	})
	assertLines(t, ui.OutCalls, []string{"a:      1", "longer:  2"})
}

// TestMibStringPinsMebibyteFactor pins the 1024*1024 conversion.
func TestMibStringPinsMebibyteFactor(t *testing.T) {
	if got, want := mibString(1), humanize.FormatBytes(1024*1024); got != want {
		t.Errorf("mibString(1) = %q, want %q", got, want)
	}
	if got := mibString(2); got != humanize.FormatBytes(2*1024*1024) {
		t.Errorf("mibString(2) = %q, want %q", got, humanize.FormatBytes(2*1024*1024))
	}
	// 1023 lies just below the MiB/GiB boundary, so a 1024->1025 factor changes
	// the rendered value.
	if got := mibString(1023); got != "1023 MiB" {
		t.Errorf("mibString(1023) = %q, want %q", got, "1023 MiB")
	}
}

// TestJoinLabels pins the stable sorted rendering and the "-" fallback.
func TestJoinLabels(t *testing.T) {
	if got := joinLabels(nil); got != "-" {
		t.Errorf("joinLabels(nil) = %q, want %q", got, "-")
	}
	if got := joinLabels(map[string]string{}); got != "-" {
		t.Errorf("joinLabels(empty) = %q, want %q", got, "-")
	}
	if got := joinLabels(map[string]string{"b": "2", "a": "1"}); got != "a=1, b=2" {
		t.Errorf("joinLabels = %q, want sorted %q", got, "a=1, b=2")
	}
}

// TestJoinOrDash pins both branches: an empty slice renders "-", a non-empty
// slice joins with ", ".
func TestJoinOrDash(t *testing.T) {
	if got := joinOrDash(nil); got != "-" {
		t.Errorf("joinOrDash(nil) = %q, want %q", got, "-")
	}
	if got := joinOrDash([]string{"a", "b"}); got != "a, b" {
		t.Errorf("joinOrDash([a b]) = %q, want %q", got, "a, b")
	}
}

// TestNonNilStringsReturnsInput pins that a non-nil slice is returned unchanged,
// not zeroed, and nil becomes an empty non-nil slice.
func TestNonNilStringsReturnsInput(t *testing.T) {
	got := nonNilStrings([]string{"a", "b"})
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("nonNilStrings([a b]) = %v, want [a b]", got)
	}
	if nonNilStrings(nil) == nil {
		t.Error("nonNilStrings(nil) = nil, want an empty non-nil slice")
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
	assertLines(t, ui.OutCalls, []string{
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
	})
}

func TestRenderVolumeInspectNilOptionalValues(t *testing.T) {
	ui := &termiotest.Mock{}
	RenderVolumeInspect(ui, volume.VolumeDetail{Name: "vol", Kind: "dir"})
	assertLines(t, ui.OutCalls, []string{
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
	})
}

func TestRenderImageInspectRows(t *testing.T) {
	ui := &termiotest.Mock{}
	RenderImageInspect(ui, image.ImageDetail{
		Reference:    "ref",
		Digest:       "sha256:abc",
		Architecture: "arm64",
		OS:           "linux",
		SizeBytes:    int64Ptr(2 * 1024 * 1024 * 1024),
		CreatedAt:    time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC),
		WorkingDir:   "/workspace",
		User:         "dev",
		StopSignal:   "SIGTERM",
		Env:          []string{"A=1", "B=2"},
		Cmd:          []string{"run"},
		Labels:       map[string]string{"k": "v"},
	})
	assertLines(t, ui.OutCalls, []string{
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
	})
}

// TestRenderImageInspectLayerSection pins that the layer header and rows appear
// for a non-empty layer list and are absent for an empty one.
func TestRenderImageInspectLayerSection(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		ui := &termiotest.Mock{}
		RenderImageInspect(ui, image.ImageDetail{Reference: "img"})
		for _, line := range ui.OutCalls {
			if strings.HasPrefix(line, "layers (") {
				t.Errorf("unexpected layer header for an empty layer list: %q", line)
			}
		}
	})
	t.Run("one layer", func(t *testing.T) {
		ui := &termiotest.Mock{}
		RenderImageInspect(ui, image.ImageDetail{Reference: "img", Layers: []image.LayerInfo{{
			Position:            1,
			DiffID:              "sha256:diff",
			BlobDigest:          "sha256:blob",
			CompressedSizeBytes: int64Ptr(2 * 1024 * 1024),
			ErofsSizeBytes:      int64Ptr(1024 * 1024),
			MediaType:           "application/vnd.oci.image.layer.v1.tar",
		}}})
		joined := strings.Join(ui.OutCalls, "\n")
		if !strings.Contains(joined, "layers (1):") {
			t.Errorf("missing layer header: %q", joined)
		}
		want := "  1  sha256:diff  sha256:blob  2 MiB  erofs 1 MiB  application/vnd.oci.image.layer.v1.tar"
		if !strings.Contains(joined, want) {
			t.Errorf("missing exact layer row %q in:\n%s", want, joined)
		}
	})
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
	assertLines(t, ui.OutCalls, []string{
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
	})
}

// TestRenderSandboxInspectMountsAndCPUs pins the mount section's presence gating,
// the read-only marker, and the decimal CPU rendering.
func TestRenderSandboxInspectMountsAndCPUs(t *testing.T) {
	t.Run("no mounts", func(t *testing.T) {
		ui := &termiotest.Mock{}
		RenderSandboxInspect(ui, sandbox.SandboxDetail{Name: "sb", CPUs: 10, MaxCPUs: 11})
		for _, line := range ui.OutCalls {
			if strings.HasPrefix(line, "mounts (") {
				t.Errorf("unexpected mount header for an empty mount list: %q", line)
			}
		}
		joined := strings.Join(ui.OutCalls, "\n")
		if !strings.Contains(joined, "cpus:       10") || !strings.Contains(joined, "max cpus:   11") {
			t.Errorf("expected decimal CPU values in:\n%s", joined)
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
	got := marshal(t, NewImageInspectJSON(image.ImageDetail{
		Reference:    "ref",
		Digest:       "sha256:abc",
		Architecture: "arm64",
		OS:           "linux",
		SizeBytes:    int64Ptr(2 * 1024 * 1024 * 1024),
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
			CompressedSizeBytes: int64Ptr(2 * 1024 * 1024),
			ErofsSizeBytes:      int64Ptr(1024 * 1024),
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
