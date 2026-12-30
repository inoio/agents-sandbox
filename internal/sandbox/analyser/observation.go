package analyser

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// EgressAllowKey is the config key of the network allow list the lock writes.
const EgressAllowKey = "network.egress-allow"

// EvidenceChannelProxy and EvidenceChannelReadback name where a finding's
// evidence came from: the terminating proxy's observation, or the home
// read-back.
const (
	EvidenceChannelProxy    = "proxy"
	EvidenceChannelReadback = "readback"
)

// SessionFacts is everything the after-run analysis needs from one finished
// session: the home read-back, the observation channel's scrubbed capture, and
// the network policy in effect while the session ran, for the never-widen diff.
type SessionFacts struct {
	// Paths is the config-path resolver. It is carried for callers that need to
	// resolve a scope's directory; the observation finder writes per-slug only
	// and consults no layer ownership.
	Paths configpaths.ConfigPaths
	Slug  string
	// Agent names the harness the session ran, whose declared login hosts the
	// lock keeps for each login the read-back found.
	Agent       string
	ReadBack    readback.ReadBack
	Observation channel.Observation
	Current     network.Policy // the effective policy, for the never-widen diff
	// StrictTransfer is the strict config transfer switch, under which an agent
	// without a write-back has its secrets named in the launcher config by hand.
	StrictTransfer bool
	// Home and Baseline are the session's home and the managed baseline it was
	// provisioned with, nil when none could be read.
	Home     string
	Baseline transfer.EffectFingerprint
	// ConfiguredSecrets maps an env-var name to the secret the session ran with. A
	// name it lacks is never scoped by attribution.
	ConfiguredSecrets map[string]ConfiguredSecret
	// HomeKeys maps the env var of a home key the observation channel looked up
	// this session to the HomeKeyDigest of the one value the lookups returned; a
	// name they returned two values for is absent. It is never persisted, so a
	// replay leaves it empty and scopes no home key.
	HomeKeys map[string]string
}

// ConfiguredSecret is a secret the session ran with: its value and the hosts the
// user allows it to reach, each a hostname, a "*.suffix", or "*".
type ConfiguredSecret struct {
	Value string
	Hosts []string
}

// ObservationFindings derives the network and secret findings a session's
// observation supports. Every write is per-slug and non-removing: the proposal
// never removes a user-set entry and never widens a policy, because the
// proposed allow set is the current allow set plus only the destinations the
// session actually used. A denied destination is evidence, never an allow entry.
func ObservationFindings(s SessionFacts) []Finding {
	conflicted := conflictedEnvVars(s.ReadBack)
	findings := append(
		s.secretFindings(conflicted),
		exposedKeyFindings(s.ReadBack.Exposed, conflicted, staticEnvVars(s.scannedSecrets()), s.learnedScope)...,
	)
	findings = append(s.networkFindings(), findings...)
	for i := range findings {
		findings[i] = findings[i].withEvidenceHash()
	}
	return findings
}

// networkFindings proposes the network policy change the session supports and
// reports what it leaves out for the agent's login.
func (s SessionFacts) networkFindings() []Finding {
	current := s.Current.Effective()
	used := observedUsedHosts(s.Observation.Destinations)
	denied := deniedHosts(s.Observation.Destinations)
	login := s.loginHosts(current, used, denied)
	var findings []Finding
	lock, proposesLock := networkFinding(current, s.Observation.Destinations, login.kept, s.Agent)
	if proposesLock {
		findings = append(findings, lock)
	}
	if !bypassDeniesHostnameRules(current, proposesLock) {
		login.bypassBlocked = nil
	}
	if notice, ok := login.noticeFinding(proposesLock); ok {
		findings = append(findings, notice)
	}
	return findings
}

