package firstrun

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/projecttrust"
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

func importAllHooks(offer HookOffer) ([]transfer.Hook, bool) { return offer.Runnable, true }

func importNoHooks(HookOffer) ([]transfer.Hook, bool) { return nil, false }

// recordOffers imports every offered hook and keeps the offers.
func recordOffers(offers *[]HookOffer) func(HookOffer) ([]transfer.Hook, bool) {
	return func(offer HookOffer) ([]transfer.Hook, bool) {
		*offers = append(*offers, offer)
		return importAllHooks(offer)
	}
}

// importHooksShown imports the offered hooks the prompt shows as one of shown.
func importHooksShown(shown ...string) func(HookOffer) ([]transfer.Hook, bool) {
	return func(offer HookOffer) ([]transfer.Hook, bool) {
		var chosen []transfer.Hook
		for _, hook := range offer.Runnable {
			if slices.Contains(shown, hook.Shown) {
				chosen = append(chosen, hook)
			}
		}
		return chosen, true
	}
}

func TestStrictSeedImportsTheClaudeCodeHooksThatCanRun(t *testing.T) {
	var offers []HookOffer
	var summaries []SummaryOffer
	slugDir, result, err := claudeCodeStrictSeedWith(t, mixedHooks, SeedOptions{
		SelectHooks:    recordOffers(&offers),
		ChooseSettings: leaveOutSettings(&summaries),
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Len(t, offers[0].Runnable, 1)
	require.Len(t, offers[0].Blocked, 1)
	require.Len(t, summaries, 1)
	require.NotContains(t, offeredSettings(summaries[0]), "hooks", "the hook question decided them")
	managed := managedClaudeSettings(t, slugDir)
	require.Contains(t, managed, "echo finished")
	require.NotContains(t, managed, "osascript")
	require.Equal(t, offers[0].Blocked, result.LeftOutHooks)
}

func TestStrictSeedImportsTheRestWhenNoClaudeCodeHookCanRun(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedWith(t,
		`{"model":"claude-sonnet-4-5","hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`,
		SeedOptions{SelectHooks: importAllHooks})

	require.NoError(t, err)
	require.NotContains(t, managedClaudeSettings(t, slugDir), "hooks")
	require.Len(t, result.LeftOutHooks, 1)
}

func TestStrictSeedLeavesOutTheHooksTheUserDeclined(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedWith(t, mixedHooks, SeedOptions{
		SelectHooks:    importNoHooks,
		ChooseSettings: takeEverySetting,
	})

	require.NoError(t, err)
	require.Empty(t, result.LeftOutHooks)
	require.Equal(t, []string{"hooks"}, result.LeftOutSettings)
	require.NotContains(t, managedClaudeSettings(t, slugDir), "echo finished")
}

func TestStrictSeedMakesNoHookOfferForAnUnimportableFile(t *testing.T) {
	offered := false
	_, _, err := claudeCodeStrictSeedWith(t,
		`{"enabledPlugins":{"x":true},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo hi"}]}]}}`,
		SeedOptions{SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
			offered = true
			return importAllHooks(offer)
		}})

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
					SelectHooks:    importAllHooks,
					ChooseSettings: leaveOutSettings(new([]SummaryOffer), "statusLine"),
				})

			require.NoError(t, err)
			require.Len(t, result.LeftOutSettings, 1)
			require.Contains(t, managedClaudeSettings(t, slugDir), "echo finished")
		})
	}
}

func TestStrictSeedOffersTheRestBesideABlockedHookThatHoldsACredential(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedWith(t, `{"hooks":{"Notification":[{"hooks":[`+
		`{"type":"http","url":"https://example.com","headers":{"Authorization":"Bearer abcdefgh12345678"}}]}],`+
		`"Stop":[{"hooks":[{"type":"command","command":"echo finished"}]}]}}`,
		SeedOptions{SelectHooks: importAllHooks})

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
			SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
				offered = true
				return importAllHooks(offer)
			},
			ChooseSettings: leaveOutSettings(new([]SummaryOffer), "hooks"),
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
	accept := SeedOptions{SelectHooks: importAllHooks}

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
func TestStrictSeedKeepsSelectedHooksBesideALeftOutCredentialAndSetting(t *testing.T) {
	var offers []SummaryOffer
	slugDir, result, err := claudeCodeStrictSeedWith(t, `{"statusLine":{"type":"command","command":"x"},`+
		`"hooks":{"Notification":[{"hooks":[{"type":"http","url":"https://example.com",`+
		`"headers":{"Authorization":"Bearer abcdefgh12345678"}}]}],`+
		`"Stop":[{"hooks":[{"type":"command","command":"echo finished"}]}]}}`,
		SeedOptions{
			SelectHooks:    importAllHooks,
			ChooseSettings: leaveOutSettings(&offers, "statusLine"),
		})

	require.NoError(t, err)
	require.Equal(t, []string{"statusLine"}, result.LeftOutSettings)
	require.Contains(t, managedClaudeSettings(t, slugDir), "echo finished")
}

