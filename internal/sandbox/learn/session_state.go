package learn

import (
	"cmp"
	"errors"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// SessionIsCurrent reports whether the same session is still recorded and its
// home is current. A pending recovery marker takes precedence over that reference.
func SessionIsCurrent(home *state.HomeState, session state.LearnSession) bool {
	return sameSession(home.Learn, session) && sessionHomeIsSettled(home, session)
}

func sessionHomeIsSettled(home *state.HomeState, session state.LearnSession) bool {
	return home.RecoveredHomeVolume == "" && home.HomeVolume != "" && home.HomeVolume == session.HomeVolume
}

// RecordSession writes s as the key's recorded learning session, preserving
// the other HomeState fields. A second call replaces the first.
func RecordSession(k state.Key, s state.LearnSession) error {
	return state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.Learn = &s
		return true, nil
	})
}

// withSessionState applies a session change to the home state. A seam so a test
// can report a write that failed, before or after it installed the document.
var withSessionState = state.WithHomeState

// recordSessionCapture attaches a capture only to the session that produced it.
// If the state file was lost, its owner can restore the record before home
// resolution or after the same home has been recovered without a review.
func recordSessionCapture(k state.Key, session state.LearnSession, path string) (bool, error) {
	updated := false
	err := withSessionState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		boundHome := cmp.Or(cur.RecoveredHomeVolume, cur.HomeVolume)
		if boundHome != "" && boundHome != session.HomeVolume {
			return false, nil
		}
		if exists && !sameSession(cur.Learn, session) && (cur.Learn != nil || !sessionHomeIsSettled(cur, session)) {
			return false, nil
		}
		session.ArtefactPath = path
		cur.Learn = &session
		updated = true
		return true, nil
	})
	return (updated && err == nil) || state.WriteInstalled(err), err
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

// ClearReviewedSession consumes the review only if it still describes the
// current home and is the same session. The caller holds its owner lock.
func ClearReviewedSession(k state.Key, session state.LearnSession) (bool, error) {
	return clearInspectedSession(k, session, true)
}

// RetireSupersededSession discards the inspected record once a successful run
// has confirmed that the project VM mounts the recorded replacement home.
// The capture is left to the sweep.
func RetireSupersededSession(k state.Key, mountedHome string, inspected state.LearnSession) (bool, error) {
	release, err := ClaimSession(k)
	if errors.Is(err, ErrSessionOwned) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer release()
	retired := false
	err = state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		if !sameSession(cur.Learn, inspected) || cur.RecoveredHomeVolume != "" ||
			cur.HomeVolume != mountedHome || inspected.HomeVolume == mountedHome {
			return false, nil
		}
		cur.Learn = nil
		retired = true
		return true, nil
	})
	return retired, err
}

func sameSession(current *state.LearnSession, inspected state.LearnSession) bool {
	return current != nil && current.StartedAt.Equal(inspected.StartedAt) &&
		current.ArtefactPath == inspected.ArtefactPath && current.HomeVolume == inspected.HomeVolume
}

func clearInspectedSession(k state.Key, session state.LearnSession, requireCurrentHome bool) (bool, error) {
	cleared := false
	err := withSessionState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists || !sameSession(cur.Learn, session) || (requireCurrentHome && !SessionIsCurrent(cur, session)) {
			return false, nil
		}
		cur.Learn = nil
		cleared = true
		return true, nil
	})
	if err != nil || !cleared {
		return false, err
	}
	retireManagedBaseline(k)
	return true, nil
}
