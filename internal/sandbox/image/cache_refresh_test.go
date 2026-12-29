package image

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/moby/moby/client"

	configpathstest "github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtime"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// writeCachedManifest writes a microsandbox manifest-cache file under home for
// a reference's canonical cache key. The key is SHA-256 over the normalized
// reference microsandbox prints (docker.io/library/... for a prefix-free runner
// ref, docker.io/... for the legacy prefixed form).
func writeCachedManifest(t *testing.T, key, contents string) {
	t.Helper()
	dir := filepath.Join(runtime.PrivateHome(), "cache", "manifests")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create manifest cache dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, key+".json"), []byte(contents), 0o600); err != nil {
		t.Fatalf("write cached manifest %s: %v", key, err)
	}
}

// listAndRefresh lists the cached runner images and walks them, the two steps
// RefreshRunnerImages takes once it decides to refresh.
func listAndRefresh(
	ctx context.Context,
	dclient *dockertest.MockDockerClient,
	mclient *msbtest.MockImageStore,
	ui termio.Logger,
) (CacheRefreshReport, error) {
	images, err := cachedRunnerImages(ctx, mclient)
	if err != nil {
		return CacheRefreshReport{}, err
	}
	return refreshRunnerImages(ctx, dclient, mclient, ui, images), nil
}

// failedRefs returns the references a report recorded as failed, in order.
func failedRefs(report CacheRefreshReport) []string {
	refs := make([]string, 0, len(report.Failed))
	for _, failure := range report.Failed {
		refs = append(refs, failure.Ref)
	}
	return refs
}

// failureCause returns the cause recorded for ref, or "" when ref is absent or
// carried no cause.
func failureCause(report CacheRefreshReport, ref string) string {
	for _, failure := range report.Failed {
		if failure.Ref == ref && failure.Cause != nil {
			return failure.Cause.Error()
		}
	}
	return ""
}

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
	if tag, contentID, ok := runnerImageDockerTag(
		naming.ContentImageRef(slug, "opencode", "0123456789abcdef"),
	); !ok || tag != naming.DockerImageRef(slug, "opencode") || contentID != "0123456789abcdef" {
		t.Fatalf("content ref mapped to (%q,%q,%v)", tag, contentID, ok)
	}
	if tag, contentID, ok := runnerImageDockerTag(naming.RunnerImageRef(slug, "opencode")); !ok || tag == "" ||
		contentID != "" {
		t.Fatalf("name ref mapped to (%q,%q,%v), want no content id", tag, contentID, ok)
	}
	if _, _, ok := runnerImageDockerTag("agents-sandbox/runner-myproj:4e8oeqohbmalok"); ok {
		t.Error("a legacy prefixed digest ref must not map")
	}
	// A prefixed ref with an empty slug but a non-empty agent: only the empty
	// slug check rejects it, so it distinguishes that check from a no-op.
	if tag, _, ok := runnerImageDockerTag(naming.DockerImageRef("", "opencode")); ok {
		t.Errorf("a prefixed ref with an empty slug must not map, got tag %q", tag)
	}
}

// TestRefreshSkipsNonRunnerRefs pins that the ownership test gates the walk: a
// launcher-shaped name the parser cannot place (a single-segment foreign ref)
// must be skipped, and a later runner ref must still be processed.
func TestRefreshSkipsNonRunnerRefs(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	nonRunnerRef := "manual:opencode-latest"
	runnerRef := naming.RunnerImageRef(slug, "opencode")
	runnerTag := naming.DockerImageRef(slug, "opencode")

	var removedRefs, loadedRefs []string
	dclient := &dockertest.MockDockerClient{
		ImageInspectFn: func(_ context.Context, tag string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if tag == runnerTag {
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
				msbtest.MockImageHandle{Reference_: nonRunnerRef},
				msbtest.MockImageHandle{Reference_: runnerRef},
			}, nil
		},
		ImageInspectFn: func(context.Context, string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Labels: map[string]string{managedLabelKey: managedLabelValue}}, nil
		},
		ImageLoadFn: func(_ context.Context, ref string, _ io.Reader) error {
			loadedRefs = append(loadedRefs, ref)
			return nil
		},
		ImageRemoveFn: func(_ context.Context, ref string, _ bool) error {
			removedRefs = append(removedRefs, ref)
			return nil
		},
	}

	report, err := listAndRefresh(context.Background(), dclient, mclient, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("refreshRunnerImages: %v", err)
	}
	if len(removedRefs) != 0 {
		t.Errorf("a non-runner ref must not be removed: %v", removedRefs)
	}
	if diff := cmp.Diff([]string{runnerRef}, loadedRefs, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("loaded refs = %v, want the runner ref after the skipped one (-want +got):\n%s", loadedRefs, diff)
	}
	if diff := cmp.Diff([]string{runnerRef}, report.Reloaded, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("report.Reloaded = %v, want [%s] (-want +got):\n%s", report.Reloaded, runnerRef, diff)
	}
}

