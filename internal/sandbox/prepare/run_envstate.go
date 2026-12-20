package prepare

import (
	"crypto/rand"
	"encoding/hex"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// newPendingMarkerToken returns the ownership token stamped on a pending
// follow-up marker. It is a variable so tests can make tokens deterministic.
var newPendingMarkerToken = func() string {
	var drawn [16]byte
	_, _ = rand.Read(drawn[:]) // crypto/rand.Read does not fail
	return hex.EncodeToString(drawn[:])
}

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
		cur.PendingEnvReconcile = false
		return true, nil
	})
}

// persistEnvState records only the env fingerprint and, when pendingDaemonRestart
// is set, the durable daemon-restart marker and its ownership token in the same
// transaction. It returns the token written (empty when no marker was written).
// The marker is set-only here: a false value preserves one already persisted,
// because only vm.SetUpSandbox clears it after the daemon restart succeeds. With
// no prior state file it is a no-op, matching persistFingerprints.
func persistEnvState(k state.Key, env state.EnvState, pendingDaemonRestart bool) (string, error) {
	token := ""
	if pendingDaemonRestart {
		token = newPendingMarkerToken()
	}
	wrote := false
	err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		cur.EnvState = env
		cur.PendingEnvReconcile = false
		if pendingDaemonRestart {
			cur.PendingDaemonRestart = true
			cur.PendingDaemonRestartToken = token
		}
		wrote = true
		return true, nil
	})
	if !wrote {
		return "", err
	}
	return token, err
}

// persistMountState records only the mount fingerprint and, when
// pendingBootSetup is set, the durable boot-setup marker and its ownership token
// in the same transaction. It returns the token written (empty when no marker
// was written). The marker is set-only here: a false value preserves one already
// persisted, because only vm.SetUpSandbox clears it after setup completes. With
// no prior state file it is a no-op, matching persistFingerprints.
func persistMountState(k state.Key, mount state.MountState, pendingBootSetup bool) (string, error) {
	token := ""
	if pendingBootSetup {
		token = newPendingMarkerToken()
	}
	wrote := false
	err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		cur.MountState = mount
		if pendingBootSetup {
			cur.PendingBootSetup = true
			cur.PendingBootSetupToken = token
		}
		wrote = true
		return true, nil
	})
	if !wrote {
		return "", err
	}
	return token, err
}

// persistPendingEnvReconcile records the set-only env-reconciliation marker
// before a live env modify can mutate the VM, leaving EnvState untouched. A
// later plan reconciles env whenever it is set; a verified env state write
// clears it. Missing state is a no-op.
func persistPendingEnvReconcile(k state.Key) error {
	return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		cur.PendingEnvReconcile = true
		return true, nil
	})
}

// persistPendingBootSetup records only the set-only boot-setup marker and its
// ownership token, leaving the mount fingerprint untouched. It is written as
// soon as a mount modify has restarted a running VM, so a later verification or
// fingerprint-write failure cannot lose the boot obligation. It returns the
// token written (empty when no state existed to update).
func persistPendingBootSetup(k state.Key) (string, error) {
	token := newPendingMarkerToken()
	wrote := false
	err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		cur.PendingBootSetup = true
		cur.PendingBootSetupToken = token
		wrote = true
		return true, nil
	})
	if !wrote {
		return "", err
	}
	return token, err
}
