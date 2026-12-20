package prepare

import (
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// persistFingerprints records the env/secret/network/mount fingerprints in one
// home-state transaction, keeping every other field. With no prior state file it
// is a no-op: home resolution already seeds a fresh home volume's fingerprints,
// and creating a document here would persist home_volume: "" — which the next
// run's home resolution cannot resolve.
func persistFingerprints(k state.Key, fingerprints state.Fingerprints) error {
	return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		*cur = fingerprints.Apply(*cur)
		return true, nil
	})
}

// persistEnvState records only the env fingerprint and, when pendingDaemonRestart
// is set, the durable daemon-restart marker in the same transaction. The marker
// is set-only here: a false value preserves one already persisted, because only
// vm.SetUpSandbox clears it after the daemon restart succeeds. With no prior
// state file it is a no-op, matching persistFingerprints.
func persistEnvState(k state.Key, env state.EnvState, pendingDaemonRestart bool) error {
	return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		cur.EnvState = env
		if pendingDaemonRestart {
			cur.PendingDaemonRestart = true
		}
		return true, nil
	})
}

// persistMountState records only the mount fingerprint and, when
// pendingBootSetup is set, the durable boot-setup marker in the same
// transaction. The marker is set-only here: a false value preserves one already
// persisted, because only vm.SetUpSandbox clears it after setup completes. With
// no prior state file it is a no-op, matching persistFingerprints.
func persistMountState(k state.Key, mount state.MountState, pendingBootSetup bool) error {
	return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		cur.MountState = mount
		if pendingBootSetup {
			cur.PendingBootSetup = true
		}
		return true, nil
	})
}
