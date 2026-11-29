package image

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	configpathstest "github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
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
	if err := os.WriteFile(filepath.Join(cacheStateDir(), cacheMarkerName), []byte("  \n junk "), 0o600); err != nil {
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
