package analyser

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

const (
	rawMainMember    = ".config/opencode/opencode.jsonc"
	rawSiblingMember = ".config/opencode/opencode.json"
)

// writeHostConfig writes a host config file of the agent into the mocked host
// home and returns its path.
func writeHostConfig(t *testing.T, facts ManagedConfigFacts, member, content string) string {
	t.Helper()
	hostHome, err := facts.Paths.UserHomeDir()
	require.NoError(t, err)
	file := filepath.Join(hostHome, member)
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	return file
}

// nextStart is the config the next launch provisions, by home-relative path: the
// merged snippets, and the host files it copies.
func nextStart(t *testing.T, facts ManagedConfigFacts) map[string]string {
	t.Helper()
	profile, ok := agent.Lookup(facts.Agent)
	require.True(t, ok)
	hostHome, err := facts.Paths.UserHomeDir()
	require.NoError(t, err)
	files, err := reprovision.LoadConfigFilesForHost(agent.Resolve(profile), facts.Slug, hostHome,
		reprovision.VMHomeDir, termio.DiscardLogger(), facts.ProvisionHostConfig)
	require.NoError(t, err)
	byVMPath := maps.Clone(files.Provisioned)
	if files.HasSnippets {
		byVMPath = map[string][]byte{files.MergedPath: files.Merged}
	}
	provisioned := map[string]string{}
	for vmPath, content := range byVMPath {
		relative, err := filepath.Rel(reprovision.VMHomeDir, vmPath)
		require.NoError(t, err)
		provisioned[relative] = string(content)
	}
	return provisioned
}

func TestStrictWriteBackCreatesTheFirstSnippetFromTheChangesOfAnEmptyStart(t *testing.T) {
	facts, ui := strictFacts(t, `{}`,
		`{"compaction":{"buffer":"2%","auto":true},"not_reviewed":true}`)
	facts.ProvisionHostConfig = true

	findings := managedConfigFindings(t, facts)

	content := managedContent(t, findings)
	require.JSONEq(t, `{"compaction":{"buffer":"2%","auto":true}}`, content)
	managed := findings[0].Writes[0].ManagedConfig()
	require.Equal(t, ManagedConfigAbsent, managed.Replaces)
	require.True(t, managed.CreatesFirstSnippet)
	require.True(t, managed.ProvisionHostConfig)
	require.False(t, FirstSnippetDisplacesHostConfig(facts))
	require.Empty(t, ui.WarnCalls)
	settings := managed.SelectionSettings
	require.True(t, slices.ContainsFunc(settings, func(setting transfer.ImportSetting) bool {
		return setting.Name == "not_reviewed" && setting.Unreviewed && setting.Asked && setting.Selectable &&
			setting.Shown == "true or false"
	}), "the unreviewed setting is offered on its own line")

	writePerSlugConfig(t, facts.Paths, content)
	require.Len(t, nextStart(t, facts), 1)
	for _, merged := range nextStart(t, facts) {
		require.JSONEq(t, content, merged, "the next start keeps all that was saved")
	}
}

func TestStrictWriteBackMarksNoFirstSnippetBesideASnippet(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"lsp":false}`)
	writeHostConfig(t, facts, rawSiblingMember, `{"share":"manual"}`)
	facts.ProvisionHostConfig = true
	facts.BaselineMembers = []string{rawSiblingMember}

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, managedContent(t, findings))
	require.False(t, findings[0].Writes[0].ManagedConfig().CreatesFirstSnippet)
}

func TestStrictWriteBackCreatesNoSnippetThatWouldDisplaceAProvisionedFile(t *testing.T) {
	for name, members := range map[string][]string{
		"the raw main file":       {rawMainMember},
		"a raw sibling":           {rawSiblingMember},
		"a missing member record": nil,
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{"share":"manual"}`, `{"share":"manual","compaction":{"buffer":"2%"}}`)
			facts.BaselineMembers = members
			for _, member := range members {
				if member != rawMainMember {
					writeManagedConfig(t, facts.Home, member, `{}`)
				}
			}

			require.Empty(t, managedConfigFindings(t, facts))

			require.Len(t, ui.WarnCalls, 1)
			require.Contains(
				t,
				ui.WarnCalls[0],
				"Create `"+filepath.Join(perSlugAgentDir(facts.Paths), "opencode.jsonc")+"`",
			)
			require.NotContains(t, ui.WarnCalls[0], "--setup")
		})
	}
}

func TestStrictWriteBackCreatesASnippetBesideAStaleConfigJSON(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	facts.BaselineMembers = []string{".config/opencode/config.json"}
	writeManagedConfig(t, facts.Home, ".config/opencode/config.json", `{"theme":"x"}`)

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, managedContent(t, managedConfigFindings(t, facts)))
	require.Empty(t, ui.WarnCalls)
}

