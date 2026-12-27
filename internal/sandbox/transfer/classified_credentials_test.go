package transfer

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClassifiedCredentialsNamesTheTokensOfARefusedFile(t *testing.T) {
	t.Parallel()
	content := `{"unknown":true,"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/mcp",` +
		`"headers":{"Authorization":"Bearer tok-AAAAAAAAAAAA"}}}}}`

	credentials := ClassifiedCredentials(opencode2TransferPolicy(), ".config/opencode/opencode.jsonc", []byte(content))

	require.Len(t, credentials, 1)
	require.Equal(t, "MCP_JIRA_TOKEN", credentials[0].EnvVar)
	require.Equal(t, "tok-AAAAAAAAAAAA", credentials[0].Value)
}
