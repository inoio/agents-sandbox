package session

import (
	"context"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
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
	_ func(context.Context, options.RunOptions, bool, prepare.UI) (*prepare.Session, error) = prepareSandbox
)

func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(context.Context, options.RunOptions, options.Mode, UI) error](Run)
	assertAssignable[func(context.Context, options.RunOptions, options.Mode, UI) error](Shell)
	assertAssignable[func(context.Context, state.Key, msb.Sandbox, termio.Logger)](reapOnLastClient)
	assertAssignable[func(*interruptGuard, promptUI) promptUI]((*interruptGuard).promptingUI)
	assertAssignable[func(
		context.Context, agent.Resolved, state.Key, msb.Sandbox, options.RunOptions, resourceSupervision,
		promptUI, int, time.Duration, bool,
	) error](runServeOnly)
	assertAssignable[func(
		context.Context, agent.Resolved, state.Key, msb.Sandbox, promptUI, int, time.Duration, bool, bool,
		options.RunOptions, resourceSupervision,
	) error](runServeOnlySession)
	assertAssignable[func(
		context.Context, state.Key, msb.Sandbox, string, string, attachUI, resourceSupervision,
		options.RunOptions, ...string,
	) error](runAttach)
	assertAssignable[func(
		context.Context, *interruptGuard, state.Key, msb.Sandbox, string, string, attachUI,
		resourceSupervision, options.RunOptions, ...string,
	) error](runGuardedAttach)
	assertAssignable[func(
		context.Context, learnSession, *prepare.Session, options.RunOptions, termio.Logger,
	) (string, error)](captureRunBaseline)
	assertAssignable[func(
		context.Context, state.Key, msb.Sandbox, termio.Logger, func(error) bool, agent.Resolved,
		func(agent.Resolved) error,
	) error](withClientSession)
	assertAssignable[func(learnSession, string, termio.Logger)](reportTakenOverSession)
}
