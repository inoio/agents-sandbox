//deadcode:ignore reason="test support: referenced only by _test.go files"
package guesthelpertest

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

// ExecKey returns the MockSandbox Exec key (command plus direct argv) that the
// production helper call uses for req.
func ExecKey(req guest.HTTPRequest) string {
	return guest.HelperPath + " " + strings.Join(guesthelper.HTTPArgs(req), " ")
}

// IncludedResponse returns the helper's result for a request with Include set
// that the server answered with status and body.
func IncludedResponse(status int, body string) msb.ShellResult {
	return msbtest.NewTestResult(true, guest.ExitOK, fmt.Sprintf(
		"HTTP/1.1 %d %s\r\nContent-Length: %d\r\n\r\n%s", status, http.StatusText(status), len(body), body,
	), "", nil)
}