// TestRefreshContinuesPastUnmappableRef pins that a runner ref the walk cannot
// map to a Docker tag is skipped, not a stop: a later mappable ref must still be
// processed.
func TestRefreshContinuesPastUnmappableRef(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	// A name ref whose agentless tag still passes the ownership test but names
	// no (slug, agent) pair, so runnerImageDockerTag rejects it.
	unmappableRef := slug + ":latest"
	if !naming.IsRunnerImageRef(unmappableRef) {
		t.Fatalf("test ref %q must pass the ownership test to reach the mapping skip", unmappableRef)
	}
	runnerRef := naming.RunnerImageRef(slug, "opencode")

	var loadedRefs []string
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{
				msbtest.MockImageHandle{Reference_: unmappableRef},
				msbtest.MockImageHandle{Reference_: runnerRef},
			}, nil
		},
		ImageLoadFn: func(_ context.Context, ref string, _ io.Reader) error {
			loadedRefs = append(loadedRefs, ref)
			return nil
		},
	}

	report, err := listAndRefresh(
		context.Background(),
		&dockertest.MockDockerClient{},
		mclient,
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("refreshRunnerImages: %v", err)
	}
	if diff := cmp.Diff([]string{runnerRef}, loadedRefs, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("loaded refs = %v, want the mappable ref after the skipped one (-want +got):\n%s", loadedRefs, diff)
	}
	if diff := cmp.Diff([]string{runnerRef}, report.Reloaded, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("report.Reloaded = %v, want [%s] (-want +got):\n%s", report.Reloaded, runnerRef, diff)
	}
}

