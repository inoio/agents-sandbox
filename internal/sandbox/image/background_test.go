package image

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/google/go-cmp/cmp"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/client"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

const (
	backgroundTestSlug   = "proj"
	backgroundTestDigest = "sha256:0123456789abcdef000000000000000000000000000000000000000000000000"
)

func backgroundPlan(t *testing.T, a agent.Agent) ImagePlan {
	t.Helper()
	plan, err := PlanImage(
		context.Background(),
		docker.Get(),
		a,
		nil,
		backgroundTestSlug,
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}
	return plan
}

func assertPendingMarker(t *testing.T, got, want state.PendingImage) {
	t.Helper()
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("pending marker = %+v, want %+v (-want +got):\n%s", got, want, diff)
	}
}

// backgroundTestTarget installs mock config paths and returns the common agent,
// slug, and key every materializer test uses.
func backgroundTestTarget(t *testing.T) (agent.Agent, string, state.Key) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	return a, backgroundTestSlug, state.Key{Slug: backgroundTestSlug, Agent: a.Name()}
}

func materializeBackgroundForTest(
	ctx context.Context,
	dclient docker.Client,
	mclient msb.ImageStore,
	job BackgroundJob,
	ui termio.Reporter,
) (BackgroundOutcome, error) {
	release, acquired, err := state.TryAcquirePendingImageJobLock(job.Key)
	if err != nil {
		return BackgroundOutcome{}, fmt.Errorf("acquire background job lock: %w", err)
	}
	if !acquired {
		return BackgroundOutcome{}, fmt.Errorf("background image rebuild for %s/%s: job already running",
			job.Key.Slug, job.Key.Agent)
	}
	return MaterializeBackgroundWithJobLock(ctx, dclient, mclient, job, release, ui)
}

func builtRunnerDockerMock(
	t *testing.T,
	rTag string,
	newDigest string,
	built *bool,
	buildCalls *int,
) *dockertest.MockDockerClient {
	t.Helper()
	return &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if ref != rTag || !*built {
				return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
			}
			return client.ImageInspectResult{
				ID: newDigest,
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{agentVersionLabelKey: testAgentVersion},
					Env:    []string{"PATH=/usr/bin"},
				},
			}, nil
		},
		ImageBuildFn: func(
			_ context.Context, _ io.Reader, _ client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			(*buildCalls)++
			*built = true
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	}
}

func readPendingImage(t *testing.T, key state.Key) state.PendingImage {
	t.Helper()
	marker, err := state.ReadPendingImage(key)
	if err != nil {
		t.Fatalf("ReadPendingImage: %v", err)
	}
	return marker
}

func imageNotFound(ref string) error {
	return &msbSdk.Error{Kind: msbSdk.ErrImageNotFound, Message: "not cached: " + ref}
}

func reporterContains(ui *termiotest.Mock, substr string) bool {
	return slices.ContainsFunc(ui.WarnCalls, func(call string) bool {
		return strings.Contains(call, substr)
	}) || slices.ContainsFunc(ui.VerboseCalls, func(call string) bool {
		return strings.Contains(call, substr)
	})
}

func TestMaterializeBackgroundBuildsLoadsAndUpdatesMarker(t *testing.T) {
	a, slug, key := backgroundTestTarget(t)

	built := false
	buildCalls := 0
	var buildingMarker state.PendingImage
	mock := builtRunnerDockerMock(t, runnerTag(slug, a.Name()), backgroundTestDigest, &built, &buildCalls)
	mock.ImageBuildFn = func(
		_ context.Context, _ io.Reader, _ client.ImageBuildOptions,
	) (client.ImageBuildResult, error) {
		buildCalls++
		marker, err := state.ReadPendingImage(key)
		if err != nil {
			t.Errorf("pending marker during build: %v", err)
		}
		buildingMarker = marker
		built = true
		return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	dockertest.WithDockerMock(t, mock)

	plan := backgroundPlan(t, a)
	if !plan.NeedsBuild {
		t.Fatalf("NeedsBuild = false (reasons %v), want true for the absent image", plan.Reasons)
	}
	wantRef := naming.ContentImageRef(slug, a.Name(), imageContentID(backgroundTestDigest))

	loadCalls := 0
	var builtMarker state.PendingImage
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			return imageNotFound(ref)
		},
		ImageLoadFn: func(_ context.Context, ref string, _ io.Reader) error {
			loadCalls++
			if ref != wantRef {
				t.Errorf("ImageLoad ref = %q, want %q", ref, wantRef)
			}
			marker, err := state.ReadPendingImage(key)
			if err != nil {
				t.Errorf("pending marker during load: %v", err)
			}
			builtMarker = marker
			return nil
		},
	}

	reporter := &termiotest.Mock{}
	job := BackgroundJob{
		Key:          key,
		Plan:         plan,
		AgentVersion: testAgentVersion,
	}
	outcome, err := materializeBackgroundForTest(
		context.Background(), docker.Get(), msbClient, job, reporter,
	)
	if err != nil {
		t.Fatalf("MaterializeBackground: %v", err)
	}
	if !outcome.Built || !outcome.Loaded {
		t.Errorf("outcome Built=%v Loaded=%v, want both true", outcome.Built, outcome.Loaded)
	}
	if outcome.Info.Ref != wantRef {
		t.Errorf("outcome.Info.Ref = %q, want %q", outcome.Info.Ref, wantRef)
	}
	if outcome.Info.Digest != backgroundTestDigest {
		t.Errorf("outcome.Info.Digest = %q, want %q", outcome.Info.Digest, backgroundTestDigest)
	}
	if buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1", buildCalls)
	}
	if loadCalls != 1 {
		t.Errorf("msb load calls = %d, want 1", loadCalls)
	}
	if len(msbClient.RemovedImages) != 0 {
		t.Errorf("RemovedImages = %+v, want none after a successful load", msbClient.RemovedImages)
	}
	if len(reporter.SpinnerCalls) != 0 || reporter.SpinnerStops != 0 || len(reporter.SpinnerStopErrors) != 0 {
		t.Errorf(
			"spinner activity = (calls %v, stops %d, errors %v), want none for background progress",
			reporter.SpinnerCalls,
			reporter.SpinnerStops,
			reporter.SpinnerStopErrors,
		)
	}

	if buildingMarker.CreatedAt.IsZero() {
		t.Fatal("marker CreatedAt is zero, want the reservation time")
	}
	assertPendingMarker(t, buildingMarker, state.PendingImage{
		Status:          state.PendingImageStatusBuilding,
		SourceSignature: plan.DockerfileID,
		AgentVersion:    testAgentVersion,
		CreatedAt:       buildingMarker.CreatedAt,
	})
	if !builtMarker.CreatedAt.After(buildingMarker.CreatedAt) {
		t.Errorf("built marker CreatedAt = %v, want refreshed after %v",
			builtMarker.CreatedAt, buildingMarker.CreatedAt)
	}
	assertPendingMarker(t, builtMarker, state.PendingImage{
		Status:          state.PendingImageStatusBuilt,
		SourceSignature: plan.DockerfileID,
		AgentVersion:    testAgentVersion,
		Digest:          backgroundTestDigest,
		Ref:             wantRef,
		CreatedAt:       builtMarker.CreatedAt,
	})
	loadedMarker := readPendingImage(t, key)
	if !loadedMarker.CreatedAt.After(builtMarker.CreatedAt) {
		t.Errorf("loaded marker CreatedAt = %v, want refreshed after %v",
			loadedMarker.CreatedAt, builtMarker.CreatedAt)
	}
	assertPendingMarker(t, loadedMarker, state.PendingImage{
		Status:          state.PendingImageStatusLoaded,
		SourceSignature: plan.DockerfileID,
		AgentVersion:    testAgentVersion,
		Digest:          backgroundTestDigest,
		Ref:             wantRef,
		CreatedAt:       loadedMarker.CreatedAt,
	})
}

