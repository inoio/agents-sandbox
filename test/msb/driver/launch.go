package driver

// MustLaunch starts a launcher under a pseudo-terminal. A start failure is fatal,
// and the session is registered for tb cleanup.
//
// Suites deliberately do not space starts. Concurrent starts contend for the
// runtime's write transactions (superradcompany/microsandbox#2212), which the
// pinned runtime serialises by taking the write lock at BEGIN IMMEDIATE
// (microsandbox#2213, v0.8.5), so a "database is locked" (SQLite 517) under
// parallel starts is the regression signal the suites want, not a reason to add
// pacing.
func MustLaunch(tb TB, dir string, env []string, argv ...string) *Session {
	// gomutants:disable-next-line STATEMENT_REMOVE reason="Helper only moves a failure's reported line"
	tb.Helper()
	session, err := StartUnderPTY(dir, env, argv)
	if err != nil {
		tb.Fatalf("start %v under pty: %v", argv, err)
	}
	tb.Cleanup(session.Close)
	return session
}

// TryLaunch starts a launcher under a pseudo-terminal. The caller owns cleanup; a
// start failure is returned instead of fatal.
func TryLaunch(dir string, env []string, argv ...string) (*Session, error) {
	return StartUnderPTY(dir, env, argv)
}
