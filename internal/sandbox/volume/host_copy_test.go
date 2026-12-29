package volume

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

var hostCopyKey = state.Key{Slug: "testproj-aBc1234D", Agent: "opencode"}

const hostCopyOldVolume = "agents-sandbox-home-testproj-aBc1234D-old"

type hostCopyRun struct {
	mock     *msbtest.MockMsbClient
	ui       *termiotest.Mock
	removed  []string
	replaced bool
	err      error
}

func offerHostCopy(t *testing.T, seed state.HomeState, configure func(*hostCopyRun)) *hostCopyRun {
	t.Helper()
	mock, ui := setupVolumeOpsFixtures(t)
	run := &hostCopyRun{mock: mock, ui: ui}
	mock.RemoveVolumeFn = func(_ context.Context, name string) error {
		run.removed = append(run.removed, name)
		return nil
	}
	ui.IsInteractiveResult = true
	require.NoError(t, seedHomeState(hostCopyKey, seed))
	if configure != nil {
		configure(run)
	}
	result, err := OfferHomeWithoutHostCopy(context.Background(), docker.Get(), hostCopyKey,
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"}, ui)
	run.replaced, run.err = result.Replaced, err
	return run
}

func answers(confirmations ...bool) func(*hostCopyRun) {
	return func(run *hostCopyRun) {
		run.ui.ConfirmFn = func(string) bool {
			answer := confirmations[0]
			confirmations = confirmations[1:]
			return answer
		}
	}
}

func seededHome() state.HomeState {
	return state.HomeState{HomeVolume: hostCopyOldVolume, ImageDigest: "sha256:old"}
}

func homeState(t *testing.T) state.HomeState {
	t.Helper()
	st, err := state.ReadState(hostCopyKey)
	require.NoError(t, err)
	return *st
}

func TestOfferHomeWithoutHostCopy(t *testing.T) {
	t.Run("a volume that never had the copy is not asked about", func(t *testing.T) {
		seed := seededHome()
		seed.HostCopySettledVolume = hostCopyOldVolume

		run := offerHostCopy(t, seed, nil)

		require.NoError(t, run.err)
		assert.False(t, run.replaced)
		assert.Empty(t, run.ui.ConfirmCalls)
		assert.Empty(t, run.ui.WarnCalls)
	})

	t.Run("a mark naming another volume does not count", func(t *testing.T) {
		seed := seededHome()
		seed.HostCopySettledVolume = "some-earlier-volume"

		run := offerHostCopy(t, seed, answers(false))

		require.NoError(t, run.err)
		assert.Len(t, run.ui.ConfirmCalls, 1)
	})

	t.Run("a project without a home volume is not asked about", func(t *testing.T) {
		run := offerHostCopy(t, state.HomeState{HostCopySettledVolume: "gone"}, nil)

		require.NoError(t, run.err)
		assert.Empty(t, run.ui.ConfirmCalls)
	})

	t.Run("a project without state is not asked about", func(t *testing.T) {
		_, ui := setupVolumeOpsFixtures(t)

		result, err := OfferHomeWithoutHostCopy(context.Background(), docker.Get(), hostCopyKey,
			image.ImageInfo{}, ui)

		require.NoError(t, err)
		assert.False(t, result.Replaced)
	})

	t.Run("an unreadable state is reported", func(t *testing.T) {
		_, ui := setupVolumeOpsFixtures(t)
		corruptHostCopyState(t)

		result, err := OfferHomeWithoutHostCopy(
			context.Background(),
			docker.Get(),
			hostCopyKey,
			image.ImageInfo{},
			ui,
		)

		assert.False(t, result.Replaced)
		require.ErrorContains(t, err, "read state")
		require.ErrorIs(t, err, state.ErrStateUnparsable)
	})

	t.Run("a new volume that cannot be created is reported", func(t *testing.T) {
		run := offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
			run.mock.CreateVolumeFn = func(context.Context, string, msb.VolumeSpec) (msb.VolumeHandle, error) {
				return nil, errors.New("disk full")
			}
		})

		require.ErrorContains(t, run.err, "disk full")
		assert.False(t, run.replaced)
		assert.Equal(t, hostCopyOldVolume, homeState(t).HomeVolume)
		assert.NotEqual(t, hostCopyOldVolume, homeState(t).HostCopySettledVolume)
	})

	t.Run("declining keeps the volume and is not asked again", func(t *testing.T) {
		run := offerHostCopy(t, seededHome(), answers(false))

		require.NoError(t, run.err)
		assert.False(t, run.replaced)
		assert.Contains(t, strings.Join(run.ui.WarnCalls, "\n"), "credentials")
		assert.Empty(t, run.removed)
		assert.Contains(t, strings.Join(run.ui.InfoCalls, "\n"), "Keeping home volume")
		got := homeState(t)
		assert.Equal(t, hostCopyOldVolume, got.HomeVolume)
		assert.Equal(t, hostCopyOldVolume, got.HostCopySettledVolume)
		warnings := strings.Join(run.ui.WarnCalls, "\n")
		assert.Contains(t, warnings, "reconciles the agent's main config")
		assert.Contains(t, warnings, "removes sibling config-family files")
		assert.NotContains(t, warnings, "Nothing is removed from it")
	})

	t.Run("confirming starts a new volume and keeps the old one", func(t *testing.T) {
		run := offerHostCopy(t, seededHome(), answers(true))

		require.NoError(t, run.err)
		assert.True(t, run.replaced)
		assert.Empty(t, run.removed)
		require.Len(t, run.ui.ConfirmCalls, 1)
		infos := strings.Join(run.ui.InfoCalls, "\n")
		assert.Contains(t, infos, "without the copied settings")
		assert.Contains(t, infos, "volume remove "+hostCopyOldVolume)
		assert.Contains(t, infos, "removes it now")
		got := homeState(t)
		assert.NotEqual(t, hostCopyOldVolume, got.HomeVolume)
		assert.Equal(t, got.HomeVolume, got.HostCopySettledVolume)
		assert.Equal(t, "sha256:new", got.ImageDigest)
		assert.Equal(t, 1, run.ui.DiscardTypeAheadCalls)
	})

	t.Run("without an interactive operator, it gives terminal-specific guidance", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			hasTerminal bool
			assumeYes   bool
		}{
			{name: "without a terminal"},
			{name: "with --yes", hasTerminal: true, assumeYes: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				run := offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
					run.ui.HasTerminalResult = tc.hasTerminal
					run.ui.IsInteractiveResult = false
					run.ui.SetAssumeYes(tc.assumeYes)
				})

				require.NoError(t, run.err)
				assert.False(t, run.replaced)
				assert.Empty(t, run.ui.ConfirmCalls)
				warnings := strings.Join(run.ui.WarnCalls, "\n")
				assert.Contains(t, warnings, "interactive terminal without `--yes`")
				assert.NotContains(t, warnings, "stop the VM")
				assert.Contains(t, warnings, "volume reset --agent opencode")
				assert.Empty(t, run.removed)
				assert.Equal(t, seededHome(), homeState(t))
			})
		}
	})

	t.Run("with a VM that is not safely inactive it only warns", func(t *testing.T) {
		for _, status := range []msb.SandboxStatus{msb.SandboxStatusRunning, "unknown"} {
			run := offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
				run.mock.Sandboxes = []msb.SandboxHandle{hostCopyVM(status)}
			})

			require.NoError(t, run.err)
			assert.False(t, run.replaced)
			assert.Empty(t, run.ui.ConfirmCalls)
			warnings := strings.Join(run.ui.WarnCalls, "\n")
			assert.Contains(t, warnings, "stop any running project VM")
			assert.Contains(t, warnings, "launcher can confirm none are active")
			assert.Contains(t, warnings, "volume reset --agent opencode")
			assert.Equal(t, seededHome(), homeState(t))
		}
	})

	t.Run("confirming removes the stopped VM", func(t *testing.T) {
		stopped := hostCopyVM(msb.SandboxStatusStopped)

		run := offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
			run.mock.Sandboxes = []msb.SandboxHandle{stopped}
			answers(false)(run)
		})
		require.NoError(t, run.err)
		assert.False(t, stopped.DidRemove(), "a declined question removed the VM")

		run = offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
			run.mock.Sandboxes = []msb.SandboxHandle{stopped}
			answers(true)(run)
		})
		require.NoError(t, run.err)
		assert.True(t, run.replaced)
		assert.True(t, stopped.DidRemove())
		require.Len(t, run.ui.ConfirmCalls, 1)
		assert.Contains(t, run.ui.ConfirmCalls[0], "stopped project VM")
		assert.Contains(t, run.ui.ConfirmCalls[0], "removed")
		assert.Contains(t, run.ui.ConfirmCalls[0], "anything installed in it")
	})

	t.Run("a missing VM does not stop removal of later VMs", func(t *testing.T) {
		gone := hostCopyVM(msb.SandboxStatusStopped)
		gone.RemoveErr = &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound}
		later := hostCopyVM(msb.SandboxStatusStopped)

		run := offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
			run.mock.Sandboxes = []msb.SandboxHandle{gone, later}
			answers(true)(run)
		})

		require.NoError(t, run.err)
		assert.True(t, run.replaced)
		assert.True(t, later.DidRemove(), "a missing VM skipped a later stopped VM")
	})

	t.Run("a failed removal names VMs already removed and asks to run again", func(t *testing.T) {
		removed := hostCopyVMWithName("previously-stopped-vm")
		failed := hostCopyVM(msb.SandboxStatusStopped)
		failed.RemoveErr = errors.New("busy")

		run := offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
			run.mock.Sandboxes = []msb.SandboxHandle{removed, failed}
			answers(true)(run)
		})

		require.Error(t, run.err)
		assert.False(t, run.replaced)
		assert.True(t, removed.DidRemove())
		assert.False(t, failed.DidRemove())
		require.ErrorContains(t, run.err, removed.Name())
		require.ErrorContains(t, run.err, failed.Name())
		require.ErrorContains(t, run.err, "run agents-sandbox again")
		require.NotContains(t, run.err.Error(), "already gone")
		assert.NotContains(t, strings.Join(run.ui.WarnCalls, "\n"), "could not be completed")
		assert.Equal(t, hostCopyOldVolume, homeState(t).HomeVolume)
	})

	for name, broken := range map[string]func(*testing.T, *hostCopyRun){
		"a VM that cannot be removed": func(_ *testing.T, run *hostCopyRun) {
			stuck := hostCopyVM(msb.SandboxStatusStopped)
			stuck.RemoveErr = errors.New("busy")
			run.mock.Sandboxes = []msb.SandboxHandle{stuck}
		},
		"a VM another launch holds": func(t *testing.T, _ *hostCopyRun) {
			release, err := state.AcquireProjectVMLock(hostCopyKey)
			require.NoError(t, err)
			t.Cleanup(release)
		},
		"sandboxes that cannot be listed at the commit": func(_ *testing.T, run *hostCopyRun) {
			lists := 0
			run.mock.ListSandboxesFn = func(context.Context, map[string]string) ([]msb.SandboxHandle, error) {
				lists++
				// The two checks for an active VM list first; the VM removal lists third.
				if lists == 3 {
					return nil, errors.New("runtime down")
				}
				return nil, nil
			}
		},
	} {
		t.Run(name+" leaves the home volume", func(t *testing.T) {
			run := offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
				run.ui.ConfirmFn = func(string) bool {
					broken(t, run)
					return true
				}
			})

			require.NoError(t, run.err)
			assert.False(t, run.replaced)
			assert.Equal(t, hostCopyOldVolume, homeState(t).HomeVolume)
			assert.Contains(t, strings.Join(run.ui.WarnCalls, "\n"), "could not be completed")
		})
	}

	t.Run("sandboxes that cannot be listed mean no question", func(t *testing.T) {
		run := offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
			run.mock.ListSandboxesErr = errors.New("runtime down")
		})

		require.NoError(t, run.err)
		assert.Empty(t, run.ui.ConfirmCalls)
		assert.Equal(t, seededHome(), homeState(t))
	})

	t.Run("a question that cannot be marked open is not asked", func(t *testing.T) {
		run := offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
			run.mock.ListSandboxesFn = func(context.Context, map[string]string) ([]msb.SandboxHandle, error) {
				corruptHostCopyState(t)
				return nil, nil
			}
		})

		require.ErrorIs(t, run.err, state.ErrStateUnparsable)
		assert.False(t, run.replaced)
		assert.Empty(t, run.ui.ConfirmCalls)
	})

	t.Run("an unreviewed learning session is not discarded", func(t *testing.T) {
		seed := seededHome()
		seed.Learn = &state.LearnSession{HomeVolume: hostCopyOldVolume}

		run := offerHostCopy(t, seed, nil)

		require.NoError(t, run.err)
		assert.False(t, run.replaced)
		assert.Empty(t, run.ui.ConfirmCalls)
		assert.Contains(t, strings.Join(run.ui.WarnCalls, "\n"), "config learn")
	})

	t.Run("a failed prompt changes nothing", func(t *testing.T) {
		promptErr := errors.New("eof")
		run := offerHostCopy(
			t,
			seededHome(),
			func(run *hostCopyRun) { run.ui.ConfirmErr, run.ui.ConfirmResult = promptErr, false },
		)

		assert.False(t, run.replaced)
		require.ErrorIs(t, run.err, promptErr)
		require.ErrorContains(t, run.err, "confirm the home volume change")
		got := homeState(t)
		assert.Equal(t, hostCopyOldVolume, got.HomeVolume)
		assert.NotEqual(t, hostCopyOldVolume, got.HostCopySettledVolume)
	})
}

