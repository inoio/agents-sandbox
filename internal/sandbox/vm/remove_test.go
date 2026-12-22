package vm

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestIsProjectVMName pins which names RemoveSandbox treats as project VMs: a
// prefixed legacy name and a prefix-free name that parses to a slug and is not
// a task. A name that parses to no slug (empty, a home volume, a runner image)
// is not one, although ParseVMName reports it as no task.
func TestIsProjectVMName(t *testing.T) {
	for name, want := range map[string]bool{
		ProjectVMName(state.Key{Slug: "myproj-1mjusbm3wikhb0", Agent: "opencode"}): true,
		naming.LegacyVMPrefix + "proj-aBc1234D":                                    true,
		naming.LegacyTaskPrefix + "x-1729":                                         false,
		"":                                                                         false,
		naming.LegacyHomePrefix + "proj":                                           false,
		"agents-sandbox/runner-proj:latest":                                        false,
	} {
		if got := isProjectVMName(name); got != want {
			t.Errorf("isProjectVMName(%q) = %v, want %v", name, got, want)
		}
	}
}

// TestRemoveSandboxRefusesTaskSandboxNameWithoutForce pins the default: a task
// sandbox is not a project VM, so a plain removal refuses it and names the flag
// that reclaims it.
func TestRemoveSandboxRefusesTaskSandboxNameWithoutForce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	handle := &msbtest.MockSandboxHandle{
		Name_:   naming.LegacyTaskPrefix + "x-1729",
		Status_: msb.SandboxStatusStopped,
	}
	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	msbtest.WithMsbMock(t, client)

	err := RemoveSandbox(context.Background(), handle.Name_, false, assumeYesUI())
	if err == nil || !strings.Contains(err.Error(), "pass --force") {
		t.Fatalf("RemoveSandbox(task sandbox, no force) = %v, want a refusal naming --force", err)
	}
	if handle.DidRmv {
		t.Error("a task sandbox must not be removed without force")
	}
}

// TestRemovalRefusal pins the name-shape classification: a project VM is always
// removable, a task sandbox only with force, and a name in neither shape is
// refused whichever way force is set.
func TestRemovalRefusal(t *testing.T) {
	const (
		legacyProject = naming.LegacyVMPrefix + "proj-aBc1234D"
		legacyTask    = naming.LegacyTaskPrefix + "x-1729"
		task          = "myproj-1mjusbm3wikhb0-opencode-1729000000000000000"
		project       = "myproj-1mjusbm3wikhb0-opencode"
	)
	cases := []struct {
		name    string
		force   bool
		wantErr string
	}{
		{name: legacyProject, wantErr: ""},
		{name: project, wantErr: ""},
		{name: legacyTask, wantErr: "pass --force"},
		{name: legacyTask, force: true, wantErr: ""},
		{name: task, wantErr: "pass --force"},
		{name: task, force: true, wantErr: ""},
		{name: "", wantErr: "not an agents-sandbox project VM"},
		{name: "", force: true, wantErr: "not an agents-sandbox project VM"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s/force=%v", tc.name, tc.force), func(t *testing.T) {
			err := removalRefusal(tc.name, tc.force)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("removalRefusal(%q, force=%v) = %v, want nil", tc.name, tc.force, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("removalRefusal(%q, force=%v) = %v, want %q", tc.name, tc.force, err, tc.wantErr)
			}
		})
	}
}

// TestRemoveSandboxForceRemovesATaskSandbox pins the force path's widening: a
// prefill, copy, or edit worker that outlived its run is removable with force
// under either naming scheme, so a maintenance sweep can reclaim it.
func TestRemoveSandboxForceRemovesATaskSandbox(t *testing.T) {
	for name, status := range map[string]msb.SandboxStatus{
		naming.LegacyTaskPrefix + "x-1729":                   msb.SandboxStatusStopped,
		"myproj-1mjusbm3wikhb0-opencode-1729000000000000000": msb.SandboxStatusRunning,
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			handle := &msbtest.MockSandboxHandle{Name_: name, Status_: status}
			client := &msbtest.MockMsbClient{}
			client.SetGotSandbox(handle)
			msbtest.WithMsbMock(t, client)
			handle.OnRemove = func() {
				if status == msb.SandboxStatusRunning && !handle.DidStop {
					t.Errorf("a running task sandbox must be stopped before the removal")
				}
			}

			if err := RemoveSandbox(context.Background(), name, true, assumeYesUI()); err != nil {
				t.Fatalf("RemoveSandbox(task sandbox %q, force) = %v", name, err)
			}
			if !handle.DidRmv {
				t.Errorf("a forced removal must remove the task sandbox %q", name)
			}
		})
	}
}

