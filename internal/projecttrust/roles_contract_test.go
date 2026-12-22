package projecttrust

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/termio"
)

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

type minimalApprovalUI struct{}

func (minimalApprovalUI) IsInteractive() bool { return false }
func (minimalApprovalUI) Select(string, []termio.Choice, string) (string, error) {
	return "", nil
}

var _ approvalUI = minimalApprovalUI{}

func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(approvalUI, string, Decision) error](Approve)
}