// networkFinding proposes the narrowest policy that still admits what the
// session used: the terminal `none` profile plus the current allow set unioned
// with the observed-used hosts and the login hosts kept for the agent. It
// emits nothing when there is no observation to act on, or when the current
// `none` policy already admits everything the session used — a finding whose
// summary promised to lock egress would be a misleading no-op, and the spec's
// denial reporting is S7's, not a finding's.
//
// The lock is the session agent's own (agents.<agent>.network), so the
// repository's other agents keep the shared policy; with no agent named it is
// written to the shared network keys.
func networkFinding(
	current network.Policy, destinations []channel.Destination, loginKept []string, agentName string,
) (Finding, bool) {
	used := observedUsedHosts(destinations)
	if len(used) == 0 {
		return Finding{}, false
	}
	allow := sortedUnique(slices.Concat(current.EgressAllow, used, loginKept))
	if policyIsNarrowNone(current, allow) {
		if hostnameRulesNeedInterception(current) {
			return interceptionFinding(current, used, agentName), true
		}
		return Finding{}, false
	}

	//exhaustruct:ignore // a network finding carries no credential header names
	evidence := Evidence{
		Summary:      "lock " + egressOf(agentName) + " to the destinations this session used",
		Destinations: used,
		Denied:       deniedHosts(destinations),
		Count:        usedRequestCount(destinations),
		Succeeded:    len(used) > 0,
		Channel:      EvidenceChannelProxy,
	}
	// The allow list is written before the profile narrows to none: a lock
	// that fails between the two leaves a wider allow list under the old
	// profile, which a retry still reads as admitting the login hosts.
	writes := []Write{
		{
			Scope: ScopePerSlugUser,
			Text:  egressAllowText(current, slices.Concat(used, loginKept)),
			//exhaustruct:ignore // the additive lock never removes; the planner resolves its inherited entries
			Action: &ConfigKeyWrite{
				Key:        lockKey(agentName, "egress-allow"),
				Value:      allow,
				LoginHosts: loginKept,
				AddEntries: sortedUnique(slices.Concat(used, loginKept)),
			},
		},
		{
			Scope: ScopePerSlugUser,
			Text:  lockScopeText(agentName),
			//exhaustruct:ignore // a setting never removes and adds no allow-list entries
			Action: &ConfigKeyWrite{Key: lockKey(agentName, "profile"), Value: network.ProfileNone.String()},
		},
	}
	if hostnameRulesNeedInterception(current) {
		writes = append(writes, interceptionWrite(agentName))
	}
	//exhaustruct:ignore // EvidenceHash is stamped by ObservationFindings
	return Finding{Evidence: evidence, Writes: writes, Kind: KindObservation}, true
}

// sessionLoginHosts sorts the hosts the agent's logins renew at for the lock:
// kept hosts the lock adds, unadmitted hosts the current policy does not admit
// (adding them would widen it), the hosts of those an egress-deny entry
// blocks, the allowed hosts tls-bypass covers, and the logins whose hosts the
// agent does not declare.
type sessionLoginHosts struct {
	kept          []string
	unadmitted    []string
	denyBlocked   []string
	bypassBlocked []string
	unknownLogins []string
}

// loginHosts resolves the hosts each login the read-back found renews at, from
// the session agent's declaration. A host the session saw denied, or a deny
// entry covers, is unadmitted whatever the allow list says, because the
// runtime applies deny rules first. A host the session used, or the current
// allow list already covers, is neither kept nor reported.
func (s SessionFacts) loginHosts(current network.Policy, used, denied []string) sessionLoginHosts {
	var result sessionLoginHosts
	describer, declares := agent.AsLoginHostsDescriber(lookupAgent(s.Agent))
	for _, login := range s.ReadBack.Login {
		var hosts []string
		known := false
		if declares {
			hosts, known = describer.LoginHosts()[login.Provider]
		}
		if !known {
			result.unknownLogins = append(result.unknownLogins, login.Provider)
			continue
		}
		for _, host := range hosts {
			switch {
			case EgressEntriesCover(current.EgressDeny, host):
				result.denyBlocked = append(result.denyBlocked, host)
			case containsHost(denied, host):
				result.unadmitted = append(result.unadmitted, host)
			case containsHost(used, host):
			case EgressEntriesCover(current.EgressAllow, host):
				result.bypassBlocked = append(result.bypassBlocked, bypassedHosts([]string{host}, current.TLSBypass)...)
			case slices.Contains(current.Profiles, network.ProfilePublic):
				result.kept = append(result.kept, host)
			default:
				result.unadmitted = append(result.unadmitted, host)
			}
		}
	}
	result.kept = sortedUnique(result.kept)
	result.unadmitted = sortedUnique(result.unadmitted)
	result.denyBlocked = sortedUnique(result.denyBlocked)
	result.bypassBlocked = sortedUnique(result.bypassBlocked)
	result.unknownLogins = sortedUnique(result.unknownLogins)
	return result
}

// lookupAgent returns the registered agent named name, or nil for an empty or
// unknown name, which declares nothing.
func lookupAgent(name string) agent.Agent {
	if name == "" {
		return nil
	}
	found, _ := agent.Lookup(name)
	return found
}

