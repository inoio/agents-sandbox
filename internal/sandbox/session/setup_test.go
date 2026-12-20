package session

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/inoio/agents-sandbox/internal/opener"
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
	if !slices.Equal(events, want) {
		t.Errorf("cleanups = %v, want %v", events, want)
	}
}

func TestSetupCommandCloseRunsTeardownOrder(t *testing.T) {
	var events []string
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, termio.UI) (*prepare.Session, error) {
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
		func(s *commandSetup) {
			s.deferCleanup(func() { events = append(events, "notify-stop") })
		},
	)
	if err != nil {
		t.Fatalf("setupCommand: %v", err)
	}
	if done || setup == nil {
		t.Fatalf("setupCommand = (%v, done=%v), want a setup", setup, done)
	}
	setup.Close()
	want := []string{"host-opener-stop", "notify-stop", "session-cleanup", "learn-close"}
	if !slices.Equal(events, want) {
		t.Errorf("teardown order = %v, want %v", events, want)
	}
}

func TestSetupCommandPreviewSkipsBeforePrepare(t *testing.T) {
	origPreview := previewSandbox
	previewSandbox = func(context.Context, options.RunOptions, termio.Logger) (prepare.Preview, error) {
		return prepare.Preview{AgentVersion: "1.0.0"}, nil
	}
	t.Cleanup(func() { previewSandbox = origPreview })
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, termio.UI) (*prepare.Session, error) {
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

func TestSetupCommandPrepareErrorRunsBeforePrepareCleanup(t *testing.T) {
	prepErr := errors.New("prepare failed")
	origPrepare := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, termio.UI) (*prepare.Session, error) {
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
