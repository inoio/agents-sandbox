package coveragepatch

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

const testBaseTip = "0123456789abcdef0123456789abcdef01234567"

type gitCall struct {
	repo string
	env  map[string]string
	args []string
}

type gitResponse struct {
	output proc.Output
	err    error
}

type fakeGitRunner struct {
	calls     []gitCall
	responses []gitResponse
	observe   func(gitCall)
}

func (r *fakeGitRunner) Run(
	_ context.Context,
	repo string,
	env map[string]string,
	args ...string,
) (proc.Output, error) {
	var clonedEnv map[string]string
	if env != nil {
		clonedEnv = make(map[string]string, len(env))
		maps.Copy(clonedEnv, env)
	}
	call := gitCall{repo: repo, env: clonedEnv, args: append([]string(nil), args...)}
	r.calls = append(r.calls, call)
	if r.observe != nil {
		r.observe(call)
	}
	if len(r.responses) == 0 {
		panic("unexpected git invocation: " + strings.Join(args, " "))
	}
	response := r.responses[0]
	r.responses = r.responses[1:]
	return response.output, response.err
}

func okGit(stdout string) gitResponse {
	return gitResponse{output: proc.Output{Stdout: stdout}}
}

func repoCheckResponses(root string) []gitResponse {
	return []gitResponse{
		okGit(".git\n"),
		okGit(root + "\n"),
		okGit(""),
	}
}

func prepareEvaluationRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/fixture\n\ngo 1.27\n")
	writeTestFile(t, filepath.Join(root, ".codecov.yml"), codecovIgnoreConfig)
	return root
}

func evaluationResponses(root, diff string) []gitResponse {
	responses := repoCheckResponses(root)
	return append(
		responses,
		okGit(testBaseTip+"\n"),
		okGit("mergebase\n"),
		okGit(diff),
	)
}

func gitArgs(calls []gitCall) [][]string {
	args := make([][]string, len(calls))
	for index, call := range calls {
		args[index] = call.args
	}
	return args
}

func TestRunDirectoryAndRepositoryErrors(t *testing.T) {
	t.Parallel()

	t.Run("missing explicit directory", func(t *testing.T) {
		t.Parallel()
		invocationDir := t.TempDir()
		runner := &fakeGitRunner{}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			invocationDir,
			Options{Repo: "missing", Profile: "coverage.out", Base: testBaseTip},
			&stdout,
			&stderr,
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stderr.String() != "coverage-patch: directory not found: missing\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
		if len(runner.calls) != 0 || stdout.Len() != 0 {
			t.Fatalf("calls = %v stdout = %q, want none", runner.calls, stdout.String())
		}
	})

	t.Run("file repository path", func(t *testing.T) {
		t.Parallel()
		invocationDir := t.TempDir()
		filePath := filepath.Join(invocationDir, "not-a-directory")
		writeTestFile(t, filePath, "contents")
		runner := &fakeGitRunner{}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			invocationDir,
			Options{Repo: filePath, Profile: "coverage.out", Base: testBaseTip},
			&stdout,
			&stderr,
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stderr.String() != "coverage-patch: directory not found: "+filePath+"\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
		if len(runner.calls) != 0 || stdout.Len() != 0 {
			t.Fatalf("calls = %v stdout = %q, want none", runner.calls, stdout.String())
		}
	})

	t.Run("empty repository path", func(t *testing.T) {
		t.Parallel()
		runner := &fakeGitRunner{}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			t.TempDir(),
			Options{Repo: "", Profile: "coverage.out", Base: testBaseTip},
			&stdout,
			&stderr,
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stderr.String() != "coverage-patch: directory not found: \n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("not a git repository suppresses git stderr", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		runner := &fakeGitRunner{responses: []gitResponse{
			{err: &proc.Error{Stderr: "fatal: not a repo\n", ExitCode: 128}},
		}}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			t.TempDir(),
			Options{Repo: root, Profile: "coverage.out", Base: testBaseTip},
			&stdout,
			&stderr,
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "coverage-patch: not a git repository: " + root + "\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if diff := gitArgs(runner.calls); len(diff) != 1 ||
			!slices.Equal(diff[0], []string{"rev-parse", "--git-dir"}) {
			t.Fatalf("args = %v, want rev-parse --git-dir", diff)
		}
	})

	t.Run("not a worktree suppresses git stderr", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		runner := &fakeGitRunner{responses: []gitResponse{
			okGit(".git\n"),
			{err: &proc.Error{Stderr: "fatal: bare\n", ExitCode: 128}},
		}}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			t.TempDir(),
			Options{Repo: root, Profile: "coverage.out", Base: testBaseTip},
			&stdout,
			&stderr,
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "coverage-patch: not a worktree: " + root + "\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})

	t.Run("relative repo resolves against invocation directory and use toplevel", func(t *testing.T) {
		t.Parallel()
		parent := t.TempDir()
		repository := filepath.Join(parent, "repo")
		if err := os.Mkdir(repository, 0o750); err != nil {
			t.Fatalf("mkdir repo: %v", err)
		}
		root := prepareEvaluationRepo(t)
		writeTestFile(t, filepath.Join(root, "coverage.out"), "mode: set\n")
		runner := &fakeGitRunner{responses: repoCheckResponses(root)}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			parent,
			Options{Repo: "repo", Profile: "coverage.out", Base: testBaseTip, CheckClean: true},
			&stdout,
			&stderr,
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if runner.calls[0].repo != repository || runner.calls[1].repo != repository {
			t.Fatalf("discovery repos = %q, %q; want %q", runner.calls[0].repo, runner.calls[1].repo, repository)
		}
		if runner.calls[2].repo != root {
			t.Fatalf("status repo = %q, want toplevel %q", runner.calls[2].repo, root)
		}
	})
}

