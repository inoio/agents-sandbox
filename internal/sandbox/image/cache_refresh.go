package image

import (
	"context"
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
	//
	//nolint:unused // consumed by the refresh walk landing in the next slice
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
//
//nolint:unused // consumed by the refresh walk landing in the next slice
func acquireCacheLock() (func(), error) {
	return hostlock.AcquireExclusive(cacheStateDir(), cacheLockName)
}

// markerPath returns the path of the image-cache version marker.
func markerPath() string {
	return filepath.Join(cacheStateDir(), cacheMarkerName)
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
