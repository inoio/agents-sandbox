package state

import (
	"cmp"
	"fmt"
	"slices"
)

// sortedUniqueKeys returns a sorted, de-duplicated copy of keys, ordered by
// (slug, agent). The copy keeps the caller's slice untouched, and the order
// makes concurrent multi-key acquisitions lock in the same sequence.
func sortedUniqueKeys(keys []Key) []Key {
	out := slices.Clone(keys)
	slices.SortFunc(out, func(a, b Key) int {
		return cmp.Or(cmp.Compare(a.Slug, b.Slug), cmp.Compare(a.Agent, b.Agent))
	})
	return slices.Compact(out)
}

// WithDestroyKeyLocks runs fn while holding, for every key, the blocking home
// lock and the project-VM lock taken through acquireVM, the caller's seam, which
// decides whether it waits. It is the only place two per-key locks are held at
// once. They go home before project-VM, over the keys in the deterministic
// (slug, agent) order, so a destroyer cannot deadlock against another holder
// of a home lock while it waits for the same key's project-VM lock. The
// order extends the global root -> per-key rule: callers take per-key locks only
// inside a root transaction, never the reverse. See specs/state/state-model.md.
// A failed acquire releases every lock already taken. An empty or nil key set
// runs fn with no locks.
//
// fn receives the DestroyRegion covering the locked keys, so it can remove a
// held key's state without re-acquiring the non-reentrant home lock.
func WithDestroyKeyLocks(
	keys []Key,
	acquireVM func(key Key) (func(), error),
	fn func(region *DestroyRegion) error,
) error {
	var releases []func()
	releaseAll := func() {
		for _, release := range slices.Backward(releases) {
			release()
		}
	}
	defer releaseAll()
	held := make(map[Key]struct{})
	for _, k := range sortedUniqueKeys(keys) {
		releaseHome, _, err := lockHomeState(k, true)
		if err != nil {
			return err
		}
		releases = append(releases, releaseHome)
		held[k] = struct{}{}
		releaseVM, err := acquireVM(k)
		if err != nil {
			return err
		}
		releases = append(releases, releaseVM)
	}
	return fn(&DestroyRegion{held: held})
}

// DestroyRegion proves its caller holds the home and project-VM locks for a
// fixed key set. Its methods operate under those already-held locks and must
// not take them again.
type DestroyRegion struct {
	held map[Key]struct{}
}

// RemoveHomeStateIf is RemoveHomeStateIf for a key whose home lock this region
// already holds. k must be one of the region's locked keys; any other key
// returns an error and removes nothing. The caller must not run the
// self-locking RemoveHomeStateIf on a key in the region while the region is
// active, since the home lock is not reentrant.
func (r *DestroyRegion) RemoveHomeStateIf(k Key, shouldRemove func(cur *HomeState) bool) error {
	if _, ok := r.held[k]; !ok {
		return fmt.Errorf("key (slug %s, agent %s) is not held by the destroy region", k.Slug, k.Agent)
	}
	return removeHomeStateIfLocked(k, shouldRemove)
}