// A host file provisioning copies now is displaced too, also one that appeared
// after the launch.
func TestStrictWriteBackPointsToTheImportForACopiedHostConfig(t *testing.T) {
	for name, members := range map[string][]string{
		"copied at the launch":      {rawSiblingMember},
		"appeared after the launch": {},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
			facts.BaselineMembers = members
			facts.ProvisionHostConfig = true
			host := writeHostConfig(t, facts, rawSiblingMember, `{"share":"manual"}`)

			require.Empty(t, managedConfigFindings(t, facts))

			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], host)
			require.Regexp(t, "agents-sandbox run --agent opencode2 --setup.*then set `provision-host-config: false`",
				ui.WarnCalls[0])
			require.True(t, FirstSnippetDisplacesHostConfig(facts))
			require.JSONEq(t, `{"share":"manual"}`, nextStart(t, facts)[rawSiblingMember], "the host file stays")
		})
	}
}

func TestStrictWriteBackSavesBesideAHostConfigThatIsNotCopied(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	writeHostConfig(t, facts, rawMainMember, `{"share":"manual"}`)

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, managedContent(t, managedConfigFindings(t, facts)))
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackSavesNothingWhenTheHostConfigCannotBeChecked(t *testing.T) {
	for name, breakHost := range map[string]func(t *testing.T, facts *ManagedConfigFacts){
		"no host home": func(t *testing.T, facts *ManagedConfigFacts) {
			configpathstest.WithMockConfigPathsHomeError(t, os.ErrPermission)
			facts.Paths = configpaths.Get()
		},
		"a config that does not load": func(t *testing.T, facts *ManagedConfigFacts) {
			testutil.WriteFile(t, configpathstest.CreateDir(facts.Paths.UserConfigDir()), "config.yaml",
				"home:\n  .config/opencode/opencode.jsonc:\n    source: config.yaml\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
			breakHost(t, &facts)

			require.Empty(t, managedConfigFindings(t, facts))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "Create `")
			require.True(t, FirstSnippetDisplacesHostConfig(facts))
		})
	}
}

func TestStrictWriteBackVerifiesAnIntegrationAddedByTheFirstSnippet(t *testing.T) {
	const candidate = `{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`
	facts, ui := strictFacts(t, `{}`, candidate)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, candidate, managedContent(t, findings))
	require.True(t, findings[0].AlwaysAsk)
	require.NotEmpty(t, findings[0].Writes[0].ManagedConfig().IntegrationProvisioning)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackSaysNothingBesideAProvisionedFileWithoutAChangeToSave(t *testing.T) {
	facts, ui := strictFacts(t, `{"share":"manual","compaction":{"auto":true}}`, `{"share":"manual"}`)
	facts.BaselineMembers = []string{rawMainMember}

	require.Empty(t, managedConfigFindings(t, facts))
	require.Empty(t, ui.WarnCalls)
}

// A home: entry for a sibling config file takes effect as soon as its source
// appears, so it displaces also while there is no source.
func TestStrictWriteBackCreatesNoSnippetBesideAHomeEntryForASiblingConfig(t *testing.T) {
	for name, sourceExists := range map[string]bool{"without its source": false, "with its source": true} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
			configDir := configpathstest.CreateDir(facts.Paths.UserConfigDir())
			testutil.WriteFile(t, configDir, "config.yaml",
				"home:\n  "+rawSiblingMember+":\n    source: sibling.json\n")
			if sourceExists {
				testutil.WriteFile(t, configDir, "sibling.json", `{"share":"manual"}`)
			}

			require.Empty(t, managedConfigFindings(t, facts))

			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "Create `")
			require.NotContains(t, ui.WarnCalls[0], "--setup")
			require.True(t, FirstSnippetDisplacesHostConfig(facts))
		})
	}
}

func TestStrictWriteBackCreatesASnippetBesideAHomeEntryForAnotherFile(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	testutil.WriteFile(t, configpathstest.CreateDir(facts.Paths.UserConfigDir()), "config.yaml",
		"home:\n  .config/opencode/config.json:\n    source: other.json\n")

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, managedContent(t, managedConfigFindings(t, facts)))
	require.Empty(t, ui.WarnCalls)
	require.False(t, FirstSnippetDisplacesHostConfig(facts))
}

func TestFirstSnippetDisplacesHostConfigWithoutAWriteBackPolicy(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{}`)
	facts.Agent = "no-such-agent"

	require.True(t, FirstSnippetDisplacesHostConfig(facts))
}