func TestRunTemporaryDirectoryFailure(t *testing.T) {
	root := prepareEvaluationRepo(t)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	runner := &fakeGitRunner{responses: repoCheckResponses(root)}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		runner,
		root,
		Options{Repo: root, Profile: "coverage.out", Base: testBaseTip},
		&stdout,
		&stderr,
	)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stderr.String() != "coverage-patch: could not create a temporary directory\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if len(runner.calls) != 2 || stdout.Len() != 0 {
		t.Fatalf("calls = %d stdout = %q, want two repo checks and no output", len(runner.calls), stdout.String())
	}
}

func TestRunStatusProbeAndCheckClean(t *testing.T) {
	t.Parallel()

	t.Run("status command isolates hooks, fsmonitor, and optional locks", func(t *testing.T) {
		t.Parallel()
		root := prepareEvaluationRepo(t)
		writeTestFile(t, filepath.Join(root, "coverage.out"), "mode: set\n")
		var hooksPath string
		runner := &fakeGitRunner{
			responses: []gitResponse{
				okGit(".git\n"),
				okGit(root + "\n"),
				okGit(""),
				okGit(testBaseTip + "\n"),
				okGit("mergebase\n"),
				okGit(""),
			},
			observe: func(call gitCall) {
				if len(call.args) == 0 || call.args[0] != "-c" {
					return
				}
				hooksPath = strings.TrimPrefix(call.args[1], "core.hooksPath=")
				info, err := os.Stat(hooksPath)
				if err != nil || !info.IsDir() {
					t.Fatalf("hooks path %q is not a directory during status: %v", hooksPath, err)
				}
				if mode := info.Mode().Perm(); mode&^0o700 != 0 {
					t.Errorf("hooks path %q mode = %o, want no wider than 0o700", hooksPath, mode)
				}
				entries, err := os.ReadDir(hooksPath)
				if err != nil || len(entries) != 0 {
					t.Fatalf("hooks entries = %v, err = %v; want empty", entries, err)
				}
			},
		}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			root,
			Options{Repo: root, Profile: "coverage.out", Base: testBaseTip},
			&stdout,
			&stderr,
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "coverage-patch: no coverable added lines\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
		wantStatusArgs := []string{
			"-c",
			"core.hooksPath=" + hooksPath,
			"-c",
			"core.fsmonitor=false",
			"status",
			"--porcelain",
			"--untracked-files=all",
			"--ignored",
			"--",
			"*.go",
			".codecov.yml",
			"go.mod",
		}
		if !slices.Equal(runner.calls[2].args, wantStatusArgs) {
			t.Fatalf("status args = %v, want %v", runner.calls[2].args, wantStatusArgs)
		}
		if runner.calls[2].env == nil || len(runner.calls[2].env) != 1 ||
			runner.calls[2].env["GIT_OPTIONAL_LOCKS"] != "0" {
			t.Fatalf("status env = %v, want GIT_OPTIONAL_LOCKS=0", runner.calls[2].env)
		}
		if runner.calls[0].env != nil {
			t.Fatalf("git-dir env = %v, want nil", runner.calls[0].env)
		}
		wantMergeBaseArgs := []string{"merge-base", testBaseTip, "HEAD"}
		if !slices.Equal(runner.calls[4].args, wantMergeBaseArgs) {
			t.Fatalf("merge-base args = %v, want %v", runner.calls[4].args, wantMergeBaseArgs)
		}
		wantDiffArgs := []string{
			"diff-tree",
			"-r",
			"-p",
			"-M",
			"--no-commit-id",
			"--unified=0",
			"--text",
			"mergebase",
			"HEAD",
		}
		if !slices.Equal(runner.calls[5].args, wantDiffArgs) {
			t.Fatalf("diff args = %v, want %v", runner.calls[5].args, wantDiffArgs)
		}
		if _, err := os.Stat(filepath.Dir(hooksPath)); !os.IsNotExist(err) {
			t.Fatalf("scratch dir still exists after Run: stat err = %v", err)
		}
	})

	t.Run("check-clean exits before profile or base", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		runner := &fakeGitRunner{responses: repoCheckResponses(root)}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			t.TempDir(),
			Options{
				Repo:       root,
				Profile:    "missing.out",
				Base:       "origin/main",
				CheckClean: true,
			},
			&stdout,
			&stderr,
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if len(runner.calls) != 3 || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("calls = %d stdout = %q stderr = %q", len(runner.calls), stdout.String(), stderr.String())
		}
	})
}

