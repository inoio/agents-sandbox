package pressure

import (
	"reflect"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
)

// TestParseDiskUsageReadsTheLimitedMounts pins the parse of the helper's
// "size used available path" lines: the root, the /workspace budget and /tmp,
// keyed by kind, and nothing else (an unlisted mount is dropped).
func TestParseDiskUsageReadsTheLimitedMounts(t *testing.T) {
	output := "961432 60 944988 /\n" +
		"131072 102400 28672 /workspace\n" +
		"65536 65536 0 /tmp\n" +
		"10240 0 10240 /dev\n"
	//nolint:exhaustive // ParseDiskUsage returns only the three disk kinds.
	want := map[Kind]DiskUsage{
		KindRootDisk:       {SizeKiB: 961432, UsedKiB: 60, AvailKiB: 944988},
		KindWorkspaceQuota: {SizeKiB: 131072, UsedKiB: 102400, AvailKiB: 28672},
		KindTmp:            {SizeKiB: 65536, UsedKiB: 65536, AvailKiB: 0},
	}
	got := ParseDiskUsage(output)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("ParseDiskUsage = %+v, want %+v (-want +got):\n%s", got, want, diff)
	}
}

// TestParseDiskUsageDropsOnlyMalformedLines pins that a line that does not
// parse (too few fields, a non-number in any KiB column) costs only its own
// mount, wherever it stands, and that missing mounts are simply absent.
func TestParseDiskUsageDropsOnlyMalformedLines(t *testing.T) {
	output := "\n" +
		"65536 0 65536\n" +
		"961432 60 944988 /\n" +
		"131072 lots 28672 /workspace\n" +
		"big 1 28672 /workspace\n" +
		"131072 1 free /workspace\n" +
		"65536 65536 0 /tmp extra\n"
	got := ParseDiskUsage(output)
	if len(got) != 1 || got[KindRootDisk] != (DiskUsage{SizeKiB: 961432, UsedKiB: 60, AvailKiB: 944988}) {
		t.Errorf("ParseDiskUsage = %+v, want only the root disk", got)
	}
	if got := ParseDiskUsage(""); len(got) != 0 {
		t.Errorf("ParseDiskUsage(\"\") = %+v, want no mounts", got)
	}
}

// TestDiskProbeCommand pins the probe: the bundled guest helper's disk verb, by
// absolute path, for exactly the three limited mounts.
func TestDiskProbeCommand(t *testing.T) {
	command, args := DiskProbeCommand()
	wantArgs := []string{"disk", "/", "/workspace", "/tmp"}
	if command != guest.HelperPath || !reflect.DeepEqual(args, wantArgs) {
		t.Errorf("DiskProbeCommand = %q %q, want %s %q", command, args, guest.HelperPath, wantArgs)
	}
}

// TestDiskThreshold pins the size-adaptive threshold: a mount trips when its
// free space drops below min(15 % of its size, 2 GiB) and re-arms only once
// free space is back above twice that. A 2 GiB /tmp trips at 85 % used, a
// 64 GiB root at 2 GiB free; an unknown size never trips or re-arms.
func TestDiskThreshold(t *testing.T) {
	const (
		twoGiBKiB    = 2 * 1024 * 1024
		sixtyFourGiB = 64 * 1024 * 1024
		smallTrip    = twoGiBKiB * 15 / 100 // 314572 KiB
	)
	tests := []struct {
		name          string
		usage         DiskUsage
		wantTripped   bool
		wantRecovered bool
	}{
		{
			name:        "small mount just below its trip level",
			usage:       DiskUsage{SizeKiB: twoGiBKiB, AvailKiB: smallTrip - 1},
			wantTripped: true,
		},
		{name: "small mount at its trip level", usage: DiskUsage{SizeKiB: twoGiBKiB, AvailKiB: smallTrip}},
		{name: "small mount at twice its trip level", usage: DiskUsage{SizeKiB: twoGiBKiB, AvailKiB: 2 * smallTrip}},
		{
			name:          "small mount above twice its trip level",
			usage:         DiskUsage{SizeKiB: twoGiBKiB, AvailKiB: 2*smallTrip + 1},
			wantRecovered: true,
		},
		{
			name:        "large mount just below 2 GiB free",
			usage:       DiskUsage{SizeKiB: sixtyFourGiB, AvailKiB: twoGiBKiB - 1},
			wantTripped: true,
		},
		{name: "large mount at 2 GiB free", usage: DiskUsage{SizeKiB: sixtyFourGiB, AvailKiB: twoGiBKiB}},
		{
			name:          "large mount above 4 GiB free",
			usage:         DiskUsage{SizeKiB: sixtyFourGiB, AvailKiB: 2*twoGiBKiB + 1},
			wantRecovered: true,
		},
		{name: "unknown size", usage: DiskUsage{SizeKiB: 0, AvailKiB: 0}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := DiskTripped(tc.usage); got != tc.wantTripped {
				t.Errorf("DiskTripped(%+v) = %v, want %v", tc.usage, got, tc.wantTripped)
			}
			if got := DiskRecovered(tc.usage); got != tc.wantRecovered {
				t.Errorf("DiskRecovered(%+v) = %v, want %v", tc.usage, got, tc.wantRecovered)
			}
		})
	}
}
