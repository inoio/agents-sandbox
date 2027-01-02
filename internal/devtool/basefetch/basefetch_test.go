package basefetch

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

type fakeCall struct {
	repo string
	env  map[string]string
	args []string
}

type fakeResponse struct {
	output proc.Output
	err    error
}

type fakeRunner struct {
	calls     []fakeCall
	responses []fakeResponse
}

func (r *fakeRunner) Run(
	_ context.Context,
	repo string,
	env map[string]string,
	args ...string,
) (proc.Output, error) {
	r.calls = append(r.calls, fakeCall{
		repo: repo,
		env:  cloneMap(env),
		args: append([]string(nil), args...),
	})
	if len(r.responses) == 0 {
		panic("unexpected git invocation: " + strings.Join(args, " "))
	}
	response := r.responses[0]
	r.responses = r.responses[1:]
	return response.output, response.err
}

func (r *fakeRunner) expect(t *testing.T, args ...[]string) {
	t.Helper()
	got := make([][]string, len(r.calls))
	for i, call := range r.calls {
		got[i] = call.args
	}
	if diff := cmp.Diff(args, got); diff != "" {
		t.Fatalf("git calls mismatch (-want +got):\n%s", diff)
	}
}

func cloneMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	cloned := make(map[string]string, len(values))
	maps.Copy(cloned, values)
	return cloned
}

func okOutput(stdout string) fakeResponse {
	return fakeResponse{output: proc.Output{Stdout: stdout}}
}

func TestEnvironment(t *testing.T) {
	previous := environ
	environ = func() []string {
		return []string{
			"KEEP=yes",
			"GIT_DIR=/decoy",
			"GIT_WORK_TREE=/decoy",
			"GIT_COMMON_DIR=/decoy",
			"GIT_INDEX_FILE=/decoy",
			"GIT_OBJECT_DIRECTORY=/decoy",
			"GIT_LITERAL_PATHSPECS=1",
			"GIT_NOGLOB_PATHSPECS=1",
			"GIT_GLOB_PATHSPECS=1",
			"GIT_ICASE_PATHSPECS=1",
			"TRACK=1",
		}
	}
	t.Cleanup(func() { environ = previous })

	extra := map[string]string{
		"GIT_OPTIONAL_LOCKS": "0",
		"KEEP":               "over",
		"ALPHA":              "first",
		"ZETA":               "last",
	}
	want := []string{
		"KEEP=over",
		"TRACK=1",
		"ALPHA=first",
		"GIT_OPTIONAL_LOCKS=0",
		"ZETA=last",
	}
	for range 20 {
		got := Environment(extra)
		if diff := cmp.Diff(want, got); diff != "" {
			t.Fatalf("Environment = %v, want %v (-want +got):\n%s", got, want, diff)
		}
	}

	if diff := cmp.Diff([]string{"KEEP=yes", "TRACK=1"}, Environment(nil)); diff != "" {
		t.Fatalf("Environment(nil) = %v, want surviving env only", Environment(nil))
	}
}

func TestDefaultRunner(t *testing.T) {
	previousRun := procRun
	previousEnv := environ
	procRun = func(_ context.Context, argv []string, opts proc.Options) (proc.Output, error) {
		wantArgv := []string{"git", "-C", "repo", "rev-parse", "--git-dir"}
		if !reflect.DeepEqual(argv, wantArgv) {
			t.Fatalf("argv = %v, want %v", argv, wantArgv)
		}
		if opts.Dir != "" || opts.Stdin != nil || opts.Grace != 0 || !opts.Interactive {
			t.Fatalf("options = %+v, want interactive runner with empty dir/stdin/grace", opts)
		}
		if diff := cmp.Diff([]string{"GIT_OPTIONAL_LOCKS=0"}, opts.Env); diff != "" {
			t.Fatalf("Env = %v (-want +got):\n%s", opts.Env, diff)
		}
		return proc.Output{Stdout: "out\n", Stderr: "err\n"}, &proc.Error{Stderr: "err\n", ExitCode: 7}
	}
	environ = func() []string { return []string{"GIT_DIR=/decoy", "GIT_OPTIONAL_LOCKS=1"} }
	t.Cleanup(func() {
		procRun = previousRun
		environ = previousEnv
	})

	output, err := DefaultRunner().Run(
		context.Background(),
		"repo",
		map[string]string{"GIT_OPTIONAL_LOCKS": "0"},
		"rev-parse",
		"--git-dir",
	)
	if err == nil || output.Stdout != "out\n" || output.Stderr != "err\n" {
		t.Fatalf("Run = (%+v, %v), want captured output and error", output, err)
	}
}