func TestRunProbeErrors(t *testing.T) {
	t.Parallel()

	t.Run("dirty tree is rejected before check-clean succeeds", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		runner := &fakeGitRunner{responses: []gitResponse{
			okGit(".git\n"),
			okGit(root + "\n"),
			okGit(" M internal/foo.go\n"),
		}}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			root,
			Options{Repo: root, Profile: "coverage.out", Base: testBaseTip, CheckClean: true},
			&stdout,
			&stderr,
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "coverage-patch: uncommitted changes to Go files, .codecov.yml, or go.mod; commit them before checking patch coverage\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if stdout.Len() != 0 || len(runner.calls) != 3 {
			t.Fatalf("stdout = %q calls = %d", stdout.String(), len(runner.calls))
		}
	})

	t.Run("status failure forwards git stderr and exits two", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		runner := &fakeGitRunner{responses: []gitResponse{
			okGit(".git\n"),
			okGit(root + "\n"),
			{err: &proc.Error{Stderr: "fatal: corrupt index\n", ExitCode: 128}},
		}}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			root,
			Options{Repo: root, Profile: "coverage.out", Base: testBaseTip, CheckClean: true},
			&stdout,
			&stderr,
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "fatal: corrupt index\ncoverage-patch: git status failed\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if stdout.Len() != 0 || len(runner.calls) != 3 {
			t.Fatalf("stdout = %q calls = %d", stdout.String(), len(runner.calls))
		}
	})

	t.Run("missing profile exits before base resolution", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		invocationDir := t.TempDir()
		runner := &fakeGitRunner{responses: repoCheckResponses(root)}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			invocationDir,
			Options{Repo: root, Profile: "missing.out", Base: testBaseTip},
			&stdout,
			&stderr,
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "coverage-patch: cannot read coverage profile: " + filepath.Join(invocationDir, "missing.out") + "\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if len(runner.calls) != 3 || stdout.Len() != 0 {
			t.Fatalf("calls = %d stdout = %q", len(runner.calls), stdout.String())
		}
	})
}

