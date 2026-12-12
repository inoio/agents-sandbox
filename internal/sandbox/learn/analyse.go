package learn

import (
	"context"
	"sort"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// readBack reads a home volume back. It is a seam so a test drives the after-run
// without a real home volume.
var readBack = readback.Read

// applyFindings applies the derived findings. A seam for the same reason.
var applyFindings = analyser.Apply

// loadPatterns resolves the user-authorized path tier. It is a seam so a test
// can drive the write-back without reading a real config scope.
var loadPatterns = learnpatterns.Load

// Analysis is everything the after-run needs; the live path and config learn
// both build it.
type Analysis struct {
	Key          state.Key
	Slug         string // repo slug: the per-slug scope and the decline key
	CheckoutSlug string // the artefact store's directory
	Agent        string
	Paths        configpaths.ConfigPaths
	Home         string // home-volume host path
	Baseline     readback.Manifest
	// AgentConfig is the recorded (or, live, in-memory) baseline for the managed
	// config write-back: the launcher content provisioned before attach and the
	// state the capture recorded for it.
	AgentConfig AgentConfigSnapshot
	// ProvisionHostConfig is the effective preparation setting, so the drop-in
	// layer the write-back resolves is the one prepare used: a false setting
	// means the VM received no drop-in and none is synthesized.
	ProvisionHostConfig bool
	Observation         channel.Observation
	Current             network.Policy // the pre-overlay policy (never-widen diff)
	// ConfiguredSecrets holds the session's secrets by env-var name. Its values
	// must not be persisted, so config learn, which runs in another process,
	// leaves it empty and scopes every secret by its config entry.
	ConfiguredSecrets map[string]analyser.ConfiguredSecret
	// ReadBack is the home read-back the findings derive from. The live path and
	// config learn leave it zero; Analyse fills it before deriving the findings.
	ReadBack readback.ReadBack
}

// Findings derives every finding the analysis supports (network, secrets, and
// the session's managed agent config).
func (a Analysis) Findings(logger termio.Logger) []analyser.Finding {
	findings := analyser.ObservationFindings(analyser.SessionFacts{
		Paths:       a.Paths,
		Slug:        a.Slug,
		Agent:       a.Agent,
		ReadBack:    a.ReadBack,
		Observation: a.Observation,
		Current:     a.Current,

		ConfiguredSecrets: a.ConfiguredSecrets,
	})
	return append(findings, analyser.ManagedConfigFindings(analyser.ManagedConfigFacts{
		Paths:         a.Paths,
		Slug:          a.Slug,
		Home:          a.Home,
		Agent:         a.Agent,
		ReadBack:      a.ReadBack,
		SecretEnvVars: proposedSecretEnvVars(findings),
		Patterns:      a.transferPatterns(),
		Effect:        a.managedEffect(logger),
		Logger:        logger,
	})...)
}

// transferPatterns resolves the user-authorized path tier for the write-back.
// A test or a zero Analysis may have no resolved paths; there is then no tier.
func (a Analysis) transferPatterns() []keypattern.Pattern {
	if a.Paths == nil || a.Agent == "" {
		return nil
	}
	return loadPatterns(a.Paths, a.Slug, a.Agent).Patterns
}

// managedEffect builds the write-back comparison from the recorded baseline and
// the resolved layers, so a missing or refused baseline refuses instead of
// falling back to the heuristic. A policy harness always gets an effect, even
// from a zero or partial Analysis: a nil Effect would let the legacy sanitizer
// write a managed config the strict transfer never authorized. Only a harness
// with no reviewed policy returns nil (the tier-only path).
func (a Analysis) managedEffect(logger termio.Logger) analyser.ManagedEffect {
	_, hasPolicy := readback.PolicyFor(a.Agent)
	if a.Paths == nil || a.Agent == "" {
		if hasPolicy {
			return refusingManagedEffect(a)
		}
		return nil
	}
	layers, err := reprovision.ManagedConfigLayersFor(
		a.Paths, a.Agent, a.Slug, a.ProvisionHostConfig,
	)
	if err != nil {
		if logger != nil {
			logger.Warnf("learn mode: the managed agent config layers cannot be resolved: %v", err)
		}
		return refusingManagedEffect(a)
	}
	return analyser.NewManagedConfigEffect(a.AgentConfig.Content, a.AgentConfig.State, layers)
}

// refusingManagedEffect builds an effect whose empty, out-of-range layer set
// fails Proposed, so the strict write-back installs nothing.
func refusingManagedEffect(a Analysis) analyser.ManagedEffect {
	return analyser.NewManagedConfigEffect(
		a.AgentConfig.Content,
		a.AgentConfig.State,
		reprovision.ManagedConfigLayers{
			ConfigPath:  "",
			Pattern:     "",
			Layers:      nil,
			CandidateAt: 0,
			DropInAt:    -1,
		},
	)
}

// proposedSecretEnvVars returns the env-var names the observation findings
// propose as static secrets, so the managed-config write-back substitutes a
// credential only when a matching env.secret.yaml entry is proposed.
func proposedSecretEnvVars(findings []analyser.Finding) []string {
	var names []string
	for _, finding := range findings {
		for _, write := range finding.Writes {
			if write.Secret != nil && !write.Secret.Remove {
				names = append(names, write.Secret.EnvVar)
			}
		}
	}
	return names
}

// SecretValue resolves a proposed static secret's value in memory, matched by
// env-var name, from a static credential or a plain-text login key; the value
// is never persisted beyond the secret it is written to. An earlier same-env-var credential
// with an empty value is skipped, so a non-empty source still resolves.
func (a Analysis) SecretValue() func(analyser.SecretWrite) (string, bool) {
	return func(write analyser.SecretWrite) (string, bool) {
		for _, credential := range a.ReadBack.Static {
			if credential.EnvVar == write.EnvVar && credential.Value != "" {
				return credential.Value, true
			}
		}
		// A key a harness's login stored in plain text moves into its secret.
		for _, exposed := range a.ReadBack.Exposed {
			if exposed.EnvVar == write.EnvVar && exposed.Value != "" {
				return exposed.Value, true
			}
		}
		return "", false
	}
}

// Summary is what the exit prompt reports: how many services the session
// reached, how many static keys the proposal saved, the denied destinations,
// every finding's outcome, and the read-back sources it could not determine.
type Summary struct {
	ServicesReached int
	KeysUsed        int
	Denied          []string
	Results         []analyser.ApplyResult
	// Undetermined names the read-back sources (ReadBack.Unreadable) whose
	// credentials and files the session could not determine, so nothing was
	// learned from them.
	Undetermined []string
}

// Analyse reads the home back, derives the findings, and applies them
// interactively (the exit prompt decides which). It returns the summary.
func Analyse(
	ctx context.Context,
	a Analysis,
	ui termio.UI,
	mode options.Mode,
	setByFlag func(string) bool,
) (Summary, error) {
	return analyse(a, ui, mode, setByFlag, false)
}

// analyse is the shared body of Analyse and the live after-run's Save all:
// acceptAll applies every finding without asking.
func analyse(
	a Analysis,
	ui termio.UI,
	mode options.Mode,
	setByFlag func(string) bool,
	acceptAll bool,
) (Summary, error) {
	readBackState, err := readBack(a.Home, a.Agent, a.Baseline)
	if err != nil {
		return Summary{}, err
	}
	a.ReadBack = readBackState

	//exhaustruct:ignore // a session proposal keeps the placeholder its read-back resolved; it has no source to re-read it from
	results := applyFindings(a.Findings(ui), analyser.ApplyOptions{
		Paths:        a.Paths,
		Slug:         a.Slug,
		CheckoutSlug: a.CheckoutSlug,
		Agent:        a.Agent,
		UI:           ui,
		Mode:         mode,
		SetByFlag:    setByFlag,
		SecretValue:  a.SecretValue(),
		AcceptAll:    acceptAll,
	})
	return summarize(a, results), nil
}

// summarize counts the services the session reached and the static keys the
// proposal saved, and carries the denied destinations and every outcome.
func summarize(a Analysis, results []analyser.ApplyResult) Summary {
	services := map[string]bool{}
	denied := map[string]bool{}
	for _, destination := range a.Observation.Destinations {
		if destination.Host == "" || destination.AddressOnlyTunnel() {
			continue
		}
		switch {
		case destination.Denied:
			denied[destination.Host] = true
		case destination.Success && !destination.HandshakeFailed():
			services[destination.Host] = true
		}
	}
	// A denied host's accepted tunnel is not use, matching the egress lock.
	for host := range denied {
		delete(services, host)
	}
	return Summary{
		ServicesReached: len(services),
		KeysUsed:        appliedSecretCount(results),
		Denied:          sortedKeys(denied),
		Results:         results,
		Undetermined:    a.ReadBack.Unreadable,
	}
}

// appliedSecretCount counts the static secret writes the applier actually made,
// so the summary reports what was saved rather than what was proposed.
func appliedSecretCount(results []analyser.ApplyResult) int {
	count := 0
	for _, result := range results {
		if result.Outcome != analyser.OutcomeApplied {
			continue
		}
		for _, write := range result.Finding.Writes {
			if write.Secret != nil && !write.Secret.Remove {
				count++
			}
		}
	}
	return count
}

// sortedKeys returns a set's keys sorted, or nil for an empty set.
func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return nil
	}
	return keys
}
