package driver

import (
	"sync"
	"time"
)

// LaunchSpacing is the time a suite leaves between two launcher starts. VMs that
// start at the same moment contend for the runtime's database, and a start whose
// writes lose eight times in a row fails ("database is locked", #979). Spacing the
// launchers makes that rarer; it does not order the VM starts themselves. It is a
// workaround for superradcompany/microsandbox#2212.
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="a tuning value, not a contract; the spacing itself is tested with its own"
const LaunchSpacing = 500 * time.Millisecond

// launchPacer spaces the suite's launcher starts. Its zero value does not wait, so
// only a suite that starts real VMs pays for it.
type launchPacer struct {
	mu      sync.Mutex
	spacing time.Duration
	next    time.Time
}

var launches launchPacer

// SpaceLaunches makes MustLaunch leave at least spacing between two starts.
func SpaceLaunches(spacing time.Duration) {
	launches.mu.Lock()
	defer launches.mu.Unlock()
	launches.spacing = spacing
}

// MustLaunch starts a launcher under a pseudo-terminal after waiting for its
// turn. A start failure is fatal, and the session is registered for tb cleanup.
func MustLaunch(tb TB, dir string, env []string, argv ...string) *Session {
	// gomutants:disable-next-line STATEMENT_REMOVE reason="Helper only moves a failure's reported line"
	tb.Helper()
	session, err := TryLaunch(dir, env, argv...)
	if err != nil {
		tb.Fatalf("start %v under pty: %v", argv, err)
	}
	tb.Cleanup(session.Close)
	return session
}

// TryLaunch starts a launcher under a pseudo-terminal after waiting for its
// turn. The caller owns cleanup; a start failure is returned instead of fatal.
func TryLaunch(dir string, env []string, argv ...string) (*Session, error) {
	launches.mu.Lock()
	defer launches.mu.Unlock()
	//testenv:allow the pacing wait is the purpose; only an msb suite sets a spacing
	time.Sleep(launches.wait(time.Now()))
	session, err := StartUnderPTY(dir, env, argv)
	if err != nil {
		return nil, err
	}
	launches.started(time.Now())
	return session, nil
}

// wait is how long a start at now has to wait for its turn; the caller holds mu.
func (p *launchPacer) wait(now time.Time) time.Duration {
	return max(p.next.Sub(now), 0)
}

// started records a start; the caller holds mu.
func (p *launchPacer) started(now time.Time) {
	p.next = now.Add(p.spacing)
}
