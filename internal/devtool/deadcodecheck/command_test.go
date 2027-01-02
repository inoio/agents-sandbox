package deadcodecheck

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

type commandCall struct {
	argv    []string
	options proc.Options
}

type fakeCommandRunner struct {
	calls []commandCall
	run   func(argv []string, options proc.Options) (proc.Output, error)
}

func (r *fakeCommandRunner) Run(
	_ context.Context,
	argv []string,
	options proc.Options,
) (proc.Output, error) {
	cloned := options
	cloned.Env = slices.Clone(options.Env)
	r.calls = append(r.calls, commandCall{argv: slices.Clone(argv), options: cloned})
	return r.run(argv, options)
}

func writeSource(t *testing.T, repo, path, content string) {
	t.Helper()
	fullPath := filepath.Join(repo, path)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(fullPath), err)
	}
	if err := os.WriteFile(fullPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", fullPath, err)
	}
}

func reportJSON(file string, line int) string {
	return fmt.Sprintf(
		`[{"Name":"p","Path":"example.com/p","Funcs":[{"Name":"Dead","Position":{"File":%q,"Line":%d,"Col":6}}]}]`,
		file,
		line,
	)
}

func emptyReport() string { return "[]" }

func markedSource() string {
	return "package main\n\n//deadcode:ignore reason=\"test seam\"\nfunc Dead() {}\n"
}

func unmarkedSource() string { return "package main\n\nfunc Dead() {}\n" }

func standardOptions(repo string) Options {
	return Options{Repo: repo, Version: "v0.54.0", Package: "./...", Tags: nil}
}

func configName(tags string) string { return configurationName(tags) }

// reportsByTags returns fake runner responses keyed by the -tags value, plus a
// clean git ls-files response carrying files.
func fixtureRunner(
	t *testing.T,
	reports map[string]string,
	files ...string,
) *fakeCommandRunner {
	t.Helper()
	return &fakeCommandRunner{
		run: func(argv []string, _ proc.Options) (proc.Output, error) {
			if len(argv) > 0 && argv[0] == "git" {
				return proc.Output{Stdout: strings.Join(files, "\n") + "\n"}, nil
			}
			tags := ""
			for index := 0; index+1 < len(argv); index++ {
				if argv[index] == "-tags" {
					tags = argv[index+1]
				}
			}
			report, ok := reports[tags]
			if !ok {
				t.Fatalf("unexpected go tags %q in argv %v", tags, argv)
			}
			return proc.Output{Stdout: report}, nil
		},
	}
}

func runFixture(
	t *testing.T,
	runner proc.Runner,
	options Options,
) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := Run(context.Background(), runner, options, &stdout, &stderr)
	return status, stdout.String(), stderr.String()
}

func matrixReports(report string) map[string]string {
	reports := map[string]string{}
	for _, tags := range matrixTags {
		reports[tags] = report
	}
	return reports
}

func TestExitStatuses(t *testing.T) {
	t.Parallel()
	if exitClean != 0 || exitDiagnosis != 1 || exitError != 2 {
		t.Fatalf(
			"exit statuses = (%d, %d, %d), want (0, 1, 2)",
			exitClean,
			exitDiagnosis,
			exitError,
		)
	}
}

func TestConfigurationName(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"":                                      "no-tags",
		"microsandbox_ffi_path":                 "microsandbox_ffi_path",
		"integration msb microsandbox_ffi_path": "integration+msb+microsandbox_ffi_path",
	}
	for tags, want := range cases {
		if got := configName(tags); got != want {
			t.Errorf("configurationName(%q) = %q, want %q", tags, got, want)
		}
	}
}

