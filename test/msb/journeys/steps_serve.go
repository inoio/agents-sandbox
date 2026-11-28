package journeys

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// serveOnlyURLPrefix introduces the launcher's serve-only connect line.
const serveOnlyURLPrefix = "Connect a client to: "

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
		if err = ses.WaitForMarker(serveOnlyURLPrefix, scaled(stubTurnTimeout)); err != nil {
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
		client := &http.Client{
			Timeout: serveOnlyProbeTimeout,
			//testenv:allow the serve-only probe dials the launcher's own loopback binding
			Transport: &http.Transport{Proxy: nil},
		}
		ctx, cancel := context.WithTimeout(context.Background(), serveOnlyProbeTimeout)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.ServeURL, nil)
		if err != nil {
			return fmt.Errorf("build the probe for %s: %w", c.ServeURL, err)
		}
		response, err := client.Do(request)
		if err != nil {
			return fmt.Errorf("probing %s from the host: %w", c.ServeURL, err)
		}
		defer func() { _ = response.Body.Close() }()
		c.TB.Logf("serve-only probe %s answered %d", c.ServeURL, response.StatusCode)
		return nil
	}})
}

// StepStopServeOnly stops a serve-only run with the key its own message offers a
// terminal stdin (Ctrl-D) and waits for the launcher to exit 0.
func StepStopServeOnly() Step {
	return Step{Name: "the user stops serving and the launcher exits 0", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err = ses.Write([]byte{driver.CtrlD}); err != nil {
			return fmt.Errorf("stop the serve-only run: %w", err)
		}
		code, err := ses.WaitExit(scaled(stubTurnTimeout))
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("the launcher exited %d, want 0", code)
		}
		return nil
	}}
}
