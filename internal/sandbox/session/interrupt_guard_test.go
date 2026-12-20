package session

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// surviveInterrupts keeps the test process alive when no guard holds, and
// returns a function that sends an interrupt and waits for its delivery.
func surviveInterrupts(t *testing.T) func() {
	t.Helper()
	delivered := make(chan os.Signal, 1)
	signal.Notify(delivered, os.Interrupt)
	t.Cleanup(func() { signal.Stop(delivered) })
	return func() {
		t.Helper()
		//testenv:allow sends SIGINT to this process to exercise the guard
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		select {
		case <-delivered:
		case <-time.After(5 * time.Second):
			t.Fatal("the interrupt was not delivered")
		}
	}
}

// isCancelledSoon reports whether ctx is cancelled within a short wait.
func isCancelledSoon(ctx context.Context, wait time.Duration) bool {
	select {
	case <-ctx.Done():
		return true
	case <-time.After(wait):
		return false
	}
}

const (
	// absorbWait outlasts a busy host's scheduling of the guard's goroutine.
	absorbWait = 5 * time.Second
	// ignoreWait is how long a test looks for an interrupt that must not count.
	ignoreWait = 50 * time.Millisecond
)

// noticeUI signals the interrupt notice, which the guard writes from its own
// goroutine.
type noticeUI struct {
	*termiotest.Mock

	notices chan struct{}
}

func newNoticeUI() noticeUI {
	return noticeUI{Mock: &termiotest.Mock{}, notices: make(chan struct{}, 1)}
}

func (u noticeUI) Warn(msg string) {
	u.Mock.Warn(msg)
	if msg == interruptNotice {
		u.notices <- struct{}{}
	}
}

func (u noticeUI) noticedWithin(wait time.Duration) bool {
	select {
	case <-u.notices:
		return true
	case <-time.After(wait):
		return false
	}
}

func TestInterruptGuardAbsorbsOnlyTheFirstInterrupt(t *testing.T) {
	interrupt := surviveInterrupts(t)
	ui := &termiotest.Mock{}
	guard := newInterruptGuard(t.Context(), ui)
	ctx := guard.teardownCtx
	defer guard.close()

	guard.hold()
	interrupt()
	if !isCancelledSoon(ctx, absorbWait) {
		t.Fatal("the held interrupt did not cancel the teardown context")
	}
	if cause := context.Cause(ctx); !errors.Is(cause, errTeardownInterrupted) {
		t.Errorf("cause = %v, want errTeardownInterrupted", cause)
	}
	if len(ui.WarnCalls) != 1 || ui.WarnCalls[0] != interruptNotice {
		t.Errorf("warnings = %q, want the notice once", ui.WarnCalls)
	}

	guard.hold()
	if guard.stop != nil {
		t.Error("the guard holds again after it absorbed an interrupt")
	}
}

func TestInterruptGuardIgnoresAnInterruptItDoesNotHold(t *testing.T) {
	interrupt := surviveInterrupts(t)
	for name, prepare := range map[string]func(*interruptGuard){
		"before the hold":   func(*interruptGuard) {},
		"after the release": func(g *interruptGuard) { g.hold(); g.release() },
		"after the close":   func(g *interruptGuard) { g.hold(); g.close() },
	} {
		t.Run(name, func(t *testing.T) {
			ui := newNoticeUI()
			guard := newInterruptGuard(t.Context(), ui)
			defer guard.close()
			prepare(guard)
			interrupt()
			if ui.noticedWithin(ignoreWait) {
				t.Error("the interrupt was held back")
			}
		})
	}
}

// TestInterruptGuardDropsAnInterruptOfAReleasedHold pins that an interrupt read
// late, after its hold was released for a prompt, neither prints the notice into
// the prompt nor uses the guard up.
func TestInterruptGuardDropsAnInterruptOfAReleasedHold(t *testing.T) {
	ui := &termiotest.Mock{}
	guard := newInterruptGuard(t.Context(), ui)
	defer guard.close()
	released := make(chan struct{})
	close(released)
	guard.hold()

	guard.absorb(released)

	if len(ui.WarnCalls) != 0 || guard.teardownCtx.Err() != nil {
		t.Errorf("warnings = %q, teardown = %v; want neither", ui.WarnCalls, guard.teardownCtx.Err())
	}
	if guard.spent || guard.stop == nil {
		t.Error("the late interrupt used the later hold up")
	}
}

