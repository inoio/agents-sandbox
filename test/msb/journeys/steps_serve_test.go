package journeys

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestServeOnlyJourneyPublishesProbesAndStops(t *testing.T) {
	t.Parallel()
	if serveOnlyJourney.Name != "serve-only" {
		t.Fatalf("journey name = %q", serveOnlyJourney.Name)
	}
	var names []string
	for _, step := range serveOnlyJourney.Steps {
		names = append(names, step.Name)
	}
	steps := strings.Join(names, "\n")
	for _, want := range []string{
		"project of its own",
		"--serve-only",
		"publishes a serve-only URL",
		"answers on the host",
		"refuses a client without the printed credential",
		"stops serving with Ctrl-D",
		"stops serving with SIGTERM",
		"stops serving with Ctrl-C",
	} {
		if !strings.Contains(steps, want) {
			t.Errorf("no step naming %q in:\n%s", want, steps)
		}
	}
	if launches := strings.Count(steps, "--serve-only"); launches != 3 {
		t.Errorf("serve-only launches = %d, want one per stop", launches)
	}
	if len(serveOnlyJourney.Harnesses) != 1 || serveOnlyJourney.Harnesses[0] != opencode2AgentName {
		t.Fatalf("harnesses = %v, want opencode2 only", serveOnlyJourney.Harnesses)
	}
}

func TestServeCredentialInReadsThePrintedCredential(t *testing.T) {
	t.Parallel()
	hint := opencode2Hint()
	got, err := serveCredentialIn("\x1b[1m" + serveOnlyURLPrefix + "http://127.0.0.1:1\n\n" + hint + "\x1b[0m\n")
	if err != nil || got.user == "" || !strings.Contains(hint, `user "`+got.user+`" with password "`+got.password+`"`) {
		t.Fatalf("credential = %+v (%v), want the one %q names", got, err, hint)
	}
	got, err = serveCredentialIn(`connect as user "alice" with password "secret".`)
	if err != nil || got != (serveCredential{user: "alice", password: "secret"}) {
		t.Fatalf("credential = %+v (%v), want alice:secret", got, err)
	}
	if _, err := serveCredentialIn(serveOnlyURLPrefix + "http://127.0.0.1:1\n"); err == nil {
		t.Error("a message without a credential: got nil error")
	}
}

// opencode2Hint is the auth hint the opencode2 profile prints.
func opencode2Hint() string {
	profile, _ := agent.Lookup(opencode2AgentName)
	daemon, _ := agent.AsDaemonProvider(profile)
	return daemon.DaemonAuthHint()
}

// basicAuthServer answers 200 to the credential user:password and 401 to any
// other request, as opencode2's daemon does on its guarded routes.
func basicAuthServer(t *testing.T, user, password string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		gotUser, gotPassword, ok := request.BasicAuth()
		if !ok || gotUser != user || gotPassword != password {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		writer.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestCheckServeAuthRequiresARefusalAndAnAcceptance(t *testing.T) {
	t.Parallel()
	credential := serveCredential{user: "opencode", password: "opencode"}
	if err := checkServeAuth(basicAuthServer(t, "opencode", "opencode").URL, credential); err != nil {
		t.Fatalf("a daemon guarding the printed credential: %v", err)
	}
	err := checkServeAuth(basicAuthServer(t, "opencode", "other").URL, credential)
	if err == nil || !strings.Contains(err.Error(), "with the printed credential answered 401") {
		t.Errorf("a daemon refusing the printed credential: %v", err)
	}
	open := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(open.Close)
	err = checkServeAuth(open.URL, credential)
	if err == nil || !strings.Contains(err.Error(), "without a credential answered 200") {
		t.Errorf("an unguarded daemon: %v", err)
	}
	hangUp := hangUpServer(t)
	err = checkServeAuth(hangUp.URL, credential)
	var transportErr *url.Error
	if !errors.As(err, &transportErr) || !strings.Contains(err.Error(), "probing "+hangUp.URL+" from the host") {
		t.Errorf("a daemon that hangs up: %v, want the wrapped transport error", err)
	}
	err = checkServeAuth("http://[", credential)
	if !errors.As(err, &transportErr) || !strings.Contains(err.Error(), "build the probe") {
		t.Errorf("an unparsable URL: %v, want the wrapped parse error", err)
	}
	refusesThenHangsUp := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if _, _, ok := request.BasicAuth(); !ok {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		if connection, _, hijackErr := http.NewResponseController(writer).Hijack(); hijackErr == nil {
			_ = connection.Close()
		}
	}))
	t.Cleanup(refusesThenHangsUp.Close)
	err = checkServeAuth(refusesThenHangsUp.URL, credential)
	if err == nil || !strings.Contains(err.Error(), "probing") {
		t.Errorf("a daemon that hangs up on the credentialed probe: %v, want the transport error", err)
	}
}

