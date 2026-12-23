package guesthelper

import (
	"context"
	"fmt"
	"os"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
)

// Chmod applies mode's permission bits to every path through the guest helper
// as root.
func Chmod(ctx context.Context, sb msb.SandboxExecutor, mode os.FileMode, paths ...string) error {
	args := append([]string{"chmod", fmt.Sprintf("%04o", mode.Perm())}, paths...)
	return runFS(ctx, sb, args)
}

// Chown changes the ownership of every path to owner ("user:group") through
// the guest helper as root.
func Chown(ctx context.Context, sb msb.SandboxExecutor, owner string, paths ...string) error {
	return runFS(ctx, sb, append([]string{"chown", owner}, paths...))
}

// ChownRecursive changes the ownership of every path and its directory tree to
// owner ("user:group") through the guest helper as root.
func ChownRecursive(ctx context.Context, sb msb.SandboxExecutor, owner string, paths ...string) error {
	return runFS(ctx, sb, append([]string{"chown", "--recursive", owner}, paths...))
}

// MkdirAll creates every path and its missing parents through the guest helper
// as root.
func MkdirAll(ctx context.Context, sb msb.SandboxExecutor, paths ...string) error {
	return runFS(ctx, sb, append([]string{"mkdir"}, paths...))
}

// SymlinkReplace replaces link with a symlink to target through the guest
// helper as root. A directory at link is refused rather than replaced.
func SymlinkReplace(ctx context.Context, sb msb.SandboxExecutor, target, link string) error {
	return runFS(ctx, sb, []string{"ln", target, link})
}

func runFS(ctx context.Context, sb msb.SandboxExecutor, args []string) error {
	result, err := sb.Exec(ctx, guest.HelperPath, args, msb.ExecRequest{User: guest.RootUser})
	if err != nil {
		return err
	}
	if exitCode := result.ExitCode(); exitCode != guest.ExitOK {
		return helperExitError(exitCode, result.Stderr())
	}
	return nil
}
