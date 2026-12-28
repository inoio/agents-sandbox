package main

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/git"
	sandboxmsb "github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

const unsettledHomeVolume = "agents-sandbox-home-unsettled"

type hostCopyLaunch struct {
	ui      *termiotest.Mock
	removed []string
	key     state.Key
}

// assumeYesUI answers IsInteractive as the production UI does: --yes clears it.
type assumeYesUI struct{ *termiotest.Mock }

func (u assumeYesUI) IsInteractive() bool { return u.Mock.IsInteractive() && !u.AssumeYes() }

// launchOnUnsettledHome runs args in a project whose recorded home volume may
// hold a host copy.
func launchOnUnsettledHome(t *testing.T, ui *termiotest.Mock, args ...string) *hostCopyLaunch {
	t.Helper()
	initTestProjectDir(t)
	launch := &hostCopyLaunch{ui: ui}
	mock := &msbtest.MockMsbClient{}
	mock.GetVolumeFn = func(_ context.Context, name string) (sandboxmsb.VolumeHandle, error) {
		return msbtest.MockVolumeHandle{Name_: name}, nil
	}
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		launch.removed = append(launch.removed, name)
		return nil
	}
	root := setupRunMocksWithUI(t, assumeYesUI{ui}, mock, &msbtest.MockSandbox{}, args...)
	identity, err := git.ResolveIdentity(".")
	require.NoError(t, err)
	launch.key = state.Key{Slug: identity.CheckoutSlug, Agent: "opencode2"}
	require.NoError(t, state.RecoverHomeState(launch.key, func(cur *state.HomeState, _ bool) (bool, error) {
		*cur = state.HomeState{HomeVolume: unsettledHomeVolume}
		return true, nil
	}))
	require.NoError(t, root.Execute())
	return launch
}

func (l *hostCopyLaunch) homeState(t *testing.T) state.HomeState {
	t.Helper()
	st, err := state.ReadState(l.key)
	require.NoError(t, err)
	return *st
}

func operator(confirm bool) *termiotest.Mock {
	return &termiotest.Mock{HasTerminalResult: true, IsInteractiveResult: true, ConfirmResult: confirm}
}

func TestRunWithTheHostCopyOffOffersANewHomeVolume(t *testing.T) {
	for _, command := range []string{"run", "shell"} {
		t.Run(command+" replaces the volume and keeps the old one", func(t *testing.T) {
			launch := launchOnUnsettledHome(t, operator(true), command)

			assert.Empty(t, launch.removed)
			got := launch.homeState(t)
			assert.NotEqual(t, unsettledHomeVolume, got.HomeVolume)
			assert.Equal(t, got.HomeVolume, got.HostCopySettledVolume)
		})
	}

	t.Run("declining keeps the volume", func(t *testing.T) {
		launch := launchOnUnsettledHome(t, operator(false), "run")

		assert.Empty(t, launch.removed)
		assert.Equal(t, unsettledHomeVolume, launch.homeState(t).HomeVolume)
		assert.Contains(t, strings.Join(launch.ui.WarnCalls, "\n"), "credentials")
	})

	t.Run("--yes does not answer the question", func(t *testing.T) {
		launch := launchOnUnsettledHome(t, operator(true), "run", "--yes")

		assert.Empty(t, launch.removed)
		assert.Empty(t, launch.ui.ConfirmCalls)
		got := launch.homeState(t)
		assert.Equal(t, unsettledHomeVolume, got.HomeVolume)
		assert.Empty(t, got.HostCopySettledVolume)
	})

	t.Run("without a terminal it only warns", func(t *testing.T) {
		launch := launchOnUnsettledHome(t, &termiotest.Mock{}, "run")

		assert.Equal(t, unsettledHomeVolume, launch.homeState(t).HomeVolume)
		assert.Contains(t, strings.Join(launch.ui.WarnCalls, "\n"), "volume reset --agent opencode2")
	})

	t.Run("a dry run does not ask", func(t *testing.T) {
		launch := launchOnUnsettledHome(t, operator(true), "run", "--dry-run-vm")

		assert.Empty(t, launch.ui.ConfirmCalls)
		assert.Equal(t, unsettledHomeVolume, launch.homeState(t).HomeVolume)
	})

	t.Run("with the host copy on, the volume is marked as possibly holding it", func(t *testing.T) {
		t.Setenv("AGENTS_SANDBOX_PROVISION_HOST_CONFIG", "true")

		launch := launchOnUnsettledHome(t, operator(true), "run")

		assert.Empty(t, launch.ui.ConfirmCalls)
		assert.Empty(t, launch.homeState(t).HostCopySettledVolume)
	})
}
