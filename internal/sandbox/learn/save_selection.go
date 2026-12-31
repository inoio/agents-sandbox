package learn

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
)

const (
	saveSelectionAccept     = "a"
	saveSelectionChange     = "c"
	saveSelectionShowValues = "v"
	saveSelectionNothing    = "n"
)

// managedConfigChoiceCheck validates an accepted selection before it is saved.
// A dependency leaves its dependent parts out and shows the selection again.
type managedConfigChoiceCheck func(*transfer.WriteBackSelection) (*managedConfigDependency, error)

// managedConfigDependency explains why parts of an accepted selection cannot be
// saved without another part.
type managedConfigDependency struct {
	note     string
	leaveOut []int
}

// chooseManagedConfigPartsChecked asks which strict write-back parts to save.
// Save all bypasses this question only when every selectable part is preselected.
func chooseManagedConfigPartsChecked(
	ui termio.Prompter, finding analyser.Finding, acceptAll bool, check managedConfigChoiceCheck,
) (*transfer.WriteBackSelection, bool, error) {
	managed := managedConfigSelection(finding)
	if managed == nil {
		return nil, false, nil
	}
	settings := managed.SelectionSettings
	needsChoice := slices.ContainsFunc(settings, settingNeedsChoice)
	if acceptAll && !needsChoice {
		return nil, true, nil
	}

	selection := newManagedConfigSelection(settings)
	if len(selection.Numbered()) == 0 {
		return nil, false, nil
	}

	var notes []string
	for {
		answer, err := askManagedConfigSelection(ui, managed, settings, selection, notes, check)
		if err != nil {
			return nil, false, err
		}
		if answer.done {
			return answer.selection, answer.accepted, nil
		}
		notes = answer.notes
	}
}

type managedConfigSelectionAnswer struct {
	selection *transfer.WriteBackSelection
	accepted  bool
	done      bool
	notes     []string
}

func settingNeedsChoice(setting transfer.ImportSetting) bool {
	return setting.Asked || setting.Large
}

func newManagedConfigSelection(settings []transfer.ImportSetting) *transfer.SelectionList {
	states := make([]transfer.SelectionState, len(settings))
	var numbered []int
	for index, setting := range settings {
		states[index] = transfer.SelectionLeave
		if !setting.Selectable {
			continue
		}
		numbered = append(numbered, index)
		if !settingNeedsChoice(setting) {
			states[index] = transfer.SelectionTake
		}
	}
	return transfer.NewSelectionList(states, numbered)
}

func askManagedConfigSelection(
	ui termio.Prompter,
	managed *analyser.ManagedConfigWrite,
	settings []transfer.ImportSetting,
	selection *transfer.SelectionList,
	notes []string,
	check managedConfigChoiceCheck,
) (managedConfigSelectionAnswer, error) {
	// The limit is on the selection itself, not on the transient notes, as the
	// import dialog does: a note must not push a fitting selection past it.
	listed := renderManagedConfigSelection(managed, settings, selection, nil)
	if transfer.SelectionTextTooLong(listed) {
		return managedConfigSelectionAnswer{}, fmt.Errorf(
			"managed config selection is too large to show safely; nothing was saved",
		)
	}
	prompt := renderManagedConfigSelection(managed, settings, selection, notes)
	ui.DiscardTypeAhead()
	answer, err := ui.Select(prompt, managedConfigSelectionChoices(), saveSelectionAccept)
	if err != nil {
		return managedConfigSelectionAnswer{}, fmt.Errorf("ask which managed config settings to save: %w", err)
	}
	switch answer {
	case saveSelectionAccept:
		return acceptManagedConfigSelection(settings, selection, check, notes)
	case saveSelectionShowValues:
		ui.DiscardTypeAhead()
		return managedConfigSelectionAnswer{
			selection: nil, accepted: false, done: false,
			notes: []string{renderManagedConfigValues(settings, selection)},
		}, nil
	case saveSelectionChange:
		ui.DiscardTypeAhead()
		numbers, err := ui.Input("Numbers to switch, such as `1 5-7`", "")
		if err != nil {
			return managedConfigSelectionAnswer{},
				fmt.Errorf("read which managed config settings to switch: %w", err)
		}
		switched, err := switchManagedConfigSelection(ui, settings, selection, numbers)
		if err != nil {
			return managedConfigSelectionAnswer{}, err
		}
		if !switched {
			note := fmt.Sprintf(
				"Nothing was switched: enter numbers from 1 to %d, such as `1 5-7`.",
				len(selection.Numbered()),
			)
			// Repeated invalid input must not grow the prompt.
			if !slices.Contains(notes, note) {
				notes = append(notes, note)
			}
			return managedConfigSelectionAnswer{
				selection: nil, accepted: false, done: false, notes: notes,
			}, nil
		}
		return managedConfigSelectionAnswer{}, nil
	default:
		return managedConfigSelectionAnswer{
			selection: nil, accepted: false, done: true, notes: nil,
		}, nil
	}
}

func switchManagedConfigSelection(
	ui termio.Prompter, settings []transfer.ImportSetting, selection *transfer.SelectionList, numbers string,
) (bool, error) {
	numbered := selection.Numbered()
	before := make(map[int]transfer.SelectionState, len(numbered))
	for _, index := range numbered {
		before[index] = selection.State(index)
	}
	if !selection.Switch(numbers) {
		return false, nil
	}
	for _, index := range numbered {
		if before[index] == transfer.SelectionTake || selection.State(index) != transfer.SelectionTake ||
			!settings[index].Large {
			continue
		}
		confirmed, err := confirmLargeValue(ui, settings[index])
		if err != nil {
			return false, err
		}
		if !confirmed {
			selection.LeaveOut(index)
		}
	}
	return true, nil
}

