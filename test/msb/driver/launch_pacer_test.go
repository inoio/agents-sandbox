package driver

import (
	"path/filepath"
	"testing"
	"time"
)

type recordingLaunchTB struct {
	cleanups   []func()
	fatalCalls int
}

func (*recordingLaunchTB) Helper()                   {}
func (*recordingLaunchTB) Logf(string, ...any)       {}
func (*recordingLaunchTB) Skipf(string, ...any)      {}
func (tb *recordingLaunchTB) Cleanup(cleanup func()) { tb.cleanups = append(tb.cleanups, cleanup) }
func (tb *recordingLaunchTB) Fatalf(string, ...any) {
	tb.fatalCalls++
	panic(launchFatal{})
}

type launchFatal struct{}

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

func TestTryLaunchReturnsStartError(t *testing.T) {
	missingBinary := filepath.Join(t.TempDir(), "missing-launcher")
	session, err := TryLaunch("", nil, missingBinary)
	if session != nil || err == nil {
		t.Errorf("TryLaunch = %v, %v; want a nil session and start error", session, err)
	}
}

func TestMustLaunchFatalsWhenTheLauncherCannotStart(t *testing.T) {
	tb := &recordingLaunchTB{}
	missingBinary := filepath.Join(t.TempDir(), "missing-launcher")
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		MustLaunch(tb, "", nil, missingBinary)
	}()

	if _, ok := recovered.(launchFatal); !ok || tb.fatalCalls != 1 {
		t.Errorf("MustLaunch panic = %v, Fatalf calls = %d; want one fatal call", recovered, tb.fatalCalls)
	}
	if len(tb.cleanups) != 0 {
		t.Errorf("failed launch registered %d session cleanups, want none", len(tb.cleanups))
	}
}

func TestMustLaunchRegistersSessionCleanup(t *testing.T) {
	SpaceLaunches(0)
	t.Cleanup(func() { SpaceLaunches(0) })
	tb := &recordingLaunchTB{}
	session := MustLaunch(tb, "", nil, "/bin/sh", "-c", "sleep 30")
	if session == nil {
		t.Fatal("MustLaunch returned a nil session")
	}
	t.Cleanup(session.Close)
	if len(tb.cleanups) != 1 {
		t.Fatalf("session cleanups = %d, want one", len(tb.cleanups))
	}

	tb.cleanups[0]()
	if _, err := session.WaitExit(5 * time.Second); err != nil {
		t.Errorf("registered cleanup did not stop the launcher: %v", err)
	}
}

func TestTryLaunchSharesLaunchPacing(t *testing.T) {
	const spacing = 50 * time.Millisecond
	SpaceLaunches(spacing)
	t.Cleanup(func() { SpaceLaunches(0) })

	started := time.Now()
	first := MustLaunch(t, "", nil, "/bin/sh", "-c", "exit 0")
	if _, err := first.WaitExit(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	second, err := TryLaunch("", nil, "/bin/sh", "-c", "exit 0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(second.Close)
	if _, err := second.WaitExit(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed < spacing {
		t.Errorf("MustLaunch followed by TryLaunch took %s, want at least %s", elapsed, spacing)
	}
}