func TestMaterializeBackgroundRecordsReusedRefBeforeLoad(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cachedRef func(slug, agent string) string
	}{
		{
			name:      "matching cached name ref",
			cachedRef: naming.RunnerImageRef,
		},
		{
			name:      "matching cached legacy ref",
			cachedRef: naming.DockerImageRef,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, slug, key := backgroundTestTarget(t)
			built := false
			buildCalls := 0
			dockertest.WithDockerMock(t, builtRunnerDockerMock(
				t, runnerTag(slug, a.Name()), backgroundTestDigest, &built, &buildCalls,
			))
			plan := backgroundPlan(t, a)
			cachedRef := tc.cachedRef(slug, a.Name())
			contentRef := naming.ContentImageRef(slug, a.Name(), imageContentID(backgroundTestDigest))
			loadCalls := 0
			msbClient := &msbtest.MockMsbClient{
				ImageGetFn: func(_ context.Context, ref string) error {
					if ref == cachedRef {
						return nil
					}
					return imageNotFound(ref)
				},
				ImageInspectFn: func(_ context.Context, ref string) (*msb.ImageConfig, error) {
					if ref == cachedRef {
						return &msb.ImageConfig{Digest: backgroundTestDigest}, nil
					}
					return &msb.ImageConfig{}, nil
				},
				ImageLoadFn: func(context.Context, string, io.Reader) error {
					loadCalls++
					return nil
				},
			}
			job := BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion}

			outcome, err := materializeBackgroundForTest(
				context.Background(), docker.Get(), msbClient, job, &termiotest.Mock{},
			)
			if err != nil {
				t.Fatalf("MaterializeBackground: %v", err)
			}
			if !outcome.Built || !outcome.Loaded {
				t.Errorf("outcome Built=%v Loaded=%v, want both true", outcome.Built, outcome.Loaded)
			}
			if outcome.Info.Ref != cachedRef {
				t.Errorf("outcome.Info.Ref = %q, want cached ref %q", outcome.Info.Ref, cachedRef)
			}
			if outcome.Info.Digest != backgroundTestDigest {
				t.Errorf("outcome.Info.Digest = %q, want %q", outcome.Info.Digest, backgroundTestDigest)
			}
			if loadCalls != 0 {
				t.Errorf("msb load calls = %d, want 0 when the cached content matches", loadCalls)
			}
			if len(msbClient.LoadedImages) != 0 {
				t.Errorf("LoadedImages = %v, want none when the cached content matches", msbClient.LoadedImages)
			}
			marker := readPendingImage(t, key)
			if marker.Status != state.PendingImageStatusLoaded {
				t.Errorf("marker status = %q, want %q", marker.Status, state.PendingImageStatusLoaded)
			}
			if marker.ReusedRef != cachedRef {
				t.Errorf("marker ReusedRef = %q, want reused ref %q", marker.ReusedRef, cachedRef)
			}
			if marker.Ref != cachedRef {
				t.Errorf("marker Ref = %q, want reused ref %q", marker.Ref, cachedRef)
			}
			if marker.Digest != backgroundTestDigest {
				t.Errorf("marker Digest = %q, want %q", marker.Digest, backgroundTestDigest)
			}
			if marker.Ref == contentRef {
				t.Errorf("marker Ref = %q, want it to record the reused ref %q, not the content ref",
					marker.Ref, cachedRef)
			}
		})
	}
}

// TestMaterializeBackgroundUsesReservedReusedRef pins that the background load
// consumes the reference selected and reserved in the pending marker instead of
// scanning the cache again and possibly choosing a different, unprotected ref.
func TestMaterializeBackgroundUsesReservedReusedRef(t *testing.T) {
	a, slug, key := backgroundTestTarget(t)
	built := false
	buildCalls := 0
	dockertest.WithDockerMock(t, builtRunnerDockerMock(
		t, runnerTag(slug, a.Name()), backgroundTestDigest, &built, &buildCalls,
	))
	plan := backgroundPlan(t, a)
	nameRef := naming.RunnerImageRef(slug, a.Name())
	legacyRef := naming.DockerImageRef(slug, a.Name())
	nameLookups := 0
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			switch ref {
			case nameRef:
				nameLookups++
				if nameLookups == 1 {
					return imageNotFound(ref)
				}
				return nil
			case legacyRef:
				return nil
			default:
				return imageNotFound(ref)
			}
		},
		ImageInspectFn: func(_ context.Context, ref string) (*msb.ImageConfig, error) {
			if ref == nameRef || ref == legacyRef {
				return &msb.ImageConfig{Digest: backgroundTestDigest}, nil
			}
			return &msb.ImageConfig{}, nil
		},
		ImageLoadFn: func(context.Context, string, io.Reader) error {
			t.Error("ImageLoad ran despite a reserved reusable ref")
			return nil
		},
	}

	outcome, err := materializeBackgroundForTest(
		context.Background(), docker.Get(), msbClient,
		BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("MaterializeBackground: %v", err)
	}
	if outcome.Info.Ref != legacyRef {
		t.Errorf("outcome.Info.Ref = %q, want the reserved legacy ref %q", outcome.Info.Ref, legacyRef)
	}
	if nameLookups != 1 {
		t.Errorf("name ref lookups = %d, want 1 for reservation selection only", nameLookups)
	}
	marker := readPendingImage(t, key)
	if marker.Status != state.PendingImageStatusLoaded ||
		marker.ReusedRef != legacyRef || marker.Ref != legacyRef {
		t.Errorf("marker = %+v, want loaded reserved legacy ref %q", marker, legacyRef)
	}
}

// TestMaterializeBackgroundReusedRefMarkerFailureFailsClosed pins that a
// marker-protection failure before the load aborts it instead of loading
// without a reused-ref reservation, while keeping the completed build marker.
func TestMaterializeBackgroundReusedRefMarkerFailureFailsClosed(t *testing.T) {
	a, slug, key := backgroundTestTarget(t)
	built := false
	buildCalls := 0
	dockertest.WithDockerMock(t, builtRunnerDockerMock(
		t, runnerTag(slug, a.Name()), backgroundTestDigest, &built, &buildCalls,
	))
	plan := backgroundPlan(t, a)
	writeErr := errors.New("reused marker boom")
	var restore func()
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(context.Context, string) error {
			if restore == nil {
				restore = state.OverrideStateWriteForTest(func(string, []byte) error { return writeErr })
			}
			return imageNotFound("ref")
		},
		ImageLoadFn: func(context.Context, string, io.Reader) error {
			t.Error("ImageLoad ran after reused-ref marker protection failed")
			return nil
		},
	}
	outcome, err := materializeBackgroundForTest(
		context.Background(), docker.Get(), msbClient,
		BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion},
		&termiotest.Mock{},
	)
	if restore != nil {
		defer restore()
	}
	if !errors.Is(err, writeErr) ||
		!strings.Contains(err.Error(), "record reused image ref in pending marker") {
		t.Fatalf("MaterializeBackground error = %v, want wrapped reused-ref marker error %v", err, writeErr)
	}
	var kept *BackgroundBuildKeptError
	if !errors.As(err, &kept) || kept.Operation != "load" {
		t.Errorf("MaterializeBackground error = %v, want a kept-build load error", err)
	}
	if !outcome.Built || outcome.Loaded || outcome.Info.Digest != backgroundTestDigest {
		t.Errorf("outcome = %+v, want Built=true Loaded=false built digest", outcome)
	}
	marker := readPendingImage(t, key)
	if marker.Status != state.PendingImageStatusBuilt {
		t.Errorf("marker status = %q, want %q after reused-ref marker failure",
			marker.Status, state.PendingImageStatusBuilt)
	}
}

