package journeys

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestStepRemoveExposedLoginKeyKeepsTheRestOfTheStore(t *testing.T) {
	c := loginKeyContext(t)
	if err := StepSeedExposedLoginKey().Run(c); err != nil {
		t.Fatal(err)
	}
	if err := StepRemoveExposedLoginKey().Run(c); err != nil {
		t.Fatal(err)
	}
	store := provisionedHomeFile(t, c.Home, driver.ClaudeCodeConfigPath)
	if strings.Contains(store, "primaryApiKey") || strings.Contains(store, exposedLoginKeyValue) {
		t.Errorf("the provisioned store still holds the key: %s", store)
	}
	if !strings.Contains(store, "hasCompletedOnboarding") {
		t.Errorf("the provisioned store lost the onboarding state: %s", store)
	}
}

func TestStepRemoveExposedLoginKeyNeedsARecordedStore(t *testing.T) {
	c := loginKeyContext(t)
	c.Agent = opencode2AgentName
	if err := StepRemoveExposedLoginKey().Run(c); err == nil {
		t.Fatal("removing the key of a harness without a recorded store succeeded")
	}
}

func TestStepRouteLoginKeyToStubWritesOnlyTheEndpoint(t *testing.T) {
	c := loginKeyContext(t)
	if err := stubSeeds(c).Apply(c.Home, ""); err != nil {
		t.Fatal(err)
	}
	if err := StepRouteLoginKeyToStub().Run(c); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(c.Home, "config", launcherConfigDirName, "env"))
	if err != nil {
		t.Fatal(err)
	}
	env := string(data)
	if !strings.Contains(env, "ANTHROPIC_BASE_URL="+c.Stub.Addr()) || !strings.Contains(env, journeyEnvMarker) {
		t.Errorf("the env file does not point claude-code at the stub:\n%s", env)
	}
	if strings.Contains(env, "ANTHROPIC_AUTH_TOKEN") || strings.Contains(env, "ANTHROPIC_API_KEY") {
		t.Errorf("the env file carries a credential of its own:\n%s", env)
	}
	host, err := contextStubHost(c)
	if err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(filepath.Join(c.Home, "config", launcherConfigDirName, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Secrets struct {
			Common struct {
				AllowPlaceholderFor []string `json:"allow-placeholder-for"`
			} `json:"common"`
		} `json:"secrets"`
	}
	if err = json.Unmarshal(config, &decoded); err != nil {
		t.Fatal(err)
	}
	if got := decoded.Secrets.Common.AllowPlaceholderFor; len(got) != 1 || got[0] != host {
		t.Errorf("allow-placeholder-for = %v, want the stub's host %q", got, host)
	}
}

func TestStepRouteLoginKeyToStubNeedsAnEnvRoute(t *testing.T) {
	c := loginKeyContext(t)
	c.Agent = codexAgentName
	if err := StepRouteLoginKeyToStub().Run(c); err == nil {
		t.Fatal("routing a harness that reads its key from its store succeeded")
	}
}

func TestStepApproveEnvLoginKeyAcceptsTheDialog(t *testing.T) {
	approval := exposedLoginKeys[claudeCodeAgentName].envRoute.Approval
	script := "stty raw -echo; printf '" + approval.Marker + "\\n'; " +
		"select=$(head -c 3); printf 'moved\\n'; " +
		"confirm=$(head -c 1); " +
		`[ "$select" = "$(printf '\033[A')" ] && [ "$confirm" = "$(printf '\r')" ] && printf '` +
		testReadyMarker + `\n'; sleep 5`
	c := loginKeyContext(t)
	c.Session = driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	if err := approveEnvLoginKey(c, approval, testReadyMarker, 10*time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestStepApproveEnvLoginKeyReportsADialogThatNeverShows(t *testing.T) {
	c := loginKeyContext(t)
	c.Session = driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "printf '"+testReadyMarker+"\\n'; sleep 5")
	approval := exposedLoginKeys[claudeCodeAgentName].envRoute.Approval
	if err := approveEnvLoginKey(c, approval, testReadyMarker, 500*time.Millisecond); err == nil {
		t.Fatal("approving succeeded although no dialog showed")
	}
}

func TestLoginKeyTurnProblemNeedsThePlaceholderOnEveryTurn(t *testing.T) {
	route := *exposedLoginKeys[claudeCodeAgentName].envRoute
	placeholder := envsecret.PlaceholderFor("ANTHROPIC_API_KEY")
	turn := StubRequest{
		Method: http.MethodPost, Path: "/v1/messages", Model: stubProviderModel,
		apiKey: sha256.Sum256([]byte(placeholder)),
	}
	if err := loginKeyTurnProblem([]StubRequest{turn}, route.Header, placeholder); err != nil {
		t.Fatal(err)
	}
	side := StubRequest{Method: http.MethodPost, Path: "/v1/messages", Side: true}
	if err := loginKeyTurnProblem([]StubRequest{turn, side}, route.Header, placeholder); err != nil {
		t.Errorf("a side request without the key failed the check: %v", err)
	}
	other := turn
	other.apiKey = sha256.Sum256([]byte("sk-another-key"))
	for name, requests := range map[string][]StubRequest{
		"no turn":   {side},
		"other key": {turn, other},
	} {
		t.Run(name, func(t *testing.T) {
			if err := loginKeyTurnProblem(requests, route.Header, placeholder); err == nil {
				t.Fatal("the check passed")
			}
		})
	}
}

func loginKeyContext(t *testing.T) *Context {
	t.Helper()
	provider, err := StartStubProvider(t)
	if err != nil {
		t.Fatal(err)
	}
	return &Context{
		TB: t, Agent: claudeCodeAgentName, Harness: claudeCodeHarness,
		Spec: driver.Specs[claudeCodeAgentName], Home: t.TempDir(), Stub: provider,
	}
}

// testReadyMarker stands in for the harness's readiness marker; the fixture
// prints it only once the dialog was accepted.
const testReadyMarker = "harness ready"

// provisionedHomeFile reads the source the launcher config's home: manifest
// names for target.
func provisionedHomeFile(t *testing.T, home, target string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, "config", launcherConfigDirName, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Home map[string]string `json:"home"`
	}
	if err = json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	source, ok := config.Home[target]
	if !ok {
		t.Fatalf("the home: manifest names no %s: %v", target, config.Home)
	}
	content, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}
