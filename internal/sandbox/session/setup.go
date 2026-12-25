package session

import (
	"context"
	"slices"

	"github.com/inoio/agents-sandbox/internal/sandbox/lifecycle"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/prepare"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// commandSetup is the prepared session state and cleanup stack shared by Run and
// Shell.
type commandSetup struct {
	Session     *prepare.Session
	Sandbox     msb.Sandbox
	Key         state.Key
	Options     options.RunOptions
	Supervision resourceSupervision
	SkipVM      bool
	cleanups    []func()
}

// deferCleanup appends a cleanup to run in reverse acquisition order on Close.
func (s *commandSetup) deferCleanup(clean func()) {
	if clean != nil {
		s.cleanups = append(s.cleanups, clean)
	}
}

// Close runs the recorded cleanups in reverse acquisition order.
func (s *commandSetup) Close() {
	for _, clean := range slices.Backward(s.cleanups) {
		clean()
	}
	s.cleanups = nil
}

// setupCommand owns preview dispatch and the command-common setup:
// preview -> beforePrepare -> prepareSandbox -> deferred maintenance ->
// skip-VM early return -> Attach trace -> applyAppliedLimits -> supervision ->
// between -> host-opener start. It returns (nil, true, err) for a preview;
// callers defer setup.Close() on every non-nil setup, including skip-VM.
func setupCommand(
	ctx context.Context,
	opts options.RunOptions,
	mode options.Mode,
	ui UI,
	shell bool,
	skipMessage string,
	beforePrepare func(*options.RunOptions) func(),
	between func(*commandSetup) error,
) (*commandSetup, bool, error) {
	if mode.Previews() {
		return nil, true, previewAndRender(ctx, opts, ui, shell)
	}

	//exhaustruct:ignore // setup fills the fields as each stage completes
	setup := &commandSetup{Options: opts}
	if beforePrepare != nil {
		setup.deferCleanup(beforePrepare(&setup.Options))
	}
	ses, err := prepareSandbox(ctx, setup.Options, mode.SkipsVM(), ui)
	if err != nil {
		setup.Close()
		return nil, false, err
	}
	setup.Session = ses
	setup.deferCleanup(ses.Cleanup)
	startDeferredMaintenance(ctx, setup.Options)
	setup.Sandbox = ses.Sandbox
	setup.Key = ses.Key

	// A skip-VM prepare leaves Sandbox nil (PrepareSandbox's skipVM contract), so
	// this mode check alone decides the dry-run-vm path.
	if mode.SkipsVM() {
		ui.Infof("%s", skipMessage)
		if setup.Options.MaxLifetime > 0 {
			ui.Infof("dry-run: max lifetime %s", setup.Options.MaxLifetime)
		}
		setup.SkipVM = true
		return setup, false, nil
	}

	setup.Options.Trace.Record(lifecycle.Attach)
	setup.Options = applyAppliedLimits(ses, setup.Options)
	setup.Supervision = supervisionFor(ses)
	if between != nil {
		if err := between(setup); err != nil {
			setup.Close()
			return nil, false, err
		}
	}
	// Stopped in reverse order: no link opens while the notifier drains.
	setup.deferCleanup(startHostNotifier(ctx, ses, setup.Options.Notify, ui))
	setup.deferCleanup(startHostOpener(ctx, ses, setup.Options.OpenLinks, ui))
	return setup, false, nil
}
