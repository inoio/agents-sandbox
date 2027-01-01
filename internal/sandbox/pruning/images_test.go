package pruning

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	cmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	imagetypes "github.com/moby/moby/api/types/image"
	mobyclient "github.com/moby/moby/client"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// keepImageFor asks keepImage about a handle's reference the way PruneImages
// does: parsing the listed reference once and passing the artifact in.
func keepImageFor(
	handle msb.ImageHandle,
	pruneState PruneState,
	keptImageRefs map[string]struct{},
) bool {
	return keepImage(handle, naming.ParseImageTag(handle.Reference()), pruneState, keptImageRefs)
}

func TestPruneImages(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	now := time.Now()
	old := time.Now().Add(-15 * 24 * time.Hour)
	older := time.Now().Add(-30 * 24 * time.Hour)

	img := func(ref string, createdAt time.Time) msb.ImageHandle {
		return &msbtest.MockImageHandle{Reference_: ref, CreatedAt_: createdAt}
	}
	live := func(slug string) PruneState {
		return PruneState{
			Age:    30 * 24 * time.Hour,
			ToKeep: map[state.Key]msb.SandboxHandle{{Slug: slug, Agent: "opencode"}: &msbtest.MockSandboxHandle{}},
		}
	}

	t.Run("prunes VM-less slug and older surplus of a kept slug", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		client := &msbtest.MockMsbClient{
			Images: []msb.ImageHandle{
				img("agents-sandbox/runner-orphan-1mjusbm3wikhb0:digest1", old),
				img("agents-sandbox/runner-active-1mjusbm3wikhb0:opencode-latest", old),
				img("agents-sandbox/runner-active-1mjusbm3wikhb0:digestOld", older),
			},
		}
		msbtest.WithMsbMock(t, client)
		dockertest.WithNoopDockerMock(t)
		ps := live("active-1mjusbm3wikhb0")
		ps.ToPrune = map[state.Key]msb.SandboxHandle{
			{Slug: "orphan-1mjusbm3wikhb0", Agent: ""}: &msbtest.MockSandboxHandle{},
		}
		ui := &termiotest.Mock{}
		r, err := PruneImages(context.Background(), docker.Get(), ps, false, ui)
		if err != nil {
			t.Fatalf("PruneImages: %v", err)
		}
		if r.MSBImagesPruned != 2 {
			t.Errorf("MSBImagesPruned = %d, want 2 (orphan digest1 + active digestOld)", r.MSBImagesPruned)
		}
		if len(client.RemovedImages) != 2 {
			t.Fatalf("RemovedImages = %v, want 2", client.RemovedImages)
		}
	})

	t.Run("reclaims all images of a VM-less slug", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		client := &msbtest.MockMsbClient{
			Images: []msb.ImageHandle{
				img("agents-sandbox/runner-orphan-1mjusbm3wikhb0:digest1", old),
			},
		}
		msbtest.WithMsbMock(t, client)
		dockertest.WithNoopDockerMock(t)
		ps := PruneState{
			ToPrune: map[state.Key]msb.SandboxHandle{
				{Slug: "orphan-1mjusbm3wikhb0", Agent: ""}: &msbtest.MockSandboxHandle{},
			},
		}
		ui := &termiotest.Mock{}
		r, err := PruneImages(context.Background(), docker.Get(), ps, true, ui)
		if err != nil {
			t.Fatalf("PruneImages: %v", err)
		}
		if r.MSBImagesPruned != 1 {
			t.Errorf("MSBImagesPruned = %d, want 1", r.MSBImagesPruned)
		}
		if len(client.RemovedImages) != 0 {
			t.Errorf("dry run removed images: %v", client.RemovedImages)
		}
	})

	t.Run("keeps per-agent latest tags of a live slug, prunes surplus", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		client := &msbtest.MockMsbClient{
			Images: []msb.ImageHandle{
				img("agents-sandbox/runner-active-1mjusbm3wikhb0:opencode-latest", old),
				img("agents-sandbox/runner-active-1mjusbm3wikhb0:pi-latest", now),
				img("agents-sandbox/runner-active-1mjusbm3wikhb0:digestOld", older),
			},
		}
		msbtest.WithMsbMock(t, client)
		dockertest.WithNoopDockerMock(t)
		ui := &termiotest.Mock{}
		ps := PruneState{Age: 30 * 24 * time.Hour, ToKeep: map[state.Key]msb.SandboxHandle{
			{Slug: "active-1mjusbm3wikhb0", Agent: "opencode"}: &msbtest.MockSandboxHandle{
				Image_: "agents-sandbox/runner-active-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31",
			},
			{Slug: "active-1mjusbm3wikhb0", Agent: "pi"}: &msbtest.MockSandboxHandle{
				Image_: "agents-sandbox/runner-active-1mjusbm3wikhb0:pi.1122334455667788",
			},
		}}
		r, err := PruneImages(context.Background(), docker.Get(), ps, false, ui)
		if err != nil {
			t.Fatalf("PruneImages: %v", err)
		}
		if r.MSBImagesPruned != 1 {
			t.Errorf("MSBImagesPruned = %d, want 1 (only digestOld)", r.MSBImagesPruned)
		}
		if len(client.RemovedImages) != 1 ||
			client.RemovedImages[0].Ref != "agents-sandbox/runner-active-1mjusbm3wikhb0:digestOld" {
			t.Errorf("RemovedImages = %v, want only digestOld", client.RemovedImages)
		}
	})

	t.Run("reclaims images of a slug that has neither VM nor state", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		client := &msbtest.MockMsbClient{
			Images: []msb.ImageHandle{
				img("agents-sandbox/runner-unknown-1mjusbm3wikhb0:digest1", old),
				img("agents-sandbox/runner-unknown-1mjusbm3wikhb0:digest2", old),
			},
		}
		msbtest.WithMsbMock(t, client)
		dockertest.WithNoopDockerMock(t)
		ui := &termiotest.Mock{}
		r, err := PruneImages(context.Background(), docker.Get(), PruneState{}, false, ui)
		if err != nil {
			t.Fatalf("PruneImages: %v", err)
		}
		if r.MSBImagesPruned != 2 {
			t.Errorf("MSBImagesPruned = %d, want 2 (VM-less slug has no keepable image)", r.MSBImagesPruned)
		}
	})

	t.Run("returns ImageList error", func(t *testing.T) {
		client := &msbtest.MockMsbClient{
			ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
				return nil, errors.New("list boom")
			},
		}
		msbtest.WithMsbMock(t, client)
		ui := &termiotest.Mock{}
		_, err := PruneImages(context.Background(), docker.Get(), PruneState{}, false, ui)
		if err == nil || !strings.Contains(err.Error(), "list boom") {
			t.Errorf("expected ImageList error, got %v", err)
		}
	})

	t.Run("continues past an ImageRemove error", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		removed := make(map[string]bool)
		client := &msbtest.MockMsbClient{
			Images: []msb.ImageHandle{
				img("agents-sandbox/runner-fail-1mjusbm3wikhb0:digest1", old),
				img("agents-sandbox/runner-ok-1mjusbm3wikhb0:digest2", old),
			},
			ImageRemoveFn: func(_ context.Context, ref string, _ bool) error {
				if ref == "agents-sandbox/runner-fail-1mjusbm3wikhb0:digest1" {
					return errors.New("remove boom")
				}
				removed[ref] = true
				return nil
			},
		}
		msbtest.WithMsbMock(t, client)
		dockertest.WithNoopDockerMock(t)
		ui := &termiotest.Mock{}
		r, err := PruneImages(context.Background(), docker.Get(), PruneState{ToPrune: map[state.Key]msb.SandboxHandle{
			{Slug: "fail-1mjusbm3wikhb0", Agent: ""}: &msbtest.MockSandboxHandle{},
			{Slug: "ok-1mjusbm3wikhb0", Agent: ""}:   &msbtest.MockSandboxHandle{},
		}}, false, ui)
		if err != nil {
			t.Fatalf("PruneImages: %v", err)
		}
		if r.MSBImagesPruned != 1 {
			t.Errorf("MSBImagesPruned = %d, want 1 (failed one is skipped)", r.MSBImagesPruned)
		}
		if !removed["agents-sandbox/runner-ok-1mjusbm3wikhb0:digest2"] {
			t.Errorf("expected the non-failing image to be removed, got %v", removed)
		}
		if len(ui.WarnCalls) != 1 {
			t.Errorf("WarnCalls = %v, want 1 warn about the failed removal", ui.WarnCalls)
		}
	})

	t.Run("docker prune error is warned but not fatal", func(t *testing.T) {
		client := &msbtest.MockMsbClient{
			Images: []msb.ImageHandle{img("agents-sandbox/runner-dockererr-1mjusbm3wikhb0:digest1", old)},
		}
		msbtest.WithMsbMock(t, client)
		dockertest.WithDefaultErrorDockerMock(t)
		ui := &termiotest.Mock{}
		r, err := PruneImages(context.Background(), docker.Get(), PruneState{}, false, ui)
		if err != nil {
			t.Fatalf("PruneImages: %v", err)
		}
		if r.DockerImagesPruned != 0 {
			t.Errorf("DockerImagesPruned = %d, want 0 on error", r.DockerImagesPruned)
		}
		if len(ui.WarnCalls) == 0 {
			t.Errorf("expected a warn about the docker prune failure, got %v", ui.WarnCalls)
		}
	})
}

func TestPruneImagesSkipsNonRunnerReferences(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	client := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			&msbtest.MockImageHandle{Reference_: "other/namespace:latest"},
			&msbtest.MockImageHandle{Reference_: ""},
		},
	}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)
	ui := &termiotest.Mock{}
	r, err := PruneImages(context.Background(), docker.Get(), PruneState{}, false, ui)
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 0 {
		t.Errorf("MSBImagesPruned = %d, want 0 (non-runner refs skipped)", r.MSBImagesPruned)
	}
	if len(client.RemovedImages) != 0 {
		t.Errorf("RemovedImages = %v, want none", client.RemovedImages)
	}
}

// TestPruneImagesSkipsHashlessSingleSegmentImage pins the ownership boundary on
// the prune path (#383): a single-segment image in the private runtime home that
// lacks the launcher's 14-character slug hash — a manually loaded image — is
// never considered, let alone removed. Prune, list and remove must agree on
// ownership (naming.IsRunnerImageRef), so the documented "never arbitrary cached
// images" guarantee is global.
func TestPruneImagesSkipsHashlessSingleSegmentImage(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	for _, ref := range []string{"manually-loaded:latest", "agents-sandbox/runner-manual:latest"} {
		t.Run(ref, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			client := &msbtest.MockMsbClient{
				Images: []msb.ImageHandle{
					&msbtest.MockImageHandle{
						Reference_:  ref,
						CreatedAt_:  time.Now().Add(-30 * 24 * time.Hour),
						LastUsedAt_: time.Now().Add(-30 * 24 * time.Hour),
					},
				},
			}
			msbtest.WithMsbMock(t, client)
			dockertest.WithNoopDockerMock(t)
			r, err := PruneImages(
				context.Background(),
				docker.Get(),
				PruneState{Age: time.Hour},
				false,
				&termiotest.Mock{},
			)
			if err != nil {
				t.Fatalf("PruneImages: %v", err)
			}
			if r.MSBImagesPruned != 0 {
				t.Errorf("MSBImagesPruned = %d, want 0 (hashless image is foreign)", r.MSBImagesPruned)
			}
			if len(client.RemovedImages) != 0 {
				t.Errorf("RemovedImages = %v, want none", client.RemovedImages)
			}
		})
	}
}

