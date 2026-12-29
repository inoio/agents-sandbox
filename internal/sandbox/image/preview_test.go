package image

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	cmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/client"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestPreviewImageNoRebuildReportsReuseWithSkippedReasons pins that the dry run
// matches a real --no-rebuild run: reuse, with the skipped reasons.
func TestPreviewImageNoRebuildReportsReuseWithSkippedReasons(t *testing.T) {
	runnerAndBaseMock(t, seededRunnerLabels(t, "debian:trixie-slim@sha256:old"), "sha256:new")

	preview, err := previewRunnerImage(context.Background(), docker.Get(), agentOpencode(t), nil, "proj",
		BuildOptions{AgentVersion: "1.2.3", Docker: dockerOff, NoRebuild: true}, &termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("previewRunnerImage: %v", err)
	}
	if preview.NeedsBuild {
		t.Error("NeedsBuild = true, want reuse under --no-rebuild")
	}
	if diff := cmp.Diff([]string{"base image updated"}, preview.Reasons, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("Reasons = %v, want the skipped base-image reason (-want +got):\n%s", preview.Reasons, diff)
	}
}

// TestPreviewImageNeverResolvesVersion guards the core preview invariant: the
// read-only path must never resolve an agent version over the network, even
// when no version is pinned.
func TestPreviewImageNeverResolvesVersion(t *testing.T) {
	withMockAgentVersionResolver(t, func(context.Context, agent.Agent, string) (string, error) {
		t.Fatal("previewRunnerImage must not resolve the agent version")
		return "", nil
	})
	dockertest.WithNoopDockerMock(t)
	a := agentOpencode(t)

	p, err := previewRunnerImage(context.Background(), docker.Get(), a, nil, "slug",
		BuildOptions{AgentVersion: testAgentVersion}, &termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("previewRunnerImage: %v", err)
	}
	if !p.NeedsBuild {
		t.Error("NeedsBuild = false, want true")
	}
	if want := runnerTag("slug", "opencode2"); p.Tag != want {
		t.Errorf("Tag = %q, want %q", p.Tag, want)
	}
	if p.AgentVersion != testAgentVersion {
		t.Errorf("AgentVersion = %q, want %q", p.AgentVersion, testAgentVersion)
	}
	if p.ResolveVersionAtBuild {
		t.Error("ResolveVersionAtBuild = true, want false")
	}
}

// TestPreviewImageReportsReuseWhenDockerfileIDMatches pins the reuse branch: an
// existing image whose dockerfile-id label matches the rendered plan needs no
// build and yields no reasons.
func TestPreviewImageReportsReuseWhenDockerfileIDMatches(t *testing.T) {
	a := agentOpencode(t)
	rendered, err := RenderDockerfile(a, testAgentVersion, nil, dockerOff)
	if err != nil {
		t.Fatalf("RenderDockerfile: %v", err)
	}
	id := computeDockerfileID(rendered, testAgentVersion)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			_ context.Context, _ string, _ ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				Config: &dockerspec.DockerOCIImageConfig{Labels: map[string]string{dockerfileIDLabelKey: id}},
			}, nil
		},
	})

	p, err := previewRunnerImage(context.Background(), docker.Get(), a, nil, "slug",
		BuildOptions{AgentVersion: testAgentVersion}, &termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("previewRunnerImage: %v", err)
	}
	if p.NeedsBuild {
		t.Errorf("NeedsBuild = true, want false (reasons %v)", p.Reasons)
	}
	if len(p.Reasons) != 0 {
		t.Errorf("Reasons = %v, want empty", p.Reasons)
	}
}

