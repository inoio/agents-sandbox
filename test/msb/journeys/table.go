package journeys

import (
	"maps"
	"slices"
)

// Journeys is the journey table: one entry per scenario, each run once per
// harness it lists. Every registered agent a journey does not drive carries a
// recorded exemption for that journey (Exemptions).
var Journeys = []Journey{
	uc1Journey,
	uc4Journey,
	seedProviderJourney,
	seedLocalMCPJourney,
	seedUserApprovedJourney,
	configLearnJourney,
	configLearnDeclinedJourney,
	attributionJourney,
	coreSessionJourney,
	loginJourney,
	mcpLoginJourney,
	proxyObservationJourney,
	exposedLoginKeyJourney,
	loginKeyEnvRouteJourney,
	secretSpikeJourney,
	homeHookJourney,
	agentConfigMergeJourney,
	serveOnlyJourney,
	worktreeSessionJourney,
	dockerInSandboxJourney,
	notifyJourney,
}

// placedHarnesses lists every registered agent the journey table has placed.
// It is explicit, so a newly registered agent is in no journey's exemptions
// and fails the completeness contract until it is listed here.
var placedHarnesses = []string{
	"claude-code",
	"codex",
	"goose",
	"grok-build",
	"hermes",
	"kimi-code",
	"mistral-vibe",
	"oh-my-pi",
	"opencode",
	"opencode2",
	"pi",
	"qwen-code",
}

// exemptionsFor records why journey does not drive each placed harness it
// leaves out: the harness's own reason where one is given, else fallback.
func exemptionsFor(journey Journey, fallback string, reasons map[string]string) map[string]string {
	exemptions := map[string]string{}
	for _, name := range placedHarnesses {
		if slices.Contains(journey.Harnesses, name) {
			continue
		}
		if reason, ok := reasons[name]; ok {
			exemptions[name] = reason
			continue
		}
		exemptions[name] = fallback
	}
	return exemptions
}

// learnBlockers records why a harness is not driven by the learn-mode
// journeys although the slice (#852) covered it: the product either learns no
// host-scoped credential on it yet, or its config transfer is about to be
// replaced (#849), so the journeys would pin behaviour that will change.
var learnBlockers = map[string]string{
	"claude-code": "learn mode on this harness waits for the product: its read-back reads only the OAuth login " +
		"store; settings.json, where an endpoint and key live, is neither read back nor seeded until #821",
	"codex": "learn mode on this harness waits for the product: config.toml's inline provider token is already " +
		"learned, but #849's planned strict config transfer will admit codex only once it has a reviewed key-path " +
		"policy, which does not exist yet (#849, #873)",
	"pi": "learn mode on this harness waits for the product: its read-back withholds models.json, where a " +
		"custom provider's key lives, until provider headers are classified (#820, #849)",
}

// noTransferPolicyReason is oh-my-pi's exemption from the journeys whose
// evidence is a transferred config. It runs learn mode (UC1 and the attribution
// journey drive it), but #849's strict walker writes nothing for a harness
// without a reviewed transfer policy, so a seed or write-back assertion has no
// effect to observe.
const noTransferPolicyReason = "the strict config transfer writes nothing on this harness: it has no reviewed " +
	"transfer policy, so only a path the user authorizes itself can transfer (#849)"

// transferBlockers is learnBlockers for the journeys whose evidence is a
// transferred config: oh-my-pi joined the learn-mode journeys, so it needs a
// reason of its own there.
var transferBlockers = func() map[string]string {
	blockers := maps.Clone(learnBlockers)
	blockers[ohMyPiAgentName] = noTransferPolicyReason
	return blockers
}()

// The fallback reasons per journey family.
const (
	rolloutLearnReason           = "learn mode on this harness lands with the full rollout, #794"
	rolloutCoreReason            = "core session on this harness lands with the full rollout, #794"
	loginReason                  = "the provider-login journey covers loopback browser flows in the current adapter set; other auth modes remain in the harness rollout (#794, #875)"
	mcpLoginReason               = "the MCP-OAuth journey covers remote OAuth flows in the current adapter set; other harnesses remain in the rollout (#794, #875)"
	exposedLoginKeyReason        = "learn mode inspects only codex's and claude-code's login stores for a plain-text API key (#873, #892)"
	proxyObservationExemptReason = "whether a stub route passes the learn proxy does not depend on the harness; one answers it (#955)"
	dockerInSandboxReason        = "the Docker-in-sandbox journey drives opencode2; Docker is a launcher-level capability (#791)"
)

