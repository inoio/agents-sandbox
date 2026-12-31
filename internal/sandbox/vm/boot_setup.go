package vm

import (
	"errors"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// bootSetupOwed reports whether the key's persisted pending record carries a
// boot-setup obligation. A missing state file has no obligation; a read error
// fails closed.
func bootSetupOwed(k state.Key) (bool, error) {
	cur, err := state.ReadState(k)
	if errors.Is(err, state.ErrStateNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return cur.PendingLiveModify != nil && cur.PendingLiveModify.BootSetupToken != "", nil
}

// MarkBootSetupOwed writes the host-side boot-setup obligation with a fresh
// ownership token before the VM transitions to created or running, unless an
// owed token is already present, and leaves a pending live-modify obligation
// untouched. It is a no-op when no state exists or the obligation was already
// present. A write failure aborts the transition.
func MarkBootSetupOwed(k state.Key) error {
	return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		if cur.PendingLiveModify != nil && cur.PendingLiveModify.BootSetupToken != "" {
			return false, nil
		}
		if cur.PendingLiveModify == nil {
			cur.PendingLiveModify = new(state.PendingLiveModifyState)
		}
		cur.PendingLiveModify.BootSetupToken = state.NewPendingToken()
		return true, nil
	})
}

// beginBootSetupOwed claims the boot-setup obligation for this setup run with a
// fresh ownership token, preserving a pending live-modify record beside it. A
// missing state file leaves the token empty; a write failure fails setup before
// provisioning or any hook runs.
func beginBootSetupOwed(k state.Key) (string, error) {
	token := ""
	err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		if cur.PendingLiveModify == nil {
			cur.PendingLiveModify = new(state.PendingLiveModifyState)
		}
		token = state.NewPendingToken()
		cur.PendingLiveModify.BootSetupToken = token
		return true, nil
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// completeBootSetupOwed clears the boot-setup obligation only while token still
// owns it, preserving a pending live-modify record beside it and dropping the
// record when nothing remains.
func completeBootSetupOwed(k state.Key, token string) error {
	return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists || cur.PendingLiveModify == nil || cur.PendingLiveModify.BootSetupToken != token {
			return false, nil
		}
		cur.PendingLiveModify.BootSetupToken = ""
		if cur.PendingLiveModify.Kind == "" && cur.PendingLiveModify.Token == "" {
			cur.PendingLiveModify = nil
		}
		return true, nil
	})
}