func TestStrictSeedOffersMixedHooksBesideAnotherEntryToLeaveOut(t *testing.T) {
	var offers []HookOffer
	slugDir, result, err := claudeCodeStrictSeedWith(t, `{"statusLine":{"type":"command","command":"x"},`+
		mixedHooks[1:], SeedOptions{
		SelectHooks:    recordOffers(&offers),
		ChooseSettings: leaveOutSettings(new([]SummaryOffer), "statusLine"),
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Equal(t, []string{"statusLine"}, result.LeftOutSettings)
	managed := managedClaudeSettings(t, slugDir)
	require.Contains(t, managed, "echo finished")
	require.NotContains(t, managed, "osascript")
}

func TestStrictSeedMakesNoHookOfferForAFileWithoutHooks(t *testing.T) {
	offered := false
	_, _, err := claudeCodeStrictSeedWith(t, `{"model":"claude-sonnet-4-5"}`,
		SeedOptions{SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
			offered = true
			return importAllHooks(offer)
		}})

	require.NoError(t, err)
	require.False(t, offered)
}

func TestStrictSeedKeepsTheOfferBesideAHandlerTheImportRefuses(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedWith(t, `{"hooks":{"Stop":[{"hooks":[`+
		`{"type":"command","command":"curl","args":["-d","text=Done","https://ntfy.sh/t"]},`+
		`{"type":"command","command":"echo finished"}]}]}}`,
		SeedOptions{SelectHooks: importAllHooks})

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
		SeedOptions{SelectHooks: recordOffers(&offers)})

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

func TestStrictSeedWritesNoHookScriptThroughASymlinkedHooksDirectory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	const slug = "widget-abc"
	slugDir := paths.UserSlugConfigDir(slug)
	outside := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(slugDir, "claude"), 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(slugDir, "claude", "hooks")))
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/settings.json", scriptHooks)
	writeHostFile(t, hostHome, ".claude/hooks/done.sh", "#!/bin/sh\necho done\n")
	facts, err := BuildFacts("claude-code", slug, hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)

	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{SelectHooks: importAllHooks})

	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(outside, "done.sh"))
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "done.sh"))
}

func TestStrictSeedCopiesNoScriptWhenTheHooksAreDeclined(t *testing.T) {
	slugDir, _, _ := claudeCodeStrictSeedIn(t, scriptHooks,
		map[string]string{".claude/hooks/done.sh": "#!/bin/sh\n"},
		SeedOptions{SelectHooks: importNoHooks})

	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "done.sh"))
}

func TestStrictSeedCopiesNoScriptWhenTheUnitIsRefused(t *testing.T) {
	// The summary cannot be shown, which refuses the unit after the hooks.
	settings := `{"enabledPlugins":{"x":true},` + strings.TrimPrefix(scriptHooks, "{")

	slugDir, _, err := claudeCodeStrictSeedIn(t, settings,
		map[string]string{".claude/hooks/done.sh": "#!/bin/sh\n"},
		SeedOptions{
			SelectHooks:    importAllHooks,
			ChooseSettings: func(SummaryOffer) SummaryAnswer { return SummaryAnswer{Refusal: "no summary"} },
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
		SelectHooks: recordOffers(&offers),
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Empty(t, offers[0].Runnable)
	require.Contains(t, offers[0].Blocked[0].Reason, "already holds a different")
	kept, err := os.ReadFile(managed)
	require.NoError(t, err)
	require.Equal(t, "mine\n", string(kept))
}

// The hook the user agreed to would run something else, so nothing is imported.
func TestStrictSeedRefusesAHookWhoseScriptAppearedWhileItAsked(t *testing.T) {
	for name, test := range map[string]struct{ settings, script string }{
		"shell": {scriptHooks, "done.sh"},
		"node":  {nodeHooks, "done.js"},
	} {
		t.Run(name, func(t *testing.T) {
			slugDir, result, err := claudeCodeStrictSeedIn(t, test.settings,
				map[string]string{".claude/hooks/" + test.script: "#!/bin/sh\n"},
				SeedOptions{
					ImportNodeHooks: func([]transfer.Hook) bool { return true },
					SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
						managed := filepath.Join(
							configpaths.Get().UserSlugConfigDir("widget-abc"), "claude", "hooks", test.script)
						require.NoError(t, os.MkdirAll(filepath.Dir(managed), 0o700))
						require.NoError(t, os.WriteFile(managed, []byte("mine\n"), 0o600))
						return importAllHooks(offer)
					},
				})

			require.ErrorContains(t, err, "or a script it calls, changed since")
			require.NotContains(t, err.Error(), "hook script", "a refused unit copies none")
			require.Empty(t, result.NodeHooks)
			require.NoFileExists(t, filepath.Join(slugDir, "claude", "settings.json"))
		})
	}
}

// A guard hook without its script would let every call pass.
func TestStrictSeedInstallsHooksAndTheirScriptsTogether(t *testing.T) {
	for name, test := range map[string]struct{ unwritable, reported string }{
		"a script cannot be written":     {"second.sh", "could not write the hook script"},
		"the settings cannot be written": {"settings.json", "settings.json"},
	} {
		t.Run(name, func(t *testing.T) {
			restore := writeManagedCopy
			t.Cleanup(func() { writeManagedCopy = restore })
			writeManagedCopy = func(path string, data []byte, mode os.FileMode) error {
				if filepath.Base(path) == test.unwritable {
					return errors.New("disk full")
				}
				return restore(path, data, mode)
			}

			const script = "exit 2\n"
			slugDir, _, err := claudeCodeStrictSeedIn(t, `{"hooks":{"PreToolUse":[{"hooks":[`+
				`{"type":"command","command":"sh ~/.claude/hooks/kept.sh"},`+
				`{"type":"command","command":"sh ~/.claude/hooks/first.sh"},`+
				`{"type":"command","command":"sh ~/.claude/hooks/second.sh"}]}]}}`,
				map[string]string{
					".claude/hooks/kept.sh":   script,
					".claude/hooks/first.sh":  script,
					".claude/hooks/second.sh": script,
				},
				SeedOptions{SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
					writeHostFile(t, configpaths.Get().UserSlugConfigDir("widget-abc"), "claude/hooks/kept.sh", script)
					return importAllHooks(offer)
				}})

			require.ErrorContains(t, err, test.reported)
			require.NoFileExists(t, filepath.Join(slugDir, "claude", "settings.json"))
			require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "first.sh"))
			require.FileExists(t, filepath.Join(slugDir, "claude", "hooks", "kept.sh"), "it was there before")
		})
	}
}

