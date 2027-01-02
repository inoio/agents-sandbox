package learn

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

type minimalPromptUI struct {
	termio.Logger
	termio.Prompter
}

type minimalInteractiveUI struct{}

func (minimalInteractiveUI) IsInteractive() bool { return false }

type minimalExitPromptUI struct{}

func (minimalExitPromptUI) IsInteractive() bool { return false }
func (minimalExitPromptUI) DiscardTypeAhead()   {}
func (minimalExitPromptUI) Select(string, []termio.Choice, string) (string, error) {
	return "", nil
}

var (
	_ PromptUI      = minimalPromptUI{}
	_               = FinishInput{UI: minimalPromptUI{}}
	_ interactiveUI = minimalInteractiveUI{}
	_ exitPromptUI  = minimalExitPromptUI{}
)

func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(context.Context, Analysis, PromptUI, options.Mode, func(string) bool) (Summary, error)](
		Analyse,
	)
	assertAssignable[func(context.Context, PromptUI, state.Key, bool) bool](OfferUnfinished)
	assertAssignable[func(termio.Logger, Summary, string)](printSummary)
	assertAssignable[func(termio.Logger, state.Key, state.LearnSession) bool](discardUnfinished)
	assertAssignable[func(interactiveUI) bool](interactive)
	assertAssignable[func(exitPromptUI, string, bool) (string, error)](chosenExit)
}
