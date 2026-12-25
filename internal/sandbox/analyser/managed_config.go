package analyser

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// ManagedConfigFacts is a finished session's home and its read-back.
type ManagedConfigFacts struct {
	// Paths is the config-path resolver. It is carried for callers that resolve
	// a scope's directory; the finder itself only names the per-slug scope.
	Paths configpaths.ConfigPaths
	Slug  string
	// Home is the home-volume host path the read-back was taken against.
	Home string
	// Agent is the canonical agent name, which selects the harness's
	// env-indirection form.
	Agent    string
	ReadBack readback.ReadBack
	// SecretEnvVars names the static secrets the analysis will propose as
	// env.secret.yaml entries (the env-var names with a value and a host). The
	// write-back substitutes a credential only when its name is here, so a
	// managed config never carries a ${ENVVAR} placeholder without a matching
	// secret entry; a file holding a credential that will not become a secret is
	// refused whole rather than copied with a raw sibling value.
	SecretEnvVars []string
	// Logger reports a candidate the write-back could not sanitize or read. It
	// may be nil.
	Logger termio.Logger
	// StrictTransfer selects the strict write-back for an agent with a
	// reviewed write-back policy.
	StrictTransfer bool
	// Baseline is the session's recorded managed baseline the strict
	// write-back compares against; nil when none could be read.
	Baseline transfer.EffectFingerprint
	// BaselineMembers are the unit members the launcher provisioned for
	// Baseline, by home-relative path; none when the baseline records none.
	BaselineMembers []string
	// BaselineHeld are the path digests the user patterns held in the
	// provisioned config; the session may not remove one.
	BaselineHeld []string
}

// ManagedConfigFindings returns one finding per changed, non-credential agent
// config file, whose single write is the sanitized managed config. The static
// credentials' values are replaced by PlaceholderFor(EnvVar) in the content and
// never appear in the finding. Substitution is per-file (only the file's own
// credentials are replaced, so no ${ENVVAR} placeholder is introduced without a
// matching secret), but the value-remains check is global: a candidate can be
// any file the read-back's glob declared, so a value classified from a
// different file must still refuse it. A file that is a credential store, cannot
// be read under readback.MaxHashedBytes, or still holds any static value after
// substitution is reported through Logger and yields no finding. Its error is
// the strict write-back's: a per-slug managed config it cannot read.
func ManagedConfigFindings(f ManagedConfigFacts) ([]Finding, error) {
	if policy, strict := transfer.WriteBackPolicyFor(f.Agent); strict && f.StrictTransfer {
		return strictManagedConfigFindings(f, policy)
	}
	credentialsBySource := staticCredentialsBySource(f.ReadBack.Static)
	conflicted := conflictedEnvVars(f.ReadBack)
	indirectionKey := nativeEnvIndirectionKey(f.Agent)
	secretEnvVars := stringSet(f.SecretEnvVars)

	var findings []Finding
	for _, configPath := range f.ReadBack.ConfigPaths {
		// The credential-store check is agent-independent and subsumes
		// ReadBack.Login[].Source for the candidate set: every login source is a
		// store path, while a store path can reach ConfigPaths without a Login
		// entry when the store's agents filter excludes the current agent
		// (opencode2 inherits opencode's auth.json and provisions it). A probe
		// login's "<agent>:<probe>" source never reaches ConfigPaths, so it needs
		// no separate filter here.
		// A file the read-back never classifies (claude-code's settings.json,
		// declared only so the strict write-back sees it change) is skipped too:
		// the heuristic copy would carry it with the credentials it did not
		// recognize.
		//
		// gomutants:disable-next-line EXPRESSION_REMOVE reason="SkipsInlineCredentials also skips every login store; the store check stays as the agent-independent refusal"
		if !f.changed(configPath) || readback.IsCredentialStorePath(configPath) ||
			readback.SkipsInlineCredentials(configPath) {
			continue
		}
		// Only a file the agent's snippet pattern matches is provisioned; a
		// candidate the merge never reads would be a managed write that takes no
		// effect.
		if !snippetNameMatches(f.Agent, configPath) {
			f.warnf(
				"skipping managed agent config %s: the agent merges no snippet by that name",
				configPath,
			)
			continue
		}
		credentials := credentialsBySource[configPath]
		if name := conflictedCredentialName(credentials, conflicted); name != "" {
			// A name two sources claim with different values, hosts, or header
			// scopes cannot be represented by one placeholder, and its value
			// stays in the sandbox: substituting it would scope one value to the
			// other's hosts or header scope, so the file is refused whole.
			f.warnf(
				"skipping managed agent config %s: %s is claimed by sources with different values, hosts, or header scopes; it is not copied",
				configPath,
				name,
			)
			continue
		}
		sanitized, ok := f.sanitize(
			configPath,
			credentials,
			f.ReadBack.Static,
			indirectionKey,
			secretEnvVars,
		)
		if !ok {
			continue
		}
		findings = append(findings, newManagedConfigFinding(
			configPath,
			sanitized,
			requiredEnvVars(credentials, secretEnvVars),
		))
	}
	return findings, nil
}

