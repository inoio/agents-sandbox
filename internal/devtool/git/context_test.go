package git

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

type fakeContextRunner struct {
	run   func(repo string, args []string) (string, error)
	input func(repo, input string, args []string) (string, error)
}

func (r fakeContextRunner) Run(_ context.Context, repo string, args ...string) (string, error) {
	if r.run == nil {
		panic("unexpected Run call")
	}
	return r.run(repo, args)
}

func (r fakeContextRunner) RunInput(_ context.Context, repo, input string, args ...string) (string, error) {
	if r.input == nil {
		panic("unexpected RunInput call")
	}
	return r.input(repo, input, args)
}

func TestIsRepositoryContext(t *testing.T) {
	runner := fakeContextRunner{run: func(repo string, args []string) (string, error) {
		want := []string{"rev-parse", "--git-dir"}
		if repo != "repo" || !reflect.DeepEqual(args, want) {
			t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
		}
		return ".git", nil
	}}
	if !IsRepositoryContext(context.Background(), runner, "repo") {
		t.Fatal("IsRepositoryContext = false, want true")
	}
	missing := fakeContextRunner{run: func(string, []string) (string, error) {
		return "", errors.New("not a repository")
	}}
	if IsRepositoryContext(context.Background(), missing, "repo") {
		t.Fatal("IsRepositoryContext = true on error, want false")
	}
}

func TestHeadExistsContext(t *testing.T) {
	t.Run("existing HEAD", func(t *testing.T) {
		runner := fakeContextRunner{run: func(repo string, args []string) (string, error) {
			want := []string{"rev-parse", "--verify", "--quiet", "HEAD"}
			if repo != "repo" || !reflect.DeepEqual(args, want) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "deadbeef\n", nil
		}}
		if !HeadExistsContext(context.Background(), runner, "repo") {
			t.Fatal("HeadExistsContext = false, want true")
		}
	})

	t.Run("unborn HEAD", func(t *testing.T) {
		runner := fakeContextRunner{run: func(string, []string) (string, error) {
			return "", &proc.Error{ExitCode: 1}
		}}
		if HeadExistsContext(context.Background(), runner, "repo") {
			t.Fatal("HeadExistsContext = true, want false")
		}
	})
}

func TestLogHashesContext(t *testing.T) {
	runner := fakeContextRunner{run: func(repo string, args []string) (string, error) {
		want := []string{"log", "--no-merges", "--reverse", "--format=%H", "range"}
		if repo != "repo" || !reflect.DeepEqual(args, want) {
			t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
		}
		return "aaa\n\nbbb\n", nil
	}}
	got, err := LogHashesContext(context.Background(), runner, "repo", "range")
	if err != nil || !reflect.DeepEqual(got, []string{"aaa", "bbb"}) {
		t.Fatalf("LogHashesContext = %v, %v; want [aaa bbb]", got, err)
	}
	wantErr := errors.New("log failed")
	failed := fakeContextRunner{run: func(string, []string) (string, error) { return "", wantErr }}
	if _, err := LogHashesContext(context.Background(), failed, "repo", "range"); !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
}

func TestPatchIDsContext(t *testing.T) {
	var inputs []string
	runner := fakeContextRunner{
		run: func(repo string, args []string) (string, error) {
			want := []string{"log", "-p", "--no-merges", "release/0.1"}
			if repo != "repo" || !reflect.DeepEqual(args, want) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "branch-diff", nil
		},
		input: func(repo, input string, args []string) (string, error) {
			if repo != "repo" || input != "branch-diff" ||
				!reflect.DeepEqual(args, []string{"patch-id", "--stable"}) {
				t.Fatalf("unexpected input command: repo=%q input=%q args=%v", repo, input, args)
			}
			inputs = append(inputs, input)
			return "\nid1 sha1\nid2 sha2\n", nil
		},
	}
	got, err := PatchIDsContext(context.Background(), runner, "repo", "release/0.1")
	if err != nil || len(got) != 2 || len(inputs) != 1 {
		t.Fatalf("PatchIDsContext = %v, %v; inputs=%v", got, err, inputs)
	}
	for _, id := range []string{"id1", "id2"} {
		if _, ok := got[id]; !ok {
			t.Errorf("PatchIDsContext missing %q", id)
		}
	}
	wantErr := errors.New("log failed")
	failedLog := fakeContextRunner{run: func(string, []string) (string, error) { return "", wantErr }}
	if _, err := PatchIDsContext(context.Background(), failedLog, "repo", "rev"); !errors.Is(err, wantErr) {
		t.Fatalf("log err = %v, want %v", err, wantErr)
	}
	wantPatchErr := errors.New("patch-id failed")
	failedPatch := fakeContextRunner{
		run: func(string, []string) (string, error) { return "diff", nil },
		input: func(string, string, []string) (string, error) {
			return "", wantPatchErr
		},
	}
	if _, err := PatchIDsContext(context.Background(), failedPatch, "repo", "rev"); !errors.Is(err, wantPatchErr) {
		t.Fatalf("patch err = %v, want %v", err, wantPatchErr)
	}
}

