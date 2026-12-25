package journeys

import (
	"fmt"
	"path"
	"strings"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// claudeCodeAgentName is claude-code's registered agent name.
const claudeCodeAgentName = "claude-code"

// The host settings.json the strict-seed journey seeds: a model name and a
// literal key, synthetic and recognisable so a leak check can search for it.
const (
	claudeSeedSettingsRelPath = ".claude/settings.json"
	claudeSeedModelName       = "claude-journeys-model"
	claudeSeedKeyValue        = "sk-ant-journeysSyntheticKeyNeverReal0123456789"
)

// claudeCodeHarness points claude-code at the stub through its environment: the
// Messages endpoint, a bearer token (an auth token skips the custom-API-key
// approval an ANTHROPIC_API_KEY asks for), the stub's main and small models, and
// no nonessential traffic. Its settings.json is a reserved home target, so the
// environment is the only route. The token is a dummy the stub never checks, so a
// plain env var is fine for it; a real credential would go through the secret
// mechanism. acceptEdits lets the Write tool run without a
// permission prompt. Its onboarding and workspace-trust state come from the
// startup smoke's seeds (driver.Spec.Seeds).
var claudeCodeHarness = Harness{
	Stub: StubSetup{
		Env: func(addr string) map[string]string {
			env := claudeCodeStubEndpoint(addr)
			env["ANTHROPIC_AUTH_TOKEN"] = stubProviderAPIKey
			return env
		},
	},
	Login: &LoginFacts{
		BrowserCommand: "claude auth login",
		// Provider auth answers only after exchanging the code. With no
		// egress the expected page reports failure, unlike the MCP callback.
		CallbackMarker: "Sign-in was canceled or failed.",
		StopKeys:       []byte{driver.CtrlC},
		// claude-code has no shell command that stores a login, so the journey
		// writes the store its Console /login leaves (2.1.334): an OAuth token
		// profile under ~/.config/anthropic, not primaryApiKey. Offline, a
		// token there counts as signed in.
		StoreLogin:   claudeCodeStoreLogin,
		Status:       "claude auth status",
		SignInMarker: "Not logged in",
	},
	MCP: &MCPFacts{
		// claude-code reads its servers from the project's .mcp.json, and a
		// settings snippet approves them without the per-project prompt.
		ProjectFiles: func(name, url string) map[string]string {
			return map[string]string{".mcp.json": mustJSON(map[string]any{
				"mcpServers": map[string]any{name: map[string]any{"type": "http", "url": url}},
			})}
		},
		Snippets: func(string, string) map[string]string {
			return map[string]string{claudeCodeMCPSnippet: `{"enableAllProjectMcpServers": true}`}
		},
		// run passes LaunchArgs before any subcommand, so the sign-in runs in
		// the shell.
		LoginCommand: func(name string) string { return "claude mcp login " + shellQuote(name) },
		// claude-code sends OAuth credentials only over TLS (loopback exempt).
		TLS: true,
	},
	Learn: &LearnFacts{
		// The strict seed reaches settings.json through its reviewed policy: the
		// model stays and the literal key becomes the ${ANTHROPIC_API_KEY}
		// placeholder of a secret scoped to the Anthropic host.
		HostConfig: func(string) map[string]string {
			return map[string]string{claudeSeedSettingsRelPath: `{
  "model": "` + claudeSeedModelName + `",
  "env": {"ANTHROPIC_API_KEY": "` + claudeSeedKeyValue + `"}
}
`}
		},
		HostLoginStore: map[string]string{
			claudeSubscriptionLoginStoreRelPath: claudeSubscriptionLoginStore,
		},
		CredentialEnvVar:             "ANTHROPIC_API_KEY",
		ManagedConfigKeys:            []string{claudeSeedModelName},
		ManagedConfigHoldsCredential: true,
	},
	Drive: Driving{
		LaunchArgs: []string{"--permission-mode", "acceptEdits"},
		QuestionCall: func(question string) ToolCall {
			return ToolCall{Name: "AskUserQuestion", Arguments: mustJSON(map[string]any{
				"questions": []map[string]any{{
					"question":    question,
					"header":      "Choice",
					"multiSelect": false,
					"options": []map[string]any{
						{"label": "Yes", "description": "go on"},
						{"label": "No", "description": "stop"},
					},
				}},
			})}
		},
		WriteFileCall: func(guestPath, content string) ToolCall {
			return ToolCall{Name: "Write", Arguments: writeToolArguments("file_path", guestPath, content)}
		},
		ShellCall: func(command string) ToolCall {
			return ToolCall{Name: "Bash", Arguments: jsonObject(map[string]string{"command": command})}
		},
		ResumeArgs: []string{continueFlag},
	},
}

// The files of claude-code's OAuth login profile, home-relative: the active
// profile's name, its configuration, and its token.
const (
	claudeCodeActiveProfilePath = ".config/anthropic/active_config"
	claudeCodeProfilePath       = ".config/anthropic/configs/default.json"
	claudeCodeCredentialsPath   = ".config/anthropic/credentials/default.json"
)

// claudeCodeLoginLifetimeSeconds is how long the stored token stays unexpired.
const claudeCodeLoginLifetimeSeconds = 24 * 60 * 60

// claudeCodeStoreLogin is the shell command that writes claude-code's login as
// its Console /login leaves it: the onboarding state in ~/.claude.json and an
// OAuth token profile whose access token is secret. The organization,
// workspace, and client IDs are synthetic.
func claudeCodeStoreLogin(secret string) string {
	profile := mustJSON(map[string]any{
		"version": "1.0", "organization_id": "00000000-0000-4000-8000-000000000001",
		"workspace_id": "wrkspc_journeys",
		"authentication": map[string]any{
			"type": "user_oauth", "client_id": "00000000-0000-4000-8000-000000000002",
		},
		"created_by": "claude-code",
	})
	credentials := mustJSON(map[string]any{
		"version": "1.0", "type": "oauth_token", "access_token": secret, "refresh_token": secret + "-refresh",
		"expires_at": "EXPIRES_AT", "scope": "user:inference user:profile", "created_by": "claude-code",
	})
	beforeExpiry, afterExpiry, _ := strings.Cut(credentials, `"EXPIRES_AT"`)
	expiresAt := fmt.Sprintf("$(( ($(date +%%s) + %d) * 1000 ))", claudeCodeLoginLifetimeSeconds)
	return strings.Join([]string{
		"mkdir -p ~/" + path.Dir(claudeCodeProfilePath) + " ~/" + path.Dir(claudeCodeCredentialsPath),
		shellWriteLine(driver.ClaudeCodeSmokeConfig, driver.ClaudeCodeConfigPath),
		"printf %s default > ~/" + claudeCodeActiveProfilePath,
		shellWriteLine(profile, claudeCodeProfilePath),
		"printf '%s%s%s\\n' " + shellQuote(beforeExpiry) + ` "` + expiresAt + `" ` + shellQuote(afterExpiry) +
			" > ~/" + claudeCodeCredentialsPath,
	}, " && ")
}

// shellWriteLine is the shell command that writes content and a newline to the
// home-relative path, passing content as an argument so printf leaves it as is.
func shellWriteLine(content, homePath string) string {
	return "printf '%s\\n' " + shellQuote(content) + " > ~/" + homePath
}

// claudeCodeStubEndpoint points claude-code at the stub without a credential:
// the Messages endpoint, the stub's main and small models, and no
// nonessential traffic.
func claudeCodeStubEndpoint(addr string) map[string]string {
	return map[string]string{
		"ANTHROPIC_BASE_URL":                       addr,
		"ANTHROPIC_MODEL":                          stubProviderModel,
		"ANTHROPIC_SMALL_FAST_MODEL":               stubTitleModel,
		"ANTHROPIC_DEFAULT_HAIKU_MODEL":            stubTitleModel,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
	}
}

// claudeCodeMCPSnippet is the launcher settings snippet that approves the
// project's MCP servers.
const claudeCodeMCPSnippet = "settings-journeys-mcp.json"
