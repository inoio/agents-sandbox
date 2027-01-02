package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

type fetchBaseTestRunner struct{}

func (fetchBaseTestRunner) Run(
	context.Context,
	string,
	map[string]string,
	...string,
) (proc.Output, error) {
	panic("unexpected runner invocation")
}

func stubFetchBase(
	t *testing.T,
	isRepository func(context.Context, basefetch.Runner, string) bool,
	fetch func(context.Context, basefetch.Runner, string, string, string) (string, error),
) {
	t.Helper()
	runner := basefetch.Runner(fetchBaseTestRunner{})
	if isRepository == nil {
		isRepository = func(context.Context, basefetch.Runner, string) bool {
			panic("unexpected repository check")
		}
	}
	if fetch == nil {
		fetch = func(context.Context, basefetch.Runner, string, string, string) (string, error) {
			panic("unexpected fetch")
		}
	}
	stub(t, &fetchBaseRunner, runner)
	stub(t, &fetchBaseIsRepository, isRepository)
	stub(t, &fetchBaseFetch, fetch)
}

func TestRunFetchBaseHelp(t *testing.T) {
	for _, args := range [][]string{
		{"-h"},
		{"--help"},
		{"--repo", "/ignored", "--help"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stubFetchBase(t, nil, nil)
			var stdout, stderr bytes.Buffer
			status := runFetchBase(context.Background(), args, &stdout, &stderr, func() (string, error) {
				t.Error("working directory must not be resolved for help")
				return "", nil
			})
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			if !strings.Contains(stdout.String(), "devtool fetch-base") ||
				!strings.Contains(stdout.String(), "Usage:") {
				t.Fatalf("stdout = %q, want help", stdout.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunFetchBaseUsageErrors(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantStderr string
	}{
		{
			name:       "unknown option",
			args:       []string{"--bogus"},
			wantStderr: "fetch-base: unknown option: --bogus\n",
		},
		{
			name:       "missing repo value",
			args:       []string{"--repo"},
			wantStderr: "fetch-base: --repo requires a directory\n",
		},
		{
			name:       "repo option value leaves no positionals",
			args:       []string{"--repo", "dir"},
			wantStderr: "fetch-base: expected <remote> <branch>\n",
		},
		{
			name:       "single dash is positional",
			args:       []string{"-"},
			wantStderr: "fetch-base: expected <remote> <branch>\n",
		},
		{
			name:       "two-character option is unknown",
			args:       []string{"-x"},
			wantStderr: "fetch-base: unknown option: -x\n",
		},
		{
			name:       "no arguments",
			args:       nil,
			wantStderr: "fetch-base: expected <remote> <branch>\n",
		},
		{
			name:       "one positional",
			args:       []string{"origin"},
			wantStderr: "fetch-base: expected <remote> <branch>\n",
		},
		{
			name:       "too many positionals",
			args:       []string{"origin", "main", "extra"},
			wantStderr: "fetch-base: expected <remote> <branch>\n",
		},
		{
			name:       "help after positional is positional",
			args:       []string{"origin", "main", "--help"},
			wantStderr: "fetch-base: expected <remote> <branch>\n",
		},
		{
			name:       "empty remote",
			args:       []string{"", "main"},
			wantStderr: "fetch-base: remote and branch must be non-empty\n",
		},
		{
			name:       "empty branch",
			args:       []string{"origin", ""},
			wantStderr: "fetch-base: remote and branch must be non-empty\n",
		},
		{
			name:       "double dash leaves extra arguments positional",
			args:       []string{"--", "origin", "main", "extra"},
			wantStderr: "fetch-base: expected <remote> <branch>\n",
		},
		{
			name:       "options after positional are positional",
			args:       []string{"origin", "--repo", "main", "extra"},
			wantStderr: "fetch-base: expected <remote> <branch>\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubFetchBase(t, nil, nil)
			var stdout, stderr bytes.Buffer
			status := runFetchBase(context.Background(), tc.args, &stdout, &stderr, func() (string, error) {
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

func TestRunFetchBaseWorkingDirectoryFailure(t *testing.T) {
	stubFetchBase(t, nil, nil)
	var stdout, stderr bytes.Buffer
	status := runFetchBase(context.Background(),
		[]string{"origin", "main"},
		&stdout,
		&stderr,
		func() (string, error) { return "", errors.New("nope") },
	)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stderr.String() != "fetch-base: cannot determine working directory: nope\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestRunFetchBaseRepositorySelection(t *testing.T) {
	t.Run("explicit repo resolves through the fetch seams", func(t *testing.T) {
		repoDir := t.TempDir()
		type call struct {
			runner basefetch.Runner
			repo   string
		}
		var repositoryCall, fetchCall call
		var remote, branch string
		stubFetchBase(t,
			func(
				_ context.Context,
				got basefetch.Runner,
				repo string,
			) bool {
				repositoryCall = call{runner: got, repo: repo}
				return true
			},
			func(
				_ context.Context,
				got basefetch.Runner,
				repo, gotRemote, gotBranch string,
			) (string, error) {
				fetchCall = call{runner: got, repo: repo}
				remote = gotRemote
				branch = gotBranch
				return "refs/remotes/origin/main", nil
			},
		)
		var stdout, stderr bytes.Buffer
		status := runFetchBase(context.Background(),
			[]string{"--repo", repoDir, "origin", "main"},
			&stdout,
			&stderr,
			func() (string, error) {
				t.Error("working directory must not be read for an explicit repo")
				return "", nil
			},
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if repositoryCall.runner == nil || repositoryCall.repo != repoDir {
			t.Fatalf("repository call = %+v, want runner and %q", repositoryCall, repoDir)
		}
		if fetchCall.runner != repositoryCall.runner || fetchCall.repo != repoDir ||
			remote != "origin" || branch != "main" {
			t.Fatalf(
				"fetch call = %+v remote=%q branch=%q, want runner, %q, origin, main",
				fetchCall,
				remote,
				branch,
				repoDir,
			)
		}
		if stdout.String() != "refs/remotes/origin/main\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("relative repo resolves against the working directory", func(t *testing.T) {
		root := t.TempDir()
		subdirectory := filepath.Join(root, "sub")
		if err := os.Mkdir(subdirectory, 0o750); err != nil {
			t.Fatalf("create subdirectory: %v", err)
		}
		t.Chdir(root)
		var checkedRepo string
		stubFetchBase(t,
			func(_ context.Context, _ basefetch.Runner, repo string) bool {
				checkedRepo = repo
				return true
			},
			func(
				_ context.Context,
				_ basefetch.Runner,
				_, _, _ string,
			) (string, error) {
				return "refs/remotes/origin/main", nil
			},
		)
		var stdout, stderr bytes.Buffer
		status := runFetchBase(context.Background(),
			[]string{"--repo", "sub", "origin", "main"},
			&stdout,
			&stderr,
			func() (string, error) {
				t.Error("working directory must not be read for an explicit repo")
				return "", nil
			},
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if checkedRepo != subdirectory {
			t.Fatalf("checked repo = %q, want %q", checkedRepo, subdirectory)
		}
	})

	t.Run("default repo comes from the working directory", func(t *testing.T) {
		repoDir := t.TempDir()
		var checkedRepo string
		stubFetchBase(t,
			func(_ context.Context, _ basefetch.Runner, repo string) bool {
				checkedRepo = repo
				return true
			},
			func(
				_ context.Context,
				_ basefetch.Runner,
				_, _, _ string,
			) (string, error) {
				return "refs/remotes/origin/main", nil
			},
		)
		var stdout, stderr bytes.Buffer
		status := runFetchBase(context.Background(),
			[]string{"origin", "main"},
			&stdout,
			&stderr,
			func() (string, error) { return repoDir, nil },
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if checkedRepo != repoDir {
			t.Fatalf("checked repo = %q, want %q", checkedRepo, repoDir)
		}
	})

	t.Run("missing directory", func(t *testing.T) {
		stubFetchBase(t, nil, nil)
		var stdout, stderr bytes.Buffer
		missing := filepath.Join(t.TempDir(), "missing")
		status := runFetchBase(context.Background(),
			[]string{"--repo", missing, "origin", "main"},
			&stdout,
			&stderr,
			func() (string, error) {
				t.Error("working directory must not be read for an explicit repo")
				return "", nil
			},
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "fetch-base: directory not found: " + missing + "\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})

	t.Run("file path is not a directory", func(t *testing.T) {
		stubFetchBase(t, nil, nil)
		file := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}
		var stdout, stderr bytes.Buffer
		status := runFetchBase(context.Background(),
			[]string{"--repo", file, "origin", "main"},
			&stdout,
			&stderr,
			func() (string, error) { return "", nil },
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "fetch-base: directory not found: " + file + "\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})

	t.Run("empty repo argument", func(t *testing.T) {
		stubFetchBase(t, nil, nil)
		var stdout, stderr bytes.Buffer
		status := runFetchBase(context.Background(),
			[]string{"--repo", "", "origin", "main"},
			&stdout,
			&stderr,
			func() (string, error) {
				t.Error("working directory must not be read for an explicit repo")
				return "", nil
			},
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stderr.String() != "fetch-base: directory not found: \n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("non-repository directory", func(t *testing.T) {
		repoDir := t.TempDir()
		stubFetchBase(t,
			func(_ context.Context, _ basefetch.Runner, repo string) bool {
				if repo != repoDir {
					t.Fatalf("repo = %q, want %q", repo, repoDir)
				}
				return false
			},
			nil,
		)
		var stdout, stderr bytes.Buffer
		status := runFetchBase(context.Background(),
			[]string{"--repo", repoDir, "origin", "main"},
			&stdout,
			&stderr,
			func() (string, error) { return "", nil },
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "fetch-base: not a git repository: " + repoDir + "\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
	})

	t.Run("double dash accepts an option-like remote", func(t *testing.T) {
		repoDir := t.TempDir()
		var gotRemote, gotBranch string
		stubFetchBase(t,
			func(_ context.Context, _ basefetch.Runner, _ string) bool { return true },
			func(
				_ context.Context,
				_ basefetch.Runner,
				_, remote, branch string,
			) (string, error) {
				gotRemote = remote
				gotBranch = branch
				return "refs/remotes/-remote/main", nil
			},
		)
		var stdout, stderr bytes.Buffer
		status := runFetchBase(context.Background(),
			[]string{"--repo", repoDir, "--", "-remote", "main"},
			&stdout,
			&stderr,
			func() (string, error) { return "", nil },
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if gotRemote != "-remote" || gotBranch != "main" {
			t.Fatalf("remote=%q branch=%q, want -remote main", gotRemote, gotBranch)
		}
		if stdout.String() != "refs/remotes/-remote/main\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
	})
}

func TestRunFetchBaseFetchOutcomes(t *testing.T) {
	t.Run("fetch error forwards git stderr and the stable message", func(t *testing.T) {
		repoDir := t.TempDir()
		stubFetchBase(t,
			func(context.Context, basefetch.Runner, string) bool { return true },
			func(
				context.Context,
				basefetch.Runner,
				string,
				string,
				string,
			) (string, error) {
				return "", &basefetch.FetchError{
					Remote: "origin",
					Branch: "missing",
					Err: &proc.Error{
						Stderr:   "fatal: could not read from remote\n",
						ExitCode: 128,
					},
				}
			},
		)
		var stdout, stderr bytes.Buffer
		status := runFetchBase(context.Background(),
			[]string{"--repo", repoDir, "origin", "missing"},
			&stdout,
			&stderr,
			func() (string, error) { return "", nil },
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "fatal: could not read from remote\nfetch-base: git fetch origin missing failed\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
	})

	t.Run("generic fetch error still exits two", func(t *testing.T) {
		repoDir := t.TempDir()
		stubFetchBase(t,
			func(context.Context, basefetch.Runner, string) bool { return true },
			func(
				context.Context,
				basefetch.Runner,
				string,
				string,
				string,
			) (string, error) {
				return "", errors.New("could not create temporary directory")
			},
		)
		var stdout, stderr bytes.Buffer
		status := runFetchBase(context.Background(),
			[]string{"--repo", repoDir, "origin", "main"},
			&stdout,
			&stderr,
			func() (string, error) { return "", nil },
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stderr.String() != "fetch-base: could not create temporary directory\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("output write failure exits one", func(t *testing.T) {
		repoDir := t.TempDir()
		stubFetchBase(t,
			func(context.Context, basefetch.Runner, string) bool { return true },
			func(
				context.Context,
				basefetch.Runner,
				string,
				string,
				string,
			) (string, error) {
				return "refs/remotes/origin/main", nil
			},
		)
		var stderr bytes.Buffer
		status := runFetchBase(context.Background(),
			[]string{"--repo", repoDir, "origin", "main"},
			failingWriter{err: errors.New("write failed")},
			&stderr,
			func() (string, error) { return "", nil },
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stderr.String() != "fetch-base: cannot write output: write failed\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})
}
