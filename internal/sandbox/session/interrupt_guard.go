package session

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"sync"

	"github.com/inoio/agents-sandbox/internal/termio"
)

// errTeardownInterrupted is the cause a guarded interrupt cancels the teardown
// context with.
var errTeardownInterrupted = errors.New("interrupted")

// interruptNotice is what the user sees when an interrupt was held back.
const interruptNotice = "Finishing up to save what agents-sandbox learned; press Ctrl-C again to quit without saving."

// interruptGuard holds back the first SIGINT after a learn session, so a
// surplus Ctrl-C meant for the harness does not end the launcher before the
// capture is saved. That interrupt cancels the teardown context, which ends an
// open-ended wait; the next one ends the launcher as usual. A nil guard does
// nothing.
type interruptGuard struct {
	ui          termio.Logger
	teardownCtx context.Context //nolint:containedctx // lives for one teardown, like the guard
	cancel      context.CancelCauseFunc

	mu    sync.Mutex
	stop  func() // ends the current hold; nil while none is active
	spent bool
}

// newInterruptGuard returns an inactive guard. close must be called to free its
// teardown context.
func newInterruptGuard(ctx context.Context, ui termio.Logger) *interruptGuard {
	teardownCtx, cancel := context.WithCancelCause(ctx)
	//exhaustruct:ignore // no hold is active yet
	return &interruptGuard{ui: ui, teardownCtx: teardownCtx, cancel: cancel}
}

// teardown returns the context a held interrupt cancels; ctx for a nil guard.
func (g *interruptGuard) teardown(ctx context.Context) context.Context {
	if g == nil {
		return ctx
	}
	return g.teardownCtx
}

// hold starts holding back an interrupt, unless one was already held back.
func (g *interruptGuard) hold() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.spent || g.stop != nil {
		return
	}
	// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="the buffer only keeps a signal that arrives before the goroutine below receives; one is taken per hold"
	signals := make(chan os.Signal, 1)
	released := make(chan struct{})
	signal.Notify(signals, os.Interrupt)
	g.stop = func() {
		signal.Stop(signals)
		close(released)
	}
	go func() {
		select {
		case <-signals:
			g.absorb(released)
		case <-released:
		}
	}()
}

// release restores the default interrupt handling.
func (g *interruptGuard) release() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.endHold()
}

// close releases the guard and frees the teardown context.
func (g *interruptGuard) close() {
	if g == nil {
		return
	}
	g.release()
	g.cancel(nil)
}

// absorb takes the one interrupt the guard holds back. An interrupt that arrived
// just before its hold was released is dropped: a prompt may be up by now. The
// lock makes a release wait for the notice, so it cannot land in a prompt.
func (g *interruptGuard) absorb(released <-chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-released:
		return
	default:
	}
	g.spent = true
	g.endHold()
	g.ui.Warn(interruptNotice)
	g.cancel(errTeardownInterrupted)
}

// endHold ends an active hold; the caller holds mu.
func (g *interruptGuard) endHold() {
	if g.stop != nil {
		g.stop()
		g.stop = nil
	}
}

// promptingUI returns ui with the guard released while a question waits for an
// answer, so Ctrl-C at a prompt ends the launcher as usual.
func (g *interruptGuard) promptingUI(ui promptUI) promptUI {
	if g == nil {
		return ui
	}
	return guardedUI{promptUI: ui, guard: g}
}

// guardedUI is the UI of promptingUI.
type guardedUI struct {
	promptUI

	guard *interruptGuard
}

func (u guardedUI) Select(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
	u.guard.release()
	defer u.guard.hold()
	return u.promptUI.Select(prompt, choices, defaultKey)
}

func (u guardedUI) Input(prompt, defaultValue string) (string, error) {
	u.guard.release()
	defer u.guard.hold()
	return u.promptUI.Input(prompt, defaultValue)
}

func (u guardedUI) Confirm(prompt string, defaultYes bool) (bool, error) {
	u.guard.release()
	defer u.guard.hold()
	return u.promptUI.Confirm(prompt, defaultYes)
}
