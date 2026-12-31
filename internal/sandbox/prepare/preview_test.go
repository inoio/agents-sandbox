package prepare

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/client"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/docslink"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	sandboximage "github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func TestPreviewSandboxReportsBuildAndCreate(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	absentImageDockerMock(t)
	resolutions := noVolumeCreateMock(t)

	ui := termiotest.NewTestMock(t)
	p, err := PreviewSandbox(context.Background(), resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}), &ui)
	if err != nil {
		t.Fatalf("PreviewSandbox() error = %v", err)
	}
	if *resolutions != 1 {
		t.Errorf("msb.Get resolved %d times, want once per PreviewSandbox", *resolutions)
	}
	if !p.BuildImage {
		t.Errorf("BuildImage = false, want true (reasons %v)", p.BuildReasons)
	}
	if !slices.Contains(p.BuildReasons, "runner image not present locally") {
		t.Errorf("BuildReasons = %v, want the absent-image reason", p.BuildReasons)
	}
	if !p.CreateHome {
		t.Error("CreateHome = false, want true with no recorded volume")
	}
	if p.HomeVolume != "" {
		t.Errorf("HomeVolume = %q, want empty on the create branch", p.HomeVolume)
	}
	if p.ResolveVersionAtBuild != true {
		t.Error("ResolveVersionAtBuild = false, want true when no version is known yet")
	}
	if p.UpgradeCheckSkipped {
		t.Error("UpgradeCheckSkipped = true, want false when resolution is deferred")
	}
}

// TestPreviewSandboxRefusesAnUnparseableSecretFile pins that the preview fails
// on a secret file a real run would refuse, naming it.
func TestPreviewSandboxRefusesAnUnparseableSecretFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	absentImageDockerMock(t)
	noVolumeCreateMock(t)
	secretFile := configpaths.ConfigScopes(configpaths.Get(), "")[0].EnvSecretYAMLFile()
	testutil.WritePath(t, secretFile, "API_KEY: [\n")

	ui := termiotest.NewTestMock(t)
	_, err := PreviewSandbox(context.Background(), resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}), &ui)

	if err == nil || !strings.Contains(err.Error(), secretFile) {
		t.Fatalf("PreviewSandbox error = %v, want one naming %s", err, secretFile)
	}
}

// TestPreviewSandboxRefusesProvisioningWriteUnderBindMount pins that the
// read-only preview reports the same mount-write conflict as a real run.
func TestPreviewSandboxRefusesProvisioningWriteUnderBindMount(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	absentImageDockerMock(t)
	noVolumeCreateMock(t)

	mountSource := t.TempDir()
	homeSource := filepath.Join(mountSource, "settings.xml")
	testutil.WritePath(t, homeSource, "<settings/>")
	configFile := filepath.Join(configpaths.Get().UserConfigDir(), "config.yaml")
	testutil.WritePath(t, configFile, ""+
		"mounts:\n"+
		"  /home/dev/.m2: "+mountSource+"\n"+
		"home:\n"+
		"  .m2/settings.xml: "+homeSource+"\n")

	ui := termiotest.NewTestMock(t)
	_, err := PreviewSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{
			Agent: "opencode2",
			Mounts: mounts.Mounts{
				"/home/dev/.m2": {Source: mountSource, ConfigFile: configFile},
			},
		}),
		&ui,
	)
	if err == nil {
		t.Fatal("PreviewSandbox succeeded, want a mount-write conflict error")
	}
	for _, want := range []string{configFile, "/home/dev/.m2", mountSource, `.m2/settings.xml`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("PreviewSandbox error = %v, want it to name %q", err, want)
		}
	}
}

// TestPreviewSandboxWithoutMountsSkipsTheMountWriteCheck pins that the mount
// check is gated on configured mounts: a provisioning config that would fail
// the check must not be loaded when no mount is configured.
func TestPreviewSandboxWithoutMountsSkipsTheMountWriteCheck(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	absentImageDockerMock(t)
	noVolumeCreateMock(t)
	testutil.WritePath(
		t,
		filepath.Join(configpaths.Get().UserConfigDir(), "config.yaml"),
		"home:\n  .x: 42\n",
	)

	ui := termiotest.NewTestMock(t)
	if _, err := PreviewSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		&ui,
	); err != nil {
		t.Fatalf("PreviewSandbox error = %v, want no mount check without configured mounts", err)
	}
}

