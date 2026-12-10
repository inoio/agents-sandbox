package autogrow

import "testing"

// TestResolveCeiling pins the ceiling and the origin that produced it: an
// explicit maximum wins, otherwise the ceiling derives from the applied memory,
// and a non-zero boot maximum clamps either one.
func TestResolveCeiling(t *testing.T) {
	cases := []struct {
		name           string
		bootMaxMiB     uint32
		appliedMiB     uint32
		explicitMaxMiB uint32
		wantMiB        uint32
		wantSource     CeilingSource
	}{
		{
			name:           "derived is fifty percent above applied, rounded up to a whole GiB",
			bootMaxMiB:     32768,
			appliedMiB:     4096,
			explicitMaxMiB: 0,
			wantMiB:        6144,
			wantSource:     CeilingDerived,
		},
		{
			name:           "explicit maximum under the boot maximum wins",
			bootMaxMiB:     32768,
			appliedMiB:     4096,
			explicitMaxMiB: 5120,
			wantMiB:        5120,
			wantSource:     CeilingExplicit,
		},
		{
			name:           "explicit maximum above the boot maximum is clamped",
			bootMaxMiB:     32768,
			appliedMiB:     4096,
			explicitMaxMiB: 40960,
			wantMiB:        32768,
			wantSource:     CeilingBootMax,
		},
		{
			name:           "derived ceiling reaching the boot maximum reports the clamp",
			bootMaxMiB:     32768,
			appliedMiB:     32768,
			explicitMaxMiB: 0,
			wantMiB:        32768,
			wantSource:     CeilingBootMax,
		},
		{
			name:           "derived ceiling landing exactly on the boot maximum reports the clamp",
			bootMaxMiB:     3072,
			appliedMiB:     2048,
			explicitMaxMiB: 0,
			wantMiB:        3072,
			wantSource:     CeilingBootMax,
		},
		{
			name:           "explicit maximum landing exactly on the boot maximum reports the clamp",
			bootMaxMiB:     32768,
			appliedMiB:     4096,
			explicitMaxMiB: 32768,
			wantMiB:        32768,
			wantSource:     CeilingBootMax,
		},
		{
			name:           "unknown boot maximum never clamps",
			bootMaxMiB:     0,
			appliedMiB:     4096,
			explicitMaxMiB: 0,
			wantMiB:        6144,
			wantSource:     CeilingDerived,
		},
		{
			name:           "derived ceiling is a whole GiB",
			bootMaxMiB:     32768,
			appliedMiB:     3000,
			explicitMaxMiB: 0,
			wantMiB:        5120,
			wantSource:     CeilingDerived,
		},
		{
			name:           "a one-MiB boot maximum is still a clamp",
			bootMaxMiB:     1,
			appliedMiB:     4096,
			explicitMaxMiB: 8192,
			wantMiB:        1,
			wantSource:     CeilingBootMax,
		},
		{
			name:           "explicit maximum below applied is kept",
			bootMaxMiB:     32768,
			appliedMiB:     4096,
			explicitMaxMiB: 3072,
			wantMiB:        3072,
			wantSource:     CeilingExplicit,
		},
		{
			name:           "an odd MiB keeps its half before rounding to a whole GiB",
			bootMaxMiB:     16384,
			appliedMiB:     683,
			explicitMaxMiB: 0,
			wantMiB:        2048,
			wantSource:     CeilingDerived,
		},
		{
			name:           "a scaled value above uint32 saturates at a whole-GiB ceiling",
			bootMaxMiB:     0,
			appliedMiB:     ^uint32(0),
			explicitMaxMiB: 0,
			wantMiB:        (^uint32(0) / mibPerGiB) * mibPerGiB,
			wantSource:     CeilingDerived,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotMiB, gotSource := ResolveCeiling(c.bootMaxMiB, c.appliedMiB, c.explicitMaxMiB)
			if gotMiB != c.wantMiB || gotSource != c.wantSource {
				t.Errorf("ResolveCeiling(%d, %d, %d) = (%d, %q); want (%d, %q)",
					c.bootMaxMiB, c.appliedMiB, c.explicitMaxMiB, gotMiB, gotSource, c.wantMiB, c.wantSource)
			}
		})
	}
}

// TestStepMiB pins the 5 % step: rounded up to a whole MiB and never zero.
func TestStepMiB(t *testing.T) {
	cases := map[uint32]uint32{
		0:    1,
		4096: 205,
		1:    1,
		20:   1,
		21:   2,
	}
	for currentMiB, want := range cases {
		if got := StepMiB(currentMiB); got != want {
			t.Errorf("StepMiB(%d) = %d; want %d", currentMiB, got, want)
		}
	}
}
