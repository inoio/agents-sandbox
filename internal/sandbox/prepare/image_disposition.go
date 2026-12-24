package prepare

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// imageDisposition is what this run does with a stale runner image when the
// current image exists.
type imageDisposition int

const (
	imageDispositionNow imageDisposition = iota
	imageDispositionBackground
	imageDispositionKeep
)

func (d imageDisposition) String() string {
	switch d {
	case imageDispositionNow:
		return imageRebuildNow
	case imageDispositionBackground:
		return imageRebuildBackground
	case imageDispositionKeep:
		return imageRebuildKept
	default:
		return imageRebuildNow
	}
}

// The accepted image.rebuild values and the per-run skip label.
const (
	imageRebuildNow        = "now"
	imageRebuildBackground = "background"
	imageRebuildAsk        = "ask"
	imageRebuildKept       = "keep"
)

// imageDecision is what the plan-image and ensure-image stages hand to the
// later stages: the planned target, the image this run uses, the resolved
// disposition, and an explicit don't-offer upgrade mark to persist once the
// image and home are settled.
type imageDecision struct {
	Plan    image.ImagePlan
	RunInfo image.ImageInfo
	// Materialized reports that plan-image already built and inspected the
	// chosen target, so ensure-image must not build it again.
	Materialized   bool
	Disposition    imageDisposition
	OfferedVersion string
}

// imageDispositionRequest is the input to resolveImageDisposition: the stale
// plan, the optional upgrade cause, the run's policy and explicit flags, and
// whether a background rebuild is eligible.
type imageDispositionRequest struct {
	Plan      image.ImagePlan
	Upgrade   *agentUpgrade
	AgentName string
	Opts      options.RunOptions
	Key       state.Key
	UI        promptUI
	Eligible  bool
}

// imageDispositionDecision is resolveImageDisposition's result: what this run
// does with the runner image, whether the dialog was answered with a
// rememberable configured-ask choice, the upgrade version to mark offered, and
// whether an interactive upgrade dialog drove the decision.
type imageDispositionDecision struct {
	disposition imageDisposition
	remember    bool
	markOffered string
	prompted    bool
	useUpgrade  bool
}

// requiresGuestHelperRebuild reports whether the stale current image predates
// the protected guest helper. Keeping such an image would leave the run
// without the helper-backed filesystem setup and the background rebuild task
// would not start once setup fails, so the rebuild cannot be deferred.
func requiresGuestHelperRebuild(plan image.ImagePlan) bool {
	return plan.HasCurrent && plan.NeedsBuild && !plan.Current.GuestHelperSupported
}

// rejectGuestHelperlessNoRebuild refuses an explicit --no-rebuild that selects
// a pre-helper image. Reusing it would fail helper-backed setup after starting
// work, while silently overriding --no-rebuild would violate its contract.
func rejectGuestHelperlessNoRebuild(plan image.ImagePlan, opts options.RunOptions) error {
	return rejectPreHelperNoRebuild(plan.HasCurrent, plan.Current.GuestHelperSupported, opts.NoRebuild)
}

// rejectPreHelperNoRebuild is the shared compatibility rule for the real image
// plan and the read-only preview: --no-rebuild refuses a present image without
// the guest helper, while an absent or supported image passes.
func rejectPreHelperNoRebuild(hasCurrent, guestHelperSupported, noRebuild bool) error {
	if !noRebuild || !hasCurrent || guestHelperSupported {
		return nil
	}
	return errors.New(
		"the current runner image lacks the guest helper; remove --no-rebuild to rebuild it",
	)
}