func TestKeepImageNotReferencedWhenKeyAlsoPruned(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
	pruneState := PruneState{
		ToKeep: map[state.Key]msb.SandboxHandle{key: &msbtest.MockSandboxHandle{
			Image_: "agents-sandbox/runner-proj-1mjusbm3wikhb0:opencode.0011223344556677",
		}},
		ToPrune: map[state.Key]msb.SandboxHandle{key: &msbtest.MockSandboxHandle{}},
	}
	handle := &msbtest.MockImageHandle{Reference_: "agents-sandbox/runner-proj-1mjusbm3wikhb0:opencode-latest"}
	if keepImageFor(handle, pruneState, nil) {
		t.Error("expected a key present in both ToKeep and ToPrune to be treated as not referenced")
	}
}

// TestKeepImageDropsLatestSuffixWithoutAgent pins that the per-agent "-latest"
// rule needs an agent: a ref that only has the suffix (so it parses with an
// empty agent) is not a live per-agent tag and must be reclaimed.
func TestKeepImageDropsLatestSuffixWithoutAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const ref = "proj-1mjusbm3wikhb0-latest"
	pruneState := PruneState{ToKeep: map[state.Key]msb.SandboxHandle{
		{Slug: ref, Agent: ""}: &msbtest.MockSandboxHandle{
			Image_: "proj-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31",
		},
	}}
	if keepImageFor(&msbtest.MockImageHandle{Reference_: ref}, pruneState, nil) {
		t.Error("a -latest ref with no parsed agent must not be kept")
	}
}

// TestPruneImagesKeepsLiveProjectImageWithLeftoverTask is the end-to-end form
// of the Greptile P1: a leftover stopped task sandbox for a live project must
// not cause the project's current runner image to be reclaimed.
func TestPruneImagesKeepsLiveProjectImageWithLeftoverTask(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "proj-1mjusbm3wikhb0"
	live := &msbtest.MockSandboxHandle{
		Name_:      slug + "-opencode",
		Status_:    msb.SandboxStatusRunning,
		UpdatedAt_: time.Now(),
		Image_:     slug + ":opencode-latest",
	}
	task := &msbtest.MockSandboxHandle{
		Name_:      slug + "-opencode-1729000000000000000",
		Status_:    msb.SandboxStatusStopped,
		UpdatedAt_: time.Now(),
	}
	client := &msbtest.MockMsbClient{
		Sandboxes: []msb.SandboxHandle{live, task},
		Images:    []msb.ImageHandle{&msbtest.MockImageHandle{Reference_: slug + ":opencode-latest"}},
	}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)

	pruneState, err := buildPruneState(context.Background(), 7*24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	r, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 0 || len(client.RemovedImages) != 0 {
		t.Errorf(
			"a leftover task reclaimed the live project's image: pruned=%d removed=%v",
			r.MSBImagesPruned,
			client.RemovedImages,
		)
	}
}

// TestPruneImagesKeepsRecentImageOfVmLessProject is the build-then-run
// regression: a prebuild loads a project's runner image while it still has no
// VM, and the run's own startup prune must not reclaim it. Both the content ref
// and the legacy prefixed tag survive while within the prune age.
func TestPruneImagesKeepsRecentImageOfVmLessProject(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "built-1mjusbm3wikhb0"
	client := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			&msbtest.MockImageHandle{
				Reference_: "agents-sandbox/runner-" + slug + ":opencode-latest",
				CreatedAt_: time.Now(),
			},
			&msbtest.MockImageHandle{Reference_: slug + ":opencode.9f2c1a7b4d6e0f31", CreatedAt_: time.Now()},
		},
	}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)
	pruneState, err := buildPruneState(context.Background(), 30*24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	r, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 0 {
		t.Errorf("MSBImagesPruned = %d, want 0 (a recent VM-less project's image must survive)", r.MSBImagesPruned)
	}
	if len(client.RemovedImages) != 0 {
		t.Errorf("RemovedImages = %v, want none", client.RemovedImages)
	}
}

func TestRenderImageReport(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	RenderImageReport(ui, ImageReport{
		MSBImagesPruned:    2,
		DockerImagesPruned: 1,
		Details: []StaleEntry{
			{
				Type: StaleTypeMsbImage,
				Name: "agents-sandbox/runner-proj-1mjusbm3wikhb0:old",
				Slug: "proj-1mjusbm3wikhb0",
			},
			{
				Type: StaleTypeMsbImage,
				Name: "agents-sandbox/runner-live-1mjusbm3wikhb0:old",
				Slug: "live-1mjusbm3wikhb0",
			},
		},
	}, true)
	if len(ui.OutCalls) != 1 ||
		!strings.Contains(ui.OutCalls[0], "dry-run: Would prune 2 runner image(s), 1 dangling docker image(s)") {
		t.Errorf("OutCalls = %v, want the dry-run summary", ui.OutCalls)
	}
	if len(ui.VerboseCalls) != 2 {
		t.Fatalf("VerboseCalls = %v, want one line per detail", ui.VerboseCalls)
	}
	if !strings.Contains(ui.VerboseCalls[0], "agents-sandbox/runner-proj-1mjusbm3wikhb0:old") {
		t.Errorf("verbose detail missing image name: %q", ui.VerboseCalls[0])
	}

	empty := &termiotest.Mock{}
	RenderImageReport(empty, ImageReport{}, false)
	if len(empty.OutCalls) != 1 || empty.OutCalls[0] != "Pruned 0 runner image(s), 0 dangling docker image(s)" {
		t.Errorf("OutCalls = %v, want the empty summary", empty.OutCalls)
	}
	if len(empty.VerboseCalls) != 0 {
		t.Errorf("VerboseCalls = %v, want none without details", empty.VerboseCalls)
	}
}

func TestPruneImagesRunsNativePruneAfterReferenceCleanup(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Run("normal prune", func(t *testing.T) {
		events := make([]string, 0, 2)
		client := &msbtest.MockMsbClient{
			Images: []msb.ImageHandle{
				&msbtest.MockImageHandle{Reference_: "agents-sandbox/runner-project-1mjusbm3wikhb0:old"},
			},
			ImageRemoveFn: func(_ context.Context, _ string, _ bool) error {
				events = append(events, "remove")
				return nil
			},
			ImagePruneFn: func(context.Context) (*msb.ImagePruneReport, error) {
				events = append(events, "prune")
				return &msb.ImagePruneReport{ManifestsRemoved: 1}, nil
			},
		}
		resolutions := msbtest.WithCountingMsbMock(t, client)
		dockertest.WithNoopDockerMock(t)

		if _, err := PruneImages(
			context.Background(),
			docker.Get(),
			PruneState{},
			false,
			&termiotest.Mock{},
		); err != nil {
			t.Fatalf("PruneImages: %v", err)
		}
		if *resolutions != 1 {
			t.Errorf("msb.Get resolved %d times, want once per PruneImages", *resolutions)
		}
		if len(events) != 2 || events[0] != "remove" || events[1] != "prune" {
			t.Errorf("prune events = %v, want [remove prune]", events)
		}
	})

	t.Run("dry run", func(t *testing.T) {
		called := false
		client := &msbtest.MockMsbClient{
			ImagePruneFn: func(context.Context) (*msb.ImagePruneReport, error) {
				called = true
				return &msb.ImagePruneReport{}, nil
			},
		}
		msbtest.WithMsbMock(t, client)
		dockertest.WithNoopDockerMock(t)

		if _, err := PruneImages(
			context.Background(),
			docker.Get(),
			PruneState{},
			true,
			&termiotest.Mock{},
		); err != nil {
			t.Fatalf("PruneImages dry run: %v", err)
		}
		if called {
			t.Error("dry-run image prune must not invoke native image prune")
		}
	})

	t.Run("native prune error", func(t *testing.T) {
		client := &msbtest.MockMsbClient{
			ImagePruneFn: func(context.Context) (*msb.ImagePruneReport, error) {
				return nil, errors.New("native prune failed")
			},
		}
		msbtest.WithMsbMock(t, client)
		dockertest.WithNoopDockerMock(t)
		ui := &termiotest.Mock{}

		if _, err := PruneImages(context.Background(), docker.Get(), PruneState{}, false, ui); err != nil {
			t.Fatalf("PruneImages: %v", err)
		}
		if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "native prune failed") {
			t.Errorf("WarnCalls = %v, want native prune warning", ui.WarnCalls)
		}
	})
}

// TestPruneImagesCapturesNativeReport pins that the native image-prune report
// is captured rather than discarded.
func TestPruneImagesCapturesNativeReport(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	physical := uint64(2048)
	client := &msbtest.MockMsbClient{
		ImagePruneFn: func(context.Context) (*msb.ImagePruneReport, error) {
			return &msb.ImagePruneReport{SkippedInUse: 4, BytesReclaimed: &physical}, nil
		},
	}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)

	report, err := PruneImages(context.Background(), docker.Get(), PruneState{}, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if report.SkippedInUse != 4 {
		t.Errorf("SkippedInUse = %d, want 4", report.SkippedInUse)
	}
	if report.BytesReclaimed == nil || *report.BytesReclaimed != physical {
		t.Errorf("BytesReclaimed = %v, want %d", report.BytesReclaimed, physical)
	}
}

// TestPruneImagesUnknownNativeBytesStayNil pins the nil-not-zero convention for
// the native report's byte count.
func TestPruneImagesUnknownNativeBytesStayNil(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	client := &msbtest.MockMsbClient{
		ImagePruneFn: func(context.Context) (*msb.ImagePruneReport, error) {
			return &msb.ImagePruneReport{SkippedInUse: 1}, nil
		},
	}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)

	report, err := PruneImages(context.Background(), docker.Get(), PruneState{}, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if report.BytesReclaimed != nil {
		t.Errorf("BytesReclaimed = %v, want nil", *report.BytesReclaimed)
	}
}

func TestRenderImageReportSurfacesNativePruneReport(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	physical := uint64(2048)
	ui := &termiotest.Mock{}
	RenderImageReport(ui, ImageReport{MSBImagesPruned: 1, SkippedInUse: 4, BytesReclaimed: &physical}, false)
	joined := strings.Join(ui.OutCalls, "\n")
	if !strings.Contains(joined, "4") || !strings.Contains(joined, "2 KiB") {
		t.Errorf("image report missing skipped/bytes: %v", ui.OutCalls)
	}
}

// TestRenderImageReportDataLineBoundaries pins when the native-report line
// appears: for a skipped-in-use count of exactly one, or for known bytes with no
// skips, not only when both hold.
func TestRenderImageReportDataLineBoundaries(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	one := uint64(1)
	cases := []struct {
		name     string
		report   ImageReport
		wantLine bool
	}{
		{"skipped count one", ImageReport{SkippedInUse: 1}, true},
		{"bytes known without skips", ImageReport{BytesReclaimed: &one}, true},
		{"nothing to report", ImageReport{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			RenderImageReport(ui, tc.report, false)
			got := slices.ContainsFunc(ui.OutCalls, func(s string) bool { return strings.Contains(s, "image data:") })
			if got != tc.wantLine {
				t.Errorf("image data line present = %v, want %v; out=%v", got, tc.wantLine, ui.OutCalls)
			}
		})
	}
}

// TestRenderImageReportUnknownBytesRenderDash pins that an unknown physical
// reclamation renders as "-", not "0".
func TestRenderImageReportUnknownBytesRenderDash(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	RenderImageReport(ui, ImageReport{MSBImagesPruned: 1, SkippedInUse: 2}, false)
	joined := strings.Join(ui.OutCalls, "\n")
	if !strings.Contains(joined, "-") || strings.Contains(joined, "0 B") {
		t.Errorf("unknown bytes must render as '-', got: %v", ui.OutCalls)
	}
}

