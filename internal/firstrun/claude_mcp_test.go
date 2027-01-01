package firstrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"
)

// claudeStateWithServers is a host state file with servers in user scope and in
// this checkout's local scope, plus the value rows and foreign-project servers
// whose bytes must never reach the note.
func claudeStateWithServers(projectRoot string) string {
	return `{"mcpServers":{"github-mcp":{"command":"npx"}}` +
		`,"projects":{` +
		`"/customers/beta/server":{"mcpServers":{"beta-token-store":{"url":"https://beta-credentials.example"}}},` +
		`"` + projectRoot + `":{"mcpServers":{"checkout-db":{"command":"x"},"docs-mcp":{"url":"https://docs.example"}},` +
		`"hasTrustDialogAccepted":true}},` +
		`"customApiKeyResponses":{"approved":["sk-untold-value"]}` +
		`,"primaryApiKey":"sk-untold-value"}`
}

func writeClaudeState(t *testing.T, hostHome, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(hostHome, claudeStateFile), []byte(content), 0o600))
}

func writeClaudeStateUnder(t *testing.T, hostHome, configDir, content string) {
	t.Helper()
	hostPath := claudeStateHostPath(hostHome, configDir)
	require.NoError(t, os.MkdirAll(filepath.Dir(hostPath), 0o750))
	require.NoError(t, os.WriteFile(hostPath, []byte(content), 0o600))
}

func claudeStateNoteText(notes []NotImported) string {
	var lines []string
	for _, note := range notes {
		lines = append(lines, note.Item+" | "+note.Reason+" | "+note.File)
	}
	return strings.Join(lines, "\n")
}

// TestClaudeMCPNoteNamesUserAndCheckoutLocalServers pins the note for servers
// of both scopes: sorted, foreign projects' servers out, and nothing of the
// file's other content read out of it.
func TestClaudeMCPNoteNamesUserAndCheckoutLocalServers(t *testing.T) {
	t.Parallel()
	hostHome := t.TempDir()
	projectRoot := filepath.Join(hostHome, "work", "widget")
	writeClaudeState(t, hostHome, claudeStateWithServers(projectRoot))

	note := claudeMCPNote(hostHome, "", projectRoot)

	require.Empty(t, cmp.Diff(
		[]NotImported{{
			Item:   "MCP servers `checkout-db`, `docs-mcp`, `github-mcp`",
			Reason: "not copied; to add one, run `claude mcp add --scope user` in the sandbox",
			File:   filepath.Join(hostHome, claudeStateFile),
		}},
		note,
	))
	notShown := claudeStateNoteText(note)
	for _, hidden := range []string{
		"sk-untold-value", "beta-token-store", "beta-credentials.example",
		"/customers/beta/server", "hasTrustDialogAccepted",
	} {
		require.NotContains(t, notShown, hidden)
	}
}

