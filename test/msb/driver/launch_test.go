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
