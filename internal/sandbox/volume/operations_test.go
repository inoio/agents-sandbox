package volume

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestCheckForActiveVMs pins which sandboxes block a volume migrate or reset:
// a project VM of the same slug that is running or starting, or whose status is
// not known to be inactive. Task sandboxes (by name or by label, the label
// winning), other slugs' VMs and stopped VMs do not block, and the scan goes on
// past them. A sandbox list that cannot be read fails with its cause.

// TestCheckForActiveVMs pins which sandboxes block a volume migrate or reset:
// a project VM of the same slug that is running or starting, or whose status is
// not known to be inactive. Task sandboxes (by name or by label, the label
// winning), other slugs' VMs and stopped VMs do not block, and the scan goes on
// past them. A sandbox list that cannot be read fails with its cause.
func TestCheckForActiveVMs(t *testing.T) {
	const slug = "someproj-1mjusbm3wikhb0"
	running := msb.SandboxStatusRunning
	project := func(status msb.SandboxStatus) *msbtest.MockSandboxHandle {
		return &msbtest.MockSandboxHandle{Name_: slug + "-opencode", Status_: status}
	}
	listFailed := errors.New("boom")
	cases := []struct {
		name      string
		sandboxes []msb.SandboxHandle
		listErr   error
		wantText  string // "" means not blocked
	}{
		{
			name:      "running project VM",
			sandboxes: []msb.SandboxHandle{project(running)},
			wantText:  "VM still running for slug",
		},
		{
			name:      "starting project VM",
			sandboxes: []msb.SandboxHandle{project(msb.SandboxStatusStarting)},
			wantText:  "VM still running for slug",
		},
		{
			name:      "unknown status",
			sandboxes: []msb.SandboxHandle{project("future-status")},
			wantText:  `VM status "future-status" is not safely inactive`,
		},
		{
			name: "legacy-named project VM",
			sandboxes: []msb.SandboxHandle{
				&msbtest.MockSandboxHandle{Name_: "agents-sandbox-vm-" + slug, Status_: running},
			},
			wantText: "VM still running for slug",
		},
		{name: "stopped project VM", sandboxes: []msb.SandboxHandle{project(msb.SandboxStatusStopped)}},
		{
			name: "task sandboxes by name",
			sandboxes: []msb.SandboxHandle{
				&msbtest.MockSandboxHandle{Name_: "agents-sandbox-task-someproj", Status_: running},
				&msbtest.MockSandboxHandle{Name_: slug + "-opencode-1729000000000000000", Status_: running},
			},
		},
		{
			name: "task sandbox by label",
			sandboxes: []msb.SandboxHandle{&msbtest.MockSandboxHandle{
				Name_:   slug + "-opencode",
				Status_: running,
				Cfg:     &msb.SandboxConfig{Labels: map[string]string{naming.LabelType: naming.SandboxTypeTask}},
			}},
		},
		{
			name:      "another agent's VM of the same slug",
			sandboxes: []msb.SandboxHandle{&msbtest.MockSandboxHandle{Name_: slug + "-pi", Status_: running}},
		},
		{
			name: "another slug's VM",
			sandboxes: []msb.SandboxHandle{
				&msbtest.MockSandboxHandle{Name_: "otherproj-1mjusbm3wikhb1-opencode", Status_: running},
			},
		},
		{
			name: "blocking VM after ignored sandboxes",
			sandboxes: []msb.SandboxHandle{
				&msbtest.MockSandboxHandle{Name_: "agents-sandbox-task-someproj", Status_: running},
				project(msb.SandboxStatusStopped),
				project(running),
			},
			wantText: "VM still running for slug",
		},
		{name: "list fails", listErr: listFailed, wantText: "list sandboxes: boom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mock, _ := setupVolumeOpsFixtures(t)
			mock.Sandboxes = tc.sandboxes
			mock.ListSandboxesErr = tc.listErr

			err := checkForActiveVMs(context.Background(), mock, state.Key{Slug: slug, Agent: "opencode"})

			if tc.wantText == "" {
				if err != nil {
					t.Fatalf("checkForActiveVMs: %v, want not blocked", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("error = %v, want %q", err, tc.wantText)
			}
			if tc.listErr != nil && !errors.Is(err, tc.listErr) {
				t.Errorf("error = %v, want it to wrap %v", err, tc.listErr)
			}
		})
	}
}

// TestProjectSandboxesRefusesAnUnreadableConfig pins that a failed Config read
// is surfaced instead of falling back to the name: a prefix-free checkout slug
// that begins with the legacy VM prefix parses to a different slug without its
// labels, so a running VM would otherwise be missed by a home-volume reset.
func TestProjectSandboxesRefusesAnUnreadableConfig(t *testing.T) {
	mock, _ := setupVolumeOpsFixtures(t)
	key := state.Key{Slug: "agents-sandbox-vm-proj-1mjusbm3wikhb0", Agent: "opencode"}
	configErr := errors.New("config unavailable")
	mock.Sandboxes = []msb.SandboxHandle{
		&msbtest.MockSandboxHandle{
			Name_:     key.Slug + "-opencode",
			Status_:   msb.SandboxStatusRunning,
			ConfigErr: configErr,
		},
	}

	handles, err := projectSandboxes(context.Background(), mock, key)

	require.ErrorIs(t, err, configErr)
	assert.Empty(t, handles)
}

func TestProjectSandboxesSkipsAnotherProjectsUnreadableConfig(t *testing.T) {
	mock, _ := setupVolumeOpsFixtures(t)
	key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
	for _, name := range []string{
		"agents-sandbox-vm-other-2mjusbm3wikhb1",
		key.Slug + "-backup-2mjusbm3wikhb1-opencode",
		key.Slug + "-claude",
	} {
		mock.Sandboxes = []msb.SandboxHandle{
			&msbtest.MockSandboxHandle{Name_: name, ConfigErr: errors.New("config unavailable")},
		}

		mock.Sandboxes = append(mock.Sandboxes, &msbtest.MockSandboxHandle{Name_: "agents-sandbox-vm-" + key.Slug})

		handles, err := projectSandboxes(context.Background(), mock, key)

		require.NoError(t, err, name)
		require.Len(t, handles, 1, name)
		assert.Equal(t, "agents-sandbox-vm-"+key.Slug, handles[0].Name(), name)
	}
}

func TestProjectSandboxesRefusesAnUnreadableLegacyVMConfig(t *testing.T) {
	mock, _ := setupVolumeOpsFixtures(t)
	key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
	configErr := errors.New("config unavailable")
	mock.Sandboxes = []msb.SandboxHandle{
		&msbtest.MockSandboxHandle{Name_: "agents-sandbox-vm-" + key.Slug, ConfigErr: configErr},
	}

	_, err := projectSandboxes(context.Background(), mock, key)

	require.ErrorIs(t, err, configErr)
}

// TestVolumeOpWarnsWhenTheNewVolumeCannotBeCleanedUp pins that when the op's
// copy fails, the new volume is removed again, and a removal that fails too is
// a warning beside the copy's error.
func TestVolumeOpWarnsWhenTheNewVolumeCannotBeCleanedUp(t *testing.T) {
	copyFailed := errors.New("create copy sandbox failed")
	mock, ui := setupVolumeOpsFixtures(t)
	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)

	var sandboxCount int
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		sandboxCount++
		if sandboxCount == 2 {
			return nil, copyFailed
		}
		return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	mock.RemoveVolumeFn = func(_ context.Context, _ string) error {
		return errors.New("volume busy")
	}

	err := CmdMigrate(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		false,
		ui,
	)
	if !errors.Is(err, copyFailed) {
		t.Fatalf("error = %v, want the copy failure %v", err, copyFailed)
	}
	var warned bool
	for _, c := range ui.WarnCalls {
		if strings.Contains(c, "failed to remove new volume") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("expected cleanup warning, got: %v", ui.WarnCalls)
	}
}

