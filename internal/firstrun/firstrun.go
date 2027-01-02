// Package firstrun owns the first-run learn-mode flow: whether to offer the menu
// and what the agent's host config looks like (the decision), the menu itself,
// and the UC4 seed that copies the host config into the managed per-slug scope.
package firstrun

import (
	"fmt"
	"os"
	"slices"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// Choice is the first-run path the user picks (the hub's vocabulary).
type Choice string

const (
	// ChoiceLearnByUsing starts a learning session with no host seed (UC1).
	ChoiceLearnByUsing Choice = "learn-by-using"
	// ChoiceLearnFromHost seeds the per-slug scope from the host config first (UC4).
	ChoiceLearnFromHost Choice = "learn-from-host"
	// ChoiceManual configures it by hand, opting into raw host provisioning.
	ChoiceManual Choice = "configure-it-myself"
)

// Facts is what the decision needs about this checkout and agent. Facts holds no
// credential value: HostFiles lists paths and HostSourceHash hashes their
// contents, so nothing secret crosses this boundary.
type Facts struct {
	Agent string
	// Slug is the repo slug: the per-slug scope and the decision key.
	Slug string
	// ManagedConfig is true when a managed config layer already exists for the
	// agent, so the first run has nothing to offer.
	ManagedConfig bool
	// HostFiles are the agent's host config files the seed would read; empty
	// means the host has no setup for the agent.
	HostFiles []string
	// HostSourceHash hashes HostFiles' home-relative paths and contents; empty
	// when HostFiles is empty.
	HostSourceHash string
	// InstructionFiles are the agent's host instruction files the seed would
	// copy (HostInstructionFiles); the seed plans them again from the host. They
	// count as a host setup for the offer but are not in HostSourceHash, so
	// editing one does not re-arm the decision.
	InstructionFiles []string
	Prior            state.FirstRunRecord
	// LearnEnabled is the experimental gate: with it off the menu is never
	// offered and the run proceeds with defaults.
	LearnEnabled bool
	// StrictTransfer selects the strict config transfer for an agent with a
	// reviewed transfer policy; off, every agent seeds through the heuristic.
	StrictTransfer bool
	reopenSetup    bool
	// seedConflict keeps a reopened setup from importing the config,
	// instructionConflict from copying instruction files.
	seedConflict        error
	instructionConflict error
	rawProvisioning     bool
}

// Gates are the experimental switches the first run honours.
type Gates struct {
	// Learn is learn mode: experimental.learn-mode, or an explicit setup request.
	Learn bool
	// StrictTransfer is experimental.strict-config-transfer.
	StrictTransfer bool
}

// Offer reports whether the first-run menu should be shown: learn mode is
// on, no managed config exists, and either no decision or one whose
// source hash no longer matches. A decided run whose host config is unchanged
// stays quiet; a host-config change re-arms it exactly once (the next decision
// records the new hash). An undecided run has an empty Prior.Choice.
func Offer(f Facts) bool {
	if !f.LearnEnabled {
		return false
	}
	if f.reopenSetup {
		return true
	}
	if f.ManagedConfig {
		return false
	}
	if f.Prior.Choice == "" {
		return true
	}
	return f.Prior.SourceHash != f.HostSourceHash
}

// HasHostSetup reports whether the host has anything for the seed to copy: a
// config file or an instruction file.
func (f Facts) HasHostSetup() bool {
	return len(f.HostFiles) > 0 || len(f.InstructionFiles) > 0
}

// BuildFacts assembles the facts the first-run decision needs for agentName in
// slug: whether a managed config layer already exists, the agent's host config
// files and their source hash, its host instruction files, and any prior
// decision. hostHome is the host
// user's home the provision rules read from; learnEnabled is the experimental
// learn gate; paths resolves the per-slug user scope. An agent name the registry
// does not know is an error: the caller resolves the agent before offering
// anything.
func BuildFacts(agentName, slug, hostHome string, gates Gates, paths configpaths.ConfigPaths) (Facts, error) {
	a, ok := agent.Lookup(agentName)
	if !ok {
		return Facts{}, fmt.Errorf("firstrun: unknown agent %q", agentName)
	}
	managedConfig, err := managedConfigPresent(a, slug, paths, gates.StrictTransfer)
	if err != nil {
		return Facts{}, err
	}
	hostFiles, hostSourceHash := hostFilesWithPaths(a, hostHome, gates.StrictTransfer, paths)
	prior, _, err := ReadFirstRun(slug, agentName)
	if err != nil {
		return Facts{}, fmt.Errorf("firstrun: read prior decision: %w", err)
	}
	return Facts{
		Agent:               agentName,
		Slug:                slug,
		ManagedConfig:       managedConfig,
		HostFiles:           hostFiles,
		HostSourceHash:      hostSourceHash,
		InstructionFiles:    HostInstructionFiles(a, hostHome),
		Prior:               prior,
		LearnEnabled:        gates.Learn,
		StrictTransfer:      gates.StrictTransfer,
		reopenSetup:         false,
		seedConflict:        nil,
		instructionConflict: nil,
		rawProvisioning:     false,
	}, nil
}

// managedConfigPresent reports whether a managed config layer already exists for
// a: at least one regular file directly in one of the agent's launcher config
// dirs (primary or alias) other than one of the agent's instruction files, or a scope's env file or, for an
// agent without a reviewed transfer policy, its secret file (env.secret.yaml or the legacy env.secret), in any scope the config merge reads (generic user,
// per-slug user, project). An empty slug has no per-slug scope and no decision
// key, so it reports false. A missing dir, or one holding only subdirectories, is
// not a managed config layer, and neither is a dir holding only instruction files
// (a host seed of CLAUDE.md alone configures nothing, so the recorded decision,
// not those files, keeps a later run quiet).
func managedConfigPresent(
	a agent.Agent,
	slug string,
	paths configpaths.ConfigPaths,
	strictTransfer bool,
) (bool, error) {
	if slug == "" {
		return false, nil
	}
	dirNames, err := agent.ConfigDirNames(a)
	if err != nil {
		return false, fmt.Errorf("firstrun: agent %s config dir names: %w", a.Name(), err)
	}
	instructionNames := instructionFileNames(a)
	// A secret declaration is what the strict seed's references need, so for
	// an agent seeding through the strict transfer it configures nothing by itself.
	_, strict := strictTransferPolicy(a.Name(), strictTransfer)
	for _, scope := range configpaths.ConfigScopes(paths, slug) {
		for _, dirName := range dirNames {
			if dirHasRegularFile(scope.AgentConfigDir(dirName), instructionNames) {
				return true, nil
			}
		}
		if fileExists(scope.EnvFile()) || !strict && (fileExists(scope.EnvSecretYAMLFile()) ||
			fileExists(scope.EnvSecretFile())) {
			return true, nil
		}
	}
	return false, nil
}

// dirHasRegularFile reports whether dir holds at least one regular file at its
// top level whose name is not in ignoredNames. A missing or unreadable dir
// reports false, so an unreadable config dir is honestly not a managed layer.
func dirHasRegularFile(dir string, ignoredNames []string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && !slices.Contains(ignoredNames, entry.Name()) {
			return true
		}
	}
	return false
}

// fileExists reports whether path exists as a file; any stat error reports
// false.
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
