package journeys

import (
	"fmt"
	"strings"
)

// codexAgentName is codex's registered agent name.
const codexAgentName = "codex"

// codexAuthPath is codex's login file, home-relative.
const codexAuthPath = ".codex/auth.json"

// codexConfigPath is codex's config file, home-relative.
const codexConfigPath = ".codex/config.toml"

const codexModelVerbositySetting = "model_verbosity"

// codexStubSnippet is the launcher snippet that merges the stub provider into
// codex's config.toml; the launcher merges only snippets named config*.toml.
const codexStubSnippet = "config-journeys-stub.toml"

// codexStatusLineMarker is codex's live status line, the model item followed by
// the working directory. Codex shows a provisional startup composer before that
// line appears; an Enter typed there only records a submission intent instead of
// sending the prompt, and Ctrl-D is ignored while the draft has text.
const codexStatusLineMarker = "· " + guestWorkspace

// codexHarness points codex at the stub through a config.toml snippet the
// launcher merges in: a Responses-API provider at the stub, selected with the
// stub model. Its config.toml is a reserved home target and -c overrides switch
// codex into its embedded mode, so the snippet is the route. auth.json holds a
// dummy API key, so codex skips its sign-in screen.
var codexHarness = Harness{
	Stub: StubSetup{
		HomeFiles: func(string) map[string]string {
			return map[string]string{codexAuthPath: jsonObject(map[string]string{"OPENAI_API_KEY": stubProviderAPIKey})}
		},
		Snippets: func(addr string) map[string]string {
			return map[string]string{codexStubSnippet: codexStubConfig(addr, "")}
		},
	},
	Learn: &LearnFacts{
		HostConfig: func(addr string) map[string]string {
			token := fmt.Sprintf("experimental_bearer_token = %q\n", stubProviderAPIKey)
			return map[string]string{codexConfigPath: codexStubConfig(addr, token)}
		},
		// A ChatGPT login: no static value for the seed to rewrite.
		HostLoginStore: map[string]string{codexAuthPath: `{"auth_mode":"chatgpt"}`},
		// The read-back derives <PROVIDERID>_API_KEY from the inline token, and
		// the seed and the write-back replace it with codex's env_key.
		CredentialEnvVar:             stubCredentialEnvVar,
		CredentialReference:          `env_key = "` + stubCredentialEnvVar + `"`,
		ProviderConfigInVM:           true,
		ManagedConfigKeys:            []string{"model_provider", "base_url"},
		ManagedConfigHoldsCredential: true,
	},
	Drive: Driving{
		ReadyMarker: codexStatusLineMarker,
		// codex writes through its exec_command tool, a shell command line.
		WriteFileCall: func(guestPath, content string) ToolCall {
			return codexShellCall("printf %s " + shellQuote(content) + " > " + shellQuote(guestPath))
		},
		ShellCall:  codexShellCall,
		ResumeArgs: []string{"resume", "--last"},
		QuestionCall: func(question string) ToolCall {
			return ToolCall{Name: "request_user_input", Arguments: mustJSON(map[string]any{
				"questions": []map[string]any{{
					"id":       "choice",
					"header":   "Choice",
					"question": question,
					"options": []map[string]any{
						{"label": "Yes", "description": "go on"},
						{"label": "No", "description": "stop"},
					},
				}},
			})}
		},
	},
	Login: &LoginFacts{
		// `codex login` starts the ChatGPT browser login: a callback server on
		// port 1455 in the VM and no paste fallback. codex answers a callback
		// it cannot complete with its error page.
		BrowserCommand: "codex login",
		CallbackMarker: "Codex Sign-in",
		// codex's API-key login; it takes the key only from a pipe, not a
		// terminal.
		StoreLogin: func(key string) string {
			return "printf %s " + shellQuote(key) + " | codex login --with-api-key"
		},
		Status:       "codex login status",
		SignInMarker: "Choose how you want to use Codex",
	},
	MCP: &MCPFacts{
		Snippets: func(name, url string) map[string]string {
			return map[string]string{codexMCPSnippet: fmt.Sprintf("[mcp_servers.%s]\nurl = %q\n", name, url)}
		},
		LoginArgs: func(name string) []string { return []string{"mcp", "login", name} },
	},
}

// codexMCPSnippet is the launcher snippet that declares the login journey's
// MCP server in codex's config.toml.
const codexMCPSnippet = "config-journeys-mcp.toml"

// codexShellCall is codex's tool call that runs command.
func codexShellCall(command string) ToolCall {
	return ToolCall{Name: "exec_command", Arguments: jsonObject(map[string]string{"cmd": command})}
}

// codexStubConfig renders the config.toml fragment that selects the stub
// provider at addr, with providerLines added to the provider's table. Go's %q stands in for TOML string escaping, which holds for
// its inputs only: ASCII identifiers and an http URL with no control characters.
func codexStubConfig(addr, providerLines string) string {
	return fmt.Sprintf(`model = %q
model_provider = %q

[model_providers.%s]
name = %q
base_url = %q
wire_api = "responses"
%s
[features]
# Offers the question tool outside plan mode, so a journey's turn can ask.
default_mode_request_user_input = true
`, stubProviderModel, stubProviderID, stubProviderID, stubProviderID, addr+"/v1", providerLines)
}

// shellQuote quotes s as one POSIX shell word.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
