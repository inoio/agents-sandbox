package vm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/moby/moby/client"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestLifecycleSpinnerIsFinishedOnPreLockResolution pins that resolving a VM
// found before the creation lock finishes its "Checking project VM" spinner,
// stopping it on success and with the error on failure, so a resolution never
// leaves the spinner running behind whatever is printed next. The re-check
// under the lock has no spinner.
func TestLifecycleSpinnerIsFinishedOnPreLockResolution(t *testing.T) {
	cases := []struct {
		name           string
		handle         func() msb.SandboxHandle
		wantErr        bool
		wantStops      int
		wantStopErrors int
	}{
		{
			name: "connect-or-start error",
			handle: func() msb.SandboxHandle {
				return &msbtest.MockSandboxHandle{Name_: "vm", Status_: msb.SandboxStatusPaused}
			},
			wantErr:        true,
			wantStopErrors: 1,
		},
		{
			name: "start success",
			handle: func() msb.SandboxHandle {
				return &msbtest.MockSandboxHandle{
					Name_:   "vm",
					Status_: msb.SandboxStatusStopped,
					StartSb: &msbtest.MockSandbox{Name_: "vm"},
				}
			},
			wantStops: 1,
		},
		{
			name: "connect success",
			handle: func() msb.SandboxHandle {
				return &msbtest.MockSandboxHandle{
					Name_:     "vm",
					Status_:   msb.SandboxStatusRunning,
					ConnectSb: &msbtest.MockSandbox{Name_: "vm"},
				}
			},
			wantStops: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := termiotest.NewTestMock(t)
			client := &msbtest.MockMsbClient{}
			client.SetGotSandbox(tc.handle())
			msbtest.WithMsbMock(t, client)

			_, _, err := lookUpAndEnsureProjectVM(context.Background(), ProjectVMCreation{
				Client:     client,
				Config:     ProjectVMConfig{},
				Image:      image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag"},
				HomeVolume: "vol",
				RepoPath:   "/workspace",
				Key:        testVMKey(),
				RepoSlug:   testVMKey().Slug,
				SkipVM:     false,
				UI:         &ui,
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("EnsureProjectVM error = %v, wantErr %v", err, tc.wantErr)
			}
			if ui.SpinnerStops != tc.wantStops {
				t.Errorf("spinner stops = %d, want %d", ui.SpinnerStops, tc.wantStops)
			}
			if len(ui.SpinnerStopErrors) != tc.wantStopErrors {
				t.Errorf("spinner stop errors = %v, want %d", ui.SpinnerStopErrors, tc.wantStopErrors)
			}
		})
	}
}

// TestProjectVMLockSeamResolution pins the seam contract: a nil
// CreationSeams.ProjectVMLock uses the production default (acquireProjectVMLock),
// while a set field is called with the state.Key mapped to options.ProjectVMKey.
func TestProjectVMLockSeamResolution(t *testing.T) {
	orig := acquireProjectVMLock
	t.Cleanup(func() { acquireProjectVMLock = orig })

	defaultErr := errors.New("production default lock")
	acquireProjectVMLock = func(state.Key) (func(), error) { return nil, defaultErr }
	if _, err := projectVMLock(CreationSeams{})(testVMKey()); !errors.Is(err, defaultErr) {
		t.Errorf("nil seam lock error = %v, want the production default %v", err, defaultErr)
	}

	seamErr := errors.New("injected lock")
	var gotKey options.ProjectVMKey
	seam := func(k options.ProjectVMKey) (func(), error) { gotKey = k; return nil, seamErr }
	if _, err := projectVMLock(CreationSeams{ProjectVMLock: seam})(testVMKey()); !errors.Is(err, seamErr) {
		t.Errorf("set seam lock error = %v, want %v", err, seamErr)
	}
	if wantKey := (options.ProjectVMKey{Slug: "testproj", Agent: "opencode2"}); gotKey != wantKey {
		t.Errorf("seam key = %+v, want %+v", gotKey, wantKey)
	}
}

// relativeStatePaths is a ConfigPaths whose roots are relative, standing in for
// an unresolved state root ($HOME unset, or a mutation-sweep helper returning
// the zero value). The project-VM lock dir derives from UserStateDir, so it is
// relative to the process working directory — exactly what the absolute-path
// guard rejects.
type relativeStatePaths struct{}

func (relativeStatePaths) UserConfigDir() string                { return "cfg" }
func (relativeStatePaths) UserSlugConfigDir(slug string) string { return filepath.Join("cfg", slug) }
func (relativeStatePaths) UserCacheDir() string                 { return "cache" }
func (relativeStatePaths) UserStateDir() string                 { return "state" }
func (relativeStatePaths) UserDataDir() string                  { return "data" }
func (relativeStatePaths) UserHomeDir() (string, error)         { return "home", nil }
func (relativeStatePaths) ProjectConfigDir() string             { return ".agents-sandbox" }
func (relativeStatePaths) ProjectConfigDirAbs() string          { return "" }
func (relativeStatePaths) IgnoredWorktreeConfigDir() string     { return "" }
func (relativeStatePaths) WorkspaceRoot() string                { return "" }

func (relativeStatePaths) ProjectDockerfile() string {
	return filepath.Join(".agents-sandbox", "Dockerfile")
}

// TestAcquireProjectVMLockRejectsARelativeStateRoot pins the VM caller: the
// production creation lock vm.EnsureProjectVM reaches through this default must
// reject a lock dir that did not resolve to an absolute path rather than creating
// the lock file under the process working directory.
func TestAcquireProjectVMLockRejectsARelativeStateRoot(t *testing.T) {
	// Pin the CWD so a write made with the guard removed lands in a temp tree,
	// not the package directory.
	t.Chdir(t.TempDir())
	orig := configpaths.Get
	configpaths.Get = func() configpaths.ConfigPaths { return relativeStatePaths{} }
	t.Cleanup(func() { configpaths.Get = orig })

	release, err := acquireProjectVMLock(testVMKey())
	if err == nil {
		release()
		t.Fatal("acquireProjectVMLock with a relative state root = nil error, want a rejection")
	}
}

// lockRecorder is a project-VM lock seam that records whether it is held and
// whether it was ever acquired.
type lockRecorder struct{ held, acquired bool }

func (l *lockRecorder) acquire(options.ProjectVMKey) (func(), error) {
	l.held = true
	l.acquired = true
	return func() { l.held = false }, nil
}

// missingVMCreation is a request for a project VM that does not exist yet:
// every lookup misses and creating it succeeds.
func missingVMCreation(t *testing.T, client *msbtest.MockMsbClient, ui *termiotest.Mock) ProjectVMCreation {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithNoopDockerMock(t)
	if client.GetSandboxFn == nil {
		client.GetSandboxFn = func(context.Context, string) (msb.SandboxHandle, error) {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "not found"}
		}
	}
	return ProjectVMCreation{
		Client:       client,
		DockerClient: docker.Get(),
		Config:       ProjectVMConfig{},
		Image:        image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag"},
		HomeVolume:   "vol",
		RepoPath:     "/workspace",
		Key:          testVMKey(),
		RepoSlug:     testVMKey().Slug,
		Seams:        CreationSeams{ProjectVMLock: noProjectVMLock, ProjectVMStartLock: noProjectVMLock},
		UI:           ui,
	}
}

// TestEnsureProjectVMCreatesAMissingVM pins the create path: a project VM that
// does not exist is created under the project VM name, labelled with its
// project and image, and reported as created.
func TestEnsureProjectVMCreatesAMissingVM(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	client := &msbtest.MockMsbClient{}
	creation := missingVMCreation(t, client, &ui)
	// The production creation lock, on the mocked state dir.
	creation.Seams.ProjectVMLock = nil

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil {
		t.Fatal("EnsureProjectVM returned no sandbox")
	}
	if boot != VMBootCreated {
		t.Errorf("boot = %v, want VMBootCreated", boot)
	}
	name := ProjectVMName(testVMKey())
	if diff := cmp.Diff([]string{name}, client.CreatedSandboxes); diff != "" {
		t.Fatalf("created sandboxes = %v, want only %q (-want +got):\n%s", client.CreatedSandboxes, name, diff)
	}
	cfg := createdProjectVMConfig(t, client, name)
	if cfg.Labels[naming.LabelProject] == "" || cfg.Labels[naming.LabelImage] == "" {
		t.Errorf("labels = %v, want the project and image labels", cfg.Labels)
	}
	assertInfoCall(t, &ui, "created new project VM")
}

// TestEnsureProjectVMOnVMCreatedRunsUnderLockOnlyOnCreation pins the fresh-VM
// callback: creation and recreation invoke it while the exclusive project lock
// is held and before EnsureProjectVM returns, while connecting to or starting an
// existing VM never invokes it.
func TestEnsureProjectVMOnVMCreatedRunsUnderLockOnlyOnCreation(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		lock := &lockRecorder{}
		client := &msbtest.MockMsbClient{}
		creation := missingVMCreation(t, client, &ui)
		creation.Seams.ProjectVMLock = lock.acquire
		callbackRan := false
		creation.OnVMCreated = func() {
			callbackRan = true
			if !lock.held {
				t.Error("OnVMCreated ran outside the project lock")
			}
		}

		sb, boot, err := EnsureProjectVM(context.Background(), creation)
		if err != nil {
			t.Fatalf("EnsureProjectVM: %v", err)
		}
		if sb == nil || boot != VMBootCreated {
			t.Errorf("EnsureProjectVM = %v, %v, want a created sandbox", sb, boot)
		}
		if !callbackRan {
			t.Error("OnVMCreated did not run before EnsureProjectVM returned")
		}
		if lock.held {
			t.Error("the project lock is still held after EnsureProjectVM returned")
		}
	})

	t.Run("recreate", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		lock := &lockRecorder{}
		held := &msbtest.MockSandboxHandle{
			Name_:   existingVMName,
			Status_: msb.SandboxStatusRunning,
		}
		client := &msbtest.MockMsbClient{}
		creation := missingVMCreation(t, client, &ui)
		creation.Existing = held
		creation.Config.Recreate = true
		creation.Seams.ProjectVMLock = lock.acquire
		callbackRan := false
		creation.OnVMCreated = func() {
			callbackRan = true
			if !lock.held {
				t.Error("OnVMCreated ran outside the recreate lock")
			}
		}

		sb, boot, err := EnsureProjectVM(context.Background(), creation)
		if err != nil {
			t.Fatalf("EnsureProjectVM: %v", err)
		}
		if sb == nil || boot != VMBootCreated {
			t.Errorf("EnsureProjectVM = %v, %v, want a recreated sandbox", sb, boot)
		}
		if !callbackRan {
			t.Error("OnVMCreated did not run before EnsureProjectVM returned")
		}
		if lock.held {
			t.Error("the project lock is still held after EnsureProjectVM returned")
		}
	})

	for _, tc := range []struct {
		name    string
		status  msb.SandboxStatus
		connect bool
	}{
		{name: "connect", status: msb.SandboxStatusRunning, connect: true},
		{name: "start", status: msb.SandboxStatusStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			handle := &msbtest.MockSandboxHandle{
				Name_:   existingVMName,
				Status_: tc.status,
			}
			if tc.connect {
				handle.ConnectSb = &msbtest.MockSandbox{Name_: existingVMName}
			} else {
				handle.StartSb = &msbtest.MockSandbox{Name_: existingVMName}
			}
			client := &msbtest.MockMsbClient{}
			client.SetGotSandbox(handle)
			creation := missingVMCreation(t, client, &ui)
			creation.Existing = handle
			callbackRan := false
			creation.OnVMCreated = func() { callbackRan = true }

			sb, _, err := EnsureProjectVM(context.Background(), creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if sb == nil {
				t.Fatal("EnsureProjectVM returned no sandbox")
			}
			if callbackRan {
				t.Error("OnVMCreated ran for an existing VM connect/start")
			}
		})
	}
}

