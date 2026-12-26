package journeys

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The stand-in answers for the provider's name, through the proxy, whatever
// address was asked for; the runtime's roots are the stub's CA alone, and the VM
// is given nothing of it.
func TestProviderStandInAnswersForTheProviderThroughTheProxy(t *testing.T) {
	c := &Context{TB: t, Agent: claudeCodeAgentName, Harness: claudeCodeHarness, Home: t.TempDir()}
	if err := StepSeedProviderStandIn().Run(c); err != nil {
		t.Fatal(err)
	}
	roots, err := os.ReadFile(c.HostEnv[upstreamCAEnv])
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(roots) || string(roots) != string(c.Stub.CAPEM()) {
		t.Fatal("the runtime does not trust exactly the stub's CA")
	}
	if entries, err := os.ReadDir(c.HostEnv[upstreamCADirEnv]); err != nil || len(entries) != 0 {
		t.Fatalf("the certificate directory is not empty: %v, %v", entries, err)
	}
	if c.HostEnv[upstreamProxyProtocolEnv] != "http-connect" {
		t.Fatalf("proxy protocol = %q", c.HostEnv[upstreamProxyProtocolEnv])
	}
	proxy := &url.URL{Scheme: "http", Host: c.HostEnv[upstreamProxyAddressEnv]}
	client := &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxy),
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}}
	defer client.CloseIdleConnections()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		"https://"+claudeSeedKeyHost+"/v1/messages", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	requests := c.Stub.Requests()
	if len(requests) != 1 || requests[0].Host != claudeSeedKeyHost || requests[0].ServerName != claudeSeedKeyHost {
		t.Fatalf("requests = %+v, want one for %s", requests, claudeSeedKeyHost)
	}
	config, err := os.ReadFile(filepath.Join(c.Home, "config", "agents-sandbox", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(config), stubCAHomePath) {
		t.Error("the VM home is given the stub's CA")
	}
}

func TestImportedKeyProblem(t *testing.T) {
	facts := upstreamAuths[codexAgentName]
	turn := func(change func(*StubRequest)) StubRequest {
		request := StubRequest{
			Method: http.MethodPost, Path: "/v1/responses", TLS: true, Host: facts.host, ServerName: facts.host,
			authorization: sha256.Sum256([]byte("Bearer " + facts.value)),
		}
		if change != nil {
			change(&request)
		}
		return request
	}
	credential := func(value string) func(*StubRequest) {
		return func(r *StubRequest) { r.authorization = sha256.Sum256([]byte(value)) }
	}
	tests := []struct {
		name     string
		requests []StubRequest
		want     string
	}{
		{"the key arrives", []StubRequest{turn(nil)}, ""},
		{"no turn", []StubRequest{turn(func(r *StubRequest) { r.Side = true })}, "no model turn"},
		{"plain HTTP", []StubRequest{turn(func(r *StubRequest) { r.TLS = false })}, "over TLS"},
		{"another host", []StubRequest{turn(func(r *StubRequest) { r.Host = "elsewhere.invalid" })}, "over TLS"},
		{"another server name", []StubRequest{turn(func(r *StubRequest) { r.ServerName = "" })}, "over TLS"},
		{
			"the launcher's placeholder",
			[]StubRequest{turn(credential("Bearer " + envsecret.PlaceholderFor(facts.envVar)))},
			"not substituted",
		},
		{
			"the runtime's placeholder",
			[]StubRequest{turn(credential("Bearer $MSB_" + facts.envVar))},
			"not substituted",
		},
		{"one bad turn", []StubRequest{turn(nil), turn(credential("Bearer other"))}, "no authorization header"},
	}
	for _, test := range tests {
		err := importedKeyProblem(test.requests, facts)
		switch {
		case test.want == "" && err != nil:
			t.Errorf("%s: %v", test.name, err)
		case test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)):
			t.Errorf("%s: error %v, want %q", test.name, err, test.want)
		}
	}
}

// Every harness the journey lists has a setup, and another one is refused.
func TestImportedKeyJourneyHasASetupPerHarness(t *testing.T) {
	for _, name := range importedKeyUpstreamJourney.Harnesses {
		facts, err := upstreamAuthFor(&Context{Agent: name, Harness: Harnesses[name]})
		if err != nil {
			t.Fatal(err)
		}
		files, err := facts.hostConfig(&Context{Harness: Harnesses[name]})
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: host config %v, %v", name, files, err)
		}
	}
	for _, step := range []Step{
		StepSeedProviderStandIn(), StepSeedUpstreamHostSetup(), StepAnswerUpstreamImport(), StepAnswerUpstreamStart(),
		StepAssertImportedSecretScope(), StepAssertVMHoldsOnlyTheImportedPlaceholder(),
		StepAssertImportedKeyReachedProvider(),
	} {
		if err := step.Run(&Context{Agent: "goose"}); err == nil {
			t.Errorf("%s: no error for a harness without a setup", step.Name)
		}
	}
}

func TestHostSetupSetsTheVariablesItRefersTo(t *testing.T) {
	c := &Context{Agent: codexAgentName, Harness: codexHarness, Home: t.TempDir()}
	if err := StepSeedUpstreamHostSetup().Run(c); err != nil {
		t.Fatal(err)
	}
	if c.HostEnv[upstreamCodexEnvVar] != upstreamCodexKey {
		t.Errorf("host env = %v", c.HostEnv)
	}
}

func TestRunStepsStopsAtTheFailingStep(t *testing.T) {
	failure := errors.New("boom")
	ran := 0
	dialog := func() []Step {
		step := func(err error) Step {
			return Step{Name: "a step", Run: func(*Context) error { ran++; return err }}
		}
		return []Step{step(nil), step(failure), step(nil)}
	}
	if err := runSteps(&Context{}, dialog); !errors.Is(err, failure) || ran != 2 {
		t.Errorf("error %v after %d steps", err, ran)
	}
	if err := runSteps(&Context{}, nil); err != nil {
		t.Error(err)
	}
}

func TestLaterRunsReachPublicHosts(t *testing.T) {
	c := &Context{Spec: driver.Spec{Network: hostNetwork}}
	if err := StepLetTheSandboxReachPublicHosts().Run(c); err != nil {
		t.Fatal(err)
	}
	if c.Spec.Network != driver.PublicNetwork {
		t.Errorf("network = %q", c.Spec.Network)
	}
}

// A stand-in is reached through the proxy, so a submit shows at it although the
// network does not admit the host.
func TestAStandInIsReachable(t *testing.T) {
	c := &Context{Stub: startTestStub(t), Spec: driver.Spec{Network: driver.PublicNetwork}}
	if stubReachable(c) {
		t.Error("a host-side stub is reachable without the host profile")
	}
	c.HostEnv = map[string]string{upstreamProxyAddressEnv: "127.0.0.1:1"}
	if !stubReachable(c) {
		t.Error("a stand-in behind the proxy is not reachable")
	}
}
