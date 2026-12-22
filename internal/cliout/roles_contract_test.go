package cliout

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/termio"
)

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

var _ listUI = struct {
	termio.Output
	termio.Logger
}{}

func TestPrintListRoleSurface(_ *testing.T) {
	assertAssignable[func(listUI, Mode, []string, string, Printer[string]) error](PrintList[string])
}
