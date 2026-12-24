package agent_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
)

func TestOnlyClaudeCodeReportsThroughHooks(t *testing.T) {
	for _, name := range agent.Names() {
		profile, _ := agent.Lookup(name)
		if _, ok := agent.AsHookReporter(profile); ok != (name == "claude-code") {
			t.Errorf("%s: reports through hooks = %v", name, ok)
		}
	}
}

func TestClaudeCodeHooksReportEachEvent(t *testing.T) {
	profile, _ := agent.Lookup("claude-code")
	reporter, ok := agent.AsHookReporter(profile)
	if !ok {
		t.Fatal("claude-code has no reporting hooks")
	}
	file := reporter.ReportingHooks()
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
	if err := json.Unmarshal(file.Content, &settings); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for event, groups := range settings.Hooks {
		handler := groups[0].Hooks[0]
		// A hook that hangs must not hold the agent for the default ten minutes.
		if handler.Timeout != 10 {
			t.Errorf("%s: timeout = %d, want 10", event, handler.Timeout)
		}
		_, verb, _ := strings.Cut(handler.Command, " notify-hook ")
		got[event+" "+groups[0].Matcher] = handler.Type + " " + verb
	}
	want := map[string]string{
		"Stop ":                           "command done",
		"StopFailure ":                    "command error",
		"PermissionRequest ":              "command input",
		"Notification elicitation_dialog": "command input",
	}
	if len(got) != len(want) {
		t.Errorf("hooks = %v, want %v", got, want)
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%q = %q, want %q", key, got[key], value)
		}
	}
	if !strings.HasPrefix(file.Path, "/etc/claude-code/managed-settings.d/") {
		t.Errorf("path = %q", file.Path)
	}
}
