package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// The answers to the import summary and to the question about one setting.
const (
	summaryAccept     = "a"
	summaryChange     = "c"
	summaryShowValues = "v"
	summaryNothing    = "n"
	settingTake       = "t"
	settingLeave      = "l"
)

const (
	// maxAskedOneByOne is the most undecided settings asked about without first
	// offering to leave all of them out.
	maxAskedOneByOne = 5
	// maxNameWidth and maxValueWidth bound the padding of the summary's columns.
	maxNameWidth  = 30
	maxValueWidth = 40
)

// programWarning stands below a summary that lists a setting running a program.
const (
	programWarning = "A setting that runs a program runs in the sandbox without asking you, with access to " +
		"/workspace and to the secrets the sandbox can use."
	importedCommandEnvironmentHint = "Imported commands see only the sandbox's environment; variables from your host " +
		"are not copied. Define the ones they need in the launcher's env or secret files."
)

// settingState names the import-specific states in the shared selection list.
type settingState = transfer.SelectionState

const (
	stateTake      = transfer.SelectionTake
	stateLeave     = transfer.SelectionLeave
	stateUndecided = transfer.SelectionUndecided
)

// importSummary is the state of one import summary dialog.
type importSummary struct {
	// advised is each setting's last recommendation.
	advised map[int]transfer.ImportAdvice
	offer   firstrun.SummaryOffer
	review  transfer.ImportReview
	// selection owns the numbered settings, their order, and their changing
	// state.
	selection *transfer.SelectionList
	// fixed are the indexes of the settings left out in any case.
	fixed []int
	// notes are shown once above the next summary.
	notes []string
}

// importSummaryUI is what the dialog needs: questions, and lines that repeat
// what the user chose.
type importSummaryUI interface {
	termio.Prompter
	Warnf(format string, args ...any)
}

// chooseImportSettings shows the import summary and returns what the user
// chose. A question that fails imports nothing.
func chooseImportSettings(ui importSummaryUI, offer firstrun.SummaryOffer) firstrun.SummaryAnswer {
	//exhaustruct:ignore // the zero answer imports everything recommended
	nothing := firstrun.SummaryAnswer{ImportNothing: true}
	summary := newImportSummary(offer)
	for {
		summary.settle()
		// The limit is on the summary itself, not on values shown on request.
		listed := summary.render(nil)
		if tooLongToRead(listed) {
			//exhaustruct:ignore // nothing is chosen
			return firstrun.SummaryAnswer{Refusal: fmt.Sprintf(
				"Did not copy the transfer unit: the settings of %s are too many to show in one summary.",
				summary.files())}
		}
		text := summary.render(summary.notes)
		summary.notes = nil
		answer, err := ui.Select(text, summary.choices(), summaryAccept)
		if err != nil {
			return nothing
		}
		switch answer {
		case summaryAccept:
			if err := summary.askUndecided(ui); err != nil {
				return nothing
			}
			if !summary.settle() {
				summary.repeatChoices(ui)
				//exhaustruct:ignore // the settings left out are the answer
				return firstrun.SummaryAnswer{LeftOut: summary.leftOut()}
			}
		case summaryChange:
			ui.DiscardTypeAhead()
			numbers, err := ui.Input("Numbers to switch, such as `1 5-7`", "")
			if err != nil {
				return nothing
			}
			summary.switchSettings(numbers)
		case summaryShowValues:
			summary.notes = append(summary.notes, summary.values()...)
		default:
			return nothing
		}
	}
}

func tooLongToRead(listed string) bool {
	return transfer.SelectionTextTooLong(listed)
}

func newImportSummary(offer firstrun.SummaryOffer) *importSummary {
	summary := &importSummary{
		offer: offer, review: offer.Review(nil), advised: map[int]transfer.ImportAdvice{},
		selection: nil, fixed: nil, notes: nil,
	}
	// The numbers follow the order in which the first summary lists the settings.
	var taken, byName, left, undecided []int
	states := make([]settingState, len(summary.review.Settings))
	for index, setting := range summary.review.Settings {
		switch {
		case offer.Hidden[index]:
		case setting.Refusal != nil || len(setting.Missing) > 0:
			summary.fixed = append(summary.fixed, index)
		default:
			state := initialState(setting.Advice)
			states[index] = state
			summary.advised[index] = setting.Advice
			switch {
			case state == stateLeave:
				left = append(left, index)
			case state == stateUndecided:
				undecided = append(undecided, index)
			case collapses(setting):
				byName = append(byName, index)
			default:
				taken = append(taken, index)
			}
		}
	}
	summary.selection = transfer.NewSelectionList(states, slices.Concat(taken, byName, left, undecided))
	return summary
}

