package resourceproposal

import (
	"reflect"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// recordResourcePressure records a detected hit. It is a no-op when no state
// file exists, so it never creates a fingerprint-less partial state.
func recordResourcePressure(k state.Key, rp state.ResourcePressureState) error {
	return state.WithHomeState(k, func(hs *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		// gomutants:disable-next-line BRANCH_IF reason="rewriting an equal marker document is unobservable; the guard only skips a redundant write"
		if reflect.DeepEqual(hs.ResourcePressure, &rp) {
			// gomutants:disable-next-line RETURN_TRUE reason="returning write=true for an equal marker rewrites the identical document; unobservable"
			return false, nil
		}
		copied := rp
		hs.ResourcePressure = &copied
		return true, nil
	})
}

// markResourcePressureOffered records that the user answered a raise offer for the
// hit whose OOMSeenAt is seenAt, preserving the hit's kind and seen timestamp.
// It is a no-op when no hit is recorded, when the stored hit is a newer one
// (another session recorded it while the prompt was open), or when the hit was
// already answered at at.
func markResourcePressureOffered(k state.Key, seenAt, at time.Time) error {
	// A missing state file is a zero HomeState, so hs.ResourcePressure == nil
	// already covers it; a separate !exists operand would be redundant.
	return state.WithHomeState(k, func(hs *state.HomeState, _ bool) (bool, error) {
		if hs.ResourcePressure == nil ||
			!hs.ResourcePressure.OOMSeenAt.Equal(seenAt) ||
			// gomutants:disable-next-line EXPRESSION_REMOVE reason="when OfferedAt already equals at, setting it again writes the identical document; unobservable"
			hs.ResourcePressure.OfferedAt.Equal(at) {
			return false, nil
		}
		hs.ResourcePressure.OfferedAt = at
		return true, nil
	})
}
