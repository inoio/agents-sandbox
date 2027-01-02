package analyser

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// evidenceChannelConfig marks a finding derived from the effective
// configuration alone, with no session observation and no home read-back.
const evidenceChannelConfig = "config"

// secretFileMode is the mode a secret file must have: read and written by its
// owner only.
const secretFileMode = 0o600

// wildcardEgressEntries are the egress-allow entries that admit every host.
var wildcardEgressEntries = []string{"*", "0.0.0.0/0", "::/0"}

// ConfigFacts is the effective configuration harden audits.
type ConfigFacts struct {
	Paths  configpaths.ConfigPaths
	Slug   string                    // the per-slug user scope + decline key
	Config *viperconfig.Config       // effective launcher config (network, provisioning)
	Scopes []configpaths.ConfigScope // to locate each scope's env.secret.yaml
	Logger termio.Logger
}

// ConfigFindings returns the config-only (KindConfig) findings the effective
// configuration supports (Design decision 2). It never widens and never removes
// a non-wildcard user-set allow entry: every write narrows a posture, drops a
// wildcard or a dangerous flag, tightens a mode, or moves a secret to a
// lower-precedence scope.
func ConfigFindings(f ConfigFacts) []Finding {
	var findings []Finding
	for _, scope := range f.Scopes {
		findings = append(findings, f.secretFindingsForScope(scope)...)
	}
	if f.Config != nil {
		findings = append(findings, f.policyFindings()...)
		findings = append(findings, f.inlineConfigFindings()...)
	}
	for i := range findings {
		findings[i] = findings[i].withEvidenceHash()
	}
	sortFindings(findings)
	return findings
}

// secretFindingsForScope returns the findings a scope's env.secret.yaml
// supports: a project-scope secret is moved to the trusted per-slug scope (C1),
// a dangerous secret is narrowed in place (C2), and a broadly readable secret
// file is tightened (C5).
func (f ConfigFacts) secretFindingsForScope(scope configpaths.ConfigScope) []Finding {
	var findings []Finding
	specs := envsecret.ParseSecretSpecYAML(scope.EnvSecretYAMLFile(), f.Logger)
	for _, envVar := range sortedSpecKeys(specs) {
		spec := specs[envVar]
		if scope.Kind == configpaths.ScopeProject {
			// A project secret is moved whole by C1; narrowing it in place as
			// well would let the C2 rewrite re-create the entry C1 removed.
			findings = append(findings, projectSecretMoveFinding(scope, envVar, spec))
			continue
		}
		if spec.AllowAnyHostDangerous {
			findings = append(findings, dangerousSecretFinding(scope, envVar, spec))
		}
	}
	if finding, ok := secretFileModeFinding(scope); ok {
		findings = append(findings, finding)
	}
	return findings
}

// projectSecretMoveFinding is C1: a static secret committed in the project scope
// is removed from the committed file and added at the per-slug user scope. Its
// value is resolved in memory by the applier and never carried in the finding;
// the add write's Source is the project scope the value is read from.
func projectSecretMoveFinding(scope configpaths.ConfigScope, envVar string, spec envsecret.SecretSpec) Finding {
	hosts := specHosts(spec)
	headerFields := sortedUnique(spec.HeaderFields)
	remove := Write{
		Scope: ScopeProject,
		Text:  "Removing the secret from the file does not remove it from git history; rotate the credential.",
		//exhaustruct:ignore // a removal names no provider, no value source, and no new placeholder
		Action: &SecretWrite{
			EnvVar:       envVar,
			Hosts:        hosts,
			HeaderFields: headerFields,
			Remove:       true,
			Target:       spec.Placeholder,
		},
	}
	add := Write{
		Scope: ScopePerSlugUser,
		Text:  "The per-slug user config scopes this secret, keyed by the repo slug, so it applies to every clone of the remote.",
		//exhaustruct:ignore // the addition keeps the entry's binding: it names no provider, never removes, and acts on no existing token
		Action: &SecretWrite{
			EnvVar:       envVar,
			Hosts:        hosts,
			HeaderFields: headerFields,
			Placeholder:  spec.Placeholder,
			Source:       scope.Dir,
		},
	}
	//exhaustruct:ignore // a config finding reports no denial and no count
	evidence := Evidence{
		Summary:      "static secret " + envVar + " is committed in the project scope",
		Destinations: hosts,
		HeaderFields: headerFields,
		Channel:      evidenceChannelConfig,
	}
	//exhaustruct:ignore // EvidenceHash is stamped by ConfigFindings
	return Finding{Evidence: evidence, Writes: []Write{remove, add}, Kind: KindConfig}
}

