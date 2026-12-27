package firstrun

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSecretScreenNamesEachVariableOnceInOrder(t *testing.T) {
	t.Parallel()
	screen := secretScreen(nil).
		with("ZED", "first-value").
		with("ABLE", " second-value\n").
		with("SHORT", strings.Repeat("s", minimumSecretLength-1)).
		with("ZED", "third-value")

	require.Equal(t, []string{"ABLE", "ZED"},
		screen.variablesIn([]byte("first-value second-value third-value sssssss")))
	require.Empty(t, screen.variablesIn([]byte("sssssss")))
}
