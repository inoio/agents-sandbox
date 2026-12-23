package guesthelper

import (
	"context"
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

func runFS(ctx context.Context, sb msb.SandboxExecutor, args []string) error {
	result, err := sb.Exec(ctx, guest.HelperPath, args, msb.ExecRequest{User: guest.RootUser})
	if err != nil {
		if guestHelperMissing(ctx, sb) {
			return runLegacyFS(ctx, sb, args)
		}
		return err
	}
	if result.ExitCode() == helperNotFoundExitCode && guestHelperMissing(ctx, sb) {
		return runLegacyFS(ctx, sb, args)
	}
	if exitCode := result.ExitCode(); exitCode != guest.ExitOK {
		return helperExitError(exitCode, result.Stderr())
	}
	return nil
}

// runLegacyFS keeps pre-change retained images working after the launcher moved
// filesystem setup onto the helper. Those images already required chmod, chown,
// mkdir, and ln from the custom base.
//
// Deprecated: eligible for removal in 0.10.0, once pre-helper retained images
// are no longer supported.
func runLegacyFS(ctx context.Context, sb msb.SandboxExecutor, args []string) error {
	command, commandArgs, valid := legacyFSCommand(args)
	if !valid {
		return helperExitError(guest.ExitUsage, "invalid request")
	}
	result, err := sb.Exec(ctx, command, commandArgs, msb.ExecRequest{User: guest.RootUser})
	if err != nil {
		return err
	}
	if exitCode := result.ExitCode(); exitCode != guest.ExitOK {
		return helperExitError(exitCode, result.Stderr())
	}
	return nil
}

func legacyFSCommand(args []string) (string, []string, bool) {
	if len(args) == 0 {
		return "", nil, false
	}
	switch args[0] {
	case fsVerbChmod:
		if len(args) < 3 {
			return "", nil, false
		}
		return fsVerbChmod, args[1:], true
	case fsVerbChown:
		if len(args) < 3 {
			return "", nil, false
		}
		commandArgs := args[1:]
		if commandArgs[0] == "--recursive" {
			if len(args) < 4 {
				return "", nil, false
			}
			commandArgs = append([]string{"-R"}, commandArgs[1:]...)
		}
		return fsVerbChown, commandArgs, true
	case fsVerbMkdir:
		if len(args) < 2 {
			return "", nil, false
		}
		return fsVerbMkdir, append([]string{"-p"}, args[1:]...), true
	case fsVerbLn:
		if len(args) != 3 {
			return "", nil, false
		}
		return fsVerbLn, append([]string{"-sfn"}, args[1:]...), true
	default:
		return "", nil, false
	}
}