func TestVolumeOps_DryRun(t *testing.T) {
	tests := []struct {
		name string
		run  func(ctx context.Context, slug, imageTag string, rmOld, dryRun bool, ui *termiotest.Mock) error
		want []string
	}{
		{
			name: "migrate",
			run: func(ctx context.Context, slug, imageTag string, rmOld, dryRun bool, ui *termiotest.Mock) error {
				return CmdMigrate(ctx, docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
					"",
					image.ImageInfo{DockerTag: imageTag, Ref: imageTag, Digest: "sha256:abc"},
					rmOld,
					dryRun,
					ui,
				)
			},
			want: []string{"dry-run: Would create volume", "old-vol"},
		},
		{
			name: "reset",
			run: func(ctx context.Context, slug, imageTag string, rmOld, dryRun bool, ui *termiotest.Mock) error {
				return CmdReset(ctx, docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
					"",
					image.ImageInfo{DockerTag: imageTag, Ref: imageTag, Digest: "sha256:abc"},
					rmOld,
					dryRun,
					ui,
				)
			},
			want: []string{"dry-run: Would create fresh volume", "old-vol"},
		},
		{
			name: "edit",
			run: func(ctx context.Context, slug, imageTag string, rmOld, dryRun bool, ui *termiotest.Mock) error {
				return CmdEdit(ctx, docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
					"",
					image.ImageInfo{DockerTag: imageTag, Ref: imageTag, Digest: "sha256:abc"},
					rmOld,
					dryRun,
					ui,
				)
			},
			want: []string{"dry-run: Would create volume", "alongside", "old-vol"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, ui := setupVolumeOpsFixtures(t)

			slug := "testproj-aBc1234D"
			seedHomeState(
				state.Key{Slug: slug, Agent: "opencode"},
				state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
			)

			err := tt.run(context.Background(), slug, "img-tag", false, true, ui)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(ui.InfoCalls) != 1 {
				t.Fatalf("expected 1 Info call, got %d: %v", len(ui.InfoCalls), ui.InfoCalls)
			}
			for _, frag := range tt.want {
				if !strings.Contains(ui.InfoCalls[0], frag) {
					t.Errorf("message %q missing %q", ui.InfoCalls[0], frag)
				}
			}
		})
	}
}

func TestCmdMigrate_NoStateFile(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)
	err := CmdMigrate(context.Background(), docker.Get(), state.Key{Slug: "noproject", Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		false,
		ui,
	)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "no state file found") {
		t.Errorf("expected 'no state file found' error, got: %v", err)
	}
}

func TestVolumeOp_MainFails_RemovesNewVolume(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)

	var createdVol string
	var sandboxCount int
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		sandboxCount++
		if sandboxCount == 2 {
			return nil, errors.New("create copy sandbox failed")
		}
		return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	err := CmdMigrate(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		false,
		ui,
	)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "create copy sandbox") {
		t.Errorf("unexpected error: %v", err)
	}
	if createdVol == "" {
		t.Fatal("expected new volume to have been created")
	}
	var cleanedUp bool
	for _, v := range mock.RemovedVolumes {
		if v == createdVol {
			cleanedUp = true
		}
	}
	if !cleanedUp {
		t.Errorf("expected new volume %q to be removed on main failure; removed=%v", createdVol, mock.RemovedVolumes)
	}
}

func TestCmdMigrate_NonDryRun_Success(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	resolutions := msbtest.WithCountingMsbMock(t, mock)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{
			HomeVolume:  "old-vol",
			ImageDigest: "sha256:old",
			Learn:       &state.LearnSession{HomeVolume: "old-vol"},
		},
	)

	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return msbtest.NewMockSandbox(msbtest.SandboxOpts{
			ExecOut: map[string]msb.ShellResult{
				"sh -c " + prefillScript(): msbtest.NewTestResult(
					true,
					0,
					"",
					"",
					nil,
				),
				"sh -c " + copyVolumeScript: msbtest.NewTestResult(
					true,
					0,
					"",
					"",
					nil,
				),
			},
		}), nil
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := CmdMigrate(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		false,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if *resolutions != 1 {
		t.Errorf("msb.Get resolved %d times, want once per CmdMigrate", *resolutions)
	}
	if len(mock.CreatedSandboxes) != 2 {
		t.Errorf("expected 2 sandboxes (prefill + copy), got %d", len(mock.CreatedSandboxes))
	}

	st, err := state.ReadState(state.Key{Slug: slug, Agent: "opencode"})
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st.HomeVolume == "" {
		t.Error("expected HomeVolume to be set in new state")
	}
	if st.ImageDigest != "sha256:new" {
		t.Errorf("ImageDigest = %q, want %q", st.ImageDigest, "sha256:new")
	}
	if st.Learn != nil {
		t.Errorf("migration left a review for %q after installing %q", st.Learn.HomeVolume, st.HomeVolume)
	}
}

