package volume

import (
	"fmt"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// volumeOrigin says where a new home volume's content comes from, which decides
// whether it may hold a host copy.
type volumeOrigin int

const (
	// originImage is the image's home alone, so no host copy.
	originImage volumeOrigin = iota
	// originCopy is the previous volume's files, so whatever that one held.
	originCopy
	// originUnknown is content the launcher cannot vouch for: what an operator
	// moved over in a session, or a copy of another than the recorded volume.
	originUnknown
)

// commitNewHomeVolume records newVolume, digest, and homeManifest as the
// project's home volume, retiring learning records for other volumes and
// keeping the fingerprints and upgrade state that a volume operation does not
// affect: dropping them would trigger a false VM rebuild or re-fire the
// upgrade prompt on the next startup (see
// EnvChanged/SecretsChanged/NetworkChanged/MountsChanged treating empty state
// as "changed").
//
// The write runs under the home lock but is guarded by a compare-and-set on
// expectedVolume, since the caller's msb I/O ran without the lock: if another
// writer changed home_volume in the meantime, it aborts rather than clobber it.
//
// guard, if set, sees the current state first and can refuse the write.
//
// clearRecoveredMarker drops a pending legacy recovery marker when the
// operation replaced the volume that marker recorded; leaving it set would make
// the next home resolution recover the old volume and undo the operation.
func commitNewHomeVolume(
	k state.Key, expectedVolume, newVolume, digest string, clearRecoveredMarker bool, origin volumeOrigin,
	guard func(*state.HomeState) error, homeManifest string,
) error {
	return state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		if guard != nil {
			if err := guard(cur); err != nil {
				// gomutants:disable-next-line RETURN_TRUE reason="WithHomeState writes nothing when fn returns an error"
				return false, err
			}
		}
		if cur.HomeVolume != expectedVolume {
			return false, fmt.Errorf(
				"home volume changed concurrently (want %q, have %q)",
				expectedVolume,
				cur.HomeVolume,
			)
		}
		// A reused retained replacement became the recorded home volume:
		// recovering it spends that keep record and leaves earlier ones.
		cur.RetainedHomeVolumes = withoutRetainedVolume(cur.RetainedHomeVolumes, newVolume)
		if cur.RetainedHomeVolumeManifests != nil {
			delete(cur.RetainedHomeVolumeManifests, newVolume)
			if len(cur.RetainedHomeVolumeManifests) == 0 {
				cur.RetainedHomeVolumeManifests = nil
			}
		}
		if origin == originImage || origin == originCopy && cur.HostCopySettledVolume == expectedVolume {
			cur.HostCopySettledVolume = newVolume
		}
		cur.HomeVolume = newVolume
		cur.ImageDigest = digest
		cur.HomeManifest = homeManifest
		if cur.Learn != nil && cur.Learn.HomeVolume != newVolume {
			cur.Learn = nil
		}
		if clearRecoveredMarker {
			cur.RecoveredHomeVolume = ""
		}
		return true, nil
	})
}
