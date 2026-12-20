package reconfig

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/termio"
)

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

type minimalSelectUI struct{}

func (minimalSelectUI) Select(string, []termio.Choice, string) (string, error) {
	return "", nil
}

var (
	_ UI = struct {
		termio.Logger
		termio.Prompter
	}{}
	_ SelectUI = minimalSelectUI{}
)

func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(context.Context, UI, *Plan, int, []Change) (ApplyActions, error)](ResolveReconfig)
	assertAssignable[func(SelectUI, []Change, int) (string, error)](PromptA)
	assertAssignable[func(SelectUI, []Change, int) (string, error)](PromptB)
}