func confirmLargeValue(ui termio.Prompter, setting transfer.ImportSetting) (bool, error) {
	if !ui.IsInteractive() {
		return false, nil
	}
	ui.DiscardTypeAhead()
	prompt := fmt.Sprintf(
		"Save `%s` with its whole value?\n%s",
		settingDisplayName(setting),
		setting.Value,
	)
	confirmed, err := ui.Confirm(prompt, false)
	if errors.Is(err, io.EOF) || errors.Is(err, termio.ErrConfirmationRequired) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("ask whether to save the large value of %s: %w", settingDisplayName(setting), err)
	}
	return confirmed, nil
}

func acceptManagedConfigSelection(
	settings []transfer.ImportSetting,
	selection *transfer.SelectionList,
	check managedConfigChoiceCheck,
	notes []string,
) (managedConfigSelectionAnswer, error) {
	selected := selection.Selected()
	if len(selected) == 0 {
		return managedConfigSelectionAnswer{
			selection: nil, accepted: false, done: true, notes: nil,
		}, nil
	}
	chosen := writeBackSelection(settings, selected)
	if check != nil {
		dependency, err := check(chosen)
		if err != nil {
			return managedConfigSelectionAnswer{}, err
		}
		if dependency != nil {
			notes = append(notes, dependency.note)
			for _, index := range dependency.leaveOut {
				selection.LeaveOut(index)
			}
			return managedConfigSelectionAnswer{
				selection: nil, accepted: false, done: false, notes: notes,
			}, nil
		}
	}
	return managedConfigSelectionAnswer{
		selection: chosen, accepted: true, done: true, notes: nil,
	}, nil
}

func managedConfigSelection(finding analyser.Finding) *analyser.ManagedConfigWrite {
	for _, write := range finding.Writes {
		if managed := write.ManagedConfig(); managed != nil && len(managed.SelectionSettings) > 0 {
			return managed
		}
	}
	return nil
}

func managedConfigSelectionChoices() []termio.Choice {
	return []termio.Choice{
		{Key: saveSelectionAccept, Label: "Accept", Description: "save the selected settings"},
		{Key: saveSelectionChange, Label: "Change", Description: "enter the numbers to switch"},
		{
			Key:         saveSelectionShowValues,
			Label:       "Show values",
			Description: "unreviewed ones may contain a password or token",
		},
		{Key: saveSelectionNothing, Label: "Save nothing", Description: "leave the managed config unchanged"},
	}
}

func renderManagedConfigSelection(
	managed *analyser.ManagedConfigWrite,
	settings []transfer.ImportSetting,
	selection *transfer.SelectionList,
	notes []string,
) string {
	lines := []string{
		fmt.Sprintf("Save the session's changes to `%s`?", termio.EscapeControl(managed.Name)),
		"The per-slug config applies to every clone of this repository.",
	}
	lines = append(lines, notes...)
	var save, leave []string
	for position, index := range selection.Numbered() {
		line := renderManagedConfigSettingLine(settings[index], position+1)
		if selection.State(index) == transfer.SelectionTake {
			save = append(save, line)
		} else {
			leave = append(leave, line)
		}
	}
	appendGroup := func(title string, rows []string) {
		if len(rows) == 0 {
			return
		}
		lines = append(lines, "", title)
		lines = append(lines, rows...)
	}
	appendGroup("Save:", save)
	appendGroup("Leave out:", leave)
	return strings.Join(lines, "\n") + "\n"
}

// renderManagedConfigValues lists the whole redacted values on request, as the
// import summary does; a large line shows its value when switched on instead.
func renderManagedConfigValues(settings []transfer.ImportSetting, selection *transfer.SelectionList) string {
	lines := []string{"Values:"}
	for position, index := range selection.Numbered() {
		setting := settings[index]
		if setting.Large {
			continue
		}
		value := termio.EscapeControl(strings.ReplaceAll(setting.Value, "\n", "; "))
		lines = append(lines, fmt.Sprintf("  %3d  %s = %s", position+1,
			termio.EscapeControl(setting.Name), value))
	}
	return strings.Join(lines, "\n")
}

func renderManagedConfigSettingLine(setting transfer.ImportSetting, number int) string {
	shown := setting.Value
	if setting.Large || setting.Unreviewed {
		shown = setting.Shown
		if shown == "" {
			shown = "large value"
		}
	}
	line := fmt.Sprintf("  %3d  %s: %s", number,
		termio.EscapeControl(setting.Name), termio.EscapeControl(shown))
	if hosts := saveSecretHosts(setting.Secrets); len(hosts) > 0 {
		line += "  stored as a secret for " + strings.Join(hosts, ", ")
	}
	if setting.Asked {
		consent := termio.EscapeControl(setting.ConsentDescription)
		if consent == "" {
			consent = "needs your choice"
		}
		line += "  " + consent
	}
	if setting.Warning != "" {
		line += "  " + termio.EscapeControl(setting.Warning)
	}
	return line
}

func saveSecretHosts(secrets []transfer.HeaderSecret) []string {
	var hosts []string
	for _, secret := range secrets {
		if secret.Host != "" && !slices.Contains(hosts, secret.Host) {
			hosts = append(hosts, termio.EscapeControl(secret.Host))
		}
	}
	return hosts
}

func writeBackSelection(settings []transfer.ImportSetting, selected []int) *transfer.WriteBackSelection {
	parts := make([]transfer.PartSelection, 0, len(selected))
	for _, index := range selected {
		paths := make([][]string, len(settings[index].Paths))
		for pathIndex, path := range settings[index].Paths {
			paths[pathIndex] = slices.Clone(path)
		}
		parts = append(parts, transfer.PartSelection{Paths: paths})
	}
	return &transfer.WriteBackSelection{Parts: parts}
}
