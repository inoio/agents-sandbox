package learn

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// ownerLockName is the flock a launcher holds on a (checkout, agent) key for
// as long as it acts on that key's learning session: a learning run until its
// after-run is done, config learn for its whole review, a run while it reads or
// discards an unfinished session. The kernel releases it when the launcher exits, however
// it exits, so a free lock beside a recorded session proves its owner is gone.
const ownerLockName = "learn-owner.lock"

// ErrSessionOwned reports that another running launcher owns the key's
// learning session.
var ErrSessionOwned = errors.New("another running launcher owns this checkout's learning session for this agent")

// ownerClaimPatience is how long a learning run waits for the owner lock, so
// a launcher that holds it briefly to read or discard the session does not
// refuse it. A running learning run or config learn review still does.
// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="any wait of seconds outlasts a brief claim; the tests pin waiting and giving up, not the length"
var ownerClaimPatience = 2 * time.Second

// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT,ARITHMETIC_BASE reason="the retry interval only paces the polling; any interval, even none, retries until the deadline"
const ownerClaimRetry = 50 * time.Millisecond

// lockOwnerFile takes the owner lock without waiting; a variable so a test can
// fail it for a reason other than contention.
var lockOwnerFile = hostlock.ExclusiveNonBlocking

// ClaimSession takes the key's learn owner lock without waiting, returning
// ErrSessionOwned when another launcher holds it. The returned function
// releases it. The lock lives in the key's never-deleted lock dir, not its
// removable state dir, so removing the key's state cannot unlink a held lock.
func ClaimSession(k state.Key) (func(), error) {
	dir := state.ProjectVMLockDir(k)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create learn owner lock dir: %w", err)
	}
	path := filepath.Join(dir, ownerLockName)
	lockFile, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open learn owner lock %s: %w", path, err)
	}
	if err := lockOwnerFile(lockFile); err != nil {
		_ = lockFile.Close()
		if hostlock.IsContention(err) {
			return nil, ErrSessionOwned
		}
		return nil, fmt.Errorf("lock learn owner lock %s: %w", path, err)
	}
	return func() { _ = lockFile.Close() }, nil
}

// claimSessionPatiently takes the key's learn owner lock, retrying for
// ownerClaimPatience while another launcher holds it.
func claimSessionPatiently(k state.Key) (func(), error) {
	deadline := time.Now().Add(ownerClaimPatience)
	for {
		release, err := ClaimSession(k)
		if !errors.Is(err, ErrSessionOwned) || !time.Now().Before(deadline) {
			return release, err
		}
		// gomutants:disable-next-line STATEMENT_REMOVE reason="without the pause the loop polls busily until the same deadline; only CPU use differs"
		time.Sleep(ownerClaimRetry)
	}
}
