package journeys

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// launchShellCommand reports a shell that exits before its prompt, so a caller
// never treats a dead client as a submitted command.
func TestLaunchShellCommandReportsAMissingPrompt(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	c := &Context{
		TB: t, Root: root, Home: t.TempDir(), Project: root, Binary: binary,
		Agent: opencode2AgentName, Harness: opencode2Harness,
	}
	err := launchShellCommand(c, "echo hi")
	if err == nil {
		t.Fatal("a shell that never shows its prompt: got nil error")
	}
	if !strings.Contains(err.Error(), shellPromptMarker) && !strings.Contains(err.Error(), "exited") {
		t.Errorf("error = %v, want the missing-prompt or early-exit reason", err)
	}
}
