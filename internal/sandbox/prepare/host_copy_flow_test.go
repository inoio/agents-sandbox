package prepare

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// prepareWithoutHostCopy prepares a project whose recorded home volume may hold
// a host copy, with the copy switched off and every question confirmed.
func prepareWithoutHostCopy(t *testing.T, confirmErr error) (*Session, state.Key, error) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxDockerMock(t)
	installPrepareSandboxMSBMock(t)
	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	seedMatchingHomeState(t, key)
	provision := false
	ui := termiotest.NewTestMock(t)
	ui.HasTerminalResult, ui.IsInteractiveResult, ui.ConfirmResult = true, true, true
	ui.ConfirmErr = confirmErr
	sess, err := PrepareSandbox(context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", ProvisionHostConfig: &provision}),
		false, &ui)
	return sess, key, err
}

func TestPrepareSandboxMountsTheNewHomeVolumeOfAConfirmedSwitchOff(t *testing.T) {
	sess, key, err := prepareWithoutHostCopy(t, nil)

	require.NoError(t, err)
	defer sess.Cleanup()
	recorded, err := state.ReadState(key)
	require.NoError(t, err)
	assert.NotEqual(t, "home-vol", sess.HomeVolume)
	assert.Equal(t, recorded.HomeVolume, sess.HomeVolume)
}

// corruptingUI damages the key's state once the replacement is reported.
type corruptingUI struct {
	*termiotest.Mock

	t   *testing.T
	key state.Key
}

func (u corruptingUI) Infof(format string, args ...any) {
	if strings.HasPrefix(format, "Keeping the old volume") {
		require.NoError(u.t, os.WriteFile(filepath.Join(state.KeyDir(u.key), "state.yaml"),
			[]byte("{ corrupt: ["), 0o600))
	}
	u.Mock.Infof(format, args...)
}

func TestSettleHostCopyReportsAnUnreadableStateAfterTheReplacement(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxDockerMock(t)
	installPrepareSandboxMSBMock(t)
	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	seedMatchingHomeState(t, key)
	ui := termiotest.NewTestMock(t)
	ui.HasTerminalResult, ui.IsInteractiveResult, ui.ConfirmResult = true, true, true

	err := settleHostCopy(context.Background(), docker.Get(), key, image.ImageInfo{Digest: "sha256:abc123"},
		&preparedHome{}, &liveProjectVM{}, corruptingUI{Mock: &ui, t: t, key: key})

	require.ErrorContains(t, err, "read the new home volume")
	require.ErrorIs(t, err, state.ErrStateUnparsable)
}

func TestPrepareSandboxStopsWhenTheHomeVolumeQuestionFails(t *testing.T) {
	_, _, err := prepareWithoutHostCopy(t, errors.New("eof"))

	require.ErrorContains(t, err, "eof")
}

func TestEnsureVMStopsAtAHostCopyMarkItCannotClear(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "corrupt", Agent: "opencode2"}
	require.NoError(t, os.MkdirAll(state.KeyDir(key), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(state.KeyDir(key), "state.yaml"), []byte("{ corrupt: ["), 0o600))

	_, _, _, err := ensureVMStageWithKeepAlive(context.Background(), sessionIdentity{key: key}, image.ImageInfo{},
		preparedHome{}, &reconfigPlan{}, false, options.RunOptions{}, nil)

	require.ErrorContains(t, err, "host copy")
}

func TestSettleHostCopyHandsOverTheNewHomeState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxDockerMock(t)
	installPrepareSandboxMSBMock(t)
	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	seedMatchingHomeState(t, key)
	ui := termiotest.NewTestMock(t)
	ui.HasTerminalResult, ui.IsInteractiveResult, ui.ConfirmResult = true, true, true
	home := &preparedHome{homeVolume: "home-vol"}

	live := liveProjectVM{handle: &msbtest.MockSandboxHandle{}}

	err := settleHostCopy(context.Background(), docker.Get(), key, image.ImageInfo{Digest: "sha256:abc123"},
		home, &live, &ui)

	require.NoError(t, err)
	assert.Equal(t, liveProjectVM{}, live, "the run still plans with the removed VM")
	assert.NotEqual(t, "home-vol", home.homeVolume)
	assert.Equal(t, home.homeVolume, home.homeState.HomeVolume)
}

func TestPrepareSandboxAsksNothingWithoutAVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxDockerMock(t)
	installPrepareSandboxMSBMock(t)
	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	seedMatchingHomeState(t, key)
	provision := false
	ui := termiotest.NewTestMock(t)
	ui.HasTerminalResult, ui.IsInteractiveResult, ui.ConfirmResult = true, true, true

	sess, err := PrepareSandbox(context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", ProvisionHostConfig: &provision}), true, &ui)

	require.NoError(t, err)
	defer sess.Cleanup()
	assert.Empty(t, ui.ConfirmCalls)
	assert.Equal(t, "home-vol", sess.HomeVolume)
}

