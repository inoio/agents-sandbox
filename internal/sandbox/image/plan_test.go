package image

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/client"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// captureBuildContextDockerfile reads the Dockerfile entry from a build-context
// tar and returns its bytes, failing the test when the tar or entry is unusable.
func captureBuildContextDockerfile(t *testing.T, r io.Reader) []byte {
	t.Helper()
	tr := tar.NewReader(r)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read build context: %v", err)
		}
		if header.Name != "Dockerfile" {
			continue
		}
		data, readErr := io.ReadAll(tr)
		if readErr != nil {
			t.Fatalf("read build context Dockerfile: %v", readErr)
		}
		return data
	}
	t.Fatal("build context contained no Dockerfile")
	return nil
}

func TestPlanImageReportsCurrentInfoWithoutBuilding(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	labels := seededRunnerLabels(t, "debian:trixie-slim@sha256:base")
	buildCalls := 0
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{
				ID: testDockerImageID,
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: labels,
					Env:    []string{"PATH=/usr/bin", "HOME=/root"},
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

	plan, err := PlanImage(
		context.Background(),
		docker.Get(),
		a,
		nil,
		"proj",
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}

	if buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 for a current image", buildCalls)
	}
	if plan.NeedsBuild {
		t.Error("NeedsBuild = true, want false for a current image")
	}
	if !plan.HasCurrent {
		t.Error("HasCurrent = false, want true")
	}
	if len(plan.Reasons) != 0 {
		t.Errorf("Reasons = %v, want none", plan.Reasons)
	}
	if want := runnerTag("proj", a.Name()); plan.Tag != want {
		t.Errorf("Tag = %q, want %q", plan.Tag, want)
	}
	if plan.AgentName != a.Name() {
		t.Errorf("AgentName = %q, want %q", plan.AgentName, a.Name())
	}
	if plan.AgentVersion != testAgentVersion {
		t.Errorf("AgentVersion = %q, want %q", plan.AgentVersion, testAgentVersion)
	}
	wantDockerfileID := labels[dockerfileIDLabelKey]
	if plan.DockerfileID != wantDockerfileID {
		t.Errorf("DockerfileID = %q, want %q", plan.DockerfileID, wantDockerfileID)
	}
	wantIdentity := naming.ImageIdentity{
		Slug:      "proj",
		Agent:     a.Name(),
		ContentID: imageContentID(testDockerImageID),
	}
	wantCurrent := ImageInfo{
		DockerTag:    plan.Tag,
		Ref:          wantIdentity.Ref(),
		Identity:     wantIdentity,
		Digest:       testDockerImageID,
		DockerfileID: wantDockerfileID,
		Env:          map[string]string{"PATH": "/usr/bin", "HOME": "/root"},
		AgentVersion: testAgentVersion,
	}
	if !reflect.DeepEqual(plan.Current, wantCurrent) {
		t.Errorf("Current = %+v, want %+v", plan.Current, wantCurrent)
	}
}

func TestPlanImageUsesTheDecisionInspectForCurrentInfo(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	labels := seededRunnerLabels(t, "debian:trixie-slim@sha256:base")
	runnerInspects := 0
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref != runnerTag("proj", a.Name()) {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			runnerInspects++
			if runnerInspects > 1 {
				return client.ImageInspectResult{}, errors.New("image disappeared after the decision")
			}
			return client.ImageInspectResult{
				ID: testDockerImageID,
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: labels,
					Env:    []string{"PATH=/usr/bin"},
				},
			}, nil
		},
	})

	plan, err := PlanImage(
		context.Background(),
		docker.Get(),
		a,
		nil,
		"proj",
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}
	if runnerInspects != 1 {
		t.Errorf("runner image inspected %d times, want the decision's one inspect", runnerInspects)
	}
	if plan.NeedsBuild {
		t.Error("NeedsBuild = true, want false for a current image")
	}
	if !plan.HasCurrent {
		t.Fatal("HasCurrent = false after a reuse decision, want the current image")
	}
	if plan.Current.Digest != testDockerImageID {
		t.Errorf("Current.Digest = %q, want %q", plan.Current.Digest, testDockerImageID)
	}
	if plan.Current.DockerfileID != plan.DockerfileID {
		t.Errorf("Current.DockerfileID = %q, want %q", plan.Current.DockerfileID, plan.DockerfileID)
	}
	if plan.Current.Env["PATH"] != "/usr/bin" {
		t.Errorf("Current.Env = %v, want PATH=/usr/bin", plan.Current.Env)
	}
}

