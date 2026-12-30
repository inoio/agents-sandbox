package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeDocsExampleFixture(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestRunDocsExamplesHelpAndUsage(t *testing.T) {
	t.Run("help", func(t *testing.T) {
		for _, arg := range []string{"-h", "--help"} {
			var stdout, stderr bytes.Buffer
			status := run([]string{"docs-examples", arg}, &stdout, &stderr, envMap())
			if status != 0 {
				t.Fatalf("%s status = %d, want 0", arg, status)
			}
			if !strings.Contains(stdout.String(), "devtool docs-examples") {
				t.Errorf("%s stdout = %q, want devtool docs-examples", arg, stdout.String())
			}
			if stderr.Len() != 0 {
				t.Errorf("%s stderr = %q, want empty", arg, stderr.String())
			}
		}
	})

	t.Run("two positionals", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		status := run([]string{"docs-examples", "one", "two"}, &stdout, &stderr, envMap())
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if !strings.Contains(stderr.String(), "unexpected argument") {
			t.Errorf("stderr = %q, want unexpected argument", stderr.String())
		}
	})

	t.Run("unknown flag", func(t *testing.T) {
		for _, arg := range []string{"--bogus", "-x"} {
			var stdout, stderr bytes.Buffer
			status := run([]string{"docs-examples", arg}, &stdout, &stderr, envMap())
			if status != 2 {
				t.Fatalf("%s status = %d, want 2", arg, status)
			}
			if stdout.Len() != 0 {
				t.Errorf("%s stdout = %q, want empty", arg, stdout.String())
			}
			want := "docs-examples: unknown flag: " + arg + "\n"
			if stderr.String() != want {
				t.Errorf("%s stderr = %q, want %q", arg, stderr.String(), want)
			}
		}
	})
}

func TestRunDocsExamplesCleanAndViolation(t *testing.T) {
	t.Run("clean", func(t *testing.T) {
		root := t.TempDir()
		writeDocsExampleFixture(t, root, "docs/configuration/networking.md",
			"<!-- doc-example: config -->\n```yaml\nports:\n  - \"3000\"\n```\n")
		var stdout, stderr bytes.Buffer
		status := run([]string{"docs-examples", root}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "docs-examples: ok\n" {
			t.Errorf("stdout = %q, want %q", stdout.String(), "docs-examples: ok\n")
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("violation", func(t *testing.T) {
		root := t.TempDir()
		writeDocsExampleFixture(t, root, "docs/configuration/networking.md",
			"<!-- doc-example: config -->\n```yaml\nports:\n  - 3000\n```\n")
		var stdout, stderr bytes.Buffer
		status := run([]string{"docs-examples", root}, &stdout, &stderr, envMap())
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		for _, want := range []string{
			"docs/configuration/networking.md:2: config example:",
			"launcher config ports",
		} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("stdout = %q, want %q", stdout.String(), want)
			}
		}
		if stderr.String() != "docs-examples: 1 violation(s)\n" {
			t.Errorf("stderr = %q, want %q", stderr.String(), "docs-examples: 1 violation(s)\n")
		}
	})
}

func TestRunDocsExamplesDefaultsRootFromEnvironment(t *testing.T) {
	root := t.TempDir()
	writeDocsExampleFixture(t, root, "docs/page.md",
		"<!-- doc-example: config -->\n```yaml\nports:\n  - 3000\n```\n")
	var stdout, stderr bytes.Buffer
	status := run(
		[]string{"docs-examples"},
		&stdout, &stderr,
		envValues(map[string]string{"DEVTOOL_REPO_ROOT": root}),
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1; stderr: %s", status, stderr.String())
	}
	if !strings.Contains(stdout.String(), "docs/page.md:2: config example:") {
		t.Errorf("stdout = %q, want the violation from DEVTOOL_REPO_ROOT", stdout.String())
	}
}

func TestRunDocsExamplesDefaultsRootFromWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	writeDocsExampleFixture(t, root, "docs/page.md", "# Page\n")
	stub(t, &workingDirectory, func() (string, error) { return root, nil })
	var stdout, stderr bytes.Buffer
	status := run([]string{"docs-examples"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if stdout.String() != "docs-examples: ok\n" {
		t.Errorf("stdout = %q, want ok", stdout.String())
	}
}

func TestRunDocsExamplesReportsWorkingDirectoryFailure(t *testing.T) {
	stub(t, &workingDirectory, func() (string, error) {
		return "", errors.New("no working directory")
	})
	var stdout, stderr bytes.Buffer
	status := run([]string{"docs-examples"}, &stdout, &stderr, envMap())
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "docs-examples: working directory: no working directory") {
		t.Errorf("stderr = %q, want working directory error", stderr.String())
	}
}

func TestRunDocsExamplesReportsMissingRoot(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	var stdout, stderr bytes.Buffer
	status := run([]string{"docs-examples", missing}, &stdout, &stderr, envMap())
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "docs-examples:") {
		t.Errorf("stderr = %q, want docs-examples error", stderr.String())
	}
}

func TestRunDocsExamplesRootHelpListsCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"--help"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	if !strings.Contains(stdout.String(), "docs-examples") {
		t.Errorf("root help = %q, want docs-examples", stdout.String())
	}
}
