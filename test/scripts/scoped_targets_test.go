package scripts

import (
	"strings"
	"testing"
)

// TestScopedTargetRecipes pins that the inner-loop test targets scope to the
// changed packages and keep the gate flags, and that PKGS narrows the full
// targets without changing their default.
func TestScopedTargetRecipes(t *testing.T) {
	t.Parallel()

	t.Run("test accepts PKGS", func(t *testing.T) {
		t.Parallel()
		out, err := checkRunMake(t, "-n", "-C", repositoryRoot(t), "test", "PKGS=./internal/foo/...")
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
			"PKGS=./internal/sandbox/image", "TEST=^TestFoo$")
		if err != nil {
			t.Fatalf("make -n test-integration: %v\n%s", err, out)
		}
		for _, want := range []string{"-timeout 60m", "./internal/sandbox/image", "-run '^TestFoo$'"} {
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
			target:  "test-changed",
			flags:   []string{"-tags microsandbox_ffi_path", "-timeout 5m"},
			command: []string{"scripts/devtool.sh changed-packages", "scripts/quiet-run.sh test-changed"},
		},
		{
			target:  "compile-changed",
			flags:   []string{"-tags 'integration msb microsandbox_ffi_path'", "-run='^$'"},
			command: []string{"scripts/devtool.sh changed-packages", "scripts/quiet-run.sh compile-changed"},
		},
		{
			target:  "coverage-patch-changed",
			flags:   []string{"-coverprofile=coverage.out", "-tags microsandbox_ffi_path"},
			command: []string{"scripts/devtool.sh changed-packages", "scripts/quiet-run.sh coverage-patch", "scripts/coverage-patch.sh --profile coverage.out"},
		},
	} {
		t.Run(tc.target, func(t *testing.T) {
			t.Parallel()
			out := dryRunMake(t, tc.target)
			for _, want := range append(tc.flags, tc.command...) {
				if !strings.Contains(out, want) {
					t.Errorf("%s recipe missing %q:\n%s", tc.target, want, out)
				}
			}
		})
	}
}
