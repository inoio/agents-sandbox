package coveragepatch

import (
	"bytes"
	"errors"
	"io/fs"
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

	stderr.Reset()
	if status := Run([]string{"--unknown"}, strings.NewReader(""), &stdout, &stderr); status != 2 {
		t.Errorf("--unknown status = %d, want 2 (stderr: %s)", status, stderr.String())
	}
	if !strings.Contains(stderr.String(), "flag provided but not defined") {
		t.Errorf("--unknown stderr = %q, want flag error", stderr.String())
	}

	stderr.Reset()
	if status := Run([]string{"extra-positional"}, strings.NewReader(""), &stdout, &stderr); status != 2 {
		t.Errorf("extra-positional status = %d, want 2 (stderr: %s)", status, stderr.String())
	}
	if !strings.Contains(stderr.String(), "unexpected argument: extra-positional") {
		t.Errorf("extra-positional stderr = %q, want argument error", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	missingRepo := []string{
		"--repo", filepath.Join(t.TempDir(), "missing"),
		"--profile", "coverage.out",
		"--diff", "missing.diff",
	}
	if status := Run(missingRepo, strings.NewReader(""), &stdout, &stderr); status != 2 {
		t.Errorf("missing repo status = %d, want 2 (stderr: %s)", status, stderr.String())
	}
}

func TestRunUsageErrorsDoNotReadInputs(t *testing.T) {
	t.Parallel()

	repo := writeRunFixture(t)
	writeFixtureFile(t, filepath.Join(repo, "a.go"), "package a\n")
	profilePath := filepath.Join(repo, "coverage.out")
	writeFixtureFile(t, profilePath, "mode: set\nexample.com/fixture/a.go:1.1,1.9 1 1\n")

	for _, extra := range [][]string{{"--unknown"}, {"extra-positional"}} {
		args := append([]string{"--repo", repo, "--profile", profilePath, "--diff", "-"}, extra...)
		var stdout, stderr bytes.Buffer
		if status := Run(args, strings.NewReader(""), &stdout, &stderr); status != 2 {
			t.Errorf("Run(%v) status = %d, want 2 (stderr: %s)", args, status, stderr.String())
		}
		if strings.Contains(stdout.String(), "coverable added lines") {
			t.Errorf("Run(%v) reported a summary despite usage error: %q", args, stdout.String())
		}
		if strings.Contains(stderr.String(), "coverage-patch: read") {
			t.Errorf("Run(%v) proceeded past flag parsing: %q", args, stderr.String())
		}
	}
}

func TestParseFlags(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer
	options, status, done := parseFlags(
		[]string{"--repo", "/repo", "--profile", "/profile.out", "--diff", "/changes.diff"},
		&stderr,
	)
	want := cliOptions{repo: "/repo", profilePath: "/profile.out", diffPath: "/changes.diff"}
	if done || status != 0 || options != want {
		t.Errorf("parseFlags(valid) = (%+v, %d, %v), want (%+v, 0, false)", options, status, done, want)
	}

	stderr.Reset()
	if _, status, done := parseFlags([]string{"--help"}, &stderr); !done || status != 0 {
		t.Errorf("parseFlags(--help) = status %d, done %v, want 0, true", status, done)
	}

	stderr.Reset()
	if _, status, done := parseFlags([]string{"--unknown"}, &stderr); !done || status != 2 {
		t.Errorf("parseFlags(--unknown) = status %d, done %v, want 2, true", status, done)
	}
	if !strings.Contains(stderr.String(), "flag provided but not defined") {
		t.Errorf("parseFlags(--unknown) stderr = %q, want flag error", stderr.String())
	}

	stderr.Reset()
	if _, status, done := parseFlags([]string{"extra"}, &stderr); !done || status != 2 {
		t.Errorf("parseFlags(extra) = status %d, done %v, want 2, true", status, done)
	}
	if !strings.Contains(stderr.String(), "unexpected argument: extra") {
		t.Errorf("parseFlags(extra) stderr = %q, want argument error", stderr.String())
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
	if !strings.Contains(stdout.String(), "1/2 coverable added lines covered (50.00%); 1 uncovered") {
		t.Errorf("stdout %q does not contain the summary", stdout.String())
	}
}

func TestRunCleanSummaryWithMultipleCoveredLines(t *testing.T) {
	t.Parallel()

	repo := writeRunFixture(t)
	writeFixtureFile(t, filepath.Join(repo, "a.go"), "package a\nfunc one() {}\nfunc two() {}\n")
	profilePath := filepath.Join(repo, "coverage.out")
	writeFixtureFile(t, profilePath,
		"mode: set\n"+
			"example.com/fixture/a.go:2.1,2.12 1 1\n"+
			"example.com/fixture/a.go:3.1,3.12 1 1\n")
	diff := `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -0,0 +2,2 @@
+func one() {}
+func two() {}
`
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
	if !strings.Contains(stdout.String(), "2/2 coverable added lines covered (100.00%)") {
		t.Errorf("stdout = %q, want clean summary", stdout.String())
	}
	if strings.Contains(stdout.String(), "uncovered") {
		t.Errorf("clean stdout unexpectedly mentions uncovered lines: %q", stdout.String())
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
		name       string
		args       []string
		wantStderr string
	}{
		{
			name: "missing diff file",
			args: []string{
				"--repo",
				repo,
				"--profile",
				profilePath,
				"--diff",
				filepath.Join(repo, "missing.diff"),
			},
			wantStderr: "read diff:",
		},
		{
			name:       "missing profile",
			args:       []string{"--repo", repo, "--profile", filepath.Join(repo, "missing.out"), "--diff", "-"},
			wantStderr: "read coverage profile:",
		},
		{
			name:       "missing codecov config",
			args:       []string{"--repo", t.TempDir(), "--profile", profilePath, "--diff", "-"},
			wantStderr: "read .codecov.yml:",
		},
		{
			name:       "missing go.mod",
			args:       []string{"--repo", noGoMod, "--profile", profilePath, "--diff", "-"},
			wantStderr: "read go.mod:",
		},
		{
			name:       "go.mod without module directive",
			args:       []string{"--repo", noModuleDirective, "--profile", profilePath, "--diff", "-"},
			wantStderr: "go.mod has no module directive",
		},
		{
			name:       "malformed codecov config",
			args:       []string{"--repo", malformedConfig, "--profile", profilePath, "--diff", "-"},
			wantStderr: "parse .codecov.yml:",
		},
		{
			name:       "malformed profile",
			args:       []string{"--repo", malformedProfile, "--profile", malformedProfilePath, "--diff", "-"},
			wantStderr: "coverage profile line 2:",
		},
	}
	for _, c := range cases {
		var stdout, stderr bytes.Buffer
		if status := Run(c.args, strings.NewReader(""), &stdout, &stderr); status != 2 {
			t.Errorf("%s: status = %d, want 2 (stderr: %s)", c.name, status, stderr.String())
		}
		if !strings.Contains(stderr.String(), c.wantStderr) {
			t.Errorf("%s: stderr = %q, want substring %q", c.name, stderr.String(), c.wantStderr)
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
	if !strings.Contains(stderr.String(), "read diff from stdin:") {
		t.Errorf("stdin read error stderr = %q, want stdin error", stderr.String())
	}
}

func TestReadDiffAndInputFileErrorsWrap(t *testing.T) {
	t.Parallel()

	if _, err := readDiff("-", errorReader{}); err == nil {
		t.Error("readDiff accepted a failing reader")
	} else {
		if !strings.Contains(err.Error(), "read diff from stdin:") {
			t.Errorf("readDiff stdin error = %q, want stdin prefix", err)
		}
		if errors.Unwrap(err) == nil {
			t.Errorf("readDiff stdin error %v does not wrap reader error", err)
		}
	}

	missing := filepath.Join(t.TempDir(), "missing.diff")
	if _, err := readDiff(missing, strings.NewReader("")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("readDiff missing file error = %v, want fs.ErrNotExist", err)
	}

	if _, err := readInputFile(filepath.Join(t.TempDir(), "missing"), "fixture"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("readInputFile missing file error = %v, want fs.ErrNotExist", err)
	} else if !strings.Contains(err.Error(), "read fixture:") {
		t.Errorf("readInputFile error = %q, want fixture prefix", err)
	}

	path := filepath.Join(t.TempDir(), "input")
	writeFixtureFile(t, path, "contents")
	data, err := readInputFile(path, "fixture")
	if err != nil {
		t.Fatalf("readInputFile existing file: %v", err)
	}
	if string(data) != "contents" {
		t.Errorf("readInputFile data = %q, want contents", data)
	}
}

func TestReportSourceLineBounds(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()
	writeFixtureFile(t, filepath.Join(repo, "no_newline.go"), "package a")
	writeFixtureFile(t, filepath.Join(repo, "multi.go"), "line one\nline two")
	var stdout bytes.Buffer
	report(&stdout, repo, Result{
		Total:   3,
		Covered: 1,
		Uncovered: []Location{
			{Path: "no_newline.go", Line: 1},
			{Path: "multi.go", Line: 0},
			{Path: "multi.go", Line: 3},
		},
	})
	for _, want := range []string{
		"no_newline.go:1: package a\n",
		"multi.go:0\n",
		"multi.go:3\n",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("report stdout %q does not contain %q", stdout.String(), want)
		}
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

	cases := []struct {
		name  string
		goMod string
		want  string
	}{
		{
			name:  "quoted path",
			goMod: "// comment\n\ngo 1.27\nmodule \"example.com/quoted\"\n",
			want:  "example.com/quoted",
		},
		{
			name:  "tab after module",
			goMod: "module\texample.com/tabbed\n\ngo 1.27\n",
			want:  "example.com/tabbed",
		},
		{
			name:  "quoted escape sequence",
			goMod: "module \"example.com/\\x66ixture\"\n\ngo 1.27\n",
			want:  "example.com/fixture",
		},
		{
			name:  "raw quoted path",
			goMod: "module `example.com/raw`\n\ngo 1.27\n",
			want:  "example.com/raw",
		},
	}
	for _, c := range cases {
		module, err := parseModulePath([]byte(c.goMod))
		if err != nil {
			t.Fatalf("parseModulePath(%s): %v", c.name, err)
		}
		if module != c.want {
			t.Errorf("parseModulePath(%s) = %q, want %q", c.name, module, c.want)
		}
	}
	if _, err := parseModulePath([]byte("go 1.27\n")); err == nil {
		t.Error("parseModulePath accepted a go.mod without a module directive")
	}
	if _, err := parseModulePath([]byte("module\n")); err == nil {
		t.Error("parseModulePath accepted a module directive without a path")
	} else if !strings.Contains(err.Error(), "go.mod has no module directive") {
		t.Errorf("parseModulePath(module) error = %q, want no module directive", err)
	}
	if _, err := parseModulePath([]byte("module \"example.com/bad\\q\"\n")); err == nil {
		t.Error("parseModulePath accepted a malformed quoted module path")
	} else {
		if !strings.Contains(err.Error(), "invalid module directive:") {
			t.Errorf("parseModulePath malformed quote error = %q, want invalid module prefix", err)
		}
		if errors.Unwrap(err) == nil {
			t.Errorf("parseModulePath malformed quote error %v does not wrap the unquote error", err)
		}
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