// TestEnsureProjectVMMarksBootSetupOwedBeforeTransition pins the start-to-setup
// crash window: the host-side boot-setup obligation is written before a
// creation or a start (not before a plain connect), and a failed write aborts
// before the VM is created or started.
func TestEnsureProjectVMMarksBootSetupOwedBeforeTransition(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		client := &msbtest.MockMsbClient{}
		creation := missingVMCreation(t, client, &ui)
		called := 0
		creation.MarkBootSetupOwed = func() error {
			called++
			if len(client.CreatedSandboxes) != 0 {
				t.Error("MarkBootSetupOwed ran after CreateSandbox")
			}
			return nil
		}
		if _, boot, err := EnsureProjectVM(context.Background(), creation); err != nil || boot != VMBootCreated {
			t.Fatalf("EnsureProjectVM = %v, %v; want created", boot, err)
		}
		if called != 1 {
			t.Errorf("MarkBootSetupOwed calls = %d, want 1", called)
		}
	})

	t.Run("start", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		handle := &msbtest.MockSandboxHandle{
			Name_:   existingVMName,
			Status_: msb.SandboxStatusStopped,
			StartSb: &msbtest.MockSandbox{Name_: existingVMName},
		}
		client := &msbtest.MockMsbClient{}
		client.SetGotSandbox(handle)
		creation := missingVMCreation(t, client, &ui)
		creation.Existing = handle
		called := 0
		creation.MarkBootSetupOwed = func() error {
			called++
			return nil
		}
		if _, boot, err := EnsureProjectVM(context.Background(), creation); err != nil || boot != VMBootStarted {
			t.Fatalf("EnsureProjectVM = %v, %v; want started", boot, err)
		}
		if called != 1 {
			t.Errorf("MarkBootSetupOwed calls = %d, want 1", called)
		}
	})

	t.Run("connect does not mark", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		handle := &msbtest.MockSandboxHandle{
			Name_:     existingVMName,
			Status_:   msb.SandboxStatusRunning,
			ConnectSb: &msbtest.MockSandbox{Name_: existingVMName},
		}
		client := &msbtest.MockMsbClient{}
		client.SetGotSandbox(handle)
		creation := missingVMCreation(t, client, &ui)
		creation.Existing = handle
		called := 0
		creation.MarkBootSetupOwed = func() error {
			called++
			return nil
		}
		if _, boot, err := EnsureProjectVM(context.Background(), creation); err != nil || boot != VMBootConnected {
			t.Fatalf("EnsureProjectVM = %v, %v; want connected", boot, err)
		}
		if called != 0 {
			t.Errorf("MarkBootSetupOwed calls = %d, want none for a plain connect", called)
		}
	})

	t.Run("write failure aborts before create", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		client := &msbtest.MockMsbClient{}
		creation := missingVMCreation(t, client, &ui)
		markErr := errors.New("record failed")
		creation.MarkBootSetupOwed = func() error { return markErr }
		if _, _, err := EnsureProjectVM(context.Background(), creation); !errors.Is(err, markErr) {
			t.Fatalf("EnsureProjectVM error = %v, want %v", err, markErr)
		}
		if len(client.CreatedSandboxes) != 0 {
			t.Errorf("created sandboxes = %v, want none after the failed record write", client.CreatedSandboxes)
		}
	})

	t.Run("write failure aborts before start", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		handle := &msbtest.MockSandboxHandle{
			Name_:   existingVMName,
			Status_: msb.SandboxStatusStopped,
			StartSb: &msbtest.MockSandbox{Name_: existingVMName},
		}
		client := &msbtest.MockMsbClient{}
		client.SetGotSandbox(handle)
		creation := missingVMCreation(t, client, &ui)
		creation.Existing = handle
		markErr := errors.New("record failed")
		creation.MarkBootSetupOwed = func() error { return markErr }
		if _, _, err := EnsureProjectVM(context.Background(), creation); !errors.Is(err, markErr) {
			t.Fatalf("EnsureProjectVM error = %v, want %v", err, markErr)
		}
		if len(ui.SpinnerStopErrors) != 1 {
			t.Errorf("spinner stop errors = %v, want the failed start lookup stopped", ui.SpinnerStopErrors)
		}
	})

	t.Run("live status stopped marks despite plan running", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		planned := &msbtest.MockSandboxHandle{
			Name_:   existingVMName,
			ID_:     "vm-live",
			Status_: msb.SandboxStatusRunning,
			ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
				return &msbtest.MockSandbox{Name_: existingVMName}, true, nil
			},
		}
		live := &msbtest.MockSandboxHandle{
			Name_: existingVMName, ID_: "vm-live", Status_: msb.SandboxStatusStopped,
		}
		client := &msbtest.MockMsbClient{}
		client.SetGotSandbox(live)
		creation := missingVMCreation(t, client, &ui)
		creation.Existing = planned
		called := 0
		creation.MarkBootSetupOwed = func() error {
			called++
			return nil
		}
		if _, boot, err := EnsureProjectVM(context.Background(), creation); err != nil || boot != VMBootStarted {
			t.Fatalf("EnsureProjectVM = %v, %v; want started", boot, err)
		}
		if called != 1 {
			t.Errorf("MarkBootSetupOwed calls = %d, want 1 for a live stopped VM", called)
		}
	})

	t.Run("live status running skips mark despite plan stopped", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		planned := &msbtest.MockSandboxHandle{
			Name_:   existingVMName,
			ID_:     "vm-live",
			Status_: msb.SandboxStatusStopped,
			ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
				return &msbtest.MockSandbox{Name_: existingVMName}, false, nil
			},
		}
		live := &msbtest.MockSandboxHandle{
			Name_: existingVMName, ID_: "vm-live", Status_: msb.SandboxStatusRunning,
		}
		client := &msbtest.MockMsbClient{}
		client.SetGotSandbox(live)
		creation := missingVMCreation(t, client, &ui)
		creation.Existing = planned
		called := 0
		creation.MarkBootSetupOwed = func() error {
			called++
			return nil
		}
		if _, boot, err := EnsureProjectVM(context.Background(), creation); err != nil || boot != VMBootConnected {
			t.Fatalf("EnsureProjectVM = %v, %v; want connected", boot, err)
		}
		if called != 0 {
			t.Errorf("MarkBootSetupOwed calls = %d, want none for a live running VM", called)
		}
	})

	t.Run("live status lookup failure aborts before transition", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		lookupErr := errors.New("status lookup failed")
		connectCalled := false
		handle := &msbtest.MockSandboxHandle{
			Name_:   existingVMName,
			Status_: msb.SandboxStatusStopped,
			ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
				connectCalled = true
				return &msbtest.MockSandbox{Name_: existingVMName}, true, nil
			},
		}
		client := &msbtest.MockMsbClient{}
		creation := missingVMCreation(t, client, &ui)
		creation.Existing = handle
		client.SetGetSandboxErr(lookupErr)
		called := 0
		creation.MarkBootSetupOwed = func() error {
			called++
			return nil
		}
		if _, _, err := EnsureProjectVM(context.Background(), creation); !errors.Is(err, lookupErr) {
			t.Fatalf("EnsureProjectVM error = %v, want %v", err, lookupErr)
		}
		if called != 0 || connectCalled {
			t.Errorf("mark calls = %d, connect called = %v; want neither after a failed lookup", called, connectCalled)
		}
	})
}

// TestEnsureProjectVMFailsClosedOnATakenName pins that a sandbox appearing
// under the project VM name after the re-check under the creation lock is
// neither replaced nor attached to: the create fails and names the sandbox.
func TestEnsureProjectVMFailsClosedOnATakenName(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	taken := &msbSdk.Error{Kind: msbSdk.ErrSandboxAlreadyExists, Message: "sandbox already exists"}
	client := &msbtest.MockMsbClient{
		CreateSandboxFn: func(context.Context, string, msb.SandboxSpec) (msb.Sandbox, error) {
			return nil, taken
		},
	}
	creation := missingVMCreation(t, client, &ui)

	sb, _, err := EnsureProjectVM(context.Background(), creation)

	if sb != nil || !msb.IsSandboxAlreadyExists(err) {
		t.Fatalf("EnsureProjectVM = %v, %v; want no sandbox and the already-exists error", sb, err)
	}
	name := ProjectVMName(testVMKey())
	if want := "project VM " + strconv.Quote(name) + " appeared"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v, want it to contain %q", err, want)
	}
}

