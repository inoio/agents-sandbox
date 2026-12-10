package driver

import (
	"errors"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

// sessionReapGrace bounds how long a signal teardown waits for the sessions it
// killed to be reaped before the test binary exits; the run lock escalates to
// SIGKILL after 10s, so a shifted grace still ends the wait inside that window. A
// longer grace fails no test, and a shorter or zero one only abandons a session
// sooner (it is still closed and does not outlive the binary). The test that
// pins the value reads it through closeGraceDeadline's first argument.
//
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="a teardown ceiling inside the run lock's SIGKILL grace, not a contract; any shifted grace still ends the wait inside the 10s window, and the division mutant yields 5*1s, which an untyped 5 does not make integral"
const sessionReapGrace = 5 * time.Second

// closeGraceDeadline is the deadline closeLiveSessions works to, separate from
// computing it so every mutant on the duration above re-expresses it.
func closeGraceDeadline(grace time.Duration) time.Time {
	return time.Now().Add(grace)
}

// liveSessions tracks the launcher sessions a suite started but whose child has
// not been reaped. A pty session leads its own process group (pty.StartWithSize
// calls Setsid), so the msb run lock's process-group termination cannot reach it.
// Reaping here keeps a terminated suite from leaving a launcher alive behind a
// released lock. It says nothing about the launcher's VM, which runs as a
// detached job and outlives the launcher until its idle timeout.
//
// rehearseDone is closed (never used for its value) by the signal teardown while
// it holds mu; a non-nil value means a teardown has begun.
var liveSessions struct {
	mu           sync.Mutex
	sessions     map[*Session]struct{}
	rehearseOnce sync.Once
	rehearseDone chan struct{}
}

// errSessionStartRefused reports that a session was started after the signal teardown
// began, so it was not registered and its caller must not use it. The caller kills
// the child, and the registry lock makes its reap finish before the re-raise:
// closeLiveSessions holds mu until it is done, so a waiter either reaped behind
// it or is refused.
var errSessionStartRefused = errors.New(
	"start refused: the session reaper is tearing the suite down for a received signal",
)

func trackSession(session *Session) error {
	liveSessions.mu.Lock()
	if liveSessions.rehearseDone != nil {
		liveSessions.mu.Unlock()
		return errSessionStartRefused
	}
	if liveSessions.sessions == nil {
		liveSessions.sessions = make(map[*Session]struct{})
	}
	liveSessions.sessions[session] = struct{}{}
	liveSessions.mu.Unlock()
	liveSessions.rehearseOnce.Do(installSessionReaper)
	return nil
}

func untrackSession(session *Session) {
	liveSessions.mu.Lock()
	delete(liveSessions.sessions, session)
	liveSessions.mu.Unlock()
}

// reRaiseFallbackGrace bounds how long a re-raise is given to end the process
// before the teardown exits with the conventional status in its place.
// signal.Reset restores the disposing thread's disposition, and for SIGHUP and
// SIGINT a thread can carry an inherited ignore — a non-Go library such as a
// service manager can leave it — so the re-raise is then discarded and the teardown
// would continue into a suite whose later starts are all refused.
var reRaiseFallbackGrace = 250 * time.Millisecond //testenv:allow the fallback is a wall-clock wait for a delivered signal

// installSessionReaper stops every live session when the test binary is told to
// terminate, then re-raises the signal so the binary dies from it, keeping the
// exit status the caller's run lock expects.
func installSessionReaper() {
	// A buffered channel holds one pending signal; os/signal sends each
	// subscribed signal once per delivery, so no buffer size stays load-bearing.
	//
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="a buffered channel holding one pending signal; os/signal sends a signal once per delivery"
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		received := <-signals
		closeLiveSessions(sessionReapGrace)
		// signal.Notify only delivers the signals registered above, so the
		// channel can carry nothing but a syscall.Signal; the type check only
		// satisfies the assertion's compiler.
		//
		// gomutants:disable-next-line BRANCH_IF reason="signal.Notify delivers only the three registered syscall signals, so ok is always true"
		receivedSignal, ok := received.(syscall.Signal)
		if !ok {
			os.Exit(1)
		}
		signal.Reset(receivedSignal)
		if err := syscall.Kill(
			os.Getpid(),
			receivedSignal,
		); err != nil { //testenv:allow re-raises the signal so the process dies from it
			os.Exit(128 + int(receivedSignal))
		}
		// The reset disposition terminates the process, but delivery is
		// asynchronous: wait out a delivery that does not arrive (an inherited
		// ignored disposition survives the reset), then exit with the conventional
		// status instead of letting the suite continue past its teardown.
		time.Sleep(
			reRaiseFallbackGrace,
		) //testenv:allow the bounded fallback window after a re-raise an inherited ignored disposition may discard
		os.Exit(128 + int(receivedSignal))
	}()
}

// closeLiveSessions stops every tracked session and waits, up to grace, for each
// child to be reaped, refusing any start that arrives meanwhile. It marks the
// teardown and copies the registry under mu, then releases it before closing and
// waiting: a child reaped meanwhile must be able to untrack and publish its
// completion, or the wait could never end early and every teardown would burn the
// whole grace. A start that registered before the copy is in the snapshot; one
// that registers after finds the marker set and is refused by trackSession, and
// its caller kills and reaps it. The process is about to die, so the marker is
// never cleared.
func closeLiveSessions(grace time.Duration) {
	liveSessions.mu.Lock()
	if liveSessions.rehearseDone == nil {
		liveSessions.rehearseDone = make(chan struct{})
	}
	sessions := trackedSessions()
	liveSessions.mu.Unlock()

	stopAndAwait(sessions, grace)
}

// trackedSessions snapshots the registry; the caller holds mu.
func trackedSessions() []*Session {
	sessions := make([]*Session, 0, len(liveSessions.sessions))
	for session := range liveSessions.sessions {
		sessions = append(sessions, session)
	}
	return sessions
}

// stopAndAwait closes each session and waits, up to the shared grace deadline, for
// each child to be reaped. A session whose wait runs past the deadline is
// abandoned so the re-raise is not delayed; its own reader still reaps the child.
func stopAndAwait(sessions []*Session, grace time.Duration) {
	for _, session := range sessions {
		session.Close()
	}
	graceDeadline := closeGraceDeadline(grace)
	for _, session := range sessions {
		awaitCompletion(session, graceDeadline)
	}
}

// awaitCompletion reports whether a session's child is reaped by graceDeadline;
// the teardown waits through it. The default is the bounded reaped check; a test
// may replace it with a version that marks the moment the wait ran.
var awaitCompletion = func(session *Session, graceDeadline time.Time) bool {
	return session.ExitedWithin(time.Until(graceDeadline))
}
