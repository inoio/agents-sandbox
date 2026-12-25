package agent_test

import (
	"slices"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
)

func TestAgentsReportingThroughHooks(t *testing.T) {
	reporting := []string{"claude-code", "codex", "mistral-vibe", "qwen-code"}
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