// TestPreviewImageReportsGuestHelperCapability pins that the read-only preview
// carries the inspected image's presence and guest-helper capability so callers
// can apply the same compatibility rejection as the real run.
func TestPreviewImageReportsGuestHelperCapability(t *testing.T) {
	a := agentOpencode(t)
	rendered, err := RenderDockerfile(a, testAgentVersion, nil, dockerOff)
	if err != nil {
		t.Fatalf("RenderDockerfile: %v", err)
	}
	id := computeDockerfileID(rendered, testAgentVersion)
	for name, tc := range map[string]struct {
		labels map[string]string
		want   bool
	}{
		"supported": {labels: map[string]string{
			dockerfileIDLabelKey: id,
			guestHelperLabelKey:  guestHelperLabelValue,
		}, want: true},
		"pre-helper": {labels: map[string]string{dockerfileIDLabelKey: id}, want: false},
	} {
		t.Run(name, func(t *testing.T) {
			dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
				ImageInspectFn: func(
					_ context.Context, _ string, _ ...client.ImageInspectOption,
				) (client.ImageInspectResult, error) {
					return client.ImageInspectResult{
						Config: &dockerspec.DockerOCIImageConfig{Labels: tc.labels},
					}, nil
				},
			})

			p, err := previewRunnerImage(context.Background(), docker.Get(), a, nil, "slug",
				BuildOptions{AgentVersion: testAgentVersion}, &termiotest.Mock{},
			)
			if err != nil {
				t.Fatalf("previewRunnerImage: %v", err)
			}
			if !p.ImagePresent {
				t.Error("ImagePresent = false, want true")
			}
			if p.GuestHelperSupported != tc.want {
				t.Errorf("GuestHelperSupported = %v, want %v", p.GuestHelperSupported, tc.want)
			}
		})
	}
}

// TestPreviewImageReportsComposeIdentityChange pins that the read-only preview
// names a changed Compose identity component like the real build decision does.
func TestPreviewImageReportsComposeIdentityChange(t *testing.T) {
	old := computeImageIdentity(nil, testAgentVersion, true, true)
	old.User = hostUserIdentity(os.Getuid(), os.Getgid())
	old.BaseImage = "debian:trixie-slim@sha256:same"
	labels := identityLabels(old)
	labels[dockerfileIDLabelKey] = "stale"
	runnerAndBaseMock(t, labels, "sha256:same")

	p, err := previewRunnerImage(context.Background(), docker.Get(), agentOpencode(t), nil, "proj",
		BuildOptions{AgentVersion: testAgentVersion, Docker: dockerOn}, &termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("previewRunnerImage: %v", err)
	}
	if !p.NeedsBuild {
		t.Fatal("NeedsBuild = false, want true for a changed Compose identity")
	}
	if diff := cmp.Diff([]string{"docker-compose changed"}, p.Reasons, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("Reasons = %v, want [docker-compose changed] (-want +got):\n%s", p.Reasons, diff)
	}
}

// TestPreviewImageForcedBuild pins that a forced rebuild is reported without
// inspecting an image.
func TestPreviewImageForcedBuild(t *testing.T) {
	dockertest.WithNoopDockerMock(t)
	a := agentOpencode(t)

	p, err := previewRunnerImage(context.Background(), docker.Get(), a, nil, "slug",
		BuildOptions{AgentVersion: testAgentVersion, Force: true}, &termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("previewRunnerImage: %v", err)
	}
	if !p.NeedsBuild {
		t.Error("NeedsBuild = false, want true")
	}
	if !slices.Contains(p.Reasons, "forced by --rebuild") {
		t.Errorf("Reasons = %v, want the forced reason", p.Reasons)
	}
}

// TestPreviewImageEmptyVersionReportsResolveAtBuild pins that an unpinned
// version is reported as resolved at build time, without resolving it now.
func TestPreviewImageEmptyVersionReportsResolveAtBuild(t *testing.T) {
	withMockAgentVersionResolver(t, func(context.Context, agent.Agent, string) (string, error) {
		t.Fatal("previewRunnerImage must not resolve the agent version")
		return "", nil
	})
	dockertest.WithNoopDockerMock(t)
	a := agentOpencode(t)

	p, err := previewRunnerImage(context.Background(), docker.Get(), a, nil, "slug", BuildOptions{}, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("previewRunnerImage: %v", err)
	}
	if !p.ResolveVersionAtBuild {
		t.Error("ResolveVersionAtBuild = false, want true")
	}
	if p.AgentVersion != "" {
		t.Errorf("AgentVersion = %q, want empty", p.AgentVersion)
	}
}

