package scripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestShellcheckRecipe drives `make shellcheck` with shimmed git and shellcheck:
// a passing run is silent unless VERBOSE=1, while a failing run prints the
// shellcheck version before the findings.
func TestShellcheckRecipe(t *testing.T) {
	binDir := t.TempDir()
	testutil.WriteExecutable(t, filepath.Join(binDir, "git"), []byte(`#!/usr/bin/env bash
case " $* " in
  *" -z "*) printf 'one.sh\0' ;;
  *) printf 'one.sh\n' ;;
esac
`))
	testutil.WriteExecutable(t, filepath.Join(binDir, "shellcheck"), []byte(`#!/usr/bin/env bash
if [[ "${1:-}" == "--version" ]]; then
  printf 'version: 0.10.0\nlicense: GPLv3\n'
  exit 0
fi
if [[ "${FAKE_SHELLCHECK_FAIL:-0}" == 1 ]]; then
  printf 'In one.sh line 1:\n  bad\n' >&2
  exit 1
fi
exit 0
`))
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH")) //testenv:allow the shims run beside the caller's tools

	run := func(extraEnv map[string]string) (string, error) {
		for key, value := range extraEnv {
			t.Setenv(key, value)
		}
		out, err := checkRunMake(t, "-C", repositoryRoot(t), "--no-print-directory", "shellcheck")
		return string(out), err
	}

	t.Run("passing run is silent", func(t *testing.T) {
		output, err := run(map[string]string{"VERBOSE": "", "FAKE_SHELLCHECK_FAIL": "0"})
		if err != nil {
			t.Fatalf("make shellcheck: %v\n%s", err, output)
		}
		if strings.TrimSpace(output) != "" {
			t.Errorf("passing run printed output:\n%s", output)
		}
	})

	t.Run("VERBOSE=1 prints the version", func(t *testing.T) {
		output, err := run(map[string]string{"VERBOSE": "1", "FAKE_SHELLCHECK_FAIL": "0"})
		if err != nil {
			t.Fatalf("make shellcheck: %v\n%s", err, output)
		}
		assertContains(t, "output", output, "version: 0.10.0")
		assertNotContains(t, "output", output, "In one.sh line 1")
	})

	t.Run("failing run prints the version then the findings", func(t *testing.T) {
		output, err := run(map[string]string{"VERBOSE": "", "FAKE_SHELLCHECK_FAIL": "1"})
		if err == nil {
			t.Fatalf("make shellcheck passed, want a failure:\n%s", output)
		}
		assertContains(t, "output", output, "version: 0.10.0")
		assertContains(t, "output", output, "In one.sh line 1")
		if strings.Index(output, "version: 0.10.0") > strings.Index(output, "In one.sh line 1") {
			t.Errorf("version does not precede findings:\n%s", output)
		}
	})

	t.Run("no tracked shell scripts still fails loudly", func(t *testing.T) {
		emptyGit := t.TempDir()
		testutil.WriteExecutable(t, filepath.Join(emptyGit, "git"), []byte("#!/usr/bin/env bash\nexit 0\n"))
		t.Setenv("PATH", emptyGit+":"+os.Getenv("PATH")) //testenv:allow the shim runs beside the caller's tools
		t.Setenv("VERBOSE", "")
		t.Setenv("FAKE_SHELLCHECK_FAIL", "0")
		out, err := checkRunMake(t, "-C", repositoryRoot(t), "--no-print-directory", "shellcheck")
		output := string(out)
		if err == nil {
			t.Fatalf("make shellcheck passed with no tracked scripts:\n%s", output)
		}
		assertContains(t, "output", output, "shellcheck: no tracked *.sh files found")
	})
}
