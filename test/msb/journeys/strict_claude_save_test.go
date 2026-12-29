package journeys

import (
	"encoding/json"
	"testing"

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
	for name, test := range map[string]struct {
		exitCode int
		wantErr  bool
	}{
		"saved settings with a fresh home": {exitCode: 0},
		"missing settings or reused home":  {exitCode: 1, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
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

func TestClearedLineTerminalEmptiesTheInputLineBeforeEachWrite(t *testing.T) {
	recorder := &writeRecorder{}
	terminal := clearedLineTerminal{recorder}

	for range 2 {
		if err := terminal.Write([]byte("/effort high")); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	if got, want := recorder.written, "\x15/effort high\x15/effort high"; got != want {
		t.Errorf("written = %q, want %q", got, want)
	}
}

type writeRecorder struct {
	echoTerminal

	written string
}

func (recorder *writeRecorder) Write(input []byte) error {
	recorder.written += string(input)
	return nil
}
