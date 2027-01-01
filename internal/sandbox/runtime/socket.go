package runtime

import (
	"fmt"
	"path/filepath"
	"syscall"

	"github.com/inoio/agents-sandbox/internal/docslink"
)

// unixSocketPathCapacity is the size of sockaddr_un's path field; microsandbox
// requires every socket path to be shorter than it.
var unixSocketAddress syscall.RawSockaddrUnix

const unixSocketPathCapacity = len(unixSocketAddress.Path)

// longestSandboxSocketSuffix is what microsandbox appends to its home for a
// sandbox's control socket, with a 24-digit hash of the sandbox name, so its
// length does not depend on the project. It follows the pinned SDK version.
const longestSandboxSocketSuffix = "/run/sandboxes/000000000000000000000000/control.sock"

// CheckSocketPathLength refuses a private home under which no sandbox can
// start because its socket paths would exceed the platform's limit. Mock msb
// clients bind no sockets.
func CheckSocketPathLength() error {
	if !runtimeClientIsReal() {
		return nil
	}
	// microsandbox binds under the home's symlink-resolved path, so that is
	// what the budget measures.
	return checkSocketPathLength(resolveBoundHome(PrivateHome()), unixSocketPathCapacity)
}

// resolveBoundHome resolves the symlinks of path's existing ancestors and
// leaves the components below as they are: the path microsandbox binds under.
// The path itself need not exist yet.
func resolveBoundHome(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved
	}
	// Resolution stops at "/" or ".", both of which EvalSymlinks resolves even
	// when the suffix below them is missing.
	return filepath.Join(resolveBoundHome(filepath.Dir(path)), filepath.Base(path))
}

func checkSocketPathLength(home string, capacity int) error {
	socketPathLength := len(home) + len(longestSandboxSocketSuffix)
	if socketPathLength < capacity {
		return nil
	}
	// The home is <data home>/agents-sandbox/msb.
	dataHome := filepath.Dir(filepath.Dir(home))
	longestDataHome := capacity - 1 - len(longestSandboxSocketSuffix) - (len(home) - len(dataHome))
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