// TestClaudeMCPNoteIsSilentWhenThereIsNothingToReport: a missing state file, one
// without server tables, and one whose servers all belong to foreign projects
// name no server.
func TestClaudeMCPNoteIsSilentWhenThereIsNothingToReport(t *testing.T) {
	t.Parallel()
	projectRoot := "/home/you/work/widget"
	for name, content := range map[string]string{
		"missing state file":  "",
		"no server tables":    `{"projects":{"` + projectRoot + `":{"hasTrustDialogAccepted":true}},"primaryApiKey":"k"}`,
		"local only foreign":  `{"projects":{"/customers/other":{"mcpServers":{"foreign":{"url":"u"}}}}}`,
		"empty server tables": `{"mcpServers":{},"projects":{"` + projectRoot + `":{"mcpServers":{}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hostHome := t.TempDir()
			if content != "" {
				writeClaudeState(t, hostHome, content)
			}

			require.Empty(t, claudeMCPNote(hostHome, "", projectRoot))
		})
	}
}

// TestClaudeMCPNoteSaysOnlyThatTheFileCouldNotBeRead: a state file the import
// cannot read — invalid JSON, or over the size bound — yields the
// could-not-be-read note alone, with no name of its hidden content.
func TestClaudeMCPNoteSaysOnlyThatTheFileCouldNotBeRead(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"invalid JSON": `{"mcpServers":{"tell-tale-server":{"command":"cat /etc/secret"},"trailing`,
		"over the cap": `{"mcpServers":{"big-server":{"command":"npx","env":{"KEY":"sk-untold-value"}},"fill":"` +
			strings.Repeat("b", claudeStateReadCap) + `"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hostHome := t.TempDir()
			writeClaudeState(t, hostHome, content)

			require.Empty(t, cmp.Diff([]NotImported{{
				Item:   "MCP servers",
				Reason: "the file could not be read, so its servers were not copied",
				File:   filepath.Join(hostHome, claudeStateFile),
			}},
				claudeMCPNote(hostHome, "", filepath.Join(hostHome, "project"))))
			notShown := claudeStateNoteText(claudeMCPNote(hostHome, "", ""))
			for _, hidden := range []string{"tell-tale-server", "/etc/secret", "big-server", "sk-untold-value"} {
				require.NotContains(t, notShown, hidden)
			}
		})
	}
}

// TestClaudeMCPNoteRefusesALinkOutOfTheHome: a state file reached through a
// link out of the home is refused like any out-of-home read.
func TestClaudeMCPNoteRefusesALinkOutOfTheHome(t *testing.T) {
	t.Parallel()
	hostHome := t.TempDir()
	require.NoError(t, os.Symlink("/etc/os-release", filepath.Join(hostHome, claudeStateFile)))

	require.Empty(t, cmp.Diff([]NotImported{{
		Item:   "MCP servers",
		Reason: "the file could not be read, so its servers were not copied",
		File:   filepath.Join(hostHome, claudeStateFile),
	}},
		claudeMCPNote(hostHome, "", "")))
	require.NotContains(t,
		claudeStateNoteText(claudeMCPNote(hostHome, "", "")), "PRETTY_NAME")
}

// TestClaudeMCPNoteRefusesAConfigDirOutOfTheHome: a CLAUDE_CONFIG_DIR outside
// the home is refused like a link out of it, and its path is still named.
func TestClaudeMCPNoteRefusesAConfigDirOutOfTheHome(t *testing.T) {
	t.Parallel()
	hostHome := t.TempDir()

	require.Empty(t, cmp.Diff([]NotImported{{
		Item:   "MCP servers",
		Reason: "the file could not be read, so its servers were not copied",
		File:   "/customers/beta/.claude.json",
	}},
		claudeMCPNote(hostHome, "/customers/beta", "")))
}

// TestClaudeMCPNoteReadsTheStateFileUnderCLAUDECONFIGDIR: an absolute config
// dir inside the home and a relative one hosted there both move the read, and
// the report names the moved path.
func TestClaudeMCPNoteReadsTheStateFileUnderCLAUDECONFIGDIR(t *testing.T) {
	t.Parallel()
	for name, configDir := range map[string]string{
		"absolute inside the home": "",
		"relative":                 "claude-meta",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hostHome := t.TempDir()
			if configDir == "" {
				configDir = filepath.Join(hostHome, "claude-home")
			}
			writeClaudeStateUnder(t, hostHome, configDir, claudeStateWithServers(""))

			fileWant := claudeStateHostPath(hostHome, configDir)
			if !filepath.IsAbs(fileWant) {
				t.Fatalf("the host path is not absolute: %q", fileWant)
			}

			require.Empty(t, cmp.Diff(
				[]NotImported{{
					Item:   "MCP server `github-mcp`",
					Reason: "not copied; to add one, run `claude mcp add --scope user` in the sandbox",
					File:   fileWant,
				}},
				claudeMCPNote(hostHome, configDir, ""),
			))
		})
	}
}
