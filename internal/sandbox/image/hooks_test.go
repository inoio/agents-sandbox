package image

import (
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
)

func TestHookBlockCopiesOnlyTheAgentsOwnHooks(t *testing.T) {
	for name, want := range map[string]string{
		"claude-code":  "COPY hooks-claude-code.json /etc/claude-code/managed-settings.d/50-agents-sandbox.json\n",
		"codex":        "COPY hooks-codex.toml /etc/codex/config.toml\n",
		"grok-build":   "COPY hooks-grok-build.toml /etc/grok/requirements.toml\n",
		"kimi-code":    "COPY hooks-kimi-code.toml /etc/kimi/code/config.d/50-agents-sandbox.toml\n",
		"mistral-vibe": "COPY hooks-mistral-vibe.toml /etc/mistral-vibe/hooks.d/50-agents-sandbox.toml\n",
		"qwen-code":    "COPY hooks-qwen-code.json /opt/agents-sandbox/qwen-code/system-settings.json\n",
		"pi":           "",
	} {
		profile, _ := agent.Lookup(name)
		if got := hookBlock(profile); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

// A COPY without its source fails the build, so the context has to carry it.
func TestBuildContextCarriesTheHookFiles(t *testing.T) {
	for _, name := range []string{
		"hooks-claude-code.json", "hooks-codex.toml", "hooks-grok-build.toml", "hooks-kimi-code.toml",
		"hooks-mistral-vibe.toml",
		"hooks-qwen-code.json",
	} {
		index := slices.IndexFunc(buildContextFiles(), func(file buildContextFile) bool { return file.name == name })
		if index < 0 || !strings.Contains(string(buildContextFiles()[index].content), "notify-hook done") {
			t.Errorf("%s: index %d", name, index)
		}
	}
}