func TestVolumeMigrateAndResetHoldProjectVMLockBeforeActiveVMCheck(t *testing.T) {
	for _, testCase := range []struct {
		name string
		run  func(context.Context, docker.Client, state.Key, string, image.ImageInfo, bool, bool, OpsUI) error
	}{
		{name: "migrate", run: CmdMigrate},
		{name: "reset", run: CmdReset},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			mock, ui := setupVolumeOpsFixtures(t)
			k := state.Key{Slug: "testproj-lock-" + testCase.name, Agent: "opencode"}
			seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
			lockHeldAtCheck := false
			mock.ListSandboxesFn = func(context.Context, map[string]string) ([]msb.SandboxHandle, error) {
				release, ok, err := state.TryProjectVMLock(k)
				switch {
				case err != nil:
					t.Errorf("probe project-VM lock: %v", err)
				case ok:
					release()
					t.Error("active-VM check ran without holding the project-VM lifecycle lock")
				default:
					lockHeldAtCheck = true
				}
				return nil, nil
			}

			err := testCase.run(context.Background(), docker.Get(), k, "",
				image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
				false, false, ui)
			if err != nil {
				t.Fatalf("%s: %v", testCase.name, err)
			}
			if !lockHeldAtCheck {
				t.Error("active-VM check did not observe the project-VM lifecycle lock")
			}
			release, ok, probeErr := state.TryProjectVMLock(k)
			if probeErr != nil {
				t.Fatalf("project-VM lock probe after %s: %v", testCase.name, probeErr)
			}
			if !ok {
				t.Fatalf("project-VM lifecycle lock still held after %s", testCase.name)
			}
			release()
		})
	}
}

func TestVolumeMigrateAndResetReportProjectVMLockFailure(t *testing.T) {
	for _, testCase := range []struct {
		name string
		run  func(context.Context, docker.Client, state.Key, string, image.ImageInfo, bool, bool, OpsUI) error
	}{
		{name: "migrate", run: CmdMigrate},
		{name: "reset", run: CmdReset},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			mock, ui := setupVolumeOpsFixtures(t)
			k := state.Key{Slug: "testproj-lockfail-" + testCase.name, Agent: "opencode"}
			seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
			var createdVolumes []string
			mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
				createdVolumes = append(createdVolumes, name)
				return &msbtest.MockVolumeHandle{Name_: name}, nil
			}
			original := acquireProjectVMLock
			t.Cleanup(func() { acquireProjectVMLock = original })
			acquireProjectVMLock = func(context.Context, state.Key) (func(), error) {
				return nil, errors.New("project lock busy")
			}

			err := testCase.run(context.Background(), docker.Get(), k, "",
				image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
				false, false, ui)
			if err == nil || !strings.Contains(err.Error(), "project lock busy") {
				t.Fatalf("%s error = %v, want project-VM lock failure", testCase.name, err)
			}
			if len(mock.CreatedSandboxes) != 0 {
				t.Errorf("created sandboxes = %v, want none after project-VM lock failure", mock.CreatedSandboxes)
			}
			if len(createdVolumes) != 0 {
				t.Errorf("created volumes = %v, want none after project-VM lock failure", createdVolumes)
			}
		})
	}
}

func TestVolumeMigrateAndResetDryRunTakesNoProjectVMLock(t *testing.T) {
	for _, testCase := range []struct {
		name string
		run  func(context.Context, docker.Client, state.Key, string, image.ImageInfo, bool, bool, OpsUI) error
	}{
		{name: "migrate", run: CmdMigrate},
		{name: "reset", run: CmdReset},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			_, ui := setupVolumeOpsFixtures(t)
			k := state.Key{Slug: "testproj-dryrunlock-" + testCase.name, Agent: "opencode"}
			seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
			original := acquireProjectVMLock
			t.Cleanup(func() { acquireProjectVMLock = original })
			acquireProjectVMLock = func(context.Context, state.Key) (func(), error) {
				t.Error("dry-run acquired the project-VM lock")
				return func() {}, nil
			}

			err := testCase.run(context.Background(), docker.Get(), k, "",
				image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
				false, true, ui)
			if err != nil {
				t.Fatalf("%s dry-run: %v", testCase.name, err)
			}
		})
	}
}

// TestVolumeOpRefusesAnUnreadableState pins that a volume op on a project
// whose state cannot be read stops before touching any volume.
func TestVolumeOpRefusesAnUnreadableState(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)
	slug := "corruptproj-read"
	statePath := filepath.Join(configpaths.Get().UserStateDir(), slug, "opencode", "state.yaml")
	if err := os.MkdirAll(statePath, 0o700); err != nil {
		t.Fatal(err)
	}

	err := CmdReset(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		false,
		ui,
	)
	if err == nil || !strings.Contains(err.Error(), "read state") || errors.Unwrap(err) == nil {
		t.Fatalf("expected read state error, got: %v", err)
	}
}

// TestVolumeOpRefusesAProjectWithoutAHomeVolume pins that a volume op needs a
// recorded home volume to work on.
func TestVolumeOpRefusesAProjectWithoutAHomeVolume(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)
	slug := "novolproj"
	seedHomeState(state.Key{Slug: slug, Agent: "opencode"}, state.HomeState{})

	err := CmdReset(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		false,
		ui,
	)
	if err == nil || !strings.Contains(err.Error(), "no volume to operate") {
		t.Fatalf("expected no-volume error, got: %v", err)
	}
}

// TestVolumeOpReportsAFailedPrefill pins that a new volume that cannot be
// prefilled fails the op with the cause.
func TestVolumeOpReportsAFailedPrefill(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)
	prefillFailed := errors.New("prefill failed")
	mock.CreateSandboxErr = prefillFailed

	err := CmdReset(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		false,
		ui,
	)
	if !errors.Is(err, prefillFailed) || !strings.Contains(err.Error(), "prefill new volume") {
		t.Fatalf("error = %v, want the prefill failure wrapping %v", err, prefillFailed)
	}
}

// TestVolumeOpKeepsTheOldVolumeWhenStateCannotBeWritten pins that a state
// write that fails after the copy fails the op and leaves the recorded home
// volume unchanged.
func TestVolumeOpKeepsTheOldVolumeWhenStateCannotBeWritten(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:old"},
	)

	if os.Geteuid() == 0 {
		t.Skip("running as root: a read-only directory does not block writes")
	}
	sdir := filepath.Join(configpaths.Get().UserStateDir(), slug, "opencode")
	// A read-only state dir makes the atomic temp-file creation fail, so the
	// state write fails while reads (needing only execute) still succeed.
	if err := os.Chmod(sdir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sdir, 0o700) })

	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := CmdReset(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		false,
		ui,
	)
	if err == nil {
		t.Fatal("expected a state-write error, got nil")
	}
	if !strings.Contains(err.Error(), "write state") {
		t.Errorf("unexpected error: %v", err)
	}
	st, readErr := state.ReadState(state.Key{Slug: slug, Agent: "opencode"})
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != "old-vol" {
		t.Errorf("HomeVolume = %q, want the uncommitted write to leave old-vol in place", st.HomeVolume)
	}
}

