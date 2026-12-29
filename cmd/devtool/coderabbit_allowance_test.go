package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/coderabbit"
)

type allowanceCapture struct {
	deps   coderabbit.Deps
	called bool
	status int
	result coderabbit.AllowanceResult
}

func stubAllowance(t *testing.T, capture *allowanceCapture) {
	t.Helper()
	stub(t, &coderabbitAllowance, func(
		_ context.Context,
		deps coderabbit.Deps,
		stdout, stderr io.Writer,
	) (coderabbit.AllowanceResult, int) {
		capture.called = true
		capture.deps = deps
		_, _ = io.WriteString(stdout, "allowance-out\n")
		_, _ = io.WriteString(stderr, "allowance-err\n")
		return capture.result, capture.status
	})
}

func TestRunCoderabbitAllowance(t *testing.T) {
	t.Run("help", func(t *testing.T) {
		for _, arg := range []string{"-h", "--help"} {
			var capture allowanceCapture
			stubAllowance(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run([]string{"coderabbit-allowance", arg}, &stdout, &stderr, envMap())
			if status != 0 {
				t.Fatalf("%s status = %d, want 0", arg, status)
			}
			if capture.called {
				t.Errorf("%s ran the command instead of printing help", arg)
			}
			for _, want := range []string{
				"devtool coderabbit-allowance", "Usage:", "Exit status",
			} {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("stdout = %q, want %q", stdout.String(), want)
				}
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
		}
	})

	t.Run("unexpected argument is a usage error", func(t *testing.T) {
		var capture allowanceCapture
		stubAllowance(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run([]string{"coderabbit-allowance", "1207"}, &stdout, &stderr, envMap())
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if capture.called {
			t.Error("the command ran on a usage error")
		}
		if stdout.Len() != 0 {
			t.Errorf("stdout = %q, want empty", stdout.String())
		}
		if !strings.HasPrefix(stderr.String(), "coderabbit-allowance: ") ||
			!strings.Contains(stderr.String(), "Usage:") {
			t.Errorf("stderr = %q, want prefixed usage error", stderr.String())
		}
	})

	t.Run("propagates status writers and default deps", func(t *testing.T) {
		var capture allowanceCapture
		capture.status = 3
		stubAllowance(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run([]string{"coderabbit-allowance"}, &stdout, &stderr, envMap())
		if status != 3 {
			t.Fatalf("status = %d, want 3", status)
		}
		if !capture.called {
			t.Fatal("coderabbit.Allowance was not called")
		}
		if capture.deps.GH == nil || capture.deps.Clock == nil {
			t.Errorf("deps = %+v, want default gh and clock", capture.deps)
		}
		if stdout.String() != "allowance-out\n" || stderr.String() != "allowance-err\n" {
			t.Errorf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
		}
	})
}