// TestPreviewImageDelegatesToReadOnlyPlan exercises the exported entry: it warns
// ignored project config and delegates to the read-only plan path with the
// caller-supplied project Dockerfile bytes.
func TestPreviewImageDelegatesToReadOnlyPlan(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withMockAgentVersionResolver(t, func(context.Context, agent.Agent, string) (string, error) {
		t.Fatal("PreviewImage must not resolve the agent version")
		return "", nil
	})
	dockertest.WithNoopDockerMock(t)
	a := agentOpencode(t)

	p, err := PreviewImage(
		context.Background(),
		docker.Get(),
		configpaths.Get(),
		a,
		"slug",
		nil,
		BuildOptions{AgentVersion: testAgentVersion},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("PreviewImage: %v", err)
	}
	if want := runnerTag("slug", "opencode2"); p.Tag != want {
		t.Errorf("Tag = %q, want %q", p.Tag, want)
	}
}

// TestPreviewImageSurfacesRenderError pins that a plan that cannot render (a
// reserved stage alias) fails the preview instead of reporting a bogus plan.
func TestPreviewImageSurfacesRenderError(t *testing.T) {
	dockertest.WithNoopDockerMock(t)
	a := agentOpencode(t)
	project := []byte("FROM ubuntu:24.04 AS " + baseStageAlias + "\nRUN echo hi\n")

	_, err := previewRunnerImage(context.Background(), docker.Get(), a, project, "slug",
		BuildOptions{AgentVersion: testAgentVersion}, &termiotest.Mock{},
	)
	if err == nil {
		t.Fatal("expected a render error for a reserved stage alias")
	}
}

// TestPreviewImageWarnsIgnoredWorktreeConfig pins the same warning on the
// PreviewImage entry.
func TestPreviewImageWarnsIgnoredWorktreeConfig(t *testing.T) {
	synthesizeBareWorktree(t, true)
	dockertest.WithDefaultErrorDockerMock(t)
	ui := &termiotest.Mock{}

	_, _ = PreviewImage(
		context.Background(),
		docker.Get(),
		configpaths.Get(),
		agentOpencode(t),
		"slug",
		nil,
		BuildOptions{AgentVersion: testAgentVersion},
		ui,
	)

	assertWarnsIgnoredWorktreeConfig(t, ui)
}

// TestRunnerDockerfileIDMatchesTheRenderedPlan pins the exported identity
// helper that higher-layer preview tests seed an image label with: it must equal
// computeDockerfileID over the rendered project Dockerfile, so a seeded image
// matches the plan the preview computes.
func TestRunnerDockerfileIDMatchesTheRenderedPlan(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)

	id, err := RunnerDockerfileID(configpaths.Get(), a, testAgentVersion, dockerOff)
	if err != nil {
		t.Fatalf("RunnerDockerfileID: %v", err)
	}
	rendered, err := RenderProjectDockerfile(a, testAgentVersion, nil, dockerOff)
	if err != nil {
		t.Fatalf("RenderProjectDockerfile: %v", err)
	}
	if want := computeDockerfileID(rendered, testAgentVersion); id != want {
		t.Errorf("RunnerDockerfileID = %q, want %q", id, want)
	}
}

// TestRunnerDockerfileIDSurfacesRenderError pins that a project Dockerfile that
// cannot render propagates the error instead of returning a bogus id.
func TestRunnerDockerfileIDSurfacesRenderError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := agentOpencode(t)
	dockerfilePath := configpaths.Get().ProjectDockerfile()
	if err := os.MkdirAll(filepath.Dir(dockerfilePath), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(dockerfilePath, []byte("FROM ubuntu:24.04 AS "+baseStageAlias+"\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if _, err := RunnerDockerfileID(configpaths.Get(), a, testAgentVersion, dockerOff); err == nil {
		t.Fatal("expected a render error for a reserved stage alias")
	}
}
