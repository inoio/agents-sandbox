package image

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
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

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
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
		DockerTag:            plan.Tag,
		Ref:                  wantIdentity.Ref(),
		Identity:             wantIdentity,
		Digest:               testDockerImageID,
		DockerfileID:         wantDockerfileID,
		Env:                  map[string]string{"PATH": "/usr/bin", "HOME": "/root"},
		AgentVersion:         testAgentVersion,
		GuestHelperSupported: true,
	}
	if diff := cmp.Diff(wantCurrent, plan.Current); diff != "" {
		t.Errorf("Current = %+v, want %+v (-want +got):\n%s", plan.Current, wantCurrent, diff)
	}
}

func TestImageInfoFromInspectionReportsGuestHelperSupport(t *testing.T) {
	for _, tc := range []struct {
		name   string
		labels map[string]string
		want   bool
	}{
		{
			name:   "labelled helper image",
			labels: map[string]string{guestHelperLabelKey: guestHelperLabelValue},
			want:   true,
		},
		{
			name:   "legacy image without label",
			labels: map[string]string{dockerfileIDLabelKey: "legacy"},
			want:   false,
		},
		{
			name:   "helper image without unix-socket support",
			labels: map[string]string{guestHelperLabelKey: "filesystem"},
			want:   false,
		},
		{
			name:   "nil labels",
			labels: nil,
			want:   false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := imageInfoFromInspection(
				"repo:tag", "proj", "opencode2", "sig", "sha256:image", tc.labels, nil,
			)
			if info.GuestHelperSupported != tc.want {
				t.Errorf("GuestHelperSupported = %v, want %v", info.GuestHelperSupported, tc.want)
			}
		})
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
	if diff := cmp.Diff([]string{"runner image not present locally"}, plan.Reasons); diff != "" {
		t.Errorf(
			"Reasons = %v, want %v (-want +got):\n%s",
			plan.Reasons,
			[]string{"runner image not present locally"},
			diff,
		)
	}
	if diff := cmp.Diff(ImageInfo{}, plan.Current); diff != "" {
		t.Errorf("Current = %+v, want the zero ImageInfo (-want +got):\n%s", plan.Current, diff)
	}
}