func TestPatchIDContext(t *testing.T) {
	for _, tc := range []struct {
		name      string
		patchID   string
		want      string
		wantError bool
	}{
		{name: "first line wins", patchID: "\nid1 sha1\nid2 sha2\n", want: "id1"},
		{name: "single field gives id", patchID: "deadbeef\n", want: "deadbeef"},
		{name: "empty output is no patch", patchID: "\n", want: ""},
		{name: "show failure propagates", wantError: true},
		{name: "patch-id failure propagates", patchID: "failed", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			showErr := errors.New("show failed")
			patchErr := errors.New("patch-id failed")
			runner := fakeContextRunner{
				run: func(repo string, args []string) (string, error) {
					want := []string{"show", "abc123"}
					if repo != "repo" || !reflect.DeepEqual(args, want) {
						t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
					}
					if tc.name == "show failure propagates" {
						return "", showErr
					}
					return "patch", nil
				},
				input: func(repo, input string, args []string) (string, error) {
					if repo != "repo" || input != "patch" ||
						!reflect.DeepEqual(args, []string{"patch-id", "--stable"}) {
						t.Fatalf("unexpected input command: repo=%q input=%q args=%v", repo, input, args)
					}
					if tc.patchID == "failed" {
						return "", patchErr
					}
					return tc.patchID, nil
				},
			}
			got, err := PatchIDContext(context.Background(), runner, "repo", "abc123")
			if tc.wantError {
				if err == nil {
					t.Fatal("PatchIDContext succeeded, want error")
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("PatchIDContext = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestCommitExistsContext(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		runner := fakeContextRunner{run: func(repo string, args []string) (string, error) {
			want := []string{"cat-file", "-e", "abc123^{commit}"}
			if repo != "repo" || !reflect.DeepEqual(args, want) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "", nil
		}}
		if !CommitExistsContext(context.Background(), runner, "repo", "abc123") {
			t.Fatal("CommitExistsContext = false, want true")
		}
	})

	t.Run("missing", func(t *testing.T) {
		runner := fakeContextRunner{run: func(string, []string) (string, error) {
			return "", &proc.Error{Stderr: "fatal: missing", ExitCode: 128}
		}}
		if CommitExistsContext(context.Background(), runner, "repo", "abc123") {
			t.Fatal("CommitExistsContext = true, want false")
		}
	})
}

func TestFetchCommit(t *testing.T) {
	t.Run("fetch by sha", func(t *testing.T) {
		runner := fakeContextRunner{run: func(repo string, args []string) (string, error) {
			want := []string{"fetch", "--quiet", "origin", "abc123"}
			if repo != "repo" || !reflect.DeepEqual(args, want) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "", nil
		}}
		if err := FetchCommit(context.Background(), runner, "repo", "abc123"); err != nil {
			t.Fatalf("FetchCommit: %v", err)
		}
	})

	t.Run("error propagates", func(t *testing.T) {
		wantErr := &proc.Error{Stderr: "fatal: fetch failed", ExitCode: 128}
		runner := fakeContextRunner{run: func(string, []string) (string, error) { return "", wantErr }}
		if err := FetchCommit(context.Background(), runner, "repo", "abc123"); !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	})
}

func TestIsInsideWorkTree(t *testing.T) {
	t.Run("true output", func(t *testing.T) {
		runner := fakeContextRunner{run: func(repo string, args []string) (string, error) {
			if repo != "repo" || !reflect.DeepEqual(args, []string{"rev-parse", "--is-inside-work-tree"}) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "true", nil
		}}
		if !IsInsideWorkTree(context.Background(), runner, "repo") {
			t.Fatal("IsInsideWorkTree = false, want true")
		}
	})

	t.Run("false output", func(t *testing.T) {
		runner := fakeContextRunner{run: func(string, []string) (string, error) { return "false", nil }}
		if IsInsideWorkTree(context.Background(), runner, "repo") {
			t.Fatal("IsInsideWorkTree = true for false output, want false")
		}
	})

	t.Run("error", func(t *testing.T) {
		runner := fakeContextRunner{run: func(string, []string) (string, error) {
			return "", errors.New("not a work tree")
		}}
		if IsInsideWorkTree(context.Background(), runner, "repo") {
			t.Fatal("IsInsideWorkTree = true on error, want false")
		}
	})

	t.Run("error with true output", func(t *testing.T) {
		runner := fakeContextRunner{run: func(string, []string) (string, error) {
			return "true", errors.New("partial failure")
		}}
		if IsInsideWorkTree(context.Background(), runner, "repo") {
			t.Fatal("IsInsideWorkTree = true on error with true output, want false")
		}
	})
}

func TestToplevel(t *testing.T) {
	runner := fakeContextRunner{run: func(repo string, args []string) (string, error) {
		if repo != "repo" || !reflect.DeepEqual(args, []string{"rev-parse", "--show-toplevel"}) {
			t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
		}
		return "/work/tree", nil
	}}
	got, err := Toplevel(context.Background(), runner, "repo")
	if err != nil || got != "/work/tree" {
		t.Fatalf("Toplevel = %q, %v", got, err)
	}
}

func TestDiffNames(t *testing.T) {
	runner := fakeContextRunner{run: func(repo string, args []string) (string, error) {
		want := []string{"diff", "--no-relative", "--no-renames", "--no-ext-diff", "--name-only", "from", "to"}
		if repo != "repo" || !reflect.DeepEqual(args, want) {
			t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
		}
		return "a.go\n\nb.go\n", nil
	}}
	got, err := DiffNames(context.Background(), runner, "repo", "from", "to")
	if err != nil {
		t.Fatalf("DiffNames: %v", err)
	}
	if diff := cmp.Diff([]string{"a.go", "b.go"}, got); diff != "" {
		t.Fatalf("DiffNames = %v, want a.go b.go (-want +got):\n%s", got, diff)
	}
}

func TestMergeTree(t *testing.T) {
	t.Run("clean merge", func(t *testing.T) {
		runner := fakeContextRunner{run: func(repo string, args []string) (string, error) {
			want := []string{"-c", "merge.renormalize=false", "merge-tree", "--write-tree", "base", "commit"}
			if repo != "repo" || !reflect.DeepEqual(args, want) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "tree123\n", nil
		}}
		result, err := MergeTree(context.Background(), runner, "repo", "base", "commit")
		if err != nil {
			t.Fatalf("MergeTree: %v", err)
		}
		if result.Tree != "tree123" || result.Conflict {
			t.Fatalf("MergeTree = %+v, want clean tree123", result)
		}
	})

	t.Run("conflict", func(t *testing.T) {
		runner := fakeContextRunner{run: func(string, []string) (string, error) {
			return "", &proc.Error{Stderr: "conflict", ExitCode: 1}
		}}
		result, err := MergeTree(context.Background(), runner, "repo", "base", "commit")
		if err != nil {
			t.Fatalf("MergeTree conflict: %v", err)
		}
		if !result.Conflict {
			t.Fatalf("MergeTree = %+v, want conflict", result)
		}
	})

	t.Run("other errors propagate", func(t *testing.T) {
		wantErr := &proc.Error{Stderr: "fatal: bad object", ExitCode: 128}
		runner := fakeContextRunner{run: func(string, []string) (string, error) { return "", wantErr }}
		if _, err := MergeTree(context.Background(), runner, "repo", "base", "commit"); !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	})

	t.Run("plain errors propagate", func(t *testing.T) {
		wantErr := errors.New("plain failure")
		runner := fakeContextRunner{run: func(string, []string) (string, error) { return "", wantErr }}
		if _, err := MergeTree(context.Background(), runner, "repo", "base", "commit"); !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	})

	t.Run("cancelled context is not a conflict", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		runner := fakeContextRunner{run: func(string, []string) (string, error) {
			return "", &proc.Error{Stderr: "killed", ExitCode: 1}
		}}
		result, err := MergeTree(ctx, runner, "repo", "base", "commit")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if result.Conflict {
			t.Fatalf("result = %+v, want no conflict classification", result)
		}
	})
}

