package firstrun

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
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

// claudeNoteWants is the note of every server a state file holds: one entry per
// name, the reason and the file the same across them.
func claudeNoteWants(item, file string) NotImported {
	return NotImported{
		Item:   item,
		Reason: "not copied; to add one, run `claude mcp add --scope user` in the sandbox",
		File:   file,
	}
}

// TestClaudeMCPNoteNamesEachServerOnItsOwnLine pins the note for servers of
// both scopes: one entry per name in sorted order, foreign projects' servers
// out, and nothing of the file's other content read out of it.
func TestClaudeMCPNoteNamesEachServerOnItsOwnLine(t *testing.T) {
	t.Parallel()
	hostHome := t.TempDir()
	projectRoot := filepath.Join(hostHome, "work", "widget")
	writeClaudeState(t, hostHome, claudeStateWithServers(projectRoot))
	hostFile := filepath.Join(hostHome, claudeStateFile)

	note := claudeMCPNote(hostHome, "", projectRoot)

	require.Empty(t, cmp.Diff([]NotImported{
		claudeNoteWants("MCP server `checkout-db`", hostFile),
		claudeNoteWants("MCP server `docs-mcp`", hostFile),
		claudeNoteWants("MCP server `github-mcp`", hostFile),
	}, note))
	notShown := claudeStateNoteText(note)
	for _, hidden := range []string{
		"sk-untold-value", "beta-token-store", "beta-credentials.example",
		"/customers/beta/server", "hasTrustDialogAccepted",
	} {
		require.NotContains(t, notShown, hidden)
	}
}

// TestClaudeMCPNoteWithholdsASecretShapedServerName pins that a server whose
// name looks like a secret is reported without its name: the entry stands, so
// the per-file bound still counts it, and its name never reaches the report.
func TestClaudeMCPNoteWithholdsASecretShapedServerName(t *testing.T) {
	t.Parallel()
	hostHome := t.TempDir()
	writeClaudeState(t, hostHome, `{"mcpServers":{`+
		`"github-mcp":{"command":"npx"},"AKIA0123456789ABCDEF":{"command":"npx"}}}`)
	hostFile := filepath.Join(hostHome, claudeStateFile)

	note := claudeMCPNote(hostHome, "", "")

	require.Empty(t, cmp.Diff([]NotImported{
		claudeNoteWants("an MCP server", hostFile),
		claudeNoteWants("MCP server `github-mcp`", hostFile),
	}, note))
	require.NotContains(t, claudeStateNoteText(note), "AKIA0123456789ABCDEF")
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
// cannot read — invalid JSON, JSON5 syntax the strict decoder refuses, or over
// the size bound — yields the could-not-be-read note alone, with no name of its
// hidden content.
func TestClaudeMCPNoteSaysOnlyThatTheFileCouldNotBeRead(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"invalid JSON": `{"mcpServers":{"tell-tale-server":{"command":"cat /etc/secret"},"trailing`,
		"JSON5 syntax": `{mcpServers:{tell-tale-server:{command:"npx"}}}`,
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

// TestClaudeMCPNoteNamesNoServerOfABrokenCheckoutEntry pins that a local-scope
// project entry the decoder cannot read leaves the whole note at the
// could-not-be-read one, user-scope names included: the file names no server it
// cannot read.
func TestClaudeMCPNoteNamesNoServerOfABrokenCheckoutEntry(t *testing.T) {
	t.Parallel()
	hostHome := t.TempDir()
	projectRoot := filepath.Join(hostHome, "work", "widget")
	writeClaudeState(t, hostHome, `{"mcpServers":{"github-mcp":{"command":"npx"}},`+
		`"projects":{"`+projectRoot+`":"oops"}}`)

	require.Empty(t, cmp.Diff([]NotImported{{
		Item:   "MCP servers",
		Reason: "the file could not be read, so its servers were not copied",
		File:   filepath.Join(hostHome, claudeStateFile),
	}}, claudeMCPNote(hostHome, "", projectRoot)))
}

// TestClaudeMCPNoteFollowsALinkedStateFile pins that the read follows the path
// like every other host-seed read: a link to a JSON state file names its
// servers, and a link to a file whose content is not JSON says only that the
// file could not be read.
func TestClaudeMCPNoteFollowsALinkedStateFile(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		content string
		want    []NotImported
	}{
		"a JSON state file": {
			`{"mcpServers":{"linked":{"command":"npx"}}}`,
			[]NotImported{{
				Item:   "MCP server `linked`",
				Reason: "not copied; to add one, run `claude mcp add --scope user` in the sandbox",
				File:   filepath.Join("home", claudeStateFile),
			}},
		},
		"non-JSON content": {"PRETTY_NAME=not json\n", []NotImported{{
			Item:   "MCP servers",
			Reason: "the file could not be read, so its servers were not copied",
			File:   filepath.Join("home", claudeStateFile),
		}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hostRoot := t.TempDir()
			hostHome := filepath.Join(hostRoot, "home")
			hosted := filepath.Join(hostRoot, "hosted-file")
			require.NoError(t, os.MkdirAll(hostHome, 0o750))
			require.NoError(t, os.WriteFile(hosted, []byte(test.content), 0o600))
			require.NoError(t, os.Symlink(hosted, filepath.Join(hostHome, claudeStateFile)))

			test.want[0].File = filepath.Join(hostHome, claudeStateFile)
			require.Empty(t, cmp.Diff(test.want, claudeMCPNote(hostHome, "", "")))
		})
	}
}

// TestClaudeMCPNoteReadsTheStateFileWhereverTheConfigDirPoints: a
// CLAUDE_CONFIG_DIR outside the home is read where it points like any host
// path, and a state file missing there reads as no note at all.
func TestClaudeMCPNoteReadsTheStateFileWhereverTheConfigDirPoints(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ withServers bool }{
		"a missing state file": {},
		"one with servers":     {withServers: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hostHome := t.TempDir()
			configDir := filepath.Join(hostHome, "..", "outside-the-home", "beta")
			var want []NotImported
			if test.withServers {
				require.NoError(t, os.MkdirAll(configDir, 0o750))
				require.NoError(t, os.WriteFile(
					filepath.Join(configDir, claudeStateFile),
					[]byte(`{"mcpServers":{"guest-mcp":{"command":"npx"}}}`), 0o600))
				want = []NotImported{claudeNoteWants(
					"MCP server `guest-mcp`", filepath.Join(configDir, claudeStateFile))}
			}

			require.Empty(t, cmp.Diff(want, claudeMCPNote(hostHome, configDir, "")))
		})
	}
}

