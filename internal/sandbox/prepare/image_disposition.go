package prepare

import (
	"context"
	"errors"
	"fmt"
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

// Background image rebuild triggers recorded in the pending-image marker.
const (
	backgroundTriggerStale   = state.PendingImageTriggerStale
	backgroundTriggerUpgrade = state.PendingImageTriggerUpgrade
)

// imageDecision is what the plan-image and ensure-image stages hand to the
// later stages: the planned target, the image this run uses, and the resolved
// disposition.
type imageDecision struct {
	Plan    image.ImagePlan
	RunInfo image.ImageInfo
	// Materialized reports that plan-image already built and inspected the
	// chosen target, so ensure-image must not build it again.
	Materialized bool
	Disposition  imageDisposition
	// backgroundUpgradeRegistered reports that this prepare registered an
	// outliving background-upgrade task and claimed its release; a later
	// prepare failure must release the claim again before returning.
	backgroundUpgradeRegistered bool
	// upgradeBuilt reports that an accepted upgrade target was materialized
	// successfully, so a later prepare failure keeps its offered claim.
	upgradeBuilt bool
	// upgradeClaimReleased reports that a build failure already released the
	// accepted upgrade's offered claim, so prepare cleanup must not release again.
	upgradeClaimReleased bool
}

// imageDispositionRequest is the input to resolveImageDisposition: the stale
// plan, the run's policy and explicit flags, and whether keeping the current
// image is eligible.
type imageDispositionRequest struct {
	Plan     image.ImagePlan
	Opts     options.RunOptions
	Key      state.Key
	Paths    configpaths.ConfigPaths
	UI       termio.UI
	Eligible bool
	ForceNow bool
}

// resolveImageDisposition decides what this run does with a stale runner image.
// Ineligible paths, explicit flags, the unset default, and non-interactive ask
// all resolve now; eligible configured background defers without prompting;
// eligible ask shows one dialog naming the build reasons. The bool reports that
// the dialog was answered with a rememberable now/background choice, so the
// caller can offer to save it only after the final disposition (including any
// background-alias fallback) is settled. Configured-answer visibility is
// reported by reportConfiguredImageRebuild once the final disposition settles.
func resolveImageDisposition(req imageDispositionRequest) (imageDisposition, bool, error) {
	if !req.Plan.HasCurrent || !req.Plan.NeedsBuild {
		// gomutants:disable-next-line RETURN_ZERO reason="imageDispositionNow is imageDisposition's zero value, so a fresh zero value is identical"
		return imageDispositionNow, false, nil
	}
	if req.ForceNow || req.Opts.Rebuild || explicitAgentVersionChanged(req) || !req.Eligible {
		// gomutants:disable-next-line RETURN_ZERO reason="imageDispositionNow is imageDisposition's zero value, so a fresh zero value is identical"
		return imageDispositionNow, false, nil
	}
	switch req.Opts.ImageRebuild {
	case "", imageRebuildNow:
		// gomutants:disable-next-line RETURN_ZERO reason="imageDispositionNow is imageDisposition's zero value, so a fresh zero value is identical"
		return imageDispositionNow, false, nil
	case imageRebuildBackground:
		return imageDispositionBackground, false, nil
	case imageRebuildAsk:
		if !req.UI.IsInteractive() {
			// gomutants:disable-next-line RETURN_ZERO reason="imageDispositionNow is imageDisposition's zero value, so a fresh zero value is identical"
			return imageDispositionNow, false, nil
		}
		disposition, _, err := promptImageDisposition(req.UI, req.Plan.Reasons)
		if err != nil {
			// gomutants:disable-next-line RETURN_ZERO reason="imageDispositionNow is imageDisposition's zero value"
			return imageDispositionNow, false, err
		}
		remember := disposition == imageDispositionNow || disposition == imageDispositionBackground
		return disposition, remember, nil
	default:
		// gomutants:disable-next-line RETURN_ZERO reason="imageDispositionNow is imageDisposition's zero value, so a fresh zero value is identical"
		return imageDispositionNow, false, nil
	}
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
		return
	}
}

// explicitAgentVersionChanged reports whether the user pinned an agent version
// that differs from the current image. A user-provided agent's pin is ignored,
// so it is not an explicit change.
func explicitAgentVersionChanged(req imageDispositionRequest) bool {
	if req.Opts.AgentVersion == "" {
		return false
	}
	if _, userProvided := ResolveAgentVersionForBuild(req.Key, req.Opts.AgentVersion); userProvided {
		return false
	}
	return req.Opts.AgentVersion != req.Plan.Current.AgentVersion
}

// promptImageDisposition asks the user what to do with a stale runner image.
// It returns the selected disposition and whether the dialog was answered.
func promptImageDisposition(ui termio.UI, reasons []string) (imageDisposition, bool, error) {
	reasonText := strings.Join(reasons, "; ")
	if reasonText == "" {
		reasonText = "runner image inputs changed"
	}
	prompt := fmt.Sprintf(
		"The project's runner image is out of date (%s). What should this run do?",
		reasonText,
	)
	choices := []termio.Choice{
		{
			Key:         "1",
			Label:       "Rebuild now",
			Description: "Rebuild the runner image and switch the VM to it",
		},
		{
			Key:         "2",
			Label:       "Rebuild in background",
			Description: "Reconnect on the current image and start a background rebuild for the next start (it can finish during the session; Ctrl-C keeps a completed build)",
		},
		{
			Key:         "3",
			Label:       "Skip this rebuild",
			Description: "Reconnect on the current image and ask again next run",
		},
	}
	selected, err := ui.Select(prompt, choices, "1")
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="imageDispositionNow is imageDisposition's zero value"
		return imageDispositionNow, false, err
	}
	switch selected {
	case "2":
		return imageDispositionBackground, true, nil
	case "3":
		return imageDispositionKeep, true, nil
	default:
		// gomutants:disable-next-line RETURN_ZERO reason="imageDispositionNow is imageDisposition's zero value"
		return imageDispositionNow, true, nil
	}
}

