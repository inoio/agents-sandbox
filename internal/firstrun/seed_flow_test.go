package firstrun

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// TestSeedFromHostLeavesTheSecretFileEditInPlaceWhenAHeuristicSecretWriteConflicts
// pins the heuristic seed's conflict handling: a competing edit landing between
// parsing and installing aborts the host file's install without overwriting the
// edit or writing a managed copy, and the seed reports the changed secret file
// for reconciliation without claiming the file was migrated.
func TestSeedFromHostLeavesTheSecretFileEditInPlaceWhenAHeuristicSecretWriteConflicts(t *testing.T) {
	const competing = "OPERATOR:\n  value: user-secret-value\n  hosts: [mine.example]\n"
	for name, prepare := range map[string]func(t *testing.T, path string){
		"absent before the seed": func(*testing.T, string) {},
		"existing before the seed": func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, os.WriteFile(path,
				[]byte("PRE_SEED: {value: old-secret, hosts: [old.example]}\n"), 0o600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			restore := writeTransferSecret
			t.Cleanup(func() { writeTransferSecret = restore })
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
			scopeDir := paths.UserSlugConfigDir("widget-abc")
			secretFile := filepath.Join(scopeDir, "env.secret.yaml")
			prepare(t, secretFile)
			writeTransferSecret = func(dir string, credential readback.Credential) (envsecret.SecretEdit, error) {
				require.Equal(t, scopeDir, dir)
				require.NoError(t, os.WriteFile(secretFile, []byte(competing), 0o600))
				return envsecret.SecretEdit{}, fmt.Errorf("firstrun: write secret %s: secret %q in %s: %w",
					credential.EnvVar, credential.EnvVar, secretFile, envsecret.ErrSecretFileChanged)
			}

			result, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

			require.Error(t, err)
			require.Zero(t, result.Secrets)
			content, readErr := os.ReadFile(secretFile)
			require.NoError(t, readErr)
			require.Equal(t, competing, string(content), "the competing edit must survive")
			_, statErr := os.Stat(filepath.Join(scopeDir, "hermes", "config.yaml"))
			require.ErrorIs(t, statErr, os.ErrNotExist, "no managed copy is written")
			require.ErrorContains(t, err, secretFile)
			require.ErrorContains(t, err, "conflict")
			require.ErrorContains(t, err, "reconcile")
			require.ErrorContains(t, err, filepath.Join(hostHome, hermesHostConfigPath))
			require.NotContains(t, err.Error(), "the install wrote")
			require.NotContains(t, err.Error(), "user-secret-value")
			require.NotContains(t, err.Error(), "old-secret")
			require.NotContains(t, err.Error(), "sk-inline")
		})
	}
}

// claudeMCPPaths pins the workspace root the seed's local-scope lookup of the
// host state file reads: the mock reports none, and a real run reports the
// checkout bound as /workspace.
type claudeMCPPaths struct {
	configpaths.ConfigPaths

	root string
}

func (p claudeMCPPaths) WorkspaceRoot() string { return p.root }

// TestSeedFromHostReportsClaudeMCPServersNotCopied drives the state-file note
// through the host import: a claude-code import names each server of both
// scopes on its own line, also when no config was imported at all, any other
// agent stays silent, a missing state file reports nothing, and an errored
// import reports no note at all.
func TestSeedFromHostReportsClaudeMCPServersNotCopied(t *testing.T) {
	for name, test := range map[string]struct {
		agentName   string
		configDir   string
		launchDir   bool
		projectRoot bool
		withServers bool
		seedError   bool
	}{
		"claude-code": {
			agentName: claudeCodeName, projectRoot: true, withServers: true,
		},
		"another agent": {
			agentName: "hermes", withServers: true,
		},
		"no state file": {
			agentName: claudeCodeName, projectRoot: true, withServers: false,
		},
		"claude config dir": {
			agentName: claudeCodeName, configDir: "claude-meta", launchDir: true, projectRoot: true, withServers: true,
		},
		"seed error": {
			agentName: claudeCodeName, projectRoot: true, withServers: true, seedError: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			hostHome := t.TempDir()
			if test.launchDir {
				// A relative config dir resolves against the directory the
				// launcher runs in, so the test moves there to write and read
				// the moved file.
				t.Chdir(t.TempDir())
			}
			projectRoot := filepath.Join(hostHome, "work", "widget")
			if test.withServers {
				// The value rows of the file stay in it: the note can carry
				// their server names and nothing else of their content.
				content := `{"mcpServers":{"github-mcp":{"command":"npx"},"value-store":{"url":"sk-untold-value"}}` +
					`,"projects":{"` + projectRoot + `":{"mcpServers":{"checkout-db":{"command":"x"}}}}}`
				if test.configDir != "" {
					writeClaudeStateUnder(t, hostHome, test.configDir, content)
				} else {
					writeClaudeState(t, hostHome, content)
				}
			}
			root := ""
			if test.projectRoot {
				root = projectRoot
			}
			paths := claudeMCPPaths{ConfigPaths: configpaths.Get(), root: root}
			// The tests never read the ambient environment: a set
			// CLAUDE_CONFIG_DIR would move the read away from the test's home.
			var options SeedOptions
			if test.configDir != "" {
				options.LookupEnv = func(varName string) (string, bool) {
					if varName == claudeConfigDirVar {
						return test.configDir, true
					}
					return "", false
				}
			} else {
				options.LookupEnv = func(string) (string, bool) { return "", false }
			}
			facts := Facts{Agent: test.agentName, Slug: "widget-abc"}
			if test.seedError {
				facts.Slug = ""
			}

			result, err := SeedFromHost(facts, paths, hostHome, options)

			if test.seedError {
				require.Error(t, err)
				require.Empty(t, result.NotImported)
				return
			}
			require.NoError(t, err)
			hostFile := claudeStateHostPath(hostHome, test.configDir)
			want := []NotImported(nil)
			if test.agentName == claudeCodeName && test.withServers {
				want = []NotImported{
					{
						Item:   "MCP server `checkout-db`",
						Reason: "not copied; to add one, run `claude mcp add --scope user` in the sandbox",
						File:   hostFile,
					},
					{
						Item:   "MCP server `github-mcp`",
						Reason: "not copied; to add one, run `claude mcp add --scope user` in the sandbox",
						File:   hostFile,
					},
					{
						Item:   "MCP server `value-store`",
						Reason: "not copied; to add one, run `claude mcp add --scope user` in the sandbox",
						File:   hostFile,
					},
				}
			}
			require.Empty(t, cmp.Diff(want, result.NotImported))
			if len(want) > 0 {
				require.NotContains(t, claudeStateNoteText(result.NotImported), "sk-untold-value")
			}
		})
	}
}