// TestKeepImagePerAgent verifies that image retention is keyed per (slug, agent).
func TestKeepImagePerAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	// The per-agent tag for a kept (slug, opencode) is kept while it is recent,
	// while the same project's pi tag is not retained when pi has no kept VM.
	pruneState := PruneState{
		Age: time.Hour,
		ToKeep: map[state.Key]msb.SandboxHandle{
			{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}: &msbtest.MockSandboxHandle{
				Name_:  "v",
				Image_: "proj-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31",
			},
		},
		ToPrune: map[state.Key]msb.SandboxHandle{},
	}
	oc := &msbtest.MockImageHandle{
		Reference_:  "agents-sandbox/runner-proj-1mjusbm3wikhb0:opencode-latest",
		LastUsedAt_: time.Now(),
	}
	if !keepImageFor(oc, pruneState, nil) {
		t.Error("expected opencode-latest to be kept")
	}
	pi := &msbtest.MockImageHandle{Reference_: "agents-sandbox/runner-proj-1mjusbm3wikhb0:pi-latest"}
	if keepImageFor(pi, pruneState, nil) {
		t.Error("expected pi-latest to be pruned (no kept pi VM)")
	}
	// A prefix-free ref of the live (slug, agent) is kept the same way.
	prefixFree := &msbtest.MockImageHandle{
		Reference_:  "proj-1mjusbm3wikhb0:opencode-latest",
		LastUsedAt_: time.Now(),
	}
	if !keepImageFor(prefixFree, pruneState, nil) {
		t.Error("expected a prefix-free opencode-latest ref to be kept")
	}
}

// TestKeepImageKeepsRefHeldByKeptSandboxRegardlessOfAge pins the first retention
// rule: a kept sandbox holds its exact content ref, so it survives any age — a
// running VM must never lose the image it is using.
func TestKeepImageKeepsRefHeldByKeptSandboxRegardlessOfAge(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const ref = "proj-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31"
	pruneState := PruneState{
		Age: time.Hour,
		ToKeep: map[state.Key]msb.SandboxHandle{
			{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}: &msbtest.MockSandboxHandle{Image_: ref},
		},
	}
	handle := &msbtest.MockImageHandle{Reference_: ref, LastUsedAt_: time.Now().Add(-48 * time.Hour)}
	if !keepImageFor(handle, pruneState, map[string]struct{}{ref: {}}) {
		t.Error("expected a ref held by a kept sandbox to be kept regardless of age")
	}
}

// TestKeepImageKeepsRecentVariantOfLiveKey pins the second retention rule: a
// dead key's content ref is surplus, but a live key's ref used within the prune
// age is exactly the variant a toggling user reuses.
func TestKeepImageKeepsRecentVariantOfLiveKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	pruneState := PruneState{
		Age: time.Hour,
		ToKeep: map[state.Key]msb.SandboxHandle{
			{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}: &msbtest.MockSandboxHandle{
				Image_: "proj-1mjusbm3wikhb0:opencode.1122334455667788",
			},
		},
	}
	handle := &msbtest.MockImageHandle{
		Reference_:  "proj-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31",
		LastUsedAt_: time.Now().Add(-time.Minute),
	}
	if !keepImageFor(handle, pruneState, nil) {
		t.Error("expected a variant of a live key used within the age to be kept")
	}
}

// TestKeepImageDropsAgedVariantOfLiveKey bounds a live project's cache: a
// variant not used within the window is reclaimed even while the project lives.
func TestKeepImageDropsAgedVariantOfLiveKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	pruneState := PruneState{
		Age: 24 * time.Hour,
		ToKeep: map[state.Key]msb.SandboxHandle{
			{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}: &msbtest.MockSandboxHandle{
				Image_: "proj-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31",
			},
		},
	}
	handle := &msbtest.MockImageHandle{
		Reference_:  "proj-1mjusbm3wikhb0:opencode.1122334455667788",
		LastUsedAt_: time.Now().Add(-48 * time.Hour),
	}
	if keepImageFor(handle, pruneState, nil) {
		t.Error("expected an aged variant of a live key to be pruned")
	}
}

// TestKeepImageKeepsRecentRefOfVmLessKey pins the retention rule that lets a
// build be reused by the next run: a project with no VM is not "dead" for its
// images, so a ref used within the prune age survives the run's own startup
// prune instead of being reclaimed and reimported.
func TestKeepImageKeepsRecentRefOfVmLessKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	pruneState := PruneState{Age: time.Hour}
	handle := &msbtest.MockImageHandle{
		Reference_:  "built-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31",
		LastUsedAt_: time.Now(),
	}
	if !keepImageFor(handle, pruneState, nil) {
		t.Error("expected a recent ref of a VM-less key to be kept")
	}
}

// TestKeepImageDropsAgedRefOfVmLessKey bounds the same rule: a VM-less key's ref
// is still reclaimed once it ages out, so a retired project's images do not
// linger past the prune window.
func TestKeepImageDropsAgedRefOfVmLessKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	pruneState := PruneState{Age: time.Hour}
	handle := &msbtest.MockImageHandle{
		Reference_:  "gone-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31",
		LastUsedAt_: time.Now().Add(-48 * time.Hour),
	}
	if keepImageFor(handle, pruneState, nil) {
		t.Error("expected an aged ref of a VM-less key to be pruned")
	}
}

// TestKeepImageRetainsCurrentRunKey pins the current-run exemption: the key the
// invocation is about to use keeps its image even when its project VM is being
// pruned in the same pass and the image has aged out, so a run never destroys
// the image it is about to import.
func TestKeepImageRetainsCurrentRunKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
	pruneState := PruneState{
		Age:        time.Hour,
		ToPrune:    map[state.Key]msb.SandboxHandle{key: &msbtest.MockSandboxHandle{}},
		RetainKeys: map[state.Key]struct{}{key: {}},
	}
	handle := &msbtest.MockImageHandle{
		Reference_:  "agents-sandbox/runner-proj-1mjusbm3wikhb0:opencode-latest",
		LastUsedAt_: time.Now().Add(-48 * time.Hour),
	}
	if !keepImageFor(handle, pruneState, nil) {
		t.Error("a key retained by the current run must keep its image")
	}
}

// TestKeepImageHasNoRecencyProtectionWhenAgeZero pins the guard: a zero prune
// age disables the recency rule entirely, so only refs held by a kept sandbox
// survive.
func TestKeepImageHasNoRecencyProtectionWhenAgeZero(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	pruneState := PruneState{
		ToKeep: map[state.Key]msb.SandboxHandle{
			{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}: &msbtest.MockSandboxHandle{
				Image_: "proj-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31",
			},
		},
	}
	handle := &msbtest.MockImageHandle{
		Reference_:  "proj-1mjusbm3wikhb0:opencode.1122334455667788",
		LastUsedAt_: time.Now(),
	}
	if keepImageFor(handle, pruneState, nil) {
		t.Error("a zero prune age must not keep a variant by recency")
	}
}

func TestImageWithinAge(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	now := time.Now()
	ref := "proj-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31"

	t.Run("zero age never protects", func(t *testing.T) {
		handle := &msbtest.MockImageHandle{Reference_: ref, LastUsedAt_: now}
		if imageWithinAge(handle, 0) {
			t.Error("age 0 must not count an image as within age")
		}
	})

	t.Run("last used within age", func(t *testing.T) {
		handle := &msbtest.MockImageHandle{Reference_: ref, LastUsedAt_: now.Add(-time.Minute)}
		if !imageWithinAge(handle, time.Hour) {
			t.Error("expected an image used a minute ago to be within a one-hour age")
		}
	})

	t.Run("falls back to created at when last used is zero", func(t *testing.T) {
		handle := &msbtest.MockImageHandle{Reference_: ref, CreatedAt_: now.Add(-time.Minute)}
		if !imageWithinAge(handle, time.Hour) {
			t.Error("expected CreatedAt to stand in for a zero LastUsedAt")
		}
	})

	t.Run("aged image is outside the window", func(t *testing.T) {
		handle := &msbtest.MockImageHandle{Reference_: ref, LastUsedAt_: now.Add(-48 * time.Hour)}
		if imageWithinAge(handle, 24*time.Hour) {
			t.Error("expected an image last used 48h ago to be outside a 24h age")
		}
	})

	t.Run("zero timestamps are not within age", func(t *testing.T) {
		handle := &msbtest.MockImageHandle{Reference_: ref}
		if imageWithinAge(handle, 24*time.Hour) {
			t.Error("an image with no timestamps must not count as within age")
		}
	})

	t.Run("a future timestamp is within any positive age", func(t *testing.T) {
		// A future LastUsedAt makes time.Since negative, so it is within even the
		// smallest positive age and pins the strict comparison downstream.
		handle := &msbtest.MockImageHandle{Reference_: ref, LastUsedAt_: now.Add(time.Hour)}
		if !imageWithinAge(handle, time.Nanosecond) {
			t.Error("a future-dated image must count as within a positive age")
		}
	})

	t.Run("a non-positive age short-circuits before any timestamp", func(t *testing.T) {
		// Even a future-dated image is unprotected when the age disables the rule.
		handle := &msbtest.MockImageHandle{Reference_: ref, LastUsedAt_: now.Add(time.Hour)}
		if imageWithinAge(handle, 0) {
			t.Error("a zero age must not keep even a future-dated image")
		}
	})
}

// TestKeepImageDropsAgentlessRefOfLiveKey pins that a ref that parses without an
// agent is not a live per-agent tag, so a live key's fresh agent-less ref is
// reclaimed rather than protected by recency.
func TestKeepImageDropsAgentlessRefOfLiveKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const ref = "proj-1mjusbm3wikhb0-latest"
	pruneState := PruneState{
		Age: time.Hour,
		ToKeep: map[state.Key]msb.SandboxHandle{
			{Slug: ref, Agent: ""}: &msbtest.MockSandboxHandle{
				Image_: "proj-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31",
			},
		},
	}
	handle := &msbtest.MockImageHandle{Reference_: ref, LastUsedAt_: time.Now()}
	if keepImageFor(handle, pruneState, nil) {
		t.Error("an agent-less ref of a live key must not be kept even when fresh")
	}
}

// TestPruneImagesKeepsPerAgentTagsOfLiveSlug verifies that a live slug keeps
// exactly its recent per-agent refs and reclaims every other (digest) ref.
func TestPruneImagesKeepsPerAgentTagsOfLiveSlug(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	now := time.Now()
	old := time.Now().Add(-15 * 24 * time.Hour)
	older := time.Now().Add(-30 * 24 * time.Hour)
	client := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			&msbtest.MockImageHandle{
				Reference_: "agents-sandbox/runner-active-1mjusbm3wikhb0:opencode-latest",
				CreatedAt_: old,
			},
			&msbtest.MockImageHandle{
				Reference_: "agents-sandbox/runner-active-1mjusbm3wikhb0:pi-latest",
				CreatedAt_: now,
			},
			&msbtest.MockImageHandle{
				Reference_: "agents-sandbox/runner-active-1mjusbm3wikhb0:olddigest",
				CreatedAt_: older,
			},
		},
	}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)
	ui := &termiotest.Mock{}
	ps := PruneState{Age: 30 * 24 * time.Hour, ToKeep: map[state.Key]msb.SandboxHandle{
		{Slug: "active-1mjusbm3wikhb0", Agent: "opencode"}: &msbtest.MockSandboxHandle{
			Image_: "agents-sandbox/runner-active-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31",
		},
		{Slug: "active-1mjusbm3wikhb0", Agent: "pi"}: &msbtest.MockSandboxHandle{
			Image_: "agents-sandbox/runner-active-1mjusbm3wikhb0:pi.1122334455667788",
		},
	}}
	r, err := PruneImages(context.Background(), docker.Get(), ps, false, ui)
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 1 {
		t.Errorf("MSBImagesPruned = %d, want 1 (reclaim non -latest ref)", r.MSBImagesPruned)
	}
	if len(client.RemovedImages) != 1 ||
		client.RemovedImages[0].Ref != "agents-sandbox/runner-active-1mjusbm3wikhb0:olddigest" {
		t.Errorf("RemovedImages = %v, want only the non -latest ref", client.RemovedImages)
	}
}