// TestMaterializeBackgroundRejectsConcurrentJobForSameKey pins the narrowed
// input domain: one background materialization per key at a time. The test
// helper models the disposition's lock gate and rejects a second job for the
// same key without touching the first job's marker; the first job completes
// normally.
func TestMaterializeBackgroundRejectsConcurrentJobForSameKey(t *testing.T) {
	a, slug, key := backgroundTestTarget(t)
	const digest = "sha256:0123456789abcdef000000000000000000000000000000000000000000000000"
	rTag := runnerTag(slug, a.Name())
	labels := map[string]string{agentVersionLabelKey: testAgentVersion}
	var built atomic.Bool
	var buildCalls atomic.Int32
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if ref != rTag || !built.Load() {
				return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
			}
			return client.ImageInspectResult{
				ID: digest,
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: labels,
					Env:    []string{"PATH=/usr/bin"},
				},
			}, nil
		},
		ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			buildCalls.Add(1)
			close(firstStarted)
			<-releaseFirst
			built.Store(true)
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})
	plan := backgroundPlan(t, a)
	wantRef := naming.ContentImageRef(slug, a.Name(), imageContentID(digest))
	var loadCalls atomic.Int32
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			return imageNotFound(ref)
		},
		ImageLoadFn: func(context.Context, string, io.Reader) error {
			loadCalls.Add(1)
			return nil
		},
	}
	job := BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion}
	type outcome struct {
		result BackgroundOutcome
		err    error
	}
	firstResult := make(chan outcome, 1)
	go func() {
		result, err := materializeBackgroundForTest(
			context.Background(),
			docker.Get(),
			msbClient,
			job,
			&termiotest.Mock{},
		)
		firstResult <- outcome{result: result, err: err}
	}()
	select {
	case <-firstStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first background job did not start building")
	}
	firstMarker := readPendingImage(t, key)
	if firstMarker.Status != state.PendingImageStatusBuilding {
		t.Fatalf("first marker status = %q, want building", firstMarker.Status)
	}

	secondOutcome, secondErr := materializeBackgroundForTest(
		context.Background(), docker.Get(), msbClient, job, &termiotest.Mock{},
	)
	if secondErr == nil || !strings.Contains(secondErr.Error(), "job already running") {
		t.Fatalf("second MaterializeBackground error = %v, want job-already-running error", secondErr)
	}
	if diff := cmp.Diff(BackgroundOutcome{}, secondOutcome); diff != "" {
		t.Errorf("second outcome = %+v, want zero outcome (-want +got):\n%s", secondOutcome, diff)
	}
	markerDuringFirst := readPendingImage(t, key)
	if !pendingImagesEqualForTest(markerDuringFirst, firstMarker) {
		t.Errorf("marker after rejected second job = %+v, want first marker %+v",
			markerDuringFirst, firstMarker)
	}

	close(releaseFirst)
	var firstOutcome outcome
	select {
	case firstOutcome = <-firstResult:
	case <-time.After(5 * time.Second):
		t.Fatal("first background job did not return")
	}
	if firstOutcome.err != nil {
		t.Fatalf("first background job error = %v, want nil", firstOutcome.err)
	}
	if !firstOutcome.result.Built || !firstOutcome.result.Loaded ||
		firstOutcome.result.Info.Ref != wantRef {
		t.Errorf("first outcome = %+v, want built and loaded %q", firstOutcome.result, wantRef)
	}
	if got := buildCalls.Load(); got != 1 {
		t.Errorf("docker build calls = %d, want 1", got)
	}
	if got := loadCalls.Load(); got != 1 {
		t.Errorf("msb load calls = %d, want 1", got)
	}
	finalMarker := readPendingImage(t, key)
	if finalMarker.Status != state.PendingImageStatusLoaded ||
		finalMarker.Digest != digest ||
		finalMarker.Ref != wantRef {
		t.Errorf("final marker = %+v, want loaded %q", finalMarker, wantRef)
	}
}

func pendingImagesEqualForTest(a, b state.PendingImage) bool {
	return a.Status == b.Status &&
		a.SourceSignature == b.SourceSignature &&
		a.AgentVersion == b.AgentVersion &&
		a.Digest == b.Digest &&
		a.Ref == b.Ref &&
		a.CreatedAt.Equal(b.CreatedAt)
}

func TestMaterializeBackgroundBuildFailureClearsMarker(t *testing.T) {
	a, _, key := backgroundTestTarget(t)

	buildErr := errors.New("build boom")
	sawBuilding := false
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
		ImageBuildFn: func(
			_ context.Context, _ io.Reader, _ client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			marker, err := state.ReadPendingImage(key)
			sawBuilding = err == nil && marker.Status == state.PendingImageStatusBuilding
			return client.ImageBuildResult{}, buildErr
		},
	})
	plan := backgroundPlan(t, a)
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error {
			t.Error("ImageGet must not run after a build failure")
			return errors.New("not cached")
		},
		ImageLoadFn: func(_ context.Context, _ string, _ io.Reader) error {
			t.Error("ImageLoad must not run after a build failure")
			return nil
		},
	}
	job := BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion}

	outcome, err := materializeBackgroundForTest(
		context.Background(), docker.Get(), msbClient, job, &termiotest.Mock{},
	)
	if err == nil || !errors.Is(err, buildErr) {
		t.Fatalf("MaterializeBackground error = %v, want it to wrap %v", err, buildErr)
	}
	if outcome.Built || outcome.Loaded {
		t.Errorf("outcome Built=%v Loaded=%v, want both false", outcome.Built, outcome.Loaded)
	}
	if !sawBuilding {
		t.Error("marker was not building when the build ran")
	}
	if _, readErr := state.ReadPendingImage(key); !errors.Is(readErr, state.ErrPendingImageNotFound) {
		t.Errorf("ReadPendingImage after build failure = %v, want ErrPendingImageNotFound", readErr)
	}
}

func TestMaterializeBackgroundBuildCancelClearsMarker(t *testing.T) {
	a, _, key := backgroundTestTarget(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
		ImageBuildFn: func(
			buildCtx context.Context, _ io.Reader, _ client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			cancel()
			return client.ImageBuildResult{}, buildCtx.Err()
		},
	})
	plan := backgroundPlan(t, a)
	msbClient := &msbtest.MockMsbClient{
		ImageLoadFn: func(_ context.Context, _ string, _ io.Reader) error {
			t.Error("ImageLoad must not run after a cancelled build")
			return nil
		},
	}
	job := BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion}

	outcome, err := materializeBackgroundForTest(ctx, docker.Get(), msbClient, job, &termiotest.Mock{})
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("MaterializeBackground error = %v, want it to wrap context.Canceled", err)
	}
	if outcome.Built || outcome.Loaded {
		t.Errorf("outcome Built=%v Loaded=%v, want both false", outcome.Built, outcome.Loaded)
	}
	if _, readErr := state.ReadPendingImage(key); !errors.Is(readErr, state.ErrPendingImageNotFound) {
		t.Errorf("ReadPendingImage after cancelled build = %v, want ErrPendingImageNotFound", readErr)
	}
}

func TestMaterializeBackgroundLoadFailureKeepsBuiltMarker(t *testing.T) {
	a, slug, key := backgroundTestTarget(t)

	built := false
	buildCalls := 0
	dockertest.WithDockerMock(t, builtRunnerDockerMock(
		t, runnerTag(slug, a.Name()), backgroundTestDigest, &built, &buildCalls,
	))
	plan := backgroundPlan(t, a)
	wantRef := naming.ContentImageRef(slug, a.Name(), imageContentID(backgroundTestDigest))

	loadErr := errors.New("load boom")
	loadCalls := 0
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error {
			return imageNotFound("")
		},
		ImageLoadFn: func(_ context.Context, _ string, _ io.Reader) error {
			loadCalls++
			return loadErr
		},
	}
	job := BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion}

	outcome, err := materializeBackgroundForTest(
		context.Background(), docker.Get(), msbClient, job, &termiotest.Mock{},
	)
	if err == nil || !errors.Is(err, loadErr) {
		t.Fatalf("MaterializeBackground error = %v, want it to wrap %v", err, loadErr)
	}
	if !outcome.Built || outcome.Loaded {
		t.Errorf("outcome Built=%v Loaded=%v, want Built=true Loaded=false", outcome.Built, outcome.Loaded)
	}
	if outcome.Info.Digest != backgroundTestDigest {
		t.Errorf("outcome.Info.Digest = %q, want %q", outcome.Info.Digest, backgroundTestDigest)
	}
	if loadCalls != 1 {
		t.Errorf("msb load calls = %d, want 1", loadCalls)
	}

	marker := readPendingImage(t, key)
	if marker.Status != state.PendingImageStatusBuilt {
		t.Errorf("marker status = %q, want %q", marker.Status, state.PendingImageStatusBuilt)
	}
	if marker.SourceSignature != plan.DockerfileID {
		t.Errorf("marker SourceSignature = %q, want %q", marker.SourceSignature, plan.DockerfileID)
	}
	if marker.AgentVersion != testAgentVersion {
		t.Errorf("marker AgentVersion = %q, want %q", marker.AgentVersion, testAgentVersion)
	}
	if marker.Digest != backgroundTestDigest {
		t.Errorf("marker Digest = %q, want %q", marker.Digest, backgroundTestDigest)
	}
	if marker.Ref != wantRef {
		t.Errorf("marker Ref = %q, want %q", marker.Ref, wantRef)
	}
}

