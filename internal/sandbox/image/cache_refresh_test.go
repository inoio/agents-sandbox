package image

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	configpathstest "github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestCacheFresh(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if cacheFresh("0.8.3") {
		t.Error("an absent marker must be stale")
	}
	if err := writeCacheMarker("0.8.3"); err != nil {
		t.Fatalf("writeCacheMarker: %v", err)
	}
	if !cacheFresh("0.8.3") {
		t.Error("the recorded version must be fresh")
	}
	if cacheFresh("0.8.4") {
		t.Error("a different version must be stale")
	}
}

func TestCacheFreshTreatsGarbageAsStale(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := os.MkdirAll(cacheStateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(markerPath(), []byte("  \n junk "), 0o600); err != nil {
		t.Fatal(err)
	}
	if cacheFresh("0.8.3") {
		t.Error("unparsable marker content must be refreshed, not trusted")
	}
}

func TestRunnerImageDockerTag(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	if tag, ok := runnerImageDockerTag(naming.ContentImageRef(slug, "opencode", "0123456789abcdef")); !ok ||
		tag != naming.DockerImageRef(slug, "opencode") {
		t.Fatalf("content ref mapped to (%q,%v)", tag, ok)
	}
	if tag, ok := runnerImageDockerTag(naming.RunnerImageRef(slug, "opencode")); !ok || tag == "" {
		t.Fatalf("name ref must map")
	}
	if _, ok := runnerImageDockerTag("agents-sandbox/runner-myproj:4e8oeqohbmalok"); ok {
		t.Error("a legacy prefixed digest ref must not map")
	}
}

func TestRefreshReloadsEachRef(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	contentRef := naming.ContentImageRef(slug, "opencode", "0123456789abcdef")
	nameRef := naming.RunnerImageRef(slug, "opencode")
	legacyRef := "agents-sandbox/runner-myproj:4e8oeqohbmalok"
	wantTag := naming.DockerImageRef(slug, "opencode")

	var inspectedTags, savedTags, loadedRefs []string
	dclient := &dockertest.MockDockerClient{
		ImageInspectFn: func(_ context.Context, tag string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			inspectedTags = append(inspectedTags, tag)
			return client.ImageInspectResult{}, nil
		},
		ImageSaveFn: func(_ context.Context, refs []string, _ ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			savedTags = append(savedTags, refs...)
			return io.NopCloser(nil), nil
		},
	}
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{
				msbtest.MockImageHandle{Reference_: contentRef},
				msbtest.MockImageHandle{Reference_: nameRef},
				msbtest.MockImageHandle{Reference_: legacyRef},
				msbtest.MockImageHandle{Reference_: "ghcr.io/foreign/image:latest"},
			}, nil
		},
		ImageLoadFn: func(_ context.Context, ref string, _ io.Reader) error {
			loadedRefs = append(loadedRefs, ref)
			return nil
		},
	}

	report, err := refreshRunnerImages(context.Background(), dclient, mclient)
	if err != nil {
		t.Fatalf("refreshRunnerImages: %v", err)
	}
	if !slices.Equal(loadedRefs, []string{contentRef, nameRef}) {
		t.Errorf("reloaded refs = %v, want both cached refs for the one Docker image", loadedRefs)
	}
	if !slices.Equal(inspectedTags, []string{wantTag, wantTag}) {
		t.Errorf("inspected Docker tags = %v, want %q per ref", inspectedTags, wantTag)
	}
	if !slices.Equal(savedTags, []string{wantTag, wantTag}) {
		t.Errorf("saved Docker tags = %v, want %q per ref", savedTags, wantTag)
	}
	if !slices.Equal(report.Reloaded, []string{contentRef, nameRef}) {
		t.Errorf("report.Reloaded = %v", report.Reloaded)
	}
	if len(report.Removed) != 0 || len(report.Failed) != 0 {
		t.Errorf("unexpected removed/failed: %+v", report)
	}
}

