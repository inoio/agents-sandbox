package analyser

import (
	"path"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// SecretHostGate decides which learned secrets strict config transfer trusts
// without asking. The session's agent writes its config, so a host counts only
// when the agent did not choose it: the catalogue host of the secret's provider
// ID as spelled, an endpoint the launcher provisioned, or a reviewed MCP server.
// Every other host is recorded on the secret so the applier asks the user.
type SecretHostGate struct {
	StrictTransfer bool
	Agent, Home    string
	// Baseline is the managed config baseline for agents with a write-back.
	Baseline transfer.EffectFingerprint
}

// Admit records on each learned secret the hosts none of the trust rules
// admits. The finding stays proposed; the applier asks the user per secret.
func (g SecretHostGate) Admit(findings []Finding) []Finding {
	if !g.StrictTransfer {
		return findings
	}
	provisioned := g.provisionedHosts()
	for _, host := range transfer.ReviewedServerHosts(g.Agent) {
		provisioned[host] = true
	}
	for index := range findings {
		for _, write := range findings[index].Writes {
			secret := write.Secret()
			if secret == nil || secret.Remove {
				continue
			}
			ownHost, _ := modelsdev.Pin().OwnHost(secret.Provider)
			var untrusted []string
			for _, host := range secret.Hosts {
				if strings.ToLower(host) != ownHost && !provisioned[strings.ToLower(host)] {
					untrusted = append(untrusted, host)
				}
			}
			secret.UntrustedHosts = sortedUnique(untrusted)
		}
	}
	return findings
}

// provisionedHosts returns the hosts of endpoints the home holds as the
// baseline does: the managed config unit for an agent with a write-back.
func (g SecretHostGate) provisionedHosts() map[string]bool {
	hosts := map[string]bool{}
	if policy, writesBack := transfer.WriteBackPolicyFor(g.Agent); writesBack {
		// A unit that cannot be read admits no endpoint.
		files, _ := transfer.ReadUnit(g.Home, policy)
		for _, file := range files {
			format, _ := configdecode.FormatFor(path.Base(file.Path))
			document, err := configdecode.ParseTransfer(format, file.Content, readback.MaxHashedBytes)
			if err == nil {
				g.collectUnchangedHosts(nil, document.Root, hosts)
			}
		}
	}
	return hosts
}

func (g SecretHostGate) collectUnchangedHosts(
	keyPath []string, node *configdecode.TransferValue, hosts map[string]bool,
) {
	for _, member := range node.Members {
		memberPath := append(slices.Clip(keyPath), member.Key)
		// An error compares as changed, and so does everything against no baseline.
		if comparison, _ := g.Baseline.Compare(memberPath, member.Value); comparison == transfer.NodeEqual {
			recordEndpointHost(member.Key, member.Value.Scalar, hosts)
		}
		g.collectUnchangedHosts(memberPath, member.Value, hosts)
	}
}

func recordEndpointHost(key, value string, hosts map[string]bool) {
	// claude-code names its endpoint by an env variable.
	if key == "ANTHROPIC_BASE_URL" {
		key = "url"
	}
	// A member that names no endpoint adds "", which is no secret's host.
	if host := strings.ToLower(readback.EndpointHost(key, value)); host != "" {
		hosts[host] = true
	}
}
