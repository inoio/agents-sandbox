package firstrun

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

const mixedHooks = `{"model":"claude-sonnet-4-5","hooks":{` +
	`"Notification":[{"hooks":[{"type":"command","command":"osascript -e beep"}]}],` +
	`"Stop":[{"hooks":[{"type":"command","command":"echo finished"}]}]}}`

func managedClaudeSettings(t *testing.T, slugDir string) string {
	t.Helper()
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "settings.json"))
	require.NoError(t, err)
	return string(managed)
}

func TestStrictSeedImportsTheClaudeCodeHooksThatCanRun(t *testing.T) {
	var offers []HookOffer
	omissions := 0
	slugDir, result, err := claudeCodeStrictSeedWith(t, mixedHooks, SeedOptions{
		SelectHooks: func(offer HookOffer) bool { offers = append(offers, offer); return true },
		OmitEntries: func(OmitOffer) bool { omissions++; return true },
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Len(t, offers[0].Runnable, 1)
	require.Len(t, offers[0].Blocked, 1)
	require.Zero(t, omissions, "the accepted hooks are not offered for omission")
	managed := managedClaudeSettings(t, slugDir)
	require.Contains(t, managed, "echo finished")
	require.NotContains(t, managed, "osascript")
	require.Equal(t, offers[0].Blocked, result.LeftOutHooks)
}

func TestStrictSeedImportsTheRestWhenNoClaudeCodeHookCanRun(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedWith(t,
		`{"model":"claude-sonnet-4-5","hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`,
		SeedOptions{SelectHooks: func(HookOffer) bool { return true }})

	require.NoError(t, err)
	require.NotContains(t, managedClaudeSettings(t, slugDir), "hooks")
	require.Len(t, result.LeftOutHooks, 1)
}

func TestStrictSeedFallsBackToTheEntryOffersWhenTheHookSelectionIsDeclined(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedWith(t, mixedHooks, SeedOptions{
		SelectHooks: func(HookOffer) bool { return false },
		OmitEntries: func(OmitOffer) bool { return true },
	})

	require.NoError(t, err)
	require.Empty(t, result.LeftOutHooks)
	require.Equal(t, [][]string{{"hooks"}}, result.OmittedEntries)
	require.NotContains(t, managedClaudeSettings(t, slugDir), "echo finished")
}

func TestStrictSeedMakesNoHookOfferForAnUnimportableFile(t *testing.T) {
	offered := false
	_, _, err := claudeCodeStrictSeedWith(t,
		`{"enabledPlugins":{"x":true},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo hi"}]}]}}`,
		SeedOptions{SelectHooks: func(HookOffer) bool { offered = true; return true }})

	require.Error(t, err)
	require.False(t, offered, "no consent to hooks a later refusal makes useless")
}

func TestStrictSeedAsksAboutHooksAgainDespiteASavedPattern(t *testing.T) {
	saved, err := keypattern.Compile("hooks.**")
	require.NoError(t, err)

	_, _, err = claudeCodeStrictSeedWith(t, mixedHooks, SeedOptions{Patterns: []keypattern.Pattern{saved}})

	require.Error(t, err, "a non-interactive seed imports no hook on an earlier consent")
}

func TestStrictSeedKeepsSelectedHooksWhenAnotherEntryIsLeftOut(t *testing.T) {
	for _, entry := range []string{`"statusLine":{"type":"command","command":"x"}`, `"apiKeyHelper":"x"`} {
		t.Run(entry, func(t *testing.T) {
			slugDir, result, err := claudeCodeStrictSeedWith(t, `{`+entry+`,"hooks":{"Stop":[{"hooks":[`+
				`{"type":"command","command":"echo finished"}]}]}}`,
				SeedOptions{
					SelectHooks: func(HookOffer) bool { return true },
					OmitEntries: func(OmitOffer) bool { return true },
					Declare:     func(DeclareOffer) ([]string, bool) { return nil, false },
				})

			require.NoError(t, err)
			require.Len(t, result.OmittedEntries, 1)
			require.Contains(t, managedClaudeSettings(t, slugDir), "echo finished")
		})
	}
}

func TestStrictSeedOffersTheRestBesideABlockedHookThatHoldsACredential(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedWith(t, `{"hooks":{"Notification":[{"hooks":[`+
		`{"type":"http","url":"https://example.com","headers":{"Authorization":"Bearer abcdefgh12345678"}}]}],`+
		`"Stop":[{"hooks":[{"type":"command","command":"echo finished"}]}]}}`,
		SeedOptions{SelectHooks: func(HookOffer) bool { return true }})

	require.NoError(t, err)
	require.Len(t, result.LeftOutHooks, 1)
	managed := managedClaudeSettings(t, slugDir)
	require.Contains(t, managed, "echo finished")
	require.NotContains(t, managed, "Bearer")
}

func TestStrictSeedMakesNoHookOfferForAnUnknownShape(t *testing.T) {
	offered := false
	slugDir, _, err := claudeCodeStrictSeedWith(t, `{"model":"claude-sonnet-4-5","hooks":{"Stop":{}}}`,
		SeedOptions{
			SelectHooks: func(HookOffer) bool { offered = true; return true },
			OmitEntries: func(OmitOffer) bool { return true },
		})

	require.NoError(t, err)
	require.NotContains(t, managedClaudeSettings(t, slugDir), "hooks")
	require.False(t, offered)
}

func savedConfig(t *testing.T, slugDir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(slugDir, "config.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	require.NoError(t, err)
	return string(data)
}

// The write-back holds the imported hooks through the saved pattern.
func TestStrictSeedSavesTheHooksPatternOnlyForInstalledHooks(t *testing.T) {
	accept := SeedOptions{SelectHooks: func(HookOffer) bool { return true }}

	slugDir, _, err := claudeCodeStrictSeedWith(t, mixedHooks, accept)
	require.NoError(t, err)
	require.Contains(t, savedConfig(t, slugDir), "hooks.**")

	slugDir, _, err = claudeCodeStrictSeedWith(t,
		`{"model":"claude-sonnet-4-5","hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`, accept)
	require.NoError(t, err)
	require.NotContains(t, savedConfig(t, slugDir), "hooks")
}

// A left-out handler the walk would refuse on its own must not turn into an
// offer to leave all hooks out.
func TestStrictSeedKeepsSelectedHooksBesideALeftOutCredentialAndAnOmission(t *testing.T) {
	var offered int
	slugDir, result, err := claudeCodeStrictSeedWith(t, `{"statusLine":{"type":"command","command":"x"},`+
		`"hooks":{"Notification":[{"hooks":[{"type":"http","url":"https://example.com",`+
		`"headers":{"Authorization":"Bearer abcdefgh12345678"}}]}],`+
		`"Stop":[{"hooks":[{"type":"command","command":"echo finished"}]}]}}`,
		SeedOptions{
			SelectHooks: func(HookOffer) bool { return true },
			OmitEntries: func(offer OmitOffer) bool { offered += len(offer.Entries); return true },
		})

	require.NoError(t, err)
	require.Equal(t, 1, offered, "only statusLine is offered for omission")
	require.Equal(t, [][]string{{"statusLine"}}, result.OmittedEntries)
	require.Contains(t, managedClaudeSettings(t, slugDir), "echo finished")
}

func TestStrictSeedOffersMixedHooksBesideAnotherEntryToLeaveOut(t *testing.T) {
	var offers []HookOffer
	slugDir, result, err := claudeCodeStrictSeedWith(t, `{"statusLine":{"type":"command","command":"x"},`+
		mixedHooks[1:], SeedOptions{
		SelectHooks: func(offer HookOffer) bool { offers = append(offers, offer); return true },
		OmitEntries: func(OmitOffer) bool { return true },
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Equal(t, [][]string{{"statusLine"}}, result.OmittedEntries)
	managed := managedClaudeSettings(t, slugDir)
	require.Contains(t, managed, "echo finished")
	require.NotContains(t, managed, "osascript")
}

func TestStrictSeedMakesNoHookOfferForAFileWithoutHooks(t *testing.T) {
	offered := false
	_, _, err := claudeCodeStrictSeedWith(t, `{"model":"claude-sonnet-4-5"}`,
		SeedOptions{SelectHooks: func(HookOffer) bool { offered = true; return true }})

	require.NoError(t, err)
	require.False(t, offered)
}

func TestStrictSeedKeepsTheOfferBesideAHandlerTheImportRefuses(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedWith(t, `{"hooks":{"Stop":[{"hooks":[`+
		`{"type":"command","command":"curl","args":["-d","text=Done","https://ntfy.sh/t"]},`+
		`{"type":"command","command":"echo finished"}]}]}}`,
		SeedOptions{SelectHooks: func(HookOffer) bool { return true }})

	require.NoError(t, err)
	require.Len(t, result.LeftOutHooks, 1)
	managed := managedClaudeSettings(t, slugDir)
	require.Contains(t, managed, "echo finished")
	require.NotContains(t, managed, "ntfy")
}

const scriptHooks = `{"model":"claude-sonnet-4-5","hooks":{"Stop":[{"hooks":[` +
	`{"type":"command","command":"~/.claude/hooks/done.sh"},` +
	`{"type":"command","command":"bash $HOME/.claude/hooks/gone.sh"}]}]}}`

func TestStrictSeedImportsAHookWithItsScript(t *testing.T) {
	var offers []HookOffer
	slugDir, _, err := claudeCodeStrictSeedIn(t, scriptHooks,
		map[string]string{".claude/hooks/done.sh": "#!/bin/sh\necho done\n", ".claude/hooks/unused.sh": "x\n"},
		SeedOptions{SelectHooks: func(offer HookOffer) bool { offers = append(offers, offer); return true }})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Len(t, offers[0].Blocked, 1)
	require.Contains(t, offers[0].Blocked[0].Reason, "missing")
	require.Contains(t, managedClaudeSettings(t, slugDir), "~/.claude/hooks/done.sh")
	script, err := os.ReadFile(filepath.Join(slugDir, "claude", "hooks", "done.sh"))
	require.NoError(t, err)
	require.Equal(t, "#!/bin/sh\necho done\n", string(script))
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "unused.sh"))
}

func TestStrictSeedCopiesNoScriptWhenTheHooksAreDeclined(t *testing.T) {
	slugDir, _, _ := claudeCodeStrictSeedIn(t, scriptHooks,
		map[string]string{".claude/hooks/done.sh": "#!/bin/sh\n"},
		SeedOptions{SelectHooks: func(HookOffer) bool { return false }})

	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "done.sh"))
}

func TestStrictSeedCopiesNoScriptWhenTheUnitIsRefused(t *testing.T) {
	// The second entry needs a declaration the user declines.
	settings := `{"enabledPlugins":{"x":true},` + strings.TrimPrefix(scriptHooks, "{")

	slugDir, _, err := claudeCodeStrictSeedIn(t, settings,
		map[string]string{".claude/hooks/done.sh": "#!/bin/sh\n"},
		SeedOptions{
			SelectHooks: func(HookOffer) bool { return true },
			Declare:     func(DeclareOffer) ([]string, bool) { return nil, false },
		})

	require.Error(t, err)
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "done.sh"))
}