func TestRunEvaluationAndBase(t *testing.T) {
	t.Parallel()

	t.Run("reports uncovered added lines", func(t *testing.T) {
		t.Parallel()
		root := prepareEvaluationRepo(t)
		writeTestFile(t, filepath.Join(root, "a.go"), "package a\n\nfunc one() int { return 1 }\n// comment\n")
		writeTestFile(
			t,
			filepath.Join(root, "coverage.out"),
			"mode: set\n"+
				"example.com/fixture/a.go:1.1,1.9 1 1\n"+
				"example.com/fixture/a.go:3.1,3.24 1 0\n",
		)
		diff := `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -0,0 +1,4 @@
+package a
+
+func one() int { return 1 }
+// comment
`
		runner := &fakeGitRunner{responses: evaluationResponses(root, diff)}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			root,
			Options{Repo: root, Profile: "coverage.out", Base: testBaseTip},
			&stdout,
			&stderr,
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1\nstdout:\n%s\nstderr:\n%s", status, stdout.String(), stderr.String())
		}
		for _, want := range []string{
			"a.go:3: func one() int { return 1 }",
			"1/2 coverable added lines covered (50.00%); 1 uncovered",
		} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("stdout %q does not contain %q", stdout.String(), want)
			}
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("clean summary has no uncovered mention", func(t *testing.T) {
		t.Parallel()
		root := prepareEvaluationRepo(t)
		writeTestFile(t, filepath.Join(root, "a.go"), "package a\nfunc one() {}\nfunc two() {}\n")
		profilePath := filepath.Join(root, "coverage.out")
		writeTestFile(
			t,
			profilePath,
			"mode: set\n"+
				"example.com/fixture/a.go:2.1,2.12 1 1\n"+
				"example.com/fixture/a.go:3.1,3.12 1 1\n",
		)
		diff := `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -0,0 +2,2 @@
+func one() {}
+func two() {}
`
		runner := &fakeGitRunner{responses: evaluationResponses(root, diff)}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			root,
			Options{Repo: root, Profile: profilePath, Base: testBaseTip},
			&stdout,
			&stderr,
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if !strings.Contains(stdout.String(), "2/2 coverable added lines covered (100.00%)") {
			t.Fatalf("stdout = %q, want clean summary", stdout.String())
		}
		if strings.Contains(stdout.String(), "uncovered") {
			t.Fatalf("clean stdout mentions uncovered lines: %q", stdout.String())
		}
	})

	t.Run("skip fetch uses local origin base", func(t *testing.T) {
		t.Parallel()
		root := prepareEvaluationRepo(t)
		writeTestFile(t, filepath.Join(root, "coverage.out"), "mode: set\n")
		runner := &fakeGitRunner{responses: []gitResponse{
			okGit(".git\n"),
			okGit(root + "\n"),
			okGit(""),
			okGit("origin-url\n"),
			okGit("origin\n"),
			okGit(testBaseTip + "\n"),
			okGit("mergebase\n"),
			okGit(""),
		}}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			root,
			Options{
				Repo:      root,
				Profile:   "coverage.out",
				Base:      "main",
				SkipFetch: true,
			},
			&stdout,
			&stderr,
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		for _, call := range runner.calls {
			if len(call.args) > 2 && call.args[2] == "fetch" {
				t.Fatalf("skip-fetch invoked fetch: %v", call.args)
			}
		}
		if !slices.Equal(
			runner.calls[5].args,
			[]string{"rev-parse", "--verify", "--quiet", "origin/main^{commit}"},
		) {
			t.Fatalf("resolve args = %v", runner.calls[5].args)
		}
		if !strings.Contains(stdout.String(), "no coverable added lines") {
			t.Fatalf("stdout = %q", stdout.String())
		}
	})

	t.Run("resolve-base prints the resolved commit without reading the profile", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		runner := &fakeGitRunner{responses: append(
			repoCheckResponses(root),
			okGit(testBaseTip+"\n"),
		)}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			t.TempDir(),
			Options{
				Repo:        root,
				Profile:     "missing.out",
				Base:        testBaseTip,
				ResolveBase: true,
			},
			&stdout,
			&stderr,
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != testBaseTip+"\n" {
			t.Fatalf("stdout = %q, want resolved tip", stdout.String())
		}
		if stderr.Len() != 0 || len(runner.calls) != 4 {
			t.Fatalf("stderr = %q calls = %d", stderr.String(), len(runner.calls))
		}
	})

	t.Run("resolve-base rejects an unresolvable base", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		runner := &fakeGitRunner{responses: append(
			repoCheckResponses(root),
			gitResponse{err: &proc.Error{Stderr: "missing", ExitCode: 1}},
		)}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			t.TempDir(),
			Options{Repo: root, Profile: "missing.out", Base: testBaseTip, ResolveBase: true},
			&stdout,
			&stderr,
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "coverage-patch: cannot resolve base ref: " + testBaseTip + "\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
	})

	t.Run("merge-base failure exits two", func(t *testing.T) {
		t.Parallel()
		root := prepareEvaluationRepo(t)
		writeTestFile(t, filepath.Join(root, "coverage.out"), "mode: set\n")
		runner := &fakeGitRunner{responses: append(
			repoCheckResponses(root),
			okGit(testBaseTip+"\n"),
			gitResponse{err: &proc.Error{Stderr: "fatal: no merge base\n", ExitCode: 1}},
		)}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			root,
			Options{Repo: root, Profile: "coverage.out", Base: testBaseTip},
			&stdout,
			&stderr,
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "fatal: no merge base\ncoverage-patch: no merge-base between " + testBaseTip + " and HEAD\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if len(runner.calls) != 5 {
			t.Fatalf("calls = %d, want 5", len(runner.calls))
		}
	})

	t.Run("diff-tree failure exits two", func(t *testing.T) {
		t.Parallel()
		root := prepareEvaluationRepo(t)
		writeTestFile(t, filepath.Join(root, "coverage.out"), "mode: set\n")
		runner := &fakeGitRunner{responses: []gitResponse{
			okGit(".git\n"),
			okGit(root + "\n"),
			okGit(""),
			okGit(testBaseTip + "\n"),
			okGit("mergebase\n"),
			{err: &proc.Error{Stderr: "fatal: diff failed\n", ExitCode: 128}},
		}}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			root,
			Options{Repo: root, Profile: "coverage.out", Base: testBaseTip},
			&stdout,
			&stderr,
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "fatal: diff failed\ncoverage-patch: git diff-tree " + testBaseTip + "...HEAD failed\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if len(runner.calls) != 6 {
			t.Fatalf("calls = %d, want 6", len(runner.calls))
		}
	})
}