func TestMaterializeBackgroundLoadCancelRemovesIncompleteRef(t *testing.T) {
	t.Run("removes the newly created content ref on cancel", func(t *testing.T) {
		a, slug, key := backgroundTestTarget(t)

		built := false
		buildCalls := 0
		dockertest.WithDockerMock(t, builtRunnerDockerMock(
			t, runnerTag(slug, a.Name()), backgroundTestDigest, &built, &buildCalls,
		))
		plan := backgroundPlan(t, a)
		wantRef := naming.ContentImageRef(slug, a.Name(), imageContentID(backgroundTestDigest))

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var removeCtxErr error
		msbClient := &msbtest.MockMsbClient{
			ImageGetFn: func(_ context.Context, ref string) error {
				return imageNotFound(ref)
			},
			ImageLoadFn: func(_ context.Context, _ string, _ io.Reader) error {
				cancel()
				return ctx.Err()
			},
			ImageRemoveFn: func(removeCtx context.Context, _ string, _ bool) error {
				removeCtxErr = removeCtx.Err()
				return nil
			},
		}
		job := BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion}
		reporter := &termiotest.Mock{}

		outcome, err := materializeBackgroundForTest(ctx, docker.Get(), msbClient, job, reporter)
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("MaterializeBackground error = %v, want it to wrap context.Canceled", err)
		}
		var kept *BackgroundBuildKeptError
		if !errors.As(err, &kept) {
			t.Fatalf("MaterializeBackground error = %T (%v), want *BackgroundBuildKeptError", err, err)
		}
		if kept.CancellationOutcome() != "kept completed build for next start" {
			t.Errorf("CancellationOutcome = %q, want kept completed build for next start", kept.CancellationOutcome())
		}
		if !outcome.Built || outcome.Loaded {
			t.Errorf("outcome Built=%v Loaded=%v, want Built=true Loaded=false", outcome.Built, outcome.Loaded)
		}
		if removeCtxErr != nil {
			t.Errorf("ImageRemove context error = %v, want the cleanup to outlive cancellation", removeCtxErr)
		}
		wantRemoved := []msbtest.MockRemoveImageCall{{Ref: wantRef, Force: true}}
		if diff := cmp.Diff(wantRemoved, msbClient.RemovedImages); diff != "" {
			t.Errorf("RemovedImages = %+v, want %+v (-want +got):\n%s", msbClient.RemovedImages, wantRemoved, diff)
		}
		if reporterContains(reporter, "could not remove incomplete image") {
			t.Errorf("reporter warnings = %v, want no removal warning when cleanup succeeded", reporter.WarnCalls)
		}
		if marker := readPendingImage(t, key); marker.Status != state.PendingImageStatusBuilt {
			t.Errorf("marker status = %q, want %q", marker.Status, state.PendingImageStatusBuilt)
		}
	})

	t.Run("never removes an existing candidate ref", func(t *testing.T) {
		a, slug, key := backgroundTestTarget(t)

		built := false
		buildCalls := 0
		dockerMock := builtRunnerDockerMock(
			t, runnerTag(slug, a.Name()), backgroundTestDigest, &built, &buildCalls,
		)
		dockerMock.ImageSaveFn = func(
			_ context.Context, _ []string, _ ...client.ImageSaveOption,
		) (client.ImageSaveResult, error) {
			return io.NopCloser(strings.NewReader("tar")), nil
		}
		dockertest.WithDockerMock(t, dockerMock)
		plan := backgroundPlan(t, a)
		wantRef := naming.ContentImageRef(slug, a.Name(), imageContentID(backgroundTestDigest))
		nameRef := naming.RunnerImageRef(slug, a.Name())

		loadErr := errors.New("load boom")
		msbClient := &msbtest.MockMsbClient{
			ImageGetFn: func(_ context.Context, ref string) error {
				if ref == nameRef {
					return nil
				}
				return imageNotFound(ref)
			},
			ImageInspectFn: func(_ context.Context, ref string) (*msb.ImageConfig, error) {
				if ref == nameRef {
					return &msb.ImageConfig{Digest: "sha256:older"}, nil
				}
				return &msb.ImageConfig{}, nil
			},
			ImageLoadFn: func(_ context.Context, _ string, _ io.Reader) error {
				return loadErr
			},
		}
		job := BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion}

		_, err := materializeBackgroundForTest(
			context.Background(), docker.Get(), msbClient, job, &termiotest.Mock{},
		)
		if err == nil || !errors.Is(err, loadErr) {
			t.Fatalf("MaterializeBackground error = %v, want it to wrap %v", err, loadErr)
		}
		wantRemoved := []msbtest.MockRemoveImageCall{{Ref: wantRef, Force: true}}
		if diff := cmp.Diff(wantRemoved, msbClient.RemovedImages); diff != "" {
			t.Errorf(
				"RemovedImages = %+v, want only the new content ref %+v (-want +got):\n%s",
				msbClient.RemovedImages,
				wantRemoved,
				diff,
			)
		}
		if marker := readPendingImage(t, key); marker.Status != state.PendingImageStatusBuilt {
			t.Errorf("marker status = %q, want %q", marker.Status, state.PendingImageStatusBuilt)
		}
	})

	t.Run("does not remove a target ref that existed before the load", func(t *testing.T) {
		a, slug, key := backgroundTestTarget(t)

		built := false
		buildCalls := 0
		dockerMock := builtRunnerDockerMock(
			t, runnerTag(slug, a.Name()), "", &built, &buildCalls,
		)
		dockerMock.ImageSaveFn = func(
			_ context.Context, _ []string, _ ...client.ImageSaveOption,
		) (client.ImageSaveResult, error) {
			return io.NopCloser(strings.NewReader("tar")), nil
		}
		dockertest.WithDockerMock(t, dockerMock)
		plan := backgroundPlan(t, a)
		nameRef := naming.RunnerImageRef(slug, a.Name())

		loadErr := errors.New("load boom")
		msbClient := &msbtest.MockMsbClient{
			ImageGetFn: func(_ context.Context, ref string) error {
				if ref == nameRef {
					return nil
				}
				return imageNotFound(ref)
			},
			ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
				return &msb.ImageConfig{Digest: "sha256:older"}, nil
			},
			ImageLoadFn: func(_ context.Context, _ string, _ io.Reader) error {
				return loadErr
			},
		}
		job := BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion}

		_, err := materializeBackgroundForTest(
			context.Background(), docker.Get(), msbClient, job, &termiotest.Mock{},
		)
		if err == nil || !errors.Is(err, loadErr) {
			t.Fatalf("MaterializeBackground error = %v, want it to wrap %v", err, loadErr)
		}
		if len(msbClient.RemovedImages) != 0 {
			t.Errorf("RemovedImages = %+v, want none for a pre-existing target ref",
				msbClient.RemovedImages)
		}
		if marker := readPendingImage(t, key); marker.Status != state.PendingImageStatusBuilt {
			t.Errorf("marker status = %q, want %q", marker.Status, state.PendingImageStatusBuilt)
		}
	})

	t.Run("ignores a failed cleanup removal", func(t *testing.T) {
		a, slug, key := backgroundTestTarget(t)

		built := false
		buildCalls := 0
		dockertest.WithDockerMock(t, builtRunnerDockerMock(
			t, runnerTag(slug, a.Name()), backgroundTestDigest, &built, &buildCalls,
		))
		plan := backgroundPlan(t, a)
		wantRef := naming.ContentImageRef(slug, a.Name(), imageContentID(backgroundTestDigest))

		loadErr := errors.New("load boom")
		removeErr := errors.New("remove failed")
		msbClient := &msbtest.MockMsbClient{
			ImageGetFn: func(_ context.Context, ref string) error {
				return imageNotFound(ref)
			},
			ImageLoadFn: func(_ context.Context, _ string, _ io.Reader) error {
				return loadErr
			},
			ImageRemoveFn: func(_ context.Context, _ string, _ bool) error {
				return removeErr
			},
		}
		reporter := &termiotest.Mock{}
		job := BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion}

		outcome, err := materializeBackgroundForTest(context.Background(), docker.Get(), msbClient, job, reporter)
		if err == nil || !errors.Is(err, loadErr) {
			t.Fatalf("MaterializeBackground error = %v, want it to wrap %v", err, loadErr)
		}
		if errors.Is(err, removeErr) {
			t.Errorf("MaterializeBackground error = %v, must not return the cleanup failure %v", err, removeErr)
		}
		if !outcome.Built || outcome.Loaded {
			t.Errorf("outcome Built=%v Loaded=%v, want Built=true Loaded=false", outcome.Built, outcome.Loaded)
		}
		wantRemoved := []msbtest.MockRemoveImageCall{{Ref: wantRef, Force: true}}
		if diff := cmp.Diff(wantRemoved, msbClient.RemovedImages); diff != "" {
			t.Errorf("RemovedImages = %+v, want %+v (-want +got):\n%s", msbClient.RemovedImages, wantRemoved, diff)
		}
		if !reporterContains(reporter, "remove failed") {
			t.Errorf("reporter output = (warn %v, verbose %v), want the removal failure reported",
				reporter.WarnCalls, reporter.VerboseCalls)
		}
		if marker := readPendingImage(t, key); marker.Status != state.PendingImageStatusBuilt {
			t.Errorf("marker status = %q, want %q", marker.Status, state.PendingImageStatusBuilt)
		}
	})
}

