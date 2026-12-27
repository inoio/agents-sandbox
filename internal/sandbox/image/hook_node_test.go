package image

import (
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