func TestRunCleanMatrix(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeSource(t, repo, "a.go", markedSource())
	reports := matrixReports(reportJSON("a.go", 4))
	runner := fixtureRunner(t, reports, "a.go")

	status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
	if status != exitClean || stdout != "" || stderr != "" {
		t.Fatalf("Run = (%d, %q, %q), want silent clean", status, stdout, stderr)
	}
	if len(runner.calls) != 5 {
		t.Fatalf("calls = %d, want four go analyses and one git ls-files", len(runner.calls))
	}
	for index, config := range configurations(nil) {
		call := runner.calls[index]
		wantArgv := []string{
			"go",
			"run",
			"golang.org/x/tools/cmd/deadcode@v0.54.0",
			"-json",
			"-tags",
			config.tags,
			"./...",
		}
		if !slices.Equal(call.argv, wantArgv) {
			t.Errorf("go call %d argv = %v, want %v", index, call.argv, wantArgv)
		}
		if call.options.Dir != repo || call.options.Stdin != nil ||
			call.options.Grace != 0 || call.options.Interactive {
			t.Errorf("go call %d options = %+v", index, call.options)
		}
		if !containsEntry(call.options.Env, "CGO_ENABLED=1") {
			t.Errorf("go call %d env omitted CGO_ENABLED=1", index)
		}
	}
	gitCall := runner.calls[4]
	if !slices.Equal(gitCall.argv, []string{"git", "ls-files", "*.go"}) {
		t.Errorf("git argv = %v", gitCall.argv)
	}
	if gitCall.options.Dir != repo || gitCall.options.Stdin != nil ||
		gitCall.options.Grace != 0 || gitCall.options.Interactive ||
		!containsEntry(gitCall.options.Env, "CGO_ENABLED=1") {
		t.Errorf("git options = %+v", gitCall.options)
	}
}

func containsEntry(entries []string, wanted string) bool {
	return slices.Contains(entries, wanted)
}

func TestRunForwardsAnalysisStderrOnSuccess(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeSource(t, repo, "a.go", "package main\n")
	runner := &fakeCommandRunner{run: func(argv []string, _ proc.Options) (proc.Output, error) {
		if argv[0] == "git" {
			return proc.Output{Stdout: "a.go\n"}, nil
		}
		return proc.Output{Stdout: emptyReport(), Stderr: "warning: cache note\n"}, nil
	}}

	status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
	if status != exitClean || stdout != "" {
		t.Fatalf("Run = (%d, %q, %q), want clean", status, stdout, stderr)
	}
	if stderr != strings.Repeat("warning: cache note\n", len(matrixTags)) {
		t.Fatalf("stderr = %q, want forwarded warnings", stderr)
	}
}

func TestRunFailsOnUnmarkedFinding(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeSource(t, repo, "a.go", unmarkedSource())
	reports := map[string]string{}
	for _, config := range configurations(nil) {
		reports[config.tags] = emptyReport()
	}
	reports["integration microsandbox_ffi_path"] = reportJSON("a.go", 3)
	runner := fixtureRunner(t, reports, "a.go")

	status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
	if status != exitDiagnosis {
		t.Fatalf("Run status = %d, want %d; stdout=%q stderr=%q", status, exitDiagnosis, stdout, stderr)
	}
	for _, want := range []string{"a.go:3", "unreachable func: Dead", "integration+microsandbox_ffi_path"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want empty", stderr)
	}
}

func TestRunMergesFindingSourcesAcrossConfigurations(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeSource(t, repo, "a.go", unmarkedSource())
	reports := map[string]string{}
	for _, config := range configurations(nil) {
		reports[config.tags] = reportJSON("a.go", 3)
	}
	runner := fixtureRunner(t, reports, "a.go")

	status, stdout, _ := runFixture(t, runner, standardOptions(repo))
	if status != exitDiagnosis {
		t.Fatalf("Run status = %d, want %d", status, exitDiagnosis)
	}
	wantSources := strings.Join([]string{
		"integration+microsandbox_ffi_path",
		"integration+msb+microsandbox_ffi_path",
		"microsandbox_ffi_path",
		"msb+microsandbox_ffi_path",
	}, ",")
	if !strings.Contains(stdout, "("+wantSources+")") {
		t.Fatalf("stdout = %q, want merged sources (%s)", stdout, wantSources)
	}
}

func TestRunFailsOnStaleMarker(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeSource(t, repo, "a.go", markedSource())
	runner := fixtureRunner(t, matrixReports(emptyReport()), "a.go")

	status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
	if status != exitDiagnosis {
		t.Fatalf("Run status = %d, want %d; stdout=%q stderr=%q", status, exitDiagnosis, stdout, stderr)
	}
	if !strings.Contains(stdout, "stale") || !strings.Contains(stdout, "a.go:3") {
		t.Errorf("stdout = %q, want stale marker at a.go:3", stdout)
	}
}