// TestPreviewSandboxValidatesGroupSecretFiles pins that preview validates a
// group secret file just as a real run does, naming the file.
func TestPreviewSandboxValidatesGroupSecretFiles(t *testing.T) {
	groupConfigDir, _ := withGroupConfigScopes(t)
	broken := filepath.Join(groupConfigDir, configpaths.EnvSecretFileName+".yaml")
	testutil.WritePath(t, broken, "API_KEY: [\n")

	ui := termiotest.NewTestMock(t)
	_, err := PreviewSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Agent: "opencode2", ConfigSlug: "widget-abc"}),
		&ui,
	)
	if err == nil || !strings.Contains(err.Error(), broken) {
		t.Fatalf("PreviewSandbox error = %v, want one naming %s", err, broken)
	}
}

// TestPreviewSandboxRefusesInterceptOffWithGroupSecret pins that preview loads
// a group secret into its secret validation, so interception-off refuses it
// without printing the value.
func TestPreviewSandboxRefusesInterceptOffWithGroupSecret(t *testing.T) {
	groupConfigDir, _ := withGroupConfigScopes(t)
	const secretValue = "group-sk-never-shown"
	testutil.WritePath(
		t,
		filepath.Join(groupConfigDir, configpaths.EnvSecretFileName+".yaml"),
		"API_KEY:\n  value: "+secretValue+"\n  host: api.example.com\n",
	)

	ui := termiotest.NewTestMock(t)
	_, err := PreviewSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{
			Agent:      "opencode2",
			ConfigSlug: "widget-abc",
			Network:    network.Policy{InterceptTLS: network.InterceptOff},
		}),
		&ui,
	)
	if !errors.Is(err, network.ErrInterceptOffWithSecrets) {
		t.Fatalf("PreviewSandbox error = %v, want ErrInterceptOffWithSecrets", err)
	}
	if !strings.Contains(err.Error(), "API_KEY") {
		t.Errorf("PreviewSandbox error = %q, want it to name the group secret", err)
	}
	if strings.Contains(err.Error(), secretValue) {
		t.Errorf("PreviewSandbox error = %q, want no secret value", err)
	}
}

// TestPreviewSandboxRefusesInterceptionOffWithSecrets pins that the preview
// reports the refusal a real run ends in, and that a learning run, which turns
// interception on for its session, and `off` without a secret are not refused.
func TestPreviewSandboxRefusesInterceptionOffWithSecrets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	absentImageDockerMock(t)
	noVolumeCreateMock(t)
	ui := termiotest.NewTestMock(t)
	opts := resolvedRunOptions(t, options.RunOptions{
		Agent: "opencode2", ConfigSlug: "widget-abc", Network: network.Policy{InterceptTLS: network.InterceptOff},
	})

	if _, err := PreviewSandbox(context.Background(), opts, &ui); err != nil {
		t.Fatalf("PreviewSandbox without a secret = %v, want nil", err)
	}

	secretDir := configpaths.Get().UserSlugConfigDir("widget-abc")
	testutil.WriteFile(t, secretDir, "env.secret.yaml", "API_KEY: {value: sk-never-shown, host: api.example.com}\n")
	_, err := PreviewSandbox(context.Background(), opts, &ui)
	if !errors.Is(err, network.ErrInterceptOffWithSecrets) {
		t.Fatalf("PreviewSandbox error = %v, want ErrInterceptOffWithSecrets", err)
	}
	if want := "API_KEY from " + secretDir; !strings.Contains(err.Error(), want) {
		t.Errorf("PreviewSandbox error = %q, want it to contain %q", err, want)
	}
	if strings.Contains(err.Error(), "sk-never-shown") {
		t.Errorf("PreviewSandbox error = %q, want no secret value", err)
	}

	opts.Learn = true
	if _, err = PreviewSandbox(context.Background(), opts, &ui); err != nil {
		t.Errorf("PreviewSandbox of a learning run = %v, want nil", err)
	}
}

