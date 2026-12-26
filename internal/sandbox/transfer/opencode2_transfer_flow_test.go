package transfer

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/modelsdev"
)

// journeyProviderDocument mirrors the journeys' opencodeProviderDocument: an
// OpenAI-compatible stub provider behind the host gateway with an inline key.
const journeyProviderDocument = `{"provider":{"stub":{"npm":"@ai-sdk/openai-compatible",` +
	`"options":{"baseURL":"http://host.microsandbox.internal:41234/v1","apiKey":"sk-stub-not-a-real-key"},` +
	`"models":{"stub":{},"stub-title":{}}}},"model":"stub/stub","small_model":"stub/stub-title",` +
	`"enabled_providers":["stub"]}`

// docsV1Permissions and docsV2Permissions are quoted JSONC copies of the two
// permission examples in docs/configuration/agent.md.
const (
	docsV1Permissions = `{
  // .agents-sandbox/opencode/opencode-permissions.json5
  "permission": {
    "*": "allow",
    "read": {
      "*": "allow",
      "*.env": "deny",
      "*.envrc": "deny",
    },
  },
}`
	docsV2Permissions = `{
  // .agents-sandbox/opencode2/opencode-permissions.json5
  "permissions": [
    { "action": "external_directory", "resource": "*", "effect": "allow" },
    { "action": "websearch", "resource": "*", "effect": "allow" },
    { "action": "read", "resource": "*.env", "effect": "deny" },
    { "action": "read", "resource": "*.envrc", "effect": "deny" },
  ],
  "websearch": { "provider": "random" },
}`
	// realConfigShape is the measured real config's structure (Task 0 §3) with
	// stand-in values: every path has a row except the local MCP server.
	realConfigShape = `{
  "$schema": "https://opencode.ai/config.json",
  "provider": {
    "local": {
      "npm": "@ai-sdk/openai-compatible",
      "name": "Local",
      "options": { "baseURL": "http://127.0.0.1:1234/v1", "setCacheKey": true },
      "models": {
        "qwen3": {
          "name": "Qwen 3", "family": "gpt", "attachment": false, "reasoning": true, "tool_call": true,
          "cost": { "input": 0, "output": 0 }, "limit": { "context": 131072, "output": 8192 },
          "modalities": { "input": ["text"], "output": ["text"] }, "interleaved": { "field": "reasoning_content" }
        }
      }
    }
  },
  "disabled_providers": ["openrouter"],
  "compaction": { "auto": true, "prune": true, "reserved": 20000 },
  "formatter": false, "lsp": false, "snapshot": true, "share": "disabled", "shell": "bash",
  "default_agent": "build",
  "mcp": { "tools": { "type": "local", "command": ["npx", "-y", "some-mcp"], "enabled": true, "timeout": 5000 } }
}`
)

func TestTransferOpencode2WholeConfigs(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document     string
		userPatterns []string
		want         []TransferReason
	}{
		"journey provider document":   {document: journeyProviderDocument, want: nil},
		"docs v1 permission example":  {document: docsV1Permissions, want: nil},
		"docs v2 permissions example": {document: docsV2Permissions, want: nil},
		"real config shape refuses on its local MCP server": {
			document: realConfigShape, want: []TransferReason{ReasonUnsupportedPath},
		},
		"real config shape with the MCP server authorized": {
			document: realConfigShape, userPatterns: []string{"mcp.**"}, want: nil,
		},
		"a reference in a display name is expanded by opencode2, so it refuses": {
			document: `{"provider":{"local":{"name":"{env:HOME}"}}}`,
			want:     []TransferReason{ReasonUnauthorizedReference},
		},
		"a rule with an effect outside the domain": {
			document: `{"permissions":[{"action":"read","resource":"*","effect":"maybe"}]}`,
			want:     []TransferReason{ReasonValueOutsideDomain},
		},
		"a code selector in npm": {
			document: `{"provider":{"local":{"npm":"file:../../evil"}}}`,
			want:     []TransferReason{ReasonValueOutsideDomain},
		},
		"a shell with a token argument": {
			document: `{"shell":"/opt/whatever --token x"}`,
			want:     []TransferReason{ReasonValueOutsideDomain},
		},
		"a formatter object configures commands": {
			document: `{"formatter":{"x":{"command":["y"]}}}`,
			want:     []TransferReason{ReasonValueOutsideDomain},
		},
		"an unknown default agent": {
			document: `{"default_agent":"no-such-agent"}`,
			want:     []TransferReason{ReasonValueOutsideDomain},
		},
		"a model without a provider": {
			document: `{"model":"gpt-4o"}`,
			want:     []TransferReason{ReasonValueOutsideDomain},
		},
		"a provider id with a slash": {
			document: `{"provider":{"a/b":{}}}`,
			want:     []TransferReason{ReasonValueOutsideDomain},
		},
		"a permission resource with a curl basic-auth pair": {
			document: `{"permissions":[{"action":"execute","resource":"curl -u alice:s3cretpass *","effect":"allow"}]}`,
			want:     []TransferReason{ReasonExcludedPath},
		},
		"a user-authorized MCP url with schemeless userinfo": {
			document:     `{"mcp":{"remote":{"type":"remote","url":"alice:s3cretpass@mcp.example.com/mcp"}}}`,
			userPatterns: []string{"mcp.**"},
			want:         []TransferReason{ReasonExcludedPath},
		},
		"a user-authorized MCP url without userinfo": {
			document:     `{"mcp":{"remote":{"type":"remote","url":"mcp.example.com/mcp"}}}`,
			userPatterns: []string{"mcp.**"},
			want:         nil,
		},
		"a remote MCP server with a plain header": {
			document:     `{"mcp":{"remote":{"type":"remote","url":"https://mcp.example.com/mcp","headers":{"A":"b"}}}}`,
			userPatterns: []string{"mcp.**"},
			want:         nil,
		},
		"a remote MCP server with a cookie header": {
			document:     `{"mcp":{"remote":{"type":"remote","url":"https://mcp.example.com/mcp","headers":{"Cookie":"b"}}}}`,
			userPatterns: []string{"mcp.**"},
			want:         []TransferReason{ReasonMCPHeaderUnsupported},
		},
	} {
		result := opencode2Seed(t, test.document, test.userPatterns...)

		require.Equal(t, test.want, reasonsOrNil(result.Refusals), name)
		require.Equal(t, test.want == nil, result.Content != nil, name)
	}
}

func TestTransferOpencode2RecordsTheJourneyKeyAsAStaticCredential(t *testing.T) {
	t.Parallel()

	walk := walkTransfer(opencode2TransferPolicy(), true, TransferRequest{
		Path: opencode2ConfigPath, Content: []byte(journeyProviderDocument), Policy: opencode2TransferPolicy(),
		Direction: TransferSeed,
	})

	require.Empty(t, walk.refusals)
	require.Equal(t, []staticLocation{{
		path: []string{"provider", "stub", "options", "apiKey"}, value: "sk-stub-not-a-real-key",
		binding: CredentialBinding{
			KeyHeaders: modelsdev.KeyHeaders(),
			Provider:   "stub",
			EnvVar:     "STUB_API_KEY",
			Hosts:      []string{"host.microsandbox.internal"},
			Host:       "host.microsandbox.internal",
		},
	}}, walk.statics)
	require.True(t, walk.automatic)
}

func reasonsOrNil(refusals []TransferRefusal) []TransferReason {
	if len(refusals) == 0 {
		return nil
	}
	return reasons(refusals)
}