// stringSet indexes values for membership, or an empty set when none are given.
func stringSet(values []string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	return set
}

// snippetNameMatches reports whether the agent merges a snippet with configPath's
// base name. It delegates to the shared agent predicate, so the write-back and
// the first-run host seed agree on which config files the merge actually reads.
func snippetNameMatches(agentName, configPath string) bool {
	return agent.MergesSnippetName(agentName, configPath)
}

// changed reports whether the read-back saw configPath change since baseline.
func (f ManagedConfigFacts) changed(configPath string) bool {
	return slices.Contains(f.ReadBack.Changed, configPath)
}

// sanitize reads configPath's content under the read-back's cap and replaces
// every static secret value the file's own credentials hold, through the shared
// readback sanitizer. It reports false, after naming the file through the
// logger, when the file cannot be read or when the sanitizer refuses it — a
// credential with no substitutable value, or a value that survives — so no value
// ever reaches the finding. The substitution is per-file, but the value-remains
// check runs against the whole static set: a value classified from another file
// can appear verbatim in this candidate, and only the whole set can prove the
// file is value-free.
func (f ManagedConfigFacts) sanitize(
	configPath string,
	credentials []readback.Credential,
	allStatic []readback.Credential,
	indirectionKey string,
	secretEnvVars map[string]bool,
) (string, bool) {
	content, ok := readback.ReadHomeFile(f.Home, configPath, readback.MaxHashedBytes)
	if !ok {
		f.warnf(
			"skipping managed agent config %s: unreadable or over the %d-byte cap",
			configPath,
			readback.MaxHashedBytes,
		)
		return "", false
	}
	if transfer.SeparatesHooks(f.Agent, f.StrictTransfer) {
		if content, ok = f.withManagedHooks(configPath, content); !ok {
			return "", false
		}
	}
	sanitized, ok := transfer.SanitizeConfig(content, transfer.SanitizeParams{
		Path:                       configPath,
		Credentials:                credentials,
		AllCredentials:             allStatic,
		AllowedEnvVars:             secretEnvVars,
		IndirectionKey:             indirectionKey,
		RefuseUndeclaredSecretKeys: true,
	})
	if !ok {
		f.warnf(
			"skipping managed agent config %s: it holds a credential that cannot be replaced by a placeholder",
			configPath,
		)
		return "", false
	}
	return sanitized, true
}

// withManagedHooks returns a session's codex config without its hooks and their
// trust, and with those the per-slug managed config has, which the write
// replaces. It reports false when the session changed nothing else.
func (f ManagedConfigFacts) withManagedHooks(configPath string, content []byte) ([]byte, bool) {
	scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: f.Paths.UserSlugConfigDir(f.Slug)}
	managedPath := filepath.Join(scope.AgentConfigDir(f.Agent), filepath.Base(configPath))
	managed, _, err := ReadManagedFile(managedPath)
	// A file read in part may parse and yet lack its hooks.
	if err != nil || len(managed) > readback.MaxHashedBytes {
		f.warnf("skipping managed agent config %s: cannot read %s", configPath, managedPath)
		return nil, false
	}
	merged, changed, err := transfer.WithHooksOf(content, managed)
	if err != nil {
		f.warnf("skipping managed agent config %s: it or %s is not valid TOML", configPath, managedPath)
	}
	return merged, changed
}

// warnf logs a skipped candidate when a logger is present.
func (f ManagedConfigFacts) warnf(format string, args ...any) {
	if f.Logger != nil {
		f.Logger.Warnf(format, args...)
	}
}

