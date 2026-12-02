package driver

import (
	"testing"
	"time"
)

func TestLaunchPacerSpacesStarts(t *testing.T) {
	const spacing = 500 * time.Millisecond
	started := time.Unix(1_700_000_000, 0)
	pacer := launchPacer{spacing: spacing}

	if got := pacer.wait(started); got != 0 {
		t.Errorf("the first start waits %s, want none", got)
	}
	pacer.started(started)
	for _, tc := range []struct{ after, want time.Duration }{
		{0, spacing},
		{spacing / 5, spacing - spacing/5},
		{spacing, 0},
		{time.Hour, 0},
	} {
		if got := pacer.wait(started.Add(tc.after)); got != tc.want {
			t.Errorf("a start %s after another waits %s, want %s", tc.after, got, tc.want)
		}
	}
}

func TestLaunchPacerWithoutSpacingDoesNotWait(t *testing.T) {
	var pacer launchPacer
	now := time.Unix(1_700_000_000, 0)
	pacer.started(now)
	if got := pacer.wait(now); got != 0 {
		t.Fatalf("wait = %s, want none", got)
	}
}

func TestMustLaunchWaitsItsTurn(t *testing.T) {
	SpaceLaunches(50 * time.Millisecond)
	t.Cleanup(func() { SpaceLaunches(0) })

	started := time.Now()
	for range 2 {
		if code, err := MustLaunch(
			t,
			"",
			nil,
			"/bin/sh",
			"-c",
			"exit 0",
		).WaitExit(5 * time.Second); err != nil ||
			code != 0 {
			t.Fatalf("launch exited %d (%v)", code, err)
		}
	}
	if elapsed := time.Since(started); elapsed < 50*time.Millisecond {
		t.Errorf("two launches took %s, want the spacing between them", elapsed)
	}
}
