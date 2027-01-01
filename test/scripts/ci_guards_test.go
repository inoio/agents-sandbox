package scripts

import (
	"strings"
	"testing"
)

// TestCIGuardsCLI drives the devtool ci-guards subcommand against a root with
// no checked-in files, exercising the command-level output formatting. The
// checker's fixture mutations run in-process in internal/devtool/ciguards.
func TestCIGuardsCLI(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	result := RunDevtool(t, root, nil, "ci-guards", root)
	assertStatus(t, result, 1)
	if !strings.HasPrefix(result.Stdout, "ci-guards: ") ||
		!strings.HasSuffix(result.Stdout, " violation(s) found\n") {
		t.Errorf("stdout = %q, want a ci-guards violation count", result.Stdout)
	}
	if !strings.HasPrefix(result.Stderr, "ci-guards: ") {
		t.Errorf("stderr = %q, want ci-guards diagnostics", result.Stderr)
	}
}
