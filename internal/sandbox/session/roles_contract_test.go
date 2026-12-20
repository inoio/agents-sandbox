package session

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/prepare"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

var (
	_ UI = struct {
		termio.Logger
		termio.Prompter
		termio.SpinnerFactory
		termio.Streams
	}{}
	_ promptUI = struct {
		termio.Logger
		termio.Prompter
	}{}
	_ attachUI = struct {
		termio.Logger
		termio.Prompter
		termio.Streams
	}{}
	_ func(context.Context, options.RunOptions, bool, prepare.UI) (preparedSandbox, error) = prepareSandbox
)

func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(context.Context, options.RunOptions, options.Mode, UI) error](Run)
	assertAssignable[func(context.Context, options.RunOptions, options.Mode, UI) error](Shell)
	assertAssignable[func(context.Context, state.Key, msb.Sandbox, termio.Logger)](reapOnLastClient)
	assertAssignable[func(*interruptGuard, promptUI) promptUI]((*interruptGuard).promptingUI)
}