func TestRunReportsEveryUnusableMarkerAndStaleMarker(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeSource(t, repo, "a.go", "package main\n\n//deadcode:ignore\nfunc Dead() {}\n")
	writeSource(t, repo, "b.go", "package main\n\n//deadcode:ignore reason=\"\"\nfunc Dead() {}\n")
	writeSource(t, repo, "c.go", markedSource())
	runner := fixtureRunner(t, matrixReports(emptyReport()), "a.go", "b.go", "c.go")

	status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
	if status != exitDiagnosis {
		t.Fatalf("Run status = %d, want %d; stdout=%q stderr=%q", status, exitDiagnosis, stdout, stderr)
	}
	for _, want := range []string{"a.go:3", "b.go:3", "c.go:3", "stale"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	}
}

func TestRunSkipsTestSources(t *testing.T) {
	t.Parallel()
	t.Run("findings under test are ignored", func(t *testing.T) {
		t.Parallel()
		repo := t.TempDir()
		runner := fixtureRunner(
			t,
			matrixReports(reportJSON("test/msb/driver/spec.go", 3)),
			"test/msb/driver/spec.go",
		)

		status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
		if status != exitClean || stdout != "" || stderr != "" {
			t.Fatalf("Run = (%d, %q, %q), want clean", status, stdout, stderr)
		}
	})

	t.Run("markers under test are not scanned or stale", func(t *testing.T) {
		t.Parallel()
		repo := t.TempDir()
		writeSource(t, repo, "test/msb/driver/spec.go", markedSource())
		runner := fixtureRunner(t, matrixReports(emptyReport()), "test/msb/driver/spec.go")

		status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
		if status != exitClean || stdout != "" || stderr != "" {
			t.Fatalf("Run = (%d, %q, %q), want clean", status, stdout, stderr)
		}
	})

	t.Run("absent test paths are not read", func(t *testing.T) {
		t.Parallel()
		repo := t.TempDir()
		runner := fixtureRunner(t, matrixReports(emptyReport()), "test/msb/driver/absent.go")

		status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
		if status != exitClean || stdout != "" || stderr != "" {
			t.Fatalf("Run = (%d, %q, %q), want clean", status, stdout, stderr)
		}
	})

	t.Run("test path before a source path does not stop scanning", func(t *testing.T) {
		t.Parallel()
		repo := t.TempDir()
		writeSource(t, repo, "test/msb/driver/spec.go", unmarkedSource())
		writeSource(t, repo, "a.go", markedSource())
		runner := fixtureRunner(
			t,
			matrixReports(emptyReport()),
			"test/msb/driver/spec.go",
			"a.go",
		)

		status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
		if status != exitDiagnosis {
			t.Fatalf("Run status = %d, want %d; stdout=%q stderr=%q", status, exitDiagnosis, stdout, stderr)
		}
		if !strings.Contains(stdout, "a.go:3") || !strings.Contains(stdout, "stale") {
			t.Errorf("stdout = %q, want stale marker at a.go:3", stdout)
		}
	})
}

func TestRunSingleConfigurationOverride(t *testing.T) {
	t.Parallel()
	t.Run("empty tags selects no-tags", func(t *testing.T) {
		t.Parallel()
		repo := t.TempDir()
		writeSource(t, repo, "a.go", unmarkedSource())
		runner := fixtureRunner(t, map[string]string{"": reportJSON("a.go", 3)}, "a.go")
		options := standardOptions(repo)
		empty := ""
		options.Tags = &empty

		status, stdout, stderr := runFixture(t, runner, options)
		if status != exitDiagnosis {
			t.Fatalf("Run status = %d, want %d; stdout=%q stderr=%q", status, exitDiagnosis, stdout, stderr)
		}
		if !strings.Contains(stdout, "(no-tags)") {
			t.Errorf("stdout = %q, want no-tags source", stdout)
		}
		goCalls := 0
		for _, call := range runner.calls {
			if call.argv[0] == "go" {
				goCalls++
				if !slices.Contains(call.argv, "") {
					t.Errorf("go argv = %v, want an empty -tags value", call.argv)
				}
			}
		}
		if goCalls != 1 {
			t.Fatalf("go calls = %d, want 1", goCalls)
		}
	})

	t.Run("explicit tags selects one configuration", func(t *testing.T) {
		t.Parallel()
		repo := t.TempDir()
		writeSource(t, repo, "a.go", markedSource())
		tags := "integration msb microsandbox_ffi_path"
		runner := fixtureRunner(t, map[string]string{tags: reportJSON("a.go", 4)}, "a.go")
		options := standardOptions(repo)
		options.Tags = &tags

		status, stdout, stderr := runFixture(t, runner, options)
		if status != exitClean || stdout != "" || stderr != "" {
			t.Fatalf("Run = (%d, %q, %q), want clean", status, stdout, stderr)
		}
	})
}