// TestOfferHomeWithoutHostCopyDoesNotHoldTheHomeStateLockDuringVMIO pins that
// listing and removing the stopped project VMs happen under the project-VM lock
// but outside the home-state lock, so a slow runtime cannot block every other
// state transaction of the project.
func TestOfferHomeWithoutHostCopyDoesNotHoldTheHomeStateLockDuringVMIO(t *testing.T) {
	for _, replace := range []bool{true, false} {
		t.Run(fmt.Sprintf("replace=%t", replace), func(t *testing.T) {
			checkStateUnlocked := func(operation string) {
				err := state.WithHomeState(hostCopyKey, func(*state.HomeState, bool) (bool, error) {
					return false, nil
				})
				if err != nil {
					t.Errorf("%s ran while the home-state lock was held: %v", operation, err)
				}
			}
			stopped := hostCopyVM(msb.SandboxStatusStopped)
			stopped.OnRemove = func() { checkStateUnlocked("Remove") }
			run := offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
				answers(replace)(run)
				run.mock.Sandboxes = []msb.SandboxHandle{stopped}
				run.mock.ListSandboxesFn = func(context.Context, map[string]string) ([]msb.SandboxHandle, error) {
					checkStateUnlocked("ListSandboxes")
					return run.mock.Sandboxes, nil
				}
			})

			require.NoError(t, run.err)
			assert.Equal(t, replace, run.replaced)
			assert.Equal(t, replace, stopped.DidRemove())
		})
	}
}