// noticeFinding is the report-only finding naming the login hosts the policy
// leaves out and, beside a proposed lock, the logins whose hosts are unknown;
// it does not repeat those on every run once a lock is in place, because the
// user cannot act on them. It is a finding of its own rather than a lock
// write's text, so a reviewed or saved-all session reports it whether or not
// a lock is proposed.
func (l sessionLoginHosts) noticeFinding(proposesLock bool) (Finding, bool) {
	var guidance []string
	if len(l.unadmitted) > 0 {
		guidance = append(guidance, "The network policy leaves out the hosts the agent's login renews its token at: "+
			strings.Join(l.unadmitted, ", ")+". Allow them in network.egress-allow, or the agent has to log in "+
			"again once its token expires.")
	}
	if len(l.denyBlocked) > 0 {
		guidance = append(guidance, "network.egress-deny blocks the hosts the agent's login renews its token at: "+
			strings.Join(l.denyBlocked, ", ")+". Narrow that entry, or the agent has to log in again once its "+
			"token expires.")
	}
	if len(l.bypassBlocked) > 0 {
		guidance = append(guidance, "These hosts the agent's login renews its token at are in tls-bypass, so the "+
			"strict-hostname mode keeps them denied: "+strings.Join(l.bypassBlocked, ", ")+".")
	}
	if proposesLock && len(l.unknownLogins) > 0 {
		guidance = append(guidance, "The hosts these logins renew their token at are not known, so the network "+
			"policy admits them only if it lists them: "+strings.Join(displayedProviders(l.unknownLogins), ", ")+".")
	}
	if len(guidance) == 0 {
		return Finding{}, false
	}
	write := Write{Scope: ScopePerSlugUser, Text: strings.Join(guidance, " "), Action: nil}
	//exhaustruct:ignore // a report-only finding carries no count, denials, or header names
	evidence := Evidence{
		Summary:      "the agent's login may not renew its token under the network policy.",
		Destinations: slices.Concat(l.unadmitted, l.denyBlocked, l.bypassBlocked),
		Channel:      EvidenceChannelReadback,
	}
	//exhaustruct:ignore // EvidenceHash is stamped by ObservationFindings
	return Finding{Evidence: evidence, Writes: []Write{write}, Kind: KindObservation}, true
}

// displayedProviders renders login provider names, which the sandbox home
// supplies, as inert text: a name that is not a plain identifier is quoted with
// its control and non-ASCII characters escaped.
func displayedProviders(providers []string) []string {
	displayed := make([]string, 0, len(providers))
	for _, provider := range providers {
		if !plainProviderName.MatchString(provider) {
			provider = strconv.QuoteToASCII(provider)
		}
		displayed = append(displayed, provider)
	}
	return displayed
}

// plainProviderName matches a provider name that renders as itself.
var plainProviderName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// containsHost reports whether hosts names host, compared without regard to
// case, since the proxy records a host as the request spelled it.
func containsHost(hosts []string, host string) bool {
	return slices.ContainsFunc(hosts, func(candidate string) bool { return strings.EqualFold(candidate, host) })
}

// EgressEntriesCover reports whether an egress-allow or egress-deny entry
// covers host, compared without regard to case: a wildcard entry covering
// every host, an exact host, or a `.suffix` covering the domain itself and
// every name under it. Any other IP or CIDR entry covers no hostname.
func EgressEntriesCover(entries []string, host string) bool {
	host = strings.ToLower(host)
	return slices.ContainsFunc(entries, func(entry string) bool {
		if slices.Contains(wildcardEgressEntries, entry) {
			return true
		}
		entry = strings.ToLower(entry)
		if domain, isSuffix := strings.CutPrefix(entry, "."); isSuffix {
			return host == domain || strings.HasSuffix(host, entry)
		}
		return host == entry
	})
}

// interceptionWrite turns TLS interception on in the per-slug scope.
func interceptionWrite(agentName string) Write {
	return Write{
		Scope: ScopePerSlugUser,
		Text: "Under the strict-hostname mode a hostname rule admits only an intercepted connection, " +
			"so this turns TLS interception on.",
		//exhaustruct:ignore // a setting never removes and adds no allow-list entries
		Action: &ConfigKeyWrite{Key: lockKey(agentName, "intercept-tls"), Value: string(network.InterceptOn)},
	}
}

// interceptionFinding is the finding for a none policy already narrowed to the
// used hosts but without interception: outside learn mode, where the overlay
// no longer forces interception, it blocks every host it allows. Its evidence
// names the hosts but no per-session count, so a decline sticks (a user whose
// secret already turns interception on declines it once).
func interceptionFinding(current network.Policy, used []string, agentName string) Finding {
	write := interceptionWrite(agentName)
	if bypassed := bypassedHosts(used, current.TLSBypass); len(bypassed) > 0 {
		write.Text += " These hosts are in tls-bypass, so the strict-hostname mode keeps them denied: " +
			strings.Join(bypassed, ", ") + "."
	}
	//exhaustruct:ignore // an interception finding carries no count, denials, or header names
	evidence := Evidence{
		Summary: "turn on TLS interception" + forAgent(agentName) +
			" so the none profile's hostname rules admit connections",
		Destinations: used,
		Channel:      EvidenceChannelProxy,
	}
	//exhaustruct:ignore // EvidenceHash is stamped by ObservationFindings
	return Finding{Evidence: evidence, Writes: []Write{write}, Kind: KindObservation}
}