func TestPreviewSandboxReportsReuse(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := opencodeAgent(t)

	id, err := sandboximage.RunnerDockerfileID(configpaths.Get(), a, "1.0.0", options.DockerSetting{})
	if err != nil {
		t.Fatalf("RunnerDockerfileID: %v", err)
	}
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			context.Context, string, ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{dockerfileIDLabel: id},
				},
			}, nil
		},
	})
	k := previewKey()
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "vol-1"}},
	})
	if err := seedHomeState(k, state.HomeState{HomeVolume: "vol-1", AgentVersion: "1.0.0"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	ui := termiotest.NewTestMock(t)
	p, err := PreviewSandbox(context.Background(), resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}), &ui)
	if err != nil {
		t.Fatalf("PreviewSandbox() error = %v", err)
	}
	if p.BuildImage {
		t.Errorf("BuildImage = true, want false (reasons %v)", p.BuildReasons)
	}
	if p.CreateHome {
		t.Error("CreateHome = true, want false for a present recorded volume")
	}
	if p.HomeVolume != "vol-1" {
		t.Errorf("HomeVolume = %q, want %q", p.HomeVolume, "vol-1")
	}
	if p.AgentVersion != "1.0.0" {
		t.Errorf("AgentVersion = %q, want %q", p.AgentVersion, "1.0.0")
	}
	if p.ResolveVersionAtBuild {
		t.Error("ResolveVersionAtBuild = true, want false for a recorded version")
	}
	if !p.UpgradeCheckSkipped {
		t.Error("UpgradeCheckSkipped = false, want true for a known recorded version")
	}
}

// TestPreviewSandboxNoRebuildRejectsPreHelperImage pins that the preview
// applies the same compatibility rejection as the real plan-image stage: an
// existing pre-helper image cannot be reused under --no-rebuild.
func TestPreviewSandboxNoRebuildRejectsPreHelperImage(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := opencodeAgent(t)
	id, err := sandboximage.RunnerDockerfileID(configpaths.Get(), a, "1.0.0", options.DockerSetting{})
	if err != nil {
		t.Fatalf("RunnerDockerfileID: %v", err)
	}
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			context.Context, string, ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{dockerfileIDLabel: id},
				},
			}, nil
		},
	})
	noVolumeCreateMock(t)

	ui := termiotest.NewTestMock(t)
	_, err = PreviewSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Agent: "opencode2", NoRebuild: true}),
		&ui,
	)
	if err == nil || !strings.Contains(err.Error(), "--no-rebuild") ||
		!strings.Contains(err.Error(), "guest helper") {
		t.Fatalf("PreviewSandbox error = %v, want --no-rebuild guest-helper rejection", err)
	}
}

// TestPreviewSandboxNoRebuildAllowsSupportedOrAbsentImage pins the other side
// of the preview parity rule: a supported image is reused and a missing image
// would be built, both without rejection.
func TestPreviewSandboxNoRebuildAllowsSupportedOrAbsentImage(t *testing.T) {
	t.Run("supported image reuses", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		a := opencodeAgent(t)
		id, err := sandboximage.RunnerDockerfileID(configpaths.Get(), a, "1.0.0", options.DockerSetting{})
		if err != nil {
			t.Fatalf("RunnerDockerfileID: %v", err)
		}
		dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
			ImageInspectFn: func(
				context.Context, string, ...client.ImageInspectOption,
			) (client.ImageInspectResult, error) {
				return client.ImageInspectResult{
					Config: &dockerspec.DockerOCIImageConfig{
						Labels: map[string]string{
							dockerfileIDLabel: id,
							guestHelperLabel:  guestHelperCapability,
						},
					},
				}, nil
			},
		})
		k := previewKey()
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "vol-1"}},
		})
		if err := seedHomeState(k, state.HomeState{HomeVolume: "vol-1", AgentVersion: "1.0.0"}); err != nil {
			t.Fatalf("seedHomeState: %v", err)
		}

		ui := termiotest.NewTestMock(t)
		p, err := PreviewSandbox(
			context.Background(),
			resolvedRunOptions(t, options.RunOptions{Agent: "opencode2", NoRebuild: true}),
			&ui,
		)
		if err != nil {
			t.Fatalf("PreviewSandbox() error = %v", err)
		}
		if p.BuildImage {
			t.Errorf("BuildImage = true, want false (reasons %v)", p.BuildReasons)
		}
	})

	t.Run("absent image would build", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		absentImageDockerMock(t)
		noVolumeCreateMock(t)
		ui := termiotest.NewTestMock(t)
		p, err := PreviewSandbox(
			context.Background(),
			resolvedRunOptions(t, options.RunOptions{Agent: "opencode2", NoRebuild: true}),
			&ui,
		)
		if err != nil {
			t.Fatalf("PreviewSandbox() error = %v", err)
		}
		if !p.BuildImage {
			t.Errorf("BuildImage = false, want true (reasons %v)", p.BuildReasons)
		}
	})
}

