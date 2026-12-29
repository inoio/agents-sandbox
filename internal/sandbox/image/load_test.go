package image

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	gocmp "github.com/google/go-cmp/cmp"
	"github.com/moby/moby/client"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestImageRefCandidates(t *testing.T) {
	const slug = "proj-1mjusbm3wikhb0"
	contentID := "9f2c1a7b4d6e0f31"
	contentRef := naming.ContentImageRef(slug, "opencode", contentID)
	dockerTag := naming.DockerImageRef(slug, "opencode")
	nameRef := naming.RunnerImageRef(slug, "opencode")
	identity := naming.ImageIdentity{Slug: slug, Agent: "opencode", ContentID: contentID}

	cases := []struct {
		name string
		info ImageInfo
		want []string
	}{
		{
			"content, name, and legacy refs in preference order",
			ImageInfo{Ref: contentRef, Identity: identity, DockerTag: dockerTag},
			[]string{contentRef, nameRef, dockerTag},
		},
		{
			"the identity supplies the name ref without a Docker tag",
			ImageInfo{Ref: contentRef, Identity: identity},
			[]string{contentRef, nameRef},
		},
		{
			"empty ref is dropped",
			ImageInfo{Ref: "", Identity: identity, DockerTag: dockerTag},
			[]string{nameRef, dockerTag},
		},
		{
			"duplicate refs are deduplicated",
			ImageInfo{Ref: nameRef, Identity: identity, DockerTag: nameRef},
			[]string{nameRef},
		},
		{
			"a foreign docker tag alone contributes no name ref",
			ImageInfo{Ref: "", DockerTag: "docker.io/library/foreign:1"},
			[]string{"docker.io/library/foreign:1"},
		},
	}
	for _, tc := range cases {
		if got := imageRefCandidates(tc.info); !slices.Equal(got, tc.want) {
			t.Errorf("%s: imageRefCandidates() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestEnsureLoadedVerboseReportsUpToDate(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	rTag := runnerTag("test-project", a.Name())
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, _ string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{ID: "sha256:same", Config: dockerConfigWith("", nil)}, nil
		},
	})
	ui := &termiotest.Mock{}
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: "sha256:same"}, nil
		},
	}
	if _, err := EnsureLoaded(
		context.Background(),
		docker.Get(),
		msbClient,
		ImageInfo{DockerTag: rTag, Ref: rTag, Digest: "sha256:same"},
		ui,
	); err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if !verboseContains(ui, "is up to date") {
		t.Errorf("verbose calls = %v, want an up-to-date line", ui.VerboseCalls)
	}
}

func TestEnsureLoadedVerboseReportsNotPresent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageSaveFn: func(_ context.Context, _ []string, _ ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			return io.NopCloser(strings.NewReader("tar-data")), nil
		},
	})
	ui := &termiotest.Mock{}
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return errors.New("not cached") },
	}
	if _, err := EnsureLoaded(context.Background(), docker.Get(), msbClient,
		ImageInfo{DockerTag: "agents-sandbox/runner-p:opencode", Ref: "agents-sandbox/runner-p:opencode"}, ui,
	); err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if !verboseContains(ui, "not present in microsandbox cache") {
		t.Errorf("verbose calls = %v, want a not-present reason", ui.VerboseCalls)
	}
}

func TestEnsureLoadedVerboseReportsStaleCache(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	rTag := runnerTag("test-project", a.Name())
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, _ string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{ID: "sha256:docker-new", Config: dockerConfigWith("", nil)}, nil
		},
		ImageSaveFn: func(_ context.Context, _ []string, _ ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			return io.NopCloser(strings.NewReader("tar-data")), nil
		},
	})
	ui := &termiotest.Mock{}
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: "sha256:msb-old"}, nil
		},
	}
	if _, err := EnsureLoaded(
		context.Background(),
		docker.Get(),
		msbClient,
		ImageInfo{DockerTag: rTag, Ref: rTag, Digest: "sha256:docker-new"},
		ui,
	); err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if !verboseContains(ui, "cached content differs from the Docker image") {
		t.Errorf("verbose calls = %v, want a stale-cache reason", ui.VerboseCalls)
	}
}

