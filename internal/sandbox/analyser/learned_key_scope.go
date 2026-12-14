package analyser

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// HomeKeyDigest is the digest a run records for a home key value, so the run
// keeps no value it looked up and the after-run can still tell it is the one the
// read-back found.
func HomeKeyDigest(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

// learnedKeyScope is where the session sent a home key whose store names no
// endpoint: one host and one header, or why it has none.
type learnedKeyScope struct {
	host   string
	header string
	// observed holds every host the key's real value reached, for the evidence
	// of a key that is not scoped.
	observed []string
	// unscoped says why the key has no scope; empty when it has one.
	unscoped string
}

const (
	unobservedKeyReason = "the session did not show where it is used"
	ambiguousKeyReason  = "the session sent it to more than one destination or in more than one header, so " +
		"learn mode does not scope it: one of them may not be its provider"
)

// learnedScope derives a home key's scope from this session's attribution. It
// counts only an attribution of the value the proxy looked up for the key's env
// var, which the key must still hold, and only a real value; a configured secret
// of that name with another value is what an attribution under the name saw. It
// requires one
// host and one header: a key sent to two may have been exfiltrated to one of
// them, and the proxy cannot tell which. A replay holds no looked-up value, so
// it scopes nothing.
func (s SessionFacts) learnedScope(key readback.ExposedKey) learnedKeyScope {
	//exhaustruct:ignore // an unobserved key has no host, header, or observed set
	unobserved := learnedKeyScope{unscoped: unobservedKeyReason}
	// A name the channel never looked up reads as "", which no digest equals.
	if s.HomeKeys[key.EnvVar] != HomeKeyDigest(key.Value) {
		return unobserved
	}
	if configured, claimed := s.ConfiguredSecrets[key.EnvVar]; claimed && configured.Value != key.Value {
		return unobserved
	}
	headersByHost := map[string][]string{}
	for _, entry := range s.Observation.Attribution {
		if entry.Credential != key.EnvVar || !entry.SawReal || entry.Host == "" {
			continue
		}
		host := strings.ToLower(entry.Host)
		headersByHost[host] = sortedUnique(append(headersByHost[host], entry.HeaderNames...))
	}
	if len(headersByHost) == 0 {
		return unobserved
	}
	hosts := slices.Sorted(maps.Keys(headersByHost))
	if len(hosts) != 1 || len(headersByHost[hosts[0]]) != 1 {
		//exhaustruct:ignore // an ambiguous key has no single host or header
		return learnedKeyScope{observed: hosts, unscoped: ambiguousKeyReason}
	}
	return learnedKeyScope{host: hosts[0], header: headersByHost[hosts[0]][0], observed: hosts, unscoped: ""}
}

// unscopedAdvice tells the user how to keep an unscoped key on the host: learn
// it again in a session that uses it, when this one did not, or declare it.
func unscopedAdvice(key readback.ExposedKey, scope learnedKeyScope) string {
	declare := "declare " + key.EnvVar + " as an env secret for its provider's API host, then: " + key.FollowUp
	if scope.unscoped == unobservedKeyReason {
		return "To keep it on the host, start a learning run that uses it (run --learn), so the session learns " +
			"its host, or " + declare
	}
	return "To keep it on the host, " + declare
}

// learnedKeyFinding moves a home key into an env secret scoped to where the
// session used it, with the one-time step that points the harness at the
// secret. The user always confirms the learned scope, even under Save all: it
// becomes a standing grant for that host. A key with no scope is reported, with
// the reason, and writes nothing.
func learnedKeyFinding(key readback.ExposedKey, scope learnedKeyScope) Finding {
	stored := "An API key is stored in plain text in ~/" + key.Source + " on the home volume"
	if scope.unscoped != "" {
		//exhaustruct:ignore // a report names no denials, count, or header fields
		evidence := Evidence{
			Summary:      stored + "; " + scope.unscoped + ".",
			Destinations: scope.observed,
			Channel:      evidenceChannelProxy,
		}
		//exhaustruct:ignore // a text-only write makes no machine change
		advice := Write{
			Scope: ScopePerSlugUser,
			Text:  unscopedAdvice(key, scope),
		}
		//exhaustruct:ignore // EvidenceHash is stamped by ObservationFindings
		return Finding{Evidence: evidence, Writes: []Write{advice}, Kind: KindObservation}
	}
	//exhaustruct:ignore // a learned scope names no denials or count
	evidence := Evidence{
		Summary:      stored + "; the session used it at " + scope.host + " in the " + scope.header + " header.",
		Destinations: []string{scope.host},
		HeaderFields: []string{scope.header},
		Channel:      evidenceChannelProxy,
	}
	//exhaustruct:ignore // a secret write names no config key and no removal
	secret := Write{
		Scope: ScopePerSlugUser,
		//exhaustruct:ignore // a proposal never removes; the read-back resolves the value
		Secret: &SecretWrite{
			EnvVar: key.EnvVar, Provider: key.Provider,
			Hosts: []string{scope.host}, HeaderFields: []string{scope.header},
		},
		Text: "Keep it on the host: " + key.EnvVar + " becomes an env secret for " + scope.host +
			" in the " + scope.header + " header, learned from this session, in the per-slug user config " +
			"(every clone of the remote).",
	}
	//exhaustruct:ignore // a text-only write makes no machine change
	followUp := Write{Scope: ScopePerSlugUser, Text: key.FollowUp}
	//exhaustruct:ignore // EvidenceHash is stamped by ObservationFindings
	return Finding{Evidence: evidence, Writes: []Write{secret, followUp}, Kind: KindObservation, AlwaysAsk: true}
}