// dangerousSecretFinding is C2: a secret that allows any host is narrowed to its
// declared hosts, dropping the dangerous flag. The applier's secret writer
// always writes AllowAnyHostDangerous false, so the rewrite is the drop. A
// dangerous secret with no host has nothing to narrow to and is reported, not
// written. A generic-scope secret is reported too: the applier's only secret
// targets are the per-slug and project scopes, so narrowing a generic-scope
// secret would move it up in precedence and could overwrite a higher-precedence
// entry the user set for that repo.
func dangerousSecretFinding(scope configpaths.ConfigScope, envVar string, spec envsecret.SecretSpec) Finding {
	hosts := specHosts(spec)
	headerFields := sortedUnique(spec.HeaderFields)
	//exhaustruct:ignore // a config finding reports no denial and no count
	evidence := Evidence{
		Summary:      "static secret " + envVar + " allows any host",
		Destinations: hosts,
		HeaderFields: headerFields,
		Channel:      evidenceChannelConfig,
	}
	if len(hosts) == 0 {
		//exhaustruct:ignore // a reported-only finding proposes no write
		return Finding{Evidence: evidence, Kind: KindConfig}
	}
	if scope.Kind == configpaths.ScopeGenericUser {
		evidence.Summary += " in the generic user scope, which has no in-place narrowing target"
		//exhaustruct:ignore // a reported-only finding proposes no write
		return Finding{Evidence: evidence, Kind: KindConfig}
	}
	//exhaustruct:ignore // a proposal names no provider and never removes; its target is set below
	target := &SecretWrite{
		EnvVar:       envVar,
		Hosts:        hosts,
		HeaderFields: headerFields,
		Placeholder:  spec.Placeholder,
		Source:       scope.Dir,
	}
	target.Target = secretWriteToken(target)
	write := Write{
		Scope:  scopeWriteScope(scope.Kind),
		Text:   "This drops allow_any_host_dangerous and keeps the declared host list.",
		Action: target,
	}
	//exhaustruct:ignore // EvidenceHash is stamped by ConfigFindings
	return Finding{Evidence: evidence, Writes: []Write{write}, Kind: KindConfig}
}

// secretFileModeFinding is C5: a scope's env.secret.yaml that is readable beyond
// its owner is tightened to secretFileMode. A scope with no secret file has
// nothing to tighten, so it yields no finding. The generic user scope is
// skipped: the applier's file-mode target is only the per-slug or project scope,
// and a file mode cannot be shadowed, so a generic-scope finding would tighten
// the wrong file (or be skipped forever).
func secretFileModeFinding(scope configpaths.ConfigScope) (Finding, bool) {
	if scope.Kind == configpaths.ScopeGenericUser {
		return Finding{}, false
	}
	path := scope.EnvSecretYAMLFile()
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() == secretFileMode {
		return Finding{}, false
	}
	//exhaustruct:ignore // a file-mode finding reports no destinations and no count
	evidence := Evidence{
		Summary: "the secret file in the " + scopeLabel(scope.Kind) + " is readable beyond its owner",
		Channel: evidenceChannelConfig,
	}
	write := Write{
		Scope:  scopeWriteScope(scope.Kind),
		Text:   "This tightens env.secret.yaml to 0600.",
		Action: &FileModeWrite{Mode: secretFileMode},
	}
	//exhaustruct:ignore // EvidenceHash is stamped by ConfigFindings
	return Finding{Evidence: evidence, Writes: []Write{write}, Kind: KindConfig}, true
}

// policyFindings returns the network-posture (C3/C4) and provisioning (C6)
// findings the effective config supports.
func (f ConfigFacts) policyFindings() []Finding {
	policy := f.Config.Network.Effective()
	// The network spec drops empty egress entries (network's dedupe), so a
	// finding's allow list must too: an empty entry admits no host, and treating
	// it as reachable would let C3 and C4 leave `none` with an empty allow list.
	policy.EgressAllow = reachableEgress(policy.EgressAllow)
	var findings []Finding
	if finding, ok := f.broadProfileFinding(policy); ok {
		findings = append(findings, finding)
	}
	if finding, ok := f.wildcardEgressFinding(policy); ok {
		findings = append(findings, finding)
	}
	if finding, ok := f.provisionHostConfigFinding(); ok {
		findings = append(findings, finding)
	}
	for _, agentName := range f.Config.NetworkAgents() {
		profiles, egressAllow := f.Config.AgentNetworkOverride(agentName)
		if finding, ok := agentPostureFinding(agentName, profiles, egressAllow); ok {
			findings = append(findings, finding)
		}
	}
	return findings
}

