package volume

import (
	"context"
	"fmt"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// confirmLoggerUI is the role set confirmation prompts that report their
// outcome need: confirm the action and report the result.
type confirmLoggerUI interface {
	termio.Confirmer
	termio.Logger
}

// RemoveVolumes removes the named private home volumes. Unless force is set, it
// refuses when any name is still owned by a project state reference or an
// adoption claim (including a malformed/checkout-less claim), listing the
// owners, so a project's recorded home is never silently orphaned. A volume
// whose only owners are retained-replacement records is not refused: naming it
// is the documented release of that record, which the removal clears. It
// prompts for confirmation after the ownership guard passes and confirms each
// removed volume on the UI.
func RemoveVolumes(ctx context.Context, names []string, force bool, ui confirmLoggerUI) error {
	if !force {
		ownership, err := LoadVolumeOwnership()
		if err != nil {
			return fmt.Errorf("check volume ownership: %w", err)
		}
		if err := refuseOwnedVolumes(names, ownership); err != nil {
			return err
		}
	}
	if err := termio.ConfirmAction(ui, fmt.Sprintf("Remove %d home volume(s)?", len(names))); err != nil {
		return err
	}
	for _, name := range names {
		if err := RemoveVolume(ctx, msb.Get(), name, ui); err != nil {
			return fmt.Errorf("remove volume %q: %w", name, err)
		}
		ui.Infof("removed home volume %q", name)
	}
	return nil
}

// RemoveVolume removes name from the runtime and releases every project state's
// retained-replacement record naming it. A failed removal leaves the records
// intact; release is best-effort because the volume is already gone, so a scan
// or record failure only warns.
func RemoveVolume(ctx context.Context, client msb.Client, name string, ui termio.Logger) error {
	if err := client.RemoveVolume(ctx, name); err != nil {
		return err
	}
	releaseRetainedVolume(name, ui)
	return nil
}

// refuseOwnedVolumes returns an error naming every requested volume that a
// project state file or adoption claim (including a malformed/checkout-less
// claim) still owns, so the caller can decide to force the removal explicitly.
// A volume whose only owners are retained-replacement records is not refused:
// the record is the launcher's own pending keep of a failed edit, not a
// dependency, and naming the volume in `volume remove` is how it is released
// (the removal clears it).
func refuseOwnedVolumes(names []string, ownership *VolumeOwnership) error {
	var refused []string
	for _, name := range names {
		owners := ownership.OwnersOf(name)
		if len(owners) == 0 {
			continue
		}
		if allRetainedReplacement(owners) {
			continue
		}
		labels := make([]string, 0, len(owners))
		for _, owner := range owners {
			labels = append(labels, owner.Label())
		}
		refused = append(refused, fmt.Sprintf("%s (owned by %s)", name, strings.Join(labels, ", ")))
	}
	if len(refused) == 0 {
		return nil
	}
	return fmt.Errorf(
		"refusing to remove volume(s) still owned by a project: %s; "+
			"re-run with --force to remove anyway",
		strings.Join(refused, "; "),
	)
}

// allRetainedReplacement reports whether owners are all retained-replacement
// records.
func allRetainedReplacement(owners []Owner) bool {
	for _, owner := range owners {
		if owner.Kind != OwnerRetainedReplacement {
			return false
		}
	}
	return len(owners) > 0
}
