package guesthelper

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
)

const (
	fsVerbChmod = "chmod"
	fsVerbChown = "chown"
	fsVerbMkdir = "mkdir"
	fsVerbLn    = "ln"
)

// Chmod applies mode's permission bits to every path through the guest helper
// as root.
func Chmod(ctx context.Context, sb msb.SandboxExecutor, mode os.FileMode, paths ...string) error {
	args := append([]string{fsVerbChmod, fmt.Sprintf("%04o", mode.Perm())}, paths...)
	return runFS(ctx, sb, args)
}

// Chown changes the ownership of every path to owner ("user:group") through
// the guest helper as root.
func Chown(ctx context.Context, sb msb.SandboxExecutor, owner string, paths ...string) error {
	return runFS(ctx, sb, append([]string{fsVerbChown, owner}, paths...))
}

// ChownRecursive changes the ownership of every path and its directory tree to
// owner ("user:group") through the guest helper as root.
func ChownRecursive(ctx context.Context, sb msb.SandboxExecutor, owner string, paths ...string) error {
	return runFS(ctx, sb, append([]string{fsVerbChown, "--recursive", owner}, paths...))
}

// MkdirAll creates every path and its missing parents through the guest helper
// as root.
func MkdirAll(ctx context.Context, sb msb.SandboxExecutor, paths ...string) error {
	return runFS(ctx, sb, append([]string{fsVerbMkdir}, paths...))
}

// SymlinkReplace replaces link with a symlink to target through the guest
// helper as root. A directory at link is refused rather than replaced.
func SymlinkReplace(ctx context.Context, sb msb.SandboxExecutor, target, link string) error {
	return runFS(ctx, sb, []string{fsVerbLn, target, link})
}

// Require reports whether the sandbox carries the installed guest helper. A
// caller uses it as a preflight before mutating guest state, so a pre-helper
// VM fails cleanly instead of leaving partially provisioned files behind.
func Require(ctx context.Context, sb msb.SandboxExecutor) error {
	exists, err := sb.FS().Exists(ctx, guest.HelperPath)
	if err != nil {
		return fmt.Errorf("%w: could not check %s: %w", ErrHelperMissing, guest.HelperPath, err)
	}
	if !exists {
		return helperMissingError()
	}
	return nil
}

func runFS(ctx context.Context, sb msb.SandboxExecutor, args []string) error {
	result, err := sb.Exec(ctx, guest.HelperPath, args, msb.ExecRequest{User: guest.RootUser})
	if err != nil {
		if guestHelperMissing(ctx, sb) {
			return errors.Join(err, helperMissingError())
		}
		return err
	}
	if result.ExitCode() == helperNotFoundExitCode && guestHelperMissing(ctx, sb) {
		return helperMissingError()
	}
	if exitCode := result.ExitCode(); exitCode != guest.ExitOK {
		return helperExitError(exitCode, result.Stderr())
	}
	return nil
}

// helperMissingError tells the user why filesystem setup cannot proceed on an
// image that predates the guest helper, without falling back to guest commands
// the old custom-base contract did not require.
func helperMissingError() error {
	return fmt.Errorf(
		"%w: %w at %s; rebuild the runner image",
		ErrFailed,
		ErrHelperMissing,
		guest.HelperPath,
	)
}
