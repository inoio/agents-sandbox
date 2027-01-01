package journeys

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestBrowserCallbackStepSendsTheProviderSpecificParameters(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Query().Get("client_id") != "journeys-client" ||
			request.URL.Query().Get("state") != "state" || request.URL.Query().Get("code") != loginCallbackCode {
			http.Error(writer, "invalid callback", http.StatusBadRequest)
			return
		}
		_, _ = writer.Write([]byte("callback accepted"))
	}))
	t.Cleanup(server.Close)
	callback, err := url.Parse(server.URL + "/auth/callback")
	if err != nil {
		t.Fatal(err)
	}
	tb := &recordingTB{}
	c := &Context{
		TB: tb, Agent: piAgentName, Harness: Harnesses[piAgentName],
		Login: &LoginLink{Callback: callback, State: "state"},
	}
	if err := StepBrowserReturnsToCallback().Run(c); err != nil {
		t.Fatal(err)
	}
	if c.Callback.Status != http.StatusOK || c.Callback.Body != "callback accepted" {
		t.Fatalf("callback = %+v, want the provider's accepted response", c.Callback)
	}
	want := `the forwarder answered 200 (text/plain; charset=utf-8): "callback accepted"`
	if diff := cmp.Diff([]string{want}, tb.logs); diff != "" {
		t.Errorf("logs mismatch (-want +got):\n%s", diff)
	}
}

// TestStepBrowserReturnsToCallbackReportsAnUnreadableAnswer pins that a
// callback whose answer cannot be read fails the step with the read error:
// the step must not keep the nil answer as the journey's callback. The
// hijacked response declares more body than it sends, so the answer read
// fails at once and the error path runs without the dial retry budget.
func TestStepBrowserReturnsToCallbackReportsAnUnreadableAnswer(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		conn, _, err := writer.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack the callback connection: %v", err)
			return
		}
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 40\r\n\r\nshort"))
		_ = conn.Close()
	}))
	t.Cleanup(server.Close)
	callback, err := url.Parse(server.URL + "/auth/callback")
	if err != nil {
		t.Fatal(err)
	}
	c := &Context{
		TB: t, Agent: piAgentName, Harness: Harnesses[piAgentName],
		Login: &LoginLink{Callback: callback, State: "state"},
	}
	err = StepBrowserReturnsToCallback().Run(c)
	if err == nil || !strings.Contains(err.Error(), "read the callback answer") {
		t.Fatalf("error = %v, want the unreadable callback answer named", err)
	}
	if c.Callback != nil {
		t.Errorf("callback = %+v, want none for a failed answer", c.Callback)
	}
}

func TestStepBrowserReturnsToCallbackRequiresALoginLink(t *testing.T) {
	t.Parallel()
	c := &Context{TB: t, Agent: piAgentName, Harness: Harnesses[piAgentName]}

	err := StepBrowserReturnsToCallback().Run(c)

	if err == nil || !strings.Contains(err.Error(), "no login link on the context") {
		t.Errorf("error = %v, want the missing login link named", err)
	}
}

func TestStepAssertLoginLinkOpenedRequiresTheConfiguredCallbackPort(t *testing.T) {
	t.Parallel()
	linkWithPort := func(port string) string {
		return "https://auth.example.test/oauth/authorize?" + url.Values{
			"redirect_uri": {"http://localhost:" + port + "/callback"},
			"state":        {"the-state"},
		}.Encode()
	}
	for _, tc := range []struct {
		name           string
		linkPort       string
		configuredPort int
		wantError      bool
	}{
		{name: "configured port matches", linkPort: "45123", configuredPort: 45123},
		{name: "default port instead of configured", linkPort: "3000", configuredPort: 45123, wantError: true},
		{name: "no configured port", linkPort: "3000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			browser, err := newHostBrowser(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(browser.log, []byte(linkWithPort(tc.linkPort)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			c := &Context{
				TB:                t,
				Agent:             ohMyPiAgentName,
				Harness:           Harnesses[ohMyPiAgentName],
				Browser:           browser,
				Session:           sessionPrinting(t, "ready"),
				OAuthCallbackPort: tc.configuredPort,
			}
			err = StepAssertLoginLinkOpened().Run(c)
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "configured callback port") ||
					!strings.Contains(err.Error(), "45123") {
					t.Fatalf("error = %v, want the configured-port mismatch that names 45123", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if c.Login == nil || c.Login.Callback.Port() != tc.linkPort {
				t.Errorf("login = %+v, want the link on port %s", c.Login, tc.linkPort)
			}
		})
	}
}

