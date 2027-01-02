package basemerge

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

const (
	testBaseCommit = "1111111111111111111111111111111111111111"
	testHeadCommit = "2222222222222222222222222222222222222222"
)

type gitCall struct {
	ctx  context.Context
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
	ctx context.Context,
	repo string,
	env map[string]string,
	args ...string,
) (proc.Output, error) {
	var clonedEnv map[string]string
	if env != nil {
		clonedEnv = make(map[string]string, len(env))
		maps.Copy(clonedEnv, env)
	}
	call := gitCall{ctx: ctx, repo: repo, env: clonedEnv, args: append([]string(nil), args...)}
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

func repoCheckResponse() gitResponse {
	return okGit(".git\n")
}

func resolvedBaseResponses() []gitResponse {
	return []gitResponse{
		repoCheckResponse(),
		okGit(testBaseCommit + "\n"),
	}
}

func mergeResponses() []gitResponse {
	responses := resolvedBaseResponses()
	return append(
		responses,
		okGit(testHeadCommit+"\n"),
		okGit("mergebase\n"),
		okGit(""),
		okGit(""),
		okGit(""),
	)
}

func stubRunStream(
	t *testing.T,
	run func(context.Context, []string, proc.Options, io.Writer, io.Writer) error,
) {
	t.Helper()
	previous := runStream
	runStream = run
	t.Cleanup(func() { runStream = previous })
}

func TestRunRepositoryAndTemporaryDirectoryErrors(t *testing.T) {
	t.Run("not a git repository", func(t *testing.T) {
		repo := t.TempDir()
		runner := &fakeGitRunner{responses: []gitResponse{
			{err: &proc.Error{Stderr: "fatal: not a repo\n", ExitCode: 128}},
		}}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			repo,
			Options{Base: testBaseCommit},
			&stdout,
			&stderr,
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		want := "check-base-merge: not a git repository: " + repo + "\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if stdout.Len() != 0 || len(runner.calls) != 1 {
			t.Fatalf("stdout = %q calls = %d", stdout.String(), len(runner.calls))
		}
	})

	t.Run("temporary directory failure", func(t *testing.T) {
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
		repo := t.TempDir()
		runner := &fakeGitRunner{responses: []gitResponse{repoCheckResponse()}}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			repo,
			Options{Base: testBaseCommit},
			&stdout,
			&stderr,
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stderr.String() != "check-base-merge: could not create a temporary directory\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
		if len(runner.calls) != 1 || stdout.Len() != 0 {
			t.Fatalf("calls = %d stdout = %q", len(runner.calls), stdout.String())
		}
	})
}

func TestRunBaseResolutionErrors(t *testing.T) {
	t.Run("fetch failure forwards stderr and names branch", func(t *testing.T) {
		repo := t.TempDir()
		runner := &fakeGitRunner{responses: []gitResponse{
			repoCheckResponse(),
			okGit("url\n"),
			okGit("origin\n"),
			{err: &proc.Error{Stderr: "fatal: no ref\n", ExitCode: 128}},
			{err: &proc.Error{Stderr: "fatal: fetch failed\n", ExitCode: 128}},
		}}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			repo,
			Options{Base: "main"},
			&stdout,
			&stderr,
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		want := "fatal: fetch failed\n" +
			"check-base-merge: git fetch origin main failed (set CHECK_BASE_MERGE_SKIP_FETCH=1 to use local refs)\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
	})

	t.Run("unresolvable base", func(t *testing.T) {
		repo := t.TempDir()
		runner := &fakeGitRunner{responses: []gitResponse{
			repoCheckResponse(),
			{err: &proc.Error{Stderr: "missing", ExitCode: 1}},
		}}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			repo,
			Options{Base: testBaseCommit},
			&stdout,
			&stderr,
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		want := "check-base-merge: cannot resolve base ref: " + testBaseCommit + "\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
	})
}

