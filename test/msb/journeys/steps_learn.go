package journeys

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The launcher's learn exit prompt asks whether to save what the session
// learned; the journey answers it after the harness TUI is gone, so StepQuit
// waits for this line rather than for the process to exit.
const learnExitPromptMarker = "Save what agents-sandbox learned from this session?"

// exitReviewKey answers the learn exit prompt with "r" (Review and save): the
// exit step takes a plain string, so the key is named here rather than imported
// from learn, whose exit keys are unexported.
const exitReviewKey = "r"

// exitSaveAllKey answers the learn exit prompt with "s" (Save all): the exit
// step takes a plain string, so the key is named here rather than imported from
// learn, whose exit keys are unexported.
const exitSaveAllKey = "s"

// exitLaterKey answers the learn exit prompt with "l" (Later): the run keeps
// its recorded session and capture for `config learn` instead of reviewing it
// now. The key is named here for the same reason as exitSaveAllKey.
const exitLaterKey = "l"

// exitDiscardKey answers the learn exit prompt with "d" (Discard): the run
// writes nothing and forgets its session. The key is named here for the same
// reason as exitSaveAllKey.
const exitDiscardKey = "d"

// The applier's per-finding prompt belongs to learnapply's unexported
// applyFindingKey and applyPrompt, so they are named here like the exit keys:
// applyFindingKey answers one finding's Select with "a" (Apply), and
// applyPromptMarker is the closing question that shows a finding was proposed.
const (
	applyFindingKey            = "a"
	skipFindingKey             = "s"
	applyPromptMarker          = "Apply this change?"
	saveSelectionAcceptKey     = "a"
	saveSelectionChangeKey     = "c"
	saveSelectionNumbersMarker = "Numbers to switch"
	saveSelectionPromptMarker  = "Save the session's changes to"
	// saveSelectionLastChoiceMarker closes the selection prompt: the last
	// choice it renders, after which output belongs to the answer.
	saveSelectionLastChoiceMarker = "Save nothing"
	// secretHostQuestionMarker starts the applier's question before it stores
	// a learned secret for a host none of strict transfer's trust rules admits.
	secretHostQuestionMarker = "Store the secret "
	// secretHostQuestionSuffix closes the question just before its answer is read.
	secretHostQuestionSuffix = "[y/N]:"
	// applyPromptSuffix closes the Select prompt just before its answer is read.
	applyPromptSuffix = "default [s]"
	// lockPromptSuffix closes the egress lock's select prompt, whose default is
	// Apply (accept all): the prompt the same driver step answers as the rest.
	lockPromptSuffix = "default [a]"
)

// learnArtefactStartedUnix names the seeded artefact: channel.Save keys a
// session's artefact by its start time, and config learn loads it back through
// the recorded path. Any fixed instant works; it only has to be the same one the
// record and the save use.
const learnArtefactStartedUnix = 1763458200

// The #1525 copy-off gate's words: the launcher asks a learning run whose
// resolved provision-host-config is still on before it starts learning, and a
// yes prints the write notice once the per-slug write landed, while a no
// prints the refusal. The prefixes are the questions' short starts, used like
// the first-run and volume-question markers.
const (
	hostCopyGateQuestionMarker = "Learning needs the raw host-config copy off"
	hostCopyGateWriteMarker    = "Wrote provision-host-config: false"
	hostCopyGateStaysOnMarker  = "Learning stays off: provision-host-config stays on deliberately"
)

// homeVolumeKeptMarker is what the launcher prints when the user declines the
// new-home-volume offer, so the run continues on the volume the offer was for.
const homeVolumeKeptMarker = "Keeping home volume"

// StepAnswerHomeVolumeOffer declines the launcher's new-home-volume offer when
// it asks one: a run that switched the raw host-config copy off for learning
// (#1525) offers a new volume on any home volume the launcher cannot prove
// clean, and on the suite's shared project that offer's volume is the previous
// journey cell's fresh home volume, whose state ran with that cell's temporary
// home and is gone — a recovered volume the launcher may not assume clean. The
// journey keeps it. When the launcher does not ask, the step sits until the
// launcher reaches its harness (the readiness or setup-screen marker the spec
// names, or a full-screen TUI when the spec names none, which is what
// driver.WaitReady waits on), so a prompt the launcher shows later is never
// mistaken for the offer.
func StepAnswerHomeVolumeOffer() Step {
	return Step{Name: "the user declines a new home volume, if the launcher offers one", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		budget := c.scaled(driver.TuiReadyTimeout)
		winner, err := waitOfferProgress(ses, c, budget)
		if err != nil {
			return err
		}
		if winner != 0 {
			return nil
		}
		askedAt := len(ses.Output())
		if err = writeLine(c, "n"); err != nil {
			return fmt.Errorf("answer the new-home-volume question: %w", err)
		}
		_, err = waitForFirstMarker(ses, []string{homeVolumeKeptMarker}, askedAt, budget)
		return err
	}}
}

// waitOfferProgress waits until the launcher either asks the new-home-volume
// question or reaches its harness, whichever comes first. It reports the
// winning index into the race markers: 0 means the launcher asked the offer, a
// positive index its own progress. -1 is the launcher's drawn full-screen TUI,
// the progress signal of a spec that names no readiness marker (the signal
// driver.WaitReady blocks on), and the initializer is the value that branch
// reads. A budget that expires with neither is what a stuck launch already
// produces.
func waitOfferProgress(ses *driver.Session, c *Context, budget time.Duration) (int, error) {
	markers := offerRaceMarkers(c)
	// gomutants:disable-next-line INVERT_NEGATIVES,INTEGER_INCREMENT reason="the initializer is the drawn-TUI winner itself; its +1 and -2 forms read as the same no-ask progress as -1"
	winner := -1
	err := pollUntil(budget, stubPollInterval, func() (bool, error) {
		if index := firstShownMarker(string(ses.Output()), markers); index >= 0 {
			winner = index
			return true, nil
		}
		if c.Spec.ReadyMarker == "" && driver.TUIStarted(ses.Output()) && !ses.HasExited() {
			return true, nil
		}
		if ses.HasExited() {
			// The reap can land before the read loop has taken the question
			// the launcher printed last; drain it, so a launcher whose exit
			// beat the reader still counts as having asked.
			ses.DrainOutput(outputDrainGrace)
			if index := firstShownMarker(string(ses.Output()), markers); index >= 0 {
				winner = index
				// gomutants:disable-next-line RETURN_FALSE reason="the next poll finds the drained output through the check above"
				return true, nil
			}
			// gomutants:disable-next-line RETURN_TRUE reason="the closure already returns the exit error, so its done flag reads identically"
			return false, fmt.Errorf("the launcher exited before the offer and any progress signal (%s); output: %s",
				ses.ExitStatus(), ses.OutputTail())
		}
		return false, nil
	}, func() error {
		return fmt.Errorf("none of %q appeared and no full-screen TUI was drawn within %s; output: %s",
			markers, budget, ses.OutputTail())
	})
	return winner, err
}

