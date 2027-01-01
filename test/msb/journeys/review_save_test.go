package journeys

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

const reviewCompletePromptTail = "Apply this change?\n  a) Apply - write the proposed change\n  s) Skip - leave it unchanged\n"

func TestReviewSaveJourneyReviewsSettingsAndKeyProposal(t *testing.T) {
	t.Parallel()
	journey := reviewSaveJourney
	if journey.Name != "review-and-save" {
		t.Fatalf("journey name = %q, want review-and-save", journey.Name)
	}
	if diff := cmp.Diff([]string{claudeCodeAgentName}, journey.Harnesses); diff != "" {
		t.Fatalf("harnesses (-want +got):\n%s", diff)
	}
	if !journey.LearnMode {
		t.Fatal("the review-and-save journey is not marked as a learn-mode journey")
	}
	if _, exempted := Exemptions[journey.Name][claudeCodeAgentName]; exempted {
		t.Error("review-and-save still exempts claude-code")
	}

	steps := journey.Steps
	exposedKeySeed := stepIndex(journey, StepSeedExposedLoginKey().Name)
	launch := stepIndex(journey, StepLaunch("run", "--learn").Name)
	model := stepIndex(journey, StepRunClaudeCommand("/model "+claudeSaveModel, `"model": "`+claudeSaveModel+`"`).Name)
	effort := stepIndex(
		journey,
		StepRunClaudeCommand("/effort "+claudeSaveEffort, `"effortLevel": "`+claudeSaveEffort+`"`).Name,
	)
	quit := stepIndex(journey, StepQuit().Name)
	chooseReview := stepIndex(journey, StepChooseExitReview().Name)
	answerReview := stepIndex(journey, StepAnswerReview(
		reviewProposal{label: "save the changed settings", marker: claudeSettingsProposalMarker},
		reviewProposal{label: "move the login key into a secret", marker: claudeExposedKeyProposalMarker},
	).Name)
	settingsSaved := stepIndex(journey, StepAssertClaudeSettingsSaved().Name)
	noCredential := stepIndex(journey, StepAssertNoLearnedCredential(exposedLoginKeyValue).Name)
	for name, index := range map[string]int{
		"seed exposed key": exposedKeySeed, "launch": launch, "model": model, "effort": effort,
		"quit": quit, "choose review": chooseReview, "answer review": answerReview,
		"settings saved": settingsSaved, "no credential": noCredential,
	} {
		if index < 0 {
			t.Fatalf("journey is missing the %s step: %v", name, steps)
		}
	}
	if exposedKeySeed >= launch || launch >= model || model >= effort || effort >= quit ||
		quit >= chooseReview || chooseReview >= answerReview || answerReview >= settingsSaved ||
		settingsSaved >= noCredential {
		t.Fatalf(
			"step order seed=%d launch=%d model=%d effort=%d quit=%d choose=%d answer=%d saved=%d no-cred=%d is not the expected sequence",
			exposedKeySeed,
			launch,
			model,
			effort,
			quit,
			chooseReview,
			answerReview,
			settingsSaved,
			noCredential,
		)
	}
	if claudeSettingsProposalMarker != "the session authored .claude/settings.json" ||
		claudeExposedKeyProposalMarker != "An API key is stored in plain text in ~/.claude.json" {
		t.Errorf(
			"proposal markers = %q and %q, want the settings and login-key evidence summaries",
			claudeSettingsProposalMarker,
			claudeExposedKeyProposalMarker,
		)
	}
}

func TestStepChooseExitReviewAnswersReviewAndSave(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(
		t, t.TempDir(), nil, "sh", "-c", `read choice && [ "$choice" = r ] || exit 7; exit 0`,
	)
	if err := StepChooseExitReview().Run(&Context{TB: t, Session: ses}); err != nil {
		t.Fatalf("StepChooseExitReview: %v", err)
	}
	code, err := ses.WaitExit(3 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("child exited %d (%v), want 0", code, err)
	}
}

func TestStepChooseExitReviewNeedsASession(t *testing.T) {
	t.Parallel()
	if err := StepChooseExitReview().Run(&Context{TB: t}); err == nil ||
		!strings.Contains(err.Error(), "no session") {
		t.Fatalf("StepChooseExitReview without a session = %v, want the missing-session error", err)
	}
}

