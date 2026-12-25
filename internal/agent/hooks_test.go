package agent_test

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/inoio/agents-sandbox/internal/agent"
)

func TestAgentsReportingThroughHooks(t *testing.T) {
	reporting := []string{"claude-code", "codex", "mistral-vibe"}
	for _, name := range agent.Names() {
		profile, _ := agent.Lookup(name)
		if _, ok := agent.AsHookReporter(profile); ok != slices.Contains(reporting, name) {
			t.Errorf("%s: reports through hooks = %v", name, ok)
		}
	}
}

// reportingHooks returns the hook file the named agent bakes into its image.
func reportingHooks(t *testing.T, name string) agent.HookFile {
	t.Helper()
	profile, _ := agent.Lookup(name)
	reporter, ok := agent.AsHookReporter(profile)
	if !ok {
		t.Fatalf("%s has no reporting hooks", name)
	}
	return reporter.ReportingHooks()
}

// jsonHooks renders each matcher group of a claude-style hooks file as
// "<event> <matcher>" to "<type> <notify-hook argument>".
func jsonHooks(t *testing.T, content []byte) map[string]string {
	t.Helper()
	var settings struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(content, &settings); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for event, groups := range settings.Hooks {
		for _, group := range groups {
			handler := group.Hooks[0]
			// A hook that hangs must not hold the agent for the default ten minutes.
			if handler.Timeout != 10 {
				t.Errorf("%s: timeout = %d, want 10", event, handler.Timeout)
			}
			_, verb, _ := strings.Cut(handler.Command, " notify-hook ")
			got[event+" "+group.Matcher] = handler.Type + " " + verb
		}
	}
	return got
}

func TestClaudeCodeHooksReportEachEvent(t *testing.T) {
	file := reportingHooks(t, "claude-code")
	want := map[string]string{
		"Stop ":                           "command done",
		"StopFailure ":                    "command error",
		"PermissionRequest ":              "command input",
		"Notification elicitation_dialog": "command input",
	}
	if got := jsonHooks(t, file.Content); !maps.Equal(got, want) {
		t.Errorf("hooks = %v, want %v", got, want)
	}
	if !strings.HasPrefix(file.Path, "/etc/claude-code/managed-settings.d/") {
		t.Errorf("path = %q", file.Path)
	}
}

// codex reads its hooks from the system config the launcher writes, so the file
// carries the launcher's defaults too. codex has no event for a failed turn, so
// it reports done and input only.
func TestCodexSystemConfigCarriesDefaultsAndHooks(t *testing.T) {
	file := reportingHooks(t, "codex")
	// The system layer's hooks are managed, so codex runs them without a trust
	// prompt. It is one file, so a base image's hooks.json is left alone.
	if file.Path != "/etc/codex/config.toml" {
		t.Errorf("path = %q", file.Path)
	}
	var config struct {
		CheckForUpdateOnStartup *bool  `toml:"check_for_update_on_startup"`
		SandboxMode             string `toml:"sandbox_mode"`
		Projects                map[string]struct {
			TrustLevel string `toml:"trust_level"`
		} `toml:"projects"`
		Hooks map[string][]struct {
			Matcher string `toml:"matcher"`
			Hooks   []struct {
				Type    string `toml:"type"`
				Command string `toml:"command"`
				Timeout int    `toml:"timeout"`
			} `toml:"hooks"`
		} `toml:"hooks"`
	}
	if err := toml.Unmarshal(file.Content, &config); err != nil {
		t.Fatalf("not valid TOML: %v\n%s", err, file.Content)
	}
	if config.CheckForUpdateOnStartup == nil || *config.CheckForUpdateOnStartup {
		t.Errorf("check_for_update_on_startup = %v, want false", config.CheckForUpdateOnStartup)
	}
	if config.SandboxMode != "danger-full-access" {
		t.Errorf("sandbox_mode = %q, want danger-full-access", config.SandboxMode)
	}
	if got := config.Projects["/workspace"].TrustLevel; got != "trusted" {
		t.Errorf(`projects."/workspace".trust_level = %q, want trusted`, got)
	}
	got := map[string]string{}
	for event, groups := range config.Hooks {
		for _, group := range groups {
			handler := group.Hooks[0]
			if handler.Timeout != 10 {
				t.Errorf("%s: timeout = %d, want 10", event, handler.Timeout)
			}
			_, verb, _ := strings.Cut(handler.Command, " notify-hook ")
			got[event+" "+group.Matcher] = handler.Type + " " + verb
		}
	}
	questionMatcher := "^request_user_input(_async)?$"
	want := map[string]string{
		"Stop ":                         "command done",
		"PermissionRequest ":            "command input",
		"PreToolUse " + questionMatcher: "command input",
	}
	if !maps.Equal(got, want) {
		t.Errorf("hooks = %v, want %v", got, want)
	}
	question := regexp.MustCompile(questionMatcher)
	for tool, matches := range map[string]bool{
		"request_user_input": true, "request_user_input_async": true, "exec_command": false,
	} {
		if question.MatchString(tool) != matches {
			t.Errorf("%s: matched = %v", tool, !matches)
		}
	}
}

func TestMistralVibeHooksReportEachEvent(t *testing.T) {
	file := reportingHooks(t, "mistral-vibe")
	var settings struct {
		Hooks []struct {
			Name    string `toml:"name"`
			Type    string `toml:"type"`
			Command string `toml:"command"`
			Match   string `toml:"match"`
			Timeout int    `toml:"timeout"`
		} `toml:"hooks"`
	}
	if err := toml.Unmarshal(file.Content, &settings); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	names := map[string]bool{}
	for _, hook := range settings.Hooks {
		_, verb, _ := strings.Cut(hook.Command, " notify-hook ")
		got[hook.Match] = hook.Type + " " + verb
		// vibe skips a hook whose name another one already has.
		names[hook.Name] = true
		if hook.Timeout != 10 {
			t.Errorf("%s: timeout = %d, want 10", hook.Name, hook.Timeout)
		}
	}
	want := map[string]string{
		"turn_completed":                       "notification done",
		"turn_failed":                          "notification error",
		"re:approval_requested|question_asked": "notification input",
	}
	if !maps.Equal(got, want) || len(names) != len(want) {
		t.Errorf("hooks = %v, names %v, want %v", got, names, want)
	}
	if file.Path != "/etc/mistral-vibe/hooks.d/50-agents-sandbox.toml" {
		t.Errorf("path = %q", file.Path)
	}
}
