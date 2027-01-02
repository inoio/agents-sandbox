package firstrun

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestReopenSetupProtectsTheEffectiveAgentConfig(t *testing.T) {
	// A per-slug config.json no longer protects a stale transfer unit: it is
	// not a unit member any more (opencode2 v2.6.6 does not read it), so only
	// snippet files and the unit's other files refuse an import.
	for _, existing := range []string{"opencode2/opencode-extra.jsonc", "opencode/opencode.jsonc"} {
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
	writeHostFile(t, hostHome, ".config/opencode/commands/review.md", "Host command\n")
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

	result, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
	require.FileExists(t, filepath.Join(slugDir, "opencode2", "commands", "review.md"))
	require.Equal(t, []string{filepath.Join(slugDir, instructions)}, result.KeptInstructions)
	kept, err := os.ReadFile(filepath.Join(slugDir, instructions))
	require.NoError(t, err)
	require.Equal(t, keptContent, string(kept))
	merged, err := configmerge.BuildMergedWithout("opencode.jsonc", "opencode*.json*", []string{
		filepath.Join(paths.UserConfigDir(), "opencode2"), filepath.Join(slugDir, "opencode2"),
	}, "")
	require.NoError(t, err)
	require.JSONEq(t, `{"snapshot":false,"share":"disabled"}`, string(merged.Content))
}

func TestReopenSetupCopiesInstructionsWithoutAManagedCopy(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/CLAUDE.md", "Host rules\n")
	writeHostFile(t, hostHome, ".claude/commands/review.md", "Host review\n")
	writeHostFile(t, hostHome, ".claude/skills/deploy/SKILL.md", "Host deploy\n")
	writeHostFile(t, hostHome, ".claude/skills/release/SKILL.md", "Host release\n")
	const slug = "widget-abc"
	slugDir := paths.UserSlugConfigDir(slug)
	// A managed skill is kept as a whole, also without the host's files in it,
	// and so is a copy in another scope.
	writeHostFile(t, slugDir, "claude/skills/deploy/notes.md", "Managed deploy\n")
	writeHostFile(t, paths.UserConfigDir(), "claude/CLAUDE.md", "Managed rules\n")
	facts, err := BuildFacts("claude-code", slug, hostHome, Gates{Learn: true}, paths)
	require.NoError(t, err)
	facts.ReopenSetup(paths, hostHome, false)
	requireSetupChoices(t, facts, ChoiceLearnFromHost, ChoiceLearnByUsing, ChoiceLearnFromHost, ChoiceManual)

	result, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 2, result.InstructionFiles)
	require.Equal(t, []string{
		filepath.Join(paths.UserConfigDir(), "claude/CLAUDE.md"),
		filepath.Join(slugDir, "claude/skills/deploy"),
	}, result.KeptInstructions)
	require.FileExists(t, filepath.Join(slugDir, "claude/commands/review.md"))
	require.FileExists(t, filepath.Join(slugDir, "claude/skills/release/SKILL.md"))
	require.NoFileExists(t, filepath.Join(slugDir, "claude/CLAUDE.md"))
	require.NoFileExists(t, filepath.Join(slugDir, "claude/skills/deploy/SKILL.md"))
}

func TestReopenSetupReportsFilesBelowASymlinkedDirectory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/commands/team/review.md", "Host review\n")
	writeHostFile(t, hostHome, ".claude/skills/deploy/SKILL.md", "Host deploy\n")
	writeHostFile(t, hostHome, ".claude/agents/plan.md", "Host plan\n")
	const slug = "widget-abc"
	managedDir := filepath.Join(paths.UserSlugConfigDir(slug), "claude")
	outsideCommands, outsideSkills := t.TempDir(), t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(managedDir, "commands"), 0o755))
	require.NoError(t, os.Symlink(outsideCommands, filepath.Join(managedDir, "commands", "team")))
	require.NoError(t, os.Symlink(outsideSkills, filepath.Join(managedDir, "skills")))
	facts, err := BuildFacts("claude-code", slug, hostHome, Gates{Learn: true}, paths)
	require.NoError(t, err)
	facts.ReopenSetup(paths, hostHome, false)

	result, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 1, result.InstructionFiles)
	require.Empty(t, result.KeptInstructions)
	require.ElementsMatch(t, []string{
		filepath.Join(managedDir, "commands/team/review.md"),
		filepath.Join(managedDir, "skills/deploy"),
	}, result.SymlinkedInstructions)
	require.NoFileExists(t, filepath.Join(outsideCommands, "review.md"))
	require.NoDirExists(t, filepath.Join(outsideSkills, "deploy"))
}

