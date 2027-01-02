package scripts

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestScopedTargetRecipes pins that the inner-loop test targets scope to the
// changed packages and keep the gate flags, and that PKGS narrows the full
// targets without changing their default.
func TestScopedTargetRecipes(t *testing.T) {
	t.Parallel()

	t.Run("test accepts PKGS", func(t *testing.T) {
		t.Parallel()
		out, err := checkRunMake(t, "-n", "-C", repositoryRoot(t), "test", "PKGS=./internal/foo/...", "TEST_TIMEOUT=5m")
		if err != nil {
			t.Fatalf("make -n test: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "./internal/foo/...") {
			t.Errorf("test recipe did not use PKGS:\n%s", out)
		}
		if strings.Contains(string(out), " ./...") {
			t.Errorf("test recipe still defaults to ./... with PKGS set:\n%s", out)
		}
		if !strings.Contains(string(out), "-tags microsandbox_ffi_path") {
			t.Errorf("test recipe dropped the no-embed tag:\n%s", out)
		}
	})

	t.Run("test-integration accepts PKGS and TEST", func(t *testing.T) {
		t.Parallel()
		out, err := checkRunMake(t, "-n", "-C", repositoryRoot(t), "test-integration",
			"PKGS=./internal/sandbox/image", "TEST=^TestFoo$", "TEST_TIMEOUT=5m")
		if err != nil {
			t.Fatalf("make -n test-integration: %v\n%s", err, out)
		}
		for _, want := range []string{"-timeout ", "./internal/sandbox/image", "-run '^TestFoo$'"} {
			if !strings.Contains(string(out), want) {
				t.Errorf("test-integration recipe missing %q:\n%s", want, out)
			}
		}
	})

	for _, tc := range []struct {
		target  string
		flags   []string
		command []string
	}{
		{
			target: "test-changed",
			flags:  []string{"-tags microsandbox_ffi_path", "-timeout 5m"},
			command: []string{
				"scripts/devtool.sh changed-packages",
				"--tags 'microsandbox_ffi_path'",
				"scripts/quiet-run.sh test-changed",
			},
		},
		{
			target: "compile-changed",
			flags:  []string{"-tags 'integration msb microsandbox_ffi_path'", "-run='^$'"},
			command: []string{
				"scripts/devtool.sh changed-packages",
				"--tags 'integration msb microsandbox_ffi_path'",
				"scripts/quiet-run.sh compile-changed",
			},
		},
		{
			target: "coverage-patch-changed",
			flags:  []string{"-coverprofile=coverage.out", "-tags microsandbox_ffi_path"},
			command: []string{
				"scripts/devtool.sh coverage-patch --resolve-base",
				"scripts/devtool.sh changed-packages",
				"--tags 'microsandbox_ffi_path'",
				"scripts/quiet-run.sh coverage-patch",
				"scripts/devtool.sh coverage-patch --profile coverage.out",
			},
		},
		{
			target: "lint-changed",
			flags:  []string{"--build-tags 'integration msb microsandbox_ffi_path'"},
			command: []string{
				"scripts/devtool.sh changed-packages",
				"--tags 'integration msb microsandbox_ffi_path'",
			},
		},
		{
			target:  "fmt-changed",
			flags:   []string{"golangci-lint fmt "},
			command: []string{"scripts/devtool.sh changed-packages"},
		},
		{
			target:  "validate-fmt-changed",
			flags:   []string{"golangci-lint fmt -d ", "GOFLAGS=", "-trimpath"},
			command: []string{"scripts/devtool.sh changed-packages"},
		},
	} {
		t.Run(tc.target, func(t *testing.T) {
			t.Parallel()
			out, err := checkRunMake(t, "-n", "-C", repositoryRoot(t), tc.target, "TEST_TIMEOUT=5m")
			if err != nil {
				t.Fatalf("make -n %s: %v\n%s", tc.target, err, out)
			}
			rendered := string(out)
			for _, want := range append(tc.flags, tc.command...) {
				if !strings.Contains(rendered, want) {
					t.Errorf("%s recipe missing %q:\n%s", tc.target, want, rendered)
				}
			}
		})
	}
}

// TestDevtoolHarnessTestRunsTheAggregateRuns pins that the aggregate devtool
// harness target covers every per-target test pattern in one go test call.
func TestDevtoolHarnessTestRunsTheAggregateRuns(t *testing.T) {
	t.Parallel()
	out, err := checkRunMake(t, "-n", "-C", repositoryRoot(t), "devtool-harness-test")
	if err != nil {
		t.Fatalf("make -n devtool-harness-test: %v\n%s", err, out)
	}
	rendered := string(out)
	for _, want := range []string{
		"-trimpath",
		"-tags microsandbox_ffi_path",
		"./test/scripts/",
		"-run 'BackportAudit|ChangedFiles|ChangedPackages|ChangedTargets|CheckDocs|DocsExamples|FetchBase|OpenBackport|EnqueuePr|TestReviewGate|TestPrReview|TestCoderabbitAllowance|TestRequestCoderabbit|TestWaitForChecks|TestWaitForGreptile|TestWaitForReview'",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("devtool-harness-test recipe missing %q:\n%s", want, rendered)
		}
	}
}

