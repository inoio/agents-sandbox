package analyser

import (
	"fmt"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// ManagedEffect is the managed-config comparison a write-back is judged
// against: the recorded launch baseline and the merged effect a candidate would
// install in its layer.
type ManagedEffect interface {
	// Baseline returns the recorded snapshot, not a rescan, and its recorded
	// state (missing, empty, present, or unrecordable).
	Baseline() (merged []byte, baselineState state.LearnBaselineState, err error)
	// Proposed folds the candidate into its resolved layer and returns the
	// merged document plus the decoded paths the candidate layer owns. A path a
	// higher layer overrides is not owned by the candidate and is pruned from
	// the written delta.
	Proposed(name string, content []byte) (merged []byte, owned [][]string, err error)
}

// managedConfigEffect adapts the recorded baseline and the resolved layers to
// ManagedEffect. It lives in analyser, which already imports readback and may
// import reprovision; reprovision must not import analyser or readback.
type managedConfigEffect struct {
	baseline      []byte
	baselineState state.LearnBaselineState
	layers        reprovision.ManagedConfigLayers
}

// newManagedConfigEffect builds the comparison for one agent's managed config.
func newManagedConfigEffect(
	baseline []byte,
	baselineState state.LearnBaselineState,
	layers reprovision.ManagedConfigLayers,
) ManagedEffect {
	return managedConfigEffect{
		baseline:      baseline,
		baselineState: baselineState,
		layers:        layers,
	}
}

// NewManagedConfigEffect exposes the adapter to the learn package, which
// resolves the layers but cannot construct an unexported analyser type.
func NewManagedConfigEffect(
	baseline []byte,
	baselineState state.LearnBaselineState,
	layers reprovision.ManagedConfigLayers,
) ManagedEffect {
	return newManagedConfigEffect(baseline, baselineState, layers)
}

// Baseline returns the recorded snapshot and the state its capture recorded.
func (e managedConfigEffect) Baseline() ([]byte, state.LearnBaselineState, error) {
	return e.baseline, e.baselineState, nil
}

// Proposed folds the candidate into the layer the layering resolved for it. A
// candidate whose layer index is outside the resolved set is a programming
// error, never a silently empty merge.
func (e managedConfigEffect) Proposed(name string, content []byte) ([]byte, [][]string, error) {
	layers := append([]configmerge.SnippetLayer(nil), e.layers.Layers...)
	if e.layers.CandidateAt < 0 || e.layers.CandidateAt >= len(layers) {
		return nil, nil, fmt.Errorf(
			"managed config candidate layer %d is outside the %d resolved layers",
			e.layers.CandidateAt,
			len(layers),
		)
	}
	layers[e.layers.CandidateAt].CandidateName = name
	layers[e.layers.CandidateAt].Candidate = content
	merged, ownership, err := configmerge.BuildLayers(e.layers.ConfigPath, e.layers.Pattern, layers)
	if err != nil {
		return nil, nil, fmt.Errorf("merge the managed config candidate: %w", err)
	}
	return merged.Content, candidateOwnedPaths(ownership, e.layers.CandidateAt), nil
}

// candidateOwnedPaths returns the decoded paths whose winning layer is the
// candidate's, in the ownership map's stable encoding order.
func candidateOwnedPaths(ownership configmerge.Ownership, candidateAt int) [][]string {
	var owned [][]string
	for _, path := range configmerge.OwnedPaths(ownership) {
		if ownership[ownedPathKey(path)] == candidateAt {
			owned = append(owned, path)
		}
	}
	return owned
}

// ownedPathKey encodes a decoded key path unambiguously, with a length prefix
// per segment, matching the encoding configmerge.Ownership keys use.
func ownedPathKey(path []string) string {
	var key strings.Builder
	for _, segment := range path {
		fmt.Fprintf(&key, "%d:%s", len(segment), segment)
	}
	return key.String()
}