func TestReopenSetupCopiesOnlyInstructionsBesideAConfigConflict(t *testing.T) {
	for _, strict := range []bool{true, false} {
		t.Run(fmt.Sprintf("strict=%t", strict), func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
			writeHostFile(t, hostHome, ".config/opencode/AGENTS.md", "Host instructions\n")
			const slug = "widget-abc"
			existing := filepath.Join(paths.UserConfigDir(), "opencode2/opencode-extra.jsonc")
			writeHostFile(t, paths.UserConfigDir(), "opencode2/opencode-extra.jsonc", `{"share":"manual"}`)
			facts, err := BuildFacts("opencode2", slug, hostHome, Gates{Learn: true, StrictTransfer: strict}, paths)
			require.NoError(t, err)
			facts.ReopenSetup(paths, hostHome, false)
			require.ErrorContains(t, facts.seedConflict, "would overlap")
			requireSetupChoices(t, facts, ChoiceLearnFromHost, ChoiceLearnByUsing, ChoiceLearnFromHost, ChoiceManual)

			writeHostFile(t, hostHome, ".config/opencode/commands/leak.md",
				"export OPENAI_API_KEY=sk-proj-"+strings.Repeat("A", 40)+"\n")

			result, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})

			require.ErrorContains(t, err, existing)
			require.ErrorContains(t, err, "look like they hold a secret")
			require.ErrorIs(t, err, facts.seedConflict)
			require.Equal(t, 1, result.InstructionFiles)
			managedDir := filepath.Join(paths.UserSlugConfigDir(slug), "opencode2")
			require.FileExists(t, filepath.Join(managedDir, "AGENTS.md"))
			require.NoFileExists(t, filepath.Join(managedDir, "opencode.jsonc"))
		})
	}
}

func TestReopenSetupScreensInstructionsBesideAConfigConflict(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc",
		`{"share":"disabled","provider":{"x":{"options":{"apiKey":"{env:MY_TOKEN}"}}}}`)
	writeHostFile(t, hostHome, ".config/opencode/AGENTS.md", "Use abcdefgh12345678 here\n")
	writeHostFile(t, paths.UserConfigDir(), "opencode2/opencode-extra.jsonc", `{"share":"manual"}`)
	facts, err := BuildFacts("opencode2", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	facts.ReopenSetup(paths, hostHome, false)

	result, err := SeedFromHost(facts, paths, hostHome, SeedOptions{
		LookupEnv: func(string) (string, bool) { return "abcdefgh12345678", true },
	})

	require.ErrorContains(t, err, "MY_TOKEN")
	require.Zero(t, result.InstructionFiles)
}