// offerRaceMarkers lists what the answer step waits between, question first: a
// launcher that asks the offer has not reached its setup screen or its harness
// yet, so the first non-question marker settles the run's volume and leaves the
// offer unasked. An imported key no longer raises an env-key dialog of its own
// — agents-sandbox pre-approves the placeholder — so the harness's screen or
// readiness marker is the next signal.
func offerRaceMarkers(c *Context) []string {
	markers := []string{newHomeVolumeQuestion}
	if setup := c.Harness.Drive.Setup; setup != nil {
		markers = append(markers, setup.Marker)
	}
	return append(markers, c.Spec.ReadyMarker)
}

// StepAcceptHostCopyGate answers the launcher's copy-off question with yes:
// the gate writes provision-host-config: false to the per-slug user config and
// the run learns on the copy off, so a later launch resolves off and is not
// asked again. It waits for the write notice, so a swallowed answer or a write
// that never landed fails here rather than skewing the later LearnFacts.
func StepAcceptHostCopyGate() Step {
	return Step{Name: "the user switches the raw host-config copy off for learning", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		budget := c.scaled(driver.TuiReadyTimeout)
		if err = ses.WaitForMarker(hostCopyGateQuestionMarker, budget); err != nil {
			return fmt.Errorf("the copy-off question was not asked: %w", err)
		}
		if err = writeLine(c, "y"); err != nil {
			return err
		}
		if err = ses.WaitForMarker(hostCopyGateWriteMarker, budget); err != nil {
			return fmt.Errorf("the copy-off write was not reported: %w", err)
		}
		return nil
	}}
}

// StepDeclineHostCopyGate answers the launcher's copy-off question with no:
// learning stays off, the launcher warns that the copy stays on deliberately,
// and nothing is written. It requires the refusal line, so a question the
// launcher never delivered, or a no that did not stick, fails here; a fresh
// session's own output is what the wait reads, so a declined run's re-asked
// question is the wait the second decline passes.
func StepDeclineHostCopyGate() Step {
	return Step{
		Name: "the user declines switching the raw host-config copy off for learning",
		Run: func(c *Context) error {
			ses, err := session(c)
			if err != nil {
				return err
			}
			budget := c.scaled(driver.TuiReadyTimeout)
			if err = ses.WaitForMarker(hostCopyGateQuestionMarker, budget); err != nil {
				return fmt.Errorf("the copy-off question was not asked: %w", err)
			}
			if err = writeLine(c, "n"); err != nil {
				return err
			}
			if err = ses.WaitForMarker(hostCopyGateStaysOnMarker, budget); err != nil {
				return fmt.Errorf("the copy-off refusal was not reported: %w", err)
			}
			return nil
		},
	}
}

// StepQuit quits the harness and waits for the launcher's learn exit prompt, so
// the journey can answer it in StepChooseExit. The prompt holds the process
// open, so the step does not wait for its exit. The budget scales with the smoke
// timeout factor, like driver.Quit.
func StepQuit() Step {
	return Step{Name: "the user quits the harness and the learn exit prompt appears", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if len(c.Spec.QuitKey) == 0 {
			return errors.New("the harness has no quit key")
		}
		budget := c.scaled(driver.QuitTimeout)
		err = driver.QuitUntilMarker(ses, c.Spec.QuitKey, learnExitPromptMarker, budget)
		if err != nil && !ses.HasExited() {
			logQuitDiagnostics(c)
		}
		return err
	}}
}

// quitDiagnosticsCommand is the quit-timeout diagnostic's shell command: the
// VM's process list, whose args column shows whether the harness process still
// runs and what it waits on.
const quitDiagnosticsCommand = "ps -eo pid,ppid,stat,wchan:20,comm,args 2>&1"

// logQuitDiagnostics logs the VM's process list when the learn exit prompt
// never appears, so a swallowed quit key is distinguishable from a dead TUI.
// The active launcher session is kept; the command runs in a shell beside it.
func logQuitDiagnostics(c *Context) {
	code, ses, err := runInShellAsideForCleanup(c, quitDiagnosticsCommand)
	output := ""
	if ses != nil {
		output = driver.StripANSI(ses.Output())
	}
	c.TB.Logf("quit diagnostics (exit %d, %v):\n%s", code, err, output)
}

// exitChoiceLabel names a learn exit prompt key as the prompt shows it.
func exitChoiceLabel(key string) string {
	switch key {
	case exitReviewKey:
		return "Review and save"
	case exitSaveAllKey:
		return "Save all"
	case exitLaterKey:
		return "Later"
	case exitDiscardKey:
		return "Discard"
	}
	return strconv.Quote(key)
}