// broadProfileFinding is C3: a policy whose profile admits broad egress is
// narrowed to the terminal none profile, keeping the current allow list. An
// allow list with nothing C4 would keep (empty, or only wildcard entries C4
// drops) has nothing to keep, so narrowing would deny all egress: it is
// reported, not written.
func (f ConfigFacts) broadProfileFinding(policy network.Policy) (Finding, bool) {
	if slices.Equal(policy.Profiles, []network.Profile{network.ProfileNone}) {
		return Finding{}, false
	}
	profiles := profileList(policy.Profiles)
	if len(policy.EgressAllow) == 0 {
		//exhaustruct:ignore // a config finding reports no denial and no count
		evidence := Evidence{
			Summary: "the network profile " + profiles + " admits broad egress with no egress-allow entries; " +
				"narrowing to none would deny all egress",
			Channel: evidenceChannelConfig,
		}
		//exhaustruct:ignore // a reported-only finding proposes no write
		return Finding{Evidence: evidence, Kind: KindConfig}, true
	}
	if len(remainingAfterWildcardDrop(policy.EgressAllow)) == 0 {
		// The only allow entries are wildcards C4 would drop, so narrowing the
		// profile while dropping them would leave nothing reachable.
		//exhaustruct:ignore // a config finding reports no denial and no count
		evidence := Evidence{
			Summary: "the network profile " + profiles + " admits broad egress and its egress-allow list holds only " +
				"wildcard entries; narrowing to none while dropping them would deny all egress",
			Channel: evidenceChannelConfig,
		}
		//exhaustruct:ignore // a reported-only finding proposes no write
		return Finding{Evidence: evidence, Kind: KindConfig}, true
	}
	//exhaustruct:ignore // a config finding reports no denial and no count
	evidence := Evidence{
		Summary:      "the network profile " + profiles + " admits broad egress",
		Destinations: sortedUnique(policy.EgressAllow),
		Channel:      evidenceChannelConfig,
	}
	write := Write{
		Scope: f.ownerScope("network.profile"),
		Text:  "This sets the terminal none profile and keeps the current egress-allow list, so only the listed hosts remain reachable.",
		//exhaustruct:ignore // a setting never removes and adds no allow-list entries
		Action: &ConfigKeyWrite{Key: "network.profile", Value: network.ProfileNone.String()},
	}
	//exhaustruct:ignore // EvidenceHash is stamped by ConfigFindings
	return Finding{Evidence: evidence, Writes: []Write{write}, Kind: KindConfig}, true
}

// agentPostureFinding reports an agents.<agent>.network section that sets a
// broad profile or a wildcard allow entry of its own. C3 and C4 write the
// shared keys, which do not reach the agent's settings, so the section is
// reported for the user to narrow; it is judged on its own values, since the
// shared policy it is compared to may be the one C3 and C4 are narrowing.
func agentPostureFinding(agentName string, profiles []network.Profile, egressAllow []string) (Finding, bool) {
	var widenings []string
	if profiles != nil && !slices.Equal(profiles, []network.Profile{network.ProfileNone}) {
		widenings = append(widenings, "the profile "+profileList(profiles))
	}
	var wildcards []string
	for _, entry := range egressAllow {
		if slices.Contains(wildcardEgressEntries, entry) {
			wildcards = append(wildcards, entry)
		}
	}
	if len(wildcards) > 0 {
		widenings = append(widenings, "the wildcard egress-allow entry "+strings.Join(sortedUnique(wildcards), ", "))
	}
	if len(widenings) == 0 {
		return Finding{}, false
	}
	//exhaustruct:ignore // a config finding reports no denial and no count
	evidence := Evidence{
		Summary: "agents." + agentName + ".network gives " + agentName + " broad egress of its own: " +
			strings.Join(widenings, "; ") + "; narrow that section to harden it",
		Channel: evidenceChannelConfig,
	}
	//exhaustruct:ignore // a reported-only finding proposes no write
	return Finding{Evidence: evidence, Kind: KindConfig}, true
}

