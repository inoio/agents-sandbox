package session

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/notify"
	"github.com/inoio/agents-sandbox/internal/opener"
	"github.com/inoio/agents-sandbox/internal/sandbox/lifecycle"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/prepare"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestCommandSetupCloseRunsCleanupsInReverseOrder(t *testing.T) {
	setup := &commandSetup{}
	var events []string
	for _, name := range []string{"before-prepare", "session-cleanup", "notify-stop"} {
		setup.deferCleanup(func() { events = append(events, name) })
	}
	setup.Close()
	want := []string{"notify-stop", "session-cleanup", "before-prepare"}
	if diff := cmp.Diff(want, events); diff != "" {
		t.Errorf("cleanups = %v, want %v (-want +got):\n%s", events, want, diff)
	}
}

func TestSetupCommandCloseRunsTeardownOrder(t *testing.T) {
	var events []string
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{
			Sandbox: &msbtest.MockSandbox{
				DetachFn: func(context.Context) error {
					events = append(events, "session-cleanup")
					return nil
				},
			},
			Key:        state.Key{Slug: "s", Agent: "opencode2"},
			HomeVolume: "home-vol",
		}, nil
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })

	origResolve, origWatch := resolveHomeVolumePath, watchHostOpener
	resolveHomeVolumePath = func(context.Context, string) (string, error) { return "/host/home-vol", nil }
	watchHostOpener = func(ctx context.Context, _ string, _ msb.Sandbox) (opener.Report, error) {
		<-ctx.Done()
		events = append(events, "host-opener-stop")
		return opener.Report{}, nil
	}
	t.Cleanup(func() { resolveHomeVolumePath, watchHostOpener = origResolve, origWatch })

	origNotifications := watchHostNotifications
	watchHostNotifications = func(
		ctx context.Context, _ string, _ func(string) bool, _ opener.Handler,
	) (opener.Report, error) {
		<-ctx.Done()
		events = append(events, "host-notifier-stop")
		return opener.Report{}, nil
	}
	t.Cleanup(func() { watchHostNotifications = origNotifications })

	setup, done, err := setupCommand(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{OpenLinks: true, Notify: notify.Config{Desktop: true}}),
		options.ModeRun,
		&termiotest.Mock{},
		false,
		"dry-run: skip",
		func(*options.RunOptions) func() {
			return func() { events = append(events, "learn-close") }
		},
		func(s *commandSetup) error {
			s.deferCleanup(func() { events = append(events, "notify-stop") })
			return nil
		},
	)
	if err != nil {
		t.Fatalf("setupCommand: %v", err)
	}
	if done || setup == nil {
		t.Fatalf("setupCommand = (%v, done=%v), want a setup", setup, done)
	}
	setup.Close()
	want := []string{"host-opener-stop", "host-notifier-stop", "notify-stop", "session-cleanup", "learn-close"}
	if diff := cmp.Diff(want, events); diff != "" {
		t.Errorf("teardown order = %v, want %v (-want +got):\n%s", events, want, diff)
	}
}

func TestSetupCommandBetweenErrorRunsCleanupsAndNotDone(t *testing.T) {
	betweenErr := errors.New("between failed")
	var events []string
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{
			Sandbox: &msbtest.MockSandbox{
				DetachFn: func(context.Context) error {
					events = append(events, "session-cleanup")
					return nil
				},
			},
			Key:        state.Key{Slug: "s", Agent: "opencode2"},
			HomeVolume: "home-vol",
		}, nil
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })

	origResolve, origWatch := resolveHomeVolumePath, watchHostOpener
	resolveHomeVolumePath = func(context.Context, string) (string, error) { return "/host/home-vol", nil }
	watchHostOpener = func(context.Context, string, msb.Sandbox) (opener.Report, error) {
		t.Error("host opener must not start when between fails")
		return opener.Report{}, nil
	}
	t.Cleanup(func() { resolveHomeVolumePath, watchHostOpener = origResolve, origWatch })

	setup, done, err := setupCommand(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{OpenLinks: true}),
		options.ModeRun,
		&termiotest.Mock{},
		false,
		"dry-run: skip",
		func(*options.RunOptions) func() {
			return func() { events = append(events, "learn-close") }
		},
		func(*commandSetup) error { return betweenErr },
	)
	if !errors.Is(err, betweenErr) {
		t.Fatalf("setupCommand error = %v, want %v", err, betweenErr)
	}
	if done || setup != nil {
		t.Errorf("setupCommand on between error = (%v, done=%v), want (nil, false)", setup, done)
	}
	if diff := cmp.Diff([]string{"session-cleanup", "learn-close"}, events); diff != "" {
		t.Errorf("cleanups = %v, want %v (-want +got):\n%s", events, []string{"session-cleanup", "learn-close"}, diff)
	}
}

