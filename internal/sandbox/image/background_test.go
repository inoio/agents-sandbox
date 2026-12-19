package image

import (
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/client"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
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
	if !reflect.DeepEqual(got, want) {
		t.Errorf("pending marker = %+v, want %+v", got, want)
	}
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
				return client.ImageInspectResult{}, errors.New("No such image")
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
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	slug := backgroundTestSlug
	key := state.Key{Slug: slug, Agent: a.Name()}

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
		Trigger:      "stale",
		AgentVersion: testAgentVersion,
	}
	outcome, err := MaterializeBackground(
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
		Trigger:         "stale",
		AgentVersion:    testAgentVersion,
		CreatedAt:       buildingMarker.CreatedAt,
	})
	assertPendingMarker(t, builtMarker, state.PendingImage{
		Status:          state.PendingImageStatusBuilt,
		SourceSignature: plan.DockerfileID,
		Trigger:         "stale",
		AgentVersion:    testAgentVersion,
		Digest:          backgroundTestDigest,
		Ref:             wantRef,
		CreatedAt:       buildingMarker.CreatedAt,
	})
	assertPendingMarker(t, readPendingImage(t, key), state.PendingImage{
		Status:          state.PendingImageStatusLoaded,
		SourceSignature: plan.DockerfileID,
		Trigger:         "stale",
		AgentVersion:    testAgentVersion,
		Digest:          backgroundTestDigest,
		Ref:             wantRef,
		CreatedAt:       buildingMarker.CreatedAt,
	})
}

