package view

import (
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
)

func TestFormatTimestamp(t *testing.T) {
	if got := formatTimestamp(time.Time{}); got != "" {
		t.Errorf("formatTimestamp(zero) = %q, want empty", got)
	}
	zoned := time.Date(2026, 8, 17, 10, 42, 36, 0, time.FixedZone("UTC+2", 2*60*60))
	if got, want := formatTimestamp(zoned), "2026-08-17 10:42:36"; got != want {
		t.Errorf("formatTimestamp(zoned) = %q, want %q (time's own location)", got, want)
	}
}

func TestFormatVolumeTimestamp(t *testing.T) {
	if got := formatVolumeTimestamp(time.Time{}); got != "-" {
		t.Errorf("formatVolumeTimestamp(zero) = %q, want %q", got, "-")
	}
	tm := time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC)
	if got, want := formatVolumeTimestamp(tm), "2026-08-17 10:42:36"; got != want {
		t.Errorf("formatVolumeTimestamp() = %q, want %q", got, want)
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

func TestStyleStatus(t *testing.T) {
	cases := []struct {
		name   string
		status msb.SandboxStatus
		want   string
	}{
		{name: "running green bold", status: msb.SandboxStatusRunning, want: "\x1b[1;32mrunning\x1b[0m"},
		{name: "stopped dim", status: msb.SandboxStatusStopped, want: "\x1b[2mstopped\x1b[0m"},
		{name: "created dim", status: msb.SandboxStatusCreated, want: "\x1b[2mcreated\x1b[0m"},
		{name: "starting yellow bold", status: msb.SandboxStatusStarting, want: "\x1b[1;33mstarting\x1b[0m"},
		{name: "paused yellow bold", status: msb.SandboxStatusPaused, want: "\x1b[1;33mpaused\x1b[0m"},
		{name: "draining yellow bold", status: msb.SandboxStatusDraining, want: "\x1b[1;33mdraining\x1b[0m"},
		{name: "crashed red bold", status: msb.SandboxStatusCrashed, want: "\x1b[1;31mcrashed\x1b[0m"},
		{name: "unknown plain", status: msb.SandboxStatus("rebooting"), want: "rebooting"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := styleStatus(tc.status); got != tc.want {
				t.Errorf("styleStatus(%q) = %q, want %q", tc.status, got, tc.want)
			}
		})
	}
}

func int64Ptr(n int64) *int64 { return new(n) }