// offerRememberImageRebuild offers to save a now/background answer as
// image.rebuild. A skip answer is never remembered. Callers invoke it only once
// the final disposition is settled, so a background fallback to now does not
// save background.
func offerRememberImageRebuild(
	ui termio.UI,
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
// background image store is available, so callers materialize now instead. The
// wrapper invokes onBuildFailure with the task's reporter when the job produced
// no built image, so a callback warning is recorded and replayed after attach.
func registerBackgroundBuild(
	opts options.RunOptions,
	dclient docker.Client,
	mclient msb.ImageStore,
	job image.BackgroundJob,
	onBuildFailure func(context.Context, termio.Reporter),
) bool {
	if opts.RegisterMaintenance == nil || dclient == nil || mclient == nil {
		return false
	}
	opts.RegisterMaintenance("image rebuild", func(ctx context.Context, reporter termio.Reporter) error {
		outcome, err := image.MaterializeBackground(ctx, dclient, mclient, job, reporter)
		if !outcome.Built && onBuildFailure != nil {
			onBuildFailure(ctx, reporter)
		}
		return err
	})
	return true
}

// releaseAbortedBackgroundUpgrade releases the offered claim of a
// background-upgrade job that was registered but never started because a later
// prepare stage failed. It leaves any pending marker alone: this task never
// started and wrote none, so a marker present belongs to another task.
func releaseAbortedBackgroundUpgrade(
	k state.Key, backgroundVersion string, ui termio.Logger,
) {
	releaseOfferedVersion(k, backgroundVersion, ui)
}

// tryAcquirePendingImageJobLock probes the per-key background-job lock; tests
// replace it to interleave a marker change between the pre-lock check and the
// under-lock recheck.
var tryAcquirePendingImageJobLock = state.TryAcquirePendingImageJobLock

// reconcileSupersededPendingImage clears a pending-image marker whose source
// signature differs from this run's desired source, because it can no longer
// describe the image the next start will adopt. A marker left building by a
// background upgrade is preserved for the upgrade-claim reconciliation. The
// clear is coordinated with the per-key background-job lock so a live job's
// marker is never retired.
func reconcileSupersededPendingImage(
	k state.Key, desiredSource string, skipVM bool, ui termio.Logger,
) {
	if skipVM || desiredSource == "" {
		return
	}
	if !isSupersededPendingImage(k, desiredSource, ui) {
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
	if !isSupersededPendingImage(k, desiredSource, ui) {
		return
	}
	if err := state.ClearPendingImage(k); err != nil {
		ui.Warnf("could not clear stale pending image marker: %v (continuing)", err)
	}
}

// isSupersededPendingImage reads k's marker and reports whether it is a
// superseded marker that should be cleared. A missing, matching-source, or
// preserved building-upgrade marker reports false.
func isSupersededPendingImage(k state.Key, desiredSource string, ui termio.Logger) bool {
	pending, err := state.ReadPendingImage(k)
	if err != nil {
		if errors.Is(err, state.ErrPendingImageNotFound) {
			return false
		}
		ui.Warnf("could not read pending image marker: %v (continuing)", err)
		return false
	}
	if pending.SourceSignature == "" || pending.SourceSignature == desiredSource {
		return false
	}
	if pending.Status == state.PendingImageStatusBuilding && pending.Trigger == backgroundTriggerUpgrade {
		return false
	}
	return true
}

// clearAdoptedPendingImage clears the pending-image marker once a VM is
// actually created or recreated on the pending target image. It takes the
// per-key background-job lock before clearing and re-reads the marker under it,
// so a live job's progress update cannot race with a cleared marker and a fresh
// replacement marker is matched before removal.
func clearAdoptedPendingImage(
	k state.Key, info image.ImageInfo, boot vm.VMBoot, skipVM bool, ui termio.Logger,
) {
	if skipVM || boot != vm.VMBootCreated {
		return
	}
	if !isAdoptedPendingImage(k, info, ui) {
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
	if !isAdoptedPendingImage(k, info, ui) {
		return
	}
	if err := state.ClearPendingImage(k); err != nil {
		ui.Warnf("could not clear pending image marker: %v (continuing)", err)
	}
}

// isAdoptedPendingImage reads k's marker and reports whether it is a
// non-building marker that matches the image the created VM runs.
func isAdoptedPendingImage(k state.Key, info image.ImageInfo, ui termio.Logger) bool {
	pending, err := state.ReadPendingImage(k)
	if err != nil {
		if errors.Is(err, state.ErrPendingImageNotFound) {
			return false
		}
		ui.Warnf("could not read pending image marker: %v (continuing)", err)
		return false
	}
	return pendingImageMatchesRun(pending, info)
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
	if pending.Ref != "" && info.Ref != "" {
		if pending.Ref == info.Ref || image.MatchesContentID(pending.Ref, info.Digest) {
			return true
		}
	}
	return pending.Digest == "" && pending.Ref == "" && pending.SourceSignature != "" &&
		pending.SourceSignature == info.DockerfileID
}