func TestReopenSetupWithholdsInstructions(t *testing.T) {
	for name, test := range map[string]struct {
		prepare func(t *testing.T, paths configpaths.ConfigPaths, hostHome string)
		message string
	}{
		"beside a config that cannot be read": {
			prepare: func(t *testing.T, _ configpaths.ConfigPaths, hostHome string) {
				t.Helper()
				require.NoError(t, os.MkdirAll(filepath.Join(hostHome, ".config/opencode/opencode.jsonc"), 0o755))
			},
			message: "could not be read",
		},
		"through a symlinked agent config directory": {
			prepare: func(t *testing.T, paths configpaths.ConfigPaths, _ string) {
				t.Helper()
				slugDir := paths.UserSlugConfigDir("widget-abc")
				require.NoError(t, os.MkdirAll(slugDir, 0o755))
				require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(slugDir, "opencode2")))
			},
			message: "symlinked agent config directory",
		},
		"that would displace the legacy config directory of this repository": {
			prepare: func(t *testing.T, paths configpaths.ConfigPaths, _ string) {
				t.Helper()
				writeHostFile(t, paths.UserSlugConfigDir("widget-abc"), "opencode/AGENTS.md", "Legacy\n")
			},
			message: filepath.Join("widget-abc", "opencode") + `"`,
		},
		"beside a config directory that cannot be checked": {
			prepare: func(t *testing.T, paths configpaths.ConfigPaths, _ string) {
				t.Helper()
				dir := filepath.Join(paths.UserConfigDir(), "opencode2")
				require.NoError(t, os.Symlink(dir, dir))
			},
			message: "cannot check the existing agent configuration",
		},
		"that would displace a legacy config directory": {
			prepare: func(t *testing.T, paths configpaths.ConfigPaths, _ string) {
				t.Helper()
				writeHostFile(t, paths.UserConfigDir(), "opencode/opencode.jsonc", `{"share":"manual"}`)
			},
			message: "would displace the active legacy config directory",
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, ".config/opencode/AGENTS.md", "Host instructions\n")
			test.prepare(t, paths, hostHome)
			const slug = "widget-abc"
			facts, err := BuildFacts("opencode2", slug, hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
			require.NoError(t, err)
			facts.ReopenSetup(paths, hostHome, false)

			result, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})

			require.ErrorContains(t, err, test.message)
			// Only the seed reads the host config, so only that case is still offered.
			require.Equal(t, name == "beside a config that cannot be read", facts.canOfferHostSeed())
			if name == "beside a config directory that cannot be checked" {
				require.ErrorAs(t, err, new(*fs.PathError))
			}
			require.Zero(t, result.InstructionFiles)
			require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir(slug), "opencode2", "AGENTS.md"))
		})
	}
}

func TestReopenSetupMenuSaysWhatTheHostImportTakes(t *testing.T) {
	const (
		seeds    = "recommended: seed from your existing host config first"
		copies   = "recommended: copy your host instruction files first"
		only     = "Learn from my host setup copies only your instruction files."
		replaces = "A copied instruction file replaces a file of the same name that exists only in the sandbox."
		conflict = "Host import is unavailable: "
	)
	configConflict, blocked := errors.New("config conflict"), errors.New("instructions blocked")
	config, instructions := []string{"config.json"}, []string{"AGENTS.md"}
	for name, test := range map[string]struct {
		facts           Facts
		description     string
		notices, absent []string
	}{
		"first run with instructions only": {
			facts: Facts{InstructionFiles: instructions}, description: seeds, absent: []string{conflict, only, replaces},
		},
		"importable config": {
			facts:       Facts{reopenSetup: true, HostFiles: config, InstructionFiles: instructions},
			description: seeds, notices: []string{replaces}, absent: []string{conflict, only},
		},
		"instructions only": {
			facts:       Facts{reopenSetup: true, InstructionFiles: instructions},
			description: copies, notices: []string{replaces}, absent: []string{conflict, only},
		},
		"conflicting config": {
			facts: Facts{
				reopenSetup: true, HostFiles: config, InstructionFiles: instructions, seedConflict: configConflict,
			},
			description: copies, notices: []string{conflict + "config conflict.", only, replaces},
		},
		"conflicting config without instructions": {
			facts:   Facts{reopenSetup: true, HostFiles: config, seedConflict: configConflict},
			notices: []string{conflict + "config conflict."}, absent: []string{only, replaces},
		},
		"blocked instructions only": {
			facts:   Facts{reopenSetup: true, InstructionFiles: instructions, instructionConflict: blocked},
			notices: []string{conflict + "instructions blocked."}, absent: []string{only, replaces},
		},
	} {
		t.Run(name, func(t *testing.T) {
			test.facts.LearnEnabled = true
			ui := &termiotest.Mock{IsInteractiveResult: true}
			ui.SelectFn = func(prompt string, choices []termio.Choice, recommended string) (string, error) {
				for _, notice := range test.notices {
					require.Contains(t, prompt, notice)
				}
				for _, notice := range test.absent {
					require.NotContains(t, prompt, notice)
				}
				var description string
				for _, choice := range choices {
					if Choice(choice.Key) == ChoiceLearnFromHost {
						description = choice.Description
					}
				}
				require.Equal(t, test.description, description)
				return recommended, nil
			}

			_, offered := Prompt(ui, test.facts)

			require.True(t, offered)
		})
	}
}