// TestVolumeOpWarnsWhenTheOldVolumeCannotBeRemoved pins that removing the old
// volume after a successful op is best effort: a failure only warns.
func TestVolumeOpWarnsWhenTheOldVolumeCannotBeRemoved(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	slug := "testproj-aBc1234D"
	oldVol := "agents-sandbox-home-" + slug + "-old"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: oldVol, ImageDigest: "sha256:old"},
	)

	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		if name == oldVol {
			return errors.New("busy")
		}
		return nil
	}

	err := CmdReset(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		true,
		false,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var warned bool
	for _, c := range ui.WarnCalls {
		if strings.Contains(c, "failed to remove old volume") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("expected remove-old warning, got: %v", ui.WarnCalls)
	}
}

func TestCmdReset_Success(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)

	slug := "testproj-aBc1234D"
	oldVol := "agents-sandbox-home-" + slug + "-old"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: oldVol, ImageDigest: "sha256:old", Learn: &state.LearnSession{HomeVolume: oldVol}},
	)
	err := CmdReset(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		false,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var foundResetMsg bool
	for _, call := range ui.InfoCalls {
		if strings.Contains(call, "reset to new home volume") {
			foundResetMsg = true
		}
	}
	if !foundResetMsg {
		t.Errorf("expected reset message in InfoCalls: %v", ui.InfoCalls)
	}

	st, err := state.ReadState(state.Key{Slug: slug, Agent: "opencode"})
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st == nil {
		t.Fatal("expected state to be written")
	}
	if st.HomeVolume == "" {
		t.Error("expected HomeVolume to be set in new state")
	}
	if st.Learn != nil {
		t.Errorf("reset left a review for %q after installing %q", st.Learn.HomeVolume, st.HomeVolume)
	}
}

func TestVolumeOp_RecordsImageManifest(t *testing.T) {
	manifest := mergeManifest(t, "a")
	encoded := encodedMergeManifest(t, manifest)
	for _, testCase := range []struct {
		name string
		run  func(context.Context, docker.Client, state.Key, string, image.ImageInfo, bool, bool, OpsUI) error
	}{
		{name: "reset", run: CmdReset},
		{name: "migrate", run: CmdMigrate},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			mock, ui := setupVolumeOpsFixtures(t)
			key := state.Key{Slug: "manifestproj", Agent: "opencode"}
			require.NoError(t, seedHomeState(key, state.HomeState{
				HomeVolume:   "old-vol",
				ImageDigest:  "sha256:old",
				HomeManifest: "old-manifest",
			}))
			refs := useDockerManifest(t, []byte(encoded), nil)
			mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
				return msbtest.NewMockSandbox(msbtest.SandboxOpts{
					ExecOut: map[string]msb.ShellResult{
						"sh -c " + prefillScript():  msbtest.NewTestResult(true, 0, "", "", nil),
						"sh -c " + copyVolumeScript: msbtest.NewTestResult(true, 0, "", "", nil),
					},
				}), nil
			}
			mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
				return msbtest.MockVolumeHandle{Name_: name}, nil
			}
			info := image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"}

			err := testCase.run(context.Background(), docker.Get(), key, "", info, false, false, ui)
			require.NoError(t, err)
			require.Equal(t, []string{"sha256:new"}, *refs)
			st, err := state.ReadState(key)
			require.NoError(t, err)
			require.Equal(t, encoded, st.HomeManifest)
		})
	}
}

func TestVolumeOp_MissingImageManifestLeavesManifestEmpty(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)
	key := state.Key{Slug: "oldimageproj", Agent: "opencode"}
	require.NoError(t, seedHomeState(key, state.HomeState{
		HomeVolume:   "old-vol",
		ImageDigest:  "sha256:old",
		HomeManifest: "old-manifest",
	}))

	err := CmdReset(context.Background(), docker.Get(), key, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"}, false, false, ui)
	require.NoError(t, err)
	require.Empty(t, ui.WarnCalls)
	st, err := state.ReadState(key)
	require.NoError(t, err)
	require.Empty(t, st.HomeManifest)
}

func TestVolumeOp_RecordsCurrentImageDigest(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)

	slug := "testproj-aBc1234D"
	oldVol := "agents-sandbox-home-" + slug + "-old"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: oldVol, ImageDigest: "sha256:old"},
	)
	err := CmdReset(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		false,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	st, err := state.ReadState(state.Key{Slug: slug, Agent: "opencode"})
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st.ImageDigest != "sha256:new" {
		t.Errorf(
			"ImageDigest = %q, want %q (volume op must record the current image digest)",
			st.ImageDigest,
			"sha256:new",
		)
	}
}

func TestVolumeOp_PreservesEnvSecretFingerprints(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)

	slug := "testproj-aBc1234D"
	oldVol := "agents-sandbox-home-" + slug + "-old"
	oldState := state.HomeState{
		HomeVolume:      oldVol,
		ImageDigest:     "sha256:old",
		AgentVersion:    "1.2.3",
		AgentSource:     "tool",
		DockerSource:    "user",
		OfferedVersions: []string{"2.0.0"},
		EnvState:        state.EnvState{Hash: "envhash", Entries: []string{"FOO"}},
		SecretState:     state.SecretState{Hash: "sechash", Entries: []string{"TOKEN"}},
	}
	if err := seedHomeState(state.Key{Slug: slug, Agent: "opencode"}, oldState); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	err := CmdReset(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		false,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	st, err := state.ReadState(state.Key{Slug: slug, Agent: "opencode"})
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st.EnvState.Hash != "envhash" || len(st.EnvState.Entries) != 1 || st.EnvState.Entries[0] != "FOO" {
		t.Errorf("EnvState not preserved after volume op: %+v", st.EnvState)
	}
	if st.SecretState.Hash != "sechash" || len(st.SecretState.Entries) != 1 || st.SecretState.Entries[0] != "TOKEN" {
		t.Errorf("SecretState not preserved after volume op: %+v", st.SecretState)
	}
	if st.AgentVersion != "1.2.3" || st.AgentSource != "tool" || st.DockerSource != "user" ||
		len(st.OfferedVersions) != 1 || st.OfferedVersions[0] != "2.0.0" {
		t.Errorf("upgrade fields not preserved after volume op: %+v", st)
	}
}

func TestVolumeOp_CreateVolumeFails(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)
	mock.CreateVolumeFn = func(_ context.Context, _ string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return nil, errors.New("create failed")
	}
	err := CmdReset(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		false,
		ui,
	)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "create") || !strings.Contains(err.Error(), "failed") {
		t.Errorf("expected volume creation error, got: %v", err)
	}
}

