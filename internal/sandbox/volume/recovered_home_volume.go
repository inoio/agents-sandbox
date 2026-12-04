package volume

import (
	"fmt"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// RecordRecoveredHomeVolume records the home volume a to-be-destroyed legacy VM
// mounted in k's state, so home resolution can recover it after the VM (its only
// other reference) is gone. It flows through the recovery transaction, which
// repairs a missing or unparsable document; the trigger guarantees no settled
// state exists yet, and a retried adoption rewrites its own marker. The key is
// not necessarily this checkout's: a checkout that does not own the volume still
// records it under the owner's key, materializing the owner's marker from the
// claim before it destroys the shared VM (see vm.persistAdoptionOwnership). A VM
// with no home mount has nothing to preserve and writes nothing.
func RecordRecoveredHomeVolume(k state.Key, homeVolume string) error {
	if homeVolume == "" {
		return nil
	}
	if err := state.RecoverHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.RecoveredHomeVolume = homeVolume
		return true, nil
	}); err != nil {
		return fmt.Errorf("record the recovered home volume for %s: %w", k.Slug, err)
	}
	return nil
}

// clearAdoptedHomeVolume retires a checkout's adoption claim for a recovered
// volume. It is best-effort bookkeeping: callers warn on error, since a stale
// claim is harmless once the legacy VM is gone (no other checkout can adopt it).
func clearAdoptedHomeVolume(checkoutSlug, volume string) error {
	if volume == "" {
		return nil
	}
	_, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		before := len(txn.State().AdoptedHomeVolumes)
		forgetAdoptedHomeVolume(txn.State(), checkoutSlug, volume)
		if len(txn.State().AdoptedHomeVolumes) == before {
			return nil
		}
		return txn.Commit()
	})
	return err
}