func TestRemoveSandboxRefusesRunningWithoutForce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	handle := &msbtest.MockSandboxHandle{
		Name_:   naming.LegacyVMPrefix + "proj-aBc1234D",
		Status_: msb.SandboxStatusRunning,
	}
	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	msbtest.WithMsbMock(t, client)

	ui := assumeYesUI()
	err := RemoveSandbox(context.Background(), handle.Name_, false, ui)
	if err == nil || !strings.Contains(err.Error(), "not stopped") {
		t.Fatalf("RemoveSandbox(running, no force) = %v, want a refusal to remove a VM that is not stopped", err)
	}
	if handle.DidRmv || handle.DidStop {
		t.Error("a running sandbox without --force must be neither stopped nor removed")
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("the running guard must run before the prompt, got %v", ui.ConfirmCalls)
	}
}

func TestRemoveSandboxForceStopsThenRemoves(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	handle := &msbtest.MockSandboxHandle{
		Name_:   naming.LegacyVMPrefix + "proj-aBc1234D",
		Status_: msb.SandboxStatusRunning,
	}
	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	msbtest.WithMsbMock(t, client)

	if err := RemoveSandbox(context.Background(), handle.Name_, true, assumeYesUI()); err != nil {
		t.Fatalf("RemoveSandbox(running, force) = %v", err)
	}
	if !handle.DidStop {
		t.Error("a forced running removal must stop the sandbox first")
	}
	if !handle.DidRmv {
		t.Error("a forced running removal must remove the sandbox")
	}
}

// TestRemoveSandboxRemovesNothingWithoutConfirmation pins that a removal that
// is not confirmed (a non-interactive run without --yes, or a declined prompt)
// neither stops nor removes the sandbox, with or without --force.
func TestRemoveSandboxRemovesNothingWithoutConfirmation(t *testing.T) {
	cases := []struct {
		name    string
		status  msb.SandboxStatus
		force   bool
		ui      *termiotest.Mock
		wantErr error
	}{
		{
			name:    "non-interactive",
			status:  msb.SandboxStatusStopped,
			ui:      &termiotest.Mock{},
			wantErr: termio.ErrConfirmationRequired,
		},
		{
			name:    "declined",
			status:  msb.SandboxStatusStopped,
			ui:      &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: false},
			wantErr: termio.ErrCancelled,
		},
		{
			name:    "declined with force on a running VM",
			status:  msb.SandboxStatusRunning,
			force:   true,
			ui:      &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: false},
			wantErr: termio.ErrCancelled,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			handle := &msbtest.MockSandboxHandle{Name_: naming.LegacyVMPrefix + "proj-aBc1234D", Status_: tc.status}
			client := &msbtest.MockMsbClient{}
			client.SetGotSandbox(handle)
			msbtest.WithMsbMock(t, client)

			err := RemoveSandbox(context.Background(), handle.Name_, tc.force, tc.ui)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("RemoveSandbox = %v, want %v", err, tc.wantErr)
			}
			if handle.DidStop || handle.DidRmv {
				t.Errorf("stopped %v, removed %v; want neither without confirmation", handle.DidStop, handle.DidRmv)
			}
		})
	}
}

// TestRemoveSandboxKeepsTheProjectState pins that removing a project VM, forced
// or not, leaves its persisted project state, so the next run reuses the
// recorded home volume.
func TestRemoveSandboxKeepsTheProjectState(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("force=%v", force), func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
			const homeVolume = "agents-sandbox-home-proj-1mjusbm3wikhb0-opencode-20260812T123456"
			if err := seedHomeState(key, state.HomeState{HomeVolume: homeVolume}); err != nil {
				t.Fatalf("seed state: %v", err)
			}
			handle := &msbtest.MockSandboxHandle{
				Name_:   naming.LegacyVMPrefix + key.Slug + "-" + key.Agent,
				Status_: msb.SandboxStatusStopped,
			}
			client := &msbtest.MockMsbClient{}
			client.SetGotSandbox(handle)
			msbtest.WithMsbMock(t, client)

			if err := RemoveSandbox(context.Background(), handle.Name_, force, assumeYesUI()); err != nil {
				t.Fatalf("RemoveSandbox: %v", err)
			}
			if !handle.DidRmv {
				t.Fatal("the sandbox was not removed")
			}
			st, err := state.ReadState(key)
			if err != nil || st.HomeVolume != homeVolume {
				t.Errorf("state after removal = %+v, %v; want the recorded home volume kept", st, err)
			}
		})
	}
}