// TestEnsureLoadedFailsWhenTheImageTransferFails pins that a failed Docker save
// or microsandbox load is reported, and that a failed save loads nothing.
func TestEnsureLoadedFailsWhenTheImageTransferFails(t *testing.T) {
	for _, tc := range []struct {
		name    string
		saveErr error
		loadErr error
	}{
		{name: "docker save fails", saveErr: errors.New("docker save failed")},
		{name: "microsandbox load fails", loadErr: errors.New("load boom")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			rTag := runnerTag("test-project", agentOpencode(t).Name())
			dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
				ImageSaveFn: func(_ context.Context, _ []string, _ ...client.ImageSaveOption) (client.ImageSaveResult, error) {
					if tc.saveErr != nil {
						return nil, tc.saveErr
					}
					return io.NopCloser(strings.NewReader("tar")), nil
				},
			})
			msbClient := &msbtest.MockMsbClient{
				ImageGetFn: func(_ context.Context, _ string) error { return errors.New("not cached") },
				ImageLoadFn: func(_ context.Context, _ string, _ io.Reader) error {
					return tc.loadErr
				},
			}
			info := ImageInfo{DockerTag: rTag, Ref: rTag, Digest: "sha256:new"}
			_, err := EnsureLoaded(context.Background(), docker.Get(), msbClient, info, &termiotest.Mock{})
			if want := cmp.Or(tc.saveErr, tc.loadErr); !errors.Is(err, want) {
				t.Errorf("EnsureLoaded error = %v, want it to wrap %v", err, want)
			}
			if tc.saveErr != nil && len(msbClient.LoadedImages) != 0 {
				t.Errorf("expected no load on save failure, got %d", len(msbClient.LoadedImages))
			}
		})
	}
}

// TestEnsureLoadedExportsTheInspectedImageID pins that the Docker export names
// the image id the caller inspected, not the mutable tag: a concurrent rebuild
// that retags the image between the inspect and the save must not load content
// the recorded digest does not name. A missing digest falls back to the tag (the
// only handle left), and an ImageInfo naming neither exports nothing.
func TestEnsureLoadedExportsTheInspectedImageID(t *testing.T) {
	cases := []struct {
		name    string
		info    ImageInfo
		wantRef string
	}{
		{
			name:    "digest is preferred over the mutable tag",
			info:    ImageInfo{DockerTag: "repo:tag", Ref: "repo:tag", Digest: "sha256:new"},
			wantRef: "sha256:new",
		},
		{
			name:    "tag is the fallback without a digest",
			info:    ImageInfo{DockerTag: "repo:tag", Ref: "repo:tag"},
			wantRef: "repo:tag",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			var saved []string
			dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
				ImageSaveFn: func(
					_ context.Context, refs []string, _ ...client.ImageSaveOption,
				) (client.ImageSaveResult, error) {
					saved = slices.Clone(refs)
					return io.NopCloser(strings.NewReader("tar")), nil
				},
			})
			msbClient := &msbtest.MockMsbClient{
				ImageGetFn: func(context.Context, string) error { return errors.New("not cached") },
			}

			if _, err := EnsureLoaded(
				context.Background(), docker.Get(), msbClient, tc.info, &termiotest.Mock{},
			); err != nil {
				t.Fatalf("EnsureLoaded: %v", err)
			}
			if diff := gocmp.Diff([]string{tc.wantRef}, saved); diff != "" {
				t.Errorf("ImageSave refs = %v, want %v (-want +got):\n%s", saved, []string{tc.wantRef}, diff)
			}
		})
	}
}

// TestEnsureLoadedRefusesAnImageWithNoExportableReference pins that an ImageInfo
// naming neither an image id nor a tag fails before any Docker save, rather than
// exporting an empty reference.
func TestEnsureLoadedRefusesAnImageWithNoExportableReference(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	saved := false
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageSaveFn: func(
			context.Context, []string, ...client.ImageSaveOption,
		) (client.ImageSaveResult, error) {
			saved = true
			return io.NopCloser(strings.NewReader("tar")), nil
		},
	})
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(context.Context, string) error { return errors.New("not cached") },
	}

	_, err := EnsureLoaded(
		context.Background(), docker.Get(), msbClient, ImageInfo{Ref: "some-ref"}, &termiotest.Mock{},
	)
	if !errors.Is(err, errNoImageToExport) {
		t.Errorf("EnsureLoaded error = %v, want it to wrap %v", err, errNoImageToExport)
	}
	if saved {
		t.Error("EnsureLoaded saved an image despite having no exportable reference")
	}
}