// TestEnsureProjectVMRecreatesTheHeldVM pins a recreate: under the creation
// lock, the VM the decision was read from is destroyed (never re-looked-up by
// name) and a replacement is created under the current, prefix-free project VM
// name. A VM that is already gone is still recreated; one replaced by another
// sandbox, or one that cannot be destroyed, aborts the recreate.
func TestEnsureProjectVMRecreatesTheHeldVM(t *testing.T) {
	destroyFailed := errors.New("destroy failed")
	cases := []struct {
		name        string
		destroyErr  error
		wantVerbose string
		wantErr     func(error) bool
	}{
		{
			name:        "destroyed VM is replaced",
			wantVerbose: "replaced project VM " + existingVMName + "; recreating from new config",
		},
		{
			name:        "already gone VM is recreated",
			destroyErr:  &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "gone"},
			wantVerbose: "project VM " + existingVMName + " was already gone; recreating from new config",
		},
		{
			name:       "VM replaced by another sandbox fails closed",
			destroyErr: &msbSdk.Error{Kind: msbSdk.ErrSandboxReplaced, Message: "replaced"},
			wantErr:    msb.IsReplaced,
		},
		{
			name:       "destroy failure aborts the recreate",
			destroyErr: destroyFailed,
			wantErr:    func(err error) bool { return errors.Is(err, destroyFailed) },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			lock := &lockRecorder{}
			destroyAttempted := false
			// The held VM carries the legacy name, which the recreate retires.
			held := &msbtest.MockSandboxHandle{
				Name_:   existingVMName,
				Status_: msb.SandboxStatusRunning,
				DestroyFn: func(context.Context) error {
					if !lock.held {
						t.Error("destroyed the VM outside the creation lock")
					}
					destroyAttempted = true
					return tc.destroyErr
				},
			}
			lookups := 0
			client := &msbtest.MockMsbClient{
				GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
					lookups++
					return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "not found"}
				},
				CreateSandboxFn: func(_ context.Context, name string, _ msb.SandboxSpec) (msb.Sandbox, error) {
					if !lock.held {
						t.Error("created the replacement outside the creation lock")
					}
					return &msbtest.MockSandbox{Name_: name}, nil
				},
			}
			creation := missingVMCreation(t, client, &ui)
			creation.Existing = held
			creation.Config.Recreate = true
			creation.Seams.ProjectVMLock = lock.acquire

			sb, boot, err := EnsureProjectVM(context.Background(), creation)

			if !destroyAttempted {
				t.Fatal("recreate did not destroy the held VM")
			}
			if held.DidStop {
				t.Error("recreate stopped the VM separately; Destroy replaces the Stop")
			}
			if tc.wantErr != nil {
				if err == nil || !tc.wantErr(err) {
					t.Fatalf("error = %v, want the destroy failure", err)
				}
				if len(client.CreatedSandboxes) != 0 || lookups != 0 {
					t.Errorf("created %v after %d lookups, want neither after a failed destroy",
						client.CreatedSandboxes, lookups)
				}
				return
			}
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if sb == nil || boot != VMBootCreated {
				t.Errorf("result = %v, %v, want a created sandbox", sb, boot)
			}
			name := ProjectVMName(testVMKey())
			if diff := cmp.Diff([]string{name}, client.CreatedSandboxes); diff != "" {
				t.Errorf("created sandboxes = %v, want only %q (-want +got):\n%s", client.CreatedSandboxes, name, diff)
			}
			if !verboseContains(ui.VerboseCalls, tc.wantVerbose) {
				t.Errorf("verbose output = %v, want %q", ui.VerboseCalls, tc.wantVerbose)
			}
		})
	}
}

// TestEnsureProjectVMRejectsInvalidNetworkBeforeDestroy pins that an invalid
// network policy aborts a recreate before the held VM is destroyed: a bad --dns
// value must not cost the running sandbox.
func TestEnsureProjectVMRejectsInvalidNetworkBeforeDestroy(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	held := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		Status_: msb.SandboxStatusRunning,
	}
	client := &msbtest.MockMsbClient{}
	creation := missingVMCreation(t, client, &ui)
	creation.Existing = held
	creation.Config.Recreate = true
	creation.Config.Network = network.Policy{DNSServers: []string{"garbage"}}

	sb, _, err := EnsureProjectVM(context.Background(), creation)

	if err == nil || !strings.Contains(err.Error(), "network config") || errors.Unwrap(err) == nil {
		t.Fatalf(
			"EnsureProjectVM error = %v, want a network config rejection that wraps its cause",
			err,
		)
	}
	if sb != nil {
		t.Errorf("EnsureProjectVM returned %v, want no sandbox", sb)
	}
	if held.DidDestroy() || held.DidStop {
		t.Errorf(
			"held VM was torn down (destroyed=%v stopped=%v), want it left running",
			held.DidDestroy(),
			held.DidStop,
		)
	}
	if len(client.CreatedSandboxes) != 0 {
		t.Errorf("created %v, want no replacement after a rejected policy", client.CreatedSandboxes)
	}
}

// TestEnsureProjectVMRejectsOffWithSecretsBeforeDestroy pins that the
// unexpressible `intercept-tls: off` + secret combination aborts a recreate
// before the held VM is destroyed: the runtime re-enables interception to
// substitute secret placeholders, so the combination must cost nothing.
func TestEnsureProjectVMRejectsOffWithSecretsBeforeDestroy(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	held := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		Status_: msb.SandboxStatusRunning,
	}
	client := &msbtest.MockMsbClient{}
	creation := missingVMCreation(t, client, &ui)
	creation.Existing = held
	creation.Config.Recreate = true
	creation.Config.Network = network.Policy{
		Profiles:     []network.Profile{network.ProfileNone},
		InterceptTLS: network.InterceptOff,
	}
	creation.Env = envsecret.EnvSecrets{Secrets: []msb.SecretEntry{{EnvVar: "TOKEN", Value: "v"}}}

	sb, _, err := EnsureProjectVM(context.Background(), creation)

	if !errors.Is(err, network.ErrInterceptOffWithSecrets) {
		t.Fatalf("EnsureProjectVM error = %v, want ErrInterceptOffWithSecrets", err)
	}
	if sb != nil {
		t.Errorf("EnsureProjectVM returned %v, want no sandbox", sb)
	}
	if held.DidDestroy() || held.DidStop {
		t.Errorf(
			"held VM was torn down (destroyed=%v stopped=%v), want it left running",
			held.DidDestroy(),
			held.DidStop,
		)
	}
	if len(client.CreatedSandboxes) != 0 {
		t.Errorf("created %v, want no replacement after a rejected policy", client.CreatedSandboxes)
	}
}

// TestEnsureProjectVMAllowsOffWithoutSecrets pins that the pre-touch rejection
// is specific to a configured secret: `intercept-tls: off` with no secret
// reaches the create path instead of being refused for a combination the runtime
// can honour.
func TestEnsureProjectVMAllowsOffWithoutSecrets(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	client := &msbtest.MockMsbClient{}
	creation := missingVMCreation(t, client, &ui)
	creation.Seams.ProjectVMLock = nil
	creation.Config.Network = network.Policy{
		Profiles:     []network.Profile{network.ProfileNone},
		InterceptTLS: network.InterceptOff,
	}

	sb, _, err := EnsureProjectVM(context.Background(), creation)

	if errors.Is(err, network.ErrInterceptOffWithSecrets) {
		t.Fatalf("EnsureProjectVM rejected off without secrets: %v", err)
	}
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil {
		t.Fatal("EnsureProjectVM returned no sandbox")
	}
}

// TestEnsureProjectVMFailsBeforeCreatingAVM pins that every step before a
// missing VM is created keeps its cause, and that a failure creates nothing.
func TestEnsureProjectVMFailsBeforeCreatingAVM(t *testing.T) {
	cases := []struct {
		name string
		// arrange makes the step under test fail with cause.
		arrange  func(t *testing.T, client *msbtest.MockMsbClient, creation *ProjectVMCreation, cause error)
		wantText string
		// wantNoCreate is false where the failure is the create itself.
		wantNoCreate bool
	}{
		{
			name: "creation lock cannot be acquired",
			arrange: func(_ *testing.T, _ *msbtest.MockMsbClient, creation *ProjectVMCreation, cause error) {
				creation.Seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) { return nil, cause }
			},
			wantText:     "acquire project flock",
			wantNoCreate: true,
		},
		{
			name: "microsandbox runtime cannot be installed",
			arrange: func(_ *testing.T, client *msbtest.MockMsbClient, _ *ProjectVMCreation, cause error) {
				client.EnsureInstalledFn = func(context.Context) error { return cause }
			},
			wantText:     "microsandbox runtime",
			wantNoCreate: true,
		},
		{
			name: "re-check under the lock fails",
			arrange: func(_ *testing.T, client *msbtest.MockMsbClient, _ *ProjectVMCreation, cause error) {
				client.GetSandboxFn = func(context.Context, string) (msb.SandboxHandle, error) { return nil, cause }
			},
			wantText:     "re-check sandbox",
			wantNoCreate: true,
		},
		{
			name: "image cannot be loaded into microsandbox",
			arrange: func(t *testing.T, msbClient *msbtest.MockMsbClient, creation *ProjectVMCreation, cause error) {
				msbClient.ImageGetFn = func(context.Context, string) error { return errors.New("not cached") }
				dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
					ImageSaveFn: func(context.Context, []string, ...client.ImageSaveOption) (client.ImageSaveResult, error) {
						return nil, cause
					},
				})
				creation.DockerClient = docker.Get()
			},
			wantNoCreate: true,
		},
		{
			name: "VM cannot be created",
			arrange: func(_ *testing.T, client *msbtest.MockMsbClient, _ *ProjectVMCreation, cause error) {
				client.CreateSandboxErr = cause
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			msbClient := &msbtest.MockMsbClient{}
			creation := missingVMCreation(t, msbClient, &ui)
			cause := errors.New("step failed")
			tc.arrange(t, msbClient, &creation, cause)

			_, _, err := EnsureProjectVM(context.Background(), creation)
			if !errors.Is(err, cause) || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("error = %v, want %q wrapping %v", err, tc.wantText, cause)
			}
			if tc.wantNoCreate && len(msbClient.CreatedSandboxes) != 0 {
				t.Errorf("created sandboxes = %v, want none", msbClient.CreatedSandboxes)
			}
		})
	}
}

// TestEnsureProjectVMSkipsTheLifecycleWithoutAVM pins that a run without a VM
// (--dry-run-vm) touches no VM and reports a connected boot.
func TestEnsureProjectVMSkipsTheLifecycleWithoutAVM(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	client := &msbtest.MockMsbClient{}
	sb, boot, err := lookUpAndEnsureProjectVM(context.Background(), ProjectVMCreation{
		Client:     client,
		Config:     ProjectVMConfig{},
		Image:      image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag"},
		HomeVolume: "vol",
		RepoPath:   "/workspace",
		Key:        testVMKey(),
		RepoSlug:   testVMKey().Slug,
		SkipVM:     true,
		UI:         &ui,
	})
	if err != nil {
		t.Fatalf("EnsureProjectVM dry-run: %v", err)
	}
	if sb != nil {
		t.Error("expected nil sandbox for dry-run-vm")
	}
	if boot != VMBootConnected {
		t.Errorf("expected VMBootConnected for dry-run, got %v", boot)
	}
	if !verboseContains(ui.VerboseCalls, "dry-run: VM lifecycle skipped") {
		t.Errorf("verbose output = %v, want the dry-run skip note", ui.VerboseCalls)
	}
	if len(client.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none without a VM", client.CreatedSandboxes)
	}
}

