package image

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
)

// TestNodeDockerfileAsksForNodeInTheManagedBase pins the created Dockerfile:
// the managed base with the node marker, which the marker parser recognizes as
// the final-stage injection point and nothing else.
func TestNodeDockerfileAsksForNodeInTheManagedBase(t *testing.T) {
	require.Equal(t, "FROM "+managedBaseRef+":latest\n"+NodeMarker+"\n", NodeDockerfile)
	p := parseProjectDockerfile([]byte(NodeDockerfile))
	require.True(t, p.referencesImage(managedBaseRef))
	require.True(t, p.hasNodeMarker)
	require.Equal(t, 0, p.nodeMarkerAt)
	require.False(t, p.asksDocker())
}

func TestPluginRecipeQuotesTheNodeMarker(t *testing.T) {
	recipe, err := os.ReadFile("../../../docs/recipes/opencode-plugin-dependencies.md")
	require.NoError(t, err)
	require.Contains(t, string(recipe), NodeMarker)
}

// TestRenderDockerfileNodeDockerfileCarriesNode pins the rendered shape of the
// created Dockerfile: the runner copies the pinned node tool tree at the
// marker, and no plain-text node install remains.
func TestRenderDockerfileNodeDockerfileCarriesNode(t *testing.T) {
	a, ok := agent.Lookup("opencode2")
	require.True(t, ok)
	s := mustRender(t, a, []byte(NodeDockerfile), dockerOff)
	require.Contains(t, s, "FROM "+toolbaseStageAlias+" AS "+nodeStageAlias)
	final := finalStage(t, s)
	require.NotContains(t, final, NodeMarker)
	require.Contains(t, final, nodeMergeBlock())
}
