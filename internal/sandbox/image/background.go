package image

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// BackgroundJob identifies the deferred runner-image target to materialize.
// AgentVersion is the target agent version recorded on the pending marker.
type BackgroundJob struct {
	Key          state.Key
	Plan         ImagePlan
	AgentVersion string
}

// BackgroundOutcome reports how far background materialization got.
type BackgroundOutcome struct {
	Built  bool
	Loaded bool
	Info   ImageInfo
}

// MaterializeBackground builds job.Plan's runner image and loads it into the
// microsandbox cache, recording the key's pending-image marker as it advances:
// building before the build starts, built with the built image identity, and
// loaded with the cached reference. A failed or cancelled build before Docker
// build success clears the marker because the stable Docker tag still holds the
// previous image; a post-build inspection failure, failed load, or cancelled
// load keeps the completed build in the built marker because the Docker image
// and moved tag are valid and a later start can adopt or load it. On a load
// failure the target
// content ref is removed best-effort only when it did not exist before the
// load, so an existing candidate or VM ref is never removed. It performs no VM
// operations and no HomeState writes.
func MaterializeBackground(
	ctx context.Context,
	dclient docker.Client,
	mclient msb.ImageStore,
	job BackgroundJob,
	ui termio.Reporter,
) (BackgroundOutcome, error) {
	releaseJob, acquired, err := state.AcquirePendingImageJobLock(ctx, job.Key)
	if err != nil {
		return BackgroundOutcome{}, fmt.Errorf("acquire background job lock: %w", err)
	}
	if !acquired {
		return BackgroundOutcome{}, fmt.Errorf("background image rebuild for %s/%s: %w",
			job.Key.Slug, job.Key.Agent, state.ErrPendingImageJobRunning)
	}
	return MaterializeBackgroundWithJobLock(ctx, dclient, mclient, job, releaseJob, ui)
}

// MaterializeBackgroundWithJobLock runs a background materialization for a
// caller that already holds job.Key's background-job lock. The call owns
// releaseJob and releases it when materialization finishes, on success or
// error, so the lock can be acquired at decision time and handed off through
// the outliving task without a free window.
func MaterializeBackgroundWithJobLock(
	ctx context.Context,
	dclient docker.Client,
	mclient msb.ImageStore,
	job BackgroundJob,
	releaseJob func(),
	ui termio.Reporter,
) (BackgroundOutcome, error) {
	if releaseJob == nil {
		return BackgroundOutcome{}, errors.New("materialize background image requires a held job lock release")
	}
	defer releaseJob()
	return materializeBackgroundWithHeldLock(ctx, dclient, mclient, job, ui)
}