func TestCheckAttrMerge(t *testing.T) {
	t.Run("passes paths on stdin", func(t *testing.T) {
		runner := fakeContextRunner{input: func(repo, input string, args []string) (string, error) {
			want := []string{"check-attr", "merge", "--stdin"}
			if repo != "repo" || input != "a.go\nb.go\n" || !reflect.DeepEqual(args, want) {
				t.Fatalf("unexpected command: repo=%q input=%q args=%v", repo, input, args)
			}
			return "a.go: merge: unset", nil
		}}
		got, err := CheckAttrMerge(context.Background(), runner, "repo", []string{"a.go", "b.go"})
		if err != nil || got != "a.go: merge: unset" {
			t.Fatalf("CheckAttrMerge = %q, %v", got, err)
		}
	})

	t.Run("empty path list sends empty stdin", func(t *testing.T) {
		runner := fakeContextRunner{input: func(_, input string, _ []string) (string, error) {
			if input != "" {
				t.Fatalf("input = %q, want empty", input)
			}
			return "", nil
		}}
		if _, err := CheckAttrMerge(context.Background(), runner, "repo", nil); err != nil {
			t.Fatalf("CheckAttrMerge: %v", err)
		}
	})
}

func TestConfigGet(t *testing.T) {
	t.Run("set", func(t *testing.T) {
		runner := fakeContextRunner{run: func(repo string, args []string) (string, error) {
			if repo != "repo" || !reflect.DeepEqual(args, []string{"config", "--get", "merge.driver"}) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "driver", nil
		}}
		value, found, err := ConfigGet(context.Background(), runner, "repo", "merge.driver")
		if err != nil || !found || value != "driver" {
			t.Fatalf("ConfigGet = %q, %t, %v", value, found, err)
		}
	})

	t.Run("unset exit one", func(t *testing.T) {
		runner := fakeContextRunner{run: func(string, []string) (string, error) {
			return "", &proc.Error{ExitCode: 1}
		}}
		value, found, err := ConfigGet(context.Background(), runner, "repo", "merge.driver")
		if err != nil || found || value != "" {
			t.Fatalf("ConfigGet = %q, %t, %v; want unset", value, found, err)
		}
	})

	t.Run("signaled exit one is not unset", func(t *testing.T) {
		signaled := &proc.Error{Name: "git", ExitCode: 1, Signaled: true}
		runner := fakeContextRunner{run: func(string, []string) (string, error) {
			return "", signaled
		}}
		value, found, err := ConfigGet(context.Background(), runner, "repo", "merge.driver")
		if !errors.Is(err, signaled) || found || value != "" {
			t.Fatalf("ConfigGet = %q, %t, %v; want empty false and signaled error", value, found, err)
		}
		if got := err.Error(); got != "git exited with status 1" {
			t.Fatalf("Error() = %q, want git status-1 presentation", got)
		}
	})

	t.Run("exit one with stderr is a malformed config key, not unset", func(t *testing.T) {
		wantErr := &proc.Error{Stderr: "error: key does not contain a section: bad", ExitCode: 1}
		runner := fakeContextRunner{run: func(string, []string) (string, error) { return "", wantErr }}
		if value, found, err := ConfigGet(
			context.Background(),
			runner,
			"repo",
			"bad",
		); !errors.Is(err, wantErr) || found ||
			value != "" {
			t.Fatalf("ConfigGet = %q, %t, %v; want empty false and %v", value, found, err, wantErr)
		}
	})

	t.Run("other errors propagate", func(t *testing.T) {
		wantErr := &proc.Error{Stderr: "fatal: bad config", ExitCode: 128}
		runner := fakeContextRunner{run: func(string, []string) (string, error) { return "", wantErr }}
		if value, found, err := ConfigGet(
			context.Background(),
			runner,
			"repo",
			"merge.driver",
		); !errors.Is(err, wantErr) || found ||
			value != "" {
			t.Fatalf("ConfigGet = %q, %t, %v; want empty false and %v", value, found, err, wantErr)
		}
	})

	t.Run("non-one exit with empty stderr propagates", func(t *testing.T) {
		wantErr := &proc.Error{ExitCode: 128}
		runner := fakeContextRunner{run: func(string, []string) (string, error) { return "", wantErr }}
		if value, found, err := ConfigGet(
			context.Background(),
			runner,
			"repo",
			"merge.driver",
		); !errors.Is(err, wantErr) || found ||
			value != "" {
			t.Fatalf("ConfigGet = %q, %t, %v; want empty false and %v", value, found, err, wantErr)
		}
	})

	t.Run("plain errors propagate", func(t *testing.T) {
		wantErr := errors.New("plain failure")
		runner := fakeContextRunner{run: func(string, []string) (string, error) { return "", wantErr }}
		if value, found, err := ConfigGet(
			context.Background(),
			runner,
			"repo",
			"merge.driver",
		); !errors.Is(err, wantErr) || found ||
			value != "" {
			t.Fatalf("ConfigGet = %q, %t, %v; want empty false and %v", value, found, err, wantErr)
		}
	})

	t.Run("cancelled context is not unset", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		runner := fakeContextRunner{run: func(string, []string) (string, error) {
			return "", &proc.Error{Stderr: "killed", ExitCode: 1}
		}}
		_, found, err := ConfigGet(ctx, runner, "repo", "merge.driver")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if found {
			t.Fatal("found = true on cancellation, want false")
		}
	})
}