func TestIsRepository(t *testing.T) {
	runner := &fakeRunner{responses: []fakeResponse{okOutput(".git\n")}}
	if !IsRepository(context.Background(), runner, "repo") {
		t.Fatal("IsRepository = false, want true")
	}
	runner.expect(t, []string{"rev-parse", "--git-dir"})

	failed := &fakeRunner{responses: []fakeResponse{{err: errors.New("not a repo")}}}
	if IsRepository(context.Background(), failed, "repo") {
		t.Fatal("IsRepository = true on error, want false")
	}
}

func TestFetch(t *testing.T) {
	t.Run("creates an empty hooks directory, fetches, and removes the scratch dir", func(t *testing.T) {
		tempRoot := t.TempDir()
		t.Setenv("TMPDIR", tempRoot)
		var hooksPath string
		runner := &fakeRunner{responses: []fakeResponse{func() fakeResponse {
			runnerResponse := okOutput("")
			return runnerResponse
		}()}}
		// Replace the response with a check that observes the hooks dir while
		// the fetch is running.
		realRunner := &observingRunner{
			inner: runner,
			observe: func(args []string) {
				for i, arg := range args {
					if arg == "-c" && i+1 < len(args) {
						hooksPath = strings.TrimPrefix(args[i+1], "core.hooksPath=")
					}
				}
				info, err := os.Stat(hooksPath)
				if err != nil || !info.IsDir() {
					t.Fatalf("hooks path %q is not a directory during fetch: %v", hooksPath, err)
				}
				if perm := info.Mode().Perm(); perm != 0o700 {
					t.Fatalf("hooks path mode = %o, want 700", perm)
				}
				entries, err := os.ReadDir(hooksPath)
				if err != nil || len(entries) != 0 {
					t.Fatalf("hooks dir entries = %v, err = %v; want empty", entries, err)
				}
			},
		}

		tracking, err := Fetch(context.Background(), realRunner, "repo", "origin", "main")
		if err != nil || tracking != "refs/remotes/origin/main" {
			t.Fatalf("Fetch = (%q, %v), want tracking ref", tracking, err)
		}
		runner.expect(t, []string{
			"-c",
			"core.hooksPath=" + hooksPath,
			"fetch",
			"--quiet",
			"--no-tags",
			"--no-auto-maintenance",
			"--",
			"origin",
			"+refs/heads/main:refs/remotes/origin/main",
		})
		if got := runner.calls[0].repo; got != "repo" {
			t.Fatalf("repo = %q, want repo", got)
		}
		if runner.calls[0].env != nil {
			t.Fatalf("env = %v, want nil", runner.calls[0].env)
		}
		entries, err := os.ReadDir(tempRoot)
		if err != nil {
			t.Fatalf("read temp root: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("temp root not cleaned: %v", entries)
		}
	})

	t.Run("wraps a fetch failure", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{{
			output: proc.Output{Stderr: "fatal: no such branch\n"},
			err:    &proc.Error{Stderr: "fatal: no such branch\n", ExitCode: 128},
		}}}
		_, err := Fetch(context.Background(), runner, "repo", "origin", "missing")
		var fetchErr *FetchError
		if !errors.As(err, &fetchErr) {
			t.Fatalf("err = %v (%T), want *FetchError", err, err)
		}
		if fetchErr.Remote != "origin" || fetchErr.Branch != "missing" {
			t.Fatalf("FetchError = %+v, want origin/missing", fetchErr)
		}
		if fetchErr.Error() != "git fetch origin missing failed" {
			t.Fatalf("Error() = %q", fetchErr.Error())
		}
		if fetchErr.Unwrap() == nil {
			t.Fatal("Unwrap() = nil, want cause")
		}
	})

	t.Run("fails when the temporary directory cannot be created", func(t *testing.T) {
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
		runner := &fakeRunner{}
		if _, err := Fetch(context.Background(), runner, "repo", "origin", "main"); err == nil {
			t.Fatal("Fetch succeeded without a temp dir")
		}
		if len(runner.calls) != 0 {
			t.Fatalf("runner called despite temp failure: %v", runner.calls)
		}
	})
}

