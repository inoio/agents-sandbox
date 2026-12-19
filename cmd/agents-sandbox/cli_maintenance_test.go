package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	msb "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/maintenance"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/doctor/doctortest"
	sandboxmsb "github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestRunStartsRegisteredMaintenanceAfterSessionPrepare(t *testing.T) {
	initTestProjectDir(t)

	var mu sync.Mutex
	sessionStarted := false
	prunedAfterStart := false

	originalPrune := autoPrune
	autoPrune = func(_ context.Context, _ docker.Client, _ time.Duration, _ bool, _ termio.Reporter, _ ...state.Key) {
		mu.Lock()
		defer mu.Unlock()
		prunedAfterStart = sessionStarted
	}
	t.Cleanup(func() { autoPrune = originalPrune })

	originalSession := sessionRun
	sessionRun = func(ctx context.Context, opts options.RunOptions, _ options.Mode, _ termio.UI) error {
		mu.Lock()
		sessionStarted = true
		mu.Unlock()
		opts.StartMaintenance(ctx)
		return nil
	}
	t.Cleanup(func() { sessionRun = originalSession })

	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun)
	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !prunedAfterStart {
		t.Error("the prune task ran before the session started maintenance")
	}
}

func TestRunDryRunVMStillRunsARealPrune(t *testing.T) {
	initTestProjectDir(t)

	var called, gotDryRun bool
	originalPrune := autoPrune
	autoPrune = func(_ context.Context, _ docker.Client, _ time.Duration, dryRun bool, _ termio.Reporter, _ ...state.Key) {
		called, gotDryRun = true, dryRun
	}
	t.Cleanup(func() { autoPrune = originalPrune })

	originalSession := sessionRun
	sessionRun = func(ctx context.Context, opts options.RunOptions, _ options.Mode, _ termio.UI) error {
		opts.StartMaintenance(ctx)
		return nil
	}
	t.Cleanup(func() { sessionRun = originalSession })

	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--dry-run-vm")
	if err := root.Execute(); err != nil {
		t.Fatalf("run --dry-run-vm: %v", err)
	}
	if !called {
		t.Fatal("--dry-run-vm did not run the prune")
	}
	if gotDryRun {
		t.Error("--dry-run-vm prune ran in dry-run mode, want a real sweep")
	}
}

type noticingUI struct {
	*termiotest.Mock

	notice chan string
}

func newNoticingUI() *noticingUI {
	return &noticingUI{Mock: &termiotest.Mock{}, notice: make(chan string, 1)}
}

func (u *noticingUI) Out(msg string) {
	u.Mock.Out(msg)
	u.observe(msg)
}

func (u *noticingUI) Outf(format string, args ...any) {
	u.Mock.Outf(format, args...)
	u.observe(fmt.Sprintf(format, args...))
}

func (u *noticingUI) observe(msg string) {
	if !strings.Contains(msg, "background maintenance still running") {
		return
	}
	select {
	case u.notice <- msg:
	default:
	}
}

func setupRunMocksWithUI(
	t *testing.T,
	ui termio.UI,
	mock *msbtest.MockMsbClient,
	sandboxToReturn sandboxmsb.Sandbox,
	args ...string,
) *cobra.Command {
	t.Helper()
	mock.CreatedSandbox = sandboxToReturn
	configpathstest.WithMockConfigPaths(t)
	withMockAgentVersion(t, "0.0.0-test")
	msbtest.WithMsbMock(t, mock.SetGetSandboxErr(
		&msb.Error{Kind: msb.ErrSandboxNotFound, Message: "not found"},
	))
	dockertest.WithNoopDockerMock(t)
	doctortest.MockedCheckAll(t, true)
	doctortest.MockedCheckDocker(t, true)
	origSeams := runSeams
	runSeams.DaemonHealth = func(ctx context.Context, sb sandboxmsb.Sandbox, command string) (string, int, error) {
		_ = ctx
		_ = sb
		_ = command
		return `{"healthy":true,"version":"0.0.0-test"}`, 0, nil
	}
	t.Cleanup(func() { runSeams = origSeams })
	root := buildRootCmd(ui)
	root.SetArgs(args)
	return root
}