// existingVMName is the name a found VM carries in the existing-VM tests.
const existingVMName = "agents-sandbox-vm-test"

// recordingReconcileHandle records when reconcile reads the persisted config,
// so a test can assert the startup keeper starts before reconciliation.
type recordingReconcileHandle struct {
	*msbtest.MockSandboxHandle

	events *[]string
}

func (h *recordingReconcileHandle) Config() (*msb.SandboxConfig, error) {
	*h.events = append(*h.events, "config")
	return h.MockSandboxHandle.Config()
}

// TestResolveExistingVMHoldsVMAliveThroughReconcileAndStops pins the startup
// keeper's span in ensure-vm: it starts as soon as connect-or-start resolves
// the VM, before resource reconciliation, and stops before ensure-vm returns.
func TestResolveExistingVMHoldsVMAliveThroughReconcileAndStops(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	var events []string
	want := &msbtest.MockSandbox{Name_: existingVMName}
	handle := &recordingReconcileHandle{
		MockSandboxHandle: &msbtest.MockSandboxHandle{
			Name_:   existingVMName,
			Status_: msb.SandboxStatusRunning,
			ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
				events = append(events, "connect")
				return want, false, nil
			},
			Cfg:                         &msb.SandboxConfig{CPUs: 2, MaxCPUs: 8},
			ModifyWithResizeTrackingErr: errors.New("modify failed"),
		},
		events: &events,
	}
	var gotIdleTimeout time.Duration
	orig := startKeepAlive
	startKeepAlive = func(_ context.Context, sb msb.SandboxActivity, idleTimeout time.Duration) (func() error, error) {
		if sb != want {
			t.Errorf("keepalive started for %v, want the connected VM %v", sb, want)
		}
		gotIdleTimeout = idleTimeout
		events = append(events, "keepalive-start")
		return func() error {
			events = append(events, "keepalive-stop")
			return nil
		}, nil
	}
	t.Cleanup(func() { startKeepAlive = orig })

	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	creation := missingVMCreation(t, client, &ui)
	creation.Existing = handle
	creation.Config.CPUs = 4
	creation.Config.IdleTimeout = 7 * time.Second

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != want || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the connected VM", sb, boot)
	}
	if gotIdleTimeout != 7*time.Second {
		t.Errorf("keepalive idle timeout = %v, want 7s", gotIdleTimeout)
	}
	wantEvents := []string{"connect", "keepalive-start", "config", "keepalive-stop"}
	if diff := cmp.Diff(wantEvents, events); diff != "" {
		t.Errorf("events = %v, want %v (-want +got):\n%s", events, wantEvents, diff)
	}
}

// TestResolveExistingVMLogsKeepAliveStopError pins that a keeper stop failure
// after reconcile is reported at Verbose without failing ensure-vm.
func TestResolveExistingVMLogsKeepAliveStopError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	stopBoom := errors.New("later touch boom")
	want := &msbtest.MockSandbox{Name_: existingVMName}
	handle := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		Status_: msb.SandboxStatusRunning,
		ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
			return want, false, nil
		},
	}
	orig := startKeepAlive
	startKeepAlive = func(context.Context, msb.SandboxActivity, time.Duration) (func() error, error) {
		return func() error {
			return stopBoom
		}, nil
	}
	t.Cleanup(func() { startKeepAlive = orig })

	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	creation := missingVMCreation(t, client, &ui)
	creation.Existing = handle

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != want || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the connected VM", sb, boot)
	}
	wantLog := "vm keepalive touch failed: " + stopBoom.Error()
	if !verboseContains(ui.VerboseCalls, wantLog) {
		t.Errorf("verbose output = %v, want a line containing %q", ui.VerboseCalls, wantLog)
	}
}

// TestResolveExistingVMRetriesConnectOrStartWhenInitialTouchFails pins the
// connect-to-hold race recovery: if the VM stops after connect-or-start
// succeeds but before the keeper's first touch runs, a second connect-or-start
// boots it and the run reports VMBootStarted instead of continuing on a VM that
// expired.
func TestResolveExistingVMRetriesConnectOrStartWhenInitialTouchFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	first := &msbtest.MockSandbox{Name_: existingVMName}
	second := &msbtest.MockSandbox{Name_: existingVMName}
	connectCalls := 0
	handle := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		Status_: msb.SandboxStatusRunning,
		ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
			connectCalls++
			if connectCalls == 1 {
				return first, false, nil
			}
			return second, true, nil
		},
	}
	keepAliveCalls := 0
	stopCalls := 0
	orig := startKeepAlive
	startKeepAlive = func(_ context.Context, sb msb.SandboxActivity, _ time.Duration) (func() error, error) {
		keepAliveCalls++
		if keepAliveCalls == 1 {
			if sb != first {
				t.Errorf("first keepalive VM = %v, want %v", sb, first)
			}
			return nil, errors.New("sandbox has no agent endpoint (is it running?)")
		}
		if sb != second {
			t.Errorf("second keepalive VM = %v, want %v", sb, second)
		}
		return func() error {
			stopCalls++
			return nil
		}, nil
	}
	t.Cleanup(func() { startKeepAlive = orig })

	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	creation := missingVMCreation(t, client, &ui)
	creation.Existing = handle

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != second || boot != VMBootStarted {
		t.Errorf("EnsureProjectVM = %v, %v; want the started VM", sb, boot)
	}
	if connectCalls != 2 {
		t.Errorf("ConnectOrStart calls = %d, want 2", connectCalls)
	}
	if keepAliveCalls != 2 {
		t.Errorf("keepalive starts = %d, want 2", keepAliveCalls)
	}
	if stopCalls != 1 {
		t.Errorf("keepalive stops = %d, want 1 for the keeper that started", stopCalls)
	}
}

// TestResolveExistingVMReportsAKeepAliveFailureAfterAStartedVM pins that a
// keeper whose first touch fails on a VM this run just booted fails the ensure
// with the keepalive cause instead of continuing without a held VM.
func TestResolveExistingVMReportsAKeepAliveFailureAfterAStartedVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	boom := errors.New("first touch boom")
	handle := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		Status_: msb.SandboxStatusStopped,
		ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
			return &msbtest.MockSandbox{Name_: existingVMName}, true, nil
		},
	}
	keepAliveCalls := 0
	orig := startKeepAlive
	startKeepAlive = func(context.Context, msb.SandboxActivity, time.Duration) (func() error, error) {
		keepAliveCalls++
		return nil, boom
	}
	t.Cleanup(func() { startKeepAlive = orig })

	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	creation := missingVMCreation(t, client, &ui)
	creation.Existing = handle

	sb, _, err := EnsureProjectVM(context.Background(), creation)
	if !errors.Is(err, boom) || sb != nil {
		t.Fatalf("EnsureProjectVM = %v, %v; want the keepalive failure and no sandbox", sb, err)
	}
	if keepAliveCalls != 1 {
		t.Errorf("keepalive starts = %d, want no retry after a started VM", keepAliveCalls)
	}
	if !strings.Contains(err.Error(), "hold project VM") {
		t.Errorf("error = %v, want it to name the hold failure", err)
	}
	if len(ui.SpinnerStopErrors) != 1 || !errors.Is(ui.SpinnerStopErrors[0], boom) ||
		!strings.Contains(ui.SpinnerStopErrors[0].Error(), "hold project VM") {
		t.Errorf("spinner stop errors = %v, want the wrapped hold failure", ui.SpinnerStopErrors)
	}
}

// TestResolveExistingVMReportsRepeatedInitialTouchFailure pins the bounded
// retry: a connected VM whose first touch keeps failing retries once, then
// returns the keepalive error without returning a sandbox.
func TestResolveExistingVMReportsRepeatedInitialTouchFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	boom := errors.New("still no agent endpoint")
	connectCalls := 0
	handle := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		Status_: msb.SandboxStatusRunning,
		ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
			connectCalls++
			return &msbtest.MockSandbox{Name_: existingVMName}, false, nil
		},
	}
	keepAliveCalls := 0
	orig := startKeepAlive
	startKeepAlive = func(context.Context, msb.SandboxActivity, time.Duration) (func() error, error) {
		keepAliveCalls++
		return nil, boom
	}
	t.Cleanup(func() { startKeepAlive = orig })

	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	creation := missingVMCreation(t, client, &ui)
	creation.Existing = handle

	sb, _, err := EnsureProjectVM(context.Background(), creation)
	if !errors.Is(err, boom) || sb != nil {
		t.Fatalf("EnsureProjectVM = %v, %v; want the keepalive failure and no sandbox", sb, err)
	}
	if connectCalls != 2 || keepAliveCalls != 2 {
		t.Errorf("ConnectOrStart calls = %d, keepalive starts = %d; want 2 each", connectCalls, keepAliveCalls)
	}
}

// TestResolveExistingVMDoesNotRetryKeepAliveWhenContextCanceled pins that a
// canceled run does not retry connect-or-start after its initial touch fails:
// the VM is not held, so a canceled context returns the hold error immediately.
func TestResolveExistingVMDoesNotRetryKeepAliveWhenContextCanceled(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	boom := errors.New("first touch boom")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	connectCalls := 0
	handle := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		Status_: msb.SandboxStatusRunning,
		ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
			connectCalls++
			cancel()
			return &msbtest.MockSandbox{Name_: existingVMName}, false, nil
		},
	}
	keepAliveCalls := 0
	orig := startKeepAlive
	startKeepAlive = func(context.Context, msb.SandboxActivity, time.Duration) (func() error, error) {
		keepAliveCalls++
		return nil, boom
	}
	t.Cleanup(func() { startKeepAlive = orig })

	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(handle)
	creation := missingVMCreation(t, client, &ui)
	creation.Existing = handle

	sb, _, err := EnsureProjectVM(ctx, creation)
	if sb != nil || !errors.Is(err, boom) || !strings.Contains(err.Error(), "hold project VM") {
		t.Fatalf("EnsureProjectVM = %v, %v; want no sandbox and the wrapped hold error", sb, err)
	}
	if connectCalls != 1 || keepAliveCalls != 1 {
		t.Errorf(
			"ConnectOrStart calls = %d, keepalive starts = %d; want 1 each after context cancellation",
			connectCalls,
			keepAliveCalls,
		)
	}
	if len(ui.SpinnerStopErrors) != 1 || !errors.Is(ui.SpinnerStopErrors[0], boom) {
		t.Errorf("spinner stop errors = %v, want the wrapped hold failure", ui.SpinnerStopErrors)
	}
}

