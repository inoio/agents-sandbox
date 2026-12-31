package journeys

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// serveOnlyURLPrefix introduces the launcher's serve-only connect line.
const serveOnlyURLPrefix = "Connect a client to: "

// serveOnlyDrainGrace bounds the wait for the output a stopped launcher wrote
// just before exiting.
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="a flush ceiling, not a contract; the read loop usually ends at the exit"
const serveOnlyDrainGrace = 2 * time.Second

// serveOnlyProbeTimeout bounds the host's probe of the published port.
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="a probe ceiling against a loopback port, not a contract; the daemon answers immediately"
const serveOnlyProbeTimeout = 10 * time.Second

// StepWaitServeURL waits for the launcher's serve-only connect line and stores
// the URL on the context, so a later step probes the address the launcher
// actually handed out.
func StepWaitServeURL() Step {
	return Step{Name: "the launcher publishes a serve-only URL", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err = ses.WaitForMarker(serveOnlyURLPrefix, c.scaled(stubTurnTimeout)); err != nil {
			return fmt.Errorf("the serve-only URL did not appear: %w", err)
		}
		url, err := serveOnlyURL(string(ses.Output()), daemonAuthHint(c))
		if err != nil {
			return err
		}
		c.ServeURL = url
		return nil
	}}
}

// daemonAuthHint is the harness's serve-daemon auth hint, or empty when its
// profile declares no daemon.
func daemonAuthHint(c *Context) string {
	profile, ok := agent.Lookup(c.Agent)
	if !ok {
		return ""
	}
	daemon, ok := agent.AsDaemonProvider(profile)
	if !ok {
		return ""
	}
	return daemon.DaemonAuthHint()
}

// serveOnlyURL extracts the published URL and requires the message to carry the
// daemon's auth hint when the harness declares one: a client can only connect
// with the right credential, so the launcher has to name it.
func serveOnlyURL(output, authHint string) (string, error) {
	url, err := serveURLIn(output)
	if err != nil {
		return "", err
	}
	// No `authHint != ""` operand: markerText of an empty hint is empty, and
	// every string contains "", so the check already passes when no hint is
	// declared.
	if !strings.Contains(driver.MarkerText(output), driver.MarkerText(authHint)) {
		return "", fmt.Errorf("the serve-only message omits the daemon's auth hint %q", authHint)
	}
	return url, nil
}

// serveURLIn returns the first http(s) URL printed after the connect prefix. It
// reads the ANSI-stripped output rather than driver.MarkerText, which drops
// every whitespace character and would run the URL into the line that follows.
func serveURLIn(output string) (string, error) {
	plain := driver.StripANSI([]byte(output))
	_, rest, ok := strings.Cut(plain, serveOnlyURLPrefix)
	if !ok {
		return "", errors.New("no serve-only connect line in the launcher output")
	}
	line, _, _ := strings.Cut(rest, "\n")
	url := strings.TrimSpace(line)
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return "", fmt.Errorf("the serve-only line holds no URL: %q", line)
	}
	return url, nil
}

// StepAssertServeURLReachable probes the published URL from the host: the
// launcher binds loopback, so any HTTP answer — even the daemon's auth refusal
// — proves the port is published and a client can reach the agent. A connection
// error is the failure.
func StepAssertServeURLReachable() Step {
	return AsCheck(Step{Name: "the serve-only URL answers on the host", Run: func(c *Context) error {
		if c.ServeURL == "" {
			return errors.New("no serve-only URL on the context; wait for it first")
		}
		status, err := probeServeURL(c.ServeURL, nil)
		if err != nil {
			return err
		}
		c.TB.Logf("serve-only probe %s answered %d", c.ServeURL, status)
		return nil
	}})
}

// serveAuthProbePath is the opencode2 daemon's server-info route, which its
// basic auth guards; the launcher's own health probe reads it too.
const serveAuthProbePath = "/api/info"

// serveCredentialPattern matches the credential a mandatory-auth hint names.
var serveCredentialPattern = regexp.MustCompile(`user "([^"]+)" with password "([^"]+)"`)

// serveCredential is a basic-auth credential the serve-only message names.
type serveCredential struct {
	user     string
	password string
}

// serveCredentialIn returns the credential the serve-only output names, read
// from the ANSI-stripped output as a client's user would copy it.
func serveCredentialIn(output string) (serveCredential, error) {
	match := serveCredentialPattern.FindStringSubmatch(driver.StripANSI([]byte(output)))
	if match == nil {
		return serveCredential{}, errors.New("the serve-only message names no basic-auth credential")
	}
	return serveCredential{user: match[1], password: match[2]}, nil
}

