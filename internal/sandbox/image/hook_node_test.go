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