func initialState(advice transfer.ImportAdvice) settingState {
	switch advice {
	case transfer.AdviseTakeOver:
		// gomutants:disable-next-line RETURN_ZERO reason="stateTake is the zero settingState"
		return stateTake
	case transfer.AdviseLeaveOut:
		return stateLeave
	case transfer.AdviseNothing:
	}
	return stateUndecided
}

// collapses reports whether a setting taken over shows as its name alone.
func collapses(setting transfer.ImportSetting) bool {
	return setting.Effect == transfer.EffectHarmless && setting.Reason == "" &&
		len(setting.Secrets) == 0 && len(setting.Consent) == 0
}

// leftOut are the settings the current choice removes. An undecided setting
// still counts as taken over.
func (s *importSummary) leftOut() []int {
	leftOut := slices.Clone(s.fixed)
	for _, index := range s.selection.Numbered() {
		if s.selection.State(index) == stateLeave {
			leftOut = append(leftOut, index)
		}
	}
	// The import names the settings it left out in the order of the file.
	slices.Sort(leftOut)
	return leftOut
}

// settle judges the settings against the current choice: one the user has not
// chosen follows a changed recommendation, and one that cannot stay without what
// is left out is left out with a note. It reports whether either happened or
// nothing can be imported as chosen.
func (s *importSummary) settle() bool {
	changed := false
	for again := true; again; {
		again = false
		s.review = s.offer.Review(s.leftOut())
		for _, index := range s.selection.Numbered() {
			setting := s.review.Settings[index]
			if setting.Advice != s.advised[index] {
				s.advised[index] = setting.Advice
				if s.selection.Settle(index, initialState(setting.Advice)) {
					changed, again = true, true
				}
			}
			if s.selection.State(index) == stateLeave || setting.Invalid == nil {
				continue
			}
			s.selection.LeaveOut(index)
			s.notes = append(s.notes, s.dependsNote(setting))
			changed, again = true, true
		}
	}
	for _, refusal := range s.review.Refusals {
		s.notes = append(s.notes, "As chosen, nothing can be imported: "+refusal.Refusal.Explanation()+
			". Change the choice or import nothing.")
		changed = true
	}
	return changed
}

func (s *importSummary) dependsNote(setting transfer.ImportSetting) string {
	if len(setting.Needs) == 0 {
		return fmt.Sprintf("`%s` is left out too: %s.", setting.Name, setting.Invalid.Explanation())
	}
	names := make([]string, 0, len(setting.Needs))
	for _, index := range setting.Needs {
		names = append(names, "`"+s.review.Settings[index].Name+"`")
	}
	return fmt.Sprintf("`%s` cannot stay without %s, so it is left out too.",
		setting.Name, strings.Join(names, " and "))
}

func (s *importSummary) files() string {
	names := make([]string, 0, len(s.offer.HostPaths))
	for _, path := range s.offer.HostPaths {
		names = append(names, "`"+termio.EscapeControl(path)+"`")
	}
	return strings.Join(names, " and ")
}

// summaryRow is one line of the summary; number is empty for a setting that
// cannot be switched.
type summaryRow struct {
	number, name, value, reason string
}

// render is the summary as it is asked: the notes, and the settings grouped by
// where they stand.
func (s *importSummary) render(notes []string) string {
	var take, leave, decide []summaryRow
	var harmless []string
	unreviewed := false
	for position, index := range s.selection.Numbered() {
		setting := s.review.Settings[index]
		row := summaryRow{
			number: strconv.Itoa(position + 1),
			name:   setting.Name,
			value:  s.value(setting),
			reason: s.reason(index, s.selection.State(index)),
		}
		unreviewed = unreviewed || len(setting.Consent) > 0
		switch s.selection.State(index) {
		case stateTake:
			if collapses(setting) {
				harmless = append(harmless, row.number+" "+row.name)
			} else {
				take = append(take, row)
			}
		case stateLeave:
			leave = append(leave, row)
		case stateUndecided:
			decide = append(decide, row)
		}
	}
	for _, index := range s.fixed {
		setting := s.review.Settings[index]
		leave = append(leave, summaryRow{
			number: "", name: setting.Name, value: s.value(setting), reason: fixedReason(setting),
		})
	}
	names, values := columnWidths(slices.Concat(take, leave, decide))
	lines := append([]string{fmt.Sprintf("Import %s into the sandbox?", s.files())}, notes...)
	group := func(title string, rows []summaryRow, extra ...string) {
		if len(rows) == 0 && len(extra) == 0 {
			return
		}
		lines = append(lines, "", title)
		for _, row := range rows {
			line := fmt.Sprintf("  %3s  %-*s  %-*s  %s", row.number, names, row.name, values, row.value, row.reason)
			lines = append(lines, strings.TrimRight(line, " "))
		}
		lines = append(lines, extra...)
	}
	if len(harmless) > 0 {
		group("Take over:", take, "       harmless: "+strings.Join(harmless, ", "))
	} else {
		group("Take over:", take)
	}
	group("Leave out:", leave)
	group("You decide:", decide)
	if unreviewed {
		lines = append(lines, "", "Taking over a setting that is `not reviewed` also saves its name to "+
			"learn.safe-key-patterns for this repository.")
	}
	lines = append(lines, s.providerNameNotes()...)
	lines = append(lines, s.programNotes()...)
	return strings.Join(lines, "\n") + "\n"
}

