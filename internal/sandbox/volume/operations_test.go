package volume

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/loginshell"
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
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:old"},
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

func TestCmdEdit_LoadImageFails(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)
	dockertest.WithDefaultErrorDockerMock(t)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false,
		false,
		ui,
	)
	if err == nil || !strings.Contains(err.Error(), "load runner image") || errors.Unwrap(err) == nil {
		t.Fatalf("expected load runner image error, got: %v", err)
	}
}

func TestCmdEdit_DestroyFailureWarns(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)

	mock.CreateSandboxFn = func(_ context.Context, name string, spec msb.SandboxSpec) (msb.Sandbox, error) {
		if len(spec.Mounts) == 2 {
			return &msbtest.MockSandbox{Name_: name, DestroyErr: errors.New("destroy failed")}, nil
		}
		return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
	}

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false,
		false,
		ui,
	)
	if err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	var warned bool
	for _, c := range ui.WarnCalls {
		if strings.Contains(c, "failed to destroy edit sandbox") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("expected an edit destroy-failure warning, got %v", ui.WarnCalls)
	}
}

func TestCmdEdit_LoadImageFailsInMain(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)

	loadCalls := 0
	mock.ImageLoadFn = func(_ context.Context, _ string, _ io.Reader) error {
		loadCalls++
		if loadCalls == 2 {
			return errors.New("image load failed")
		}
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false,
		false,
		ui,
	)
	if err == nil || !strings.Contains(err.Error(), "load runner image") || errors.Unwrap(err) == nil {
		t.Fatalf("expected load runner image error, got: %v", err)
	}
}

func TestCmdEdit_DryRun(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false,
		true,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ui.InfoCalls) != 1 {
		t.Fatalf("expected 1 Info call, got %d: %v", len(ui.InfoCalls), ui.InfoCalls)
	}
	if !strings.Contains(ui.InfoCalls[0], "dry-run") {
		t.Errorf("unexpected dry-run message: %q", ui.InfoCalls[0])
	}
	if !strings.Contains(ui.InfoCalls[0], "alongside") {
		t.Errorf("expected 'alongside' in message: %q", ui.InfoCalls[0])
	}
}

func TestCmdEdit_MainPath(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	resolutions := msbtest.WithCountingMsbMock(t, mock)

	slug := "testproj-aBc1234D"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)

	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false,
		false,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if *resolutions != 1 {
		t.Errorf("msb.Get resolved %d times, want once per CmdEdit", *resolutions)
	}

	// Should have created the home volume
	if len(mock.CreatedSandboxes) == 0 {
		t.Error("expected sandbox creation for edit")
	}
}

func TestCmdEdit_MainFails_RemovesVolume(t *testing.T) {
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
		if sandboxCount == 1 {
			// First call is from PrefillVolume — succeed
			return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
		}
		// Second call is from CmdEdit main — fail
		return nil, errors.New("create edit sandbox failed")
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false,
		false,
		ui,
	)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "create edit sandbox") {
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
		t.Errorf("expected new volume %q to be removed on error; removed=%v", createdVol, mock.RemovedVolumes)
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
			dryRun: func(string) string { return "" },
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
	return mock, &termiotest.Mock{}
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

func TestCmdEdit_UsesResolvedLoginShell(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	slug := "testproj-editShell"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)
	sb := &msbtest.MockSandbox{
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/usr/bin/zsh\n",
		)}),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return sb, nil
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if sb.AttachCmd != "/usr/bin/zsh" {
		t.Errorf("AttachCmd = %q, want /usr/bin/zsh", sb.AttachCmd)
	}
	if !slices.Equal(sb.AttachArgs, []string{"-l"}) {
		t.Errorf("AttachArgs = %v, want [-l]", sb.AttachArgs)
	}
}