func TestRefreshRemovesWhenDockerImageGone(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.ContentImageRef(slug, "opencode", "0123456789abcdef")

	var removedRefs []string
	var loaded, forced bool
	dclient := &dockertest.MockDockerClient{
		ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
	}
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{msbtest.MockImageHandle{Reference_: ref}}, nil
		},
		ImageLoadFn: func(context.Context, string, io.Reader) error {
			loaded = true
			return nil
		},
		ImageRemoveFn: func(_ context.Context, gotRef string, force bool) error {
			removedRefs = append(removedRefs, gotRef)
			forced = force
			return nil
		},
	}

	report, err := refreshRunnerImages(context.Background(), dclient, mclient)
	if err != nil {
		t.Fatalf("refreshRunnerImages: %v", err)
	}
	if loaded {
		t.Error("a not-found Docker image must not be reloaded")
	}
	if !slices.Equal(removedRefs, []string{ref}) || !forced {
		t.Errorf("removed refs = %v (force=%v), want [%s] force=true", removedRefs, forced, ref)
	}
	if !slices.Equal(report.Removed, []string{ref}) {
		t.Errorf("report.Removed = %v", report.Removed)
	}
	if len(report.Reloaded) != 0 || len(report.Failed) != 0 {
		t.Errorf("unexpected reloaded/failed: %+v", report)
	}
}

func TestRefreshKeepOnTransientInspectError(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.ContentImageRef(slug, "opencode", "0123456789abcdef")

	var loaded, removed bool
	dclient := &dockertest.MockDockerClient{
		ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{}, errors.New("daemon down")
		},
	}
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{msbtest.MockImageHandle{Reference_: ref}}, nil
		},
		ImageLoadFn: func(context.Context, string, io.Reader) error {
			loaded = true
			return nil
		},
		ImageRemoveFn: func(context.Context, string, bool) error {
			removed = true
			return nil
		},
	}

	report, err := refreshRunnerImages(context.Background(), dclient, mclient)
	if err != nil {
		t.Fatalf("a transient per-image failure is data, not a function error: %v", err)
	}
	if loaded || removed {
		t.Errorf("a transient inspect error must keep the entry (loaded=%v removed=%v)", loaded, removed)
	}
	if !slices.Equal(report.Failed, []string{ref}) {
		t.Errorf("report.Failed = %v, want [%s]", report.Failed, ref)
	}
	if len(report.Reloaded) != 0 || len(report.Removed) != 0 {
		t.Errorf("unexpected reloaded/removed: %+v", report)
	}
}

func TestRefreshRecordsFailedOnSaveError(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.RunnerImageRef(slug, "opencode")

	var loaded bool
	dclient := &dockertest.MockDockerClient{
		ImageSaveFn: func(context.Context, []string, ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			return nil, errors.New("cannot export image")
		},
	}
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{msbtest.MockImageHandle{Reference_: ref}}, nil
		},
		ImageLoadFn: func(context.Context, string, io.Reader) error {
			loaded = true
			return nil
		},
	}

	report, err := refreshRunnerImages(context.Background(), dclient, mclient)
	if err != nil {
		t.Fatalf("refreshRunnerImages: %v", err)
	}
	if loaded {
		t.Error("a failed save must not reach the load")
	}
	if !slices.Equal(report.Failed, []string{ref}) || len(report.Reloaded) != 0 {
		t.Errorf("report = %+v, want failed=[%s]", report, ref)
	}
}

func TestRefreshRecordsFailedOnLoadError(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.RunnerImageRef(slug, "opencode")

	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{msbtest.MockImageHandle{Reference_: ref}}, nil
		},
		ImageLoadFn: func(context.Context, string, io.Reader) error {
			return errors.New("cannot load image")
		},
	}

	report, err := refreshRunnerImages(context.Background(), &dockertest.MockDockerClient{}, mclient)
	if err != nil {
		t.Fatalf("refreshRunnerImages: %v", err)
	}
	if !slices.Equal(report.Failed, []string{ref}) || len(report.Reloaded) != 0 {
		t.Errorf("report = %+v, want failed=[%s]", report, ref)
	}
}

func TestRefreshImageListErrorReturnsError(t *testing.T) {
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return nil, errors.New("runtime unavailable")
		},
	}
	report, err := refreshRunnerImages(context.Background(), &dockertest.MockDockerClient{}, mclient)
	if err == nil {
		t.Fatal("a failed listing must be a function error")
	}
	if len(report.Reloaded) != 0 || len(report.Removed) != 0 || len(report.Failed) != 0 {
		t.Errorf("a failed listing must report nothing: %+v", report)
	}
}