// wildcardEgressFinding is C4: an egress-allow entry that admits every host is
// dropped, keeping the remaining entries. A list whose every entry is a wildcard
// has nothing to keep, so dropping them would deny all egress: it is reported,
// not written.
func (f ConfigFacts) wildcardEgressFinding(policy network.Policy) (Finding, bool) {
	var dropped []string
	for _, entry := range policy.EgressAllow {
		if slices.Contains(wildcardEgressEntries, entry) {
			dropped = append(dropped, entry)
		}
	}
	if len(dropped) == 0 {
		return Finding{}, false
	}
	remaining := remainingAfterWildcardDrop(policy.EgressAllow)
	if len(remaining) == 0 {
		//exhaustruct:ignore // a config finding reports no denial and no count
		evidence := Evidence{
			Summary: "the egress-allow list holds only wildcard entries: " + strings.Join(sortedUnique(dropped), ", ") +
				"; dropping them would deny all egress",
			Channel: evidenceChannelConfig,
		}
		//exhaustruct:ignore // a reported-only finding proposes no write
		return Finding{Evidence: evidence, Kind: KindConfig}, true
	}
	//exhaustruct:ignore // a config finding reports no denial and no count
	evidence := Evidence{
		Summary:      "the egress-allow list contains a wildcard entry: " + strings.Join(sortedUnique(dropped), ", "),
		Destinations: remaining,
		Channel:      evidenceChannelConfig,
	}
	write := Write{
		Scope: f.ownerScope(EgressAllowKey),
		Text:  "This drops the wildcard entry and keeps the remaining allow entries.",
		//exhaustruct:ignore // a setting never removes and adds no allow-list entries
		Action: &ConfigKeyWrite{Key: EgressAllowKey, Value: remaining},
	}
	//exhaustruct:ignore // EvidenceHash is stamped by ConfigFindings
	return Finding{Evidence: evidence, Writes: []Write{write}, Kind: KindConfig}, true
}

// remainingAfterWildcardDrop returns the egress-allow entries C4 keeps: every
// entry that is not a wildcard, sorted and de-duplicated.
func remainingAfterWildcardDrop(entries []string) []string {
	var kept []string
	for _, entry := range reachableEgress(entries) {
		if !slices.Contains(wildcardEgressEntries, entry) {
			kept = append(kept, entry)
		}
	}
	return sortedUnique(kept)
}

// reachableEgress drops the empty entries the network spec drops, so a finding's
// allow list matches what the launcher would admit: an entry that is only the
// empty string is not a reachable host.
func reachableEgress(entries []string) []string {
	return slices.DeleteFunc(slices.Clone(entries), func(entry string) bool { return entry == "" })
}

// provisionHostConfigFinding is C6: host-config provisioning is turned off. Its
// Text points at a learning run, which derives a managed config before the
// host-config copy is disabled.
func (f ConfigFacts) provisionHostConfigFinding() (Finding, bool) {
	if !f.Config.ProvisionHostConfig {
		return Finding{}, false
	}
	//exhaustruct:ignore // a config finding reports no destinations and no count
	evidence := Evidence{
		Summary: "host-config provisioning copies the agent's host config into the VM",
		Channel: evidenceChannelConfig,
	}
	write := Write{
		Scope: f.ownerScope("provision-host-config"),
		Text:  "This turns host-config provisioning off. Run `agents-sandbox run --learn` first to derive a managed config from a real session.",
		//exhaustruct:ignore // a setting never removes and adds no allow-list entries
		Action: &ConfigKeyWrite{Key: "provision-host-config", Value: false},
	}
	//exhaustruct:ignore // EvidenceHash is stamped by ConfigFindings
	return Finding{Evidence: evidence, Writes: []Write{write}, Kind: KindConfig}, true
}

// inlineConfigFindings is C7: a static secret left inline in a managed agent
// config is moved to env.secret.yaml at the per-slug user scope, and the config
// keeps a reference to the named env var. The value stays in memory; the finding
// carries the env-var name and hosts the entry declares, never a guessed host. A
// credential the move cannot serve — one whose source config reaches every
// project of its scope, one reached through a symlink, or one whose env var the
// per-slug or the project secret files declare, including a project layer the
// trust gate withheld — is reported rather than moved; so is one whose project
// secret file cannot be checked, which may declare the name.
func (f ConfigFacts) inlineConfigFindings() []Finding {
	profile, ok := agent.Lookup(f.Config.Agent)
	if !ok {
		return nil
	}
	// A registered profile's dir names are validated at registration, so the
	// error is unreachable; a failure drops the names, as an unknown agent does.
	names, _ := agent.ConfigDirNames(profile)
	declared := f.perSlugSecretEnvVars()
	var findings []Finding
	for _, scope := range f.Scopes {
		for _, name := range names {
			findings = append(
				findings,
				inlineConfigFindingsInScope(
					scope,
					f.Logger,
					scope.AgentConfigDir(name),
					declared,
					f.Paths,
				)...,
			)
		}
	}
	dropDisagreeingHeaderLimits(findings)
	return findings
}

