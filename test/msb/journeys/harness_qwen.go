package journeys

import "fmt"

const qwenAgentName = "qwen-code"

// qwenStubEnvVar is the process environment variable qwen reads the provider
// key from, named by the snippet's envKey. The key reaches the VM only through
// the launcher env file, which the read-back never reads back.
const qwenStubEnvVar = "QWEN_JOURNEYS_STUB_KEY"

// qwenStubSnippet is the launcher settings snippet the merge writes into
// ~/.qwen/settings.json, the merged-config target.
const qwenStubSnippet = "settings-journeys.json"

// qwenHarness points qwen at the stub through an OpenAI model provider whose
// envKey names the dummy key in the launcher env file, selects that provider,
// and approves the write tool so the turn writes without a prompt. qwen resumes
// the most recent session for the workspace with --continue.
var qwenHarness = Harness{
	Stub: StubSetup{
		Env: func(string) map[string]string {
			return map[string]string{qwenStubEnvVar: stubProviderAPIKey}
		},
		Snippets: func(addr string) map[string]string {
			return map[string]string{qwenStubSnippet: qwenStubSettings(addr)}
		},
	},
	Drive: Driving{
		LaunchArgs: []string{"--approval-mode", "yolo"},
		ResumeArgs: []string{continueFlag},
		WriteFileCall: func(guestPath, content string) ToolCall {
			return ToolCall{Name: "write_file", Arguments: writeToolArguments("file_path", guestPath, content)}
		},
	},
}

// qwenStubSettings renders the settings.json fragment that selects an OpenAI
// provider at addr. envKey names the variable the key is read from, so the file
// itself holds no credential.
func qwenStubSettings(addr string) string {
	return fmt.Sprintf(`{
  "modelProviders": {
    "openai": [
      {"id": %[1]q, "name": %[1]q, "baseUrl": %[2]q, "envKey": %[3]q}
    ]
  },
  "security": {"auth": {"selectedType": "openai"}},
  "model": {"name": %[1]q},
  "telemetry": {"enabled": false}
}`, stubProviderID, addr+"/v1", qwenStubEnvVar)
}