func TestMaterializeBackgroundOverwritesDeadBuildingMarkerWithoutTouchingOffered(t *testing.T) {
	a, slug, key := backgroundTestTarget(t)
	if err := state.WithHomeState(key, func(hs *state.HomeState, _ bool) (bool, error) {
		hs.OfferedVersions = []string{"2.0.0"}
		return true, nil
	}); err != nil {
		t.Fatalf("seed HomeState: %v", err)
	}
	// A marker written before trigger was dropped still carries the legacy
	// trigger field; the successor job overwrites it without touching offered state.
	markerPath := state.PendingImagePath(key)
	if err := os.MkdirAll(filepath.Dir(markerPath), 0o700); err != nil {
		t.Fatalf("mkdir marker dir: %v", err)
	}
	if err := os.WriteFile(markerPath, []byte(
		"schema: 1\nstatus: building\nsource_signature: upgrade-source\ntrigger: upgrade\n"+
			"agent_version: \"2.0.0\"\ncreated_at: "+time.Now().UTC().Format(time.RFC3339Nano)+"\n",
	), 0o600); err != nil {
		t.Fatalf("write dead marker: %v", err)
	}

	built := false
	buildCalls := 0
	dockertest.WithDockerMock(t, builtRunnerDockerMock(
		t, runnerTag(slug, a.Name()), backgroundTestDigest, &built, &buildCalls,
	))
	plan := backgroundPlan(t, a)
	wantRef := naming.ContentImageRef(slug, a.Name(), imageContentID(backgroundTestDigest))
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error { return imageNotFound(ref) },
		ImageLoadFn: func(context.Context, string, io.Reader) error {
			return nil
		},
	}
	job := BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion}
	outcome, err := materializeBackgroundForTest(
		context.Background(), docker.Get(), msbClient, job, &termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("MaterializeBackground: %v", err)
	}
	if !outcome.Built || !outcome.Loaded {
		t.Errorf("outcome = %+v, want built and loaded successor job", outcome)
	}
	hs, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want offered version untouched", hs.OfferedVersions)
	}
	marker := readPendingImage(t, key)
	if marker.Status != state.PendingImageStatusLoaded || marker.SourceSignature != plan.DockerfileID ||
		marker.AgentVersion != testAgentVersion || marker.Digest != backgroundTestDigest || marker.Ref != wantRef {
		t.Errorf("marker = %+v, want the successor loaded marker for %s", marker, wantRef)
	}
}

func TestMaterializeBackgroundUnreadableMarkerStopsBeforeWrite(t *testing.T) {
	_, _, key := backgroundTestTarget(t)
	if err := os.MkdirAll(state.PendingImagePath(key), 0o700); err != nil {
		t.Fatalf("mkdir pending marker path: %v", err)
	}

	outcome, err := materializeBackgroundForTest(
		context.Background(), nil, &msbtest.MockMsbClient{},
		BackgroundJob{Key: key}, &termiotest.Mock{},
	)
	if err == nil || !strings.Contains(err.Error(), "write pending image marker") {
		t.Fatalf("MaterializeBackground error = %v, want marker write failure", err)
	}
	if !errors.Is(err, syscall.EISDIR) {
		t.Errorf("MaterializeBackground error = %v, want wrapped EISDIR", err)
	}
	if diff := cmp.Diff(BackgroundOutcome{}, outcome); diff != "" {
		t.Errorf("outcome = %+v, want zero outcome (-want +got):\n%s", outcome, diff)
	}
	if info, statErr := os.Stat(state.PendingImagePath(key)); statErr != nil || !info.IsDir() {
		t.Errorf(
			"pending marker path = (dir %v, err %v), want untouched unreadable marker",
			info != nil && info.IsDir(),
			statErr,
		)
	}
}

func TestMaterializeBackgroundPreLoadCheckNeverRemovesExistingRef(t *testing.T) {
	t.Run("uses a non-cancelled context for the pre-load check", func(t *testing.T) {
		a, slug, key := backgroundTestTarget(t)
		nameRef := naming.RunnerImageRef(slug, a.Name())
		nameTag := runnerTag(slug, a.Name())

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var checkCtxErr error
		preCheckSeen := false
		msbClient := &msbtest.MockMsbClient{
			ImageGetFn: func(getCtx context.Context, ref string) error {
				if ref == nameRef {
					if !preCheckSeen {
						preCheckSeen = true
						checkCtxErr = getCtx.Err()
					}
					return nil
				}
				return imageNotFound(ref)
			},
		}
		dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
			ImageSaveFn: func(saveCtx context.Context, _ []string, _ ...client.ImageSaveOption) (client.ImageSaveResult, error) {
				return nil, saveCtx.Err()
			},
		})

		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusBuilt,
		}); err != nil {
			t.Fatalf("WritePendingImage: %v", err)
		}
		// Zero identity keeps acquireImageLoadLock a no-op so a cancelled context
		// still reaches the pre-load ImageGet lookup.
		info := ImageInfo{DockerTag: nameTag, Ref: nameRef}
		_, err := loadBackgroundImage(ctx, docker.Get(), msbClient, key, info, &termiotest.Mock{})
		if !preCheckSeen {
			t.Fatal("pre-load ImageGet was not called; cancellation blocked the lookup")
		}
		if checkCtxErr != nil {
			t.Errorf("pre-load ImageGet context error = %v, want a non-cancelled context", checkCtxErr)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("loadBackgroundImage error = %v, want context.Canceled from the cancelled load", err)
		}
		if len(msbClient.RemovedImages) != 0 {
			t.Errorf("RemovedImages = %+v, want none for a pre-existing target ref",
				msbClient.RemovedImages)
		}
	})

	t.Run("does not remove on an unknown lookup error", func(t *testing.T) {
		a, slug, key := backgroundTestTarget(t)

		built := false
		buildCalls := 0
		dockertest.WithDockerMock(t, builtRunnerDockerMock(
			t, runnerTag(slug, a.Name()), backgroundTestDigest, &built, &buildCalls,
		))
		plan := backgroundPlan(t, a)
		loadErr := errors.New("load boom")
		msbClient := &msbtest.MockMsbClient{
			ImageGetFn: func(_ context.Context, _ string) error {
				return errors.New("daemon temporarily unavailable")
			},
			ImageLoadFn: func(_ context.Context, _ string, _ io.Reader) error {
				return loadErr
			},
		}
		job := BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion}

		_, err := materializeBackgroundForTest(
			context.Background(), docker.Get(), msbClient, job, &termiotest.Mock{},
		)
		if err == nil || !errors.Is(err, loadErr) {
			t.Fatalf("MaterializeBackground error = %v, want it to wrap %v", err, loadErr)
		}
		if len(msbClient.RemovedImages) != 0 {
			t.Errorf("RemovedImages = %+v, want none when the pre-load lookup failed",
				msbClient.RemovedImages)
		}
	})
}