// TestCmdEditRunsTheStartCheckWithoutVolumes pins the isolation boundary: the
// login-shell start check runs in a sandbox with no volume mounted, so a login
// profile cannot write the source or the replacement before the operator has a
// terminal. The interactive session then runs in a separate sandbox that mounts
// both.
func TestCmdEditRunsTheStartCheckWithoutVolumes(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editProbeIsolation", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	var probeReq msb.ExecRequest
	probeSandbox := &scriptedProbeSandbox{
		MockSandbox: &msbtest.MockSandbox{},
		probeOut:    msbtest.NewTestResult(true, 0, "", "", nil),
		probeReq:    &probeReq,
	}
	editSandbox := &msbtest.MockSandbox{}
	var probeSpec, editSpec msb.SandboxSpec
	mock.CreateSandboxFn = func(_ context.Context, _ string, spec msb.SandboxSpec) (msb.Sandbox, error) {
		switch len(spec.Mounts) {
		case 0:
			probeSpec = spec
			return probeSandbox, nil
		case 2:
			editSpec = spec
			return editSandbox, nil
		default:
			return msbtest.NewMockSandbox(msbtest.SandboxOpts{}), nil
		}
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	if err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	); err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if len(probeSpec.Mounts) != 0 {
		t.Errorf("start-check sandbox mounts = %v, want none", probeSpec.Mounts)
	}
	if probeReq.Timeout != 10*time.Second {
		t.Errorf("start-check request on the mount-free sandbox = %+v, want the bounded probe", probeReq)
	}
	for _, target := range []string{srcMount, dstMount} {
		if _, ok := editSpec.Mounts[target]; !ok {
			t.Errorf("edit sandbox mounts = %v, want %s mounted", editSpec.Mounts, target)
		}
	}
	if probeSandbox.AttachCmd != "" {
		t.Errorf(
			"AttachCmd on the start-check sandbox = %q, want the session on the edit sandbox",
			probeSandbox.AttachCmd,
		)
	}
	if editSandbox.AttachCmd != "/bin/sh" {
		t.Errorf("AttachCmd on the edit sandbox = %q, want /bin/sh", editSandbox.AttachCmd)
	}
}

// TestCmdEditFallsBackWhenTheLoginShellIsUnderAMount pins that the edit session
// does not run a shell whose path a volume shadows: the mount-free check sees
// the image's file, while the edit sandbox mounts /src or /dst over it. Such a
// shell falls back to DefaultShell like any other unusable shell. A path with a
// ".." element also falls back, because a volume-provided symlink can resolve it
// into a mount despite the cleaned form.
func TestCmdEditFallsBackWhenTheLoginShellIsUnderAMount(t *testing.T) {
	for _, shell := range []string{
		"/src/bin/sh",
		"/dst/bin/sh",
		"/opt/../src/bin/sh",
		"/src/a/../../opt/bin/sh",
	} {
		t.Run(shell, func(t *testing.T) {
			mock, ui := setupVolumeOpsFixtures(t)
			k := state.Key{Slug: "testproj-editShellShadow", Agent: "opencode"}
			seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
			probe := &scriptedProbeSandbox{
				MockSandbox: &msbtest.MockSandbox{
					FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
						"dev:x:1000:1000::/home/dev:" + shell + "\n",
					)}),
				},
				probeOut: msbtest.NewTestResult(true, 0, "", "", nil),
			}
			mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
				return probe, nil
			}
			mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
				return &msbtest.MockVolumeHandle{Name_: name}, nil
			}

			if err := CmdEdit(context.Background(), docker.Get(), k, "",
				image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
				false, false, ui,
			); err != nil {
				t.Fatalf("CmdEdit: %v", err)
			}
			if probe.AttachCmd != loginshell.DefaultShell {
				t.Errorf("AttachCmd = %q, want the fallback %q", probe.AttachCmd, loginshell.DefaultShell)
			}
			if !containsSubstring(ui.VerboseCalls, shell+" resolves beneath a volume mount") {
				t.Errorf("verbose calls = %v, want the mount-shadow fallback reported", ui.VerboseCalls)
			}
		})
	}
}