func TestBuildImageRechecksUnderLockAndSkipsConcurrentBuild(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	matchingLabels := seededRunnerLabels(t, "debian:trixie-slim@sha256:base")
	var built atomic.Int32
	var concurrentBuilt atomic.Bool
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if !concurrentBuilt.Load() {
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
			built.Add(1)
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

	// Hold the key's build lock through another open file description, start
	// BuildImage so it genuinely blocks on the flock, then let another builder
	// make the desired image current before releasing the lock.
	key := state.Key{Slug: "proj", Agent: a.Name()}
	lockDir := state.ProjectVMLockDir(key)
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatalf("mkdir lock dir: %v", err)
	}
	holder, err := os.OpenFile(filepath.Join(lockDir, state.ImageBuildLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open lock holder: %v", err)
	}
	if err := hostlock.Exclusive(holder); err != nil {
		_ = holder.Close()
		t.Fatalf("hold raw flock: %v", err)
	}
	type buildResult struct {
		info ImageInfo
		err  error
	}
	ui := &termiotest.Mock{}
	result := make(chan buildResult, 1)
	go func() {
		got, buildErr := BuildImage(context.Background(), docker.Get(), plan, ui)
		result <- buildResult{info: got, err: buildErr}
	}()
	select {
	case got := <-result:
		_ = holder.Close()
		t.Fatalf("BuildImage returned before the lock was released: info=%+v err=%v", got.info, got.err)
	case <-time.After(100 * time.Millisecond):
	}
	concurrentBuilt.Store(true)
	if err := holder.Close(); err != nil {
		t.Fatalf("close lock holder: %v", err)
	}
	var buildOutcome buildResult
	select {
	case buildOutcome = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("BuildImage did not return after the lock was released")
	}
	info, err := buildOutcome.info, buildOutcome.err
	if err != nil {
		t.Fatalf("BuildImage: %v", err)
	}
	if got := built.Load(); got != 0 {
		t.Errorf("docker build calls = %d, want 0 when the image became current under the lock", got)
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
	if strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "rebuilding runner image") {
		t.Errorf(
			"VerboseCalls = %v, want no stale rebuilding log after the recheck found the image current",
			ui.VerboseCalls,
		)
	}
	if !verboseContains(ui, "reusing runner image") {
		t.Errorf("VerboseCalls = %v, want the recheck's reuse log", ui.VerboseCalls)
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
				return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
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
				return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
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

func TestPlanImageWrapsResolveVersionErrors(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(ctx context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
	})
	resolveErr := errors.New("registry boom")
	resolver := func(context.Context, agent.Agent, string) (string, error) {
		return "", resolveErr
	}

	t.Run("immediate resolution", func(t *testing.T) {
		_, err := PlanImage(
			context.Background(), docker.Get(), a, nil, "proj",
			BuildOptions{AgentVersion: "1.2.3", Docker: dockerOff, ResolveVersion: resolver},
			&termiotest.Mock{},
		)
		if !errors.Is(err, resolveErr) || !strings.Contains(err.Error(), "resolve agent version") {
			t.Fatalf("PlanImage error = %v, want wrapped resolve error %v", err, resolveErr)
		}
	})
	t.Run("deferred resolution after missing image", func(t *testing.T) {
		_, err := PlanImage(
			context.Background(), docker.Get(), a, nil, "proj",
			BuildOptions{NoRebuild: true, Docker: dockerOff, ResolveVersion: resolver},
			&termiotest.Mock{},
		)
		if !errors.Is(err, resolveErr) || !strings.Contains(err.Error(), "resolve agent version") {
			t.Fatalf("PlanImage error = %v, want wrapped deferred resolve error %v", err, resolveErr)
		}
	})
}

func TestPlanImageWrapsRenderError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{})
	project := []byte("FROM debian:trixie-slim AS agents-sandbox-runner\n")
	_, err := PlanImage(
		context.Background(), docker.Get(), a, project, "proj",
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff},
		&termiotest.Mock{},
	)
	if err == nil {
		t.Fatal("PlanImage error = nil, want reserved-alias render error")
	}
	if !strings.Contains(err.Error(), "render Dockerfile") || errors.Unwrap(err) == nil {
		t.Fatalf("PlanImage error = %v, want a wrapped render error", err)
	}
}

func TestPlanImageForceReadsCurrentForDescription(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	runnerInspects := 0
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref != runnerTag("proj", a.Name()) {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			runnerInspects++
			return client.ImageInspectResult{
				ID: testDockerImageID,
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{
						dockerfileIDLabelKey: "old-id",
						agentVersionLabelKey: "1.2.3",
					},
					Env: []string{"PATH=/usr/bin"},
				},
			}, nil
		},
	})
	plan, err := PlanImage(
		context.Background(), docker.Get(), a, nil, "proj",
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff, Force: true},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}
	if !plan.NeedsBuild {
		t.Error("NeedsBuild = false, want true for forced rebuild")
	}
	if runnerInspects != 1 {
		t.Errorf("runner inspects = %d, want one describe-read under Force", runnerInspects)
	}
	if !plan.HasCurrent || plan.Current.Digest != testDockerImageID {
		t.Errorf("Current = (%+v, %v), want the inspected current image", plan.Current, plan.HasCurrent)
	}
	if plan.Current.DockerfileID != "old-id" || plan.Current.AgentVersion != "1.2.3" {
		t.Errorf("Current metadata = %+v, want old-id and 1.2.3", plan.Current)
	}
}