func TestLastCommitTouching(t *testing.T) {
	runner := fakeContextRunner{run: func(repo string, args []string) (string, error) {
		want := []string{"log", "-1", "--format=%h %s", "--", ":(top,literal)dir/file.go"}
		if repo != "repo" || !reflect.DeepEqual(args, want) {
			t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
		}
		return "abc123 fix file", nil
	}}
	got, err := LastCommitTouching(context.Background(), runner, "repo", "dir/file.go")
	if err != nil || got != "abc123 fix file" {
		t.Fatalf("LastCommitTouching = %q, %v", got, err)
	}
}

func TestDefaultContextRunner(t *testing.T) {
	t.Run("runs git with repo and trims output", func(t *testing.T) {
		dir := writeFakeGit(t, "printf '%s\\n' \"$*\"\n")
		t.Setenv("PATH", dir)
		got, err := DefaultRunner().Run(context.Background(), "repo", "rev-parse", "--show-toplevel")
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got != "-C repo rev-parse --show-toplevel" {
			t.Fatalf("Run = %q", got)
		}
	})

	t.Run("passes stdin", func(t *testing.T) {
		dir := writeFakeGit(t, "IFS= read -r line || true\nprintf 'got:%s\\n' \"$line\"\n")
		t.Setenv("PATH", dir)
		got, err := DefaultRunner().RunInput(context.Background(), "repo", "input\n", "check-attr", "merge", "--stdin")
		if err != nil {
			t.Fatalf("RunInput: %v", err)
		}
		if got != "got:input" {
			t.Fatalf("RunInput = %q", got)
		}
	})

	t.Run("wraps failure with stderr and status", func(t *testing.T) {
		dir := writeFakeGit(t, "printf 'fatal: bad\\n' >&2\nexit 5\n")
		t.Setenv("PATH", dir)
		_, err := DefaultRunner().Run(context.Background(), "repo", "status")
		commandErr, ok := errors.AsType[*proc.Error](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *proc.Error", err, err)
		}
		if commandErr.Stderr != "fatal: bad\n" || commandErr.ExitCode != 5 {
			t.Fatalf("proc.Error = %+v", commandErr)
		}
		if got := proc.Stderr(err); got != "fatal: bad\n" {
			t.Fatalf("Stderr = %q", got)
		}
		if got := proc.ExitStatus(err); got != 5 {
			t.Fatalf("ExitStatus = %d, want 5", got)
		}
	})

	t.Run("reports package fallback without stderr", func(t *testing.T) {
		dir := writeFakeGit(t, "exit 5\n")
		t.Setenv("PATH", dir)
		_, err := DefaultRunner().Run(context.Background(), "repo", "status")
		if err == nil {
			t.Fatal("Run succeeded, want failure")
		}
		if got := err.Error(); got != "git exited with status 5" {
			t.Fatalf("Error() = %q, want git exited with status 5", got)
		}
		if got := proc.Stderr(err); got != "" {
			t.Fatalf("Stderr = %q, want empty", got)
		}
		if got := proc.ExitStatus(err); got != 5 {
			t.Fatalf("ExitStatus = %d, want 5", got)
		}
	})
}

