//deadcode:ignore reason="test support: referenced only by _test.go files"
package guesthelpertest

import (
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
)

// ExecKey returns the MockSandbox Exec key (command plus direct argv) that the
// production helper call uses for req.
func ExecKey(req guest.HTTPRequest) string {
	return guest.HelperPath + " " + strings.Join(guesthelper.HTTPArgs(req), " ")
}
