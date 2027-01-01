package journeys

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestClaudeCodeProviderCallbackExpectsTheFailedExchangePage(t *testing.T) {
	t.Parallel()
	if got := claudeCodeHarness.Login.CallbackMarker; got != "Sign-in was canceled or failed." {
		t.Fatalf("callback marker = %q, want the provider's page after the deliberately failed token exchange", got)
	}
}

func TestClaudeCodeStubEnvPointsTheMessagesEndpointAtTheStub(t *testing.T) {
	t.Parallel()
	const addr = "http://stub.test:1234"
	env := claudeCodeHarness.Stub.Env(addr)
	if env["ANTHROPIC_BASE_URL"] != addr || env["ANTHROPIC_MODEL"] != stubProviderModel ||
		env["ANTHROPIC_SMALL_FAST_MODEL"] != stubTitleModel || env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != stubTitleModel ||
		env["ANTHROPIC_AUTH_TOKEN"] == "" {
		t.Errorf("env = %v, want the stub's base URL, a token, and its main and small models", env)
	}
	if diff := cmp.Diff([]string{"--permission-mode", "acceptEdits"}, claudeCodeHarness.Drive.LaunchArgs); diff != "" {
		t.Errorf("LaunchArgs (-want +got):\n%s (want acceptEdits so Write runs without a prompt)", diff)
	}
}

// claude-code's Write tool takes file_path and content.
func TestClaudeCodeWriteFileCallUsesTheWriteTool(t *testing.T) {
	t.Parallel()
	call := claudeCodeHarness.Drive.WriteFileCall("/workspace/a.txt", "hi")
	var arguments map[string]string
	if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
		t.Fatalf("arguments %q: %v", call.Arguments, err)
	}
	want := map[string]string{"file_path": "/workspace/a.txt", "content": "hi"}
	if call.Name != "Write" || !maps.Equal(arguments, want) {
		t.Errorf("call = %s(%v), want Write(%v)", call.Name, arguments, want)
	}
}

func TestClaudeCodeStubEndpointCarriesNoCredential(t *testing.T) {
	t.Parallel()
	endpoint := claudeCodeStubEndpoint("http://stub.example:1234")
	if endpoint["ANTHROPIC_BASE_URL"] != "http://stub.example:1234" {
		t.Errorf("ANTHROPIC_BASE_URL = %q, want the stub", endpoint["ANTHROPIC_BASE_URL"])
	}
	for _, credential := range []string{"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"} {
		if _, ok := endpoint[credential]; ok {
			t.Errorf("the endpoint env sets %s; the moved key must be the only credential", credential)
		}
	}
	if claudeCodeHarness.Stub.Env("http://stub.example:1234")["ANTHROPIC_AUTH_TOKEN"] == "" {
		t.Error("the core stub env lost its dummy auth token")
	}
}

// The stored login is the store claude-code's Console /login leaves (2.1.334):
// an OAuth token profile under ~/.config/anthropic, beside the onboarding and
// workspace-trust state the start screen needs, so a lost login shows as
// "Not logged in" rather than as onboarding.
func TestClaudeCodeStoreLoginWritesTheOAuthProfile(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	session := driver.MustStartUnderPTY(t, t.TempDir(), []string{"HOME=" + home, "PATH=/usr/bin:/bin"},
		"sh", "-c", claudeCodeHarness.Login.StoreLogin(claudeCodeAwkwardSecret))
	if code, err := session.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("the login command exited %d (%v): %s", code, err, session.OutputTail())
	}
	var credentials struct {
		Type        string `json:"type"`
		AccessToken string `json:"access_token"`
		ExpiresAt   int64  `json:"expires_at"`
	}
	readJSONFile(t, filepath.Join(home, ".config/anthropic/credentials/default.json"), &credentials)
	if credentials.Type != "oauth_token" || credentials.AccessToken != claudeCodeAwkwardSecret ||
		time.UnixMilli(credentials.ExpiresAt).Before(time.Now().Add(time.Hour)) {
		t.Errorf("credentials = %+v, want the token as an unexpired oauth_token", credentials)
	}
	var profile struct {
		Authentication struct {
			Type string `json:"type"`
		} `json:"authentication"`
	}
	readJSONFile(t, filepath.Join(home, ".config/anthropic/configs/default.json"), &profile)
	active, err := os.ReadFile(filepath.Join(home, ".config/anthropic/active_config"))
	if err != nil || string(active) != "default" || profile.Authentication.Type != "user_oauth" {
		t.Errorf("active profile %q (%v), authentication %q; want the default user_oauth profile",
			active, err, profile.Authentication.Type)
	}
	var store struct {
		HasCompletedOnboarding bool `json:"hasCompletedOnboarding"`
	}
	readJSONFile(t, filepath.Join(home, driver.ClaudeCodeConfigPath), &store)
	if !store.HasCompletedOnboarding {
		t.Error("the global config lacks the onboarding state")
	}
	login := claudeCodeHarness.Login
	if login.Status != "claude auth status" || login.SignInMarker != "Not logged in" {
		t.Errorf(
			"stored-login checks = %q / %q, want claude auth status and its status line",
			login.Status,
			login.SignInMarker,
		)
	}
}

// claudeCodeAwkwardSecret holds every character the store command must pass
// through verbatim: shell quotes, printf's % and backslash, JSON's quote, and
// bash's history-expansion !.
const claudeCodeAwkwardSecret = `sk-ant-'q"%s\n!x`

func readJSONFile(t *testing.T, path string, target any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, target); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}