func TestBuildImageLockErrorWrapsCause(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(ctx context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
	})
	plan, err := PlanImage(
		context.Background(), docker.Get(), a, nil, "proj",
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}
	root := configpaths.Get().UserStateDir()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("mkdir state root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "locks"), []byte("blocker"), 0o600); err != nil {
		t.Fatalf("write locks blocker: %v", err)
	}
	_, err = BuildImage(context.Background(), docker.Get(), plan, &termiotest.Mock{})
	if err == nil || !strings.Contains(err.Error(), "acquire image build lock") {
		t.Fatalf("BuildImage error = %v, want lock acquisition error", err)
	}
	if !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("BuildImage error = %v, want ENOTDIR cause preserved", err)
	}
}

func TestInspectBuiltImageWrapsInspectErrorAndLogsDigest(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	inspectErr := errors.New("inspect boom")
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{}, inspectErr
		},
	})
	_, err := inspectBuiltImage(
		context.Background(),
		docker.Get(),
		"runner:tag",
		"proj",
		"opencode2",
		"id",
		&termiotest.Mock{},
	)
	if !errors.Is(err, inspectErr) || !strings.Contains(err.Error(), "cannot inspect built image") {
		t.Fatalf("inspectBuiltImage error = %v, want wrapped inspect error %v", err, inspectErr)
	}

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID:     testDockerImageID,
				Config: dockerConfigWith(testAgentVersion, []string{"PATH=/usr/bin"}),
			}, nil
		},
	})
	ui := &termiotest.Mock{}
	if _, err := inspectBuiltImage(
		context.Background(),
		docker.Get(),
		"runner:tag",
		"proj",
		"opencode2",
		"id",
		ui,
	); err != nil {
		t.Fatalf("inspectBuiltImage: %v", err)
	}
	want := "image runner:tag (digest " + testDockerImageID + ")"
	if !verboseContains(ui, want) {
		t.Errorf("VerboseCalls = %v, want %q", ui.VerboseCalls, want)
	}
}

func TestCloneBuildOptionsCopiesSlices(t *testing.T) {
	original := BuildOptions{
		CacheFrom:           []string{"from-a"},
		CacheTo:             []string{"to-a"},
		BuildCACertificates: []string{"/ca-a"},
	}
	cloned := cloneBuildOptions(original)
	original.CacheFrom[0] = "mutated-from"
	original.CacheTo[0] = "mutated-to"
	original.BuildCACertificates[0] = "/mutated-ca"
	if cloned.CacheFrom[0] != "from-a" || cloned.CacheTo[0] != "to-a" ||
		cloned.BuildCACertificates[0] != "/ca-a" {
		t.Errorf("cloneBuildOptions = %+v, want original slice values preserved", cloned)
	}
}

func TestBuildImageRefreshesBaseProvenanceUnderLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	const staleDigest = "sha256:stale-current"
	baseID := "sha256:old"
	runnerReady := false
	buildCalls := 0
	var capturedDockerfile []byte
	tag := runnerTag("proj", a.Name())
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: baseID}, nil
			}
			if ref != tag {
				return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
			}
			if !runnerReady {
				return client.ImageInspectResult{
					ID: staleDigest,
					Config: &dockerspec.DockerOCIImageConfig{
						Labels: map[string]string{dockerfileIDLabelKey: "stale-id"},
					},
				}, nil
			}
			return client.ImageInspectResult{
				ID: testDockerImageID,
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: seededRunnerLabels(t, "debian:trixie-slim@sha256:old"),
					Env:    []string{"PATH=/usr/bin"},
				},
			}, nil
		},
		ImageBuildFn: func(
			_ context.Context, r io.Reader, _ client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			buildCalls++
			capturedDockerfile = captureBuildContextDockerfile(t, r)
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})

	plan, err := PlanImage(
		context.Background(), docker.Get(), a, nil, "proj",
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}
	if !plan.NeedsBuild {
		t.Fatalf("NeedsBuild = false (reasons %v), want true for the stale image", plan.Reasons)
	}

	// Another builder installs the planned recipe from old base, then a forced
	// build refreshes the shared local base before this build takes its lock.
	runnerReady = true
	baseID = "sha256:new"
	ui := &termiotest.Mock{}
	if _, err := BuildImage(context.Background(), docker.Get(), plan, ui); err != nil {
		t.Fatalf("BuildImage: %v", err)
	}
	if buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1 after the local base advanced", buildCalls)
	}
	if !bytes.Equal(capturedDockerfile, plan.buildPlan.rendered) {
		t.Errorf("built Dockerfile = %q, want the approved rendered %q",
			capturedDockerfile, plan.buildPlan.rendered)
	}
	if !verboseContains(ui, "base image updated") {
		t.Errorf("VerboseCalls = %v, want the refreshed base-image reason", ui.VerboseCalls)
	}
}