// newManagedConfigFinding builds the per-slug managed-config finding for one
// sanitized file. Its evidence and write text name the file and never a value.
func newManagedConfigFinding(configPath, content string, requiresEnvVars []string) Finding {
	//exhaustruct:ignore // a managed-config finding carries no destinations or header names
	evidence := Evidence{
		Summary: "the session authored " + configPath,
		Channel: EvidenceChannelReadback,
	}
	write := Write{
		Scope: ScopePerSlugUser,
		Text:  "The per-slug user config scopes this agent config file, keyed by the repo slug, so it applies to every clone of the remote.",
		//exhaustruct:ignore // the sanitized content already holds placeholders, never a value
		Action: &ManagedConfigWrite{
			Name:            filepath.Base(configPath),
			Content:         []byte(content),
			RequiresEnvVars: requiresEnvVars,
		},
	}
	//exhaustruct:ignore // EvidenceHash is stamped here
	return Finding{Evidence: evidence, Writes: []Write{write}, Kind: KindObservation}.withEvidenceHash()
}

// requiredEnvVars returns the sorted, de-duplicated env-var names the file's
// substituted credentials reference. The sanitizer substitutes only a name
// AllowedEnvVars admits, so a name here becomes a ${ENVVAR} placeholder (or a
// native-indirection value) the managed file cannot resolve without its
// declaration; the applier installs the file only once each name is declared.
func requiredEnvVars(credentials []readback.Credential, allowed map[string]bool) []string {
	var names []string
	for _, credential := range credentials {
		// A name AllowedEnvVars does not admit is not substituted, so it never
		// becomes a placeholder and is not a dependency. The sanitizer refuses
		// such a file before a finding is built.
		if allowed[credential.EnvVar] {
			names = append(names, credential.EnvVar)
		}
	}
	return sortedUnique(names)
}

// conflictedCredentialName returns the first of the file's credential names that
// has a conflicting identity, or "" when none does.
func conflictedCredentialName(credentials []readback.Credential, conflicted map[string]bool) string {
	for _, credential := range credentials {
		if conflicted[credential.EnvVar] {
			return credential.EnvVar
		}
	}
	return ""
}

// staticCredentialsBySource indexes the static credentials by the file they came
// from. A credential with no value is not a secret and contributes nothing; a
// credential with no env-var name cannot be substituted and is kept in the map
// so transfer.SanitizeConfig refuses its file rather than emitting the value.
func staticCredentialsBySource(static []readback.Credential) map[string][]readback.Credential {
	bySource := make(map[string][]readback.Credential)
	for _, credential := range static {
		if credential.Value == "" {
			continue
		}
		bySource[credential.Source] = append(bySource[credential.Source], credential)
	}
	return bySource
}

// nativeEnvIndirectionKey returns the config key the agent's harness reads an
// environment-variable name from, or "" when it takes a ${VAR} placeholder
// verbatim. An unknown agent yields "".
func nativeEnvIndirectionKey(agentName string) string {
	profile, ok := agent.Lookup(agentName)
	if !ok {
		return ""
	}
	describer, ok := agent.AsEnvIndirectionDescriber(profile)
	if !ok {
		return ""
	}
	return describer.EnvIndirectionKey()
}

// readManagedContent reads an opened managed config. A seam: a regular file
// the open just checked fails to read only on an I/O fault, which a test
// substitutes.
var readManagedContent = io.ReadAll

// ReadManagedFile reads path for the managed-config write-back. ok is false
// for an entry it reads no content from (none, a special file, or a dangling
// symlink); a file beyond the read cap is read one byte past it, so its digest
// matches no write derived within the cap and its parse fails the cap. The open
// does not block, so a FIFO is refused rather than waited on. Its error is one
// that a retry of a replayed session can get past, and ok is false with it.
func ReadManagedFile(path string) ([]byte, bool, error) {
	// gomutants:disable-next-line INTEGER_INCREMENT reason="the permission applies only to a created file, and a read-only open creates none"
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		// gomutants:disable-next-line RETURN_TRUE reason="no caller reads ok beside an error"
		return nil, false, err
	}
	defer func() { _ = file.Close() }()
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="fstat of a descriptor the open just returned does not fail, so only the regular-file operand decides"
	if info, statErr := file.Stat(); statErr != nil || !info.Mode().IsRegular() {
		// gomutants:disable-next-line RETURN_ERROR_NIL reason="fstat of a descriptor the open just returned does not fail"
		return nil, false, statErr
	}
	// gomutants:disable-next-line INTEGER_INCREMENT reason="reading two bytes past the cap is refused by the same digest and parse checks as one"
	content, err := readManagedContent(io.LimitReader(file, readback.MaxHashedBytes+1))
	if err != nil {
		// gomutants:disable-next-line RETURN_TRUE reason="no caller reads ok beside an error"
		return nil, false, err
	}
	return content, true, nil
}
