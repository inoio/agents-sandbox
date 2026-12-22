package learn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// ownerLockName serializes learning, review and the unfinished-session offer
// for a (checkout, agent) key. The kernel releases the lock when the launcher
// exits, so a free lock beside a recorded session proves its owner is gone.
const ownerLockName = "learn-owner.lock"

// ErrSessionOwned reports that another running launcher owns the key's
// learning session.
var ErrSessionOwned = errors.New("another running launcher owns this checkout's learning session for this agent")

type setupOwnerKey struct{}

// SetupReservation owns the learning-session lock before setup changes the
// configuration and until the run has finished. The zero value reserves nothing.
type SetupReservation struct {
	key     state.Key
	release func()
}

func (r SetupReservation) Context(ctx context.Context) context.Context {
	if r.release == nil {
		return ctx
	}
	return context.WithValue(ctx, setupOwnerKey{}, r)
}

func (r SetupReservation) Release() {
	if r.release != nil {
		r.release()
	}
}

// VerifySetupReservation keeps the provisioned checkout and the setup's owner
// lock on the same key. Ordinary runs have no setup reservation to check.
func VerifySetupReservation(ctx context.Context, k state.Key) error {
	if reserved, ok := ctx.Value(setupOwnerKey{}).(SetupReservation); ok && reserved.key != k {
		return errors.New("the setup reservation does not match the prepared session")
	}
	return nil
}

// CheckSetupReview reports a pending review before setup can change its home.
// Setup checks first for a prompt-free refusal, then with ownership reserved.
func CheckSetupReview(k state.Key) error {
	homeState, err := state.ReadState(k)
	if errors.Is(err, state.ErrStateNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check for a pending learning session: %w", err)
	}
	if homeState.Learn == nil {
		return nil
	}
	if !SessionIsCurrent(homeState, *homeState.Learn) {
		return fmt.Errorf("the pending learning session's home volume is unresolved. %s", HomeResolutionHint(k.Agent))
	}
	return fmt.Errorf("review the pending learning session before reopening setup: %s", ReviewCommand(k.Agent))
}

// ReserveSetup holds the session lock from the setup choice through the run,
// so neither host import nor VM provisioning can invalidate a pending review.
// The caller releases the reservation after the run. Baseline capture reuses
// that ownership instead of taking the lock a second time.
func ReserveSetup(k state.Key) (SetupReservation, error) {
	release, err := ClaimSession(k)
	if err != nil {
		return SetupReservation{}, err
	}
	if pending := CheckSetupReview(k); pending != nil {
		release()
		return SetupReservation{}, pending
	}
	return SetupReservation{key: k, release: sync.OnceFunc(release)}, nil
}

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
