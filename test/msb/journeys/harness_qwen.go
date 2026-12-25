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
		LaunchArgs:       []string{"--approval-mode", "yolo"},
		ResumeArgs:       []string{continueFlag},
		Diagnostics:      qwenDiagnostics,
		ReplyDiagnostics: qwenDiagnostics,
		QuestionCall: func(question string) ToolCall {
			return ToolCall{Name: "ask_user_question", Arguments: questionToolArguments(question)}
		},
		WriteFileCall: func(guestPath, content string) ToolCall {
			return ToolCall{Name: "write_file", Arguments: writeToolArguments("file_path", guestPath, content)}
		},
	},
}

// qwenDiagnostics prints each session's metadata and a content-free view of its
// newest transcript records, so a stalled turn shows what Qwen recorded without
// putting prompts or model output into the test log.
const qwenDiagnostics = `echo '== Qwen runtime'; qwen --version 2>/dev/null; ` +
	`printf 'shell TERM=%s size=' "$TERM"; stty size 2>/dev/null || true; ` +
	`if [ -n "${QWEN_JOURNEYS_STUB_KEY:-}" ]; then echo 'Qwen stub-key env=present'; else echo 'Qwen stub-key env=absent'; fi; ` +
	`sessions="$(qwen sessions list --json --limit 10 2>/dev/null)"; ` +
	`printf '%s\n' "$sessions" | jq -c --arg cwd "$PWD" 'select(.cwd == $cwd) | {sessionId,startTime,mtime,cwd,gitBranch}' 2>/dev/null; ` +
	`printf '%s\n' "$sessions" | jq -c --arg cwd "$PWD" 'select(.cwd == $cwd)' 2>/dev/null | while IFS= read -r session; do ` +
	`session_id="$(printf '%s\n' "$session" | jq -r '.sessionId // empty')"; ` +
	`file="$(printf '%s\n' "$session" | jq -r '.filePath // empty')"; ` +
	`if [ -n "$file" ] && [ -r "$file" ]; then ` +
	`echo "== Qwen session $session_id events (content omitted)"; ` +
	`jq -c 'select(.type != "system" or .subtype == "turn_result" or .subtype == "agent_retry") | {timestamp,type,subtype,model,modelId:(.executionContext.modelId // null),toolStatus:(.toolCallResult.status // null),turnState:(.systemPayload.state // null),stopReason:(.systemPayload.stopReason // null),errorCode:(.systemPayload.error.code // null),partKinds:([.message.parts[]? | if has("functionCall") then "functionCall" elif has("functionResponse") then "functionResponse" elif has("text") then "text" else "other" end] | unique)}' "$file" | tail -n 20; ` +
	`else echo "== Qwen session $session_id transcript unavailable"; fi; ` +
	`done`

// qwenStubSettings renders the settings.json fragment that selects an OpenAI
// provider at addr. envKey names the variable the key is read from, so the file
// itself holds no credential. Follow-up suggestions and managed memory are off:
// their background requests carry tools, so the stub would count them as turns.
func qwenStubSettings(addr string) string {
	return fmt.Sprintf(`{
  "modelProviders": {
    "openai": [
      {"id": %[1]q, "name": %[1]q, "baseUrl": %[2]q, "envKey": %[3]q}
    ]
  },
  "security": {"auth": {"selectedType": "openai"}},
  "model": {"name": %[1]q},
  "telemetry": {"enabled": false},
  "ui": {"enableFollowupSuggestions": false},
  "memory": {"enableManagedAutoMemory": false, "enableManagedAutoDream": false}
}`, stubProviderID, addr+"/v1", qwenStubEnvVar)
}