// TestCmdEditRemovesTheReplacementWhenTheProbeErrors pins that a failed login
// shell start check aborts the edit and removes the replacement. The check runs
// in a sandbox with no volume mounted, so its login profile cannot have written
// either volume and there is no transfer to preserve.
func TestCmdEditRemovesTheReplacementWhenTheProbeErrors(t *testing.T) {
	for _, tt := range []struct {
		name     string
		probeErr error
	}{
		{"timeout", &msbSdk.Error{Kind: msbSdk.ErrExecTimeout, Message: "exec timed out"}},
		{"dropped guest request", &msbSdk.Error{Kind: msbSdk.ErrInternal, Message: "exec failed without an output"}},
		{"transport", errors.New("exec: no such file")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mock, ui := setupVolumeOpsFixtures(t)
			k := state.Key{Slug: "testproj-editProbeErr", Agent: "opencode"}
			seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
			probe := &scriptedProbeSandbox{MockSandbox: &msbtest.MockSandbox{}, probeErr: tt.probeErr}
			mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
				return probe, nil
			}
			var createdVol string
			mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
				createdVol = name
				return &msbtest.MockVolumeHandle{Name_: name}, nil
			}
			var removed []string
			mock.RemoveVolumeFn = func(_ context.Context, name string) error {
				removed = append(removed, name)
				return nil
			}

			err := CmdEdit(context.Background(), docker.Get(), k, "",
				image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
				false, false, ui,
			)
			if !errors.Is(err, tt.probeErr) {
				t.Fatalf("CmdEdit error = %v, want it to wrap the probe error %v", err, tt.probeErr)
			}
			if !strings.Contains(err.Error(), "could not start") {
				t.Errorf("CmdEdit error = %v, want the pre-start error", err)
			}
			if createdVol == "" {
				t.Fatal("expected the replacement volume to have been created")
			}
			if !slices.Contains(removed, createdVol) {
				t.Errorf("removed volumes = %v, want the unstarted replacement %q removed", removed, createdVol)
			}
			if probe.AttachCmd != "" {
				t.Errorf("AttachCmd = %q, want no interactive attach after a probe error", probe.AttachCmd)
			}
			if len(ui.SpinnerStopErrors) != 1 || !errors.Is(ui.SpinnerStopErrors[0], tt.probeErr) {
				t.Errorf("spinner stop errors = %v, want one carrying the probe error %v",
					ui.SpinnerStopErrors, tt.probeErr)
			}
			st, readErr := state.ReadState(k)
			if readErr != nil {
				t.Fatalf("ReadState: %v", readErr)
			}
			if st.HomeVolume != "old-vol" {
				t.Errorf("HomeVolume = %q, want the previously recorded old-vol", st.HomeVolume)
			}
		})
	}
}