func TestRunInputErrors(t *testing.T) {
	t.Parallel()

	validProfile := func(t *testing.T) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "coverage.out")
		writeTestFile(t, path, "mode: set\nexample.com/fixture/a.go:1.1,1.9 1 1\n")
		return path
	}
	run := func(t *testing.T, root, profile string) ScriptResult {
		t.Helper()
		runner := &fakeGitRunner{responses: evaluationResponses(root, "")}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			root,
			Options{Repo: root, Profile: profile, Base: testBaseTip},
			&stdout,
			&stderr,
		)
		return ScriptResult{Stdout: stdout.String(), Stderr: stderr.String(), Status: status}
	}

	noGoMod := t.TempDir()
	writeTestFile(t, filepath.Join(noGoMod, ".codecov.yml"), codecovIgnoreConfig)
	noModuleDirective := t.TempDir()
	writeTestFile(t, filepath.Join(noModuleDirective, "go.mod"), "go 1.27\n")
	writeTestFile(t, filepath.Join(noModuleDirective, ".codecov.yml"), codecovIgnoreConfig)
	malformedConfig := t.TempDir()
	writeTestFile(t, filepath.Join(malformedConfig, "go.mod"), "module example.com/fixture\n\ngo 1.27\n")
	writeTestFile(t, filepath.Join(malformedConfig, ".codecov.yml"), "coverage: [\n")
	malformedProfileRepo := prepareEvaluationRepo(t)
	malformedProfilePath := filepath.Join(t.TempDir(), "coverage.out")
	writeTestFile(t, malformedProfilePath, "mode: set\nbad line\n")

	cases := []struct {
		name       string
		root       string
		profile    string
		wantStderr string
	}{
		{
			name:       "missing codecov config",
			root:       t.TempDir(),
			profile:    validProfile(t),
			wantStderr: "read .codecov.yml:",
		},
		{
			name:       "missing go.mod",
			root:       noGoMod,
			profile:    validProfile(t),
			wantStderr: "read go.mod:",
		},
		{
			name:       "go.mod without module directive",
			root:       noModuleDirective,
			profile:    validProfile(t),
			wantStderr: "go.mod has no module directive",
		},
		{
			name:       "malformed codecov config",
			root:       malformedConfig,
			profile:    validProfile(t),
			wantStderr: "parse .codecov.yml:",
		},
		{
			name:       "malformed profile",
			root:       malformedProfileRepo,
			profile:    malformedProfilePath,
			wantStderr: "coverage profile line 2:",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result := run(t, tc.root, tc.profile)
			if result.Status != 2 {
				t.Errorf("status = %d, want 2 (stderr: %s)", result.Status, result.Stderr)
			}
			if !strings.Contains(result.Stderr, tc.wantStderr) {
				t.Errorf("stderr = %q, want substring %q", result.Stderr, tc.wantStderr)
			}
			if result.Stdout != "" {
				t.Errorf("stdout = %q, want empty", result.Stdout)
			}
		})
	}
}

