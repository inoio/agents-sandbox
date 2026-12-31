package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/learnapply"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// The learning gate over the raw host-config copy (#1525): a learning session
// requires provision-host-config off. A run that would learn while the
// resolved setting is on asks once, default no; a layer the per-slug write
// cannot switch off refuses the ask before it happens.

// writeHostCopyOff is the gate's write seam: a variable so a test can fail the
// per-slug write or keep it from running.
var writeHostCopyOff = learnapply.WriteLauncherKey

// hostCopyConfigKey is the launcher-config key the gate writes.
const hostCopyConfigKey = "provision-host-config"

// hostCopyGateQuestion is the one ask. The default no keeps learning off; a
// yes writes provision-host-config: false to the per-slug user config and
// turns the raw copy off for this run.
const hostCopyGateQuestion = "Learning needs the raw host-config copy off: it derives its own config " +
	"from the session, so the copied host config, credentials included, would ride along. " +
	"Set provision-host-config: false in the per-repository agents-sandbox config?"

// learningRequiresHostCopyOff asks the copy-off question a learning run whose
// resolved provision-host-config is still on, and reports whether learning
// starts. Both entry points to learning call it before any part of their
// choice is applied, so a refusal leaves no reservation, record, or seed
// behind. A layer the per-slug write cannot switch off — the project config,
// or the key's environment variable — refuses without asking and names that
// layer, because the after-yes write would refuse the same way: the
// deliberate channels are `config harden` and unsetting the variable. A
// non-interactive terminal, --yes included, is not asked and does not learn:
// --yes answers a Confirm yes, so the check must come first. Both
// cannot-answer outcomes carry the same pointer an explicit no carries, next
// to their own reason. A yes writes
// provision-host-config: false for this repository and turns the raw copy off
// for this run; a no leaves the copy on deliberately and learning off.
func learningRequiresHostCopyOff(ui loggerPrompterUI, opts *options.RunOptions, slug, agentName string) bool {
	if !opts.ProvisionsHostConfig() {
		return true
	}
	if refusal := learningCopyLayerRefusal(configpaths.Get(), slug); refusal != "" {
		ui.Warnf("%s", refusal)
		opts.Learn = false
		return false
	}
	if !ui.IsInteractive() {
		ui.Warnf("Learning stays off: switching the raw host-config copy off needs a question, and this " +
			"terminal cannot be asked (also under --yes). Rerun `agents-sandbox run --learn` in an " +
			"interactive terminal, or turn provision-host-config off first.")
		ui.Warnf("%s", hostCopyStayedOnNotice(agentName))
		opts.Learn = false
		return false
	}
	yes, err := ui.Confirm(hostCopyGateQuestion, false)
	switch {
	case err != nil:
		ui.Warnf("Learning stays off: the question could not be answered: %v", err)
		ui.Warnf("%s", hostCopyStayedOnNotice(agentName))
		opts.Learn = false
		return false
	case !yes:
		ui.Warnf("%s", hostCopyStayedOnNotice(agentName))
		opts.Learn = false
		return false
	}
	if err := writeHostCopyOff(hostCopyConfigKey, false, learnapply.LauncherKeyOptions{
		Paths:     configpaths.Get(),
		Slug:      slug,
		SetByFlag: opts.SetByFlag,
		Logger:    ui,
	}); err != nil {
		ui.Warnf("Learning stays off: %v", err)
		opts.Learn = false
		return false
	}
	offForThisRun := false
	opts.ProvisionHostConfig = &offForThisRun
	ui.Infof("Wrote provision-host-config: false to %s; the raw host-config copy is off for this run.",
		filepath.Join(configpaths.Get().UserSlugConfigDir(slug), "config.yaml"))
	return true
}

// learningCopyLayerRefusal names the layer whose provision-host-config value
// keeps a learning run from starting: an empty string means the per-slug
// write the gate makes can switch the copy off. The environment variable is
// first because it overrides every file layer; the project layer is second
// because its value shadows a per-slug write through viper's merge.
func learningCopyLayerRefusal(paths configpaths.ConfigPaths, slug string) string {
	for _, name := range viperconfig.EnvVarNames(hostCopyConfigKey) {
		if os.Getenv(name) != "" {
			return fmt.Sprintf(
				"Learning stays off: provision-host-config is set by the %s environment variable, which "+
					"overrides what a config write can set. Unset it first.",
				name,
			)
		}
	}
	owner, owned := viperconfig.LayerSettingOwner(paths, slug, hostCopyConfigKey)
	if !owned {
		return ""
	}
	if owner != paths.ProjectConfigDir() {
		return ""
	}
	return fmt.Sprintf(
		"Learning stays off: provision-host-config is set in the project config (%s), where a per-slug "+
			"write cannot override it. Run `agents-sandbox config harden` to switch it off there.",
		owner,
	)
}

// hostCopyStayedOnNotice explains a no: the raw copy stays on deliberately,
// and the way to configure the checkout without it is the setup menu's manual
// choice. A checkout that still holds the learning-session record is pointed
// at its review first, because a pending record keeps --setup from reopening
// (learn.CheckSetupReview refuses it).
func hostCopyStayedOnNotice(agentName string) string {
	notice := "Learning stays off: provision-host-config stays on deliberately. To configure the checkout " +
		"by hand instead, run `" + naming.Prefix + " run --agent " + agentName + " --setup" +
		"` and choose Configure it myself, then answer no to copying host config."
	if learningSessionPending(agentName) {
		notice = "Review or discard the recorded learning session with `" +
			learn.ReviewCommand(agentName) + "` first. " + notice
	}
	return notice
}

// learningSessionPending reports whether this checkout and agent still hold a
// recorded learning session. Best effort: an identity resolution failure reads
// as none, so the pointer keeps its setup answer, and whatever a state body
// holds for the slug that never resolved stays behind it. ReadSession reports
// pending false whenever its state read fails, so its error adds nothing
// beyond pending.
func learningSessionPending(agentName string) bool {
	identity, err := resolveIdentity(".")
	if err != nil {
		return false
	}
	_, pending, _ := learn.ReadSession(state.Key{Slug: identity.CheckoutSlug, Agent: agentName})
	return pending
}