// TestEnsureLoadedDecision pins the load decision table: the content digest is
// authoritative, and a cached image that records no digest is unknown content
// that must be reloaded. The dockerfile-id label is never trusted as a
// substitute for the digest, and host Docker is never inspected.
func TestEnsureLoadedDecision(t *testing.T) {
	cases := []struct {
		name          string
		cached        bool
		msbDigest     string
		msbLabels     map[string]string
		info          ImageInfo
		wantLoadCount int
	}{
		{
			name:          "not cached loads",
			cached:        false,
			info:          ImageInfo{DockerTag: "ref", Ref: "ref", Digest: "sha256:new"},
			wantLoadCount: 1,
		},
		{
			name:          "equal digest skips",
			cached:        true,
			msbDigest:     "sha256:new",
			info:          ImageInfo{DockerTag: "ref", Ref: "ref", Digest: "sha256:new"},
			wantLoadCount: 0,
		},
		{
			name:          "different digest loads",
			cached:        true,
			msbDigest:     "sha256:old",
			info:          ImageInfo{DockerTag: "ref", Ref: "ref", Digest: "sha256:new"},
			wantLoadCount: 1,
		},
		{
			name:          "no digest must reload even when the label matches",
			cached:        true,
			msbLabels:     map[string]string{dockerfileIDLabelKey: "abc"},
			info:          ImageInfo{DockerTag: "ref", Ref: "ref", Digest: "sha256:new", DockerfileID: "abc"},
			wantLoadCount: 1,
		},
		{
			name:          "no digest, different label loads",
			cached:        true,
			msbLabels:     map[string]string{dockerfileIDLabelKey: "old"},
			info:          ImageInfo{DockerTag: "ref", Ref: "ref", Digest: "sha256:new", DockerfileID: "abc"},
			wantLoadCount: 1,
		},
		{
			name:          "different digest with equal label loads",
			cached:        true,
			msbDigest:     "sha256:old",
			msbLabels:     map[string]string{dockerfileIDLabelKey: "abc"},
			info:          ImageInfo{DockerTag: "ref", Ref: "ref", Digest: "sha256:new", DockerfileID: "abc"},
			wantLoadCount: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			hostInspected := false
			dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
				ImageInspectFn: func(
					_ context.Context, _ string, _ ...client.ImageInspectOption,
				) (client.ImageInspectResult, error) {
					hostInspected = true
					return client.ImageInspectResult{}, nil
				},
				ImageSaveFn: func(
					_ context.Context, _ []string, _ ...client.ImageSaveOption,
				) (client.ImageSaveResult, error) {
					return io.NopCloser(strings.NewReader("tar-data")), nil
				},
			})
			msbClient := &msbtest.MockMsbClient{
				ImageGetFn: func(_ context.Context, _ string) error {
					if tc.cached {
						return nil
					}
					return errors.New("not cached")
				},
				ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
					return &msb.ImageConfig{Digest: tc.msbDigest, Labels: tc.msbLabels}, nil
				},
			}
			if _, err := EnsureLoaded(
				context.Background(),
				docker.Get(),
				msbClient,
				tc.info,
				&termiotest.Mock{},
			); err != nil {
				t.Fatalf("EnsureLoaded: %v", err)
			}
			if hostInspected {
				t.Error("EnsureLoaded must decide from the microsandbox cache alone, never inspecting host Docker")
			}
			if len(msbClient.LoadedImages) != tc.wantLoadCount {
				t.Errorf(
					"load count = %d, want %d (%v)",
					len(msbClient.LoadedImages), tc.wantLoadCount, msbClient.LoadedImages,
				)
			}
		})
	}
}

func TestEnsureLoadedReloadsStaleContentUnderSameRef(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	rTag := runnerTag("test-project", a.Name())
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageSaveFn: func(_ context.Context, refs []string, _ ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			if len(refs) != 1 || refs[0] != "sha256:docker-new" {
				t.Errorf("ImageSave refs = %v, want the inspected image id %q", refs, "sha256:docker-new")
			}
			return io.NopCloser(strings.NewReader("tar-data")), nil
		},
	})
	removeCalled := false
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: "sha256:msb-old"}, nil
		},
		ImageRemoveFn: func(_ context.Context, _ string, _ bool) error {
			removeCalled = true
			return errors.New("database error: FOREIGN KEY constraint failed")
		},
	}
	ui := &termiotest.Mock{}
	info := ImageInfo{DockerTag: rTag, Ref: rTag, Digest: "sha256:docker-new", DockerfileID: "abc"}
	if _, err := EnsureLoaded(context.Background(), docker.Get(), msbClient, info, ui); err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if removeCalled {
		t.Error("expected the stale cached image to be refreshed without removal")
	}
	if len(msbClient.LoadedImages) != 1 || msbClient.LoadedImages[0] != rTag {
		t.Errorf("LoadedImages = %v, want a reload of %q", msbClient.LoadedImages, rTag)
	}
}

func TestEnsureLoadedSkipsWhenCachedContentMatches(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	removed := false
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: "sha256:same"}, nil
		},
		ImageRemoveFn: func(_ context.Context, _ string, _ bool) error { removed = true; return nil },
	}
	info := ImageInfo{DockerTag: "ref", Ref: "ref", Digest: "sha256:same"}
	if _, err := EnsureLoaded(context.Background(), docker.Get(), msbClient, info, &termiotest.Mock{}); err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if removed {
		t.Error("expected the matching cached image not to be removed")
	}
	if len(msbClient.LoadedImages) != 0 {
		t.Errorf("expected no reload when content matches, got %v", msbClient.LoadedImages)
	}
}