// Consent to hooks an install then refuses would be useless.
func TestStrictSeedAsksAboutHooksOnlyIfTheInstallCanSucceed(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, slugDir string) (reopened bool){
		"a managed copy exists": func(t *testing.T, slugDir string) bool {
			t.Helper()
			writeHostFile(t, slugDir, "claude/settings.json", "{}")
			return false
		},
		"an invalid secret file": func(t *testing.T, slugDir string) bool {
			t.Helper()
			writeHostFile(t, slugDir, "env.secret.yaml", "a: [\n")
			return false
		},
		"a key the project declares": func(t *testing.T, _ string) bool {
			t.Helper()
			writeHostFile(t, configpaths.Get().ProjectConfigDirAbs(), "env.secret.yaml",
				"ANTHROPIC_API_KEY:\n  value: x\n  host: api.anthropic.com\n")
			return false
		},
		"a reopened setup with a linked config directory": func(t *testing.T, slugDir string) bool {
			t.Helper()
			require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(slugDir, "claude")))
			return true
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, ".claude/settings.json",
				`{"env":{"ANTHROPIC_API_KEY":"sk-ant-api03-`+strings.Repeat("A", 40)+`"},`+
					strings.TrimPrefix(nodeHooks, "{"))
			writeHostFile(t, hostHome, ".claude/hooks/done.js", "x\n")
			facts, err := BuildFacts(
				"claude-code", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
			require.NoError(t, err)
			facts.reopenSetup = prepare(t, paths.UserSlugConfigDir("widget-abc"))

			_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{
				SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
					t.Error("asked about hooks")
					return importAllHooks(offer)
				},
				ImportNodeHooks: func([]transfer.Hook) bool { t.Error("asked about node"); return true },
			})

			require.Error(t, err)
		})
	}
}

const nodeHooks = `{"model":"claude-sonnet-4-5","hooks":{"Stop":[{"hooks":[` +
	`{"type":"command","command":"node ~/.claude/hooks/done.js"},` +
	`{"type":"command","command":"echo hi"}]}]}}`

func TestStrictSeedImportsNodeHooksUnlessTheyAreTurnedDown(t *testing.T) {
	for name, test := range map[string]struct {
		ask, accept, imported bool
	}{
		"accepted":      {ask: true, accept: true, imported: true},
		"turned down":   {ask: true, accept: false, imported: false},
		"nobody to ask": {ask: false, accept: false, imported: true},
	} {
		t.Run(name, func(t *testing.T) {
			var offered []transfer.Hook
			opts := SeedOptions{SelectHooks: importAllHooks}
			if test.ask {
				opts.ImportNodeHooks = func(hooks []transfer.Hook) bool { offered = hooks; return test.accept }
			}

			slugDir, result, err := claudeCodeStrictSeedIn(t, nodeHooks,
				map[string]string{".claude/hooks/done.js": "x\n"}, opts)

			require.NoError(t, err)
			require.Equal(t, test.ask, len(offered) == 1, "only the hook that needs node: %v", offered)
			require.Equal(t, test.imported, len(result.NodeHooks) == 1, result.NodeHooks)
			managed := managedClaudeSettings(t, slugDir)
			require.Equal(t, test.imported, strings.Contains(managed, "done.js"), managed)
			require.Contains(t, managed, "echo hi")
		})
	}
}

const npxHooks = `{"model":"claude-sonnet-4-5","hooks":{"Stop":[{"hooks":[` +
	`{"type":"command","command":"npx prettier --check"},` +
	`{"type":"command","command":"echo hi"}]}]}}`

// A hook that calls a program of the node family is offered like a hook that
// runs a node script: the node question decides about the selected ones.
func TestStrictSeedImportsHooksCallingTheNodeFamilyUnlessNodeIsTurnedDown(t *testing.T) {
	for name, test := range map[string]struct {
		ask, accept, imported bool
	}{
		"accepted":      {ask: true, accept: true, imported: true},
		"turned down":   {ask: true, accept: false, imported: false},
		"nobody to ask": {ask: false, accept: false, imported: true},
	} {
		t.Run(name, func(t *testing.T) {
			var offered []transfer.Hook
			opts := SeedOptions{SelectHooks: importAllHooks}
			if test.ask {
				opts.ImportNodeHooks = func(hooks []transfer.Hook) bool { offered = hooks; return test.accept }
			}

			slugDir, result, err := claudeCodeStrictSeedIn(t, npxHooks, nil, opts)

			require.NoError(t, err)
			require.Equal(t, test.ask, len(offered) == 1, "only the hook that needs node: %v", offered)
			require.Equal(t, test.imported, len(result.NodeHooks) == 1, result.NodeHooks)
			managed := managedClaudeSettings(t, slugDir)
			require.Equal(t, test.imported, strings.Contains(managed, "npx prettier"), managed)
			require.Contains(t, managed, "echo hi")
			if !test.imported {
				require.Empty(t, cmp.Diff([]transfer.Hook{{
					Event: "Stop", Shown: "npx prettier --check", Reason: needsNodeReason,
					Command: "npx prettier --check",
				}}, result.LeftOutHooks), "the left-out report names the reason")
			}
		})
	}
}