func TestRunHeadAndMergeBaseErrors(t *testing.T) {
	t.Run("cannot resolve HEAD", func(t *testing.T) {
		runner := &fakeGitRunner{responses: append(
			resolvedBaseResponses(),
			gitResponse{err: &proc.Error{Stderr: "missing", ExitCode: 1}},
		)}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			t.TempDir(),
			Options{Base: testBaseCommit},
			&stdout,
			&stderr,
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stderr.String() != "check-base-merge: cannot resolve HEAD\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
		if len(runner.calls) != 3 || stdout.Len() != 0 {
			t.Fatalf("calls = %d stdout = %q", len(runner.calls), stdout.String())
		}
	})

	t.Run("no merge base", func(t *testing.T) {
		runner := &fakeGitRunner{responses: append(
			resolvedBaseResponses(),
			okGit(testHeadCommit+"\n"),
			gitResponse{err: &proc.Error{Stderr: "missing", ExitCode: 1}},
		)}
		var stdout, stderr bytes.Buffer
		status := Run(
			context.Background(),
			runner,
			t.TempDir(),
			Options{Base: testBaseCommit},
			&stdout,
			&stderr,
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		want := "check-base-merge: no merge-base between HEAD and " + testBaseCommit + "\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if len(runner.calls) != 4 || stdout.Len() != 0 {
			t.Fatalf("calls = %d stdout = %q", len(runner.calls), stdout.String())
		}
		if !slices.Equal(
			runner.calls[3].args,
			[]string{"merge-base", testHeadCommit, testBaseCommit},
		) {
			t.Fatalf("merge-base args = %v", runner.calls[3].args)
		}
	})
}

func TestRunFreshBase(t *testing.T) {
	runner := &fakeGitRunner{responses: append(
		resolvedBaseResponses(),
		okGit(testHeadCommit+"\n"),
		okGit(testBaseCommit+"\n"),
	)}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		runner,
		t.TempDir(),
		Options{Base: testBaseCommit},
		&stdout,
		&stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	want := "check-base-merge: base " + testBaseCommit +
		" (111111111111) is fresh; HEAD 222222222222 already contains it\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 || len(runner.calls) != 4 {
		t.Fatalf("stderr = %q calls = %d", stderr.String(), len(runner.calls))
	}
}

func TestRunWorktreeAddFailure(t *testing.T) {
	runner := &fakeGitRunner{responses: append(
		resolvedBaseResponses(),
		okGit(testHeadCommit+"\n"),
		okGit("mergebase\n"),
		gitResponse{err: &proc.Error{Stderr: "fatal: worktree\n", ExitCode: 128}},
	)}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		runner,
		t.TempDir(),
		Options{Base: testBaseCommit},
		&stdout,
		&stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if stderr.String() != "check-base-merge: could not create a temporary worktree at HEAD\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if len(runner.calls) != 5 || stdout.Len() != 0 {
		t.Fatalf("calls = %d stdout = %q", len(runner.calls), stdout.String())
	}
	addArgs := runner.calls[4].args
	if len(addArgs) != 8 ||
		addArgs[0] != "-c" ||
		!strings.HasPrefix(addArgs[1], "core.hooksPath=") ||
		addArgs[2] != "worktree" ||
		addArgs[3] != "add" ||
		addArgs[4] != "--quiet" ||
		addArgs[5] != "--detach" ||
		!strings.HasSuffix(addArgs[6], string(filepath.Separator)+"tree") ||
		addArgs[7] != testHeadCommit {
		t.Fatalf("worktree add args = %v", addArgs)
	}
	if runner.calls[4].env != nil {
		t.Fatalf("worktree add env = %v, want nil", runner.calls[4].env)
	}
}