func TestSettleHostCopyKeepsTheHomeItDidNotReplace(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxMSBMock(t)
	key := state.Key{Slug: "declined", Agent: "opencode2"}
	seedMatchingHomeState(t, key)
	ui := termiotest.NewTestMock(t)
	ui.HasTerminalResult, ui.IsInteractiveResult = true, true
	home := &preparedHome{homeVolume: "planned-vol"}

	err := settleHostCopy(context.Background(), nil, key, image.ImageInfo{}, home, &liveProjectVM{}, &ui)

	require.NoError(t, err)
	assert.Equal(t, "planned-vol", home.homeVolume)
}

func TestSettleHostCopyStopsAfterPartialVMRemoval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxDockerMock(t)
	mock := installPrepareSandboxMSBMock(t)
	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	first := &msbtest.MockSandboxHandle{
		Name_:   vm.ProjectVMName(key),
		Status_: msb.SandboxStatusStopped,
	}
	second := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(key),
		Status_:   msb.SandboxStatusStopped,
		RemoveErr: errors.New("busy"),
	}
	mock.Sandboxes = []msb.SandboxHandle{first, second}
	seedMatchingHomeState(t, key)

	ui := termiotest.NewTestMock(t)
	ui.HasTerminalResult, ui.IsInteractiveResult, ui.ConfirmResult = true, true, true
	home := &preparedHome{homeVolume: "home-vol"}
	live := liveProjectVM{handle: first, config: &msb.SandboxConfig{Image: "old-image"}}

	err := settleHostCopy(context.Background(), docker.Get(), key, image.ImageInfo{Digest: "sha256:abc123"},
		home, &live, &ui)

	require.Error(t, err)
	require.ErrorContains(t, err, "removed stopped VM(s)")
	require.ErrorContains(t, err, vm.ProjectVMName(key))
	require.ErrorContains(t, err, "busy")
	require.ErrorContains(t, err, "run agents-sandbox again")
	assert.True(t, first.DidRemove())
	assert.False(t, second.DidRemove())
	assert.Same(t, first, live.handle, "the run must stop instead of continuing with invalidated VM facts")
	assert.Equal(t, "home-vol", home.homeVolume, "a partial removal must not commit a replacement home")
}

func TestPrepareSandboxReplacesTheStoppedVMOfAConfirmedSwitchOff(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxDockerMock(t)
	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock, connectSb := newExistingProjectVMMock(t, key, msb.SandboxStatusStopped)
	mock.CreatedSandbox = connectSb
	handle, err := mock.GetSandbox(context.Background(), vm.ProjectVMName(key))
	require.NoError(t, err)
	stopped, ok := handle.(*msbtest.MockSandboxHandle)
	require.True(t, ok)
	mock.Sandboxes = []msb.SandboxHandle{stopped}
	mock.GetSandboxFn = func(context.Context, string) (msb.SandboxHandle, error) {
		if stopped.DidRemove() {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "removed"}
		}
		return stopped, nil
	}
	msbtest.WithMsbMock(t, mock)
	require.NoError(t, seedHomeState(key, state.HomeState{
		HomeVolume: "home-vol", ImageDigest: "sha256:abc123",
		AgentVersion: "1.0.0", AgentSource: state.AgentSourceTool,
	}))
	provision := false
	ui := termiotest.NewTestMock(t)
	ui.HasTerminalResult, ui.IsInteractiveResult, ui.ConfirmResult = true, true, true

	sess, err := PrepareSandbox(context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", ProvisionHostConfig: &provision}), false, &ui)

	require.NoError(t, err)
	defer sess.Cleanup()
	assert.True(t, stopped.DidRemove())
	assert.False(t, stopped.DidDestroy(), "the run still planned with the removed VM")
	assert.NotEqual(t, "home-vol", sess.HomeVolume)
}

func TestPrepareSandboxStopsAfterPartialHostCopyVMRemoval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxDockerMock(t)
	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock, connectSb := newExistingProjectVMMock(t, key, msb.SandboxStatusStopped)
	mock.CreatedSandbox = connectSb
	handle, err := mock.GetSandbox(context.Background(), vm.ProjectVMName(key))
	require.NoError(t, err)
	removed, ok := handle.(*msbtest.MockSandboxHandle)
	require.True(t, ok)
	secondConnected := false
	survivor := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(key),
		Status_:   msb.SandboxStatusStopped,
		RemoveErr: errors.New("busy"),
		ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
			secondConnected = true
			return connectSb, true, nil
		},
	}
	mock.Sandboxes = []msb.SandboxHandle{removed, survivor}
	mock.GetSandboxFn = func(context.Context, string) (msb.SandboxHandle, error) {
		if removed.DidRemove() {
			return survivor, nil
		}
		return removed, nil
	}
	msbtest.WithMsbMock(t, mock)
	require.NoError(t, seedHomeState(key, state.HomeState{
		HomeVolume: "home-vol", ImageDigest: "sha256:abc123",
		AgentVersion: "1.0.0", AgentSource: state.AgentSourceTool,
	}))
	provision := false
	ui := termiotest.NewTestMock(t)
	ui.HasTerminalResult, ui.IsInteractiveResult, ui.ConfirmResult = true, true, true

	sess, err := PrepareSandbox(context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", ProvisionHostConfig: &provision}), false, &ui)

	require.Nil(t, sess)
	require.ErrorContains(t, err, "removed stopped VM(s)")
	require.ErrorContains(t, err, removed.Name())
	require.ErrorContains(t, err, survivor.Name())
	require.ErrorContains(t, err, "run agents-sandbox again")
	assert.True(t, removed.DidRemove())
	assert.False(t, survivor.DidRemove())
	assert.False(t, secondConnected, "the run reconnected to a VM after its assessed facts were invalidated")
}

