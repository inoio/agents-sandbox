package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/docscheck"
)

func TestRunDocsLinkcheckHelp(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"somepath", "--help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			previous := checkDocs
			checkDocs = func(string) ([]docscheck.Violation, error) {
				t.Error("check-docs must not run for help")
				return nil, nil
			}
			t.Cleanup(func() { checkDocs = previous })
			var stdout, stderr bytes.Buffer
			status := runDocsLinkcheck(args, &stdout, &stderr, envMap(), func() (string, error) {
				t.Error("working directory must not be resolved for help")
				return "", nil
			})
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			if !strings.Contains(stdout.String(), "devtool docs-linkcheck") ||
				!strings.Contains(stdout.String(), "Usage:") {
				t.Fatalf("stdout = %q, want help", stdout.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunDocsLinkcheckUsageErrors(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantStderr string
	}{
		{
			name:       "unknown flag",
			args:       []string{"--bogus"},
			wantStderr: "docs-linkcheck: unknown flag: --bogus\nusage: docs-linkcheck [ROOT]\n",
		},
		{
			name:       "extra argument",
			args:       []string{"/a", "/b"},
			wantStderr: "docs-linkcheck: unexpected argument: /b\nusage: docs-linkcheck [ROOT]\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			previous := checkDocs
			checkDocs = func(string) ([]docscheck.Violation, error) {
				t.Error("check-docs must not run for usage errors")
				return nil, nil
			}
			t.Cleanup(func() { checkDocs = previous })
			var stdout, stderr bytes.Buffer
			status := runDocsLinkcheck(tc.args, &stdout, &stderr, envMap(), func() (string, error) {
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

func TestRunDocsLinkcheckWorkingDirectoryFailure(t *testing.T) {
	previous := checkDocs
	checkDocs = func(string) ([]docscheck.Violation, error) {
		t.Error("check-docs must not run without a root")
		return nil, nil
	}
	t.Cleanup(func() { checkDocs = previous })
	var stdout, stderr bytes.Buffer
	status := runDocsLinkcheck(
		nil,
		&stdout,
		&stderr,
		envMap(),
		func() (string, error) { return "", errors.New("nope") },
	)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	want := "docs-linkcheck: cannot determine working directory: nope\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestRunDocsLinkcheckRootSelection(t *testing.T) {
	argRoot := t.TempDir()
	envRoot := t.TempDir()
	workRoot := t.TempDir()
	cases := []struct {
		name  string
		args  []string
		env   map[string]string
		getwd func() (string, error)
		want  string
	}{
		{
			name: "explicit root overrides environment",
			args: []string{argRoot},
			env:  map[string]string{"DEVTOOL_REPO_ROOT": envRoot},
			getwd: func() (string, error) {
				t.Error("working directory must not be read when a root is given")
				return "", nil
			},
			want: argRoot,
		},
		{
			name: "environment root",
			env:  map[string]string{"DEVTOOL_REPO_ROOT": envRoot},
			getwd: func() (string, error) {
				t.Error("working directory must not be read when DEVTOOL_REPO_ROOT is set")
				return "", nil
			},
			want: envRoot,
		},
		{
			name:  "working directory",
			getwd: func() (string, error) { return workRoot, nil },
			want:  workRoot,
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
			status := runDocsLinkcheck(tc.args, &stdout, &stderr, envValues(tc.env), tc.getwd)
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			if captured != tc.want {
				t.Fatalf("check-docs root = %q, want %q", captured, tc.want)
			}
			wantStdout := "check-docs: all internal links are valid\ndocs-examples: ok\n"
			if stdout.String() != wantStdout {
				t.Fatalf("stdout = %q, want %q", stdout.String(), wantStdout)
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunDocsLinkcheckComposesBothChecks(t *testing.T) {
	t.Run("clean", func(t *testing.T) {
		root := t.TempDir()
		writeDocsExampleFixture(t, root, "docs/page.md", "# Page\n")
		var stdout, stderr bytes.Buffer
		status := runDocsLinkcheck(
			[]string{root},
			&stdout,
			&stderr,
			envMap(),
			func() (string, error) { return "", nil },
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "check-docs: all internal links are valid\ndocs-examples: ok\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("check-docs fails while examples still run", func(t *testing.T) {
		root := t.TempDir()
		writeDocsExampleFixture(t, root, "docs/page.md", "# Page\n")
		previous := checkDocs
		checkDocs = func(string) ([]docscheck.Violation, error) {
			return []docscheck.Violation{{Path: "README.md", Line: 1, Message: "broken"}}, nil
		}
		t.Cleanup(func() { checkDocs = previous })
		var stdout, stderr bytes.Buffer
		status := runDocsLinkcheck(
			[]string{root},
			&stdout,
			&stderr,
			envMap(),
			func() (string, error) { return "", nil },
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stdout.String() != "check-docs: 1 violation(s) found\ndocs-examples: ok\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
		if stderr.String() != "check-docs: README.md:1: broken\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("examples fail while check-docs passes", func(t *testing.T) {
		root := t.TempDir()
		writeDocsExampleFixture(t, root, "docs/page.md",
			"<!-- doc-example: config -->\n```yaml\nports:\n  - 3000\n```\n")
		var stdout, stderr bytes.Buffer
		status := runDocsLinkcheck(
			[]string{root},
			&stdout,
			&stderr,
			envMap(),
			func() (string, error) { return "", nil },
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.HasPrefix(
			stdout.String(),
			"check-docs: all internal links are valid\ndocs/page.md:2: config example:",
		) {
			t.Fatalf("stdout = %q", stdout.String())
		}
		if stderr.String() != "docs-examples: 1 violation(s)\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("both fail", func(t *testing.T) {
		root := t.TempDir()
		writeDocsExampleFixture(t, root, "docs/page.md",
			"<!-- doc-example: config -->\n```yaml\nports:\n  - 3000\n```\n")
		previous := checkDocs
		checkDocs = func(string) ([]docscheck.Violation, error) {
			return []docscheck.Violation{{Path: "README.md", Line: 1, Message: "broken"}}, nil
		}
		t.Cleanup(func() { checkDocs = previous })
		var stdout, stderr bytes.Buffer
		status := runDocsLinkcheck(
			[]string{root},
			&stdout,
			&stderr,
			envMap(),
			func() (string, error) { return "", nil },
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.HasPrefix(stdout.String(), "check-docs: 1 violation(s) found\ndocs/page.md:2: config example:") {
			t.Fatalf("stdout = %q", stdout.String())
		}
		if !strings.Contains(stderr.String(), "check-docs: README.md:1: broken\n") ||
			!strings.Contains(stderr.String(), "docs-examples: 1 violation(s)\n") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})
}
