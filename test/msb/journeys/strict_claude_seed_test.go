package journeys

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// The seed fixtures are the host files the journeys put under the home, so each
// must parse and carry what its journey asserts on.
func TestClaudeSeedHostConfigsAreSettingsDocuments(t *testing.T) {
	t.Parallel()
	c := &Context{Harness: Harnesses[claudeCodeAgentName]}
	for name, build := range map[string]func(*Context) (map[string]string, error){
		"key":          claudeSeedHostConfig,
		"subscription": claudeSubscriptionHostConfig,
	} {
		files, err := build(c)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var settings struct {
			Model string            `json:"model"`
			Env   map[string]string `json:"env"`
		}
		if err := json.Unmarshal([]byte(files[claudeSeedSettingsRelPath]), &settings); err != nil {
			t.Fatalf("%s: settings.json is not JSON: %v", name, err)
		}
		if settings.Model != claudeSeedModelName {
			t.Errorf("%s: model = %q, want %q", name, settings.Model, claudeSeedModelName)
		}
		holdsKey := settings.Env[claudeSeedKeyEnvVar] == claudeSeedKeyValue
		if holdsKey != (name == "key") {
			t.Errorf("%s: holds the key = %v", name, holdsKey)
		}
	}
}

// A subscription host has a login store beside its settings, and the seed's
// exclusion check matches on content, so the store must hold no static value.
func TestClaudeSubscriptionHostHoldsALoginStoreWithTokens(t *testing.T) {
	t.Parallel()
	files, err := claudeSubscriptionHostConfig(&Context{Harness: Harnesses[claudeCodeAgentName]})
	if err != nil {
		t.Fatal(err)
	}
	store, ok := files[claudeSubscriptionLoginStoreRelPath]
	if !ok {
		t.Fatalf("no login store in %v", files)
	}
	if !json.Valid([]byte(store)) ||
		!strings.Contains(
			store,
			claudeSubscriptionAccessToken,
		) || !strings.Contains(store, claudeSubscriptionRefreshToken) {
		t.Errorf("login store = %q, want JSON holding both synthetic tokens", store)
	}
	if got := Harnesses[claudeCodeAgentName].Learn.HostLoginStore[claudeSubscriptionLoginStoreRelPath]; got != store {
		t.Errorf("adapter's login store %q differs from the seeded one %q", got, store)
	}
}

// TestClaudeEnvRouteNamesTheKeyQuestion pins the dialog the harness used to
// paint for the key it found in its environment: agents-sandbox pre-approves
// the ${ANTHROPIC_API_KEY} placeholder, so the assert step only needs the
// question's marker to notice the dialog coming back.
func TestClaudeEnvRouteNamesTheKeyQuestion(t *testing.T) {
	t.Parallel()
	route, err := envRoute(&Context{Agent: claudeCodeAgentName})
	if err != nil {
		t.Fatal(err)
	}
	const keyQuestion = "Detected a custom API key in your environment"
	if route.Approval.Marker != keyQuestion {
		t.Errorf("approval marker = %q, want %q", route.Approval.Marker, keyQuestion)
	}
}

// The journey's offer check means something only when the seeded settings hold
// both hooks on the events claude-code runs them for.
func TestClaudeSeedHostConfigDefinesARunnableAndAHostHook(t *testing.T) {
	t.Parallel()
	files, err := claudeSeedHostConfig(&Context{Harness: Harnesses[claudeCodeAgentName]})
	if err != nil {
		t.Fatal(err)
	}
	for path, script := range map[string]string{
		claudeSeedFormatterRelPath: claudeSeedFormatter,
		claudeSeedGuardRelPath:     claudeSeedGuard,
		claudeSeedContextRelPath:   claudeSeedContext,
		claudeSeedNodeRelPath:      claudeSeedNodeScript,
		claudeSeedToolingRelPath:   claudeSeedTooling,
	} {
		if files[path] != script {
			t.Errorf("%s = %q, want the hook's script on the host", path, files[path])
		}
	}
	data := []byte(files[claudeSeedSettingsRelPath])
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, data, len(data))
	if err != nil {
		t.Fatal(err)
	}
	review, ok := transfer.ReviewHooks(document, func(hookcheck.ScriptCall) string { return "" })
	if !ok {
		t.Fatalf("no hooks to review in %s", files[claudeSeedSettingsRelPath])
	}
	var runnable []string
	for _, hook := range review.Runnable {
		runnable = append(runnable, hook.Shown)
	}
	slices.Sort(runnable)
	want := []string{
		claudeSeedContextCommand,
		claudeSeedFormatterCommand,
		claudeSeedGuardCommand,
		claudeSeedNodeCommand,
		claudeSeedNotifyCommand,
		claudeSeedHookCommand,
		claudeSeedDeclinedCommand,
		claudeSeedToolingCommand,
	}
	if len(want) != claudeSeedRunnableHooks {
		t.Errorf("claudeSeedRunnableHooks = %d, want %d", claudeSeedRunnableHooks, len(want))
	}
	slices.Sort(want)
	if diff := cmp.Diff(want, runnable); diff != "" {
		t.Errorf("runnable = %q, want %q (-want +got):\n%s", runnable, want, diff)
	}
	if len(review.Blocked) != 1 || review.Blocked[0].Shown != claudeSeedHostCommand {
		t.Errorf("blocked = %+v, want only %q", review.Blocked, claudeSeedHostCommand)
	}
}

