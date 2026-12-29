package scripts

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestQuietRun drives scripts/quiet-run.sh: one command wrapped so a passing
// run prints only its PASS line, while a failing run names the target, replays
// the captured output, and preserves the command's exit status.
func TestQuietRun(t *testing.T) {
	t.Parallel()
	script := filepath.Join(repositoryRoot(t), "scripts", "quiet-run.sh")

	t.Run("success prints only the pass line", func(t *testing.T) {
		t.Parallel()
		result := RunScript(t, t.TempDir(), map[string]string{"VERBOSE": "0"}, script, "alpha",
			"bash", "-c", `printf 'out-line\n'; printf 'err-line\n' >&2`)

		assertStatus(t, result, 0)
		if !regexp.MustCompile(`^PASS alpha \d+s\n$`).MatchString(result.Stdout) {
			t.Errorf("stdout = %q, want a single PASS alpha <n>s line", result.Stdout)
		}
		if result.Stderr != "" {
			t.Errorf("stderr = %q, want empty", result.Stderr)
		}
	})

	t.Run("failure replays output and preserves the exit status", func(t *testing.T) {
		t.Parallel()
		result := RunScript(t, t.TempDir(), map[string]string{"VERBOSE": "0"}, script, "beta",
			"bash", "-c", `printf 'out-line\n'; printf 'err-line\n' >&2; exit 3`)

		assertStatus(t, result, 3)
		if !regexp.MustCompile(`^FAIL beta \d+s\nout-line\nerr-line\n$`).MatchString(result.Stdout) {
			t.Errorf("stdout = %q, want FAIL beta <n>s then captured output", result.Stdout)
		}
		if result.Stderr != "" {
			t.Errorf("stderr = %q, want empty", result.Stderr)
		}
	})

	t.Run("verbose streams without a wrapper line", func(t *testing.T) {
		t.Parallel()
		result := RunScript(t, t.TempDir(), map[string]string{"VERBOSE": "1"}, script, "gamma",
			"bash", "-c", `printf 'out-line\n'; printf 'err-line\n' >&2`)

		assertStatus(t, result, 0)
		if result.Stdout != "out-line\n" {
			t.Errorf("stdout = %q, want the streamed command output", result.Stdout)
		}
		if result.Stderr != "err-line\n" {
			t.Errorf("stderr = %q, want the streamed command error", result.Stderr)
		}
	})

	t.Run("verbose preserves a failing exit status", func(t *testing.T) {
		t.Parallel()
		result := RunScript(t, t.TempDir(), map[string]string{"VERBOSE": "1"}, script, "delta",
			"bash", "-c", "exit 4")

		assertStatus(t, result, 4)
		if strings.Contains(result.Stdout, "PASS") || strings.Contains(result.Stdout, "FAIL") {
			t.Errorf("verbose printed a wrapper line: %q", result.Stdout)
		}
	})

	t.Run("missing command is a usage error", func(t *testing.T) {
		t.Parallel()
		result := RunScript(t, t.TempDir(), nil, script, "only-label")

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "usage:")
	})

	t.Run("closed stdout preserves a passing status", func(t *testing.T) {
		t.Parallel()
		result := runQuietRunWithClosedStdout(t, script, "alpha", "bash", "-c", "exit 0")

		assertStatus(t, result, 0)
	})

	t.Run("closed stdout preserves a failing status", func(t *testing.T) {
		t.Parallel()
		result := runQuietRunWithClosedStdout(t, script, "beta",
			"bash", "-c", `printf 'out-line\n'; exit 7`)

		assertStatus(t, result, 7)
	})
}

// runQuietRunWithClosedStdout runs quiet-run.sh through a wrapper that closes
// stdout before exec, so its summary and replay writes fail.
func runQuietRunWithClosedStdout(t *testing.T, script string, args ...string) ScriptResult {
	t.Helper()
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "closed-stdout.sh")
	testutil.WriteFile(t, dir, "closed-stdout.sh", "#!/usr/bin/env bash\nexec 1>&-\nexec bash \"$@\"\n")
	return RunScript(t, dir, map[string]string{"VERBOSE": "0"}, wrapper, append([]string{script}, args...)...)
}

// TestQuietRunRecipeWiring pins that the go-test recipes the spec names route
// through scripts/quiet-run.sh, so a later recipe edit cannot drop the capture.
func TestQuietRunRecipeWiring(t *testing.T) {
	t.Parallel()
	for _, target := range []string{
		"test", "test-uncached", "test-race", "coverage", "coverage-junit",
		"coverage-patch", "coverage-patch-changed", "test-changed", "compile-all", "compile-changed", "fuzz",
	} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			if output := dryRunMake(t, target); !strings.Contains(output, "scripts/quiet-run.sh") {
				t.Errorf("%s recipe does not invoke scripts/quiet-run.sh:\n%s", target, output)
			}
		})
	}
}