func (s *importSummary) providerNameNotes() []string {
	var notes []string
	for _, provider := range s.review.PlainTextProviders {
		notes = append(notes, "", transfer.ProviderNameNote(provider))
	}
	return notes
}

func (s *importSummary) programNotes() []string {
	var notes []string
	hasProgram, takesOverProgram := false, false
	for _, index := range s.selection.Numbered() {
		if s.review.Settings[index].Effect != transfer.EffectRunsProgram {
			continue
		}
		hasProgram = true
		if s.selection.State(index) == stateTake {
			takesOverProgram = true
		}
	}
	for index, setting := range s.review.Settings {
		if s.offer.Hidden[index] && setting.Effect == transfer.EffectRunsProgram {
			takesOverProgram = true
		}
	}
	if hasProgram {
		notes = append(notes, "", programWarning)
	}
	if takesOverProgram {
		notes = append(notes, "", importedCommandEnvironmentHint)
	}
	return notes
}

func columnWidths(rows []summaryRow) (int, int) {
	var names, values int
	for _, row := range rows {
		names = max(names, min(len(row.name), maxNameWidth))
		values = max(values, min(len(row.value), maxValueWidth))
	}
	return names, values
}

// value is the value column: the secrets the setting stores, what may be shown
// of the rest, and where it stands in the file.
func (s *importSummary) value(setting transfer.ImportSetting) string {
	var parts []string
	var hosts []string
	for _, secret := range setting.Secrets {
		if !slices.Contains(hosts, secret.Host) {
			hosts = append(hosts, secret.Host)
		}
	}
	if len(hosts) > 0 {
		parts = append(parts, "stored as a secret for "+strings.Join(hosts, ", "))
	}
	if setting.Shown != "" {
		parts = append(parts, setting.Shown)
	}
	if setting.Line > 0 && (len(parts) == 0 || len(setting.Consent) > 0) {
		parts = append(parts, "line "+strconv.Itoa(setting.Line))
	}
	if len(s.offer.HostPaths) > 1 {
		parts = append(parts, "in "+filepath.Base(setting.File))
	}
	return strings.Join(parts, ", ")
}

// reason says what the setting does, what leaving it out changes, and what
// applies without it.
func (s *importSummary) reason(index int, state settingState) string {
	setting := s.review.Settings[index]
	var parts []string
	reason := setting.Reason
	if len(setting.Consent) > 0 {
		reason = strings.TrimPrefix(reason+", not reviewed", ", ")
	}
	if reason != "" {
		parts = append(parts, reason)
	}
	parts = append(parts, s.offer.Programs[index].Notes...)
	if state == stateLeave {
		if setting.LeftOutWarning != "" {
			parts = append(parts, setting.LeftOutWarning)
		}
		for _, index := range setting.MentionedBy {
			parts = append(parts, "`"+s.review.Settings[index].Name+"` mentions it and keeps the mention")
		}
	}
	if setting.Default != "" {
		parts = append(parts, "without it: "+setting.Default)
	}
	return strings.Join(parts, "; ")
}

// fixedReason says why a setting is left out whatever the user chooses, and
// what applies without it.
func fixedReason(setting transfer.ImportSetting) string {
	var reason string
	if setting.Refusal != nil {
		reason = "cannot be taken over: " + setting.Refusal.Explanation()
	} else {
		reason = "cannot be taken over: needs the secret " + setting.Missing[0].EnvVar + ", which is not declared"
	}
	if slices.Equal(setting.Paths[0], []string{"formatter"}) {
		reason += "; your formatters do not run in the sandbox"
	}
	if setting.Default != "" {
		reason += "; without it: " + setting.Default
	}
	return reason
}