func TestRunAndShellDrainMaintenanceWithSignalContext(t *testing.T) {
	for _, command := range []string{cmdRun, cmdShell} {
		t.Run(command, func(t *testing.T) {
			testRunAndShellDrainMaintenance(t, command)
		})
	}
}

func testRunAndShellDrainMaintenance(t *testing.T, command string) {
	t.Helper()
	initTestProjectDir(t)

	ui := newNoticingUI()
	taskStarted := make(chan struct{})
	taskCancelled := make(chan struct{})
	originalRegister := registerRunMaintenance
	registerRunMaintenance = func(group *maintenance.Group, _ *cobra.Command, _ options.Mode, _ options.RunOptions) {
		group.RegisterOutliving("image rebuild", func(ctx context.Context, _ termio.Reporter) error {
			close(taskStarted)
			<-ctx.Done()
			close(taskCancelled)
			return ctx.Err()
		})
	}
	t.Cleanup(func() { registerRunMaintenance = originalRegister })

	drainCtx, cancelDrain := context.WithCancel(context.Background())
	t.Cleanup(cancelDrain)
	var gotSignals []os.Signal
	originalNotify := notifyMaintenanceContext
	notifyMaintenanceContext = func(
		parent context.Context,
		signals ...os.Signal,
	) (context.Context, context.CancelFunc) {
		if parent != context.Background() {
			t.Errorf("NotifyContext parent = %v, want context.Background()", parent)
		}
		gotSignals = append([]os.Signal(nil), signals...)
		return drainCtx, cancelDrain
	}
	t.Cleanup(func() { notifyMaintenanceContext = originalNotify })

	const exitCode = 5
	var sandboxToReturn *msbtest.MockSandbox
	if command == cmdRun {
		originalSession := sessionRun
		sessionRun = func(ctx context.Context, opts options.RunOptions, _ options.Mode, _ termio.UI) error {
			opts.StartMaintenance(ctx)
			<-taskStarted
			return &sandbox.ExitError{Code: exitCode}
		}
		t.Cleanup(func() { sessionRun = originalSession })
		sandboxToReturn = &msbtest.MockSandbox{}
	} else {
		sandboxToReturn = &msbtest.MockSandbox{
			AttachFn: func(ctx context.Context) (int, error) {
				select {
				case <-taskStarted:
					return exitCode, nil
				case <-ctx.Done():
					return 0, ctx.Err()
				}
			},
		}
	}
	mock := &msbtest.MockMsbClient{}
	root := setupRunMocksWithUI(t, ui, mock, sandboxToReturn, command)

	result := make(chan error, 1)
	go func() {
		result <- root.Execute()
	}()

	var notice string
	select {
	case notice = <-ui.notice:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the still-running notice")
	}
	wantNotice := "background maintenance still running: image rebuild (press Ctrl-C to cancel)"
	if notice != wantNotice {
		t.Errorf("notice = %q, want %q", notice, wantNotice)
	}
	select {
	case <-taskCancelled:
		t.Fatal("outliving task was cancelled before the drain context was cancelled")
	default:
	}
	cancelDrain()

	select {
	case err := <-result:
		var exitErr *sandbox.ExitError
		if !errors.As(err, &exitErr) || exitErr.Code != exitCode {
			t.Errorf("Execute error = %T (%v), want *sandbox.ExitError with code %d", err, err, exitCode)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("command did not return after the drain context was cancelled")
	}
	select {
	case <-taskCancelled:
	case <-time.After(time.Second):
		t.Fatal("cancelling the drain context did not cancel the outliving task")
	}
	if len(gotSignals) != 2 || gotSignals[0] != os.Interrupt || gotSignals[1] != syscall.SIGTERM {
		t.Errorf("NotifyContext signals = %v, want [%v %v]", gotSignals, os.Interrupt, syscall.SIGTERM)
	}
	var warnedCancellation bool
	for _, warning := range ui.WarnCalls {
		if strings.Contains(warning, "maintenance: image rebuild cancelled; kept current image") {
			warnedCancellation = true
		}
	}
	if !warnedCancellation {
		t.Errorf("WarnCalls = %v, want the non-fatal cancellation warning", ui.WarnCalls)
	}
}
