package learnapply

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

type minimalApplyUI struct{}

func (minimalApplyUI) IsInteractive() bool { return false }
func (minimalApplyUI) Select(string, []termio.Choice, string) (string, error) {
	return "", nil
}
func (minimalApplyUI) Confirm(string, bool) (bool, error)   { return false, nil }
func (minimalApplyUI) DiscardTypeAhead()                    {}
func (minimalApplyUI) Input(string, string) (string, error) { return "", nil }
func (minimalApplyUI) Acknowledge(string) error             { return nil }

type minimalPromptUI struct{}

func (minimalPromptUI) Select(string, []termio.Choice, string) (string, error) {
	return "", nil
}
func (minimalPromptUI) Input(string, string) (string, error) { return "", nil }
func (minimalPromptUI) DiscardTypeAhead()                    {}

var (
	_ ApplyUI  = minimalApplyUI{}
	_ promptUI = minimalPromptUI{}
	_          = ApplyOptions{UI: minimalApplyUI{}}
)

func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(promptUI, analyser.Finding, []plannedWrite) (bool, []string, error)](askApply)
}
