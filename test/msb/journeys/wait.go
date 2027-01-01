package journeys

import (
	"time"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// scaled is budget stretched by the suite's timeout factor for a slow host
// (driver.SmokeTimeoutFactor). Every wait a step bounds goes through it.
func scaled(budget time.Duration) time.Duration {
	return driver.ScaleTimeout(budget, driver.SmokeTimeoutFactor())
}

// timeoutFactor is the Context's timeout factor, or the suite env factor when
// the Context does not set one.
func (c *Context) timeoutFactor() float64 {
	if c != nil && c.TimeoutFactor > 0 {
		return c.TimeoutFactor
	}
	return driver.SmokeTimeoutFactor()
}

// scaled stretches budget by the Context's timeout factor. Host-side tests set
// a short factor on their own Context instead of mutating the process env, so
// they can run in parallel.
func (c *Context) scaled(budget time.Duration) time.Duration {
	return driver.ScaleTimeout(budget, c.timeoutFactor())
}

// quitPollInterval is the Context's quit/apply poll cadence, or the production
// quit press interval when the Context does not set one.
func (c *Context) quitPollInterval() time.Duration {
	if c != nil && c.QuitPollInterval > 0 {
		return c.QuitPollInterval
	}
	return driver.QuitPressInterval
}

// launcherExitWait is the Context's launcher reaping bound, or the production
// one-second default.
func (c *Context) launcherExitWait() time.Duration {
	if c != nil && c.LauncherExitWait > 0 {
		return c.LauncherExitWait
	}
	return launcherExitTimeout
}

// outputDrainGrace bounds how long a step wait that caught the child reaped
// waits for the pty read loop to deliver output written just before the exit:
// cmd.Wait can return before the reader has transferred that output, so a wait
// that fails on an exit drains first (like the driver's own marker waits).
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="a millisecond more or less of grace is not observable"
const outputDrainGrace = 500 * time.Millisecond

// animatedDialogSettle is the Context's animated-dialog settle, or the
// production two-second default.
func (c *Context) animatedDialogSettle() time.Duration {
	if c != nil && c.AnimatedDialogSettle > 0 {
		return c.AnimatedDialogSettle
	}
	return animatedDialogSettleDefault
}

// pollUntil calls check every interval until it reports done or fails. When
// budget elapses first, it returns timedOut's error, which can describe the
// state the wait ended in. check runs at least once.
func pollUntil(budget, interval time.Duration, check func() (bool, error), timedOut func() error) error {
	deadline := time.Now().Add(budget)
	for {
		done, err := check()
		if err != nil || done {
			return err
		}
		if !time.Now().Before(deadline) {
			return timedOut()
		}
		//testenv:allow the poll cadence of a step waiting on a live VM or host stub
		time.Sleep(min(interval, time.Until(deadline)))
	}
}
