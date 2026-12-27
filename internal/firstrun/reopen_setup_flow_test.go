package firstrun

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestReopenSetupProtectsTheEffectiveAgentConfig(t *testing.T) {
	for _, existing := range []string{"opencode2/opencode-extra.jsonc", "opencode2/config.json", "opencode/opencode.jsonc"} {
		t.Run(existing, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
			const slug = "widget-abc"
			facts, err := BuildFacts("opencode2", slug, hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
			require.NoError(t, err)
			facts.ReopenSetup(paths, hostHome, false)
			require.NoError(t, facts.seedConflict)

			// An existing config can appear in another scope while the menu is open.
			const otherConfig = `{"share":"manual"}`
			writeHostFile(t, paths.UserConfigDir(), existing, otherConfig)
			_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{})
			conflictPath := filepath.Join(paths.UserConfigDir(), existing)
			if filepath.Dir(existing) == "opencode" {
				conflictPath = filepath.Dir(conflictPath)
				require.ErrorContains(t, err, "would displace the active legacy config directory")
			}
			require.ErrorContains(t, err, conflictPath)
			require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir(slug), "opencode2", "opencode.jsonc"))
			kept, err := os.ReadFile(filepath.Join(paths.UserConfigDir(), existing))
			require.NoError(t, err)
			require.JSONEq(t, otherConfig, string(kept))
		})
	}
}

func TestReopenSetupKeepsExistingInstructionsAndImportsConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
	writeHostFile(t, hostHome, ".config/opencode/AGENTS.md", "Host instructions\n")
	writeHostFile(t, hostHome, ".config/opencode/commands/guest-only.md", "Do not displace a guest-owned file\n")
	const slug = "widget-abc"
	slugDir := paths.UserSlugConfigDir(slug)
	const instructions = "opencode2/AGENTS.md"
	const keptContent = "Existing instructions\n"
	writeHostFile(t, slugDir, instructions, keptContent)
	writeHostFile(t, paths.UserConfigDir(), "opencode2/opencode.jsonc", `{"snapshot":false}`)
	writeHostFile(t, paths.UserConfigDir(), "opencode2/opencode-ignored.jsonc/note.md", "Not a snippet\n")
	writeHostFile(
		t,
		paths.UserConfigDir(),
		"config.yaml",
		"memory: 1024\nhome:\n  .config/opencode/AGENTS.md: instructions.md\n  elsewhere/config.json: current.json\n",
	)
	writeHostFile(t, paths.UserConfigDir(), "opencode/opencode.jsonc", `{"share":"manual"}`)
	facts, err := BuildFacts("opencode2", slug, hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	facts.ReopenSetup(paths, hostHome, false)
	require.NoError(t, facts.seedConflict)
	requireSetupChoices(t, facts, ChoiceLearnFromHost, ChoiceLearnByUsing, ChoiceLearnFromHost, ChoiceManual)

	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{})
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "commands", "guest-only.md"))
	kept, err := os.ReadFile(filepath.Join(slugDir, instructions))
	require.NoError(t, err)
	require.Equal(t, keptContent, string(kept))
	merged, err := configmerge.BuildMergedWithout("opencode.jsonc", "opencode*.json*", []string{
		filepath.Join(paths.UserConfigDir(), "opencode2"), filepath.Join(slugDir, "opencode2"),
	}, "")
	require.NoError(t, err)
	require.JSONEq(t, `{"snapshot":false,"share":"disabled"}`, string(merged.Content))
}

func TestReopenSetupWithoutHostConfigDoesNotOfferInstructionsOnlySeed(t *testing.T) {
	facts := Facts{
		LearnEnabled:     true,
		Agent:            "opencode2",
		InstructionFiles: []string{"AGENTS.md"},
		Prior:            state.FirstRunRecord{Choice: state.FirstRunLearned, SourceHash: "unchanged"},
		HostSourceHash:   "unchanged",
	}
	require.False(t, Offer(facts))
	facts.ReopenSetup(nil, "", false)
	requireSetupChoices(t, facts, ChoiceLearnByUsing, ChoiceLearnByUsing, ChoiceManual)
	facts.LearnEnabled = false
	require.False(t, Offer(facts))
}