func TestCmdReset_WithExplicitOldVolume(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "from-state-vol", ImageDigest: "sha256:abc"},
	)
	err := CmdReset(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"explicit-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		true,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// dry-run explicit volume: the log should contain "explicit-vol" as the source
	if len(ui.InfoCalls) != 1 {
		t.Fatalf("expected 1 Info call, got %d: %v", len(ui.InfoCalls), ui.InfoCalls)
	}
	if !strings.Contains(ui.InfoCalls[0], "explicit-vol") {
		t.Errorf("expected explicit volume name in message: %q", ui.InfoCalls[0])
	} else if strings.Contains(ui.InfoCalls[0], "from-state-vol") {
		t.Errorf("should use explicit volume, not state volume: %q", ui.InfoCalls[0])
	}
}

func TestVolumeOp_ActiveVM_ReturnsError(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)
	mock.Sandboxes = []msb.SandboxHandle{
		&msbtest.MockSandboxHandle{Name_: "agents-sandbox-vm-testproj-aBc1234D", Status_: msb.SandboxStatusRunning},
	}
	err := CmdReset(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		false,
		ui,
	)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "VM still running") {
		t.Errorf("expected VM still running error, got: %v", err)
	}
}

func TestCmdReset_RemOldVolume(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)

	slug := "testproj-aBc1234D"
	oldVol := "agents-sandbox-home-" + slug + "-old"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: oldVol, ImageDigest: "sha256:old"},
	)

	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := CmdReset(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		true,
		false,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// With rmOld=true, the old volume should be removed
	var foundOld bool
	for _, v := range mock.RemovedVolumes {
		if v == oldVol {
			foundOld = true
		}
	}
	if !foundOld {
		t.Errorf("expected old volume %q to be removed, got %v", oldVol, mock.RemovedVolumes)
	}
	if want := fmt.Sprintf("removed old volume %q", oldVol); !slices.Contains(ui.InfoCalls, want) {
		t.Errorf("InfoCalls = %v, want %q", ui.InfoCalls, want)
	}
}

func TestVolumeOp_ExplicitOldVolume(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "state-vol", ImageDigest: "sha256:abc"},
	)

	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := CmdReset(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"explicit-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false,
		false,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Should use explicit volume, not state volume
	if len(ui.InfoCalls) == 0 {
		t.Fatal("expected info calls")
	}
	// The reset message should reference the new volume, not the explicit one (reset doesn't copy)
}

// TestVolumeOp_UsesRecoveredHomeVolumeAsSource pins the VM-only adoption marker
// (#144): a first volume op after adoption has only RecoveredHomeVolume set, so
// volumeOp must use it as the source volume instead of failing with "state has no
// home_volume set", and must clear the marker once it commits.
func TestVolumeOp_UsesRecoveredHomeVolumeAsSource(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)

	key := state.Key{Slug: "testproj-aBc1234D", Agent: "opencode"}
	const recovered = "agents-sandbox-home-widget-aaa-opencode-7"
	seedHomeState(key, state.HomeState{RecoveredHomeVolume: recovered})
	seedAdoptionClaim(t, "widget-aaa", key.Slug, recovered)

	err := CmdReset(context.Background(), docker.Get(), key,
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		true,
		false,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var removed bool
	for _, v := range mock.RemovedVolumes {
		if v == recovered {
			removed = true
		}
	}
	if !removed {
		t.Errorf("recovered volume %q not used as the source, removed %v", recovered, mock.RemovedVolumes)
	}

	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st.HomeVolume == "" {
		t.Error("expected HomeVolume to be set after the operation")
	}
	if st.RecoveredHomeVolume != "" {
		t.Errorf("RecoveredHomeVolume = %q, want the marker cleared", st.RecoveredHomeVolume)
	}
	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	if _, ok := AdoptedHomeVolume(root, "widget-aaa", "opencode"); ok {
		t.Errorf("adoption claim not cleared after the volume op: %+v", root.AdoptedHomeVolumes)
	}
}

// TestVolumeOp_ClearsRecoveredHomeVolumeWithExplicitSource pins the marker left
// next to an explicit source volume: the commit must clear it, or the next home
// resolution would recover the old volume and undo the operation.
func TestVolumeOp_ClearsRecoveredHomeVolumeWithExplicitSource(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)

	key := state.Key{Slug: "testproj-aBc1234D", Agent: "opencode"}
	seedHomeState(key, state.HomeState{RecoveredHomeVolume: "stale-marker"})

	err := CmdReset(context.Background(), docker.Get(), key,
		"explicit-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false,
		false,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st.RecoveredHomeVolume != "" {
		t.Errorf("RecoveredHomeVolume = %q, want the marker cleared", st.RecoveredHomeVolume)
	}
}

// TestVolumeOpAbortsWhenHomeVolumeChangedConcurrently pins the compare-and-set
// guard: volumeOp snapshots the home volume, does its msb I/O outside the home
// lock, then commits under the lock. If another writer changed home_volume in
// the meantime, volumeOp must fail with a concurrent-change error and leave the
// other writer's value in place instead of clobbering it.
func TestVolumeOpAbortsWhenHomeVolumeChangedConcurrently(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)

	key := state.Key{Slug: "testproj-aBc1234D", Agent: "opencode"}
	seedHomeState(key, state.HomeState{HomeVolume: "vol-1", ImageDigest: "sha256:old"})

	var createdVol string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := volumeOp(context.Background(), docker.Get(), key, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
		false, false,
		volCallbacks{
			dryRun: func(string, string, bool) string { return "" },
			main: func(_ msb.Client, _ docker.Client, oldVolume, _ string) error {
				if oldVolume != "vol-1" {
					t.Fatalf("snapshot home volume = %q, want vol-1", oldVolume)
				}
				return state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
					cur.HomeVolume = "vol-2"
					return true, nil
				})
			},
			preserveReplacementOnCommitFailure: false,
		},
		ui,
	)
	if err == nil {
		t.Fatal("expected a concurrent-change error, got nil")
	}
	if !strings.Contains(err.Error(), "home volume changed concurrently") {
		t.Errorf("unexpected error: %v", err)
	}

	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st.HomeVolume != "vol-2" {
		t.Errorf("HomeVolume = %q, want vol-2 (concurrent writer must not be clobbered)", st.HomeVolume)
	}
	if createdVol == "" {
		t.Fatal("expected the new volume to have been created before the CAS failure")
	}
	var cleanedUp bool
	for _, v := range mock.RemovedVolumes {
		if v == createdVol {
			cleanedUp = true
		}
	}
	if !cleanedUp {
		t.Errorf("expected uncommitted volume %q to be cleaned up; removed=%v", createdVol, mock.RemovedVolumes)
	}
}

