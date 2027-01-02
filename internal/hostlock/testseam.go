package hostlock

// SetWaitAttemptHookForTest replaces the hook AcquireExclusiveContext calls
// after a contended attempt, and returns the previous hook so a caller can
// restore it. Tests use it to observe a live wait instead of sleeping.
//
//deadcode:ignore reason="test seam: only tests synchronize a live wait with it"
func SetWaitAttemptHookForTest(hook func()) func() {
	previous := waitAttemptHook
	waitAttemptHook = hook
	return previous
}
