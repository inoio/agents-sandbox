package git

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func stubGitCommand(t *testing.T, fn func(string, ...string) (string, error)) {
	t.Helper()
	previous := SetCommand(fn)
	t.Cleanup(func() { SetCommand(previous) })
}

func TestIsRepository(t *testing.T) {
	t.Run("repository", func(t *testing.T) {
		stubGitCommand(t, func(repo string, args ...string) (string, error) {
			if repo != "repo" || len(args) != 2 || args[0] != "rev-parse" || args[1] != "--git-dir" {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return ".git\n", nil
		})
		if !IsRepository("repo") {
			t.Fatal("IsRepository = false, want true")
		}
	})

	t.Run("plain directory", func(t *testing.T) {
		stubGitCommand(t, func(string, ...string) (string, error) {
			return "", errors.New("not a git repository")
		})
		if IsRepository("repo") {
			t.Fatal("IsRepository = true, want false")
		}
	})
}

func TestHeadExists(t *testing.T) {
	t.Run("has HEAD", func(t *testing.T) {
		stubGitCommand(t, func(repo string, args ...string) (string, error) {
			want := []string{"rev-parse", "--verify", "--quiet", "HEAD"}
			if repo != "repo" || fmt.Sprint(args) != fmt.Sprint(want) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "deadbeef\n", nil
		})
		if !HeadExists("repo") {
			t.Fatal("HeadExists = false, want true")
		}
	})

	t.Run("unborn HEAD", func(t *testing.T) {
		stubGitCommand(t, func(string, ...string) (string, error) {
			return "", errors.New("no HEAD")
		})
		if HeadExists("repo") {
			t.Fatal("HeadExists = true, want false")
		}
	})
}

func TestMergeBase(t *testing.T) {
	t.Run("success trims newline", func(t *testing.T) {
		stubGitCommand(t, func(repo string, args ...string) (string, error) {
			want := []string{"merge-base", "main", "HEAD"}
			if repo != "repo" || fmt.Sprint(args) != fmt.Sprint(want) {
				t.Fatalf("unexpected args: repo=%q args=%v", repo, args)
			}
			return "deadbeef\n", nil
		})
		base, err := MergeBase("repo", "main")
		if err != nil {
			t.Fatalf("MergeBase: %v", err)
		}
		if base != "deadbeef" {
			t.Fatalf("MergeBase = %q, want deadbeef", base)
		}
	})

	t.Run("error propagates", func(t *testing.T) {
		wantErr := errors.New("boom")
		stubGitCommand(t, func(string, ...string) (string, error) {
			return "ignored", wantErr
		})
		if _, err := MergeBase("repo", "main"); !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	})
}

func TestRun(t *testing.T) {
	t.Run("trims trailing newlines", func(t *testing.T) {
		stubGitCommand(t, func(repo string, args ...string) (string, error) {
			if repo != "repo" || fmt.Sprint(args) != fmt.Sprint([]string{"status", "--short"}) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "line\n\n", nil
		})
		got, err := Run("repo", "status", "--short")
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got != "line" {
			t.Fatalf("Run = %q, want line", got)
		}
	})

	t.Run("preserves empty output", func(t *testing.T) {
		stubGitCommand(t, func(string, ...string) (string, error) { return "", nil })
		got, err := Run("repo", "status")
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got != "" {
			t.Fatalf("Run = %q, want empty", got)
		}
	})

	t.Run("error propagates", func(t *testing.T) {
		wantErr := errors.New("boom")
		stubGitCommand(t, func(string, ...string) (string, error) { return "", wantErr })
		if _, err := Run("repo", "status"); !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	})
}

func TestStderr(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "command error", err: &CommandError{Stderr: "fatal: boom"}, want: "fatal: boom"},
		{name: "command error without stderr", err: &CommandError{}, want: ""},
		{name: "wrapped command error", err: fmt.Errorf("wrap: %w", &CommandError{Stderr: "inner"}), want: "inner"},
		{name: "exec exit error", err: &exec.ExitError{Stderr: []byte("raw stderr")}, want: "raw stderr"},
		{name: "plain error", err: errors.New("plain"), want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Stderr(tt.err); got != tt.want {
				t.Fatalf("Stderr(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}

func TestExitStatus(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{name: "plain error", err: errors.New("plain"), want: 1},
		{name: "command error status", err: &CommandError{ExitCode: 128}, want: 128},
		{name: "command error zero status", err: &CommandError{ExitCode: 0}, want: 1},
		{name: "command error negative status", err: &CommandError{ExitCode: -3}, want: 1},
		{name: "wrapped command error", err: fmt.Errorf("wrap: %w", &CommandError{ExitCode: 7}), want: 7},
		{name: "exec exit error", err: &exec.ExitError{}, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ExitStatus(tt.err); got != tt.want {
				t.Fatalf("ExitStatus(%v) = %d, want %d", tt.err, got, tt.want)
			}
		})
	}
}

func TestExitStatusExecExitError(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestExitStatusHelperProcess$")
	//testenv:allow the re-exec'd helper child inherits the parent environment
	cmd.Env = append(os.Environ(), "GIT_EXIT_STATUS_HELPER=1")
	err := cmd.Run()
	if err == nil {
		t.Fatal("expected helper process to fail")
	}
	if _, ok := errors.AsType[*exec.ExitError](err); !ok {
		t.Fatalf("err = %v (%T), want *exec.ExitError", err, err)
	}
	if got := ExitStatus(err); got != 7 {
		t.Fatalf("ExitStatus = %d, want 7", got)
	}
}

func TestExitStatusHelperProcess(t *testing.T) {
	//testenv:allow reads the helper-process guard the child sets
	if os.Getenv("GIT_EXIT_STATUS_HELPER") != "1" {
		t.Skip("helper process only")
	}
	os.Exit(7)
}

func TestCommandError(t *testing.T) {
	if got := (&CommandError{Stderr: " fatal\n", ExitCode: 128}).Error(); got != "fatal" {
		t.Fatalf("Error() = %q, want trimmed stderr", got)
	}
	if got := (&CommandError{ExitCode: 128}).Error(); got != "git exited with status 128" {
		t.Fatalf("Error() = %q, want status message", got)
	}
}

type recordingProcessCommand struct {
	stdout, stderr string
	err            error
	stdoutWriter   io.Writer
	stderrWriter   io.Writer
}

func (f *recordingProcessCommand) Run() error {
	if f.stdoutWriter != nil {
		_, _ = io.WriteString(f.stdoutWriter, f.stdout)
	}
	if f.stderrWriter != nil {
		_, _ = io.WriteString(f.stderrWriter, f.stderr)
	}
	return f.err
}

func stubNewExecCommand(
	t *testing.T,
	fn func(name string, args []string, stdout, stderr io.Writer) processCommand,
) {
	t.Helper()
	previous := newExecCommand
	newExecCommand = fn
	t.Cleanup(func() { newExecCommand = previous })
}

func TestDefaultRunCommand(t *testing.T) {
	t.Run("captures stdout", func(t *testing.T) {
		stubNewExecCommand(t, func(name string, args []string, stdout, stderr io.Writer) processCommand {
			if name != "git" || fmt.Sprint(args) != fmt.Sprint([]string{"-C", "repo", "status"}) {
				t.Fatalf("unexpected command: %q %v", name, args)
			}
			return &recordingProcessCommand{stdout: "out\n", stdoutWriter: stdout, stderrWriter: stderr}
		})
		output, err := defaultRunCommand("repo", "status")
		if err != nil {
			t.Fatalf("defaultRunCommand: %v", err)
		}
		if output != "out\n" {
			t.Fatalf("output = %q, want raw stdout", output)
		}
	})

	t.Run("wraps exit error with stderr", func(t *testing.T) {
		stubNewExecCommand(t, func(_ string, _ []string, _, stderr io.Writer) processCommand {
			return &recordingProcessCommand{stderr: "fatal: bad\n", err: &exec.ExitError{}, stderrWriter: stderr}
		})
		output, err := defaultRunCommand("repo", "status")
		if output != "" {
			t.Fatalf("output = %q, want empty", output)
		}
		commandErr, ok := errors.AsType[*CommandError](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *CommandError", err, err)
		}
		if commandErr.Stderr != "fatal: bad\n" || commandErr.ExitCode != 1 {
			t.Fatalf("CommandError = %+v, want stderr and exit status 1", commandErr)
		}
	})

	t.Run("wraps non-exit error", func(t *testing.T) {
		stubNewExecCommand(t, func(_ string, _ []string, _, stderr io.Writer) processCommand {
			return &recordingProcessCommand{stderr: "start failed\n", err: errors.New("start"), stderrWriter: stderr}
		})
		_, err := defaultRunCommand("repo", "status")
		commandErr, ok := errors.AsType[*CommandError](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *CommandError", err, err)
		}
		if commandErr.Stderr != "start failed\n" || commandErr.ExitCode != 1 {
			t.Fatalf("CommandError = %+v, want stderr and exit status 1", commandErr)
		}
	})
}

func TestDefaultRunInputCommand(t *testing.T) {
	t.Run("captures stdout", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "git")
		script := "#!/bin/sh\nprintf 'patch-id-out\\n'\n"
		if err := os.WriteFile(path, []byte(script), 0o750); err != nil {
			t.Fatalf("write fake git: %v", err)
		}
		t.Setenv("PATH", dir)
		output, err := defaultRunInputCommand("repo", "patch-stdin\n", "patch-id", "--stable")
		if err != nil {
			t.Fatalf("defaultRunInputCommand: %v", err)
		}
		if output != "patch-id-out\n" {
			t.Fatalf("output = %q, want raw stdout", output)
		}
	})

	t.Run("passes input on stdin", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "git")
		script := "#!/bin/sh\nIFS= read -r line || true\nprintf 'got:%s\\n' \"$line\"\n"
		if err := os.WriteFile(path, []byte(script), 0o750); err != nil {
			t.Fatalf("write fake git: %v", err)
		}
		t.Setenv("PATH", dir)
		output, err := defaultRunInputCommand("repo", "patch-stdin\n", "patch-id", "--stable")
		if err != nil {
			t.Fatalf("defaultRunInputCommand: %v", err)
		}
		if output != "got:patch-stdin\n" {
			t.Fatalf("output = %q, want input echoed", output)
		}
	})

	t.Run("wraps exit error with stderr", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "git")
		script := "#!/bin/sh\nprintf 'fatal: patch-id failed\\n' >&2\nexit 5\n"
		if err := os.WriteFile(path, []byte(script), 0o750); err != nil {
			t.Fatalf("write fake git: %v", err)
		}
		t.Setenv("PATH", dir)
		output, err := defaultRunInputCommand("repo", "patch-stdin\n", "patch-id", "--stable")
		if output != "" {
			t.Fatalf("output = %q, want empty", output)
		}
		commandErr, ok := errors.AsType[*CommandError](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *CommandError", err, err)
		}
		if commandErr.Stderr != "fatal: patch-id failed\n" || commandErr.ExitCode != 5 {
			t.Fatalf("CommandError = %+v, want stderr and exit status 5", commandErr)
		}
	})
}

func TestDefaultNewExecCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	binary := filepath.Join(t.TempDir(), "git")
	command := defaultNewExecCommand(binary, []string{"--version"}, &stdout, &stderr)
	cmd, ok := command.(*exec.Cmd)
	if !ok {
		t.Fatalf("command = %T, want *exec.Cmd", command)
	}
	if fmt.Sprint(cmd.Args) != fmt.Sprint([]string{binary, "--version"}) {
		t.Fatalf("Args = %v", cmd.Args)
	}
	if cmd.Stdout != &stdout || cmd.Stderr != &stderr {
		t.Fatal("stdout/stderr writers were not wired into the exec.Cmd")
	}
}

func stubGitInputCommand(
	t *testing.T,
	fn func(repo, input string, args ...string) (string, error),
) {
	t.Helper()
	previous := SetInputCommand(fn)
	t.Cleanup(func() { SetInputCommand(previous) })
}

func TestPatchIDs(t *testing.T) {
	t.Run("uses log pipeline and collects unique first fields", func(t *testing.T) {
		stubGitCommand(t, func(repo string, args ...string) (string, error) {
			want := []string{"log", "-p", "--no-merges", "release/0.1"}
			if repo != "repo" || fmt.Sprint(args) != fmt.Sprint(want) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "raw patch stream\n", nil
		})
		stubGitInputCommand(t, func(repo, input string, args ...string) (string, error) {
			if repo != "repo" || input != "raw patch stream\n" || fmt.Sprint(args) != "[patch-id --stable]" {
				t.Fatalf("unexpected input command: repo=%q input=%q args=%v", repo, input, args)
			}
			return "id1 sha1\nid2 sha2\nid1 sha3\n\n", nil
		})

		ids, err := PatchIDs("repo", "release/0.1")
		if err != nil {
			t.Fatalf("PatchIDs: %v", err)
		}
		if len(ids) != 2 {
			t.Fatalf("PatchIDs = %v, want two ids", ids)
		}
		for _, id := range []string{"id1", "id2"} {
			if _, ok := ids[id]; !ok {
				t.Errorf("PatchIDs missing %q", id)
			}
		}
	})

	t.Run("first command error propagates", func(t *testing.T) {
		wantErr := &CommandError{Stderr: "fatal: bad revision", ExitCode: 128}
		stubGitCommand(t, func(string, ...string) (string, error) { return "", wantErr })
		stubGitInputCommand(t, func(string, string, ...string) (string, error) {
			t.Fatal("input command ran after the first command failed")
			return "", nil
		})

		ids, err := PatchIDs("repo", "bad")
		if !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
		if ids != nil {
			t.Fatalf("ids = %v, want nil", ids)
		}
	})

	t.Run("second command error propagates", func(t *testing.T) {
		wantErr := &CommandError{Stderr: "fatal: patch-id failed", ExitCode: 128}
		stubGitCommand(t, func(string, ...string) (string, error) { return "patch\n", nil })
		stubGitInputCommand(t, func(string, string, ...string) (string, error) { return "", wantErr })

		ids, err := PatchIDs("repo", "release/0.1")
		if !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
		if ids != nil {
			t.Fatalf("ids = %v, want nil", ids)
		}
	})

	t.Run("blank line before entries is skipped", func(t *testing.T) {
		stubGitCommand(t, func(string, ...string) (string, error) { return "patch\n", nil })
		stubGitInputCommand(t, func(string, string, ...string) (string, error) { return "\nid1 sha1\n", nil })

		ids, err := PatchIDs("repo", "release/0.1")
		if err != nil {
			t.Fatalf("PatchIDs: %v", err)
		}
		if _, ok := ids["id1"]; !ok || len(ids) != 1 {
			t.Fatalf("ids = %v, want id1", ids)
		}
	})

	t.Run("empty output gives empty set", func(t *testing.T) {
		stubGitCommand(t, func(string, ...string) (string, error) { return "", nil })
		stubGitInputCommand(t, func(string, string, ...string) (string, error) { return "", nil })

		ids, err := PatchIDs("repo", "release/0.1")
		if err != nil {
			t.Fatalf("PatchIDs: %v", err)
		}
		if len(ids) != 0 {
			t.Fatalf("ids = %v, want empty", ids)
		}
	})
}

