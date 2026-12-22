package runtimemigration

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

var _ UI = struct {
	termio.Logger
	termio.Prompter
}{}

func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(context.Context, msb.Client, UI) error](Offer)
	assertAssignable[func(UI)](ShowNotice)
}