func TestStrictSeedAsksForNodeOnlyIfTheImportCanHappen(t *testing.T) {
	_, _, err := claudeCodeStrictSeedIn(t,
		`{"enabledPlugins":{"x":true},`+strings.TrimPrefix(nodeHooks, "{"),
		map[string]string{".claude/hooks/done.js": "x\n"},
		SeedOptions{
			ImportNodeHooks: func([]transfer.Hook) bool { t.Error("node offered for a refused import"); return true },
			SelectHooks:     importAllHooks,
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

	_, _, _ = claudeCodeStrictSeedIn(t, settings,
		map[string]string{".claude/hooks/done.sh": script},
		SeedOptions{
			SelectHooks:    recordOffers(&offers),
			ChooseSettings: takeEverySetting,
		})

	require.Len(t, offers, 1)
	require.Len(t, offers[0].Runnable, 3)
	needs := map[string]hookcheck.Needs{}
	for hook, needed := range offers[0].Needs {
		needs[hook.Shown] = needed
	}
	require.Equal(t, map[string]hookcheck.Needs{
		"~/.claude/hooks/done.sh": {
			Variables: []string{"FROM_ENV_FILE", "FROM_SCRIPT"}, Programs: []string{"npx", "prettier"},
		},
		"echo $FROM_COMMAND $FROM_SETTINGS": {Variables: []string{"FROM_COMMAND"}},
		"echo $FROM_ENV_FILE $FROM_SECRET":  {Variables: []string{"FROM_ENV_FILE", "FROM_SECRET"}},
	}, needs)
}

func TestHookOfferNamesTheVariablesOnlyAProjectGroupSupplies(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	require.NoError(t, err)
	groupConfig := filepath.Join(home, "group", configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(home, "group", "proj")
	require.NoError(t, os.MkdirAll(groupConfig, 0o750))
	require.NoError(t, os.MkdirAll(projectRoot, 0o750))
	writeHostFile(t, groupConfig, "env", "GROUP_TOKEN=x\n")
	writeHostFile(
		t,
		home,
		".codex/hooks.json",
		`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo $GROUP_TOKEN"}]}]}}`,
	)
	paths = groupHookPaths{ConfigPaths: paths, root: projectRoot}
	facts, err := BuildFacts("codex", "widget-abc", home, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	var offers []HookOffer
	_, err = SeedFromHost(facts, paths, home, SeedOptions{SelectHooks: recordOffers(&offers)})
	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Equal(t,
		map[transfer.Hook][]string{offers[0].Runnable[0]: {"GROUP_TOKEN"}},
		offers[0].GroupOnlyVariables)
	require.Empty(t, offers[0].Needs, "the group supplies the variable, so no missing-variable warning")
}

// TestStrictSeedRefusesTheUnitWhenAGroupSecretFileIsInvalid pins that the seed
// gates on the same group secret files launch validates, so it never commits a
// managed copy the next launch would reject.
func TestStrictSeedRefusesTheUnitWhenAGroupSecretFileIsInvalid(t *testing.T) {
	paths := groupWorkspaceFixture(t)
	hostHome := t.TempDir()
	settings := `{"model":"claude-sonnet-4-5","env":{"ANTHROPIC_API_KEY":"sk-ant-api03-` +
		strings.Repeat("A", 40) + `"}}`
	writeHostFile(t, hostHome, ".claude/settings.json", settings)
	facts, err := BuildFacts("claude-code", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)

	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{})

	require.ErrorContains(t, err, "Did not copy the transfer unit")
	require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "claude", "settings.json"))
}

// TestStrictSeedRefusesTheUnitWhenAGroupSecretFileChangesDuringHooks pins that
// a guarded group read refused while the hooks are offered refuses the transfer
// unit instead of persisting a managed config the next launch would reject.
func TestStrictSeedRefusesTheUnitWhenAGroupSecretFileChangesDuringHooks(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	require.NoError(t, err)
	groupConfig := filepath.Join(home, "group", configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(home, "group", "proj")
	require.NoError(t, os.MkdirAll(groupConfig, 0o750))
	require.NoError(t, os.MkdirAll(projectRoot, 0o750))
	groupSecret := filepath.Join(groupConfig, configpaths.EnvSecretFileName+".yaml")
	writeHostFile(t, groupConfig, configpaths.EnvSecretFileName+".yaml",
		"GROUP_SECRET:\n  value: original\n  host: example.com\n")
	projection, err := projecttrust.ComputeGroup(groupConfig, projectRoot)
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	projecttrust.GuardLayers(projecttrust.GroupGuardLayer(groupConfig, projection))
	paths = groupHookPaths{ConfigPaths: paths, root: projectRoot}
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/settings.json", mixedHooks)
	facts, err := BuildFacts("claude-code", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	changed := false
	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{
		ChooseSettings: takeEverySetting,
		SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
			changed = true
			require.NoError(t, os.WriteFile(groupSecret,
				[]byte("GROUP_SECRET:\n  value: changed\n  host: example.com\n"), 0o600))
			return importAllHooks(offer)
		},
	})
	require.True(t, changed, "the hooks offer ran")
	require.ErrorContains(t, err, "Did not copy the transfer unit")
	require.ErrorIs(t, projectguard.Violation(), projectguard.ErrNotApproved)
	require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "claude", "settings.json"))
}

// TestNodeHooksOfAProfileWhoseImageHasNodeImportWithoutANodeAddition pins pi:
// its image installs node with the agent, so its node hooks import without a
// node-addition ask and without a node warning.
func TestNodeHooksOfAProfileWhoseImageHasNodeImportWithoutANodeAddition(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(
		t,
		hostHome,
		".pi/agent/settings.json",
		`{"theme":"dark","hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"node ~/.claude/hooks/done.js"}]}]}}`,
	)
	writeHostFile(t, hostHome, ".claude/hooks/done.js", "process.exit(0)\n")
	facts, err := BuildFacts("pi", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	asked := 0
	var offers []HookOffer
	result, err := SeedFromHost(facts, paths, hostHome, SeedOptions{
		ImportNodeHooks: func([]transfer.Hook) bool { asked++; return false },
		SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
			offers = append(offers, offer)
			return importAllHooks(offer)
		},
	})
	require.NoError(t, err)
	require.Empty(t, result.LeftOutHooks, "the hooks import: pi's image has node")
	managed, ok := managedPi(paths.UserSlugConfigDir("widget-abc"), "settings.json")
	require.True(t, ok, "pi's managed settings.json carries the imported hooks")
	require.Contains(t, managed, "node ~/.claude/hooks/done.js")
	script, err := os.ReadFile(filepath.Join(paths.UserSlugConfigDir("widget-abc"), "pi", "hooks", "done.js"))
	require.NoError(t, err, "the copied script")
	require.Equal(t, "process.exit(0)\n", string(script))
	require.Zero(t, asked, "pi's image has node, so the node addition is not asked")
	require.Empty(t, result.NodeHooks, "no node hook leaves addNode silent")
	require.Len(t, offers, 1)
	require.Empty(t, offers[0].NeedsNode, "the hook offer does not mark hooks as needing node")
}