func TestPatchID(t *testing.T) {
	t.Run("reads show pipeline", func(t *testing.T) {
		stubGitCommand(t, func(repo string, args ...string) (string, error) {
			want := []string{"show", "abc123"}
			if repo != "repo" || fmt.Sprint(args) != fmt.Sprint(want) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "diff\n", nil
		})
		stubGitInputCommand(t, func(repo, input string, args ...string) (string, error) {
			if repo != "repo" || input != "diff\n" || fmt.Sprint(args) != "[patch-id --stable]" {
				t.Fatalf("unexpected input command: repo=%q input=%q args=%v", repo, input, args)
			}
			return "  deadbeef  abc123\n", nil
		})

		id, err := PatchID("repo", "abc123")
		if err != nil {
			t.Fatalf("PatchID: %v", err)
		}
		if id != "deadbeef" {
			t.Fatalf("PatchID = %q, want deadbeef", id)
		}
	})

	t.Run("single field gives id", func(t *testing.T) {
		stubGitCommand(t, func(string, ...string) (string, error) { return "diff\n", nil })
		stubGitInputCommand(t, func(string, string, ...string) (string, error) { return "deadbeef\n", nil })

		id, err := PatchID("repo", "abc123")
		if err != nil {
			t.Fatalf("PatchID: %v", err)
		}
		if id != "deadbeef" {
			t.Fatalf("PatchID = %q, want deadbeef", id)
		}
	})

	t.Run("blank output gives empty id", func(t *testing.T) {
		stubGitCommand(t, func(string, ...string) (string, error) { return "diff\n", nil })
		stubGitInputCommand(t, func(string, string, ...string) (string, error) { return "\n", nil })

		id, err := PatchID("repo", "abc123")
		if err != nil {
			t.Fatalf("PatchID: %v", err)
		}
		if id != "" {
			t.Fatalf("PatchID = %q, want empty", id)
		}
	})

	t.Run("command errors propagate", func(t *testing.T) {
		showErr := errors.New("show failed")
		stubGitCommand(t, func(string, ...string) (string, error) { return "", showErr })
		stubGitInputCommand(t, func(string, string, ...string) (string, error) {
			t.Fatal("input command ran after show failed")
			return "", nil
		})
		if _, err := PatchID("repo", "abc123"); !errors.Is(err, showErr) {
			t.Fatalf("err = %v, want %v", err, showErr)
		}

		patchErr := errors.New("patch-id failed")
		stubGitCommand(t, func(string, ...string) (string, error) { return "diff\n", nil })
		stubGitInputCommand(t, func(string, string, ...string) (string, error) { return "", patchErr })
		if _, err := PatchID("repo", "abc123"); !errors.Is(err, patchErr) {
			t.Fatalf("err = %v, want %v", err, patchErr)
		}
	})
}

