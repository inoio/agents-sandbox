package volume

import "github.com/inoio/agents-sandbox/internal/sandbox/state"

// clearAdoptedHomeVolume retires a checkout's adoption claim for a recovered
// volume. It is best-effort bookkeeping: callers warn on error, since a stale
// claim is harmless once the legacy VM is gone (no other checkout can claim it).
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
