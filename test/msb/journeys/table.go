package journeys

import "slices"

// Journeys is the journey table: one entry per scenario, each run once per
// harness it lists. Every registered agent a journey does not drive carries a
// recorded exemption for that journey (Exemptions).
var Journeys = []Journey{
	uc1Journey,
	uc4Journey,
	upgradeJourney,
	configLearnJourney,
	laterConfigLearnJourney,
	attributionJourney,
	strictWriteBackJourney,
	strictSeedJourney,
	strictOpencode2CommandsJourney,
	strictClaudeSeedJourney,
	strictClaudeSubscriptionSeedJourney,
	strictPiSeedJourney,
	strictPiSaveJourney,
	setupInstructionsJourney, strictClaudeSaveJourney,
	reviewSaveJourney,
	strictCodexSeedJourney,
	strictCodexSaveJourney,
	strictNewProviderJourney,
	importedKeyUpstreamJourney,
	learningGateDeclinedJourney,
	coreSessionJourney,
	loginJourney,
	mcpLoginJourney,
	proxyObservationJourney,
	exposedLoginKeyJourney,
	loginKeyEnvRouteJourney,
	secretSpikeJourney,
	homeHookJourney,
	hostCopySwitchOffJourney,
	agentConfigMergeJourney,
	serveOnlyJourney,
	worktreeSessionJourney,
	dockerInSandboxJourney,
	notifyJourney,
	notifyWithoutErrorJourney,
	curlLessWorktreeJourney,
	curlLessNotifyJourney,
	noCoreutilsJourney,
	hermesToolOwnershipJourney,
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
// host-scoped credential on it yet, or its config transfer has no reviewed
// policy yet, so a journey cannot cover it.
var learnBlockers = map[string]string{
	"claude-code": "learn mode on this harness waits for the product (the strict seed has its own journeys): its read-back reads only the OAuth login " +
		"store and withholds settings.json, which only the strict first-run seed reviews (#821)",
}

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
	uc1Journey.Name: exemptionsFor(uc1Journey, rolloutLearnReason, learnBlockers),
	uc4Journey.Name: exemptionsFor(uc4Journey, rolloutLearnReason, learnBlockers),
	upgradeJourney.Name: exemptionsFor(
		upgradeJourney,
		"the journey drives opencode2's default-copy to strict-write-back transition; the other agents need their own journeys (#1455)",
		nil,
	),
	configLearnJourney.Name: exemptionsFor(configLearnJourney, rolloutLearnReason, map[string]string{
		claudeCodeAgentName: learnBlockers[claudeCodeAgentName],
		opencode2AgentName:  "opencode2's real Later session replay is driven by later-config-learn",
	}),
	laterConfigLearnJourney.Name: exemptionsFor(
		laterConfigLearnJourney,
		"the Later-then-`config learn` journey drives opencode2; the other harnesses replay through config-learn-replay",
		nil,
	),
	attributionJourney.Name: exemptionsFor(attributionJourney, rolloutLearnReason, learnBlockers),
	strictWriteBackJourney.Name: exemptionsFor(
		strictWriteBackJourney,
		"the journey drives opencode2's JSON/JSONC write-back; claude-code and Codex have dedicated save journeys (#1151, #1459)",
		nil,
	),
	strictSeedJourney.Name: exemptionsFor(
		strictSeedJourney,
		"the strict-seed journey drives opencode2; claude-code has its own (strict-claude-seed)",
		map[string]string{
			codexAgentName: "strict-codex-seed drives codex's seed",
		},
	),
	strictOpencode2CommandsJourney.Name: exemptionsFor(
		strictOpencode2CommandsJourney,
		"the journey drives opencode2's local MCP command seed; the other harnesses have no reviewed local MCP command policy under opencode2's config seed (#1407)",
		nil,
	),
	strictClaudeSeedJourney.Name: exemptionsFor(
		strictClaudeSeedJourney,
		"the journey drives claude-code's settings.json seed; opencode2 and codex have journeys of their own "+
			"(strict-config-seed, strict-codex-seed), and the other harnesses have no reviewed seed policy (#873)",
		nil,
	),
	strictClaudeSubscriptionSeedJourney.Name: exemptionsFor(
		strictClaudeSubscriptionSeedJourney,
		"the journey drives claude-code's settings.json seed; opencode2 and codex have journeys of their own "+
			"(strict-config-seed, strict-codex-seed), and the other harnesses have no reviewed seed policy (#873)",
		nil,
	),
	strictPiSeedJourney.Name: exemptionsFor(
		strictPiSeedJourney,
		"the strict-pi-seed journey drives pi's settings.json, models.json and mcp.json seed (#1461)",
		nil,
	),
	strictPiSaveJourney.Name: exemptionsFor(
		strictPiSaveJourney,
		"the strict-pi-save journey saves pi's settings.json write-back; the other harnesses have their own save journeys (#1461)",
		nil,
	),
	setupInstructionsJourney.Name: exemptionsFor(
		setupInstructionsJourney,
		"the `run --setup` instruction-import journey starts with claude-code; other harnesses need separate adapter coverage",
		map[string]string{
			codexAgentName:     "codex follows the claude-code J5 `run --setup` journey",
			opencode2AgentName: "opencode2 follows the claude-code J5 `run --setup` journey",
		},
	),
	strictClaudeSaveJourney.Name: exemptionsFor(
		strictClaudeSaveJourney,
		"the journey saves claude-code's settings.json; strict-config-write-back drives opencode2's write-back and strict-codex-save drives Codex",
		nil,
	),
	reviewSaveJourney.Name: exemptionsFor(
		reviewSaveJourney,
		"the Review-and-save journey offers claude-code's settings write-back and login-key proposal; "+
			"only claude-code has both proposals to review (#1542)",
		nil,
	),
	strictCodexSeedJourney.Name: exemptionsFor(
		strictCodexSeedJourney,
		"the journey drives the import of codex's hooks and config; claude-code's travel in its settings "+
			"(strict-claude-seed), and the other harnesses have journeys of their own or no reviewed seed policy (#873)",
		nil,
	),
	strictCodexSaveJourney.Name: exemptionsFor(
		strictCodexSaveJourney,
		"the journey saves a reviewed plain setting from Codex config.toml; the other harnesses have their own save journeys or no reviewed write-back policy (#1459)",
		nil,
	),
	strictNewProviderJourney.Name: exemptionsFor(
		strictNewProviderJourney,
		"the journey saves a new provider with its key and model for claude-code and codex; the other harnesses have no reviewed write-back policy (#1459)",
		nil,
	),
	importedKeyUpstreamJourney.Name: exemptionsFor(
		importedKeyUpstreamJourney,
		"only opencode2, claude-code and codex have a strict import that creates a provider's secret (#1454)",
		nil,
	),
	learningGateDeclinedJourney.Name: exemptionsFor(
		learningGateDeclinedJourney,
		"the declined #1525 copy-off question is harness-independent: one answer proves the refusal, and the learning journeys drive a learning run (#1525)",
		nil,
	),
	coreSessionJourney.Name:      exemptionsFor(coreSessionJourney, rolloutCoreReason, nil),
	loginJourney.Name:            exemptionsFor(loginJourney, loginReason, nil),
	mcpLoginJourney.Name:         exemptionsFor(mcpLoginJourney, mcpLoginReason, nil),
	proxyObservationJourney.Name: exemptionsFor(proxyObservationJourney, proxyObservationExemptReason, nil),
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
	hostCopySwitchOffJourney.Name: exemptionsFor(
		hostCopySwitchOffJourney,
		"the host-copy switch-off journey drives opencode2; the question about the home volume is harness-independent",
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
		nil,
	),
	dockerInSandboxJourney.Name: exemptionsFor(dockerInSandboxJourney, dockerInSandboxReason, nil),
	notifyJourney.Name: exemptionsFor(
		notifyJourney,
		"the agent has no session alerts yet (#1401)",
		map[string]string{"codex": "codex has no signal for a failed turn; notify-without-error covers it"},
	),
	notifyWithoutErrorJourney.Name: exemptionsFor(
		notifyWithoutErrorJourney,
		"the agent has no session alerts yet (#1401)",
		map[string]string{
			"claude-code":  "it reports failed turns, which notify covers",
			"kimi-code":    "it reports failed turns, which notify covers",
			"mistral-vibe": "it reports failed turns, which notify covers",
			"opencode2":    "it reports failed turns, which notify covers",
			"grok-build":   "it reports failed turns, which notify covers",
			"qwen-code":    "it reports failed turns, which notify covers",
		},
	),
	hermesToolOwnershipJourney.Name: exemptionsFor(
		hermesToolOwnershipJourney,
		"the ownership contract is Hermes's: Hermes declares OwnedToolPaths, and Docker's bin ownership is covered by the image integration tests",
		nil,
	),
	curlLessWorktreeJourney.Name: exemptionsFor(
		curlLessWorktreeJourney,
		"the curl-less custom-base acceptance rerun drives opencode2's guest HTTP/SSE paths (#263)",
		nil,
	),
	curlLessNotifyJourney.Name: exemptionsFor(
		curlLessNotifyJourney,
		"the curl-less custom-base acceptance rerun drives opencode2's guest HTTP/SSE paths (#263)",
		map[string]string{"mistral-vibe": "it exits on a base without CA certificates, which the fixture lacks"},
	),
	noCoreutilsJourney.Name: exemptionsFor(
		noCoreutilsJourney,
		"the no-coreutils custom-base acceptance journey drives opencode2's guest helper paths (#263)",
		nil,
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
