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

// persistEnvState records only the env fingerprint, keeping every other field.
// With no prior state file it is a no-op, matching persistFingerprints.
func persistEnvState(k state.Key, env state.EnvState) error {
	return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		cur.EnvState = env
		return true, nil
	})
}

// persistMountState records only the mount fingerprint, keeping every other
// field. With no prior state file it is a no-op, matching persistFingerprints.
func persistMountState(k state.Key, mount state.MountState) error {
	return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		cur.MountState = mount
		return true, nil
	})
}
