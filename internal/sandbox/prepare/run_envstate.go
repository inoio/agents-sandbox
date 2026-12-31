package prepare

import (
	"errors"
	"fmt"
	"slices"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
)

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
		if cur.PendingLiveModify != nil {
			cur.PendingLiveModify.Kind = ""
			cur.PendingLiveModify.Token = ""
			if cur.PendingLiveModify.BootSetupToken == "" {
				cur.PendingLiveModify = nil
			}
		}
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
	token := state.NewPendingToken()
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
		if cur.PendingLiveModify != nil && cur.PendingLiveModify.Kind != "" &&
			cur.PendingLiveModify.Kind != kind {
			return false, fmt.Errorf(
				"pending live %s modify is still unfinished; cannot start live %s modify",
				cur.PendingLiveModify.Kind,
				kind,
			)
		}
		resumed = cur.PendingLiveModify != nil && cur.PendingLiveModify.Kind == kind
		if cur.PendingLiveModify == nil {
			cur.PendingLiveModify = new(state.PendingLiveModifyState)
		}
		cur.PendingLiveModify.Kind = kind
		cur.PendingLiveModify.Token = token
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
		cur.PendingLiveModify.Kind = ""
		cur.PendingLiveModify.Token = ""
		if cur.PendingLiveModify.BootSetupToken == "" {
			cur.PendingLiveModify = nil
		}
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
// env or mount modification is decided from: the env and mount fingerprints and
// the pending live-modify kind and ownership token. The boot-setup token is not
// part of the basis: claiming it is not a live mutation and changes neither the
// live kind nor token nor the fingerprints. Planning captures the basis from
// the home state it reads, and the live apply compares it again under the
// exclusive project lock so a newer state commit from another launch cannot be
// overwritten by stale desired values.
type liveModifyBasis struct {
	env          state.EnvState
	mount        state.MountState
	pendingKind  state.PendingLiveModifyKind
	pendingToken string
}

// liveModifyBasisOf takes the snapshot of the live-modify-relevant fields from
// a home state.
func liveModifyBasisOf(hs state.HomeState) liveModifyBasis {
	basis := liveModifyBasis{env: hs.EnvState, mount: hs.MountState, pendingKind: "", pendingToken: ""}
	if hs.PendingLiveModify != nil {
		basis.pendingKind = hs.PendingLiveModify.Kind
		basis.pendingToken = hs.PendingLiveModify.Token
	}
	return basis
}

// matches reports whether hs still carries the snapshotted env and mount
// fingerprints and the same pending live kind and ownership token; the
// boot-setup token is ignored.
func (basis liveModifyBasis) matches(hs state.HomeState) bool {
	current := liveModifyBasisOf(hs)
	return basis.env.Hash == current.env.Hash &&
		slices.Equal(basis.env.Entries, current.env.Entries) &&
		basis.mount.Hash == current.mount.Hash &&
		slices.Equal(basis.mount.Entries, current.mount.Entries) &&
		basis.pendingKind == current.pendingKind &&
		basis.pendingToken == current.pendingToken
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