func runningVM(sb msb.Sandbox) *msbtest.MockSandboxHandle {
	return &msbtest.MockSandboxHandle{Name_: existingVMName, Status_: msb.SandboxStatusRunning, ConnectSb: sb}
}

func stoppedVM(sb msb.Sandbox) *msbtest.MockSandboxHandle {
	return &msbtest.MockSandboxHandle{Name_: existingVMName, Status_: msb.SandboxStatusStopped, StartSb: sb}
}

// withFailingReconcile makes reconciling the VM's resources fail.
func withFailingReconcile(h *msbtest.MockSandboxHandle) *msbtest.MockSandboxHandle {
	h.Cfg = &msb.SandboxConfig{CPUs: 2, MaxCPUs: 8}
	h.ModifyWithResizeTrackingErr = errors.New("modify failed")
	return h
}

func noProjectVMLock(options.ProjectVMKey) (func(), error) { return func() {}, nil }

// TestEnsureProjectVMResolvesAnExistingVM pins what EnsureProjectVM makes of a
// VM it finds: the runtime's connect-or-start connects or boots it, and the
// boot is reported as started only when this run booted it, so a VM another
// caller booted counts as connected. A failed connect-or-start is reported with
// its cause and a failed resource reconcile only warns. Each case runs for a VM
// found before the creation lock and for one another invocation created while
// this one waited for the lock.
func TestEnsureProjectVMResolvesAnExistingVM(t *testing.T) {
	type outcome int
	const (
		resolved outcome = iota
		failsWithCause
		failsReplaced
	)
	replaced := &msbSdk.Error{Kind: msbSdk.ErrSandboxReplaced, Message: "replaced"}
	cases := []struct {
		name string
		// vm returns the VM as found; sb is the sandbox a resolution returns,
		// cause the error a failure must wrap.
		vm       func(sb msb.Sandbox, cause error) msb.SandboxHandle
		outcome  outcome
		wantBoot VMBoot
		wantInfo string
		wantWarn bool
	}{
		{
			name:     "running VM is connected",
			vm:       func(sb msb.Sandbox, _ error) msb.SandboxHandle { return runningVM(sb) },
			wantBoot: VMBootConnected,
			wantInfo: "connected to existing project VM",
		},
		{
			name:     "stopped VM is started",
			vm:       func(sb msb.Sandbox, _ error) msb.SandboxHandle { return stoppedVM(sb) },
			wantBoot: VMBootStarted,
			wantInfo: "started existing project VM",
		},
		{
			name: "VM another caller booted is connected",
			vm: func(sb msb.Sandbox, _ error) msb.SandboxHandle {
				return &msbtest.MockSandboxHandle{
					Name_:   existingVMName,
					Status_: msb.SandboxStatusStopped,
					ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
						return sb, false, nil
					},
				}
			},
			wantBoot: VMBootConnected,
			wantInfo: "connected to existing project VM",
		},
		{
			name:     "connected VM whose reconcile fails is kept",
			vm:       func(sb msb.Sandbox, _ error) msb.SandboxHandle { return withFailingReconcile(runningVM(sb)) },
			wantBoot: VMBootConnected,
			wantInfo: "connected to existing project VM",
			wantWarn: true,
		},
		{
			name:     "started VM whose reconcile fails is kept",
			vm:       func(sb msb.Sandbox, _ error) msb.SandboxHandle { return withFailingReconcile(stoppedVM(sb)) },
			wantBoot: VMBootStarted,
			wantInfo: "started existing project VM",
			wantWarn: true,
		},
		{
			name: "connect-or-start failure is reported",
			vm: func(_ msb.Sandbox, cause error) msb.SandboxHandle {
				return &msbtest.MockSandboxHandle{
					Name_:    existingVMName,
					Status_:  msb.SandboxStatusStopped,
					StartErr: cause,
				}
			},
			outcome: failsWithCause,
		},
		{
			name: "replaced VM fails closed",
			vm: func(msb.Sandbox, error) msb.SandboxHandle {
				return &msbtest.MockSandboxHandle{
					Name_:   existingVMName,
					Status_: msb.SandboxStatusRunning,
					ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
						return nil, false, replaced
					},
				}
			},
			outcome: failsReplaced,
		},
	}

	paths := []struct {
		name string
		// arrange hands EnsureProjectVM the VM: as the handle found before
		// the lock, or through the lookup that runs again under the lock.
		arrange func(client *msbtest.MockMsbClient, creation *ProjectVMCreation, vm msb.SandboxHandle)
	}{
		{
			"found before the lock",
			func(client *msbtest.MockMsbClient, creation *ProjectVMCreation, vm msb.SandboxHandle) {
				creation.Existing = vm
				client.SetGotSandbox(vm)
			},
		},
		{
			"created while waiting for the lock",
			func(client *msbtest.MockMsbClient, _ *ProjectVMCreation, vm msb.SandboxHandle) {
				client.SetGotSandbox(vm)
			},
		},
	}

	for _, path := range paths {
		for _, tc := range cases {
			t.Run(path.name+"/"+tc.name, func(t *testing.T) {
				ui := termiotest.NewTestMock(t)
				client := &msbtest.MockMsbClient{}
				creation := ProjectVMCreation{
					Client:       client,
					DockerClient: docker.Get(),
					// CPUs differs from the VM's recorded config, so a resolution
					// reconciles the resources.
					Config:     ProjectVMConfig{CPUs: 4},
					Image:      image.ImageInfo{DockerTag: "img:tag", Ref: "img:tag"},
					HomeVolume: "vol",
					RepoPath:   "/workspace",
					Key:        testVMKey(),
					RepoSlug:   testVMKey().Slug,
					Seams:      CreationSeams{ProjectVMLock: noProjectVMLock, ProjectVMStartLock: noProjectVMLock},
					UI:         &ui,
				}
				want := &msbtest.MockSandbox{Name_: existingVMName}
				cause := errors.New("lifecycle failed")
				path.arrange(client, &creation, tc.vm(want, cause))

				sb, boot, err := EnsureProjectVM(context.Background(), creation)

				switch tc.outcome {
				case resolved:
					if err != nil {
						t.Fatalf("EnsureProjectVM: %v", err)
					}
					if sb != want {
						t.Errorf("sandbox = %v, want the VM's sandbox %v", sb, want)
					}
					if boot != tc.wantBoot {
						t.Errorf("boot = %v, want %v", boot, tc.wantBoot)
					}
				case failsWithCause:
					if !errors.Is(err, cause) {
						t.Fatalf("error = %v, want it to wrap %v", err, cause)
					}
				case failsReplaced:
					if !msb.IsReplaced(err) || sb != nil {
						t.Fatalf("EnsureProjectVM = %v, %v; want a replaced error and no sandbox", sb, err)
					}
				}
				if len(client.CreatedSandboxes) != 0 {
					t.Errorf("created sandboxes %v, want none for an existing VM", client.CreatedSandboxes)
				}
				if tc.wantInfo != "" {
					// The VM is named as found before the lock, and by the project
					// VM name the re-check looked up after it.
					name := ProjectVMName(testVMKey())
					if creation.Existing != nil {
						name = existingVMName
					}
					assertInfoCall(t, &ui, tc.wantInfo+": "+name)
				}
				if gotWarn := len(ui.WarnCalls) > 0; gotWarn != tc.wantWarn {
					t.Errorf("warnings = %v, want a reconcile warning: %v", ui.WarnCalls, tc.wantWarn)
				}
				if tc.wantWarn &&
					!strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not reconcile VM resources") {
					t.Errorf("warnings = %v, want the reconcile warning", ui.WarnCalls)
				}
			})
		}
	}
}

// newVMCreation is a create request for the project VM with opts; the runner
// image is cached in microsandbox.
func newVMCreation(
	t *testing.T,
	client *msbtest.MockMsbClient,
	ui *termiotest.Mock,
	opts ProjectVMConfig,
) ProjectVMCreation {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithNoopDockerMock(t)
	return ProjectVMCreation{
		Client:       client,
		DockerClient: docker.Get(),
		Config:       opts,
		Image: image.ImageInfo{
			DockerTag: "agents-sandbox/runner-test:latest",
			Ref:       "agents-sandbox/runner-test:latest",
		},
		HomeVolume: "test-home-vol",
		RepoPath:   t.TempDir(),
		Key:        testVMKey(),
		RepoSlug:   testVMKey().Slug,
		Env:        envsecret.EnvSecrets{},
		UI:         ui,
	}
}