func TestRemoveSandboxReplacedFailsClosed(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	replaced := &msbSdk.Error{Kind: msbSdk.ErrSandboxReplaced, Message: "handle was replaced"}
	handle := &msbtest.MockSandboxHandle{
		Name_:     naming.LegacyVMPrefix + "proj-aBc1234D",
		Status_:   msb.SandboxStatusStopped,
		RemoveErr: replaced,
	}
	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	msbtest.WithMsbMock(t, client)

	err := RemoveSandbox(context.Background(), handle.Name_, true, assumeYesUI())
	if err == nil || !msb.IsReplaced(err) {
		t.Fatalf("RemoveSandbox(replaced) = %v, want a fail-closed replaced error", err)
	}
	if !strings.Contains(err.Error(), "replaced by a different sandbox") {
		t.Errorf("RemoveSandbox(replaced) = %v, want the replaced refusal naming the swap", err)
	}
	if handle.DidRmv {
		t.Error("a replaced handle must not mark the sandbox removed")
	}
}

func TestRemoveSandboxSurfacesGetError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	getErr := errors.New("boom")
	client := &msbtest.MockMsbClient{}
	client.SetGetSandboxErr(getErr)
	msbtest.WithMsbMock(t, client)

	err := RemoveSandbox(context.Background(), naming.LegacyVMPrefix+"proj-aBc1234D", false, assumeYesUI())
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("RemoveSandbox(get error) = %v, want the GetSandbox error", err)
	}
	if !errors.Is(err, getErr) {
		t.Errorf("error = %v, want it to wrap the GetSandbox cause", err)
	}
}

func TestRemoveSandboxSurfacesStopError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stopErr := errors.New("stop failed")
	handle := &msbtest.MockSandboxHandle{
		Name_:   naming.LegacyVMPrefix + "proj-aBc1234D",
		Status_: msb.SandboxStatusRunning,
		StopErr: stopErr,
	}
	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	msbtest.WithMsbMock(t, client)

	err := RemoveSandbox(context.Background(), handle.Name_, true, assumeYesUI())
	if err == nil || !strings.Contains(err.Error(), "stop failed") {
		t.Fatalf("RemoveSandbox(stop error) = %v, want the stop error", err)
	}
	if !errors.Is(err, stopErr) {
		t.Errorf("error = %v, want it to wrap the stop cause", err)
	}
	if handle.DidRmv {
		t.Error("a failed stop must prevent removal")
	}
}

func TestRemoveSandboxSurfacesRemoveError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	removeErr := errors.New("remove failed")
	handle := &msbtest.MockSandboxHandle{
		Name_:     naming.LegacyVMPrefix + "proj-aBc1234D",
		Status_:   msb.SandboxStatusStopped,
		RemoveErr: removeErr,
	}
	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	msbtest.WithMsbMock(t, client)

	err := RemoveSandbox(context.Background(), handle.Name_, false, assumeYesUI())
	if !errors.Is(err, removeErr) {
		t.Fatalf("RemoveSandbox(remove error) = %v, want it to wrap %v", err, removeErr)
	}
	if msb.IsReplaced(err) || msb.IsNotFound(err) {
		t.Errorf("a generic remove error must not be classified as replaced/not-found: %v", err)
	}
}

func TestRemoveSandboxBarePrefixRefuses(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	handle := &msbtest.MockSandboxHandle{Name_: naming.LegacyVMPrefix, Status_: msb.SandboxStatusStopped}
	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	msbtest.WithMsbMock(t, client)

	err := RemoveSandbox(context.Background(), handle.Name_, true, assumeYesUI())
	if err == nil || !strings.Contains(err.Error(), "not an agents-sandbox project VM") {
		t.Fatalf("RemoveSandbox(bare prefix, force) = %v, want the not-a-project-VM refusal", err)
	}
	if handle.DidRmv {
		t.Error("a name that resolves to no key must not be removed: its lock key is unresolvable")
	}
}

// assumeYesUI returns a non-interactive UI that authorizes any confirmation.
func assumeYesUI() *termiotest.Mock {
	ui := &termiotest.Mock{}
	ui.SetAssumeYes(true)
	return ui
}

// removeVMName and removeVMKey name the project VM the lock tests remove, and
// the agent-less key a legacy name parses to.
const removeVMName = naming.LegacyVMPrefix + "proj-aBc1234D"