// lockKey names the key a lock setting is written to: the agent's own
// agents.<agent>.network setting, or the shared network key with no agent.
func lockKey(agentName, setting string) string {
	if agentName == "" {
		return "network." + setting
	}
	return viperconfig.AgentNetworkKey(agentName, setting)
}

// egressOf names whose egress a lock narrows. The agent is part of the
// summary, and so of the evidence hash, so declining one agent's lock does not
// hide the same proposal for another agent.
func egressOf(agentName string) string {
	if agentName == "" {
		return "egress"
	}
	return agentName + "'s egress"
}

// forAgent names the agent a network finding is for, if any.
func forAgent(agentName string) string {
	if agentName == "" {
		return ""
	}
	return " for " + agentName
}

// SharedNetworkKey returns the shared network key an agent's
// agents.<agent>.network setting stands in for, or key itself.
func SharedNetworkKey(key string) string {
	if _, shared, ok := viperconfig.ParseAgentNetworkKey(key); ok {
		return shared
	}
	return key
}

// ShadowingKeys returns the keys whose higher-layer value would keep a
// per-slug write of key from taking effect: key itself, and for an agent's
// setting the shared network key a higher layer or the environment sets over
// it. An agent's egress-allow entries add up across the layers, so only the
// shared list shadows them.
func ShadowingKeys(key string) []string {
	switch shared := SharedNetworkKey(key); shared {
	case key:
		return []string{key}
	case EgressAllowKey:
		return []string{shared}
	default:
		return []string{key, shared}
	}
}

// lockScopeText states where the lock is written and whom it applies to.
func lockScopeText(agentName string) string {
	if agentName == "" {
		return "The lock is scoped to the per-slug user config, keyed by the repo slug, " +
			"so it applies to every clone of the remote."
	}
	return "The lock is scoped to " + agentName + " in the per-slug user config, keyed by the repo slug: " +
		"it applies to " + agentName + " in every clone of the remote, and the repository's other agents " +
		"keep their own policy."
}

// egressAllowText states when the lock takes effect and names the used hosts it
// cannot open: under the strict-hostname mode a host that is both allowlisted
// and in tls-bypass stays denied, so the lock must not promise it works.
func egressAllowText(current network.Policy, used []string) string {
	text := "The network policy is creation-only: it takes effect at the next VM creation."
	if current.DisableStrict {
		return text
	}
	bypassed := bypassedHosts(used, current.TLSBypass)
	if len(bypassed) == 0 {
		return text
	}
	return text + " These hosts are in tls-bypass, so the strict-hostname mode keeps them denied: " +
		strings.Join(bypassed, ", ") + "."
}

// bypassedHosts returns the hosts a tls-bypass entry covers, compared without
// regard to case.
func bypassedHosts(hosts, bypass []string) []string {
	var covered []string
	for _, host := range hosts {
		for _, entry := range bypass {
			if hostEntryCovers(strings.ToLower(entry), strings.ToLower(host)) {
				covered = append(covered, host)
				break
			}
		}
	}
	return covered
}

// hostEntryCovers reports whether a hostname entry covers host: an exact host,
// or a "*.suffix" entry covering the suffix's subdomains (not the suffix
// itself, and not a host that merely ends in the same letters).
func hostEntryCovers(entry, host string) bool {
	if suffix, wildcard := strings.CutPrefix(entry, "*."); wildcard {
		return strings.HasSuffix(host, "."+suffix)
	}
	return host == entry
}

// bypassDeniesHostnameRules reports whether an allowed host tls-bypass covers
// is denied: the strict-hostname mode admits a hostname rule only for an
// intercepted connection, and a bypassed host is not intercepted while
// interception is on, which a proposed lock or interception change turns on and
// a current policy has unless it is off. A public policy admits the host by its
// profile, so only a policy that lists its hosts is affected.
func bypassDeniesHostnameRules(current network.Policy, proposesLock bool) bool {
	if current.DisableStrict {
		return false
	}
	if proposesLock {
		return true
	}
	return current.InterceptTLS != network.InterceptOff && !slices.Contains(current.Profiles, network.ProfilePublic)
}

// hostnameRulesNeedInterception reports whether the lock must turn TLS
// interception on for its hostname rules to admit anything: under the runtime's
// strict-hostname mode an allow rule authorizes only an intercepted connection,
// and interception left at auto is off when no secret is configured. With a
// secret configured, auto already intercepts and the write only makes it
// explicit (one VM recreate).
func hostnameRulesNeedInterception(policy network.Policy) bool {
	return policy.InterceptTLS != network.InterceptOn && !policy.DisableStrict
}

// policyIsNarrowNone reports whether policy is already the terminal `none`
// profile with exactly allow as its allow set.
func policyIsNarrowNone(policy network.Policy, allow []string) bool {
	if !slices.Equal(policy.Profiles, []network.Profile{network.ProfileNone}) {
		return false
	}
	return slices.Equal(sortedUnique(policy.EgressAllow), allow)
}

