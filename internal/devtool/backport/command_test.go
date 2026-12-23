package backport

import (
	"errors"
	"fmt"
	"testing"
)

func TestCommandError(t *testing.T) {
	if got := (&CommandError{Stderr: " fatal: boom\n", ExitCode: 128}).Error(); got != "fatal: boom" {
		t.Fatalf("Error() = %q, want trimmed stderr", got)
	}
	if got := (&CommandError{ExitCode: 7}).Error(); got != "gh exited with status 7" {
		t.Fatalf("Error() = %q, want status message", got)
	}
}

func TestCommandErrorHelpers(t *testing.T) {
	wrapped := fmt.Errorf("wrap: %w", &CommandError{Stderr: "fatal: bad", ExitCode: 128})
	if got := stderrOf(wrapped); got != "fatal: bad" {
		t.Fatalf("stderrOf = %q, want stderr", got)
	}
	if got := exitStatusOf(wrapped); got != 128 {
		t.Fatalf("exitStatusOf = %d, want 128", got)
	}
	if got := stderrOf(errors.New("plain")); got != "" {
		t.Fatalf("stderrOf = %q, want empty", got)
	}
	if got := exitStatusOf(errors.New("plain")); got != 1 {
		t.Fatalf("exitStatusOf = %d, want 1", got)
	}
	zero := &CommandError{ExitCode: 0}
	if got := exitStatusOf(zero); got != 1 {
		t.Fatalf("exitStatusOf zero status = %d, want 1", got)
	}
}