// TestVolumeOpRemovesTheReplacementWhenThePrefillFails pins that a failed
// prefill removes the replacement volume it just created: nothing was written
// to it for the operator, so it must not linger as an orphan, and the previous
// volume stays recorded.
func TestVolumeOpRemovesTheReplacementWhenThePrefillFails(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-prefillFail", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	prefillErr := errors.New("prefill copy failed")
	mock.CreateSandboxFn = func(context.Context, string, msb.SandboxSpec) (msb.Sandbox, error) {
		return &msbtest.MockSandbox{ExecErr: prefillErr}, nil
	}
	var createdVol string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if !errors.Is(err, prefillErr) {
		t.Fatalf("CmdEdit error = %v, want it to wrap the prefill failure %v", err, prefillErr)
	}
	if createdVol == "" {
		t.Fatal("expected the replacement volume to have been created")
	}
	if !slices.Contains(removed, createdVol) {
		t.Errorf("removed volumes = %v, want the failed prefill's replacement %q removed", removed, createdVol)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != "old-vol" {
		t.Errorf("HomeVolume = %q, want the previous old-vol still recorded", st.HomeVolume)
	}
}

// runDroppedEdit runs `volume edit A` while B is recorded with an attach that
// starts and then drops. It pins that the kept replacement A never becomes the
// recorded volume, that the earlier recorded B stays recorded and is never
// removed, and that --rm (rmOld) does not remove the selected source A either:
// the operator may already have moved A's files into the replacement.
func runDroppedEdit(t *testing.T, rmOld bool) {
	t.Helper()
	var removed []string
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editDropped", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "recorded-vol", ImageDigest: "sha256:abc"})
	probe := &scriptedProbeSandbox{
		MockSandbox: &msbtest.MockSandbox{AttachErr: errors.New("attach connection lost")},
		probeOut:    msbtest.NewTestResult(true, 0, "", "", nil),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return probe, nil
	}
	var replacement string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		replacement = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "selected-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		rmOld, false, ui,
	)
	if err == nil || !strings.Contains(err.Error(), "was kept") {
		t.Fatalf("CmdEdit error = %v, want the preserved-session error naming the kept replacement", err)
	}
	if cause := errors.Unwrap(err); cause == nil || !strings.Contains(cause.Error(), "attach connection lost") {
		t.Errorf("errors.Unwrap(error) = %v, want the attach failure", cause)
	}
	if replacement == "" {
		t.Fatal("no replacement volume was created")
	}
	if !strings.Contains(err.Error(), replacement) {
		t.Errorf("CmdEdit error = %v, want it to name the kept replacement %q", err, replacement)
	}
	if slices.Contains(removed, replacement) {
		t.Errorf("removed volumes = %v, want the kept replacement %q preserved", removed, replacement)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != "recorded-vol" {
		t.Fatalf("HomeVolume = %q, want the previously recorded recorded-vol still recorded", st.HomeVolume)
	}
	for _, volume := range []string{"selected-vol", "recorded-vol"} {
		if slices.Contains(removed, volume) {
			t.Errorf("removed volumes = %v, want %q kept", removed, volume)
		}
	}
}

// TestCmdEditPreservesTheReplacementWhenTheSessionDrops pins that a failure
// after the edit session started keeps the replacement: the operator may already
// have moved files into it from the selected source, so removing it would
// destroy their only copy. The previously recorded volume stays recorded
// (runDroppedEdit asserts both).
func TestCmdEditPreservesTheReplacementWhenTheSessionDrops(t *testing.T) {
	runDroppedEdit(t, false)
}

// TestCmdEditSkipsRmWhenTheSessionDrops pins that --rm is skipped after a
// dropped session: the preserved replacement holds files the operator moved out
// of the selected source, so removing the source would complete a transfer that
// never committed (runDroppedEdit asserts nothing was removed).
func TestCmdEditSkipsRmWhenTheSessionDrops(t *testing.T) {
	runDroppedEdit(t, true)
}

// TestCmdEditPreservesTheReplacementWhenTheCommitFails pins that a failed state
// write after a completed edit session keeps the replacement: the operator moved
// files into it from the source, so a commit refusal (for example another writer
// changed the recorded home volume) must not delete their only copy. The other
// writer's volume stays recorded, and --rm does not run.
func TestCmdEditPreservesTheReplacementWhenTheCommitFails(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editCommitFail", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "recorded-vol", ImageDigest: "sha256:abc"})

	var replacement string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		replacement = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}
	probe := &scriptedProbeSandbox{
		MockSandbox: &msbtest.MockSandbox{},
		attachFn: func(context.Context) (int, error) {
			// Simulate another client changing the recorded home volume
			// while the interactive edit session runs.
			return 0, state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
				cur.HomeVolume = "concurrent-vol"
				return true, nil
			})
		},
		probeOut: msbtest.NewTestResult(true, 0, "", "", nil),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return probe, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "selected-vol",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		true, false, ui,
	)
	if err == nil {
		t.Fatal("CmdEdit error = nil, want the preserved-commit error")
	}
	if !strings.Contains(err.Error(), "was kept") || !strings.Contains(err.Error(), replacement) {
		t.Errorf("CmdEdit error = %v, want it to name the kept replacement %q", err, replacement)
	}
	if !strings.Contains(err.Error(), "home volume changed concurrently") {
		t.Errorf("CmdEdit error = %v, want it to wrap the commit refusal", err)
	}
	if cause := errors.Unwrap(
		err,
	); cause == nil ||
		!strings.Contains(cause.Error(), "home volume changed concurrently") {
		t.Errorf("errors.Unwrap(error) = %v, want the commit refusal", cause)
	}
	if replacement == "" {
		t.Fatal("no replacement volume was created")
	}
	if slices.Contains(removed, replacement) {
		t.Errorf("removed volumes = %v, want the kept replacement %q preserved", removed, replacement)
	}
	for _, volume := range []string{"selected-vol", "recorded-vol"} {
		if slices.Contains(removed, volume) {
			t.Errorf("removed volumes = %v, want %q kept (--rm must not run after a failed commit)", removed, volume)
		}
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != "concurrent-vol" {
		t.Errorf("HomeVolume = %q, want the concurrent writer's concurrent-vol preserved", st.HomeVolume)
	}
}

