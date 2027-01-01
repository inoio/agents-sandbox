package journeys

import (
	"errors"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestPollUntilEndsOnDoneFailureOrTimeout(t *testing.T) {
	t.Parallel()
	calls := 0
	if err := pollUntil(time.Second, time.Millisecond, func() (bool, error) {
		calls++
		return calls == 3, nil
	}, func() error { return errors.New("timed out") }); err != nil || calls != 3 {
		t.Errorf("done on the third check: err = %v after %d checks", err, calls)
	}

	failure := errors.New("the check failed")
	if err := pollUntil(time.Second, time.Millisecond, func() (bool, error) { return false, failure },
		func() error { return errors.New("timed out") }); !errors.Is(err, failure) {
		t.Errorf("a failing check: err = %v, want its own error", err)
	}

	checked := false
	timedOut := errors.New("timed out")
	if err := pollUntil(0, time.Millisecond, func() (bool, error) {
		checked = true
		return false, nil
	}, func() error { return timedOut }); !errors.Is(err, timedOut) || !checked {
		t.Errorf("an exhausted budget: err = %v, checked = %v; want one check and the timeout error", err, checked)
	}
}

func TestPollUntilSleepsNoLongerThanTheRemainingBudget(t *testing.T) {
	t.Parallel()
	timedOut := errors.New("timed out")
	start := time.Now()
	err := pollUntil(20*time.Millisecond, 2*time.Second, func() (bool, error) {
		return false, nil
	}, func() error { return timedOut })
	if !errors.Is(err, timedOut) {
		t.Fatalf("err = %v, want the timeout error", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("pollUntil took %s for a 20ms budget with a 2s interval, want it to wake at the budget", elapsed)
	}
}

func TestContextWaitAccessorsUseExplicitOverrides(t *testing.T) {
	t.Parallel()
	c := &Context{
		LauncherExitWait:     7 * time.Second,
		QuitPollInterval:     5 * time.Millisecond,
		AnimatedDialogSettle: 3 * time.Second,
	}
	if got := c.launcherExitWait(); got != 7*time.Second {
		t.Errorf("launcherExitWait = %s, want the explicit 7s", got)
	}
	if got := c.quitPollInterval(); got != 5*time.Millisecond {
		t.Errorf("quitPollInterval = %s, want the explicit 5ms", got)
	}
	if got := c.animatedDialogSettle(); got != 3*time.Second {
		t.Errorf("animatedDialogSettle = %s, want the explicit 3s", got)
	}
}

func TestContextQuitPollIntervalDefaultsToProduction(t *testing.T) {
	t.Parallel()
	if got := (&Context{}).quitPollInterval(); got != driver.QuitPressInterval {
		t.Errorf("quitPollInterval = %s, want %s", got, driver.QuitPressInterval)
	}
}