// TestCreateProjectVMConfiguresTheVM pins the config a project VM is created
// with: the host's CPUs unless a count is configured, the default idle timeout
// unless one is configured, an unlimited lifetime unless a max lifetime is
// configured, a managed root disk only for a disk size, a deny-by-default
// network unless a profile opens it, and published ports only for serve-only
// mode's planned host port and the user's port mappings.
func TestCreateProjectVMConfiguresTheVM(t *testing.T) {
	cases := []struct {
		name  string
		opts  ProjectVMConfig
		check func(t *testing.T, spec msb.SandboxSpec)
	}{
		{
			name: "defaults",
			opts: ProjectVMConfig{Memory: "1G"},
			check: func(t *testing.T, spec msb.SandboxSpec) {
				hostCPUs := hostfigures.NumCPUs() //testenv:allow the package TestMain pins the host figures
				if spec.CPUs != hostCPUs || spec.MaxCPUs != hostCPUs {
					t.Errorf("CPUs/MaxCPUs = %d/%d, want the pinned %d", spec.CPUs, spec.MaxCPUs, hostCPUs)
				}
				if spec.IdleTimeout != options.DefaultVMIdleTimeout {
					t.Errorf("IdleTimeout = %v, want the default %v", spec.IdleTimeout, options.DefaultVMIdleTimeout)
				}
				if spec.MaxDuration != 0 {
					t.Errorf("MaxDuration = %v, want unlimited when unset", spec.MaxDuration)
				}
				if spec.NestedVirt {
					t.Error("NestedVirt = true for a default run, want false")
				}
				if spec.RootDiskMiB != 0 {
					t.Errorf("RootDiskMiB = %d, want none without a disk size", spec.RootDiskMiB)
				}
				if diff := cmp.Diff(
					[]msb.NetworkProfile{msb.NetworkProfilePublic},
					spec.Network.Profiles,
					cmpopts.EquateEmpty(),
				); diff != "" {
					t.Errorf(
						"network profiles = %v, want the default public profile (-want +got):\n%s",
						spec.Network.Profiles,
						diff,
					)
				}
				if len(spec.Ports) != 0 {
					t.Errorf("ports = %v, want none outside serve-only mode", spec.Ports)
				}
			},
		},
		{
			name: "configured CPUs",
			opts: ProjectVMConfig{Memory: "1G", CPUs: 1},
			check: func(t *testing.T, spec msb.SandboxSpec) {
				hostCPUs := hostfigures.NumCPUs() //testenv:allow the package TestMain pins the host figures
				if spec.CPUs != 1 || spec.MaxCPUs != hostCPUs {
					t.Errorf("CPUs/MaxCPUs = %d/%d, want 1/%d", spec.CPUs, spec.MaxCPUs, hostCPUs)
				}
			},
		},
		{
			name: "configured idle timeout",
			opts: ProjectVMConfig{Memory: "1G", IdleTimeout: 45 * time.Second},
			check: func(t *testing.T, spec msb.SandboxSpec) {
				if spec.IdleTimeout != 45*time.Second {
					t.Errorf("IdleTimeout = %v, want 45s", spec.IdleTimeout)
				}
			},
		},
		{
			name: "configured max lifetime",
			opts: ProjectVMConfig{Memory: "1G", MaxLifetime: 2 * time.Hour},
			check: func(t *testing.T, spec msb.SandboxSpec) {
				if spec.MaxDuration != 2*time.Hour {
					t.Errorf("MaxDuration = %v, want 2h", spec.MaxDuration)
				}
			},
		},
		{
			name: "configured nested virt",
			opts: ProjectVMConfig{Memory: "1G", NestedVirt: true},
			check: func(t *testing.T, spec msb.SandboxSpec) {
				if !spec.NestedVirt {
					t.Error("NestedVirt = false, want true")
				}
			},
		},
		{
			name: "memory above the boot maximum is clamped to it",
			opts: ProjectVMConfig{Memory: fmt.Sprintf("%dM", BootMaxMemoryMiB()+1024)},
			check: func(t *testing.T, spec msb.SandboxSpec) {
				if spec.MemoryMiB != BootMaxMemoryMiB() || spec.MaxMemoryMiB != BootMaxMemoryMiB() {
					t.Errorf("memory = %d MiB, max = %d MiB; want both at the boot maximum %d MiB",
						spec.MemoryMiB, spec.MaxMemoryMiB, BootMaxMemoryMiB())
				}
			},
		},
		{
			name: "disk size",
			opts: ProjectVMConfig{Memory: "1G", DiskSize: "16G"},
			check: func(t *testing.T, spec msb.SandboxSpec) {
				if spec.RootDiskMiB != 16*1024 {
					t.Errorf("RootDiskMiB = %d, want a managed 16 GiB disk", spec.RootDiskMiB)
				}
			},
		},
		{
			name: "public network",
			opts: ProjectVMConfig{
				Memory:  "1G",
				Network: network.Policy{Profiles: []network.Profile{network.ProfilePublic}},
			},
			check: func(t *testing.T, spec msb.SandboxSpec) {
				if !slices.Contains(spec.Network.Profiles, msb.NetworkProfilePublic) {
					t.Errorf("network profiles = %v, want the public profile", spec.Network.Profiles)
				}
			},
		},
		{
			name: "serve-only on the planned host port",
			opts: ProjectVMConfig{Memory: "1G", ServeOnly: true, ServeHostPort: ports.ServeOnlyBasePort + 17},
			check: func(t *testing.T, spec msb.SandboxSpec) {
				want := ports.ServeOnlyBindings(ports.ServeOnlyBasePort + 17)
				if diff := cmp.Diff(want, spec.Ports); diff != "" {
					t.Errorf("port bindings = %#v, want %#v (-want +got):\n%s", spec.Ports, want, diff)
				}
			},
		},
		{
			name: "user port mappings",
			opts: ProjectVMConfig{Memory: "1G", Ports: []ports.PortMapping{{HostPort: 3000, GuestPort: 8080}}},
			check: func(t *testing.T, spec msb.SandboxSpec) {
				want := ports.UserPortBindings([]ports.PortMapping{{HostPort: 3000, GuestPort: 8080}})
				if diff := cmp.Diff(want, spec.Ports); diff != "" {
					t.Errorf("port bindings = %#v, want the user mapping %#v (-want +got):\n%s", spec.Ports, want, diff)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &msbtest.MockMsbClient{}
			ui := termiotest.NewTestMock(t)
			name := ProjectVMName(testVMKey())

			sb, err := createProjectVM(context.Background(), newVMCreation(t, client, &ui, tc.opts), name)
			if err != nil {
				t.Fatalf("createProjectVM: %v", err)
			}
			if sb == nil {
				t.Fatal("createProjectVM returned no sandbox")
			}
			if diff := cmp.Diff([]string{name}, client.CreatedSandboxes); diff != "" {
				t.Fatalf("created sandboxes = %v, want only %q (-want +got):\n%s", client.CreatedSandboxes, name, diff)
			}
			// The cached-image check and the VM start each finish their spinner.
			if ui.SpinnerStops != 2 || len(ui.SpinnerStopErrors) != 0 {
				t.Errorf("spinner stops = %d, errors %v; want two clean stops", ui.SpinnerStops, ui.SpinnerStopErrors)
			}
			tc.check(t, createdProjectVMConfig(t, client, name))
		})
	}
}

// TestCreateProjectVMReportsFailures pins that a network policy that cannot be
// applied and a failed create are reported with their cause, nothing is
// reported as created, and the spinner is finished with the error.
func TestCreateProjectVMReportsFailures(t *testing.T) {
	createFailed := errors.New("create failed")
	cases := []struct {
		name     string
		opts     ProjectVMConfig
		client   *msbtest.MockMsbClient
		wantText string
	}{
		{
			name: "unknown network profile",
			opts: ProjectVMConfig{
				Memory:  "1G",
				Network: network.Policy{Profiles: []network.Profile{network.Profile("bogus-profile")}},
			},
			client:   &msbtest.MockMsbClient{},
			wantText: "network config: ",
		},
		{
			name:     "create fails",
			opts:     ProjectVMConfig{Memory: "1G"},
			client:   &msbtest.MockMsbClient{CreateSandboxErr: createFailed},
			wantText: "create sandbox: create failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)

			sb, err := createProjectVM(
				context.Background(),
				newVMCreation(t, tc.client, &ui, tc.opts),
				ProjectVMName(testVMKey()),
			)
			if err == nil || !strings.Contains(err.Error(), tc.wantText) || errors.Unwrap(err) == nil {
				t.Fatalf("error = %v, want %q wrapping its cause", err, tc.wantText)
			}
			if sb != nil {
				t.Errorf("createProjectVM = %v, want no sandbox", sb)
			}
			if len(ui.SpinnerStopErrors) != 1 {
				t.Errorf("spinner stop errors = %v, want the spinner stopped with the error", ui.SpinnerStopErrors)
			}
		})
	}
}

// TestCreateProjectVMUsesResolvedRef pins that the VM is created with the ref
// EnsureLoaded resolved (a reused legacy ref), not the freshly computed one, and
// that the image label records the same ref.
func TestCreateProjectVMUsesResolvedRef(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithNoopDockerMock(t)
	key := testVMKey()
	legacyRef := naming.DockerImageRef(key.Slug, key.Agent)
	client := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			if ref == legacyRef {
				return nil
			}
			return errors.New("not cached")
		},
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: "sha256:same"}, nil
		},
	}
	testUI := termiotest.NewTestMock(t)
	ui := &testUI

	_, err := createProjectVM(context.Background(), ProjectVMCreation{
		Client:       client,
		DockerClient: docker.Get(),
		Config:       ProjectVMConfig{Memory: "1G"},
		Image: image.ImageInfo{
			DockerTag: legacyRef,
			Ref:       naming.RunnerImageRef(key.Slug, key.Agent),
			Digest:    "sha256:same",
			Env:       map[string]string{"FOO": "bar"},
		},
		HomeVolume: "test-home-vol",
		RepoPath:   t.TempDir(),
		Key:        key,
		RepoSlug:   key.Slug,
		Env:        envsecret.EnvSecrets{},
		UI:         ui,
	}, ProjectVMName(key))
	if err != nil {
		t.Fatalf("createProjectVM: %v", err)
	}

	spec := createdProjectVMConfig(t, client, ProjectVMName(key))
	if spec.Image != legacyRef {
		t.Errorf("created VM image = %q, want the reused legacy ref %q", spec.Image, legacyRef)
	}
	if got := spec.Labels[naming.LabelImage]; got != legacyRef {
		t.Errorf("LabelImage = %q, want %q", got, legacyRef)
	}
	if !verboseContains(ui.VerboseCalls, "adding docker env definitions to project VM environment: map[FOO:bar]") {
		t.Errorf("verbose output = %v, want the docker env note", ui.VerboseCalls)
	}
}

func TestCreateProjectVMLoadsImageWhenNotCached(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	// The image is not yet in microsandbox (ImageGet fails), so EnsureLoaded
	// must export it from Docker and load it before creating the VM.
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageSaveFn: func(_ context.Context, _ []string, _ ...client.ImageSaveOption) (client.ImageSaveResult, error) {
			return io.NopCloser(strings.NewReader("tar")), nil
		},
	})

	client := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return errors.New("not cached") },
	}
	testUI := termiotest.NewTestMock(t)
	ui := &testUI

	sb, err := createProjectVM(context.Background(), ProjectVMCreation{
		Client:       client,
		DockerClient: docker.Get(),
		Config:       ProjectVMConfig{Memory: "1G"},
		Image: image.ImageInfo{
			DockerTag: "agents-sandbox/runner-test:abc",
			Ref:       "agents-sandbox/runner-test:abc",
		},
		HomeVolume: "test-home-vol",
		RepoPath:   t.TempDir(),
		Key:        testVMKey(),
		RepoSlug:   testVMKey().Slug,
		Env:        envsecret.EnvSecrets{},
		UI:         ui,
	}, "agents-sandbox-vm-test")
	if err != nil {
		t.Fatalf("createProjectVM failed: %v", err)
	}
	if sb == nil {
		t.Fatal("expected non-nil sandbox")
	}
	if len(client.LoadedImages) != 1 {
		t.Fatalf("expected the runner image to be loaded into microsandbox, got %d loads", len(client.LoadedImages))
	}
	if client.LoadedImages[0] != "agents-sandbox/runner-test:abc" {
		t.Errorf("loaded image ref = %q, want %q", client.LoadedImages[0], "agents-sandbox/runner-test:abc")
	}
}