var removedVMKey = state.Key{Slug: "proj-aBc1234D"}

// TestRemoveSandboxRefusesUnderTheProjectVMLock pins the destroy guard's
// refusals: while a creation or a starter holds the VM key's project-VM lock,
// or a VM starts while the confirmation is open, the removal fails and removes
// nothing.
func TestRemoveSandboxRefusesUnderTheProjectVMLock(t *testing.T) {
	t.Run("refuses while a creation holds the lock", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: removeVMName, Status_: msb.SandboxStatusStopped}
		client := &msbtest.MockMsbClient{}
		client.SetGotSandbox(handle)
		msbtest.WithMsbMock(t, client)
		release, err := state.AcquireProjectVMLock(removedVMKey)
		if err != nil {
			t.Fatalf("AcquireProjectVMLock: %v", err)
		}
		defer release()

		err = RemoveSandbox(context.Background(), removeVMName, false, assumeYesUI())
		if err == nil || !strings.Contains(err.Error(), "in use") {
			t.Fatalf("RemoveSandbox = %v, want the in-use refusal", err)
		}
		if !strings.Contains(err.Error(), "--force") {
			t.Errorf("refusal = %v, want the --force hint", err)
		}
		if handle.DidRmv {
			t.Error("a removal that failed on a held lock must not have removed the VM")
		}
	})

	t.Run("refuses while a starter holds the lock", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: removeVMName, Status_: msb.SandboxStatusStopped}
		client := &msbtest.MockMsbClient{}
		client.SetGotSandbox(handle)
		msbtest.WithMsbMock(t, client)
		release, err := state.AcquireProjectVMLockShared(removedVMKey)
		if err != nil {
			t.Fatalf("AcquireProjectVMLockShared: %v", err)
		}
		defer release()

		err = RemoveSandbox(context.Background(), removeVMName, false, assumeYesUI())
		if err == nil || !strings.Contains(err.Error(), "in use") {
			t.Fatalf("RemoveSandbox = %v, want the in-use refusal", err)
		}
		if handle.DidRmv {
			t.Error("a removal that failed on a held lock must not have removed the VM")
		}
	})

	t.Run("refuses a VM that started while the removal was confirmed", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		stopped := &msbtest.MockSandboxHandle{Name_: removeVMName, Status_: msb.SandboxStatusStopped}
		live := &msbtest.MockSandboxHandle{Name_: removeVMName, Status_: msb.SandboxStatusRunning}
		calls := 0
		client := &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				calls++
				if calls == 1 {
					return stopped, nil
				}
				return live, nil
			},
		}
		msbtest.WithMsbMock(t, client)

		err := RemoveSandbox(context.Background(), removeVMName, false, assumeYesUI())
		if err == nil || !strings.Contains(err.Error(), "started while the removal was being confirmed") {
			t.Fatalf("RemoveSandbox = %v, want the started-while-confirming refusal", err)
		}
		if stopped.DidRmv || live.DidRmv {
			t.Error("a refused removal must not have removed anything")
		}
	})
}

