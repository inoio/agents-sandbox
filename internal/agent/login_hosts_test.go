package agent_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
)

// TestLoginHosts pins each declaring harness's login hosts, keyed by the login
// provider the home read-back names: a learned egress lock keeps them, so a
// wrong or missing host breaks the agent's next token renewal under the lock.
func TestLoginHosts(t *testing.T) {
	want := map[string]map[string][]string{
		"claude-code": {"claude-code": {"platform.claude.com"}},
		"codex":       {"codex": {"auth.openai.com"}},
		"grok-build":  {"grok-build": {"auth.x.ai"}},
		"kimi-code":   {"kimi-code": {"auth.kimi.com"}},
		"qwen-code": {
			"qwen-code":              {"chat.qwen.ai"},
			"qwen-code-subscription": {"auth.qwen.ai"},
		},
		"opencode2": {
			"github-copilot": nil,
			"gitlab":         nil,
			"google-ai-plan": {"oauth2.googleapis.com"},
			"openai":         {"auth.openai.com"},
			"opencode":       {"opencode.ai"},
			"poe":            nil,
			"xai":            {"auth.x.ai"},
		},
		"pi": {
			"anthropic":      {"platform.claude.com"},
			"github-copilot": {"api.github.com"},
			"kimi-coding":    {"auth.kimi.com"},
			"meta":           {"api.meta.ai"},
			"openai":         {"auth.openai.com"},
			"openai-codex":   {"auth.openai.com"},
			"openrouter":     nil,
			"xai":            {"auth.x.ai"},
		},
	}
	for name, hosts := range want {
		t.Run(name, func(t *testing.T) {
			a, ok := agent.Lookup(name)
			if !ok {
				t.Fatalf("Lookup(%q) not ok", name)
			}
			describer, ok := agent.AsLoginHostsDescriber(a)
			if !ok {
				t.Fatalf("%s must implement LoginHostsDescriber", name)
			}
			got := describer.LoginHosts()
			if !maps.EqualFunc(got, hosts, slices.Equal[[]string]) {
				t.Errorf("LoginHosts() = %v, want %v", got, hosts)
			}
		})
	}
	for _, name := range agent.Names() {
		if _, declared := want[name]; declared {
			continue
		}
		a, _ := agent.Lookup(name)
		if _, ok := agent.AsLoginHostsDescriber(a); ok {
			t.Errorf("%s declares login hosts: pin them in this test", name)
		}
	}
}