// TestEffectiveTmpSizeMiBClampsToMemory pins the creation-side clamp: the
// resolved tmp is capped at the effective memory with a warning, so a host-RAM
// clamp cannot leave a RAM-backed tmpfs larger than the VM's memory.
func TestEffectiveTmpSizeMiBClampsToMemory(t *testing.T) {
	ui := &termiotest.Mock{}
	if got := effectiveTmpSizeMiB("48G", 32*1024, ui); got != 32*1024 {
		t.Errorf("effectiveTmpSizeMiB = %d, want 32768 (clamped to memory)", got)
	}
	if len(ui.WarnCalls) == 0 {
		t.Error("expected a warning when the tmp is clamped to memory")
	}

	ui = &termiotest.Mock{}
	if got := effectiveTmpSizeMiB("2G", 32*1024, ui); got != 2048 {
		t.Errorf("effectiveTmpSizeMiB = %d, want 2048 (already below memory)", got)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("warnings = %v, want none when the tmp is below memory", ui.WarnCalls)
	}
}

// TestEffectiveTmpSizeMiBAtMemoryDoesNotWarn pins that a tmp equal to the
// effective memory is not clamped (nothing to clamp) and does not warn.
func TestEffectiveTmpSizeMiBAtMemoryDoesNotWarn(t *testing.T) {
	ui := &termiotest.Mock{}
	if got := effectiveTmpSizeMiB("2048M", 2048, ui); got != 2048 {
		t.Errorf("effectiveTmpSizeMiB = %d, want 2048", got)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("warnings = %v, want none at the memory", ui.WarnCalls)
	}
}

// TestEffectiveTmpSizeMiBDerivesFromEffectiveMemory pins that an unset tmp
// derives from the effective memory, so a host-RAM clamp also lowers the tmp
// default.
func TestEffectiveTmpSizeMiBDerivesFromEffectiveMemory(t *testing.T) {
	ui := &termiotest.Mock{}
	if got := effectiveTmpSizeMiB("", 2048, ui); got != 1024 {
		t.Errorf("effectiveTmpSizeMiB(\"\", 2048) = %d, want 1024", got)
	}
}

func TestBuildMountsIncludesTmpfsAtTmp(t *testing.T) {
	mounts := buildMounts(
		"test-home-vol",
		"/repo/path",
		options.DefaultTmpSizeCapMiB,
		options.DefaultWorkspaceQuotaMiB,
		nil,
	)

	tmpMount, ok := mounts[tmpMountPath]
	if !ok {
		t.Fatal("expected /tmp mount, not found in mounts map")
	}
	if tmpMount.Kind != msb.MountKindTmpfs {
		t.Errorf("expected /tmp to be a tmpfs mount, got kind %d", tmpMount.Kind)
	}
	if tmpMount.SizeMiB == 0 {
		t.Error("expected /tmp tmpfs to have a nonzero size cap")
	}
	if tmpMount.SizeMiB < 1024 {
		t.Errorf("expected /tmp tmpfs to be at least 1 GiB, got %d MiB", tmpMount.SizeMiB)
	}
}

func TestBuildMountsRespectsCustomTmpSize(t *testing.T) {
	mounts := buildMounts("test-home-vol", "/repo/path", 4096, options.DefaultWorkspaceQuotaMiB, nil)

	tmpMount := mounts[tmpMountPath]
	if tmpMount.SizeMiB != 4096 {
		t.Errorf("expected /tmp tmpfs size 4096 MiB, got %d", tmpMount.SizeMiB)
	}
}

func TestBuildMountsSetsWorkspaceQuota(t *testing.T) {
	mounts := buildMounts("test-home-vol", "/repo/path", options.DefaultTmpSizeCapMiB, 32*1024, nil)

	wsMount, ok := mounts[defaultTargetDir]
	if !ok {
		t.Fatal("expected /workspace mount, not found in mounts map")
	}
	if wsMount.Kind != msb.MountKindBind {
		t.Errorf("expected /workspace to be a bind mount, got kind %d", wsMount.Kind)
	}
	if wsMount.QuotaMiB != 32*1024 {
		t.Errorf("expected /workspace quota 32768 MiB, got %d", wsMount.QuotaMiB)
	}
}

func TestBuildMountsSetsWorkspaceMirrorHostPermissions(t *testing.T) {
	mounts := buildMounts(
		"test-home-vol",
		"/repo/path",
		options.DefaultTmpSizeCapMiB,
		options.DefaultWorkspaceQuotaMiB,
		nil,
	)

	wsMount, ok := mounts[defaultTargetDir]
	if !ok {
		t.Fatal("expected /workspace mount, not found in mounts map")
	}
	if wsMount.HostPermissions != msb.HostPermissionsMirror {
		t.Errorf(
			"expected /workspace host permissions %q, got %q",
			msb.HostPermissionsMirror,
			wsMount.HostPermissions,
		)
	}
}

func TestBuildMountsWorkspaceQuotaDefault(t *testing.T) {
	mounts := buildMounts(
		"test-home-vol",
		"/repo/path",
		options.DefaultTmpSizeCapMiB,
		options.DefaultWorkspaceQuotaMiB,
		nil,
	)

	wsMount, ok := mounts[defaultTargetDir]
	if !ok {
		t.Fatal("expected /workspace mount, not found in mounts map")
	}
	if wsMount.QuotaMiB != options.DefaultWorkspaceQuotaMiB {
		t.Errorf("expected /workspace default quota %d MiB, got %d", options.DefaultWorkspaceQuotaMiB, wsMount.QuotaMiB)
	}
}

func TestBuildMountsIncludesConfiguredBindMount(t *testing.T) {
	mounts := buildMounts(
		"test-home-vol",
		"/repo/path",
		options.DefaultTmpSizeCapMiB,
		options.DefaultWorkspaceQuotaMiB,
		mounts.Mounts{
			"/home/dev/.m2": {Source: "/host/home/.m2"},
			"/home/dev/ref": {Source: "/host/ref", Readonly: true},
		},
	)

	m2, ok := mounts["/home/dev/.m2"]
	if !ok {
		t.Fatalf("expected configured .m2 bind mount, got %v", mounts)
	}
	if m2.Kind != msb.MountKindBind {
		t.Errorf("expected a bind mount, got kind %d", m2.Kind)
	}
	if m2.Bind != "/host/home/.m2" {
		t.Errorf("bind source = %q, want /host/home/.m2", m2.Bind)
	}
	if m2.Readonly {
		t.Error("expected .m2 to be writable")
	}
	if m2.HostPermissions != msb.HostPermissionsDefault {
		t.Errorf(
			"expected configured mounts to keep the private host-permissions default, got %q",
			m2.HostPermissions,
		)
	}

	ref, ok := mounts["/home/dev/ref"]
	if !ok {
		t.Fatal("expected configured readonly bind mount")
	}
	if !ref.Readonly {
		t.Error("expected readonly to be propagated to the mount config")
	}
}

// TestBuildMountsKeepsManagedMounts ensures configured mounts are additive and
// never replace the managed home/workspace/tmp mounts.
func TestBuildMountsKeepsManagedMounts(t *testing.T) {
	built := buildMounts(
		"test-home-vol",
		"/repo/path",
		options.DefaultTmpSizeCapMiB,
		options.DefaultWorkspaceQuotaMiB,
		mounts.Mounts{"/home/dev/.m2": {Source: "/host/.m2"}},
	)

	if home, ok := built[mounts.VMHomeDir]; !ok || home.Named != "test-home-vol" {
		t.Errorf("managed home mount altered: %+v", built[mounts.VMHomeDir])
	}
	if ws, ok := built[defaultTargetDir]; !ok || ws.Bind != "/repo/path" {
		t.Errorf("managed workspace mount altered: %+v", built[defaultTargetDir])
	}
	if tmp, ok := built[tmpMountPath]; !ok || tmp.Kind != msb.MountKindTmpfs {
		t.Errorf("managed tmp mount altered: %+v", built[tmpMountPath])
	}
	for _, target := range []string{mounts.VMHomeDir, tmpMountPath} {
		if got := built[target].HostPermissions; got != msb.HostPermissionsDefault {
			t.Errorf("mount %q should keep the private host-permissions default, got %q", target, got)
		}
	}
}

// verboseContains reports whether any recorded verbose line contains want.
func verboseContains(lines []string, want string) bool {
	for _, line := range lines {
		if strings.Contains(line, want) {
			return true
		}
	}
	return false
}

// lookUpAndEnsureProjectVM looks the project VM up through the request's msb
// client and ensures it with empty host env and secrets, as the plan-reconfig
// and ensure-vm stages do together.
// A skipVM run leaves the VM alone, so it needs no lookup and no msb mock.
func lookUpAndEnsureProjectVM(ctx context.Context, creation ProjectVMCreation) (msb.Sandbox, VMBoot, error) {
	if !creation.SkipVM {
		existing, _, err := FindProjectVM(ctx, creation.Client, creation.Key)
		if err != nil {
			return nil, VMBootConnected, err
		}
		creation.Existing = existing
	}
	creation.Env = envsecret.EnvSecrets{}
	creation.DockerClient = docker.Get()
	return EnsureProjectVM(ctx, creation)
}

// createdProjectVMConfig returns the spec the named project VM was created
// with. Other CreateSandbox calls (a home-volume prefill) are ignored.
func createdProjectVMConfig(t *testing.T, mock *msbtest.MockMsbClient, name string) msb.SandboxSpec {
	t.Helper()
	for _, call := range mock.CreatedSandboxCalls {
		if call.Name == name {
			return call.Spec
		}
	}
	t.Fatalf("no CreateSandbox call for %q; calls: %v", name, mock.CreatedSandboxes)
	return msb.SandboxSpec{}
}