func TestRunMergeAndCompileSuccess(t *testing.T) {
	repo := t.TempDir()
	var compileArgv []string
	var compileOptions proc.Options
	stubRunStream(t, func(
		_ context.Context,
		argv []string,
		options proc.Options,
		stdout, stderr io.Writer,
	) error {
		compileArgv = argv
		compileOptions = options
		if _, err := io.WriteString(stdout, "compile out\n"); err != nil {
			return err
		}
		_, err := io.WriteString(stderr, "compile err\n")
		return err
	})
	var worktree string
	var hooksInfo os.FileInfo
	var hooksStatErr error
	runner := &fakeGitRunner{responses: mergeResponses()}
	runner.observe = func(call gitCall) {
		if len(call.args) > 3 && call.args[2] == "worktree" && call.args[3] == "add" {
			worktree = call.args[6]
			hooksPath, found := strings.CutPrefix(call.args[1], "core.hooksPath=")
			if found {
				hooksInfo, hooksStatErr = os.Stat(hooksPath)
			}
		}
	}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		runner,
		repo,
		Options{Base: testBaseCommit},
		&stdout,
		&stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if hooksStatErr != nil {
		t.Fatalf("stat hooks dir: %v", hooksStatErr)
	}
	if hooksInfo == nil {
		t.Fatal("hooks directory was not observed during worktree add")
	}
	if !hooksInfo.IsDir() {
		t.Fatalf("hooks path mode = %v, want directory", hooksInfo.Mode())
	}
	if hooksInfo.Mode().Perm()&^0o700 != 0 {
		t.Fatalf("hooks dir mode = %o, want no wider than 0700", hooksInfo.Mode().Perm())
	}
	if !strings.Contains(stdout.String(), "compile out\n") {
		t.Fatalf("stdout = %q, want compile output", stdout.String())
	}
	wantSummary := "check-base-merge: merged base " + testBaseCommit +
		" (111111111111) into a temporary copy of HEAD (222222222222); make compile-all passed\n"
	if !strings.Contains(stdout.String(), wantSummary) {
		t.Fatalf("stdout = %q, want summary %q", stdout.String(), wantSummary)
	}
	if stderr.String() != "compile err\n" {
		t.Fatalf("stderr = %q, want compile stderr", stderr.String())
	}
	if !slices.Equal(compileArgv, []string{"bash", "-c", DefaultCompileCommand}) {
		t.Fatalf("compile argv = %v", compileArgv)
	}
	if compileOptions.Dir != worktree || compileOptions.Stdin != nil ||
		compileOptions.Grace != 0 || compileOptions.Interactive {
		t.Fatalf("compile options = %+v, want worktree %q", compileOptions, worktree)
	}
	if compileOptions.Env == nil {
		t.Fatal("compile env is nil, want stripped environment")
	}
	wantMergeArgs := []string{
		"-c",
		"user.name=agents-sandbox check-base-merge",
		"-c",
		"user.email=check-base-merge@localhost",
		"-c",
		"commit.gpgsign=false",
		"-c",
		runner.calls[5].args[7],
		"-c",
		"maintenance.auto=false",
		"merge",
		"--quiet",
		"--ff",
		"--no-edit",
		"--no-gpg-sign",
		"--no-verify",
		testBaseCommit,
	}
	if !slices.Equal(runner.calls[5].args, wantMergeArgs) {
		t.Fatalf("merge args = %v, want %v", runner.calls[5].args, wantMergeArgs)
	}
	if runner.calls[5].repo != worktree || runner.calls[5].env != nil {
		t.Fatalf("merge repo/env = %q/%v, want %q/nil", runner.calls[5].repo, runner.calls[5].env, worktree)
	}
	removeCall := runner.calls[len(runner.calls)-1]
	if removeCall.repo != repo ||
		!slices.Equal(removeCall.args, []string{"worktree", "remove", "--force", worktree}) {
		t.Fatalf("cleanup call = %+v, want worktree remove in repo", removeCall)
	}
}

