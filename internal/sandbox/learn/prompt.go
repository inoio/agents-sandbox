package learn

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/learnapply"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// The exit prompt's choices: review each proposal, save every proposal, keep a
// recorded session for later, or write nothing and forget it.
const (
	exitReview  = "r"
	exitSaveAll = "s"
	exitLater   = "l"
	exitDiscard = "d"
)

// saveArtefact persists a scrubbed observation. It is a seam so a test can drive
// Finish's save failure branch.
var saveArtefact = channel.Save

// exitPrompt is the question the launcher asks at teardown.
const exitPrompt = "Save what agents-sandbox learned from this session?"

// exitChoices lists the choices for agentName's session, omitting Later when
// this run did not record a session; the default is first.
func exitChoices(agentName string, sessionRecorded bool) []termio.Choice {
	choices := []termio.Choice{
		{Key: exitReview, Label: "Review and save", Description: "decide on each proposal"},
		{
			Key:         exitSaveAll,
			Label:       "Save all",
			Description: "save every proposal; changes that need explicit consent still ask",
		},
	}
	if sessionRecorded {
		choices = append(choices, termio.Choice{
			Key:   exitLater,
			Label: "Later",
			Description: "write nothing; keep the session for `" + ReviewCommand(agentName) +
				"` (a run before that resets the settings the launcher provisions)",
		})
	}
	return append(choices, termio.Choice{
		Key: exitDiscard, Label: "Discard", Description: "write nothing and forget this session",
	})
}

// PromptUI is the role set the live learn prompts need: level logging and
// interactive prompts.
type PromptUI interface {
	termio.Logger
	termio.Prompter
}

// interactiveUI is the role set interactive needs: whether the terminal can
// answer prompts.
type interactiveUI interface {
	IsInteractive() bool
}

// exitPromptUI is the role set chosenExit needs: interactivity, stale-input
// discard, and the exit choice.
type exitPromptUI interface {
	interactiveUI
	DiscardTypeAhead()
	Select(prompt string, choices []termio.Choice, defaultKey string) (string, error)
}

// interactive reports whether ui can answer a prompt.
func interactive(ui interactiveUI) bool { return ui != nil && ui.IsInteractive() }

// chosenExit returns the user's choice. End of input counts as Later only when
// this run recorded a session. A non-interactive terminal is a review, in which
// the applier prints its one-line notice and accepts nothing. The prompt follows
// the agent's full-screen session, so input typed for it and not consumed — a
// surplus Ctrl-D after the one that quit it, read as end of input — is dropped
// first.
func chosenExit(ui exitPromptUI, agentName string, sessionRecorded bool) (string, error) {
	if !interactive(ui) {
		return exitReview, nil
	}
	ui.DiscardTypeAhead()
	choice, err := ui.Select(exitPrompt, exitChoices(agentName, sessionRecorded), exitReview)
	if !sessionRecorded && choice == exitLater {
		choice = exitReview
	}
	if errors.Is(err, io.EOF) {
		if sessionRecorded {
			return exitLater, nil
		}
		return exitReview, nil
	}
	return choice, err
}

// runExitPrompt resolves the exit choice and drives the analysis, and returns
// that choice. Later and Discard read nothing back; Save all accepts every
// proposal that needs no explicit consent.
func runExitPrompt(
	ctx context.Context,
	a Analysis,
	ui PromptUI,
	mode options.Mode,
	setByFlag func(string) bool,
	sessionRecorded bool,
) (Summary, string, error) {
	choice, err := chosenExit(ui, a.Agent, sessionRecorded)
	if err != nil {
		return Summary{}, "", fmt.Errorf("ask how to save the learned config: %w", err)
	}
	if choice == exitLater || choice == exitDiscard {
		return summarize(a, nil), choice, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Summary{}, "", ctxErr
	}
	summary, err := analyse(ctx, a, ui, mode, setByFlag,
		reviewScope{acceptAll: choice == exitSaveAll, repeatable: true})
	return summary, choice, err
}

// FinishInput is what the live after-run needs beyond the Run itself.
type FinishInput struct {
	Key       state.Key
	Slug      string // repo slug
	Agent     string
	Paths     configpaths.ConfigPaths
	Home      string
	Base      network.Policy // pre-overlay policy
	UI        PromptUI
	Mode      options.Mode
	SetByFlag func(string) bool
	// BeforePrompt runs once the capture is saved, right before the exit prompt;
	// nil runs nothing.
	BeforePrompt func()
	// StrictTransfer selects the strict write-back of the agent's config.
	StrictTransfer bool
	// ProvisionHostConfig is Analysis.ProvisionHostConfig.
	ProvisionHostConfig bool
}

