package state

import (
	"cmp"
	"slices"
)

// WithKeyLocks runs fn while holding, for every key, the blocking home lock and
// the blocking project-VM creation lock, so a multi-key operation cannot be
// interleaved by a single-key state writer or VM creation. Ordering and release
// are those of WithDestroyKeyLocks.
func WithKeyLocks(keys []Key, fn func() error) error {
	return WithDestroyKeyLocks(keys, func(k Key) (func(), error) {
		release, _, err := lockProjectVM(k, true)
		return release, err
	}, fn)
}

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
// (slug, agent) order, so a destroyer cannot deadlock against an adoption
// holding a home lock while it waits for the same key's project-VM lock. The
// order extends the global root -> per-key rule: callers take per-key locks only
// inside a root transaction, never the reverse. See specs/state/state-model.md.
// A failed acquire releases every lock already taken. An empty or nil key set
// runs fn with no locks.
func WithDestroyKeyLocks(
	keys []Key,
	acquireVM func(key Key) (func(), error),
	fn func() error,
) error {
	var releases []func()
	releaseAll := func() {
		for _, release := range slices.Backward(releases) {
			release()
		}
	}
	defer releaseAll()
	for _, k := range sortedUniqueKeys(keys) {
		releaseHome, _, err := lockHomeState(k, true)
		if err != nil {
			return err
		}
		releases = append(releases, releaseHome)
		releaseVM, err := acquireVM(k)
		if err != nil {
			return err
		}
		releases = append(releases, releaseVM)
	}
	return fn()
}