// TestConfirmedLauncherOwned pins the ownership proof: only a non-nil inspect
// whose labels carry the ownership marker proves the launcher owns the entry.
func TestConfirmedLauncherOwned(t *testing.T) {
	cases := []struct {
		name    string
		inspect *msb.ImageConfig
		err     error
		want    bool
	}{
		{"managed label", &msb.ImageConfig{Labels: map[string]string{managedLabelKey: managedLabelValue}}, nil, true},
		{"absent label", &msb.ImageConfig{Labels: map[string]string{"other": "x"}}, nil, false},
		{"nil inspect", nil, nil, false},
		{"inspect error", &msb.ImageConfig{}, errors.New("unreadable"), false},
		{
			"error with managed config",
			&msb.ImageConfig{Labels: map[string]string{managedLabelKey: managedLabelValue}},
			errors.New("unreadable"),
			false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mclient := &msbtest.MockImageStore{
				ImageInspectFn: func(context.Context, string) (*msb.ImageConfig, error) {
					return tc.inspect, tc.err
				},
			}
			if got := confirmedLauncherOwned(context.Background(), mclient, "ref"); got != tc.want {
				t.Errorf("confirmedLauncherOwned() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRefreshReloadsEachRef(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	contentRef := naming.ContentImageRef(slug, "opencode", "0123456789abcdef")
	nameRef := naming.RunnerImageRef(slug, "opencode")
	// A prefixed ref whose slug still embeds the project hash passes the
	// ownership test but names no Docker tag (the digest parses as an agentless
	// reference), so the walk must skip it rather than inspecting an empty tag.
	unmappableRef := "agents-sandbox/runner-" + slug + ":4e8oeqohbmalok"
	foreignRef := "ghcr.io/foreign/image:latest"
	wantTag := naming.DockerImageRef(slug, "opencode")
	const wantImageID = "sha256:0123456789abcdef0000"

	var inspectedTags, savedImageIDs, loadedRefs []string
	dclient := &dockertest.MockDockerClient{
		ImageInspectFn: func(_ context.Context, tag string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			inspectedTags = append(inspectedTags, tag)
			return client.ImageInspectResult{ID: wantImageID}, nil
		},
		ImageSaveFn: func(_ context.Context, refs []string, _ ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			savedImageIDs = append(savedImageIDs, refs...)
			return io.NopCloser(nil), nil
		},
	}
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{
				msbtest.MockImageHandle{Reference_: contentRef},
				msbtest.MockImageHandle{Reference_: nameRef},
				msbtest.MockImageHandle{Reference_: unmappableRef},
				msbtest.MockImageHandle{Reference_: foreignRef},
			}, nil
		},
		ImageLoadFn: func(_ context.Context, ref string, _ io.Reader) error {
			loadedRefs = append(loadedRefs, ref)
			return nil
		},
	}

	report, err := listAndRefresh(context.Background(), dclient, mclient, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("refreshRunnerImages: %v", err)
	}
	if diff := cmp.Diff([]string{contentRef, nameRef}, loadedRefs, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf(
			"reloaded refs = %v, want both cached refs for the one Docker image (-want +got):\n%s",
			loadedRefs,
			diff,
		)
	}
	if diff := cmp.Diff([]string{wantTag, wantTag}, inspectedTags, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("inspected Docker tags = %v, want %q per ref (-want +got):\n%s", inspectedTags, wantTag, diff)
	}
	if diff := cmp.Diff([]string{wantImageID, wantImageID}, savedImageIDs, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf(
			"saved Docker images = %v, want the inspected image id %q per ref (-want +got):\n%s",
			savedImageIDs,
			wantImageID,
			diff,
		)
	}
	if diff := cmp.Diff([]string{contentRef, nameRef}, report.Reloaded); diff != "" {
		t.Errorf("report.Reloaded (-want +got):\n%s", diff)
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
		ImageInspectFn: func(context.Context, string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Labels: map[string]string{managedLabelKey: managedLabelValue}}, nil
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

	report, err := listAndRefresh(context.Background(), dclient, mclient, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("refreshRunnerImages: %v", err)
	}
	if loaded {
		t.Error("a not-found Docker image must not be reloaded")
	}
	if diff := cmp.Diff([]string{ref}, removedRefs); diff != "" || !forced {
		t.Errorf("removed refs (-want +got):\n%s (force=%v, want true)", diff, forced)
	}
	if diff := cmp.Diff([]string{ref}, report.Removed); diff != "" {
		t.Errorf("report.Removed (-want +got):\n%s", diff)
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

	report, err := listAndRefresh(context.Background(), dclient, mclient, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("a transient per-image failure is data, not a function error: %v", err)
	}
	if loaded || removed {
		t.Errorf("a transient inspect error must keep the entry (loaded=%v removed=%v)", loaded, removed)
	}
	if diff := cmp.Diff([]string{ref}, failedRefs(report), cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("report.Failed = %v, want [%s] (-want +got):\n%s", report.Failed, ref, diff)
	}
	if cause := failureCause(report, ref); cause != "daemon down" {
		t.Errorf("failure cause = %q, want the inspect error %q", cause, "daemon down")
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

	report, err := listAndRefresh(context.Background(), dclient, mclient, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("refreshRunnerImages: %v", err)
	}
	if loaded {
		t.Error("a failed save must not reach the load")
	}
	if diff := cmp.Diff([]string{ref}, failedRefs(report)); diff != "" || len(report.Reloaded) != 0 {
		t.Errorf("failed refs (-want +got):\n%s (report=%+v, want failed=[%s])", diff, report, ref)
	}
	if cause := failureCause(report, ref); cause != "cannot export image" {
		t.Errorf("failure cause = %q, want the save error %q", cause, "cannot export image")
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

	report, err := listAndRefresh(
		context.Background(),
		&dockertest.MockDockerClient{},
		mclient,
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("refreshRunnerImages: %v", err)
	}
	if diff := cmp.Diff([]string{ref}, failedRefs(report)); diff != "" || len(report.Reloaded) != 0 {
		t.Errorf("failed refs (-want +got):\n%s (report=%+v, want failed=[%s])", diff, report, ref)
	}
	if cause := failureCause(report, ref); cause != "cannot load image" {
		t.Errorf("failure cause = %q, want the load error %q", cause, "cannot load image")
	}
}

func TestCachedRunnerImagesListErrorReturnsError(t *testing.T) {
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return nil, errors.New("runtime unavailable")
		},
	}
	images, err := cachedRunnerImages(context.Background(), mclient)
	if err == nil {
		t.Fatal("a failed listing must be a function error")
	}
	if len(images) != 0 {
		t.Errorf("a failed listing must list nothing: %+v", images)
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

// TestRefreshSkipsCurrentRunnerImageManifest pins that an msb version bump does
// not re-import a runner image whose cached manifest already carries the
// local-archive provenance the current runtime writes: the marker moves to the
// new version, but no Docker save/load or refresh announcement happens.
func TestRefreshSkipsCurrentRunnerImageManifest(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.ContentImageRef(slug, "opencode", "0123456789abcdef")
	configpathstest.WithMockConfigPaths(t)
	if err := writeCacheMarker("0.8.5"); err != nil {
		t.Fatalf("writeCacheMarker: %v", err)
	}
	writeCachedManifest(
		t,
		"9c99bcd04cf09bd636ea01d06f3fe2b320e3669cfc0a4a399be0dd133cc2db35",
		`{"manifest_digest":"sha256:x","pull_auth":"local_archive"}`,
	)

	var loaded, removed, inspected bool
	dclient := &dockertest.MockDockerClient{
		ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			inspected = true
			return client.ImageInspectResult{ID: "sha256:0123456789abcdef0000"}, nil
		},
		ImageSaveFn: func(context.Context, []string, ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			return io.NopCloser(nil), nil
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
	ui := &termiotest.Mock{}

	report, err := RefreshRunnerImages(context.Background(), dclient, mclient, ui, "0.8.7")
	if err != nil {
		t.Fatalf("RefreshRunnerImages: %v", err)
	}
	if loaded || removed || inspected {
		t.Errorf(
			"a current cached manifest must not be re-imported (loaded=%v removed=%v inspected=%v)",
			loaded,
			removed,
			inspected,
		)
	}
	if len(report.Reloaded)+len(report.Removed)+len(report.Failed) != 0 {
		t.Errorf("a current cached manifest must report nothing: %+v", report)
	}
	if !cacheFresh("0.8.7") {
		t.Error("a cache whose entries are already current must still stamp the new version marker")
	}
	if len(ui.InfoCalls) != 0 || len(ui.SpinnerCalls) != 0 {
		t.Errorf("nothing to reload must stay quiet: info=%v spinner=%v", ui.InfoCalls, ui.SpinnerCalls)
	}
}

// TestRefreshReloadsManifestWithoutLocalArchiveProvenance pins the cases that
// still need a reload: an absent or unknown/authenticated provenance field, a
// corrupt manifest, and a manifest that was never written under the cache key.
func TestRefreshReloadsManifestWithoutLocalArchiveProvenance(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.ContentImageRef(slug, "opencode", "0123456789abcdef")
	const key = "9c99bcd04cf09bd636ea01d06f3fe2b320e3669cfc0a4a399be0dd133cc2db35"

	for _, tc := range []struct {
		name     string
		contents string
		write    bool
	}{
		{"missing field", `{"manifest_digest":"sha256:x"}`, true},
		{"unknown provenance", `{"pull_auth":"unknown"}`, true},
		{"authenticated provenance", `{"pull_auth":"authenticated"}`, true},
		{"anonymous provenance", `{"pull_auth":"anonymous"}`, true},
		{"corrupt json", `{not-json`, true},
		{"malformed after provenance", `{"pull_auth":"local_archive","pull_auth":123}`, true},
		{"missing file", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			if tc.write {
				writeCachedManifest(t, key, tc.contents)
			}
			var loaded bool
			dclient := &dockertest.MockDockerClient{
				ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
					return client.ImageInspectResult{ID: "sha256:0123456789abcdef0000"}, nil
				},
				ImageSaveFn: func(context.Context, []string, ...client.ImageSaveOption) (client.ImageSaveResult, error) {
					return io.NopCloser(nil), nil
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
			ui := &termiotest.Mock{}

			if _, err := RefreshRunnerImages(context.Background(), dclient, mclient, ui, "0.8.7"); err != nil {
				t.Fatalf("RefreshRunnerImages: %v", err)
			}
			if !loaded {
				t.Error("a manifest without local_archive provenance must be re-imported")
			}
			if !cacheFresh("0.8.7") {
				t.Error("a successful refresh must stamp the new version marker")
			}
			if len(ui.InfoCalls) == 0 || len(ui.SpinnerCalls) == 0 {
				t.Errorf("a real reload must announce itself: info=%v spinner=%v", ui.InfoCalls, ui.SpinnerCalls)
			}
		})
	}
}

// TestRefreshSkipsCurrentLegacyPrefixedManifest pins the manifest cache key for
// the legacy prefixed Docker-tag reference. microsandbox hashes the OCI
// reference's canonical Display form, which keeps the repository path and adds
// no library/ segment under docker.io.
func TestRefreshSkipsCurrentLegacyPrefixedManifest(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.DockerImageRef(slug, "opencode")
	configpathstest.WithMockConfigPaths(t)
	writeCachedManifest(
		t,
		"2ae79df2012bf8b7bb892fca7df07a04b20f2679eb70b49294d74ab1e720a6c9",
		`{"pull_auth":"local_archive"}`,
	)

	var loaded bool
	dclient := &dockertest.MockDockerClient{
		ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{ID: "sha256:0123456789abcdef0000"}, nil
		},
		ImageSaveFn: func(context.Context, []string, ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			return io.NopCloser(nil), nil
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

	if _, err := RefreshRunnerImages(context.Background(), dclient, mclient, &termiotest.Mock{}, "0.8.7"); err != nil {
		t.Fatalf("RefreshRunnerImages: %v", err)
	}
	if loaded {
		t.Error("a current legacy prefixed manifest must not be re-imported")
	}
}

// TestRefreshReloadsOnlyStaleRunnerImageManifests pins the per-entry decision:
// one current entry is skipped while its stale sibling is still reloaded.
func TestRefreshReloadsOnlyStaleRunnerImageManifests(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	currentRef := naming.ContentImageRef(slug, "opencode", "0123456789abcdef")
	staleRef := naming.RunnerImageRef(slug, "opencode")
	configpathstest.WithMockConfigPaths(t)
	writeCachedManifest(
		t,
		"9c99bcd04cf09bd636ea01d06f3fe2b320e3669cfc0a4a399be0dd133cc2db35",
		`{"pull_auth":"local_archive"}`,
	)

	var loadedRefs []string
	dclient := &dockertest.MockDockerClient{
		ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{ID: "sha256:0123456789abcdef0000"}, nil
		},
		ImageSaveFn: func(context.Context, []string, ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			return io.NopCloser(nil), nil
		},
	}
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{
				msbtest.MockImageHandle{Reference_: currentRef},
				msbtest.MockImageHandle{Reference_: staleRef},
			}, nil
		},
		ImageLoadFn: func(_ context.Context, ref string, _ io.Reader) error {
			loadedRefs = append(loadedRefs, ref)
			return nil
		},
	}

	report, err := RefreshRunnerImages(context.Background(), dclient, mclient, &termiotest.Mock{}, "0.8.7")
	if err != nil {
		t.Fatalf("RefreshRunnerImages: %v", err)
	}
	if diff := cmp.Diff([]string{staleRef}, loadedRefs, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("loaded refs = %v, want only the stale ref [%s] (-want +got):\n%s", loadedRefs, staleRef, diff)
	}
	if diff := cmp.Diff([]string{staleRef}, report.Reloaded, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("report.Reloaded = %v, want [%s] (-want +got):\n%s", report.Reloaded, staleRef, diff)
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
				return client.ImageInspectResult{ID: "sha256:0123456789abcdef0000"}, nil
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
		ImageInspectFn: func(context.Context, string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Labels: map[string]string{managedLabelKey: managedLabelValue}}, nil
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
	if !strings.Contains(err.Error(), "daemon down") {
		t.Errorf("error %q must name the failure cause %q", err, "daemon down")
	}
	if diff := cmp.Diff([]string{ref}, failedRefs(report), cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("report.Failed = %v, want [%s] (-want +got):\n%s", report.Failed, ref, diff)
	}
	if cause := failureCause(report, ref); cause != "daemon down" {
		t.Errorf("failure cause = %q, want the inspect error %q", cause, "daemon down")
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

// TestRefreshErrorNamesLoadCause pins that a save/load failure's cause reaches
// the caller's warning, not just the reference.
func TestRefreshErrorNamesLoadCause(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.RunnerImageRef(slug, "opencode")
	configpathstest.WithMockConfigPaths(t)

	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{msbtest.MockImageHandle{Reference_: ref}}, nil
		},
		ImageLoadFn: func(context.Context, string, io.Reader) error {
			return errors.New("cannot load image")
		},
	}

	report, err := RefreshRunnerImages(context.Background(), &dockertest.MockDockerClient{}, mclient,
		&termiotest.Mock{}, "0.8.3")
	if err == nil {
		t.Fatal("a failed load must surface as an error")
	}
	if !strings.Contains(err.Error(), ref) || !strings.Contains(err.Error(), "cannot load image") {
		t.Errorf("error %q must name the ref %q and its cause", err, ref)
	}
	if diff := cmp.Diff([]string{ref}, failedRefs(report), cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("report.Failed = %v, want [%s] (-want +got):\n%s", report.Failed, ref, diff)
	}
}

// TestFailuresSummary pins the one-line warning format: each failure as
// "ref: cause", joined with "; ", and nothing for no failures.
func TestFailuresSummary(t *testing.T) {
	if got := failuresSummary(nil); got != "" {
		t.Errorf("failuresSummary(nil) = %q, want empty", got)
	}
	got := failuresSummary([]CacheRefreshFailure{
		{Ref: "a:opencode.1", Cause: errors.New("docker daemon down")},
		{Ref: "b:opencode.2", Cause: errors.New("runtime rejected the archive")},
	})
	want := "a:opencode.1: docker daemon down; b:opencode.2: runtime rejected the archive"
	if got != want {
		t.Errorf("failuresSummary() = %q, want %q", got, want)
	}
}

func TestRefreshStampsOnSuccess(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.RunnerImageRef(slug, "opencode")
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
	if diff := cmp.Diff([]string{ref}, report.Reloaded, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("report.Reloaded = %v, want [%s] (-want +got):\n%s", report.Reloaded, ref, diff)
	}
	if !cacheFresh("0.8.3") {
		t.Error("a fully successful refresh must stamp the marker")
	}
	if ui.SpinnerStops != 1 {
		t.Errorf("successful refresh spinner stops = %d, want one Stop", ui.SpinnerStops)
	}
	joined := strings.Join(ui.InfoCalls, "\n")
	if !strings.Contains(joined, "refreshing the runner image cache for the microsandbox update") {
		t.Errorf("a refresh in progress must announce itself; info=%q", ui.InfoCalls)
	}
	if strings.Contains(joined, "Docker image is gone") {
		t.Errorf("a refresh that removed nothing must not explain a removal; info=%q", ui.InfoCalls)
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
	if diff := cmp.Diff([]string{ref}, failedRefs(report), cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("report.Failed = %v, want [%s] (-want +got):\n%s", report.Failed, ref, diff)
	}
	if cause := failureCause(report, ref); cause != context.Canceled.Error() {
		t.Errorf("failure cause = %q, want %q", cause, context.Canceled.Error())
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

// realMsbGetForTest captures the production client factory before TestMain
// installs the fail-fast mock, so a test can exercise EnsureCacheFresh's
// real-client branch without reaching the real SDK.
var realMsbGetForTest = msb.Get

func TestCacheFreshEmptyVersionNotFresh(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if cacheFresh("") {
		t.Error("an absent marker must not read fresh for an empty runtime version")
	}
}

// TestEntryNoun pins the singular/plural agreement in the removal line.
func TestEntryNoun(t *testing.T) {
	if got := entryNoun(1); got != "entry" {
		t.Errorf("entryNoun(1) = %q, want %q", got, "entry")
	}
	if got := entryNoun(0); got != "entries" {
		t.Errorf("entryNoun(0) = %q, want %q", got, "entries")
	}
	if got := entryNoun(2); got != "entries" {
		t.Errorf("entryNoun(2) = %q, want %q", got, "entries")
	}
}

// TestRefreshRetainsContentRefWhenTagContentDiffers pins that a content-
// addressed ref is reloaded only when the Docker tag still holds the content id
// the ref encodes: after a rebuild the tag names different bytes, so loading it
// under the old ref would hand a stale identity the new image.
func TestRefreshRetainsContentRefWhenTagContentDiffers(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.ContentImageRef(slug, "opencode", "0123456789abcdef")
	configpathstest.WithMockConfigPaths(t)

	dclient := &dockertest.MockDockerClient{
		ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{ID: "sha256:fedcba9876543210ffff"}, nil
		},
		ImageSaveFn: func(context.Context, []string, ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			return nil, errors.New("a mismatched tag must not be saved")
		},
	}
	var loaded, removed bool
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
	ui := &termiotest.Mock{}

	report, err := RefreshRunnerImages(context.Background(), dclient, mclient, ui, "0.8.3")
	if err != nil {
		t.Fatalf("RefreshRunnerImages: %v", err)
	}
	if loaded || removed {
		t.Errorf("a content mismatch must retain the entry (loaded=%v removed=%v)", loaded, removed)
	}
	if len(report.Reloaded)+len(report.Removed)+len(report.Failed) != 0 {
		t.Errorf("a retained mismatch is neither reloaded, removed, nor failed: %+v", report)
	}
	if !cacheFresh("0.8.3") {
		t.Error("a retained mismatch must still stamp the marker so the walk does not repeat")
	}
	if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), ref) {
		t.Errorf("a retained mismatch must be explained at verbose level; verbose=%q", ui.VerboseCalls)
	}
}

// TestRefreshRetainsUnownedNotFoundEntry pins that a not-found Docker image is
// force-removed only when the cached entry proves launcher ownership: an entry
// without the ownership label is left for prune rather than deleted.
func TestRefreshRetainsUnownedNotFoundEntry(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.ContentImageRef(slug, "opencode", "0123456789abcdef")
	configpathstest.WithMockConfigPaths(t)

	dclient := &dockertest.MockDockerClient{
		ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
	}
	var removed bool
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{msbtest.MockImageHandle{Reference_: ref}}, nil
		},
		ImageInspectFn: func(context.Context, string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{}, nil
		},
		ImageRemoveFn: func(context.Context, string, bool) error {
			removed = true
			return nil
		},
	}
	ui := &termiotest.Mock{}

	report, err := RefreshRunnerImages(context.Background(), dclient, mclient, ui, "0.8.3")
	if err != nil {
		t.Fatalf("RefreshRunnerImages: %v", err)
	}
	if removed {
		t.Error("an entry without the launcher ownership label must not be removed")
	}
	if len(report.Reloaded)+len(report.Removed)+len(report.Failed) != 0 {
		t.Errorf("a retained unowned entry is neither reloaded, removed, nor failed: %+v", report)
	}
	if !cacheFresh("0.8.3") {
		t.Error("a retained unowned entry must still stamp the marker so the walk does not repeat")
	}
	if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), ref) {
		t.Errorf("a retained unowned entry must be explained at verbose level; verbose=%q", ui.VerboseCalls)
	}
}

// TestRefreshRetainsNotFoundEntryWhenOwnershipUnreadable pins that a failed
// ownership inspect is not proof of ownership, so the entry is retained.
func TestRefreshRetainsNotFoundEntryWhenOwnershipUnreadable(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.ContentImageRef(slug, "opencode", "0123456789abcdef")

	dclient := &dockertest.MockDockerClient{
		ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
	}
	var removed bool
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{msbtest.MockImageHandle{Reference_: ref}}, nil
		},
		ImageInspectFn: func(context.Context, string) (*msb.ImageConfig, error) {
			return nil, errors.New("cache entry unreadable")
		},
		ImageRemoveFn: func(context.Context, string, bool) error {
			removed = true
			return nil
		},
	}

	report, err := listAndRefresh(context.Background(), dclient, mclient, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("refreshRunnerImages: %v", err)
	}
	if removed {
		t.Error("an unreadable ownership inspect must not remove the entry")
	}
	if len(report.Reloaded)+len(report.Removed)+len(report.Failed) != 0 {
		t.Errorf("a retained unreadable entry is neither reloaded, removed, nor failed: %+v", report)
	}
}