// PreserveForReplay stops an active channel and saves its observation for
// config learn without running the interactive after-run. It is used when the
// owning run context was cancelled after the baseline had been recorded.
func (r *Run) PreserveForReplay(ui termio.Logger) error {
	observation := r.Stop()
	PrintProxyDiagnostics(ui, observation)
	if r.Passive() || !r.sessionRecorded || r.record.ArtefactPath != "" {
		return nil
	}

	path, err := saveArtefact(r.key.Slug, r.startedAt.Unix(), observation)
	if err != nil {
		return fmt.Errorf("save the learn capture for replay: %w", err)
	}
	kept, err := r.recordOwnCapture(r.key, path)
	if err != nil {
		return fmt.Errorf("record the learn capture path for replay: %w", err)
	}
	if !kept && ui != nil {
		ui.Warnf("%s", sessionDiscarded)
	}
	return nil
}

// Finish tears the channel down, saves the artefact, runs the analysis in this
// process, prints the summary, and clears the session record. Later keeps a
// recorded session for config learn, as does a finding whose write failed or a
// review that accepted none and left a proposal declined or unresolved. Findings
// skipped only for unchanged, previously saved declines do not keep the record.
// A passive Run saves an artefact only to keep its session. A run another
// launcher's ownership refused the session reviews nothing and leaves the owner's
// record alone.
func (r *Run) Finish(ctx context.Context, in FinishInput) error {
	observation := r.Stop()
	if r.ownedElsewhere {
		in.UI.Warnf("learn mode: another launcher owns this checkout's learning session for %s, so this run "+
			"recorded no baseline and reviews nothing; that launcher's after-run reviews the agent's home.", in.Agent)
		return nil
	}
	PrintProxyDiagnostics(in.UI, observation)

	artefactPath := ""
	if !r.Passive() {
		path, err := saveArtefact(in.Key.Slug, r.startedAt.Unix(), observation)
		if err != nil {
			return fmt.Errorf("save the learn capture: %w", err)
		}
		artefactPath = path
	}
	if artefactPath != "" && r.sessionRecorded {
		kept, err := r.recordOwnCapture(in.Key, artefactPath)
		if err != nil {
			return fmt.Errorf("record the learn capture path: %w", err)
		}
		if !kept {
			in.UI.Warnf("%s", sessionDiscarded)
			return nil
		}
	}
	canReview, err := r.canReview(in.Key)
	if err != nil {
		return err
	}
	if !canReview {
		return r.explainSkippedReview(in)
	}

	//exhaustruct:ignore // ReadBack is filled by the analysis from the home volume
	analysis := Analysis{
		Key:          in.Key,
		Slug:         in.Slug,
		CheckoutSlug: in.Key.Slug,
		Agent:        in.Agent,
		Paths:        in.Paths,
		Home:         in.Home,
		Baseline:     r.baseline,
		Observation:  observation,
		Current:      in.Base,

		ConfiguredSecrets: r.secrets,
		HomeKeys:          r.resolvedHomeKeys(),
		StrictTransfer:    in.StrictTransfer,

		ProvisionHostConfig: in.ProvisionHostConfig,
	}

	if in.BeforePrompt != nil {
		in.BeforePrompt()
	}
	summary, choice, err := runExitPrompt(ctx, analysis, in.UI, in.Mode, in.SetByFlag, r.sessionRecorded)
	if err != nil {
		return err
	}
	// printSummary names the per-slug config dir the analysis's writes target,
	// which is where the saved settings live.
	settingsDir := in.Paths.UserSlugConfigDir(in.Slug)
	if r.sessionRecorded && (choice == exitLater || ApplyFailed(summary.Results) ||
		learnapply.LeftUnaccepted(summary.Results)) {
		printSummary(in.UI, summary, settingsDir)
		return r.keepForLater(in, artefactPath, summary.Results)
	}

	consumed := r.consumeSession(in, artefactPath)
	printSummary(in.UI, summary, settingsDir)
	if choice == exitDiscard && consumed {
		in.UI.Infof("Discarded this learning session.")
	}
	return nil
}

// consumeSession clears this run's session record and deletes its capture, and
// reports whether the record cleared and any capture was deleted. A record it
// could not clear keeps its capture.
func (r *Run) consumeSession(in FinishInput, artefactPath string) bool {
	if err := r.clearOwnSession(in.Key); err != nil {
		in.UI.Warnf("learn mode: clearing the session record failed: %v", err)
		return false
	}
	if artefactPath != "" {
		if err := channel.Delete(artefactPath); err != nil {
			in.UI.Warnf("learn mode: deleting the capture failed: %v", err)
			return false
		}
	}
	return true
}

