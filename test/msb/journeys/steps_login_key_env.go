package journeys

import (
	"errors"
	"fmt"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// StepRemoveExposedLoginKey provisions the harness's login store without the
// plain-text key, as the harness's own logout leaves it; the rest of the store
// (claude-code's onboarding state) stays.
func StepRemoveExposedLoginKey() Step {
	return Step{Name: "the user drops the stored login key, as the follow-up asks", Run: func(c *Context) error {
		if _, ok := exposedLoginKeys[c.Agent]; !ok {
			return fmt.Errorf("no exposed login key store is recorded for %s", c.Agent)
		}
		return stubSeeds(c).Apply(c.Home, "")
	}}
}

// StepRouteLoginKeyToStub points the harness at the stub through the launcher
// env file, with no credential of its own, so the moved key's secret is the
// only one it can send. The secret is scoped to the provider's host, so the
// stub's host is declared a placeholder passthrough: msb then forwards the
// guest placeholder there instead of blocking the request.
func StepRouteLoginKeyToStub() Step {
	return Step{
		Name: "the harness reaches the stub with the moved key as its only credential",
		Run: func(c *Context) error {
			route, err := envRoute(c)
			if err != nil {
				return err
			}
			if c.Stub == nil {
				return errors.New("no stub provider on the context; seed it first")
			}
			vars := route.StubEndpoint(c.Stub.Addr())
			vars[journeyEnvMarker] = "1"
			if err = driver.SeedLauncherEnv(c.Home, vars); err != nil {
				return err
			}
			host, err := contextStubHost(c)
			if err != nil {
				return err
			}
			return driver.AllowPlaceholderFor(c.Home, host)
		},
	}
}

// StepApproveEnvLoginKey waits for the harness to ask whether to use the key
// it found in its environment, which shows it found one, accepts it, and waits
// for the harness's TUI behind the dialog.
func StepApproveEnvLoginKey() Step {
	return Step{
		Name: "the harness asks to use the key from its environment, and the user accepts",
		Run: func(c *Context) error {
			route, err := envRoute(c)
			if err != nil {
				return err
			}
			return approveEnvLoginKey(c, route.Approval, c.Spec.ReadyMarker, scaled(c.Spec.ReadyTimeout()))
		},
	}
}

// approveEnvLoginKey sends the select keys once the dialog shows and its
// paint has settled, and the confirm keys once the harness repainted and
// settled again, so the harness handles each on its own: a confirm read with the
// select keys, or before them, would pick the preselected option. It then
// waits for readyMarker after the confirm.
func approveEnvLoginKey(c *Context, approval keyApproval, readyMarker string, timeout time.Duration) error {
	ses, err := session(c)
	if err != nil {
		return err
	}
	if err = ses.WaitForMarker(approval.Marker, timeout); err != nil {
		return fmt.Errorf("the key approval dialog never showed: %w", err)
	}
	if err = waitOutputQuiet(ses, scaled(dialogSettle), timeout); err != nil {
		return err
	}
	selected := len(ses.Output())
	if err = ses.Write(approval.SelectKeys); err != nil {
		return err
	}
	repainted := func() (bool, error) { return len(ses.Output()) > selected, nil }
	if err = pollUntil(timeout, stubPollInterval, repainted, func() error {
		return fmt.Errorf("the dialog did not repaint after the select keys; output: %s", ses.OutputTail())
	}); err != nil {
		return err
	}
	if err = waitOutputQuiet(ses, scaled(dialogSettle), timeout); err != nil {
		return err
	}
	confirmed := len(ses.Output())
	if err = ses.Write(approval.ConfirmKeys); err != nil {
		return err
	}
	_, err = waitForFirstMarker(ses, []string{readyMarker}, confirmed, timeout)
	return err
}

// dialogSettle is how long a dialog's output must stay unchanged to count as
// fully painted.
const dialogSettle = 300 * time.Millisecond

// waitOutputQuiet waits until the session's output has not grown for quiet.
func waitOutputQuiet(ses *driver.Session, quiet, timeout time.Duration) error {
	seen, since := len(ses.Output()), time.Now()
	settled := func() (bool, error) {
		if current := len(ses.Output()); current != seen {
			seen, since = current, time.Now()
		}
		return time.Since(since) >= quiet, nil
	}
	return pollUntil(timeout, stubPollInterval, settled, func() error {
		return fmt.Errorf("the output did not settle within %s; output: %s", timeout, ses.OutputTail())
	})
}

// StepAssertTurnCarriesLoginKeySecret checks that the harness's turns carried
// the moved key's secret: the placeholder a learned secret declares, which msb
// forwards unchanged to the stub, a passthrough host rather than the secret's.
func StepAssertTurnCarriesLoginKeySecret() Step {
	return AsCheck(Step{Name: "the turn carries the moved key's secret", Run: func(c *Context) error {
		route, err := envRoute(c)
		if err != nil {
			return err
		}
		if c.Stub == nil {
			return errors.New("no stub provider on the context; seed it first")
		}
		placeholder := envsecret.PlaceholderFor(exposedLoginKeys[c.Agent].envVar)
		return loginKeyTurnProblem(c.Stub.Requests(), route.Header, placeholder)
	}})
}

// loginKeyTurnProblem requires at least one turn and every turn to carry
// placeholder in header.
func loginKeyTurnProblem(requests []StubRequest, header, placeholder string) error {
	turns := 0
	for _, request := range requests {
		if !isTurnRequest(request) {
			continue
		}
		turns++
		if !request.HasCredential(header, placeholder) {
			return fmt.Errorf("a turn did not carry the moved key's secret placeholder in %s (value withheld)", header)
		}
	}
	if turns == 0 {
		return errors.New("no turn reached the stub")
	}
	return nil
}

// envRoute is the journey harness's env route for its moved login key.
func envRoute(c *Context) (loginKeyEnvRoute, error) {
	store, ok := exposedLoginKeys[c.Agent]
	if !ok || store.envRoute == nil {
		return loginKeyEnvRoute{}, fmt.Errorf("%s reads no moved login key from its environment", c.Agent)
	}
	return *store.envRoute, nil
}
