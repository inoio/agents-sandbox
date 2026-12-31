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
	deps        coderabbit.Deps
	called      bool
	pullRequest int
	status      int
	result      coderabbit.AllowanceResult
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

func stubAllowanceForPullRequest(t *testing.T, capture *allowanceCapture) {
	t.Helper()
	stub(t, &coderabbitAllowanceForPullRequest, func(
		_ context.Context,
		pullRequest int,
		deps coderabbit.Deps,
		stdout, stderr io.Writer,
	) (coderabbit.AllowanceResult, int) {
		capture.called = true
		capture.deps = deps
		capture.pullRequest = pullRequest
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
				"devtool coderabbit-allowance", "Usage:", "PR_NUMBER", "Exit status",
				"started_at", "24",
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
		status := run([]string{"coderabbit-allowance", "abc"}, &stdout, &stderr, envMap())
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

	t.Run("rejects two pull request numbers", func(t *testing.T) {
		var capture allowanceCapture
		stubAllowance(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run([]string{"coderabbit-allowance", "12", "13"}, &stdout, &stderr, envMap())
		if status != 2 || capture.called {
			t.Fatalf("status = %d called = %v, want usage error", status, capture.called)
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
		if capture.deps.GH == nil || capture.deps.Clock == nil || capture.deps.Sleeper == nil {
			t.Errorf("deps = %+v, want default gh, clock, and sleeper", capture.deps)
		}
		if capture.deps.RepoRoot != "" {
			t.Errorf("RepoRoot = %q, want empty when DEVTOOL_REPO_ROOT is unset", capture.deps.RepoRoot)
		}
		if stdout.String() != "allowance-out\n" || stderr.String() != "allowance-err\n" {
			t.Errorf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
		}
	})

	t.Run("evaluates one pull request's author pool", func(t *testing.T) {
		for _, tc := range []struct {
			argument    string
			pullRequest int
		}{
			{argument: "1", pullRequest: 1},
			{argument: "42", pullRequest: 42},
		} {
			var capture allowanceCapture
			capture.status = 3
			stubAllowanceForPullRequest(t, &capture)
			var accountCapture allowanceCapture
			stubAllowance(t, &accountCapture)
			var stdout, stderr bytes.Buffer
			status := run([]string{"coderabbit-allowance", tc.argument}, &stdout, &stderr, envMap())
			if status != 3 {
				t.Fatalf("%s status = %d, want 3", tc.argument, status)
			}
			if !capture.called || capture.pullRequest != tc.pullRequest {
				t.Fatalf(
					"%s called = %v pullRequest = %d, want %d",
					tc.argument,
					capture.called,
					capture.pullRequest,
					tc.pullRequest,
				)
			}
			if capture.deps.GH == nil || capture.deps.Clock == nil {
				t.Errorf("%s deps = %+v, want default gh and clock", tc.argument, capture.deps)
			}
			if stdout.String() != "allowance-out\n" || stderr.String() != "allowance-err\n" {
				t.Errorf("%s stdout/stderr = %q/%q", tc.argument, stdout.String(), stderr.String())
			}
		}
	})
}

func TestRunCoderabbitAllowanceRepoRoot(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		getenv func(string) string
		want   string
	}{
		{
			name:   "set",
			getenv: envValues(map[string]string{"DEVTOOL_REPO_ROOT": "/trusted"}),
			want:   "/trusted",
		},
		{name: "unset", getenv: envMap(), want: ""},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var capture allowanceCapture
			stubAllowance(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run([]string{"coderabbit-allowance"}, &stdout, &stderr, testCase.getenv)
			if status != capture.status {
				t.Fatalf("status = %d, want %d", status, capture.status)
			}
			if capture.deps.RepoRoot != testCase.want {
				t.Errorf("RepoRoot = %q, want %q", capture.deps.RepoRoot, testCase.want)
			}
		})
	}
}

func TestRunCoderabbitAllowanceUnknownFlag(t *testing.T) {
	var capture allowanceCapture
	stubAllowance(t, &capture)
	var stdout, stderr bytes.Buffer
	status := run([]string{"coderabbit-allowance", "-x"}, &stdout, &stderr, envMap())
	if status != 2 || capture.called {
		t.Fatalf("status = %d called = %v, want usage error", status, capture.called)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "unexpected argument: -x") ||
		!strings.Contains(stderr.String(), "Usage:") {
		t.Errorf("stderr = %q, want unexpected-argument usage error", stderr.String())
	}
}
