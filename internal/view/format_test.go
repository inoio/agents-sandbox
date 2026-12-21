package view

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
)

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

func int64Ptr(n int64) *int64 { return new(n) }
