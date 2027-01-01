package analyser

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	// heuristic write-back substitutes a credential only when its name is here, so a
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
	// SelectedParts limits a strict write-back to these setting parts. Nil
	// keeps every eligible change.
	//exhaustruct:optional
	SelectedParts *transfer.WriteBackSelection
	// ProvisionHostConfig is whether provisioning copies the agent's host
	// config files into the VM.
	ProvisionHostConfig bool
}

// ManagedConfigFindings returns one finding per changed, non-credential agent
// config file, whose single write is the sanitized managed config. A strict
// write-back may limit that write to selected setting parts. The static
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
	if f.StrictTransfer {
		if policy, reviewed := transfer.PolicyFor(f.Agent); reviewed {
			if _, writeBack := transfer.WriteBackPolicyFor(f.Agent); !writeBack {
				return strictSeedOnlyFindings(f, policy)
			}
		}
	}
	credentialsBySource := staticCredentialsBySource(f.ReadBack.Static)
	conflicted := conflictedEnvVars(f.ReadBack)
	indirectionKey := agent.NativeEnvIndirectionKey(f.Agent)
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

// strictSeedOnlyFindings reports a strict transfer whose reviewed policy holds
// no write-back policy: a changed unit member is named once and moved to the
// launcher's own config, and no heuristic copy covers what the seed declined to
// install, so no baseline is recorded and no findings are proposed. The
// harness's own state is no change: both copies drop it before the comparison,
// as the write-back's unit comparison drops it from baseline and candidate, so
// a session that only recorded the changelog, device, or tracking state stays
// quiet, while a member whose setting changed warns. A member the comparison
// cannot judge — unreadable, unparseable, or without a per-slug managed copy —
// keeps the warning every digest change brings.
func strictSeedOnlyFindings(f ManagedConfigFacts, policy transfer.TransferPolicy) ([]Finding, error) {
	var changed []string
	for _, configPath := range f.ReadBack.Changed {
		if policy.UnitMember(configPath) {
			changed = append(changed, configPath)
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	changed = slices.DeleteFunc(changed, func(configPath string) bool {
		return !f.sessionChangedSettings(policy, configPath)
	})
	if len(changed) == 0 {
		return nil, nil
	}
	f.warnf(
		"Did not save changed %s: the strict transfer for %s does not save changes yet. "+
			"Set them in your agents-sandbox config instead.",
		strings.Join(changed, ", "), f.Agent,
	)
	return nil, nil
}

// sessionChangedSettings reports whether the session's change at configPath
// changed a setting: the session member's state-free fingerprint is compared
// with the per-slug managed copy the launcher provisioned. A member only one
// copy of is comparable — unreadable, unparseable, or no per-slug managed file —
// keeps the change, so the warning stays the shape every digest change brings.
func (f ManagedConfigFacts) sessionChangedSettings(policy transfer.TransferPolicy, configPath string) bool {
	sessionEffect, judgeable := f.sessionMemberEffect(policy, configPath)
	if !judgeable {
		return true
	}
	provisionedEffect, judgeable := f.provisionedMemberEffect(policy, configPath)
	if !judgeable {
		return true
	}
	return !sessionEffect.Equal(provisionedEffect)
}

// sessionMemberEffect fingerprints the home's copy of the unit member with the
// harness's own state dropped; false for a member it cannot read.
func (f ManagedConfigFacts) sessionMemberEffect(
	policy transfer.TransferPolicy, configPath string,
) (transfer.EffectFingerprint, bool) {
	content, readable := readback.ReadHomeFile(f.Home, configPath, readback.MaxHashedBytes)
	if !readable {
		return nil, false
	}
	return stateFreeMemberEffect(policy, configPath, content)
}

// provisionedMemberEffect fingerprints the per-slug managed copy of the unit
// member with the harness's own state dropped; false for one it cannot resolve,
// read, or judge, which keeps the change.
func (f ManagedConfigFacts) provisionedMemberEffect(
	policy transfer.TransferPolicy, configPath string,
) (transfer.EffectFingerprint, bool) {
	perSlugFile, resolved := f.provisionedMemberFile(configPath)
	if !resolved {
		return nil, false
	}
	content, readable, err := ReadManagedFile(perSlugFile)
	if err != nil || !readable {
		return nil, false
	}
	return stateFreeMemberEffect(policy, configPath, content)
}

// stateFreeMemberEffect parses content as the unit member, drops the harness's
// own state, and fingerprints the merged effect, the shape the write-back
// compares its baseline with. false for a member that is not a parseable
// object.
func stateFreeMemberEffect(
	policy transfer.TransferPolicy, configPath string, content []byte,
) (transfer.EffectFingerprint, bool) {
	effect, refusal := transfer.UnitEffect(policy, []transfer.UnitFile{{Path: configPath, Content: content}})
	if refusal != nil {
		return nil, false
	}
	// A member the walk parsed always encodes, so the fingerprint has no error path.
	fingerprint, _ := transfer.FingerprintEffect(policy, effect)
	return fingerprint, true
}

// provisionedMemberFile returns the launcher-side file of the unit member: the
// per-slug managed copy the seed imported wrote. false without a per-slug
// scope, where no managed copy exists to compare against. The policy's own unit
// lookup required this profile, so it is known here.
func (f ManagedConfigFacts) provisionedMemberFile(configPath string) (string, bool) {
	if f.Paths == nil || f.Slug == "" {
		return "", false
	}
	profile, _ := agent.Lookup(f.Agent)
	scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: f.Paths.UserSlugConfigDir(f.Slug)}
	return filepath.Join(scope.AgentConfigDir(profile.ConfigDirName()), filepath.Base(configPath)), true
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
