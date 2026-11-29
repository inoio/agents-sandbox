package image

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/termio"
)

const (
	// cacheMarkerName names the file recording which microsandbox runtime
	// version last refreshed the launcher-owned runner image cache. It lives
	// beside the runtime's own state under the private microsandbox home, so no
	// launcher state schema changes to carry it.
	cacheMarkerName = "image-cache.version"
	// cacheLockName names the advisory lock that serializes a cache refresh
	// across concurrent sessions.
	cacheLockName = "image-cache.lock"
)

// cacheStateDir returns the directory holding the launcher's bookkeeping about
// the microsandbox runtime home: the image-cache version marker and lock.
func cacheStateDir() string {
	return filepath.Join(configpaths.MSBHome(), ".agents-sandbox")
}

// cacheFresh reports whether the image cache was last refreshed by
// runtimeVersion. A missing marker, unreadable file, or content that does not
// name exactly runtimeVersion is stale, so refresh is the safe default: it
// never reports an error and never trusts what it cannot read.
func cacheFresh(runtimeVersion string) bool {
	data, err := os.ReadFile(markerPath())
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(data)) == runtimeVersion
}

// writeCacheMarker records runtimeVersion as the version that refreshed the
// cache, atomically so a concurrent reader sees either the previous marker or
// the new one.
func writeCacheMarker(runtimeVersion string) error {
	return atomicwrite.WriteFile(markerPath(), []byte(runtimeVersion+"\n"))
}

// acquireCacheLock takes the exclusive image-cache lock, blocking until it is
// held, and returns the function that releases it.
func acquireCacheLock() (func(), error) {
	return hostlock.AcquireExclusive(cacheStateDir(), cacheLockName)
}

// markerPath returns the path of the image-cache version marker.
func markerPath() string {
	return filepath.Join(cacheStateDir(), cacheMarkerName)
}

// RefreshRunnerImages re-loads the launcher-owned runner images into the
// microsandbox cache when runtimeVersion has not already refreshed it, then
// records runtimeVersion as the version that did. A marker naming runtimeVersion
// is the cheap no-op path. Otherwise the refresh runs under image-cache.lock so
// concurrent sessions serialize, and the marker is re-checked once the lock is
// held so a session that waited finds the work done and returns. The marker is
// written only when every image succeeded: a per-image failure, a failed
// listing, or a cancelled context leaves it stale so the next run retries. The
// returned error names the failed references for the caller to warn with; it is
// never fatal to the command.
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

	ui.Infof("refreshing the runner image cache for the microsandbox update")
	spin := ui.Spinner("Refreshing runner image cache")
	report, err := refreshRunnerImages(ctx, dclient, mclient)
	if err != nil {
		spin.StopError(err)
		return report, err
	}
	if len(report.Failed) > 0 {
		err := fmt.Errorf("failed to refresh runner images: %s", strings.Join(report.Failed, ", "))
		spin.StopError(err)
		return report, err
	}
	spin.Stop()
	if err := writeCacheMarker(runtimeVersion); err != nil {
		return report, err
	}
	return report, nil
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

// CacheRefreshReport summarizes one refresh walk. Reloaded, Removed and Failed
// hold the microsandbox image references that were re-loaded from their Docker
// tags, removed because the Docker image is gone, and left in place because an
// inspection failed, respectively.
type CacheRefreshReport struct {
	Reloaded []string
	Removed  []string
	Failed   []string
}

// CacheRefreshUI is the narrow UI surface the cache refresh reports through: a
// leveled logger for the reason and a spinner for the walk's progress.
type CacheRefreshUI interface {
	termio.Logger
	termio.SpinnerFactory
}

// runnerImageDockerTag maps a launcher-owned microsandbox runner image
// reference to the Docker tag that holds its bytes. A reference that does not
// parse into a slug/agent pair — a legacy prefixed digest reference, or a
// foreign image — names no Docker tag, so ok is false and the caller skips it.
func runnerImageDockerTag(ref string) (string, bool) {
	info := naming.ParseImageTag(ref)
	if info.Slug == "" || info.Agent == "" {
		return "", false
	}
	return naming.DockerImageRef(info.Slug, info.Agent), true
}

// refreshRunnerImages re-loads every launcher-owned runner image in the
// microsandbox cache from the Docker image its reference derives, so a cache the
// runtime recorded under an older manifest scheme is refreshed under the current
// one. It touches only references naming a launcher-built project, and skips any
// it cannot map to a Docker tag. A reference whose Docker image is gone is
// removed; any other inspection failure keeps the entry and records it as
// failed. Per-image outcomes are reported, never returned as an error, so one
// bad image cannot abort the walk.
func refreshRunnerImages(
	ctx context.Context,
	dclient docker.Client,
	mclient msb.ImageStore,
) (CacheRefreshReport, error) {
	handles, err := mclient.ImageList(ctx)
	if err != nil {
		return CacheRefreshReport{}, err
	}
	var report CacheRefreshReport
	for _, handle := range handles {
		ref := handle.Reference()
		if !naming.IsRunnerImageRef(ref) {
			continue
		}
		tag, ok := runnerImageDockerTag(ref)
		if !ok {
			continue
		}
		_, inspectErr := dclient.ImageInspect(ctx, tag)
		switch {
		case inspectErr == nil:
			if reloadRunnerImage(ctx, dclient, mclient, ref, tag) != nil {
				report.Failed = append(report.Failed, ref)
			} else {
				report.Reloaded = append(report.Reloaded, ref)
			}
		case docker.IsNotFound(inspectErr):
			if mclient.ImageRemove(ctx, ref, true) != nil {
				report.Failed = append(report.Failed, ref)
			} else {
				report.Removed = append(report.Removed, ref)
			}
		default:
			report.Failed = append(report.Failed, ref)
		}
	}
	return report, nil
}

// reloadRunnerImage saves the Docker image under tag and loads it into the
// microsandbox cache under ref, mirroring EnsureLoaded's save/close/load order.
func reloadRunnerImage(
	ctx context.Context,
	dclient docker.Client,
	mclient msb.ImageStore,
	ref, tag string,
) error {
	saveResult, err := dclient.ImageSave(ctx, []string{tag})
	if err != nil {
		return err
	}
	defer saveResult.Close()
	return mclient.ImageLoad(ctx, ref, saveResult)
}