// TestEnsureLoadedReloadsLegacyImageWithoutDigest pins the cost of treating a
// missing digest as unknown content: a legacy cached image whose dockerfile-id
// label matches is still reloaded, so the fallback can never let a label match
// stand in for a content comparison. The load records a digest, so the reload
// happens at most once.
func TestEnsureLoadedReloadsLegacyImageWithoutDigest(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageSaveFn: func(_ context.Context, _ []string, _ ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			return io.NopCloser(strings.NewReader("tar-data")), nil
		},
	})
	labels := map[string]string{dockerfileIDLabelKey: "abc123"}
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: "", Labels: labels}, nil
		},
	}
	info := ImageInfo{DockerTag: "ref", Ref: "ref", Digest: "sha256:new", DockerfileID: "abc123"}
	if _, err := EnsureLoaded(context.Background(), docker.Get(), msbClient, info, &termiotest.Mock{}); err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if len(msbClient.LoadedImages) != 1 {
		t.Errorf("expected a reload when the cached image records no digest, got %v", msbClient.LoadedImages)
	}
}

func TestEnsureLoadedLoadsWhenNotCached(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageSaveFn: func(_ context.Context, refs []string, _ ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			if len(refs) != 1 || refs[0] != "sha256:new" {
				t.Errorf("ImageSave refs = %v, want the inspected image id %q", refs, "sha256:new")
			}
			return io.NopCloser(strings.NewReader("tar-data")), nil
		},
	})

	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return errors.New("not cached") },
	}
	if _, err := EnsureLoaded(context.Background(), docker.Get(), msbClient,
		ImageInfo{
			DockerTag: "agents-sandbox/runner-test-project:abc",
			Ref:       "agents-sandbox/runner-test-project:abc",
			Digest:    "sha256:new",
		},
		&termiotest.Mock{},
	); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(msbClient.LoadedImages) != 1 {
		t.Fatalf("expected 1 image load, got %d", len(msbClient.LoadedImages))
	}
	if msbClient.LoadedImages[0] != "agents-sandbox/runner-test-project:abc" {
		t.Errorf(
			"loaded image ref = %q, want %q",
			msbClient.LoadedImages[0],
			"agents-sandbox/runner-test-project:abc",
		)
	}
}

// TestEnsureLoadedReusesContentRef pins the primary reuse path: when the cache
// already holds the content under the content reference, nothing is reimported.
func TestEnsureLoadedReusesContentRef(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	contentRef := naming.ContentImageRef("test-project", "opencode", "9f2c1a7b4d6e0f31")
	dockerTag := naming.DockerImageRef("test-project", "opencode")
	dockertest.WithNoopDockerMock(t)
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			if ref == contentRef {
				return nil
			}
			return errors.New("not cached")
		},
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: "sha256:same"}, nil
		},
	}

	info, err := EnsureLoaded(context.Background(), docker.Get(), msbClient,
		ImageInfo{DockerTag: dockerTag, Ref: contentRef, Identity: testContentIdentity(), Digest: "sha256:same"},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if len(msbClient.LoadedImages) != 0 {
		t.Errorf("expected no load when the content ref matches, got %v", msbClient.LoadedImages)
	}
	if info.Ref != contentRef {
		t.Errorf("info.Ref = %q, want the reused content ref %q", info.Ref, contentRef)
	}
}

// TestEnsureLoadedTrustsContentRefRegardlessOfReportedDigest pins the fix for the
// redundant reload observed on a KVM guest: microsandbox records its own config
// digest for a loaded image, which does not equal the Docker image ID the
// launcher compares against in practice. A cache hit on the content-addressed
// reference already proves the content (its content id is the Docker image ID),
// so it must be reused without a digest comparison. Otherwise every run
// reimports the multi-GB runner image — twice per run, the home-volume prefill
// and the project VM — which no readiness budget on a nested-virt guest
// absorbs.
func TestEnsureLoadedTrustsContentRefRegardlessOfReportedDigest(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	contentRef := naming.ContentImageRef("test-project", "opencode", "9f2c1a7b4d6e0f31")
	dockertest.WithNoopDockerMock(t)
	inspected := false
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			if ref == contentRef {
				return nil
			}
			return errors.New("not cached")
		},
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			inspected = true
			return &msb.ImageConfig{Digest: "sha256:a-different-digest"}, nil
		},
	}

	info, err := EnsureLoaded(context.Background(), docker.Get(), msbClient,
		ImageInfo{
			DockerTag: naming.DockerImageRef("test-project", "opencode"),
			Ref:       contentRef,
			Identity:  testContentIdentity(),
			Digest:    "sha256:0b09f28064f8dfda7145d47f33a7d3e680d731f6a97dd213a31558cae209e131",
		},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if len(msbClient.LoadedImages) != 0 {
		t.Errorf("expected no load when the content ref is cached, got %v", msbClient.LoadedImages)
	}
	if inspected {
		t.Error("a cached content ref needs no digest comparison")
	}
	if info.Ref != contentRef {
		t.Errorf("info.Ref = %q, want the reused content ref %q", info.Ref, contentRef)
	}
}

