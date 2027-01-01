package pruning

import (
	"context"
	"slices"
	"time"

	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/client"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// ImageReport summarizes a PruneImages run. SkippedInUse and BytesReclaimed
// come from the runtime's own image-prune report: BytesReclaimed is nil when the
// runtime cannot measure it.
type ImageReport struct {
	MSBImagesPruned    int
	DockerImagesPruned int
	SkippedInUse       uint32
	BytesReclaimed     *uint64
	Details            []StaleEntry
}

// imageStaleFor reports how long a cached image has been stale: since it was
// last used, falling back to its creation time when it was never used, and zero
// when it has neither timestamp.
func imageStaleFor(imageHandle msb.ImageHandle) time.Duration {
	used := imageHandle.LastUsedAt()
	if used.IsZero() {
		used = imageHandle.CreatedAt()
	}
	if used.IsZero() {
		return 0
	}
	return time.Since(used)
}

func warnPendingImageClearErrors(ctx context.Context, ui termio.Reporter, errs []error) {
	for _, err := range errs {
		warnPhaseFailuref(ctx, ui, "failed to clear expired pending image marker: %v", err)
	}
}

// PruneImages prunes MSB runner-image references that the launcher no longer
// needs, then asks microsandbox to reclaim unreferenced image data, which is
// skipped whenever it would take a retained ref with it (nativePruneSpares).
// Retained are
// the refs a kept sandbox still holds or, when a kept sandbox exposes no
// reference at all, every ref of its key, plus the keys the current invocation is
// about to use, any agent ref used within the prune age, and runner refs held by
// a live pending-image marker (all refs of a building key, or the pending ref of
// a built/loaded marker); a pruned key's refs, an agent-less ref, and an
// aged-out ref are reclaimed, plus host-side dangling Docker images. The Docker
// sweep is skipped while any background-job lock is held or any live building
// marker exists, and expired pending
// markers are cleared only on a mutating prune. Ownership is positional (see
// ListImages) and applies the same name-shape predicate as list and remove: a
// reference is a runner image only when its parsed slug embeds the launcher's
// 14-character slug hash (naming.IsRunnerImageRef). A manually loaded
// single-segment image in the private runtime home is foreign and never removed.
func PruneImages(
	ctx context.Context,
	dclient docker.Client,
	pruneState PruneState,
	dryRun bool,
	ui termio.Reporter,
) (ImageReport, error) {
	return pruneImages(ctx, dclient, pruneState, dryRun, ui, false)
}

func pruneImages(
	ctx context.Context,
	dclient docker.Client,
	pruneState PruneState,
	dryRun bool,
	ui termio.Reporter,
	verboseInUseDockerImages bool,
) (ImageReport, error) {
	client := msb.Get()
	report, lockedState, err := pruneImagesUnderLock(
		ctx, dclient, client, pruneState, dryRun, ui, verboseInUseDockerImages,
	)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="report is still its zero value on the only error paths, so returning it is identical to a fresh zero ImageReport"
		return report, err
	}
	if !dryRun {
		warnPendingImageClearErrors(ctx, ui, lockedState.clearExpiredPendingImages())
	}
	return report, nil
}

