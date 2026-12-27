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
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

// LockName is the per-slug lock every automatic writer of a learned binding
// takes, so cooperating launchers on one remote decide and write in turn.
const LockName = "learn-apply.lock"

// LockWaitNotice is the line a writer prints before it waits for LockName,
// which another launcher may hold across an open review prompt.
func LockWaitNotice(slug string) string {
	return "Waiting for another agents-sandbox run to finish saving to the " + slug + " config…"
}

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
	// Provider is the model provider whose key the binding holds, empty when
	// unknown; it may be spelled without "-" and "_".
	Provider string
	// MovedHomeTargets are the home targets the same transfer replaces with the
	// secret's placeholder, such as the login store an exposed key moves out of.
	// Their source may hold the key under the name; that is the store's own
	// field, not a reference to the binding, so only a substitution form there
	// refuses. Every other source and agent config is searched for any mention.
	// A target is identified exactly: a manifest entry that spells the same VM
	// path differently is another entry, so it is not moved and its source is
	// searched for any mention.
	MovedHomeTargets []string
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
			if !provides(spec, request.Spec, request.Provider) {
				return conflict(
					"%s is already declared in %s with a different value, placeholder, host, or header scope; "+
						"it is not overwritten",
					request.EnvVar,
					scope.Dir,
				), nil
			}
		}
	}
	if declared {
		return Decision{Outcome: Reuse, Reason: ""}, nil
	}
	referencing, err := referencingConfig(scopes, request.EnvVar, request.MovedHomeTargets)
	if err != nil {
		return Decision{}, err
	}
	if referencing != "" {
		return conflict("%s already references %s without a declaration; "+
			"adding the secret would activate it", referencing, request.EnvVar), nil
	}
	return Decision{Outcome: Write, Reason: ""}, nil
}

