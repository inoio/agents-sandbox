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
	"io"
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
	// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT,ARITHMETIC_BASE reason="the outcomes are only compared, never stored; only a zero value that is none of them matters, which a test pins"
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
	referencing, err := referencingConfig(scopes, request.EnvVar)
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
// agent config file or a provisioned home source — that references envVar, or
// "" when none does. A file the transfer is about to replace counts too: if its
// replacement then fails, the older content stays, and a secret written first
// would activate it. With no reference anywhere, a secret left by a failed
// later write activates nothing.
func referencingConfig(scopes []configpaths.ConfigScope, envVar string) (string, error) {
	scan := referenceScan{reference: referencePattern(envVar), visited: map[string]bool{}}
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
		// A built-in profile always names its config dirs; one that cannot
		// adds none.
		dirNames, _ := agent.ConfigDirNames(profile)
		for _, dirName := range dirNames {
			dirs = append(dirs, scope.AgentConfigDir(dirName))
		}
	}
	return dirs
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

// resolveDir resolves a directory the scan visits. It is a seam so a test can
// fail it, as a removal between the scan's Stat and its resolution would.
var resolveDir = filepath.EvalSymlinks

// readDir lists a directory the scan reads. It is a seam so a test can fail a
// listing whatever the user it runs as.
var readDir = os.ReadDir

// openFile opens a file the scan reads. It is a seam so a test can fail a read
// whatever the user it runs as.
var openFile = func(path string) (io.ReadCloser, error) { return os.Open(path) }

// matchFile searches one file. It streams the file, so a large one is searched
// rather than refused.
func (scan referenceScan) matchFile(path string) (string, error) {
	file, err := openFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	defer file.Close()
	reader := &failureRecordingReader{reader: bufio.NewReader(file), failure: nil}
	matched := scan.reference.MatchReader(reader)
	if reader.failure != nil {
		return "", fmt.Errorf("read %s: %w", path, reader.failure)
	}
	if matched {
		return path, nil
	}
	return "", nil
}

// failureRecordingReader keeps the read error regexp matching swallows, so a
// file that fails partway is not taken for one without a reference.
type failureRecordingReader struct {
	reader  io.RuneReader
	failure error
}

func (recording *failureRecordingReader) ReadRune() (rune, int, error) {
	character, size, err := recording.reader.ReadRune()
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="a nil error records nil, the unset failure"
	if err != nil && !errors.Is(err, io.EOF) {
		recording.failure = err
	}
	// gomutants:disable-next-line RETURN_ERROR_NIL reason="the failure is recorded either way and matchFile reports it, whatever the regexp then reads"
	return character, size, err
}

func (scan referenceScan) firstInDir(dir string) (string, error) {
	resolved, err := resolveDir(dir)
	if err != nil {
		return "", err
	}
	if scan.visited[resolved] {
		return "", nil
	}
	scan.visited[resolved] = true
	entries, err := readDir(dir)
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
