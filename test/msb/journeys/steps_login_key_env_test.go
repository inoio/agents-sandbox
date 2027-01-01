package journeys

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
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
	t.Parallel()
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
	t.Parallel()
	c := loginKeyContext(t)
	c.Agent = opencode2AgentName
	if err := StepRemoveExposedLoginKey().Run(c); err == nil {
		t.Fatal("removing the key of a harness without a recorded store succeeded")
	}
}

func TestStepRouteLoginKeyToStubWritesOnlyTheEndpoint(t *testing.T) {
	t.Parallel()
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
}

func TestStepRouteLoginKeyToStubNeedsAnEnvRoute(t *testing.T) {
	t.Parallel()
	c := loginKeyContext(t)
	c.Agent = codexAgentName
	if err := StepRouteLoginKeyToStub().Run(c); err == nil {
		t.Fatal("routing a harness that reads its key from its store succeeded")
	}
}

// TestAnswerKeyApprovalAnswersTheDialog: the select keys move the dialog's
// selection and the confirm keys commit it, sent apart so the harness handles
// each on its own, after which the then marker settles the wait.
func TestAnswerKeyApprovalAnswersTheDialog(t *testing.T) {
	t.Parallel()
	dialog := codexHooksReview
	script := "stty raw -echo; printf '" + dialog.Marker + "\\n'; " +
		"select=$(head -c 1); printf 'moved\\n'; " +
		"confirm=$(head -c 1); " +
		`[ "$select" = "2" ] && [ "$confirm" = "$(printf '\r')" ] && printf '` +
		testReadyMarker + `\n'; sleep 5`
	c := loginKeyContext(t)
	c.TimeoutFactor = shortStepBudget(t)
	c.Session = driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	if err := answerKeyApproval(c, dialog, testReadyMarker, 10*time.Second); err != nil {
		t.Fatal(err)
	}
}

// TestAnswerKeyApprovalReportsADialogThatNeverShows: a dialog-less run is not
// an answer, or the step's wait would swallow it.
func TestAnswerKeyApprovalReportsADialogThatNeverShows(t *testing.T) {
	t.Parallel()
	c := loginKeyContext(t)
	c.Session = driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "printf '"+testReadyMarker+"\\n'; sleep 5")
	if err := answerKeyApproval(c, codexHooksReview, testReadyMarker, 20*time.Millisecond); err == nil {
		t.Fatal("approving succeeded although no dialog showed")
	}
}

// TestAnswerKeyApprovalReportsAMissingThenMarker: the dialog is answered, but
// the marker that follows it never shows, so the answer must report the wait
// instead of returning the confirm write's nil.
func TestAnswerKeyApprovalReportsAMissingThenMarker(t *testing.T) {
	t.Parallel()
	dialog := codexHooksReview
	script := "stty raw -echo; printf '" + dialog.Marker + "\\n'; " +
		"head -c 1 >/dev/null; printf 'moved\\n'; " +
		"head -c 1 >/dev/null; sleep 5"
	c := loginKeyContext(t)
	c.TimeoutFactor = shortStepBudget(t)
	c.Session = driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	if err := answerKeyApproval(c, dialog, testReadyMarker, 2*time.Second); err == nil {
		t.Fatal("answering succeeded although the then marker never appeared")
	}
}

// TestStepAssertEnvKeyTakenWithoutAskingAcceptsAReadyHarness: claude-code takes
// the injected key as soon as it is ready — agents-sandbox pre-approves the
// ${ANTHROPIC_API_KEY} placeholder unconditionally — so the check passes when
// the ready marker arrives and the approval dialog never showed.
func TestStepAssertEnvKeyTakenWithoutAskingAcceptsAReadyHarness(t *testing.T) {
	t.Parallel()
	c := loginKeyContext(t)
	c.TimeoutFactor = shortStepBudget(t)
	c.Session = driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
		"printf '"+c.Spec.ReadyMarker+"\\n'; sleep 5")
	if err := StepAssertEnvKeyTakenWithoutAsking().Run(c); err != nil {
		t.Fatal(err)
	}
}

// TestStepAssertEnvKeyTakenWithoutAskingReportsTheDialog: if the launcher
// stopped pre-approving, claude-code's question (the marker it shows before
// its splash) appears before the ready marker and the check fails naming the
// dialog — the ready marker alone must not let it pass.
func TestStepAssertEnvKeyTakenWithoutAskingReportsTheDialog(t *testing.T) {
	t.Parallel()
	route, err := envRoute(loginKeyContext(t))
	if err != nil {
		t.Fatal(err)
	}
	c := loginKeyContext(t)
	c.TimeoutFactor = shortStepBudget(t)
	c.Session = driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
		"printf '"+route.Approval.Marker+"\\n'; printf '"+c.Spec.ReadyMarker+"\\n'; sleep 5")
	approvalErr := StepAssertEnvKeyTakenWithoutAsking().Run(c)
	if approvalErr == nil {
		t.Fatal("the check passed although the key approval dialog showed")
	}
	if !strings.Contains(approvalErr.Error(), route.Approval.Marker) {
		t.Errorf("the failure does not name the key-approval dialog: %v", approvalErr)
	}
}

// TestStepAssertEnvKeyTakenWithoutAskingWaitsBehindTheDialog: the question used
// to show before the splash, so the ready marker only settles the check after
// the paint — the step also fails when the TUI never becomes ready within the
// budget, and the failure keeps the readiness cause it wrapped.
func TestStepAssertEnvKeyTakenWithoutAskingWaitsBehindTheDialog(t *testing.T) {
	t.Parallel()
	c := loginKeyContext(t)
	c.TimeoutFactor = shortStepBudget(t)
	c.Session = driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "sleep 5")
	err := StepAssertEnvKeyTakenWithoutAsking().Run(c)
	if err == nil {
		t.Fatal("a harness that never became ready passed the check")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("the readiness failure lost its cause: %v", err)
	}
}

// TestStepAssertEnvKeyTakenWithoutAskingNeedsASession pins the guard before the
// check's first wait: a check that runs before any launch reports the missing
// session instead of waiting on a nil one.
func TestStepAssertEnvKeyTakenWithoutAskingNeedsASession(t *testing.T) {
	t.Parallel()
	c := loginKeyContext(t)
	if err := StepAssertEnvKeyTakenWithoutAsking().Run(c); err == nil ||
		!strings.Contains(err.Error(), "no session") {
		t.Fatalf("the check without a session = %v, want it to name the missing session", err)
	}
}

// TestStepAssertEnvKeyTakenWithoutAskingIgnoresAnEmptyQuestion pins the guard
// on the question: a route that names no approval question passes when the
// harness becomes ready, because every output contains the empty string. It
// runs sequentially: it empties the shared route's marker while it runs.
func TestStepAssertEnvKeyTakenWithoutAskingIgnoresAnEmptyQuestion(t *testing.T) {
	shared := exposedLoginKeys[claudeCodeAgentName].envRoute
	saved := shared.Approval.Marker
	shared.Approval.Marker = ""
	t.Cleanup(func() { shared.Approval.Marker = saved })
	c := loginKeyContext(t)
	c.TimeoutFactor = shortStepBudget(t)
	c.Session = driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
		"printf '"+c.Spec.ReadyMarker+"\\n'; sleep 5")
	if err := StepAssertEnvKeyTakenWithoutAsking().Run(c); err != nil {
		t.Fatal(err)
	}
}

func TestLoginKeyTurnProblemNeedsThePlaceholderOnEveryTurn(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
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