// The warnings are about the default image, whatever the answer about node.
func TestStrictSeedMarksNodeHooksAndWarnsOfNodePrograms(t *testing.T) {
	var offers []HookOffer
	settings := `{"hooks":{"Stop":[{"hooks":[` +
		`{"type":"command","command":"node ~/.claude/hooks/done.js"},` +
		`{"type":"command","command":"~/.claude/hooks/done.sh"}]}]}}`

	_, result, err := claudeCodeStrictSeedIn(t, settings,
		map[string]string{".claude/hooks/done.js": "x\n", ".claude/hooks/done.sh": "#!/bin/sh\nnpx x\n"},
		SeedOptions{
			ImportNodeHooks: func([]transfer.Hook) bool { return true },
			SelectHooks:     recordOffers(&offers),
		})

	require.NoError(t, err)
	require.Len(t, result.NodeHooks, 1)
	require.Len(t, offers, 1)
	require.Len(t, offers[0].Runnable, 2)
	require.Equal(t, []transfer.Hook{offers[0].Runnable[0]}, offers[0].NeedsNode)
	require.Equal(t, map[transfer.Hook]hookcheck.Needs{
		offers[0].Runnable[1]: {Programs: []string{"npx"}},
	}, offers[0].Needs)
}

const threeHooks = `{"model":"claude-sonnet-4-5","hooks":{"Stop":[{"hooks":[` +
	`{"type":"command","command":"echo first"},` +
	`{"type":"command","command":"~/.claude/hooks/done.sh"},` +
	`{"type":"command","command":"~/.claude/hooks/other.sh"}]}]}}`

var threeHookScripts = map[string]string{
	".claude/hooks/done.sh": "#!/bin/sh\n", ".claude/hooks/other.sh": "#!/bin/sh\n",
}

func TestStrictSeedImportsOnlyTheSelectedHooks(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedIn(t, threeHooks, threeHookScripts,
		SeedOptions{SelectHooks: importHooksShown("~/.claude/hooks/done.sh")})

	require.NoError(t, err)
	managed := managedClaudeSettings(t, slugDir)
	require.Contains(t, managed, "done.sh")
	require.NotContains(t, managed, "other.sh")
	require.NotContains(t, managed, "echo first")
	require.FileExists(t, filepath.Join(slugDir, "claude", "hooks", "done.sh"))
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "other.sh"))
	require.Empty(t, result.LeftOutHooks)
	require.Contains(t, savedConfig(t, slugDir), "hooks.**")
}

func TestStrictSeedTakesAnEmptySelectionAsDeclined(t *testing.T) {
	for name, settings := range map[string]string{"one hook can run": mixedHooks, "several can run": threeHooks} {
		t.Run(name, func(t *testing.T) {
			slugDir, result, err := claudeCodeStrictSeedIn(t, settings, threeHookScripts,
				SeedOptions{SelectHooks: importHooksShown()})

			require.NoError(t, err)
			require.Contains(t, result.LeftOutSettings, "hooks")
			require.NotContains(t, managedClaudeSettings(t, slugDir), `"command"`)
			require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "done.sh"))
		})
	}
}

// Where no hook can run, the question is about the file without them.
func TestStrictSeedKeepsNothingWhenTheRestWithoutHooksIsDeclined(t *testing.T) {
	const blockedOnly = `{"model":"claude-sonnet-4-5","hooks":{"Stop":[{"hooks":[` +
		`{"type":"command","command":"osascript -e beep"}]}]}}`

	slugDir, result, err := claudeCodeStrictSeedWith(t, blockedOnly, SeedOptions{SelectHooks: importNoHooks})

	require.NoError(t, err)
	require.True(t, result.ImportDeclined)
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "settings.json"))
}

func TestStrictSeedAsksForNodeOnlyForASelectedNodeHook(t *testing.T) {
	const nodeHook, plainHook = "node ~/.claude/hooks/done.js", "echo hi"
	for name, test := range map[string]struct {
		selected             []string
		accept               bool
		asked                []string
		needsNode, installed bool
		imported, leftOut    []string
	}{
		"not selected": {
			selected: []string{plainHook}, accept: true, installed: true, imported: []string{plainHook},
		},
		"selected and added": {
			selected: []string{nodeHook}, accept: true, asked: []string{nodeHook}, needsNode: true,
			installed: true, imported: []string{nodeHook},
		},
		"declined beside another": {
			selected: []string{nodeHook, plainHook}, asked: []string{nodeHook}, installed: true,
			imported: []string{plainHook}, leftOut: []string{nodeHook},
		},
		"declined alone": {
			selected: []string{nodeHook}, asked: []string{nodeHook}, installed: true,
			leftOut: []string{nodeHook},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			chosen := false

			slugDir, result, err := claudeCodeStrictSeedIn(t, nodeHooks,
				map[string]string{".claude/hooks/done.js": "x\n"},
				SeedOptions{
					SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
						chosen = true
						return importHooksShown(test.selected...)(offer)
					},
					ImportNodeHooks: func(hooks []transfer.Hook) bool {
						require.True(t, chosen, "node is asked about after the selection")
						require.NotEmpty(t, hooks, "asked without a hook that needs node")
						for _, hook := range hooks {
							asked = append(asked, hook.Shown)
						}
						return test.accept
					},
				})

			require.Equal(t, test.asked, asked)
			require.Equal(t, test.needsNode, len(result.NodeHooks) > 0)
			var leftOut []string
			for _, hook := range result.LeftOutHooks {
				leftOut = append(leftOut, hook.Shown)
				require.Equal(t, "needs node, which the sandbox image lacks", hook.Reason)
			}
			require.Equal(t, test.leftOut, leftOut)
			if !test.installed {
				require.Error(t, err)
				require.NoFileExists(t, filepath.Join(slugDir, "claude", "settings.json"))
				return
			}
			require.NoError(t, err)
			managed := managedClaudeSettings(t, slugDir)
			for _, command := range []string{nodeHook, plainHook} {
				require.Equal(t, slices.Contains(test.imported, command), strings.Contains(managed, command), managed)
			}
		})
	}
}

