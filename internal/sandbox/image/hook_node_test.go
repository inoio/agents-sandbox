package image

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNodeDockerfileAddsNodeToTheManagedBase(t *testing.T) {
	require.True(t, parseProjectDockerfile([]byte(NodeDockerfile)).referencesImage(managedBaseRef))
	require.True(t, strings.HasSuffix(NodeDockerfile, "\n"+NodeBlock))
}

func TestNodeBlockInstallsUnlessNodeNpmAndNpxAreThere(t *testing.T) {
	require.Contains(t, NodeBlock,
		"RUN command -v node >/dev/null && command -v npm >/dev/null && command -v npx >/dev/null || {")
}

func TestNodeBlockInstallsThePinnedNodeOnBothArchitectures(t *testing.T) {
	require.Contains(t, NodeBlock, "NODE_VERSION="+nodeVersion+";")
	require.Contains(t, NodeBlock, "x86_64) NODE_ARCH=x64 ;;")
	require.Contains(t, NodeBlock, "aarch64) NODE_ARCH=arm64 ;;")
	require.Contains(
		t,
		NodeBlock,
		"https://nodejs.org/dist/${NODE_VERSION}/node-${NODE_VERSION}-linux-${NODE_ARCH}.tar.gz",
	)
	require.NotContains(t, NodeBlock, "nodejs npm")
}

func TestPluginRecipeQuotesTheOfferedNodeInstall(t *testing.T) {
	recipe, err := os.ReadFile("../../../docs/recipes/opencode-plugin-dependencies.md")
	require.NoError(t, err)
	_, install, found := strings.Cut(NodeBlock, "\n")
	require.True(t, found)
	require.Contains(t, string(recipe), install)
}

// Only apt over plain HTTP gets through a proxy whose CA the project body does not trust.
func TestDebianNodeBlockIsTheAptInstall(t *testing.T) {
	require.Equal(t, "# node for imported hooks and commands (added by agents-sandbox)\n"+
		"RUN command -v node >/dev/null && command -v npm >/dev/null && command -v npx >/dev/null || "+
		"{ apt-get update && "+
		"apt-get install -y --no-install-recommends nodejs npm && rm -rf /var/lib/apt/lists/*; }\n", DebianNodeBlock)
	require.True(t, parseProjectDockerfile([]byte(DebianNodeDockerfile)).referencesImage(managedBaseRef))
	require.True(t, strings.HasSuffix(DebianNodeDockerfile, "\n"+DebianNodeBlock))
}