func TestSetupCommandPreviewSkipsBeforePrepare(t *testing.T) {
	origPreview := previewSandbox
	previewSandbox = func(context.Context, options.RunOptions, termio.Logger) (prepare.Preview, error) {
		return prepare.Preview{AgentVersion: "1.0.0"}, nil
	}
	t.Cleanup(func() { previewSandbox = origPreview })
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		t.Error("prepareSandbox must not run for a preview")
		return &prepare.Session{}, nil
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })

	ui := &termiotest.Mock{}
	setup, done, err := setupCommand(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{}),
		options.ModePreview,
		ui,
		false,
		"dry-run: skip",
		func(*options.RunOptions) func() {
			t.Error("beforePrepare must not run for a preview")
			return nil
		},
		nil,
	)
	if err != nil {
		t.Fatalf("setupCommand preview error = %v", err)
	}
	if !done || setup != nil {
		t.Errorf("setupCommand preview = (%v, done=%v), want (nil, true)", setup, done)
	}
}

func TestSetupCommandSkipVMMarksSetupNotDone(t *testing.T) {
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return &prepare.Session{
			Key:        state.Key{Slug: "s", Agent: "opencode2"},
			HomeVolume: "home-vol",
		}, nil
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })

	ui := &termiotest.Mock{}
	trace := &lifecycle.Trace{}
	setup, done, err := setupCommand(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{MaxLifetime: time.Minute, Trace: trace}),
		options.ModeSkipVM,
		ui,
		false,
		"dry-run: Would start agent session in VM",
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("setupCommand: %v", err)
	}
	if done {
		t.Fatal("setupCommand done = true for skip-VM, want false so callers defer Close")
	}
	if setup == nil {
		t.Fatal("setupCommand setup = nil for skip-VM, want a setup")
	}
	defer setup.Close()
	if !setup.SkipVM {
		t.Error("setup.SkipVM = false for skip-VM, want true")
	}
	if setup.Sandbox != nil {
		t.Errorf("setup.Sandbox = %v for skip-VM, want nil", setup.Sandbox)
	}
	if !slices.Contains(ui.InfoCalls, "dry-run: Would start agent session in VM") {
		t.Errorf("skip messages = %v, want the skip message", ui.InfoCalls)
	}
	if !slices.Contains(ui.InfoCalls, "dry-run: max lifetime 1m0s") {
		t.Errorf("skip messages = %v, want the max lifetime message", ui.InfoCalls)
	}
	if got := trace.Stages(); len(got) != 0 {
		t.Errorf("trace = %v, want no Attach stage on skip-VM", got)
	}
}

func TestSetupCommandPrepareErrorRunsBeforePrepareCleanup(t *testing.T) {
	prepErr := errors.New("prepare failed")
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) {
		return nil, prepErr
	}
	t.Cleanup(func() { prepareSandbox = origPrepare })

	cleaned := false
	setup, done, err := setupCommand(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{}),
		options.ModeRun,
		&termiotest.Mock{},
		false,
		"dry-run: skip",
		func(*options.RunOptions) func() {
			return func() { cleaned = true }
		},
		nil,
	)
	if !errors.Is(err, prepErr) {
		t.Fatalf("setupCommand error = %v, want %v", err, prepErr)
	}
	if done || setup != nil {
		t.Errorf("setupCommand on prepare error = (%v, done=%v), want (nil, false)", setup, done)
	}
	if !cleaned {
		t.Error("prepare error did not run the beforePrepare cleanup")
	}
}