func TestDroppedHostCopyAnswersKeepTheirCause(t *testing.T) {
	mock, _ := setupVolumeOpsFixtures(t)
	down := errors.New("runtime down")
	mock.ListSandboxesErr = down
	_, listErr := removeProjectVMs(context.Background(), hostCopyKey)

	for _, err := range []error{
		requireNoActiveVM(context.Background(), hostCopyKey),
		listErr,
	} {
		require.ErrorIs(t, err, errHostCopyAnswerDropped)
		require.ErrorIs(t, err, down)
	}

	busy := errors.New("busy")
	stuck := hostCopyVM(msb.SandboxStatusStopped)
	stuck.RemoveErr = busy
	mock.ListSandboxesErr, mock.Sandboxes = nil, []msb.SandboxHandle{stuck}
	_, err := removeProjectVMs(context.Background(), hostCopyKey)
	require.ErrorIs(t, err, busy)
	require.NotContains(t, err.Error(), "removed stopped VM(s)")

	removed := hostCopyVM(msb.SandboxStatusStopped)
	failed := hostCopyVM(msb.SandboxStatusStopped)
	failed.RemoveErr = busy
	mock.Sandboxes = []msb.SandboxHandle{removed, failed}
	_, err = removeProjectVMs(context.Background(), hostCopyKey)
	require.NotErrorIs(t, err, errHostCopyAnswerDropped)
	require.ErrorIs(t, err, busy)
	require.ErrorContains(t, err, removed.Name())
	require.ErrorContains(t, err, failed.Name())
	require.ErrorContains(t, err, "run agents-sandbox again")
	require.NotContains(t, err.Error(), "already gone")
	require.True(t, removed.DidRemove())
	require.False(t, failed.DidRemove())

	require.NoError(t, os.MkdirAll(filepath.Dir(state.ProjectVMLockDir(hostCopyKey)), 0o755))
	require.NoError(t, os.WriteFile(state.ProjectVMLockDir(hostCopyKey), nil, 0o600))
	err = replaceHome(context.Background(), docker.Get(), hostCopyKey, image.ImageInfo{}, nil, nil)
	require.ErrorIs(t, err, errHostCopyAnswerDropped)
	require.ErrorIs(t, err, syscall.ENOTDIR)
	err = settleHostCopyVolume(context.Background(), hostCopyKey, hostCopyOldVolume, nil)
	require.ErrorIs(t, err, errHostCopyAnswerDropped)
	require.ErrorIs(t, err, syscall.ENOTDIR)
}

