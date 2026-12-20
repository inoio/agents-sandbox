package coveragepatch

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunHelpAndUsageErrors(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	if status := Run([]string{"--help"}, strings.NewReader(""), &stdout, &stderr); status != 0 {
		t.Errorf("--help status = %d, want 0", status)
	}
	if !strings.Contains(stderr.String(), "Usage:") {
		t.Errorf("--help stderr = %q, want usage text", stderr.String())
	}

	cases := [][]string{
		{"--unknown"},
		{"extra-positional"},
		{"--repo", filepath.Join(t.TempDir(), "missing"), "--profile", "coverage.out", "--diff", "missing.diff"},
	}
	for _, args := range cases {
		stdout.Reset()
		stderr.Reset()
		if status := Run(args, strings.NewReader(""), &stdout, &stderr); status != 2 {
			t.Errorf("Run(%v) status = %d, want 2 (stderr: %s)", args, status, stderr.String())
		}
	}
}

func TestRunReportsUncoveredAddedLines(t *testing.T) {
	t.Parallel()

	repo := writeRunFixture(t)
	source := "package a\n\nfunc one() int { return 1 }\n// comment\n"
	writeFixtureFile(t, filepath.Join(repo, "a.go"), source)
	profile := "mode: set\n" +
		"example.com/fixture/a.go:1.1,1.9 1 1\n" +
		"example.com/fixture/a.go:3.1,3.24 1 0\n"
	profilePath := filepath.Join(repo, "coverage.out")
	writeFixtureFile(t, profilePath, profile)
	diff := `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -0,0 +1,4 @@
+package a
+
+func one() int { return 1 }
+// comment
`
	diffPath := filepath.Join(repo, "changes.diff")
	writeFixtureFile(t, diffPath, diff)

	var stdout, stderr bytes.Buffer
	status := Run(
		[]string{"--repo", repo, "--profile", profilePath, "--diff", diffPath},
		strings.NewReader(""),
		&stdout,
		&stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1\nstdout:\n%s\nstderr:\n%s", status, stdout.String(), stderr.String())
	}
	wantLine := "a.go:3: func one() int { return 1 }"
	if !strings.Contains(stdout.String(), wantLine) {
		t.Errorf("stdout %q does not contain %q", stdout.String(), wantLine)
	}
	if !strings.Contains(stdout.String(), "1/2 coverable added lines covered (50.00%)") {
		t.Errorf("stdout %q does not contain the summary", stdout.String())
	}
}

func TestRunCleanFromStdinDiff(t *testing.T) {
	t.Parallel()

	repo := writeRunFixture(t)
	writeFixtureFile(t, filepath.Join(repo, "a.go"), "package a\nfunc one() int { return 1 }\n")
	profilePath := filepath.Join(repo, "coverage.out")
	writeFixtureFile(t, profilePath, "mode: set\nexample.com/fixture/a.go:2.1,2.24 1 1\n")
	diff := `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -0,0 +2 @@
+func one() int { return 1 }
`
	var stdout, stderr bytes.Buffer
	status := Run(
		[]string{"--repo", repo, "--profile", profilePath, "--diff", "-"},
		strings.NewReader(diff),
		&stdout,
		&stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0\nstdout:\n%s\nstderr:\n%s", status, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "1/1 coverable added lines covered (100.00%)") {
		t.Errorf("stdout = %q, want clean summary", stdout.String())
	}
	if strings.Contains(stdout.String(), "a.go:2:") {
		t.Errorf("clean output unexpectedly listed a line: %q", stdout.String())
	}
}

