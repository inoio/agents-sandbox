package journeys

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestClaudeSavedSettingsProblemRequiresTheModelAndItsEffort(t *testing.T) {
	t.Parallel()
	saved := `{"model":"claude-opus-5-5","modelSettings":{"claude-opus-5-5":{"effortLevel":"high"}}}`
	require.NoError(t, claudeSavedSettingsProblem(map[string]string{"a/claude/settings.json": saved}))

	for name, test := range map[string]struct{ content, want string }{
		"another model":  {`{"model":"sonnet"}`, `model "sonnet"`},
		"no effort":      {`{"model":"claude-opus-5-5"}`, `effort "" for claude-opus-5-5`},
		"not a settings": {``, "parse the managed settings"},
	} {
		err := claudeSavedSettingsProblem(map[string]string{"a/claude/settings.json": test.content})

		require.ErrorContains(t, err, test.want, name)
	}
	var syntax *json.SyntaxError
	require.ErrorAs(t, claudeSavedSettingsProblem(map[string]string{}), &syntax)
	require.Error(t, claudeSavedSettingsProblem(map[string]string{"a/claude/other.json": saved}))
}

func TestStepAssertClaudeSettingsInNewHomeFailsWhenSettingsAreMissing(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		exitCode int
		wantErr  bool
	}{
		"saved settings with a fresh home": {exitCode: 0},
		"missing settings or reused home":  {exitCode: 1, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var command string
			step := stepAssertClaudeSettingsInNewHomeWithRunner(
				func(_ *Context, got string) (int, *driver.Session, error) {
					command = got
					return test.exitCode, &driver.Session{}, nil
				},
			)

			err := step.Run(&Context{TB: t})

			if (err != nil) != test.wantErr {
				t.Errorf("step error = %v, want error %v", err, test.wantErr)
			}
			wantCommand := "test ! -e " + shellQuote(oldHomeSentinelPath) +
				" && test -f " + shellQuote(claudeGuestSettings) +
				" && grep -qF " + shellQuote(`"model": "`+claudeSaveModel+`"`) +
				" " + shellQuote(claudeGuestSettings) +
				" && grep -qF " + shellQuote(`"effortLevel": "`+claudeSaveEffort+`"`) +
				" " + shellQuote(claudeGuestSettings)
			if command != wantCommand {
				t.Errorf("guest settings check = %q, want %q", command, wantCommand)
			}
		})
	}
}

func TestStepRunClaudeCommandRetriesUntilTheShellCheckSucceeds(t *testing.T) {
	t.Parallel()
	const (
		command = "/model saved"
		saved   = `"model": "saved"`
	)
	ses := claudeCommandSession(t)
	c := &Context{TB: t, Session: ses}
	var gotContext *Context
	var checks []string
	step := stepRunClaudeCommandWithRunner(command, saved,
		func(got *Context, check string) (int, *driver.Session, error) {
			gotContext = got
			checks = append(checks, check)
			if len(checks) == 1 {
				return 1, nil, nil
			}
			return 0, nil, nil
		},
		slashCommandTiming{attempts: 1, effectWait: 2 * stubPollInterval},
	)

	if err := step.Run(c); err != nil {
		t.Fatalf("StepRunClaudeCommand: %v", err)
	}
	if gotContext != c {
		t.Errorf("shell check context = %p, want the journey context %p", gotContext, c)
	}
	wantCheck := "grep -qF " + shellQuote(saved) + " " + claudeGuestSettings
	if len(checks) != 2 || checks[0] != wantCheck || checks[1] != wantCheck {
		t.Errorf("shell checks = %q, want two checks %q", checks, wantCheck)
	}
	if code, err := ses.WaitExit(3 * time.Second); err != nil || code != 0 {
		t.Errorf("fake harness exited %d (%v), want 0", code, err)
	}
}

func TestStepRunClaudeCommandReportsShellCheckFailures(t *testing.T) {
	t.Parallel()
	const (
		command = "/model saved"
		saved   = `"model": "saved"`
	)
	failure := errors.New("shell check failed")
	step := stepRunClaudeCommandWithRunner(command, saved,
		func(*Context, string) (int, *driver.Session, error) {
			return 1, nil, failure
		},
		slashCommandTiming{attempts: 1},
	)
	c := &Context{TB: t, Session: claudeCommandSession(t)}

	err := step.Run(c)

	if !errors.Is(err, failure) {
		t.Errorf("StepRunClaudeCommand error = %v, want the shell check failure", err)
	}
}

func TestStepRunClaudeCommandReportsWhenTheSettingNeverAppears(t *testing.T) {
	t.Parallel()
	const (
		command = "/model saved"
		saved   = `"model": "saved"`
	)
	step := stepRunClaudeCommandWithRunner(command, saved,
		func(*Context, string) (int, *driver.Session, error) { return 1, nil, nil },
		slashCommandTiming{attempts: 1},
	)
	c := &Context{TB: t, Session: claudeCommandSession(t)}

	err := step.Run(c)

	if err == nil || !strings.Contains(err.Error(), "did not save") {
		t.Errorf("StepRunClaudeCommand error = %v, want the unsaved-setting error", err)
	}
}

func claudeCommandSession(t *testing.T) *driver.Session {
	t.Helper()
	return driver.MustStartUnderPTY(
		t, t.TempDir(), nil, "sh", "-c", `IFS= read -r line && [ "$line" = "/model saved" ]`,
	)
}