func TestRemoveProjectVMsReportsPartialRemoval(t *testing.T) {
	mock, _ := setupVolumeOpsFixtures(t)

	t.Run("no VMs", func(t *testing.T) {
		mock.Sandboxes = nil

		_, err := removeProjectVMs(context.Background(), hostCopyKey)

		require.NoError(t, err)
	})

	t.Run("a VM was already gone before a later removal failed", func(t *testing.T) {
		gone := hostCopyVM(msb.SandboxStatusStopped)
		gone.RemoveErr = &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound}
		failed := hostCopyVM(msb.SandboxStatusStopped)
		busy := errors.New("busy")
		failed.RemoveErr = busy
		mock.Sandboxes = []msb.SandboxHandle{gone, failed}

		_, err := removeProjectVMs(context.Background(), hostCopyKey)

		require.NotErrorIs(t, err, errHostCopyAnswerDropped)
		require.ErrorIs(t, err, busy)
		require.ErrorContains(t, err, gone.Name())
		require.ErrorContains(t, err, "already gone")
		require.ErrorContains(t, err, "busy")
		require.ErrorContains(t, err, "run agents-sandbox again")
		require.NotContains(t, err.Error(), "removed stopped VM(s)")
	})

	t.Run("a removed VM and an already-gone VM precede a later removal failure", func(t *testing.T) {
		removed := hostCopyVMWithName("removed-stopped-vm")
		gone := hostCopyVMWithName("already-gone-vm")
		gone.RemoveErr = &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound}
		failed := hostCopyVMWithName("failed-stopped-vm")
		busy := errors.New("busy")
		failed.RemoveErr = busy
		mock.Sandboxes = []msb.SandboxHandle{removed, gone, failed}

		_, err := removeProjectVMs(context.Background(), hostCopyKey)

		require.NotErrorIs(t, err, errHostCopyAnswerDropped)
		require.ErrorIs(t, err, busy)
		require.ErrorContains(t, err, removed.Name())
		require.ErrorContains(t, err, gone.Name())
		require.ErrorContains(t, err, failed.Name())
		require.ErrorContains(t, err, "removed stopped VM(s)")
		require.ErrorContains(t, err, "already gone")
		require.ErrorContains(t, err, "run agents-sandbox again")
		require.True(t, removed.DidRemove())
	})

	t.Run("all VMs were removed", func(t *testing.T) {
		stopped := hostCopyVM(msb.SandboxStatusStopped)
		mock.Sandboxes = []msb.SandboxHandle{stopped}

		_, err := removeProjectVMs(context.Background(), hostCopyKey)

		require.NoError(t, err)
		assert.True(t, stopped.DidRemove())
	})
}