func TestBuildImageHonorsContextCancellationWhileWaitingForLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	built := false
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
			context.Context, io.Reader, client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			built = true
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})
	plan, err := PlanImage(
		context.Background(), docker.Get(), a, nil, "proj",
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}
	key := state.Key{Slug: "proj", Agent: a.Name()}
	lockDir := state.ProjectVMLockDir(key)
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	holder, err := os.OpenFile(filepath.Join(lockDir, state.ImageBuildLockName), os.O_CREATE|os.O_RDWR, 0o600)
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
	if _, err := BuildImage(ctx, docker.Get(), plan, &termiotest.Mock{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("BuildImage(cancelled lock wait) error = %v, want DeadlineExceeded", err)
	}
	if built {
		t.Error("docker build ran after the lock wait was cancelled")
	}
}

func TestTagChangedSincePlan(t *testing.T) {
	tests := []struct {
		name    string
		plan    ImagePlan
		current runnerImageState
		want    bool
	}{
		{
			name:    "absent current",
			plan:    ImagePlan{},
			current: runnerImageState{},
			want:    false,
		},
		{
			name:    "absent current ignores stale fields",
			plan:    ImagePlan{},
			current: runnerImageState{Present: false, ImageID: "sha256:stale"},
			want:    false,
		},
		{
			name:    "empty baseline with present tag is superseded",
			plan:    ImagePlan{},
			current: runnerImageState{Present: true, ImageID: "sha256:new"},
			want:    true,
		},
		{
			name:    "empty baseline with present tag lacking identity is superseded",
			plan:    ImagePlan{},
			current: runnerImageState{Present: true},
			want:    true,
		},
		{
			name:    "matching digest is unchanged",
			plan:    ImagePlan{Current: ImageInfo{Digest: "sha256:same"}},
			current: runnerImageState{Present: true, ImageID: "sha256:same"},
			want:    false,
		},
		{
			name:    "matching dockerfile baseline without digest is unchanged",
			plan:    ImagePlan{Current: ImageInfo{DockerfileID: "same"}},
			current: runnerImageState{Present: true, DockerfileID: "same"},
			want:    false,
		},
		{
			name:    "digest baseline mismatch",
			plan:    ImagePlan{Current: ImageInfo{Digest: "sha256:a"}},
			current: runnerImageState{Present: true, ImageID: "sha256:new"},
			want:    true,
		},
		{
			name:    "dockerfile baseline fallback",
			plan:    ImagePlan{Current: ImageInfo{DockerfileID: "old"}},
			current: runnerImageState{Present: true, ImageID: "sha256:new"},
			want:    true,
		},
		{
			name:    "published dockerfile fallback",
			plan:    ImagePlan{Current: ImageInfo{Digest: "sha256:a"}},
			current: runnerImageState{Present: true, DockerfileID: "new"},
			want:    true,
		},
		{
			name:    "present tag without identity is not reported changed",
			plan:    ImagePlan{Current: ImageInfo{Digest: "sha256:a"}},
			current: runnerImageState{Present: true},
			want:    false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tagChangedSincePlan(tt.plan, tt.current); got != tt.want {
				t.Errorf("tagChangedSincePlan() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildImageDeferredPlanReusesTagMadeCurrent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	matchingLabels := seededRunnerLabels(t, "debian:trixie-slim@sha256:base")
	var concurrentBuilt atomic.Bool
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if !concurrentBuilt.Load() {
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
			context.Context, io.Reader, client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			t.Error("docker build ran although the tag was already made current")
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
	plan.deferred = true
	concurrentBuilt.Store(true)

	info, err := BuildImage(context.Background(), docker.Get(), plan, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("BuildImage = %v, want reuse of the now-current tag without a superseded error", err)
	}
	if info.Digest != testDockerImageID {
		t.Errorf("Digest = %q, want the now-current image %q", info.Digest, testDockerImageID)
	}
}

func TestBuildImageLockedRecheckFailsClosedOnInspectError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	tag := runnerTag("proj", a.Name())
	const staleDigest = "sha256:stale"
	inspectErr := errors.New("inspect boom")
	runnerInspects := 0
	buildCalls := 0
	tagDigest := staleDigest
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
			runnerInspects++
			switch runnerInspects {
			case 1:
				return client.ImageInspectResult{
					ID: tagDigest,
					Config: &dockerspec.DockerOCIImageConfig{
						Labels: map[string]string{dockerfileIDLabelKey: "stale-id"},
					},
				}, nil
			case 2:
				return client.ImageInspectResult{}, inspectErr
			default:
				return client.ImageInspectResult{
					ID: tagDigest,
					Config: &dockerspec.DockerOCIImageConfig{
						Labels: seededRunnerLabels(t, "debian:trixie-slim@sha256:base"),
						Env:    []string{"PATH=/usr/bin"},
					},
				}, nil
			}
		},
		ImageBuildFn: func(
			context.Context, io.Reader, client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			buildCalls++
			tagDigest = testDockerImageID
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})

	plan, err := PlanImage(
		context.Background(), docker.Get(), a, nil, "proj",
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}
	if !plan.NeedsBuild {
		t.Fatalf("NeedsBuild = false (reasons %v), want true for the stale image", plan.Reasons)
	}
	plan.deferred = true

	_, err = BuildImage(context.Background(), docker.Get(), plan, &termiotest.Mock{})
	if err == nil || !errors.Is(err, inspectErr) {
		t.Fatalf("BuildImage error = %v, want wrapped inspect error %v", err, inspectErr)
	}
	if !strings.Contains(err.Error(), "recheck runner image "+tag) {
		t.Errorf("BuildImage error = %v, want recheck context for %s", err, tag)
	}
	if buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 after an inspection error", buildCalls)
	}
	if tagDigest != staleDigest {
		t.Errorf("tag digest = %q, want unchanged stale digest %q", tagDigest, staleDigest)
	}
}

func TestBuildImageLockedRecheckNotFoundStillBuilds(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	tag := runnerTag("proj", a.Name())
	const newDigest = "sha256:built"
	built := false
	buildCalls := 0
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
			return client.ImageInspectResult{
				ID: newDigest,
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{agentVersionLabelKey: testAgentVersion},
					Env:    []string{"PATH=/usr/bin"},
				},
			}, nil
		},
		ImageBuildFn: func(
			context.Context, io.Reader, client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			buildCalls++
			built = true
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})

	plan, err := PlanImage(
		context.Background(), docker.Get(), a, nil, "proj",
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}
	if !plan.NeedsBuild {
		t.Fatalf("NeedsBuild = false (reasons %v), want true for the absent image", plan.Reasons)
	}

	info, err := BuildImage(context.Background(), docker.Get(), plan, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("BuildImage: %v", err)
	}
	if buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1 after a not-found recheck", buildCalls)
	}
	if info.Digest != newDigest {
		t.Errorf("Digest = %q, want %q", info.Digest, newDigest)
	}
}

