package agent

import "strings"

// ImageSpec carries the structured bits needed to bake an agent into the runner
// image: the binary name used for image provenance, the version build ARG, env
// vars to set in the image (e.g., to disable runtime auto-update), the install
// command, whether the agent needs Node.js present at install and runtime (true
// only for npm-installed node bundles), and which tool-tree paths the runner
// hands to its dev user.
type ImageSpec struct {
	// BinaryName is the executable name used for image provenance (the
	// agentAdoptionBlock command -v probe and the agent-source file), not the
	// version probe.
	BinaryName     string
	VersionArg     string
	AgentEnv       map[string]string
	InstallCommand string
	RequiresNode   bool
	// OwnedToolPaths are absolute paths under /opt/agents-sandbox that the
	// agent writes into at runtime (Hermes keeps a dependency ledger and
	// bytecode markers in its checkout) and that must belong to dev. The
	// renderer copies each of them with --chown=dev:dev and copies
	// /opt/agents-sandbox/bin root-owned, so launcher binaries stay
	// root-owned. An agent declaring owned paths places every non-owned file
	// under bin. Empty leaves the whole tree root-owned.
	OwnedToolPaths []string
	// RuntimeLibs are shared libraries the agent's provisioned runtime links at
	// run time. The runner copies only the agent's tool tree into the project's
	// base, so a system library the runtime links is absent unless the base
	// provides it (Hermes's managed Node.js links libatomic.so.1 on glibc). The
	// renderer verifies each in the final stage and fails the build naming it, so
	// a custom base that lacks one fails at build time instead of when the agent
	// launches. The check is glibc-only; musl bases are skipped. Agents that need
	// none leave it nil.
	RuntimeLibs []string
}

// versionArgFor derives the Docker build ARG name for an agent from its name,
// e.g. "opencode" -> "OPENCODE_VERSION", "claude-code" -> "CLAUDE_CODE_VERSION".
func versionArgFor(name string) string {
	return strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_VERSION"
}
