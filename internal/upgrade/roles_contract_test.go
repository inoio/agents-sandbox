package upgrade

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/termio"
)

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

type minimalPromptUI struct {
	termio.Logger
	termio.Prompter
}

var _ promptUI = minimalPromptUI{}

func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(promptUI, string, string) promptAction](prompt)
}
