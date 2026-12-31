// Package guest holds the identity of the accounts the launcher uses inside the
// project VM.
package guest

// DefaultUser is the unprivileged account the agent and its setup run as.
const DefaultUser = "dev"

// RootUser is the VM root account, used for privileged setup steps.
const RootUser = "root"

// HelperPath is the absolute path of the runner image's guest helper binary,
// which the launcher invokes directly through msb.Exec/ExecStream.
const HelperPath = "/opt/agents-sandbox/libexec/agents-sandbox-guest"

// Exit codes of guest helper invocations.
const (
	ExitOK         = 0
	ExitFailure    = 1
	ExitUsage      = 2
	ExitConnect    = 3
	ExitTimeout    = 4
	ExitHTTPStatus = 5
)