func TestBuildImageEagerPlanFailsClosedOnInspectError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	tag := runnerTag("proj", a.Name())
	const staleDigest = "sha256:stale"
	inspectErr := errors.New("inspect boom")
	runnerInspects := 0
	buildCalls := 0
	tagDigest := staleDigest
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
			runnerInspects++
			switch runnerInspects {
			case 1:
				return client.ImageInspectResult{
					ID: tagDigest,
					Config: &dockerspec.DockerOCIImageConfig{
						Labels: map[string]string{dockerfileIDLabelKey: "stale-id"},
					},
				}, nil
			case 2:
				return client.ImageInspectResult{}, inspectErr
			default:
				return client.ImageInspectResult{
					ID: tagDigest,
					Config: &dockerspec.DockerOCIImageConfig{
						Labels: seededRunnerLabels(t, "debian:trixie-slim@sha256:base"),
						Env:    []string{"PATH=/usr/bin"},
					},
				}, nil
			}
		},
		ImageBuildFn: func(
			context.Context, io.Reader, client.ImageBuildOptions,
		) (client.ImageBuildResult, error) {
			buildCalls++
			tagDigest = testDockerImageID
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})

	plan, err := PlanImage(
		context.Background(), docker.Get(), a, nil, "proj",
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}
	if !plan.NeedsBuild {
		t.Fatalf("NeedsBuild = false (reasons %v), want true for the stale image", plan.Reasons)
	}

	_, err = BuildImage(context.Background(), docker.Get(), plan, &termiotest.Mock{})
	if err == nil || !errors.Is(err, inspectErr) {
		t.Fatalf("BuildImage error = %v, want wrapped inspect error %v", err, inspectErr)
	}
	if !strings.Contains(err.Error(), "recheck runner image "+tag) {
		t.Errorf("BuildImage error = %v, want recheck context for %s", err, tag)
	}
	if buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 after an inspection error", buildCalls)
	}
	if tagDigest != staleDigest {
		t.Errorf("tag digest = %q, want unchanged stale digest %q", tagDigest, staleDigest)
	}
}

