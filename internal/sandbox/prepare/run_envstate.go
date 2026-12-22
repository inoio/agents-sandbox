package prepare

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// newPendingLiveModifyToken returns the ownership token stamped on a pending
// live-modify record. It is a variable so tests can make tokens deterministic.
var newPendingLiveModifyToken = func() string {
	var drawn [16]byte
	_, _ = rand.Read(drawn[:]) // crypto/rand.Read does not fail
	return hex.EncodeToString(drawn[:])
}

// persistFingerprints records the env/secret/network/mount fingerprints in one
// home-state transaction, keeping every other field and clearing any pending
// live-modify record because a fresh VM installation supersedes a live
// mutation. With no prior state file it is a no-op: home resolution already
// seeds a fresh home volume's fingerprints, and creating a document here would
// persist home_volume: "" — which the next run's home resolution cannot resolve.
func persistFingerprints(k state.Key, fingerprints state.Fingerprints) error {
	return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		*cur = fingerprints.Apply(*cur)
		cur.PendingLiveModify = nil
		return true, nil
	})
}

// beginPendingLiveModify writes the durable pre-mutation record for kind with a
// fresh ownership token, leaving the fingerprints untouched. It returns the
// token written and whether a pending record of the same kind was already
// present. An unfinished record of the opposite kind is rejected fail-closed
// without changing state, and missing or unreadable state fails closed so no
// live mutation can start without a durable obligation.
func beginPendingLiveModify(k state.Key, kind state.PendingLiveModifyKind) (string, bool, error) {
	token := newPendingLiveModifyToken()
	resumed := false
	wrote := false
	err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		if cur.PendingLiveModify != nil && cur.PendingLiveModify.Kind != kind {
			return false, fmt.Errorf(
				"pending live %s modify is still unfinished; cannot start live %s modify",
				cur.PendingLiveModify.Kind,
				kind,
			)
		}
		resumed = cur.PendingLiveModify != nil
		cur.PendingLiveModify = &state.PendingLiveModifyState{Kind: kind, Token: token}
		wrote = true
		return true, nil
	})
	if err != nil {
		return "", false, err
	}
	if !wrote {
		return "", false, fmt.Errorf("pending live %s modify: %w", kind, state.ErrStateNotFound)
	}
	return token, resumed, nil
}

// completePendingLiveModify commits the verified fingerprint for kind and clears
// the pending live-modify record in one transaction, but only while token still
// owns the persisted record of that kind. A stale token leaves a newer record
// and its fingerprint untouched.
func completePendingLiveModify(
	k state.Key,
	kind state.PendingLiveModifyKind,
	token string,
	fingerprints state.Fingerprints,
) error {
	return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists || cur.PendingLiveModify == nil ||
			cur.PendingLiveModify.Kind != kind || cur.PendingLiveModify.Token != token {
			return false, nil
		}
		switch kind {
		case state.PendingLiveModifyEnv:
			cur.EnvState = fingerprints.Env
		case state.PendingLiveModifyMount:
			cur.MountState = fingerprints.Mount
		default:
			return false, fmt.Errorf("unknown pending live-modify kind %q", kind)
		}
		cur.PendingLiveModify = nil
		return true, nil
	})
}

// ownsPendingLiveModify reports whether the persisted pending record still
// matches kind and token. A missing or unreadable state returns an error so
// callers fail closed before running a live follow-up.
func ownsPendingLiveModify(k state.Key, kind state.PendingLiveModifyKind, token string) (bool, error) {
	cur, err := state.ReadState(k)
	if err != nil {
		return false, err
	}
	return cur.PendingLiveModify != nil &&
		cur.PendingLiveModify.Kind == kind &&
		cur.PendingLiveModify.Token == token, nil
}