func TestPlanImageReportsMissingImageNeedsBuild(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	buildCalls := 0
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			context.Context, string, ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{}, nil
		},
		ImageBuildFn: func(
			context.Context, io.Reader, client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			buildCalls++
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})

	plan, err := PlanImage(
		context.Background(),
		docker.Get(),
		a,
		nil,
		"proj",
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}

	if buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 from PlanImage", buildCalls)
	}
	if !plan.NeedsBuild {
		t.Error("NeedsBuild = false, want true when the runner image is absent")
	}
	if plan.HasCurrent {
		t.Error("HasCurrent = true, want false when the runner image is absent")
	}
	if want := []string{"runner image not present locally"}; !slices.Equal(plan.Reasons, want) {
		t.Errorf("Reasons = %v, want %v", plan.Reasons, want)
	}
	if !reflect.DeepEqual(plan.Current, ImageInfo{}) {
		t.Errorf("Current = %+v, want the zero ImageInfo", plan.Current)
	}
}

func TestBuildImageRechecksUnderLockAndSkipsConcurrentBuild(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	matchingLabels := seededRunnerLabels(t, "debian:trixie-slim@sha256:base")
	built := 0
	concurrentBuilt := false
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if !concurrentBuilt {
				return client.ImageInspectResult{
					ID: "sha256:stale",
					Config: &dockerspec.DockerOCIImageConfig{
						Labels: map[string]string{dockerfileIDLabelKey: "stale"},
					},
				}, nil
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
			built++
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})

	plan, err := PlanImage(
		context.Background(),
		docker.Get(),
		a,
		nil,
		"proj",
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}
	if !plan.NeedsBuild {
		t.Fatalf("NeedsBuild = false (reasons %v), want true for the stale image", plan.Reasons)
	}

	// Another builder materializes the desired image between PlanImage and
	// BuildImage, before BuildImage takes the key's build lock.
	concurrentBuilt = true
	info, err := BuildImage(context.Background(), docker.Get(), plan, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("BuildImage: %v", err)
	}
	if built != 0 {
		t.Errorf("docker build calls = %d, want 0 when the image became current under the lock", built)
	}
	if info.Digest != testDockerImageID {
		t.Errorf("Digest = %q, want the current image ID %q", info.Digest, testDockerImageID)
	}
	wantIdentity := naming.ImageIdentity{
		Slug:      "proj",
		Agent:     a.Name(),
		ContentID: imageContentID(testDockerImageID),
	}
	if info.Identity != wantIdentity {
		t.Errorf("Identity = %+v, want %+v", info.Identity, wantIdentity)
	}
	if info.Ref != wantIdentity.Ref() {
		t.Errorf("Ref = %q, want %q", info.Ref, wantIdentity.Ref())
	}
	if info.DockerfileID != plan.DockerfileID {
		t.Errorf("DockerfileID = %q, want %q", info.DockerfileID, plan.DockerfileID)
	}
	if info.AgentVersion != testAgentVersion {
		t.Errorf("AgentVersion = %q, want %q", info.AgentVersion, testAgentVersion)
	}
	if info.Env["PATH"] != "/usr/bin" {
		t.Errorf("Env = %v, want PATH=/usr/bin", info.Env)
	}
}