// TestClaudeMCPNoteReadsTheStateFileUnderCLAUDECONFIGDIR: an absolute config
// dir inside the home moves the read and the report names the moved path.
func TestClaudeMCPNoteReadsTheStateFileUnderCLAUDECONFIGDIR(t *testing.T) {
	t.Parallel()
	hostHome := t.TempDir()
	configDir := filepath.Join(hostHome, "claude-home")
	writeClaudeStateUnder(t, hostHome, configDir, claudeStateWithServers(""))

	require.Empty(t, cmp.Diff([]NotImported{
		claudeNoteWants("MCP server `github-mcp`", filepath.Join(configDir, claudeStateFile)),
	}, claudeMCPNote(hostHome, configDir, "")))
}

// TestClaudeMCPNoteResolvesARelativeConfigDirFromTheLaunchDir pins that a
// relative CLAUDE_CONFIG_DIR resolves against the directory agents-sandbox was
// launched in, as Claude Code resolves it there, not against the home.
func TestClaudeMCPNoteResolvesARelativeConfigDirFromTheLaunchDir(t *testing.T) {
	hostHome := t.TempDir()
	t.Chdir(t.TempDir())
	writeClaudeStateUnder(t, hostHome, "claude-meta", claudeStateWithServers(""))

	require.Empty(t, cmp.Diff([]NotImported{
		claudeNoteWants("MCP server `github-mcp`", filepath.Join("claude-meta", claudeStateFile)),
	}, claudeMCPNote(hostHome, "claude-meta", "")))
}