func writeFakeGit(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "git")
	testutil.WriteExecutable(t, path, []byte("#!/bin/sh\n"+script))
	return dir
}

func TestDiffNamesPropagatesError(t *testing.T) {
	wantErr := errors.New("diff failed")
	runner := fakeContextRunner{run: func(string, []string) (string, error) {
		return "", wantErr
	}}
	if _, err := DiffNames(context.Background(), runner, "repo", "from", "to"); !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
}

type interactiveContextRunner struct {
	runCalls         int
	interactiveCalls []string
}

func (r *interactiveContextRunner) Run(_ context.Context, repo string, args ...string) (string, error) {
	r.runCalls++
	return "regular", nil
}

func (r *interactiveContextRunner) RunInput(context.Context, string, string, ...string) (string, error) {
	panic("unexpected RunInput call")
}

func (r *interactiveContextRunner) RunInteractive(
	_ context.Context,
	repo string,
	args ...string,
) (string, error) {
	r.interactiveCalls = append(r.interactiveCalls, repo+"|"+strings.Join(args, " "))
	return "interactive", nil
}

func TestRunInteractive(t *testing.T) {
	t.Run("prefers the interactive runner", func(t *testing.T) {
		runner := &interactiveContextRunner{}
		got, err := RunInteractive(context.Background(), runner, "repo", "fetch", "origin")
		if err != nil || got != "interactive" {
			t.Fatalf("RunInteractive = %q, %v; want interactive, nil", got, err)
		}
		if runner.runCalls != 0 {
			t.Fatalf("Run calls = %d, want 0", runner.runCalls)
		}
		if len(runner.interactiveCalls) != 1 || runner.interactiveCalls[0] != "repo|fetch origin" {
			t.Fatalf("interactive calls = %q, want repo|fetch origin", runner.interactiveCalls)
		}
	})

	t.Run("falls back to Run", func(t *testing.T) {
		runner := fakeContextRunner{run: func(repo string, args []string) (string, error) {
			if repo != "repo" || !reflect.DeepEqual(args, []string{"fetch", "origin"}) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "fallback", nil
		}}
		got, err := RunInteractive(context.Background(), runner, "repo", "fetch", "origin")
		if err != nil || got != "fallback" {
			t.Fatalf("RunInteractive = %q, %v; want fallback, nil", got, err)
		}
	})
}