func (s *importSummary) choices() []termio.Choice {
	accept := "as listed"
	var undecided []string
	for position, index := range s.selection.Numbered() {
		if s.selection.State(index) == stateUndecided {
			undecided = append(undecided, strconv.Itoa(position+1))
		}
	}
	if len(undecided) > 0 {
		accept += "; " + strings.Join(undecided, ", ") + " asked next"
	}
	return []termio.Choice{
		{Key: summaryAccept, Label: "Accept", Description: accept},
		{Key: summaryChange, Label: "Change", Description: "enter the numbers to switch"},
		{Key: summaryShowValues, Label: "Show values", Description: "unreviewed ones may contain a password or token"},
		{Key: summaryNothing, Label: "Import nothing", Description: "leave the config on your host"},
	}
}

// switchSettings flips the settings the numbers name, such as "1 5-7". An
// undecided setting is switched to being taken over.
func (s *importSummary) switchSettings(numbers string) {
	if !s.selection.Switch(numbers) {
		s.notes = append(s.notes, fmt.Sprintf("Nothing was switched: enter numbers from 1 to %d, such as `1 5-7`.",
			len(s.selection.Numbered())))
	}
}

// values are the whole values of the numbered settings.
func (s *importSummary) values() []string {
	lines := []string{"", "Values:"}
	for position, index := range s.selection.Numbered() {
		setting := s.review.Settings[index]
		lines = append(lines, fmt.Sprintf("  %3d  %s = %s", position+1, setting.Name,
			strings.ReplaceAll(setting.Value, "\n", "; ")))
	}
	return lines
}

// askUndecided asks about every setting nobody has decided.
func (s *importSummary) askUndecided(ui termio.Prompter) error {
	var undecided []int
	for _, index := range s.selection.Numbered() {
		if s.selection.State(index) == stateUndecided {
			undecided = append(undecided, index)
		}
	}
	if len(undecided) > maxAskedOneByOne {
		leaveAll, err := s.offerToLeaveOut(ui, undecided)
		if err != nil || leaveAll {
			return err
		}
	}
	for _, index := range undecided {
		if err := s.askSetting(ui, index); err != nil {
			return err
		}
	}
	return nil
}

func (s *importSummary) offerToLeaveOut(ui termio.Confirmer, undecided []int) (bool, error) {
	names := make([]string, 0, len(undecided))
	for _, index := range undecided {
		names = append(names, "  "+s.review.Settings[index].Name)
	}
	leaveAll, err := ui.Confirm(fmt.Sprintf("%d settings have no recommendation:\n%s\n"+
		"Leave all of them out? A restriction among them is then missing in the sandbox. "+
		"No asks about each one.", len(undecided), strings.Join(names, "\n")), false)
	if err != nil || !leaveAll {
		return false, err
	}
	for _, index := range undecided {
		s.selection.Choose(index, stateLeave)
	}
	return true, nil
}

func (s *importSummary) askSetting(ui termio.Prompter, index int) error {
	setting := s.review.Settings[index]
	// Either answer is the user's choice, and a failed question imports nothing.
	where := termio.EscapeControl(setting.File)
	if setting.Line > 0 {
		where += ", line " + strconv.Itoa(setting.Line)
	}
	warning := setting.LeftOutWarning
	if warning != "" {
		warning = "\nLeft out: " + warning + "."
	}
	if setting.Warning != "" {
		warning = "\nWarning: it " + setting.Warning + "."
	}
	question := fmt.Sprintf("`%s` (%s): agents-sandbox has not reviewed this setting.%s", setting.Name, where, warning)
	shown := ""
	for {
		answer, err := ui.Select(question+shown, []termio.Choice{
			{Key: settingTake, Label: "Take over", Description: "copy it into the sandbox"},
			{Key: settingLeave, Label: "Leave out", Description: "it stays on your host"},
			{Key: summaryShowValues, Label: "Show value", Description: "it may contain a password or token"},
		}, "")
		if err != nil {
			return err
		}
		switch answer {
		case settingTake:
			s.selection.Choose(index, stateTake)
			return nil
		case summaryShowValues:
			shown = "\n" + setting.Value
		default:
			s.selection.Choose(index, stateLeave)
			return nil
		}
	}
}

// repeatChoices names once more each choice that loosens, runs something, takes
// an unreviewed setting, or drops a restriction, before anything is written.
func (s *importSummary) repeatChoices(ui importSummaryUI) {
	for _, index := range s.selection.Numbered() {
		setting := s.review.Settings[index]
		if s.selection.State(index) == stateLeave {
			if setting.LeftOutWarning != "" {
				ui.Warnf("first-run setup: leaving out %s: %s", setting.Name, setting.LeftOutWarning)
			}
			continue
		}
		if setting.Effect == transfer.EffectLoosens || setting.Effect == transfer.EffectRunsProgram ||
			len(setting.Consent) > 0 || setting.Warning != "" {
			ui.Warnf("first-run setup: taking over %s: %s", setting.Name, s.reason(index, s.selection.State(index)))
		}
	}
}
