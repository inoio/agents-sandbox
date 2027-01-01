package volume

import (
	"context"
	"fmt"
	"slices"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// markRetainedReplacement records name as one of the project's retained
// replacements: the volume stays owned until an operator releases it (volume
// remove) or a retried edit recovers it, while naming it never makes it the
// project's home volume. Best-effort: it must never swallow the caller's
// preserved-replacement error, so a failed write (or a vanished state
// document, which this writer must not create) only warns that volume prune
// may reclaim the volume.
func markRetainedReplacement(k state.Key, name, seedManifest string, ui termio.Logger) {
	statePresent := false
	err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		statePresent = true
		if cur.HomeVolume == name {
			return false, nil
		}
		changed := false
		if !slices.Contains(cur.RetainedHomeVolumes, name) {
			cur.RetainedHomeVolumes = append(cur.RetainedHomeVolumes, name)
			changed = true
		}
		if seedManifest != "" &&
			(cur.RetainedHomeVolumeManifests == nil || cur.RetainedHomeVolumeManifests[name] != seedManifest) {
			if cur.RetainedHomeVolumeManifests == nil {
				cur.RetainedHomeVolumeManifests = map[string]string{}
			}
			cur.RetainedHomeVolumeManifests[name] = seedManifest
			changed = true
		}
		return changed, nil
	})
	if err != nil {
		ui.Warnf(
			"could not record volume %q as retained, so volume prune may reclaim it after the age threshold: %v",
			name,
			err,
		)
		return
	}
	if !statePresent {
		ui.Warnf(
			"the project state vanished, so volume %q could not be recorded as retained; volume prune may reclaim it after the age threshold",
			name,
		)
	}
}

// clearRetainedRecord drops the project's record naming name when present, the
// release path of `volume remove` and the self-heal of a stale record.
// Best-effort with a warning, because the record matters only while the volume
// can still be protected.
func clearRetainedRecord(k state.Key, name string, ui termio.Logger) {
	if err := state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		inList := slices.Contains(cur.RetainedHomeVolumes, name)
		_, hasManifest := cur.RetainedHomeVolumeManifests[name]
		if !inList && !hasManifest {
			return false, nil
		}
		if inList {
			cur.RetainedHomeVolumes = withoutRetainedVolume(cur.RetainedHomeVolumes, name)
		}
		if hasManifest {
			delete(cur.RetainedHomeVolumeManifests, name)
			if len(cur.RetainedHomeVolumeManifests) == 0 {
				cur.RetainedHomeVolumeManifests = nil
			}
		}
		return true, nil
	}); err != nil {
		ui.Warnf("failed to clear the retained-replacement record for volume %q: %v", name, err)
	}
}

// clearRetainedReplacement drops name and its seed-manifest entry from cur.
func clearRetainedReplacement(cur *state.HomeState, name string) {
	cur.RetainedHomeVolumes = withoutRetainedVolume(cur.RetainedHomeVolumes, name)
	if cur.RetainedHomeVolumeManifests == nil {
		return
	}
	delete(cur.RetainedHomeVolumeManifests, name)
	if len(cur.RetainedHomeVolumeManifests) == 0 {
		cur.RetainedHomeVolumeManifests = nil
	}
}

// withoutRetainedVolume returns names without target, preserving order and
// returning nil when none remain.
func withoutRetainedVolume(names []string, target string) []string {
	var kept []string
	for _, name := range names {
		if name != target {
			kept = append(kept, name)
		}
	}
	return kept
}

// releaseRetainedVolume clears every project's retained-replacement record that
// names name, once that volume was removed. Best-effort: the volume is already
// gone, so a scan or record failure only warns.
func releaseRetainedVolume(name string, ui termio.Logger) {
	_, retained, err := state.VolumeReferenceScans()
	if err != nil {
		ui.Warnf("could not scan the project state for retained-volume records: %v", err)
		return
	}
	for _, k := range retained[name] {
		clearRetainedRecord(k, name, ui)
	}
}

// reuseRetainedReplacement returns the replacement name a volume edit should
// reuse: the most recently recorded retained replacement that still resolves,
// together with the stale records naming gone volumes. It is read-only so a
// dry run writes no state; the caller clears the stale records on the real
// path. Any lookup error other than not-found fails closed with the record
// intact, so a transient failure can never strand a kept volume unprotected.
func reuseRetainedReplacement(
	ctx context.Context,
	client msb.Client,
	st *state.HomeState,
	ui termio.Logger,
) (string, []string, error) {
	var stale []string
	var reusable string
	for _, name := range slices.Backward(st.RetainedHomeVolumes) {
		if name == "" {
			continue
		}
		if _, err := client.GetVolume(ctx, name); err == nil {
			if reusable == "" {
				reusable = name
			}
			continue
		} else if !msb.IsVolumeNotFound(err) {
			return "", nil, fmt.Errorf("checking the retained replacement volume %q: %w", name, err)
		}
		ui.Warnf("the retained replacement volume %q no longer exists", name)
		stale = append(stale, name)
	}
	if reusable == "" {
		return "", stale, nil
	}
	ui.Infof(
		"reusing the retained replacement volume %q of a failed edit; its existing files are left unchanged",
		reusable,
	)
	return reusable, stale, nil
}