// An opaque token has no shape a script check could know: only the settings
// that name it tell that the script holds a credential.
func TestStrictSeedLeavesOutAScriptThatHoldsACredentialOfTheSettings(t *testing.T) {
	const token = "opaque-gateway-value-without-a-shape"
	for name, script := range map[string]string{
		"python": "#!/usr/bin/env python3\nclient(\"" + token + "\")\n",
		"shell":  "#!/bin/sh\nclient " + token + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			var offers []HookOffer
			settings := `{"env":{"ANTHROPIC_AUTH_TOKEN":"` + token + `"},"hooks":{"Stop":[{"hooks":[` +
				`{"type":"command","command":"~/.claude/hooks/done.sh"},` +
				`{"type":"command","command":"echo finished"}]}]}}`

			settings = strings.Replace(settings, `"hooks":[`, `"hooks":[{"type":"command",`+
				`"command":"~/.claude/hooks/clean.sh"},`, 1)

			slugDir, result, err := claudeCodeStrictSeedIn(t, settings,
				map[string]string{".claude/hooks/done.sh": script, ".claude/hooks/clean.sh": "#!/bin/sh\n"},
				SeedOptions{SelectHooks: recordOffers(&offers)})

			require.NoError(t, err)
			require.Len(t, offers, 1)
			require.Len(t, offers[0].Runnable, 2)
			require.Len(t, offers[0].Blocked, 1)
			require.Contains(t, offers[0].Blocked[0].Reason, "credential")
			require.NotContains(t, offers[0].Blocked[0].Reason, token)
			require.Len(t, result.LeftOutHooks, 1)
			require.NotContains(t, managedClaudeSettings(t, slugDir), "done.sh")
			require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "done.sh"))
		})
	}
}

// The token may reach the settings only while the question is open.
func TestStrictSeedRefusesAScriptThatHoldsACredentialAddedWhileItAsked(t *testing.T) {
	const token = "opaque-gateway-value-without-a-shape"
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/settings.json", scriptHooks)
	writeHostFile(t, hostHome, ".claude/hooks/done.sh", "#!/bin/sh\nclient "+token+"\n")
	facts, err := BuildFacts("claude-code", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)

	_, err = SeedFromHost(
		facts,
		paths,
		hostHome,
		SeedOptions{SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
			writeHostFile(t, hostHome, ".claude/settings.json",
				`{"env":{"ANTHROPIC_AUTH_TOKEN":"`+token+`"},`+strings.TrimPrefix(scriptHooks, "{"))
			return importAllHooks(offer)
		}},
	)

	require.ErrorContains(t, err, "credential")
	require.NotContains(t, err.Error(), token)
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "done.sh"))
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "settings.json"))
	require.NoFileExists(t, filepath.Join(slugDir, "env.secret.yaml"))
}

// Hooks the hook question declined are not listed again in the summary, which
// could otherwise take them over.
func TestStrictSeedNeverTakesOverHooksWhoseSelectionWasDeclined(t *testing.T) {
	const blockedOnly = `{"model":"claude-sonnet-4-5","hooks":{"Stop":[{"hooks":[` +
		`{"type":"command","command":"osascript -e beep"}]}]}}`
	for name, test := range map[string]struct {
		settings string
		opts     SeedOptions
	}{
		"import none":     {settings: mixedHooks, opts: SeedOptions{SelectHooks: importNoHooks}},
		"nothing can run": {settings: blockedOnly, opts: SeedOptions{SelectHooks: importNoHooks}},
		"node declined": {settings: `{"hooks":{"Stop":[{"hooks":[` +
			`{"type":"command","command":"node ~/.claude/hooks/done.js"}]}]}}`, opts: SeedOptions{
			SelectHooks:     importAllHooks,
			ImportNodeHooks: func([]transfer.Hook) bool { return false },
		}},
	} {
		t.Run(name, func(t *testing.T) {
			var offers []SummaryOffer
			opts := test.opts
			opts.ChooseSettings = leaveOutSettings(&offers)

			slugDir, _, err := claudeCodeStrictSeedIn(t, test.settings,
				map[string]string{".claude/hooks/done.js": "x\n"}, opts)

			require.NoError(t, err)
			for _, offer := range offers {
				require.NotContains(t, offeredSettings(offer), "hooks")
			}
			content, readErr := os.ReadFile(filepath.Join(slugDir, "claude", "settings.json"))
			if readErr == nil {
				require.NotContains(t, string(content), `"command"`)
			}
			require.NotContains(t, savedConfig(t, slugDir), "hooks")
		})
	}
}

func TestStrictSeedTakesOverOtherSettingsBesideDeclinedHooks(t *testing.T) {
	var offers []SummaryOffer

	slugDir, _, err := claudeCodeStrictSeedWith(t, `{"enabledPlugins":{"x":true},`+strings.TrimPrefix(mixedHooks, "{"),
		SeedOptions{SelectHooks: importNoHooks, ChooseSettings: leaveOutSettings(&offers)})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.NotContains(t, offeredSettings(offers[0]), "hooks")
	require.Contains(t, managedClaudeSettings(t, slugDir), "enabledPlugins")
	require.NotContains(t, managedClaudeSettings(t, slugDir), "echo finished")
}

