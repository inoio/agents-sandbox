// Package secretbinding decides whether an automatic transfer may bind a
// learned credential to an env-var name. The name is an output binding, not a
// credential identity: a declaration the user already has under it is reused
// only when it is the same binding, and a placeholder an older agent config
// already carries for it is never silently activated.
package secretbinding

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

// LockName is the per-slug lock every automatic writer of a learned binding
// takes, so cooperating launchers on one remote decide and write in turn.
const LockName = "learn-apply.lock"

// Outcome is what a transfer may do with a proposed binding.
type Outcome int

const (
	// Write: no user scope declares the name and no agent config references
	// it, so the binding is new.
	Write Outcome = iota + 1
	// Reuse: every declaration of the name is the proposed binding, so writing
	// it would change nothing.
	Reuse
	// Conflict: the name is bound differently, or writing it would activate
	// an older reference; the transfer refuses it.
	Conflict
)

// Decision is the outcome for one binding and, for a conflict, a reason that
// names the binding and the scope but never a value.
type Decision struct {
	Outcome Outcome
	Reason  string
}

// Request is one proposed binding.
type Request struct {
	Paths  configpaths.ConfigPaths
	Slug   string
	EnvVar string
	Spec   envsecret.SecretSpec
	// Replaced are the agent config files the same transfer writes. Their
	// current content is replaced, so a reference in it is not an older one.
	Replaced []string
}

// Decide decides a proposed binding against the user scopes it would join: the
// generic and the per-slug user scope. The project scope is not consulted; its
// own approval and the applier's project-secret rule govern it. A declaration
// is reused only when every one of them is compatible; a name no scope declares
// is new only when no user-scope agent config references it yet. An error means
// the state could not be read, and the caller refuses.
func Decide(request Request) (Decision, error) {
	scopes := userScopes(request.Paths, request.Slug)
	declared := false
	for _, scope := range scopes {
		specs, err := envsecret.DeclaredSecretSpecs(scope.Dir, request.EnvVar)
		if err != nil {
			return Decision{}, err
		}
		for _, spec := range specs {
			declared = true
			if !envsecret.SpecsCompatible(spec, request.Spec) {
				return conflict("%s is already declared in %s with a different value, placeholder, or host scope; "+
					"it is not overwritten", request.EnvVar, scope.Dir), nil
			}
		}
	}
	if declared {
		return Decision{Outcome: Reuse, Reason: ""}, nil
	}
	referencing, err := referencingConfig(scopes, request.EnvVar, request.Replaced)
	if err != nil {
		return Decision{}, err
	}
	if referencing != "" {
		return conflict("%s already references %s without a declaration; "+
			"adding the secret would activate it", referencing, request.EnvVar), nil
	}
	return Decision{Outcome: Write, Reason: ""}, nil
}

func conflict(format string, arguments ...any) Decision {
	return Decision{Outcome: Conflict, Reason: fmt.Sprintf(format, arguments...)}
}

func userScopes(paths configpaths.ConfigPaths, slug string) []configpaths.ConfigScope {
	var scopes []configpaths.ConfigScope
	for _, scope := range configpaths.ConfigScopes(paths, slug) {
		if scope.Kind != configpaths.ScopeProject {
			scopes = append(scopes, scope)
		}
	}
	return scopes
}

// referencingConfig returns the first file reaching the VM from scopes — an
// agent config file or a provisioned home source — other than a replaced one,
// that references envVar, or "" when none does.
func referencingConfig(scopes []configpaths.ConfigScope, envVar string, replaced []string) (string, error) {
	scan := referenceScan{
		reference: referencePattern(envVar),
		replaced:  resolvedPaths(replaced),
		visited:   map[string]bool{},
	}
	for _, scope := range scopes {
		for _, dir := range agentConfigDirs(scope) {
			found, err := scan.first(dir)
			if err != nil || found != "" {
				return found, err
			}
		}
		sources, err := homeSources(scope)
		if err != nil {
			return "", err
		}
		for _, source := range sources {
			if found := scan.homeSource(source); found != "" {
				return found, nil
			}
		}
	}
	return "", nil
}

