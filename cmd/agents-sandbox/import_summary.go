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

// collisionReason is why a setting declined as plain text is left out.
const collisionReason = "its value is also a credential"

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
	// extraLeftOut are unnumbered settings left out after a declined plain-text
	// collision.
	extraLeftOut []int
	// approvals are the exact occurrences the user approved as plain text.
	approvals []transfer.PlainTextOccurrence
	// declinedPlainText is true when the user left out a setting whose value
	// collides with a credential.
	declinedPlainText bool
	// forced says why a setting the user did not switch off is left out.
	forced map[int]forcedOut
	// notes are shown once above the next summary.
	notes []string
}

// forcedOut is why the dialog left a setting out, and the settings it cannot
// stay without, if that is why.
type forcedOut struct {
	reason string
	needs  []int
}

// importSummaryUI is what the dialog needs: questions, and lines that repeat
// what the user chose.
type importSummaryUI interface {
	termio.Prompter
	Warnf(format string, args ...any)
}

// chooseImportSettings shows the import summary and returns what the user
// chose. A question that fails imports nothing.
// notReviewedReason is the reason shown for a setting no policy row reviews.
const notReviewedReason = "not reviewed"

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
			accepted, again, err := summary.accept(ui)
			if err != nil {
				return nothing
			}
			if !again {
				return accepted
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

// accept answers the per-setting and collision questions after Accept and
// reports whether the summary must be shown again first.
func (s *importSummary) accept(ui importSummaryUI) (firstrun.SummaryAnswer, bool, error) {
	//exhaustruct:ignore // nothing is chosen on error
	var nothing firstrun.SummaryAnswer
	if err := s.askUndecided(ui); err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="nothing is the zero SummaryAnswer, so *new returns the same value"
		return nothing, false, err
	}
	changed, refusal, err := s.askPlainTextCollisions(ui)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="nothing is the zero SummaryAnswer, so *new returns the same value"
		return nothing, false, err
	}
	if refusal != "" {
		//exhaustruct:ignore // a refusal imports nothing
		return firstrun.SummaryAnswer{Refusal: refusal}, false, nil
	}
	if changed {
		// gomutants:disable-next-line RETURN_ZERO reason="nothing is the zero SummaryAnswer, so *new returns the same value"
		return nothing, true, nil
	}
	s.repeatChoices(ui)
	return firstrun.SummaryAnswer{
		LeftOut: s.leftOut(), Reasons: s.leftOutReasons(), ImportNothing: false, Refusal: "",
		PlainTextApprovals: s.approvals, DeclinedPlainText: s.declinedPlainText,
	}, false, nil
}

func tooLongToRead(listed string) bool {
	return transfer.SelectionTextTooLong(listed)
}

