package git

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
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

func TestTopLevel(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		stubGitCommand(t, func(repo string, args ...string) (string, error) {
			if repo != "repo" || fmt.Sprint(args) != fmt.Sprint([]string{"rev-parse", "--show-toplevel"}) {
				t.Fatalf("unexpected command: repo=%q args=%v", repo, args)
			}
			return "/work/tree\n", nil
		})
		top, err := TopLevel("repo")
		if err != nil {
			t.Fatalf("TopLevel: %v", err)
		}
		if top != "/work/tree" {
			t.Fatalf("TopLevel = %q, want /work/tree", top)
		}
	})

	t.Run("error propagates", func(t *testing.T) {
		wantErr := errors.New("boom")
		stubGitCommand(t, func(string, ...string) (string, error) {
			return "", wantErr
		})
		if _, err := TopLevel("repo"); !errors.Is(err, wantErr) {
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

func TestDefaultNewExecCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	command := defaultNewExecCommand("agents-sandbox-test-git", []string{"--version"}, &stdout, &stderr)
	cmd, ok := command.(*exec.Cmd)
	if !ok {
		t.Fatalf("command = %T, want *exec.Cmd", command)
	}
	if fmt.Sprint(cmd.Args) != fmt.Sprint([]string{"agents-sandbox-test-git", "--version"}) {
		t.Fatalf("Args = %v", cmd.Args)
	}
	if cmd.Stdout != &stdout || cmd.Stderr != &stderr {
		t.Fatal("stdout/stderr writers were not wired into the exec.Cmd")
	}
}