// TestCmdResetRmNeverRemovesTheJustCommittedVolume pins that --rm never
// removes the replacement the operation just committed, even when the source
// argument names that deterministic replacement.
func TestCmdResetRmNeverRemovesTheJustCommittedVolume(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	withFakeHomeVolumeClock(t)
	k := state.Key{Slug: "testproj-rmCommitted", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "recorded-vol", ImageDigest: "sha256:abc"})
	committed := HomeVolumeName(k)
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	if err := CmdReset(context.Background(), docker.Get(), k, committed,
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		true, false, ui,
	); err != nil {
		t.Fatalf("CmdReset: %v", err)
	}
	if slices.Contains(removed, committed) {
		t.Errorf("removed volumes = %v, want the just-committed volume %q kept", removed, committed)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != committed {
		t.Errorf("HomeVolume = %q, want the committed volume %q", st.HomeVolume, committed)
	}
}

// setupVolumeOpsFixtures installs the isolate state dir and the default msb
// mock needed by the volume operations tests and returns the mock handles.
// Tests that need a pre-existing home state or a customized msb mock declare
// it after the call.
func setupVolumeOpsFixtures(t *testing.T) (*msbtest.MockMsbClient, *termiotest.Mock) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	mock := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, mock)
	dockertest.WithNoopDockerMock(t)
	return mock, &termiotest.Mock{
		HasTerminalResult:   true,
		IsInteractiveResult: true,
		ConfirmResult:       true,
	}
}

// TestVolumeOpReportsAFailedVolumeCreate pins that a new home volume that
// cannot be created fails the op with the cause, before anything is prefilled.
func TestVolumeOpReportsAFailedVolumeCreate(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-aBc1234D", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	createFailed := errors.New("disk full")
	mock.CreateVolumeFn = func(context.Context, string, msb.VolumeSpec) (msb.VolumeHandle, error) {
		return nil, createFailed
	}

	err := CmdReset(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"}, false, false, ui)
	if !errors.Is(err, createFailed) || !strings.Contains(err.Error(), "create volume") {
		t.Fatalf("error = %v, want the create failure wrapping %v", err, createFailed)
	}
	if len(mock.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes %v, want no prefill after the failed create", mock.CreatedSandboxes)
	}
}

// TestCreateReplacementGuidesDiscardOnTakenName pins the one create failure a
// retry cannot resolve by itself: a taken replacement name fails with the
// discard instructions (naming the volume) and wraps the cause, while every
// other create failure keeps the plain prefix.
func TestCreateReplacementGuidesDiscardOnTakenName(t *testing.T) {
	t.Run("taken name", func(t *testing.T) {
		mock, _ := setupVolumeOpsFixtures(t)
		taken := &msbSdk.Error{Kind: msbSdk.ErrVolumeAlreadyExists, Message: "taken-vol"}
		mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
			return nil, taken
		}

		err := createReplacement(context.Background(), mock, "taken-vol")
		if _, preserved := errors.AsType[*replacementTakenError](err); !preserved {
			t.Fatalf("error = %v, want the replacementTakenError", err)
		}
		if !strings.Contains(err.Error(), "agents-sandbox volume remove taken-vol") {
			t.Errorf("error = %v, want it to name the discard command", err)
		}
		if !errors.Is(err, taken) {
			t.Errorf("errors.Is(error, taken) = false, want the cause wrapped (%v)", err)
		}
	})

	t.Run("other create failure", func(t *testing.T) {
		mock, _ := setupVolumeOpsFixtures(t)
		boom := errors.New("disk full")
		mock.CreateVolumeFn = func(_ context.Context, _ string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
			return nil, boom
		}

		err := createReplacement(context.Background(), mock, "fresh-vol")
		if _, preserved := errors.AsType[*replacementTakenError](err); preserved {
			t.Fatalf("error = %v, want the plain create-volume wrapping", err)
		}
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "create volume fresh-vol") {
			t.Fatalf("error = %v, want the plain create-volume wrapping of %v", err, boom)
		}
	})
}

func TestPlanReplacementChoosesRetainedReplacementOrFresh(t *testing.T) {
	withFakeHomeVolumeClock(t)
	const (
		source    = "source-vol"
		home      = "home-vol"
		recovered = "recovered-vol"
		retained  = "retained-vol"
	)
	key := state.Key{Slug: "plan-replacement", Agent: "opencode"}
	freshName := HomeVolumeName(key)
	lookupErr := errors.New("daemon unavailable")
	cases := []struct {
		name        string
		retained    []string
		volumes     []string
		source      string
		home        string
		recovered   string
		reuse       bool
		lookupFails string
		wantName    string
		wantReused  bool
		wantStale   []string
		wantErr     bool
	}{
		{
			name:       "reuse disabled resolves fresh",
			retained:   []string{retained},
			volumes:    []string{retained},
			source:     source,
			home:       home,
			recovered:  recovered,
			reuse:      false,
			wantName:   freshName,
			wantReused: false,
		},
		{
			name:       "no retained records resolves fresh",
			source:     source,
			home:       home,
			recovered:  recovered,
			reuse:      true,
			wantName:   freshName,
			wantReused: false,
		},
		{
			name:       "reuses the newest surviving retained replacement",
			retained:   []string{"older-retained", retained},
			volumes:    []string{"older-retained", retained},
			source:     source,
			home:       home,
			recovered:  recovered,
			reuse:      true,
			wantName:   retained,
			wantReused: true,
		},
		{
			name:       "reuses a surviving retained replacement and reports a stale older record",
			retained:   []string{"stale-older", retained},
			volumes:    []string{retained},
			source:     source,
			home:       home,
			recovered:  recovered,
			reuse:      true,
			wantName:   retained,
			wantReused: true,
			wantStale:  []string{"stale-older"},
		},
		{
			name:       "never reuses the source volume",
			retained:   []string{retained},
			volumes:    []string{retained},
			source:     retained,
			home:       home,
			recovered:  recovered,
			reuse:      true,
			wantName:   freshName,
			wantReused: false,
		},
		{
			name:       "never reuses the recorded home volume",
			retained:   []string{retained},
			volumes:    []string{retained},
			source:     source,
			home:       retained,
			recovered:  recovered,
			reuse:      true,
			wantName:   freshName,
			wantReused: false,
		},
		{
			name:       "never reuses the recovered marker volume",
			retained:   []string{retained},
			volumes:    []string{retained},
			source:     source,
			home:       home,
			recovered:  retained,
			reuse:      true,
			wantName:   freshName,
			wantReused: false,
		},
		{
			name:       "stale records without a surviving volume resolve fresh and report stale",
			retained:   []string{"stale-vol"},
			source:     source,
			home:       home,
			recovered:  recovered,
			reuse:      true,
			wantName:   freshName,
			wantReused: false,
			wantStale:  []string{"stale-vol"},
		},
		{
			name:        "transient lookup error fails closed without reuse",
			retained:    []string{retained},
			source:      source,
			home:        home,
			recovered:   recovered,
			reuse:       true,
			lookupFails: retained,
			wantName:    "",
			wantReused:  false,
			wantErr:     true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mock := &msbtest.MockMsbClient{}
			if tc.lookupFails != "" {
				mock.GetVolumeFn = func(_ context.Context, name string) (msb.VolumeHandle, error) {
					if name == tc.lookupFails {
						var handle msb.VolumeHandle
						return handle, lookupErr
					}
					var handle msb.VolumeHandle
					return handle, volumeNotFoundError(name)
				}
			} else {
				for _, name := range tc.volumes {
					mock.Volumes = append(mock.Volumes, &msbtest.MockVolumeHandle{Name_: name})
				}
			}
			stateSnapshot := &state.HomeState{
				HomeVolume:          tc.home,
				RecoveredHomeVolume: tc.recovered,
				RetainedHomeVolumes: tc.retained,
			}

			name, reused, stale, err := planReplacement(
				context.Background(), mock, key, stateSnapshot, tc.source, tc.reuse, &termiotest.Mock{},
			)

			if tc.wantErr {
				if !errors.Is(err, lookupErr) {
					t.Fatalf("error = %v, want it to wrap %v", err, lookupErr)
				}
			} else if err != nil {
				t.Fatalf("planReplacement: %v", err)
			}
			if name != tc.wantName || reused != tc.wantReused {
				t.Errorf(
					"planReplacement() = (%q, %v), want (%q, %v)",
					name, reused, tc.wantName, tc.wantReused,
				)
			}
			if diff := cmp.Diff(tc.wantStale, stale); diff != "" {
				t.Errorf("stale differs (-want +got):\n%s", diff)
			}
		})
	}
}