// TestRefreshRecordsFailedWhenOwnedRemoveFails pins that a removal failure on an
// owned entry is a per-image failure, so the marker stays stale for a retry.
func TestRefreshRecordsFailedWhenOwnedRemoveFails(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.ContentImageRef(slug, "opencode", "0123456789abcdef")

	dclient := &dockertest.MockDockerClient{
		ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
	}
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{msbtest.MockImageHandle{Reference_: ref}}, nil
		},
		ImageInspectFn: func(context.Context, string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Labels: map[string]string{managedLabelKey: managedLabelValue}}, nil
		},
		ImageRemoveFn: func(context.Context, string, bool) error {
			return errors.New("image is in use")
		},
	}

	report, err := listAndRefresh(context.Background(), dclient, mclient, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("refreshRunnerImages: %v", err)
	}
	if diff := cmp.Diff([]string{ref}, failedRefs(report), cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("report.Failed = %v, want [%s] (-want +got):\n%s", report.Failed, ref, diff)
	}
	if cause := failureCause(report, ref); cause != "image is in use" {
		t.Errorf("failure cause = %q, want the remove error %q", cause, "image is in use")
	}
	if len(report.Removed) != 0 {
		t.Errorf("a failed removal must not report a removal: %+v", report)
	}
}

// TestRefreshFreshMarkerSkipsLock pins that a fresh marker returns before the
// lock is taken, so the common no-op path costs only a marker read.
func TestRefreshFreshMarkerSkipsLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := writeCacheMarker("0.8.3"); err != nil {
		t.Fatalf("writeCacheMarker: %v", err)
	}

	locked := false
	oldAcquire := acquireCacheLock
	acquireCacheLock = func() (func(), error) {
		locked = true
		return func() {}, nil
	}
	t.Cleanup(func() { acquireCacheLock = oldAcquire })

	report, err := RefreshRunnerImages(context.Background(), &dockertest.MockDockerClient{},
		&msbtest.MockImageStore{ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return nil, errors.New("a fresh marker must not list the cache")
		}}, &termiotest.Mock{}, "0.8.3")
	if err != nil {
		t.Fatalf("RefreshRunnerImages: %v", err)
	}
	if locked {
		t.Error("a fresh marker must return before acquiring the cache lock")
	}
	if len(report.Reloaded)+len(report.Removed)+len(report.Failed) != 0 {
		t.Errorf("a fresh marker must report nothing: %+v", report)
	}
}

