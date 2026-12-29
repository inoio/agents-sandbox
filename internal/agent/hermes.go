package agent

import (
	"context"
	"path/filepath"
	"strings"
)

// hermesName is the canonical registry name of the Hermes Agent profile.
const hermesName = "hermes"

// hermesConfigFileName is the YAML settings file Hermes reads from its home.
const hermesConfigFileName = "config.yaml"

// hermesCheckout is where the installer clones the pinned release tag.
const hermesCheckout = "/opt/agents-sandbox/hermes"

// hermesBuildHome is the home the installer provisions at build time. It holds
// what has to survive outside the sandbox home volume: the managed Python and
// Node tool store, the uv cache, and the dependency environments under
// installs/.
const hermesBuildHome = "/opt/agents-sandbox/hermes-home"

// hermesGuestHome is the home Hermes runs with inside the sandbox: the same
// path as mounts.VMHomeDir plus "/.hermes", so Hermes' config, sessions,
// memories, and skills live on the persistent home volume the launcher
// provisions into. TestHermesGuestHomeMatchesMountsVMHomeDir pins the equality.
const hermesGuestHome = "/home/dev/.hermes"

// hermesBundledLauncher is the launcher the installer writes inside the
// checkout; the shim installed into toolBin execs it.
const hermesBundledLauncher = hermesCheckout + "/.hermes/bin/hermes"

// hermesLauncherShim replaces the launcher the installer publishes. It keeps
// user state in $HERMES_HOME (the home volume) and links the baked tool store,
// uv cache, and dependency environments into it, so a fresh home volume starts
// Hermes without reinstalling its dependencies — which the installer would
// otherwise do, because Hermes keys dependency state per home.
const hermesLauncherShim = `printf '%s\n' ` +
	`'#!/bin/sh' ` +
	`'home="${HERMES_HOME:-$HOME/.hermes}"' ` +
	`'mkdir -p "$home"' ` +
	`'for d in tools cache installs; do [ -e "$home/$d" ] || ln -s "` + hermesBuildHome + `/$d" "$home/$d"; done' ` +
	`'exec ` + hermesBundledLauncher + ` "$@"' ` +
	`> /opt/agents-sandbox/bin/hermes && chmod 755 /opt/agents-sandbox/bin/hermes`

// hermesLauncherGuard fails the build, with a clear message, when the installer
// no longer places its launcher at hermesBundledLauncher. The shim hard-codes
// that path, so a silent upstream layout change would otherwise surface only at
// runtime.
const hermesLauncherGuard = ` && { test -x ` + hermesBundledLauncher +
	` || { echo "hermes: bundled launcher missing at ` + hermesBundledLauncher + ` (install layout changed)" >&2; exit 1; }; }`

// hermesBuildOnlyPaths are the checkout and store trees the installer
// populates but nothing reads once the image is built: the test suite, the
// docs site, the desktop/bootstrap source (the built products live in
// ui-tui/dist and hermes_cli/web_dist), and the build-time uv cache (uv
// hardlinks from it into installs/, so removing it keeps the venv working).
// The blobless .git clone is safe too: the installer's completion tail writes
// install-stamp.json, which version_info reads before git, skipping its git
// cross-check when .git is absent — so `hermes --version` still reports the
// pinned release. optional-skills is deliberately kept: the skills hub reads
// it.
var hermesBuildOnlyPaths = []string{
	hermesCheckout + "/.git",
	hermesCheckout + "/tests",
	hermesCheckout + "/website",
	hermesCheckout + "/apps",
	hermesBuildHome + "/cache/uv",
}

// hermesPruneCommand removes hermesBuildOnlyPaths; it is appended after the
// launcher guard so a failed install never reaches it.
var hermesPruneCommand = "rm -rf " + strings.Join(hermesBuildOnlyPaths, " ")

type hermesProfile struct{}

func (hermesProfile) Name() string          { return hermesName }
func (hermesProfile) ConfigDirName() string { return "hermes" }
func (hermesProfile) Experimental() bool    { return true }

