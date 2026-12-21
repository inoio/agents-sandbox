package volume

import (
	"context"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// PreviewHomeVolume resolves, read-only, the home volume a run would use and
// whether it would have to be created. It shares resolveHomeVolumePlan with
// ResolveHomeVolume, so the two cannot drift, and performs no write: no
// volume is created, no state is repaired, and nothing is prefilled.
//
// A lookup error on the recorded volume that is not true absence is returned
// rather than reported as "would create", matching the real run's fail-closed
// check. The recovery candidate is looked up only when state does not identify
// a volume to reuse or an adoption marker to resolve.
//
// The create branch reports an empty name: a fresh volume's name embeds a
// timestamp (HomeVolumeName), so a preview can only name a volume it would
// reuse.
func PreviewHomeVolume(
	ctx context.Context,
	client msb.Client,
	k state.Key,
	findLiveHome func() (string, error),
) (string, bool, error) {
	plan, err := resolveHomeVolumePlan(ctx, client, k, findLiveHome)
	if err != nil {
		return "", false, err
	}
	if plan.decision == homeDecisionCreate {
		return "", true, nil
	}
	return plan.volume, false, nil
}
