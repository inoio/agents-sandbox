//deadcode:ignore reason="test support: referenced only by _test.go files"
package agenttest

import (
	"reflect"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
)

// IsOpencode2DaemonHealthRequest reports whether req is exactly opencode2's
// daemon health request.
func IsOpencode2DaemonHealthRequest(req guest.HTTPRequest) bool {
	a, ok := agent.Lookup("opencode2")
	if !ok {
		return false
	}
	provider, ok := agent.AsDaemonProvider(a)
	if !ok {
		return false
	}
	return reflect.DeepEqual(req, provider.DaemonHealthRequest())
}
