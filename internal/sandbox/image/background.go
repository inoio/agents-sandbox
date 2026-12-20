package image

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	owner, err := newPendingImageOwner()
	if err != nil {
		return BackgroundOutcome{}, fmt.Errorf("reserve pending image marker: %w", err)
	}
	marker := state.PendingImage{
		Owner:           owner,
		Status:          state.PendingImageStatusBuilding,
		SourceSignature: job.Plan.DockerfileID,
		Trigger:         job.Trigger,
		AgentVersion:    job.AgentVersion,
		CreatedAt:       time.Now(),
	}
	if err := state.WritePendingImage(job.Key, marker); err != nil {
		return BackgroundOutcome{}, fmt.Errorf("write pending image marker: %w", err)
	}

	info, buildErr := BuildImage(ctx, dclient, job.Plan, progress)
	if buildErr != nil {
		return clearPendingImageAfterBuildFailure(job.Key, owner, job.Plan.Tag, buildErr)
	}

	if err := updatePendingImageProgress(
		job.Key, owner, state.PendingImageStatusBuilt, info.Digest, info.Ref,
	); err != nil {
		return BackgroundOutcome{Built: true, Loaded: false, Info: info},
			fmt.Errorf("mark built pending image %s: %w", job.Plan.Tag, err)
	}

	loaded, loadErr := loadBackgroundImage(ctx, dclient, mclient, info, progress)
	if loadErr != nil {
		return BackgroundOutcome{Built: true, Loaded: false, Info: info},
			fmt.Errorf("load background image %s: %w", backgroundLoadRef(info), loadErr)
	}

	if err := updatePendingImageProgress(
		job.Key, owner, state.PendingImageStatusLoaded, loaded.Digest, loaded.Ref,
	); err != nil {
		return BackgroundOutcome{Built: true, Loaded: true, Info: loaded},
			fmt.Errorf("mark loaded pending image %s: %w", loaded.Ref, err)
	}
	return BackgroundOutcome{Built: true, Loaded: true, Info: loaded}, nil
}

// readPendingImageOwner fills the reservation owner token; tests replace it to
// exercise the entropy-failure path.
var readPendingImageOwner = rand.Read

// newPendingImageOwner mints a unique reservation owner for one background
// materialization so its marker updates and clears cannot affect a successor.
func newPendingImageOwner() (string, error) {
	var token [16]byte
	if _, err := readPendingImageOwner(token[:]); err != nil {
		return "", fmt.Errorf("generate owner: %w", err)
	}
	return hex.EncodeToString(token[:]), nil
}

// loadBackgroundImage checks whether info's target ref existed before loading
// it, then loads it, and removes a failed load's new ref, all inside the key's
// image build lock so no other launcher can observe the ref between the check,
// load, and cleanup. The pre-check runs with a non-cancelled context and reports
// created-by-load only on a definite not-found; an existing ref or an unknown
// lookup error never allows removal after a failed load. A cleanup removal that
// reports not-found is silent because an earlier load error may have written no
// bytes at all.
func loadBackgroundImage(
	ctx context.Context,
	dclient docker.Client,
	mclient msb.ImageStore,
	info ImageInfo,
	ui termio.Progress,
) (ImageInfo, error) {
	release, lockErr := acquireImageLoadLock(info)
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
	loaded, err := ensureLoadedLocked(ctx, dclient, mclient, info, ui)
	if err != nil && targetCreatedByLoad {
		removeCtx := context.WithoutCancel(ctx)
		if removeErr := mclient.ImageRemove(removeCtx, info.Ref, true); removeErr != nil &&
			!msb.IsImageNotFound(removeErr) {
			ui.Warnf("could not remove incomplete image %s: %v", info.Ref, removeErr)
		}
	}
	return loaded, err
}

// backgroundLoadRef names the image in a load error: the target content ref when
// known, otherwise the stable Docker tag.
func backgroundLoadRef(info ImageInfo) string {
	if info.Ref != "" {
		return info.Ref
	}
	return info.DockerTag
}

// clearPendingImageAfterBuildFailure clears the pending marker once a build
// fails, but only while owner still holds it, joining any marker-clear failure
// onto the build error.
func clearPendingImageAfterBuildFailure(
	key state.Key,
	owner string,
	tag string,
	buildErr error,
) (BackgroundOutcome, error) {
	err := fmt.Errorf("build background image %s: %w", tag, buildErr)
	if clearErr := state.ClearPendingImageOwned(key, owner); clearErr != nil {
		err = errors.Join(err, fmt.Errorf("clear pending image marker: %w", clearErr))
	}
	return BackgroundOutcome{}, err
}

// updatePendingImageProgress advances the key's pending marker to status with
// the materialized image's digest and reference while it still belongs to
// owner and preserving its reservation fields.
func updatePendingImageProgress(key state.Key, owner, status, digest, ref string) error {
	return state.UpdatePendingImageOwned(key, owner, func(pending *state.PendingImage) error {
		pending.Status = status
		pending.Digest = digest
		pending.Ref = ref
		return nil
	})
}