// TestPreviewSandboxReconcilesStaleRecordedVersionWithImageLabel pins that the
// preview lets the existing image's label win over a disagreeing recorded
// version, matching the real run: a stale record must not make the preview
// report an older version or a phantom rebuild.
func TestPreviewSandboxReconcilesStaleRecordedVersionWithImageLabel(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	// TestMain stubs the seam to "no image"; restore the real reader so the
	// docker mock's label is what supplies the version.
	orig := existingAgentVersion
	existingAgentVersion = sandboximage.ExistingAgentVersion
	t.Cleanup(func() { existingAgentVersion = orig })
	a := opencodeAgent(t)

	id, err := sandboximage.RunnerDockerfileID(configpaths.Get(), a, "2.0.0", options.DockerSetting{})
	if err != nil {
		t.Fatalf("RunnerDockerfileID: %v", err)
	}
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			context.Context, string, ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{
						dockerfileIDLabel: id,
						agentVersionLabel: "2.0.0",
					},
				},
			}, nil
		},
	})
	k := previewKey()
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "vol-1"}},
	})
	if err := seedHomeState(k, state.HomeState{HomeVolume: "vol-1", AgentVersion: "1.0.0"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	ui := termiotest.NewTestMock(t)
	p, err := PreviewSandbox(context.Background(), resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}), &ui)
	if err != nil {
		t.Fatalf("PreviewSandbox() error = %v", err)
	}
	if p.AgentVersion != "2.0.0" {
		t.Errorf("AgentVersion = %q, want the image label %q", p.AgentVersion, "2.0.0")
	}
	if p.BuildImage {
		t.Errorf("BuildImage = true, want false (the real run reuses; reasons %v)", p.BuildReasons)
	}
}

func TestPreviewSandboxRecoversVersionFromImageLabelReadOnly(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	// The seam is what supplies the recovered version; the docker mock below
	// only feeds PreviewImage's image decision.
	orig := existingAgentVersion
	existingAgentVersion = func(context.Context, docker.Client, string, string) (string, bool) { return "1.0.0", true }
	t.Cleanup(func() { existingAgentVersion = orig })
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			context.Context, string, ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{agentVersionLabel: "1.0.0"},
				},
			}, nil
		},
	})
	noVolumeCreateMock(t)

	ui := termiotest.NewTestMock(t)
	p, err := PreviewSandbox(context.Background(), resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}), &ui)
	if err != nil {
		t.Fatalf("PreviewSandbox() error = %v", err)
	}
	if p.AgentVersion != "1.0.0" {
		t.Errorf("AgentVersion = %q, want the recovered %q", p.AgentVersion, "1.0.0")
	}
	if p.ResolveVersionAtBuild {
		t.Error("ResolveVersionAtBuild = true, want false for a recovered version")
	}
	if !p.UpgradeCheckSkipped {
		t.Error("UpgradeCheckSkipped = false, want true for a recovered known version")
	}
	if _, err := os.Stat(filepath.Join(state.KeyDir(previewKey()), "state.yaml")); !os.IsNotExist(err) {
		t.Errorf("preview recorded a HomeState: stat error = %v, want not-exist", err)
	}
}

