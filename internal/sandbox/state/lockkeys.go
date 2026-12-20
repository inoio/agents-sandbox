package state

import (
	"cmp"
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

// WithDestroyKeyLocks runs fn while holding, for every key, the project-VM
// lock taken through acquireVM (the caller's seam, which decides whether it
// waits) and the blocking home lock. Per key it takes the project-VM lock
// before the home lock, over the keys in the deterministic (slug, agent)
// order. That matches the live-modify path, which holds the project-VM lock
// while persisting its applied state under the home lock, so a destroyer waiting
// for the project-VM lock cannot deadlock against it by holding the home lock
// first. It takes no root lock itself; its purge caller takes these per-key
// locks outside the root lock and releases them before the root-locked volume
// phase. When a caller also holds the root lock, the global root -> per-key
// ordering still applies. See specs/state/state-model.md. A failed acquire
// releases every lock already taken. An empty or nil key set runs fn with no
// locks.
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
		releaseVM, err := acquireVM(k)
		if err != nil {
			return err
		}
		releases = append(releases, releaseVM)
		releaseHome, _, err := lockHomeState(k, true)
		if err != nil {
			return err
		}
		releases = append(releases, releaseHome)
	}
	return fn()
}
