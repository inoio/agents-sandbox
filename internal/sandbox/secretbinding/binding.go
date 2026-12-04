// Package secretbinding decides whether an automatic transfer may bind a
// learned credential to an env-var name. The name is an output binding, not a
// credential identity: a declaration the user already has under it is reused
// only when it is the same binding, and a placeholder an older agent config
// already carries for it is never silently activated.
package secretbinding

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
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

// referencingConfig returns the first config file in scopes' agent config dirs
// and provisioned home files, other than a replaced one, that references
// envVar, or "" when none does.
func referencingConfig(scopes []configpaths.ConfigScope, envVar string, replaced []string) (string, error) {
	reference := referencePattern(envVar)
	for _, scope := range scopes {
		for _, dir := range referenceDirs(scope) {
			found, err := firstReference(dir, reference, replaced)
			if err != nil || found != "" {
				return found, err
			}
		}
	}
	return "", nil
}

// referencePattern matches the forms the supported harnesses reference an
// environment variable in: a shell-style $NAME or ${NAME...}, opencode's
// {env:NAME}, and the name as a quoted string, which a harness that reads a
// variable's name from its config (codex's env_key, kimi's api_key_env) uses.
// A quoted match can over-refuse an unrelated string of the same name.
func referencePattern(envVar string) *regexp.Regexp {
	name := regexp.QuoteMeta(envVar)
	return regexp.MustCompile(`\$\{?` + name + `\b|\{env:` + name + `\}|"` + name + `"|'` + name + `'`)
}

// referenceDirs returns every dir of a scope whose files reach the VM with a
// reference in them: each built-in agent's config dir, by its primary and
// alias names, and the provisioned home files. A reference there reaches the
// VM, whichever agent the transfer runs for.
func referenceDirs(scope configpaths.ConfigScope) []string {
	dirs := []string{filepath.Join(scope.Dir, configpaths.HomeFileDirName)}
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

// firstReference walks dir's regular files and returns the first that
// references the variable. Markdown (an instruction file, a skill) is prose,
// not config, and is skipped. A symlink is not followed: the config-dir mirror
// does not carry it out of the tree either.
func firstReference(dir string, reference *regexp.Regexp, replaced []string) (string, error) {
	var found string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, fs.ErrNotExist) && path == dir {
				return filepath.SkipDir
			}
			return walkErr
		}
		if !entry.Type().IsRegular() || isMarkdown(path) || slices.Contains(replaced, path) {
			return nil
		}
		data, err := configread.ReadFile(path)
		if err != nil {
			return err
		}
		if reference.Match(data) {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	return found, err
}

func isMarkdown(path string) bool {
	extension := strings.ToLower(filepath.Ext(path))
	return extension == ".md" || extension == ".markdown"
}
