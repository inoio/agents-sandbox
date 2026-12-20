package learnapply

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestObservationFindingsMoveAnExposedClaudeKeyIntoASecretWithItsFollowUp(t *testing.T) {
	t.Parallel()

	finding := exposedKeyFindingFor(t, exposedClaudeKey)

	require.Len(t, finding.Writes, 2)
	require.Equal(t, "ANTHROPIC_API_KEY", finding.Writes[0].Secret().EnvVar)
	require.Nil(t, finding.Writes[0].HomeFile())
	require.True(t, finding.Writes[1].RendersTextOnly())
	require.Equal(t, "Run /logout once.", finding.Writes[1].Text)
}

// TestObservationFindingsMoveAKeyOutOfAKeptRenewingLoginAndSaySo: a store the
// launcher keeps at startup cannot take the placeholder, so the proposal keeps
// its store write and adds the one-time instruction to remove the key in the VM.
func TestObservationFindingsMoveAKeyOutOfAKeptRenewingLoginAndSaySo(t *testing.T) {
	t.Parallel()
	key := exposedCodexKey
	key.FollowUp = "Remove OPENAI_API_KEY from ~/.codex/auth.json inside the VM."

	finding := exposedKeyFindingFor(t, key)

	require.Len(t, finding.Writes, 3)
	require.Equal(t, "OPENAI_API_KEY", finding.Writes[0].Secret().EnvVar)
	require.NotNil(t, finding.Writes[1].HomeFile())
	require.True(t, finding.Writes[2].RendersTextOnly())
	require.Equal(t, key.FollowUp, finding.Writes[2].Text)
}