func TestLogHashes(t *testing.T) {
	t.Run("parses log hashes", func(t *testing.T) {
		stubGitCommand(t, func(repo string, args ...string) (string, error) {
			want := []string{"log", "--no-merges", "--reverse", "--format=%H", "merge^1..merge"}
			if repo != "repo" || fmt.Sprint(args) != fmt.Sprint(want) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "aaa\nbbb\n", nil
		})
		got, err := LogHashes("repo", "merge^1..merge")
		if err != nil {
			t.Fatalf("LogHashes: %v", err)
		}
		if fmt.Sprint(got) != "[aaa bbb]" {
			t.Fatalf("LogHashes = %v, want [aaa bbb]", got)
		}
	})

	t.Run("empty output is nil", func(t *testing.T) {
		stubGitCommand(t, func(string, ...string) (string, error) { return "", nil })
		got, err := LogHashes("repo", "range")
		if err != nil {
			t.Fatalf("LogHashes: %v", err)
		}
		if got != nil {
			t.Fatalf("LogHashes = %v, want nil", got)
		}
	})

	t.Run("error propagates", func(t *testing.T) {
		wantErr := errors.New("log failed")
		stubGitCommand(t, func(string, ...string) (string, error) { return "", wantErr })
		if _, err := LogHashes("repo", "range"); !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	})
}

func TestCommitExists(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		stubGitCommand(t, func(repo string, args ...string) (string, error) {
			want := []string{"cat-file", "-e", "abc123^{commit}"}
			if repo != "repo" || fmt.Sprint(args) != fmt.Sprint(want) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "", nil
		})
		if !CommitExists("repo", "abc123") {
			t.Fatal("CommitExists = false, want true")
		}
	})

	t.Run("missing", func(t *testing.T) {
		stubGitCommand(t, func(string, ...string) (string, error) {
			return "", &CommandError{Stderr: "fatal: not a valid object name", ExitCode: 128}
		})
		if CommitExists("repo", "abc123") {
			t.Fatal("CommitExists = true, want false")
		}
	})
}
