package journeys

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func notifyContext(t *testing.T) *Context {
	t.Helper()
	return &Context{
		TB: t, Root: t.TempDir(), Home: t.TempDir(), Binary: "agents-sandbox",
		Agent: opencode2AgentName, Harness: opencode2Harness,
	}
}

// showNotification appends one record to notifier's log, as the fake notifier
// does when the launcher runs it.
func showNotification(t *testing.T, notifier *HostNotifier, notification DesktopNotification) {
	t.Helper()
	record := notification.Title + "\t" + notification.Body
	if runtime.GOOS == "darwin" {
		record = "display notification " + appleQuoted(notification.Body) +
			" with title " + appleQuoted(notification.Title)
	}
	file, err := os.OpenFile(notifier.log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(record + "\n"); err != nil {
		t.Fatal(err)
	}
}

func TestStepFakeDesktopNotifierPutsTheNextLaunchsNotifierFirstOnPath(t *testing.T) {
	t.Parallel()
	c := notifyContext(t)
	for _, label := range []string{"first", "second"} {
		if err := StepFakeDesktopNotifier(label).Run(c); err != nil {
			t.Fatalf("StepFakeDesktopNotifier(%q): %v", label, err)
		}
	}
	first, second := c.Notifiers["first"], c.Notifiers["second"]
	if first == nil || second == nil || first.dir == second.dir {
		t.Fatalf("notifiers = %+v, want one per label in its own dir", c.Notifiers)
	}
	_, environment, _ := launcherInvocation(c, []string{runCommand}, nil)
	resolved, err := lookPathIn(hostNotifyCommand(runtime.GOOS), environment)
	if err != nil || filepath.Dir(resolved) != second.dir {
		t.Errorf(
			"the launch resolves the notifier to %q (%v), want the latest label's in %s",
			resolved,
			err,
			second.dir,
		)
	}
}

func TestLauncherInvocationLeavesPathAloneWithoutAFakeNotifier(t *testing.T) {
	t.Parallel()
	c := notifyContext(t)
	_, environment, _ := launcherInvocation(c, []string{runCommand}, nil)
	for _, entry := range environment {
		if strings.HasPrefix(entry, "PATH=") && strings.Contains(entry, c.Home) {
			t.Errorf("PATH = %q, want no fake notifier dir from the journey's home", entry)
		}
	}
}

func TestStepAssertNotifiedWaitsForTheWantedNotification(t *testing.T) {
	t.Parallel()
	c := notifyContext(t)
	if err := StepFakeDesktopNotifier("client").Run(c); err != nil {
		t.Fatal(err)
	}
	notifier := c.Notifiers["client"]
	done := DesktopNotification{Title: notifyDoneTitle, Body: "The agent finished."}
	go func() {
		//testenv:allow the notification arrives while the step waits
		time.Sleep(5 * time.Millisecond)
		showNotification(t, notifier, DesktopNotification{Title: "unrelated", Body: "x"})
		showNotification(t, notifier, done)
	}()

	if err := stepAssertNotified(20 * time.Millisecond).Run(c); err != nil {
		t.Fatalf("a shown done: %v", err)
	}
	err := stepAssertNotified(20 * time.Millisecond).Run(c)
	if err == nil || !strings.Contains(err.Error(), notifyDoneTitle) {
		t.Errorf("a done already taken by the previous check: error = %v, want a timeout naming the wanted title", err)
	}
}

func TestStepAssertNotifiedNamesWhatTheNotifierShowedInstead(t *testing.T) {
	t.Parallel()
	c := notifyContext(t)
	if err := StepFakeDesktopNotifier("client").Run(c); err != nil {
		t.Fatal(err)
	}
	showNotification(t, c.Notifiers["client"], DesktopNotification{Title: notifyErrorTitle, Body: "in session 'other'"})

	err := stepAssertNotified(20 * time.Millisecond).Run(c)
	if err == nil || !strings.Contains(err.Error(), notifyErrorTitle) {
		t.Errorf("error = %v, want one naming the notification shown instead", err)
	}
	if err := StepAssertNotified("unknown", notifyDoneTitle).Run(c); err == nil {
		t.Error("an unknown notifier label: got no error")
	}
}

func TestStepAssertNoNotificationFailsOnAnyNotification(t *testing.T) {
	t.Parallel()
	c := notifyContext(t)
	if err := StepFakeDesktopNotifier("quiet").Run(c); err != nil {
		t.Fatal(err)
	}
	if StepAssertNoNotification("quiet").Kind != Check {
		t.Error("StepAssertNoNotification is not a check")
	}
	step := stepAssertNoNotification("quiet", 0)
	if err := step.Run(c); err != nil {
		t.Errorf("no notification shown: %v", err)
	}
	go func() {
		//testenv:allow the notification arrives while the step settles
		time.Sleep(10 * time.Millisecond)
		showNotification(t, c.Notifiers["quiet"], DesktopNotification{Title: notifyInputTitle, Body: "late"})
	}()
	if err := stepAssertNoNotification("quiet", 50*time.Millisecond).Run(c); err == nil ||
		!strings.Contains(err.Error(), notifyInputTitle) {
		t.Errorf("a notification shown during the settle: error = %v, want one naming it", err)
	}
	showNotification(t, c.Notifiers["quiet"], DesktopNotification{Title: notifyDoneTitle, Body: "b"})
	if err := step.Run(c); err == nil || !strings.Contains(err.Error(), notifyDoneTitle) {
		t.Errorf("a shown notification: error = %v, want one naming it", err)
	}
}

func TestStepScriptQuestionArmsTheAdaptersQuestionCall(t *testing.T) {
	t.Parallel()
	stub := &armingStub{}
	c := notifyContext(t)
	c.Stub = stub
	if err := StepScriptQuestion("Proceed?").Run(c); err != nil {
		t.Fatal(err)
	}
	if stub.call.Name != "question" {
		t.Fatalf("armed call = %+v, want opencode2's question tool", stub.call)
	}
	var arguments struct {
		Questions []struct {
			Question string `json:"question"`
			Header   string `json:"header"`
			Options  []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := json.Unmarshal([]byte(stub.call.Arguments), &arguments); err != nil {
		t.Fatalf("arguments %q: %v", stub.call.Arguments, err)
	}
	if len(arguments.Questions) != 1 || arguments.Questions[0].Question != "Proceed?" ||
		arguments.Questions[0].Header == "" || len(arguments.Questions[0].Options) == 0 ||
		arguments.Questions[0].Options[0].Label == "" || arguments.Questions[0].Options[0].Description == "" {
		t.Errorf("arguments = %+v, want one question with a header and a described option", arguments)
	}

	c.Harness = Harness{}
	if err := StepScriptQuestion("Proceed?").Run(c); err == nil {
		t.Error("an adapter without a QuestionCall: got no error")
	}
	if err := StepScriptQuestion("Proceed?").Run(&Context{Harness: opencode2Harness}); err == nil {
		t.Error("no stub on the context: got no error")
	}
}

type failingStub struct {
	fakeStubProvider

	failures *int
}

func (f failingStub) EndTurnFailures() { *f.failures-- }

func (f failingStub) ScriptTurnFailure() { *f.failures++ }

func TestStepScriptTurnFailureArmsTheStub(t *testing.T) {
	t.Parallel()
	failures := 0
	c := notifyContext(t)
	c.Stub = failingStub{failures: &failures}
	if err := StepScriptTurnFailure().Run(c); err != nil || failures != 1 {
		t.Errorf("StepScriptTurnFailure = %v, armed %d failures; want one", err, failures)
	}
	if err := StepEndTurnFailures().Run(c); err != nil || failures != 0 {
		t.Errorf("StepEndTurnFailures = %v, %d failures left; want none", err, failures)
	}
	if err := StepScriptTurnFailure().Run(notifyContext(t)); err == nil {
		t.Error("no stub on the context: got no error")
	}
}

func TestStepAnswerQuestionWaitsForTheQuestionThenPressesEnter(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	script := "#!/bin/sh\nsleep 0.02\nprintf 'Journeys question?\\n'\nIFS= read -r answer\n" +
		"[ -z \"$answer\" ] || exit 93\nIFS= read -r next\n[ \"$next\" = end ] || exit 94\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	c := notifyContext(t)
	c.Root, c.Project, c.Binary = root, root, binary
	c.TimeoutFactor = shortStepBudget(t)
	launchClient(c, []string{"shell"}, nil)

	if err := stepAnswerQuestion(5 * time.Second).Run(c); err != nil {
		t.Fatal(err)
	}
	// A second Enter would reach the launcher ahead of this line.
	if err := c.Session.Write([]byte("end\r")); err != nil {
		t.Fatal(err)
	}
	if code, err := c.Session.WaitExit(5 * time.Second); err != nil || code != 0 {
		t.Errorf("launcher exit = %d, %v; want one Enter to answer the question; output: %s",
			code, err, c.Session.OutputTail())
	}
}

func TestNotifyChecksReportAnUnreadableNotifier(t *testing.T) {
	t.Parallel()
	c := notifyContext(t)
	if err := StepFakeDesktopNotifier("client").Run(c); err != nil {
		t.Fatal(err)
	}
	writeLog(t, c.Notifiers["client"], "not a notification record\n")
	for name, step := range map[string]Step{
		"notified":        stepAssertNotified(100 * time.Millisecond),
		"no notification": stepAssertNoNotification("client", 0),
	} {
		if err := step.Run(c); err == nil || !strings.Contains(err.Error(), "the notifier recorded") {
			t.Errorf("%s: error = %v, want the unreadable record named", name, err)
		}
	}
	if err := stepAssertNoNotification("unknown", 0).Run(c); err == nil {
		t.Error("no notification from an unknown notifier label: got no error")
	}
}

func TestStepFakeDesktopNotifierReportsWhereItCannotWrite(t *testing.T) {
	t.Parallel()
	c := notifyContext(t)
	c.Home = filepath.Join(t.TempDir(), "home-file")
	if err := os.WriteFile(c.Home, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := StepFakeDesktopNotifier("client").Run(c)
	if !errors.Is(err, syscall.ENOTDIR) || !strings.Contains(err.Error(), "create the fake desktop notifier's dir") {
		t.Errorf("a home that is a file: error = %v, want the dir creation named, wrapping its cause", err)
	}

	c = notifyContext(t)
	taken := filepath.Join(c.Home, "host-notifier-client", hostNotifyCommand(runtime.GOOS))
	if err := os.MkdirAll(taken, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := StepFakeDesktopNotifier("client").Run(c); err == nil {
		t.Error("a notifier command path taken by a directory: got no error")
	}
	if _, ok := c.Notifiers["client"]; ok || c.Notifier != nil {
		t.Errorf("a failed fake notifier was registered: %+v", c.Notifiers)
	}
}

func TestStepAnswerQuestionFailsWithoutTheQuestion(t *testing.T) {
	t.Parallel()
	if err := stepAnswerQuestion(time.Second).Run(notifyContext(t)); err == nil {
		t.Error("no session: got no error")
	}
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nIFS= read -r answer\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	c := notifyContext(t)
	c.Root, c.Project, c.Binary = root, root, binary
	launchClient(c, []string{"shell"}, nil)
	if err := stepAnswerQuestion(30 * time.Millisecond).Run(c); err == nil {
		t.Error("a question never shown: got no error")
	}
}

func TestStepEndTurnFailuresNeedsTheStub(t *testing.T) {
	t.Parallel()
	if err := StepEndTurnFailures().Run(notifyContext(t)); err == nil {
		t.Error("no stub on the context: got no error")
	}
}

func TestStepAnswerQuestionFailsWhileTheDialogKeepsPainting(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	script := "#!/bin/sh\nprintf 'Journeys question?\\n'\nwhile :; do printf .; sleep 0.005; done\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	c := notifyContext(t)
	c.Root, c.Project, c.Binary = root, root, binary
	c.TimeoutFactor = 0.05
	launchClient(c, []string{"shell"}, nil)
	defer c.Session.Close()

	if err := stepAnswerQuestion(50 * time.Millisecond).Run(c); err == nil ||
		!strings.Contains(err.Error(), "did not settle") {
		t.Errorf("a dialog that never settles: error = %v, want did not settle", err)
	}
}

func TestAnimatedDialogSettleDefaultsToTwoSeconds(t *testing.T) {
	t.Parallel()
	if animatedDialogSettleDefault != 2*time.Second {
		t.Fatalf("animatedDialogSettleDefault = %s, want 2s", animatedDialogSettleDefault)
	}
	if got := (&Context{}).animatedDialogSettle(); got != 2*time.Second {
		t.Fatalf("animatedDialogSettle() = %s, want 2s", got)
	}
}

func TestPressEnterOnDialogWaitsForAnimatedDialog(t *testing.T) {
	t.Parallel()
	const settle = 50 * time.Millisecond
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	script := "#!/bin/sh\nprintf 'Journeys question?\\n'\nwhile :; do printf .; sleep 0.05; done &\n" +
		"painter=$!\nIFS= read -r answer\nkill $painter\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	c := notifyContext(t)
	c.Root, c.Project, c.Binary = root, root, binary
	c.TimeoutFactor = shortStepBudget(t)
	c.AnimatedDialogSettle = settle
	c.Harness.Drive.AnimatedDialog = true
	launchClient(c, []string{"shell"}, nil)
	defer c.Session.Close()

	if err := c.Session.WaitForMarker("Journeys question?", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := pressEnterOnDialog(c, c.Session, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(started); waited < settle {
		t.Errorf("answered after %s, want the dialog to get %s to open", waited, settle)
	}
	if code, err := c.Session.WaitExit(5 * time.Second); err != nil || code != 0 {
		t.Errorf("launcher exit = %d, %v; output: %s", code, err, c.Session.OutputTail())
	}
}

func TestStepAnswerQuestionConfirmsOnTheReviewScreen(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	script := "#!/bin/sh\nprintf 'Journeys question?\\n'\nIFS= read -r answer\nprintf 'Review answers\\n'\n" +
		"IFS= read -r confirmation\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	c := notifyContext(t)
	c.Root, c.Project, c.Binary = root, root, binary
	c.TimeoutFactor = shortStepBudget(t)
	c.Harness.Drive.AnswerReviewMarker = "Review answers"
	launchClient(c, []string{"shell"}, nil)
	defer c.Session.Close()

	if err := stepAnswerQuestion(5 * time.Second).Run(c); err != nil {
		t.Fatal(err)
	}
	if code, err := c.Session.WaitExit(5 * time.Second); err != nil || code != 0 {
		t.Errorf("launcher exit = %d, %v; want a second Enter; output: %s", code, err, c.Session.OutputTail())
	}
}

func TestStepAnswerQuestionFailsWithoutTheReviewScreen(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	script := "#!/bin/sh\nprintf 'Journeys question?\\n'\nIFS= read -r answer\nIFS= read -r confirmation\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	c := notifyContext(t)
	c.Root, c.Project, c.Binary = root, root, binary
	c.TimeoutFactor = shortStepBudget(t)
	c.Harness.Drive.AnswerReviewMarker = "Review answers"
	launchClient(c, []string{"shell"}, nil)
	defer c.Session.Close()

	budget := c.scaled(dialogSettle) + 100*time.Millisecond
	err := stepAnswerQuestion(budget).Run(c)
	if err == nil || !strings.Contains(err.Error(), "Review answers") {
		t.Errorf("a review screen never shown: error = %v, want the missing Review answers marker", err)
	}
}

func TestClaudeCodeAsksThroughItsQuestionTool(t *testing.T) {
	t.Parallel()
	call := claudeCodeHarness.Drive.QuestionCall("Proceed?")

	if call.Name != "AskUserQuestion" || !strings.Contains(call.Arguments, `"question":"Proceed?"`) {
		t.Errorf("call = %+v", call)
	}
}

func TestHarnessesAskThroughTheirQuestionTools(t *testing.T) {
	t.Parallel()
	for name, tool := range map[string]string{
		codexAgentName:       "request_user_input",
		grokAgentName:        "ask_user_question",
		kimiAgentName:        "AskUserQuestion",
		mistralVibeAgentName: "ask_user_question",
		qwenAgentName:        "ask_user_question",
	} {
		call := Harnesses[name].Drive.QuestionCall("Proceed?")
		if call.Name != tool || !strings.Contains(call.Arguments, `"question":"Proceed?"`) {
			t.Errorf("%s: call = %+v", name, call)
		}
	}
}

func stepAssertNotified(budget time.Duration) Step {
	const label, title = "client", notifyDoneTitle
	name := "the " + label + " notifier shows " + strconv.Quote(title)
	return AsCheck(Step{Name: name, Run: func(c *Context) error {
		return assertNotified(c, label, title, budget)
	}})
}

func stepAnswerQuestion(budget time.Duration) Step {
	const question = "Journeys question?"
	return Step{Name: "the user answers " + strconv.Quote(question), Run: func(c *Context) error {
		return answerQuestion(c, question, budget)
	}}
}