func TestReopenSetupAsksNothingAboutAConfigItFoundConflicting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled","theme":"nord"}`)
	existing := filepath.Join(paths.UserConfigDir(), "opencode2/opencode-extra.jsonc")
	writeHostFile(t, paths.UserConfigDir(), "opencode2/opencode-extra.jsonc", `{"share":"manual"}`)
	facts, err := BuildFacts("opencode2", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	facts.ReopenSetup(paths, hostHome, false)
	require.NoError(t, os.Remove(existing))

	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{
		ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			t.Error("asked about a config that is not imported")
			return SummaryAnswer{ImportNothing: true}
		},
	})

	require.ErrorIs(t, err, facts.seedConflict)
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
	facts := Facts{
		Agent: "unknown-agent", LearnEnabled: true,
		HostFiles: []string{"host.json"}, InstructionFiles: []string{"AGENTS.md"},
	}
	facts.ReopenSetup(nil, "", false)
	require.ErrorContains(t, facts.seedConflict, `unknown agent "unknown-agent"`)
	require.ErrorContains(t, facts.instructionConflict, `unknown agent "unknown-agent"`)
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

// TestReopenSetupRefusesInstructionsThatDisplaceAnActiveGroupLegacyConfig pins
// that an instruction-only host import sees an approved group's legacy config
// namespace and refuses to create the per-slug primary directory that would
// switch all scopes away from it.
func TestReopenSetupRefusesInstructionsThatDisplaceAnActiveGroupLegacyConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	base := configpaths.Get()
	home, err := base.UserHomeDir()
	require.NoError(t, err)
	groupConfig := filepath.Join(home, "group", configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(home, "group", "proj")
	legacy := filepath.Join(groupConfig, "opencode")
	require.NoError(t, os.MkdirAll(legacy, 0o750))
	require.NoError(t, os.MkdirAll(projectRoot, 0o750))
	paths := groupHookPaths{ConfigPaths: base, root: projectRoot}
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/AGENTS.md", "Host instructions\n")
	const slug = "widget-abc"

	facts, err := BuildFacts("opencode2", slug, hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	require.Empty(t, facts.HostFiles)
	facts.ReopenSetup(paths, hostHome, false)
	require.ErrorContains(t, facts.instructionConflict, "would displace the active legacy config directory")
	require.ErrorContains(t, facts.instructionConflict, legacy)

	result, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})
	require.ErrorContains(t, err, "would displace the active legacy config directory")
	require.Zero(t, result.InstructionFiles)
	require.NoDirExists(t, filepath.Join(paths.UserSlugConfigDir(slug), "opencode2"))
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

	// The import never writes config.json, so a mapping onto it overlaps nothing.
	writeHostFile(t, slugDir, "config.yaml", "home:\n  .config/opencode/config.json: current.json\n")
	writeHostFile(t, slugDir, "current.json", `{"share":"manual"}`)
	facts.ReopenSetup(paths, hostHome, false)
	require.NoError(t, facts.seedConflict)

	writeHostFile(t, slugDir, "config.yaml", "home:\n  .config/opencode/opencode.json: current.json\n")
	writeHostFile(t, slugDir, "current.json", `{"share":"manual"}`)
	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{})
	require.ErrorContains(t, err, "home: mapping for")
	require.ErrorContains(t, err, ".config/opencode/opencode.json")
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