// observedUsedHosts returns the sorted, de-duplicated hosts the session used. A
// successful non-connect destination is use. An accepted connect tunnel is use
// only when its host has no denied destination: the channel records the tunnel's
// acceptance separately from a request denied through it, so a host whose only
// request was denied still carries a successful connect entry, and that tunnel
// is not evidence the host is safe to allow. A tunnel whose every terminating
// handshake failed remains in the proposed allow set as a conservative fallback:
// pinning and missing CA trust look the same to the proxy, but the client may
// work outside learn mode. The after-run does not count that tunnel as verified
// service use. A tunnel still recorded under an address is not use either (see
// channel.Destination.AddressOnlyTunnel). A denied destination is never a used
// one.
func observedUsedHosts(destinations []channel.Destination) []string {
	denied := deniedHosts(destinations)
	var hosts []string
	for _, destination := range destinations {
		if destination.Denied || !destination.Success || destination.Host == "" {
			continue
		}
		if destination.Protocol == channel.ConnectProtocol && slices.Contains(denied, destination.Host) {
			continue
		}
		if destination.AddressOnlyTunnel() {
			continue
		}
		hosts = append(hosts, destination.Host)
	}
	return sortedUnique(hosts)
}

// deniedHosts returns the sorted, de-duplicated hosts of the destinations the
// proxy's own dial refused.
func deniedHosts(destinations []channel.Destination) []string {
	var hosts []string
	for _, destination := range destinations {
		if !destination.Denied || destination.Host == "" {
			continue
		}
		hosts = append(hosts, destination.Host)
	}
	return sortedUnique(hosts)
}

// usedRequestCount sums the request counts of the destinations the session used,
// so the evidence names how often the allow set was exercised.
func usedRequestCount(destinations []channel.Destination) int {
	total := 0
	for _, destination := range destinations {
		if destination.Denied || !destination.Success || destination.Protocol == channel.ConnectProtocol {
			continue
		}
		total += destination.Count
	}
	return total
}

// secretFindings proposes one env.secret.yaml write per static env-var name. Two
// static sources can name the same env var — a dotenv entry and an inline
// provider key, or two inline entries. When every source agrees on the value and
// the host/header scope they are one secret and the finding merges them; when
// they disagree the name is ambiguous and is refused rather than migrated,
// because merging would scope one value to the other's hosts or header scope, or
// pick one value for both. An empty value is not a secret, so a source with an
// empty value contributes no finding and no hosts. A credential with no env-var
// name cannot be scoped, and a name with no host after the merge is not
// migrated: neither yields a finding. conflicted names the env-var names the
// static sources claim with conflicting identities, computed once by the caller
// so the same set governs this and the exposed-key findings.
func (s SessionFacts) secretFindings(conflicted map[string]bool) []Finding {
	var names []string
	merged := map[string]mergedSecret{}
	for _, credential := range s.scannedSecrets() {
		if credential.EnvVar == "" || credential.Value == "" {
			continue
		}
		hosts, headerNames, attributed := credentialHosts(credential, s.realAttribution(credential.EnvVar))
		secret, seen := merged[credential.EnvVar]
		if !seen {
			//exhaustruct:ignore // the accumulators start at their zero values
			secret = mergedSecret{provider: credential.Provider}
			secret.headerNames = sortedUnique(headerNames)
			names = append(names, credential.EnvVar)
		}
		// Under strict transfer, sources that name different providers name none,
		// whatever their order, so no catalogue host is claimed. Without it, the
		// provider only matches a declared binding, which the first one does.
		if s.StrictTransfer && credential.Provider != "" && credential.Provider != secret.provider {
			secret.provider = ""
		}
		// Limits that differ leave the secret unlimited: either one alone could
		// break a login, and their union limits the unlimited one.
		if !slices.Equal(secret.headerNames, sortedUnique(headerNames)) {
			secret.headerNames = nil
		}
		secret.hosts = append(secret.hosts, hosts...)
		secret.attributed = secret.attributed || attributed
		merged[credential.EnvVar] = secret
	}

	var findings []Finding
	for _, name := range names {
		secret := merged[name]
		if conflicted[name] {
			findings = append(findings, conflictingSecretFinding(name))
			continue
		}
		hosts := sortedUnique(secret.hosts)
		if len(hosts) == 0 {
			continue
		}
		finding := secretFinding(
			name,
			secret.provider,
			hosts,
			secret.headerNames,
			secret.attributed,
		)
		if s.needsManualEnvIndirection(name) {
			finding.Writes[0].Text += fmt.Sprintf(" Your launcher config needs %s = %q for the provider, "+
				"in place of the literal token.", agent.NativeEnvIndirectionKey(s.Agent), name)
		}
		findings = append(findings, finding)
	}
	return findings
}