// TestEnsureLoadedReusesNameRefForMigration pins that a 0.6.0 install, which
// cached the image under the prefix-free name reference, keeps its cache: the
// name ref is derived from the image's structured identity and reused when its
// content matches.
func TestEnsureLoadedReusesNameRefForMigration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	contentRef := naming.ContentImageRef("test-project", "opencode", "9f2c1a7b4d6e0f31")
	nameRef := naming.RunnerImageRef("test-project", "opencode")
	dockerTag := naming.DockerImageRef("test-project", "opencode")
	dockertest.WithNoopDockerMock(t)
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			if ref == nameRef {
				return nil
			}
			return errors.New("not cached")
		},
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: "sha256:same"}, nil
		},
	}

	info, err := EnsureLoaded(context.Background(), docker.Get(), msbClient,
		ImageInfo{DockerTag: dockerTag, Ref: contentRef, Identity: testContentIdentity(), Digest: "sha256:same"},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if len(msbClient.LoadedImages) != 0 {
		t.Errorf("expected no load when the name ref matches, got %v", msbClient.LoadedImages)
	}
	if info.Ref != nameRef {
		t.Errorf("info.Ref = %q, want the reused name ref %q", info.Ref, nameRef)
	}
}

// TestEnsureLoadedReusesNameRefFromIdentity pins that the name-ref candidate
// comes from the image's structured identity rather than from parsing the
// Docker tag: an info that names its (slug, agent, contentID) reuses the
// cached name reference even when no Docker tag accompanies it.
func TestEnsureLoadedReusesNameRefFromIdentity(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	contentRef := naming.ContentImageRef("test-project", "opencode", "9f2c1a7b4d6e0f31")
	nameRef := naming.RunnerImageRef("test-project", "opencode")
	dockertest.WithNoopDockerMock(t)
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			if ref == nameRef {
				return nil
			}
			return errors.New("not cached")
		},
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: "sha256:same"}, nil
		},
	}

	info, err := EnsureLoaded(context.Background(), docker.Get(), msbClient,
		ImageInfo{Ref: contentRef, Identity: testContentIdentity(), Digest: "sha256:same"},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if len(msbClient.LoadedImages) != 0 {
		t.Errorf("expected no load when the identity's name ref matches, got %v", msbClient.LoadedImages)
	}
	if info.Ref != nameRef {
		t.Errorf("info.Ref = %q, want the reused name ref %q", info.Ref, nameRef)
	}
}

// TestEnsureLoadedReusesLegacyPrefixedRefForMigration pins that a pre-0.6
// install, which cached the image under the prefixed Docker tag, keeps its
// cache: the Docker-tag candidate is reused when its content matches.
func TestEnsureLoadedReusesLegacyPrefixedRefForMigration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	contentRef := naming.ContentImageRef("test-project", "opencode", "9f2c1a7b4d6e0f31")
	dockerTag := naming.DockerImageRef("test-project", "opencode")
	dockertest.WithNoopDockerMock(t)
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			if ref == dockerTag {
				return nil
			}
			return errors.New("not cached")
		},
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: "sha256:same"}, nil
		},
	}

	info, err := EnsureLoaded(context.Background(), docker.Get(), msbClient,
		ImageInfo{DockerTag: dockerTag, Ref: contentRef, Identity: testContentIdentity(), Digest: "sha256:same"},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if len(msbClient.LoadedImages) != 0 {
		t.Errorf("expected no load when the prefixed ref matches, got %v", msbClient.LoadedImages)
	}
	if info.Ref != dockerTag {
		t.Errorf("info.Ref = %q, want the reused prefixed ref %q", info.Ref, dockerTag)
	}
}

// TestEnsureLoadedLoadsUnderContentRefWhenNoCandidateMatches pins the fresh-load
// path: with no candidate cached, the Docker image is loaded under the content
// reference.
func TestEnsureLoadedLoadsUnderContentRefWhenNoCandidateMatches(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	contentRef := naming.ContentImageRef("test-project", "opencode", "9f2c1a7b4d6e0f31")
	dockerTag := naming.DockerImageRef("test-project", "opencode")
	var savedRefs []string
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageSaveFn: func(_ context.Context, refs []string, _ ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			savedRefs = refs
			return io.NopCloser(strings.NewReader("tar")), nil
		},
	})
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return errors.New("not cached") },
	}
	ui := &termiotest.Mock{}

	info, err := EnsureLoaded(context.Background(), docker.Get(), msbClient,
		ImageInfo{DockerTag: dockerTag, Ref: contentRef, Identity: testContentIdentity(), Digest: "sha256:new"},
		ui,
	)
	if err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if len(savedRefs) != 1 || savedRefs[0] != "sha256:new" {
		t.Errorf("ImageSave refs = %v, want the inspected image id %q", savedRefs, "sha256:new")
	}
	if len(msbClient.LoadedImages) != 1 || msbClient.LoadedImages[0] != contentRef {
		t.Errorf("LoadedImages = %v, want the content ref %q", msbClient.LoadedImages, contentRef)
	}
	if info.Ref != contentRef {
		t.Errorf("info.Ref = %q, want %q", info.Ref, contentRef)
	}
}