// TestRefreshLockErrorReturnsError pins that a lock acquisition failure is a
// function error, not a per-image one.
func TestRefreshLockErrorReturnsError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	wantErr := errors.New("lock unavailable")
	oldAcquire := acquireCacheLock
	acquireCacheLock = func() (func(), error) { return nil, wantErr }
	t.Cleanup(func() { acquireCacheLock = oldAcquire })

	report, err := RefreshRunnerImages(context.Background(), &dockertest.MockDockerClient{},
		&msbtest.MockImageStore{}, &termiotest.Mock{}, "0.8.3")
	if !errors.Is(err, wantErr) {
		t.Fatalf("RefreshRunnerImages error = %v, want %v", err, wantErr)
	}
	if len(report.Reloaded)+len(report.Removed)+len(report.Failed) != 0 {
		t.Errorf("a lock failure must report nothing: %+v", report)
	}
}

// TestRefreshListingErrorReturnsErrorQuietly pins that a failed listing is a
// function error for the caller to warn with, before any refresh is announced,
// and leaves the marker stale so the next run retries.
func TestRefreshListingErrorReturnsErrorQuietly(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return nil, errors.New("runtime unavailable")
		},
	}
	ui := &termiotest.Mock{}

	if _, err := RefreshRunnerImages(
		context.Background(),
		&dockertest.MockDockerClient{},
		mclient,
		ui,
		"0.8.3",
	); err == nil {
		t.Fatal("a failed listing must surface as a function error")
	}
	if len(ui.InfoCalls) != 0 || len(ui.SpinnerCalls) != 0 {
		t.Errorf("a failed listing must not announce a refresh: info=%v spinner=%v", ui.InfoCalls, ui.SpinnerCalls)
	}
	if cacheFresh("0.8.3") {
		t.Error("a failed listing must leave the cache unstamped")
	}
}

