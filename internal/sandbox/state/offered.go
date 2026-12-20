package state

import "slices"

// RemoveOfferedVersion removes version from the project's offered set, so a
// later run may offer its upgrade prompt again. It runs through the locked
// HomeState transaction and preserves every other field and fingerprint; a
// missing state or version is a no-op.
func RemoveOfferedVersion(k Key, version string) error {
	if version == "" {
		return nil
	}
	return withHomeLock(k, func() error {
		return removeOfferedVersionLocked(k, version)
	})
}

// removeOfferedVersionLocked is the body of RemoveOfferedVersion and of the
// marker transaction that releases an upgrade claim; the caller holds the key's
// home lock.
func removeOfferedVersionLocked(k Key, version string) error {
	if version == "" {
		return nil
	}
	return homeStateTxn(k, func(hs *HomeState, exists bool) (bool, error) {
		if !exists || !hs.Offered(version) {
			return false, nil
		}
		hs.OfferedVersions = slices.DeleteFunc(hs.OfferedVersions, func(v string) bool {
			return v == version
		})
		return true, nil
	}, false)
}