// scriptedProbeSandbox is a MockSandbox whose Exec answers the login-shell
// probe from a script, while every other Exec (the prefill's `sh -c`) succeeds.
type scriptedProbeSandbox struct {
	*msbtest.MockSandbox

	probeOut msb.ShellResult
	probeErr error
	// probeReq records the request the probe Exec received.
	probeReq *msb.ExecRequest
	// typedNil returns a typed nil result with the error, the shape an adapter
	// wrapping a nil SDK output produces on a launcher-side failure.
	typedNil bool
	// attachFn, when set, runs on the interactive Attach instead of the embedded
	// mock's fixed result.
	attachFn func(ctx context.Context) (int, error)
}

func (s *scriptedProbeSandbox) Attach(ctx context.Context, command string, args ...string) (int, error) {
	s.AttachCmd = command
	s.AttachArgs = args
	if s.attachFn != nil {
		return s.attachFn(ctx)
	}
	return s.MockSandbox.Attach(ctx, command, args...)
}

func (s *scriptedProbeSandbox) Exec(
	ctx context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command == "sh" {
		return s.MockSandbox.Exec(ctx, command, args, req)
	}
	if s.probeReq != nil {
		*s.probeReq = req
	}
	if s.typedNil {
		var typedNil *msbtest.TestResult
		return typedNil, s.probeErr
	}
	return s.probeOut, s.probeErr
}

// TestCmdEditBoundedLoginShellProbe pins that the login-shell probe carries a
// bounded timeout, so a login profile that blocks cannot stall volume edit.
func TestCmdEditBoundedLoginShellProbe(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editProbeBound", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	var probeReq msb.ExecRequest
	probe := &scriptedProbeSandbox{
		MockSandbox: &msbtest.MockSandbox{},
		probeOut:    msbtest.NewTestResult(true, 0, "", "", nil),
		probeReq:    &probeReq,
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return probe, nil
	}

	if err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	); err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	// The request must carry the literal bound, so a changed constant value is a
	// test failure rather than a self-consistent comparison.
	if probeReq.Timeout != 10*time.Second {
		t.Errorf("probe request timeout = %v, want 10s", probeReq.Timeout)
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

// TestCmdEditProceedsWhenTheLoginShellProbeExitsNonzero pins that the probe's
// exit status is not a gate: a login profile that fails a non-interactive
// `-c true` (it permits interactive shells only) must not abort an edit that
// works interactively. The attach still runs, and its clean end commits the
// replacement.
func TestCmdEditProceedsWhenTheLoginShellProbeExitsNonzero(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editProfileGate", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	probe := &scriptedProbeSandbox{
		MockSandbox: &msbtest.MockSandbox{},
		probeOut:    msbtest.NewTestResult(false, 1, "", "interactive shells only", nil),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return probe, nil
	}
	var createdVol string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if probe.AttachCmd != "/bin/sh" || !slices.Equal(probe.AttachArgs, []string{"-l"}) {
		t.Errorf("attach = %q %v, want the interactive login shell", probe.AttachCmd, probe.AttachArgs)
	}
	if !slices.Contains(ui.InfoCalls, "Checking the /bin/sh login shell…") {
		t.Errorf("info calls = %v, want the login-shell check line before the session", ui.InfoCalls)
	}
	if !containsSubstring(ui.VerboseCalls, "login shell probe /bin/sh -l -c true exited with status 1") {
		t.Errorf("verbose calls = %v, want the nonzero probe exit reported", ui.VerboseCalls)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != createdVol {
		t.Errorf("HomeVolume = %q, want the committed replacement %q", st.HomeVolume, createdVol)
	}
	if slices.Contains(removed, createdVol) {
		t.Errorf("removed volumes = %v, want the committed replacement kept", removed)
	}
}

// TestCmdEditHandlesATypedNilProbeResult pins that a probe answer whose result
// is a typed nil (an adapter wrapping a nil SDK output) never has its methods
// called. The SDK returns that shape with an error, so the error is classified
// first: the edit aborts and the replacement is removed.
func TestCmdEditHandlesATypedNilProbeResult(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editTypedNil", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	probeErr := &msbSdk.Error{Kind: msbSdk.ErrExecTimeout, Message: "exec timed out"}
	probe := &scriptedProbeSandbox{
		MockSandbox: &msbtest.MockSandbox{},
		probeErr:    probeErr,
		typedNil:    true,
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return probe, nil
	}
	var createdVol string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if !errors.Is(err, probeErr) {
		t.Fatalf("CmdEdit error = %v, want it to wrap the probe failure %v", err, probeErr)
	}
	if !strings.Contains(err.Error(), "could not start") {
		t.Errorf("CmdEdit error = %v, want the pre-start error", err)
	}
	if createdVol == "" {
		t.Fatal("expected the replacement volume to have been created")
	}
	if !slices.Contains(removed, createdVol) {
		t.Errorf("removed volumes = %v, want the unstarted replacement %q removed", removed, createdVol)
	}
}

// TestCmdEditHandlesANilProbeResult pins that a probe answer with no result and
// no error (a misbehaving adapter) is a pre-start failure instead of a panic:
// the replacement is removed and the previous volume stays recorded.
func TestCmdEditHandlesANilProbeResult(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editNilResult", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	probe := &scriptedProbeSandbox{MockSandbox: &msbtest.MockSandbox{}}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return probe, nil
	}
	var createdVol string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if !errors.Is(err, errLoginShellProbeNoResult) {
		t.Fatalf("CmdEdit error = %v, want it to wrap the no-result sentinel %v", err, errLoginShellProbeNoResult)
	}
	if got := errors.Unwrap(err); !errors.Is(got, errLoginShellProbeNoResult) {
		t.Errorf("errors.Unwrap(err) = %v, want the no-result sentinel", got)
	}
	if got := errors.Unwrap(err); got == nil {
		t.Error("edit session start error unwraps to nil, want the no-result sentinel")
	}
	if !strings.Contains(err.Error(), "edit session via /bin/sh could not start") ||
		!strings.Contains(err.Error(), "login-shell probe returned no result") {
		t.Errorf("CmdEdit error = %v, want it to name the shell and the missing probe result", err)
	}
	if !slices.Contains(removed, createdVol) {
		t.Errorf("removed volumes = %v, want the uncommitted replacement %q", removed, createdVol)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != "old-vol" {
		t.Errorf("HomeVolume = %q, want the previously recorded old-vol", st.HomeVolume)
	}
}

// TestCmdEditQuietAfterACleanSessionExit pins that a session that exits 0
// reports no "exited with status" line, while the nonzero test below reports it:
// the status line belongs to abnormal exits only.
func TestCmdEditQuietAfterACleanSessionExit(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editCleanExit", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	sb := &msbtest.MockSandbox{
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/bin/sh\n",
		)}),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return sb, nil
	}
	var createdVol string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if containsSubstring(ui.VerboseCalls, "exited with status") {
		t.Errorf("verbose calls = %v, want no exit-status line after a clean exit", ui.VerboseCalls)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != createdVol {
		t.Errorf("HomeVolume = %q, want the committed replacement %q", st.HomeVolume, createdVol)
	}
}

