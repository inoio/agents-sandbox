package workspaceguard

import (
	"errors"
	"fmt"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/resourceproposal"
	"github.com/inoio/agents-sandbox/internal/termio"
	launcherconfig "github.com/inoio/agents-sandbox/internal/viperconfig"
)

// Policy selects what happens when a workspace bind matches a sensitive path.
type Policy string

const (
	PolicyAsk   Policy = "ask"
	PolicyAllow Policy = "allow"
	PolicyDeny  Policy = "deny"
)

// ParsePolicy maps a configured value to a policy; anything but allow or deny
// falls back to ask.
func ParsePolicy(value string) Policy {
	switch Policy(value) {
	case PolicyAsk:
		return PolicyAsk
	case PolicyAllow:
		return PolicyAllow
	case PolicyDeny:
		return PolicyDeny
	default:
		return PolicyAsk
	}
}

// ErrConfirmationRequired reports that a sensitive workspace bind needs an
// interactive answer.
var ErrConfirmationRequired = errors.New("sensitive workspace bind requires confirmation")

// ErrDeclined reports that the user declined a sensitive workspace bind; it is
// a termio.ErrCancelled.
var ErrDeclined = fmt.Errorf("%w: sensitive workspace bind declined", termio.ErrCancelled)

// UI is the role set Ensure needs: diagnostics plus an interactive prompt that
// assume-yes cannot answer.
type UI interface {
	termio.Logger
	termio.Confirmer
	IsInteractive() bool
	Select(prompt string, choices []termio.Choice, defaultKey string) (string, error)
}

// RememberFunc records the allow answer in the user config layer and returns
// the directory written.
type RememberFunc func(answer string) (string, error)

// Ensure applies the configured policy to an assessment. A preview only warns;
// deny refuses; allow prints one info line; ask prompts interactively and
// refuses non-interactively.
func Ensure(assessment Assessment, policy Policy, preview bool, ui UI, remember RememberFunc) error {
	if !assessment.Sensitive() {
		return nil
	}
	if preview {
		ui.Warn("workspace bind would expose sensitive host paths:\n" + renderReport(assessment))
		return nil
	}
	switch policy {
	case PolicyAsk:
	case PolicyDeny:
		return fmt.Errorf(
			"%s is deny: /workspace would bind %s exposing sensitive host paths: %s; change directory to a project or change %s",
			launcherconfig.KeyWorkspaceOnSensitiveBind,
			termio.EscapeControl(assessment.BindRoot),
			renderPaths(assessment),
			launcherconfig.KeyWorkspaceOnSensitiveBind,
		)
	case PolicyAllow:
		ui.Infof("%s is allow: /workspace binds %s exposing sensitive host paths: %s",
			launcherconfig.KeyWorkspaceOnSensitiveBind,
			termio.EscapeControl(assessment.BindRoot),
			renderPaths(assessment),
		)
		return nil
	}

	if !ui.IsInteractive() {
		return fmt.Errorf(
			"%w: /workspace would bind %s exposing sensitive host paths: %s; run interactively to confirm, change directory to a project, or set %s=allow",
			ErrConfirmationRequired,
			termio.EscapeControl(assessment.BindRoot),
			renderPaths(assessment),
			launcherconfig.KeyWorkspaceOnSensitiveBind,
		)
	}
	prompt := "Bind sensitive host paths at /workspace?\n" + renderReport(assessment) +
		"\nThe agent can read and modify these host paths and may send their contents to the model and external networks."
	answer, err := ui.Select(prompt, []termio.Choice{
		{Key: "y", Label: "Continue", Description: "bind these host paths read-write at /workspace"},
		{Key: "n", Label: "Quit", Description: "do not start the sandbox"},
	}, "n")
	if err != nil {
		return fmt.Errorf("ask for workspace bind confirmation: %w", err)
	}
	if answer != "y" {
		return fmt.Errorf("%w: /workspace would bind %s", ErrDeclined, termio.EscapeControl(assessment.BindRoot))
	}
	if remember == nil {
		return nil
	}
	agreed, err := ui.Confirm(fmt.Sprintf(
		"Save %s: allow for this user?",
		launcherconfig.KeyWorkspaceOnSensitiveBind,
	), false)
	if err == nil && agreed {
		dir, rememberErr := remember(string(PolicyAllow))
		if rememberErr != nil {
			ui.Warnf("could not save %s: %v", launcherconfig.KeyWorkspaceOnSensitiveBind, rememberErr)
		} else {
			ui.Infof(
				"saved %s: %s in %s",
				launcherconfig.KeyWorkspaceOnSensitiveBind,
				PolicyAllow,
				termio.EscapeControl(dir),
			)
		}
	}
	return nil
}

// Remember writes answer as workspace.on-sensitive-bind into the user config
// layer that owns it, refusing to rewrite a project config that sets the key.
func Remember(paths configpaths.ConfigPaths, configSlug, checkoutSlug, answer string) (string, error) {
	switch Policy(answer) {
	case PolicyAsk, PolicyAllow, PolicyDeny:
	default:
		return "", fmt.Errorf("invalid %s %q", launcherconfig.KeyWorkspaceOnSensitiveBind, answer)
	}
	if owner, owned := launcherconfig.LayerSettingOwner(
		paths,
		configSlug,
		launcherconfig.KeyWorkspaceOnSensitiveBind,
	); owned &&
		owner == paths.ProjectConfigDir() {
		return "", fmt.Errorf(
			"%s is set in the project config (%s); change it there",
			launcherconfig.KeyWorkspaceOnSensitiveBind, owner,
		)
	}
	return resourceproposal.PersistSetting(
		paths, configSlug, checkoutSlug, launcherconfig.KeyWorkspaceOnSensitiveBind, answer, false,
	)
}

func renderReport(assessment Assessment) string {
	var b strings.Builder
	fmt.Fprintf(&b, "  /workspace <- %s\n", termio.EscapeControl(assessment.BindRoot))
	if assessment.SharedGitDir != "" {
		fmt.Fprintf(&b, "  shared git dir <- %s\n", termio.EscapeControl(assessment.SharedGitDir))
	}
	for _, finding := range assessment.Findings {
		fmt.Fprintf(&b, "  - %s (%s)\n", termio.EscapeControl(finding.Path), termio.EscapeControl(finding.Reason))
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func renderPaths(assessment Assessment) string {
	parts := make([]string, 0, len(assessment.Findings))
	for _, finding := range assessment.Findings {
		parts = append(parts, termio.EscapeControl(finding.Path)+" ("+termio.EscapeControl(finding.Reason)+")")
	}
	return strings.Join(parts, ", ")
}