func TestBuildImageBuildsSnapshotFromPlan(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	const newDigest = "sha256:0123456789abcdef000000000000000000000000000000000000000000000000"
	project := []byte("FROM debian:trixie-slim\nRUN echo original\n")
	wantRendered := renderBytesVersion(t, a, testAgentVersion, project, dockerOff)
	built := false
	var capturedDockerfile []byte
	var capturedArgs map[string]*string
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref != runnerTag("proj", a.Name()) {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if !built {
				return client.ImageInspectResult{}, errors.New("No such image")
			}
			return client.ImageInspectResult{
				ID: newDigest,
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{agentVersionLabelKey: testAgentVersion},
					Env:    []string{"PATH=/new"},
				},
			}, nil
		},
		ImageBuildFn: func(
			_ context.Context, r io.Reader, opts client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			built = true
			capturedDockerfile = captureBuildContextDockerfile(t, r)
			capturedArgs = opts.BuildArgs
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})

	opts := BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff}
	plan, err := PlanImage(
		context.Background(), docker.Get(), a, project, "proj", opts, &termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}
	if !plan.NeedsBuild {
		t.Fatalf("NeedsBuild = false (reasons %v), want true for the absent image", plan.Reasons)
	}

	// Mutate the caller's inputs after planning: the build must use the plan's
	// snapshot rather than these values.
	opts.AgentVersion = "9.9.9"
	opts.Docker = dockerOn
	for i := range project {
		project[i] = 'X'
	}

	info, err := BuildImage(context.Background(), docker.Get(), plan, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("BuildImage: %v", err)
	}
	if !built {
		t.Fatal("docker build was not called")
	}
	if !bytes.Equal(capturedDockerfile, wantRendered) {
		t.Errorf("built Dockerfile = %q, want the plan's rendered %q", capturedDockerfile, wantRendered)
	}
	if got := capturedArgs["OPENCODE2_VERSION"]; got == nil || *got != testAgentVersion {
		t.Errorf("OPENCODE2_VERSION build arg = %v, want %q", got, testAgentVersion)
	}
	if got := capturedArgs["DOCKERFILE_ID"]; got == nil || *got != plan.DockerfileID {
		t.Errorf("DOCKERFILE_ID build arg = %v, want %q", got, plan.DockerfileID)
	}
	if got := capturedArgs["DOCKER_VERSION"]; got != nil {
		t.Errorf("DOCKER_VERSION build arg = %q, want none from the plan's docker-off snapshot", *got)
	}
	wantIdentity := naming.ImageIdentity{
		Slug:      "proj",
		Agent:     a.Name(),
		ContentID: imageContentID(newDigest),
	}
	if info.Digest != newDigest {
		t.Errorf("Digest = %q, want the built image ID %q", info.Digest, newDigest)
	}
	if info.Ref != wantIdentity.Ref() {
		t.Errorf("Ref = %q, want the content ref %q", info.Ref, wantIdentity.Ref())
	}
	if info.DockerfileID != plan.DockerfileID {
		t.Errorf("DockerfileID = %q, want %q", info.DockerfileID, plan.DockerfileID)
	}
	if info.AgentVersion != testAgentVersion {
		t.Errorf("AgentVersion = %q, want %q", info.AgentVersion, testAgentVersion)
	}
	if info.Env["PATH"] != "/new" {
		t.Errorf("Env = %v, want PATH=/new", info.Env)
	}
}

func TestBackgroundProgressNeverSpins(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	const newDigest = "sha256:aaaaaaaaaaaaaaaa000000000000000000000000000000000000000000000000"
	built := false
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if !built {
				return client.ImageInspectResult{}, errors.New("No such image")
			}
			return client.ImageInspectResult{
				ID:     newDigest,
				Config: dockerConfigWith(testAgentVersion, []string{"PATH=/usr/bin"}),
			}, nil
		},
		ImagePullFn: func(
			context.Context, string, client.ImagePullOptions,
		) (client.ImagePullResponse, error) {
			return nil, errors.New("registry unreachable")
		},
		ImageBuildFn: func(
			context.Context, io.Reader, client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			built = true
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})

	plan, err := PlanImage(
		context.Background(),
		docker.Get(),
		a,
		nil,
		"proj",
		BuildOptions{AgentVersion: testAgentVersion, Force: true},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}

	reporter := &termiotest.Mock{}
	info, err := BuildImage(context.Background(), docker.Get(), plan, termio.BackgroundProgress(reporter))
	if err != nil {
		t.Fatalf("BuildImage: %v", err)
	}
	if len(reporter.SpinnerCalls) != 0 || reporter.SpinnerStops != 0 || len(reporter.SpinnerStopErrors) != 0 {
		t.Errorf(
			"spinner activity = (calls %v, stops %d, errors %v), want none for background progress",
			reporter.SpinnerCalls,
			reporter.SpinnerStops,
			reporter.SpinnerStopErrors,
		)
	}
	if !verboseContains(reporter, "Building Docker image") {
		t.Errorf("verbose calls = %v, want the build notice at verbose level", reporter.VerboseCalls)
	}
	if !slices.ContainsFunc(reporter.WarnCalls, func(call string) bool {
		return strings.Contains(call, "could not refresh base image")
	}) {
		t.Errorf("warn calls = %v, want the base-refresh warning", reporter.WarnCalls)
	}
	if info.Digest != newDigest {
		t.Errorf("Digest = %q, want %q", info.Digest, newDigest)
	}
}
