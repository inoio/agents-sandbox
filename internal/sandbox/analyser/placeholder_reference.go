package analyser

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/projectguard"
)

// referencesPlaceholder resolves the first file, among the scopes' agent config
// dirs that reach the VM, that references token. It is a seam so a test can drive
// an unreadable config tree.
var referencesPlaceholder = placeholderReferences

// refuseActivatedPlaceholder refuses a project→per-slug move whose entry declares
// a custom placeholder that another file already references. The per-slug scope is
// shared by every clone of the remote and the project's agent config dir reaches
// the VM too, so a reference there — perhaps authored against a different
// declaration — would start substituting this secret on its hosts the moment the
// move writes the custom token. The C1 move adds an already-declared binding, so
// the new-binding reference scan does not cover it; harden checks it here, before
// the source entry is removed, and refuses the finding whole rather than write it.
func refuseActivatedPlaceholder(finding Finding, opts ApplyOptions) *refusal {
	if finding.Kind != KindConfig {
		return nil
	}
	for _, write := range finding.Writes {
		if write.Scope != ScopeProject || write.Secret == nil || !write.Secret.Remove || write.Target == "" {
			continue
		}
		envVar, token := write.Secret.EnvVar, write.Target
		subject := fmt.Sprintf("secret %s with the custom placeholder %s", envVar, token)
		referencing, err := referencesPlaceholder(opts.Paths, opts.Slug, token, envVar)
		if err != nil {
			return &refusal{
				note: fmt.Sprintf("%s is not moved: the agent configs cannot be read: %v", subject, err),
				err:  err.Error(),
			}
		}
		if referencing != "" {
			return &refusal{
				note: fmt.Sprintf(
					"%s is not moved: %s already references it, and writing it at the per-slug scope would "+
						"substitute the secret there before the project entry is removed. Remove the reference, "+
						"or move the secret without the custom placeholder",
					subject,
					referencing,
				),
				err: "",
			}
		}
	}
	return nil
}

// placeholderReferences returns the first agent config file reaching the VM that
// references token for envVar after the project entry is removed, or "" when none
// does. It searches every scope's agent config dirs, because any of them reaches
// the VM, and skips the project secret files that declare envVar: the entry being
// removed and, with the token, its declaration stop carrying it. Markdown is
// prose, not config.
func placeholderReferences(paths configpaths.ConfigPaths, slug, token, envVar string) (string, error) {
	reference := tokenReferencePattern(token, envVar)
	for _, scope := range configpaths.ConfigScopes(paths, slug) {
		for _, name := range agentConfigDirNamesInScope() {
			found, err := firstReferencingFile(scope.AgentConfigDir(name), reference)
			if err != nil || found != "" {
				return found, err
			}
		}
	}
	return "", nil
}

// agentConfigDirNamesInScope returns the config-dir names of every built-in
// agent, primary and alias: a reference in any of them reaches the VM, whichever
// agent the launcher runs for this repo.
func agentConfigDirNamesInScope() []string {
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

// tokenReferencePattern matches token as a whole token (its own dots and dashes
// are literal, so a substring like xmsb-token never references it) or as the
// body of an env-var reference macro for envVar: "${ENVVAR}" carries envVar, not
// token, yet the runtime expands it to token, so the ${</span>NAME} form is
// matched instead of the bare name, which a config mentioning the variable — a
// model name, a table — need not reference. Both fail closed: an unrelated
// mention over-refuses.
func tokenReferencePattern(token, envVar string) *regexp.Regexp {
	reference := regexp.MustCompile(`\$\{` + regexp.QuoteMeta(envVar) + `[^}]*\}`)
	return regexp.MustCompile(`(^|[^A-Za-z0-9_\-])` + reference.String() + `|(^|[^A-Za-z0-9_\-])` +
		regexp.QuoteMeta(token) + `([^A-Za-z0-9_\-]|$)`)
}

// firstReferencingFile returns the first regular file under path that references
// pattern, skipping Markdown and the project secret files, or "" when none does.
// A missing path holds none; a directory is searched through symlinks, as the
// config merge reads it, visiting each resolved directory once so a link cycle
// ends.
func firstReferencingFile(path string, pattern *regexp.Regexp) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	if !info.IsDir() {
		return referencingRegularFile(path, pattern)
	}
	visited := map[string]bool{}
	return searchConfigDir(path, pattern, visited)
}

func searchConfigDir(dir string, pattern *regexp.Regexp, visited map[string]bool) (string, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	if visited[resolved] {
		return "", nil
	}
	visited[resolved] = true
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if isSecretFileEntry(entry.Name()) {
			continue
		}
		child := filepath.Join(dir, entry.Name())
		found, err := firstReferencingFile(child, pattern)
		if err != nil || found != "" {
			return found, err
		}
	}
	return "", nil
}

// isSecretFileEntry reports whether name is a secret file (structured or legacy).
// The entry a move removes is a declaration, not a reference, so it is skipped.
func isSecretFileEntry(name string) bool {
	return name == configpaths.EnvSecretFileName+".yaml" || name == configpaths.EnvSecretFileName
}

// referencingRegularFile searches one regular file and returns it when it
// references pattern. Markdown is prose, skipped; the read is bounded and goes
// through the project guard, so an unapproved project file is not read.
func referencingRegularFile(path string, pattern *regexp.Regexp) (string, error) {
	if ext := strings.ToLower(filepath.Ext(path)); ext == ".md" || ext == ".markdown" {
		return "", nil
	}
	data, err := projectguard.ReadFile(path, configread.ReadFile)
	if err != nil {
		return "", err
	}
	if pattern.Match(data) {
		return path, nil
	}
	return "", nil
}