func newImportSummary(offer firstrun.SummaryOffer) *importSummary {
	summary := &importSummary{
		offer:             offer,
		review:            offer.Review(nil, nil),
		advised:           map[int]transfer.ImportAdvice{},
		selection:         nil,
		fixed:             nil,
		extraLeftOut:      nil,
		approvals:         nil,
		declinedPlainText: false,
		notes:             nil,
		forced:            map[int]forcedOut{},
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
	leftOut = append(leftOut, s.extraLeftOut...)
	for _, index := range s.selection.Numbered() {
		if s.selection.State(index) == stateLeave {
			leftOut = append(leftOut, index)
		}
	}
	// The import names the settings it left out in the order of the file.
	slices.Sort(leftOut)
	return slices.Compact(leftOut)
}

// settle judges the settings against the current choice: one the user has not
// chosen follows a changed recommendation, and one that cannot stay without what
// is left out is left out with a note. It reports whether either happened or
// nothing can be imported as chosen.
func (s *importSummary) settle() bool {
	changed := false
	for again := true; again; {
		again = false
		s.review = s.offer.Review(s.leftOut(), s.approvals)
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
			s.forced[index] = forcedOut{reason: s.dependsReason(setting), needs: setting.Needs}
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
	return fmt.Sprintf("`%s` cannot stay without %s, so it is left out too.",
		setting.Name, s.quotedNames(setting.Needs))
}

// dependsReason is why dependsNote's setting is left out, without its name.
func (s *importSummary) dependsReason(setting transfer.ImportSetting) string {
	if len(setting.Needs) == 0 {
		return setting.Invalid.Explanation()
	}
	return "cannot stay without " + s.quotedNames(setting.Needs)
}

func (s *importSummary) quotedNames(indexes []int) string {
	names := make([]string, 0, len(indexes))
	for _, index := range indexes {
		names = append(names, "`"+s.review.Settings[index].Name+"`")
	}
	return strings.Join(names, " and ")
}

// leftOutReasons says why each of leftOut is not imported.
func (s *importSummary) leftOutReasons() map[int]string {
	leftOut := s.leftOut()
	if len(leftOut) == 0 {
		return nil
	}
	reasons := map[int]string{}
	for _, index := range leftOut {
		setting := s.review.Settings[index]
		switch {
		case slices.Contains(s.fixed, index):
			reasons[index] = fixedReason(setting)
			if setting.Refusal == nil {
				reasons[index] += "; declare it in `env.secret.yaml`"
			}
		case slices.Contains(s.extraLeftOut, index):
			reasons[index] = collisionReason
		case s.stillForced(index, leftOut):
			reasons[index] = s.forced[index].reason
		default:
			reasons[index] = notSelected(setting)
		}
	}
	return reasons
}

// stillForced reports whether the dialog's reason to leave the setting out
// still holds: what it could not stay without is not back.
func (s *importSummary) stillForced(index int, leftOut []int) bool {
	forced, ok := s.forced[index]
	if !ok {
		return false
	}
	if len(forced.needs) == 0 {
		return true
	}
	return slices.ContainsFunc(forced.needs, func(needed int) bool {
		return slices.Contains(leftOut, needed)
	})
}

// notSelected is the reason of a setting the user left out, with what the
// summary said about it.
func notSelected(setting transfer.ImportSetting) string {
	unreviewed := ""
	if len(setting.Consent) > 0 && !strings.Contains(setting.Reason, notReviewedReason) {
		unreviewed = "agents-sandbox has not reviewed it"
	}
	var details []string
	for _, detail := range []string{setting.Reason, unreviewed, setting.LeftOutWarning} {
		if detail != "" {
			details = append(details, detail)
		}
	}
	if len(details) == 0 {
		return "you left it out"
	}
	return "you left it out (" + strings.Join(details, "; ") + ")"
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
		text := "stored as a secret for " + strings.Join(hosts, ", ")
		if scope := headerScopeText(setting.Secrets); scope != "" {
			text += scope
		}
		parts = append(parts, text)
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

// headerScopeText is the header limit the stored secrets share: the one
// header's name, or a note that several headers hold it, the way the
// secret-offer prompt names it. No limit and scopes that differ show none.
func headerScopeText(secrets []transfer.HeaderSecret) string {
	fields := secrets[0].HeaderFields
	for _, secret := range secrets {
		if !slices.Equal(secret.HeaderFields, fields) {
			return ""
		}
	}
	switch {
	case len(fields) == 0:
		return ""
	case len(fields) == 1:
		return " (" + fields[0] + " header only)"
	default:
		return " (authentication headers only)"
	}
}

// reason says what the setting does, what leaving it out changes, and what
// applies without it.
func (s *importSummary) reason(index int, state settingState) string {
	setting := s.review.Settings[index]
	var parts []string
	reason := setting.Reason
	if len(setting.Consent) > 0 && !strings.Contains(reason, notReviewedReason) {
		reason = strings.TrimPrefix(reason+", not reviewed", ", ")
	}
	if reason != "" {
		parts = append(parts, reason)
	}
	parts = append(parts, s.offer.Programs[index].Notes...)
	if s.offer.Programs[index].NeedsNode {
		parts = append(parts, nodeNeedLine(s.offer.NodeAddState))
	}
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
		reason = "cannot be taken over: " + setting.Refusal.Explanation() +
			refusalFieldClause(setting)
		if setting.Refusal.Reason == transfer.ReasonValueOutsideDomain && setting.Refusal.Meaning == "" {
			reason += "; change or remove the value on your host"
		}
	} else {
		host := ""
		if setting.Missing[0].Host != "" {
			host = " for " + termio.EscapeControl(setting.Missing[0].Host)
		}
		reason = "cannot be taken over: needs the secret " + setting.Missing[0].EnvVar + host + ", which is not declared"
	}
	if slices.Equal(setting.Paths[0], []string{"formatter"}) {
		reason += "; your formatters do not run in the sandbox"
	}
	if setting.Default != "" {
		reason += "; without it: " + setting.Default
	}
	return reason
}

// refusalFieldClause names the setting or field the refusal points at, when
// the row's name names a setting above it. The walk renders the location and
// hides a key that is not plain, so no secret value reaches the line. An
// empty location matches the row's paths at depth 0, so the loop decides it.
func refusalFieldClause(setting transfer.ImportSetting) string {
	location := setting.Refusal.Location
	for _, path := range setting.Paths {
		if len(location) <= len(path) && slices.Equal(path[:len(location)], location) {
			return ""
		}
	}
	return " (at `" + strings.Join(location, ".") + "`)"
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
	before := map[int]settingState{}
	for _, index := range s.selection.Numbered() {
		before[index] = s.selection.State(index)
	}
	if !s.selection.Switch(numbers) {
		s.notes = append(s.notes, fmt.Sprintf("Nothing was switched: enter numbers from 1 to %d, such as `1 5-7`.",
			len(s.selection.Numbered())))
	}
	// What the user switched is their own choice now.
	for index, state := range before {
		if s.selection.State(index) != state {
			delete(s.forced, index)
		}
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

// askPlainTextCollisions asks once per colliding value, defaulting to No, and
// recomputes after every answer so a declined setting's dependants and new
// collisions are handled too. It reports whether any setting or collision
// choice changed.
func (s *importSummary) askPlainTextCollisions(ui termio.Confirmer) (bool, string, error) {
	changed := false
	for {
		if s.settle() {
			changed = true
		}
		collisions := s.review.PlainTextCollisions
		if len(collisions) == 0 {
			return changed, "", nil
		}
		collision := collisions[0]
		accepted, err := ui.Confirm(s.collisionQuestion(collision), false)
		if err != nil {
			return false, "", err
		}
		if accepted {
			for _, occurrence := range collision.Occurrences {
				s.approvals = append(s.approvals, occurrence.Occurrence)
			}
			continue
		}
		if len(collision.Settings) == 0 {
			return false, "Did not copy the transfer unit: a colliding value stands in no listed setting, " +
				"so it cannot be left out. Run it again.", nil
		}
		for _, index := range collision.Settings {
			s.leaveOutCollision(index)
		}
		s.declinedPlainText = true
		changed = true
		hint := firstrun.PlainTextLeftOutHint(s.offer.ConfigDir)
		if !slices.Contains(s.notes, hint) {
			s.notes = append(s.notes, hint)
		}
	}
}

func (s *importSummary) leaveOutCollision(index int) {
	if slices.Contains(s.selection.Numbered(), index) {
		s.forced[index] = forcedOut{reason: collisionReason, needs: nil}
		s.selection.Choose(index, stateLeave)
		return
	}
	if !slices.Contains(s.extraLeftOut, index) {
		s.extraLeftOut = append(s.extraLeftOut, index)
	}
}

// collisionQuestion names every occurrence and its credential source, and
// shows the colliding value in clear text for this interactive question only.
func (s *importSummary) collisionQuestion(collision transfer.ImportPlainTextCollision) string {
	lines := []string{
		"The value `" + termio.EscapeControl(collision.Value) + "` also stands in these settings:",
	}
	for _, occurrence := range collision.Occurrences {
		kind := "value"
		if occurrence.Occurrence.Member {
			kind = "member name"
		}
		lines = append(
			lines,
			fmt.Sprintf("  the %s at `%s` in `%s` has the same value as the credential at `%s` in `%s`",
				kind, strings.Join(occurrence.QuestionLocation, "."),
				termio.EscapeControl(occurrence.Occurrence.File),
				strings.Join(occurrence.QuestionSourcePath, "."),
				termio.EscapeControl(occurrence.SourceFile)),
		)
	}
	lines = append(lines,
		"Copy these settings with the value as plain text? Yes copies exactly these occurrences as plain text; "+
			"No leaves them out. To use a secret another way, declare it in `env.secret.yaml` and reference it by a "+
			"`${NAME}` placeholder.")
	return strings.Join(lines, "\n")
}

func (s *importSummary) askSetting(ui termio.Prompter, index int) error {
	setting := s.review.Settings[index]
	// Either answer is the user's choice, and a failed question imports nothing.
	where := termio.EscapeControl(setting.File)
	if setting.Line > 0 {
		where += ", line " + strconv.Itoa(setting.Line)
	}
	warning := ""
	if setting.LeftOutWarning != "" && setting.LeftOutWarning != transfer.LeftOutMaybeMissing {
		warning = "\nLeft out: " + setting.LeftOutWarning + "."
	}
	if setting.Warning != "" {
		warning = "\nWarning: it " + setting.Warning + "."
	}
	question := fmt.Sprintf("`%s` (%s): agents-sandbox has not reviewed this setting.%s", setting.Name, where, warning)
	choices := []termio.Choice{
		{Key: settingTake, Label: "Take over", Description: "copy it into the sandbox"},
		{Key: settingLeave, Label: "Leave out", Description: "it stays on your host"},
		{Key: summaryShowValues, Label: "Show value", Description: "it may contain a password or token"},
	}
	shown := ""
	for {
		// After Show value the user is looking at the value only: the question
		// and its warnings stay at the first ask, and one empty line separates
		// the value from the choices.
		prompt := question
		if shown != "" {
			prompt = "\n" + shown + "\n"
		}
		answer, err := ui.Select(prompt, choices, "")
		if err != nil {
			return err
		}
		switch answer {
		case settingTake:
			s.selection.Choose(index, stateTake)
			return nil
		case summaryShowValues:
			shown = setting.Value
		default:
			s.selection.Choose(index, stateLeave)
			return nil
		}
	}
}

// repeatChoices names once more each choice that loosens, runs something, takes
// an unreviewed setting, or drops a restriction, before anything is written.
// An unreviewed setting with nothing else to say needs no reason named.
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
			reason := s.reason(index, s.selection.State(index))
			if reason == notReviewedReason {
				ui.Warnf("first-run setup: taking over %s", setting.Name)
				continue
			}
			ui.Warnf("first-run setup: taking over %s: %s", setting.Name, reason)
		}
	}
}