// Exemptions records, per journey, why a registered harness is not driven by
// it. The completeness contract requires every (journey, registered agent) pair
// to be covered or exempted with a non-empty reason, so a newly registered
// harness fails the default suite until it is placed.
var Exemptions = map[string]map[string]string{
	uc1Journey.Name:                 exemptionsFor(uc1Journey, rolloutLearnReason, learnBlockers),
	uc4Journey.Name:                 exemptionsFor(uc4Journey, rolloutLearnReason, transferBlockers),
	seedProviderJourney.Name:        exemptionsFor(seedProviderJourney, rolloutLearnReason, transferBlockers),
	seedLocalMCPJourney.Name:        exemptionsFor(seedLocalMCPJourney, rolloutLearnReason, transferBlockers),
	seedUserApprovedJourney.Name:    exemptionsFor(seedUserApprovedJourney, rolloutLearnReason, transferBlockers),
	configLearnJourney.Name:         exemptionsFor(configLearnJourney, rolloutLearnReason, transferBlockers),
	configLearnDeclinedJourney.Name: exemptionsFor(configLearnDeclinedJourney, rolloutLearnReason, transferBlockers),
	attributionJourney.Name:         exemptionsFor(attributionJourney, rolloutLearnReason, learnBlockers),
	coreSessionJourney.Name:         exemptionsFor(coreSessionJourney, rolloutCoreReason, nil),
	loginJourney.Name:               exemptionsFor(loginJourney, loginReason, nil),
	mcpLoginJourney.Name:            exemptionsFor(mcpLoginJourney, mcpLoginReason, nil),
	proxyObservationJourney.Name:    exemptionsFor(proxyObservationJourney, proxyObservationExemptReason, nil),
	secretSpikeJourney.Name: exemptionsFor(
		secretSpikeJourney,
		"the secret-substitution route spike starts with opencode2 (#794)",
		nil,
	),
	homeHookJourney.Name: exemptionsFor(
		homeHookJourney,
		"the home-hook journey drives opencode2; the startup-hook and provisioning contract is harness-independent (#791)",
		nil,
	),
	agentConfigMergeJourney.Name: exemptionsFor(
		agentConfigMergeJourney,
		"the agent-config merge journey drives opencode2; the snippet-over-drop-in merge contract is harness-independent (#791, #794)",
		nil,
	),
	serveOnlyJourney.Name: exemptionsFor(
		serveOnlyJourney,
		"the serve-only journey drives opencode2, the profile with a serve daemon; serve-only is a launcher-level mode (#791)",
		nil,
	),
	worktreeSessionJourney.Name: exemptionsFor(
		worktreeSessionJourney,
		"`--worktree` needs a daemon-based agent; the other profiles run through the interactive TUI (#791)",
		map[string]string{
			opencodeAgentName: "opencode supports `--worktree` too, through its own worktree API; the journey drives opencode2 first (#791)",
		},
	),
	dockerInSandboxJourney.Name: exemptionsFor(dockerInSandboxJourney, dockerInSandboxReason, nil),
	notifyJourney.Name: exemptionsFor(
		notifyJourney,
		"notifications read the agent daemon's session event stream, which only opencode and opencode2 expose (#791)",
		map[string]string{
			opencodeAgentName: "opencode exposes a session event stream too; the journey drives opencode2 first (#791)",
		},
	),
	exposedLoginKeyJourney.Name: exemptionsFor(
		exposedLoginKeyJourney, exposedLoginKeyReason, nil,
	),
	loginKeyEnvRouteJourney.Name: exemptionsFor(
		loginKeyEnvRouteJourney, exposedLoginKeyReason, map[string]string{
			"codex": "codex reads its moved key from the provisioned auth.json, which learn-exposed-login-key covers; only claude-code reads it from its environment (#873, #892)",
		},
	),
}
