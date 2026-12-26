package firstrun

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Reopening setup never copies instructions, so it withholds none either.
func TestWithheldInstructionsAreNoneWhenSetupIsReopened(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/CLAUDE.md", "# rules\n")
	run := seedRun{targetDir: t.TempDir()}
	require.Len(t, run.withheldInstructions(claudeCodeAgent(t), hostHome).admitted, 1)

	run.reopenSetup = true

	require.Empty(t, run.withheldInstructions(claudeCodeAgent(t), hostHome).admitted)
}