// observingRunner runs observe before delegating to inner.
type observingRunner struct {
	inner   Runner
	observe func(args []string)
}

func (r *observingRunner) Run(
	ctx context.Context,
	repo string,
	env map[string]string,
	args ...string,
) (proc.Output, error) {
	r.observe(args)
	return r.inner.Run(ctx, repo, env, args...)
}

func TestResolve(t *testing.T) {
	longSHA := strings.Repeat("a", 40)
	longSHA64 := strings.Repeat("b", 64)

	tests := []struct {
		name      string
		base      string
		skipFetch bool
		responses []fakeResponse
		wantBase  string
		wantTip   string
		wantCalls [][]string
		wantErr   any
	}{
		{
			name: "unprefixed base normalizes and fetches under origin",
			base: "main",
			responses: []fakeResponse{
				okOutput("git@example.com:repo.git\n"),
				okOutput("origin\nupstream\n"),
				{err: errors.New("no symbolic ref")},
				okOutput(""),
				okOutput(" 1234567890abcdef \n"),
			},
			wantBase: "origin/main",
			wantTip:  "1234567890abcdef",
			wantCalls: [][]string{
				{"remote", "get-url", "origin"},
				{"remote"},
				{"symbolic-ref", "--quiet", "refs/remotes/origin/main"},
				{
					"-c",
					"core.hooksPath=" + "",
					"fetch",
					"--quiet",
					"--no-tags",
					"--no-auto-maintenance",
					"--",
					"origin",
					"+refs/heads/main:refs/remotes/origin/main",
				},
				{"rev-parse", "--verify", "--quiet", "refs/remotes/origin/main^{commit}"},
			},
		},
		{
			name:      "skip fetch resolves local normalized base",
			base:      "main",
			skipFetch: true,
			responses: []fakeResponse{
				okOutput("origin-url\n"),
				okOutput("origin\n"),
				okOutput("abc\n"),
			},
			wantBase: "origin/main",
			wantTip:  "abc",
			wantCalls: [][]string{
				{"remote", "get-url", "origin"},
				{"remote"},
				{"rev-parse", "--verify", "--quiet", "origin/main^{commit}"},
			},
		},
		{
			name: "explicit origin base fetches",
			base: "origin/main",
			responses: []fakeResponse{
				okOutput("origin-url\n"),
				okOutput("origin\nupstream\n"),
				{err: errors.New("no symbolic")},
				okOutput(""),
				okOutput("tip\n"),
			},
			wantBase: "origin/main",
			wantTip:  "tip",
			wantCalls: [][]string{
				{"remote", "get-url", "origin"},
				{"remote"},
				{"symbolic-ref", "--quiet", "refs/remotes/origin/main"},
				{
					"-c",
					"core.hooksPath=" + "",
					"fetch",
					"--quiet",
					"--no-tags",
					"--no-auto-maintenance",
					"--",
					"origin",
					"+refs/heads/main:refs/remotes/origin/main",
				},
				{"rev-parse", "--verify", "--quiet", "refs/remotes/origin/main^{commit}"},
			},
		},
		{
			name: "other remote base is used as given",
			base: "upstream/main",
			responses: []fakeResponse{
				okOutput("origin-url\n"),
				okOutput("origin\nupstream\n"),
				okOutput("tip\n"),
			},
			wantBase: "upstream/main",
			wantTip:  "tip",
			wantCalls: [][]string{
				{"remote", "get-url", "origin"},
				{"remote"},
				{"rev-parse", "--verify", "--quiet", "upstream/main^{commit}"},
			},
		},
		{
			name: "refs base is used as given",
			base: "refs/tags/v1",
			responses: []fakeResponse{
				okOutput("tip\n"),
			},
			wantBase: "refs/tags/v1",
			wantTip:  "tip",
			wantCalls: [][]string{
				{"rev-parse", "--verify", "--quiet", "refs/tags/v1^{commit}"},
			},
		},
		{
			name: "forty-char SHA is used as given",
			base: longSHA,
			responses: []fakeResponse{
				okOutput("tip\n"),
			},
			wantBase: longSHA,
			wantTip:  "tip",
			wantCalls: [][]string{
				{"rev-parse", "--verify", "--quiet", longSHA + "^{commit}"},
			},
		},
		{
			name: "sixty-four-char SHA is used as given",
			base: longSHA64,
			responses: []fakeResponse{
				okOutput("tip\n"),
			},
			wantBase: longSHA64,
			wantTip:  "tip",
			wantCalls: [][]string{
				{"rev-parse", "--verify", "--quiet", longSHA64 + "^{commit}"},
			},
		},
		{
			name: "origin absent leaves base unnormalized",
			base: "main",
			responses: []fakeResponse{
				{err: errors.New("no origin")},
				okOutput("tip\n"),
			},
			wantBase: "main",
			wantTip:  "tip",
			wantCalls: [][]string{
				{"remote", "get-url", "origin"},
				{"rev-parse", "--verify", "--quiet", "main^{commit}"},
			},
		},
		{
			name:      "empty remote line does not match a leading-slash base",
			base:      "/topic",
			skipFetch: true,
			responses: []fakeResponse{
				okOutput("origin-url\n"),
				okOutput("\n"),
				okOutput("tip\n"),
			},
			wantBase: "origin//topic",
			wantTip:  "tip",
			wantCalls: [][]string{
				{"remote", "get-url", "origin"},
				{"remote"},
				{"rev-parse", "--verify", "--quiet", "origin//topic^{commit}"},
			},
		},
		{
			name: "remote listing failure still normalizes under origin",
			base: "main",
			responses: []fakeResponse{
				okOutput("origin-url\n"),
				{err: errors.New("remote failed")},
				{err: errors.New("no symbolic")},
				okOutput(""),
				okOutput("tip\n"),
			},
			wantBase: "origin/main",
			wantTip:  "tip",
			wantCalls: [][]string{
				{"remote", "get-url", "origin"},
				{"remote"},
				{"symbolic-ref", "--quiet", "refs/remotes/origin/main"},
				{
					"-c",
					"core.hooksPath=" + "",
					"fetch",
					"--quiet",
					"--no-tags",
					"--no-auto-maintenance",
					"--",
					"origin",
					"+refs/heads/main:refs/remotes/origin/main",
				},
				{"rev-parse", "--verify", "--quiet", "refs/remotes/origin/main^{commit}"},
			},
		},
		{
			name: "symbolic origin HEAD resolves target branch before fetch",
			base: "origin/HEAD",
			responses: []fakeResponse{
				okOutput("origin-url\n"),
				okOutput("origin\n"),
				okOutput("refs/remotes/origin/main\n"),
				okOutput(""),
				okOutput("tip\n"),
			},
			wantBase: "origin/HEAD",
			wantTip:  "tip",
			wantCalls: [][]string{
				{"remote", "get-url", "origin"},
				{"remote"},
				{"symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"},
				{
					"-c",
					"core.hooksPath=" + "",
					"fetch",
					"--quiet",
					"--no-tags",
					"--no-auto-maintenance",
					"--",
					"origin",
					"+refs/heads/main:refs/remotes/origin/main",
				},
				{"rev-parse", "--verify", "--quiet", "refs/remotes/origin/main^{commit}"},
			},
		},
		{
			name: "symbolic ref outside origin is ignored",
			base: "origin/HEAD",
			responses: []fakeResponse{
				okOutput("origin-url\n"),
				okOutput("origin\n"),
				okOutput("refs/heads/elsewhere\n"),
				okOutput(""),
				okOutput("tip\n"),
			},
			wantBase: "origin/HEAD",
			wantTip:  "tip",
			wantCalls: [][]string{
				{"remote", "get-url", "origin"},
				{"remote"},
				{"symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"},
				{
					"-c",
					"core.hooksPath=" + "",
					"fetch",
					"--quiet",
					"--no-tags",
					"--no-auto-maintenance",
					"--",
					"origin",
					"+refs/heads/HEAD:refs/remotes/origin/HEAD",
				},
				{"rev-parse", "--verify", "--quiet", "refs/remotes/origin/HEAD^{commit}"},
			},
		},
		{
			name: "fetch failure returns fetch error with branch",
			base: "main",
			responses: []fakeResponse{
				okOutput("origin-url\n"),
				okOutput("origin\n"),
				{err: errors.New("no symbolic")},
				{err: &proc.Error{Stderr: "fatal\n", ExitCode: 128}},
			},
			wantBase: "origin/main",
			wantErr:  &FetchError{},
		},
		{
			name:      "unresolvable base returns resolve error with normalized base",
			base:      "main",
			skipFetch: true,
			responses: []fakeResponse{
				okOutput("origin-url\n"),
				okOutput("origin\n"),
				{err: errors.New("missing")},
			},
			wantBase: "origin/main",
			wantErr:  &ResolveError{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{responses: tc.responses}
			resolved, err := Resolve(context.Background(), runner, "repo", tc.base, tc.skipFetch)
			if tc.wantErr != nil {
				if resolved.Base != tc.wantBase || resolved.Tip != tc.wantTip {
					t.Fatalf("Resolve = %+v, want Base %q Tip %q", resolved, tc.wantBase, tc.wantTip)
				}
				assertResolveError(t, err, tc.wantErr, tc.wantBase)
				if len(runner.calls) == 0 {
					t.Fatal("expected git calls for the error path")
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if resolved.Base != tc.wantBase || resolved.Tip != tc.wantTip {
				t.Fatalf("Resolve = %+v, want Base %q Tip %q", resolved, tc.wantBase, tc.wantTip)
			}
			if len(tc.wantCalls) != 0 {
				got := make([][]string, len(runner.calls))
				for i, call := range runner.calls {
					got[i] = call.args
				}
				normalizeHooksPaths(got)
				normalizeHooksPaths(tc.wantCalls)
				if diff := cmp.Diff(tc.wantCalls, got); diff != "" {
					t.Fatalf("git calls mismatch (-want +got):\n%s", diff)
				}
			}
		})
	}
}

func normalizeHooksPaths(calls [][]string) {
	for _, args := range calls {
		for i, arg := range args {
			if strings.HasPrefix(arg, "core.hooksPath=") && len(arg) > len("core.hooksPath=") {
				args[i] = "core.hooksPath="
			}
		}
	}
}

func TestIsCommitSHA(t *testing.T) {
	type testCase struct {
		value string
		want  bool
	}
	cases := []testCase{
		{strings.Repeat("a", 40), true},
		{strings.Repeat("F", 64), true},
		{strings.Repeat("a", 39), false},
		{strings.Repeat("a", 41), false},
		{strings.Repeat("g", 40), false},
		{"", false},
	}
	for _, character := range []string{"0", "9", "a", "f", "A", "F"} {
		cases = append(cases, testCase{strings.Repeat("a", 39) + character, true})
	}
	for _, character := range []string{"/", ":", "`", "g", "@", "G"} {
		cases = append(cases, testCase{strings.Repeat("a", 39) + character, false})
	}
	for _, tc := range cases {
		if got := isCommitSHA(tc.value); got != tc.want {
			t.Errorf("isCommitSHA(%q) = %v, want %v", tc.value, got, tc.want)
		}
	}
}

func assertResolveError(t *testing.T, err error, wantErr any, wantBase string) {
	t.Helper()
	switch wantErr.(type) {
	case *FetchError:
		var fetchErr *FetchError
		if !errors.As(err, &fetchErr) {
			t.Fatalf("err = %v (%T), want *FetchError", err, err)
		}
		if fetchErr.Branch != "main" {
			t.Fatalf("FetchError.Branch = %q, want main", fetchErr.Branch)
		}
	case *ResolveError:
		var resolveErr *ResolveError
		if !errors.As(err, &resolveErr) {
			t.Fatalf("err = %v (%T), want *ResolveError", err, err)
		}
		if resolveErr.Base != wantBase {
			t.Fatalf("ResolveError.Base = %q, want %q", resolveErr.Base, wantBase)
		}
		if resolveErr.Error() != "cannot resolve base ref: "+wantBase {
			t.Fatalf("ResolveError.Error() = %q", resolveErr.Error())
		}
		if resolveErr.Unwrap() == nil {
			t.Fatal("Unwrap() = nil, want cause")
		}
	}
}