func TestOfferHomeWithoutHostCopyReportsCommitErrorAfterVMRemoval(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	ui.IsInteractiveResult, ui.ConfirmResult = true, true
	require.NoError(t, seedHomeState(hostCopyKey, seededHome()))
	writeErr := errors.New("state write failed")
	var restoreWrite func()
	t.Cleanup(func() {
		if restoreWrite != nil {
			restoreWrite()
		}
	})
	stopped := hostCopyVM(msb.SandboxStatusStopped)
	stopped.OnRemove = func() {
		restoreWrite = state.OverrideStateWriteForTest(func(string, []byte) error { return writeErr })
	}
	mock.Sandboxes = []msb.SandboxHandle{stopped}

	result, err := OfferHomeWithoutHostCopy(context.Background(), docker.Get(), hostCopyKey,
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"}, ui)

	require.ErrorIs(t, err, writeErr)
	require.ErrorContains(t, err, "removed the stopped project VM")
	assert.False(t, result.Replaced)
	assert.True(t, stopped.DidRemove())
}

func TestOfferHomeWithoutHostCopyFailsWhenTheAnswerWentStaleAfterVMRemoval(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	ui.IsInteractiveResult, ui.ConfirmResult = true, true
	require.NoError(t, seedHomeState(hostCopyKey, seededHome()))
	stopped := hostCopyVM(msb.SandboxStatusStopped)
	stopped.OnRemove = func() {
		require.NoError(t, ForgetHostCopyAnswer(hostCopyKey))
	}
	mock.Sandboxes = []msb.SandboxHandle{stopped}

	result, err := OfferHomeWithoutHostCopy(context.Background(), docker.Get(), hostCopyKey,
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"}, ui)

	require.ErrorContains(t, err, "removed the stopped project VM")
	require.ErrorContains(t, err, "run agents-sandbox again")
	assert.False(t, result.Replaced)
	assert.True(t, stopped.DidRemove())
}

func TestSettleHostCopyVolumePreservesTheStateWriteCause(t *testing.T) {
	setupVolumeOpsFixtures(t)
	corruptHostCopyState(t)

	err := settleHostCopyVolume(
		context.Background(),
		hostCopyKey,
		hostCopyOldVolume,
		func(*state.HomeState) error { return nil },
	)

	require.ErrorContains(t, err, "keep the home volume")
	require.ErrorIs(t, err, state.ErrStateUnparsable)
}

func changeHomeState(t *testing.T, change func(*state.HomeState)) {
	t.Helper()
	require.NoError(t, state.WithHomeState(hostCopyKey, func(cur *state.HomeState, _ bool) (bool, error) {
		change(cur)
		return true, nil
	}))
}

func hostCopyVM(status msb.SandboxStatus) *msbtest.MockSandboxHandle {
	return &msbtest.MockSandboxHandle{Name_: "agents-sandbox-vm-testproj-aBc1234D", Status_: status}
}

func hostCopyVMWithName(name string) *msbtest.MockSandboxHandle {
	return &msbtest.MockSandboxHandle{
		Name_:   name,
		Status_: msb.SandboxStatusStopped,
		Cfg: &msb.SandboxConfig{
			Labels: naming.ProjectSandboxLabels(hostCopyKey.Slug, hostCopyKey.Agent, "", ""),
		},
	}
}

func TestOfferHomeWithoutHostCopyDropsAnAnswerThatWentStale(t *testing.T) {
	meanwhile := map[string]func(*testing.T, *hostCopyRun){
		"the home volume changed": func(t *testing.T, _ *hostCopyRun) {
			changeHomeState(t, func(cur *state.HomeState) { cur.HomeVolume = "volume-of-another-terminal" })
		},
		"a host copy ran": func(t *testing.T, _ *hostCopyRun) {
			require.NoError(t, ForgetHostCopyAnswer(hostCopyKey))
		},
		"a learning session started": func(t *testing.T, _ *hostCopyRun) {
			changeHomeState(t, func(cur *state.HomeState) {
				cur.Learn = &state.LearnSession{HomeVolume: hostCopyOldVolume}
			})
		},
		"a VM started": func(_ *testing.T, run *hostCopyRun) {
			run.mock.Sandboxes = []msb.SandboxHandle{hostCopyVM(msb.SandboxStatusRunning)}
		},
		"another launch took the project-VM lock": func(t *testing.T, _ *hostCopyRun) {
			release, err := state.AcquireProjectVMLock(hostCopyKey)
			require.NoError(t, err)
			t.Cleanup(release)
		},
	}
	for name, change := range meanwhile {
		for _, answer := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, answered %t", name, answer), func(t *testing.T) {
				var changed state.HomeState
				stopped := hostCopyVM(msb.SandboxStatusStopped)
				run := offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
					run.mock.Sandboxes = []msb.SandboxHandle{stopped}
					run.ui.ConfirmFn = func(string) bool {
						change(t, run)
						changed = homeState(t)
						return answer
					}
				})

				require.NoError(t, run.err)
				assert.False(t, run.replaced)
				assert.False(t, stopped.DidRemove(), "a stale answer removed the VM")
				assert.NotContains(t, strings.Join(run.ui.InfoCalls, "\n"), "reset to new home volume")
				assert.Contains(t, strings.Join(run.ui.WarnCalls, "\n"), "could not be completed")
				assert.Equal(t, changed, homeState(t))
			})
		}
	}
}