// TestEnsureLoadedLoadsUnderContentRefWhenContentDiffers pins that a cached
// candidate holding stale content is not reused: the image loads under the
// content ref, and the load reason reports the content mismatch.
func TestEnsureLoadedLoadsUnderContentRefWhenContentDiffers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	contentRef := naming.ContentImageRef("test-project", "opencode", "9f2c1a7b4d6e0f31")
	dockerTag := naming.DockerImageRef("test-project", "opencode")
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageSaveFn: func(_ context.Context, _ []string, _ ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			return io.NopCloser(strings.NewReader("tar")), nil
		},
	})
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			if ref == dockerTag {
				return nil
			}
			return errors.New("not cached")
		},
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: "sha256:old"}, nil
		},
	}
	ui := &termiotest.Mock{}

	info, err := EnsureLoaded(context.Background(), docker.Get(), msbClient,
		ImageInfo{DockerTag: dockerTag, Ref: contentRef, Identity: testContentIdentity(), Digest: "sha256:new"},
		ui,
	)
	if err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if len(msbClient.LoadedImages) != 1 || msbClient.LoadedImages[0] != contentRef {
		t.Errorf("LoadedImages = %v, want the content ref %q", msbClient.LoadedImages, contentRef)
	}
	if info.Ref != contentRef {
		t.Errorf("info.Ref = %q, want %q", info.Ref, contentRef)
	}
}

// TestEnsureLoadedFallsBackToDockerTagWhenRefEmpty pins the legacy-only
// resolution: an ImageInfo built before the ref was resolved carries only the
// Docker tag, so loading falls back to it as the microsandbox reference.
func TestEnsureLoadedFallsBackToDockerTagWhenRefEmpty(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	legacyRef := naming.DockerImageRef("test-project", "opencode")
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageSaveFn: func(
			_ context.Context, _ []string, _ ...client.ImageSaveOption,
		) (client.ImageSaveResult, error) {
			return io.NopCloser(strings.NewReader("tar")), nil
		},
	})
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return errors.New("not cached") },
	}

	info, err := EnsureLoaded(context.Background(), docker.Get(), msbClient,
		ImageInfo{DockerTag: legacyRef, Ref: "", Digest: "sha256:new"},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if info.Ref != legacyRef {
		t.Errorf("info.Ref = %q, want the Docker tag %q", info.Ref, legacyRef)
	}
	if len(msbClient.LoadedImages) != 1 || msbClient.LoadedImages[0] != legacyRef {
		t.Errorf("LoadedImages = %v, want [%s]", msbClient.LoadedImages, legacyRef)
	}
}

// TestEnsureLoadedReusesLegacyRefWhenContentMatches pins the no-reimport rule:
// when a pre-change install already cached the image under the legacy reference
// with the same content, that reference is reused instead of loading a second
// copy under the prefix-free reference.
func TestEnsureLoadedReusesLegacyRefWhenContentMatches(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	newRef := naming.RunnerImageRef("test-project", "opencode")
	legacyRef := naming.DockerImageRef("test-project", "opencode")
	dockertest.WithNoopDockerMock(t)
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			if ref == legacyRef {
				return nil
			}
			return errors.New("not cached")
		},
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: "sha256:same"}, nil
		},
	}

	info, err := EnsureLoaded(context.Background(), docker.Get(), msbClient,
		ImageInfo{DockerTag: legacyRef, Ref: newRef, Digest: "sha256:same"},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if len(msbClient.LoadedImages) != 0 {
		t.Errorf("expected no load when the legacy ref matches, got %v", msbClient.LoadedImages)
	}
	if info.Ref != legacyRef {
		t.Errorf("info.Ref = %q, want the reused legacy ref %q", info.Ref, legacyRef)
	}
}

