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
// Trigger names what requested the rebuild ("stale" or "upgrade").
type BackgroundJob struct {
	Key          state.Key
	Plan         ImagePlan
	Trigger      string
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
// loaded with the cached reference. A failed or cancelled build clears the
// marker because the stable Docker tag still holds the previous image; a
// failed or cancelled load keeps the built marker because the Docker image is
// valid and the next start can load it lazily. On a load failure the target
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
	progress := termio.BackgroundProgress(ui)
	marker := state.PendingImage{
		Status:          state.PendingImageStatusBuilding,
		SourceSignature: job.Plan.DockerfileID,
		Trigger:         job.Trigger,
		AgentVersion:    job.AgentVersion,
		CreatedAt:       time.Now(),
	}
	if err := state.WritePendingImage(job.Key, marker); err != nil {
		return failedBackgroundBuildOutcome(), fmt.Errorf("write pending image marker: %w", err)
	}

	info, buildErr := BuildImage(ctx, dclient, job.Plan, progress)
	if buildErr != nil {
		return clearPendingImageAfterBuildFailure(job.Key, job.Plan.Tag, buildErr)
	}

	if err := updatePendingImageProgress(
		job.Key, state.PendingImageStatusBuilt, info.Digest, info.Ref,
	); err != nil {
		return BackgroundOutcome{Built: true, Loaded: false, Info: info},
			fmt.Errorf("mark built pending image %s: %w", job.Plan.Tag, err)
	}

	targetRef := info.Ref
	loaded, targetCreatedByLoad, loadErr := loadBackgroundImage(ctx, dclient, mclient, info, progress)
	if loadErr != nil {
		if targetCreatedByLoad && targetRef != "" {
			removeCtx := context.WithoutCancel(ctx)
			if removeErr := mclient.ImageRemove(removeCtx, targetRef, true); removeErr != nil {
				progress.Warnf("could not remove incomplete image %s: %v", targetRef, removeErr)
			}
		}
		loadRef := targetRef
		if loadRef == "" {
			loadRef = info.DockerTag
		}
		return BackgroundOutcome{Built: true, Loaded: false, Info: info},
			fmt.Errorf("load background image %s: %w", loadRef, loadErr)
	}

	if err := updatePendingImageProgress(
		job.Key, state.PendingImageStatusLoaded, loaded.Digest, loaded.Ref,
	); err != nil {
		return BackgroundOutcome{Built: true, Loaded: true, Info: loaded},
			fmt.Errorf("mark loaded pending image %s: %w", loaded.Ref, err)
	}
	return BackgroundOutcome{Built: true, Loaded: true, Info: loaded}, nil
}

// loadBackgroundImage checks whether info's target ref existed before loading
// it and then loads it, both inside the key's image build lock so no other
// launcher can create that ref between the check and the load. The pre-check
// runs with a non-cancelled context and reports created-by-load only on a
// definite not-found; an existing ref or an unknown lookup error never allows
// the caller to remove it after a failed load.
func loadBackgroundImage(
	ctx context.Context,
	dclient docker.Client,
	mclient msb.ImageStore,
	info ImageInfo,
	ui termio.Progress,
) (ImageInfo, bool, error) {
	release, lockErr := acquireImageLoadLock(info)
	if lockErr != nil {
		return ImageInfo{}, false, fmt.Errorf("acquire image build lock: %w", lockErr)
	}
	defer release()
	targetCreatedByLoad := false
	if info.Ref != "" {
		targetCreatedByLoad = msb.IsImageNotFound(
			mclient.ImageGet(context.WithoutCancel(ctx), info.Ref),
		)
	}
	loaded, err := ensureLoadedLocked(ctx, dclient, mclient, info, ui)
	return loaded, targetCreatedByLoad, err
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
	return failedBackgroundBuildOutcome(), err
}

// failedBackgroundBuildOutcome is the zero outcome returned when no image was
// materialized.
func failedBackgroundBuildOutcome() BackgroundOutcome {
	var info ImageInfo
	return BackgroundOutcome{Built: false, Loaded: false, Info: info}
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