// TestPreviewSandboxWithoutUpgradeCheckerReadsImageLabel pins preview parity
// with every other agent: the no-checker guard lives only in
// resolveBuildVersion, so the preview still lets the existing image label win
// over the recorded cache and never writes state.
func TestPreviewSandboxWithoutUpgradeCheckerReadsImageLabel(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	absentImageDockerMock(t)
	noVolumeCreateMock(t)
	k := previewKey()
	seedAgentState(t, k, "1.5.0", state.AgentSourceTool)
	statePath := filepath.Join(state.KeyDir(k), "state.yaml")
	before, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	withExistingAgentVersionValue(t, "2.0.0")

	opts := resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"})
	opts.ResolvedAgent = opencodeResolved(t)
	opts.ResolvedAgent.Upgrade = nil
	ui := termiotest.NewTestMock(t)
	p, err := PreviewSandbox(context.Background(), opts, &ui)
	if err != nil {
		t.Fatalf("PreviewSandbox() error = %v", err)
	}
	if p.AgentVersion != "2.0.0" {
		t.Errorf("AgentVersion = %q, want image label %q for a checkerless agent", p.AgentVersion, "2.0.0")
	}
	if !p.UpgradeCheckSkipped {
		t.Error("UpgradeCheckSkipped = false, want true for a known image-label version")
	}
	after, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("ReadFile after preview: %v", err)
	}
	if !bytes.Equal(after, before) {
		t.Errorf("preview changed state: got %q, want %q", after, before)
	}
}

func TestPreviewSandboxPinnedVersionWinsAndNeverChecksNetwork(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	absentImageDockerMock(t)
	noVolumeCreateMock(t)

	fatalLatest := func(context.Context, agent.Agent) (string, error) {
		t.Fatal("PreviewSandbox must not run the upgrade check")
		return "", nil
	}

	ui := termiotest.NewTestMock(t)
	p, err := PreviewSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{
			Agent: "opencode2", AgentVersion: "2.0.0",
			Seams: options.Seams{AgentLatestVersion: fatalLatest},
		}),
		&ui,
	)
	if err != nil {
		t.Fatalf("PreviewSandbox() error = %v", err)
	}
	if p.AgentVersion != "2.0.0" {
		t.Errorf("AgentVersion = %q, want the pin %q", p.AgentVersion, "2.0.0")
	}
	if p.UpgradeCheckSkipped {
		t.Error("UpgradeCheckSkipped = true, want false for an explicit pin (nothing to disclose)")
	}
}

func TestPreviewSandboxCorruptStateReportsCreate(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	absentImageDockerMock(t)
	noVolumeCreateMock(t)

	k := previewKey()
	if err := os.MkdirAll(state.KeyDir(k), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	statePath := filepath.Join(state.KeyDir(k), "state.yaml")
	corrupt := []byte("{ corrupted: yaml: [")
	testutil.WriteFile(t, state.KeyDir(k), "state.yaml", string(corrupt))

	ui := termiotest.NewTestMock(t)
	p, err := PreviewSandbox(context.Background(), resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}), &ui)
	if err != nil {
		t.Fatalf("PreviewSandbox() error = %v, want a tolerated corrupt state", err)
	}
	if !p.CreateHome {
		t.Error("CreateHome = false, want true for a corrupt state with no live mount")
	}
	got, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !bytes.Equal(got, corrupt) {
		t.Errorf("state file changed: got %q, want %q", got, corrupt)
	}
}