// resolveImageDisposition decides what this run does with the runner image from
// the stale causes and an optional agent-upgrade cause. Stale-only causes obey
// image.rebuild; an upgrade cause always prompts interactively, regardless of
// policy, and non-interactively logs the availability while keeping the current
// version. Rebuild now/background targets the upgrade version when the dialog
// chose it; skip and forced current-version rebuilds keep the current image.
// remember is true only for a configured ask now/background answer, and
// markOffered only for an explicit don't-offer choice.
func resolveImageDisposition(req imageDispositionRequest) (imageDispositionDecision, error) {
	stale := req.Plan.HasCurrent && req.Plan.NeedsBuild
	if !req.Plan.HasCurrent || (!stale && req.Upgrade == nil) {
		// gomutants:disable-next-line RETURN_ZERO reason="imageDispositionDecision{} is already the zero value"
		return imageDispositionDecision{}, nil
	}
	if explicitAgentVersionChanged(req) {
		// gomutants:disable-next-line RETURN_ZERO reason="imageDispositionDecision{} is already the zero value"
		return imageDispositionDecision{}, nil
	}
	if requiresGuestHelperRebuild(req.Plan) {
		req.Eligible = false
	}
	if req.Upgrade != nil && !req.UI.IsInteractive() {
		logAvailableAgentUpgrade(req.UI, req.AgentName, req.Upgrade)
		disposition := staleOnlyDisposition(req)
		// gomutants:disable-next-line RETURN_ZERO reason="imageDispositionDecision{} is already the zero value"
		if disposition == imageDispositionNow {
			return imageDispositionDecision{}, nil
		}
		return imageDispositionDecision{
			disposition: disposition,
			remember:    false,
			markOffered: "",
			prompted:    false,
			useUpgrade:  false,
		}, nil
	}
	if req.Upgrade != nil {
		return resolveUpgradeDisposition(req, stale)
	}
	return resolveStaleOnlyDisposition(req)
}

// resolveUpgradeDisposition shows the single rebuild dialog for an interactive
// upgrade cause, forcing a rebuild without skip or background under --rebuild.
func resolveUpgradeDisposition(
	req imageDispositionRequest, stale bool,
) (imageDispositionDecision, error) {
	reasons := []string(nil)
	if stale {
		reasons = req.Plan.Reasons
	}
	answer, err := promptImageRebuild(req.UI, rebuildPromptOptions{
		reasons:         reasons,
		upgrade:         req.Upgrade,
		agentName:       req.AgentName,
		allowBackground: req.Eligible && !req.Opts.Rebuild,
		allowSkip:       !req.Opts.Rebuild && !requiresGuestHelperRebuild(req.Plan),
	})
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="imageDispositionDecision{} is already the zero value"
		return imageDispositionDecision{}, err
	}
	markOffered := ""
	if answer.markOffered {
		markOffered = req.Upgrade.target
	}
	return imageDispositionDecision{
		disposition: answer.disposition,
		remember: req.Opts.ImageRebuild == imageRebuildAsk && !req.Opts.Rebuild &&
			!answer.markOffered &&
			(answer.disposition == imageDispositionNow || answer.disposition == imageDispositionBackground),
		markOffered: markOffered,
		prompted:    true,
		useUpgrade: !answer.markOffered &&
			(answer.disposition == imageDispositionNow || answer.disposition == imageDispositionBackground),
	}, nil
}

// staleOnlyDisposition maps a stale-only request to the non-interactive
// image.rebuild policy: an eligible background policy defers, and every other
// value (including ask and unknown values) rebuilds now.
func staleOnlyDisposition(req imageDispositionRequest) imageDisposition {
	stale := req.Plan.HasCurrent && req.Plan.NeedsBuild
	if !stale || req.Opts.Rebuild || explicitAgentVersionChanged(req) || !req.Eligible {
		return imageDispositionNow
	}
	if req.Opts.ImageRebuild == imageRebuildBackground {
		return imageDispositionBackground
	}
	return imageDispositionNow
}

// resolveStaleOnlyDisposition applies image.rebuild when only stale causes are
// present, prompting only for an eligible interactive ask.
func resolveStaleOnlyDisposition(req imageDispositionRequest) (imageDispositionDecision, error) {
	if req.Plan.HasCurrent && req.Plan.NeedsBuild &&
		!req.Opts.Rebuild && !explicitAgentVersionChanged(req) && req.Eligible &&
		req.Opts.ImageRebuild == imageRebuildAsk && req.UI.IsInteractive() {
		answer, err := promptImageRebuild(req.UI, rebuildPromptOptions{
			reasons:         req.Plan.Reasons,
			upgrade:         nil,
			agentName:       req.AgentName,
			allowBackground: true,
			allowSkip:       true,
		})
		if err != nil {
			// gomutants:disable-next-line RETURN_ZERO reason="imageDispositionDecision{} is already the zero value"
			return imageDispositionDecision{}, err
		}
		return imageDispositionDecision{
			disposition: answer.disposition,
			remember: answer.disposition == imageDispositionNow ||
				answer.disposition == imageDispositionBackground,
			markOffered: "",
			prompted:    true,
			useUpgrade:  false,
		}, nil
	}
	disposition := staleOnlyDisposition(req)
	// gomutants:disable-next-line RETURN_ZERO reason="imageDispositionDecision{} is already the zero value"
	if disposition == imageDispositionNow {
		return imageDispositionDecision{}, nil
	}
	return imageDispositionDecision{
		disposition: disposition,
		remember:    false,
		markOffered: "",
		prompted:    false,
		useUpgrade:  false,
	}, nil
}