func TestRefreshNoopWhenFresh(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := writeCacheMarker("0.8.3"); err != nil {
		t.Fatalf("writeCacheMarker: %v", err)
	}

	walked := false
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			walked = true
			return nil, errors.New("a fresh marker must not list the cache")
		},
	}
	ui := &termiotest.Mock{}

	report, err := RefreshRunnerImages(context.Background(), &dockertest.MockDockerClient{}, mclient, ui, "0.8.3")
	if err != nil {
		t.Fatalf("RefreshRunnerImages: %v", err)
	}
	if walked {
		t.Error("a fresh marker must skip the walk")
	}
	if len(ui.InfoCalls) != 0 || len(ui.SpinnerCalls) != 0 {
		t.Errorf("a fresh marker must stay quiet: info=%v spinner=%v", ui.InfoCalls, ui.SpinnerCalls)
	}
	if len(report.Reloaded)+len(report.Removed)+len(report.Failed) != 0 {
		t.Errorf("a fresh marker must report nothing: %+v", report)
	}
}

func TestRefreshRechecksMarkerUnderLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	// Simulate another session completing the refresh while this one waits for
	// image-cache.lock: the marker becomes current only after the lock is taken.
	oldAcquire := acquireCacheLock
	acquireCacheLock = func() (func(), error) {
		if err := writeCacheMarker("0.8.3"); err != nil {
			return nil, err
		}
		return func() {}, nil
	}
	t.Cleanup(func() { acquireCacheLock = oldAcquire })

	walked := false
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			walked = true
			return nil, errors.New("the under-lock re-check must skip the walk")
		},
	}
	ui := &termiotest.Mock{}

	report, err := RefreshRunnerImages(context.Background(), &dockertest.MockDockerClient{}, mclient, ui, "0.8.3")
	if err != nil {
		t.Fatalf("RefreshRunnerImages: %v", err)
	}
	if walked {
		t.Error("a marker made current while waiting for the lock must skip the walk")
	}
	if len(ui.InfoCalls) != 0 || len(ui.SpinnerCalls) != 0 {
		t.Errorf("the waited re-check must stay quiet: info=%v spinner=%v", ui.InfoCalls, ui.SpinnerCalls)
	}
	if len(report.Reloaded)+len(report.Removed)+len(report.Failed) != 0 {
		t.Errorf("the waited re-check must report nothing: %+v", report)
	}
}

func TestRefreshReportsCompletionSummary(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	reloadRef := naming.ContentImageRef(slug, "opencode", "0123456789abcdef")
	removeRef := naming.ContentImageRef(slug, "pi", "fedcba9876543210")
	reloadTag := naming.DockerImageRef(slug, "opencode")
	configpathstest.WithMockConfigPaths(t)

	dclient := &dockertest.MockDockerClient{
		ImageInspectFn: func(_ context.Context, tag string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if tag == reloadTag {
				return client.ImageInspectResult{}, nil
			}
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
		ImageSaveFn: func(context.Context, []string, ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			return io.NopCloser(nil), nil
		},
	}
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{
				msbtest.MockImageHandle{Reference_: reloadRef},
				msbtest.MockImageHandle{Reference_: removeRef},
			}, nil
		},
		ImageLoadFn:   func(context.Context, string, io.Reader) error { return nil },
		ImageRemoveFn: func(context.Context, string, bool) error { return nil },
	}
	ui := &termiotest.Mock{}

	if _, err := RefreshRunnerImages(context.Background(), dclient, mclient, ui, "0.8.3"); err != nil {
		t.Fatalf("RefreshRunnerImages: %v", err)
	}
	joined := strings.Join(ui.InfoCalls, "\n")
	if !strings.Contains(joined, "1 reloaded, 1 removed") {
		t.Errorf("completion line must carry the counts; info=%q", ui.InfoCalls)
	}
	if !strings.Contains(joined, "Docker image is gone") {
		t.Errorf("a removal must be explained; info=%q", ui.InfoCalls)
	}
}

