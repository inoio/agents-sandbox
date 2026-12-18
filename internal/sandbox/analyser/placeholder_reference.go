package analyser

import (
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
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// referencesPlaceholder resolves the first agent config, among the scopes' dirs
// that reach the VM, that references token outside owner's declaration. It is a
// seam so a test can drive an unreadable config tree.
var referencesPlaceholder = placeholderReferences

// refuseActivatedPlaceholder refuses a per-slug secret write whose outcome is a
// custom placeholder another agent config already references. The write (a
// project move, an in-place narrowing, or an inline credential's copy) makes the
// shared per-slug scope carry that token, so a reference in it, in this checkout's
// project config, or in the generic scope — perhaps authored against a different
// declaration — would start substituting this secret on its hosts. The binding
// check sees only the env-var name, so it does not cover this. Two writes
// introduce no token and are exempt: one that leaves the placeholder at the
// env-var default (the rename case), and one belonging to a finding that removes
// the project entry, whose acceptance relinquishes the declaration the
// references resolve against.
func refuseActivatedPlaceholder(finding Finding, opts ApplyOptions) *refusal {
	if movesAProjectEntry(finding, opts) {
		// The project removal is what the move then relies on: a user-scope
		// reference it finds here names a declaration the removal deletes.
		return nil
	}
	for _, write := range finding.Writes {
		if write.Secret() == nil || write.Scope != ScopePerSlugUser || write.Secret().Target == "" {
			continue
		}
		envVar, token := write.Secret().EnvVar, write.Secret().Target
		if token == "" || token == envsecret.PlaceholderFor(envVar) {
			continue
		}
		owner := declaringSecretScope(opts, envVar, token)
		subject := fmt.Sprintf("secret %s with the custom placeholder %s", envVar, token)
		referencing, err := referencesPlaceholder(opts.Paths, opts.Slug, token, envVar, owner)
		if err != nil {
			return &refusal{
				note: fmt.Sprintf("%s is not written: the agent configs cannot be read: %v", subject, err),
				err:  err.Error(),
			}
		}
		if referencing != "" {
			return &refusal{
				note: fmt.Sprintf(
					"%s is not written at the per-slug user scope: %s already references it there, and the "+
						"shared per-slug config would substitute the secret for that reference. Remove the "+
						"reference, or write the secret without the custom placeholder",
					subject,
					referencing,
				),
				err: "",
			}
		}
	}
	return nil
}

// movesAProjectEntry reports whether finding removes an env var from the project
// scope, which only a config harden move does: the acceptance relinquishes that
// declaration, so its references stop resolving once the finding's writes run.
func movesAProjectEntry(finding Finding, opts ApplyOptions) bool {
	projectDir := configpaths.WithProjectLayer(opts.Paths).ProjectConfigDir()
	return slices.ContainsFunc(finding.Writes, func(write Write) bool {
		return write.Scope == ScopeProject && write.Secret() != nil && write.Secret().Remove && projectDir != ""
	})
}

// declaringSecretScope returns the directory whose secret file surely declares envVar
// with token — the file a reference to it resolves to, so the scan can ignore
// that declaration — or "" when none does. The guess the write replaces is not
// exempt: the binding it creates must be live only after the reference scan
// clears it. Every scope is consulted, project first as the merge precedence
// orders them.
func declaringSecretScope(opts ApplyOptions, envVar, token string) string {
	logger := termio.DiscardLogger()
	if writer, ok := opts.UI.(termio.Logger); ok {
		logger = writer
	}
	for _, scope := range configpaths.ConfigScopes(opts.Paths, opts.Slug) {
		spec, declared := envsecret.ParseSecretSpecYAML(scope.EnvSecretYAMLFile(), logger)[envVar]
		if declared && spec.Placeholder == token {
			return scope.Dir
		}
	}
	return ""
}

// placeholderReferences returns the first agent config file reaching the VM that
// references token or envVar's reference macro, or "" when none does. It searches
// every scope's agent config dirs, because any of them reaches the VM, and skips
// the secret declarations in owner's directory, whose entry carries the token
// itself rather than referencing it. Markdown is prose, not config.
func placeholderReferences(paths configpaths.ConfigPaths, slug, token, envVar, owner string) (string, error) {
	search := referenceSearch{
		reference: tokenReferencePattern(token, envVar),
		exempt:    exemptDirs(owner),
		visited:   map[string]bool{},
	}
	for _, scope := range configpaths.ConfigScopes(paths, slug) {
		for _, name := range agentConfigDirNames() {
			found, err := search.fit(scope.AgentConfigDir(name))
			if err != nil || found != "" {
				return found, err
			}
		}
	}
	return "", nil
}

// agentConfigDirNames returns the config-dir names of every built-in agent,
// primary and alias: a reference in any of them reaches the VM, whichever agent
// the launcher runs for this repo.
func agentConfigDirNames() []string {
	var names []string
	for _, agentName := range agent.Names() {
		profile, _ := agent.Lookup(agentName)
		// A registered profile always names its config dirs; one that cannot
		// contributes none.
		dirNames, _ := agent.ConfigDirNames(profile)
		names = append(names, dirNames...)
	}
	return names
}

// referenceSearch is one walk for a placeholder reference. Its visited set spans
// every root it is given, so a directory reached twice — by two agent dir names,
// or through a symlink — is searched once, and a link cycle ends.
type referenceSearch struct {
	reference *regexp.Regexp
	// exempt holds the resolved directories whose secret files, and nothing
	// else, are skipped: the declaration owner is one of them.
	exempt  map[string]bool
	visited map[string]bool
}

// fit returns the first regular file under path that references the pattern,
// or "" when none does. A missing path holds none; a directory is searched
// through symlinks, as the config merge reads it.
func (search referenceSearch) fit(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	if !info.IsDir() {
		return search.match(path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if search.visited[resolved] {
		return "", nil
	}
	search.visited[resolved] = true
	entries, err := os.ReadDir(path)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if search.exempt[resolved] && isSecretFileEntry(entry.Name()) {
			continue
		}
		found, err := search.fit(filepath.Join(path, entry.Name()))
		if err != nil || found != "" {
			return found, err
		}
	}
	return "", nil
}

// exemptDirs returns the resolved directories path belongs to, so the walk skips
// their secret files: the secret writer itself writes env.secret.yaml beside the
// agent config dir it updates, and that declaration carries no reference.
func exemptDirs(path string) map[string]bool {
	exempt := map[string]bool{}
	if path != "" {
		exempt[path] = true
	}
	return exempt
}

// isSecretFileEntry reports whether name is a secret file (structured or legacy).
// It declares the secret; it never references one.
func isSecretFileEntry(name string) bool {
	return name == configpaths.EnvSecretFileName+".yaml" || name == configpaths.EnvSecretFileName
}

// match returns path when it is a regular file whose content references the
// pattern. Markdown is prose and skipped; a pipe, socket, device, or any other
// non-regular entry is never opened, so it can neither block nor yield a
// reference. The descriptor is checked too, so a file swapped for a FIFO after
// the stat is not read either. The read is bounded and goes through the project
// guard, so an unapproved project file is not read.
func (search referenceSearch) match(path string) (string, error) {
	regular, err := isRegularFile(path)
	if err != nil || !regular {
		return "", err
	}
	if ext := strings.ToLower(filepath.Ext(path)); ext == ".md" || ext == ".markdown" {
		return "", nil
	}
	data, err := projectguard.ReadFile(path, configread.ReadFile)
	if err != nil {
		return "", err
	}
	if search.reference.Match(data) {
		return path, nil
	}
	return "", nil
}

// isRegularFile reports whether path resolves to a regular file, opening it to
// confirm the descriptor is one as well.
func isRegularFile(path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, nil
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	opened, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer opened.Close()
	openInfo, err := opened.Stat()
	if err != nil {
		return false, err
	}
	return openInfo.Mode().IsRegular(), nil
}

// tokenReferencePattern matches token as a whole token (its own dots and dashes
// are literal, so a substring like xmsb-token never references it) or as the
// body of an env-var reference macro for envVar: "${ENVVAR}" carries envVar, not
// token, yet the runtime expands it to token, so the ${NAME} form is matched
// instead of the bare name, which a config mentioning the variable — a model
// name, a table — need not reference. Both fail closed: an unrelated mention
// over-refuses.
func tokenReferencePattern(token, envVar string) *regexp.Regexp {
	reference := regexp.MustCompile(`\$\{` + regexp.QuoteMeta(envVar) + `[^}]*\}`)
	return regexp.MustCompile(`(^|[^A-Za-z0-9_\-])(` + reference.String() + `|` +
		regexp.QuoteMeta(token) + `)($|[^A-Za-z0-9_\-])`)
}