func TestHookOfferProblemRequiresEachHookUnderItsHeading(t *testing.T) {
	t.Parallel()
	const (
		leftOut  = "These cannot run in the sandbox and are left out:\n  " + claudeSeedHostCommand + "\n"
		runnable = "These can run there:\n  " + claudeSeedHookCommand + "\n  " + claudeSeedFormatterCommand +
			"\n  PreToolUse: " + claudeSeedToolingWarnings + "Import these hooks?"
	)
	if err := hookOfferProblem(leftOut + runnable); err != nil {
		t.Errorf("complete offer: %v", err)
	}
	if err := hookOfferProblem(leftOut + strings.ReplaceAll(runnable, "\n", "\r\n")); err != nil {
		t.Errorf("complete offer on a terminal: %v", err)
	}
	for name, prompt := range map[string]string{
		"unwarned": leftOut + "These can run there:\n  " + claudeSeedHookCommand + "\n  " +
			claudeSeedFormatterCommand + "\nImport these hooks?",
		"nothing runnable":     leftOut + "Import the rest of the file without them?",
		"nothing left out":     runnable,
		"both runnable":        "These can run there:\n  " + claudeSeedHostCommand + "\n  " + claudeSeedHookCommand,
		"host hook unnamed":    "These cannot run in the sandbox and are left out:\n" + runnable,
		"runnable not offered": leftOut + "These can run there:\nImport these hooks?",
		"plain hook missing": leftOut + "These can run there:\n  " + claudeSeedFormatterCommand +
			"\n  " + claudeSeedToolingWarnings + "Import these hooks?",
		"script hook missing": leftOut + "These can run there:\n  " + claudeSeedHookCommand + "\nImport these hooks?",
		"no left-out heading": claudeSeedHostCommand + "\n" + runnable,
		"no question": leftOut + "These can run there:\n  " + claudeSeedHookCommand + "\n  " +
			claudeSeedFormatterCommand,
	} {
		if err := hookOfferProblem(prompt); err == nil {
			t.Errorf("%s: no problem reported for %q", name, prompt)
		}
	}
}

func TestClaudeSeedHostConfigReportsAnAdapterFileItCannotDecode(t *testing.T) {
	t.Parallel()
	harness := Harness{Learn: &LearnFacts{HostConfig: func(string) map[string]string {
		return map[string]string{claudeSeedSettingsRelPath: "{"}
	}}}

	files, err := claudeSeedHostConfig(&Context{Harness: harness})
	if err == nil || !strings.Contains(err.Error(), claudeSeedSettingsRelPath) {
		t.Errorf("files = %v, err = %v, want an error naming the file", files, err)
	}
	if _, ok := errors.AsType[*json.SyntaxError](err); !ok {
		t.Errorf("err = %v, want the decoder's error preserved", err)
	}
}

func TestHookAnswerDeclinesOnlyTheHookToBeLeftOut(t *testing.T) {
	t.Parallel()
	declined := "Import this hook?\r\n  PostToolUse [Write]: " + claudeSeedDeclinedCommand + " [y/N]: "
	if got := hookAnswer(declined, claudeSeedDeclinedCommand); got != "n" {
		t.Errorf("answer = %q, want n", got)
	}
	if got := hookAnswer(
		"Import this hook?\r\n  Stop: "+claudeSeedNotifyCommand+" [y/N]: ",
		claudeSeedDeclinedCommand,
	); got != "y" {
		t.Errorf("answer = %q, want y", got)
	}
}

func TestSummaryNumberFindsTheNumberOfASetting(t *testing.T) {
	t.Parallel()
	summary := "Leave out:\r\n    8  statusLineX  x\r\n    9  statusLine   ~/s.sh\r\n"

	number, err := summaryNumber(summary, "statusLine")
	if err != nil || number != "9" {
		t.Errorf("number = %q, %v", number, err)
	}
	if _, err := summaryNumber(summary, "model"); err == nil {
		t.Error("want an error for a setting without a number")
	}
}

func TestClaudeSeedHostConfigHoldsAStatusLineAndItsScript(t *testing.T) {
	t.Parallel()
	files, err := claudeSeedHostConfig(&Context{Harness: claudeCodeHarness})
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		StatusLine struct {
			Command string `json:"command"`
		} `json:"statusLine"`
	}
	if err := json.Unmarshal([]byte(files[claudeSeedSettingsRelPath]), &settings); err != nil {
		t.Fatal(err)
	}
	if settings.StatusLine.Command != claudeSeedStatusCommand {
		t.Errorf("statusLine command = %q", settings.StatusLine.Command)
	}
	if files[claudeSeedStatusRelPath] != claudeSeedStatusScript {
		t.Errorf("status script = %q", files[claudeSeedStatusRelPath])
	}
}