// TestPreviewSandboxUserProvidedAgentIgnoresPin pins the user-provided-agent
// precedence: like resolveBuildVersion, the preview ignores --agent-version for
// an agent the tool does not own, so it reports the recorded version and the
// reuse a real run would get instead of a phantom rebuild.
func TestPreviewSandboxUserProvidedAgentIgnoresPin(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := opencodeAgent(t)
	k := previewKey()

	id, err := sandboximage.RunnerDockerfileID(configpaths.Get(), a, "1.0.0", options.DockerSetting{})
	if err != nil {
		t.Fatalf("RunnerDockerfileID: %v", err)
	}
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			context.Context, string, ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{dockerfileIDLabel: id},
				},
			}, nil
		},
	})
	noVolumeCreateMock(t)
	seedAgentState(t, k, "1.0.0", state.AgentSourceUser)

	fatalLatest := func(context.Context, agent.Agent) (string, error) {
		t.Fatal("PreviewSandbox must not run the upgrade check for a user-provided agent")
		return "", nil
	}

	ui := termiotest.NewTestMock(t)
	p, err := PreviewSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{
			Agent: "opencode2", AgentVersion: "9.9.9",
			Seams: options.Seams{AgentLatestVersion: fatalLatest},
		}),
		&ui,
	)
	if err != nil {
		t.Fatalf("PreviewSandbox() error = %v", err)
	}
	if p.AgentVersion != "1.0.0" {
		t.Errorf("AgentVersion = %q, want the recorded %q (the pin must be ignored)", p.AgentVersion, "1.0.0")
	}
	if p.BuildImage {
		t.Errorf("BuildImage = true, want false (the real run reuses the 1.0.0 image; reasons %v)", p.BuildReasons)
	}
	if p.UpgradeCheckSkipped {
		t.Error("UpgradeCheckSkipped = true, want false for a user-provided agent (never upgrade-checked)")
	}
}

// TestPreviewSandboxUserProvidedAgentNeverRecoversVersion pins that a
// user-provided agent with no recorded version defers resolution to build time
// instead of recovering a version from the image label, matching the real run.
func TestPreviewSandboxUserProvidedAgentNeverRecoversVersion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	absentImageDockerMock(t)
	noVolumeCreateMock(t)
	seedAgentState(t, previewKey(), "", state.AgentSourceUser)

	orig := existingAgentVersion
	existingAgentVersion = func(context.Context, docker.Client, string, string) (string, bool) {
		t.Fatal("PreviewSandbox must not recover a version for a user-provided agent")
		return "", false
	}
	t.Cleanup(func() { existingAgentVersion = orig })

	ui := termiotest.NewTestMock(t)
	p, err := PreviewSandbox(context.Background(), resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}), &ui)
	if err != nil {
		t.Fatalf("PreviewSandbox() error = %v", err)
	}
	if !p.ResolveVersionAtBuild {
		t.Error("ResolveVersionAtBuild = false, want true for a user-provided agent with no recorded version")
	}
	if p.UpgradeCheckSkipped {
		t.Error("UpgradeCheckSkipped = true, want false when resolution is deferred")
	}
}

func TestPreviewSandboxForcedRebuildReportsBuild(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithNoopDockerMock(t)
	noVolumeCreateMock(t)

	ui := termiotest.NewTestMock(t)
	p, err := PreviewSandbox(context.Background(), resolvedRunOptions(t, options.RunOptions{Rebuild: true}), &ui)
	if err != nil {
		t.Fatalf("PreviewSandbox() error = %v", err)
	}
	if !p.BuildImage {
		t.Error("BuildImage = false, want true for --rebuild")
	}
	if !slices.Contains(p.BuildReasons, "forced by --rebuild") {
		t.Errorf("BuildReasons = %v, want the forced reason", p.BuildReasons)
	}
}

func TestPreviewSandboxUnknownAgentErrors(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	ui := termiotest.NewTestMock(t)
	if _, err := PreviewSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Agent: "nope"}),
		&ui,
	); err == nil {
		t.Fatal("expected an error for an unknown agent")
	}
}

// TestPreviewSandboxWorkspaceDirError pins that a deleted working directory
// fails the preview with the not-exist cause.
func TestPreviewSandboxWorkspaceDirError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Remove(dir); err != nil {
		t.Skipf("cannot remove cwd: %v", err)
	}

	ui := termiotest.NewTestMock(t)
	if _, err := PreviewSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		&ui,
	); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("PreviewSandbox error = %v, want fs.ErrNotExist", err)
	}
}