// TestRemoveSandboxUnderTheProjectVMLock pins the destroy paths under the lock:
// forced and unforced destroys run under the VM key's project-VM lock, judged
// by the status read again under it, and release it when they are done.
func TestRemoveSandboxUnderTheProjectVMLock(t *testing.T) {
	t.Run("force stops and removes a VM that started while the removal was confirmed", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		stopped := &msbtest.MockSandboxHandle{Name_: removeVMName, Status_: msb.SandboxStatusStopped}
		live := &msbtest.MockSandboxHandle{Name_: removeVMName, Status_: msb.SandboxStatusRunning}
		calls := 0
		client := &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				calls++
				if calls == 1 {
					return stopped, nil
				}
				return live, nil
			},
		}
		msbtest.WithMsbMock(t, client)
		assertLockHeld := func(phase string) func() {
			return func() {
				release, ok, err := state.TryProjectVMLock(removedVMKey)
				if err != nil || ok {
					t.Errorf("TryProjectVMLock during %s = (%v, %v), want it held", phase, ok, err)
					if ok {
						release()
					}
				}
			}
		}
		stopped.OnStop = assertLockHeld("Stop")
		stopped.OnRemove = assertLockHeld("Remove")

		if err := RemoveSandbox(context.Background(), removeVMName, true, assumeYesUI()); err != nil {
			t.Fatalf("RemoveSandbox(force) = %v", err)
		}
		if stopped.StopOptions.Timeout != options.SandboxStopTimeout {
			t.Errorf("Stop timeout = %v, want %v", stopped.StopOptions.Timeout, options.SandboxStopTimeout)
		}
		if !stopped.DidStop {
			t.Error("the forced removal must stop the VM that started meanwhile")
		}
		if !stopped.DidRmv {
			t.Error("the forced removal must remove the VM through the resolved handle")
		}
		if live.DidStop || live.DidRmv {
			t.Error("the destroy must go through the resolved handle, not the re-read one")
		}
	})

	t.Run("force waits for the lock", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: removeVMName, Status_: msb.SandboxStatusStopped}
		var gets atomic.Int64
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				gets.Add(1)
				return handle, nil
			},
		})
		release, err := state.AcquireProjectVMLock(removedVMKey)
		if err != nil {
			t.Fatalf("AcquireProjectVMLock: %v", err)
		}
		blockedInAcquire := make(chan struct{})
		mayAcquire := make(chan struct{})
		orig := lockProjectVM
		lockProjectVM = func(key state.Key, name string, wait, canForce bool) (func(), error) {
			blockedInAcquire <- struct{}{}
			<-mayAcquire
			return orig(key, name, wait, canForce)
		}
		t.Cleanup(func() { lockProjectVM = orig })

		done := make(chan error, 1)
		go func() {
			done <- RemoveSandbox(context.Background(), removeVMName, true, assumeYesUI())
		}()

		select {
		case <-blockedInAcquire:
		case <-time.After(5 * time.Second): //testenv:allow the forced removal must block on the held lock
			t.Fatal("the forced removal never reached the project-VM acquire")
		}
		if handle.DidStop || handle.DidRmv {
			t.Error("nothing may be stopped or removed while the lock is still held")
		}

		close(mayAcquire)
		select {
		case err := <-done:
			t.Fatalf("RemoveSandbox(force) = %v while the lock was held, want it to wait", err)
		case <-time.After(200 * time.Millisecond): //testenv:allow the real acquire must block while the lock is held
		}
		if gets.Load() != 1 {
			t.Errorf("GetSandbox calls while the acquire blocks = %d, want no re-read yet", gets.Load())
		}
		release()
		if err := <-done; err != nil {
			t.Fatalf("RemoveSandbox(force) = %v", err)
		}
		if gets.Load() != 2 {
			t.Errorf("GetSandbox calls after the release = %d, want the re-read under the lock", gets.Load())
		}
		if !handle.DidRmv {
			t.Error("the forced removal must remove the VM once the lock frees")
		}
	})

	t.Run("releases the lock after removing", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: removeVMName, Status_: msb.SandboxStatusStopped}
		client := &msbtest.MockMsbClient{}
		client.SetGotSandbox(handle)
		msbtest.WithMsbMock(t, client)

		if err := RemoveSandbox(context.Background(), removeVMName, false, assumeYesUI()); err != nil {
			t.Fatalf("RemoveSandbox = %v", err)
		}
		release, ok, err := state.TryProjectVMLock(removedVMKey)
		if err != nil || !ok {
			t.Fatalf("project-VM lock after the removal = (ok %v, %v), want it released", ok, err)
		}
		release()
	})

	t.Run("a VM that vanished under the lock is already gone", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		stopped := &msbtest.MockSandboxHandle{Name_: removeVMName, Status_: msb.SandboxStatusStopped}
		calls := 0
		client := &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				calls++
				if calls == 1 {
					return stopped, nil
				}
				return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: removeVMName}
			},
		}
		msbtest.WithMsbMock(t, client)
		ui := assumeYesUI()

		if err := RemoveSandbox(context.Background(), removeVMName, false, ui); err != nil {
			t.Fatalf("RemoveSandbox = %v, want a vanished VM treated as already removed", err)
		}
		if stopped.DidRmv {
			t.Error("a vanished VM must not be removed again")
		}
		if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "was already removed") {
			t.Errorf("VerboseCalls = %v, want the already-removed note", ui.VerboseCalls)
		}
	})
}