// hangUpServer closes every connection without answering, so a probe of it
// fails in transport.
func hangUpServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		connection, _, err := http.NewResponseController(writer).Hijack()
		if err == nil {
			_ = connection.Close()
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestStepAssertServeURLRequiresAuthReadsTheSessionsCredential(t *testing.T) {
	t.Parallel()
	credential, err := serveCredentialIn(opencode2Hint())
	if err != nil {
		t.Fatal(err)
	}
	server := basicAuthServer(t, credential.user, credential.password)
	ses := driver.MustStartUnderPTY(
		t,
		"",
		nil,
		"/bin/sh",
		"-c",
		"printf '%s\\n' "+shellQuote(opencode2Hint())+"; sleep 30",
	)
	t.Cleanup(ses.Close)
	if err := ses.WaitForMarker(`password "`, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	c := &Context{TB: t, Session: ses, ServeURL: strings.TrimSuffix(server.URL, "/")}

	if err := StepAssertServeURLRequiresAuth().Run(c); err != nil {
		t.Fatalf("a daemon accepting the printed credential: %v", err)
	}
	c.ServeURL = strings.TrimSuffix(basicAuthServer(t, credential.user, "other").URL, "/")
	if err := StepAssertServeURLRequiresAuth().Run(c); err == nil || !strings.Contains(err.Error(), "answered 401") {
		t.Errorf("a daemon refusing the printed credential: %v", err)
	}
	noCredential := driver.MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", "echo served; sleep 30")
	t.Cleanup(noCredential.Close)
	if err := noCredential.WaitForMarker("served", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	err = StepAssertServeURLRequiresAuth().Run(&Context{TB: t, Session: noCredential, ServeURL: c.ServeURL})
	if err == nil || !strings.Contains(err.Error(), "names no basic-auth credential") {
		t.Errorf("a message without a credential: %v", err)
	}
	if err := StepAssertServeURLRequiresAuth().Run(&Context{TB: t}); err == nil {
		t.Error("no session: got nil error")
	}
}

func TestStepStopServeOnlyRequiresACleanExit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stop serveStop
		// script exits 0 on the stop it is told to expect and 1 on any other.
		script string
	}{
		{serveStopCtrlD, "echo ready; cat >/dev/null; exit 0"},
		{serveStopCtrlC, "trap 'exit 0' INT; echo ready; while :; do sleep 0.1; done"},
		{serveStopSIGTERM, "trap 'exit 0' TERM; trap 'exit 1' INT; echo ready; while :; do sleep 0.1; done"},
	} {
		t.Run(tc.stop.name, func(t *testing.T) {
			t.Parallel()
			ses := driver.MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", tc.script)
			t.Cleanup(ses.Close)
			if err := ses.WaitForMarker("ready", 5*time.Second); err != nil {
				t.Fatal(err)
			}

			if err := StepStopServeOnly(tc.stop).Run(&Context{TB: t, Session: ses}); err != nil {
				t.Fatalf("stop %s: %v", tc.stop.name, err)
			}
		})
	}

	ses := driver.MustStartUnderPTY(
		t,
		"",
		nil,
		"/bin/sh",
		"-c",
		"trap 'exit 3' TERM; echo ready; while :; do sleep 0.1; done",
	)
	t.Cleanup(ses.Close)
	if err := ses.WaitForMarker("ready", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	err := StepStopServeOnly(serveStopSIGTERM).Run(&Context{TB: t, Session: ses})
	if err == nil || !strings.Contains(err.Error(), "exited 3") {
		t.Errorf("a non-zero exit: %v", err)
	}

	exitedEarly := driver.MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", "exit 0")
	t.Cleanup(exitedEarly.Close)
	if _, err := exitedEarly.WaitExit(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	err = StepStopServeOnly(serveStopCtrlD).Run(&Context{TB: t, Session: exitedEarly})
	if err == nil || !strings.Contains(err.Error(), "before the stop") {
		t.Errorf("a run that exited on its own: %v", err)
	}

	reapFails := driver.MustStartUnderPTY(t, "", nil, "/bin/sh", "-c",
		"trap 'echo \"Warning: reap failed: boom\"; exit 0' TERM; echo ready; while :; do sleep 0.1; done")
	t.Cleanup(reapFails.Close)
	if err := reapFails.WaitForMarker("ready", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	err = StepStopServeOnly(serveStopSIGTERM).Run(&Context{TB: t, Session: reapFails})
	if err == nil || !strings.Contains(err.Error(), "reap failure") {
		t.Errorf("a teardown that failed to reap: %v", err)
	}
	if err := StepStopServeOnly(serveStopCtrlD).Run(&Context{TB: t}); err == nil {
		t.Error("no session: got nil error")
	}

	unsent := driver.MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", "echo ready; sleep 30")
	t.Cleanup(unsent.Close)
	if err := unsent.WaitForMarker("ready", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	ptyGone := errors.New("pty gone")
	failing := serveStop{name: "with a broken key", stop: func(*driver.Session) error { return ptyGone }}
	err = StepStopServeOnly(failing).Run(&Context{TB: t, Session: unsent})
	if !errors.Is(err, ptyGone) {
		t.Errorf("a stop that cannot be sent: %v", err)
	}
}

func TestServeURLRequiresTheDaemonsAuthHint(t *testing.T) {
	t.Parallel()
	const url = "http://127.0.0.1:4096"
	const hint = `The server requires basic auth: connect as user "opencode" with password "x".`
	message := serveOnlyURLPrefix + url + "\n\n" + hint + "\nPress Ctrl-D to stop serving.\n"
	if got, err := serveOnlyURL(message, hint); err != nil || got != url {
		t.Fatalf("url = %q (%v), want %q", got, err, url)
	}
	if _, err := serveOnlyURL(message, ""); err != nil {
		t.Fatalf("no hint declared: %v", err)
	}
	// The hint is matched through driver.MarkerText, so a message whose spaces
	// are painted by cursor moves still counts.
	if _, err := serveOnlyURL(serveOnlyURLPrefix+url+"\n", hint); err == nil {
		t.Error("a message without the hint: got nil error")
	}
	if _, err := serveOnlyURL(hint+"\n"+url+"\n", hint); err == nil {
		t.Error("a hint without the connect line: got nil error")
	}
}

func TestServeURLExtraction(t *testing.T) {
	t.Parallel()
	const want = "http://127.0.0.1:4096"
	for name, output := range map[string]string{
		"alone":       "Checking project VM ✓\n" + serveOnlyURLPrefix + want + "\n\nPress Ctrl-D to stop serving.\n",
		"with repair": "\x1b[2K" + serveOnlyURLPrefix + want + "\n",
		"https":       serveOnlyURLPrefix + "https://127.0.0.1:4096\n",
	} {
		wantURL := want
		if name == "https" {
			wantURL = "https://127.0.0.1:4096"
		}
		if got, err := serveURLIn(output); err != nil || got != wantURL {
			t.Errorf("%s: url = %q (%v), want %q", name, got, err, wantURL)
		}
	}
	for name, tc := range map[string]struct {
		output   string
		wantText string
	}{
		"no line":  {output: "Checking project VM ✓\n", wantText: "no serve-only connect line"},
		"no url":   {output: serveOnlyURLPrefix + "not-a-url\n", wantText: "holds no URL"},
		"empty":    {output: "", wantText: "no serve-only connect line"},
		"deferred": {output: "The agent server is not reachable from the host: the running VM has no serve binding to keep.\n", wantText: "no serve-only connect line"},
	} {
		got, err := serveURLIn(tc.output)
		if err == nil || !strings.Contains(err.Error(), tc.wantText) {
			t.Errorf("%s: url = %q, error = %v; want an error naming %q", name, got, err, tc.wantText)
		}
	}
}