func TestRunCompileOverrideAndEnvironmentStripping(t *testing.T) {
	t.Setenv("GIT_DIR", "/decoy/git-dir")
	t.Setenv("GIT_WORK_TREE", "/decoy/work-tree")
	t.Setenv("BASEMERGE_KEEP", "yes")
	var compileArgv []string
	var compileEnv []string
	stubRunStream(t, func(
		_ context.Context,
		argv []string,
		options proc.Options,
		_, _ io.Writer,
	) error {
		compileArgv = argv
		compileEnv = options.Env
		return nil
	})
	runner := &fakeGitRunner{responses: mergeResponses()}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		runner,
		t.TempDir(),
		Options{Base: testBaseCommit, CompileCommand: "custom build"},
		&stdout,
		&stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if !slices.Equal(compileArgv, []string{"bash", "-c", "custom build"}) {
		t.Fatalf("compile argv = %v", compileArgv)
	}
	for _, variable := range []string{"GIT_DIR=", "GIT_WORK_TREE="} {
		for _, entry := range compileEnv {
			if strings.HasPrefix(entry, variable) {
				t.Errorf("compile env kept %s in %v", variable, compileEnv)
			}
		}
	}
	foundKeep := false
	for _, entry := range compileEnv {
		if entry == "BASEMERGE_KEEP=yes" {
			foundKeep = true
		}
	}
	if !foundKeep {
		t.Errorf("compile env dropped unrelated variable: %v", compileEnv)
	}
	if !strings.Contains(stdout.String(), "custom build passed") {
		t.Fatalf("stdout = %q, want custom command summary", stdout.String())
	}
}

func TestRunCompileFailure(t *testing.T) {
	stubRunStream(t, func(
		_ context.Context,
		_ []string,
		_ proc.Options,
		stdout, stderr io.Writer,
	) error {
		if _, err := io.WriteString(stdout, "compile out\n"); err != nil {
			return err
		}
		if _, err := io.WriteString(stderr, "compile err\n"); err != nil {
			return err
		}
		return errors.New("exit status 1")
	})
	runner := &fakeGitRunner{responses: mergeResponses()}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		runner,
		t.TempDir(),
		Options{Base: testBaseCommit, CompileCommand: "custom build"},
		&stdout,
		&stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if stdout.String() != "compile out\n" {
		t.Fatalf("stdout = %q, want compile stdout only", stdout.String())
	}
	wantStderr := "compile err\n" +
		"check-base-merge: compile failed on the merged tree (base " + testBaseCommit +
		" 111111111111 merged into HEAD 222222222222); command: custom build\n"
	if stderr.String() != wantStderr {
		t.Fatalf("stderr = %q, want %q", stderr.String(), wantStderr)
	}
}

func TestRunTextualConflict(t *testing.T) {
	stubRunStream(t, func(context.Context, []string, proc.Options, io.Writer, io.Writer) error {
		t.Error("compile must not run for a conflict")
		return nil
	})
	responses := resolvedBaseResponses()
	responses = append(
		responses,
		okGit(testHeadCommit+"\n"),
		okGit("mergebase\n"),
		okGit(""),
		gitResponse{
			output: proc.Output{Stdout: "CONFLICT (content): shared.txt\n", Stderr: "hint line\n"},
			err:    &proc.Error{ExitCode: 1},
		},
		okGit("100644 abc 1\tshared.txt\n"),
		okGit(""),
	)
	runner := &fakeGitRunner{responses: responses}
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		runner,
		repo,
		Options{Base: testBaseCommit},
		&stdout,
		&stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if len(runner.calls) != 8 {
		t.Fatalf("calls = %d, want 8", len(runner.calls))
	}
	worktree := runner.calls[4].args[6]
	removeCall := runner.calls[7]
	if removeCall.repo != repo ||
		!slices.Equal(removeCall.args, []string{"worktree", "remove", "--force", worktree}) {
		t.Fatalf("cleanup call = %+v, want worktree remove in repo", removeCall)
	}
	want := "check-base-merge: merge conflict between HEAD (222222222222) and " + testBaseCommit +
		" (111111111111):\n" +
		"  CONFLICT (content): shared.txt\n" +
		"  hint line\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	if !slices.Equal(runner.calls[6].args, []string{"ls-files", "-u"}) {
		t.Fatalf("ls-files args = %v", runner.calls[6].args)
	}
}