// TestInterruptGuardReleaseWaitsForTheNotice pins that a prompt, which releases
// the guard first, starts only once the notice of an absorbed interrupt is out.
func TestInterruptGuardReleaseWaitsForTheNotice(t *testing.T) {
	ui := blockingUI{Mock: &termiotest.Mock{}, entered: make(chan struct{}), resume: make(chan struct{})}
	guard := newInterruptGuard(t.Context(), ui)
	defer guard.close()
	guard.hold()
	go guard.absorb(make(chan struct{}))
	<-ui.entered
	released := make(chan struct{})
	go func() {
		defer close(released)
		guard.release()
	}()

	select {
	case <-released:
		t.Error("the release did not wait for the notice")
	case <-time.After(ignoreWait):
	}
	close(ui.resume)
	select {
	case <-released:
	case <-time.After(absorbWait):
		t.Error("the release never returned")
	}
}

// blockingUI blocks in Warn until resume is closed.
type blockingUI struct {
	*termiotest.Mock

	entered, resume chan struct{}
}

func (u blockingUI) Warn(string) {
	close(u.entered)
	<-u.resume
}

// TestInterruptGuardReleaseEndsItsGoroutine pins it through the bubble, which
// fails on a goroutine that is left blocked.
func TestInterruptGuardReleaseEndsItsGoroutine(t *testing.T) {
	// Starts the process's signal loop outside the bubble.
	surviveInterrupts(t)
	synctest.Test(t, func(t *testing.T) {
		guard := newInterruptGuard(t.Context(), &termiotest.Mock{})
		guard.hold()
		guard.close()
	})
}

func TestInterruptGuardCloseFreesTheTeardownContext(t *testing.T) {
	guard := newInterruptGuard(t.Context(), &termiotest.Mock{})
	guard.close()
	if guard.teardownCtx.Err() == nil {
		t.Error("the teardown context outlived the close")
	}
}

// interruptedChildMode selects what TestInterruptGuardChild does in the process
// TestInterruptGuardRestoresTheDefault starts.
const interruptedChildMode = "INTERRUPT_GUARD_CHILD"

// TestInterruptGuardRestoresTheDefault pins that an interrupt the guard does not
// hold ends the process: the one after an absorbed interrupt, and one at a prompt.
// Only another process can show it.
func TestInterruptGuardRestoresTheDefault(t *testing.T) {
	for _, mode := range []string{"absorbed", "released"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*absorbWait)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestInterruptGuardChild$")
			command.Env = append(command.Environ(), interruptedChildMode+"="+mode)
			output, err := command.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("child: %v, want death by the interrupt\n%s", err, output)
			}
			status, ok := exit.Sys().(syscall.WaitStatus)
			if !ok || !status.Signaled() || status.Signal() != syscall.SIGINT {
				t.Errorf("child ended with %v, want SIGINT\n%s", exit, output)
			}
		})
	}
}

// TestInterruptGuardChild is the process TestInterruptGuardRestoresTheDefault
// starts; it survives only if the guard still swallows interrupts.
func TestInterruptGuardChild(t *testing.T) {
	//testenv:allow reads the mode its parent test set
	mode := os.Getenv(interruptedChildMode)
	if mode == "" {
		t.Skip("runs as the child of TestInterruptGuardRestoresTheDefault")
	}
	interrupt := func() {
		//testenv:allow sends SIGINT to this process to exercise the guard
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
	}
	guard := newInterruptGuard(t.Context(), &termiotest.Mock{})
	guard.hold()
	if mode == "absorbed" {
		interrupt()
		if !isCancelledSoon(guard.teardownCtx, absorbWait) {
			t.Fatal("the first interrupt was not held back")
		}
	} else {
		guard.release()
	}
	interrupt()
	time.Sleep(absorbWait) //testenv:allow waits for the process to be ended
}

func TestInterruptGuardHoldIsIdempotent(t *testing.T) {
	interrupt := surviveInterrupts(t)
	guard := newInterruptGuard(t.Context(), &termiotest.Mock{})
	defer guard.close()

	guard.hold()
	guard.hold()
	guard.release()
	interrupt()
	if isCancelledSoon(guard.teardownCtx, ignoreWait) {
		t.Error("a second hold outlived the release")
	}
}