// StepChooseExit answers the learn exit prompt with key (the launcher's
// r/s/l/d choice) and waits for the launcher to exit 0. Answering "Save all" runs
// the analysis/save path before the process exits, so the post-answer wait uses
// the larger ExitSaveTimeout rather than the quit budget.
func StepChooseExit(key string) Step {
	return Step{Name: "the user answers the exit prompt with " + exitChoiceLabel(key), Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err = writeLine(c, key); err != nil {
			return err
		}
		code, err := ses.WaitExit(c.scaled(driver.ExitSaveTimeout))
		if err != nil {
			return fmt.Errorf("the launcher did not exit after the exit prompt: %w", err)
		}
		if code != 0 {
			return fmt.Errorf("the launcher exited %d, want 0", code)
		}
		return nil
	}}
}

// StepChooseExitWithSaveSelection answers the learn exit prompt and accepts the
// managed-config selection it opens. changeNumbers, when non-empty, is switched
// before Accept; expected text pins the lines the journey means to review.
func StepChooseExitWithSaveSelection(key, changeNumbers string, expected ...string) Step {
	return Step{
		Name: "the user answers the exit prompt and accepts the managed config selection",
		Run: func(c *Context) error {
			return chooseExitAndAcceptManagedConfigSelection(c, key, changeNumbers, expected)
		},
	}
}

func chooseExitAndAcceptManagedConfigSelection(
	c *Context, exitKey, changeNumbers string, expected []string,
) error {
	ses, err := session(c)
	if err != nil {
		return err
	}
	// gomutants:disable-next-line STATEMENT_REMOVE,CONDITIONALS_NEGATION,BRANCH_IF reason="a write to a live child pty does not fail, and one racing the exit cannot be staged; both cases need a failing write"
	if err = writeLine(c, exitKey); err != nil {
		return err
	}
	budget := c.scaled(driver.ExitSaveTimeout)
	if err = waitForSaveSelection(ses, 1, expected, budget); err != nil {
		return err
	}
	if changeNumbers != "" {
		if err = switchManagedConfigSelection(c, ses, changeNumbers, expected, budget); err != nil {
			return err
		}
	}
	// gomutants:disable-next-line STATEMENT_REMOVE,CONDITIONALS_NEGATION,BRANCH_IF reason="a write to a live child pty does not fail, and one racing the exit cannot be staged; both cases need a failing write"
	if err = writeLine(c, saveSelectionAcceptKey); err != nil {
		return err
	}
	return waitForLauncherExit(ses, budget)
}

func waitForLauncherExit(ses *driver.Session, budget time.Duration) error {
	code, err := ses.WaitExit(budget)
	if err != nil {
		return fmt.Errorf("the launcher did not exit after managed-config selection: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("the launcher exited %d after managed-config selection, want 0", code)
	}
	return nil
}

func switchManagedConfigSelection(
	c *Context, ses *driver.Session, numbers string, expected []string, budget time.Duration,
) error {
	// gomutants:disable-next-line BRANCH_IF reason="a write to a live child pty does not fail, and one racing the exit cannot be staged; both cases need a failing write"
	if err := writeLine(c, saveSelectionChangeKey); err != nil {
		return err
	}
	if err := ses.WaitForMarker(saveSelectionNumbersMarker, budget); err != nil {
		return fmt.Errorf("the save selection did not ask for numbers to switch: %w", err)
	}
	// gomutants:disable-next-line CONDITIONALS_NEGATION,BRANCH_IF reason="a write to a live child pty does not fail, and one racing the exit cannot be staged; both cases need a failing write"
	if err := writeLine(c, numbers); err != nil {
		return err
	}
	return waitForSaveSelection(ses, 2, expected, budget)
}

func waitForSaveSelection(ses *driver.Session, occurrence int, expected []string, budget time.Duration) error {
	if err := pollUntil(budget, stubPollInterval, func() (bool, error) {
		if ses.HasExited() {
			// The reap can land before the read loop has taken the selection
			// the launcher printed in its last output; drain it, so the wait
			// reports the selection it printed rather than only the exit.
			ses.DrainOutput(outputDrainGrace)
			if saveSelectionShown(ses, occurrence, expected) {
				return true, nil
			}
			// gomutants:disable-next-line RETURN_FALSE reason="pollUntil returns a non-nil check error before consulting done"
			return true, errors.New("the launcher exited before the managed-config selection")
		}
		if saveSelectionShown(ses, occurrence, expected) {
			return true, nil
		}
		return false, nil
	}, func() error {
		return fmt.Errorf(
			"managed-config selection %d did not show %q; output: %s",
			occurrence,
			expected,
			ses.OutputTail(),
		)
	}); err != nil {
		return err
	}
	return nil
}

// saveSelectionShown reports whether the session output shows the selection's
// occurrence-th heading and, behind its last block, every expected text.
func saveSelectionShown(ses *driver.Session, occurrence int, expected []string) bool {
	visible := driver.MarkerText(string(ses.Output()))
	marker := driver.MarkerText(saveSelectionPromptMarker)
	if strings.Count(visible, marker) < occurrence {
		return false
	}
	prompt := visible[strings.LastIndex(visible, marker):]
	for _, text := range expected {
		if !strings.Contains(prompt, driver.MarkerText(text)) {
			return false
		}
	}
	return true
}

// StepAcceptAllProposalsWithSaveSelection answers the per-finding prompts and
// the managed-config selection with Accept, then checks the selection showed
// the expected settings.
func StepAcceptAllProposalsWithSaveSelection(expected ...string) Step {
	return Step{Name: "the user accepts the managed config selection", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err := answerPromptsUntilExit(
			ses, c.scaled(driver.ExitSaveTimeout), saveSelectionPromptMarker, c.quitPollInterval(),
		); err != nil {
			return err
		}
		// The expected texts pin the selection's lines, so they are searched
		// only in the block of the last selection: from its heading to its
		// last choice, because output after the accept answer is not part of
		// the prompt.
		visible := driver.MarkerText(string(ses.Output()))
		heading := driver.MarkerText(saveSelectionPromptMarker)
		block := visible[strings.LastIndex(visible, heading):]
		lastChoice := driver.MarkerText(saveSelectionLastChoiceMarker)
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY,INTEGER_INCREMENT reason="the block starts with the heading marker, so the choice index is -1 or past it, never 0; >=0, >0 and >=1 agree"
		if end := strings.LastIndex(block, lastChoice); end >= 0 {
			block = block[:end]
		}
		for _, text := range expected {
			if !strings.Contains(block, driver.MarkerText(text)) {
				return fmt.Errorf("managed-config selection did not show %q; output: %s", text, ses.OutputTail())
			}
		}
		return nil
	}}
}