// TestRemoveSandboxDestroyFailurePaths pins the removal's error paths: a lock
// acquire that fails (forced and not), and a status re-read that fails under
// the lock — each removes nothing.
func TestRemoveSandboxDestroyFailurePaths(t *testing.T) {
	t.Run("fails when the non-forced lock acquire errors", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: removeVMName, Status_: msb.SandboxStatusStopped}
		client := &msbtest.MockMsbClient{}
		client.SetGotSandbox(handle)
		msbtest.WithMsbMock(t, client)
		orig := lockProjectVM
		lockProjectVM = func(state.Key, string, bool, bool) (func(), error) { return nil, errVMSentinel }
		t.Cleanup(func() { lockProjectVM = orig })

		err := RemoveSandbox(context.Background(), removeVMName, false, assumeYesUI())
		if !errors.Is(err, errVMSentinel) {
			t.Fatalf("RemoveSandbox = %v, want the lock acquire failure", err)
		}
		if handle.DidRmv {
			t.Error("a removal that failed to take the lock must not have removed the VM")
		}
	})

	t.Run("fails when the forced lock acquire errors", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: removeVMName, Status_: msb.SandboxStatusStopped}
		client := &msbtest.MockMsbClient{}
		client.SetGotSandbox(handle)
		msbtest.WithMsbMock(t, client)
		orig := lockProjectVM
		lockProjectVM = func(state.Key, string, bool, bool) (func(), error) { return nil, errVMSentinel }
		t.Cleanup(func() { lockProjectVM = orig })

		err := RemoveSandbox(context.Background(), removeVMName, true, assumeYesUI())
		if !errors.Is(err, errVMSentinel) {
			t.Fatalf("RemoveSandbox(force) = %v, want the lock acquire failure", err)
		}
		if handle.DidRmv {
			t.Error("a removal that failed to take the lock must not have removed the VM")
		}
	})

	t.Run("fails when the status re-read under the lock errors", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		handle := &msbtest.MockSandboxHandle{Name_: removeVMName, Status_: msb.SandboxStatusStopped}
		calls := 0
		client := &msbtest.MockMsbClient{
			GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
				calls++
				if calls == 1 {
					return handle, nil
				}
				return nil, errVMSentinel
			},
		}
		msbtest.WithMsbMock(t, client)

		err := RemoveSandbox(context.Background(), removeVMName, false, assumeYesUI())
		if !errors.Is(err, errVMSentinel) {
			t.Fatalf("RemoveSandbox = %v, want the re-read failure", err)
		}
		if handle.DidRmv {
			t.Error("a removal that failed to re-read the status must not have removed the VM")
		}
	})
}

// TestRemoveSandboxLocksTheLabelsKey pins the key derivation: the sandbox's
// labels are authoritative, so a prefix-free name that begins with a legacy
// prefix — ambiguous to parse — locks the key its labels name, the same key
// the startup path locks, not the key the name heuristic parses.
func TestRemoveSandboxLocksTheLabelsKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const ambiguousName = "agents-sandbox-vm-x-1mjusbm3wikhb0-opencode"
	labelsKey := state.Key{Slug: "agents-sandbox-vm-x-1mjusbm3wikhb0", Agent: "opencode"}
	handle := &msbtest.MockSandboxHandle{
		Name_:   ambiguousName,
		Status_: msb.SandboxStatusStopped,
		Cfg: &msb.SandboxConfig{Labels: map[string]string{
			naming.LabelSlug:  "agents-sandbox-vm-x-1mjusbm3wikhb0",
			naming.LabelAgent: "opencode",
		}},
	}
	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	msbtest.WithMsbMock(t, client)

	var locked state.Key
	orig := lockProjectVM
	lockProjectVM = func(key state.Key, name string, wait, canForce bool) (func(), error) {
		locked = key
		return state.LockProjectVMForDestroy(key, name, wait, canForce)
	}
	t.Cleanup(func() { lockProjectVM = orig })

	if err := RemoveSandbox(context.Background(), ambiguousName, false, assumeYesUI()); err != nil {
		t.Fatalf("RemoveSandbox: %v", err)
	}
	if locked != labelsKey {
		t.Errorf("locked key = %v, want the labels-derived key %v, not the name parse", locked, labelsKey)
	}
}

// TestRemoveSandboxRemovesALabeledTaskAsATask pins the labels' authority over
// the kind: a name that parses as a project VM but whose labels mark a task
// sandbox goes through the unlocked task flow, not the project-VM lock path.
func TestRemoveSandboxRemovesALabeledTaskAsATask(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	handle := &msbtest.MockSandboxHandle{
		Name_:   removeVMName,
		Status_: msb.SandboxStatusStopped,
		Cfg: &msb.SandboxConfig{Labels: map[string]string{
			naming.LabelSlug:  "proj-aBc1234D",
			naming.LabelAgent: "",
			naming.LabelType:  naming.SandboxTypeTask,
		}},
	}
	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	msbtest.WithMsbMock(t, client)

	locked := false
	orig := lockProjectVM
	lockProjectVM = func(state.Key, string, bool, bool) (func(), error) {
		locked = true
		return func() {}, nil
	}
	t.Cleanup(func() { lockProjectVM = orig })

	if err := RemoveSandbox(context.Background(), removeVMName, true, assumeYesUI()); err != nil {
		t.Fatalf("RemoveSandbox = %v", err)
	}
	if !handle.DidRmv {
		t.Error("a labeled task sandbox must be removed through the task flow")
	}
	if locked {
		t.Error("a task sandbox must be removed without the project-VM lock")
	}
}