func TestOfferHomeWithoutHostCopyHandlesStateLostBeforeRemoval(t *testing.T) {
	for name, breakState := range map[string]func(*testing.T){
		"missing": func(t *testing.T) {
			require.NoError(t, os.Remove(filepath.Join(state.KeyDir(hostCopyKey), "state.yaml")))
		},
		"unparsable": corruptHostCopyState,
	} {
		t.Run(name, func(t *testing.T) {
			stopped := hostCopyVM(msb.SandboxStatusStopped)
			run := offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
				answers(true)(run)
				run.mock.Sandboxes = []msb.SandboxHandle{stopped}
				run.mock.CreateVolumeFn = func(_ context.Context, volumeName string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
					breakState(t)
					return msbtest.MockVolumeHandle{Name_: volumeName}, nil
				}
			})

			if name == "missing" {
				require.NoError(t, run.err)
				assert.Contains(t, strings.Join(run.ui.WarnCalls, "\n"), "could not be completed")
			} else {
				require.ErrorIs(t, run.err, state.ErrStateUnparsable)
			}
			assert.False(t, run.replaced)
			assert.False(t, stopped.DidRemove(), "a lost state removed the VM")
			assert.NotContains(t, strings.Join(run.ui.InfoCalls, "\n"), "reset to new home volume")
		})
	}
}