// materializeBackgroundWithHeldLock performs the materialization; its caller
// holds the key's background-job lock and releases it when the call returns.
func materializeBackgroundWithHeldLock(
	ctx context.Context,
	dclient docker.Client,
	mclient msb.ImageStore,
	job BackgroundJob,
	ui termio.Reporter,
) (BackgroundOutcome, error) {
	progress := termio.BackgroundProgress(ui)
	preservedCompleted, err := pendingImageCompletedForJob(job)
	if err != nil {
		return BackgroundOutcome{}, fmt.Errorf("write pending image marker: %w", err)
	}
	if !preservedCompleted {
		marker := state.PendingImage{
			Status:          state.PendingImageStatusBuilding,
			SourceSignature: job.Plan.DockerfileID,
			AgentVersion:    job.AgentVersion,
			CreatedAt:       time.Now(),
		}
		if err := state.WritePendingImage(job.Key, marker); err != nil {
			return BackgroundOutcome{}, fmt.Errorf("write pending image marker: %w", err)
		}
	}

	plan := job.Plan
	plan.deferred = true
	info, buildErr := BuildImage(ctx, dclient, plan, progress)
	if buildErr != nil {
		if errors.Is(buildErr, errBuiltImageInspectionFailed) {
			return preserveCompletedBuildAfterInspectionFailure(job.Key, job.Plan.Tag, buildErr)
		}
		if preservedCompleted {
			return BackgroundOutcome{}, fmt.Errorf("build background image %s: %w", job.Plan.Tag, buildErr)
		}
		return clearPendingImageAfterBuildFailure(job.Key, job.Plan.Tag, buildErr)
	}

	if err := updatePendingImageProgress(
		job.Key, state.PendingImageStatusBuilt, info.Digest, info.Ref,
	); err != nil {
		return BackgroundOutcome{Built: true, Loaded: false, Info: info},
			fmt.Errorf("mark built pending image %s: %w", job.Plan.Tag, err)
	}

	loaded, loadErr := loadBackgroundImage(ctx, dclient, mclient, job.Key, info, progress)
	if loadErr != nil {
		return BackgroundOutcome{Built: true, Loaded: false, Info: info},
			&BackgroundBuildKeptError{
				Operation: "load",
				Target:    backgroundLoadRef(info),
				Err:       loadErr,
			}
	}

	if err := updatePendingImageProgress(
		job.Key, state.PendingImageStatusLoaded, loaded.Digest, loaded.Ref,
	); err != nil {
		return BackgroundOutcome{Built: true, Loaded: true, Info: loaded},
			fmt.Errorf("mark loaded pending image %s: %w", loaded.Ref, err)
	}
	return BackgroundOutcome{Built: true, Loaded: true, Info: loaded}, nil
}

// BackgroundBuildKeptError reports an inspection or load failure after the
// Docker build completed and moved the stable tag. The completed build remains
// valid and adoptable by a later start. It unwraps to the underlying failure
// (including any joined marker-update error), preserving errors.Is for context
// cancellation.
type BackgroundBuildKeptError struct {
	Operation string
	Target    string
	Err       error
}

func (e *BackgroundBuildKeptError) Error() string {
	return fmt.Sprintf("%s background image %s: %v", e.Operation, e.Target, e.Err)
}

func (e *BackgroundBuildKeptError) Unwrap() error { return e.Err }

// CancellationOutcome reports what a cancelled background task left behind: a
// completed build and moved stable tag kept for the next start.
func (e *BackgroundBuildKeptError) CancellationOutcome() string {
	return "kept completed build for next start"
}

// loadBackgroundImage checks whether info's target ref existed before loading
// it, records any reusable cache ref in the key's pending marker, then loads it,
// and removes a failed load's new ref, all inside the key's image build lock so
// no other launcher can observe the ref between the check, load, and cleanup.
// The pre-check runs with a non-cancelled context and reports created-by-load
// only on a definite not-found; an existing ref or an unknown lookup error never
// allows removal after a failed load. A cleanup removal that reports not-found is
// silent because an earlier load error may have written no bytes at all.
func loadBackgroundImage(
	ctx context.Context,
	dclient docker.Client,
	mclient msb.ImageStore,
	key state.Key,
	info ImageInfo,
	ui termio.Progress,
) (ImageInfo, error) {
	release, lockErr := acquireImageLoadLock(ctx, info)
	if lockErr != nil {
		return ImageInfo{}, fmt.Errorf("acquire image build lock: %w", lockErr)
	}
	defer release()
	targetCreatedByLoad := false
	if info.Ref != "" {
		targetCreatedByLoad = msb.IsImageNotFound(
			mclient.ImageGet(context.WithoutCancel(ctx), info.Ref),
		)
	}
	reusedRef, err := recordReusableBackgroundRef(ctx, mclient, key, info)
	if err != nil {
		return ImageInfo{}, fmt.Errorf("record reused image ref in pending marker: %w", err)
	}
	loaded, err := ensureLoadedWithReusedRef(ctx, dclient, mclient, info, reusedRef, ui)
	if err != nil && targetCreatedByLoad {
		removeCtx := context.WithoutCancel(ctx)
		if removeErr := mclient.ImageRemove(removeCtx, info.Ref, true); removeErr != nil &&
			!msb.IsImageNotFound(removeErr) {
			ui.Warnf("could not remove incomplete image %s: %v", info.Ref, removeErr)
		}
	}
	return loaded, err
}

