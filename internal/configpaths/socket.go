package configpaths

import (
	"path/filepath"
	"syscall"
)

// LongestSandboxSocketSuffix is what microsandbox appends to its home for a
// sandbox's control socket, with a 24-digit hash of the sandbox name, so its
// length does not depend on the project. It follows the pinned SDK version.
const LongestSandboxSocketSuffix = "/run/sandboxes/000000000000000000000000/control.sock"

// unixSocketPathCapacity is the size of sockaddr_un's path field; microsandbox
// requires every socket path to be shorter than it.
var unixSocketAddress syscall.RawSockaddrUnix

// UnixSocketPathCapacity is the size of sockaddr_un's path field; microsandbox
// requires every socket path to be shorter than it.
const UnixSocketPathCapacity = len(unixSocketAddress.Path)

// ResolveBoundHome resolves the symlinks of path's existing ancestors and
// leaves the components below as they are: the path microsandbox binds under.
// The path itself need not exist yet.
func ResolveBoundHome(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved
	}
	// Resolution stops at "/" or ".", both of which EvalSymlinks resolves even
	// when the suffix below them is missing.
	return filepath.Join(ResolveBoundHome(filepath.Dir(path)), filepath.Base(path))
}

// SocketPathTooLong reports whether microsandbox's sandbox control sockets
// under home would exceed the platform's Unix socket path limit, measured on
// the home's symlink-resolved path.
func SocketPathTooLong(home string) bool {
	return len(ResolveBoundHome(home))+len(LongestSandboxSocketSuffix) >= UnixSocketPathCapacity
}