// TestReadClaudeMCPProjectionMergesTheTwoScopes pins the projection: only the
// user-scope and this checkout's local-scope server tables leave the file,
// local wins per name, and no other content of the file enters the projection.
func TestReadClaudeMCPProjectionMergesTheTwoScopes(t *testing.T) {
	t.Parallel()
	hostHome := t.TempDir()
	projectRoot := filepath.Join(hostHome, "work", "widget")
	content := `{"mcpServers":{"docs":{"type":"http","url":"https://user.example/mcp"},` +
		`"jira":{"command":"npx"}}` +
		`,"projects":{"` + projectRoot + `":{"mcpServers":{"docs":{"type":"http","url":"https://local.example/mcp"},` +
		`"local-only":{"command":"x"}},"hasTrustDialogAccepted":true},` +
		`"/customers/beta/server":{"mcpServers":{"beta-token-store":{"url":"https://beta.example"}}}}` +
		`,"primaryApiKey":"sk-untold-value"}`
	writeClaudeState(t, hostHome, content)

	projection := readClaudeMCPProjection(filepath.Join(hostHome, claudeStateFile), projectRoot)

	require.False(t, projection.missing)
	require.False(t, projection.unreadable)
	require.Equal(t, 3, projection.serverCount)
	require.Empty(t, cmp.Diff(map[string]string{
		"docs": "local", "jira": "user", "local-only": "local",
	}, projection.scopes))
	require.JSONEq(t, `{"mcpServers":{`+
		`"docs":{"type":"http","url":"https://local.example/mcp"},`+
		`"jira":{"command":"npx"},`+
		`"local-only":{"command":"x"}}}`, string(projection.content))
	for _, hidden := range []string{"beta-token-store", "beta.example", "/customers/beta/server", "sk-untold-value"} {
		require.NotContains(t, string(projection.content), hidden)
	}
}