func TestStepAnswerReviewAcceptsOneProposalAndDeclinesAnother(t *testing.T) {
	t.Parallel()
	script := reviewPromptScript(
		claudeExposedKeyProposalMarker+" on the home volume.\n",
		"read key && [ \"$key\" = s ] || exit 4; ",
		"Save the session's changes to settings.json?\nSave:\nmodel\neffortLevel\n",
		"read selection && [ \"$selection\" = a ] || exit 5; exit 0",
	)
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	step := StepAnswerReview(
		reviewProposal{label: "save the changed settings", marker: claudeSettingsProposalMarker},
		reviewProposal{label: "move the login key into a secret", marker: claudeExposedKeyProposalMarker},
	)
	wantName := "the user accepts the proposal to save the changed settings and declines the proposal to move the login key into a secret"
	if step.Name != wantName {
		t.Errorf("step name = %q, want %q", step.Name, wantName)
	}
	if err := step.Run(&Context{TB: t, Session: ses}); err != nil {
		t.Fatalf("StepAnswerReview: %v", err)
	}
}

func TestStepAnswerReviewNeedsASession(t *testing.T) {
	t.Parallel()
	step := StepAnswerReview(
		reviewProposal{label: "a", marker: "marker-a"},
		reviewProposal{label: "b", marker: "marker-b"},
	)
	if err := step.Run(&Context{TB: t}); err == nil || !strings.Contains(err.Error(), "no session") {
		t.Fatalf("StepAnswerReview without a session = %v, want the missing-session error", err)
	}
}

func TestStepAnswerReviewReportsFailureBeforeAProposal(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "exit 0")
	step := StepAnswerReview(
		reviewProposal{label: "settings", marker: claudeSettingsProposalMarker},
		reviewProposal{label: "login key", marker: claudeExposedKeyProposalMarker},
	)
	if err := step.Run(&Context{TB: t, Session: ses}); err == nil ||
		!strings.Contains(err.Error(), "exited before the review showed") {
		t.Fatalf("StepAnswerReview before a proposal = %v, want the exited-before-proposal error", err)
	}
}

func TestAnswerReviewProposalsWaitsForANewPromptAfterThePreviousAnswer(t *testing.T) {
	t.Parallel()
	const (
		marker       = "the repeated proposal"
		firstAnswer  = "first-answer"
		secondAnswer = "second-answer"
	)
	script := reviewPromptScript(
		marker+"\n",
		"read first && [ \"$first\" = "+firstAnswer+" ] || exit 4; sleep 0.02; ",
		marker+"\n",
		"read second && [ \"$second\" = "+secondAnswer+" ] || exit 5; exit 0",
	)
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	if err := answerReviewProposals(ses, []reviewDecision{
		{proposal: reviewProposal{label: "first", marker: marker}, answer: firstAnswer},
		{proposal: reviewProposal{label: "second", marker: marker}, answer: secondAnswer},
	}, 3*time.Second); err != nil {
		t.Fatalf("answerReviewProposals: %v", err)
	}

	// The process can be reaped before the reader has taken its last output.
	ses.DrainOutput(3 * time.Second)
	output := driver.StripANSI(ses.Output())
	secondPromptAt := strings.LastIndex(output, marker)
	secondAnswerAt := strings.LastIndex(output, secondAnswer)
	if secondPromptAt < 0 || secondAnswerAt < secondPromptAt {
		t.Fatalf("the second answer appeared before its fresh prompt: %q", output)
	}
}

func TestAnswerReviewProposalsFailsWhenTheProcessExitsBeforeAProposal(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "exit 0")
	err := answerReviewProposals(ses, []reviewDecision{
		{proposal: reviewProposal{label: "settings", marker: claudeSettingsProposalMarker}, answer: applyFindingKey},
		{proposal: reviewProposal{label: "login key", marker: claudeExposedKeyProposalMarker}, answer: skipFindingKey},
	}, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "exited before the review showed") ||
		!strings.Contains(err.Error(), "settings, login key") {
		t.Fatalf("err = %v, want the exited-before-proposal failure naming both proposals", err)
	}
}