func TestAcquireWritableSourceLeaseReleasesProjectVMLockWhenSourceLeaseFails(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-leaseRelease", Agent: "opencode"}
	original := acquireVolumeWriteLock
	t.Cleanup(func() { acquireVolumeWriteLock = original })
	acquireVolumeWriteLock = func(
		context.Context, string, func(),
	) (func(), error) {
		return nil, errors.New("volume busy")
	}

	_, err := acquireWritableSourceLease(
		context.Background(), mock, k, "", "old-vol",
		func() (*state.HomeState, error) {
			return &state.HomeState{HomeVolume: "old-vol"}, nil
		},
		false, ui,
	)

	require.ErrorContains(t, err, "volume busy")
	release, ok, lockErr := state.TryProjectVMLock(k)
	require.NoError(t, lockErr)
	if !ok {
		t.Fatal("project-VM lifecycle lock still held after the source lease failed")
	}
	release()
}

func TestAcquireWritableSourceLeaseProjectLockWaitIsCancellable(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-cancelLock", Agent: "opencode"}

	held, err := state.AcquireProjectVMLock(k)
	if err != nil {
		t.Fatalf("AcquireProjectVMLock: %v", err)
	}
	heldReleased := false
	t.Cleanup(func() {
		if !heldReleased {
			held()
		}
	})
	volumeLockAttempted := false
	original := acquireVolumeWriteLock
	t.Cleanup(func() { acquireVolumeWriteLock = original })
	acquireVolumeWriteLock = func(
		context.Context, string, func(),
	) (func(), error) {
		volumeLockAttempted = true
		return func() {}, nil
	}

	contended := make(chan struct{}, 1)
	previousHook := hostlock.SetWaitAttemptHookForTest(func() {
		select {
		case contended <- struct{}{}:
		default:
		}
	})
	t.Cleanup(func() { hostlock.SetWaitAttemptHookForTest(previousHook) })

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		lease, leaseErr := acquireWritableSourceLease(
			ctx, mock, k, "", "old-vol",
			func() (*state.HomeState, error) {
				return &state.HomeState{HomeVolume: "old-vol"}, nil
			},
			false, ui,
		)
		if leaseErr == nil {
			lease.release()
		}
		result <- leaseErr
	}()
	select {
	case <-contended:
	case <-time.After(2 * time.Second):
		t.Fatal("the waiter never reached project-VM lock contention")
	}
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("acquireWritableSourceLease error = %v, want context.Canceled", err)
		}
		if !strings.Contains(err.Error(), "acquire project-VM lock for volume edit") {
			t.Errorf("acquireWritableSourceLease error = %v, want it to name the project-VM lock", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelling the context did not stop the project-VM lock wait")
	}
	if volumeLockAttempted {
		t.Error("volume write lock was attempted while the project-VM lock was held")
	}

	held()
	heldReleased = true
	release, ok, probeErr := state.TryProjectVMLock(k)
	if probeErr != nil || !ok {
		t.Fatalf("project-VM lock after the cancelled wait = (ok %v, %v), want free", ok, probeErr)
	}
	release()
}

func TestAcquireWritableSourceLeaseTakesProjectLockBeforeVolumeLock(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-lockOrder", Agent: "opencode"}

	var events []string
	originalProject := acquireProjectVMLock
	originalVolume := acquireVolumeWriteLock
	t.Cleanup(func() {
		acquireProjectVMLock = originalProject
		acquireVolumeWriteLock = originalVolume
	})
	acquireProjectVMLock = func(context.Context, state.Key) (func(), error) {
		events = append(events, "project")
		return func() { events = append(events, "release-project") }, nil
	}
	acquireVolumeWriteLock = func(
		context.Context, string, func(),
	) (func(), error) {
		events = append(events, "volume")
		return func() { events = append(events, "release-volume") }, nil
	}

	lease, err := acquireWritableSourceLease(
		context.Background(), mock, k, "", "old-vol",
		func() (*state.HomeState, error) {
			return &state.HomeState{HomeVolume: "old-vol"}, nil
		},
		false, ui,
	)
	if err != nil {
		t.Fatalf("acquireWritableSourceLease: %v", err)
	}
	lease.release()

	want := []string{"project", "volume", "release-volume", "release-project"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("lock events = %v, want %v", events, want)
	}
}