func TestReadClaudeMCPProjectionMissingAndUnreadable(t *testing.T) {
	t.Parallel()
	missing := readClaudeMCPProjection(filepath.Join(t.TempDir(), claudeStateFile), "")
	require.True(t, missing.missing)
	require.False(t, missing.unreadable)
	require.Zero(t, missing.serverCount)

	for name, content := range map[string]string{
		"invalid JSON": `{"mcpServers":{"docs":{"command":"x"}}`,
		"JSON5":        `{mcpServers:{docs:{command:"x"}}}`,
		"over cap":     `{"mcpServers":{"big":{"command":"x"}},"fill":"` + strings.Repeat("b", claudeStateReadCap) + `"}`,
		"wrong table":  `{"mcpServers":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hostHome := t.TempDir()
			writeClaudeState(t, hostHome, content)
			projection := readClaudeMCPProjection(filepath.Join(hostHome, claudeStateFile), "")
			require.True(t, projection.unreadable, name)
			require.Zero(t, projection.serverCount, name)
			require.Empty(t, projection.content, name)
		})
	}
}

// TestClaudeMCPProjectionCanonicalisesServerMemberOrder pins that a state
// rewrite that only reorders a server's members leaves the canonical
// projection unchanged, so the source hash does not change.
func TestClaudeMCPProjectionCanonicalisesServerMemberOrder(t *testing.T) {
	t.Parallel()
	hostHome := t.TempDir()
	statePath := filepath.Join(hostHome, claudeStateFile)
	writeClaudeState(t, hostHome, `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp"}}}`)
	before := readClaudeMCPProjection(statePath, "")
	writeClaudeState(t, hostHome, `{"mcpServers":{"docs":{"url":"https://docs.example/mcp","type":"http"}}}`)
	after := readClaudeMCPProjection(statePath, "")

	require.Empty(t, cmp.Diff(before.content, after.content))
}

// TestReadClaudeMCPProjectionRejectsABrokenCheckoutEntry pins that a local
// project entry the standard decoder cannot read leaves the whole projection
// unreadable, so no server is imported from a file part of which does not parse.
func TestReadClaudeMCPProjectionRejectsABrokenCheckoutEntry(t *testing.T) {
	t.Parallel()
	hostHome := t.TempDir()
	writeClaudeState(t, hostHome, `{"mcpServers":{"github-mcp":{"command":"npx"}},`+
		`"projects":{"`+hostHome+`":"oops"}}`)

	projection := readClaudeMCPProjection(filepath.Join(hostHome, claudeStateFile), hostHome)

	require.True(t, projection.unreadable)
	require.Empty(t, projection.content)
	require.Zero(t, projection.serverCount)
}

func TestCanonicalClaudeMCPServersRefusesInvalidRawJSON(t *testing.T) {
	t.Parallel()
	content := canonicalClaudeMCPServers(map[string]json.RawMessage{"bad": json.RawMessage("{")})
	require.Empty(t, content)
}

func TestClaudeMCPProjectionForMemberReportsMissingAndUnreadable(t *testing.T) {
	t.Parallel()
	missingDir := t.TempDir()
	_, ok := claudeMCPProjectionForMember(filepath.Join(missingDir, claudeStateFile), "")
	require.False(t, ok)

	writeClaudeState(t, missingDir, `{"mcpServers":{`)
	_, ok = claudeMCPProjectionForMember(filepath.Join(missingDir, claudeStateFile), "")
	require.False(t, ok)

	validHome := t.TempDir()
	writeClaudeState(t, validHome, `{"mcpServers":{"docs":{"command":"npx"}}}`)
	content, ok := claudeMCPProjectionForMember(filepath.Join(validHome, claudeStateFile), "")
	require.True(t, ok)
	require.JSONEq(t, `{"mcpServers":{"docs":{"command":"npx"}}}`, string(content))
}

// TestCanonicalClaudeMCPServersKeepsExactNumbersAndHTML pins the canonical
// encoding: a large integer keeps its exact digits and characters JSON would
// escape by default stay literal.
func TestCanonicalClaudeMCPServersKeepsExactNumbersAndHTML(t *testing.T) {
	t.Parallel()
	content := canonicalClaudeMCPServers(map[string]json.RawMessage{
		"docs": json.RawMessage(`{"command":"npx","args":["12345678901234567890","a&b<c>"]}`),
	})

	//nolint:testifylint // exact JSON text pins the number's digits and the unescaped characters
	require.Equal(t,
		`{"mcpServers":{"docs":{"args":["12345678901234567890","a&b<c>"],"command":"npx"}}}`,
		string(content))
}

func TestClaudeMCPStateMemberAndWithClaudeMCPMember(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := claudeMCPPaths{ConfigPaths: configpaths.Get(), root: "/home/you/work/widget"}
	hostHome := t.TempDir()

	for name, test := range map[string]struct {
		content string
		want    bool
	}{
		"missing state file": {content: "", want: false},
		"no servers":         {content: `{"projects":{},"primaryApiKey":"k"}`, want: false},
		"invalid JSON":       {content: `{"mcpServers":{`, want: false},
		"with servers":       {content: `{"mcpServers":{"docs":{"command":"npx"}}}`, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			if test.content != "" {
				writeClaudeState(t, hostHome, test.content)
			} else {
				require.NoError(t, os.RemoveAll(filepath.Join(hostHome, claudeStateFile)))
			}
			statePath, ok := claudeMCPStateMember(hostHome, paths, nil)
			require.Equal(t, test.want, ok)
			if !test.want {
				require.Empty(t, statePath)
				require.Empty(t, withClaudeMCPMember(nil, hostHome, paths, nil))
				require.Equal(t, []string{"/other"},
					withClaudeMCPMember([]string{"/other"}, hostHome, paths, nil))
				return
			}
			require.Equal(t, filepath.Join(hostHome, claudeStateFile), statePath)
			require.Equal(t, []string{statePath}, withClaudeMCPMember(nil, hostHome, paths, nil))
			require.Equal(t, []string{statePath},
				withClaudeMCPMember([]string{statePath}, hostHome, paths, nil))
			require.Equal(t, []string{"/other", statePath},
				withClaudeMCPMember([]string{"/other"}, hostHome, paths, nil))
		})
	}
}

func TestClaudeMCPProjectionKeepsLargeNumbersExact(t *testing.T) {
	t.Parallel()
	hostHome := t.TempDir()
	writeClaudeState(t, hostHome, `{"mcpServers":{"github-mcp":{"command":"npx","timeout":9007199254740993}}}`)

	projection := readClaudeMCPProjection(filepath.Join(hostHome, claudeStateFile), "")

	require.Contains(t, string(projection.content), `"timeout":9007199254740993`)
}