func TestOptInRunRearmsHostCopyAfterAConcurrentDecline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxDockerMock(t)
	mock := installPrepareSandboxMSBMock(t)
	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	require.NoError(t, seedHomeState(key, state.HomeState{
		HomeVolume: "home-vol", ImageDigest: "sha256:abc123", AgentVersion: "1.0.0",
		AgentSource: state.AgentSourceTool, HostCopySettledVolume: "home-vol",
	}))

	offUI := termiotest.NewTestMock(t)
	offUI.IsInteractiveResult = true
	mock.EnsureInstalledFn = func(ctx context.Context) error {
		offer, err := volume.OfferHomeWithoutHostCopy(
			ctx, docker.Get(), key, image.ImageInfo{Digest: "sha256:abc123"}, &offUI,
		)
		require.NoError(t, err)
		require.False(t, offer.Replaced)
		return nil
	}
	provision := true
	ui := termiotest.NewTestMock(t)
	markerAtStartup := ""
	originalStartStartupKeepAlive := startStartupKeepAlive
	startStartupKeepAlive = func(_ context.Context, _ msb.SandboxActivity, _ time.Duration) (func() error, error) {
		recorded, err := state.ReadState(key)
		require.NoError(t, err)
		markerAtStartup = recorded.HostCopySettledVolume
		return func() error { return nil }, nil
	}
	t.Cleanup(func() { startStartupKeepAlive = originalStartStartupKeepAlive })

	sess, err := PrepareSandbox(context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", ProvisionHostConfig: &provision}), false, &ui)
	require.NoError(t, err)
	defer sess.Cleanup()
	assert.Len(t, offUI.ConfirmCalls, 1, "the concurrent run must be able to decline before VM creation")
	assert.Empty(t, markerAtStartup, "the host-copy marker must be re-cleared before setup starts")

	recorded, err := state.ReadState(key)
	require.NoError(t, err)
	assert.Empty(t, recorded.HostCopySettledVolume, "the opt-in run must leave the copied volume unsettled")
}

func TestOptInRunStopsIfItCannotRearmHostCopyAfterVMEnsure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxDockerMock(t)
	mock := installPrepareSandboxMSBMock(t)
	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	require.NoError(t, seedHomeState(key, state.HomeState{
		HomeVolume: "home-vol", ImageDigest: "sha256:abc123", AgentVersion: "1.0.0",
		AgentSource: state.AgentSourceTool, HostCopySettledVolume: "home-vol",
	}))
	mock.CreateSandboxFn = func(context.Context, string, msb.SandboxSpec) (msb.Sandbox, error) {
		err := os.WriteFile(filepath.Join(state.KeyDir(key), "state.yaml"), []byte("{ corrupt: ["), 0o600)
		require.NoError(t, err)
		return mock.CreatedSandbox, nil
	}
	provision := true
	ui := termiotest.NewTestMock(t)

	sess, err := PrepareSandbox(context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", ProvisionHostConfig: &provision}), false, &ui)

	require.Nil(t, sess)
	require.ErrorIs(t, err, state.ErrStateUnparsable)
	require.ErrorContains(t, err, "host copy")
}

func TestMarkHostCopy(t *testing.T) {
	off := false
	cases := map[string]struct {
		skipVM bool
		opts   options.RunOptions
		want   string
	}{
		"a run that copies marks the volume":  {false, options.RunOptions{}, ""},
		"a run without a VM leaves the mark":  {true, options.RunOptions{}, "home-vol"},
		"a run that copies nothing leaves it": {false, options.RunOptions{ProvisionHostConfig: &off}, "home-vol"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "marked", Agent: "opencode2"}
			require.NoError(t, seedHomeState(key,
				state.HomeState{HomeVolume: "home-vol", HostCopySettledVolume: "home-vol"}))

			require.NoError(t, markHostCopy(key, tc.skipVM, tc.opts))

			recorded, err := state.ReadState(key)
			require.NoError(t, err)
			assert.Equal(t, tc.want, recorded.HostCopySettledVolume)
		})
	}
}
