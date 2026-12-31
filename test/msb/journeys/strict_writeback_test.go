package journeys

import (
	"errors"
	"testing"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestStepTurnOffCompactionAndAddAskedProviderReportsTheShellFailure(t *testing.T) {
	t.Parallel()
	failure := errors.New("no shell")
	step := stepTurnOffCompactionAndAddAskedProviderWithRunner(func(*Context, string) (int, *driver.Session, error) {
		return 0, nil, failure
	})
	if err := step.Run(&Context{TB: t}); !errors.Is(err, failure) {
		t.Errorf("error = %v", err)
	}
}

func TestStepAssertStrictWriteBackInNewHomeFailsWhenConfigIsMissing(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		exitCode int
		wantErr  bool
	}{
		"saved config with a fresh home": {exitCode: 0},
		"missing config or reused home":  {exitCode: 1, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var command string
			step := stepAssertStrictWriteBackInNewHomeWithRunner(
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
				" && test -f " + shellQuote(strictWriteBackGuestConfig) +
				" && grep -Eq " + shellQuote(compactionOffPattern) + " " + shellQuote(strictWriteBackGuestConfig)
			wantCommand += " && ! grep -Fq " + shellQuote(
				"websearch",
			) + " " + shellQuote(
				strictWriteBackGuestConfig,
			)
			if command != wantCommand {
				t.Errorf("guest config check = %q, want %q", command, wantCommand)
			}
		})
	}
}
