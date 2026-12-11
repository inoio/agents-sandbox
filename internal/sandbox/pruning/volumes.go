package pruning

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// VolumeReport summarizes a PruneVolumes run.
type VolumeReport struct {
	VolumesPruned int
	Details       []StaleEntry
}

// PruneVolumes prunes home volumes no kept project VM references: a home volume
// is reclaimed when its slug has no kept VM, it is older than the prune age, and
// neither a project state file nor an adoption claim owns it. When a slug's last
// home volume is removed, its state file is removed too, so the state file never
// outlives the volume it references.
func PruneVolumes(
	ctx context.Context,
	pruneState PruneState,
	dryRun bool,
	ui termio.Reporter,
) (VolumeReport, error) {
	report := VolumeReport{VolumesPruned: 0, Details: nil}
	client := msb.Get()
	handles, err := client.ListVolumes(ctx)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="report is still its zero value at this point, so returning a fresh zero VolumeReport is identical"
		return report, err
	}
	exists := countVolumesByKey(handles)
	references, err := state.HomeVolumeReferences()
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="report is still its zero value at this point, so returning a fresh zero VolumeReport is identical"
		return report, err
	}
	root, err := state.ReadRootState()
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="report is still its zero value at this point, so returning a fresh zero VolumeReport is identical"
		return report, err
	}
	owners := volumeOwners(references, volume.AdoptionClaims(root))
	removed := pruneHomeVolumes(ctx, client, handles, pruneState, owners, dryRun, ui, &report)
	if !dryRun {
		removeStateForGoneKeys(ui, removed, exists)
	}
	return report, nil
}

// countVolumesByKey returns how many home volumes each project/agent key
// currently has.
func countVolumesByKey(handles []msb.VolumeHandle) map[state.Key]int {
	exists := map[state.Key]int{}
	for _, handle := range handles {
		artifact := naming.ParseHomeVolumeName(handle.Name())
		if artifact.Slug != "" {
			exists[state.Key{Slug: artifact.Slug, Agent: artifact.Agent}]++
		}
	}
	return exists
}

// pruneHomeVolumes removes the home volumes of slugs with no kept VM that are
// older than the prune age, and records the number removed per project/agent key.
// A volume a project state file references, or an adoption claim owns, is kept
// and warned about instead, so prune can never delete a volume (for example one a
// pending adoption preserves) that a current owner still points at.
func pruneHomeVolumes(
	ctx context.Context,
	client msb.Client,
	handles []msb.VolumeHandle,
	pruneState PruneState,
	owners map[string][]state.Key,
	dryRun bool,
	ui termio.Reporter,
	report *VolumeReport,
) map[state.Key]int {
	removed := map[state.Key]int{}
	for _, handle := range handles {
		name := handle.Name()
		volumeArtifact := naming.ParseHomeVolumeName(name)
		if volumeArtifact.Slug == "" {
			continue
		}
		key := state.Key{Slug: volumeArtifact.Slug, Agent: volumeArtifact.Agent}
		if pruneState.keepsVolume(key) {
			continue
		}
		if !volumeOlderThan(handle.CreatedAt(), pruneState.Age) {
			continue
		}
		if len(owners[name]) > 0 {
			ui.Warnf("keeping home volume %s: still owned by %s", name, state.FormatKeys(owners[name]))
			continue
		}
		if !dryRun {
			if err := client.RemoveVolume(ctx, name); err != nil {
				ui.Warnf("failed to remove home volume %s: %v", name, err)
				continue
			}
			removed[key]++
		}
		report.VolumesPruned++
		report.Details = append(report.Details, StaleEntry{
			Type:     StaleTypeVolume,
			Name:     name,
			Slug:     volumeArtifact.Slug,
			StaleFor: time.Since(handle.CreatedAt()),
			Digest:   volumeArtifact.Digest,
		})
	}
	return removed
}

// removeStateForGoneKeys removes the state file for keys whose last home volume
// was removed in this run, so the state file never outlives the volume it
// references. The count guard holds back a key with a surviving volume (for
// example one a failed removal left behind); the state-content guard holds back
// a key whose state names a home volume, so a volume created since the prune
// snapshot — committed to the state under the home lock — is never orphaned.
// Keys are visited in a stable order so a skipped key never determines
// whether a later one is processed.
func removeStateForGoneKeys(ui termio.Reporter, removed, exists map[state.Key]int) {
	for _, key := range slices.SortedFunc(maps.Keys(removed), compareStateKey) {
		if removed[key] < exists[key] {
			continue
		}
		if err := removeHomeStateIf(key, stateHasNoHomeVolume); err != nil {
			ui.Warnf("failed to remove state file for key (slug %s, agent %s): %v", key.Slug, key.Agent, err)
		}
	}
}

// stateHasNoHomeVolume reports whether a state records no home volume, settled
// or pending recovery. Only such a state can be removed without orphaning a
// volume: a recorded volume is always kept by the referenced-volume guard, so a
// state that names one is never the state of a key whose volumes were all
// removed.
func stateHasNoHomeVolume(cur *state.HomeState) bool {
	return cur.HomeVolume == "" && cur.RecoveredHomeVolume == ""
}

// compareStateKey orders project keys by slug then agent.
func compareStateKey(a, b state.Key) int {
	if c := strings.Compare(a.Slug, b.Slug); c != 0 {
		return c
	}
	return strings.Compare(a.Agent, b.Agent)
}

func RenderVolumeReport(ui termio.UI, r VolumeReport, dryRun bool) {
	ui.Outf("%s %d home volume(s)", pruneReportPrefix(dryRun), r.VolumesPruned)
	for _, d := range r.Details {
		ui.Verbosef("  %s (%s)", d.Name, d.Slug)
	}
}