// reportConfiguredImageRebuild prints the one info line naming image.rebuild
// and the final disposition once it is settled. Only an explicit now/background
// configuration is reported; an unset default or ask prints nothing here. A
// configured background answer that was ineligible or fell back to now reports
// the final now outcome instead of claiming a background rebuild.
func reportConfiguredImageRebuild(
	ui termio.Logger, opts options.RunOptions, plan image.ImagePlan, disposition imageDisposition,
) {
	if !plan.HasCurrent || !plan.NeedsBuild {
		return
	}
	switch opts.ImageRebuild {
	case imageRebuildNow, imageRebuildBackground:
	default:
		return
	}
	switch disposition {
	case imageDispositionBackground:
		ui.Infof(
			"reconnecting on the current image and rebuilding in the background (%s: %s)",
			viperconfig.KeyImageRebuild,
			imageRebuildBackground,
		)
	case imageDispositionNow:
		ui.Infof(
			"runner image is out of date; rebuilding now (%s: %s)",
			viperconfig.KeyImageRebuild,
			imageRebuildNow,
		)
	case imageDispositionKeep:
		// Keeping the current image prints no configured-rebuild line.
	}
}

// explicitAgentVersionChanged reports whether the user pinned an agent version
// that differs from the current image. A user-provided agent's pin is ignored,
// so it is not an explicit change.
func explicitAgentVersionChanged(req imageDispositionRequest) bool {
	return explicitAgentVersionDiffers(req.Key, req.Opts, req.Plan.Current.AgentVersion)
}

// explicitAgentVersionDiffers reports whether opts pins a tool-managed agent
// version that differs from currentAgentVersion. A user-provided agent's pin is
// ignored, so it is not an explicit change.
func explicitAgentVersionDiffers(
	key state.Key, opts options.RunOptions, currentAgentVersion string,
) bool {
	if opts.AgentVersion == "" {
		return false
	}
	if _, userProvided := ResolveAgentVersionForBuild(key, opts.AgentVersion); userProvided {
		return false
	}
	return opts.AgentVersion != currentAgentVersion
}

// rebuildPromptOptions describes the unified image-rebuild dialog: its stale
// reasons, optional upgrade cause, and which actions are available.
type rebuildPromptOptions struct {
	reasons         []string
	upgrade         *agentUpgrade
	agentName       string
	allowBackground bool
	allowSkip       bool
}

// rebuildPromptAnswer is the user's rebuild-dialog choice: the disposition it
// maps to, and whether it explicitly asked not to offer the upgrade again.
type rebuildPromptAnswer struct {
	disposition imageDisposition
	markOffered bool
}

// rebuildPromptAction is what a rebuild-dialog choice does.
type rebuildPromptAction int

const (
	rebuildPromptActionNow rebuildPromptAction = iota
	rebuildPromptActionBackground
	rebuildPromptActionSkip
	rebuildPromptActionDontOffer
)