// keepForLater confirms this run's record still exists before naming its
// config learn command. A session without a capture would be offered at the
// next run as one that did not finish, so a passive run saves its empty observation.
func (r *Run) keepForLater(in FinishInput, artefactPath string, results []learnapply.ApplyResult) error {
	recordedSession, pending, err := ReadSession(in.Key)
	if err != nil {
		return fmt.Errorf("check the learning session before keeping it: %w", err)
	}
	if !pending || !sameSession(&recordedSession, r.record) {
		in.UI.Warnf("%s", sessionDiscarded)
		if capturePath := cmp.Or(r.record.ArtefactPath, artefactPath); capturePath != "" {
			if err := channel.Delete(capturePath); err != nil {
				in.UI.Warnf("learn mode: deleting the capture failed: %v", err)
			}
		}
		return nil
	}
	if artefactPath == "" {
		//exhaustruct:ignore // a passive run observed nothing
		path, err := saveArtefact(in.Key.Slug, r.startedAt.Unix(), channel.Observation{})
		if err != nil {
			return fmt.Errorf("save the learn capture: %w", err)
		}
		kept, err := r.recordOwnCapture(in.Key, path)
		if err != nil {
			return fmt.Errorf("record the learn capture path: %w", err)
		}
		if !kept {
			in.UI.Warnf("%s", sessionDiscarded)
			return nil
		}
	}
	if ApplyFailed(results) {
		in.UI.Warnf("A finding could not be applied; keeping the learning session and its capture so " +
			"`agents-sandbox config learn` can retry the review.")
		return nil
	}
	reason := "Kept this learning session."
	if learnapply.LeftUnaccepted(results) {
		reason = "Nothing was saved, so this learning session is kept."
	}
	in.UI.Infof("%s Review it with:\n  %s", reason, ReviewCommand(in.Agent))
	return nil
}

// canReview checks the home binding separately from capture preservation: a
// saved capture can wait for home resolution even when the live run cannot review it.
func (r *Run) canReview(key state.Key) (bool, error) {
	if !r.sessionRecorded {
		return true, nil
	}
	home, err := state.ReadState(key)
	if errors.Is(err, state.ErrStateNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check the learning session's home before review: %w", err)
	}
	return SessionIsCurrent(home, r.record), nil
}

// ApplyFailed reports whether any finding failed to write, the unexpected
// execution-time failure a retry of the retained session can complete.
func ApplyFailed(results []learnapply.ApplyResult) bool {
	for _, result := range results {
		if result.Outcome == learnapply.OutcomeFailed {
			return true
		}
	}
	return false
}

// printSummary reports what the after-run learned, names the per-slug config
// dir the settings live in, shows the denied destinations as a separate note,
// the report-only findings (PrintReported), and the sources it could not
// determine (PrintUndetermined).
func printSummary(ui termio.Logger, summary Summary, settingsDir string) {
	ui.Infof(
		"agents-sandbox learned: %s reached, %s used.",
		countPhrase(summary.ServicesReached, "service"),
		countPhrase(summary.KeysUsed, "key"),
	)
	if _, err := os.Stat(settingsDir); err == nil {
		ui.Infof("Settings are stored in %s", settingsDir)
	}
	if len(summary.Denied) > 0 {
		ui.Infof("Denied destinations (never auto-allowed): %s", strings.Join(summary.Denied, ", "))
	}
	PrintReported(ui, summary.Results)
	PrintUndetermined(ui, summary.Undetermined)
}

// countPhrase renders a count with its noun in the plural it needs: "1
// service", "2 services".
func countPhrase(count int, noun string) string {
	if count == 1 {
		return fmt.Sprintf("%d %s", count, noun)
	}
	return fmt.Sprintf("%d %ss", count, noun)
}

// PrintUndetermined warns once with the read-back sources the session could not
// determine, named by their home path: what the session changed there may be
// missed, and the session is finished all the same. Every caller that analyses a session prints it: the live after-run and
// the config learn replay.
func PrintUndetermined(ui termio.Logger, sources []string) {
	if len(sources) == 0 {
		return
	}
	paths := make([]string, 0, len(sources))
	for _, source := range sources {
		paths = append(paths, "~/"+readback.SourcePath(source))
	}
	ui.Warnf(
		"Learn mode could not fully read %s in the sandbox home (an unreadable store, or a directory too large to "+
			"list), so it may have missed what the session changed there.",
		strings.Join(paths, ", "),
	)
}

