package git

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// CommandError is the error a failed git invocation returns, carrying the
// stderr it wrote and its process exit status.
type CommandError struct {
	Stderr   string
	ExitCode int
}

// Error returns the captured stderr, or a generic message when git failed
// without writing any.
func (e *CommandError) Error() string {
	if message := strings.TrimSpace(e.Stderr); message != "" {
		return message
	}
	return fmt.Sprintf("git exited with status %d", e.ExitCode)
}

// Stderr returns the stderr a failed git invocation wrote.
func Stderr(err error) string {
	if commandErr, ok := errors.AsType[*CommandError](err); ok {
		return commandErr.Stderr
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return string(exitErr.Stderr)
	}
	return ""
}

// ExitStatus maps a command error to the process exit status it should carry.
func ExitStatus(err error) int {
	if commandErr, ok := errors.AsType[*CommandError](err); ok {
		return max(commandErr.ExitCode, 1)
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return max(exitErr.ExitCode(), 1)
	}
	return 1
}
