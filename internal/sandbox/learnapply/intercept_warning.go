package learnapply

import (
	"slices"

	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/interceptconflict"
)

// savedSecretWarning warns that the session agent does not start with a saved
// secret, because its sandbox runs without TLS interception; "" otherwise. It
// reads the policy configured now, not the session's: a network lock accepted
// before in the same review may have turned interception on. A policy that
// cannot be read warns of nothing, since the next launch reports it. Without an
// agent (config harden) there is no launch to warn about.
func savedSecretWarning(opts ApplyOptions) string {
	if opts.Agent == "" {
		return ""
	}
	config, err := configuredConfig(opts.Paths, opts.Slug)
	if err != nil {
		return ""
	}
	return interceptconflict.Launch{
		Paths: opts.Paths, Slug: opts.Slug, Agent: opts.Agent, Policy: config.NetworkFor(opts.Agent),
	}.SavedSecretWarning()
}

// warnOfSavedSecrets logs the warning once for the secrets a Save all stored
// without a prompt to carry it.
func warnOfSavedSecrets(results []ApplyResult, opts ApplyOptions) {
	saved := slices.ContainsFunc(results, func(result ApplyResult) bool {
		return result.Outcome == OutcomeApplied && !result.Finding.AlwaysAsk &&
			slices.ContainsFunc(result.Finding.Writes, addsSecret)
	})
	if !saved || opts.Logger == nil {
		return
	}
	if warning := savedSecretWarning(opts); warning != "" {
		opts.Logger.Warn(warning)
	}
}

// withSavedSecretWarning returns the finding to show for plans: with the
// warning as its last text when they store a secret.
func withSavedSecretWarning(finding analyser.Finding, plans []plannedWrite, opts ApplyOptions) analyser.Finding {
	if !slices.ContainsFunc(plans, func(plan plannedWrite) bool { return addsSecret(plan.write) }) {
		return finding
	}
	if warning := savedSecretWarning(opts); warning != "" {
		//exhaustruct:ignore // a write without an action only renders its text
		finding.Writes = append(slices.Clone(finding.Writes), analyser.Write{Text: "Warning: " + warning})
	}
	return finding
}

func withManagedConfigSelectionWarning(finding analyser.Finding, opts ApplyOptions) analyser.Finding {
	if !hasManagedConfigSelection(finding, opts) {
		return finding
	}
	warning := savedSecretWarning(opts)
	if warning == "" {
		return finding
	}

	selected := finding
	selected.Writes = slices.Clone(finding.Writes)
	for index := range selected.Writes {
		managed := selected.Writes[index].ManagedConfig()
		if managed == nil {
			continue
		}
		managedCopy := *managed
		managedCopy.SelectionSettings = slices.Clone(managed.SelectionSettings)
		for settingIndex := range managedCopy.SelectionSettings {
			if len(managedCopy.SelectionSettings[settingIndex].Secrets) > 0 {
				managedCopy.SelectionSettings[settingIndex].Warning = "If selected: " + warning
			}
		}
		selected.Writes[index].Action = &managedCopy
		break
	}
	return selected
}

func addsSecret(write analyser.Write) bool {
	return write.Secret() != nil && !write.Secret().Remove
}