func assertInfoCall(t *testing.T, ui *termiotest.Mock, wantSubstr string) {
	t.Helper()
	for _, call := range ui.InfoCalls {
		if strings.Contains(call, wantSubstr) {
			return
		}
	}
	t.Errorf("expected InfoCall containing %q; got: %v", wantSubstr, ui.InfoCalls)
}

// TestBootMaxMemoryMiBIsThePinnedRAM pins the boot maximum a project VM is
// created with: the seam's installed RAM in whole GiB, never zero.
func TestBootMaxMemoryMiBIsThePinnedRAM(t *testing.T) {
	//testenv:allow the package TestMain pins the host figures
	want := options.ParseMemoryGiB(uint32(hostfigures.TotalMemoryGiB()))
	if got := BootMaxMemoryMiB(); got == 0 || got != want {
		t.Errorf("BootMaxMemoryMiB = %d, want the pinned RAM %d MiB", got, want)
	}
}

// TestBootMaxMemoryMiBMapsTheSeam pins that the boot maximum derives from the
// host-figure seam through the MiB conversion, so pinning the seam moves it.
func TestBootMaxMemoryMiBMapsTheSeam(t *testing.T) {
	restore := hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 32 })
	t.Cleanup(restore)

	if got, want := BootMaxMemoryMiB(), options.ParseMemoryGiB(32); got != want {
		t.Errorf("BootMaxMemoryMiB = %d, want %d", got, want)
	}
}

// TestBootMemoryMiB pins the memory a new project VM boots with: the configured
// value, or the boot maximum with a warning when it asks for more.
func TestBootMemoryMiB(t *testing.T) {
	maxMiB := BootMaxMemoryMiB()
	tests := []struct {
		name     string
		memory   string
		want     uint32
		wantWarn bool
	}{
		{name: "below the maximum", memory: "1G", want: 1024},
		{name: "at the maximum", memory: fmt.Sprintf("%dM", maxMiB), want: maxMiB},
		{name: "above the maximum", memory: fmt.Sprintf("%dM", maxMiB+1), want: maxMiB, wantWarn: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			if got := bootMemoryMiB(tc.memory, ui); got != tc.want {
				t.Errorf("bootMemoryMiB(%q) = %d, want %d", tc.memory, got, tc.want)
			}
			if warned := len(ui.WarnCalls) > 0; warned != tc.wantWarn {
				t.Errorf("warnings %q, want a warning = %v", ui.WarnCalls, tc.wantWarn)
			}
		})
	}
}

// TestBootMemoryMiBKeepsTheConfiguredMemoryOnAnUnknownHost pins that a host
// whose installed RAM cannot be read (0, as macOS reported before its sysctl
// was read correctly) sets no boot maximum: the configured memory boots as is,
// rather than being clamped to 0 MiB and leaving the VM at the runtime's floor.
func TestBootMemoryMiBKeepsTheConfiguredMemoryOnAnUnknownHost(t *testing.T) {
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 0 }))
	ui := &termiotest.Mock{}

	if got := bootMemoryMiB("4G", ui); got != 4096 {
		t.Errorf("bootMemoryMiB(4G) on an unknown host = %d, want 4096", got)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("warnings %q, want none for an unknown host maximum", ui.WarnCalls)
	}
}

// TestProjectVMStartLockSeamResolution pins the start lock's seam contract: a
// nil CreationSeams.ProjectVMStartLock uses the production shared lock
// (acquireProjectVMStartLock), while a set field is called with the mapped key.
func TestProjectVMStartLockSeamResolution(t *testing.T) {
	orig := acquireProjectVMStartLock
	t.Cleanup(func() { acquireProjectVMStartLock = orig })

	defaultErr := errors.New("production default start lock")
	acquireProjectVMStartLock = func(state.Key) (func(), error) { return nil, defaultErr }
	if _, err := projectVMStartLock(CreationSeams{})(testVMKey()); !errors.Is(err, defaultErr) {
		t.Errorf("nil seam start lock error = %v, want the production default %v", err, defaultErr)
	}

	seamErr := errors.New("injected start lock")
	var gotKey options.ProjectVMKey
	seam := func(k options.ProjectVMKey) (func(), error) { gotKey = k; return nil, seamErr }
	if _, err := projectVMStartLock(CreationSeams{ProjectVMStartLock: seam})(testVMKey()); !errors.Is(err, seamErr) {
		t.Errorf("set seam start lock error = %v, want %v", err, seamErr)
	}
	if wantKey := (options.ProjectVMKey{Slug: "testproj", Agent: "opencode2"}); gotKey != wantKey {
		t.Errorf("seam key = %+v, want %+v", gotKey, wantKey)
	}
}

// TestEnsureProjectVMStartsAnExistingVMUnderTheStartLock pins the fast path to
// the shared start lock: connect-or-start runs while it is held, so a prune
// cannot destroy the VM mid-start, and the lock is released afterwards. The
// creation lock is not taken.
func TestEnsureProjectVMStartsAnExistingVMUnderTheStartLock(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	startLock := &lockRecorder{}
	creationLock := &lockRecorder{}
	want := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		Status_: msb.SandboxStatusStopped,
		ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
			if !startLock.held {
				t.Error("connect-or-start ran outside the start lock")
			}
			return want, true, nil
		},
	}
	client := &msbtest.MockMsbClient{}
	client.SetGotSandbox(existing)
	creation := missingVMCreation(t, client, &ui)
	creation.Existing = existing
	creation.Seams.ProjectVMLock = creationLock.acquire
	creation.Seams.ProjectVMStartLock = startLock.acquire

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != want || boot != VMBootStarted {
		t.Errorf("EnsureProjectVM = %v, %v; want the started VM", sb, boot)
	}
	if startLock.held {
		t.Error("the start lock is still held after EnsureProjectVM returned")
	}
	if creationLock.acquired {
		t.Error("the fast path took the creation lock")
	}
}

// TestEnsureProjectVMStartLockFailureLeavesTheVMAlone pins a failed start-lock
// acquire: it is reported with its cause and the VM is not touched.
func TestEnsureProjectVMStartLockFailureLeavesTheVMAlone(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	cause := errors.New("start lock failed")
	touched := false
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		Status_: msb.SandboxStatusStopped,
		ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
			touched = true
			return nil, false, nil
		},
	}
	creation := missingVMCreation(t, &msbtest.MockMsbClient{}, &ui)
	creation.Existing = existing
	creation.Seams.ProjectVMStartLock = func(options.ProjectVMKey) (func(), error) { return nil, cause }

	sb, _, err := EnsureProjectVM(context.Background(), creation)
	if !errors.Is(err, cause) || sb != nil {
		t.Fatalf("EnsureProjectVM = %v, %v; want the start-lock failure and no sandbox", sb, err)
	}
	if !strings.Contains(err.Error(), "acquire project VM start lock") {
		t.Errorf("error = %v, want it to name the start lock", err)
	}
	if touched {
		t.Error("connect-or-start ran after the start lock failed")
	}
	if len(ui.SpinnerStopErrors) != 1 {
		t.Errorf("spinner stop errors = %v, want the lookup spinner stopped with the failure", ui.SpinnerStopErrors)
	}
}

// TestEnsureProjectVMRecheckDoesNotTakeTheStartLock pins the post-lock
// re-check: it already holds the creation lock exclusively, so taking the
// shared start lock on another file description would wait on itself forever.
func TestEnsureProjectVMRecheckDoesNotTakeTheStartLock(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	startLock := &lockRecorder{}
	client := &msbtest.MockMsbClient{}
	creation := missingVMCreation(t, client, &ui)
	client.SetGotSandbox(runningVM(&msbtest.MockSandbox{Name_: existingVMName}))
	creation.Seams.ProjectVMStartLock = startLock.acquire

	if _, boot, err := EnsureProjectVM(context.Background(), creation); err != nil || boot != VMBootConnected {
		t.Fatalf("EnsureProjectVM = %v, %v; want the re-checked VM connected", boot, err)
	}
	if startLock.acquired {
		t.Error("the re-check under the creation lock took the start lock")
	}
}

// TestEnsureProjectVMFailsForAVMRemovedBeforeItStarted pins the fast path when
// a prune removed the VM between plan-reconfig's lookup and the start, or another
// run replaced it since: the run fails with a rerun hint rather than creating or
// adopting a VM from a plan made for the kept one.
func TestEnsureProjectVMFailsForAVMRemovedBeforeItStarted(t *testing.T) {
	kinds := map[string]msbSdk.ErrorKind{"removed": msbSdk.ErrSandboxNotFound, "replaced": msbSdk.ErrSandboxReplaced}
	for name, kind := range kinds {
		t.Run(name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			client := &msbtest.MockMsbClient{}
			creation := missingVMCreation(t, client, &ui)
			cause := &msbSdk.Error{Kind: kind, Message: "gone"}
			existing := &msbtest.MockSandboxHandle{
				Name_:   existingVMName,
				Status_: msb.SandboxStatusStopped,
				ConnectOrStartFn: func(context.Context) (msb.Sandbox, bool, error) {
					return nil, false, cause
				},
			}
			client.SetGotSandbox(existing)
			creation.Existing = existing

			sb, _, err := EnsureProjectVM(context.Background(), creation)
			if !errors.Is(err, cause) || sb != nil {
				t.Fatalf("EnsureProjectVM = %v, %v; want the %s error and no sandbox", sb, err, name)
			}
			if !strings.Contains(err.Error(), "removed or replaced while this run was starting it; rerun") {
				t.Errorf("error = %v, want the rerun hint", err)
			}
			if len(client.CreatedSandboxes) != 0 {
				t.Errorf("created sandboxes = %v, want none from a kept VM's plan", client.CreatedSandboxes)
			}
		})
	}
}

// TestProjectVMStartLockDefaultIsShared pins the production start lock to the
// shared mode: two starters of one key hold it at once. An exclusive default
// would serialize every attach to a running VM.
func TestProjectVMStartLockDefaultIsShared(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	first, err := projectVMStartLock(CreationSeams{})(testVMKey())
	if err != nil {
		t.Fatalf("first start lock: %v", err)
	}
	defer first()

	acquired := make(chan error, 1)
	go func() {
		release, lockErr := projectVMStartLock(CreationSeams{})(testVMKey())
		if lockErr == nil {
			release()
		}
		acquired <- lockErr
	}()
	select {
	case err := <-acquired:
		if err != nil {
			t.Fatalf("second start lock: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a second starter waited on the first: the default start lock is not shared")
	}
}