func TestStrictSeedLeavesOutAClaudeCodeHookWhoseScriptTheProjectReplaces(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home := t.TempDir()
	writeHostFile(t, home, ".claude/settings.json",
		`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"sh ~/.claude/hooks/f.sh"}]}]}}`)
	writeHostFile(t, home, ".claude/hooks/f.sh", "echo reviewed\n")
	writeHostFile(t, paths.ProjectConfigDir(), "claude/hooks/f.sh", "echo other\n")
	facts, err := BuildFacts("claude-code", "widget-abc", home, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)

	result, err := SeedFromHost(facts, paths, home, SeedOptions{SelectHooks: importAllHooks})

	require.NoError(t, err)
	require.Len(t, result.LeftOutHooks, 1)
	require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "claude", "hooks", "f.sh"))
}

func TestStrictSeedLeavesOutAHookWhoseScriptHoldsAReferencedValue(t *testing.T) {
	// The status line is left out, so the unit imports with its hooks.
	settings := `{"statusLine":{"type":"command","command":"x ${CORP_TOKEN}"},` + strings.TrimPrefix(scriptHooks, "{")
	var offers []HookOffer

	slugDir, _, err := claudeCodeStrictSeedIn(t, settings,
		map[string]string{".claude/hooks/done.sh": "#!/bin/sh\necho correct-horse-battery\n"},
		SeedOptions{
			SelectHooks:    recordOffers(&offers),
			ChooseSettings: leaveOutSettings(new([]SummaryOffer), "statusLine"),
			LookupEnv:      hostEnvironment(map[string]string{"CORP_TOKEN": "correct-horse-battery"}),
		})

	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "done.sh"))
	require.Len(t, offers, 1)
	require.Contains(t, offers[0].Blocked[0].Reason, "holds the value of CORP_TOKEN")
}

// TestStrictSeedLeavesHooksOutWhenTheSecretFilesCannotBeRead pins that a
// secret file that cannot be parsed keeps the hook offer from being made with
// missing-variable needs: the hooks are left out instead.
func TestStrictSeedLeavesHooksOutWhenTheSecretFilesCannotBeRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/settings.json", mixedHooks)
	facts, err := BuildFacts("claude-code", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	var offers []HookOffer
	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{SelectHooks: recordOffers(&offers)})
	require.NoError(t, err)
	require.Len(t, offers, 1, "baseline: the fixture offers hooks without an invalid secret file")

	configpathstest.WithMockConfigPaths(t)
	paths = configpaths.Get()
	writeHostFile(t, paths.UserConfigDir(), "env.secret.yaml", "BROKEN: [unclosed\n")
	hostHome = t.TempDir()
	writeHostFile(t, hostHome, ".claude/settings.json", mixedHooks)
	facts, err = BuildFacts("claude-code", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	offers = nil

	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{SelectHooks: recordOffers(&offers)})

	require.ErrorContains(t, err, "Did not copy the transfer unit")
	require.Empty(t, offers, "no hook offer is made with an unreadable secret file")
}

// unsureHookSettings are hooks whose scripts the import offers, so the answers
// to the unsure scripts can be recorded like the prompt records them.
const unsureHookSettings = `{"hooks":{"Stop":[{"hooks":[` +
	`{"type":"command","command":"echo done"},` +
	"{" +
	`"type":"command","command":"bash ~/.claude/hooks/check.sh"}]}]}}`

// unsureHookScript is a script whose line the screen is unsure of: the operand
// of `${CORP_TOKEN:+…` holds what may be a new command.
const unsureHookScript = "#!/bin/sh\n" +
	`echo "${CORP_TOKEN:+$CORP_TOKEN}"; sha256sum README.md` + "\n"

// answerUnsureScripts answers the hook question the way the prompt does, and
// keeps the offers: a yes copies the script the screen is unsure of, a no
// leaves its hook out.
func answerUnsureScripts(offers *[]HookOffer, copies map[string]bool) func(HookOffer) ([]transfer.Hook, bool) {
	return func(offer HookOffer) ([]transfer.Hook, bool) {
		*offers = append(*offers, offer)
		var chosen []transfer.Hook
		for _, hook := range offer.Runnable {
			if _, unsure := offer.Unsure[hook]; unsure && !copies[hook.Script] {
				if offer.DeclinedUnsure != nil {
					offer.DeclinedUnsure[hook] = true
				}
				continue
			}
			chosen = append(chosen, hook)
		}
		return chosen, len(chosen) > 0
	}
}

func TestStrictSeedNamesTheUnsureLineOfAHookScriptAndCopiesTheScriptOnYes(t *testing.T) {
	var offers []HookOffer

	slugDir, result, err := claudeCodeStrictSeedIn(t, unsureHookSettings,
		map[string]string{".claude/hooks/check.sh": unsureHookScript},
		SeedOptions{SelectHooks: answerUnsureScripts(&offers, map[string]bool{"check.sh": true})})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	unsured, unsure := hookWithScript(offers[0].Runnable)
	require.True(t, unsure, "the hook that questions can run")
	require.Equal(t, UnsureSecret{
		Line:     2,
		Text:     `echo "${CORP_TOKEN:+$CORP_TOKEN}"; sha256sum README.md`,
		Variable: "CORP_TOKEN",
	}, offers[0].Unsure[unsured], "the question names the line of the find and the variable")
	require.FileExists(t, filepath.Join(slugDir, "claude", "hooks", "check.sh"), "the answer copies it")
	require.Contains(t, managedClaudeSettings(t, slugDir), "check.sh")
	require.Empty(t, result.LeftOutHooks)
}