// PrintProxyDiagnostics reports observation failures before later analysis or
// capture storage can fail. The observation records only a value-free log path
// and destination/handshake facts.
func PrintProxyDiagnostics(ui termio.Logger, observation channel.Observation) {
	if ui == nil {
		return
	}
	handshakeHosts := map[string]bool{}
	for _, destination := range observation.Destinations {
		if destination.HandshakeFailed() && destination.Host != "" {
			handshakeHosts[destination.Host] = true
		}
	}
	if hosts := sortedKeys(handshakeHosts); len(hosts) > 0 {
		ui.Warnf(
			"TLS interception failed for %s; successful use was not verified. Possible causes include certificate pinning or missing sandbox CA trust.",
			strings.Join(hosts, ", "),
		)
	}
	if observation.UnattributedHandshakes > 0 {
		ui.Warnf(
			"%d TLS handshake failure(s) could not be tied to a destination without guessing.",
			observation.UnattributedHandshakes,
		)
	}
	if observation.ProxyWarnings == 0 {
		return
	}
	if observation.ProxyLog == "" {
		ui.Warnf("The learn proxy reported %d warning(s), but its log could not be created.", observation.ProxyWarnings)
		return
	}
	status := ""
	switch {
	case observation.ProxyLogWriteFailed && observation.ProxyLogTruncated:
		status = " (log is incomplete and truncated)"
	case observation.ProxyLogWriteFailed:
		status = " (log may be incomplete)"
	case observation.ProxyLogTruncated:
		status = " (log was truncated)"
	}
	ui.Warnf("The learn proxy logged %d warning(s): %s%s", observation.ProxyWarnings, observation.ProxyLog, status)
}

// failureReason states why a finding failed: the error, then the note of a
// write that completed before it, such as a login host left out of the list.
func failureReason(result learnapply.ApplyResult) string {
	if result.Note == "" || result.Note == result.Err {
		return cmp.Or(result.Err, result.Note)
	}
	if result.Err == "" {
		return result.Note
	}
	return result.Err + ". " + result.Note
}

// sessionDiscarded says that nothing is left of this run's learning session.
const sessionDiscarded = "learn mode: the home volume or the pending learning session changed while this run was " +
	"learning, so what it observed was discarded. Start a new learning run."

// explainSkippedReview says why the after-run reviews nothing: a record that is
// still there can be resolved and reviewed later, a missing one cannot.
func (r *Run) explainSkippedReview(in FinishInput) error {
	_, pending, err := ReadSession(in.Key)
	if err != nil {
		return err
	}
	if !pending {
		in.UI.Warnf("%s", sessionDiscarded)
		return nil
	}
	in.UI.Warnf("learn mode: not reviewing this session now: its record or home volume is no longer current. %s",
		HomeResolutionHint(in.Agent))
	return nil
}

// PrintReported warns with each report-only finding's evidence and guidance,
// with the note of a finding applied in part or skipped for a reason of its own
// (not a preview, a missing terminal, or an earlier decline, which are stated
// once), and with why a finding failed. The applier asks nothing for a report-only finding
// and returns the rest only as results, so every caller that applies findings
// prints them: the live after-run and the config learn replay.
func PrintReported(ui termio.Logger, results []learnapply.ApplyResult) {
	for _, result := range results {
		switch {
		case result.Outcome == learnapply.OutcomeNotApplicable:
			ui.Warnf("%s", reportedFindingText(result.Finding))
		case result.Outcome == learnapply.OutcomeFailed:
			ui.Warnf("%s: failed, %s", result.Finding.Evidence.Summary, failureReason(result))
		case result.Note == "" || learnapply.SkipStatedElsewhere(result.Note):
		case result.Outcome == learnapply.OutcomeApplied:
			ui.Warnf("%s: %s", result.Finding.Evidence.Summary, result.Note)
		case result.Outcome == learnapply.OutcomeSkipped:
			ui.Warnf("%s: not applied, %s", result.Finding.Evidence.Summary, result.Note)
		}
	}
}

// reportedFindingText joins a report-only finding's evidence summary and its
// writes' guidance into one warning.
func reportedFindingText(finding analyser.Finding) string {
	lines := []string{finding.Evidence.Summary}
	for _, write := range finding.Writes {
		if write.Text != "" {
			lines = append(lines, write.Text)
		}
	}
	return strings.Join(lines, " ")
}

// recordOwnCapture keeps the capture if its reference was installed, even if
// the state write reported a durability error.
func (r *Run) recordOwnCapture(k state.Key, path string) (bool, error) {
	kept, err := recordSessionCapture(k, r.record, path)
	if !kept {
		if err != nil {
			// The record may still take it: nothing was refused, only not written.
			return false, fmt.Errorf("%w; the capture stays at %s, which `config learn` does not load", err, path)
		}
		return false, channel.Delete(path)
	}
	r.record.ArtefactPath = path
	return true, err
}

// clearOwnSession clears this run's session record, and leaves a record this
// run did not write alone.
func (r *Run) clearOwnSession(k state.Key) error {
	if !r.sessionRecorded {
		return nil
	}
	return ClearSession(k)
}