// TestRemoveSandboxRefusesALabeledTaskWithoutForce pins the force gate on the
// labels' authority: a name that parses as a project VM but whose labels mark a
// task sandbox still needs --force, like any task sandbox.
func TestRemoveSandboxRefusesALabeledTaskWithoutForce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	handle := &msbtest.MockSandboxHandle{
		Name_:   removeVMName,
		Status_: msb.SandboxStatusStopped,
		Cfg: &msb.SandboxConfig{Labels: map[string]string{
			naming.LabelSlug:  "proj-aBc1234D",
			naming.LabelAgent: "",
			naming.LabelType:  naming.SandboxTypeTask,
		}},
	}
	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	msbtest.WithMsbMock(t, client)

	err := RemoveSandbox(context.Background(), removeVMName, false, assumeYesUI())
	if err == nil || !strings.Contains(err.Error(), "pass --force") {
		t.Fatalf("RemoveSandbox = %v, want the task-sandbox --force refusal", err)
	}
	if handle.DidRmv {
		t.Error("a labeled task sandbox must not be removed without force")
	}
}

// TestRemoveSandboxDegradesToTheNameWhenTheConfigFails pins the config-read
// degrade: a config read error drops the labels, so the lock key comes from
// the name parse rather than from labels that could not be read.
func TestRemoveSandboxDegradesToTheNameWhenTheConfigFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	handle := &msbtest.MockSandboxHandle{
		Name_:     removeVMName,
		Status_:   msb.SandboxStatusStopped,
		ConfigErr: errVMSentinel,
		Cfg: &msb.SandboxConfig{Labels: map[string]string{
			naming.LabelSlug: "labels-never-read-1mjusbm3wikhb0",
		}},
	}
	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	msbtest.WithMsbMock(t, client)

	var locked state.Key
	orig := lockProjectVM
	lockProjectVM = func(key state.Key, name string, wait, canForce bool) (func(), error) {
		locked = key
		return state.LockProjectVMForDestroy(key, name, wait, canForce)
	}
	t.Cleanup(func() { lockProjectVM = orig })

	if err := RemoveSandbox(context.Background(), removeVMName, false, assumeYesUI()); err != nil {
		t.Fatalf("RemoveSandbox = %v", err)
	}
	if locked != removedVMKey {
		t.Errorf("locked key = %v, want the name-parse key %v: an unreadable config must not contribute labels",
			locked, removedVMKey)
	}
}

// TestRemoveSandboxRefusesAmbiguousNameWhenTheConfigFails pins the fail-closed
// key derivation: a name whose legacy-prefix and whole-name parses disagree
// could lock a key the startup path never locks, so a config read that fails
// for such a name refuses the removal instead of guessing the key.
func TestRemoveSandboxRefusesAmbiguousNameWhenTheConfigFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	name := naming.LegacyVMPrefix + "x-1mjusbm3wikhb0-opencode"
	handle := &msbtest.MockSandboxHandle{
		Name_:     name,
		Status_:   msb.SandboxStatusStopped,
		ConfigErr: errVMSentinel,
	}
	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	msbtest.WithMsbMock(t, client)

	err := RemoveSandbox(context.Background(), name, true, assumeYesUI())
	if err == nil || !strings.Contains(err.Error(), "does not pin down its project key") {
		t.Fatalf("RemoveSandbox = %v, want the ambiguous-name refusal", err)
	}
	if handle.DidRmv {
		t.Error("an ambiguous name with an unreadable config must not be removed")
	}
}

// TestHandleLabelsNilConfigYieldsNilLabels pins the config-less shape: a
// sandbox with no config at all reads as label-less, not as a read failure,
// so the name heuristic applies to it.
func TestHandleLabelsNilConfigYieldsNilLabels(t *testing.T) {
	labels, err := handleLabels(&msbtest.MockSandboxHandle{Name_: removeVMName})
	if err != nil {
		t.Fatalf("handleLabels error = %v, want nil", err)
	}
	if labels != nil {
		t.Fatalf("handleLabels labels = %v, want nil", labels)
	}
}

