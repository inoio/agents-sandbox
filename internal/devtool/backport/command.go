package backport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// CommandError is the error a failed gh invocation returns, carrying the
// stderr it wrote and its process exit status.
type CommandError struct {
	Stderr   string
	ExitCode int
}

// Error returns the captured stderr, or a generic message when gh failed
// without writing any.
func (e *CommandError) Error() string {
	if message := strings.TrimSpace(e.Stderr); message != "" {
		return message
	}
	return fmt.Sprintf("gh exited with status %d", e.ExitCode)
}

var runGH = defaultRunGH

func defaultRunGH(args ...string) (string, error) {
	command := exec.CommandContext(context.Background(), "gh", args...)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		exitCode := 2
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			exitCode = max(exitErr.ExitCode(), 1)
		} else if stderr.Len() == 0 {
			stderr.WriteString(err.Error())
		}
		return "", &CommandError{Stderr: stderr.String(), ExitCode: exitCode}
	}
	return strings.TrimRight(stdout.String(), "\n"), nil
}

func stderrOf(err error) string {
	if commandErr, ok := errors.AsType[*CommandError](err); ok {
		return commandErr.Stderr
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return string(exitErr.Stderr)
	}
	return ""
}

func exitStatusOf(err error) int {
	if commandErr, ok := errors.AsType[*CommandError](err); ok {
		return max(commandErr.ExitCode, 1)
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return max(exitErr.ExitCode(), 1)
	}
	return 1
}
