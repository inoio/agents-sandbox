package analyser

import (
	"fmt"
	"maps"
	"path"
	"strings"

	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// exposedKeyFindings proposes, for each login store that holds a plain-text
// API key, to move the key into an env secret. A conflicted name is skipped: the
// conflict refused it everywhere, so neither the secret write nor the
// store-provisioning write may be emitted for it. The conflict is reported once
// per name; a name a static credential also claims is already reported by the
// static findings, so staticClaimed suppresses a second report. A key whose
// store names no endpoint takes its scope from learnedScope.
func exposedKeyFindings(
	exposed []readback.ExposedKey,
	conflicted map[string]bool,
	staticClaimed map[string]bool,
	learnedScope func(readback.ExposedKey) learnedKeyScope,
) []Finding {
	findings := make([]Finding, 0, len(exposed))
	reported := maps.Clone(staticClaimed)
	for _, key := range exposed {
		switch {
		case !conflicted[key.EnvVar] && len(key.Hosts) == 0:
			findings = append(findings, learnedKeyFinding(key, learnedScope(key)))
		case !conflicted[key.EnvVar]:
			findings = append(findings, exposedKeyFinding(key))
		case !reported[key.EnvVar]:
			reported[key.EnvVar] = true
			findings = append(findings, conflictingSecretFinding(key.EnvVar))
		}
	}
	return findings
}

// exposedKeyFinding moves one store's key into the env secret that replaces
// it. For a harness that reads the key from its store, the store is
// provisioned from the per-slug scope with the secret's placeholder (keep-login,
// so a renewing login later made in the VM is left alone); it replaces the
// plain-text key at the next start and survives a home-volume reset. Both
// writes are applied together: a placeholder without its secret would break
// the harness. Learn mode never writes into the home volume itself.
func exposedKeyFinding(key readback.ExposedKey) Finding {
	//exhaustruct:ignore // a store report names no denials, count, or header fields
	evidence := Evidence{
		Summary:      "An API key is stored in plain text in ~/" + key.Source + " on the home volume.",
		Destinations: key.Hosts,
		Channel:      EvidenceChannelReadback,
	}
	secret := Write{
		Scope: ScopePerSlugUser,
		Text: "Keep it on the host: " + key.EnvVar + " becomes an env secret for " +
			strings.Join(key.Hosts, ", ") + ", in the per-slug user config (every clone of the remote); " +
			"a new one is sent only in authentication headers.",
		//exhaustruct:ignore // a learned addition takes the default placeholder, never removes, and acts on no existing token; the read-back resolves the value
		Action: &SecretWrite{
			EnvVar: key.EnvVar, Provider: key.Provider, Hosts: key.Hosts, HeaderFields: modelsdev.KeyHeaders(),
		},
	}
	writes := []Write{secret}
	if key.ProvisionedStore != "" {
		writes = append(writes, provisionedStoreWrite(key))
	}
	if key.FollowUp != "" {
		writes = append(writes, Write{Scope: ScopePerSlugUser, Text: key.FollowUp, Action: nil})
	}
	//exhaustruct:ignore // EvidenceHash is stamped by ObservationFindings
	return Finding{Evidence: evidence, Writes: writes, Kind: KindObservation}
}

// provisionedStoreWrite provisions the store with the secret's placeholder in
// place of the key.
func provisionedStoreWrite(key readback.ExposedKey) Write {
	return Write{
		Scope: ScopePerSlugUser,
		Text: "~/" + key.Source + " is provisioned from the host with the secret's placeholder, " +
			"replacing the plain-text key at the next start; a login you make there later is kept.",
		Action: &HomeFileWrite{
			Target:  key.Source,
			Name:    provisionedStoreName(key.Source),
			Content: fmt.Appendf(nil, key.ProvisionedStore, envsecret.PlaceholderFor(key.EnvVar)),
		},
	}
}

// provisionedStoreName names the store's host copy after its home path, so two
// stores cannot collide: .codex/auth.json becomes codex-auth.json.
func provisionedStoreName(source string) string {
	return strings.TrimPrefix(strings.ReplaceAll(path.Clean(source), "/", "-"), ".")
}