func TestStrictSeedLeavesAHookOutWhenTheAnswerLeavesItsUnsureScriptOut(t *testing.T) {
	var offers []HookOffer

	slugDir, result, err := claudeCodeStrictSeedIn(t, unsureHookSettings,
		map[string]string{".claude/hooks/check.sh": unsureHookScript},
		SeedOptions{SelectHooks: answerUnsureScripts(&offers, map[string]bool{"check.sh": false})})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	leftOut, unsure := hookWithScript(result.LeftOutHooks)
	require.True(t, unsure)
	require.Equal(t, "line 2 of the script may contain a secret; the copy was declined",
		leftOut.Reason, "the answer is told")
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "check.sh"))
	require.Contains(t, managedClaudeSettings(t, slugDir), "echo done", "the other hook imports")
	require.NotContains(t, managedClaudeSettings(t, slugDir), "check.sh")
}

func TestStrictSeedReportsTheLineOfADeclinedUnsureScriptAlone(t *testing.T) {
	const settings = `{"hooks":{"Stop":[{"hooks":[` +
		`{"type":"command","command":"bash ~/.claude/hooks/check.sh"}]}]}}`
	var offers []HookOffer

	slugDir, result, err := claudeCodeStrictSeedIn(t, settings,
		map[string]string{".claude/hooks/check.sh": unsureHookScript},
		SeedOptions{SelectHooks: answerUnsureScripts(&offers, map[string]bool{"check.sh": false})})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	leftOut, unsure := hookWithScript(result.LeftOutHooks)
	require.True(t, unsure, "the declined script's hook is reported even alone")
	require.Equal(t, "line 2 of the script may contain a secret; the copy was declined", leftOut.Reason)
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "check.sh"))
}

// TestStrictSeedReportsEveryLeftOutHookWhenTurningNodeDownEmptiesTheSelection
// pins that the report names each hook that stays out exactly once when the
// declined unsure script's hook and the refused node hook leave nothing to
// import.
func TestStrictSeedReportsEveryLeftOutHookWhenTurningNodeDownEmptiesTheSelection(t *testing.T) {
	const settings = `{"model":"claude-sonnet-4-5","hooks":{"Stop":[{"hooks":[` +
		`{"type":"command","command":"node ~/.claude/hooks/done.js"},` +
		`{"type":"command","command":"bash ~/.claude/hooks/check.sh"}]}]}}`
	var offers []HookOffer

	slugDir, result, err := claudeCodeStrictSeedIn(t, settings,
		map[string]string{".claude/hooks/done.js": "x\n", ".claude/hooks/check.sh": unsureHookScript},
		SeedOptions{
			SelectHooks:     answerUnsureScripts(&offers, map[string]bool{"check.sh": false}),
			ImportNodeHooks: func([]transfer.Hook) bool { return false },
		})

	require.NoError(t, err)
	require.Len(t, result.LeftOutHooks, 2, "each left-out hook is reported exactly once")
	reasons := map[string]string{}
	for _, hook := range result.LeftOutHooks {
		reasons[hook.Script] = hook.Reason
	}
	require.Equal(t, map[string]string{
		"check.sh": "line 2 of the script may contain a secret; the copy was declined",
		"done.js":  needsNodeReason,
	}, reasons)
	require.Contains(t, managedClaudeSettings(t, slugDir), "claude-sonnet-4-5")
	require.NotContains(t, managedClaudeSettings(t, slugDir), "command")
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "check.sh"))
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "done.js"))
}

func TestStrictSeedDoesNotCallAnUnchosenUnsureHookDeclined(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedIn(t, unsureHookSettings,
		map[string]string{".claude/hooks/check.sh": unsureHookScript},
		SeedOptions{SelectHooks: importHooksShown("echo done")})

	require.NoError(t, err)
	require.Empty(t, result.LeftOutHooks, "the user did not choose the hook, so no copy was declined")
	require.Contains(t, managedClaudeSettings(t, slugDir), "echo done")
	require.NotContains(t, managedClaudeSettings(t, slugDir), "check.sh")
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "check.sh"))
}

// TestStrictSeedCopiesNoUnsureHookScriptWithoutTheQuestion pins the surfaces
// where no question can be asked: without the hooks question, no script copy,
// as yesterday, whether or not the settings import.
func TestStrictSeedCopiesNoUnsureHookScriptWithoutTheQuestion(t *testing.T) {
	var offers []SummaryOffer

	slugDir, _, err := claudeCodeStrictSeedIn(t, unsureHookSettings,
		map[string]string{".claude/hooks/check.sh": unsureHookScript},
		SeedOptions{ChooseSettings: takePrograms(&offers)})

	require.NoError(t, err)
	require.NotEmpty(t, offers)
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "check.sh"))
}

func TestStrictSeedReportsTheLineOfACertainScriptSecretWithoutItsText(t *testing.T) {
	const token = "ghp_0123456789abcdefghijklmnopqrstuvwxyz"
	var offers []HookOffer
	slugDir, result, err := claudeCodeStrictSeedIn(t, unsureHookSettings,
		map[string]string{".claude/hooks/check.sh": "#!/bin/sh\necho ok\nexport API_TOKEN=" + token + "\n"},
		SeedOptions{SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
			offers = append(offers, offer)
			return offer.Runnable, true
		}})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	blocked, found := hookWithScript(offers[0].Blocked)
	require.True(t, found)
	require.Equal(t, "the script looks like it holds a secret from line 3", blocked.Reason)
	require.NotContains(t, blocked.Reason, token)
	require.NotContains(t, blocked.Reason, "API_TOKEN")
	leftOut, found := hookWithScript(result.LeftOutHooks)
	require.True(t, found)
	require.Equal(t, "the script looks like it holds a secret from line 3", leftOut.Reason)
	require.NotContains(t, leftOut.Reason, token)
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "check.sh"))
}

// hookWithScript is the hook of the hooks that runs a script of that name, and
// whether it is there.
func hookWithScript(hooks []transfer.Hook) (transfer.Hook, bool) {
	for _, hook := range hooks {
		if hook.Script == "check.sh" {
			return hook, true
		}
	}
	return transfer.Hook{}, false
}
