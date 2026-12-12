package readback

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// opencode2ProviderDocument is a quoted JSONC copy of the journey's
// opencodeProviderDocument: an OpenAI-compatible provider on the host gateway,
// an inline key the read-back classifies, the main and small model, and the
// stub as the only enabled provider.
const opencode2ProviderDocument = `{
  "provider": {
    "stub": {
      "npm": "@ai-sdk/openai-compatible",
      "options": {
        "baseURL": "http://host.microsandbox.internal:4000/v1",
        "apiKey": "sk-stub-not-a-real-key"
      },
      "models": {"stub": {}, "stub-title": {}}
    }
  },
  "model": "stub/stub",
  "small_model": "stub/stub-title",
  "enabled_providers": ["stub"]
}`

// opencode2PermissionV1Example is the quoted JSONC copy of the v1 permission
// example in docs/configuration/agent.md.
const opencode2PermissionV1Example = `{
  "permission": {
    "*": "allow",
    "read": {
      "*": "allow",
      "*.env": "deny",
      "*.envrc": "deny"
    }
  }
}`

// opencode2PermissionV2Example is the quoted JSONC copy of the v2 permission
// example in docs/configuration/agent.md.
const opencode2PermissionV2Example = `{
  "permissions": [
    {"action": "external_directory", "resource": "*", "effect": "allow"},
    {"action": "websearch", "resource": "*", "effect": "allow"},
    {"action": "read", "resource": "*.env", "effect": "deny"},
    {"action": "read", "resource": "*.envrc", "effect": "deny"}
  ],
  "websearch": {"provider": "random"}
}`

func TestTransferOpencode2WholeConfigs(t *testing.T) {
	t.Run("journey provider document", func(t *testing.T) {
		result := Transfer(TransferRequest{
			Path:    "opencode.jsonc",
			Content: []byte(opencode2ProviderDocument),
			Agent:   "opencode2",
		})
		require.Empty(t, result.Refusals)
		require.NotNil(t, result.Content)
	})

	for name, document := range map[string]string{
		"v1 permission example": opencode2PermissionV1Example,
		"v2 permission example": opencode2PermissionV2Example,
	} {
		t.Run(name, func(t *testing.T) {
			result := Transfer(TransferRequest{
				Path:    "opencode.jsonc",
				Content: []byte(document),
				Agent:   "opencode2",
			})
			require.Empty(t, result.Refusals)
			require.NotNil(t, result.Content)
		})
	}

	t.Run("local MCP only", func(t *testing.T) {
		result := Transfer(TransferRequest{
			Path:    "opencode.jsonc",
			Content: []byte(`{"mcp":{"local":{"type":"local","command":["run"],"enabled":true}}}`),
			Agent:   "opencode2",
		})
		require.Equal(t, []TransferRefusalReason{ReasonUnsupportedPath}, transferTestReasons(result.Refusals))
		require.Nil(t, result.Content)
	})
}

func TestTransferOpencode2ParserProbeCases(t *testing.T) {
	cases := []struct {
		name    string
		content string
		reason  TransferRefusalReason
	}{
		{
			name:    "comments and trailing commas",
			content: "{\n // note\n \"$schema\": \"https://opencode.ai/config.json\",\n}",
		},
		{name: "leading BOM", content: "\ufeff{}"},
		{name: "final line comment", content: `{"$schema":"https://opencode.ai/config.json"}// note`},
		{name: "unquoted key", content: `{a: 1}`, reason: ReasonInvalidSyntax},
		{name: "single-quoted string", content: `{'a': 'b'}`, reason: ReasonInvalidSyntax},
		{
			name:    "duplicate key",
			content: `{"$schema":"https://opencode.ai/config.json","$schema":"https://opencode.ai/config.json"}`,
			reason:  ReasonAmbiguousDocument,
		},
		{name: "trailing data", content: `{} {}`, reason: ReasonInvalidSyntax},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			result := Transfer(TransferRequest{
				Path:    "opencode.jsonc",
				Content: []byte(testCase.content),
				Agent:   "opencode2",
			})
			if testCase.reason == "" {
				require.Empty(t, result.Refusals)
				require.NotNil(t, result.Content)
				return
			}
			require.Equal(t, []TransferRefusalReason{testCase.reason}, transferTestReasons(result.Refusals))
			require.Nil(t, result.Content)
		})
	}
}
