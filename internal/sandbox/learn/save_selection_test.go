package learn

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestManagedConfigSelectionAcceptsOnlyPreselectedParts(t *testing.T) {
	settings := []transfer.ImportSetting{
		{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		{
			Name: "permissions.allow", Paths: [][]string{{"permissions", "allow"}}, Value: `["Bash(*)"]`,
			Selectable: true, Asked: true,
		},
	} //exhaustruct:ignore // the selection reads only paths, names, values, and selection state
	ui := selectingManagedConfigUI("a")

	selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.True(t, accepted)
	require.Equal(t, []transfer.PartSelection{{Paths: [][]string{{"model"}}}}, selection.Parts)
	require.Len(t, ui.calls, 1)
	prompt := ui.calls[0].prompt
	for _, want := range []string{"Save:", "1  model", "Leave out:", "2  permissions.allow", `"Bash(*)"`, "needs your choice"} {
		require.Contains(t, prompt, want)
	}
	require.Less(t, strings.Index(prompt, "1  model"), strings.Index(prompt, "Leave out:"))
	require.Less(t, strings.Index(prompt, "Leave out:"), strings.Index(prompt, "2  permissions.allow"))
	require.NotContains(t, prompt, "Cannot choose:")
}

func TestManagedConfigSaveAllSkipsSelectionUnlessAPartNeedsConsent(t *testing.T) {
	t.Run("no asked part", func(t *testing.T) {
		ui := selectingManagedConfigUI("a")
		selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding([]transfer.ImportSetting{
			{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		}), true)

		require.NoError(t, err)
		require.True(t, accepted)
		require.Nil(t, selection)
		require.Empty(t, ui.calls)
	})

	t.Run("asked part", func(t *testing.T) {
		settings := []transfer.ImportSetting{
			{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
			{Name: "plugins", Paths: [][]string{{"plugins"}}, Value: `["reviewed"]`, Selectable: true, Asked: true},
		} //exhaustruct:ignore // the selection reads only paths, names, values, and selection state
		ui := selectingManagedConfigUI("a")

		selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), true)

		require.NoError(t, err)
		require.True(t, accepted)
		require.Equal(t, []transfer.PartSelection{{Paths: [][]string{{"model"}}}}, selection.Parts)
		require.Len(t, ui.calls, 1)
	})
}