func TestAcquireSourceVolumeLeaseReleasesLockBeforeRetryingNewSource(t *testing.T) {
	ui := &termiotest.Mock{}
	key := state.Key{Slug: "lease-retry", Agent: "opencode"}
	var events []string
	original := acquireVolumeWriteLock
	t.Cleanup(func() { acquireVolumeWriteLock = original })
	acquireVolumeWriteLock = func(
		_ context.Context, volume string, _ func(),
	) (func(), error) {
		events = append(events, "acquire:"+volume)
		return func() { events = append(events, "release:"+volume) }, nil
	}
	readCalls := 0
	readState := func() (*state.HomeState, error) {
		readCalls++
		return &state.HomeState{HomeVolume: "new-vol"}, nil
	}

	lease, err := acquireSourceVolumeLease(
		context.Background(), &msbtest.MockMsbClient{}, key, "", "old-vol", readState, false, ui,
	)

	require.NoError(t, err)
	require.Equal(t, 2, readCalls)
	require.Equal(t, "new-vol", lease.oldVolume)
	require.Equal(t, []string{"acquire:old-vol", "release:old-vol", "acquire:new-vol"}, events)
	lease.release()
}

func TestAcquireSourceVolumeWriteLockWrapsCause(t *testing.T) {
	ui := &termiotest.Mock{}
	cause := errors.New("lock busy")
	original := acquireVolumeWriteLock
	t.Cleanup(func() { acquireVolumeWriteLock = original })
	acquireVolumeWriteLock = func(
		context.Context, string, func(),
	) (func(), error) {
		return nil, cause
	}

	_, err := acquireSourceVolumeWriteLock(context.Background(), "old-vol", ui)

	require.ErrorContains(t, err, "start volume edit on")
	require.ErrorIs(t, err, cause)
}

func TestCmdEditClearsStaleRetainedRecordDiscoveredUnderLock(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-staleUnderLock", Agent: "opencode"}
	stale := "agents-sandbox-home-testproj-staleUnderLock-opencode-20260814T132349"
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	original := acquireVolumeWriteLock
	t.Cleanup(func() { acquireVolumeWriteLock = original })
	var lockCalls int
	acquireVolumeWriteLock = func(
		_ context.Context, _ string, _ func(),
	) (func(), error) {
		lockCalls++
		if err := seedHomeState(k, state.HomeState{
			HomeVolume:          "old-vol",
			ImageDigest:         "sha256:abc",
			RetainedHomeVolumes: []string{stale},
		}); err != nil {
			t.Fatalf("update home state under the lock: %v", err)
		}
		return func() {}, nil
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	mock.CreateSandboxFn = func(context.Context, string, msb.SandboxSpec) (msb.Sandbox, error) {
		return &msbtest.MockSandbox{}, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)

	require.NoError(t, err)
	require.Equal(t, 1, lockCalls)
	st, readErr := state.ReadState(k)
	require.NoError(t, readErr)
	require.Empty(t, st.RetainedHomeVolumes)
}

// TestAcquireSourceVolumeLeaseReleasesLockOnFailures pins that a read-state,
// empty-source, or replanning failure releases the source volume lock before
// returning the error.
func TestAcquireSourceVolumeLeaseReleasesLockOnFailures(t *testing.T) {
	key := state.Key{Slug: "lease-failures", Agent: "opencode"}
	ui := &termiotest.Mock{}
	readErr := errors.New("state read failed")
	planErr := errors.New("lookup failed")
	cases := []struct {
		name      string
		readState func() (*state.HomeState, error)
		client    *msbtest.MockMsbClient
		reuse     bool
		wantErr   error
	}{
		{
			name: "read state fails",
			readState: func() (*state.HomeState, error) {
				return nil, readErr
			},
			client:  &msbtest.MockMsbClient{},
			wantErr: readErr,
		},
		{
			name: "refreshed source is empty",
			readState: func() (*state.HomeState, error) {
				return &state.HomeState{}, nil
			},
			client: &msbtest.MockMsbClient{},
		},
		{
			name: "replanning fails",
			readState: func() (*state.HomeState, error) {
				return &state.HomeState{
					HomeVolume:          "old-vol",
					RetainedHomeVolumes: []string{"retained-vol"},
				}, nil
			},
			client: func() *msbtest.MockMsbClient {
				mock := &msbtest.MockMsbClient{}
				mock.GetVolumeFn = func(context.Context, string) (msb.VolumeHandle, error) {
					return nil, planErr
				}
				return mock
			}(),
			reuse:   true,
			wantErr: planErr,
		},
	}
	original := acquireVolumeWriteLock
	t.Cleanup(func() { acquireVolumeWriteLock = original })
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			released := false
			acquireVolumeWriteLock = func(
				_ context.Context, _ string, _ func(),
			) (func(), error) {
				return func() { released = true }, nil
			}
			lease, err := acquireSourceVolumeLease(
				context.Background(), tc.client, key, "", "old-vol", tc.readState, tc.reuse, ui,
			)
			if tc.wantErr == nil {
				if err == nil || !strings.Contains(err.Error(), "no volume to operate") {
					t.Fatalf("acquireSourceVolumeLease error = %v, want no-volume error", err)
				}
			} else if !errors.Is(err, tc.wantErr) {
				t.Fatalf("acquireSourceVolumeLease error = %v, want %v", err, tc.wantErr)
			}
			if lease.release != nil {
				t.Error("acquireSourceVolumeLease returned a lease on failure")
			}
			if !released {
				t.Error("acquireSourceVolumeLease did not release the source volume lock")
			}
		})
	}
}

// TestLoginShellProbeTimeout pins the probe's bound to a short value in the
// same range as the other bounded guest probes (containerProbeTimeout,
// diskProbeTimeout), so a changed constant is caught explicitly.
func TestLoginShellProbeTimeout(t *testing.T) {
	if loginShellProbeTimeout != 10*time.Second {
		t.Errorf("loginShellProbeTimeout = %v, want 10s", loginShellProbeTimeout)
	}
}

func TestCmdMigrateFromAnotherVolumeLeavesTheNewHomeUnsettled(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-aBc1234D", Agent: "opencode"}
	require.NoError(t, seedHomeState(k, state.HomeState{HomeVolume: "current", HostCopySettledVolume: "current"}))

	require.NoError(t, CmdMigrate(context.Background(), docker.Get(), k, "older-volume",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"}, false, false, ui))

	st, err := state.ReadState(k)
	require.NoError(t, err)
	assert.NotEqual(t, "current", st.HomeVolume)
	assert.NotEqual(t, st.HomeVolume, st.HostCopySettledVolume)
}

func TestSourceOrigin(t *testing.T) {
	cases := map[string]struct {
		origin           volumeOrigin
		source, recorded string
		want             volumeOrigin
	}{
		"a copy of the recorded volume keeps its origin": {originCopy, "a", "a", originCopy},
		"a copy of another volume is unknown":            {originCopy, "a", "b", originUnknown},
		"the image alone does not depend on the source":  {originImage, "a", "b", originImage},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, sourceOrigin(tc.origin, tc.source, tc.recorded))
		})
	}
}
