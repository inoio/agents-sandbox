package prepare

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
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
// present. The planning basis is compared against the persisted state inside
// the same home-state transaction before writing, so a completion from another
// launch between the early check and this write cannot be overwritten by stale
// desired values. An unfinished record of the opposite kind is rejected
// fail-closed without changing state, and missing or unreadable state fails
// closed so no live mutation can start without a durable obligation.
func beginPendingLiveModify(
	k state.Key,
	kind state.PendingLiveModifyKind,
	planned liveModifyBasis,
) (string, bool, error) {
	token := newPendingLiveModifyToken()
	resumed := false
	wrote := false
	err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		if !planned.matches(*cur) {
			return false, fmt.Errorf(
				"%w; re-run to plan the live modification against the current state",
				vm.ErrLiveModifyBasisChanged,
			)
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
		if errors.Is(err, state.ErrHomeStateRead) {
			return "", false, fmt.Errorf(
				"pending live %s modify: %w: %w; re-run to plan the live modification against the current state",
				kind,
				vm.ErrLiveModifyBasisChanged,
				err,
			)
		}
		return "", false, err
	}
	if !wrote {
		return "", false, fmt.Errorf(
			"pending live %s modify: %w: %w; re-run to plan the live modification against the current state",
			kind,
			vm.ErrLiveModifyBasisChanged,
			state.ErrStateNotFound,
		)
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

// liveModifyBasis is the planning-time snapshot of the persisted state a live
// env or mount modification is decided from: the env and mount fingerprints
// and the pending live-modify record. Planning captures it from the home state
// it reads, and the live apply compares it again under the exclusive project
// lock so a newer state commit from another launch cannot be overwritten by
// stale desired values.
type liveModifyBasis struct {
	env     state.EnvState
	mount   state.MountState
	pending *state.PendingLiveModifyState
}

// liveModifyBasisOf takes the snapshot of the live-modify-relevant fields from
// a home state.
func liveModifyBasisOf(hs state.HomeState) liveModifyBasis {
	basis := liveModifyBasis{env: hs.EnvState, mount: hs.MountState, pending: nil}
	if hs.PendingLiveModify != nil {
		pending := *hs.PendingLiveModify
		basis.pending = &pending
	}
	return basis
}

// matches reports whether hs still carries the snapshotted env and mount
// fingerprints and the same pending live-modify record.
func (basis liveModifyBasis) matches(hs state.HomeState) bool {
	current := liveModifyBasisOf(hs)
	if basis.env.Hash != current.env.Hash ||
		!slices.Equal(basis.env.Entries, current.env.Entries) ||
		basis.mount.Hash != current.mount.Hash ||
		!slices.Equal(basis.mount.Entries, current.mount.Entries) {
		return false
	}
	if basis.pending == nil || current.pending == nil {
		return basis.pending == nil && current.pending == nil
	}
	return *basis.pending == *current.pending
}

// checkLiveModifyBasis re-reads the persisted state under the live-apply lock
// and fails closed when it no longer matches the planning snapshot. A newer
// commit from another launch, or a pending record it owns, means this launch's
// desired env or mounts were planned from stale state: the run must re-plan
// against the current state instead of minting a token over the newer commit.
func checkLiveModifyBasis(k state.Key, planned liveModifyBasis) error {
	cur, err := state.ReadState(k)
	if err != nil {
		return fmt.Errorf(
			"re-read state before live modify: %w; re-run to plan the live modification against the current state",
			err,
		)
	}
	if !planned.matches(*cur) {
		return fmt.Errorf(
			"%w; re-run to plan the live modification against the current state",
			vm.ErrLiveModifyBasisChanged,
		)
	}
	return nil
}
