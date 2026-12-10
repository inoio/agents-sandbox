// Package autogrow grows a project VM's live memory target in small steps while
// a session runs, bounded by an auto-grow ceiling that never exceeds the VM's
// boot maximum. This file holds the policy arithmetic: the ceiling and its
// origin, and the size of one growth step.
package autogrow

import "math"

const mibPerGiB = 1024

// CeilingSource names where the auto-grow ceiling came from. The origin decides
// which config key a post-session offer must raise: a derived ceiling moves with
// the configured memory, while an explicit one is pinned.
type CeilingSource string

const (
	// CeilingDerived is the default ceiling: 50 % above the applied memory,
	// rounded up to a whole GiB.
	CeilingDerived CeilingSource = "derived"
	// CeilingExplicit is a configured memory-autogrow.max.
	CeilingExplicit CeilingSource = "explicit"
	// CeilingBootMax is reported when the result equals a non-zero boot maximum,
	// whichever origin produced the pre-clamp value. No live resize can exceed
	// it, so a growth that stops here cannot be lifted by a config write.
	CeilingBootMax CeilingSource = "boot-max"
)

// ResolveCeiling returns the auto-grow ceiling in MiB and its origin. A non-zero
// explicitMaxMiB wins; otherwise the ceiling derives from appliedMiB. A non-zero
// bootMaxMiB clamps the result, and a zero one means the maximum is unknown, so
// no clamp applies. The result is reported as CeilingBootMax when it reaches a
// non-zero boot maximum. On the derived path, a zero appliedMiB yields a zero
// ceiling (no growth); an explicit maximum still wins.
func ResolveCeiling(bootMaxMiB, appliedMiB, explicitMaxMiB uint32) (uint32, CeilingSource) {
	ceilingMiB := explicitMaxMiB
	source := CeilingExplicit
	if ceilingMiB == 0 {
		ceilingMiB = derivedCeilingMiB(appliedMiB)
		source = CeilingDerived
	}
	if bootMaxMiB > 0 && ceilingMiB >= bootMaxMiB {
		return bootMaxMiB, CeilingBootMax
	}
	return ceilingMiB, source
}

// StepMiB returns one growth step: 5 % of currentMiB rounded up to a whole MiB,
// and at least 1 MiB.
func StepMiB(currentMiB uint32) uint32 {
	stepMiB := (currentMiB + 19) / 20
	if stepMiB == 0 {
		return 1
	}
	return stepMiB
}

// derivedCeilingMiB computes 1.5 × appliedMiB rounded up to a whole GiB. It
// scales in wider arithmetic so an odd MiB keeps its half (683M × 1.5 = 1024.5M
// rounds up into the next GiB), and saturates at the largest whole-GiB ceiling
// when the scaled value cannot fit uint32.
func derivedCeilingMiB(appliedMiB uint32) uint32 {
	scaledMiB := (uint64(appliedMiB)*3 + 1) / 2
	roundedMiB := roundUpGiB(scaledMiB)
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="roundUpGiB always yields a multiple of 1024 while MaxUint32 is not, so equality is unreachable and > and >= agree"
	if roundedMiB > math.MaxUint32 {
		return math.MaxUint32 - math.MaxUint32%mibPerGiB
	}
	return uint32(roundedMiB)
}

// roundUpGiB rounds a MiB count up to the next whole GiB.
func roundUpGiB(mib uint64) uint64 {
	remainderMiB := mib % mibPerGiB
	if remainderMiB == 0 {
		return mib
	}
	return mib + (mibPerGiB - remainderMiB)
}
