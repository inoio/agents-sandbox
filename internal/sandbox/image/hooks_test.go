package image

import (
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
)

func TestHookBlockCopiesOnlyTheAgentsOwnHooks(t *testing.T) {
	claude, _ := agent.Lookup("claude-code")
	pi, _ := agent.Lookup("pi")

	want := "COPY hooks-claude-code.json /etc/claude-code/managed-settings.d/50-agents-sandbox.json\n"
	if got := hookBlock(claude); got != want {
		t.Errorf("claude-code: %q, want %q", got, want)
	}
	if got := hookBlock(pi); got != "" {
		t.Errorf("pi: %q, want nothing", got)
	}
}

// A COPY without its source fails the build, so the context has to carry it.
func TestBuildContextCarriesTheHookFiles(t *testing.T) {
	index := slices.IndexFunc(buildContextFiles(), func(file buildContextFile) bool {
		return file.name == "hooks-claude-code.json"
	})
	if index < 0 || !strings.Contains(string(buildContextFiles()[index].content), "notify-hook done") {
		t.Errorf("index %d", index)
	}
}