func requireSetupChoices(t *testing.T, facts Facts, wantDefault Choice, wantChoices ...Choice) {
	t.Helper()
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(prompt string, choices []termio.Choice, recommended string) (string, error) {
		require.Contains(t, prompt, "Opening this menu does not reset it.")
		require.Contains(t, prompt, firstRunQuestion)
		if facts.seedConflict != nil {
			require.Contains(t, prompt, "Host import is unavailable: "+facts.seedConflict.Error())
		} else {
			require.NotContains(t, prompt, "Host import is unavailable:")
		}
		keys := make([]Choice, 0, len(choices))
		for _, choice := range choices {
			keys = append(keys, Choice(choice.Key))
		}
		require.Equal(t, wantChoices, keys)
		require.Equal(t, string(wantDefault), recommended)
		return recommended, nil
	}
	outcome, offered := Prompt(ui, facts)
	require.True(t, offered)
	require.Equal(t, wantDefault, outcome.Choice)
}

func TestReopenSetupNamesConflictsBeforeOfferingHostImport(t *testing.T) {
	for _, test := range []struct {
		name     string
		layer    configpaths.ScopeKind
		strict   bool
		existing string
		content  string
		message  string
	}{
		{"project overlap with the second host member", configpaths.ScopeProject, true, "opencode2/opencode-extra.jsonc", `{"share":"manual"}`, "would overlap"},
		{"heuristic snippet", configpaths.ScopeGenericUser, false, "opencode2/opencode-extra.jsonc", `{"snapshot":false}`, "would overlap"},
		{"per-slug transfer file cannot be reused", configpaths.ScopePerSlugUser, true, "opencode2/opencode.jsonc", `{"snapshot":false}`, "overlap with the existing transfer unit"},
		{"invalid snippet", configpaths.ScopeGenericUser, true, "opencode2/opencode-extra.jsonc", `{"share":`, "cannot check the existing agent config"},
		{"non-object snippet", configpaths.ScopeGenericUser, true, "opencode2/opencode-extra.jsonc", `[]`, "cannot check the existing agent config"},
		{"plural snapshot group", configpaths.ScopeGenericUser, true, "opencode2/opencode-extra.jsonc", `{"snapshots":true}`, "would overlap"},
		{"main config home mapping", configpaths.ScopeProject, true, "config.yaml", "home:\n  .config/opencode/opencode.jsonc: current.json\n", ".config/opencode/opencode.jsonc"},
		{"invalid home path", configpaths.ScopeGenericUser, true, "config.yaml", "home:\n  ../opencode.jsonc: current.json\n", "escapes the home directory"},
		{"invalid home manifest", configpaths.ScopeGenericUser, true, "config.yaml", "home: invalid\n", "home"},
		{"config directory is a file", configpaths.ScopePerSlugUser, true, "opencode2", "Not a directory\n", "cannot check the existing agent configuration"},
	} {
		t.Run(test.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, ".config/opencode/opencode.json", `{"snapshot":false}`)
			writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
			const slug = "widget-abc"
			facts, err := BuildFacts(
				"opencode2",
				slug,
				hostHome,
				Gates{Learn: true, StrictTransfer: test.strict},
				paths,
			)
			require.NoError(t, err)
			for _, scope := range configpaths.ConfigScopes(paths, slug) {
				if scope.Kind == test.layer {
					if filepath.Dir(test.existing) == "opencode2" {
						writeHostFile(t, scope.Dir, "opencode2/AGENTS.md", "Existing instructions\n")
					}
					writeHostFile(t, scope.Dir, test.existing, test.content)
				}
			}
			facts.ReopenSetup(paths, hostHome, false)
			require.ErrorContains(t, facts.seedConflict, test.message)
			if test.existing != "config.yaml" {
				require.ErrorContains(t, facts.seedConflict, test.existing)
			}
			requireSetupChoices(t, facts, ChoiceLearnByUsing, ChoiceLearnByUsing, ChoiceManual)
		})
	}
}