// StepAssertServeURLRequiresAuth checks the published daemon's basic auth from
// the host: a request without a credential is refused with 401, and one with
// the credential the launcher's message names is answered with 200, so the
// message hands a client exactly what the daemon accepts.
func StepAssertServeURLRequiresAuth() Step {
	return AsCheck(Step{
		Name: "the serve-only URL refuses a client without the printed credential and accepts it",
		Run: func(c *Context) error {
			ses, err := session(c)
			if err != nil {
				return err
			}
			credential, err := serveCredentialIn(string(ses.Output()))
			if err != nil {
				return err
			}
			return checkServeAuth(c.ServeURL+serveAuthProbePath, credential)
		},
	})
}

// checkServeAuth probes url without and with credential and requires a 401 and
// then a 200.
func checkServeAuth(url string, credential serveCredential) error {
	status, err := probeServeURL(url, nil)
	if err != nil {
		return err
	}
	if status != http.StatusUnauthorized {
		return fmt.Errorf("%s without a credential answered %d, want %d", url, status, http.StatusUnauthorized)
	}
	status, err = probeServeURL(url, &credential)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("%s with the printed credential answered %d, want %d", url, status, http.StatusOK)
	}
	return nil
}

// probeServeURL requests url from the host, with credential as basic auth when
// it is non-nil, and returns the answer's status.
func probeServeURL(url string, credential *serveCredential) (int, error) {
	client := &http.Client{
		Timeout: serveOnlyProbeTimeout,
		//testenv:allow the serve-only probe dials the launcher's own loopback binding
		Transport: &http.Transport{Proxy: nil},
	}
	ctx, cancel := context.WithTimeout(context.Background(), serveOnlyProbeTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the status is not read when the error is set"
		return 0, fmt.Errorf("build the probe for %s: %w", url, err)
	}
	if credential != nil {
		request.SetBasicAuth(credential.user, credential.password)
	}
	response, err := client.Do(request)
	if err != nil {
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the status is not read when the error is set"
		return 0, fmt.Errorf("probing %s from the host: %w", url, err)
	}
	_ = response.Body.Close()
	return response.StatusCode, nil
}

// serveStop is one way a user or a supervisor stops a serve-only run.
type serveStop struct {
	// name completes the step name: "the user stops serving <name>".
	name string
	stop func(*driver.Session) error
}

var (
	// serveStopCtrlD is the key the serve-only message offers a terminal stdin.
	serveStopCtrlD = serveStop{name: "with Ctrl-D", stop: func(ses *driver.Session) error {
		return ses.Write([]byte{driver.CtrlD})
	}}
	// serveStopCtrlC is the interrupt key, which the terminal turns into a
	// SIGINT to the launcher's process group.
	serveStopCtrlC = serveStop{name: "with Ctrl-C", stop: func(ses *driver.Session) error {
		return ses.Write([]byte{driver.CtrlC})
	}}
	// serveStopSIGTERM is a supervisor's stop: SIGTERM to the launcher alone.
	serveStopSIGTERM = serveStop{name: "with SIGTERM", stop: func(ses *driver.Session) error {
		return ses.Signal(syscall.SIGTERM)
	}}
)

// reapFailedWarning starts the warning the launcher prints when its teardown
// cannot reap the VM it served from.
const reapFailedWarning = "reap failed"

// StepStopServeOnly stops a serve-only run the way stop names and waits for the
// launcher to exit 0: every documented stop tears the run down cleanly. The run
// must still be serving when the stop is sent, so an exit of its own does not
// pass for the stop's, and the teardown must not warn that it failed to reap.
func StepStopServeOnly(stop serveStop) Step {
	return Step{Name: "the user stops serving " + stop.name + " and the launcher exits 0", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if ses.HasExited() {
			return fmt.Errorf("the serve-only run exited (%s) before the stop %s", ses.ExitStatus(), stop.name)
		}
		if err = stop.stop(ses); err != nil {
			return fmt.Errorf("stop the serve-only run %s: %w", stop.name, err)
		}
		code, err := ses.WaitExit(c.scaled(stubTurnTimeout))
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("the launcher exited %d after a stop %s, want 0", code, stop.name)
		}
		// gomutants:disable-next-line STATEMENT_REMOVE reason="the flush races the exit: the read loop usually ends with it, so a test cannot tell a drained from an undrained output"
		ses.DrainOutput(c.scaled(serveOnlyDrainGrace))
		if strings.Contains(driver.MarkerText(string(ses.Output())), driver.MarkerText(reapFailedWarning)) {
			return fmt.Errorf("the stop %s left a reap failure: %s", stop.name, ses.OutputTail())
		}
		return nil
	}}
}