// StepChooseExitAnsweringSecretHostQuestion is StepChooseExit for a journey
// whose saved finding may ask to store a learned secret for an untrusted host:
// before the launcher exits, it requires each question to name the stub host
// and answers yes.
func StepChooseExitAnsweringSecretHostQuestion(key string) Step {
	return Step{
		Name: "the user answers the exit prompt with " + exitChoiceLabel(key) +
			", accepting the secret host question if asked",
		Run: func(c *Context) error {
			ses, sessionErr := session(c)
			if sessionErr != nil {
				return sessionErr
			}
			host, hostErr := contextStubHost(c)
			if hostErr != nil {
				return hostErr
			}
			return chooseExitAnsweringSecretHostQuestion(
				ses, key, c.scaled(driver.ExitSaveTimeout), host, c.quitPollInterval(), c.launcherExitWait(),
			)
		},
	}
}

func chooseExitAnsweringSecretHostQuestion(
	ses *driver.Session, key string, budget time.Duration, expectedHost string,
	pollInterval, launcherExitWait time.Duration,
) error {
	offset := len(ses.Output())
	if err := ses.Write([]byte(key + "\n")); err != nil {
		return err
	}
	if err := pollUntil(budget, pollInterval, func() (bool, error) {
		return answerSecretHostQuestionTick(ses, &offset, expectedHost)
	}, func() error {
		// gomutants:disable-next-line BRANCH_IF reason="an exit landing between the last poll and the deadline is a race a test cannot stage"
		if ses.HasExited() {
			return nil
		}
		return fmt.Errorf("the launcher did not exit within %s after the exit prompt", budget)
	}); err != nil {
		return err
	}
	return waitLauncherExit(ses, launcherExitWait)
}

func answerSecretHostQuestionTick(ses *driver.Session, offset *int, expectedHost string) (bool, error) {
	return answerPromptTick(ses, offset, expectedHost, []learnPrompt{secretHostPrompt})
}

// learnPrompt is one prompt the journey answers: marker starts it, suffix closes
// it just before the answer is read, and a host question must name the stub host
// before its answer is written.
type learnPrompt struct {
	marker       string
	suffix       string
	answer       []byte
	hostQuestion bool
}

var (
	secretHostPrompt = learnPrompt{
		marker: secretHostQuestionMarker, suffix: secretHostQuestionSuffix,
		answer: []byte("y\n"), hostQuestion: true,
	}
	applyChangePrompt = learnPrompt{
		marker: applyPromptMarker, suffix: applyPromptSuffix,
		answer: []byte(applyFindingKey + "\n"), hostQuestion: false,
	}
	// lockChangePrompt is the same apply question as the egress lock's dialog,
	// whose default (Apply, accept all) makes its answer line differ.
	lockChangePrompt = learnPrompt{
		marker: applyPromptMarker, suffix: lockPromptSuffix,
		answer: []byte(applyFindingKey + "\n"), hostQuestion: false,
	}
)

// answerPromptTick answers at most one new, completely read prompt in the output
// since offset, and advances offset past it. A prompt whose marker is read but
// whose answer suffix is not yet shown blocks completion, so a partly read prompt
// is never skipped over or answered early.
func answerPromptTick(
	ses *driver.Session, offset *int, expectedHost string, prompts []learnPrompt,
) (bool, error) {
	if ses.HasExited() {
		return true, nil
	}
	segment := string(ses.Output()[*offset:])
	prompt, ok := completeLearnPrompt(segment, prompts)
	if !ok {
		return false, nil
	}
	if prompt.hostQuestion {
		if err := requireSecretHostQuestionNamesStubHost(segment, expectedHost); err != nil {
			return false, err
		}
	}
	answeredAt := len(ses.Output())
	// gomutants:disable-next-line EXPRESSION_REMOVE,REMOVE_LOGICAL_NOT,BRANCH_IF reason="a write to a live child pty does not fail, and one racing the exit cannot be staged; both cases need a failing write"
	if err := ses.Write(prompt.answer); err != nil && !ses.HasExited() {
		// gomutants:disable-next-line RETURN_ERROR_NIL,ERRORF_WRAP reason="reached only by a failing write to a live child pty, which a test cannot stage"
		return false, fmt.Errorf("answer a learn prompt: %w", err)
	}
	*offset = answeredAt
	return false, nil
}

// completeLearnPrompt returns the prompt of the earliest marker in segment that
// is followed by its answer suffix, reporting false while none is complete. The
// earliest marker is the question the output is in, so an earlier incomplete
// question keeps the read there even when a later prompt is complete; two
// prompts sharing a marker (the egress lock's dialog and the ordinary apply
// prompt) are told apart by their answer default's suffix.
func completeLearnPrompt(segment string, prompts []learnPrompt) (learnPrompt, bool) {
	visible := driver.MarkerText(segment)
	earliest := len(visible)
	for _, prompt := range prompts {
		index := strings.Index(visible, driver.MarkerText(prompt.marker))
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="two distinct prompt markers cannot start at the same index, so <= selects the same first prompt"
		if index >= 0 && index < earliest {
			earliest = index
		}
	}
	// A prompt marker the earliest search never found cannot match here: an
	// unseen marker yields -1, and the earliest match is below the segment end.
	for _, prompt := range prompts {
		index := strings.Index(visible, driver.MarkerText(prompt.marker))
		if index == earliest &&
			strings.Contains(visible[index:], driver.MarkerText(prompt.suffix)) {
			return prompt, true
		}
	}
	return learnPrompt{}, false
}

// launcherExitTimeout bounds the wait for a launcher to reap after its exit
// prompt. A Context can shorten it through LauncherExitWait for host-side tests.
const launcherExitTimeout = time.Second