// scannedSecrets returns the static credentials the scan stores itself. For an
// accepted unit, the scan leaves changed provider entries to write-back; their
// claims still count for conflicts. A refused unit leaves Codex's fixed native-
// indirection credentials to the independent observation finding. Without a
// baseline to compare with, the scan stores all credentials.
func (s SessionFacts) scannedSecrets() []readback.Credential {
	policy, writesBack := transfer.WriteBackPolicyFor(s.Agent)
	if !s.StrictTransfer || !writesBack || s.Baseline == nil {
		return s.ReadBack.Static
	}
	needsManualIndirection := slices.ContainsFunc(s.ReadBack.Static, func(credential readback.Credential) bool {
		return s.needsManualEnvIndirection(credential.EnvVar)
	})
	files, refusal := transfer.ReadUnit(s.Home, policy)
	if refusal != nil {
		return s.scannedSecretsAfterWriteBackRefusal(policy)
	}
	// A refused unit has no trusted effect; only native-indirection credentials may fall back to observation.
	effect, _ := transfer.UnitEffect(policy, files)
	if needsManualIndirection {
		writeBack := transfer.WriteBack(transfer.WriteBackRequest{
			Policy: policy, Baseline: s.Baseline, Held: nil, Files: files, UserPatterns: nil,
			SelectedParts: nil, DeclaredEnvVars: nil, HeaderScopes: nil, LiteralPlaceholders: nil,
		})
		if writeBack.Effect == nil {
			return s.scannedSecretsAfterWriteBackRefusal(policy)
		}
	}
	return slices.DeleteFunc(slices.Clone(s.ReadBack.Static), func(credential readback.Credential) bool {
		return slices.Contains(policy.UnitFiles(), credential.Source) && !s.provisioned(policy, effect, credential.Path)
	})
}

// scannedSecretsAfterWriteBackRefusal keeps Codex credentials the fixed config
// cannot save, because Codex needs their native env_key indirection. Other unit
// credentials stay with the strict write-back, preserving the single-source
// rule.
func (s SessionFacts) scannedSecretsAfterWriteBackRefusal(policy transfer.WriteBackPolicy) []readback.Credential {
	return slices.DeleteFunc(slices.Clone(s.ReadBack.Static), func(credential readback.Credential) bool {
		return slices.Contains(policy.UnitFiles(), credential.Source) &&
			!s.needsManualEnvIndirection(credential.EnvVar)
	})
}

// providerEntryDepth is the length of a provider entry's path, which holds the
// key together with the settings that decide where it is sent.
const providerEntryDepth = 2

// provisioned reports whether the credential at keyPath and its provider
// entry's endpoint members are as the session was provisioned with them. A
// policy that names no endpoint keeps the whole entry comparison.
func (s SessionFacts) provisioned(
	policy transfer.WriteBackPolicy, effect *configdecode.TransferDocument, keyPath []string,
) bool {
	if effect == nil {
		return false
	}
	endpointPolicy, endpointAware := policy.(transfer.CredentialEndpointPolicy)
	if !endpointAware {
		entry := keyPath[:min(providerEntryDepth, len(keyPath))]
		return s.unchanged(effect, entry)
	}
	endpoint := endpointPolicy.CredentialEndpoint(keyPath)
	if endpoint == nil {
		return s.unchanged(effect, keyPath)
	}
	entry := keyPath[:min(providerEntryDepth, len(keyPath))]
	if !s.unchangedEndpoints(effect, entry) || s.Baseline.MissingEndpoint(effect) {
		return false
	}
	return s.matches(effect, endpoint) && s.unchanged(effect, keyPath)
}

// unchangedEndpoints reports whether every endpoint member of the entry and of
// its options and settings equals the baseline's.
func (s SessionFacts) unchangedEndpoints(
	effect *configdecode.TransferDocument, entry []string,
) bool {
	containers := [][]string{entry}
	for _, option := range []string{"options", "settings"} {
		containers = append(containers, append(slices.Clip(entry), option))
	}
	for _, containerPath := range containers {
		container := transfer.LookupTransferPath(effect, containerPath)
		if container == nil {
			continue
		}
		for _, member := range container.Members {
			if readback.EndpointHost(member.Key, member.Value.Scalar) == "" {
				continue
			}
			memberPath := append(slices.Clip(containerPath), member.Key)
			if !s.unchanged(effect, memberPath) {
				return false
			}
		}
	}
	return true
}

// unchanged reports whether effect holds at keyPath a value equal to the
// baseline's; a missing node is never equal.
func (s SessionFacts) unchanged(effect *configdecode.TransferDocument, keyPath []string) bool {
	if transfer.LookupTransferPath(effect, keyPath) == nil {
		return false
	}
	return s.matches(effect, keyPath)
}