// TestPruneImagesPreservesFreshSurplus reproduces the "imported msb image pruned
// after the user quit" bug: a fresh runner image was loaded into microsandbox
// but, because the user quit at the image-change home-volume prompt, its digest
// was never recorded in the state file. A live slug must keep its recent
// per-agent refs and reclaim only the surplus digest ref, so the next run does
// not re-import the fresh image.
func TestPruneImagesPreservesFreshSurplus(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	now := time.Now()
	old := time.Now().Add(-15 * 24 * time.Hour)
	older := time.Now().Add(-30 * 24 * time.Hour)
	client := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			// A per-agent latest tag for the live slug.
			&msbtest.MockImageHandle{
				Reference_: "agents-sandbox/runner-active-1mjusbm3wikhb0:opencode-latest",
				CreatedAt_: old,
			},
			// A freshly imported replacement for another agent.
			&msbtest.MockImageHandle{
				Reference_: "agents-sandbox/runner-active-1mjusbm3wikhb0:pi-latest",
				CreatedAt_: now,
			},
			// A genuinely old surplus digest: reclaimed.
			&msbtest.MockImageHandle{
				Reference_: "agents-sandbox/runner-active-1mjusbm3wikhb0:digestOld",
				CreatedAt_: older,
			},
		},
	}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)
	ui := &termiotest.Mock{}
	ps := PruneState{Age: 30 * 24 * time.Hour, ToKeep: map[state.Key]msb.SandboxHandle{
		{Slug: "active-1mjusbm3wikhb0", Agent: "opencode"}: &msbtest.MockSandboxHandle{
			Image_: "agents-sandbox/runner-active-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31",
		},
		{Slug: "active-1mjusbm3wikhb0", Agent: "pi"}: &msbtest.MockSandboxHandle{
			Image_: "agents-sandbox/runner-active-1mjusbm3wikhb0:pi.1122334455667788",
		},
	}}
	r, err := PruneImages(context.Background(), docker.Get(), ps, false, ui)
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 1 {
		t.Errorf("MSBImagesPruned = %d, want 1 (only the old surplus digest)", r.MSBImagesPruned)
	}
	if len(client.RemovedImages) != 1 ||
		client.RemovedImages[0].Ref != "agents-sandbox/runner-active-1mjusbm3wikhb0:digestOld" {
		t.Errorf("RemovedImages = %v, want only the old surplus digest kept fresh image", client.RemovedImages)
	}
}

// TestPruneImagesDryRunReportsAgedVariants covers the variant report: a live
// project's cached variants survive while used within the prune age; an aged one
// is reclaimed, and the dry-run report names which content id went.
func TestPruneImagesDryRunReportsAgedVariants(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "proj-1mjusbm3wikhb0"
	heldRef := slug + ":opencode.9f2c1a7b4d6e0f31"
	recentRef := slug + ":opencode.1122334455667788"
	agedRef := slug + ":opencode.0011223344556677"
	client := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			&msbtest.MockImageHandle{Reference_: heldRef, LastUsedAt_: time.Now().Add(-72 * time.Hour)},
			&msbtest.MockImageHandle{Reference_: recentRef, LastUsedAt_: time.Now().Add(-time.Minute)},
			&msbtest.MockImageHandle{Reference_: agedRef, LastUsedAt_: time.Now().Add(-48 * time.Hour)},
		},
	}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)
	pruneState := PruneState{
		Age: 24 * time.Hour,
		ToKeep: map[state.Key]msb.SandboxHandle{
			{Slug: slug, Agent: "opencode"}: &msbtest.MockSandboxHandle{Image_: heldRef},
		},
	}
	r, err := PruneImages(context.Background(), docker.Get(), pruneState, true, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 1 {
		t.Errorf("MSBImagesPruned = %d, want 1 (only the aged variant)", r.MSBImagesPruned)
	}
	if len(client.RemovedImages) != 0 {
		t.Errorf("dry run removed images: %v", client.RemovedImages)
	}
	if len(r.Details) != 1 || r.Details[0].Name != agedRef {
		t.Fatalf("Details = %v, want only the aged variant", r.Details)
	}
	if r.Details[0].Digest != "0011223344556677" {
		t.Errorf("Details[0].Digest = %q, want the removed variant's content id", r.Details[0].Digest)
	}
}

// TestPruneImagesReclaimsKilledProjectImages covers the dangling-image gap: a
// project whose VM was removed outside the prune flow (e.g. kill --force) leaves
// its msb images behind. With no VM, the slug is VM-less and its images are
// reclaimed, including any current/latest-tagged image.
func TestPruneImagesReclaimsKilledProjectImages(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	old := time.Now().Add(-15 * 24 * time.Hour)
	client := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			&msbtest.MockImageHandle{
				Reference_: "agents-sandbox/runner-gone-1mjusbm3wikhb0:opencode-latest",
				CreatedAt_: old,
			},
			&msbtest.MockImageHandle{Reference_: "agents-sandbox/runner-gone-1mjusbm3wikhb0:old", CreatedAt_: old},
		},
	}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)
	ui := &termiotest.Mock{}
	r, err := PruneImages(context.Background(), docker.Get(), PruneState{}, false, ui)
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 2 {
		t.Errorf("MSBImagesPruned = %d, want 2 (VM-less slug images reclaimed)", r.MSBImagesPruned)
	}
	if len(client.RemovedImages) != 2 {
		t.Errorf("RemovedImages = %v, want 2 (both killed-project images reclaimed)", client.RemovedImages)
	}
}

// TestPruneImagesKeepsImageReferencedByKeptVM reproduces the prune warning
// "failed to remove msb image ... FOREIGN KEY constraint failed": a kept
// (running or not-yet-stale stopped) VM may reference its runner image by a
// digest ref rather than a per-agent "-latest" tag (pre-redesign VMs). Such an
// image is still in use by the sandbox and must not be pruned.
func TestPruneImagesKeepsImageReferencedByKeptVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	client := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			&msbtest.MockImageHandle{
				Reference_: "agents-sandbox/runner-proj-1mjusbm3wikhb0:4e8oeqohbmalok",
				CreatedAt_: time.Now().Add(-15 * 24 * time.Hour),
			},
		},
	}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)
	ui := &termiotest.Mock{}
	ps := PruneState{
		ToKeep: map[state.Key]msb.SandboxHandle{
			{Slug: "proj-1mjusbm3wikhb0", Agent: ""}: &msbtest.MockSandboxHandle{
				Name_:   "agents-sandbox-vm-proj-1mjusbm3wikhb0",
				Status_: msb.SandboxStatusStopped,
				Image_:  "agents-sandbox/runner-proj-1mjusbm3wikhb0:4e8oeqohbmalok",
			},
		},
	}
	r, err := PruneImages(context.Background(), docker.Get(), ps, false, ui)
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 0 {
		t.Errorf("MSBImagesPruned = %d, want 0 (image referenced by kept VM)", r.MSBImagesPruned)
	}
	if len(client.RemovedImages) != 0 {
		t.Errorf("RemovedImages = %v, want 0 (digest image of kept VM must not be removed)", client.RemovedImages)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want 0", ui.WarnCalls)
	}
}

// TestPruneImagesKeepsImagesOfKeptVMWithUnknownRef is the end-to-end form of the
// empty-reference guard: a kept VM whose image reference cannot be read leaves
// every image of its key in place, because nothing rules the candidate out as the
// ref that VM boots from.
func TestPruneImagesKeepsImagesOfKeptVMWithUnknownRef(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "proj-1mjusbm3wikhb0"
	client := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			&msbtest.MockImageHandle{
				Reference_:  slug + ":opencode.1122334455667788",
				LastUsedAt_: time.Now().Add(-48 * time.Hour),
			},
		},
	}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)
	pruneState := PruneState{
		Age: 24 * time.Hour,
		ToKeep: map[state.Key]msb.SandboxHandle{
			{Slug: slug, Agent: "opencode"}: &msbtest.MockSandboxHandle{
				Name_: "agents-sandbox-vm-" + slug,
			},
		},
	}

	r, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 0 {
		t.Errorf("MSBImagesPruned = %d, want 0 for a key whose kept VM names no ref", r.MSBImagesPruned)
	}
	if len(client.RemovedImages) != 0 {
		t.Errorf("RemovedImages = %v, want none", client.RemovedImages)
	}
}

// TestPruneImagesSkipsNativePruneWhenRetaining pins the run-path guard: the
// native Image.Prune reclaims cached image data that no sandbox references, so
// it cannot honor RetainKeys. A prune that retains keys — a `run`/`shell`
// protecting the image it is about to load — must therefore not run it; the
// deferred data is reclaimed by a later prune that retains nothing.
func TestPruneImagesSkipsNativePruneWhenRetaining(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
	removed := false
	pruned := false
	client := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			&msbtest.MockImageHandle{Reference_: "proj-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31"},
		},
		ImageRemoveFn: func(_ context.Context, _ string, _ bool) error {
			removed = true
			return nil
		},
		ImagePruneFn: func(context.Context) (*msb.ImagePruneReport, error) {
			pruned = true
			return &msb.ImagePruneReport{ManifestsRemoved: 1}, nil
		},
	}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)

	pruneState := PruneState{RetainKeys: map[state.Key]struct{}{key: {}}}
	if _, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{}); err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if removed {
		t.Error("a ref whose key the invocation retains must not be removed")
	}
	if pruned {
		t.Error("native Image.Prune must not run when the invocation retains image keys")
	}
}

func TestPruneImagesSkipsForeignAndReports(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	client := &msbtest.MockMsbClient{Images: []msb.ImageHandle{
		&msbtest.MockImageHandle{Reference_: "docker.io/library/foreign:1"},
		&msbtest.MockImageHandle{Reference_: "agents-sandbox/runner-orphan-1mjusbm3wikhb0:digest1"},
	}}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)
	pruneState := PruneState{ToPrune: map[state.Key]msb.SandboxHandle{
		{Slug: "orphan-1mjusbm3wikhb0"}: &msbtest.MockSandboxHandle{},
	}}

	r, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 1 {
		t.Errorf("MSBImagesPruned = %d, want 1 (the orphan, not the foreign ref)", r.MSBImagesPruned)
	}
	if len(r.Details) != 1 || r.Details[0].Name != "agents-sandbox/runner-orphan-1mjusbm3wikhb0:digest1" {
		t.Errorf("Details = %v, want the orphan entry", r.Details)
	}
	if len(r.Details) == 1 && r.Details[0].StaleFor != 0 {
		t.Errorf("Details[0].StaleFor = %v, want 0", r.Details[0].StaleFor)
	}
}

func TestPruneImagesErrorReturnsZeroReport(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	client := &msbtest.MockMsbClient{ImageListFn: func(context.Context) ([]msb.ImageHandle, error) {
		return nil, errors.New("list boom")
	}}
	msbtest.WithMsbMock(t, client)

	r, err := PruneImages(context.Background(), docker.Get(), PruneState{}, false, &termiotest.Mock{})
	if err == nil {
		t.Fatal("expected an ImageList error")
	}
	if r.MSBImagesPruned != 0 || r.DockerImagesPruned != 0 {
		t.Errorf("report = %+v, want a zero report on error", r)
	}
}

// TestPruneImagesDockerCounts pins that the docker-image count from
// pruneDockerImages is written back into the report.
func TestPruneImagesDockerCounts(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	dockertest.WithDockerMock(t, deletedImagesDockerMock(3))

	r, err := PruneImages(context.Background(), docker.Get(), PruneState{}, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.DockerImagesPruned != 3 {
		t.Errorf("DockerImagesPruned = %d, want 3", r.DockerImagesPruned)
	}
}

// TestPruneImagesEmptyAgentLatestTagIsSurplus pins that a "-latest" reference
// with no agent (tag exactly "-latest") is not kept for a live key.
func TestPruneImagesEmptyAgentLatestTagIsSurplus(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	client := &msbtest.MockMsbClient{Images: []msb.ImageHandle{
		&msbtest.MockImageHandle{Reference_: "agents-sandbox/runner-active-1mjusbm3wikhb0:-latest"},
	}}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)
	pruneState := PruneState{ToKeep: map[state.Key]msb.SandboxHandle{
		{Slug: "active-1mjusbm3wikhb0"}: &msbtest.MockSandboxHandle{
			Image_: "agents-sandbox/runner-active-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31",
		},
	}}

	r, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 1 {
		t.Errorf("MSBImagesPruned = %d, want 1 (empty-agent -latest tag is surplus)", r.MSBImagesPruned)
	}
}