func TestCollectDiffSuccessStatus(t *testing.T) {
	t.Parallel()

	runner := &fakeGitRunner{responses: []gitResponse{
		okGit("mergebase\n"),
		okGit("diff-output"),
	}}
	var stderr bytes.Buffer
	diff, status, ok := collectDiff(
		context.Background(),
		runner,
		t.TempDir(),
		basefetch.Resolved{Base: testBaseTip, Tip: testBaseTip},
		&stderr,
	)
	if !ok || status != 0 || diff != "diff-output" {
		t.Fatalf("collectDiff = (%q, %d, %t), want (\"diff-output\", 0, true)", diff, status, ok)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestResolveBaseSuccessStatus(t *testing.T) {
	t.Parallel()

	runner := &fakeGitRunner{responses: []gitResponse{okGit(testBaseTip + "\n")}}
	var stderr bytes.Buffer
	resolved, status, ok := resolveBase(
		context.Background(),
		runner,
		t.TempDir(),
		Options{Base: testBaseTip},
		&stderr,
	)
	if !ok || status != 0 || resolved.Base != testBaseTip || resolved.Tip != testBaseTip {
		t.Fatalf("resolveBase = (%+v, %d, %t), want tip and status 0", resolved, status, ok)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestReportBaseResolveErrors(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer
	status := reportBaseResolveError(&stderr, &basefetch.FetchError{
		Remote: "origin",
		Branch: "main",
		Err:    &proc.Error{Stderr: "fatal: fetch failed\n", ExitCode: 128},
	})
	want := "fatal: fetch failed\ncoverage-patch: git fetch origin main failed (set COVERAGE_PATCH_SKIP_FETCH=1 to use local refs)\n"
	if status != 2 || stderr.String() != want {
		t.Fatalf("fetch error = (%d, %q), want (2, %q)", status, stderr.String(), want)
	}

	stderr.Reset()
	status = reportBaseResolveError(&stderr, &basefetch.ResolveError{Base: "origin/main", Err: errors.New("x")})
	if status != 2 || stderr.String() != "coverage-patch: cannot resolve base ref: origin/main\n" {
		t.Fatalf("resolve error = (%d, %q)", status, stderr.String())
	}

	stderr.Reset()
	status = reportBaseResolveError(&stderr, errors.New("plain failure"))
	if status != 2 || stderr.String() != "coverage-patch: plain failure\n" {
		t.Fatalf("generic error = (%d, %q)", status, stderr.String())
	}
}

func TestReadInputFileErrorsWrap(t *testing.T) {
	t.Parallel()

	if _, err := readInputFile(filepath.Join(t.TempDir(), "missing"), "fixture"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("readInputFile missing file error = %v, want fs.ErrNotExist", err)
	} else if !strings.Contains(err.Error(), "read fixture:") {
		t.Errorf("readInputFile error = %q, want fixture prefix", err)
	}

	path := filepath.Join(t.TempDir(), "input")
	writeTestFile(t, path, "contents")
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
	writeTestFile(t, filepath.Join(repo, "no_newline.go"), "package a")
	writeTestFile(t, filepath.Join(repo, "multi.go"), "line one\nline two")
	var stdout bytes.Buffer
	report(&stdout, repo, Result{
		Total:   4,
		Covered: 1,
		Uncovered: []Location{
			{Path: "no_newline.go", Line: 1},
			{Path: "multi.go", Line: 0},
			{Path: "multi.go", Line: 3},
			{Path: "missing.go", Line: 2},
		},
	})
	for _, want := range []string{
		"no_newline.go:1: package a\n",
		"multi.go:0\n",
		"multi.go:3\n",
		"missing.go:2\n",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("report stdout %q does not contain %q", stdout.String(), want)
		}
	}
}

func TestRunReportsLinesWithoutSource(t *testing.T) {
	t.Parallel()

	root := prepareEvaluationRepo(t)
	writeTestFile(t, filepath.Join(root, "short.go"), "package a\n")
	profilePath := filepath.Join(root, "coverage.out")
	writeTestFile(
		t,
		profilePath,
		"mode: set\n"+
			"example.com/fixture/missing.go:1.1,1.3 1 0\n"+
			"example.com/fixture/short.go:5.1,5.3 1 0\n",
	)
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
	runner := &fakeGitRunner{responses: evaluationResponses(root, diff)}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		runner,
		root,
		Options{Repo: root, Profile: profilePath, Base: testBaseTip},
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

func TestResolveInvocationPathPreservesSymlinkParentSemantics(t *testing.T) {
	t.Parallel()
	invocationDir := t.TempDir()
	profilesDir := filepath.Join(t.TempDir(), "profiles")
	runDir := filepath.Join(profilesDir, "run")
	if err := os.MkdirAll(runDir, 0o750); err != nil {
		t.Fatalf("mkdir run: %v", err)
	}
	writeTestFile(t, filepath.Join(profilesDir, "coverage.out"), "mode: set\n// resolved through symlink parent\n")
	writeTestFile(t, filepath.Join(invocationDir, "coverage.out"), "mode: set\n// invocation directory\n")
	if err := os.Symlink(runDir, filepath.Join(invocationDir, "link")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	relativeProfile := "link/../coverage.out"
	if got, want := resolveInvocationPath(invocationDir, relativeProfile),
		invocationDir+string(filepath.Separator)+relativeProfile; got != want {
		t.Fatalf("resolveInvocationPath = %q, want uncleaned %q", got, want)
	}
	var stderr bytes.Buffer
	data, ok := loadProfile(invocationDir, Options{Profile: relativeProfile}, &stderr)
	if !ok {
		t.Fatalf("loadProfile failed: %s", stderr.String())
	}
	if want := "mode: set\n// resolved through symlink parent\n"; string(data) != want {
		t.Fatalf("profile data = %q, want %q", string(data), want)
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

type ScriptResult struct {
	Stdout string
	Stderr string
	Status int
}

func writeTestFile(tb testing.TB, path, content string) {
	tb.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		tb.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		tb.Fatalf("write %s: %v", path, err)
	}
}