func waitLauncherExit(ses *driver.Session, wait time.Duration) error {
	code, err := ses.WaitExit(wait)
	if err != nil {
		return fmt.Errorf("the launcher did not exit after the exit prompt: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("the launcher exited %d, want 0", code)
	}
	return nil
}

// StepAssertSecretHostQuestionShown requires the session output to show at
// least one secret host question and each question to name the stub host.
func StepAssertSecretHostQuestionShown() Step {
	return AsCheck(Step{Name: "the secret host question named the stub host", Run: func(c *Context) error {
		ses, sessionErr := session(c)
		if sessionErr != nil {
			return sessionErr
		}
		host, hostErr := contextStubHost(c)
		if hostErr != nil {
			return hostErr
		}
		if err := requireSecretHostQuestionNamesStubHost(driver.MarkerText(string(ses.Output())), host); err != nil {
			return fmt.Errorf("%w; output: %s", err, ses.OutputTail())
		}
		return nil
	}})
}

// secretHostQuestionShown reports whether output shows the applier's secret
// host question up to its answer suffix, so a partly read prompt is not judged.
func secretHostQuestionShown(output string) bool {
	_, ok := completeLearnPrompt(output, []learnPrompt{secretHostPrompt})
	return ok
}

// StepAssertNoSecretHostQuestionShown requires the session output to show no
// secret host question. On a run the #1525 copy-off gate governs, the provider
// config the harness reads is what the launcher itself provisions into the home,
// so the learned credential's host is an endpoint the launcher provisioned, one
// host #1550's secret host gate trusts without asking; a host the session's own
// config named would still be asked about.
func StepAssertNoSecretHostQuestionShown() Step {
	return AsCheck(Step{Name: "the copy-off save asks no secret host question", Run: func(c *Context) error {
		ses, sessionErr := session(c)
		if sessionErr != nil {
			return sessionErr
		}
		if secretHostQuestionShown(driver.MarkerText(string(ses.Output()))) {
			return fmt.Errorf(
				"the launcher asked a secret host question under the copy-off; output: %s",
				ses.OutputTail(),
			)
		}
		return nil
	}})
}

// requireSecretHostQuestionNamesStubHost requires at least one secret host
// question in output and that each names the stub host.
func requireSecretHostQuestionNamesStubHost(output, expectedHost string) error {
	needle := driver.MarkerText(secretHostQuestionMarker)
	parts := strings.Split(driver.MarkerText(output), needle)
	if len(parts) < 2 {
		return errors.New("no secret host question appeared")
	}
	for _, afterMarker := range parts[1:] {
		prompt, _, _ := strings.Cut(afterMarker, "?")
		if !strings.HasSuffix(prompt, driver.MarkerText(`for "`+expectedHost+`"`)) {
			return fmt.Errorf("the secret host question did not name the stub host %q: %s", expectedHost, prompt)
		}
	}
	return nil
}

// StepAssertLearnSessionPending asserts the project state records a learning
// session with a baseline and names a capture that exists on disk. A run that
// recorded no session, or a Later/Discard answer that consumed or dropped it,
// fails here rather than leaving later assertions to pass on absent state.
func StepAssertLearnSessionPending() Step {
	return Step{Name: "a learning session with its capture is recorded for review", Run: func(c *Context) error {
		path, err := journeyStateFile(c)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		var document struct {
			Learn *state.LearnSession `yaml:"learn"`
		}
		if err = yaml.Unmarshal(data, &document); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		if document.Learn == nil {
			return fmt.Errorf("%s records no learning session", path)
		}
		record := document.Learn
		if record.HomeVolume == "" {
			return fmt.Errorf("the recorded learning session names no home volume: %s", path)
		}
		if len(record.Baseline) == 0 {
			return fmt.Errorf("the recorded learning session has no baseline: %s", path)
		}
		if record.ArtefactPath == "" {
			return fmt.Errorf("the recorded learning session names no capture: %s", path)
		}
		info, err := os.Stat(record.ArtefactPath)
		if err != nil {
			return fmt.Errorf("stat the recorded learning capture %s: %w", record.ArtefactPath, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("the recorded learning capture %s is not a regular file", record.ArtefactPath)
		}
		return nil
	}}
}

// StepAssertNoLearningSessionToReview checks that a `config learn` run exits 0
// and reports that the agent has no saved learning session, so a Discard that
// kept its record fails here instead of being reviewed.
func StepAssertNoLearningSessionToReview() Step {
	return AsCheck(Step{Name: "config learn reports no learning session to review", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		return assertNoLearningSessionReview(ses, c.Agent, c.scaled(driver.ExitSaveTimeout))
	}})
}

// assertNoLearningSessionReview waits for ses to exit 0 and requires its output
// to report that agentName has no pending learning session.
func assertNoLearningSessionReview(ses *driver.Session, agentName string, budget time.Duration) error {
	code, err := ses.WaitExit(budget)
	if err != nil {
		return fmt.Errorf("config learn did not exit: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("config learn exited %d, want 0", code)
	}
	// The process can be reaped before the reader has taken its last output.
	ses.DrainOutput(budget)
	want := "No learning session to review for " + agentName + "."
	if !strings.Contains(driver.MarkerText(string(ses.Output())), driver.MarkerText(want)) {
		return fmt.Errorf("config learn did not report %q; output: %s", want, ses.OutputTail())
	}
	return nil
}

// StepSeedLearnSession seeds the state a `config learn` replay reads: it copies
// the HomeVolume the preliminary run recorded into a fresh LearnSession, saves an
// observation naming the stub host as the session's artefact, and records both
// through the production helpers. The replay then runs as if the owning process
// were gone.
//
// The write goes through an isolated config-path resolver rooted at the
// journey's home (see withJourneyStatePaths), never the developer's real XDG
// state, and the recorded home volume is preserved so the replay does not
// discard the session as volume-recreated.
func StepSeedLearnSession() Step {
	return Step{Name: "a recorded learning session whose launcher is gone", Run: func(c *Context) error {
		if c.Stub == nil {
			return errors.New("no stub provider: StepSeedStub must run before StepSeedLearnSession")
		}
		identity, err := journeyIdentity(c)
		if err != nil {
			return err
		}
		key := state.Key{Slug: identity.CheckoutSlug, Agent: c.Agent}
		observation := channel.Observation{
			Destinations: []channel.Destination{{
				Host:     stubHost,
				Protocol: "http",
				Success:  true,
				Count:    1,
			}},
		}

		restore := withJourneyStatePaths(c.Home)
		defer restore()

		homeState, err := state.ReadState(key)
		if err != nil {
			return fmt.Errorf("read the pre-run state for %s/%s: %w", key.Slug, key.Agent, err)
		}
		if homeState.HomeVolume == "" {
			return fmt.Errorf("the preliminary run recorded no home volume for %s/%s", key.Slug, key.Agent)
		}
		artefactPath, err := channel.Save(key.Slug, learnArtefactStartedUnix, observation)
		if err != nil {
			return fmt.Errorf("save the seed artefact: %w", err)
		}
		record := state.LearnSession{
			StartedAt:    time.Unix(learnArtefactStartedUnix, 0).UTC(),
			HomeVolume:   homeState.HomeVolume,
			ArtefactPath: artefactPath,
			// The journey cannot synthesize the run's real baseline, whose
			// hashes live only in the volume.
			Baseline: nil,
		}
		if err := learn.RecordSession(key, record); err != nil {
			return fmt.Errorf("record the seed session: %w", err)
		}
		return nil
	}}
}

// StepAnswerApplyPrompts answers each of the replay's per-finding apply prompts
// with Apply ("a"), then waits for the process to exit 0. `config learn` runs
// the analysis with AcceptAll off (learn.Analyse), so the applier puts one
// Select per finding — network, secret, and the managed config — and a single
// written line only answers the first. The step taps the apply key on the quit
// cadence until the process leaves, so the finding count is not a constant the
// journey pins, and the post-answer wait reuses StepChooseExit's scaled budget.
func StepAnswerApplyPrompts() Step {
	return Step{Name: "the user applies every proposal", Run: func(c *Context) error {
		ses, sessionErr := session(c)
		if sessionErr != nil {
			return sessionErr
		}
		host, hostErr := contextStubHost(c)
		if hostErr != nil {
			return hostErr
		}
		budget := c.scaled(driver.ExitSaveTimeout)
		return answerApplyPrompts(ses, budget, host, c.quitPollInterval())
	}}
}

// answerApplyPrompts answers each new, completely read apply prompt or secret
// host question once until the process exits, and reports its exit code. It
// requires the output to show at least one per-finding apply prompt, so a replay
// that applies silently is not accepted as success.
func answerApplyPrompts(
	ses *driver.Session, budget time.Duration, expectedHost string, pollInterval time.Duration,
) error {
	offset := 0
	if err := pollUntil(budget, pollInterval, func() (bool, error) {
		return answerApplyPromptTick(ses, &offset, expectedHost)
	}, func() error {
		// The last answer can end the replay right at the deadline.
		// gomutants:disable-next-line BRANCH_IF reason="an exit landing between the last poll and the deadline is a race a test cannot stage"
		if ses.HasExited() {
			return nil
		}
		return fmt.Errorf("the replay did not exit within %s while answering the apply prompts", budget)
	}); err != nil {
		return err
	}
	code, err := ses.WaitExit(time.Second)
	// gomutants:disable-next-line BRANCH_IF reason="pollUntil returns only after the child is reaped, so the one-second WaitExit cannot time out"
	if err != nil {
		return fmt.Errorf("the replay did not exit after the apply prompts: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("the replay exited %d, want 0", code)
	}
	// gomutants:disable-next-line STATEMENT_REMOVE reason="the output flush races the exit, so a test cannot tell a drained from an undrained output"
	ses.DrainOutput(scaled(driver.QuitPressInterval))
	return verifyApplyPromptsOutput(ses, expectedHost)
}

func answerPromptsUntilExit(
	ses *driver.Session, budget time.Duration, requiredMarker string, pollInterval time.Duration,
) error {
	answer := []byte(applyFindingKey + "\n")
	answerUntilExit := func() (bool, error) {
		if ses.HasExited() {
			return true, nil
		}
		// gomutants:disable-next-line EXPRESSION_REMOVE,REMOVE_LOGICAL_NOT,BRANCH_IF reason="a write to a live child pty does not fail, and one racing the exit cannot be staged; both cases need a failing write"
		if err := ses.Write(answer); err != nil && !ses.HasExited() {
			// gomutants:disable-next-line RETURN_TRUE,RETURN_ERROR_NIL,ERRORF_WRAP reason="reached only by a failing write to a live child pty, which a test cannot stage"
			return false, fmt.Errorf("write an apply answer: %w", err)
		}
		// The next poll sees the exit.
		return false, nil
	}
	if err := pollUntil(budget, pollInterval, answerUntilExit, func() error {
		// The last answer can end the replay right at the deadline.
		// gomutants:disable-next-line BRANCH_IF reason="an exit landing between the last poll and the deadline is a race a test cannot stage"
		if ses.HasExited() {
			return nil
		}
		return fmt.Errorf("the replay did not exit within %s while answering the apply prompts", budget)
	}); err != nil {
		return err
	}
	code, err := ses.WaitExit(time.Second)
	if err != nil {
		return fmt.Errorf("the replay did not exit after the apply prompts: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("the replay exited %d, want 0", code)
	}
	// gomutants:disable-next-line STATEMENT_REMOVE reason="the output flush races the exit, so a test cannot tell a drained from an undrained output"
	ses.DrainOutput(scaled(driver.QuitPressInterval))
	if !strings.Contains(driver.MarkerText(string(ses.Output())), driver.MarkerText(requiredMarker)) {
		return fmt.Errorf(
			"the replay exited without showing %q; output: %s",
			requiredMarker,
			ses.OutputTail(),
		)
	}
	return nil
}

func answerApplyPromptTick(ses *driver.Session, offset *int, expectedHost string) (bool, error) {
	return answerPromptTick(
		ses,
		offset,
		expectedHost,
		[]learnPrompt{secretHostPrompt, lockChangePrompt, applyChangePrompt},
	)
}

func verifyApplyPromptsOutput(ses *driver.Session, expectedHost string) error {
	output := driver.MarkerText(string(ses.Output()))
	if secretHostQuestionShown(output) {
		if err := requireSecretHostQuestionNamesStubHost(output, expectedHost); err != nil {
			return fmt.Errorf("%w; output: %s", err, ses.OutputTail())
		}
	}
	if !strings.Contains(output, driver.MarkerText(applyPromptMarker)) {
		return fmt.Errorf(
			"the replay exited without showing an apply prompt; output: %s",
			ses.OutputTail(),
		)
	}
	return nil
}

// StepAssertLearnArtefactGone asserts the isolated learn-artefact directory
// holds no artefact, so a consumed replay deleted the capture it loaded. An
// absent directory passes: a replay that never saved one leaves none, and the
// deletion is a no-op on a missing path.
func StepAssertLearnArtefactGone() Step {
	return AsCheck(Step{Name: "the learn artefact is deleted", Run: func(c *Context) error {
		identity, err := journeyIdentity(c)
		if err != nil {
			return err
		}
		dir := filepath.Join(
			c.Home, isolatedStateDir, launcherConfigDirName, isolatedLearnDirName, identity.CheckoutSlug,
		)
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", dir, err)
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				return fmt.Errorf("the replay left the learn artefact %s behind", filepath.Join(dir, entry.Name()))
			}
		}
		return nil
	}})
}

// StepAssertSessionCleared asserts the project's state file records no learning
// session, so an owning-process-free replay cleared its record after analysis.
func StepAssertSessionCleared() Step {
	return AsCheck(Step{Name: "the learn session record is cleared", Run: func(c *Context) error {
		path, err := journeyStateFile(c)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		var document struct {
			Learn *struct{} `yaml:"learn"`
		}
		if err := yaml.Unmarshal(data, &document); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		if document.Learn != nil {
			return fmt.Errorf("the learn session record is still present in %s", path)
		}
		return nil
	}})
}

// StepAssertStubObserved checks that a saved learn artefact under the
// journey's isolated state names the stub's advertised host, so the turn went
// through the learn observation proxy. It reads the artefact while the exit
// prompt holds the launcher open (the after-run deletes it once answered), and
// names every host it saw, so a route the proxy sees under another name is
// diagnosable.
func StepAssertStubObserved() Step {
	return AsCheck(Step{Name: "the learn proxy observed the stub's host", Run: func(c *Context) error {
		host, err := contextStubHost(c)
		if err != nil {
			return err
		}
		return observedHostProblem(journeyLearnDir(c), host)
	}})
}

// StepAssertCredentialAttributed checks that a saved learn artefact names the
// harness's credential as the one whose real value the stub's host received. It
// must run before the exit prompt is answered, which deletes the artefact.
func StepAssertCredentialAttributed() Step {
	return AsCheck(
		Step{Name: "the learn proxy attributed the real credential to the stub's host", Run: func(c *Context) error {
			host, err := contextStubHost(c)
			if err != nil {
				return err
			}
			learn, err := learnFacts(c)
			if err != nil {
				return err
			}
			return attributionProblem(journeyLearnDir(c), host, learn.CredentialEnvVar)
		}},
	)
}

// attributionProblem reports why no learn artefact under learnDir attributes
// envVar's real value to host.
func attributionProblem(learnDir, host, envVar string) error {
	observations, err := learnObservations(learnDir)
	if err != nil {
		return err
	}
	var attributed []channel.Attribution
	for _, observation := range observations {
		for _, entry := range observation.Attribution {
			if entry.Host == host && entry.Credential == envVar && entry.SawReal {
				return nil
			}
			attributed = append(attributed, entry)
		}
	}
	return fmt.Errorf("no attribution of %s's real value to %q (saw %+v)", envVar, host, attributed)
}

// StepSeedStubSecret configures the stub's key as a host secret the stub may
// receive. The harness's own config in the VM holds the same key in plain text,
// as it does before a learned secret replaces it, so the real value crosses the
// observation proxy and matches a secret the session ran with.
func StepSeedStubSecret() Step {
	return Step{Name: "the host configures the harness's key as a secret for the stub", Run: func(c *Context) error {
		host, err := contextStubHost(c)
		if err != nil {
			return err
		}
		learn, err := learnFacts(c)
		if err != nil {
			return err
		}
		return envsecret.WriteSecretSpec(
			filepath.Join(c.Home, isolatedConfigDir, launcherConfigDirName),
			learn.CredentialEnvVar,
			envsecret.SecretSpec{Value: stubProviderAPIKey, Hosts: []string{host}},
		)
	}}
}

// StepRemoveStubSecret removes the host declaration StepSeedStubSecret wrote,
// after the session has started with it. The run keeps the secret it loaded,
// but the after-run decides the learned binding against the host state at apply
// time: an identical declaration is reused and a different one refused, so the
// journey clears it to learn the observed binding as a new secret.
func StepRemoveStubSecret() Step {
	return Step{Name: "the host removes the secret declaration the session started with", Run: func(c *Context) error {
		learn, err := learnFacts(c)
		if err != nil {
			return err
		}
		return envsecret.RemoveSecretSpec(
			filepath.Join(c.Home, isolatedConfigDir, launcherConfigDirName),
			learn.CredentialEnvVar,
		)
	}}
}

// contextStubHost is the host the journey's stub advertises.
func contextStubHost(c *Context) (string, error) {
	if c.Stub == nil {
		return "", errors.New("no stub provider on the context; seed it first")
	}
	addr, err := url.Parse(c.Stub.Addr())
	if err != nil || addr.Hostname() == "" {
		return "", fmt.Errorf("stub address %q is not a URL with a host", c.Stub.Addr())
	}
	return addr.Hostname(), nil
}

// journeyLearnDir holds the learn artefacts of the journey's isolated state.
func journeyLearnDir(c *Context) string {
	return filepath.Join(c.Home, isolatedStateDir, launcherConfigDirName, isolatedLearnDirName)
}

// observedHostProblem reports why no learn artefact under learnDir holds an
// answered request to host. An accepted CONNECT tunnel is none: the proxy records
// it before it dials and without seeing what it carries.
func observedHostProblem(learnDir, host string) error {
	observations, err := learnObservations(learnDir)
	if err != nil {
		return err
	}
	var observed []channel.Destination
	for _, observation := range observations {
		for _, destination := range observation.Destinations {
			if destination.Host == host && destination.Protocol != channel.ConnectProtocol &&
				destination.Success && !destination.Denied {
				return nil
			}
			observed = append(observed, destination)
		}
	}
	return fmt.Errorf("the saved observation names no answered request to %q (saw %+v)", host, observed)
}

// learnObservations loads the learn artefacts under learnDir, of which there
// must be at least one.
func learnObservations(learnDir string) ([]channel.Observation, error) {
	artefacts, err := filepath.Glob(filepath.Join(learnDir, "*", "*.json"))
	if err != nil {
		return nil, fmt.Errorf("glob learn artefacts under %s: %w", learnDir, err)
	}
	if len(artefacts) == 0 {
		return nil, fmt.Errorf("the run saved no learn artefact under %s", learnDir)
	}
	var observations []channel.Observation
	for _, path := range artefacts {
		observation, err := channel.Load(path)
		if err != nil {
			return nil, fmt.Errorf("load observation %s: %w", path, err)
		}
		observations = append(observations, observation)
	}
	return observations, nil
}

// StepSeedExposedLoginKey stores a plain-text key in the harness's login store,
// over the stub seeds: it adds the key field to the seeded file (claude-code's
// ~/.claude.json carries its onboarding state) or starts the file with it.
func StepSeedExposedLoginKey() Step {
	return Step{Name: "the harness's login store holds a plain-text API key", Run: func(c *Context) error {
		store, ok := exposedLoginKeys[c.Agent]
		if !ok {
			return fmt.Errorf("no exposed login key store is recorded for %s", c.Agent)
		}
		seeds := stubSeeds(c)
		document := map[string]any{}
		if seeded, ok := seeds.HomeManifest[store.path]; ok {
			if err := json.Unmarshal([]byte(seeded), &document); err != nil {
				return fmt.Errorf("parse the seeded %s: %w", store.path, err)
			}
		}
		document[store.field] = exposedLoginKeyValue
		seeds = seeds.Merge(driver.Seeds{HomeManifest: map[string]string{store.path: mustJSON(document)}})
		return seeds.Apply(c.Home, "")
	}}
}

// StepAssertExposedLoginKeyMoved checks that the saved proposal moved the key
// into the per-slug scope: an env secret for the provider's host and, where
// the harness reads the key from its store, a keep-login home: entry that
// provisions the store with the secret's placeholder.
func StepAssertExposedLoginKeyMoved() Step {
	return AsCheck(Step{Name: "the per-slug scope holds the key as a secret", Run: func(c *Context) error {
		dir, err := journeyScopeDir(c)
		if err != nil {
			return err
		}
		store := exposedLoginKeys[c.Agent]
		if err := assertSecretScope(dir, scopeExpectation{
			envVar: store.envVar, value: exposedLoginKeyValue, hosts: []string{store.host},
			configKeys: nil, placeholder: false,
		}); err != nil {
			return err
		}
		if !store.provisioned {
			return nil
		}
		return provisionedStoreDeclared(dir, store)
	}})
}

// provisionedStoreDeclared checks dir's config for the store's keep-login home:
// entry and its host copy for the secret's placeholder, without the key.
func provisionedStoreDeclared(dir string, store exposedLoginKey) error {
	config, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		return fmt.Errorf("read the per-slug config: %w", err)
	}
	if !strings.Contains(string(config), store.path) || !strings.Contains(string(config), "keep-login: true") {
		return fmt.Errorf("the per-slug config does not provision %s with keep-login:\n%s", store.path, config)
	}
	// The pattern is a fixed, valid glob, so Glob cannot fail on it.
	copies, _ := filepath.Glob(filepath.Join(dir, "home", "*"))
	if len(copies) != 1 {
		return fmt.Errorf("want one provisioned store under %s/home, got %v", dir, copies)
	}
	return holdsPlaceholderNotKey(copies[0], store)
}

// holdsPlaceholderNotKey checks that the file at path holds the secret's
// placeholder and not the plain-text key.
func holdsPlaceholderNotKey(path string, store exposedLoginKey) error {
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return placeholderNotKey(string(content), store)
}

// placeholderNotKey checks text for the secret's placeholder and against the key.
func placeholderNotKey(text string, store exposedLoginKey) error {
	if strings.Contains(text, exposedLoginKeyValue) {
		return fmt.Errorf("the store still holds the plain-text key: %s", text)
	}
	if !strings.Contains(text, "${"+store.envVar+"}") {
		return fmt.Errorf("the store does not hold the ${%s} placeholder: %s", store.envVar, text)
	}
	return nil
}

// StepAssertProvisionedLoginStore checks, in the VM, that the launcher now
// provisions the store with the placeholder in place of the plain-text key: a
// shell client provisions the home on connecting. A harness that reads the key
// from its environment has no store to check.
func StepAssertProvisionedLoginStore() Step {
	return AsCheck(Step{Name: "the VM's login store holds the placeholder, not the key", Run: func(c *Context) error {
		store := exposedLoginKeys[c.Agent]
		if !store.provisioned {
			return nil
		}
		code, ses, err := runInShell(c, "cat ~/"+store.path)
		if err != nil || code != 0 {
			return fmt.Errorf("read ~/%s in the VM (exit %d): %w", store.path, code, err)
		}
		return placeholderNotKey(driver.StripANSI(ses.Output()), store)
	}})
}