// TestRefreshStampsQuietlyWithoutRunnerImages pins the fresh install: with no
// launcher-owned runner image cached there is nothing to refresh, so the marker
// is recorded without announcing a refresh.
func TestRefreshStampsQuietlyWithoutRunnerImages(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cached []msb.ImageHandle
	}{
		{"empty cache", nil},
		{"only foreign images", []msb.ImageHandle{msbtest.MockImageHandle{Reference_: "manual:opencode-latest"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			mclient := &msbtest.MockImageStore{
				ImageListFn: func(context.Context) ([]msb.ImageHandle, error) { return tc.cached, nil },
			}
			ui := &termiotest.Mock{}

			report, err := RefreshRunnerImages(
				context.Background(),
				&dockertest.MockDockerClient{},
				mclient,
				ui,
				"0.8.3",
			)
			if err != nil {
				t.Fatalf("RefreshRunnerImages: %v", err)
			}
			if len(report.Reloaded) != 0 || len(report.Removed) != 0 || len(report.Failed) != 0 {
				t.Errorf("report = %+v, want empty", report)
			}
			if !cacheFresh("0.8.3") {
				t.Error("a cache without runner images must be stamped")
			}
			if len(ui.InfoCalls) != 0 || len(ui.SpinnerCalls) != 0 {
				t.Errorf("nothing to refresh must stay quiet: info=%v spinner=%v", ui.InfoCalls, ui.SpinnerCalls)
			}
		})
	}
}