// TestScopedTargetsFilterIntegrationOnlyPackages drives the real Makefile
// recipes against a fixture repository: an integration-only package must be
// filtered out of test-changed and coverage-patch-changed by their build tags,
// while compile-changed keeps it.
func TestScopedTargetsFilterIntegrationOnlyPackages(t *testing.T) {
	t.Parallel()

	newFixture := func(t *testing.T, changes map[string]string) (string, string, string) {
		t.Helper()
		dir := t.TempDir()
		repo := NewAt(t, dir)
		repo.Write("go.mod", "module example.com/x\n\ngo 1.27\n")
		repo.Write(".go-version", "1.27\n")
		repo.Write("internal/normal/normal.go", "package normal\n")
		repo.Write("internal/intonly/only.go", "//go:build integration\n\npackage intonly\n")
		head := repo.Commit("base")
		for path, content := range changes {
			repo.Write(path, content)
		}

		record := filepath.Join(t.TempDir(), "record")
		for _, stub := range []struct {
			relative string
			source   string
		}{
			{
				"scripts/devtool.sh",
				`#!/usr/bin/env bash
set -euo pipefail
first="${1:-}"
if [[ "$first" == "coverage-patch" ]]; then
  shift
  printf 'coverage-patch %s\n' "$*" >> "$RECORD"
  case "$*" in
    *--check-clean*) exit 0 ;;
    *--resolve-base*) printf '%s\n' "$RESOLVED_BASE"; exit 0 ;;
    *--profile*) exit 0 ;;
  esac
  exit 0
fi
exec "$REAL_DEVTOOL" "$@"
`,
			},
			{
				"scripts/quiet-run.sh",
				`#!/usr/bin/env bash
set -euo pipefail
printf 'quiet-run %s\n' "$*" >> "$RECORD"
exit 0
`,
			},
			{
				"bin/go",
				`#!/usr/bin/env bash
set -euo pipefail
printf 'go %s\n' "$*" >> "$RECORD"
if [[ "${1:-}" == env ]]; then
  if [[ "${2:-}" == GOARCH ]]; then printf 'amd64\n'; else printf 'linux\n'; fi
elif [[ "${1:-}" == tool ]]; then
  printf 'total: (statements) 100.0%%\n'
fi
exit 0
`,
			},
		} {
			path := filepath.Join(dir, stub.relative)
			if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
				t.Fatalf("create stub dir: %v", err)
			}
			testutil.WriteExecutable(t, path, []byte(stub.source))
		}
		return dir, record, head.String()
	}

	run := func(t *testing.T, target string, changes map[string]string) (ScriptResult, string) {
		t.Helper()
		dir, record, head := newFixture(t, changes)
		env := map[string]string{
			"PATH":          filepath.Join(dir, "bin") + string(os.PathListSeparator) + envOption("PATH"),
			"RECORD":        record,
			"REAL_DEVTOOL":  devtoolBinary(t),
			"RESOLVED_BASE": head,
			"TEST_TIMEOUT":  "5m",
		}
		result := runMakeTarget(t, dir, env, "MODE=local", target)
		return result, readText(t, record)
	}

	bothChanged := map[string]string{
		"internal/normal/normal.go": "package normal // changed\n",
		"internal/intonly/only.go":  "//go:build integration\n\npackage intonly // changed\n",
	}
	intOnlyChanged := map[string]string{
		"internal/intonly/only.go": "//go:build integration\n\npackage intonly // changed\n",
	}

	t.Run("test-changed excludes integration-only package", func(t *testing.T) {
		t.Parallel()
		result, record := run(t, "test-changed", bothChanged)
		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "test-changed: ./internal/normal")
		assertNotContains(t, "stdout", result.Stdout, "internal/intonly")
		assertContains(t, "record", record, "quiet-run test-changed")
		assertContains(t, "record", record, "./internal/normal")
		assertNotContains(t, "record", record, "internal/intonly")
	})

	t.Run("test-changed skips when only integration-only package changed", func(t *testing.T) {
		t.Parallel()
		result, record := run(t, "test-changed", intOnlyChanged)
		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "test-changed: no changed Go packages")
		assertNotContains(t, "record", record, "quiet-run")
	})

	t.Run("coverage-patch-changed excludes integration-only package", func(t *testing.T) {
		t.Parallel()
		result, record := run(t, "coverage-patch-changed", bothChanged)
		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "coverage-patch-changed: ./internal/normal")
		assertNotContains(t, "stdout", result.Stdout, "internal/intonly")
		assertContains(t, "record", record, "quiet-run coverage-patch")
		assertContains(t, "record", record, "-coverprofile=coverage.out ./internal/normal")
		assertNotContains(t, "record", record, "internal/intonly")
	})

	t.Run("coverage-patch-changed skips when only integration-only package changed", func(t *testing.T) {
		t.Parallel()
		result, record := run(t, "coverage-patch-changed", intOnlyChanged)
		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "coverage-patch-changed: no changed Go packages")
		assertNotContains(t, "record", record, "quiet-run")
		assertNotContains(t, "record", record, "--profile")
	})

	t.Run("compile-changed keeps integration-only package", func(t *testing.T) {
		t.Parallel()
		result, record := run(t, "compile-changed", bothChanged)
		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "compile-changed: ./internal/intonly ./internal/normal")
		assertContains(t, "record", record, "quiet-run compile-changed")
		assertContains(t, "record", record, "./internal/intonly ./internal/normal")
	})
}

