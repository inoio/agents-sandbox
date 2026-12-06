// Package loginshell resolves the guest account's login shell and remembers it
// per runner-image digest, so an unchanged image is not re-probed on every
// attach.
package loginshell

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// DefaultShell is used when the account's login shell cannot be resolved.
const DefaultShell = "/bin/sh"

const (
	passwdPath          = "/etc/passwd"
	passwdUserField     = 0
	passwdShellField    = 6
	passwdMinimumFields = 7
)

// FileReader is the sandbox filesystem subset the resolver needs.
type FileReader interface {
	ReadString(ctx context.Context, path string) (string, error)
}

// Resolve returns the login shell /etc/passwd records for user. It errors when
// the file cannot be read, the user is absent, or the recorded shell is empty
// or not absolute.
func Resolve(ctx context.Context, files FileReader, user string) (string, error) {
	if files == nil {
		return "", errors.New("sandbox filesystem unavailable")
	}
	passwd, err := files.ReadString(ctx, passwdPath)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", passwdPath, err)
	}
	for line := range strings.SplitSeq(passwd, "\n") {
		fields := strings.Split(line, ":")
		if len(fields) < passwdMinimumFields || fields[passwdUserField] != user {
			continue
		}
		shell := fields[passwdShellField]
		if !usableLoginShell(shell) {
			return "", fmt.Errorf("%s records no usable login shell for %s", passwdPath, user)
		}
		return shell, nil
	}
	return "", fmt.Errorf("%s has no entry for %s", passwdPath, user)
}

// usableLoginShell reports whether shell can open a session: it must be an
// absolute path whose name is not a non-session program. A passwd entry naming
// nologin, false, or true must fall back rather than fail every attach.
func usableLoginShell(shell string) bool {
	if !strings.HasPrefix(shell, "/") {
		return false
	}
	switch path.Base(shell) {
	case "nologin", "false", "true":
		return false
	default:
		return true
	}
}

// Ensure returns the shell recorded for imageDigest, or resolves and records it.
// An empty digest bypasses the record. A resolution failure falls back to
// DefaultShell and is not recorded, so a transient guest filesystem read error
// is retried on the next attach. A recording failure is logged and never fails
// the caller.
func Ensure(
	ctx context.Context,
	k state.Key,
	files FileReader,
	imageDigest, user string,
	ui termio.Logger,
) string {
	if shell, ok := recordedShell(k, imageDigest, user, ui); ok {
		return shell
	}
	shell, err := Resolve(ctx, files, user)
	if err != nil {
		ui.Verbosef("could not resolve the %s login shell: %v; using %s", user, err, DefaultShell)
		return DefaultShell
	}
	remember(k, imageDigest, shell, ui)
	return shell
}

// recordedShell returns the shell remembered for imageDigest, if any. An empty
// digest never matches. A state read error is logged and treated as a miss.
// The read is lock-free: the document is replaced atomically, so a concurrent
// writer yields either the previous or the next document, and the digest check
// keeps a stale record from satisfying a different image.
func recordedShell(k state.Key, imageDigest, user string, ui termio.Logger) (string, bool) {
	if imageDigest == "" {
		return "", false
	}
	cur, err := state.ReadState(k)
	if err != nil {
		ui.Verbosef("could not read the recorded %s login shell: %v", user, err)
		return "", false
	}
	if cur.LoginShell == nil || cur.LoginShell.ImageDigest != imageDigest {
		return "", false
	}
	return cur.LoginShell.Shell, cur.LoginShell.Shell != ""
}

// remember records shell for imageDigest when a state document exists. An empty
// digest records nothing, and a write failure is logged, never fatal.
func remember(k state.Key, imageDigest, shell string, ui termio.Logger) {
	if imageDigest == "" {
		return
	}
	err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		cur.LoginShell = &state.LoginShellState{ImageDigest: imageDigest, Shell: shell}
		return true, nil
	})
	if err != nil {
		ui.Warnf("could not persist the guest login shell: %v (continuing)", err)
	}
}