func TestRefreshDoesNotStampOnFailure(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.ContentImageRef(slug, "opencode", "0123456789abcdef")
	configpathstest.WithMockConfigPaths(t)

	dclient := &dockertest.MockDockerClient{
		ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{}, errors.New("daemon down")
		},
	}
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{msbtest.MockImageHandle{Reference_: ref}}, nil
		},
	}
	ui := &termiotest.Mock{}

	report, err := RefreshRunnerImages(context.Background(), dclient, mclient, ui, "0.8.3")
	if err == nil {
		t.Fatal("a failed image must surface as an error so the caller warns")
	}
	if !strings.Contains(err.Error(), ref) {
		t.Errorf("error %q must name the failed ref %q", err, ref)
	}
	if !slices.Equal(report.Failed, []string{ref}) {
		t.Errorf("report.Failed = %v, want [%s]", report.Failed, ref)
	}
	if cacheFresh("0.8.3") {
		t.Error("a failed refresh must not stamp the marker")
	}
	if len(ui.SpinnerStopErrors) != 1 {
		t.Errorf("failed refresh spinner stops = %v, want one StopError", ui.SpinnerStopErrors)
	}
	if ui.SpinnerStops != 0 {
		t.Errorf("a failed refresh must not Stop the spinner cleanly (stops=%d)", ui.SpinnerStops)
	}
}

func TestRefreshStampsOnSuccess(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.ContentImageRef(slug, "opencode", "0123456789abcdef")
	configpathstest.WithMockConfigPaths(t)

	dclient := &dockertest.MockDockerClient{
		ImageSaveFn: func(context.Context, []string, ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			return io.NopCloser(nil), nil
		},
	}
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{msbtest.MockImageHandle{Reference_: ref}}, nil
		},
		ImageLoadFn: func(context.Context, string, io.Reader) error { return nil },
	}
	ui := &termiotest.Mock{}

	report, err := RefreshRunnerImages(context.Background(), dclient, mclient, ui, "0.8.3")
	if err != nil {
		t.Fatalf("RefreshRunnerImages: %v", err)
	}
	if !slices.Equal(report.Reloaded, []string{ref}) {
		t.Errorf("report.Reloaded = %v, want [%s]", report.Reloaded, ref)
	}
	if !cacheFresh("0.8.3") {
		t.Error("a fully successful refresh must stamp the marker")
	}
	if ui.SpinnerStops != 1 {
		t.Errorf("successful refresh spinner stops = %d, want one Stop", ui.SpinnerStops)
	}
	if len(ui.InfoCalls) == 0 {
		t.Error("a refresh in progress must announce itself once")
	}
}

func TestRefreshCancelledLeavesMarkerUnwritten(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.RunnerImageRef(slug, "opencode")
	configpathstest.WithMockConfigPaths(t)
	if err := writeCacheMarker("0.8.2"); err != nil {
		t.Fatalf("writeCacheMarker: %v", err)
	}

	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{msbtest.MockImageHandle{Reference_: ref}}, nil
		},
		ImageLoadFn: func(context.Context, string, io.Reader) error { return context.Canceled },
	}
	ui := &termiotest.Mock{}

	report, err := RefreshRunnerImages(context.Background(), &dockertest.MockDockerClient{}, mclient, ui, "0.8.3")
	if err == nil {
		t.Fatal("a cancelled load must surface as an error")
	}
	if !slices.Equal(report.Failed, []string{ref}) {
		t.Errorf("report.Failed = %v, want [%s]", report.Failed, ref)
	}
	if cacheFresh("0.8.3") {
		t.Error("a cancelled refresh must not stamp the new version")
	}
	if !cacheFresh("0.8.2") {
		t.Error("a cancelled refresh must leave the previous marker intact")
	}
}

func TestEnsureCacheFreshNoopsWithDouble(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	previous := msb.Get
	msb.Get = func() msb.Client { return &msbtest.MockMsbClient{} }
	t.Cleanup(func() { msb.Get = previous })

	ui := &termiotest.Mock{}
	report, err := EnsureCacheFresh(context.Background(), ui)
	if err != nil {
		t.Fatalf("EnsureCacheFresh: %v", err)
	}
	if len(report.Reloaded)+len(report.Removed)+len(report.Failed) != 0 {
		t.Errorf("a mock client must no-op: %+v", report)
	}
	if len(ui.InfoCalls) != 0 || len(ui.SpinnerCalls) != 0 {
		t.Errorf("a mock client must stay quiet: info=%v spinner=%v", ui.InfoCalls, ui.SpinnerCalls)
	}
}