func TestOfferHomeWithoutHostCopyDoesNotOverwriteAResetVolumeAnswer(t *testing.T) {
	const resetVolume = "volume-reset-in-another-terminal"

	run := offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
		run.mock.ListSandboxesFn = func(context.Context, map[string]string) ([]msb.SandboxHandle, error) {
			changeHomeState(t, func(cur *state.HomeState) {
				cur.HomeVolume = resetVolume
				cur.HostCopySettledVolume = resetVolume
			})
			return nil, nil
		}
	})

	require.NoError(t, run.err)
	assert.False(t, run.replaced)
	assert.Empty(t, run.ui.ConfirmCalls)
	assert.Contains(
		t,
		strings.Join(run.ui.WarnCalls, "\n"),
		"home volume changed or was already settled before the question could be asked",
	)
	got := homeState(t)
	assert.Equal(t, resetVolume, got.HomeVolume)
	assert.Equal(t, resetVolume, got.HostCopySettledVolume)
}

func TestOfferHomeWithoutHostCopyDoesNotReopenAConcurrentlySettledVolume(t *testing.T) {
	run := offerHostCopy(t, seededHome(), func(run *hostCopyRun) {
		run.ui.ConfirmErr = errors.New("unexpected question")
		settled := false
		run.mock.ListSandboxesFn = func(context.Context, map[string]string) ([]msb.SandboxHandle, error) {
			if !settled {
				settled = true
				require.NoError(t, settleHostCopyVolume(context.Background(), hostCopyKey, hostCopyOldVolume,
					func(*state.HomeState) error {
						return nil
					},
				))
			}
			return nil, nil
		}
	})

	require.NoError(t, run.err)
	assert.Empty(t, run.ui.ConfirmCalls)
	assert.Contains(t, strings.Join(run.ui.WarnCalls, "\n"), "was already settled before the question could be asked")
	got := homeState(t)
	assert.Equal(t, hostCopyOldVolume, got.HomeVolume)
	assert.Equal(t, hostCopyOldVolume, got.HostCopySettledVolume)
}