// TestPruneImagesPopulatesStaleFor pins that an msb-image StaleEntry reports
// how long the image has been stale: measured from LastUsedAt, falling back to
// CreatedAt when the image was never used, and zero when it has no timestamps.
func TestPruneImagesPopulatesStaleFor(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	now := time.Now()
	client := &msbtest.MockMsbClient{Images: []msb.ImageHandle{
		&msbtest.MockImageHandle{
			Reference_:  "agents-sandbox/runner-used-1mjusbm3wikhb0:digest1",
			LastUsedAt_: now.Add(-3 * 24 * time.Hour),
			CreatedAt_:  now.Add(-10 * 24 * time.Hour),
		},
		&msbtest.MockImageHandle{
			Reference_: "agents-sandbox/runner-created-1mjusbm3wikhb0:digest2",
			CreatedAt_: now.Add(-10 * 24 * time.Hour),
		},
		&msbtest.MockImageHandle{Reference_: "agents-sandbox/runner-dateless-1mjusbm3wikhb0:digest3"},
	}}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)
	r, err := PruneImages(context.Background(), docker.Get(), PruneState{}, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if len(r.Details) != 3 {
		t.Fatalf("Details = %v, want three entries", r.Details)
	}
	if stale := r.Details[0].StaleFor; stale < 2*24*time.Hour || stale > 4*24*time.Hour {
		t.Errorf("Details[0].StaleFor = %v, want ~3 days since LastUsedAt", stale)
	}
	if stale := r.Details[1].StaleFor; stale < 9*24*time.Hour || stale > 11*24*time.Hour {
		t.Errorf("Details[1].StaleFor = %v, want ~10 days since CreatedAt", stale)
	}
	if r.Details[2].StaleFor != 0 {
		t.Errorf("Details[2].StaleFor = %v, want 0 without timestamps", r.Details[2].StaleFor)
	}
}

// managedDanglingImage builds an untagged, launcher-managed image.Summary
// created at the given time, the shape pruneDockerImages treats as a candidate.
func managedDanglingImage(id string, createdAt time.Time) imagetypes.Summary {
	return imagetypes.Summary{
		ID:      id,
		Created: createdAt.Unix(),
		Labels:  map[string]string{"org.agents-sandbox.managed": "true"},
	}
}

// TestPruneDockerImagesDryRunListsCandidatesWithoutRemoving pins that a dry run
// enumerates every managed dangling image older than the age and neither
// inspects nor removes one.
func TestPruneDockerImagesDryRunListsCandidatesWithoutRemoving(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	inspected := false
	removed := false
	mock := &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			return mobyclient.ImageListResult{Items: []imagetypes.Summary{
				managedDanglingImage("sha256:old1", time.Now().Add(-48*time.Hour)),
				managedDanglingImage("sha256:old2", time.Now().Add(-72*time.Hour)),
			}}, nil
		},
		ImageInspectFn: func(context.Context, string, ...mobyclient.ImageInspectOption) (mobyclient.ImageInspectResult, error) {
			inspected = true
			return mobyclient.ImageInspectResult{}, nil
		},
		ImageRemoveFn: func(context.Context, string, mobyclient.ImageRemoveOptions) (mobyclient.ImageRemoveResult, error) {
			removed = true
			return mobyclient.ImageRemoveResult{}, nil
		},
	}
	count, details, err := pruneDockerImages(context.Background(), mock, 24*time.Hour, true, &termiotest.Mock{}, false)
	if err != nil {
		t.Fatalf("pruneDockerImages: %v", err)
	}
	if count != 2 {
		t.Errorf("count = %d, want 2", count)
	}
	if len(details) != 2 || details[0].Name != "sha256:old1" || details[1].Name != "sha256:old2" {
		t.Errorf("details = %v, want the two candidate ids", details)
	}
	if inspected {
		t.Error("a dry run must not inspect docker images")
	}
	if removed {
		t.Error("a dry run must not remove docker images")
	}
}

// TestPruneDockerImagesRemovesEachCandidateIndividually pins the deletion path:
// every aged managed dangling candidate is removed one by one by image id, and
// each removal prunes the image's children, so the launcher never issues a
// daemon-wide ImagePrune (whose lease sweep breaks a concurrent image export,
// moby/moby#53321).
func TestPruneDockerImagesRemovesEachCandidateIndividually(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	old := time.Now().Add(-48 * time.Hour)
	var removedIDs []string
	var removeOpts []mobyclient.ImageRemoveOptions
	mock := &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			return mobyclient.ImageListResult{Items: []imagetypes.Summary{
				managedDanglingImage("sha256:old1", old),
				managedDanglingImage("sha256:old2", old),
			}}, nil
		},
		ImageRemoveFn: func(_ context.Context, id string, opts mobyclient.ImageRemoveOptions) (mobyclient.ImageRemoveResult, error) {
			removedIDs = append(removedIDs, id)
			removeOpts = append(removeOpts, opts)
			return mobyclient.ImageRemoveResult{}, nil
		},
	}
	count, details, err := pruneDockerImages(context.Background(), mock, 24*time.Hour, false, &termiotest.Mock{}, false)
	if err != nil {
		t.Fatalf("pruneDockerImages: %v", err)
	}
	if count != 2 {
		t.Errorf("count = %d, want 2", count)
	}
	if len(details) != 2 || details[0].Name != "sha256:old1" || details[1].Name != "sha256:old2" {
		t.Errorf("details = %v, want the two removed ids", details)
	}
	if diff := cmp.Diff([]string{"sha256:old1", "sha256:old2"}, removedIDs, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("ImageRemove ids = %v, want each candidate once (-want +got):\n%s", removedIDs, diff)
	}
	for _, opts := range removeOpts {
		if !opts.PruneChildren {
			t.Errorf("ImageRemove options = %+v, want PruneChildren", opts)
		}
	}
}

// TestPruneDockerImagesSkipsCandidateRetaggedBeforeRemoval pins the guard that
// replaces the old daemon-side dangling filter: a candidate that gained a tag
// between the list and the removal is kept, not deleted by id.
func TestPruneDockerImagesSkipsCandidateRetaggedBeforeRemoval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	mock := &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			return mobyclient.ImageListResult{Items: []imagetypes.Summary{
				managedDanglingImage("sha256:retagged", time.Now().Add(-48*time.Hour)),
			}}, nil
		},
		ImageInspectFn: func(context.Context, string, ...mobyclient.ImageInspectOption) (mobyclient.ImageInspectResult, error) {
			var inspect mobyclient.ImageInspectResult
			inspect.RepoTags = []string{"example/project:latest"}
			return inspect, nil
		},
		ImageRemoveFn: func(context.Context, string, mobyclient.ImageRemoveOptions) (mobyclient.ImageRemoveResult, error) {
			t.Error("a retagged image must not be removed")
			return mobyclient.ImageRemoveResult{}, nil
		},
	}
	count, details, err := pruneDockerImages(context.Background(), mock, 24*time.Hour, false, &termiotest.Mock{}, false)
	if err != nil {
		t.Fatalf("pruneDockerImages: %v", err)
	}
	if count != 0 || len(details) != 0 {
		t.Errorf("count, details = %d, %v; want nothing removed", count, details)
	}
}

// TestPruneDockerImagesSkipsCandidateThatVanished pins that a candidate whose
// inspect fails (another process removed it) is skipped without an error and
// without a warning.
func TestPruneDockerImagesSkipsCandidateThatVanished(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	mock := &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			return mobyclient.ImageListResult{Items: []imagetypes.Summary{
				managedDanglingImage("sha256:vanished", time.Now().Add(-48*time.Hour)),
			}}, nil
		},
		ImageInspectFn: func(context.Context, string, ...mobyclient.ImageInspectOption) (mobyclient.ImageInspectResult, error) {
			return mobyclient.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
		ImageRemoveFn: func(context.Context, string, mobyclient.ImageRemoveOptions) (mobyclient.ImageRemoveResult, error) {
			t.Error("a vanished image must not be removed")
			return mobyclient.ImageRemoveResult{}, nil
		},
	}
	count, details, err := pruneDockerImages(context.Background(), mock, 24*time.Hour, false, ui, false)
	if err != nil {
		t.Fatalf("pruneDockerImages: %v", err)
	}
	if count != 0 || len(details) != 0 {
		t.Errorf("count, details = %d, %v; want nothing removed", count, details)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("warnings = %v, want none for a vanished candidate", ui.WarnCalls)
	}
}

// TestPruneDockerImagesKeepsSweepingPastACandidateItKeeps pins that a candidate
// the deletion-time guard keeps (here: retagged after the list, or vanished) does
// not end the sweep: the eligible candidates listed after it are still removed
// and reported.
func TestPruneDockerImagesKeepsSweepingPastACandidateItKeeps(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	old := time.Now().Add(-48 * time.Hour)
	var removedIDs []string
	mock := &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			return mobyclient.ImageListResult{Items: []imagetypes.Summary{
				managedDanglingImage("sha256:retagged", old),
				managedDanglingImage("sha256:vanished", old),
				managedDanglingImage("sha256:eligible", old),
			}}, nil
		},
		ImageInspectFn: func(_ context.Context, id string, _ ...mobyclient.ImageInspectOption) (mobyclient.ImageInspectResult, error) {
			switch id {
			case "sha256:retagged":
				var inspect mobyclient.ImageInspectResult
				inspect.RepoTags = []string{"example/project:latest"}
				return inspect, nil
			case "sha256:vanished":
				return mobyclient.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
			}
			return mobyclient.ImageInspectResult{}, nil
		},
		ImageRemoveFn: func(_ context.Context, id string, _ mobyclient.ImageRemoveOptions) (mobyclient.ImageRemoveResult, error) {
			removedIDs = append(removedIDs, id)
			return mobyclient.ImageRemoveResult{}, nil
		},
	}
	count, details, err := pruneDockerImages(context.Background(), mock, 24*time.Hour, false, &termiotest.Mock{}, false)
	if err != nil {
		t.Fatalf("pruneDockerImages: %v", err)
	}
	if count != 1 {
		t.Errorf("count = %d, want 1 (only the eligible candidate)", count)
	}
	if len(details) != 1 || details[0].Name != "sha256:eligible" {
		t.Errorf("details = %v, want only the eligible candidate", details)
	}
	if diff := cmp.Diff([]string{"sha256:eligible"}, removedIDs, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf(
			"ImageRemove ids = %v, want only the candidate after the kept ones (-want +got):\n%s",
			removedIDs,
			diff,
		)
	}
}

// TestPruneDockerImagesWarnsAndContinuesWhenARemovalFails pins the partial
// sweep: a failing removal is warned about and skipped, while the other
// candidates are still removed and reported.
func TestPruneDockerImagesWarnsAndContinuesWhenARemovalFails(t *testing.T) {
	for name, verboseInUse := range map[string]bool{"explicit prune": false, "auto-prune": true} {
		t.Run(name, func(t *testing.T) {
			assertRemovalFailureWarns(t, verboseInUse)
		})
	}
}

