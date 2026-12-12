package analyser

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// managedLayerDirs writes one snippet file per directory and returns the dirs
// in layer order.
func managedLayerDirs(t *testing.T, files ...map[string]string) []string {
	t.Helper()
	dirs := make([]string, 0, len(files))
	for _, entries := range files {
		dir := t.TempDir()
		for name, content := range entries {
			testutil.WriteFile(t, dir, name, content)
		}
		dirs = append(dirs, dir)
	}
	return dirs
}

// managedLayers builds the resolved layer set from the snippet directories; the
// last directory is the candidate layer.
func managedLayers(dirs []string, candidateAt int) reprovision.ManagedConfigLayers {
	layers := make([]configmerge.SnippetLayer, 0, len(dirs))
	for _, dir := range dirs {
		layers = append(layers, configmerge.SnippetLayer{Dir: dir})
	}
	return reprovision.ManagedConfigLayers{
		ConfigPath:  ".config/opencode/opencode.jsonc",
		Pattern:     "opencode.jsonc",
		Layers:      layers,
		CandidateAt: candidateAt,
		DropInAt:    -1,
	}
}

func TestManagedEffectReturnsTheRecordedBaseline(t *testing.T) {
	baseline := []byte(`{"model":"baseline/model"}`)
	effect := newManagedConfigEffect(baseline, state.LearnBaselinePresent, managedLayers(nil, 0))

	content, baselineState, err := effect.Baseline()
	require.NoError(t, err)
	require.Equal(t, baseline, content)
	require.Equal(t, state.LearnBaselinePresent, baselineState)
}

func TestManagedEffectFoldsTheCandidateIntoItsLayer(t *testing.T) {
	dirs := managedLayerDirs(t,
		map[string]string{"opencode.jsonc": `{"model":"generic/model"}`},
		map[string]string{},
	)
	effect := newManagedConfigEffect(nil, state.LearnBaselineEmpty, managedLayers(dirs, 1))

	merged, owned, err := effect.Proposed("opencode.jsonc", []byte(`{"snapshot":true}`))
	require.NoError(t, err)
	require.Contains(t, string(merged), "generic/model")
	require.Contains(t, string(merged), "snapshot")
	require.Equal(t, [][]string{{"snapshot"}}, owned)
}

func TestManagedEffectReportsOnlyTheCandidateOwnedPaths(t *testing.T) {
	dirs := managedLayerDirs(t,
		map[string]string{},
		map[string]string{},
		map[string]string{"opencode.jsonc": `{"default_agent":"build"}`},
	)
	// Layers are generic, per-slug (the candidate), then project.
	effect := newManagedConfigEffect(nil, state.LearnBaselineEmpty, managedLayers(dirs, 1))

	merged, owned, err := effect.Proposed(
		"opencode.jsonc",
		[]byte(`{"default_agent":"plan","snapshot":true}`),
	)
	require.NoError(t, err)
	require.Contains(t, string(merged), `"default_agent": "build"`)
	require.Contains(t, string(merged), "snapshot")
	require.Equal(t, [][]string{{"snapshot"}}, owned)
}

func TestManagedEffectRefusesACandidateOutsideTheResolvedLayers(t *testing.T) {
	effect := newManagedConfigEffect(nil, state.LearnBaselineEmpty, managedLayers([]string{t.TempDir()}, 3))

	_, _, err := effect.Proposed("opencode.jsonc", []byte(`{}`))
	require.Error(t, err)
}

func TestManagedEffectSubstitutesTheOnDiskCandidate(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "opencode.jsonc"), []byte(`{"snapshot":true}`), 0o600))
	effect := newManagedConfigEffect(nil, state.LearnBaselineEmpty, managedLayers([]string{dir}, 0))

	merged, owned, err := effect.Proposed("opencode.jsonc", []byte(`{"default_agent":"build"}`))
	require.NoError(t, err)
	require.NotContains(t, string(merged), "snapshot")
	require.Equal(t, [][]string{{"default_agent"}}, owned)
}