func TestReopenSetupKeepsTransferDiagnosticsForInvalidHostFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/config.json", `{"share":"manual"}`)
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":`)
	writeHostFile(t, paths.UserConfigDir(), "opencode2/opencode-extra.jsonc", `{"share":"disabled"}`)
	facts, err := BuildFacts("opencode2", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	facts.ReopenSetup(paths, hostHome, false)
	requireSetupChoices(t, facts, ChoiceLearnFromHost, ChoiceLearnByUsing, ChoiceLearnFromHost, ChoiceManual)
	writeHostFile(t, paths.UserConfigDir(), "opencode2/opencode-extra.jsonc", `{"share":`)
	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{})
	require.ErrorContains(t, err, "opencode.jsonc`")
	require.NotContains(t, err.Error(), "cannot check the existing agent config")
}

func TestReopenSetupRefusesAnUnknownProfile(t *testing.T) {
	facts := Facts{Agent: "unknown-agent", LearnEnabled: true, HostFiles: []string{"host.json"}}
	facts.ReopenSetup(nil, "", false)
	require.ErrorContains(t, facts.seedConflict, `unknown agent "unknown-agent"`)
	requireSetupChoices(t, facts, ChoiceLearnByUsing, ChoiceLearnByUsing, ChoiceManual)
}

func TestReopenSetupDoesNotRereadSourceWithoutExistingSnippets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	const relativePath = ".config/opencode/opencode.jsonc"
	writeHostFile(t, hostHome, relativePath, `{"share":"disabled"}`)
	facts, err := BuildFacts("opencode2", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	t.Cleanup(projectguard.Install([]string{hostHome}, nil))

	facts.ReopenSetup(paths, hostHome, false)
	require.NoError(
		t,
		projectguard.Violation(),
		"the menu only reads candidates if it needs to check an existing snippet",
	)
	requireSetupChoices(t, facts, ChoiceLearnFromHost, ChoiceLearnByUsing, ChoiceLearnFromHost, ChoiceManual)
}

func TestReopenSetupRejectsSymlinkedDestination(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
	const slug = "widget-abc"
	destination := filepath.Join(paths.UserSlugConfigDir(slug), "opencode2")
	outside := filepath.Join(t.TempDir(), "missing")
	require.NoError(t, os.Symlink(outside, destination))
	facts, err := BuildFacts("opencode2", slug, hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	facts.ReopenSetup(paths, hostHome, false)
	require.ErrorContains(t, facts.seedConflict, "symlinked agent config directory")
	require.ErrorContains(t, facts.seedConflict, destination)
	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{})
	require.EqualError(t, err, facts.seedConflict.Error())
	require.NoDirExists(t, outside)
}

func TestReopenSetupRefusesAnUnreadableConfigSource(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	const hostConfig = ".config/opencode/opencode.jsonc"
	writeHostFile(t, hostHome, hostConfig, `{"share":"disabled"}`)
	dir := filepath.Join(paths.UserConfigDir(), "opencode2")
	require.NoError(t, os.Symlink(dir, dir))
	facts := Facts{Agent: "opencode2", Slug: "widget-abc", HostFiles: []string{filepath.Join(hostHome, hostConfig)}}
	facts.ReopenSetup(paths, hostHome, false)
	require.ErrorContains(t, facts.seedConflict, "stat config dir")
	require.ErrorContains(t, facts.seedConflict, dir)
	require.ErrorAs(t, facts.seedConflict, new(*fs.PathError))
}

