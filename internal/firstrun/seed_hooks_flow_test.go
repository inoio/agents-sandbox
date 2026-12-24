package firstrun

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/keypattern"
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
