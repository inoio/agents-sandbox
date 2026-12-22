package volume

import (
	"context"
	"fmt"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// removalUI is the role set RemoveVolumes needs: confirm the destructive action
// and report each removed volume. It is narrower than termio.UI.
type removalUI interface {
	termio.Confirmer
	termio.Logger
}

// RemoveVolumes removes the named private home volumes. Unless force is set, it
// refuses when any name is still owned by a project state reference or an
// adoption claim (including a malformed/checkout-less claim), listing the
// owners, so a project's recorded home is never silently orphaned. It prompts
// for confirmation after the ownership guard passes and confirms each removed
// volume on the UI.
func RemoveVolumes(ctx context.Context, names []string, force bool, ui removalUI) error {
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
		if err := msb.Get().RemoveVolume(ctx, name); err != nil {
			return fmt.Errorf("remove volume %q: %w", name, err)
		}
		ui.Infof("removed home volume %q", name)
	}
	return nil
}

// refuseOwnedVolumes returns an error naming every requested volume that a
// project state file or adoption claim (including a malformed/checkout-less
// claim) still owns, so the caller can decide to force the removal explicitly.
func refuseOwnedVolumes(names []string, ownership *VolumeOwnership) error {
	var refused []string
	for _, name := range names {
		owners := ownership.OwnersOf(name)
		if len(owners) == 0 {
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