func TestMaterializeBackgroundBuildFailureClearsMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	slug := backgroundTestSlug
	key := state.Key{Slug: slug, Agent: a.Name()}

	buildErr := errors.New("build boom")
	sawBuilding := false
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{}, errors.New("No such image")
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
	job := BackgroundJob{Key: key, Plan: plan, Trigger: "upgrade", AgentVersion: testAgentVersion}

	outcome, err := MaterializeBackground(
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
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	slug := backgroundTestSlug
	key := state.Key{Slug: slug, Agent: a.Name()}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{}, errors.New("No such image")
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
	job := BackgroundJob{Key: key, Plan: plan, Trigger: "stale", AgentVersion: testAgentVersion}

	outcome, err := MaterializeBackground(ctx, docker.Get(), msbClient, job, &termiotest.Mock{})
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
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	slug := backgroundTestSlug
	key := state.Key{Slug: slug, Agent: a.Name()}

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
	job := BackgroundJob{Key: key, Plan: plan, Trigger: "upgrade", AgentVersion: testAgentVersion}

	outcome, err := MaterializeBackground(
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
	if marker.Trigger != "upgrade" {
		t.Errorf("marker Trigger = %q, want upgrade", marker.Trigger)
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
		configpathstest.WithMockConfigPaths(t)
		a := agentOpencode(t)
		slug := backgroundTestSlug
		key := state.Key{Slug: slug, Agent: a.Name()}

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
		job := BackgroundJob{Key: key, Plan: plan, Trigger: "stale", AgentVersion: testAgentVersion}

		outcome, err := MaterializeBackground(ctx, docker.Get(), msbClient, job, &termiotest.Mock{})
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("MaterializeBackground error = %v, want it to wrap context.Canceled", err)
		}
		if !outcome.Built || outcome.Loaded {
			t.Errorf("outcome Built=%v Loaded=%v, want Built=true Loaded=false", outcome.Built, outcome.Loaded)
		}
		if removeCtxErr != nil {
			t.Errorf("ImageRemove context error = %v, want the cleanup to outlive cancellation", removeCtxErr)
		}
		wantRemoved := []msbtest.MockRemoveImageCall{{Ref: wantRef, Force: true}}
		if !slices.Equal(msbClient.RemovedImages, wantRemoved) {
			t.Errorf("RemovedImages = %+v, want %+v", msbClient.RemovedImages, wantRemoved)
		}
		if marker := readPendingImage(t, key); marker.Status != state.PendingImageStatusBuilt {
			t.Errorf("marker status = %q, want %q", marker.Status, state.PendingImageStatusBuilt)
		}
	})

	t.Run("never removes an existing candidate ref", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		a := agentOpencode(t)
		slug := backgroundTestSlug
		key := state.Key{Slug: slug, Agent: a.Name()}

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
		job := BackgroundJob{Key: key, Plan: plan, Trigger: "stale", AgentVersion: testAgentVersion}

		_, err := MaterializeBackground(
			context.Background(), docker.Get(), msbClient, job, &termiotest.Mock{},
		)
		if err == nil || !errors.Is(err, loadErr) {
			t.Fatalf("MaterializeBackground error = %v, want it to wrap %v", err, loadErr)
		}
		wantRemoved := []msbtest.MockRemoveImageCall{{Ref: wantRef, Force: true}}
		if !slices.Equal(msbClient.RemovedImages, wantRemoved) {
			t.Errorf("RemovedImages = %+v, want only the new content ref %+v",
				msbClient.RemovedImages, wantRemoved)
		}
		if marker := readPendingImage(t, key); marker.Status != state.PendingImageStatusBuilt {
			t.Errorf("marker status = %q, want %q", marker.Status, state.PendingImageStatusBuilt)
		}
	})

	t.Run("does not remove a target ref that existed before the load", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		a := agentOpencode(t)
		slug := backgroundTestSlug
		key := state.Key{Slug: slug, Agent: a.Name()}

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
		job := BackgroundJob{Key: key, Plan: plan, Trigger: "stale", AgentVersion: testAgentVersion}

		_, err := MaterializeBackground(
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
		configpathstest.WithMockConfigPaths(t)
		a := agentOpencode(t)
		slug := backgroundTestSlug
		key := state.Key{Slug: slug, Agent: a.Name()}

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
		job := BackgroundJob{Key: key, Plan: plan, Trigger: "stale", AgentVersion: testAgentVersion}

		outcome, err := MaterializeBackground(context.Background(), docker.Get(), msbClient, job, reporter)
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
		if !slices.Equal(msbClient.RemovedImages, wantRemoved) {
			t.Errorf("RemovedImages = %+v, want %+v", msbClient.RemovedImages, wantRemoved)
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

func TestMaterializeBackgroundPreLoadCheckNeverRemovesExistingRef(t *testing.T) {
	t.Run("uses a non-cancelled context for the pre-load check", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		a := agentOpencode(t)
		slug := backgroundTestSlug
		key := state.Key{Slug: slug, Agent: a.Name()}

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
			ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
				return &msb.ImageConfig{Digest: "sha256:older"}, nil
			},
			ImageLoadFn: func(_ context.Context, _ string, _ io.Reader) error {
				return ctx.Err()
			},
		}
		job := BackgroundJob{Key: key, Plan: plan, Trigger: "stale", AgentVersion: testAgentVersion}

		_, err := MaterializeBackground(ctx, docker.Get(), msbClient, job, &termiotest.Mock{})
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("MaterializeBackground error = %v, want it to wrap context.Canceled", err)
		}
		if checkCtxErr != nil {
			t.Errorf("pre-load ImageGet context error = %v, want a non-cancelled context", checkCtxErr)
		}
		if len(msbClient.RemovedImages) != 0 {
			t.Errorf("RemovedImages = %+v, want none for a pre-existing target ref",
				msbClient.RemovedImages)
		}
	})

	t.Run("does not remove on an unknown lookup error", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		a := agentOpencode(t)
		slug := backgroundTestSlug
		key := state.Key{Slug: slug, Agent: a.Name()}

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
		job := BackgroundJob{Key: key, Plan: plan, Trigger: "stale", AgentVersion: testAgentVersion}

		_, err := MaterializeBackground(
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
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	slug := backgroundTestSlug
	key := state.Key{Slug: slug, Agent: a.Name()}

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
				return client.ImageInspectResult{}, errors.New("No such image")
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
	job := BackgroundJob{Key: key, Plan: plan, Trigger: "stale", AgentVersion: testAgentVersion}

	outcome, err := MaterializeBackground(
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