func TestDefaultRunnerRunInteractiveProcOptions(t *testing.T) {
	previous := procRun
	var gotArgv []string
	var gotOpts proc.Options
	procRun = func(_ context.Context, argv []string, opts proc.Options) (proc.Output, error) {
		gotArgv = append([]string(nil), argv...)
		gotOpts = opts
		return proc.Output{Stdout: "ok\n"}, nil
	}
	t.Cleanup(func() { procRun = previous })
	got, err := RunInteractive(
		context.Background(), DefaultRunner(), "repo", "fetch", "--prune", "--quiet", "origin",
	)
	if err != nil || got != "ok" {
		t.Fatalf("RunInteractive = %q, %v; want ok, nil", got, err)
	}
	wantArgv := []string{"git", "-C", "repo", "fetch", "--prune", "--quiet", "origin"}
	if diff := cmp.Diff(wantArgv, gotArgv); diff != "" {
		t.Fatalf("argv = %v, want %v (-want +got):\n%s", gotArgv, wantArgv, diff)
	}
	if !gotOpts.Interactive || gotOpts.Dir != "" || gotOpts.Env != nil ||
		gotOpts.Stdin != nil || gotOpts.Grace != 0 {
		t.Fatalf("options = %+v, want interactive with zero dir/env/stdin/grace", gotOpts)
	}
}