// TestRemoveSandboxRefusesAReplacement pins that a different sandbox under the
// name is reported as a replacement, not judged by its status.
func TestRemoveSandboxRefusesAReplacement(t *testing.T) {
	replaced := &msbSdk.Error{Kind: msbSdk.ErrSandboxReplaced, Message: removeVMName}
	cases := map[string]struct {
		force   bool
		planned msbtest.MockSandboxHandle
		current msbtest.MockSandboxHandle
	}{
		"running replacement under the lock": {
			planned: msbtest.MockSandboxHandle{ID_: "planned", Status_: msb.SandboxStatusStopped},
			current: msbtest.MockSandboxHandle{ID_: "other", Status_: msb.SandboxStatusRunning},
		},
		"replaced by the time of the removal": {
			planned: msbtest.MockSandboxHandle{Status_: msb.SandboxStatusStopped, RemoveErr: replaced},
			current: msbtest.MockSandboxHandle{Status_: msb.SandboxStatusStopped},
		},
		"replaced by the time of the stop": {
			force:   true,
			planned: msbtest.MockSandboxHandle{Status_: msb.SandboxStatusRunning, StopErr: replaced},
			current: msbtest.MockSandboxHandle{Status_: msb.SandboxStatusRunning},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			planned, current := tc.planned, tc.current
			planned.Name_, current.Name_ = removeVMName, removeVMName
			calls := 0
			msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
				GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
					calls++
					if calls == 1 {
						return &planned, nil
					}
					return &current, nil
				},
			})

			err := RemoveSandbox(context.Background(), removeVMName, tc.force, assumeYesUI())
			if err == nil || !strings.Contains(err.Error(), "was replaced by a different sandbox") {
				t.Fatalf("RemoveSandbox = %v, want the replaced-sandbox refusal", err)
			}
			if cause := cmp.Or(planned.StopErr, planned.RemoveErr); cause != nil && !msb.IsReplaced(err) {
				t.Errorf("RemoveSandbox = %v, want the runtime's replaced error kept in the chain", err)
			}
			if planned.DidRmv || current.DidRmv {
				t.Error("a replacement must not be removed")
			}
		})
	}
}

// TestRemoveSandboxTreatsTheLegacyTaskLabelAsATask pins the pre-LabelType task
// marker: removable with force, refused as a task without it.
func TestRemoveSandboxTreatsTheLegacyTaskLabelAsATask(t *testing.T) {
	const name = "labelled-prefill"
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("force=%v", force), func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			handle := &msbtest.MockSandboxHandle{
				Name_:   name,
				Status_: msb.SandboxStatusStopped,
				Cfg:     &msb.SandboxConfig{Labels: map[string]string{naming.LabelTask: "1"}},
			}
			client := &msbtest.MockMsbClient{}
			client.SetGotSandbox(handle)
			msbtest.WithMsbMock(t, client)

			err := RemoveSandbox(context.Background(), name, force, assumeYesUI())
			if force && (err != nil || !handle.DidRmv) {
				t.Fatalf("RemoveSandbox(force) = %v, removed %v; want the task removed", err, handle.DidRmv)
			}
			if !force && (err == nil || !strings.Contains(err.Error(), "is a task sandbox")) {
				t.Fatalf("RemoveSandbox = %v, want the task refusal", err)
			}
		})
	}
}

// minimalRemoveUI implements only confirmation and logging, proving
// RemoveSandbox no longer depends on the full Prompter or UI.
type minimalRemoveUI struct{}

func (minimalRemoveUI) Confirm(string, bool) (bool, error) { return true, nil }
func (minimalRemoveUI) Info(string)                        {}
func (minimalRemoveUI) Infof(string, ...any)               {}
func (minimalRemoveUI) Warn(string)                        {}
func (minimalRemoveUI) Warnf(string, ...any)               {}
func (minimalRemoveUI) Error(string, error)                {}
func (minimalRemoveUI) Errorf(string, ...any)              {}
func (minimalRemoveUI) Verbose(string)                     {}
func (minimalRemoveUI) Verbosef(string, ...any)            {}

func assertAssignable[T any](_ T) {}

func TestRemoveSandboxSignatureStaysNarrow(t *testing.T) {
	assertAssignable[RemoveUI](minimalRemoveUI{})
	assertAssignable[func(context.Context, string, bool, RemoveUI) error](RemoveSandbox)
}