// promptImageRebuild asks the user what to do with a runner image that has
// stale causes and/or an available agent upgrade. It returns the selected
// disposition and whether the user explicitly chose not to be offered the
// upgrade again, or an error when selection fails.
func promptImageRebuild(ui promptUI, opts rebuildPromptOptions) (rebuildPromptAnswer, error) {
	causes := append([]string(nil), opts.reasons...)
	if opts.upgrade != nil {
		causes = append(causes, fmt.Sprintf(
			"agent %s → %s available", opts.upgrade.current, opts.upgrade.target,
		))
	}
	causeText := strings.Join(causes, "; ")
	if causeText == "" {
		causeText = "runner image inputs changed"
	}
	prompt := fmt.Sprintf(
		"The project's runner image needs a rebuild (%s). What should this run do?",
		causeText,
	)
	choices, actions := rebuildPromptChoices(opts)
	selected, err := ui.Select(prompt, choices, "1")
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="rebuildPromptAnswer{} is already the zero value"
		return rebuildPromptAnswer{}, err
	}
	// gomutants:disable-next-line RETURN_ZERO reason="rebuildPromptAnswer{} is the now disposition without an offered mark"
	answer := rebuildPromptAnswer{disposition: imageDispositionNow, markOffered: false}
	switch actions[selected] {
	case rebuildPromptActionNow:
	case rebuildPromptActionBackground:
		answer = rebuildPromptAnswer{disposition: imageDispositionBackground, markOffered: false}
	case rebuildPromptActionSkip:
		answer = rebuildPromptAnswer{disposition: imageDispositionKeep, markOffered: false}
	case rebuildPromptActionDontOffer:
		if opts.allowSkip {
			answer = rebuildPromptAnswer{disposition: imageDispositionKeep, markOffered: true}
		} else {
			answer = rebuildPromptAnswer{disposition: imageDispositionNow, markOffered: true}
		}
	}
	return answer, nil
}

// rebuildPromptChoices builds the dialog choices for opts and maps each key to
// its action: the standard now/background/skip/don't-offer set, or the
// forced-rebuild pair when skipping is not allowed. Keys are contiguous from 1
// in both layouts.
func rebuildPromptChoices(opts rebuildPromptOptions) ([]termio.Choice, map[string]rebuildPromptAction) {
	var choices []termio.Choice
	actions := map[string]rebuildPromptAction{}
	add := func(label, description string, action rebuildPromptAction) {
		key := strconv.Itoa(len(choices) + 1)
		choices = append(choices, termio.Choice{Key: key, Label: label, Description: description})
		actions[key] = action
	}
	if !opts.allowSkip {
		if opts.upgrade != nil {
			add(
				"Rebuild now with "+opts.agentName+" "+opts.upgrade.target,
				"Build "+opts.agentName+" "+opts.upgrade.target+" now and switch the VM to it",
				rebuildPromptActionNow,
			)
			add(
				"Rebuild now with "+opts.agentName+" "+opts.upgrade.current+" and don't offer "+opts.upgrade.target+" again",
				"Build "+opts.agentName+" "+opts.upgrade.current+" now and don't offer "+
					opts.upgrade.target+" again",
				rebuildPromptActionDontOffer,
			)
			return choices, actions
		}
		add(
			"Rebuild now",
			"Rebuild the runner image and switch the VM to it",
			rebuildPromptActionNow,
		)
		return choices, actions
	}
	add("Rebuild now", rebuildNowDescription(opts), rebuildPromptActionNow)
	if opts.allowBackground {
		add(
			"Rebuild in background",
			"Keep the current image for this run and build the new image in the background for the next start "+
				"(it can finish during the session; Ctrl-C keeps a completed build)",
			rebuildPromptActionBackground,
		)
	}
	add(
		"Skip this rebuild",
		"Keep the current image for this run and ask again next run",
		rebuildPromptActionSkip,
	)
	if opts.upgrade != nil {
		add(
			"Skip and don't offer "+opts.upgrade.target+" again",
			"Keep the current image for this run and don't offer "+opts.upgrade.target+" again",
			rebuildPromptActionDontOffer,
		)
	}
	return choices, actions
}

func rebuildNowDescription(opts rebuildPromptOptions) string {
	if opts.upgrade != nil {
		return "Rebuild the runner image with " + opts.agentName + " " + opts.upgrade.target +
			" and switch the VM to it"
	}
	return "Rebuild the runner image and switch the VM to it"
}

// offerRememberImageRebuild offers to save a now/background answer as
// image.rebuild. A skip answer is never remembered. Callers invoke it only once
// the final disposition is settled, so a background fallback to now does not
// save background.
func offerRememberImageRebuild(
	ui promptUI,
	paths configpaths.ConfigPaths,
	opts options.RunOptions,
	k state.Key,
	disposition imageDisposition,
) {
	answer := disposition.String()
	if answer != imageRebuildNow && answer != imageRebuildBackground {
		return
	}
	agreed, err := ui.Confirm(fmt.Sprintf(
		"Use %s: %s on every stale runner image from now on, without asking? This sets %s: %s.",
		viperconfig.KeyImageRebuild,
		answer,
		viperconfig.KeyImageRebuild,
		answer,
	), false)
	if err != nil || !agreed {
		return
	}
	dir, err := rememberImageRebuildAnswer(paths, opts, k, answer)
	if err != nil {
		ui.Warnf("could not save %s: %v", viperconfig.KeyImageRebuild, err)
		return
	}
	ui.Infof("saved %s: %s in %s", viperconfig.KeyImageRebuild, answer, dir)
}

