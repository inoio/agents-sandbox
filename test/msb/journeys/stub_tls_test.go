package journeys

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A journey with a TLS stub provisions its CA through the home: manifest and
// points the harness at it through the env file; without one it does neither.
func TestStubCAReachesTheHomeAndTheEnvOnlyWithATLSStub(t *testing.T) {
	t.Parallel()
	for _, useTLS := range []bool{true, false} {
		home := t.TempDir()
		c := &Context{TB: t, Agent: claudeCodeAgentName, Harness: claudeCodeHarness, Home: home}
		oauth, err := StartStubOAuthServer(t, useTLS)
		if err != nil {
			t.Fatal(err)
		}
		c.OAuth = oauth
		if err := StepSeedStub().Run(c); err != nil {
			t.Fatal(err)
		}
		if err := StepConfigureLauncherEnv().Run(c); err != nil {
			t.Fatal(err)
		}
		config, err := os.ReadFile(filepath.Join(home, "config", "agents-sandbox", "config.json"))
		if err != nil {
			t.Fatal(err)
		}
		env, err := os.ReadFile(filepath.Join(home, "config", "agents-sandbox", "env"))
		if err != nil {
			t.Fatal(err)
		}
		inManifest := strings.Contains(string(config), stubCAHomePath)
		inEnv := strings.Contains(string(env), stubCAEnv+"="+stubCAGuestPath)
		if inManifest != useTLS || inEnv != useTLS {
			t.Errorf("TLS %v: CA in the manifest %v, in the env %v; want both %v", useTLS, inManifest, inEnv, useTLS)
		}
	}
}

// A plain-HTTP stub has no CA and no roots to trust.
func TestPlainStubHasNoCA(t *testing.T) {
	t.Parallel()
	stub, err := StartStubOAuthServer(t, false)
	if err != nil {
		t.Fatal(err)
	}
	if stub.CAPEM() != nil || stub.rootCAs() != nil {
		t.Error("a plain-HTTP stub reports a CA")
	}
}

// stubCA prefers an HTTPS model stub's CA, then the OAuth stub's, and reports
// nil when neither has one.
func TestStubCAPrefersTheModelStubThenTheOAuthStub(t *testing.T) {
	t.Parallel()
	plainStub := startTestStub(t)
	tlsStub, err := StartTLSStubProvider(t)
	if err != nil {
		t.Fatal(err)
	}
	plainOAuth, err := StartStubOAuthServer(t, false)
	if err != nil {
		t.Fatal(err)
	}
	tlsOAuth, err := StartStubOAuthServer(t, true)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		context *Context
		want    []byte
	}{
		"neither stub":              {&Context{TB: t}, nil},
		"the OAuth stub only":       {&Context{TB: t, OAuth: tlsOAuth}, tlsOAuth.CAPEM()},
		"a plain model stub only":   {&Context{TB: t, Stub: plainStub}, nil},
		"a plain model and OAuth":   {&Context{TB: t, Stub: plainStub, OAuth: tlsOAuth}, tlsOAuth.CAPEM()},
		"a plain OAuth stub only":   {&Context{TB: t, OAuth: plainOAuth}, nil},
		"an HTTPS model stub":       {&Context{TB: t, Stub: tlsStub}, tlsStub.CAPEM()},
		"an HTTPS model over OAuth": {&Context{TB: t, Stub: tlsStub, OAuth: tlsOAuth}, tlsStub.CAPEM()},
	}
	for name, tc := range cases {
		if got := stubCA(tc.context); !bytes.Equal(got, tc.want) {
			t.Errorf("%s: stubCA = %q, want %q", name, got, tc.want)
		}
	}
}