func TestMaterializeBackgroundAlreadyCurrentSkipsBuild(t *testing.T) {
	a, slug, key := backgroundTestTarget(t)

	matchingLabels := seededRunnerLabels(t, "debian:trixie-slim@sha256:base")
	current := false
	buildCalls := 0
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if !current {
				return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
			}
			return client.ImageInspectResult{
				ID: testDockerImageID,
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: matchingLabels,
					Env:    []string{"PATH=/usr/bin"},
				},
			}, nil
		},
		ImageBuildFn: func(
			_ context.Context, _ io.Reader, _ client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			buildCalls++
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})

	plan := backgroundPlan(t, a)
	if !plan.NeedsBuild {
		t.Fatalf("NeedsBuild = false (reasons %v), want true for the absent image", plan.Reasons)
	}
	// Another builder makes the desired image current before this job runs.
	current = true
	wantRef := naming.ContentImageRef(slug, a.Name(), imageContentID(testDockerImageID))

	loadCalls := 0
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error {
			return imageNotFound("")
		},
		ImageLoadFn: func(_ context.Context, ref string, _ io.Reader) error {
			loadCalls++
			if ref != wantRef {
				t.Errorf("ImageLoad ref = %q, want %q", ref, wantRef)
			}
			marker := readPendingImage(t, key)
			if marker.Status != state.PendingImageStatusBuilt {
				t.Errorf("pending status during load = %q, want %q",
					marker.Status, state.PendingImageStatusBuilt)
			}
			if marker.Digest != testDockerImageID {
				t.Errorf("pending digest during load = %q, want %q",
					marker.Digest, testDockerImageID)
			}
			if marker.Ref != wantRef {
				t.Errorf("pending ref during load = %q, want %q", marker.Ref, wantRef)
			}
			return nil
		},
	}
	job := BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion}

	outcome, err := materializeBackgroundForTest(
		context.Background(), docker.Get(), msbClient, job, &termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("MaterializeBackground: %v", err)
	}
	if buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 when another builder made the image current", buildCalls)
	}
	if loadCalls != 1 {
		t.Errorf("msb load calls = %d, want 1 for the current image", loadCalls)
	}
	if !outcome.Built || !outcome.Loaded {
		t.Errorf("outcome Built=%v Loaded=%v, want both true", outcome.Built, outcome.Loaded)
	}
	if outcome.Info.Ref != wantRef {
		t.Errorf("outcome.Info.Ref = %q, want %q", outcome.Info.Ref, wantRef)
	}
	marker := readPendingImage(t, key)
	if marker.Status != state.PendingImageStatusLoaded {
		t.Errorf("final marker status = %q, want %q", marker.Status, state.PendingImageStatusLoaded)
	}
	if marker.Digest != testDockerImageID {
		t.Errorf("final marker Digest = %q, want %q", marker.Digest, testDockerImageID)
	}
	if marker.Ref != wantRef {
		t.Errorf("final marker Ref = %q, want %q", marker.Ref, wantRef)
	}
}

func TestMaterializeBackgroundMarkerWriteFailureStopsBeforeBuild(t *testing.T) {
	a, _, key := backgroundTestTarget(t)
	buildCalls := 0
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
		ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			buildCalls++
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})
	plan := backgroundPlan(t, a)
	writeErr := errors.New("marker write boom")
	restore := state.OverrideStateWriteForTest(func(string, []byte) error { return writeErr })
	defer restore()

	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(context.Context, string) error {
			t.Error("ImageGet ran after marker write failure")
			return errors.New("unexpected")
		},
	}
	outcome, err := materializeBackgroundForTest(
		context.Background(), docker.Get(), msbClient,
		BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion},
		&termiotest.Mock{},
	)
	if !errors.Is(err, writeErr) || !strings.Contains(err.Error(), "write pending image marker") {
		t.Fatalf("MaterializeBackground error = %v, want wrapped marker write error %v", err, writeErr)
	}
	if diff := cmp.Diff(BackgroundOutcome{}, outcome); diff != "" {
		t.Errorf("outcome = %+v, want zero outcome (-want +got):\n%s", outcome, diff)
	}
	if buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0", buildCalls)
	}
	if _, readErr := state.ReadPendingImage(key); !errors.Is(readErr, state.ErrPendingImageNotFound) {
		t.Errorf("ReadPendingImage = %v, want ErrPendingImageNotFound", readErr)
	}
}

func TestMaterializeBackgroundMarkerAdvanceFailures(t *testing.T) {
	t.Run("built marker update failure", func(t *testing.T) {
		a, _, key := backgroundTestTarget(t)
		built := false
		buildCalls := 0
		mock := builtRunnerDockerMock(
			t,
			runnerTag(backgroundTestSlug, a.Name()),
			backgroundTestDigest,
			&built,
			&buildCalls,
		)
		writeErr := errors.New("built marker boom")
		var restore func()
		mock.ImageBuildFn = func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			buildCalls++
			built = true
			restore = state.OverrideStateWriteForTest(func(string, []byte) error { return writeErr })
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		dockertest.WithDockerMock(t, mock)
		plan := backgroundPlan(t, a)
		loadCalls := 0
		msbClient := &msbtest.MockMsbClient{
			ImageLoadFn: func(context.Context, string, io.Reader) error {
				loadCalls++
				return nil
			},
		}
		outcome, err := materializeBackgroundForTest(
			context.Background(), docker.Get(), msbClient,
			BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion},
			&termiotest.Mock{},
		)
		if restore != nil {
			defer restore()
		}
		if !errors.Is(err, writeErr) || !strings.Contains(err.Error(), "mark built pending image") {
			t.Fatalf("MaterializeBackground error = %v, want wrapped built-marker error %v", err, writeErr)
		}
		if !outcome.Built || outcome.Loaded || outcome.Info.Digest != backgroundTestDigest {
			t.Errorf("outcome = %+v, want Built=true Loaded=false built digest", outcome)
		}
		if loadCalls != 0 {
			t.Errorf("ImageLoad calls = %d, want 0 after built-marker failure", loadCalls)
		}
		marker := readPendingImage(t, key)
		if marker.Status != state.PendingImageStatusBuilding {
			t.Errorf(
				"marker status = %q, want %q after failed built update",
				marker.Status,
				state.PendingImageStatusBuilding,
			)
		}
	})

	t.Run("loaded marker update failure", func(t *testing.T) {
		a, _, key := backgroundTestTarget(t)
		built := false
		buildCalls := 0
		dockertest.WithDockerMock(t, builtRunnerDockerMock(
			t, runnerTag(backgroundTestSlug, a.Name()), backgroundTestDigest, &built, &buildCalls,
		))
		plan := backgroundPlan(t, a)
		wantRef := naming.ContentImageRef(backgroundTestSlug, a.Name(), imageContentID(backgroundTestDigest))
		writeErr := errors.New("loaded marker boom")
		var restore func()
		msbClient := &msbtest.MockMsbClient{
			ImageGetFn: func(_ context.Context, ref string) error { return imageNotFound(ref) },
			ImageLoadFn: func(context.Context, string, io.Reader) error {
				restore = state.OverrideStateWriteForTest(func(string, []byte) error { return writeErr })
				return nil
			},
		}
		outcome, err := materializeBackgroundForTest(
			context.Background(), docker.Get(), msbClient,
			BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion},
			&termiotest.Mock{},
		)
		if restore != nil {
			defer restore()
		}
		if !errors.Is(err, writeErr) || !strings.Contains(err.Error(), "mark loaded pending image") {
			t.Fatalf("MaterializeBackground error = %v, want wrapped loaded-marker error %v", err, writeErr)
		}
		if !outcome.Built || !outcome.Loaded || outcome.Info.Ref != wantRef {
			t.Errorf("outcome = %+v, want Built=true Loaded=true Ref=%q", outcome, wantRef)
		}
		marker := readPendingImage(t, key)
		if marker.Status != state.PendingImageStatusBuilt {
			t.Errorf(
				"marker status = %q, want %q after failed loaded update",
				marker.Status,
				state.PendingImageStatusBuilt,
			)
		}
	})
}

func TestMaterializeBackgroundBuildFailureJoinsMarkerClearError(t *testing.T) {
	a, _, key := backgroundTestTarget(t)
	buildErr := errors.New("build boom")
	clearErr := errors.New("clear boom")
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
		ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{}, buildErr
		},
	})
	plan := backgroundPlan(t, a)
	restore := state.OverridePendingImageRemoveForTest(func(string) error { return clearErr })
	defer restore()

	outcome, err := materializeBackgroundForTest(
		context.Background(), docker.Get(), &msbtest.MockMsbClient{},
		BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion},
		&termiotest.Mock{},
	)
	if !errors.Is(err, buildErr) || !errors.Is(err, clearErr) {
		t.Fatalf(
			"MaterializeBackground error = %v, want both build error %v and clear error %v",
			err,
			buildErr,
			clearErr,
		)
	}
	if diff := cmp.Diff(BackgroundOutcome{}, outcome); diff != "" {
		t.Errorf("outcome = %+v, want zero outcome (-want +got):\n%s", outcome, diff)
	}
	marker := readPendingImage(t, key)
	if marker.Status != state.PendingImageStatusBuilding {
		t.Errorf("marker status = %q, want building when clear failed", marker.Status)
	}
}