// recordReusableBackgroundRef selects the candidate cache ref the upcoming load
// would reuse and records it in the key's pending marker before the reuse
// decision runs. Selection runs under the shared pending-image coordination
// lock, across publication, so selection and write are one atomic step against a
// destructive prune, while external image lookups run before the home lock. A
// marker-protection failure fails closed so the load never proceeds without its
// reused-ref reservation. The selected ref is passed to the load so it reuses
// the reserved selection instead of scanning the cache again.
func recordReusableBackgroundRef(
	ctx context.Context,
	mclient msb.ImageStore,
	key state.Key,
	info ImageInfo,
) (string, error) {
	return state.UpdatePendingImageReusedRef(key, func() string {
		return reusableImageRef(ctx, mclient, info)
	})
}

// backgroundLoadRef names the image in a load error: the target content ref when
// known, otherwise the stable Docker tag.
func backgroundLoadRef(info ImageInfo) string {
	if info.Ref != "" {
		return info.Ref
	}
	return info.DockerTag
}

// pendingImageCompletedForJob reports whether the key already carries a
// completed built/loaded marker for this job's target and source. A second
// registered job for an already-completed target preserves that marker instead
// of downgrading it to building, so cancelling the duplicate before its build
// starts cannot discard the completed image's reservation.
func pendingImageCompletedForJob(job BackgroundJob) (bool, error) {
	pending, err := state.ReadPendingImage(job.Key)
	if err != nil {
		if errors.Is(err, state.ErrPendingImageNotFound) {
			return false, nil
		}
		return false, err
	}
	if pending.Status != state.PendingImageStatusBuilt &&
		pending.Status != state.PendingImageStatusLoaded {
		return false, nil
	}
	return pending.AgentVersion == job.AgentVersion &&
		pending.SourceSignature == job.Plan.DockerfileID, nil
}

// clearPendingImageAfterBuildFailure clears the pending marker once a build
// fails, joining any marker-clear failure onto the build error.
func clearPendingImageAfterBuildFailure(
	key state.Key,
	tag string,
	buildErr error,
) (BackgroundOutcome, error) {
	err := fmt.Errorf("build background image %s: %w", tag, buildErr)
	if clearErr := state.ClearPendingImage(key); clearErr != nil {
		err = errors.Join(err, fmt.Errorf("clear pending image marker: %w", clearErr))
	}
	return BackgroundOutcome{}, err
}

// preserveCompletedBuildAfterInspectionFailure advances the marker to built
// after the Docker build succeeded and moved the stable tag but inspecting the
// result failed. The completed build is valid and stays adoptable even though
// its digest/ref could not be recorded yet.
func preserveCompletedBuildAfterInspectionFailure(
	key state.Key,
	tag string,
	inspectErr error,
) (BackgroundOutcome, error) {
	err := &BackgroundBuildKeptError{
		Operation: "inspect",
		Target:    tag,
		Err:       inspectErr,
	}
	if markErr := updatePendingImageProgress(
		key, state.PendingImageStatusBuilt, "", "",
	); markErr != nil {
		err.Err = errors.Join(inspectErr, fmt.Errorf("mark built pending image %s: %w", tag, markErr))
	}
	//exhaustruct:ignore // the completed build produced no inspected image info
	return BackgroundOutcome{Built: true, Loaded: false}, err
}

// updatePendingImageProgress advances the key's pending marker to status with
// the materialized image's digest and reference while preserving its
// reservation fields.
func updatePendingImageProgress(key state.Key, status, digest, ref string) error {
	return state.UpdatePendingImage(key, func(pending *state.PendingImage) error {
		pending.Status = status
		pending.Digest = digest
		pending.Ref = ref
		return nil
	})
}