// TestEnsureLoadedLoadsUnderNewRefWhenLegacyAbsent pins that a fresh install
// loads the image under the prefix-free reference.
func TestEnsureLoadedLoadsUnderNewRefWhenLegacyAbsent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	newRef := naming.RunnerImageRef("test-project", "opencode")
	legacyRef := naming.DockerImageRef("test-project", "opencode")
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageSaveFn: func(
			_ context.Context, _ []string, _ ...client.ImageSaveOption,
		) (client.ImageSaveResult, error) {
			return io.NopCloser(strings.NewReader("tar")), nil
		},
	})
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return errors.New("not cached") },
	}

	info, err := EnsureLoaded(context.Background(), docker.Get(), msbClient,
		ImageInfo{DockerTag: legacyRef, Ref: newRef, Digest: "sha256:new"},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if len(msbClient.LoadedImages) != 1 || msbClient.LoadedImages[0] != newRef {
		t.Errorf("LoadedImages = %v, want [%s]", msbClient.LoadedImages, newRef)
	}
	if info.Ref != newRef {
		t.Errorf("info.Ref = %q, want %q", info.Ref, newRef)
	}
}

// TestEnsureLoadedLoadsUnderNewRefWhenLegacyContentDiffers pins that a legacy
// reference holding stale content is not reused: the current Docker image is
// loaded under the prefix-free reference instead.
func TestEnsureLoadedLoadsUnderNewRefWhenLegacyContentDiffers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	newRef := naming.RunnerImageRef("test-project", "opencode")
	legacyRef := naming.DockerImageRef("test-project", "opencode")
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageSaveFn: func(
			_ context.Context, _ []string, _ ...client.ImageSaveOption,
		) (client.ImageSaveResult, error) {
			return io.NopCloser(strings.NewReader("tar")), nil
		},
	})
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			if ref == legacyRef {
				return nil
			}
			return errors.New("not cached")
		},
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: "sha256:old"}, nil
		},
	}

	info, err := EnsureLoaded(context.Background(), docker.Get(), msbClient,
		ImageInfo{DockerTag: legacyRef, Ref: newRef, Digest: "sha256:new"},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("EnsureLoaded: %v", err)
	}
	if len(msbClient.LoadedImages) != 1 || msbClient.LoadedImages[0] != newRef {
		t.Errorf("LoadedImages = %v, want [%s]", msbClient.LoadedImages, newRef)
	}
	if info.Ref != newRef {
		t.Errorf("info.Ref = %q, want %q", info.Ref, newRef)
	}
}

// TestCachedImageMatches pins the content-identity contract: only a cached
// digest equal to the Docker image ID counts as a match. A cached image that
// records no digest is unknown content and must reload — the dockerfile-id
// label is a source signature that can match while the bytes differ, so it is
// never trusted. An image the cache cannot inspect never matches either.
func TestCachedImageMatchesOnlyAnEqualDigest(t *testing.T) {
	cases := []struct {
		name      string
		msbDigest string
		msbLabels map[string]string
		msbNil    bool
		msbErr    error
		info      ImageInfo
		want      bool
	}{
		{
			name:      "equal digest matches",
			msbDigest: "sha256:same",
			info:      ImageInfo{DockerTag: "ref", Ref: "ref", Digest: "sha256:same"},
			want:      true,
		},
		{
			name:      "different digest never matches, even with equal label",
			msbDigest: "sha256:old",
			msbLabels: map[string]string{dockerfileIDLabelKey: "abc"},
			info:      ImageInfo{DockerTag: "ref", Ref: "ref", Digest: "sha256:new", DockerfileID: "abc"},
			want:      false,
		},
		{
			name:      "missing digest never matches, even with equal label",
			msbLabels: map[string]string{dockerfileIDLabelKey: "abc123"},
			info:      ImageInfo{DockerTag: "ref", Ref: "ref", Digest: "sha256:new", DockerfileID: "abc123"},
			want:      false,
		},
		{
			name:      "missing digest and no labels never matches",
			msbLabels: map[string]string{},
			info:      ImageInfo{DockerTag: "ref", Ref: "ref", Digest: "sha256:new"},
			want:      false,
		},
		{
			name:      "cached digest with no requested digest never matches",
			msbDigest: "sha256:same",
			info:      ImageInfo{DockerTag: "ref", Ref: "ref"},
			want:      false,
		},
		{
			name: "no cached digest and no requested digest never matches",
			info: ImageInfo{DockerTag: "ref", Ref: "ref"},
			want: false,
		},
		{
			name:   "failed inspect never matches",
			msbErr: errors.New("msb inspect boom"),
			info:   ImageInfo{DockerTag: "ref", Ref: "ref", Digest: "sha256:x"},
			want:   false,
		},
		{
			name:   "nil inspect result never matches",
			msbNil: true,
			info:   ImageInfo{DockerTag: "ref", Ref: "ref", Digest: "sha256:new"},
			want:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msbClient := &msbtest.MockMsbClient{
				ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
					if tc.msbErr != nil {
						return nil, tc.msbErr
					}
					if tc.msbNil {
						return nil, nil //nolint:nilnil // the seam can return a nil config with no error
					}
					return &msb.ImageConfig{Digest: tc.msbDigest, Labels: tc.msbLabels}, nil
				},
			}
			if got := cachedImageMatches(context.Background(), msbClient, tc.info.Ref, tc.info); got != tc.want {
				t.Errorf("cachedImageMatches() = %v, want %v", got, tc.want)
			}
		})
	}
}

