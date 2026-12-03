package resourceproposal

import (
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// recordDiskPressure records kind's hit unless kind already has a marker, and
// returns the marker now stored: the caller's hit, or the one another session
// recorded first. Without a state file it records nothing and returns the
// caller's hit, so it never creates a fingerprint-less partial state.
func recordDiskPressure(k state.Key, kind string, ds state.DiskPressureState) (state.DiskPressureState, error) {
	stored := ds
	err := state.WithHomeState(k, func(hs *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		if existing, ok := hs.DiskPressure[kind]; ok {
			stored = existing
			// gomutants:disable-next-line RETURN_TRUE reason="rewriting the unchanged state is invisible"
			return false, nil
		}
		if hs.DiskPressure == nil {
			hs.DiskPressure = map[string]state.DiskPressureState{}
		}
		hs.DiskPressure[kind] = ds
		return true, nil
	})
	return stored, err
}

// markDiskPressureOffered records that the user answered the offer for kind's
// hit first seen at seenAt. It is a no-op when kind has no marker or its marker
// is a newer hit another session recorded while the prompt was open.
func markDiskPressureOffered(k state.Key, kind string, seenAt, at time.Time) error {
	return state.WithHomeState(k, func(hs *state.HomeState, _ bool) (bool, error) {
		marker, ok := hs.DiskPressure[kind]
		if !ok || !marker.SeenAt.Equal(seenAt) {
			return false, nil
		}
		marker.OfferedAt = at
		hs.DiskPressure[kind] = marker
		return true, nil
	})
}

// clearDiskPressure drops kind's marker for the hit first seen at seenAt once
// its mount has recovered, so a later trip is offered again. A newer hit
// another session recorded meanwhile stays.
func clearDiskPressure(k state.Key, kind string, seenAt time.Time) error {
	return state.WithHomeState(k, func(hs *state.HomeState, _ bool) (bool, error) {
		marker, ok := hs.DiskPressure[kind]
		if !ok || !marker.SeenAt.Equal(seenAt) {
			return false, nil
		}
		delete(hs.DiskPressure, kind)
		return true, nil
	})
}