func TestDefaultRunnerProcOptions(t *testing.T) {
	previous := procRun
	var gotArgv []string
	var gotOpts proc.Options
	procRun = func(_ context.Context, argv []string, opts proc.Options) (proc.Output, error) {
		gotArgv = append([]string(nil), argv...)
		gotOpts = opts
		return proc.Output{Stdout: "ok\n"}, nil
	}
	t.Cleanup(func() { procRun = previous })
	got, err := DefaultRunner().RunInput(context.Background(), "repo", "input\n", "check-attr", "merge", "--stdin")
	if err != nil || got != "ok" {
		t.Fatalf("RunInput = %q, %v; want ok, nil", got, err)
	}
	wantArgv := []string{"git", "-C", "repo", "check-attr", "merge", "--stdin"}
	if diff := cmp.Diff(wantArgv, gotArgv); diff != "" {
		t.Fatalf("argv = %v, want %v (-want +got):\n%s", gotArgv, wantArgv, diff)
	}
	if gotOpts.Dir != "" || gotOpts.Env != nil || string(gotOpts.Stdin) != "input\n" || gotOpts.Grace != 0 {
		t.Fatalf("options = %+v, want stdin input and zero dir/env/grace", gotOpts)
	}
}

func TestDefaultRunnerPreservesSignaledFailure(t *testing.T) {
	previous := procRun
	failure := &proc.Error{Stderr: "killed\n", ExitCode: 1, Signaled: true}
	procRun = func(context.Context, []string, proc.Options) (proc.Output, error) {
		return proc.Output{}, failure
	}
	t.Cleanup(func() { procRun = previous })
	_, err := DefaultRunner().Run(context.Background(), "repo", "config", "--get", "merge.driver")
	if err == nil {
		t.Fatal("Run succeeded, want signaled error")
	}
	procErr, ok := errors.AsType[*proc.Error](err)
	if !ok {
		t.Fatalf("err = %v (%T), want *proc.Error", err, err)
	}
	if procErr.Stderr != failure.Stderr || procErr.ExitCode != failure.ExitCode || !procErr.Signaled {
		t.Fatalf("Error = %+v, want stderr, exit code, and signaled intact", procErr)
	}
	if procErr.Name != "git" {
		t.Fatalf("Name = %q, want git", procErr.Name)
	}
	if !proc.Signaled(err) {
		t.Fatal("Signaled = false, want true")
	}
	if got := proc.Stderr(err); got != "killed\n" {
		t.Fatalf("Stderr = %q, want killed", got)
	}
	if got := proc.ExitStatus(err); got != 1 {
		t.Fatalf("ExitStatus = %d, want 1", got)
	}
	value, found, configErr := ConfigGet(context.Background(), DefaultRunner(), "repo", "merge.driver")
	if configErr == nil || found || value != "" {
		t.Fatalf("ConfigGet = %q, %t, %v; want empty false and signaled error", value, found, configErr)
	}
}

func TestDefaultRunnerPropagatesNonProcError(t *testing.T) {
	previous := procRun
	procRun = func(context.Context, []string, proc.Options) (proc.Output, error) {
		return proc.Output{}, errors.New("plain failure")
	}
	t.Cleanup(func() { procRun = previous })
	if _, err := DefaultRunner().Run(context.Background(), "repo", "status"); err == nil {
		t.Fatal("DefaultRunner.Run accepted a plain error")
	}
}
