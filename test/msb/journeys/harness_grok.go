package journeys

import "fmt"

// grokAgentName is grok-build's registered agent name.
const grokAgentName = "grok-build"

// grokStubSnippet is the launcher snippet that merges the stub model into
// grok's config.toml; the launcher merges only snippets named config*.toml.
const grokStubSnippet = "config-journeys.toml"

// grokHarness points grok at the stub through a config.toml snippet: a
// chat-completions model at the stub, selected as the default. grok's write
// tool takes the file as `file_path`; a wrong key is a tool error the turn
// survives, so only the file check notices.
var grokHarness = Harness{
	Stub: StubSetup{
		Snippets: func(addr string) map[string]string {
			return map[string]string{grokStubSnippet: grokStubConfig(addr)}
		},
	},
	Drive: Driving{
		LaunchArgs:     []string{"--model", stubProviderID},
		ResumeArgs:     []string{continueFlag},
		AnimatedDialog: true,
		QuestionCall: func(question string) ToolCall {
			return ToolCall{Name: "ask_user_question", Arguments: questionToolArguments(question)}
		},
		WriteFileCall: func(guestPath, content string) ToolCall {
			return ToolCall{Name: "write", Arguments: writeToolArguments("file_path", guestPath, content)}
		},
		ReplyDiagnostics: `ls -l "$HOME/.grok/leader.sock" 2>&1; echo "--- sessions"; ls -la "$HOME/.grok/sessions" 2>&1 | tail -20`,
	},
}

// grokStubConfig renders the config.toml fragment that selects the stub model
// at addr. grok otherwise titles a session with a built-in model while still
// declaring the session_title tool, which the stub's side-request rule would
// mistake for a turn, so a stub-title entry serves that request by model. go's
// %q stands in for TOML string escaping, which holds for its inputs only: ASCII
// identifiers and an http URL with no control characters.
func grokStubConfig(addr string) string {
	return fmt.Sprintf(`[models]
default = %[1]q
session_summary = %[2]q

[model.%[1]s]
model = %[1]q
base_url = %[3]q
api_key = %[4]q
context_window = 32768

[model.%[2]s]
model = %[2]q
base_url = %[3]q
api_key = %[4]q
context_window = 32768

[ui]
permission_mode = "always-approve"
`, stubProviderID, stubTitleModel, addr+"/v1", stubProviderAPIKey)
}
