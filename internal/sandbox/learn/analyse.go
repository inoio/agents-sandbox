package learn

import (
	"context"
	"errors"
	"sort"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/learnapply"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// readBack reads a home volume back. It is a seam so a test drives the after-run
// without a real home volume.
var readBack = readback.Read

// applyFindings applies the derived findings. A seam for the same reason.
var applyFindings = learnapply.Apply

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
	Observation  channel.Observation
	Current      network.Policy // the pre-overlay policy (never-widen diff)
	// ConfiguredSecrets holds the session's secrets by env-var name. Its values
	// must not be persisted, so config learn, which runs in another process,
	// leaves it empty and scopes every secret by its config entry.
	ConfiguredSecrets map[string]analyser.ConfiguredSecret
	// HomeKeys holds, per home key env var, the digest of the one value the
	// channel's lookups returned. It is never persisted, so config learn leaves
	// it empty and scopes no home key.
	HomeKeys map[string]string
	// ReadBack is the home read-back the findings derive from. The live path and
	// config learn leave it zero; Analyse fills it before deriving the findings.
	ReadBack readback.ReadBack
	// ManagedBaseline is the strict write-back's baseline for Key, read with
	// ReadBack; Analyse fills it, and the write-back refuses without it.
	ManagedBaseline transfer.EffectFingerprint
	// ManagedBaselineMembers are the unit members the launcher provisioned for
	// ManagedBaseline.
	ManagedBaselineMembers []string
	// ManagedBaselineHeld are the path digests the user patterns held in the
	// provisioned config (transfer.HeldPaths).
	ManagedBaselineHeld []string
	// SelectedParts limits the strict managed-config write-back to these parts.
	// Nil keeps every eligible change.
	//exhaustruct:optional
	SelectedParts *transfer.WriteBackSelection
	// StrictTransfer selects the strict write-back of the agent's config,
	// compared against the managed baseline recorded for Key.
	StrictTransfer bool
	// ProvisionHostConfig is whether provisioning copies the agent's host
	// config files into the VM, which limits what the strict write-back saves.
	ProvisionHostConfig bool
}

// Findings derives every finding the analysis supports (network, secrets, and
// the session's managed agent config). Its error is a managed agent config the
// strict write-back cannot read.
func (a Analysis) Findings(logger termio.Logger) ([]analyser.Finding, error) {
	findings := analyser.ObservationFindings(analyser.SessionFacts{
		Paths:       a.Paths,
		Slug:        a.Slug,
		Agent:       a.Agent,
		ReadBack:    a.ReadBack,
		Observation: a.Observation,
		Current:     a.Current,

		StrictTransfer:    a.StrictTransfer,
		Home:              a.Home,
		Baseline:          a.ManagedBaseline,
		ConfiguredSecrets: a.ConfiguredSecrets,
		HomeKeys:          a.HomeKeys,
	})
	managed, err := analyser.ManagedConfigFindings(analyser.ManagedConfigFacts{
		Paths:         a.Paths,
		Slug:          a.Slug,
		Home:          a.Home,
		Agent:         a.Agent,
		ReadBack:      a.ReadBack,
		SecretEnvVars: proposedSecretEnvVars(findings),
		Logger:        logger,

		StrictTransfer:  a.StrictTransfer,
		Baseline:        a.ManagedBaseline,
		BaselineMembers: a.ManagedBaselineMembers, BaselineHeld: a.ManagedBaselineHeld,
		SelectedParts:       a.SelectedParts,
		ProvisionHostConfig: a.ProvisionHostConfig,
	})
	if err != nil {
		return nil, err
	}
	return append(findings, managed...), nil
}

// derivedFindings reads the home back and derives the findings; for the strict
// write-back of an agent with a write-back policy it does so, and reads the key's managed baseline, under the
// baseline lock. A run provisions the home and then keeps or drops the baseline
// under that lock, so the findings compare one provisioning's files against its
// own baseline. Without a baseline there is none to compare against; a lock
// that cannot be taken or a baseline that cannot be read is an error, so a
// replayed session keeps it for a retry. The returned analysis carries the
// read-back and the baseline.
func (a Analysis) derivedFindings(ctx context.Context, logger termio.Logger) (Analysis, []analyser.Finding, error) {
	_, hasPolicy := transfer.WriteBackPolicyFor(a.Agent)
	strict := a.StrictTransfer && hasPolicy
	if strict {
		release, err := acquireManagedBaselineLock(ctx, a.Key)
		if err != nil {
			return Analysis{}, nil, err
		}
		defer release()
	}
	readBackState, err := readBack(a.Home, a.Agent, a.Baseline)
	if err != nil {
		return Analysis{}, nil, err
	}
	a.ReadBack = readBackState
	if strict {
		sidecar, baselineErr := readManagedBaselineSidecar(a.Key)
		if baselineErr != nil && !errors.Is(baselineErr, ErrManagedBaselineMissing) {
			return Analysis{}, nil, baselineErr
		}
		if sidecar.Effect != nil {
			a.ManagedBaseline = *sidecar.Effect
		}
		a.ManagedBaselineMembers, a.ManagedBaselineHeld = sidecar.Members, sidecar.Held
	}
	findings, err := a.Findings(logger)
	return a, findings, err
}