func TestWaitForReviewPromptReturnsNoIndexWhenTheProcessExitsBeforeAProposal(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "exit 0")
	index, err := waitForReviewPrompt(ses, []reviewDecision{
		{proposal: reviewProposal{label: "settings", marker: claudeSettingsProposalMarker}, answer: applyFindingKey},
	}, 0, 3*time.Second)
	if err == nil || !strings.Contains(err.Error(), "exited before the review showed") {
		t.Fatalf("waitForReviewPrompt error = %v, want the exited-before-proposal error", err)
	}
	if index != -1 {
		t.Errorf("waitForReviewPrompt index = %d, want -1 when no proposal matched", index)
	}
}

func TestWaitForReviewPromptReturnsNoIndexWhenThePromptTimesOut(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "sleep 5")
	index, err := waitForReviewPrompt(ses, []reviewDecision{
		{proposal: reviewProposal{label: "settings", marker: claudeSettingsProposalMarker}, answer: applyFindingKey},
	}, 0, 20*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "no review prompt for settings appeared") {
		t.Fatalf("waitForReviewPrompt error = %v, want the missing-prompt timeout", err)
	}
	if index != -1 {
		t.Errorf("waitForReviewPrompt index = %d, want -1 when no prompt appeared", index)
	}
}

func TestAnswerReviewProposalsReportsANonZeroExit(t *testing.T) {
	t.Parallel()
	script := reviewPromptScript(
		"settings prompt "+claudeSettingsProposalMarker+"\n",
		"read first; ",
		"login key prompt "+claudeExposedKeyProposalMarker+"\n",
		"read second; exit 3",
	)
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	err := answerReviewProposals(ses, []reviewDecision{
		{proposal: reviewProposal{label: "settings", marker: claudeSettingsProposalMarker}, answer: applyFindingKey},
		{proposal: reviewProposal{label: "login key", marker: claudeExposedKeyProposalMarker}, answer: skipFindingKey},
	}, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "exited 3 after the review") {
		t.Fatalf("err = %v, want the non-zero exit failure", err)
	}
}

func TestAnswerReviewProposalsReportsAnExtraProposal(t *testing.T) {
	t.Parallel()
	script := reviewPromptScript(
		"settings prompt "+claudeSettingsProposalMarker+"\n",
		"read first; ",
		"login key prompt "+claudeExposedKeyProposalMarker+"\n",
		"read second; printf 'an extra proposal\\nApply this change?\\n  a) Apply\\n  s) Skip\\n'; read third",
	)
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	decisions := []reviewDecision{
		{proposal: reviewProposal{label: "settings", marker: claudeSettingsProposalMarker}, answer: applyFindingKey},
		{proposal: reviewProposal{label: "login key", marker: claudeExposedKeyProposalMarker}, answer: skipFindingKey},
	}
	if err := answerReviewDecisions(ses, decisions, 5*time.Second); err != nil {
		t.Fatalf("answer decisions: %v", err)
	}
	err := waitForReviewExit(ses, 20*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "did not exit after the review") {
		t.Fatalf("err = %v, want the exit wait to fail on the unanswered proposal", err)
	}
	if errors.Unwrap(err) == nil {
		t.Error("the exit-wait error does not preserve its cause")
	}
}

func TestAnswerReviewProposalsReportsAMissingProposal(t *testing.T) {
	t.Parallel()
	script := reviewPromptScript(
		"settings prompt "+claudeSettingsProposalMarker+"\n",
		"read first; ",
		"something else entirely\n",
		"while read line; do :; done",
	)
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	err := answerReviewProposals(ses, []reviewDecision{
		{proposal: reviewProposal{label: "settings", marker: claudeSettingsProposalMarker}, answer: applyFindingKey},
		{proposal: reviewProposal{label: "login key", marker: claudeExposedKeyProposalMarker}, answer: skipFindingKey},
	}, time.Second)
	if err == nil || !strings.Contains(err.Error(), "no review prompt for login key appeared") {
		t.Fatalf("err = %v, want the missing-proposal timeout", err)
	}
}