func TestReopenSetupUsesTheCurrentConfigConflict(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
	const relativeConfig = "opencode2/opencode-extra.jsonc"
	writeHostFile(t, paths.UserConfigDir(), relativeConfig, `{"share":"manual"}`)
	existing := filepath.Join(paths.UserConfigDir(), relativeConfig)
	facts, err := BuildFacts("opencode2", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	facts.ReopenSetup(paths, hostHome, false)
	require.ErrorContains(t, facts.seedConflict, existing)
	require.NoError(t, os.Remove(existing))
	facts.ReopenSetup(paths, hostHome, false)
	require.NoError(t, facts.seedConflict)
}

func TestReopenSetupChecksExistingConfigUnderTheSeedLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
	const slug = "widget-abc"
	facts, err := BuildFacts("opencode2", slug, hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	facts.ReopenSetup(paths, hostHome, false)
	require.NoError(t, facts.seedConflict)
	acquire := acquireSeedLock
	t.Cleanup(func() { acquireSeedLock = acquire })
	const relativeConfig = "opencode2/opencode-changed.jsonc"
	existing := filepath.Join(paths.UserConfigDir(), relativeConfig)
	acquireSeedLock = func(slug, name string, onWait func()) (func(), error) {
		release, lockErr := acquire(slug, name, onWait)
		if lockErr != nil {
			return nil, lockErr
		}
		writeHostFile(t, paths.UserConfigDir(), relativeConfig, `{"share":"manual"}`)
		return release, nil
	}
	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{})
	require.ErrorContains(t, err, "would overlap")
	require.ErrorContains(t, err, existing)
	require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir(slug), "opencode2", "opencode.jsonc"))
	kept, err := os.ReadFile(existing)
	require.NoError(t, err)
	require.JSONEq(t, `{"share":"manual"}`, string(kept))
}

func TestReopenSetupProtectsConfigFromHomeMapping(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
	const slug = "widget-abc"
	slugDir := paths.UserSlugConfigDir(slug)
	facts, err := BuildFacts("opencode2", slug, hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	facts.ReopenSetup(paths, hostHome, false)
	require.NoError(t, facts.seedConflict)

	writeHostFile(t, slugDir, "config.yaml", "home:\n  .config/opencode/config.json: current.json\n")
	writeHostFile(t, slugDir, "current.json", `{"share":"manual"}`)
	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{})
	require.ErrorContains(t, err, "home: mapping for")
	require.ErrorContains(t, err, ".config/opencode/config.json")
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))

	facts.ReopenSetup(paths, hostHome, false)
	require.ErrorContains(t, facts.seedConflict, "current.json")
	require.False(t, facts.canOfferHostSeed())
}

// The setup check compares what the seed would install, not the raw host file.
func TestReopenSetupComparesTheCodexConfigTheSeedWouldInstall(t *testing.T) {
	const (
		project = "[projects.\"/w\"]\ntrust_level = \"trusted\"\n"
		hooks   = "[[hooks.Stop]]\n[[hooks.Stop.hooks]]\ntype = \"command\"\ncommand = \"echo\"\n"
	)
	for name, test := range map[string]struct {
		host, snippet string
		conflict      bool
	}{
		"both record projects": {host: "model = \"gpt-5\"\n" + project, snippet: project},
		"both hold hooks":      {host: "model = \"gpt-5\"\n" + hooks, snippet: hooks},
		"host holds only nux":  {host: "[tui.model_availability_nux]\nx = 1\n", snippet: "[tui]\ntheme = \"nord\"\n"},
		"notify may be left out": {
			host: "model = \"gpt-5\"\nnotify = [\"a\"]\n", snippet: "notify = [\"b\"]\n",
		},
		"the same setting": {host: "model = \"gpt-5\"\n", snippet: "model = \"x\"\n", conflict: true},
	} {
		t.Run(name, func(t *testing.T) {
			host := newCodexHost(t, map[string]string{".codex/config.toml": test.host})
			writeHostFile(t, host.paths.UserConfigDir(), "codex/config.toml", test.snippet)
			facts, err := BuildFacts(
				"codex", "widget-abc", host.home, Gates{Learn: true, StrictTransfer: true}, host.paths)
			require.NoError(t, err)

			facts.ReopenSetup(host.paths, host.home, false)

			if test.conflict {
				require.ErrorContains(t, facts.seedConflict, "would overlap")
				return
			}
			require.NoError(t, facts.seedConflict)
		})
	}
}