// rememberImageRebuildAnswer writes answer as image.rebuild into the user config
// layer that sets it, refusing to rewrite a project config (shared with the
// team) and refusing an environment variable that would override the write.
func rememberImageRebuildAnswer(
	paths configpaths.ConfigPaths, opts options.RunOptions, k state.Key, answer string,
) (string, error) {
	if answer != imageRebuildNow && answer != imageRebuildBackground {
		return "", fmt.Errorf("invalid %s %q", viperconfig.KeyImageRebuild, answer)
	}
	return rememberConfigAnswer(paths, opts, k, viperconfig.KeyImageRebuild, answer)
}

// registerBackgroundBuild registers the deferred image rebuild as an outliving
// maintenance task named "image rebuild". It returns false when no registrar or
// background image store is available; backgroundRebuildSupported validates
// those preconditions before disposition registration, and the caller falls back
// to now (releasing the held lock) if registration still reports false.
func registerBackgroundBuild(
	opts options.RunOptions,
	dclient docker.Client,
	mclient msb.ImageStore,
	job image.BackgroundJob,
	releaseJob func(),
) bool {
	if opts.RegisterMaintenance == nil || dclient == nil || mclient == nil {
		return false
	}
	opts.RegisterMaintenance("image rebuild", func(ctx context.Context, reporter termio.Reporter) error {
		_, err := image.MaterializeBackgroundWithJobLock(ctx, dclient, mclient, job, releaseJob, reporter)
		return err
	})
	return true
}

// tryAcquirePendingImageJobLock probes the per-key background-job lock; tests
// replace it to interleave a marker change between the pre-lock check and the
// under-lock recheck.
var tryAcquirePendingImageJobLock = state.TryAcquirePendingImageJobLock

// replanPublishedBaseline replans an unpinned upgrade target from the observed
// current image when a concurrent background build published a different
// agent-version label after resolve-version resolved the baseline, replacing the
// plan and run image before pending-marker suppression. An explicit pin stays
// authoritative.
func replanPublishedBaseline(
	ctx context.Context,
	dclient docker.Client,
	paths configpaths.ConfigPaths,
	session sessionIdentity,
	version versionDecision,
	upgrade *agentUpgrade,
	opts options.RunOptions,
	decision *imageDecision,
	ui termio.Logger,
) error {
	if upgrade == nil || opts.AgentVersion != "" || !decision.Plan.HasCurrent {
		return nil
	}
	currentVersion := decision.Plan.Current.AgentVersion
	if currentVersion == "" ||
		currentVersion == decision.Plan.AgentVersion ||
		currentVersion == version.buildVersion {
		return nil
	}
	replanned, err := planRunnerImage(
		ctx, dclient, paths, session, opts, currentVersion, version.userProvided, ui,
	)
	if err != nil {
		return fmt.Errorf("ensuring image failed: %w", err)
	}
	decision.Plan = replanned
	decision.RunInfo = replanned.Current
	return nil
}

// pendingImageTargetsUpgrade reports whether the key's pending-image marker
// already represents a build of target agent version that a later start can
// adopt: a completed built/loaded marker describing the image currently
// published at the stable tag, or a building marker whose background job still
// holds the key's job lock. Matching a completed marker by release alone would
// let a superseded marker suppress the offer after another build restored an
// older image. A missing marker reports false silently; an unreadable marker or
// a job-lock check error warns and reports false.
func pendingImageTargetsUpgrade(
	key state.Key, target string, current image.ImageInfo, ui termio.Logger,
) bool {
	return pendingImageMatches(key, func(pending state.PendingImage) bool {
		if pending.AgentVersion != target {
			return false
		}
		switch pending.Status {
		case state.PendingImageStatusBuilt, state.PendingImageStatusLoaded:
			return pendingImageMatchesRun(pending, current)
		case state.PendingImageStatusBuilding:
			releaseJob, acquired, err := tryAcquirePendingImageJobLock(key)
			if err != nil {
				ui.Warnf("could not check background image job liveness: %v (continuing)", err)
				return false
			}
			if !acquired {
				return true
			}
			releaseJob()
			return false
		default:
			return false
		}
	}, ui)
}