func TestRunGenericMergeFailure(t *testing.T) {
	stubRunStream(t, func(context.Context, []string, proc.Options, io.Writer, io.Writer) error {
		t.Error("compile must not run for a failed merge")
		return nil
	})
	responses := resolvedBaseResponses()
	responses = append(
		responses,
		okGit(testHeadCommit+"\n"),
		okGit("mergebase\n"),
		okGit(""),
		gitResponse{
			output: proc.Output{Stderr: "merge error line\n"},
			err:    &proc.Error{ExitCode: 1},
		},
		gitResponse{err: &proc.Error{ExitCode: 1}},
		okGit(""),
	)
	runner := &fakeGitRunner{responses: responses}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		runner,
		t.TempDir(),
		Options{Base: testBaseCommit},
		&stdout,
		&stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	want := "check-base-merge: merge failed between HEAD (222222222222) and " + testBaseCommit +
		" (111111111111):\n" +
		"  merge error line\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestRunMergeFailureWithoutOutput(t *testing.T) {
	stubRunStream(t, func(context.Context, []string, proc.Options, io.Writer, io.Writer) error {
		t.Error("compile must not run for a failed merge")
		return nil
	})
	responses := resolvedBaseResponses()
	responses = append(
		responses,
		okGit(testHeadCommit+"\n"),
		okGit("mergebase\n"),
		okGit(""),
		gitResponse{err: &proc.Error{ExitCode: 1}},
		gitResponse{err: &proc.Error{ExitCode: 1}},
		okGit(""),
	)
	runner := &fakeGitRunner{responses: responses}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		runner,
		t.TempDir(),
		Options{Base: testBaseCommit},
		&stdout,
		&stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	want := "check-base-merge: merge failed between HEAD (222222222222) and " + testBaseCommit +
		" (111111111111):\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestCleanup(t *testing.T) {
	t.Run("without a worktree removes the scratch directory", func(t *testing.T) {
		scratch := filepath.Join(t.TempDir(), "scratch")
		if err := os.Mkdir(scratch, 0o750); err != nil {
			t.Fatalf("mkdir scratch: %v", err)
		}
		runner := &fakeGitRunner{}
		var stderr bytes.Buffer
		status := cleanup(context.Background(), runner, "/repo", scratch, scratch+"/tree", false, 0, &stderr)
		if status != 0 || len(runner.calls) != 0 || stderr.Len() != 0 {
			t.Fatalf("cleanup = status %d calls %d stderr %q", status, len(runner.calls), stderr.String())
		}
		if _, err := os.Stat(scratch); !os.IsNotExist(err) {
			t.Fatalf("scratch still exists: stat err = %v", err)
		}
	})

	t.Run("removes a created worktree and preserves status", func(t *testing.T) {
		for _, originalStatus := range []int{0, 1} {
			scratch := filepath.Join(t.TempDir(), "scratch")
			if err := os.Mkdir(scratch, 0o750); err != nil {
				t.Fatalf("mkdir scratch: %v", err)
			}
			runner := &fakeGitRunner{responses: []gitResponse{okGit("")}}
			var stderr bytes.Buffer
			status := cleanup(
				context.Background(),
				runner,
				"/repo",
				scratch,
				scratch+"/tree",
				true,
				originalStatus,
				&stderr,
			)
			if status != originalStatus {
				t.Fatalf("status = %d, want %d", status, originalStatus)
			}
			if !slices.Equal(
				runner.calls[0].args,
				[]string{"worktree", "remove", "--force", scratch + "/tree"},
			) {
				t.Fatalf("cleanup args = %v", runner.calls[0].args)
			}
			if _, err := os.Stat(scratch); !os.IsNotExist(err) {
				t.Fatalf("scratch still exists: stat err = %v", err)
			}
		}
	})

	t.Run("preserves scratch and reports retry on failure", func(t *testing.T) {
		for _, originalStatus := range []int{0, 1} {
			scratch := filepath.Join(t.TempDir(), "scratch")
			if err := os.Mkdir(scratch, 0o750); err != nil {
				t.Fatalf("mkdir scratch: %v", err)
			}
			runner := &fakeGitRunner{responses: []gitResponse{
				{err: &proc.Error{Stderr: "locked", ExitCode: 1}},
			}}
			var stderr bytes.Buffer
			status := cleanup(
				context.Background(),
				runner,
				"/repo'dir",
				scratch,
				scratch+"/tree",
				true,
				originalStatus,
				&stderr,
			)
			wantStatus := originalStatus
			if wantStatus == 0 {
				wantStatus = 1
			}
			if status != wantStatus {
				t.Fatalf("status = %d, want %d", status, wantStatus)
			}
			wantStderr := "check-base-merge: failed to remove temporary worktree: " + scratch + "/tree\n" +
				"check-base-merge: retry with: git -C '/repo'\\''dir' worktree remove --force --force '" +
				scratch + "/tree'\n"
			if stderr.String() != wantStderr {
				t.Fatalf("stderr = %q, want %q", stderr.String(), wantStderr)
			}
			if _, err := os.Stat(scratch); err != nil {
				t.Fatalf("scratch was not preserved: %v", err)
			}
		}
	})

	t.Run("removal uses a bounded context detached from cancellation", func(t *testing.T) {
		scratch := filepath.Join(t.TempDir(), "scratch")
		if err := os.Mkdir(scratch, 0o750); err != nil {
			t.Fatalf("mkdir scratch: %v", err)
		}
		var contextErr error
		var hasDeadline bool
		runner := &fakeGitRunner{responses: []gitResponse{okGit("")}}
		runner.observe = func(call gitCall) {
			contextErr = call.ctx.Err()
			_, hasDeadline = call.ctx.Deadline()
		}
		var stderr bytes.Buffer
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		status := cleanup(
			ctx,
			runner,
			"/repo",
			scratch,
			scratch+"/tree",
			true,
			0,
			&stderr,
		)
		if status != 0 || stderr.Len() != 0 {
			t.Fatalf("cleanup = status %d stderr %q, want success", status, stderr.String())
		}
		if len(runner.calls) != 1 {
			t.Fatalf("calls = %d, want 1", len(runner.calls))
		}
		if contextErr != nil {
			t.Fatalf("removal context err = %v, want detached context", contextErr)
		}
		if !hasDeadline {
			t.Fatal("removal context has no deadline")
		}
		if _, err := os.Stat(scratch); !os.IsNotExist(err) {
			t.Fatalf("scratch still exists: stat err = %v", err)
		}
	})
}

func TestResolveBaseSuccess(t *testing.T) {
	runner := &fakeGitRunner{responses: []gitResponse{okGit(testBaseCommit + "\n")}}
	var stderr bytes.Buffer
	resolved, status, ok := resolveBase(
		context.Background(),
		runner,
		"/repo",
		Options{Base: testBaseCommit},
		&stderr,
	)
	if !ok || status != 0 {
		t.Fatalf("resolveBase = (%+v, %d, %t), want success status 0", resolved, status, ok)
	}
	if resolved.Base != testBaseCommit || resolved.Tip != testBaseCommit {
		t.Fatalf("resolved = %+v, want base and tip %s", resolved, testBaseCommit)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestReportBaseResolveGenericError(t *testing.T) {
	var stderr bytes.Buffer
	status := reportBaseResolveError(&stderr, errors.New("plain failure"))
	if status != 1 || stderr.String() != "check-base-merge: plain failure\n" {
		t.Fatalf("report = (%d, %q)", status, stderr.String())
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote("plain"); got != "'plain'" {
		t.Errorf("shellQuote(plain) = %q", got)
	}
	if got := shellQuote("a'b"); got != "'a'\\''b'" {
		t.Errorf("shellQuote(a'b) = %q", got)
	}
}