// TestCoveragePatchChangedRecipe pins that coverage-patch-changed pins one
// resolved base commit for both package selection and the coverage check, that
// an empty selection skips the summary and patch check, and that failures
// propagate between the recipe commands.
func TestCoveragePatchChangedRecipe(t *testing.T) {
	t.Parallel()

	const pinnedBase = "0123456789abcdef0123456789abcdef01234567"

	newFixture := func(t *testing.T) (string, string) {
		t.Helper()
		if _, err := os.ReadFile(filepath.Join(repositoryRoot(t), "Makefile")); err != nil {
			t.Fatalf("read Makefile: %v", err)
		}
		dir := t.TempDir()
		record := filepath.Join(dir, "record")
		for _, stub := range []struct {
			relative string
			source   string
		}{
			{
				"scripts/devtool.sh",
				`#!/usr/bin/env bash
set -euo pipefail
first="${1:-}"
if [[ "$first" == "coverage-patch" ]]; then
  shift
  printf 'coverage-patch %s\n' "$*" >> "$RECORD"
  case "$*" in
    *--check-clean*) exit "${CHECK_CLEAN_STATUS:-0}" ;;
    *--resolve-base*)
      if [[ "${RESOLVE_BASE_STATUS:-0}" -ne 0 ]]; then
        printf 'coverage-patch: cannot resolve base ref\n' >&2
        exit "$RESOLVE_BASE_STATUS"
      fi
      printf '%s\n' "${RESOLVED_BASE:-}"
      exit 0
      ;;
    *--profile*) exit "${COVERAGE_CHECK_STATUS:-0}" ;;
  esac
  exit 0
fi
printf 'devtool %s\n' "$*" >> "$RECORD"
if [[ -n "${CHANGED_PACKAGES:-}" ]]; then printf '%s\n' "$CHANGED_PACKAGES"; fi
`,
			},
			{
				"scripts/quiet-run.sh",
				`#!/usr/bin/env bash
set -euo pipefail
printf 'quiet-run %s\n' "$*" >> "$RECORD"
exit "${QUIET_RUN_STATUS:-0}"
`,
			},
			{
				"bin/go",
				`#!/usr/bin/env bash
set -euo pipefail
printf 'go %s\n' "$*" >> "$RECORD"
if [[ "${1:-}" == env ]]; then
  if [[ "${2:-}" == GOARCH ]]; then printf 'amd64\n'; else printf 'linux\n'; fi
elif [[ "${1:-}" == tool ]]; then
  printf 'total: (statements) 100.0%%\n'
fi
exit 0
`,
			},
		} {
			path := filepath.Join(dir, stub.relative)
			if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
				t.Fatalf("create stub dir: %v", err)
			}
			testutil.WriteExecutable(t, path, []byte(stub.source))
		}
		if err := os.WriteFile(filepath.Join(dir, ".go-version"), []byte("1.27\n"), 0o600); err != nil {
			t.Fatalf("write .go-version: %v", err)
		}
		return dir, record
	}

	run := func(t *testing.T, extraEnv map[string]string, args ...string) (ScriptResult, string) {
		t.Helper()
		dir, record := newFixture(t)
		env := map[string]string{
			"PATH":          filepath.Join(dir, "bin") + string(os.PathListSeparator) + envOption("PATH"),
			"RECORD":        record,
			"RESOLVED_BASE": pinnedBase,
		}
		maps.Copy(env, extraEnv)
		args = append(args, "TEST_TIMEOUT=5m")
		result := runMakeTarget(t, dir, env, args...)
		return result, readText(t, record)
	}

	t.Run("empty selection skips coverage summary and patch check", func(t *testing.T) {
		t.Parallel()
		result, record := run(t, nil, "coverage-patch-changed", "BASE=main")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "no changed Go packages")
		for _, want := range []string{
			"coverage-patch --check-clean",
			"coverage-patch --resolve-base --base main",
			"devtool changed-packages --base " + pinnedBase + " --tags microsandbox_ffi_path branch",
		} {
			if !strings.Contains(record, want) {
				t.Errorf("record missing %q:\n%s", want, record)
			}
		}
		for _, notWant := range []string{"quiet-run", "--profile", "go tool"} {
			if strings.Contains(record, notWant) {
				t.Errorf("record unexpectedly ran %q:\n%s", notWant, record)
			}
		}
	})

	t.Run("changed packages share the pinned base", func(t *testing.T) {
		t.Parallel()
		result, record := run(t, map[string]string{"CHANGED_PACKAGES": "./internal/foo"},
			"coverage-patch-changed", "BASE=main")

		assertStatus(t, result, 0)
		for _, want := range []string{
			"devtool changed-packages --base " + pinnedBase + " --tags microsandbox_ffi_path branch",
			"quiet-run coverage-patch",
			"-coverprofile=coverage.out ./internal/foo",
			"go tool cover -func=coverage.out",
			"coverage-patch --profile coverage.out --base " + pinnedBase,
		} {
			if !strings.Contains(record, want) {
				t.Errorf("record missing %q:\n%s", want, record)
			}
		}
	})

	t.Run("selection fallback runs the full module with the pinned base", func(t *testing.T) {
		t.Parallel()
		result, record := run(t, map[string]string{
			"CHANGED_PACKAGES": "./...",
		}, "coverage-patch-changed", "BASE=main")

		assertStatus(t, result, 0)
		for _, want := range []string{
			"-coverprofile=coverage.out ./...",
			"go tool cover -func=coverage.out",
			"coverage-patch --profile coverage.out --base " + pinnedBase,
		} {
			if !strings.Contains(record, want) {
				t.Errorf("record missing %q:\n%s", want, record)
			}
		}
	})

	t.Run("unresolvable base fails before running the suite", func(t *testing.T) {
		t.Parallel()
		result, record := run(t, map[string]string{
			"RESOLVE_BASE_STATUS": "2",
			"CHANGED_PACKAGES":    "./internal/foo",
		}, "coverage-patch-changed", "BASE=main")

		if result.Status == 0 {
			t.Fatalf(
				"coverage-patch-changed succeeded despite base resolution failure:\n%s%s",
				result.Stdout,
				result.Stderr,
			)
		}
		assertContains(t, "stderr", result.Stderr, "coverage-patch: cannot resolve base ref")
		assertContains(t, "stderr", result.Stderr, "base resolution failed")
		if strings.Contains(record, "devtool") {
			t.Errorf("unresolvable base still ran package selection:\n%s", record)
		}
		if !strings.Contains(record, "coverage-patch --resolve-base --base main") {
			t.Errorf("record missing base resolution:\n%s", record)
		}
		for _, notWant := range []string{"quiet-run", "--profile", "go tool"} {
			if strings.Contains(record, notWant) {
				t.Errorf("record unexpectedly ran %q:\n%s", notWant, record)
			}
		}
	})

	t.Run("quiet-run failure stops before the patch check", func(t *testing.T) {
		t.Parallel()
		result, record := run(t, map[string]string{
			"CHANGED_PACKAGES": "./internal/foo",
			"QUIET_RUN_STATUS": "7",
		}, "coverage-patch-changed")

		if result.Status == 0 {
			t.Fatalf("coverage-patch-changed succeeded despite quiet-run failure:\n%s%s", result.Stdout, result.Stderr)
		}
		assertContains(t, "stderr", result.Stderr, "Error 7")
		if !strings.Contains(record, "quiet-run coverage-patch") {
			t.Errorf("record missing quiet-run:\n%s", record)
		}
		for _, notWant := range []string{"--profile", "go tool"} {
			if strings.Contains(record, notWant) {
				t.Errorf("record unexpectedly ran %q:\n%s", notWant, record)
			}
		}
	})

	t.Run("patch check failure propagates", func(t *testing.T) {
		t.Parallel()
		result, record := run(t, map[string]string{
			"CHANGED_PACKAGES":      "./internal/foo",
			"COVERAGE_CHECK_STATUS": "1",
		}, "coverage-patch-changed")

		if result.Status == 0 {
			t.Fatalf(
				"coverage-patch-changed succeeded despite patch check failure:\n%s%s",
				result.Stdout,
				result.Stderr,
			)
		}
		assertContains(t, "stderr", result.Stderr, "Error 1")
		if !strings.Contains(record, "coverage-patch --profile coverage.out --base "+pinnedBase) {
			t.Errorf("record missing patch check:\n%s", record)
		}
	})

	t.Run("base passes shell metacharacters as data", func(t *testing.T) {
		t.Parallel()
		marker := filepath.Join(t.TempDir(), "injected")
		base := "main;touch>" + marker
		result, record := run(t, map[string]string{"RESOLVE_BASE_STATUS": "2"},
			"coverage-patch-changed", "BASE="+base)

		if result.Status == 0 {
			t.Fatalf(
				"coverage-patch-changed succeeded despite base resolution failure:\n%s%s",
				result.Stdout,
				result.Stderr,
			)
		}
		if !strings.Contains(record, "coverage-patch --resolve-base --base "+base) {
			t.Errorf("record did not pass the base literally:\n%s", record)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Errorf("base shell metacharacters executed: stat marker err = %v", err)
		}
	})

	t.Run("check-clean failure stops before base resolution", func(t *testing.T) {
		t.Parallel()
		result, record := run(t, map[string]string{"CHECK_CLEAN_STATUS": "2"},
			"coverage-patch-changed")

		if result.Status == 0 {
			t.Fatalf("coverage-patch-changed succeeded despite dirty check:\n%s%s", result.Stdout, result.Stderr)
		}
		assertContains(t, "stderr", result.Stderr, "Error 2")
		if strings.Contains(record, "--resolve-base") || strings.Contains(record, "devtool") {
			t.Errorf("dirty tree still resolved base or selected packages:\n%s", record)
		}
	})
}