func TestMaterializeBackgroundLoadFailureIgnoresMissingCleanupRemoval(t *testing.T) {
	a, _, key := backgroundTestTarget(t)
	built := false
	buildCalls := 0
	dockertest.WithDockerMock(t, builtRunnerDockerMock(
		t, runnerTag(backgroundTestSlug, a.Name()), backgroundTestDigest, &built, &buildCalls,
	))
	plan := backgroundPlan(t, a)
	loadErr := errors.New("load boom")
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn:    func(_ context.Context, ref string) error { return imageNotFound(ref) },
		ImageLoadFn:   func(context.Context, string, io.Reader) error { return loadErr },
		ImageRemoveFn: func(_ context.Context, ref string, _ bool) error { return imageNotFound(ref) },
	}
	reporter := &termiotest.Mock{}
	outcome, err := materializeBackgroundForTest(
		context.Background(), docker.Get(), msbClient,
		BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion},
		reporter,
	)
	if !errors.Is(err, loadErr) {
		t.Fatalf("MaterializeBackground error = %v, want %v", err, loadErr)
	}
	if !outcome.Built || outcome.Loaded {
		t.Errorf("outcome Built=%v Loaded=%v, want Built=true Loaded=false", outcome.Built, outcome.Loaded)
	}
	if len(msbClient.RemovedImages) != 1 {
		t.Errorf("RemovedImages = %+v, want one cleanup attempt", msbClient.RemovedImages)
	}
	if reporterContains(reporter, "could not remove incomplete image") {
		t.Errorf("reporter output = (warn %v, verbose %v), want not-found removal silent",
			reporter.WarnCalls, reporter.VerboseCalls)
	}
}

func TestBackgroundLoadRefFallback(t *testing.T) {
	if got := backgroundLoadRef(ImageInfo{Ref: "content-ref", DockerTag: "tag"}); got != "content-ref" {
		t.Errorf("backgroundLoadRef(ref set) = %q, want content-ref", got)
	}
	if got := backgroundLoadRef(ImageInfo{DockerTag: "tag"}); got != "tag" {
		t.Errorf("backgroundLoadRef(ref empty) = %q, want tag", got)
	}
}

func TestLoadBackgroundImageLockErrorWrapsCause(t *testing.T) {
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
		Identity:  naming.ImageIdentity{Slug: backgroundTestSlug, Agent: "opencode2"},
		DockerTag: "runner:tag",
		Ref:       naming.ContentImageRef(backgroundTestSlug, "opencode2", "0123456789abcdef"),
	}
	key := state.Key{Slug: backgroundTestSlug, Agent: "opencode2"}
	_, err := loadBackgroundImage(
		context.Background(), docker.Get(), &msbtest.MockMsbClient{}, key, info, &termiotest.Mock{},
	)
	if err == nil || !strings.Contains(err.Error(), "acquire image build lock") {
		t.Fatalf("loadBackgroundImage error = %v, want lock error", err)
	}
	if !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("loadBackgroundImage error = %v, want ENOTDIR cause preserved", err)
	}
}

func TestLoadBackgroundImageEmptyRefSkipsPrecheckAndUsesTag(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockerMock := &dockertest.MockDockerClient{
		ImageSaveFn: func(context.Context, []string, ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			return io.NopCloser(strings.NewReader("tar")), nil
		},
	}
	dockertest.WithDockerMock(t, dockerMock)
	loadErr := errors.New("load boom")
	var gets []string
	msbClient := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			gets = append(gets, ref)
			return imageNotFound(ref)
		},
		ImageLoadFn: func(context.Context, string, io.Reader) error { return loadErr },
	}
	info := ImageInfo{
		Identity:  naming.ImageIdentity{Slug: backgroundTestSlug, Agent: "opencode2"},
		DockerTag: naming.DockerImageRef(backgroundTestSlug, "opencode2"),
		Digest:    backgroundTestDigest,
	}
	key := state.Key{Slug: backgroundTestSlug, Agent: "opencode2"}
	if err := state.WritePendingImage(key, state.PendingImage{
		Status: state.PendingImageStatusBuilt,
	}); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	_, err := loadBackgroundImage(context.Background(), docker.Get(), msbClient, key, info, &termiotest.Mock{})
	if !errors.Is(err, loadErr) {
		t.Fatalf("loadBackgroundImage error = %v, want %v", err, loadErr)
	}
	if slices.Contains(gets, "") {
		t.Errorf("ImageGet refs = %v, want no empty-ref precheck", gets)
	}
	if len(msbClient.RemovedImages) != 0 {
		t.Errorf("RemovedImages = %+v, want none when info.Ref was empty", msbClient.RemovedImages)
	}
}

func TestMaterializeBackgroundDoesNotOverwriteNewerPublishedTag(t *testing.T) {
	a, slug, key := backgroundTestTarget(t)
	tag := runnerTag(slug, a.Name())
	const (
		staleDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
		newerDigest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	)
	newerLabels := seededRunnerLabels(t, "debian:trixie-slim@sha256:base")
	newerLabels[dockerfileIDLabelKey] = "newer-upgrade-id"
	newerLabels[agentVersionLabelKey] = "2.0.0"
	upgraded := false
	buildCalls := 0
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if ref != tag {
				return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
			}
			if upgraded {
				return client.ImageInspectResult{
					ID: newerDigest,
					Config: &dockerspec.DockerOCIImageConfig{
						Labels: newerLabels,
						Env:    []string{"PATH=/usr/bin"},
					},
				}, nil
			}
			return client.ImageInspectResult{
				ID: staleDigest,
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{dockerfileIDLabelKey: "stale-id"},
				},
			}, nil
		},
		ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			buildCalls++
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})
	plan := backgroundPlan(t, a)
	if !plan.HasCurrent || plan.Current.Digest != staleDigest {
		t.Fatalf("plan current = (%v, %q), want stale %q", plan.HasCurrent, plan.Current.Digest, staleDigest)
	}
	upgraded = true

	outcome, err := materializeBackgroundForTest(
		context.Background(), docker.Get(), &msbtest.MockMsbClient{},
		BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion},
		&termiotest.Mock{},
	)
	if !errors.Is(err, ErrBackgroundImageSuperseded) {
		t.Fatalf("MaterializeBackground error = %v, want ErrBackgroundImageSuperseded", err)
	}
	if outcome.Built || outcome.Loaded {
		t.Errorf("outcome Built=%v Loaded=%v, want both false", outcome.Built, outcome.Loaded)
	}
	if buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 for a superseded deferred plan", buildCalls)
	}
	if _, readErr := state.ReadPendingImage(key); !errors.Is(readErr, state.ErrPendingImageNotFound) {
		t.Errorf("ReadPendingImage = %v, want the superseded reservation cleared", readErr)
	}
}

func TestMaterializeBackgroundPostBuildInspectionFailurePreservesBuiltMarker(t *testing.T) {
	a, slug, key := backgroundTestTarget(t)
	tag := runnerTag(slug, a.Name())
	built := false
	buildCalls := 0
	inspectErr := errors.New("inspect boom")
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if ref != tag || !built {
				return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
			}
			return client.ImageInspectResult{}, inspectErr
		},
		ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			buildCalls++
			built = true
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})
	plan := backgroundPlan(t, a)
	msbClient := &msbtest.MockMsbClient{
		ImageLoadFn: func(context.Context, string, io.Reader) error {
			t.Error("ImageLoad must not run after a post-build inspection failure")
			return nil
		},
	}

	outcome, err := materializeBackgroundForTest(
		context.Background(), docker.Get(), msbClient,
		BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion},
		&termiotest.Mock{},
	)
	if !errors.Is(err, inspectErr) {
		t.Fatalf("MaterializeBackground error = %v, want wrapped inspection failure %v", err, inspectErr)
	}
	if !outcome.Built || outcome.Loaded {
		t.Errorf("outcome Built=%v Loaded=%v, want Built=true Loaded=false", outcome.Built, outcome.Loaded)
	}
	if buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1", buildCalls)
	}
	marker := readPendingImage(t, key)
	if marker.Status != state.PendingImageStatusBuilt {
		t.Errorf("marker status = %q, want %q", marker.Status, state.PendingImageStatusBuilt)
	}
	if marker.AgentVersion != testAgentVersion ||
		marker.SourceSignature != plan.DockerfileID {
		t.Errorf("marker = %+v, want completed build reservation fields preserved", marker)
	}
}

