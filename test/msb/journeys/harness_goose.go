package journeys

const gooseAgentName = "goose"

// gooseHarness points goose at the stub through its OpenAI provider. Every
// setting comes from the launcher env file, which outranks config.yaml: the
// startup smoke's goose snippet selects a local Ollama provider, so a snippet
// of goose's own could lose the provider key to it. goose reads the host and
// key from the environment anyway.
//
// ResumeHolder is 2: goose's `session --resume` picks the most recently created
// session, so that client must hold the journey's final prompt.
var gooseHarness = Harness{
	Stub: StubSetup{
		Env: func(addr string) map[string]string {
			return map[string]string{
				"GOOSE_PROVIDER":               "openai",
				"GOOSE_MODEL":                  stubProviderID,
				"GOOSE_MODE":                   "auto",
				"GOOSE_TELEMETRY_ENABLED":      "false",
				"GOOSE_DISABLE_SESSION_NAMING": "true",
				"OPENAI_API_KEY":               stubProviderAPIKey,
				"OPENAI_HOST":                  addr,
			}
		},
	},
	Drive: Driving{
		ResumeHolder: 2,
		ResumeArgs:   []string{"session", "--resume", "--history"},
		Diagnostics:  gooseDiagnostics,
		WriteFileCall: func(guestPath, content string) ToolCall {
			return ToolCall{Name: "write", Arguments: writeToolArguments("path", guestPath, content)}
		},
	},
}

// gooseDiagnostics prints goose's resolved provider and the newest log, so a
// turn that never reaches the stub shows why it did not. goose writes its logs
// under a date subdirectory (`logs/<component>/<date>/<timestamp>.log`), so the
// newest file is found recursively rather than with a bare glob, which would
// name the directory and make `tail` fail.
const gooseDiagnostics = `goose info 2>&1 | head -40; ` +
	`find /home/dev/.local/state/goose/logs -type f -name '*.log' -printf '%T@ %p\n' 2>/dev/null | ` +
	`sort -rn | head -1 | cut -d' ' -f2- | ` +
	`while read -r f; do echo "== $f"; tail -c 8000 "$f"; done`