func TestRunScopedSkipsStaleMarkers(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeSource(t, repo, "a.go", markedSource())
	runner := fixtureRunner(t, matrixReports(emptyReport()), "a.go")
	options := standardOptions(repo)
	options.Package = "./cmd/..."

	status, stdout, stderr := runFixture(t, runner, options)
	if status != exitClean || stderr != "" {
		t.Fatalf("Run = (%d, %q, %q), want silent clean except scoped notice", status, stdout, stderr)
	}
	want := "deadcode: PKG=./cmd/... covers only part of the module; skipping the stale-marker pass\n"
	if stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
	for _, call := range runner.calls {
		if call.argv[0] == "go" && call.argv[len(call.argv)-1] != "./cmd/..." {
			t.Errorf("go argv = %v, want package ./cmd/...", call.argv)
		}
	}
}

func TestRunAnalysisFailure(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	runner := &fakeCommandRunner{
		run: func(argv []string, _ proc.Options) (proc.Output, error) {
			if argv[0] == "git" {
				t.Fatal("git must not run after an analysis failure")
			}
			return proc.Output{Stderr: "fake go: analysis failed\n"}, errors.New("exit status 1")
		},
	}

	status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
	if status != exitError {
		t.Fatalf("Run status = %d, want %d", status, exitError)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	for _, want := range []string{
		"fake go: analysis failed\n",
		"deadcode: the analysis failed for tags=microsandbox_ffi_path\n",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	}
	if len(runner.calls) != 1 {
		t.Fatalf("calls = %d, want one failed analysis", len(runner.calls))
	}
}

func TestRunMalformedReport(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	runner := fixtureRunner(t, matrixReports("not a report\n"))

	status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
	if status != exitError {
		t.Fatalf("Run status = %d, want %d", status, exitError)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "report microsandbox_ffi_path.json:") {
		t.Errorf("stderr = %q, want named report error", stderr)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("calls = %d, want one analysis before failing", len(runner.calls))
	}
}

func TestRunGitListFailure(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	runner := &fakeCommandRunner{
		run: func(argv []string, _ proc.Options) (proc.Output, error) {
			if argv[0] == "git" {
				return proc.Output{Stderr: "fatal: not a git repository\n"}, errors.New("exit status 128")
			}
			return proc.Output{Stdout: emptyReport()}, nil
		},
	}

	status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
	if status != exitError {
		t.Fatalf("Run status = %d, want %d", status, exitError)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	for _, want := range []string{"fatal: not a git repository\n", "git ls-files '*.go' failed\n"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	}
}

func TestRunMissingSourceFile(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	runner := fixtureRunner(t, matrixReports(emptyReport()), "src/absent.go")

	status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
	if status != exitError {
		t.Fatalf("Run status = %d, want %d", status, exitError)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "src/absent.go") {
		t.Errorf("stderr = %q, want missing source path", stderr)
	}
}

func TestRunAcceptsAbsoluteSourcePath(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	absolute := filepath.Join(repo, "a.go")
	writeSource(t, repo, "a.go", markedSource())
	runner := &fakeCommandRunner{run: func(argv []string, _ proc.Options) (proc.Output, error) {
		if argv[0] == "git" {
			return proc.Output{Stdout: absolute + "\n"}, nil
		}
		return proc.Output{Stdout: reportJSON(absolute, 4)}, nil
	}}

	status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
	if status != exitClean || stdout != "" || stderr != "" {
		t.Fatalf("Run = (%d, %q, %q), want clean", status, stdout, stderr)
	}
}

func TestRunSkipsBlankSourceLines(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeSource(t, repo, "a.go", markedSource())
	runner := &fakeCommandRunner{run: func(argv []string, _ proc.Options) (proc.Output, error) {
		if argv[0] == "git" {
			return proc.Output{Stdout: "\n a.go \n\n"}, nil
		}
		return proc.Output{Stdout: reportJSON("a.go", 4)}, nil
	}}

	status, stdout, stderr := runFixture(t, runner, standardOptions(repo))
	if status != exitClean || stdout != "" || stderr != "" {
		t.Fatalf("Run = (%d, %q, %q), want clean", status, stdout, stderr)
	}
}
