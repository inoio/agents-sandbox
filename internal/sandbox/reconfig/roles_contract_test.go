package reconfig

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/termio"
)

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

var (
	_ UI = struct {
		termio.Logger
		termio.Prompter
	}{}
	_ termio.Prompter = struct {
		termio.Prompter
	}{}
)

func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(context.Context, UI, *Plan, int, []Change) (ApplyActions, error)](ResolveReconfig)
	assertAssignable[func(termio.Prompter, []Change, int) (string, error)](PromptA)
	assertAssignable[func(termio.Prompter, []Change, int) (string, error)](PromptB)
}
