package journeys

import (
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestStepChooseExitAndSaveNewProviderNeedsASession(t *testing.T) {
	t.Parallel()
	err := StepChooseExitAndSaveNewProvider().Run(&Context{TB: t})

	if err == nil || !strings.Contains(err.Error(), "no session") {
		t.Fatalf("StepChooseExitAndSaveNewProvider without a session = %v, want the missing-session error", err)
	}
}

func TestStepChooseExitAndSaveNewProviderReportsAnEarlyExit(t *testing.T) {
	t.Parallel()
	script := "read key && [ \"$key\" = " + exitReviewKey + " ] || exit 7; exit 0"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)

	err := StepChooseExitAndSaveNewProvider().Run(&Context{TB: t, Session: ses, TimeoutFactor: 0.0003, QuitPollInterval: shortQuitPollInterval})

	if err == nil || !strings.Contains(err.Error(), "the launcher exited before the managed-config selection") {
		t.Fatalf("StepChooseExitAndSaveNewProvider = %v, want the exited-before-selection error", err)
	}
}

func TestStepChooseExitAndSaveNewProviderReportsAMissingSelection(t *testing.T) {
	t.Parallel()
	script := "read key && [ \"$key\" = " + exitReviewKey + " ] || exit 7; while read line; do :; done"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)

	err := StepChooseExitAndSaveNewProvider().Run(&Context{TB: t, Session: ses, TimeoutFactor: 0.0003, QuitPollInterval: shortQuitPollInterval})

	if err == nil || !strings.Contains(err.Error(), "no managed-config selection appeared") {
		t.Fatalf("StepChooseExitAndSaveNewProvider = %v, want the missing-selection error", err)
	}
}

func TestStepChooseExitAndSaveNewProviderSwitchesAndAcceptsTheSelection(t *testing.T) {
	t.Parallel()
	script := "read key && [ \"$key\" = " + exitReviewKey + " ] || exit 4; " +
		"printf '%s\\n' " + shellQuote(saveSelectionPromptMarker+" config\\nmodel") + "; " +
		"read change && [ \"$change\" = " + saveSelectionChangeKey + " ] || exit 5; " +
		"printf 'Numbers to switch\\n'; " +
		"read numbers && [ \"$numbers\" = 1 ] || exit 6; " +
		"printf '%s\\n' " + shellQuote(saveSelectionPromptMarker+" config\\nmodel") + "; " +
		"read accept && [ \"$accept\" = " + saveSelectionAcceptKey + " ] || exit 7; exit 0"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)

	err := StepChooseExitAndSaveNewProvider().Run(&Context{
		TB: t, Session: ses, TimeoutFactor: 0.02, QuitPollInterval: shortQuitPollInterval,
	})
	if err != nil {
		t.Fatalf("StepChooseExitAndSaveNewProvider = %v", err)
	}
	if code, waitErr := ses.WaitExit(time.Second); waitErr != nil || code != 0 {
		t.Fatalf("child exited %d (%v), want 0", code, waitErr)
	}
}

func TestStepChooseExitAndSaveNewProviderReportsASelectionWithoutNumbers(t *testing.T) {
	t.Parallel()
	script := "read key && [ \"$key\" = " + exitReviewKey + " ] || exit 4; " +
		"printf '%s\\n' " + shellQuote(saveSelectionPromptMarker+" config\\nmodel") + "; " +
		"while read line; do :; done"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)

	err := StepChooseExitAndSaveNewProvider().Run(&Context{TB: t, Session: ses, TimeoutFactor: 0.0003, QuitPollInterval: shortQuitPollInterval})

	if err == nil || !strings.Contains(err.Error(), "did not ask for numbers to switch") {
		t.Fatalf("StepChooseExitAndSaveNewProvider = %v, want the missing-numbers error", err)
	}
}

func TestStepChooseExitAndSaveNewProviderReportsANonZeroExit(t *testing.T) {
	t.Parallel()
	script := "read key && [ \"$key\" = " + exitReviewKey + " ] || exit 4; " +
		"printf '%s\\n' " + shellQuote(saveSelectionPromptMarker+" config\\nmodel") + "; " +
		"read change && [ \"$change\" = " + saveSelectionChangeKey + " ] || exit 5; " +
		"printf 'Numbers to switch\\n'; " +
		"read numbers && [ \"$numbers\" = 1 ] || exit 6; " +
		"printf '%s\\n' " + shellQuote(saveSelectionPromptMarker+" config\\nmodel") + "; " +
		"read accept && [ \"$accept\" = " + saveSelectionAcceptKey + " ] || exit 7; exit 9"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)

	err := StepChooseExitAndSaveNewProvider().Run(&Context{
		TB: t, Session: ses, TimeoutFactor: 0.02, QuitPollInterval: shortQuitPollInterval,
	})

	if err == nil || !strings.Contains(err.Error(), "exited 9") {
		t.Fatalf("StepChooseExitAndSaveNewProvider = %v, want the launcher exited 9 error", err)
	}
}

func TestStepAssertNewProviderInNewHomeChecksTheSavedEndpoint(t *testing.T) {
	t.Parallel()
	for _, agent := range []string{claudeCodeAgentName, codexAgentName} {
		t.Run(agent, func(t *testing.T) {
			t.Parallel()
			var command string
			step := stepAssertNewProviderInNewHomeWithRunner(
				func(_ *Context, got string) (int, *driver.Session, error) {
					command = got
					return 0, &driver.Session{}, nil
				},
			)

			if err := step.Run(&Context{TB: t, Agent: agent}); err != nil {
				t.Fatalf("step error = %v", err)
			}
			var want string
			switch agent {
			case claudeCodeAgentName:
				path := shellQuote(claudeGuestConfig)
				want = "test ! -e " + shellQuote(oldHomeSentinelPath) + " && test -f " + path +
					" && grep -qF " + shellQuote(`"model": "`+newProviderModel+`"`) + " " + path +
					" && grep -qF " + shellQuote(`"`+claudeEnvVar+`": "${`+claudeEnvVar+`}"`) + " " + path +
					" && grep -qF " + shellQuote(`"ANTHROPIC_BASE_URL": "`+newProviderBaseURL+`"`) + " " + path +
					" && ! grep -Fq " + shellQuote(newProviderSecret) + " " + path
			case codexAgentName:
				path := shellQuote(codexGuestConfig)
				section := "sed -n " +
					shellQuote(`/^[[:space:]]*\[model_providers\.anthropic\][[:space:]]*$/,/^[[:space:]]*\[/p`) +
					" " + path
				want = "test ! -e " + shellQuote(oldHomeSentinelPath) + " && test -f " + path +
					" && grep -Eq " + shellQuote(`^model = ["']`+newProviderModel+`["']`) + " " + path +
					" && grep -Eq " + shellQuote(`^model_provider = ["']anthropic["']`) + " " + path +
					" && " + section + " | grep -Eq " +
					shellQuote(`^base_url = ["']`+newProviderBaseURLPattern+`/v1["']`) +
					" && " + section + " | grep -Eq " +
					shellQuote(`^env_key = ["']`+codexEnvVar+`["']`) +
					" && ! grep -Fq " + shellQuote(newProviderSecret) + " " + path
			}
			if diff := cmp.Diff(want, command); diff != "" {
				t.Errorf("new-home check command (-want +got):\n%s", diff)
			}
		})
	}
}