// pruneImagesUnderLock takes the exclusive pending-image coordination lock,
// refreshes the marker snapshot, and runs the destructive image sweeps while
// holding it, so no reservation or pending-ref publication can interleave after
// the refresh.
func pruneImagesUnderLock(
	ctx context.Context,
	dclient docker.Client,
	client msb.Client,
	pruneState PruneState,
	dryRun bool,
	ui termio.Reporter,
	verboseInUseDockerImages bool,
) (ImageReport, PruneState, error) {
	var report ImageReport
	if !dryRun {
		release, lockErr := state.AcquirePendingImagePruneLock(ctx)
		if lockErr != nil {
			// gomutants:disable-next-line RETURN_ZERO reason="PruneImages discards the locked state and returns the still-zero report on error"
			return report, pruneState, lockErr
		}
		defer release()
	}
	pendingImages, pendingErr := state.PendingImages()
	if pendingErr != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="PruneImages discards the locked state and returns the still-zero report on error"
		return report, pruneState, pendingErr
	}
	pruneState.PendingImages = pendingImages
	probeKeys, probeErr := pendingImageJobProbeKeys(pendingImages)
	if probeErr != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="PruneImages discards the locked state and returns the still-zero report on error"
		return report, pruneState, probeErr
	}
	liveJobKeys, liveErr := state.LivePendingImageJobKeys(probeKeys)
	if liveErr != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="PruneImages discards the locked state and returns the still-zero report on error"
		return report, pruneState, liveErr
	}
	pruneState.LiveJobKeys = liveJobKeys
	handles, listErr := client.ImageList(ctx)
	if listErr != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="PruneImages discards the locked state and returns the still-zero report on error"
		return report, pruneState, listErr
	}
	keptImageRefs := referencedImages(pruneState.ToKeep)
	report, retained := pruneMSBImages(ctx, client, pruneState, handles, keptImageRefs, dryRun, ui)
	pruneNativeImages(
		ctx, client, pruneState, dryRun, retained, keptImageRefs, &report, ui,
	)
	if !pruneState.hasLiveBuildingPendingImage() {
		// A docker failure is warned inside pruneDockerImages and must not fail the
		// prune; the count and details fall back to zero and empty.
		dockerPruned, dockerDetails, _ := pruneDockerImages(
			ctx, dclient, pruneState.Age, dryRun, ui, verboseInUseDockerImages,
		)
		report.DockerImagesPruned = dockerPruned
		report.Details = append(report.Details, dockerDetails...)
	}
	return report, pruneState, nil
}

// pruneMSBImages removes the unreferenced runner refs from handles and returns
// the report plus the handles it retained.
func pruneMSBImages(
	ctx context.Context,
	client msb.Client,
	pruneState PruneState,
	handles []msb.ImageHandle,
	keptImageRefs map[string]struct{},
	dryRun bool,
	ui termio.Reporter,
) (ImageReport, []msb.ImageHandle) {
	var report ImageReport
	var retained []msb.ImageHandle
	for _, imageHandle := range handles {
		ref := imageHandle.Reference()
		if !naming.IsRunnerImageRef(ref) {
			continue
		}
		imageArtifact := naming.ParseImageTag(ref)
		if keepImage(imageHandle, imageArtifact, pruneState, keptImageRefs) {
			retained = append(retained, imageHandle)
			continue
		}
		if !dryRun {
			if err := client.ImageRemove(ctx, ref, true); err != nil {
				warnPhaseFailuref(ctx, ui, "failed to remove msb image %s: %v", ref, err)
				retained = append(retained, imageHandle)
				continue
			}
		}
		report.MSBImagesPruned++
		digest := imageArtifact.Digest
		if digest == "" {
			// A content ref has no legacy digest; report which variant went.
			digest = imageArtifact.ContentID
		}
		report.Details = append(report.Details, StaleEntry{
			Type:     StaleTypeMsbImage,
			Name:     ref,
			StaleFor: imageStaleFor(imageHandle),
			Slug:     imageArtifact.Slug,
			Digest:   digest,
		})
	}
	return report, retained
}

// pruneNativeImages runs the runtime's image-data prune when the pending-image
// gates and retained-ref spares allow it, recording the runtime report.
func pruneNativeImages(
	ctx context.Context,
	client msb.Client,
	pruneState PruneState,
	dryRun bool,
	retained []msb.ImageHandle,
	keptImageRefs map[string]struct{},
	report *ImageReport,
	ui termio.Reporter,
) {
	if dryRun || !pruneState.allowsNativeImagePrune() ||
		!nativePruneSpares(retained, keptImageRefs) {
		return
	}
	nativeReport, err := client.ImagePrune(ctx)
	if err != nil {
		warnPhaseFailuref(ctx, ui, "failed to prune unused msb image data: %v", err)
		return
	}
	report.SkippedInUse = nativeReport.SkippedInUse
	report.BytesReclaimed = nativeReport.BytesReclaimed
}

// nativePruneSpares reports whether the runtime's image-data prune would leave
// every retained ref in place. That prune takes no keep set and drops each ref
// whose manifest no sandbox holds, so each retained ref must be held itself or
// share the manifest of a held one.
func nativePruneSpares(retained []msb.ImageHandle, keptImageRefs map[string]struct{}) bool {
	heldManifests := make(map[string]struct{})
	for _, imageHandle := range retained {
		if _, held := keptImageRefs[imageHandle.Reference()]; held && imageHandle.ManifestDigest() != "" {
			heldManifests[imageHandle.ManifestDigest()] = struct{}{}
		}
	}
	return !slices.ContainsFunc(retained, func(imageHandle msb.ImageHandle) bool {
		_, held := keptImageRefs[imageHandle.Reference()]
		_, manifestHeld := heldManifests[imageHandle.ManifestDigest()]
		return !held && !manifestHeld
	})
}