func (hermesProfile) ImageSpec() ImageSpec {
	return ImageSpec{
		BinaryName: hermesName,
		VersionArg: versionArgFor(hermesName),
		// Hermes publishes no binary: its official installer clones the pinned
		// release tag and provisions a Python/Node tool store, then writes a
		// launcher carrying absolute interpreter paths. Checkout and store
		// therefore live under toolDir, outside /home/dev, which the sandbox
		// home volume covers at runtime; OwnedToolPaths makes the runner copy
		// the checkout and tool store with --chown=dev:dev because Hermes
		// keeps its dependency ledger and bytecode markers there, while
		// keeping bin and its launcher root-owned. --non-interactive skips the setup
		// wizard and the gateway service install, and the browser/computer-use
		// tools are dropped because the runner image carries no desktop stack for
		// them. libatomic1 is installed for the installer's own package manager,
		// which would otherwise reach for apt through sudo, which the tool base
		// does not have; whether the provisioned tool store needs it again at
		// runtime is tracked in the spec's open risks.
		AgentEnv: map[string]string{"HERMES_HOME": hermesGuestHome},
		InstallCommand: `apt-get update && apt-get install -y --no-install-recommends git libatomic1 && rm -rf /var/lib/apt/lists/* && ` +
			`curl -fsSL https://hermes-agent.nousresearch.com/install.sh -o /tmp/hermes-install.sh && ` +
			`bash /tmp/hermes-install.sh --commit "v$HERMES_VERSION" --dir ` + hermesCheckout + ` ` +
			`--hermes-home ` + hermesBuildHome + ` --non-interactive --skip-browser --skip-computer-use && ` +
			hermesLauncherShim + hermesLauncherGuard + ` && ` + hermesPruneCommand,
		// The agent stage installs no node: Hermes' installer provisions the
		// node build its TUI and web products need into its own tool store.
		RequiresNode:   false,
		OwnedToolPaths: []string{hermesCheckout, hermesBuildHome},
		// The managed Node.js Hermes provisions links libatomic.so.1 on glibc,
		// and the runner copies only the tool tree from the agent stage (which
		// installed libatomic1 for the installer's own package manager), so the
		// runner's base must carry the library too. The managed base installs
		// libatomic1; a custom base is verified at build time and fails naming
		// the library if absent.
		RuntimeLibs: []string{"libatomic.so.1"},
	}
}

func (hermesProfile) LatestVersion(ctx context.Context) (string, error) {
	return latestHermesVersion(ctx)
}
func (hermesProfile) NewerThan(a, b string) (bool, error) { return newerVersionThan(a, b) }

func (hermesProfile) SnippetPattern() string { return "config*.yaml" }
func (hermesProfile) VMConfigPath(home string) string {
	return filepath.Join(home, ".hermes", hermesConfigFileName)
}
func (hermesProfile) ConfigFileNames() []string { return []string{hermesConfigFileName} }

func (hermesProfile) ProvisionRules() []ProvisionRule {
	return []ProvisionRule{
		// Settings only: credentials live in ~/.hermes/.env and the rest of the
		// home is runtime state (state.db, sessions, memories), which belongs to
		// the sandbox, not to the host.
		{Dir: ".hermes", Patterns: []string{hermesConfigFileName}},
	}
}

// ReadBackPaths declares Hermes' settings file and its dotenv: the settings
// file is a config fact, the .env holds the static provider keys.
func (hermesProfile) ReadBackPaths() []string {
	return []string{".hermes/config.yaml", ".hermes/.env"}
}

func (hermesProfile) CredentialProbes() []string { return nil }

func (hermesProfile) AttachCommand(_ string, args []string) string {
	parts := []string{"hermes"}
	parts = append(parts, shellQuoteArgs(args)...)
	return strings.Join(parts, " ")
}

func (hermesProfile) VersionCmd() string { return "hermes --version" }
func (hermesProfile) ParseVersion(stdout string) (string, error) {
	return extractSemverFromOutput(stdout)
}