// dropDisagreeingHeaderLimits leaves a secret unlimited when the writes of its
// name carry different header limits: the applier keeps one write per name, and
// either limit could break the other credential's login.
func dropDisagreeingHeaderLimits(findings []Finding) {
	first := map[string][]string{}
	disagreeing := map[string]bool{}
	for _, finding := range findings {
		for _, write := range finding.Writes {
			if secret := write.Secret(); secret != nil {
				if limit, seen := first[secret.EnvVar]; !seen {
					first[secret.EnvVar] = secret.HeaderFields
				} else if !slices.Equal(limit, secret.HeaderFields) {
					disagreeing[secret.EnvVar] = true
				}
			}
		}
	}
	for i := range findings {
		for _, write := range findings[i].Writes {
			if secret := write.Secret(); secret != nil && disagreeing[secret.EnvVar] {
				secret.HeaderFields = nil
				findings[i].Evidence.HeaderFields = nil
			}
		}
	}
}

// perSlugSecretEnvVars are the env vars the per-slug user scope already
// declares. C7's move target is the per-slug secret file, so an inline
// credential whose env var is already declared there would overwrite the value
// and host scope the user set for this repo. Both spellings count: the launcher
// merges every scope's legacy specs before every scope's YAML specs, so a new
// entry in the YAML file would override a per-slug legacy `env.secret` entry.
func (f ConfigFacts) perSlugSecretEnvVars() map[string]bool {
	for _, scope := range f.Scopes {
		if scope.Kind != configpaths.ScopePerSlugUser {
			continue
		}
		declared := make(map[string]bool)
		for name := range envsecret.ParseSecretSpecLegacy(scope.EnvSecretFile(), f.Logger) {
			declared[name] = true
		}
		for name := range envsecret.ParseSecretSpecYAML(scope.EnvSecretYAMLFile(), f.Logger) {
			declared[name] = true
		}
		return declared
	}
	return nil
}

// secretWriteToken is the guest-visible placeholder a per-slug write acts on. An
// empty value marks a write the activation scan does not cover: a removal names
// no token, and a session proposal learns its own declaration at apply time.
func secretWriteToken(secret *SecretWrite) string {
	if secret == nil || secret.Remove || secret.Placeholder == "" {
		return ""
	}
	return secret.Placeholder
}

// inlineConfigFindingsInScope classifies every regular file under the scope's
// agent config dir and returns a finding per inline static credential. A file
// that is a login store or the dotenv (SkipsInlineCredentials) is never read as
// a static secret — invariant 2 keeps the credential store out of the managed
// layer — and the read goes through the project guard, so a project-scope file
// changed since it was approved is refused. A per-slug file reached through a
// symlink is marked so its finding reports it instead of moving it. A file that
// names no credential contributes nothing.
func inlineConfigFindingsInScope(
	scope configpaths.ConfigScope,
	logger termio.Logger,
	dir string,
	declared map[string]bool,
	paths configpaths.ConfigPaths,
) []Finding {
	entries, err := os.ReadDir(dir)
	// gomutants:disable-next-line BRANCH_IF reason="a failed ReadDir leaves entries nil, so the loop finds no file and the fall-through contributes no finding either"
	if err != nil {
		return nil
	}
	var findings []Finding
	for _, entry := range entries {
		// gomutants:disable-next-line BRANCH_IF reason="a directory reaching the guarded read fails to open, so the fall-through contributes no finding either"
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if readback.SkipsInlineCredentials(path) {
			continue
		}
		data, err := projectguard.ReadFile(path, configread.ReadFile)
		// gomutants:disable-next-line BRANCH_IF reason="a read failure leaves data nil, which decodes to no credentials through the same path, so the fall-through contributes nothing either"
		if err != nil {
			continue
		}
		linked := scope.Kind == configpaths.ScopePerSlugUser && ReachedThroughSymlink(path, scope.Dir)
		findings = append(
			findings,
			fileCredentials(
				scope,
				logger,
				path,
				readback.InlineCredentialsIn(path, data),
				linked,
				declared,
				paths,
			)...)
	}
	return findings
}