// assertRemovalFailureWarns runs a sweep whose one removal fails for a reason
// other than the image being in use.
func assertRemovalFailureWarns(t *testing.T, verboseInUse bool) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	old := time.Now().Add(-48 * time.Hour)
	ui := &termiotest.Mock{}
	mock := &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			return mobyclient.ImageListResult{Items: []imagetypes.Summary{
				managedDanglingImage("sha256:fails", old),
				managedDanglingImage("sha256:removed", old),
			}}, nil
		},
		ImageRemoveFn: func(_ context.Context, id string, _ mobyclient.ImageRemoveOptions) (mobyclient.ImageRemoveResult, error) {
			if id == "sha256:fails" {
				return mobyclient.ImageRemoveResult{}, errBoom
			}
			return mobyclient.ImageRemoveResult{}, nil
		},
	}
	count, details, err := pruneDockerImages(context.Background(), mock, 24*time.Hour, false, ui, verboseInUse)
	if err != nil {
		t.Fatalf("pruneDockerImages: %v", err)
	}
	if count != 1 {
		t.Errorf("count = %d, want 1", count)
	}
	if len(details) != 1 || details[0].Name != "sha256:removed" {
		t.Errorf("details = %v, want only the removed image", details)
	}
	if !slices.ContainsFunc(ui.WarnCalls, func(warn string) bool {
		return strings.Contains(warn, "sha256:fails") && strings.Contains(warn, errBoom.Error())
	}) {
		t.Errorf("warnings = %v, want one naming the failed removal", ui.WarnCalls)
	}
}

// TestPruneDockerImagesLogsInUseConflictVerboselyAndContinues pins that an
// image still in use is an expected skip during a verbose (auto-prune) sweep:
// the conflict is logged verbosely without a phase warning, and the remaining
// candidates are still removed.
func TestPruneDockerImagesLogsInUseConflictVerboselyAndContinues(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	old := time.Now().Add(-48 * time.Hour)
	ui := &termiotest.Mock{}
	conflict := cerrdefs.ErrConflict.WithMessage(
		"conflict: unable to delete sha256:inuse - image is being used by stopped container abc",
	)
	mock := &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			return mobyclient.ImageListResult{Items: []imagetypes.Summary{
				managedDanglingImage("sha256:inuse", old),
				managedDanglingImage("sha256:removed", old),
			}}, nil
		},
		ImageRemoveFn: func(_ context.Context, id string, _ mobyclient.ImageRemoveOptions) (mobyclient.ImageRemoveResult, error) {
			if id == "sha256:inuse" {
				return mobyclient.ImageRemoveResult{}, conflict
			}
			return mobyclient.ImageRemoveResult{}, nil
		},
	}
	count, details, err := pruneDockerImages(context.Background(), mock, 24*time.Hour, false, ui, true)
	if err != nil {
		t.Fatalf("pruneDockerImages: %v", err)
	}
	if count != 1 {
		t.Errorf("count = %d, want 1 (only the removable candidate)", count)
	}
	gotNames := make([]string, 0, len(details))
	for _, detail := range details {
		gotNames = append(gotNames, detail.Name)
	}
	if diff := cmp.Diff([]string{"sha256:removed"}, gotNames, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("details = %v, want only the removed image (-want +got):\n%s", details, diff)
	}
	if diff := cmp.Diff([]string(nil), ui.WarnCalls, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("warnings = %v, want none for an in-use skip (-want +got):\n%s", ui.WarnCalls, diff)
	}
	if !slices.ContainsFunc(ui.VerboseCalls, func(line string) bool {
		return strings.Contains(line, "sha256:inuse") && strings.Contains(line, "image is being used")
	}) {
		t.Errorf("verbose calls = %v, want the in-use conflict named", ui.VerboseCalls)
	}
}

// TestPruneImagesWarnsOnInUseDockerConflict pins that the explicit image prune
// still tells the user about an in-use conflict rather than only logging it
// verbosely.
func TestPruneImagesWarnsOnInUseDockerConflict(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	old := time.Now().Add(-48 * time.Hour)
	conflict := cerrdefs.ErrConflict.WithMessage(
		"conflict: unable to delete sha256:inuse - image is being used by stopped container abc",
	)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			return mobyclient.ImageListResult{Items: []imagetypes.Summary{
				managedDanglingImage("sha256:inuse", old),
			}}, nil
		},
		ImageRemoveFn: func(context.Context, string, mobyclient.ImageRemoveOptions) (mobyclient.ImageRemoveResult, error) {
			return mobyclient.ImageRemoveResult{}, conflict
		},
	})
	ui := &termiotest.Mock{}
	report, err := PruneImages(context.Background(), docker.Get(), PruneState{}, false, ui)
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if report.DockerImagesPruned != 0 {
		t.Errorf("DockerImagesPruned = %d, want 0", report.DockerImagesPruned)
	}
	if !slices.ContainsFunc(ui.WarnCalls, func(warn string) bool {
		return strings.Contains(warn, "sha256:inuse") && strings.Contains(warn, "image is being used")
	}) {
		t.Errorf("warnings = %v, want a warning naming the in-use image", ui.WarnCalls)
	}
}

// TestPruneDockerImagesReportsDetails pins the StaleEntry shape a docker
// candidate produces: Type StaleTypeDockerImage, Name = image id, no slug, and
// StaleFor measured from Created.
func TestPruneDockerImagesReportsDetails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	created := time.Now().Add(-48 * time.Hour)
	mock := &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			return mobyclient.ImageListResult{Items: []imagetypes.Summary{
				managedDanglingImage("sha256:reported", created),
			}}, nil
		},
	}
	count, details, err := pruneDockerImages(context.Background(), mock, 24*time.Hour, false, &termiotest.Mock{}, false)
	if err != nil {
		t.Fatalf("pruneDockerImages: %v", err)
	}
	if count != 1 {
		t.Errorf("count = %d, want 1", count)
	}
	if len(details) != 1 {
		t.Fatalf("details = %v, want one entry", details)
	}
	entry := details[0]
	if entry.Type != StaleTypeDockerImage {
		t.Errorf("Type = %v, want StaleTypeDockerImage", entry.Type)
	}
	if entry.Name != "sha256:reported" {
		t.Errorf("Name = %q, want the image id", entry.Name)
	}
	if entry.Slug != "" {
		t.Errorf("Slug = %q, want empty for a docker image", entry.Slug)
	}
	if entry.StaleFor < 47*time.Hour || entry.StaleFor > 49*time.Hour {
		t.Errorf("StaleFor = %v, want ~48h from Created", entry.StaleFor)
	}
}

// TestPruneDockerImagesHonorsAge pins that a fresh managed dangling image is not
// a candidate: it is neither inspected nor removed.
func TestPruneDockerImagesHonorsAge(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	age := 24 * time.Hour
	var listed mobyclient.ImageListOptions
	var removedIDs []string
	mock := &dockertest.MockDockerClient{
		ImageListFn: func(_ context.Context, opts mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			listed = opts
			return mobyclient.ImageListResult{Items: []imagetypes.Summary{
				managedDanglingImage("sha256:fresh", time.Now()),
				managedDanglingImage("sha256:old", time.Now().Add(-48*time.Hour)),
			}}, nil
		},
		ImageRemoveFn: func(_ context.Context, id string, _ mobyclient.ImageRemoveOptions) (mobyclient.ImageRemoveResult, error) {
			removedIDs = append(removedIDs, id)
			return mobyclient.ImageRemoveResult{}, nil
		},
	}
	count, details, err := pruneDockerImages(context.Background(), mock, age, false, &termiotest.Mock{}, false)
	if err != nil {
		t.Fatalf("pruneDockerImages: %v", err)
	}
	if count != 1 {
		t.Errorf("count = %d, want 1 (only the aged candidate)", count)
	}
	if len(details) != 1 || details[0].Name != "sha256:old" {
		t.Errorf("details = %v, want only the aged candidate", details)
	}
	if diff := cmp.Diff([]string{"sha256:old"}, removedIDs, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("ImageRemove ids = %v, want only the aged candidate (-want +got):\n%s", removedIDs, diff)
	}
	if !listed.Filters["dangling"]["true"] {
		t.Errorf("ImageList filters = %v, want dangling=true", listed.Filters)
	}
}

// TestPruneDockerImagesListErrorReturnsError pins that a failed candidate list
// fails the phase with no count and no details.
func TestPruneDockerImagesListErrorReturnsError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	mock := &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			return mobyclient.ImageListResult{}, errBoom
		},
	}
	count, details, err := pruneDockerImages(context.Background(), mock, 24*time.Hour, false, &termiotest.Mock{}, false)
	if !errors.Is(err, errBoom) {
		t.Fatalf("expected the list error, got %v", err)
	}
	if count != 0 || len(details) != 0 {
		t.Errorf("count, details = %d, %v; want zero on a failed list", count, details)
	}
}

func deletedImagesDockerMock(n int) *dockertest.MockDockerClient {
	items := make([]imagetypes.Summary, n)
	for i := range n {
		items[i] = managedDanglingImage(fmt.Sprintf("sha256:deleted%d", i), time.Now().Add(-48*time.Hour))
	}
	return &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			return mobyclient.ImageListResult{Items: items}, nil
		},
	}
}

// TestPruneImagesIncludesDockerDetailsInReport pins that the docker images a
// prune deleted are folded into the report's details, alongside the msb-image
// entries, so the rendered report names every reclaimed image.
func TestPruneImagesIncludesDockerDetailsInReport(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	dockertest.WithDockerMock(t, deletedImagesDockerMock(2))

	r, err := PruneImages(context.Background(), docker.Get(), PruneState{}, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	dockerDetails := 0
	for _, detail := range r.Details {
		if detail.Type == StaleTypeDockerImage {
			dockerDetails++
		}
	}
	if dockerDetails != 2 {
		t.Errorf("docker entries in Details = %d, want 2 (details = %v)", dockerDetails, r.Details)
	}
}

// TestPruneDockerImagesExcludesFreshManagedImages pins the age rule on the
// candidate predicate directly: a managed, dangling image newer than the age is
// not a candidate, even on a dry-run that lists rather than prunes.
func TestPruneDockerImagesExcludesFreshManagedImages(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	mock := &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			return mobyclient.ImageListResult{Items: []imagetypes.Summary{
				managedDanglingImage("sha256:fresh", time.Now()),
			}}, nil
		},
	}
	count, details, err := pruneDockerImages(context.Background(), mock, 24*time.Hour, true, &termiotest.Mock{}, false)
	if err != nil {
		t.Fatalf("pruneDockerImages: %v", err)
	}
	if count != 0 {
		t.Errorf("count = %d, want 0 for a fresh managed image", count)
	}
	if len(details) != 0 {
		t.Errorf("details = %v, want none for a fresh managed image", details)
	}
}

// TestPruneImagesNativeSweepSparesRetainedRefs pins that the runtime's
// image-data prune, which drops every ref whose manifest no sandbox holds, runs
// only when it cannot take a runner ref the launcher retained.
func TestPruneImagesNativeSweepSparesRetainedRefs(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		held    = "agents-sandbox/runner-held-1mjusbm3wikhb0:opencode-latest"
		recent  = "agents-sandbox/runner-idle-1mjusbm3wikhb0:opencode-latest"
		surplus = "agents-sandbox/runner-gone-1mjusbm3wikhb0:orphan"
		foreign = "manually-loaded:latest"
	)
	ref := func(name, manifestDigest string) msb.ImageHandle {
		return msbtest.MockImageHandle{
			Reference_:      name,
			ManifestDigest_: manifestDigest,
			LastUsedAt_:     time.Now().Add(-time.Hour),
		}
	}
	tests := []struct {
		name      string
		images    []msb.ImageHandle
		removeErr error
		wantSweep bool
	}{
		{
			name:      "retained ref no sandbox holds",
			images:    []msb.ImageHandle{ref(held, "sha256:a"), ref(recent, "sha256:b")},
			wantSweep: false,
		},
		{
			name:      "every retained ref is held",
			images:    []msb.ImageHandle{ref(held, "sha256:a"), ref(surplus, "sha256:b")},
			wantSweep: true,
		},
		{
			name:      "retained ref shares a held manifest",
			images:    []msb.ImageHandle{ref(held, "sha256:a"), ref(recent, "sha256:a")},
			wantSweep: true,
		},
		{
			name:      "a held ref needs no manifest digest",
			images:    []msb.ImageHandle{ref(held, "")},
			wantSweep: true,
		},
		{
			name:      "unknown manifests match nothing",
			images:    []msb.ImageHandle{ref(held, ""), ref(recent, "")},
			wantSweep: false,
		},
		{
			name:      "a ref that failed to be removed survives unheld",
			images:    []msb.ImageHandle{ref(surplus, "sha256:b")},
			removeErr: errors.New("in use"),
			wantSweep: false,
		},
		{
			name:      "foreign ref does not hold the sweep back",
			images:    []msb.ImageHandle{ref(foreign, "sha256:c")},
			wantSweep: true,
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			swept := false
			msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
				Images: testCase.images,
				ImageRemoveFn: func(context.Context, string, bool) error {
					return testCase.removeErr
				},
				ImagePruneFn: func(context.Context) (*msb.ImagePruneReport, error) {
					swept = true
					return &msb.ImagePruneReport{}, nil
				},
			})
			dockertest.WithNoopDockerMock(t)
			pruneState := PruneState{
				Age: 24 * time.Hour,
				ToKeep: map[state.Key]msb.SandboxHandle{
					{Slug: "held-1mjusbm3wikhb0", Agent: "opencode"}: &msbtest.MockSandboxHandle{Image_: held},
				},
			}

			_, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{})
			if err != nil {
				t.Fatalf("PruneImages: %v", err)
			}
			if swept != testCase.wantSweep {
				t.Errorf("native sweep ran = %v, want %v", swept, testCase.wantSweep)
			}
		})
	}
}

