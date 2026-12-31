package journeys

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The evidence summaries that identify the two proposals the journey reviews:
// the strict write-back of the session's changed claude-code settings, and the
// move of the plain-text login key into an env secret.
const (
	claudeSettingsProposalMarker   = "the session authored .claude/settings.json"
	claudeExposedKeyProposalMarker = "An API key is stored in plain text in ~/.claude.json"
	applyChoiceMarker              = "a) Apply"
	skipChoiceMarker               = "s) Skip"
)

// reviewProposal identifies one proposal by a marker in its apply prompt and a
// label for the step name.
type reviewProposal struct {
	label  string
	marker string
}

// reviewDecision answers one pending proposal with the review key ("a" to
// accept, "s" to decline).
type reviewDecision struct {
	proposal reviewProposal
	answer   string
}

// StepChooseExitReview answers the learn exit prompt with "Review and save".
// The launcher then puts each proposal to the user, which StepAnswerReview
// answers before the process exits.
func StepChooseExitReview() Step {
	return Step{Name: "the user answers the exit prompt with Review and save", Run: func(c *Context) error {
		if _, err := session(c); err != nil {
			return err
		}
		return writeLine(c, exitReviewKey)
	}}
}

// StepAnswerReview accepts the managed-config selection, skips the login-key
// proposal, then waits for the launcher to exit 0.
func StepAnswerReview(accepted, declined reviewProposal) Step {
	decisions := []reviewDecision{{proposal: declined, answer: skipFindingKey}}
	return Step{
		Name: "the user accepts the proposal to " + accepted.label + " and declines the proposal to " + declined.label,
		Run: func(c *Context) error {
			ses, err := session(c)
			if err != nil {
				return err
			}
			budget := c.scaled(driver.ExitSaveTimeout)
			if err := answerReviewDecisions(ses, decisions, budget); err != nil {
				return err
			}
			if err := answerManagedConfigSelection(ses, accepted, budget); err != nil {
				return err
			}
			return waitForReviewExit(ses, budget)
		},
	}
}

// answerReviewProposals answers each decision's proposal prompt and waits for
// the process to exit 0. It waits for a prompt by its marker before writing,
// so an answer is not sent before the prompt reads it, and requires the prompt
// to show the Apply and Skip choices.
func answerReviewProposals(ses *driver.Session, decisions []reviewDecision, budget time.Duration) error {
	if err := answerReviewDecisions(ses, decisions, budget); err != nil {
		return err
	}
	return waitForReviewExit(ses, budget)
}

func answerReviewDecisions(ses *driver.Session, decisions []reviewDecision, budget time.Duration) error {
	pending := slices.Clone(decisions)
	offset := 0
	for len(pending) > 0 {
		index, err := waitForReviewPrompt(ses, pending, offset, budget)
		if err != nil {
			return err
		}
		decision := pending[index]
		answeredAt := len(ses.Output())
		// gomutants:disable-next-line EXPRESSION_REMOVE,REMOVE_LOGICAL_NOT,BRANCH_IF reason="a write to a live child pty does not fail, and one racing the exit cannot be staged; both cases need a failing write"
		if err := ses.Write([]byte(decision.answer + "\n")); err != nil {
			// gomutants:disable-next-line RETURN_TRUE,RETURN_ERROR_NIL,ERRORF_WRAP reason="reached only by a failing write to a live child pty, which a test cannot stage"
			return fmt.Errorf("answer the proposal %q: %w", decision.proposal.label, err)
		}
		offset = answeredAt
		pending = append(pending[:index], pending[index+1:]...)
	}
	return nil
}

func answerManagedConfigSelection(ses *driver.Session, proposal reviewProposal, budget time.Duration) error {
	if err := waitForSaveSelection(
		ses,
		1,
		[]string{claudeSaveManagedFile, "model", "effortLevel"},
		budget,
	); err != nil {
		return fmt.Errorf("no managed-config selection for %s: %w", proposal.label, err)
	}
	// gomutants:disable-next-line BRANCH_IF reason="a write to a live child pty does not fail, and one racing the exit cannot be staged; both cases need a failing write"
	if err := ses.Write([]byte(saveSelectionAcceptKey + "\n")); err != nil {
		return fmt.Errorf("accept the managed-config selection: %w", err)
	}
	return nil
}