// matches reports whether effect's node at keyPath, missing included, equals
// the baseline's.
func (s SessionFacts) matches(effect *configdecode.TransferDocument, keyPath []string) bool {
	comparison, _ := s.Baseline.Compare(keyPath, transfer.LookupTransferPath(effect, keyPath))
	return comparison == transfer.NodeEqual
}

// outsideUnit returns the credentials that come from no file of the config unit.
func outsideUnit(policy transfer.WriteBackPolicy, credentials []readback.Credential) []readback.Credential {
	return slices.DeleteFunc(slices.Clone(credentials), func(credential readback.Credential) bool {
		return slices.Contains(policy.UnitFiles(), credential.Source)
	})
}

// needsManualEnvIndirection reports whether a config credential is held at a
// path the strict write-back keeps fixed, so the launcher config must name it
// by its native environment-variable key.
func (s SessionFacts) needsManualEnvIndirection(envVar string) bool {
	if !s.StrictTransfer || agent.NativeEnvIndirectionKey(s.Agent) == "" {
		return false
	}
	policy, writesBack := transfer.WriteBackPolicyFor(s.Agent)
	if !writesBack {
		return false
	}
	return slices.ContainsFunc(s.ReadBack.Static, func(credential readback.Credential) bool {
		if credential.EnvVar != envVar || !policy.FileSupported(credential.Source) {
			return false
		}
		return policy.Compare(credential.Path) != transfer.CompareNone
	})
}

// staticEnvVars returns the env-var names the static credentials claim with a
// value: the names secretFindings reports, including the conflicted ones.
func staticEnvVars(credentials []readback.Credential) map[string]bool {
	names := map[string]bool{}
	for _, credential := range credentials {
		if credential.EnvVar != "" && credential.Value != "" {
			names[credential.EnvVar] = true
		}
	}
	return names
}

// mergedSecret accumulates what every static credential sharing one env-var name
// contributes to that name's single finding.
type mergedSecret struct {
	provider    string
	hosts       []string
	headerNames []string
	attributed  bool
}

// conflictedEnvVars returns the env-var names two sources claim with a different
// value, host, or header scope: no single secret can represent them, so the name
// is refused rather than migrated, unioned, or resolved to the first or last
// source. A source is a static credential or a plain-text login key; both
// propose the same env secret, so a key and a static credential that disagree
// are as ambiguous as two static credentials. It compares the read-back's raw
// entry host and header-field hint, not the attribution-resolved scope a merged
// finding carries, so a pair the merge would scope differently is refused here as
// well. A login key carries no header-field hint, so headers are compared only
// between two static credentials. A source with an empty value is not a secret
// and takes no part. The rule is shared by the proposal and the managed-config
// write-back, so a name the proposal refuses is also one the write-back will not
// substitute.
func conflictedEnvVars(readBack readback.ReadBack) map[string]bool {
	byName := map[string][]secretClaim{}
	addClaim := func(envVar string, claim secretClaim) {
		if envVar == "" || claim.value == "" {
			return
		}
		byName[envVar] = append(byName[envVar], claim)
	}
	for _, credential := range readBack.Static {
		addClaim(credential.EnvVar, secretClaim{
			value:         credential.Value,
			hosts:         sortedUniqueHostNames(credential.Hosts),
			headerNames:   sortedUnique(headerFieldNames(credential.Field)),
			hasHeaderHint: true,
		})
	}
	for _, key := range readBack.Exposed {
		//exhaustruct:ignore // a login key carries no header-field hint
		addClaim(key.EnvVar, secretClaim{value: key.Value, hosts: sortedUniqueHostNames(key.Hosts)})
	}
	conflicted := map[string]bool{}
	for name, claims := range byName {
		if claimsDisagree(claims) {
			conflicted[name] = true
		}
	}
	return conflicted
}

// secretClaim is one source's claim on an env-var name: the value and the scope
// it would be written with.
type secretClaim struct {
	value         string
	hosts         []string
	headerNames   []string
	hasHeaderHint bool
}

// claimsDisagree reports whether any two claims on one name differ. Every pair
// is compared, so the result does not depend on the order of the claims.
func claimsDisagree(claims []secretClaim) bool {
	for i, first := range claims {
		if slices.ContainsFunc(claims[i+1:], first.conflictsWith) {
			return true
		}
	}
	return false
}

func (c secretClaim) conflictsWith(other secretClaim) bool {
	if c.value != other.value || !slices.Equal(c.hosts, other.hosts) {
		return true
	}
	return c.hasHeaderHint && other.hasHeaderHint && !slices.Equal(c.headerNames, other.headerNames)
}