// TestPruneImagesRetainedKeyDefersNativeSweepEvenWhenSpared pins that a retained
// key defers the sweep on its own: a run may still be loading the image it
// retains, which no listed ref can show.
func TestPruneImagesRetainedKeyDefersNativeSweepEvenWhenSpared(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const held = "agents-sandbox/runner-held-1mjusbm3wikhb0:opencode-latest"
	key := state.Key{Slug: "held-1mjusbm3wikhb0", Agent: "opencode"}
	swept := false
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{msbtest.MockImageHandle{Reference_: held, ManifestDigest_: "sha256:a"}},
		ImagePruneFn: func(context.Context) (*msb.ImagePruneReport, error) {
			swept = true
			return &msb.ImagePruneReport{}, nil
		},
	})
	dockertest.WithNoopDockerMock(t)
	pruneState := PruneState{
		ToKeep:     map[state.Key]msb.SandboxHandle{key: &msbtest.MockSandboxHandle{Image_: held}},
		RetainKeys: map[state.Key]struct{}{key: {}},
	}

	if _, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{}); err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if swept {
		t.Error("a retained key must defer the native sweep even when it would spare every retained ref")
	}
}

func seedPendingImage(t *testing.T, k state.Key, pending state.PendingImage) {
	t.Helper()
	if err := state.WritePendingImage(k, pending); err != nil {
		t.Fatalf("WritePendingImage(%+v): %v", k, err)
	}
}

func TestPruneImagesRetainsBuildingKeyImagesAndSkipsDockerSweep(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		slug      = "proj-1mjusbm3wikhb0"
		otherSlug = "other-1mjusbm3wikhb0"
	)
	key := state.Key{Slug: slug, Agent: "opencode"}
	old := time.Now().Add(-48 * time.Hour)
	seedPendingImage(t, key, state.PendingImage{
		Status:    state.PendingImageStatusBuilding,
		CreatedAt: time.Now(),
	})
	client := &msbtest.MockMsbClient{Images: []msb.ImageHandle{
		&msbtest.MockImageHandle{
			Reference_: "agents-sandbox/runner-" + slug + ":opencode-latest",
			CreatedAt_: old,
		},
		&msbtest.MockImageHandle{
			Reference_: slug + ":opencode.9f2c1a7b4d6e0f31",
			CreatedAt_: old,
		},
		&msbtest.MockImageHandle{
			Reference_: "agents-sandbox/runner-" + otherSlug + ":opencode-latest",
			CreatedAt_: old,
		},
	}}
	msbtest.WithMsbMock(t, client)
	dockerListed := false
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			dockerListed = true
			return mobyclient.ImageListResult{}, nil
		},
	})

	pruneState, err := buildPruneState(context.Background(), 24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	r, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 1 {
		t.Errorf("MSBImagesPruned = %d, want 1 (only another key's image)", r.MSBImagesPruned)
	}
	if len(client.RemovedImages) != 1 ||
		client.RemovedImages[0].Ref != "agents-sandbox/runner-"+otherSlug+":opencode-latest" {
		t.Errorf("RemovedImages = %v, want only another key's image", client.RemovedImages)
	}
	if dockerListed {
		t.Error("pruneDockerImages must be skipped while a building pending marker is live")
	}
	if r.DockerImagesPruned != 0 {
		t.Errorf("DockerImagesPruned = %d, want 0", r.DockerImagesPruned)
	}
	if _, err := state.ReadPendingImage(key); err != nil {
		t.Errorf("live building marker was cleared: %v", err)
	}
}

func TestPruneImagesDefersDockerSweepWhileJobLockHeldWithCompletedMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "proj-1mjusbm3wikhb0"
	key := state.Key{Slug: slug, Agent: "opencode"}
	pendingRef := slug + ":opencode.9f2c1a7b4d6e0f31"
	surplusRef := slug + ":opencode.0011223344556677"
	old := time.Now().Add(-48 * time.Hour)
	releaseJob, acquired, err := state.TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	defer releaseJob()
	seedPendingImage(t, key, state.PendingImage{
		Status:    state.PendingImageStatusBuilt,
		Ref:       pendingRef,
		CreatedAt: old,
	})
	client := &msbtest.MockMsbClient{Images: []msb.ImageHandle{
		&msbtest.MockImageHandle{Reference_: pendingRef, CreatedAt_: old},
		&msbtest.MockImageHandle{Reference_: surplusRef, CreatedAt_: old},
	}}
	msbtest.WithMsbMock(t, client)
	dockerListed := false
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			dockerListed = true
			return mobyclient.ImageListResult{}, nil
		},
	})
	pruneState, err := buildPruneState(context.Background(), 24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	r, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if dockerListed {
		t.Error("pruneDockerImages must be skipped while a background-job lock is held")
	}
	if r.DockerImagesPruned != 0 {
		t.Errorf("DockerImagesPruned = %d, want 0", r.DockerImagesPruned)
	}
	if len(client.RemovedImages) != 1 || client.RemovedImages[0].Ref != surplusRef {
		t.Errorf("RemovedImages = %v, want only %s", client.RemovedImages, surplusRef)
	}
	marker, err := state.ReadPendingImage(key)
	if err != nil {
		t.Fatalf("completed marker was cleared: %v", err)
	}
	if marker.Status != state.PendingImageStatusBuilt || marker.Ref != pendingRef {
		t.Errorf("pending marker = %+v, want completed built marker preserved", marker)
	}
}

func TestPruneImagesRetainsBuiltAndLoadedPendingRef(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	for _, status := range []string{
		state.PendingImageStatusBuilt,
		state.PendingImageStatusLoaded,
	} {
		t.Run(status, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			const slug = "proj-1mjusbm3wikhb0"
			key := state.Key{Slug: slug, Agent: "opencode"}
			pendingRef := slug + ":opencode.9f2c1a7b4d6e0f31"
			surplusRef := slug + ":opencode.0011223344556677"
			old := time.Now().Add(-48 * time.Hour)
			seedPendingImage(t, key, state.PendingImage{
				Status:    status,
				Ref:       pendingRef,
				CreatedAt: time.Now(),
			})
			client := &msbtest.MockMsbClient{Images: []msb.ImageHandle{
				&msbtest.MockImageHandle{Reference_: pendingRef, CreatedAt_: old},
				&msbtest.MockImageHandle{Reference_: surplusRef, CreatedAt_: old},
			}}
			msbtest.WithMsbMock(t, client)
			dockertest.WithNoopDockerMock(t)

			pruneState, err := buildPruneState(context.Background(), 24*time.Hour)
			if err != nil {
				t.Fatalf("buildPruneState: %v", err)
			}
			r, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{})
			if err != nil {
				t.Fatalf("PruneImages: %v", err)
			}
			if r.MSBImagesPruned != 1 {
				t.Errorf("MSBImagesPruned = %d, want 1 (only the other aged ref)", r.MSBImagesPruned)
			}
			if len(client.RemovedImages) != 1 || client.RemovedImages[0].Ref != surplusRef {
				t.Errorf("RemovedImages = %v, want only %s", client.RemovedImages, surplusRef)
			}
			if _, err := state.ReadPendingImage(key); err != nil {
				t.Errorf("live %s marker was cleared: %v", status, err)
			}
		})
	}
}

func TestPruneImagesExpiresOldPendingMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "proj-1mjusbm3wikhb0"
	key := state.Key{Slug: slug, Agent: "opencode"}
	pendingRef := slug + ":opencode.9f2c1a7b4d6e0f31"
	old := time.Now().Add(-48 * time.Hour)
	seedPendingImage(t, key, state.PendingImage{
		Status:    state.PendingImageStatusBuilt,
		Ref:       pendingRef,
		CreatedAt: old,
	})
	client := &msbtest.MockMsbClient{Images: []msb.ImageHandle{
		&msbtest.MockImageHandle{Reference_: pendingRef, CreatedAt_: old},
	}}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)

	pruneState, err := buildPruneState(context.Background(), 24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	dryReport, err := PruneImages(context.Background(), docker.Get(), pruneState, true, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages dry run: %v", err)
	}
	if dryReport.MSBImagesPruned != 1 {
		t.Errorf("dry-run MSBImagesPruned = %d, want 1 (expired marker stops retaining)", dryReport.MSBImagesPruned)
	}
	if len(client.RemovedImages) != 0 {
		t.Errorf("dry run removed images: %v", client.RemovedImages)
	}
	if _, err := state.ReadPendingImage(key); err != nil {
		t.Fatalf("dry run cleared pending marker: %v", err)
	}

	report, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if report.MSBImagesPruned != 1 {
		t.Errorf("MSBImagesPruned = %d, want 1", report.MSBImagesPruned)
	}
	if len(client.RemovedImages) != 1 || client.RemovedImages[0].Ref != pendingRef {
		t.Errorf("RemovedImages = %v, want %s", client.RemovedImages, pendingRef)
	}
	if _, err := state.ReadPendingImage(key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("ReadPendingImage after prune error = %v, want ErrPendingImageNotFound", err)
	}
	if _, err := os.Stat(state.PendingImagePath(key)); !os.IsNotExist(err) {
		t.Errorf("expired marker file still exists: %v", err)
	}
}

