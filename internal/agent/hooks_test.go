package agent_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/inoio/agents-sandbox/internal/agent"
)

func TestAgentsReportingThroughHooks(t *testing.T) {
	reporting := []string{"claude-code", "codex", "grok-build", "kimi-code", "mistral-vibe", "qwen-code"}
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

// hookGroups are the matcher groups of a claude-style hooks document by event.
type hookGroups map[string][]struct {
	Matcher string `json:"matcher" toml:"matcher"`
	Hooks   []struct {
		Type    string `json:"type"    toml:"type"`
		Command string `json:"command" toml:"command"`
		Timeout int    `json:"timeout" toml:"timeout"`
	} `json:"hooks"   toml:"hooks"`
}

func jsonHooks(t *testing.T, content []byte) map[string]string {
	t.Helper()
	var settings struct {
		Hooks hookGroups `json:"hooks"`
	}
	if err := json.Unmarshal(content, &settings); err != nil {
		t.Fatal(err)
	}
	return renderHooks(t, settings.Hooks)
}

func tomlHooks(t *testing.T, content []byte) map[string]string {
	t.Helper()
	var settings struct {
		Hooks hookGroups `toml:"hooks"`
	}
	if err := toml.Unmarshal(content, &settings); err != nil {
		t.Fatal(err)
	}
	return renderHooks(t, settings.Hooks)
}

// renderHooks renders each matcher group as "<event> <matcher>" to
// "<type> <notify-hook argument>".
func renderHooks(t *testing.T, hooks hookGroups) map[string]string {
	t.Helper()
	got := map[string]string{}
	for event, groups := range hooks {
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
