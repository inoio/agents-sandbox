package journeys

import "fmt"

const mistralVibeAgentName = "mistral-vibe"

// vibeStubSnippet is the launcher snippet the merge writes into
// ~/.vibe/config.toml, the merged-config target.
const vibeStubSnippet = "config-journeys.toml"

// vibeStubEnvVar names the environment variable vibe reads the provider key
// from, named by the provider's api_key_env_var, so config.toml holds no key.
const vibeStubEnvVar = "VIBE_JOURNEYS_STUB_KEY"

// vibeHarness points vibe at the stub through an OpenAI-style provider whose
// key comes from the launcher env file, selects that model, approves the write
// tool, and continues the folder's last session.
var vibeHarness = Harness{
	Stub: StubSetup{
		Env: func(string) map[string]string {
			return map[string]string{vibeStubEnvVar: stubProviderAPIKey}
		},
		Snippets: func(addr string) map[string]string {
			return map[string]string{vibeStubSnippet: vibeStubConfig(addr)}
		},
	},
	Drive: Driving{
		ResumeArgs:     []string{continueFlag},
		AnimatedDialog: true,
		QuestionCall: func(question string) ToolCall {
			return ToolCall{Name: "ask_user_question", Arguments: mustJSON(map[string]any{
				"questions": []map[string]any{{
					"question": question,
					"options": []map[string]any{
						{"label": "Yes", "description": "go on"},
						{"label": "No", "description": "stop"},
					},
				}},
			})}
		},
		WriteFileCall: func(guestPath, content string) ToolCall {
			return ToolCall{Name: "write_file", Arguments: writeToolArguments("path", guestPath, content)}
		},
	},
}

// vibeStubConfig renders the config.toml fragment that selects the stub. The
// provider reads its key from the named environment variable, so the file holds
// no credential.
func vibeStubConfig(addr string) string {
	return fmt.Sprintf(`active_model = %[1]q
default_approval_policy = "auto-approve"

[[providers]]
name = %[1]q
api_base = %[2]q
api_key_env_var = %[3]q
api_style = "openai"

[models.%[1]s]
name = %[1]q
provider = %[1]q
alias = %[1]q
`, stubProviderID, addr+"/v1", vibeStubEnvVar)
}
