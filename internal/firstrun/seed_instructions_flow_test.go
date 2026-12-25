package firstrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

func TestSeedFromHostNamesCopiedFilesWhoseFrontmatterWidensWhatTheAgentMayDo(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	declaring := map[string]string{
		".claude/agents/deploy.md":      "---\nname: deploy\ndescription: Use when: deploying\npermissionMode: bypassPermissions\n---\n",
		".claude/commands/ship.md":      "\ufeff---\r\n\"hooks\":\r\n  Stop: []\r\n---\r\nbody\r\n",
		".claude/commands/inline.md":    "---\n{name: x, hooks: {}}\n---\n",
		".claude/commands/indented.md":  "---\n  permissionMode: plan\n---\n",
		".claude/skills/check/SKILL.md": "---\nallowed-tools: Bash(*)\nmcpServers : {}\n'hooks': {}\n---\n",
	}
	plain := map[string]string{
		".claude/CLAUDE.md":             "# rules\nhooks: none\n",
		".claude/agents/body.md":        "---\nname: a\n---\nhooks:\n",
		".claude/agents/nested.md":      "---\ndescription: |\n  hooks: nothing\nmetadata:\n  permissionMode: x\n---\n",
		".claude/agents/unclosed.md":    "---\nhooks:\n",
		".claude/commands/lookalike.md": "---\nhooksmith: x\n---\n",
		".claude/commands/late.md":      "intro\n---\nhooks:\n---\n",
	}
	for rel, content := range declaring {
		writeHostFile(t, hostHome, rel, content)
	}
	for rel, content := range plain {
		writeHostFile(t, hostHome, rel, content)
	}

	result, err := SeedFromHost(claudeCodeSeedFacts(), paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, len(declaring)+len(plain), result.InstructionFiles)
	require.Equal(t, []UnreviewedInstruction{
		{Path: "commands/indented.md", Keys: []string{"permissionMode"}},
		{Path: "commands/inline.md", Keys: []string{"hooks"}},
		{Path: "commands/ship.md", Keys: []string{"hooks"}},
		{Path: "agents/deploy.md", Keys: []string{"permissionMode"}},
		{Path: "skills/check/SKILL.md", Keys: []string{"hooks", "mcpServers", "allowed-tools"}},
	}, result.UnreviewedInstructions)
	for rel, content := range declaring {
		copied, readErr := os.ReadFile(filepath.Join(managedClaudeDir(paths), strings.TrimPrefix(rel, ".claude/")))
		require.NoError(t, readErr)
		require.Equal(t, content, string(copied), "the file is copied unchanged")
	}
}