// resolvedPaths resolves each path through its symlinks, keeping a path that
// does not resolve as it is, so a file is recognized whichever path reaches it.
func resolvedPaths(paths []string) []string {
	resolved := make([]string, 0, len(paths))
	for _, path := range paths {
		resolved = append(resolved, resolvedPath(path))
	}
	return resolved
}

func resolvedPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// referencePattern matches envVar as a whole word. That covers every form a
// supported harness references a variable in — $NAME, ${NAME...}, opencode's
// {env:NAME}, and the bare or quoted name a harness that reads a variable's
// name from its config uses (codex's env_key, goose's env_keys) — and fails
// closed: an unrelated mention of the name over-refuses.
func referencePattern(envVar string) *regexp.Regexp {
	return regexp.MustCompile(`\b` + regexp.QuoteMeta(envVar) + `\b`)
}

// agentConfigDirs returns each built-in agent's config dir in scope, by its
// primary and alias names: a reference there reaches the VM, whichever agent
// the transfer runs for.
func agentConfigDirs(scope configpaths.ConfigScope) []string {
	var dirs []string
	for _, name := range agent.Names() {
		profile, _ := agent.Lookup(name)
		dirNames, err := agent.ConfigDirNames(profile)
		if err != nil {
			continue
		}
		for _, dirName := range dirNames {
			dirs = append(dirs, scope.AgentConfigDir(dirName))
		}
	}
	slices.Sort(dirs)
	return slices.Compact(dirs)
}

// homeSources returns the host source of each home: entry scope's config
// provisions.
func homeSources(scope configpaths.ConfigScope) ([]string, error) {
	manifest, _, err := homeconfig.ReadHomeFromConfigDir(scope.Dir)
	if err != nil {
		return nil, err
	}
	sources := make([]string, 0, len(manifest))
	for target, entry := range manifest {
		sources = append(sources, homeconfig.ResolveManifestSource(target, entry.Source, scope.Dir))
	}
	slices.Sort(sources)
	return sources, nil
}

// referenceScan searches files for a reference. It follows symlinks, as the
// config merge and the config-dir mirror read through them, and visits each
// resolved directory once, so a link cycle ends.
type referenceScan struct {
	reference *regexp.Regexp
	replaced  []string
	visited   map[string]bool
}

// first returns the first file under path that references the variable. A
// missing path holds none. Markdown (an instruction file, a skill) is prose,
// not config, and is skipped.
func (scan referenceScan) first(path string) (string, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return scan.firstInDir(path)
	}
	if !info.Mode().IsRegular() || isMarkdown(path) {
		return "", nil
	}
	return scan.matchFile(path)
}

// homeSource returns source when it references the variable. Provisioning
// copies a regular file and skips a source it cannot read or that is a
// directory, so only a readable regular file is searched, whatever its size.
func (scan referenceScan) homeSource(source string) string {
	info, err := os.Stat(source)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	found, _ := scan.matchFile(source)
	return found
}

// matchFile searches one file, unless it is one the transfer replaces. It
// streams the file, so a large one is searched rather than refused.
func (scan referenceScan) matchFile(path string) (string, error) {
	if slices.Contains(scan.replaced, resolvedPath(path)) {
		return "", nil
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	defer file.Close()
	if scan.reference.MatchReader(bufio.NewReader(file)) {
		return path, nil
	}
	return "", nil
}

func (scan referenceScan) firstInDir(dir string) (string, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	if scan.visited[resolved] {
		return "", nil
	}
	scan.visited[resolved] = true
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		found, err := scan.first(filepath.Join(dir, entry.Name()))
		if err != nil || found != "" {
			return found, err
		}
	}
	return "", nil
}

func isMarkdown(path string) bool {
	extension := strings.ToLower(filepath.Ext(path))
	return extension == ".md" || extension == ".markdown"
}
