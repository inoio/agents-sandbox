package runtime

import (
	"fmt"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/docslink"
)

// CheckSocketPathLength refuses a private home under which no sandbox can
// start because its socket paths would exceed the platform's limit. Mock msb
// clients bind no sockets.
func CheckSocketPathLength() error {
	if !runtimeClientIsReal() {
		return nil
	}
	// microsandbox binds under the home's symlink-resolved path, so that is
	// what the budget measures.
	return checkSocketPathLength(configpaths.ResolveBoundHome(PrivateHome()), configpaths.UnixSocketPathCapacity)
}

func checkSocketPathLength(home string, capacity int) error {
	socketPathLength := len(home) + len(configpaths.LongestSandboxSocketSuffix)
	if socketPathLength < capacity {
		return nil
	}
	// An XDG_DATA_HOME long enough to hold a fitting home appends
	// /agents-sandbox/msb, independent of which home was refused.
	longestDataHome := capacity - 1 - len(configpaths.LongestSandboxSocketSuffix) - len("/agents-sandbox/msb")
	return fmt.Errorf(
		"the microsandbox runtime home %s is too long: its sandbox sockets need %d bytes, and Unix socket "+
			"paths on this platform must be shorter than %d bytes\n"+
			"  Set XDG_DATA_HOME to an absolute path of at most %d bytes, in a directory you own that is not "+
			"cleaned up. Data under the current home stays there.\n"+
			"  Docs: %s",
		home, socketPathLength, capacity, longestDataHome,
		docslink.SectionURL("troubleshooting", "sandbox-runtime-socket-path-is-too-long"),
	)
}