func TestRunNoCoverableLines(t *testing.T) {
	t.Parallel()

	repo := writeRunFixture(t)
	writeFixtureFile(t, filepath.Join(repo, "a.go"), "package a\n// comment\n")
	profilePath := filepath.Join(repo, "coverage.out")
	writeFixtureFile(t, profilePath, "mode: set\nexample.com/fixture/a.go:1.1,1.9 1 1\n")
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -0,0 +2 @@\n+// comment\n"
	var stdout, stderr bytes.Buffer
	status := Run(
		[]string{"--repo", repo, "--profile", profilePath, "--diff", "-"},
		strings.NewReader(diff),
		&stdout,
		&stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if !strings.Contains(stdout.String(), "no coverable added lines") {
		t.Errorf("stdout = %q, want no-coverable-lines summary", stdout.String())
	}
}

func TestRunInputErrors(t *testing.T) {
	t.Parallel()

	repo := writeRunFixture(t)
	profilePath := filepath.Join(repo, "coverage.out")
	writeFixtureFile(t, profilePath, "mode: set\nexample.com/fixture/a.go:1.1,1.9 1 1\n")

	noGoMod := t.TempDir()
	writeFixtureFile(t, filepath.Join(noGoMod, ".codecov.yml"), codecovIgnoreConfig)
	noModuleDirective := t.TempDir()
	writeFixtureFile(t, filepath.Join(noModuleDirective, "go.mod"), "go 1.27\n")
	writeFixtureFile(t, filepath.Join(noModuleDirective, ".codecov.yml"), codecovIgnoreConfig)
	malformedConfig := writeRunFixture(t)
	writeFixtureFile(t, filepath.Join(malformedConfig, ".codecov.yml"), "coverage: [\n")
	malformedProfile := writeRunFixture(t)
	malformedProfilePath := filepath.Join(malformedProfile, "coverage.out")
	writeFixtureFile(t, malformedProfilePath, "mode: set\nbad line\n")

	cases := []struct {
		name string
		args []string
	}{
		{
			name: "missing diff file",
			args: []string{"--repo", repo, "--profile", profilePath, "--diff", filepath.Join(repo, "missing.diff")},
		},
		{
			name: "missing profile",
			args: []string{"--repo", repo, "--profile", filepath.Join(repo, "missing.out"), "--diff", "-"},
		},
		{
			name: "missing codecov config",
			args: []string{"--repo", t.TempDir(), "--profile", profilePath, "--diff", "-"},
		},
		{
			name: "missing go.mod",
			args: []string{"--repo", noGoMod, "--profile", profilePath, "--diff", "-"},
		},
		{
			name: "go.mod without module directive",
			args: []string{"--repo", noModuleDirective, "--profile", profilePath, "--diff", "-"},
		},
		{
			name: "malformed codecov config",
			args: []string{"--repo", malformedConfig, "--profile", profilePath, "--diff", "-"},
		},
		{
			name: "malformed profile",
			args: []string{"--repo", malformedProfile, "--profile", malformedProfilePath, "--diff", "-"},
		},
	}
	for _, c := range cases {
		var stdout, stderr bytes.Buffer
		if status := Run(c.args, strings.NewReader(""), &stdout, &stderr); status != 2 {
			t.Errorf("%s: status = %d, want 2 (stderr: %s)", c.name, status, stderr.String())
		}
	}

	var stdout, stderr bytes.Buffer
	status := Run(
		[]string{"--repo", repo, "--profile", profilePath, "--diff", "-"},
		errorReader{},
		&stdout,
		&stderr,
	)
	if status != 2 {
		t.Errorf("stdin read error status = %d, want 2 (stderr: %s)", status, stderr.String())
	}
}

func TestRunReportsLinesWithoutSource(t *testing.T) {
	t.Parallel()

	repo := writeRunFixture(t)
	writeFixtureFile(t, filepath.Join(repo, "short.go"), "package a\n")
	profilePath := filepath.Join(repo, "coverage.out")
	writeFixtureFile(t, profilePath,
		"mode: set\n"+
			"example.com/fixture/missing.go:1.1,1.3 1 0\n"+
			"example.com/fixture/short.go:5.1,5.3 1 0\n")
	diff := `diff --git a/missing.go b/missing.go
--- a/missing.go
+++ b/missing.go
@@ -0,0 +1 @@
+package a
diff --git a/short.go b/short.go
--- a/short.go
+++ b/short.go
@@ -0,0 +5 @@
+func f() {}
`
	var stdout, stderr bytes.Buffer
	status := Run(
		[]string{"--repo", repo, "--profile", profilePath, "--diff", "-"},
		strings.NewReader(diff),
		&stdout,
		&stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1; stderr: %s", status, stderr.String())
	}
	for _, want := range []string{"missing.go:1\n", "short.go:5\n"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout %q does not contain %q", stdout.String(), want)
		}
	}
}

func TestParseModulePath(t *testing.T) {
	t.Parallel()

	module, err := parseModulePath([]byte("// comment\n\ngo 1.27\nmodule \"example.com/quoted\"\n"))
	if err != nil {
		t.Fatalf("parseModulePath: %v", err)
	}
	if module != "example.com/quoted" {
		t.Errorf("module = %q, want example.com/quoted", module)
	}
	if _, err := parseModulePath([]byte("go 1.27\n")); err == nil {
		t.Error("parseModulePath accepted a go.mod without a module directive")
	}
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) {
	return 0, errors.New("read failed")
}

func writeRunFixture(tb testing.TB) string {
	tb.Helper()
	repo := tb.TempDir()
	writeFixtureFile(tb, filepath.Join(repo, "go.mod"), "module example.com/fixture\n\ngo 1.27\n")
	writeFixtureFile(tb, filepath.Join(repo, ".codecov.yml"), codecovIgnoreConfig)
	return repo
}

func writeFixtureFile(tb testing.TB, path, content string) {
	tb.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		tb.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		tb.Fatalf("write %s: %v", path, err)
	}
}
