package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/docscheck"
)

func TestRunCheckDocsHelp(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"somepath", "--help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := runCheckDocs(args, &stdout, &stderr, envMap(), func() (string, error) {
				t.Error("working directory must not be resolved for help")
				return "", nil
			})
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			if !strings.Contains(stdout.String(), "devtool check-docs") ||
				!strings.Contains(stdout.String(), "Usage:") {
				t.Fatalf("stdout = %q, want help", stdout.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunCheckDocsUsageErrors(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantStderr string
	}{
		{
			name:       "unknown flag",
			args:       []string{"--bogus"},
			wantStderr: "check-docs: unknown flag: --bogus\nusage: check-docs [ROOT]\n",
		},
		{
			name:       "extra argument",
			args:       []string{"/a", "/b"},
			wantStderr: "check-docs: unexpected argument: /b\nusage: check-docs [ROOT]\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			previous := checkDocs
			checkDocs = func(string) ([]docscheck.Violation, error) {
				t.Error("checker must not run for usage errors")
				return nil, nil
			}
			t.Cleanup(func() { checkDocs = previous })
			var stdout, stderr bytes.Buffer
			status := runCheckDocs(tc.args, &stdout, &stderr, envMap(), func() (string, error) {
				t.Error("working directory must not be resolved for usage errors")
				return "", nil
			})
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if stderr.String() != tc.wantStderr {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tc.wantStderr)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

func TestRunCheckDocsRootSelection(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		env   map[string]string
		getwd func() (string, error)
		want  string
	}{
		{
			name: "explicit root overrides environment",
			args: []string{"/arg-root"},
			env:  map[string]string{"DEVTOOL_REPO_ROOT": "/env-root"},
			getwd: func() (string, error) {
				t.Error("working directory must not be read when a root is given")
				return "", nil
			},
			want: "/arg-root",
		},
		{
			name: "environment root",
			env:  map[string]string{"DEVTOOL_REPO_ROOT": "/env-root"},
			getwd: func() (string, error) {
				t.Error("working directory must not be read when DEVTOOL_REPO_ROOT is set")
				return "", nil
			},
			want: "/env-root",
		},
		{
			name:  "working directory",
			getwd: func() (string, error) { return "/current-root", nil },
			want:  "/current-root",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var captured string
			previous := checkDocs
			checkDocs = func(root string) ([]docscheck.Violation, error) {
				captured = root
				return nil, nil
			}
			t.Cleanup(func() { checkDocs = previous })
			var stdout, stderr bytes.Buffer
			status := runCheckDocs(tc.args, &stdout, &stderr, envValues(tc.env), tc.getwd)
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			if captured != tc.want {
				t.Fatalf("checked root = %q, want %q", captured, tc.want)
			}
			if stdout.String() != "check-docs: all internal links are valid\n" {
				t.Fatalf("stdout = %q", stdout.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunCheckDocsWorkingDirectoryFailure(t *testing.T) {
	previous := checkDocs
	checkDocs = func(string) ([]docscheck.Violation, error) {
		t.Error("checker must not run without a root")
		return nil, nil
	}
	t.Cleanup(func() { checkDocs = previous })
	var stdout, stderr bytes.Buffer
	status := runCheckDocs(
		nil,
		&stdout,
		&stderr,
		envMap(),
		func() (string, error) { return "", errors.New("nope") },
	)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	want := "check-docs: cannot determine working directory: nope\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestRunCheckDocsResults(t *testing.T) {
	cases := []struct {
		name       string
		violations []docscheck.Violation
		err        error
		wantStatus int
		wantStdout string
		wantStderr string
	}{
		{
			name:       "clean",
			wantStatus: 0,
			wantStdout: "check-docs: all internal links are valid\n",
		},
		{
			name: "violations",
			violations: []docscheck.Violation{
				{Path: "README.md", Line: 7, Message: "link target 'MISSING.md' does not exist"},
				{Path: "docs/install.md", Line: 3, Message: "a multiline\nmessage"},
			},
			wantStatus: 1,
			wantStdout: "check-docs: 2 violation(s) found\n",
			wantStderr: "check-docs: README.md:7: link target 'MISSING.md' does not exist\n" +
				"check-docs: docs/install.md:3: a multiline\nmessage\n",
		},
		{
			name:       "internal error",
			err:        errors.New("cannot parse Go source"),
			wantStatus: 1,
			wantStderr: "check-docs: cannot parse Go source\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			previous := checkDocs
			checkDocs = func(string) ([]docscheck.Violation, error) {
				return tc.violations, tc.err
			}
			t.Cleanup(func() { checkDocs = previous })
			var stdout, stderr bytes.Buffer
			status := runCheckDocs(
				[]string{"/root"},
				&stdout,
				&stderr,
				envMap(),
				func() (string, error) { return "", nil },
			)
			if status != tc.wantStatus {
				t.Fatalf("status = %d, want %d", status, tc.wantStatus)
			}
			if stdout.String() != tc.wantStdout {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tc.wantStdout)
			}
			if stderr.String() != tc.wantStderr {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}