func TestPruneImagesDefersNativePruneWhilePendingMarkerLive(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Run("live marker defers native prune", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
		seedPendingImage(t, key, state.PendingImage{
			Status:    state.PendingImageStatusBuilding,
			CreatedAt: time.Now(),
		})
		nativeCalls := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			ImagePruneFn: func(context.Context) (*msb.ImagePruneReport, error) {
				nativeCalls++
				return &msb.ImagePruneReport{}, nil
			},
		})
		dockertest.WithNoopDockerMock(t)

		pruneState, err := buildPruneState(context.Background(), 24*time.Hour)
		if err != nil {
			t.Fatalf("buildPruneState: %v", err)
		}
		if _, err := PruneImages(
			context.Background(),
			docker.Get(),
			pruneState,
			false,
			&termiotest.Mock{},
		); err != nil {
			t.Fatalf("PruneImages: %v", err)
		}
		if nativeCalls != 0 {
			t.Errorf("native ImagePrune calls = %d, want 0 while a live pending marker exists", nativeCalls)
		}
	})

	t.Run("expired marker allows native prune", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
		seedPendingImage(t, key, state.PendingImage{
			Status:    state.PendingImageStatusBuilt,
			CreatedAt: time.Now().Add(-48 * time.Hour),
		})
		nativeCalls := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			ImagePruneFn: func(context.Context) (*msb.ImagePruneReport, error) {
				nativeCalls++
				return &msb.ImagePruneReport{}, nil
			},
		})
		dockertest.WithNoopDockerMock(t)

		pruneState, err := buildPruneState(context.Background(), 24*time.Hour)
		if err != nil {
			t.Fatalf("buildPruneState: %v", err)
		}
		if _, err := PruneImages(
			context.Background(),
			docker.Get(),
			pruneState,
			false,
			&termiotest.Mock{},
		); err != nil {
			t.Fatalf("PruneImages: %v", err)
		}
		if nativeCalls != 1 {
			t.Errorf("native ImagePrune calls = %d, want 1 after the marker expired", nativeCalls)
		}
		if _, err := state.ReadPendingImage(key); !errors.Is(err, state.ErrPendingImageNotFound) {
			t.Errorf("expired marker was not cleared: %v", err)
		}
	})

	t.Run("cleared marker allows native prune", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
		seedPendingImage(t, key, state.PendingImage{
			Status:    state.PendingImageStatusBuilding,
			CreatedAt: time.Now(),
		})
		if err := state.ClearPendingImage(key); err != nil {
			t.Fatalf("ClearPendingImage: %v", err)
		}
		nativeCalls := 0
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			ImagePruneFn: func(context.Context) (*msb.ImagePruneReport, error) {
				nativeCalls++
				return &msb.ImagePruneReport{}, nil
			},
		})
		dockertest.WithNoopDockerMock(t)

		pruneState, err := buildPruneState(context.Background(), 24*time.Hour)
		if err != nil {
			t.Fatalf("buildPruneState: %v", err)
		}
		if _, err := PruneImages(
			context.Background(),
			docker.Get(),
			pruneState,
			false,
			&termiotest.Mock{},
		); err != nil {
			t.Fatalf("PruneImages: %v", err)
		}
		if nativeCalls != 1 {
			t.Errorf("native ImagePrune calls = %d, want 1 once the marker is gone", nativeCalls)
		}
	})
}

func TestWarnPendingImageClearErrorsReportsEveryError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	warnPendingImageClearErrors(
		context.Background(),
		ui,
		[]error{errors.New("first boom"), errors.New("second boom")},
	)
	joined := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(joined, "first boom") || !strings.Contains(joined, "second boom") {
		t.Errorf("WarnCalls = %v, want both clear failures reported", ui.WarnCalls)
	}
}

func TestPruneImagesRefreshesPendingMarkersUnderLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "proj-1mjusbm3wikhb0"
	key := state.Key{Slug: slug, Agent: "opencode"}
	old := time.Now().Add(-48 * time.Hour)
	client := &msbtest.MockMsbClient{Images: []msb.ImageHandle{
		&msbtest.MockImageHandle{
			Reference_: "agents-sandbox/runner-" + slug + ":opencode-latest",
			CreatedAt_: old,
		},
	}}
	nativeCalls := 0
	client.ImagePruneFn = func(context.Context) (*msb.ImagePruneReport, error) {
		nativeCalls++
		return &msb.ImagePruneReport{}, nil
	}
	msbtest.WithMsbMock(t, client)
	dockerListed := false
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			dockerListed = true
			return mobyclient.ImageListResult{}, nil
		},
	})

	pruneState, err := buildPruneState(context.Background(), 24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	// A background job reserves after buildPruneState snapshotted no markers.
	seedPendingImage(t, key, state.PendingImage{
		Status: state.PendingImageStatusBuilding, CreatedAt: time.Now(),
	})

	r, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 0 || len(client.RemovedImages) != 0 {
		t.Errorf("PruneImages removed %d images (%v), want the late reservation to retain its key",
			r.MSBImagesPruned, client.RemovedImages)
	}
	if nativeCalls != 0 {
		t.Errorf("native ImagePrune calls = %d, want 0 while a late building marker is live", nativeCalls)
	}
	if dockerListed {
		t.Error("docker sweep ran despite the late live building marker")
	}
}

func TestPruneImagesRefreshesLiveJobKeysUnderLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "proj-1mjusbm3wikhb0"
	key := state.Key{Slug: slug, Agent: "opencode"}
	old := time.Now().Add(-48 * time.Hour)
	ref := slug + ":opencode.9f2c1a7b4d6e0f31"
	seedPendingImage(t, key, state.PendingImage{
		Status: state.PendingImageStatusBuilding, CreatedAt: old,
	})
	release, acquired, err := state.TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	defer release()
	client := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			&msbtest.MockImageHandle{Reference_: ref, CreatedAt_: old},
		},
	}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)

	// Pass a stale snapshot with no live-job keys: the under-lock refresh must
	// observe the held job lock itself and retain the expired building marker.
	r, err := PruneImages(
		context.Background(), docker.Get(), PruneState{Age: 24 * time.Hour}, false, &termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 0 || len(client.RemovedImages) != 0 {
		t.Errorf("pruned %d images %v, want the under-lock live job to retain refs",
			r.MSBImagesPruned, client.RemovedImages)
	}
}

func TestPruneImagesDryRunWritesNoLocks(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
	seedPendingImage(t, key, state.PendingImage{
		Status: state.PendingImageStatusBuilt, CreatedAt: time.Now(),
	})
	jobLockPath := filepath.Join(state.ProjectVMLockDir(key), "image-rebuild-job.lock")
	if err := os.RemoveAll(filepath.Dir(jobLockPath)); err != nil {
		t.Fatalf("clear job lock dir: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(configpaths.Get().UserStateDir(), "locks")); err != nil {
		t.Fatalf("clear locks dir: %v", err)
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	dockertest.WithNoopDockerMock(t)

	if _, err := PruneImages(
		context.Background(), docker.Get(), PruneState{Age: time.Hour}, true, &termiotest.Mock{},
	); err != nil {
		t.Fatalf("PruneImages dry run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(configpaths.Get().UserStateDir(), "locks")); !os.IsNotExist(err) {
		t.Errorf("dry run created locks dir (stat err = %v), want no lock writes", err)
	}
	if _, err := os.Stat(jobLockPath); !os.IsNotExist(err) {
		t.Errorf("dry run created job lock file (stat err = %v), want no probe writes", err)
	}
}

func TestPruneImagesLockAndMarkerRefreshErrors(t *testing.T) {
	t.Run("canceled context fails lock acquisition", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := PruneImages(ctx, docker.Get(), PruneState{Age: time.Hour}, false, &termiotest.Mock{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("PruneImages(canceled) error = %v, want context.Canceled", err)
		}
	})

	t.Run("pending marker refresh error returns", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
		path := state.PendingImagePath(key)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("mkdir marker dir: %v", err)
		}
		if err := os.WriteFile(path, []byte("status: [\n"), 0o600); err != nil {
			t.Fatalf("write corrupt marker: %v", err)
		}
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
		dockertest.WithNoopDockerMock(t)
		_, err := PruneImages(context.Background(), docker.Get(), PruneState{Age: time.Hour}, false, &termiotest.Mock{})
		if err == nil {
			t.Fatal("PruneImages error = nil, want pending marker refresh error")
		}
	})
}

func TestPruneImagesTreatsLiveJobWithExpiredMarkerAsLive(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "proj-1mjusbm3wikhb0"
	key := state.Key{Slug: slug, Agent: "opencode"}
	old := time.Now().Add(-48 * time.Hour)
	pendingRef := slug + ":opencode.9f2c1a7b4d6e0f31"
	seedPendingImage(t, key, state.PendingImage{
		Status:    state.PendingImageStatusBuilding,
		CreatedAt: old,
	})
	release, acquired, err := state.TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	defer release()
	client := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			&msbtest.MockImageHandle{Reference_: pendingRef, CreatedAt_: old},
		},
		ImagePruneFn: func(context.Context) (*msb.ImagePruneReport, error) {
			t.Error("native ImagePrune must be deferred while a live job holds the marker lock")
			return &msb.ImagePruneReport{}, nil
		},
	}
	msbtest.WithMsbMock(t, client)
	dockerListed := false
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageListFn: func(context.Context, mobyclient.ImageListOptions) (mobyclient.ImageListResult, error) {
			dockerListed = true
			return mobyclient.ImageListResult{}, nil
		},
	})

	pruneState, err := buildPruneState(context.Background(), 24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	r, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 0 || len(client.RemovedImages) != 0 {
		t.Errorf("pruned %d images %v, want expired building marker with live job to retain key refs",
			r.MSBImagesPruned, client.RemovedImages)
	}
	if dockerListed {
		t.Error("docker image sweep must be skipped while a live building job holds its lock")
	}
	if _, err := state.ReadPendingImage(key); err != nil {
		t.Errorf("live job marker was cleared: %v", err)
	}
}

func TestPruneImagesLiveJobRetainsExpiredBuiltRefAndDefersNativePrune(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "proj-1mjusbm3wikhb0"
	key := state.Key{Slug: slug, Agent: "opencode"}
	old := time.Now().Add(-48 * time.Hour)
	pendingRef := slug + ":opencode.9f2c1a7b4d6e0f31"
	surplusRef := slug + ":opencode.0011223344556677"
	seedPendingImage(t, key, state.PendingImage{
		Status: state.PendingImageStatusBuilt, Ref: pendingRef, CreatedAt: old,
	})
	release, acquired, err := state.TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	defer release()
	client := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			&msbtest.MockImageHandle{Reference_: pendingRef, CreatedAt_: old},
			&msbtest.MockImageHandle{Reference_: surplusRef, CreatedAt_: old},
		},
		ImagePruneFn: func(context.Context) (*msb.ImagePruneReport, error) {
			t.Error("native ImagePrune must be deferred while a live job holds the marker lock")
			return &msb.ImagePruneReport{}, nil
		},
	}
	msbtest.WithMsbMock(t, client)
	dockertest.WithNoopDockerMock(t)

	pruneState, err := buildPruneState(context.Background(), 24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	r, err := PruneImages(context.Background(), docker.Get(), pruneState, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if r.MSBImagesPruned != 1 || len(client.RemovedImages) != 1 ||
		client.RemovedImages[0].Ref != surplusRef {
		t.Errorf("pruned %d images %v, want only %s removed", r.MSBImagesPruned, client.RemovedImages, surplusRef)
	}
	if _, err := state.ReadPendingImage(key); err != nil {
		t.Errorf("live job marker was cleared: %v", err)
	}
}

func TestPruneImagesPropagatesPendingImageJobLockErrorOnRefresh(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
	seedPendingImage(t, key, state.PendingImage{
		Status: state.PendingImageStatusBuilt, CreatedAt: time.Now(),
	})
	lockDir := state.ProjectVMLockDir(key)
	if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
		t.Fatalf("mkdir lock parent: %v", err)
	}
	if err := os.WriteFile(lockDir, []byte("not a dir"), 0o600); err != nil {
		t.Fatalf("write lock dir file: %v", err)
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	dockertest.WithNoopDockerMock(t)

	if _, err := PruneImages(
		context.Background(), docker.Get(), PruneState{Age: time.Hour}, false, &termiotest.Mock{},
	); err == nil {
		t.Fatal("PruneImages error = nil, want pending-image job lock error")
	}
}

func TestPruneImagesPropagatesPendingImageLockEnumerationError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	root := filepath.Dir(filepath.Dir(state.KeyDir(state.Key{Slug: "proj", Agent: "opencode"})))
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("mkdir state root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "locks"), []byte("not a dir"), 0o600); err != nil {
		t.Fatalf("write locks file: %v", err)
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	dockertest.WithNoopDockerMock(t)
	if _, err := PruneImages(
		context.Background(), docker.Get(), PruneState{Age: time.Hour}, true, &termiotest.Mock{},
	); err == nil {
		t.Fatal("PruneImages error = nil, want lock enumeration error")
	}
}