func TestOfferHomeWithoutHostCopyDoesNotReuseAnInvalidatedQuestion(t *testing.T) {
	_, ui := setupVolumeOpsFixtures(t)
	ui.IsInteractiveResult = true
	require.NoError(t, seedHomeState(hostCopyKey, seededHome()))
	var secondErr error
	secondPromptErr := errors.New("end of input")
	ui.ConfirmFn = func(string) bool {
		require.NoError(t, ForgetHostCopyAnswer(hostCopyKey))
		secondUI := termiotest.NewTestMock(t)
		secondUI.IsInteractiveResult = true
		secondUI.ConfirmErr = secondPromptErr
		_, secondErr = OfferHomeWithoutHostCopy(
			context.Background(), docker.Get(), hostCopyKey,
			image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"}, &secondUI,
		)
		return true
	}

	result, err := OfferHomeWithoutHostCopy(
		context.Background(), docker.Get(), hostCopyKey,
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"}, ui,
	)

	require.NoError(t, err)
	require.ErrorIs(t, secondErr, secondPromptErr)
	assert.False(t, result.Replaced, "the first answer must not commit after a later question overwrote its marker")
	assert.Equal(t, hostCopyOldVolume, homeState(t).HomeVolume)
	assert.Contains(t, strings.Join(ui.WarnCalls, "\n"), "could not be completed")
}

func corruptHostCopyState(t *testing.T) {
	t.Helper()
	require.NoError(t, os.MkdirAll(state.KeyDir(hostCopyKey), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(state.KeyDir(hostCopyKey), "state.yaml"),
		[]byte("{ corrupt: ["), 0o600))
}

func TestForgetHostCopyAnswerReportsAStateItCannotWrite(t *testing.T) {
	setupVolumeOpsFixtures(t)
	corruptHostCopyState(t)

	require.ErrorIs(t, ForgetHostCopyAnswer(hostCopyKey), state.ErrStateUnparsable)
}

func TestForgetHostCopyAnswerWithoutStateWritesNone(t *testing.T) {
	setupVolumeOpsFixtures(t)

	require.NoError(t, ForgetHostCopyAnswer(hostCopyKey))

	_, err := state.ReadState(hostCopyKey)
	require.ErrorIs(t, err, state.ErrStateNotFound)
}

func TestRecordHostCopyAnswerWithoutStateWritesNone(t *testing.T) {
	setupVolumeOpsFixtures(t)

	require.NoError(t, recordHostCopyAnswer(hostCopyKey, hostCopyOldVolume, nil))

	_, err := state.ReadState(hostCopyKey)
	require.ErrorIs(t, err, state.ErrStateNotFound)
}

func TestHomeActionVolumesAndTheHostCopyAnswer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		action  VolumeAction
		settled string
		asked   bool
	}{
		{"a reset volume is not asked about", ActionReset, "", false},
		{"a migrated unsettled volume stays unsettled", ActionMigrate, "", true},
		{"a migrated settled volume stays settled", ActionMigrate, hostCopyOldVolume, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock, ui := setupVolumeOpsFixtures(t)
			seed := seededHome()
			seed.HostCopySettledVolume = tc.settled
			require.NoError(t, seedHomeState(hostCopyKey, seed))

			newVolume, err := NewManager(docker.Get()).ApplyHomeAction(context.Background(), mock, hostCopyKey,
				hostCopyOldVolume, image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"},
				tc.action, false, ui)

			require.NoError(t, err)
			assert.Equal(t, tc.asked, homeState(t).HostCopySettledVolume != newVolume)
		})
	}
}

func TestEnsureNewHomeNeedsNoHostCopyQuestion(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)

	volumeName, _, err := NewManager(docker.Get()).EnsureNewHome(context.Background(), mock, hostCopyKey,
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:new"}, false,
		state.Fingerprints{}, state.HomeState{}, ui)

	require.NoError(t, err)
	assert.Equal(t, volumeName, homeState(t).HostCopySettledVolume)
}

func TestForgetHostCopyAnswer(t *testing.T) {
	setupVolumeOpsFixtures(t)
	seed := seededHome()
	seed.HostCopySettledVolume = hostCopyOldVolume
	require.NoError(t, seedHomeState(hostCopyKey, seed))

	require.NoError(t, ForgetHostCopyAnswer(hostCopyKey))

	assert.Empty(t, homeState(t).HostCopySettledVolume)
}
