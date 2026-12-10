package driver

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

// sessionReapGrace bounds how long a signal teardown waits for the sessions it
// killed to be reaped before the test binary exits; the run lock escalates to
// SIGKILL after 10s, so every re-expressed value stays inside that window.
//
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="a teardown ceiling inside the run lock's SIGKILL grace, not a contract; every value is equivalent"
const sessionReapGrace = 5 * time.Second

// liveSessions tracks the sessions a suite started but has not closed. A pty
// session leads its own process group (pty.StartWithSize calls Setsid), so the
// msb run lock's process-group termination cannot reach it. Reaping here keeps a
// terminated suite from leaving a launcher and its VM alive behind a released
// lock.
var liveSessions struct {
	mu       sync.Mutex
	sessions map[*Session]struct{}
	once     sync.Once
}

func trackSession(session *Session) {
	liveSessions.mu.Lock()
	if liveSessions.sessions == nil {
		liveSessions.sessions = make(map[*Session]struct{})
	}
	liveSessions.sessions[session] = struct{}{}
	liveSessions.mu.Unlock()
	liveSessions.once.Do(installSessionReaper)
}

func untrackSession(session *Session) {
	liveSessions.mu.Lock()
	delete(liveSessions.sessions, session)
	liveSessions.mu.Unlock()
}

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
		// asynchronous: block here so an explicit exit cannot win the race and
		// change the status the caller sees.
		select {}
	}()
}

// closeLiveSessions stops every tracked session and waits, up to grace, for each
// child to be reaped. A session whose wait runs past the grace is abandoned so
// the re-raise is not delayed; its own reader still reaps the child when it exits.
func closeLiveSessions(grace time.Duration) {
	liveSessions.mu.Lock()
	sessions := make([]*Session, 0, len(liveSessions.sessions))
	for session := range liveSessions.sessions {
		sessions = append(sessions, session)
	}
	liveSessions.mu.Unlock()

	for _, session := range sessions {
		session.Close()
	}
	graceDeadline := time.Now().Add(grace)
	for _, session := range sessions {
		session.ExitedWithin(time.Until(graceDeadline))
	}
}
