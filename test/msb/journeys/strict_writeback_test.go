package journeys

import (
	"errors"
	"testing"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestStepTurnOffCompactionReportsTheShellFailure(t *testing.T) {
	failure := errors.New("no shell")
	step := stepTurnOffCompactionWithRunner(func(*Context, string) (int, *driver.Session, error) {
		return 0, nil, failure
	})
	if err := step.Run(&Context{TB: t}); !errors.Is(err, failure) {
		t.Errorf("error = %v", err)
	}
}
