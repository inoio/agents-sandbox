package image

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtime"
	"github.com/inoio/agents-sandbox/internal/termio"
)

const (
	// cacheLockName names the advisory lock that serializes a cache refresh
	// across concurrent sessions.
	cacheLockName = "image-cache.lock"
	// localArchiveProvenance is the cached-manifest pull_auth value microsandbox
	// writes for a locally loaded image; it makes the entry resolve locally
	// without pulling from a registry.
	localArchiveProvenance = "local_archive"
)

// cachedRunnerImageManifestCurrent reports whether ref's cached manifest in the
// microsandbox image cache already carries the local-archive provenance the
// current runtime writes. An entry written by a runtime before provenance
// tracking, or a manifest that cannot be read or parsed, reports false so the
// refresh re-imports it.
func cachedRunnerImageManifestCurrent(ref string) bool {
	data, err := os.ReadFile(microsandboxManifestPath(ref))
	// gomutants:disable-next-line BRANCH_IF reason="os.ReadFile returns no data on error, so skipping the branch still fails json.Unmarshal and leaves PullAuth empty"
	if err != nil {
		return false
	}
	var manifest struct {
		PullAuth string `json:"pull_auth"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return false
	}
	return manifest.PullAuth == localArchiveProvenance
}

// microsandboxManifestPath returns the manifest-cache file microsandbox writes
// for ref. Runner references are prefix-free or use the legacy agents-sandbox/
// prefix, so normalizing them to their docker.io form matches the reference
// string microsandbox hashes.
func microsandboxManifestPath(ref string) string {
	normalized := "docker.io/library/" + ref
	if strings.Contains(ref, "/") {
		normalized = "docker.io/" + ref
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(normalized)))
	return filepath.Join(runtime.PrivateHome(), "cache", "manifests", key+".json")
}

// runnerImagesNeedingRefresh keeps the cached references whose manifest is not
// current under the runtime's local-archive provenance scheme.
func runnerImagesNeedingRefresh(images []cachedRunnerImage) []cachedRunnerImage {
	pending := make([]cachedRunnerImage, 0, len(images))
	for _, cached := range images {
		if !cachedRunnerImageManifestCurrent(cached.ref) {
			pending = append(pending, cached)
		}
	}
	return pending
}

// cacheStateDir returns the directory holding the launcher's bookkeeping about
// the microsandbox runtime home: the image-cache version marker and lock.
func cacheStateDir() string {
	return runtime.ImageCacheStateDir()
}

// cacheFresh reports whether the image cache was last refreshed by
// runtimeVersion. A missing marker, unreadable file, or content that does not
// name exactly runtimeVersion is stale, so refresh is the safe default: it
// never reports an error and never trusts what it cannot read.
func cacheFresh(runtimeVersion string) bool {
	recorded, ok := runtime.ImageCacheVersion()
	return ok && recorded == runtimeVersion
}

// writeCacheMarker records runtimeVersion as the version that refreshed the
// cache, atomically so a concurrent reader sees either the previous marker or
// the new one.
func writeCacheMarker(runtimeVersion string) error {
	return atomicwrite.WriteFile(markerPath(), []byte(runtimeVersion+"\n"))
}

// acquireCacheLock is the image-cache lock acquisition, a seam so a test can
// simulate another session completing the refresh while this one waited.
var acquireCacheLock = func() (func(), error) {
	return hostlock.AcquireExclusive(cacheStateDir(), cacheLockName)
}

// markerPath returns the path of the image-cache version marker.
func markerPath() string {
	return runtime.ImageCacheMarkerPath()
}

// RefreshRunnerImages re-loads the launcher-owned runner images whose cached
// manifest lacks the current local-archive provenance when runtimeVersion has
// not already refreshed them, then records runtimeVersion as the version that
// did. A marker naming runtimeVersion is the cheap no-op path. Otherwise the
// refresh runs under image-cache.lock so concurrent sessions serialize, and the
// marker is re-checked once the lock is held so a session that waited finds the
// work done and returns. A cache holding no runner image, as on a fresh install,
// or only entries whose manifests are already current has nothing to reload:
// the marker is recorded without announcing a refresh. The marker is written
// only when every image that needed work succeeded: a per-image failure, a
// failed listing, or a cancelled context leaves it stale so the next run
// retries. The returned error names the failed references for the caller to
// warn with; it is never fatal to the command.
func RefreshRunnerImages(
	ctx context.Context,
	dclient docker.Client,
	mclient msb.ImageStore,
	ui CacheRefreshUI,
	runtimeVersion string,
) (CacheRefreshReport, error) {
	if cacheFresh(runtimeVersion) {
		return CacheRefreshReport{}, nil
	}
	release, err := acquireCacheLock()
	if err != nil {
		return CacheRefreshReport{}, err
	}
	defer release()
	if cacheFresh(runtimeVersion) {
		return CacheRefreshReport{}, nil
	}

	images, err := cachedRunnerImages(ctx, mclient)
	if err != nil {
		return CacheRefreshReport{}, err
	}
	pending := runnerImagesNeedingRefresh(images)
	if len(pending) == 0 {
		return CacheRefreshReport{}, writeCacheMarker(runtimeVersion)
	}

	ui.Infof("refreshing the runner image cache for the microsandbox update")
	spin := ui.Spinner("Refreshing runner image cache")
	report := refreshRunnerImages(ctx, dclient, mclient, ui, pending)
	if len(report.Failed) > 0 {
		err := fmt.Errorf("failed to refresh runner images: %s", failuresSummary(report.Failed))
		spin.StopError(err)
		return report, err
	}
	spin.Stop()
	ui.Infof(
		"refreshed the runner image cache for microsandbox %s (%d reloaded, %d removed)",
		runtimeVersion, len(report.Reloaded), len(report.Removed),
	)
	if len(report.Removed) > 0 {
		ui.Infof("removed %d stale runner image cache %s whose Docker image is gone; rebuilt on next use",
			len(report.Removed), entryNoun(len(report.Removed)))
	}
	if err := writeCacheMarker(runtimeVersion); err != nil {
		return report, err
	}
	return report, nil
}

// entryNoun agrees "entry" with a count in a user-facing refresh line.
func entryNoun(count int) string {
	if count == 1 {
		return "entry"
	}
	return "entries"
}

// EnsureCacheFresh refreshes the runner image cache through the real docker and
// microsandbox clients when production SDK calls are active, and is inert under
// test doubles so a mock-driven command never reaches the real marker,
// hostlock, or cache walk. It is the composition-root entry point for the CLI
// preflight.
func EnsureCacheFresh(ctx context.Context, ui CacheRefreshUI) (CacheRefreshReport, error) {
	if !msb.IsRealClient() {
		return CacheRefreshReport{}, nil
	}
	return RefreshRunnerImages(ctx, docker.Get(), msb.Get(), ui, msb.PinnedRuntimeVersion())
}

// CacheRefreshReport summarizes one refresh walk. Reloaded holds the
// microsandbox image references re-loaded by their inspected image id; Removed,
// those force-removed because their Docker image is gone and the entry is
// launcher-owned; Failed, those whose inspection, reload, or removal failed,
// each paired with its cause. A reference the walk retains — a content mismatch,
// or a not-found entry whose ownership could not be confirmed — is in none of
// the lists.
type CacheRefreshReport struct {
	Reloaded []string
	Removed  []string
	Failed   []CacheRefreshFailure
}

// CacheRefreshFailure pairs a microsandbox image reference with the cause that
// kept the refresh from re-loading or removing it. The cause is kept so the
// caller's warning can say why the multi-GB operation failed, not only which
// reference did.
type CacheRefreshFailure struct {
	Ref   string
	Cause error
}

// failuresSummary renders one "ref: cause" clause per failure, joined on one
// line for the refresh's warning.
func failuresSummary(failures []CacheRefreshFailure) string {
	parts := make([]string, 0, len(failures))
	for _, failure := range failures {
		parts = append(parts, fmt.Sprintf("%s: %v", failure.Ref, failure.Cause))
	}
	return strings.Join(parts, "; ")
}

// CacheRefreshUI is the narrow UI surface the cache refresh reports through: a
// leveled logger for the reason and a spinner for the walk's progress.
type CacheRefreshUI interface {
	termio.Logger
	termio.SpinnerFactory
}

// runnerImageDockerTag maps a launcher-owned microsandbox runner image
// reference to the Docker tag that holds its bytes and the content id the
// reference encodes. A reference that does not parse into a slug/agent pair — a
// legacy prefixed digest reference, or a foreign image — names no Docker tag, so
// ok is false and the caller skips it. contentID is empty for a name reference
// and non-empty for a content-addressed one.
func runnerImageDockerTag(ref string) (string, string, bool) {
	info := naming.ParseImageTag(ref)
	if info.Slug == "" || info.Agent == "" {
		return "", "", false
	}
	return naming.DockerImageRef(info.Slug, info.Agent), info.ContentID, true
}

// confirmedLauncherOwned reports whether the microsandbox image cached under ref
// carries the launcher ownership label, the proof that the launcher built the
// entry and may remove it. A failed inspect or an absent label is not proof, so
// the caller retains the entry for prune rather than deleting it.
func confirmedLauncherOwned(ctx context.Context, mclient msb.ImageStore, ref string) bool {
	inspect, err := mclient.ImageInspect(ctx, ref)
	if err != nil || inspect == nil {
		return false
	}
	return inspect.Labels[managedLabelKey] == managedLabelValue
}

// cachedRunnerImage is a launcher-owned runner image reference in the
// microsandbox cache, with the Docker tag holding its bytes and the content id
// the reference encodes (empty for a name reference).
type cachedRunnerImage struct {
	ref, tag, contentID string
}

// cachedRunnerImages lists the runner images the refresh walks: the cached
// references naming a launcher-built project that map to a Docker tag. A
// foreign reference, or one it cannot map, is skipped.
func cachedRunnerImages(ctx context.Context, mclient msb.ImageStore) ([]cachedRunnerImage, error) {
	handles, err := mclient.ImageList(ctx)
	if err != nil {
		return nil, err
	}
	var images []cachedRunnerImage
	for _, handle := range handles {
		ref := handle.Reference()
		if !naming.IsRunnerImageRef(ref) {
			continue
		}
		tag, contentID, ok := runnerImageDockerTag(ref)
		if !ok {
			continue
		}
		images = append(images, cachedRunnerImage{ref: ref, tag: tag, contentID: contentID})
	}
	return images, nil
}

// refreshRunnerImages re-loads each listed runner image into the microsandbox
// cache from its Docker image, so a cache the runtime recorded under an older
// manifest scheme is refreshed under the current one. A content-addressed
// reference re-loads the Docker tag only when the tag still holds the content id
// the reference encodes, so a rebuild never writes a mismatched image under an
// older ref; a mismatch retains the entry. A reference whose Docker image is
// gone is removed only when the cached entry carries the launcher ownership
// label; any other inspection failure keeps the entry and records it as failed.
// Per-image outcomes are reported, so one bad image cannot abort the walk.
func refreshRunnerImages(
	ctx context.Context,
	dclient docker.Client,
	mclient msb.ImageStore,
	ui termio.Logger,
	images []cachedRunnerImage,
) CacheRefreshReport {
	var report CacheRefreshReport
	for _, cached := range images {
		refreshRunnerImage(ctx, dclient, mclient, ui, &report, cached.ref, cached.tag, cached.contentID)
	}
	return report
}

// refreshRunnerImage handles one reference: it re-loads the Docker tag under ref
// when the tag still holds the content the ref encodes, removes the entry when
// its Docker image is gone and the launcher owns it, and otherwise records a
// per-image failure. A ref it retains (a content mismatch, or an unowned
// not-found entry) is logged at verbose level and left untouched.
func refreshRunnerImage(
	ctx context.Context,
	dclient docker.Client,
	mclient msb.ImageStore,
	ui termio.Logger,
	report *CacheRefreshReport,
	ref, tag, contentID string,
) {
	inspect, inspectErr := dclient.ImageInspect(ctx, tag)
	switch {
	case inspectErr == nil:
		if actualContentID := imageContentID(inspect.ID); contentID != "" && actualContentID != contentID {
			ui.Verbosef(
				"leaving cached runner image %s in place: Docker tag %s holds content %s, not the %s the reference names",
				ref,
				tag,
				actualContentID,
				contentID,
			)
			return
		}
		if err := reloadRunnerImage(ctx, dclient, mclient, ref, inspect.ID); err != nil {
			report.Failed = append(report.Failed, CacheRefreshFailure{Ref: ref, Cause: err})
		} else {
			report.Reloaded = append(report.Reloaded, ref)
		}
	case docker.IsNotFound(inspectErr):
		if !confirmedLauncherOwned(ctx, mclient, ref) {
			ui.Verbosef(
				"leaving cached runner image %s in place: Docker image %s is gone but the cache entry's launcher ownership could not be confirmed",
				ref,
				tag,
			)
			return
		}
		if err := mclient.ImageRemove(ctx, ref, true); err != nil {
			report.Failed = append(report.Failed, CacheRefreshFailure{Ref: ref, Cause: err})
		} else {
			report.Removed = append(report.Removed, ref)
		}
	default:
		report.Failed = append(report.Failed, CacheRefreshFailure{Ref: ref, Cause: inspectErr})
	}
}

// reloadRunnerImage saves the Docker image with imageID and loads it into the
// microsandbox cache under ref, mirroring EnsureLoaded's save/close/load order.
// It saves by the immutable image id the caller already inspected, not by the
// mutable tag, so a retag between the inspect and the save cannot load content
// the reference does not name.
func reloadRunnerImage(
	ctx context.Context,
	dclient docker.Client,
	mclient msb.ImageStore,
	ref, imageID string,
) error {
	saveResult, err := dclient.ImageSave(ctx, []string{imageID})
	if err != nil {
		return err
	}
	defer saveResult.Close()
	return mclient.ImageLoad(ctx, ref, saveResult)
}