func TestManagedConfigSelectionCanSwitchAnAskedPartOn(t *testing.T) {
	settings := []transfer.ImportSetting{
		{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		{Name: "plugins", Paths: [][]string{{"plugins"}}, Value: `["reviewed"]`, Selectable: true, Asked: true},
	} //exhaustruct:ignore // the selection reads only paths, names, values, and selection state
	ui := selectingManagedConfigUI("c", "a")
	ui.InputFn = func(string, string) (string, error) { return "2", nil }

	selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.True(t, accepted)
	require.Equal(t, []transfer.PartSelection{
		{Paths: [][]string{{"model"}}}, {Paths: [][]string{{"plugins"}}},
	}, selection.Parts)
	require.Len(t, ui.calls, 2)
	require.Empty(t, ui.ConfirmCalls)
}

func TestManagedConfigSelectionEscapesAgentTextAndHidesSecrets(t *testing.T) {
	const secret = "sk-ant-do-not-show-this"
	settings := []transfer.ImportSetting{
		{Name: "model\nAccept all", Paths: [][]string{{"model"}}, Value: `"line\nSave nothing"`, Selectable: true},
		{
			Name:       "provider.anthropic",
			Paths:      [][]string{{"provider", "anthropic"}},
			Value:      `{"apiKey": (hidden)}`,
			Selectable: true,
			Warning:    "If selected: TLS interception is off",
			Secrets: []transfer.HeaderSecret{
				{Path: []string{"provider", "anthropic", "options", "apiKey"}, Host: "api.anthropic.com"},
			},
		},
		{Name: "too-large", Paths: [][]string{{"large"}}, Value: secret, Selectable: false},
		{Name: "", Paths: [][]string{{"unnamed"}}, Value: secret, Selectable: false},
	} //exhaustruct:ignore // the selection reads the safe names, values, paths, and secret hosts
	ui := selectingManagedConfigUI("a")

	_, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.True(t, accepted)
	prompt := ui.calls[0].prompt
	require.NotContains(t, prompt, "model\nAccept all")
	require.Contains(t, prompt, `model\nAccept all`)
	require.Contains(t, prompt, `line\nSave nothing`)
	require.Contains(t, prompt, "provider.anthropic")
	require.Contains(t, prompt, "stored as a secret for api.anthropic.com")
	require.Contains(t, prompt, "If selected: TLS interception is off")
	require.NotContains(t, prompt, "Cannot choose:")
	require.NotContains(t, prompt, "Leave out:")
	require.NotContains(t, prompt, secret)
	require.NotContains(t, prompt, "too-large")
	require.NotContains(t, prompt, "unnamed")
}

// TestManagedConfigSelectionSeparatesTheQuestionAndDropsTheCloneNote pins that
// the question stands apart from the text before it and names only this
// managed file's choice: the clone-reachability note is gone.
func TestManagedConfigSelectionSeparatesTheQuestionAndDropsTheCloneNote(t *testing.T) {
	settings := []transfer.ImportSetting{{
		Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true,
	}} //exhaustruct:ignore // the selection reads only the line fields
	ui := selectingManagedConfigUI("a")

	_, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.True(t, accepted)
	require.True(t, strings.HasPrefix(ui.calls[0].prompt, "\n"),
		"the question must be separated from the text before it: %q", ui.calls[0].prompt)
	require.NotContains(t, ui.calls[0].prompt, "The per-slug config applies")
}

func TestManagedConfigSelectionDiscardsTypeAheadBeforeAsking(t *testing.T) {
	settings := []transfer.ImportSetting{{
		Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true,
	}} //exhaustruct:ignore // the selection reads only the line fields
	ui := selectingManagedConfigUI("a")

	_, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.True(t, accepted)
	require.Len(t, ui.calls, 1)
	require.Equal(t, 1, ui.calls[0].discardCalls)
	require.Equal(t, 1, ui.DiscardTypeAheadCalls)
}

func TestManagedConfigSelectionDiscardsTypeAheadBeforeTheNumberQuestion(t *testing.T) {
	settings := []transfer.ImportSetting{
		{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		{Name: "plugins", Paths: [][]string{{"plugins"}}, Value: `["reviewed"]`, Selectable: true, Asked: true},
	} //exhaustruct:ignore // the selection reads only the line fields
	ui := selectingManagedConfigUI("c", "a")
	discardsAtInput := -1
	ui.InputFn = func(string, string) (string, error) {
		discardsAtInput = ui.DiscardTypeAheadCalls
		return "2", nil
	}

	_, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.True(t, accepted)
	// A discard must land between the selection answer and the number
	// question, so buffered keys cannot switch a line without a fresh answer.
	require.Greater(t, discardsAtInput, ui.calls[0].discardCalls)
}

func TestManagedConfigSelectionStopsOnInputEndOrError(t *testing.T) {
	settings := []transfer.ImportSetting{{
		Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true,
	}} //exhaustruct:ignore // the selection reads only the line fields
	for _, test := range []struct {
		name       string
		selectErr  error
		inputErr   error
		selectKeys []string
	}{
		{name: "end of input", selectErr: io.EOF},
		{name: "selection error", selectErr: errors.New("select failed")},
		{name: "number input error", selectKeys: []string{"c"}, inputErr: errors.New("input failed")},
	} {
		t.Run(test.name, func(t *testing.T) {
			ui := selectingManagedConfigUI(test.selectKeys...)
			ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
				ui.calls = append(
					ui.calls,
					managedConfigSelectionCall{
						prompt: prompt, choices: choices, defaultKey: defaultKey,
						discardCalls: ui.DiscardTypeAheadCalls,
					},
				)
				if test.selectErr != nil {
					return "", test.selectErr
				}
				return test.selectKeys[0], nil
			}
			ui.InputFn = func(string, string) (string, error) { return "1", test.inputErr }

			selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

			require.Error(t, err)
			if test.selectErr != nil {
				require.ErrorIs(t, err, test.selectErr)
			} else {
				require.ErrorIs(t, err, test.inputErr)
			}
			require.False(t, accepted)
			require.Nil(t, selection)
		})
	}
}

func managedConfigSelectionFinding(settings []transfer.ImportSetting) analyser.Finding {
	return analyser.Finding{Writes: []analyser.Write{{
		Scope:  analyser.ScopePerSlugUser,
		Action: &analyser.ManagedConfigWrite{Name: "opencode.jsonc", SelectionSettings: settings},
	}}}
}

type managedConfigSelectionCall struct {
	prompt       string
	choices      []termio.Choice
	defaultKey   string
	discardCalls int
}

type managedConfigSelectionUI struct {
	*termiotest.Mock

	calls           []managedConfigSelectionCall
	confirmDefaults []bool
	confirmDiscards []int
}

func selectingManagedConfigUI(answers ...string) *managedConfigSelectionUI {
	ui := &managedConfigSelectionUI{Mock: &termiotest.Mock{IsInteractiveResult: true}}
	ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
		ui.calls = append(
			ui.calls,
			managedConfigSelectionCall{
				prompt: prompt, choices: choices, defaultKey: defaultKey,
				discardCalls: ui.DiscardTypeAheadCalls,
			},
		)
		if len(ui.calls) > len(answers) {
			return "", errors.New("unexpected selection prompt")
		}
		return answers[len(ui.calls)-1], nil
	}
	ui.InputFn = func(string, string) (string, error) { return "", errors.New("unexpected input prompt") }
	return ui
}

