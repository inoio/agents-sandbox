package firstrun

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestConsentPatternSpellsTheExactKeys(t *testing.T) {
	t.Parallel()

	require.Equal(t, "mcp.srv.**",
		consentPattern(transfer.DeclarablePath{Path: []string{"mcp", "srv"}, Container: true}))
	require.Equal(t, "theme", consentPattern(transfer.DeclarablePath{Path: []string{"theme"}, Container: false}))
}