// fileCredentials is one classified file's findings: the names it claims with
// more than one value or endpoint set warn and stay, and every other credential
// is judged for its own finding.
func fileCredentials(
	scope configpaths.ConfigScope,
	logger termio.Logger,
	path string,
	credentials []readback.Credential,
	linked bool,
	declared map[string]bool,
	paths configpaths.ConfigPaths,
) []Finding {
	ambiguous := ambiguousInlineEnvVars(credentials)
	var findings []Finding
	for _, credential := range credentials {
		if ambiguous[credential.EnvVar] {
			// The same file holds two claims on one name, and the applier's
			// value lookup resolves by name, not by the entry the finding names
			// while its writes keep only the last scope. Moving either could
			// persist the other's value or endpoints, so neither is moved.
			if logger != nil {
				logger.Warnf(
					"%s holds more than one value or endpoint set for %s; the inline secret is not moved",
					path,
					credential.EnvVar,
				)
			}
			continue
		}
		if finding, ok := inlineConfigFinding(scope, credential, linked, declared, paths); ok {
			findings = append(findings, finding)
		}
	}
	return findings
}

// ambiguousInlineEnvVars names the env vars one file's credentials claim with
// more than one literal value or more than one endpoint set. A provider entry's
// key and a top-level env entry can name the same variable; the apply-time
// lookup resolves by name, so the value it finds need not be the one the
// proposal was built from, and two same-value claims at different endpoints each
// propose a write whose scope the per-slug secret file keeps only for the last
// one written. Either way no single write represents both claims.
func ambiguousInlineEnvVars(credentials []readback.Credential) map[string]bool {
	claimsByName := map[string][]readback.Credential{}
	for _, credential := range credentials {
		// An empty value is not a secret, so it must neither suppress a
		// non-empty value's finding nor make that value ambiguous.
		if credential.EnvVar == "" || credential.Value == "" {
			continue
		}
		claimsByName[credential.EnvVar] = append(claimsByName[credential.EnvVar], credential)
	}
	ambiguous := map[string]bool{}
	for envVar, claims := range claimsByName {
		for i, first := range claims {
			// gomutants:disable-next-line INTEGER_DECREMENT reason="starting the scan at the first claim compares it with itself, which always agrees, so the name is still ambiguous exactly when a later claim disagrees"
			if slices.ContainsFunc(claims[i+1:], func(other readback.Credential) bool {
				return first.Value != other.Value || !slices.Equal(first.Hosts, other.Hosts)
			}) {
				ambiguous[envVar] = true
				break // gomutants:disable INVERT_LOOP_CTRL reason="continuing re-judges the same name against the same claims, and re-setting the already-set true entry is idempotent"
			}
		}
	}
	return ambiguous
}

// ReachedThroughSymlink reports whether path, below scopeDir, is reached through
// a symbolic link at the file itself, a directory between scopeDir and the
// file, or scopeDir itself. A link above scopeDir (for example $HOME) is not
// counted: resolving it belongs to the host layout, not to the config. A path
// outside scopeDir is never reached through it and is not counted either.
func ReachedThroughSymlink(path, scopeDir string) bool {
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	resolvedParent, err := filepath.EvalSymlinks(filepath.Dir(scopeDir))
	// gomutants:disable-next-line BRANCH_IF reason="when path resolves and lies inside scopeDir, scopeDir's parent resolves too; an outside path falls through to the IsLocal refusal, so removing this early return cannot change the result"
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(scopeDir, path)
	// gomutants:disable-next-line BRANCH_IF reason="filepath.Rel returns an empty relative path on error, which filepath.IsLocal rejects in the next guard, so falling through refuses the path either way"
	if err != nil {
		return false
	}
	if !filepath.IsLocal(relative) {
		return false
	}
	return resolvedPath != filepath.Join(resolvedParent, filepath.Base(scopeDir), relative)
}