func TestSubmitUntilEffectiveStopsWhenTheEffectAppearsDuringPolling(t *testing.T) {
	t.Parallel()
	recorder := &writeRecorder{}
	checks := 0
	timing := slashCommandTiming{attempts: 1, effectWait: 3 * stubPollInterval}

	done, err := submitUntilEffective(recorder, "/effort high", timing, func() (bool, error) {
		checks++
		return checks == 2, nil
	})

	if err != nil || !done {
		t.Fatalf("submit = %v, %v", done, err)
	}
	if got, want := recorder.written, "\x15/effort high\r"; got != want {
		t.Errorf("written = %q, want %q", got, want)
	}
	if checks != 2 {
		t.Errorf("checks = %d, want the effect checked until the second poll", checks)
	}
}

func TestSubmitUntilEffectiveUsesTheClaudeCommandAttemptBudget(t *testing.T) {
	t.Parallel()
	recorder := &writeRecorder{}
	checks := 0

	done, err := submitUntilEffective(
		recorder,
		"/model x",
		slashCommandTiming{attempts: slashCommandAttempts},
		func() (bool, error) {
			checks++
			return false, nil
		},
	)

	if err != nil || done {
		t.Fatalf("submit = %v, %v; want not done", done, err)
	}
	if got := strings.Count(recorder.written, "/model x"); got != 5 {
		t.Errorf("typed %d times, want 5", got)
	}
	if checks != 5 {
		t.Errorf("checks = %d, want 5", checks)
	}
}

func TestSubmitUntilEffectiveReportsFailures(t *testing.T) {
	t.Parallel()
	failure := errors.New("boom")
	timing := slashCommandTiming{attempts: 2}
	never := func() (bool, error) { return false, nil }

	done, err := submitUntilEffective(
		&writeRecorder{}, "/x", timing, func() (bool, error) { return false, failure },
	)
	if done || !errors.Is(err, failure) {
		t.Errorf("check failure = %v, %v; want false and the check error", done, err)
	}
	for _, failingWrite := range []int{1, 2} {
		done, err = submitUntilEffective(
			&writeRecorder{failOn: failingWrite, failure: failure}, "/x", timing, never,
		)
		if done || !errors.Is(err, failure) {
			t.Errorf("write %d failure = %v, %v; want false and the write error", failingWrite, done, err)
		}
	}
	done, err = submitUntilEffective(&writeRecorder{exited: true}, "/x", timing, never)
	if done || err == nil {
		t.Errorf("an exited harness returned %v, %v; want false and an error", done, err)
	}
}

func TestSubmitUntilEffectiveStopsOnTheFirstShellCheckError(t *testing.T) {
	t.Parallel()
	failure := errors.New("shell check failed once")
	checks := 0
	done, err := submitUntilEffective(
		&writeRecorder{}, "/x", slashCommandTiming{attempts: 1, effectWait: 3 * stubPollInterval},
		func() (bool, error) {
			checks++
			if checks == 1 {
				return false, failure
			}
			return false, nil
		},
	)

	if done || !errors.Is(err, failure) {
		t.Errorf("submit = %v, %v; want false and the first shell check error", done, err)
	}
	if checks != 1 {
		t.Errorf("shell checks = %d, want only the first failing check", checks)
	}
}

func TestSubmitUntilEffectiveWaitsBeforeSubmitting(t *testing.T) {
	t.Parallel()
	const submitPause = 50 * time.Millisecond
	terminal := &pauseCheckingTerminal{minimumPause: submitPause}
	done, err := submitUntilEffective(
		terminal, "/model x", slashCommandTiming{attempts: 1, submitPause: submitPause},
		func() (bool, error) { return true, nil },
	)

	if err != nil || !done {
		t.Fatalf("submit = %v, %v; want the command to take effect", done, err)
	}
	if got, want := terminal.written, "\x15/model x\r"; got != want {
		t.Errorf("written = %q, want %q", got, want)
	}
}

func TestClaudeSlashCommandWaitBudgetsArePositive(t *testing.T) {
	t.Parallel()
	if slashCommandSubmitPause <= 0 {
		t.Errorf("slash-command submit pause = %s, want a positive duration", slashCommandSubmitPause)
	}
	if slashCommandEffectWait <= 0 {
		t.Errorf("slash-command effect wait = %s, want a positive duration", slashCommandEffectWait)
	}
}

type writeRecorder struct {
	echoTerminal

	written string
	writes  int
	failOn  int
	failure error
	exited  bool
}

func (recorder *writeRecorder) Write(input []byte) error {
	recorder.writes++
	if recorder.writes == recorder.failOn {
		return recorder.failure
	}
	recorder.written += string(input)
	return nil
}

func (recorder *writeRecorder) HasExited() bool { return recorder.exited }

type pauseCheckingTerminal struct {
	writeRecorder

	minimumPause time.Duration
	commandAt    time.Time
}

func (terminal *pauseCheckingTerminal) Write(input []byte) error {
	if strings.HasPrefix(string(input), clearInputLineKey) {
		terminal.commandAt = time.Now()
	}
	if string(input) == "\r" && time.Since(terminal.commandAt) < terminal.minimumPause {
		return errors.New("slash command was submitted before the pause elapsed")
	}
	return terminal.writeRecorder.Write(input)
}