// TestGuardedUIReleasesWhileAQuestionWaits pins that Ctrl-C at a prompt keeps
// its default meaning, and that the guard holds again once it is answered.
func TestGuardedUIReleasesWhileAQuestionWaits(t *testing.T) {
	for name, ask := range map[string]func(promptUI) (string, error){
		"select": func(ui promptUI) (string, error) { return ui.Select("q", nil, "default") },
		"input":  func(ui promptUI) (string, error) { return ui.Input("q", "default") },
	} {
		t.Run(name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			guard := newInterruptGuard(t.Context(), ui)
			defer guard.close()
			guard.hold()
			asked := 0
			answer := func() string {
				asked++
				if guard.stop != nil {
					t.Error("the guard holds while the question waits")
				}
				return "answer"
			}
			ui.SelectFn = func(prompt string, _ []termio.Choice, defaultKey string) (string, error) {
				if prompt != "q" || defaultKey != "default" {
					t.Errorf("asked %q, %q", prompt, defaultKey)
				}
				return answer(), nil
			}
			ui.InputFn = func(prompt, defaultValue string) (string, error) {
				if prompt != "q" || defaultValue != "default" {
					t.Errorf("asked %q, %q", prompt, defaultValue)
				}
				return answer(), nil
			}

			got, err := ask(guard.promptingUI(ui))

			if got != "answer" || err != nil || asked != 1 {
				t.Errorf("answer = %q, %v after %d questions", got, err, asked)
			}
			if guard.stop == nil {
				t.Error("the guard does not hold after the answer")
			}
		})
	}
}

// observingConfirmUI runs onConfirm inside Confirm, so a test can inspect the
// guard while the question waits.
type observingConfirmUI struct {
	promptUI

	onConfirm func()
}

func (u observingConfirmUI) Confirm(string, bool) (bool, error) {
	u.onConfirm()
	return true, nil
}

// TestGuardedUIReleasesWhileAConfirmWaits pins that a Confirm prompt also drops
// the interrupt hold, so Ctrl-C at it keeps its default meaning.
func TestGuardedUIReleasesWhileAConfirmWaits(t *testing.T) {
	guard := newInterruptGuard(t.Context(), &termiotest.Mock{})
	defer guard.close()
	guard.hold()
	asked := 0
	ui := observingConfirmUI{
		promptUI: &termiotest.Mock{},
		onConfirm: func() {
			asked++
			if guard.stop != nil {
				t.Error("the guard holds while the confirm waits")
			}
		},
	}

	got, err := guard.promptingUI(ui).Confirm("q", true)

	if !got || err != nil || asked != 1 {
		t.Errorf("confirm = %v, %v after %d questions", got, err, asked)
	}
	if guard.stop == nil {
		t.Error("the guard does not hold after the answer")
	}
}

func TestNilInterruptGuardDoesNothing(t *testing.T) {
	var guard *interruptGuard
	guard.hold()
	guard.release()
	guard.close()
	if guard.teardown(t.Context()) != t.Context() {
		t.Error("a nil guard must hand the context back unchanged")
	}
	ui := &termiotest.Mock{}
	if guard.promptingUI(ui) != promptUI(ui) {
		t.Error("a nil guard must hand the UI back unchanged")
	}
}

// TestAttachUntilSignalHandsOverToTheGuard pins that the guard holds once the
// attach returned, and not while it runs.
func TestAttachUntilSignalHandsOverToTheGuard(t *testing.T) {
	guard := newInterruptGuard(t.Context(), &termiotest.Mock{})
	defer guard.close()
	sb := &msbtest.MockSandbox{AttachFn: func(context.Context) (int, error) {
		if guard.stop != nil {
			t.Error("the guard holds during the attach")
		}
		return 0, nil
	}}

	if _, _, err := attachUntilSignal(t.Context(), sb, guard, "/bin/bash", nil, msb.AttachRequest{}); err != nil {
		t.Fatal(err)
	}
	if guard.stop == nil {
		t.Error("the guard does not hold after the attach")
	}
}