func TestStepLaunchLoginUsesShellWithoutTUIArguments(t *testing.T) {
	t.Parallel()
	for name, command := range map[string]string{
		codexAgentName:      "codex login",
		claudeCodeAgentName: "claude auth login",
		opencode2AgentName:  opencode2OnLoadedServer("opencode2 auth login openai --method chatgpt-browser"),
		piAgentName:         "pi auth login openai",
		ohMyPiAgentName:     "omp login openai-codex",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := shellLoginContext(t, name, command)
			if err := StepLaunchLogin().Run(c); err != nil {
				t.Fatal(err)
			}
			assertShellLoginExited(t, c)
		})
	}
}

func TestStoredLoginStepSkipsAdaptersThatCannotStoreALogin(t *testing.T) {
	t.Parallel()
	c := &Context{TB: t, Agent: piAgentName, Harness: piFamilyHarness(piModelsPath)}
	ran := false
	step := whenStoredLogin(Step{Name: "test", Run: func(*Context) error { ran = true; return nil }})
	if err := step.Run(c); err != nil {
		t.Fatalf("stored-login step: %v", err)
	}
	if ran {
		t.Fatal("the step ran for an adapter that cannot store a login")
	}
}

func TestStoredLoginStepRequiresStoredLoginChecks(t *testing.T) {
	t.Parallel()
	apiKey := func(string) string { return "codex login --with-api-key" }
	for name, login := range map[string]*LoginFacts{
		"neither status nor sign-in marker": {StoreLogin: apiKey},
		"no status":                         {StoreLogin: apiKey, SignInMarker: "Sign in with ChatGPT"},
		"no sign-in marker":                 {StoreLogin: apiKey, Status: "codex login status"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &Context{TB: t, Agent: codexAgentName, Harness: Harness{Login: login}}
			err := whenStoredLogin(Step{Name: "test", Run: func(*Context) error {
				t.Fatal("the step ran with incomplete facts")
				return nil
			}}).Run(c)
			if err == nil || !strings.Contains(err.Error(), "lacks stored-login checks") {
				t.Fatalf("stored-login step error = %v, want missing status/sign-in facts", err)
			}
			if c.Session != nil {
				t.Error("the step started a client before its facts were complete")
			}
		})
	}
}

func TestLoginStepsRequireLoginFacts(t *testing.T) {
	t.Parallel()
	callback, err := url.Parse("http://127.0.0.1:1/auth/callback")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		step Step
		ctx  *Context
	}{
		"launch login": {
			step: StepLaunchLogin(),
			ctx:  &Context{TB: t, Agent: codexAgentName, Harness: Harness{Login: &LoginFacts{}}},
		},
		"browser returns to callback": {
			step: StepBrowserReturnsToCallback(),
			ctx:  &Context{TB: t, Agent: codexAgentName, Harness: Harness{}, Login: &LoginLink{Callback: callback}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := tc.step.Run(tc.ctx)
			if err == nil || !strings.Contains(err.Error(), "no browser-login command") &&
				!strings.Contains(err.Error(), "declares no login facts") {
				t.Fatalf("error = %v, want the missing-facts refusal", err)
			}
		})
	}

	ran := false
	step := whenStoredLogin(Step{Name: "test", Run: func(*Context) error { ran = true; return nil }})
	if err := step.Run(&Context{TB: t, Agent: codexAgentName, Harness: Harness{}}); err == nil ||
		!strings.Contains(err.Error(), "declares no login facts") {
		t.Fatalf("stored-login step error = %v, want the missing-login-facts error", err)
	}
	if ran {
		t.Fatal("the stored-login step ran without login facts")
	}
}

func TestStoredLoginStepsPreserveCheckFailuresAndContinueToQuit(t *testing.T) {
	t.Parallel()
	var ran []string
	journey := Journey{Name: "persistence", Steps: []Step{
		whenStoredLogin(Then(AsCheck(recordStep("stored status", &ran, errors.New("missing login"))))),
		whenStoredLogin(When(recordStep("relaunch", &ran, nil))),
		whenStoredLogin(Then(AsCheck(recordStep("signed in", &ran, errors.New("sign-in screen"))))),
		whenStoredLogin(When(recordStep("quit", &ran, nil))),
	}}
	tb := &recordingTB{}
	runJourney(tb, &Context{Harness: codexHarness}, journey, fixedClock())
	if cmp.Diff([]string{"stored status", "relaunch", "signed in", "quit"}, ran) != "" ||
		len(tb.errors) != 2 || len(tb.fatals) != 0 {
		t.Fatalf("ran %v, errors %v, fatals %v; want both failed checks and the final quit", ran, tb.errors, tb.fatals)
	}
}