// inlineConfigFinding builds one C7 finding from a classified inline credential:
// a secret write adding the value at the per-slug user scope, plus a
// declarative reference write that names the env-var placeholder the config
// keeps. A credential without an env-var name, without a host, or without a
// literal value cannot be moved, so it yields no finding. The evidence names the
// credential's Source, so two inline copies of the same secret (e.g. opencode2's
// primary and alias dirs) hash distinctly and a decline for one does not skip
// the other. A credential the move cannot serve — one whose source config
// reaches every project of its scope, one reached through a symlink, or whose
// env var the per-slug secret file or the project secret files declare — is
// reported, not moved, like one whose project secret file cannot be checked.
func inlineConfigFinding(
	scope configpaths.ConfigScope,
	credential readback.Credential,
	linked bool,
	declared map[string]bool,
	paths configpaths.ConfigPaths,
) (Finding, bool) {
	hosts := sortedUnique(credential.Hosts)
	if credential.EnvVar == "" || len(hosts) == 0 || credential.Value == "" {
		return Finding{}, false
	}
	//exhaustruct:ignore // a config finding reports no denial and no count
	evidence := Evidence{
		Summary: "static secret " + credential.EnvVar + " is inline in the managed agent config " +
			credential.Source,
		Destinations: hosts,
		HeaderFields: credential.HeaderFields,
		Channel:      evidenceChannelConfig,
	}
	if scope.Kind == configpaths.ScopeGenericUser || scope.Kind == configpaths.ScopeGroup {
		// The move target is the per-slug secret file, and the reference kept
		// in the shared config would substitute the per-repository secret for
		// this repository's clones alone: the shared scope's other projects
		// would be left without the key. The value belongs in the scope's own
		// env.secret.yaml, which every project of the scope loads, so the
		// finding sends the user there by hand.
		evidence.Summary += "; a per-repository secret plus a reference in this shared config leaves " +
			"other repositories without the key, so move it by hand into " + scope.EnvSecretYAMLFile()
		//exhaustruct:ignore // a reported-only finding proposes no write
		return Finding{Evidence: evidence, Kind: KindConfig}, true
	}
	if linked {
		// The linked file may belong to another scope or project, so the move
		// cannot assume it is this repository's own config.
		evidence.Summary += "; the per-slug agent config is reached through a symlink, " +
			"so the linked file may belong to another scope; move it by hand"
		//exhaustruct:ignore // a reported-only finding proposes no write
		return Finding{Evidence: evidence, Kind: KindConfig}, true
	}
	if declared[credential.EnvVar] {
		// The move target is the per-slug secret file, which already declares
		// this env var; writing there would replace the entry the user set, so
		// the finding is reported, not moved (as C2 reports a generic-scope
		// dangerous secret, which likewise has no safe write target).
		evidence.Summary += "; the per-slug scope already declares it"
		//exhaustruct:ignore // a reported-only finding proposes no write
		return Finding{Evidence: evidence, Kind: KindConfig}, true
	}
	projectFile, err := secretbinding.ProjectDeclaration(paths, credential.EnvVar)
	if err != nil {
		// Such a file may already bind the name, and a written move could be
		// shadowed or could shadow a sibling clone's own entry, so no move is
		// proposed; harden is re-runnable once the file is readable.
		evidence.Summary += "; " + err.Error() + ", so the key is not moved"
		//exhaustruct:ignore // a reported-only finding proposes no write
		return Finding{Evidence: evidence, Kind: KindConfig}, true
	}
	if projectFile != "" {
		// The project scope, which outranks the per-slug one, already binds the
		// name: a project env.secret.yaml entry wins the loaded merge for this
		// checkout, and a legacy entry is overridden by a per-slug env.secret.yaml
		// entry in every clone of the remote. Either way the move would shadow
		// a declaration, so the key stays in the config in plain text.
		evidence.Summary += "; the project secret file " +
			filepath.Join(configpaths.WithProjectLayer(paths).ProjectConfigDir(), projectFile) +
			" declares " + credential.EnvVar + ", so the key stays in the config in plain text"
		//exhaustruct:ignore // a reported-only finding proposes no write
		return Finding{Evidence: evidence, Kind: KindConfig}, true
	}
	//exhaustruct:ignore // an inline credential never removes; its target is set below
	inlineSecret := &SecretWrite{
		EnvVar:       credential.EnvVar,
		Provider:     credential.Provider,
		Hosts:        hosts,
		HeaderFields: credential.HeaderFields,
		// The move target declares the name fresh: no per-slug or project entry
		// declares it, so the env-var default placeholder applies.
		Placeholder: envsecret.PlaceholderFor(credential.EnvVar),
		Source:      credential.Source,
	}
	inlineSecret.Target = secretWriteToken(inlineSecret)
	secretWrite := Write{
		Scope:  ScopePerSlugUser,
		Text:   "This moves the value to env.secret.yaml at the per-slug user scope.",
		Action: inlineSecret,
	}
	reference := Reference{EnvVar: credential.EnvVar}
	referenceWrite := Write{
		Scope:  scopeWriteScope(scope.Kind),
		Text:   reference.Text(inlineSecret.Placeholder),
		Action: &reference,
	}
	//exhaustruct:ignore // EvidenceHash is stamped by ConfigFindings
	return Finding{Evidence: evidence, Writes: []Write{secretWrite, referenceWrite}, Kind: KindConfig}, true
}