// conflictingSecretFinding reports a same-env-var group whose sources disagree.
// It proposes no write: the value and scope are ambiguous, so the name is not
// migrated. The managed-config write-back substitutes only a name a secret
// finding proposed and refuses a conflicted one outright, so no file holding the
// credential is copied or emitted with an ambiguous placeholder.
func conflictingSecretFinding(envVar string) Finding {
	//exhaustruct:ignore // a conflict finding reports no destinations, count, or header names
	evidence := Evidence{
		Summary: "static credential " + envVar +
			" is set by more than one source with a different value, host, or header scope; it is not migrated",
		Channel: EvidenceChannelReadback,
	}
	//exhaustruct:ignore // a conflict finding proposes no write
	return Finding{Evidence: evidence, Kind: KindObservation}
}

// realAttribution returns the destinations the session was observed sending an
// env-var name's real value to. The proxy matched the value the session's secret
// was configured with, while the write takes the value the read-back found, so
// the attribution counts only when every static source of the name holds that
// same value. A value the home holds in plain text can be sent anywhere from
// inside the VM, so a host the configured secret does not allow never counts:
// traffic narrows the user's scope and does not widen it.
func (s SessionFacts) realAttribution(envVar string) []channel.Attribution {
	configured := s.ConfiguredSecrets[envVar]
	for _, credential := range s.ReadBack.Static {
		if credential.EnvVar == envVar && credential.Value != "" && credential.Value != configured.Value {
			return nil
		}
	}
	var entries []channel.Attribution
	for _, entry := range s.Observation.Attribution {
		if entry.Credential == envVar && entry.SawReal && configured.allows(entry.Host) {
			entry.Host = strings.ToLower(entry.Host)
			entries = append(entries, entry)
		}
	}
	return entries
}

func (c ConfiguredSecret) allows(host string) bool {
	return host != "" && slices.ContainsFunc(c.Hosts, func(entry string) bool {
		return entry == "*" || hostEntryCovers(strings.ToLower(entry), strings.ToLower(host))
	})
}

// credentialHosts returns the host set and header names to scope a static
// credential to, and whether the attribution supplied them. The attribution
// supersedes the config entry's endpoint and header-field hint. A secret write
// carries one host list and one header list, so hosts that received the value in
// different headers cannot be represented without allowing pairs nobody
// observed; they use the config entry too.
func credentialHosts(
	credential readback.Credential,
	attribution []channel.Attribution,
) ([]string, []string, bool) {
	headersByHost := map[string][]string{}
	for _, entry := range attribution {
		headersByHost[entry.Host] = sortedUnique(append(headersByHost[entry.Host], entry.HeaderNames...))
	}
	headerSets := slices.CompactFunc(
		slices.SortedFunc(maps.Values(headersByHost), slices.Compare),
		slices.Equal,
	)
	if len(headerSets) == 1 {
		return slices.Sorted(maps.Keys(headersByHost)), headerSets[0], true
	}
	headerNames := headerFieldNames(credential.Field)
	if len(headerNames) == 0 {
		headerNames = credential.HeaderFields
	}
	return sortedUnique(credential.Hosts), headerNames, false
}

// secretFinding builds the per-slug secret write and its evidence. The evidence
// carries the header NAMES only, never a value.
func secretFinding(envVar, provider string, hosts, headerNames []string, attributed bool) Finding {
	channel := EvidenceChannelReadback
	verb := "configured for"
	if attributed {
		channel = EvidenceChannelProxy
		verb = "used at"
	}
	//exhaustruct:ignore // a secret finding reports no denials and no request count
	evidence := Evidence{
		Summary:      "static credential " + envVar + " " + verb + " " + strings.Join(hosts, ", "),
		Destinations: hosts,
		Succeeded:    attributed,
		Channel:      channel,
		HeaderFields: headerNames,
	}
	write := Write{
		Scope: ScopePerSlugUser,
		Text:  "The per-slug user config scopes this secret, keyed by the repo slug, so it applies to every clone of the remote.",
		//exhaustruct:ignore // a learned addition takes the default placeholder, never removes, and acts on no existing token; the read-back resolves the value
		Action: &SecretWrite{
			EnvVar:       envVar,
			Provider:     provider,
			Hosts:        hosts,
			HeaderFields: headerNames,
		},
	}
	//exhaustruct:ignore // EvidenceHash is stamped by ObservationFindings
	return Finding{Evidence: evidence, Writes: []Write{write}, Kind: KindObservation}
}

// headerFieldNames wraps a header-field hint as a one-element list, or nil when
// there is no hint.
func headerFieldNames(field string) []string {
	if field == "" {
		return nil
	}
	return []string{field}
}

// sortedUnique returns a sorted copy of values with duplicates removed, leaving
// the caller's slice untouched. An empty input yields nil.
func sortedUnique(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	copied := slices.Clone(values)
	slices.Sort(copied)
	return slices.Compact(copied)
}

func sortedUniqueHostNames(hosts []string) []string {
	folded := slices.Clone(hosts)
	for index := range folded {
		folded[index] = strings.ToLower(folded[index])
	}
	return sortedUnique(folded)
}