func (u *managedConfigSelectionUI) Confirm(prompt string, defaultYes bool) (bool, error) {
	u.confirmDefaults = append(u.confirmDefaults, defaultYes)
	u.confirmDiscards = append(u.confirmDiscards, u.DiscardTypeAheadCalls)
	return u.Mock.Confirm(prompt, defaultYes)
}

func TestManagedConfigSelectionUsesTheSharedSelectionTextLimit(t *testing.T) {
	settings := []transfer.ImportSetting{{
		Name: "model", Paths: [][]string{{"model"}}, Value: strings.Repeat("x", transfer.SelectionMaxBytes),
		Selectable: true,
	}} //exhaustruct:ignore // the selection reads only the line fields
	ui := selectingManagedConfigUI("a")

	_, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.ErrorContains(t, err, "too large to show safely")
	require.False(t, accepted)
	require.Empty(t, ui.calls)
}

func TestManagedConfigSelectionShowsALargeValueBySizeAndConfirmsItWhenSwitchedOn(t *testing.T) {
	const whole = "[\n  \"Read(x)\",\n  \"Bash(ls)\"\n]"
	settings := []transfer.ImportSetting{
		{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		{
			Name: "permissions.deny", Paths: [][]string{{"permissions", "deny"}}, Value: whole,
			Shown: "2 entries", Selectable: true, Large: true,
		},
	} //exhaustruct:ignore // the selection reads only paths, names, values, size, and state
	ui := selectingManagedConfigUI("c", "a")
	discardsAtInput := 0
	ui.InputFn = func(string, string) (string, error) {
		discardsAtInput = ui.DiscardTypeAheadCalls
		return "2", nil
	}
	ui.ConfirmResult = true

	selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.True(t, accepted)
	require.Equal(t, []transfer.PartSelection{
		{Paths: [][]string{{"model"}}},
		{Paths: [][]string{{"permissions", "deny"}}},
	}, selection.Parts)
	require.Len(t, ui.calls, 2)
	first := ui.calls[0].prompt
	require.Contains(t, first, "2  permissions.deny: 2 entries")
	require.NotContains(t, first, whole)
	require.Less(t, strings.Index(first, "Leave out:"), strings.Index(first, "2  permissions.deny"))
	require.Len(t, ui.ConfirmCalls, 1)
	require.Contains(t, ui.ConfirmCalls[0], "permissions.deny")
	require.Contains(t, ui.ConfirmCalls[0], whole)
	require.Equal(t, []bool{false}, ui.confirmDefaults)
	require.Greater(t, ui.confirmDiscards[0], discardsAtInput)
	require.Contains(t, ui.calls[1].prompt, "2  permissions.deny: 2 entries")
	require.NotContains(t, ui.calls[1].prompt, whole)
}

func TestManagedConfigSelectionLeavesALargeValueOutWhenDeclined(t *testing.T) {
	settings := []transfer.ImportSetting{
		{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		{
			Name: "permissions.deny", Paths: [][]string{{"permissions", "deny"}},
			Value: "[\n  \"Read(x)\"\n]", Shown: "1 entry", Selectable: true, Large: true,
		},
	} //exhaustruct:ignore // the selection reads only paths, names, values, size, and state
	ui := selectingManagedConfigUI("c", "a")
	ui.InputFn = func(string, string) (string, error) { return "2", nil }

	selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.True(t, accepted)
	require.Equal(t, []transfer.PartSelection{{Paths: [][]string{{"model"}}}}, selection.Parts)
	require.Len(t, ui.ConfirmCalls, 1)
	require.Len(t, ui.calls, 2)
	require.Contains(t, ui.calls[1].prompt, "Leave out:")
	require.Greater(t,
		strings.Index(ui.calls[1].prompt, "2  permissions.deny"),
		strings.Index(ui.calls[1].prompt, "Leave out:"))
}

func TestSwitchManagedConfigSelectionAsksOnlyForLinesSwitchedOn(t *testing.T) {
	t.Parallel()
	settings := []transfer.ImportSetting{
		{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		{Name: "permissions.deny", Value: "[]", Shown: "0 entries", Selectable: true, Large: true},
	} //exhaustruct:ignore // the switch reads only names, values, and state
	for _, numbers := range []string{"1", ""} {
		ui := selectingManagedConfigUI()
		ui.ConfirmErr = errors.New("unexpected question")

		_, err := switchManagedConfigSelection(ui, settings, newManagedConfigSelection(settings), numbers)

		require.NoError(t, err, "switching %q", numbers)
	}
}

func TestManagedConfigSelectionDoesNotSaveALargeValueWithoutATerminalOrAtInputEnd(t *testing.T) {
	for _, test := range []struct {
		name      string
		configure func(*managedConfigSelectionUI)
	}{
		{name: "no terminal", configure: func(ui *managedConfigSelectionUI) {
			ui.IsInteractiveResult = false
		}},
		{name: "assume yes without a terminal", configure: func(ui *managedConfigSelectionUI) {
			ui.IsInteractiveResult = false
			ui.SetAssumeYes(true)
		}},
		{name: "end of input", configure: func(ui *managedConfigSelectionUI) {
			ui.ConfirmResult = true
			ui.ConfirmErr = io.EOF
		}},
		{name: "confirmation required", configure: func(ui *managedConfigSelectionUI) {
			ui.ConfirmResult = true
			ui.ConfirmErr = termio.ErrConfirmationRequired
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			settings := []transfer.ImportSetting{
				{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
				{
					Name: "permissions.deny", Paths: [][]string{{"permissions", "deny"}},
					Value: "[\n  \"Read(x)\"\n]", Shown: "1 entry", Selectable: true, Large: true,
				},
			} //exhaustruct:ignore // the selection reads only paths, names, values, size, and state
			ui := selectingManagedConfigUI("c", "a")
			ui.InputFn = func(string, string) (string, error) { return "2", nil }
			test.configure(ui)

			selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

			require.NoError(t, err)
			require.True(t, accepted)
			require.Equal(t, []transfer.PartSelection{{Paths: [][]string{{"model"}}}}, selection.Parts)
		})
	}
}

func TestManagedConfigSelectionEndsOnALargeValueConfirmationError(t *testing.T) {
	settings := []transfer.ImportSetting{
		{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		{
			Name: "permissions.deny", Paths: [][]string{{"permissions", "deny"}},
			Value: "[\n  \"Read(x)\"\n]", Shown: "1 entry", Selectable: true, Large: true,
		},
	} //exhaustruct:ignore // the selection reads only paths, names, values, size, and state
	errorConfirm := errors.New("confirm failed")
	ui := selectingManagedConfigUI("c", "a")
	ui.InputFn = func(string, string) (string, error) { return "2", nil }
	ui.ConfirmErr = errorConfirm

	selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.ErrorIs(t, err, errorConfirm)
	require.False(t, accepted)
	require.Nil(t, selection)
}

func TestManagedConfigSelectionRendersTheFallbackNameOfAnUnnamedLargeValue(t *testing.T) {
	settings := []transfer.ImportSetting{
		{
			Name: "permissions.deny", Paths: [][]string{{"permissions", "deny"}},
			Value: "[\n  \"Read(x)\"\n]", Selectable: true, Large: true,
		},
	} //exhaustruct:ignore // the selection reads only paths, names, values, and state
	ui := selectingManagedConfigUI("a")

	_, _, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.Len(t, ui.calls, 1)
	require.Contains(t, ui.calls[0].prompt, "permissions.deny: large value")
	require.NotContains(t, ui.calls[0].prompt, "Read(x)")
}

func TestManagedConfigSelectionDoesNotReconfirmAnAlreadySelectedLargeValueOnAnEmptySwitch(t *testing.T) {
	settings := []transfer.ImportSetting{
		{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		{
			Name: "permissions.deny", Paths: [][]string{{"permissions", "deny"}},
			Value: "[\n  \"Read(x)\"\n]", Shown: "1 entry", Selectable: true, Large: true,
		},
	} //exhaustruct:ignore // the selection reads only paths, names, values, size, and state
	ui := selectingManagedConfigUI("c", "c", "a")
	inputs := []string{"2", ""}
	ui.InputFn = func(string, string) (string, error) {
		next := inputs[0]
		inputs = inputs[1:]
		return next, nil
	}
	ui.ConfirmResult = true

	selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.True(t, accepted)
	require.Equal(t, []transfer.PartSelection{
		{Paths: [][]string{{"model"}}},
		{Paths: [][]string{{"permissions", "deny"}}},
	}, selection.Parts)
	require.Len(t, ui.ConfirmCalls, 1)
	require.Len(t, ui.calls, 3)
	require.NotContains(t, ui.calls[1].prompt, "Nothing was switched")
}

func TestSwitchManagedConfigSelectionReportsSwitchedAndConfirmationErrors(t *testing.T) {
	setting := transfer.ImportSetting{
		Name:       "big",
		Value:      "whole",
		Selectable: true,
		Large:      true,
	} //exhaustruct:ignore // only name, value, and size matter
	t.Run("switched on", func(t *testing.T) {
		ui := selectingManagedConfigUI()
		ui.ConfirmResult = true
		list := transfer.NewSelectionList(
			[]transfer.SelectionState{transfer.SelectionLeave}, []int{0})

		switched, err := switchManagedConfigSelection(ui, []transfer.ImportSetting{setting}, list, "1")

		require.NoError(t, err)
		require.True(t, switched)
		require.Equal(t, transfer.SelectionTake, list.State(0))
	})
	t.Run("confirmation error", func(t *testing.T) {
		confirmErr := errors.New("confirm failed")
		ui := selectingManagedConfigUI()
		ui.ConfirmErr = confirmErr
		list := transfer.NewSelectionList(
			[]transfer.SelectionState{transfer.SelectionLeave}, []int{0})

		switched, err := switchManagedConfigSelection(ui, []transfer.ImportSetting{setting}, list, "1")

		require.ErrorIs(t, err, confirmErr)
		require.False(t, switched)
	})
}

func TestConfirmLargeValueReturnsFalseOnAConfirmationError(t *testing.T) {
	confirmErr := errors.New("confirm failed")
	ui := selectingManagedConfigUI()
	ui.ConfirmErr = confirmErr

	confirmed, err := confirmLargeValue(ui, transfer.ImportSetting{
		Name: "big", Value: "whole",
	}) //exhaustruct:ignore // only name and value matter

	require.ErrorIs(t, err, confirmErr)
	require.False(t, confirmed)
}

func TestManagedConfigSelectionDoesNotConfirmSwitchingALargeValueOff(t *testing.T) {
	settings := []transfer.ImportSetting{
		{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		{
			Name: "permissions.deny", Paths: [][]string{{"permissions", "deny"}},
			Value: "[\n  \"Read(x)\"\n]", Shown: "1 entry", Selectable: true, Large: true,
		},
	} //exhaustruct:ignore // the selection reads only paths, names, values, size, and state
	ui := selectingManagedConfigUI("c", "c", "a")
	numbers := 0
	ui.InputFn = func(string, string) (string, error) {
		numbers++
		return "2", nil
	}
	ui.ConfirmResult = true

	selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.True(t, accepted)
	require.Equal(t, []transfer.PartSelection{{Paths: [][]string{{"model"}}}}, selection.Parts)
	require.Equal(t, 2, numbers)
	require.Len(t, ui.ConfirmCalls, 1)
}

func TestManagedConfigSaveAllOpensTheSelectionForALargeValueWithoutConfirmingIt(t *testing.T) {
	settings := []transfer.ImportSetting{
		{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		{
			Name: "permissions.deny", Paths: [][]string{{"permissions", "deny"}},
			Value: "[\n  \"Read(x)\"\n]", Shown: "1 entry", Selectable: true, Large: true,
		},
	} //exhaustruct:ignore // the selection reads only paths, names, values, size, and state
	ui := selectingManagedConfigUI("a")

	selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), true)

	require.NoError(t, err)
	require.True(t, accepted)
	require.Equal(t, []transfer.PartSelection{{Paths: [][]string{{"model"}}}}, selection.Parts)
	require.Len(t, ui.calls, 1)
	require.Contains(t, ui.calls[0].prompt, "permissions.deny: 1 entry")
	require.Empty(t, ui.ConfirmCalls)
}

func TestManagedConfigSelectionCountsALargeValueByItsSizeNotItsWholeValue(t *testing.T) {
	settings := []transfer.ImportSetting{
		{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		{
			Name: "permissions.deny", Paths: [][]string{{"permissions", "deny"}},
			Value: strings.Repeat("x", transfer.SelectionMaxBytes*2), Shown: "2 entries",
			Selectable: true, Large: true,
		},
	} //exhaustruct:ignore // the selection reads only paths, names, values, size, and state
	ui := selectingManagedConfigUI("a")

	selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.True(t, accepted)
	require.Equal(t, []transfer.PartSelection{{Paths: [][]string{{"model"}}}}, selection.Parts)
	require.Len(t, ui.calls, 1)
	require.Contains(t, ui.calls[0].prompt, "permissions.deny: 2 entries")
}

func TestManagedConfigSelectionSkipsFindingsWithoutSelectableLines(t *testing.T) {
	ui := selectingManagedConfigUI()
	for name, finding := range map[string]analyser.Finding{
		"no managed write": {
			Writes: []analyser.Write{{Scope: analyser.ScopePerSlugUser, Text: "a note"}},
		}, //exhaustruct:ignore // only the writes matter
		"no selection lines": managedConfigSelectionFinding(nil),
		"no selectable line": managedConfigSelectionFinding([]transfer.ImportSetting{
			{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: false},
		}), //exhaustruct:ignore // the selection reads only the line fields
	} {
		t.Run(name, func(t *testing.T) {
			selection, accepted, err := chooseManagedConfigParts(ui, finding, false)

			require.NoError(t, err)
			require.False(t, accepted)
			require.Nil(t, selection)
			require.Empty(t, ui.calls)
		})
	}
}

func TestManagedConfigSelectionAcceptWithNothingSelectedSavesNothing(t *testing.T) {
	settings := []transfer.ImportSetting{
		{Name: "plugins", Paths: [][]string{{"plugins"}}, Value: `["p"]`, Selectable: true, Asked: true},
	} //exhaustruct:ignore // the selection reads only the line fields
	ui := selectingManagedConfigUI("a")

	selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.False(t, accepted)
	require.Nil(t, selection)
	require.Len(t, ui.calls, 1)
}

func TestManagedConfigSelectionShowsInvalidSwitchNotesAgain(t *testing.T) {
	settings := []transfer.ImportSetting{
		{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		{Name: "plugins", Paths: [][]string{{"plugins"}}, Value: `["p"]`, Selectable: true, Asked: true},
	} //exhaustruct:ignore // the selection reads only the line fields
	ui := selectingManagedConfigUI("c", "a")
	ui.InputFn = func(string, string) (string, error) { return "99", nil }

	selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.True(t, accepted)
	require.NotNil(t, selection)
	require.Len(t, ui.calls, 2)
	require.Contains(t, ui.calls[1].prompt, "Nothing was switched: enter numbers from 1 to 2")
}

func TestManagedConfigSelectionDoesNotLetANoteBreakTheLimit(t *testing.T) {
	settings := []transfer.ImportSetting{
		// The line alone fits the limit; the invalid-switch note pushes the
		// prompt past it, which must not stop the selection being shown again.
		{Name: "model", Paths: [][]string{{"model"}}, Value: strings.Repeat("x", 16200), Selectable: true},
	} //exhaustruct:ignore // the selection reads only the line fields
	ui := selectingManagedConfigUI("c", "c", "a")
	ui.InputFn = func(string, string) (string, error) { return "99", nil }

	selection, accepted, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.True(t, accepted)
	require.NotNil(t, selection)
	require.Len(t, ui.calls, 3)
	require.Equal(t, 1, strings.Count(ui.calls[2].prompt, "Nothing was switched"))
}

func TestManagedConfigSelectionSkipsWritesWithoutSelectionLines(t *testing.T) {
	empty := &analyser.ManagedConfigWrite{Name: "empty.jsonc"} //exhaustruct:ignore // only the name matters
	one := &analyser.ManagedConfigWrite{
		Name: "one.jsonc",
		SelectionSettings: []transfer.ImportSetting{
			{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		},
	} //exhaustruct:ignore // only the selection lines matter
	noManaged := analyser.Finding{Writes: []analyser.Write{
		{Scope: analyser.ScopePerSlugUser, Text: "a note"},
	}} //exhaustruct:ignore // only the writes matter

	require.Nil(t, managedConfigSelection(noManaged))
	require.Nil(t, managedConfigSelection(managedConfigSelectionFinding(nil)))
	require.Equal(t, one, managedConfigSelection(analyser.Finding{Writes: []analyser.Write{
		{Scope: analyser.ScopePerSlugUser, Text: "a note"},
		{Scope: analyser.ScopePerSlugUser, Action: empty},
		{Scope: analyser.ScopePerSlugUser, Action: one},
	}}))
}

func TestNewManagedConfigSelectionSkipsUnselectableLinesAndStartsAskedLinesOut(t *testing.T) {
	settings := []transfer.ImportSetting{
		{Name: "hidden", Paths: [][]string{{"hidden"}}, Selectable: false},
		{Name: "asked", Paths: [][]string{{"asked"}}, Selectable: true, Asked: true},
		{Name: "taken", Paths: [][]string{{"taken"}}, Selectable: true},
	} //exhaustruct:ignore // the selection reads only the selectability and asked state

	selection := newManagedConfigSelection(settings)

	require.Equal(t, []int{1, 2}, selection.Numbered())
	require.Equal(t, transfer.SelectionTake, selection.State(2))
	require.Equal(t, transfer.SelectionLeave, selection.State(1))
}

func TestSaveSecretHostsFiltersEmptyAndDuplicateHosts(t *testing.T) {
	hosts := saveSecretHosts([]transfer.HeaderSecret{
		{Path: []string{"a"}, Host: ""},
		{Path: []string{"b"}, Host: "a.example.com"},
		{Path: []string{"c"}, Host: "a.example.com"},
		{Path: []string{"d"}, Host: "b.example.com"},
	})

	require.Equal(t, []string{"a.example.com", "b.example.com"}, hosts)
}

func TestManagedConfigSelectionOmitsEmptySecretHosts(t *testing.T) {
	settings := []transfer.ImportSetting{
		{
			Name: "provider.p", Paths: [][]string{{"provider", "p"}}, Value: `"x"`, Selectable: true,
			Secrets: []transfer.HeaderSecret{{Path: []string{"provider", "p"}, Host: ""}},
		},
	} //exhaustruct:ignore // only the secret host matters
	ui := selectingManagedConfigUI("a")

	_, _, err := chooseManagedConfigParts(ui, managedConfigSelectionFinding(settings), false)

	require.NoError(t, err)
	require.Len(t, ui.calls, 1)
	require.NotContains(t, ui.calls[0].prompt, "stored as a secret")
}

// chooseManagedConfigParts is the selection without a dependency check.
func chooseManagedConfigParts(
	ui termio.Prompter, finding analyser.Finding, acceptAll bool,
) (*transfer.WriteBackSelection, bool, error) {
	return chooseManagedConfigPartsChecked(ui, finding, acceptAll, nil)
}

func TestRenderManagedConfigValuesSkipsLargeValuesAndShowsUnreviewedOnes(t *testing.T) {
	settings := []transfer.ImportSetting{
		{Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true},
		{
			Name: "permissions.deny", Paths: [][]string{{"permissions", "deny"}},
			Value: "whole large value", Shown: "1 entry", Selectable: true, Large: true,
		},
		{
			Name: "fooPolicy", Paths: [][]string{{"fooPolicy"}}, Value: `{"a": 1}`,
			Shown: "a table with 1 entry", Selectable: true, Asked: true, Unreviewed: true,
		},
	} //exhaustruct:ignore // only names, values, size, and state matter
	selection := newManagedConfigSelection(settings)

	rendered := renderManagedConfigValues(settings, selection)

	if diff := cmp.Diff("Values:\n    1  model = \"opus\"\n    3  fooPolicy = {\"a\": 1}", rendered); diff != "" {
		t.Errorf("rendered values (-want +got):\n%s", diff)
	}
}