// testContentIdentity is the structured identity of the image the reuse tests
// describe: project "test-project", agent opencode, content id 9f2c1a7b4d6e0f31.
func testContentIdentity() naming.ImageIdentity {
	return naming.ImageIdentity{Slug: "test-project", Agent: "opencode", ContentID: "9f2c1a7b4d6e0f31"}
}

func TestAcquireImageLoadLockRequiresCompleteIdentity(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	root := configpaths.Get().UserStateDir()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("mkdir state root: %v", err)
	}
	// Block any real lock acquisition: an incomplete identity must never try.
	if err := os.WriteFile(filepath.Join(root, "locks"), []byte("blocker"), 0o600); err != nil {
		t.Fatalf("write locks blocker: %v", err)
	}

	for _, identity := range []naming.ImageIdentity{
		{Slug: "", Agent: "opencode"},
		{Slug: "proj", Agent: ""},
		{Slug: "", Agent: ""},
	} {
		release, err := acquireImageLoadLock(context.Background(), ImageInfo{Identity: identity})
		if err != nil {
			t.Errorf("acquireImageLoadLock(%+v) error = %v, want no-op", identity, err)
		}
		if release == nil {
			t.Errorf("acquireImageLoadLock(%+v) release = nil, want no-op release", identity)
			continue
		}
		release()
	}

	if _, err := acquireImageLoadLock(context.Background(), ImageInfo{Identity: naming.ImageIdentity{
		Slug: "proj", Agent: "opencode",
	}}); err == nil {
		t.Error("acquireImageLoadLock(complete identity) error = nil, want lock failure")
	}
}

func TestEnsureLoadedLockErrorWrapsCause(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	root := configpaths.Get().UserStateDir()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("mkdir state root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "locks"), []byte("blocker"), 0o600); err != nil {
		t.Fatalf("write locks blocker: %v", err)
	}
	dockertest.WithNoopDockerMock(t)
	info := ImageInfo{
		Identity:  naming.ImageIdentity{Slug: "proj", Agent: "opencode"},
		DockerTag: "runner:tag",
		Ref:       "proj:opencode.latest",
	}
	_, err := EnsureLoaded(context.Background(), docker.Get(), &msbtest.MockMsbClient{}, info, &termiotest.Mock{})
	if err == nil || !strings.Contains(err.Error(), "acquire image build lock") {
		t.Fatalf("EnsureLoaded error = %v, want lock acquisition error", err)
	}
	if !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("EnsureLoaded error = %v, want ENOTDIR cause preserved", err)
	}
}

func TestEnsureLoadedHonorsContextCancellationWhileWaitingForLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	info := ImageInfo{
		Identity:  naming.ImageIdentity{Slug: "proj", Agent: "opencode"},
		DockerTag: "runner:tag",
		Ref:       "proj:opencode.latest",
	}
	lockDir := state.ProjectVMLockDir(state.Key{Slug: "proj", Agent: "opencode"})
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	holder, err := os.OpenFile(
		filepath.Join(lockDir, state.ImageBuildLockName), os.O_CREATE|os.O_RDWR, 0o600,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := hostlock.Exclusive(holder); err != nil {
		_ = holder.Close()
		t.Fatalf("hold raw flock: %v", err)
	}
	defer func() { _ = holder.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err = EnsureLoaded(ctx, docker.Get(), &msbtest.MockMsbClient{}, info, &termiotest.Mock{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("EnsureLoaded(cancelled lock wait) error = %v, want DeadlineExceeded", err)
	}
}

// minimalLoadUI implements only logging and spinner roles, proving EnsureLoaded
// takes LoadUI rather than the full termio.UI.
type minimalLoadUI struct{}

func (minimalLoadUI) Info(string)                            {}
func (minimalLoadUI) Infof(string, ...any)                   {}
func (minimalLoadUI) Warn(string)                            {}
func (minimalLoadUI) Warnf(string, ...any)                   {}
func (minimalLoadUI) Error(string, error)                    {}
func (minimalLoadUI) Errorf(string, ...any)                  {}
func (minimalLoadUI) Verbose(string)                         {}
func (minimalLoadUI) Verbosef(string, ...any)                {}
func (minimalLoadUI) Spinner(string) termio.Spinner          { return nil }
func (minimalLoadUI) Spinnerf(string, ...any) termio.Spinner { return nil }

func TestEnsureLoadedSignatureStaysNarrow(t *testing.T) {
	assertAssignable[LoadUI](minimalLoadUI{})
	assertAssignable[func(context.Context, docker.Client, msb.ImageStore, ImageInfo, LoadUI) (ImageInfo, error)](
		EnsureLoaded,
	)
}