// pendingImageMatches reads the key's pending-image marker and reports whether
// matches accepts it. A missing marker reports false silently; an unreadable
// marker warns and reports false.
func pendingImageMatches(k state.Key, matches func(state.PendingImage) bool, ui termio.Logger) bool {
	pending, err := state.ReadPendingImage(k)
	if err != nil {
		if errors.Is(err, state.ErrPendingImageNotFound) {
			return false
		}
		ui.Warnf("could not read pending image marker: %v (continuing)", err)
		return false
	}
	return matches(pending)
}

// clearPendingImageWhenJobIdle clears the key's pending-image marker when
// matches accepts it and the per-key background-job lock is free, re-reading
// the marker under the lock so a live job's progress update or a replacement
// marker is not raced. It returns silently while another job holds the lock
// and warns on read, lock-check, or clear failures.
func clearPendingImageWhenJobIdle(
	k state.Key,
	matches func(state.PendingImage) bool,
	clearErrorMessage string,
	ui termio.Logger,
) {
	if !pendingImageMatches(k, matches, ui) {
		return
	}
	releaseJob, acquired, err := tryAcquirePendingImageJobLock(k)
	if err != nil {
		ui.Warnf("could not check background image job liveness: %v (continuing)", err)
		return
	}
	if !acquired {
		return
	}
	defer releaseJob()
	if !pendingImageMatches(k, matches, ui) {
		return
	}
	if err := state.ClearPendingImage(k); err != nil {
		ui.Warnf("%s: %v (continuing)", clearErrorMessage, err)
	}
}

// reconcileSupersededPendingImage clears a pending-image marker whose source
// signature differs from this run's desired source, because it can no longer
// describe the image the next start will adopt. A completed marker still
// matching the currently published image is preserved for adoption. The clear
// is coordinated with the per-key background-job lock so a live job's marker is
// never retired.
func reconcileSupersededPendingImage(
	k state.Key, desiredSource string, current image.ImageInfo, skipVM bool, ui termio.Logger,
) {
	if skipVM || desiredSource == "" {
		return
	}
	clearPendingImageWhenJobIdle(
		k,
		func(pending state.PendingImage) bool {
			return pendingImageSuperseded(pending, desiredSource) &&
				!pendingImageMatchesRun(pending, current)
		},
		"could not clear stale pending image marker",
		ui,
	)
}

// pendingImageSuperseded reports whether pending is a superseded marker that
// should be cleared. A marker with no source signature or a matching source
// reports false.
func pendingImageSuperseded(pending state.PendingImage, desiredSource string) bool {
	return pending.SourceSignature != "" && pending.SourceSignature != desiredSource
}

// clearAdoptedPendingImage clears the pending-image marker once a VM is
// actually created or recreated on the pending target image. The clear is
// coordinated with the per-key background-job lock so a live job's progress
// update cannot race with a cleared marker and a fresh replacement marker is
// matched before removal.
func clearAdoptedPendingImage(
	k state.Key, info image.ImageInfo, boot vm.VMBoot, skipVM bool, ui termio.Logger,
) {
	if skipVM || boot != vm.VMBootCreated {
		return
	}
	clearPendingImageWhenJobIdle(
		k,
		func(pending state.PendingImage) bool { return pendingImageMatchesRun(pending, info) },
		"could not clear pending image marker",
		ui,
	)
}

// pendingImageMatchesRun reports whether the marker describes the image the
// created VM runs. Only a completed build (built or loaded) is adoption
// evidence; a building reservation is still in progress and never matches.
func pendingImageMatchesRun(pending state.PendingImage, info image.ImageInfo) bool {
	if pending.Status != state.PendingImageStatusBuilt &&
		pending.Status != state.PendingImageStatusLoaded {
		return false
	}
	if pending.Digest != "" && pending.Digest == info.Digest {
		return true
	}
	if info.Ref != "" {
		if pending.Ref == info.Ref || image.MatchesContentID(pending.Ref, info.Digest) {
			return true
		}
	}
	return pending.Digest == "" && pending.Ref == "" && pending.SourceSignature != "" &&
		pending.SourceSignature == info.DockerfileID
}