func TestMaterializeBackgroundJobLockAcquireFailure(t *testing.T) {
	_, _, key := backgroundTestTarget(t)
	lockDir := state.ProjectVMLockDir(key)
	if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
		t.Fatalf("mkdir lock parent: %v", err)
	}
	if err := os.WriteFile(lockDir, []byte("not a dir"), 0o600); err != nil {
		t.Fatalf("write lock dir file: %v", err)
	}

	outcome, err := materializeBackgroundForTest(
		context.Background(), nil, &msbtest.MockMsbClient{},
		BackgroundJob{Key: key}, &termiotest.Mock{},
	)
	if err == nil || !strings.Contains(err.Error(), "acquire background job lock") {
		t.Fatalf("MaterializeBackground error = %v, want job-lock acquisition failure", err)
	}
	if diff := cmp.Diff(BackgroundOutcome{}, outcome); diff != "" {
		t.Errorf("outcome = %+v, want zero outcome (-want +got):\n%s", outcome, diff)
	}
}

func TestMaterializeBackgroundCancelledPostBuildInspectionKeepsCompletedBuild(t *testing.T) {
	a, slug, key := backgroundTestTarget(t)
	tag := runnerTag(slug, a.Name())
	built := false
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if ref != tag || !built {
				return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
			}
			cancel()
			return client.ImageInspectResult{}, ctx.Err()
		},
		ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			built = true
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})
	plan := backgroundPlan(t, a)
	msbClient := &msbtest.MockMsbClient{
		ImageLoadFn: func(context.Context, string, io.Reader) error {
			t.Error("ImageLoad must not run after a cancelled post-build inspection")
			return nil
		},
	}
	outcome, err := materializeBackgroundForTest(
		ctx, docker.Get(), msbClient,
		BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion},
		&termiotest.Mock{},
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("MaterializeBackground error = %v, want wrapped context.Canceled", err)
	}
	var kept *BackgroundBuildKeptError
	if !errors.As(err, &kept) {
		t.Fatalf("MaterializeBackground error = %T (%v), want *BackgroundBuildKeptError", err, err)
	}
	if kept.CancellationOutcome() != "kept completed build for next start" {
		t.Errorf("CancellationOutcome = %q, want kept completed build for next start", kept.CancellationOutcome())
	}
	if !errors.Is(err, errBuiltImageInspectionFailed) {
		t.Errorf("MaterializeBackground error = %v, want it to wrap errBuiltImageInspectionFailed", err)
	}
	if !outcome.Built || outcome.Loaded {
		t.Errorf("outcome Built=%v Loaded=%v, want Built=true Loaded=false", outcome.Built, outcome.Loaded)
	}
	if marker := readPendingImage(t, key); marker.Status != state.PendingImageStatusBuilt {
		t.Errorf("marker status = %q, want %q", marker.Status, state.PendingImageStatusBuilt)
	}
}

func TestMaterializeBackgroundPostBuildInspectionFailureJoinsMarkerError(t *testing.T) {
	a, slug, key := backgroundTestTarget(t)
	tag := runnerTag(slug, a.Name())
	built := false
	inspectErr := errors.New("inspect boom")
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if ref != tag || !built {
				return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
			}
			return client.ImageInspectResult{}, inspectErr
		},
		ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			built = true
			if err := os.Remove(state.PendingImagePath(key)); err != nil {
				return client.ImageBuildResult{}, err
			}
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})
	plan := backgroundPlan(t, a)
	outcome, err := materializeBackgroundForTest(
		context.Background(), docker.Get(), &msbtest.MockMsbClient{},
		BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion},
		&termiotest.Mock{},
	)
	if !errors.Is(err, inspectErr) || !errors.Is(err, state.ErrPendingImageNotFound) ||
		!strings.Contains(err.Error(), "mark built pending image") {
		t.Fatalf("MaterializeBackground error = %v, want joined inspect and marker errors", err)
	}
	if !outcome.Built || outcome.Loaded {
		t.Errorf("outcome Built=%v Loaded=%v, want Built=true Loaded=false", outcome.Built, outcome.Loaded)
	}
}

func TestMaterializeBackgroundWithJobLockRequiresRelease(t *testing.T) {
	_, slug, key := backgroundTestTarget(t)
	_, err := MaterializeBackgroundWithJobLock(
		context.Background(), docker.Get(), &msbtest.MockMsbClient{},
		BackgroundJob{Key: key, Plan: ImagePlan{Tag: runnerTag(slug, "opencode2")}}, nil,
		&termiotest.Mock{},
	)
	if err == nil || !strings.Contains(err.Error(), "held job lock release") {
		t.Fatalf("MaterializeBackgroundWithJobLock error = %v, want missing-release error", err)
	}
}

func TestMaterializeBackgroundPreservesCompletedMarkerOnSecondJobCancel(t *testing.T) {
	a, _, key := backgroundTestTarget(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sawCompleted := false
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
		ImageBuildFn: func(
			buildCtx context.Context, _ io.Reader, _ client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			marker, err := state.ReadPendingImage(key)
			sawCompleted = err == nil && marker.Status == state.PendingImageStatusLoaded
			cancel()
			return client.ImageBuildResult{}, buildCtx.Err()
		},
	})
	plan := backgroundPlan(t, a)
	createdAt := time.Now().Add(-time.Minute).UTC()
	completed := state.PendingImage{
		Status:          state.PendingImageStatusLoaded,
		SourceSignature: plan.DockerfileID,
		AgentVersion:    testAgentVersion,
		Digest:          backgroundTestDigest,
		Ref:             "slug:agent.content",
		ReusedRef:       "slug:agent.reused",
		CreatedAt:       createdAt,
	}
	if err := state.WritePendingImage(key, completed); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	msbClient := &msbtest.MockMsbClient{
		ImageLoadFn: func(_ context.Context, _ string, _ io.Reader) error {
			t.Error("ImageLoad must not run after a cancelled build")
			return nil
		},
	}
	job := BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion}

	_, err := materializeBackgroundForTest(ctx, docker.Get(), msbClient, job, &termiotest.Mock{})
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("MaterializeBackground error = %v, want context.Canceled", err)
	}
	if !sawCompleted {
		t.Error("second job downgraded the completed marker to building")
	}
	got, readErr := state.ReadPendingImage(key)
	if readErr != nil {
		t.Fatalf("ReadPendingImage after cancelled duplicate job: %v", readErr)
	}
	assertPendingMarker(t, got, completed)
	release, acquired, acquireErr := state.TryAcquirePendingImageJobLock(key)
	if acquireErr != nil || !acquired {
		t.Fatalf(
			"TryAcquirePendingImageJobLock after cancellation = (acquired %v, %v), want free",
			acquired,
			acquireErr,
		)
	}
	release()
}

func TestMaterializeBackgroundPreservesCompletedMarkerOnDuplicateBuildFailure(t *testing.T) {
	a, _, key := backgroundTestTarget(t)
	buildErr := errors.New("build boom")
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
		ImageBuildFn: func(
			_ context.Context, _ io.Reader, _ client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{}, buildErr
		},
	})
	plan := backgroundPlan(t, a)
	completed := state.PendingImage{
		Status:          state.PendingImageStatusLoaded,
		SourceSignature: plan.DockerfileID,
		AgentVersion:    testAgentVersion,
		Digest:          backgroundTestDigest,
		Ref:             "slug:agent.content",
		ReusedRef:       "slug:agent.reused",
		CreatedAt:       time.Now().Add(-time.Minute).UTC(),
	}
	if err := state.WritePendingImage(key, completed); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}

	outcome, err := materializeBackgroundForTest(
		context.Background(), docker.Get(), &msbtest.MockMsbClient{},
		BackgroundJob{Key: key, Plan: plan, AgentVersion: testAgentVersion},
		&termiotest.Mock{},
	)
	if err == nil || !errors.Is(err, buildErr) {
		t.Fatalf("MaterializeBackground error = %v, want it to wrap %v", err, buildErr)
	}
	if outcome.Built || outcome.Loaded {
		t.Errorf("outcome Built=%v Loaded=%v, want both false", outcome.Built, outcome.Loaded)
	}
	got, readErr := state.ReadPendingImage(key)
	if readErr != nil {
		t.Fatalf("ReadPendingImage after failed duplicate build: %v", readErr)
	}
	assertPendingMarker(t, got, completed)
	release, acquired, lockErr := state.TryAcquirePendingImageJobLock(key)
	if lockErr != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock after failure = (acquired %v, %v), want free", acquired, lockErr)
	}
	release()
}
