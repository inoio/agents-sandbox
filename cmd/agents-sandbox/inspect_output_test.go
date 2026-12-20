package main

import (
	"testing"
	"time"
)

func TestFormatImageSize(t *testing.T) {
	tests := []struct {
		name string
		in   *int64
		want string
	}{
		{"nil", nil, "unknown"},
		{"negative", int64PtrCLI(-1), "unknown"},
		{"zero", int64PtrCLI(0), "0 B"},
		{"bytes", int64PtrCLI(512), "512 B"},
		{"kib", int64PtrCLI(1024), "1 KiB"},
		{"gib", int64PtrCLI(2 * 1024 * 1024 * 1024), "2 GiB"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatImageSize(tt.in); got != tt.want {
				t.Errorf("formatImageSize(%v) = %q, want %q", tt.in, got, tt.want)
			}
		})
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