// TestPreviewSandboxErrorsWhenIdentityUnresolvable pins #354 on the dry-run
// preview path, which resolves the cwd before it derives an identity.
func TestPreviewSandboxErrorsWhenIdentityUnresolvable(t *testing.T) {
	t.Chdir(unresolvableIdentityDir(t))

	ui := termiotest.NewTestMock(t)
	_, err := PreviewSandbox(context.Background(), resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}), &ui)
	if err == nil {
		t.Fatal("PreviewSandbox succeeded with an unresolvable identity, want an error")
	}
}

// TestPreviewSandboxRefusesOutsideWorktree pins that the preview reports the
// same outside-worktree refusal as a real run, before inspecting Docker or msb.
func TestPreviewSandboxRefusesOutsideWorktree(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	checkout, worktree := outsideWorktreeDir(t)
	t.Chdir(worktree)

	ui := termiotest.NewTestMock(t)
	_, err := PreviewSandbox(context.Background(), resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}), &ui)
	if err == nil {
		t.Fatal("PreviewSandbox succeeded in an outside worktree, want a refusal")
	}
	for _, want := range []string{"outside its checkout", worktree, checkout, docslink.PageURL("recipes/bare-worktrees")} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("PreviewSandbox error = %v, want it to name %q", err, want)
		}
	}
}

func TestPreviewSandboxSurfacesRenderError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithNoopDockerMock(t)
	noVolumeCreateMock(t)

	dockerfilePath := configpaths.Get().ProjectDockerfile()
	if err := os.MkdirAll(filepath.Dir(dockerfilePath), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	testutil.WritePath(t, dockerfilePath, "FROM ubuntu:24.04 AS agents-sandbox-base\n")

	ui := termiotest.NewTestMock(t)
	if _, err := PreviewSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		&ui,
	); err == nil {
		t.Fatal("expected the render error for a reserved stage alias to surface")
	}
}

// TestPreviewSandboxSurfacesHomeVolumeLookupError pins that a recorded volume
// whose lookup fails transiently (not true absence) is reported as an error,
// not as "would create", matching the real run's fail-closed check.
func TestPreviewSandboxSurfacesHomeVolumeLookupError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithNoopDockerMock(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		GetVolumeFn: func(context.Context, string) (msb.VolumeHandle, error) {
			return nil, errors.New("daemon unavailable")
		},
	})
	if err := seedHomeState(previewKey(), state.HomeState{HomeVolume: "vol-1"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	ui := termiotest.NewTestMock(t)
	if _, err := PreviewSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		&ui,
	); err == nil {
		t.Fatal("expected the home-volume lookup error to surface")
	}
}

// dockerfileIDLabel is the image label carrying the runner image content
// identity (image.dockerfileIDLabelKey, which is unexported).
const dockerfileIDLabel = "org.agents-sandbox.dockerfile-id"

// agentVersionLabel is the image label carrying the baked agent release
// (image.agentVersionLabelKey, which is unexported).
const agentVersionLabel = "org.agents-sandbox.identity.agent-version"

// guestHelperLabel is the image label marking a runner image that carries the
// protected guest helper with the filesystem verbs, Unix-socket HTTP probes,
// JSON-array counting, and home manifest generation
// (image.guestHelperLabelKey/guestHelperLabelValue, which are unexported).
const (
	guestHelperLabel      = "org.agents-sandbox.guest-helper"
	guestHelperCapability = "filesystem-unix-socket-json-array-count-home-manifest"
)

// absentImageDockerMock makes the local image inspect report a missing image, so
// the preview reports "would build" for the "not present locally" reason.
func absentImageDockerMock(t *testing.T) {
	t.Helper()
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(
			context.Context, string, ...client.ImageInspectOption,
		) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
	})
}

// noVolumeCreateMock fails the test if the preview ever creates a volume.
func noVolumeCreateMock(t *testing.T) *int {
	t.Helper()
	return msbtest.WithCountingMsbMock(t, &msbtest.MockMsbClient{
		CreateVolumeFn: func(
			context.Context, string, msb.VolumeSpec,
		) (msb.VolumeHandle, error) {
			t.Fatal("PreviewSandbox must not create a volume")
			return nil, errors.New("unexpected CreateVolume")
		},
	})
}

func previewKey() state.Key {
	return state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
}