// holdComparison is the applier's HoldComparison for the strict write-back:
// it takes the baseline lock and keeps it while the key's baseline is still
// the one the findings were derived from, so no provisioning runs between the
// check and the write. A provisioning that dropped the baseline, or one that
// did not finish, changed the comparison, and so did a baseline replaced
// meanwhile. A baseline that cannot be read is an error, which a replayed
// session keeps for a retry.
func (a Analysis) holdComparison(ctx context.Context) (func(), error) {
	release, err := acquireManagedBaselineLock(ctx, a.Key)
	if err != nil {
		return nil, err
	}
	current, err := ReadManagedBaseline(a.Key)
	switch {
	case err != nil && !errors.Is(err, ErrManagedBaselineMissing):
		release()
		return nil, err
	case err != nil || !current.Equal(a.ManagedBaseline):
		release()
		return nil, learnapply.ErrComparisonChanged
	}
	return release, nil
}

// proposedSecretEnvVars returns the env-var names the observation findings
// propose as static secrets, so the managed-config write-back substitutes a
// credential only when a matching env.secret.yaml entry is proposed.
func proposedSecretEnvVars(findings []analyser.Finding) []string {
	var names []string
	for _, finding := range findings {
		for _, write := range finding.Writes {
			if write.Secret() != nil && !write.Secret().Remove {
				names = append(names, write.Secret().EnvVar)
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
	Results         []learnapply.ApplyResult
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
	ui PromptUI,
	mode options.Mode,
	setByFlag func(string) bool,
) (Summary, error) {
	return analyse(ctx, a, ui, mode, setByFlag, reviewScope{acceptAll: false, repeatable: false})
}

// reviewScope is how one review treats its answers.
type reviewScope struct {
	// acceptAll skips prompts for findings that do not require explicit consent.
	acceptAll bool
	// repeatable marks the live after-run, which keeps a session nothing was
	// accepted from for config learn, so it does not remember those declines.
	repeatable bool
}

// analyse is the shared body of Analyse and the live after-run.
func analyse(
	ctx context.Context,
	a Analysis,
	ui PromptUI,
	mode options.Mode,
	setByFlag func(string) bool,
	scope reviewScope,
) (Summary, error) {
	a, findings, err := a.derivedFindings(ctx, ui)
	if err != nil {
		return Summary{}, err
	}

	//exhaustruct:ignore // a session proposal keeps the placeholder its read-back resolved; it has no source to re-read it from; HoldComparison is set below
	opts := learnapply.ApplyOptions{
		Paths:        a.Paths,
		Slug:         a.Slug,
		CheckoutSlug: a.CheckoutSlug,
		Agent:        a.Agent,
		UI:           ui,
		Logger:       ui,
		Mode:         mode,
		SetByFlag:    setByFlag,
		SecretValue:  a.SecretValue(),
		AcceptAll:    scope.acceptAll,

		RememberDeclinesOnlyIfAccepted: scope.repeatable,
	}
	if a.ManagedBaseline != nil {
		opts.HoldComparison = func() (func(), error) { return a.holdComparison(ctx) }
	}
	results := applyFindings(findings, opts)
	return summarize(a, results), nil
}

// summarize counts the services the session reached and the static keys the
// proposal saved, and carries the denied destinations and every outcome.
func summarize(a Analysis, results []learnapply.ApplyResult) Summary {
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

// appliedSecretCount counts the secrets of the applied findings once each, so
// the summary reports what was saved rather than what was proposed.
func appliedSecretCount(results []learnapply.ApplyResult) int {
	saved := map[string]bool{}
	for _, result := range results {
		if result.Outcome != learnapply.OutcomeApplied {
			continue
		}
		for _, write := range result.Finding.Writes {
			if write.Secret() != nil && !write.Secret().Remove {
				saved[write.Secret().EnvVar] = true
			}
		}
	}
	return len(saved)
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