func TestBuildImageInspectionFailureWithoutBuildReturnsError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	labels := seededRunnerLabels(t, "debian:trixie-slim@sha256:base")
	inspectErr := errors.New("inspect boom")
	inspectCalls := 0
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, ref string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			if ref == distroBaseRef {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			inspectCalls++
			if inspectCalls <= 2 {
				return client.ImageInspectResult{
					ID: testDockerImageID,
					Config: &dockerspec.DockerOCIImageConfig{
						Labels: labels,
						Env:    []string{"PATH=/usr/bin"},
					},
				}, nil
			}
			return client.ImageInspectResult{}, inspectErr
		},
	})

	plan, err := PlanImage(
		context.Background(), docker.Get(), a, nil, "proj",
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PlanImage: %v", err)
	}
	if plan.NeedsBuild {
		t.Fatalf("PlanImage NeedsBuild = true (reasons %v), want false", plan.Reasons)
	}
	_, err = BuildImage(context.Background(), docker.Get(), plan, &termiotest.Mock{})
	if !errors.Is(err, inspectErr) || errors.Is(err, errBuiltImageInspectionFailed) {
		t.Fatalf("BuildImage error = %v, want plain inspect failure %v", err, inspectErr)
	}
}

// TestPlanImageRejectsInvalidOwnedToolPaths guards the ownership contract on
// OwnedToolPaths at the build-plan entry point: the same invalid shapes the
// render refuses must fail PlanImage too.
func TestPlanImageRejectsInvalidOwnedToolPaths(t *testing.T) {
	for _, tc := range invalidOwnedToolPathsTestCases() {
		t.Run(tc.name, func(t *testing.T) {
			stub := stubOwnedToolPathAgent{owned: tc.owned, require: tc.node}
			configpathstest.WithMockConfigPaths(t)
			dockertest.WithDockerMock(t, &dockertest.MockDockerClient{})
			_, err := PlanImage(
				context.Background(), docker.Get(), stub, nil, "proj",
				BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOff},
				&termiotest.Mock{},
			)
			if err == nil {
				t.Errorf("PlanImage accepted OwnedToolPaths %v; want an error", tc.owned)
			}
		})
	}
}
