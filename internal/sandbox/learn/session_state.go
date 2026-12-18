package learn

import (
	"errors"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// RecordSession writes s as the key's recorded learning session, preserving
// the other HomeState fields. A second call replaces the first.
func RecordSession(k state.Key, s state.LearnSession) error {
	return state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.Learn = &s
		return true, nil
	})
}

// ReadSession returns the key's recorded learning session and whether one
// exists. A missing state file or a state that records no session reports false
// with a zero session.
func ReadSession(k state.Key) (state.LearnSession, bool, error) {
	homeState, err := state.ReadState(k)
	if err != nil {
		if errors.Is(err, state.ErrStateNotFound) {
			return state.LearnSession{}, false, nil
		}
		return state.LearnSession{}, false, err
	}
	if homeState.Learn == nil {
		return state.LearnSession{}, false, nil
	}
	return *homeState.Learn, true, nil
}

// ClearSession removes the key's recorded learning session and then its
// managed config baseline. It is a no-op when neither is recorded, and it
// creates no state file when none exists. Its error is the record's: the
// baseline is retired only once the record is, and best effort, since a
// baseline left behind belongs to no session and the next provisioning or
// learning session drops or replaces it.
func ClearSession(k state.Key) error {
	err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists || cur.Learn == nil {
			return false, nil
		}
		cur.Learn = nil
		return true, nil
	})
	if err != nil {
		return err
	}
	retireManagedBaseline(k)
	return nil
}