// pruneDockerImages removes dangling (untagged) docker images created by us and
// older than age. It enumerates the managed dangling candidates first so a
// dry-run can preview each one and JSON can detail them, then removes each
// candidate one by one by image id.
//
// Removal never goes through a daemon-wide image prune: that path also deletes
// the containerd leases protecting in-flight image exports, so a concurrent
// `docker save` fails with "lease ...: not found" (moby/moby#53321). The
// per-image inspect before each removal replaces the daemon-side dangling
// filter, keeping a candidate that gained a tag since it was listed.
func pruneDockerImages(
	ctx context.Context,
	dclient docker.Client,
	age time.Duration,
	dryRun bool,
	ui termio.Reporter,
	verboseInUseDockerImages bool,
) (int, []StaleEntry, error) {
	listResult, err := dclient.ImageList(ctx, client.ImageListOptions{
		Filters: client.Filters{}.Add("dangling", "true"),
	})
	if err != nil {
		warnPhaseFailuref(ctx, ui, "failed to list docker images: %v", err)
		return 0, nil, err
	}
	var details []StaleEntry
	for _, summary := range listResult.Items {
		if !dockerImageIsCandidate(summary, age) {
			continue
		}
		details = append(details, StaleEntry{
			Type:     StaleTypeDockerImage,
			Name:     summary.ID,
			StaleFor: time.Since(time.Unix(summary.Created, 0)),
			Slug:     "",
			Digest:   "",
		})
	}
	if dryRun {
		return len(details), details, nil
	}
	removed := make([]StaleEntry, 0, len(details))
	for _, detail := range details {
		if !dockerImageStillDangling(ctx, dclient, detail.Name) {
			continue
		}
		// The pinned API has no delete-time dangling condition, so a tag another
		// client adds between the inspect above and this removal is removed with
		// the image. Accepted: only an image carrying the launcher's managed
		// label is ever a candidate, and the alternative — a daemon-wide or
		// label-filtered image prune — sweeps the containerd leases of
		// moby/moby#53321.
		if _, err := dclient.ImageRemove(ctx, detail.Name, client.ImageRemoveOptions{
			PruneChildren: true,
		}); err != nil {
			if docker.IsConflict(err) && verboseInUseDockerImages {
				ui.Verbosef("skipping in-use docker image %s: %v", detail.Name, err)
			} else {
				warnPhaseFailuref(ctx, ui, "failed to remove docker image %s: %v", detail.Name, err)
			}
			continue
		}
		removed = append(removed, detail)
	}
	return len(removed), removed, nil
}

// dockerImageStillDangling reports whether imageID is still untagged. A failed
// inspect (the image vanished between the list and now) or a tag added since
// means the candidate must be kept: removing it by id would also remove the new
// tag.
func dockerImageStillDangling(ctx context.Context, dclient docker.Client, imageID string) bool {
	inspect, err := dclient.ImageInspect(ctx, imageID)
	if err != nil {
		return false
	}
	return len(inspect.RepoTags) == 0
}

// dockerImageIsCandidate reports whether a listed docker image is one of ours
// and old enough to reclaim: untagged (no RepoTags), carrying the launcher's
// managed label, and created before the age threshold.
func dockerImageIsCandidate(summary image.Summary, age time.Duration) bool {
	if len(summary.RepoTags) != 0 || summary.Labels["org.agents-sandbox.managed"] != "true" {
		return false
	}
	return time.Since(time.Unix(summary.Created, 0)) > age
}

func RenderImageReport(ui reportUI, r ImageReport, dryRun bool) {
	ui.Outf(
		"%s %d runner image(s), %d dangling docker image(s)",
		pruneReportPrefix(dryRun),
		r.MSBImagesPruned,
		r.DockerImagesPruned,
	)
	if r.SkippedInUse > 0 || r.BytesReclaimed != nil {
		ui.Outf(
			"  image data: %d skipped (in use), %s reclaimed",
			r.SkippedInUse,
			formatOptionalBytes(r.BytesReclaimed),
		)
	}
	for _, d := range r.Details {
		ui.Verbosef("  %s (%s)", d.Name, d.Slug)
	}
}