// TestCmdEditCommitsAfterANonzeroSessionExit pins that a shell that started and
// exited nonzero still commits the replacement, since the user may have
// finished the transfer before the shell failed.
func TestCmdEditCommitsAfterANonzeroSessionExit(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	k := state.Key{Slug: "testproj-editExit", Agent: "opencode"}
	seedHomeState(k, state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"})
	sb := &msbtest.MockSandbox{
		AttachCode: 1,
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/bin/sh\n",
		)}),
	}
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return sb, nil
	}
	var createdVol string
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVol = name
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	var removed []string
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}

	err := CmdEdit(context.Background(), docker.Get(), k, "",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if sb.AttachCmd != "/bin/sh" {
		t.Errorf("AttachCmd = %q, want the shell that exited nonzero", sb.AttachCmd)
	}
	if slices.Contains(removed, createdVol) {
		t.Errorf("removed volumes = %v, want the replacement committed, not removed", removed)
	}
	st, readErr := state.ReadState(k)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if st.HomeVolume != createdVol {
		t.Errorf("HomeVolume = %q, want the committed replacement %q", st.HomeVolume, createdVol)
	}
	if !containsSubstring(ui.VerboseCalls, "shell /bin/sh exited with status 1") {
		t.Errorf("verbose calls = %v, want the nonzero exit status reported", ui.VerboseCalls)
	}
}

func containsSubstring(calls []string, substr string) bool {
	for _, call := range calls {
		if strings.Contains(call, substr) {
			return true
		}
	}
	return false
}