// TestRefreshQuietStampWriteErrorReturnsError pins that a failed marker write
// on the quiet path is a function error, so the caller warns.
func TestRefreshQuietStampWriteErrorReturnsError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := os.MkdirAll(markerPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) { return nil, nil },
	}

	if _, err := RefreshRunnerImages(context.Background(), &dockertest.MockDockerClient{}, mclient,
		&termiotest.Mock{}, "0.8.3"); err == nil {
		t.Fatal("a failed marker write must surface as an error")
	}
}

// TestRefreshMarkerWriteErrorReturnsError pins that a failed marker write is a
// function error and leaves the cache unstamped, so the next run retries.
func TestRefreshMarkerWriteErrorReturnsError(t *testing.T) {
	const slug = "myproj-1mjusbm3wikhb0"
	ref := naming.RunnerImageRef(slug, "opencode")
	configpathstest.WithMockConfigPaths(t)
	// A directory at the marker path makes the atomic rename fail.
	if err := os.MkdirAll(markerPath(), 0o700); err != nil {
		t.Fatal(err)
	}

	mclient := &msbtest.MockImageStore{
		ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
			return []msb.ImageHandle{msbtest.MockImageHandle{Reference_: ref}}, nil
		},
		ImageLoadFn: func(context.Context, string, io.Reader) error { return nil },
	}

	report, err := RefreshRunnerImages(context.Background(), &dockertest.MockDockerClient{}, mclient,
		&termiotest.Mock{}, "0.8.3")
	if err == nil {
		t.Fatal("a failed marker write must surface as an error")
	}
	if diff := cmp.Diff([]string{ref}, report.Reloaded, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("report.Reloaded = %v, want the reloaded ref [%s] (-want +got):\n%s", report.Reloaded, ref, diff)
	}
	if cacheFresh("0.8.3") {
		t.Error("a failed marker write must leave the cache unstamped")
	}
}

// TestEnsureCacheFreshRealClientPath pins that the real-client branch composes
// the refresh through the production factories, short-circuiting on a fresh
// marker before any SDK call.
func TestEnsureCacheFreshRealClientPath(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	pinned := msb.PinnedRuntimeVersion()
	if err := writeCacheMarker(pinned); err != nil {
		t.Fatalf("writeCacheMarker: %v", err)
	}

	previous := msb.Get
	msb.Get = realMsbGetForTest
	t.Cleanup(func() { msb.Get = previous })

	ui := &termiotest.Mock{}
	report, err := EnsureCacheFresh(context.Background(), ui)
	if err != nil {
		t.Fatalf("EnsureCacheFresh: %v", err)
	}
	if len(report.Reloaded)+len(report.Removed)+len(report.Failed) != 0 {
		t.Errorf("a fresh marker on the real-client path must no-op: %+v", report)
	}
}