func waitForReviewExit(ses *driver.Session, budget time.Duration) error {
	code, err := ses.WaitExit(budget)
	if err != nil {
		return fmt.Errorf("the launcher did not exit after the review: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("the launcher exited %d after the review, want 0", code)
	}
	return nil
}

// waitForReviewPrompt waits until output from offset shows one pending
// proposal's apply prompt and returns its index in pending. It reports a
// process that exits first, or a timeout naming the pending proposals.
func waitForReviewPrompt(
	ses *driver.Session, pending []reviewDecision, offset int, timeout time.Duration,
) (int, error) {
	var index int
	exited := false
	err := pollUntil(timeout, stubPollInterval, func() (bool, error) {
		if ses.HasExited() {
			exited = true
			return true, nil
		}
		output := string(ses.Output()[offset:])
		for candidate, decision := range pending {
			if reviewPromptShown(output, decision.proposal.marker) {
				index = candidate
				return true, nil
			}
		}
		return false, nil
	}, func() error {
		return fmt.Errorf(
			"no review prompt for %s appeared within %s; output: %s",
			pendingProposalLabels(pending),
			timeout,
			ses.OutputTail(),
		)
	})
	if exited {
		return -1, fmt.Errorf(
			"the launcher exited before the review showed %s: %s",
			pendingProposalLabels(pending),
			ses.ExitStatus(),
		)
	}
	if err != nil {
		return -1, err
	}
	return index, nil
}

// reviewPromptShown reports whether output shows marker followed by the
// complete apply prompt with its Apply and Skip choices.
func reviewPromptShown(output, marker string) bool {
	visible := driver.MarkerText(output)
	index := strings.Index(visible, driver.MarkerText(marker))
	if index < 0 {
		return false
	}
	prompt := visible[index:]
	return strings.Contains(prompt, driver.MarkerText(applyPromptMarker)) &&
		strings.Contains(prompt, driver.MarkerText(applyChoiceMarker)) &&
		strings.Contains(prompt, driver.MarkerText(skipChoiceMarker))
}

// pendingProposalLabels names the proposals still waiting for an answer.
func pendingProposalLabels(pending []reviewDecision) string {
	labels := make([]string, len(pending))
	for index, decision := range pending {
		labels[index] = decision.proposal.label
	}
	return strings.Join(labels, ", ")
}

// reviewSaveJourney is J4: "Review and save" presents the managed-config
// selection and the login-key proposal. The user accepts the preselected
// settings and declines the key move, so only the settings reach the per-slug
// scope.
var reviewSaveJourney = Journey{
	Name:      "review-and-save",
	Harnesses: []string{claudeCodeAgentName},
	LearnMode: true,
	// The stub listens on the host.
	Network: hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("reviewsave")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepConfigureLauncherEnv()),
		And(StepSeedExposedLoginKey()),
		When(StepLaunch("run", "--learn")),
		When(StepAcceptHostCopyGate()),
		And(StepAnswerHomeVolumeOffer()),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		When(StepRunClaudeCommand("/model "+claudeSaveModel, `"model": "`+claudeSaveModel+`"`)),
		And(StepRunClaudeCommand("/effort "+claudeSaveEffort, `"effortLevel": "`+claudeSaveEffort+`"`)),
		And(StepQuit()),
		And(StepChooseExitReview()),
		And(StepAnswerReview(
			reviewProposal{label: "save the changed settings", marker: claudeSettingsProposalMarker},
			reviewProposal{label: "move the login key into a secret", marker: claudeExposedKeyProposalMarker},
		)),
		Then(StepAssertClaudeSettingsSaved()),
		And(StepAssertNoLearnedCredential(exposedLoginKeyValue)),
	},
}
