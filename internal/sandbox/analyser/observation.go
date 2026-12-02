package analyser

import (
	"maps"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// egressAllowKey is the config key of the network allow list the lock writes.
const egressAllowKey = "network.egress-allow"

// evidenceChannelProxy and evidenceChannelReadback name where a finding's
// evidence came from: the terminating proxy's observation, or the home
// read-back.
const (
	evidenceChannelProxy    = "proxy"
	evidenceChannelReadback = "readback"
)

// SessionFacts is everything the after-run analysis needs from one finished
// session: the home read-back, the observation channel's scrubbed capture, and
// the network policy in effect while the session ran, for the never-widen diff.
type SessionFacts struct {
	// Paths is the config-path resolver. It is carried for callers that need to
	// resolve a scope's directory; the observation finder writes per-slug only
	// and consults no layer ownership.
	Paths       configpaths.ConfigPaths
	Slug        string
	ReadBack    readback.ReadBack
	Observation channel.Observation
	Current     network.Policy // the effective policy, for the never-widen diff
	// ConfiguredSecrets maps an env-var name to the secret the session ran with. A
	// name it lacks is never scoped by attribution.
	ConfiguredSecrets map[string]ConfiguredSecret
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
		exposedKeyFindings(s.ReadBack.Exposed, conflicted, staticEnvVars(s.ReadBack.Static))...,
	)
	if networkFinding, ok := s.networkFinding(); ok {
		findings = append([]Finding{networkFinding}, findings...)
	}
	for i := range findings {
		findings[i] = findings[i].withEvidenceHash()
	}
	return findings
}

// networkFinding proposes the narrowest policy that still admits what the
// session used: the terminal `none` profile plus the current allow set unioned
// with the observed-used hosts. It emits nothing when there is no observation
// to act on, or when the current `none` policy already admits everything the
// session used — a finding whose summary promised to lock egress would be a
// misleading no-op, and the spec's denial reporting is S7's, not a finding's.
func (s SessionFacts) networkFinding() (Finding, bool) {
	destinations := s.Observation.Destinations
	used := observedUsedHosts(destinations)
	denied := deniedHosts(destinations)
	if len(used) == 0 {
		return Finding{}, false
	}

	current := s.Current.Effective()
	allow := sortedUnique(append(slices.Clone(current.EgressAllow), used...))
	if policyIsNarrowNone(current, allow) {
		if !hostnameRulesNeedInterception(current) {
			return Finding{}, false
		}
		return interceptionFinding(current, used), true
	}

	//exhaustruct:ignore // a network finding carries no credential header names
	evidence := Evidence{
		Summary:      "lock egress to the destinations this session used",
		Destinations: used,
		Denied:       denied,
		Count:        usedRequestCount(destinations),
		Succeeded:    len(used) > 0,
		Channel:      evidenceChannelProxy,
	}
	writes := []Write{
		//exhaustruct:ignore // a config write names no secret and never removes
		{
			Scope:       ScopePerSlugUser,
			ConfigKey:   "network.profile",
			ConfigValue: network.ProfileNone.String(),
			Text:        "This scopes the policy to the per-slug user config, keyed by the repo slug, so it applies to every clone of the remote.",
		},
		//exhaustruct:ignore // a config write names no secret and never removes
		{
			Scope:       ScopePerSlugUser,
			ConfigKey:   egressAllowKey,
			ConfigValue: allow,
			Text:        egressAllowText(current, used),
		},
	}
	if hostnameRulesNeedInterception(current) {
		writes = append(writes, interceptionWrite())
	}
	//exhaustruct:ignore // EvidenceHash is stamped by ObservationFindings
	return Finding{Evidence: evidence, Writes: writes, Kind: KindObservation}, true
}

// interceptionWrite turns TLS interception on in the per-slug scope.
func interceptionWrite() Write {
	//exhaustruct:ignore // a config write names no secret and never removes
	return Write{
		Scope:       ScopePerSlugUser,
		ConfigKey:   "network.intercept-tls",
		ConfigValue: string(network.InterceptOn),
		Text: "Under the strict-hostname mode a hostname rule admits only an intercepted connection, " +
			"so this turns TLS interception on.",
	}
}

// interceptionFinding is the finding for a none policy already narrowed to the
// used hosts but without interception: outside learn mode, where the overlay
// no longer forces interception, it blocks every host it allows. Its evidence
// names the hosts but no per-session count, so a decline sticks (a user whose
// secret already turns interception on declines it once).
func interceptionFinding(current network.Policy, used []string) Finding {
	write := interceptionWrite()
	if bypassed := bypassedHosts(used, current.TLSBypass); len(bypassed) > 0 {
		write.Text += " These hosts are in tls-bypass, so the strict-hostname mode keeps them denied: " +
			strings.Join(bypassed, ", ") + "."
	}
	//exhaustruct:ignore // an interception finding carries no count, denials, or header names
	evidence := Evidence{
		Summary:      "turn on TLS interception so the none profile's hostname rules admit connections",
		Destinations: used,
		Channel:      evidenceChannelProxy,
	}
	//exhaustruct:ignore // EvidenceHash is stamped by ObservationFindings
	return Finding{Evidence: evidence, Writes: []Write{write}, Kind: KindObservation}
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
	for _, credential := range s.ReadBack.Static {
		if credential.EnvVar == "" || credential.Value == "" {
			continue
		}
		hosts, headerNames, attributed := credentialHosts(credential, s.realAttribution(credential.EnvVar))
		secret, seen := merged[credential.EnvVar]
		if !seen {
			//exhaustruct:ignore // the accumulators start at their zero values
			secret = mergedSecret{provider: credential.Provider}
			names = append(names, credential.EnvVar)
		}
		secret.hosts = append(secret.hosts, hosts...)
		secret.headerNames = append(secret.headerNames, headerNames...)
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
		findings = append(findings, secretFinding(
			name,
			secret.provider,
			hosts,
			sortedUnique(secret.headerNames),
			secret.attributed,
		))
	}
	return findings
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
			hosts:         sortedUnique(credential.Hosts),
			headerNames:   sortedUnique(headerFieldNames(credential.Field)),
			hasHeaderHint: true,
		})
	}
	for _, key := range readBack.Exposed {
		//exhaustruct:ignore // a login key carries no header-field hint
		addClaim(key.EnvVar, secretClaim{value: key.Value, hosts: sortedUnique(key.Hosts)})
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
		Channel: evidenceChannelReadback,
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
	return sortedUnique(credential.Hosts), headerFieldNames(credential.Field), false
}

// secretFinding builds the per-slug secret write and its evidence. The evidence
// carries the header NAMES only, never a value.
func secretFinding(envVar, provider string, hosts, headerNames []string, attributed bool) Finding {
	channel := evidenceChannelReadback
	verb := "configured for"
	if attributed {
		channel = evidenceChannelProxy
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
	//exhaustruct:ignore // a secret write names no config key and no removal
	write := Write{
		Scope: ScopePerSlugUser,
		//exhaustruct:ignore // a proposal never removes
		Secret: &SecretWrite{
			EnvVar:       envVar,
			Provider:     provider,
			Hosts:        hosts,
			HeaderFields: headerNames,
		},
		Text: "The per-slug user config scopes this secret, keyed by the repo slug, so it applies to every clone of the remote.",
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
