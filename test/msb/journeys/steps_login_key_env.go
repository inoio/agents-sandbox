package journeys

import (
	"errors"
	"fmt"
	"strings"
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
// only one it can send. The secret is scoped to the provider's host while the
// stub is not, so the turn also proves the blanket placeholder passthrough:
// msb forwards the guest placeholder to the stub instead of blocking it.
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
			return driver.SeedLauncherEnv(c.Home, vars)
		},
	}
}

// StepAssertEnvKeyTakenWithoutAsking waits for the harness's TUI and checks the
// key-approval dialog never showed: agents-sandbox pre-approves the
// ${ANTHROPIC_API_KEY} placeholder, so the key the secret injects is taken
// directly, and the question that used to preselect "No" does not come back.
// The failure quotes the tail, so it names the dialog it saw.
func StepAssertEnvKeyTakenWithoutAsking() Step {
	return AsCheck(Step{
		Name: "the harness takes the moved key without asking",
		Run: func(c *Context) error {
			route, err := envRoute(c)
			if err != nil {
				return err
			}
			ses, err := session(c)
			if err != nil {
				return err
			}
			if err := ses.WaitForMarker(c.Spec.ReadyMarker, c.scaled(c.Spec.ReadyTimeout())); err != nil {
				return fmt.Errorf("the harness never became ready without the key question: %w", err)
			}
			question := driver.MarkerText(route.Approval.Marker)
			if question != "" && strings.Contains(driver.MarkerText(string(ses.Output())), question) {
				return fmt.Errorf(
					"the harness still asked to approve the key agents-sandbox pre-approved:\n%s",
					ses.OutputTail(),
				)
			}
			return nil
		},
	})
}

// answerKeyApproval sends the dialog's select keys once the dialog shows and
// its paint has settled, and its confirm keys once the harness repainted and
// settled again, so the harness handles each on its own: a confirm read with
// the select keys, or before them, would pick the preselected option. It then
// waits for the then marker that follows the dialog.
func answerKeyApproval(c *Context, approval keyApproval, thenMarker string, timeout time.Duration) error {
	ses, err := session(c)
	if err != nil {
		return err
	}
	if err = ses.WaitForMarker(approval.Marker, timeout); err != nil {
		return fmt.Errorf("the key approval dialog never showed: %w", err)
	}
	if err = waitOutputQuiet(ses, c.scaled(dialogSettle), timeout); err != nil {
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
	if err = waitOutputQuiet(ses, c.scaled(dialogSettle), timeout); err != nil {
		return err
	}
	confirmed := len(ses.Output())
	if err = ses.Write(approval.ConfirmKeys); err != nil {
		return err
	}
	_, err = waitForFirstMarker(ses, []string{thenMarker}, confirmed, timeout)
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
	return pollUntil(timeout, min(stubPollInterval, quiet), settled, func() error {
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