func TestReviewPromptShownRequiresTheProposalAndItsChoices(t *testing.T) {
	t.Parallel()
	complete := "preface\n" + claudeSettingsProposalMarker + "\n" + reviewCompletePromptTail
	for name, test := range map[string]struct {
		output string
		want   bool
	}{
		"complete prompt":       {complete, true},
		"no marker":             {reviewCompletePromptTail, false},
		"marker only":           {claudeSettingsProposalMarker + "\n", false},
		"no apply question":     {claudeSettingsProposalMarker + "\n  a) Apply\n  s) Skip\n", false},
		"no apply choice":       {claudeSettingsProposalMarker + "\nApply this change?\n  s) Skip\n", false},
		"no skip choice":        {claudeSettingsProposalMarker + "\nApply this change?\n  a) Apply\n", false},
		"choices before marker": {"Apply this change?\n  a) Apply\n  s) Skip\n" + claudeSettingsProposalMarker, false},
		"an escaped render": {
			"the \x1b[1Csession\x1b[1C authored\x1b[1C.claude/settings.json\n" +
				"Apply\x1b[1Cthis\x1b[1Cchange?\n  a)\x1b[1CApply\n  s)\x1b[1CSkip\n",
			true,
		},
	} {
		if got := reviewPromptShown(test.output, claudeSettingsProposalMarker); got != test.want {
			t.Errorf("%s: reviewPromptShown = %t, want %t", name, got, test.want)
		}
	}
}

func TestPendingProposalLabelsNamesEachPendingProposal(t *testing.T) {
	t.Parallel()
	pending := []reviewDecision{
		{proposal: reviewProposal{label: "settings", marker: "a"}, answer: applyFindingKey},
		{proposal: reviewProposal{label: "login key", marker: "b"}, answer: skipFindingKey},
	}
	if got := pendingProposalLabels(pending); got != "settings, login key" {
		t.Errorf("pendingProposalLabels = %q, want %q", got, "settings, login key")
	}
}

// reviewPromptScript builds a shell script that prints markerText as a complete
// apply prompt, then runs answer after printing markerText, for each pair.
func reviewPromptScript(marker, answer, secondMarker, secondAnswer string) string {
	return "printf '%s\\n%s' " + shellQuote(marker) + " " + shellQuote(reviewCompletePromptTail) +
		" && " + answer + "printf '%s\\n%s' " + shellQuote(secondMarker) + " " +
		shellQuote(reviewCompletePromptTail) + " && " + secondAnswer
}

func TestStepAnswerReviewReportsAMissingSelectionAndANonZeroExit(t *testing.T) {
	t.Parallel()
	accepted := reviewProposal{label: "save the changed settings", marker: claudeSettingsProposalMarker}
	declined := reviewProposal{label: "move the login key into a secret", marker: claudeExposedKeyProposalMarker}
	t.Run("missing selection", func(t *testing.T) {
		script := reviewPromptScript(
			claudeExposedKeyProposalMarker+" on the home volume.\n",
			"read key && [ \"$key\" = s ] || exit 4; ",
			"something else\n", "exit 0",
		)
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
		err := StepAnswerReview(accepted, declined).Run(&Context{TB: t, Session: ses})
		if err == nil || !strings.Contains(err.Error(), "no managed-config selection for save the changed settings") {
			t.Fatalf("err = %v, want the missing-selection failure", err)
		}
		if errors.Unwrap(err) == nil {
			t.Error("the missing-selection error does not preserve its cause")
		}
	})
	t.Run("non-zero exit", func(t *testing.T) {
		t.Parallel()
		selection := "Save the session's changes to " + claudeSaveManagedFile +
			"?\nSave:\nmodel\neffortLevel\n"
		script := reviewPromptScript(
			claudeExposedKeyProposalMarker+" on the home volume.\n",
			"read key && [ \"$key\" = s ] || exit 4; ",
			selection,
			"read selection && [ \"$selection\" = a ] || exit 5; exit 5",
		)
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
		err := StepAnswerReview(accepted, declined).Run(&Context{TB: t, Session: ses})
		if err == nil || !strings.Contains(err.Error(), "exited 5 after the review") {
			t.Fatalf("err = %v, want the non-zero exit failure", err)
		}
	})
}
