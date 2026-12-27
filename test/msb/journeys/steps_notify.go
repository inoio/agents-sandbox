package journeys

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"time"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The launcher's notification title per trigger (specs/agents/notify.md). A
// check matches the title alone: the body names the session's title once the
// watcher learned it, and a new session's first done can come before that.
const (
	notifyDoneTitle  = "agents-sandbox: agent done"
	notifyInputTitle = "agents-sandbox: input requested"
	notifyErrorTitle = "agents-sandbox: session error"
)

// notificationTimeout bounds how long a notification may take after the turn
// that triggers it was sent; it is a ceiling, not the expected wait.
//
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="a ceiling on a VM turn, not a contract; no unit test can wait it out"
const notificationTimeout = 60 * time.Second

// noNotificationSettle is how long StepAssertNoNotification lets a late
// notification arrive after the turn's reply is shown; a watcher notifies a
// done within a second of it.
//
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="a settle against a VM watcher, not a contract; unit tests pass their own"
const noNotificationSettle = 5 * time.Second

// animatedDialogSettle is how long a dialog that keeps repainting gets to
// finish opening.
//
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="a settle against a VM dialog, not a contract"
const animatedDialogSettle = 2 * time.Second

// StepFakeDesktopNotifier makes the host's desktop notifier a recorder for the
// journey's next launches, under label, so a check can read the notifications
// that client's launcher showed.
func StepFakeDesktopNotifier(label string) Step {
	return Step{Name: "the host's desktop notifier is a recorder (" + label + ")", Run: func(c *Context) error {
		dir := filepath.Join(c.Home, "host-notifier-"+label)
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the exact mode is not a journey contract; the dir only needs to hold the fake for the test process"
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create the fake desktop notifier's dir: %w", err)
		}
		notifier, err := newHostNotifier(dir, runtime.GOOS)
		if err != nil {
			return err
		}
		if c.Notifiers == nil {
			c.Notifiers = map[string]*HostNotifier{}
		}
		c.Notifiers[label] = notifier
		c.Notifier = notifier
		return nil
	}}
}

// StepAssertNotified waits until the notifier under label showed a
// notification titled title since its previous check took the notifications
// shown before.
func StepAssertNotified(label, title string) Step {
	return stepAssertNotified(label, title, scaled(notificationTimeout))
}

func stepAssertNotified(label, title string, budget time.Duration) Step {
	name := "the " + label + " notifier shows " + strconv.Quote(title)
	return AsCheck(Step{Name: name, Run: func(c *Context) error {
		notifier, err := notifierFor(c, label)
		if err != nil {
			return err
		}
		var seen []DesktopNotification
		return pollUntil(budget, stubPollInterval, func() (bool, error) {
			fresh, err := notifier.take()
			seen = append(seen, fresh...)
			return slices.ContainsFunc(seen, func(shown DesktopNotification) bool { return shown.Title == title }), err
		}, func() error {
			return fmt.Errorf(
				"the %s notifier did not show %q within %s (shown instead: %+v)",
				label,
				title,
				budget,
				seen,
			)
		})
	}})
}

// StepAssertNoNotification checks the notifier under label never showed a
// notification. No other client may watch the session meanwhile: the clients
// share one claim per event, so a client that won it would hide this one's.
func StepAssertNoNotification(label string) Step {
	return stepAssertNoNotification(label, noNotificationSettle)
}

func stepAssertNoNotification(label string, settle time.Duration) Step {
	return AsCheck(Step{Name: "the " + label + " notifier shows nothing", Run: func(c *Context) error {
		notifier, err := notifierFor(c, label)
		if err != nil {
			return err
		}
		time.Sleep(settle) //testenv:allow letting a late notification arrive first
		shown, err := notifier.Shown()
		if err != nil {
			return err
		}
		if len(shown) > 0 {
			return fmt.Errorf("the %s notifier showed %+v, want none", label, shown)
		}
		return nil
	}})
}

func notifierFor(c *Context, label string) (*HostNotifier, error) {
	notifier, ok := c.Notifiers[label]
	if !ok {
		return nil, fmt.Errorf("no %s notifier; StepFakeDesktopNotifier(%q) must run first", label, label)
	}
	return notifier, nil
}

// StepScriptQuestion makes the stub answer the next turn with the harness's
// tool call that asks the user question (the adapter's QuestionCall), so the
// harness waits for input.
func StepScriptQuestion(question string) Step {
	return Step{
		Name: "the stub answers the next turn by asking " + strconv.Quote(question),
		Run: func(c *Context) error {
			if c.Stub == nil {
				return errors.New("no stub provider on the context; seed it first")
			}
			if c.Harness.Drive.QuestionCall == nil {
				return fmt.Errorf("the %s adapter declares no QuestionCall", c.Agent)
			}
			c.Stub.ScriptToolCall(c.Harness.Drive.QuestionCall(question))
			return nil
		},
	}
}

// StepEndTurnFailures lets the stub answer turns again.
func StepEndTurnFailures() Step {
	return Step{Name: "the stub answers turns again", Run: func(c *Context) error {
		if c.Stub == nil {
			return errors.New("no stub provider on the context; seed it first")
		}
		c.Stub.EndTurnFailures()
		return nil
	}}
}

// StepScriptTurnFailure makes the stub fail turns with a client error.
func StepScriptTurnFailure() Step {
	return Step{Name: "the stub fails the turns", Run: func(c *Context) error {
		if c.Stub == nil {
			return errors.New("no stub provider on the context; seed it first")
		}
		c.Stub.ScriptTurnFailure()
		return nil
	}}
}

// StepAnswerQuestion waits until the harness shows question and answers it
// with its first option, by pressing Enter. A harness with a review screen
// takes a second one.
func StepAnswerQuestion(question string) Step {
	return stepAnswerQuestion(question, scaled(stubTurnTimeout))
}

func stepAnswerQuestion(question string, budget time.Duration) Step {
	return Step{Name: "the user answers " + strconv.Quote(question), Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err := ses.WaitForMarker(question, budget); err != nil {
			return err
		}
		if err := pressEnterOnDialog(c, ses, budget); err != nil {
			return err
		}
		review := c.Harness.Drive.AnswerReviewMarker
		if review == "" {
			return nil
		}
		if err := ses.WaitForMarker(review, budget); err != nil {
			return err
		}
		return pressEnterOnDialog(c, ses, budget)
	}}
}

// pressEnterOnDialog presses Enter once the dialog takes keys.
func pressEnterOnDialog(c *Context, ses *driver.Session, budget time.Duration) error {
	// A dialog that is still painting can drop the key.
	if c.Harness.Drive.AnimatedDialog {
		time.Sleep(animatedDialogSettle) //testenv:allow an animating dialog never goes quiet
	} else if err := waitOutputQuiet(ses, scaled(dialogSettle), budget); err != nil {
		return err
	}
	return ses.Write([]byte("\r"))
}