// ownerScope returns the scope harden writes a launcher-config key to: the
// project scope when the project layer owns the key (the write then goes through
// the trust gate), and the per-slug user scope otherwise, including for a group
// owner whose shared file is never written directly (the applier picks the
// literal override shape when the group's winning key is literal dotted, and
// reports and skips a key the project shadows).
func (f ConfigFacts) ownerScope(key string) Scope {
	if owner, owned := viperconfig.LayerSettingOwner(
		f.Paths,
		f.Slug,
		key,
	); owned &&
		owner == f.Paths.ProjectConfigDir() {
		return ScopeProject
	}
	return ScopePerSlugUser
}

// scopeWriteScope maps a config scope to the analyser write scope harden can
// address: the project scope for the project layer, and the per-slug user scope
// otherwise — the applier's only non-project target, so a generic-user finding
// is written at the trusted per-slug scope.
func scopeWriteScope(kind configpaths.ScopeKind) Scope {
	if kind == configpaths.ScopeProject {
		return ScopeProject
	}
	return ScopePerSlugUser
}

// scopeLabel names a config scope in a finding's evidence.
func scopeLabel(kind configpaths.ScopeKind) string {
	switch kind {
	case configpaths.ScopeProject:
		return "project scope"
	case configpaths.ScopePerSlugUser:
		return "per-slug user scope"
	case configpaths.ScopeGenericUser:
		return "generic user scope"
	case configpaths.ScopeGroup:
		return "group scope"
	default:
		return "config scope"
	}
}

// specHosts returns a secret spec's declared hosts: its hosts list plus its
// single host, sorted and de-duplicated.
func specHosts(spec envsecret.SecretSpec) []string {
	hosts := slices.Clone(spec.Hosts)
	if spec.Host != "" {
		hosts = append(hosts, spec.Host)
	}
	return sortedUnique(hosts)
}

// sortedSpecKeys returns a secret-spec map's keys in sorted order, so findings
// do not depend on map iteration order.
func sortedSpecKeys(specs map[string]envsecret.SecretSpec) []string {
	keys := make([]string, 0, len(specs))
	for key := range specs {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// profileList renders a policy's profiles as a comma-separated list.
func profileList(profiles []network.Profile) string {
	names := make([]string, len(profiles))
	for i, profile := range profiles {
		names[i] = profile.String()
	}
	return strings.Join(names, ", ")
}

// sortFindings orders findings deterministically, so a re-run over the same
// configuration emits the same sequence.
func sortFindings(findings []Finding) {
	sort.SliceStable(findings, func(i, j int) bool {
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="a stable sort orders equal keys by input position, so < and <= produce the same sequence"
		return findingSortKey(findings[i]) < findingSortKey(findings[j])
	})
}

// findingSortKey is the ordering key sortFindings compares: the finding's kind,
// its evidence summary, then each write's scope, key, and target.
func findingSortKey(f Finding) string {
	var key strings.Builder
	key.WriteString(string(f.Kind))
	// gomutants:disable-next-line STATEMENT_REMOVE,INTEGER_INCREMENT reason="the separator byte only has to be present; its exact value and the collision-freedom of two concatenated components do not change the deterministic order the stable sort produces"
	key.WriteByte(0)
	key.WriteString(f.Evidence.Summary)
	for _, write := range f.Writes {
		// gomutants:disable-next-line STATEMENT_REMOVE,INTEGER_INCREMENT reason="the separator byte only has to be present; its exact value and the collision-freedom of two concatenated components do not change the deterministic order the stable sort produces"
		key.WriteByte(0)
		key.WriteString(string(write.Scope))
		// gomutants:disable-next-line STATEMENT_REMOVE,INTEGER_INCREMENT reason="the separator byte only has to be present; its exact value and the collision-freedom of two concatenated components do not change the deterministic order the stable sort produces"
		key.WriteByte(0)
		switch action := write.Action.(type) {
		case *ConfigKeyWrite:
			key.WriteString(action.Key)
		case *SecretWrite:
			key.WriteString(action.EnvVar)
		case *FileModeWrite:
			key.WriteString("file-mode")
		case *ManagedConfigWrite, *HomeFileWrite, *Reference:
			// config harden proposes none of these; they key by scope alone.
		}
	}
	return key.String()
}