// provides reports whether the declaration serves the proposed binding. A
// proposal naming no header is also served by one limited to every header the
// provider's imported key is sent in; the declaration keeps its limit. A
// provider whose key stays unlimited has no such headers, so its proposal
// stays unlimited.
func provides(declared, proposed envsecret.SecretSpec, provider string) bool {
	if envsecret.SpecProvides(declared, proposed) {
		return true
	}
	if len(proposed.HeaderFields) > 0 || provider == "" {
		return false
	}
	proposed.HeaderFields = modelsdev.Pin().KeyHeadersFor(provider)
	return envsecret.SpecProvides(declared, proposed)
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
// would activate it. A moved home target is read only for substitution forms:
// its source holds the key under the name, not a reference to the binding. With
// no reference anywhere, a secret left by a failed later write activates
// nothing.
func referencingConfig(scopes []configpaths.ConfigScope, envVar string, movedTargets []string) (string, error) {
	scan := newReferenceScan(envVar, movedTargets, false)
	found, err := scan.scopes(scopes)
	if len(found) == 0 {
		return "", err
	}
	return found[0], nil
}

// referencePattern matches envVar as a whole word. That covers every form a
// supported harness references a variable in — $NAME, ${NAME...}, opencode's
// {env:NAME}, and the bare or quoted name a harness that reads a variable's
// name from its config uses (codex's env_key, goose's env_keys) — and fails
// closed: an unrelated mention of the name over-refuses.
func referencePattern(envVar string) *regexp.Regexp {
	return regexp.MustCompile(`\b` + regexp.QuoteMeta(envVar) + `\b`)
}

// substitutionReferencePattern matches the forms a provisioned file is
// substituted in: ${NAME...}, $NAME, and opencode's {env:NAME}. A bare name is
// absent, because a moved home source holds its key under the name rather than
// referencing the binding.
func substitutionReferencePattern(envVar string) *regexp.Regexp {
	name := regexp.QuoteMeta(envVar)
	return regexp.MustCompile(`\$\{` + name + `\b|\$` + name + `\b|\{env:` + name + `\}`)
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

// homeSource is one home: entry: the VM-home target and the host source the
// scope provisions it from.
type homeSource struct {
	Target string
	Source string
}

// homeSources returns the host source of each home: entry scope's config
// provisions, in source order so the scan is deterministic.
func homeSources(scope configpaths.ConfigScope) ([]homeSource, error) {
	manifest, _, err := homeconfig.ReadHomeFromConfigDir(scope.Dir)
	if err != nil {
		return nil, err
	}
	sources := make([]homeSource, 0, len(manifest))
	for target, entry := range manifest {
		sources = append(sources, homeSource{
			Target: target,
			Source: homeconfig.ResolveManifestSource(target, entry.Source, scope.Dir),
		})
	}
	slices.SortFunc(sources, func(a, b homeSource) int { return strings.Compare(a.Source, b.Source) })
	return sources, nil
}

// referenceScan searches files for a reference. It follows symlinks, as the
// config merge and the config-dir mirror read through them, and visits each
// resolved directory once, so a link cycle ends.
type referenceScan struct {
	reference    *regexp.Regexp
	substitution *regexp.Regexp
	movedTargets []string
	visited      map[string]bool
	// project scans the project layer: past the first referencing file, with
	// reads verified against the approval, and reporting a home source it
	// could not check.
	project bool
}

func newReferenceScan(envVar string, movedTargets []string, project bool) referenceScan {
	return referenceScan{
		reference:    referencePattern(envVar),
		substitution: substitutionReferencePattern(envVar),
		movedTargets: movedTargets,
		visited:      map[string]bool{},
		project:      project,
	}
}

// scopes returns the referencing files of scopes, each once, stopping at the
// first one unless project is set.
func (scan referenceScan) scopes(scopes []configpaths.ConfigScope) ([]string, error) {
	var found []string
	for _, scope := range scopes {
		for _, dir := range agentConfigDirs(scope) {
			inDir, err := scan.under(dir)
			if err != nil {
				return nil, err
			}
			found = append(found, inDir...)
			if scan.done(found) {
				return found, nil
			}
		}
		var err error
		found, err = scan.homes(scope, found)
		if err != nil || scan.done(found) {
			return found, err
		}
	}
	return found, nil
}

func (scan referenceScan) done(found []string) bool {
	return !scan.project && len(found) > 0
}

// under returns the referencing files at or below path. A missing path holds
// none. Markdown (an instruction file, a skill) is prose, not config, and is
// skipped.
func (scan referenceScan) under(path string) ([]string, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return scan.underDir(path)
	}
	if !info.Mode().IsRegular() || isMarkdown(path) {
		return nil, nil
	}
	file, err := scan.matchFile(path, scan.reference)
	if file == "" {
		return nil, err
	}
	return []string{file}, nil
}

// homes returns found extended by the referencing home sources of scope.
func (scan referenceScan) homes(scope configpaths.ConfigScope, found []string) ([]string, error) {
	sources, err := homeSources(scope)
	if err != nil {
		return nil, err
	}
	for _, source := range sources {
		file, err := scan.homeReference(source)
		if err != nil && scan.project {
			return nil, err
		}
		if file != "" && !slices.Contains(found, file) {
			found = append(found, file)
		}
		if scan.done(found) {
			break
		}
	}
	return found, nil
}

// homeReference returns source's path when it references the variable.
// Provisioning copies a regular file and skips a source it cannot read or that
// is a directory, so only a readable regular file is searched, whatever its
// size. A source provisioning a moved target is searched only for substitution
// forms. A moved target is identified exactly, by its manifest spelling: a
// differently spelled entry for the same VM path is still provisioned, so its
// source keeps the whole-word rule. An error means a source that may be
// provisioned was not checked.
func (scan referenceScan) homeReference(source homeSource) (string, error) {
	info, err := os.Stat(source.Source)
	if errors.Is(err, fs.ErrNotExist) {
		return "", projectguard.Missing(source.Source)
	}
	if err != nil || !info.Mode().IsRegular() {
		return "", err
	}
	pattern := scan.reference
	if slices.Contains(scan.movedTargets, source.Target) {
		pattern = scan.substitution
	}
	return scan.matchFile(source.Source, pattern)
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

// matchFile searches one file for pattern. A project file is read whole, so
// the searched bytes are the ones verified against the approval; any other is
// streamed, so a large one is searched rather than refused.
func (scan referenceScan) matchFile(path string, pattern *regexp.Regexp) (string, error) {
	if scan.project {
		data, err := projectguard.ReadFile(path, readFile)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", path, err)
		}
		if pattern.Match(data) {
			return path, nil
		}
		return "", nil
	}
	file, err := openFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	defer file.Close()
	reader := &failureRecordingReader{reader: bufio.NewReader(file), failure: nil}
	matched := pattern.MatchReader(reader)
	if reader.failure != nil {
		return "", fmt.Errorf("read %s: %w", path, reader.failure)
	}
	if matched {
		return path, nil
	}
	return "", nil
}

// readFile reads a whole file through openFile.
func readFile(path string) ([]byte, error) {
	file, err := openFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(file)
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

func (scan referenceScan) underDir(dir string) ([]string, error) {
	resolved, err := resolveDir(dir)
	if err != nil {
		return nil, err
	}
	if scan.visited[resolved] {
		return nil, nil
	}
	scan.visited[resolved] = true
	entries, err := readDir(dir)
	if err != nil {
		return nil, err
	}
	var found []string
	for _, entry := range entries {
		inEntry, err := scan.under(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		found = append(found, inEntry...)
		if scan.done(found) {
			break
		}
	}
	return found, nil
}

func isMarkdown(path string) bool {
	extension := strings.ToLower(filepath.Ext(path))
	return extension == ".md" || extension == ".markdown"
}