func TestStrictSeedLeavesAHookOutWhoseScriptTheScopeHoldsDifferently(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	managed := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "claude", "hooks", "done.sh")
	require.NoError(t, os.MkdirAll(filepath.Dir(managed), 0o700))
	require.NoError(t, os.WriteFile(managed, []byte("mine\n"), 0o600))
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/settings.json", scriptHooks)
	writeHostFile(t, hostHome, ".claude/hooks/done.sh", "#!/bin/sh\n")
	facts, err := BuildFacts("claude-code", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	var offers []HookOffer

	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{
		SelectHooks: func(offer HookOffer) bool { offers = append(offers, offer); return true },
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Empty(t, offers[0].Runnable)
	require.Contains(t, offers[0].Blocked[0].Reason, "already holds a different")
	kept, err := os.ReadFile(managed)
	require.NoError(t, err)
	require.Equal(t, "mine\n", string(kept))
}

func TestStrictSeedReportsAScriptThatAppearedWhileItAsked(t *testing.T) {
	_, _, err := claudeCodeStrictSeedIn(t, scriptHooks,
		map[string]string{".claude/hooks/done.sh": "#!/bin/sh\n"},
		SeedOptions{SelectHooks: func(HookOffer) bool {
			managed := filepath.Join(configpaths.Get().UserSlugConfigDir("widget-abc"), "claude", "hooks", "done.sh")
			require.NoError(t, os.MkdirAll(filepath.Dir(managed), 0o700))
			require.NoError(t, os.WriteFile(managed, []byte("mine\n"), 0o600))
			return true
		}})

	require.ErrorContains(t, err, "its hook runs what is there")
}

const nodeHooks = `{"model":"claude-sonnet-4-5","hooks":{"Stop":[{"hooks":[` +
	`{"type":"command","command":"node ~/.claude/hooks/done.js"},` +
	`{"type":"command","command":"echo hi"}]}]}}`

func TestStrictSeedImportsNodeHooksOnlyWithNodeInTheImage(t *testing.T) {
	for name, test := range map[string]struct {
		inImage, accept   bool
		offered, imported bool
		needsNode         bool
	}{
		"added on request": {inImage: false, accept: true, offered: true, imported: true, needsNode: true},
		"declined":         {inImage: false, accept: false, offered: true, imported: false, needsNode: false},
		"already there":    {inImage: true, accept: false, offered: false, imported: true, needsNode: false},
	} {
		t.Run(name, func(t *testing.T) {
			var offered []transfer.Hook

			slugDir, result, err := claudeCodeStrictSeedIn(t, nodeHooks,
				map[string]string{".claude/hooks/done.js": "x\n"},
				SeedOptions{
					NodeInImage: test.inImage,
					AddNode:     func(hooks []transfer.Hook) bool { offered = hooks; return test.accept },
					SelectHooks: func(HookOffer) bool { return true },
				})

			require.NoError(t, err)
			require.Equal(t, test.offered, len(offered) == 1, "only the hook that needs node: %v", offered)
			require.Equal(t, test.needsNode, result.NeedsNode)
			managed := managedClaudeSettings(t, slugDir)
			require.Equal(t, test.imported, strings.Contains(managed, "done.js"), managed)
			require.Contains(t, managed, "echo hi")
		})
	}
}

func TestStrictSeedOffersNodeOnlyWhereItCanHelp(t *testing.T) {
	for name, test := range map[string]struct {
		settings string
		addNode  bool
	}{
		"no hook needs node":    {settings: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo hi"}]}]}}`, addNode: true},
		"nothing to offer with": {settings: nodeHooks, addNode: false},
	} {
		t.Run(name, func(t *testing.T) {
			opts := SeedOptions{SelectHooks: func(HookOffer) bool { return true }}
			if test.addNode {
				opts.AddNode = func([]transfer.Hook) bool {
					t.Error("node offered")
					return true
				}
			}

			_, result, err := claudeCodeStrictSeedIn(t, test.settings,
				map[string]string{".claude/hooks/done.js": "x\n"}, opts)

			require.NoError(t, err)
			require.False(t, result.NeedsNode)
		})
	}
}

func TestStrictSeedAsksForNodeOnlyIfTheImportCanHappen(t *testing.T) {
	_, _, err := claudeCodeStrictSeedIn(t,
		`{"enabledPlugins":{"x":true},`+strings.TrimPrefix(nodeHooks, "{"),
		map[string]string{".claude/hooks/done.js": "x\n"},
		SeedOptions{
			AddNode:     func([]transfer.Hook) bool { t.Error("node offered for a refused import"); return true },
			SelectHooks: func(HookOffer) bool { return true },
		})

	require.Error(t, err)
}

func TestStrictSeedNamesWhatImportedHooksNeedThatTheSandboxLacks(t *testing.T) {
	var offers []HookOffer
	settings := `{"model":"claude-sonnet-4-5","env":{"FROM_SETTINGS":"x"},"hooks":{"Stop":[{"hooks":[` +
		`{"type":"command","command":"~/.claude/hooks/done.sh"},` +
		`{"type":"command","command":"echo $FROM_COMMAND $FROM_SETTINGS"},` +
		`{"type":"command","command":"echo $FROM_ENV_FILE $FROM_SECRET"}]}]}}`
	script := "#!/bin/sh\nprettier \"$FROM_SCRIPT\" \"$FROM_ENV_FILE\"\nnpx x\n"

	for name, test := range map[string]struct {
		node     bool
		programs []string
	}{
		"without node": {node: false, programs: []string{"npx", "prettier"}},
		"with node":    {node: true, programs: []string{"prettier"}},
	} {
		t.Run(name, func(t *testing.T) {
			offers = nil
			_, _, _ = claudeCodeStrictSeedIn(t, settings,
				map[string]string{".claude/hooks/done.sh": script},
				SeedOptions{
					NodeInImage: test.node,
					SelectHooks: func(offer HookOffer) bool { offers = append(offers, offer); return true },
					Declare: func(DeclareOffer) ([]string, bool) {
						return []string{"env.FROM_SETTINGS"}, true
					},
				})

			require.Len(t, offers, 1)
			require.Len(t, offers[0].Runnable, 3)
			needs := map[string]hookcheck.Needs{}
			for hook, needed := range offers[0].Needs {
				needs[hook.Shown] = needed
			}
			require.Equal(t, map[string]hookcheck.Needs{
				"~/.claude/hooks/done.sh": {
					Variables: []string{"FROM_ENV_FILE", "FROM_SCRIPT"}, Programs: test.programs,
				},
				"echo $FROM_COMMAND $FROM_SETTINGS": {Variables: []string{"FROM_COMMAND"}},
				"echo $FROM_ENV_FILE $FROM_SECRET":  {Variables: []string{"FROM_ENV_FILE", "FROM_SECRET"}},
			}, needs)
		})
	}
}

func TestHookNeedsCountWhatTheConfiguredFilesProvide(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeHostFile(t, paths.UserConfigDir(), "env", "FROM_ENV_FILE=x\n")
	writeHostFile(t, paths.UserSlugConfigDir("widget-abc"), "env.secret.yaml",
		"FROM_SECRET:\n  value: x\n  host: example.com\n")
	run := seedRun{paths: paths, slug: "widget-abc", hookScripts: newHookScripts(t.TempDir(), t.TempDir())}
	hook := transfer.Hook{Command: "echo $FROM_ENV_FILE $FROM_SECRET $MISSING"}
	provided := transfer.Hook{Command: "echo $FROM_ENV_FILE"}
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{}`), 100)
	require.NoError(t, err)

	needs := run.hookNeeds(document, []transfer.Hook{hook, provided})

	require.Equal(t, map[transfer.Hook]hookcheck.Needs{hook: {Variables: []string{"MISSING"}}}, needs)
}

func TestStrictSeedWarnsAboutNoNodeProgramOnceNodeIsAdded(t *testing.T) {
	var offers []HookOffer
	settings := `{"hooks":{"Stop":[{"hooks":[` +
		`{"type":"command","command":"node ~/.claude/hooks/done.js"},` +
		`{"type":"command","command":"~/.claude/hooks/done.sh"}]}]}}`

	_, result, err := claudeCodeStrictSeedIn(t, settings,
		map[string]string{".claude/hooks/done.js": "x\n", ".claude/hooks/done.sh": "#!/bin/sh\nnpx x\n"},
		SeedOptions{
			AddNode:     func([]transfer.Hook) bool { return true },
			SelectHooks: func(offer HookOffer) bool { offers = append(offers, offer); return true },
		})

	require.NoError(t, err)
	require.True(t, result.NeedsNode)
	require.Len(t, offers, 1)
	require.Len(t, offers[0].Runnable, 2)
	require.Empty(t, offers[0].Needs)
}
