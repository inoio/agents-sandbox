package proc

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProcHelper(t *testing.T) {
	mode := os.Getenv("PROC_HELPER_MODE") //testenv:allow reads the helper-process guard the child sets
	if mode == "" {
		t.Skip("helper process only")
	}
	switch mode {
	case "echo":
		input, _ := io.ReadAll(os.Stdin)
		workingDir, _ := os.Getwd()
		value := os.Getenv("PROC_HELPER_VALUE") //testenv:allow reads the value the option-env test set
		_, _ = io.WriteString(os.Stdout, "stdin="+string(input)+"\nwd="+workingDir+"\nenv="+value+"\n")
		os.Exit(0)
	case "fail":
		_, _ = io.WriteString(os.Stdout, "partial\n")
		_, _ = io.WriteString(os.Stderr, "boom\n")
		os.Exit(7)
	case "signal":
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		os.Exit(1)
	case "block":
		if os.Getenv("PROC_HELPER_IGNORE_TERM") == "1" { //testenv:allow reads the helper-process guard the child sets
			signal.Ignore(syscall.SIGTERM)
		}
		if err := os.WriteFile(
			os.Getenv("PROC_HELPER_STARTED"),
			[]byte("started"),
			0o600,
		); err != nil { //testenv:allow reads the helper path the test set
			os.Exit(2)
		}
		time.Sleep(150 * time.Millisecond)
		_ = os.WriteFile(
			os.Getenv("PROC_HELPER_DONE"),
			[]byte("done"),
			0o600,
		) //testenv:allow reads the helper path the test set
		os.Exit(0)
	case "spawn":
		child := exec.Command(os.Args[0], "-test.run=^TestProcHelper$")
		//testenv:allow the re-exec'd helper child inherits the parent environment
		child.Env = withEnv(
			os.Environ(),
			"PROC_HELPER_MODE=block",
			"PROC_HELPER_STARTED="+os.Getenv(
				"PROC_HELPER_STARTED",
			), //testenv:allow forwards the helper path the test set
			"PROC_HELPER_DONE="+os.Getenv(
				"PROC_HELPER_DONE",
			), //testenv:allow forwards the helper path the test set
		)
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(
				os.Getenv("PROC_HELPER_STARTED"),
			); err == nil { //testenv:allow reads the helper path the test set
				os.Exit(0)
			}
			time.Sleep(5 * time.Millisecond)
		}
		os.Exit(4)
	default:
		os.Exit(5)
	}
}

func withEnv(env []string, updates ...string) []string {
	result := append([]string(nil), env...)
	for _, update := range updates {
		name, _, _ := strings.Cut(update, "=")
		filtered := make([]string, 0, len(result))
		for _, entry := range result {
			key, _, _ := strings.Cut(entry, "=")
			if key != name {
				filtered = append(filtered, entry)
			}
		}
		filtered = append(filtered, update)
		result = filtered
	}
	return result
}

func helperCommand(t *testing.T) []string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return []string{binary, "-test.run=^TestProcHelper$"}
}

func helperEnv(mode string, extra ...string) []string {
	return append([]string{"PROC_HELPER_MODE=" + mode}, extra...)
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("file %s did not appear within %s", path, timeout)
}

func TestRunCapturesOutputOptionsAndError(t *testing.T) {
	ctx := context.Background()

	t.Run("captures stdout stderr dir env and stdin", func(t *testing.T) {
		dir := t.TempDir()
		argv := helperCommand(t)
		output, err := Run(ctx, argv, Options{
			Dir:   dir,
			Env:   helperEnv("echo", "PROC_HELPER_VALUE=value"),
			Stdin: []byte("hello"),
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		want := "stdin=hello\nwd=" + dir + "\nenv=value\n"
		if output.Stdout != want {
			t.Fatalf("stdout = %q, want %q", output.Stdout, want)
		}
		if output.Stderr != "" {
			t.Fatalf("stderr = %q, want empty", output.Stderr)
		}
	})

	t.Run("preserves stderr and exit status", func(t *testing.T) {
		argv := helperCommand(t)
		output, err := Run(ctx, argv, Options{Env: helperEnv("fail")})
		var commandErr *Error
		if !errors.As(err, &commandErr) {
			t.Fatalf("err = %v (%T), want *Error", err, err)
		}
		if commandErr.Stderr != "boom\n" || commandErr.ExitCode != 7 {
			t.Fatalf("Error = %+v, want stderr boom and status 7", commandErr)
		}
		if output.Stdout != "partial\n" || output.Stderr != "boom\n" {
			t.Fatalf("Output = %+v, want partial stdout and boom stderr", output)
		}
		if got := Stderr(err); got != "boom\n" {
			t.Fatalf("Stderr = %q, want boom", got)
		}
		if got := ExitStatus(err); got != 7 {
			t.Fatalf("ExitStatus = %d, want 7", got)
		}
		if got := commandErr.Error(); got != "boom" {
			t.Fatalf("Error() = %q, want trimmed stderr", got)
		}
	})

	t.Run("signaled child reports status one", func(t *testing.T) {
		argv := helperCommand(t)
		_, err := Run(ctx, argv, Options{Env: helperEnv("signal")})
		var commandErr *Error
		if !errors.As(err, &commandErr) {
			t.Fatalf("err = %v (%T), want *Error", err, err)
		}
		if commandErr.ExitCode != 1 {
			t.Fatalf("ExitCode = %d, want 1", commandErr.ExitCode)
		}
	})

	t.Run("start failure reports diagnostic and status", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing-command")
		_, err := Run(ctx, []string{missing}, Options{})
		var commandErr *Error
		if !errors.As(err, &commandErr) {
			t.Fatalf("err = %v (%T), want *Error", err, err)
		}
		if commandErr.ExitCode != 2 {
			t.Fatalf("ExitCode = %d, want 2", commandErr.ExitCode)
		}
		if !strings.Contains(commandErr.Stderr, "missing-command") {
			t.Fatalf("Stderr = %q, want missing command diagnostic", commandErr.Stderr)
		}
	})

	t.Run("empty command fails", func(t *testing.T) {
		_, err := Run(ctx, nil, Options{})
		if ExitStatus(err) != 1 {
			t.Fatalf("ExitStatus = %d, want 1", ExitStatus(err))
		}
		if got := (&Error{ExitCode: 3}).Error(); got != "command exited with status 3" {
			t.Fatalf("Error() = %q, want status message", got)
		}
		if got := Stderr(errors.New("plain")); got != "" {
			t.Fatalf("Stderr(plain) = %q, want empty", got)
		}
		if got := ExitStatus(errors.New("plain")); got != 1 {
			t.Fatalf("ExitStatus(plain) = %d, want 1", got)
		}
	})
}

func TestRunCleansUpProcessGroup(t *testing.T) {
	t.Run("normal exit kills remaining group members", func(t *testing.T) {
		dir := t.TempDir()
		started := filepath.Join(dir, "started")
		done := filepath.Join(dir, "done")
		argv := helperCommand(t)
		_, err := Run(context.Background(), argv, Options{
			Env:   helperEnv("spawn", "PROC_HELPER_STARTED="+started, "PROC_HELPER_DONE="+done),
			Grace: 50 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if _, statErr := os.Stat(started); statErr != nil {
			t.Fatalf("grandchild did not start: %v", statErr)
		}
		time.Sleep(250 * time.Millisecond)
		if _, statErr := os.Stat(done); statErr == nil {
			t.Fatal("descendant outlived the command's process-group cleanup")
		}
	})

	t.Run("cancel terminates a term-ignoring process group after grace", func(t *testing.T) {
		dir := t.TempDir()
		started := filepath.Join(dir, "started")
		done := filepath.Join(dir, "done")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		type result struct {
			output Output
			err    error
		}
		results := make(chan result, 1)
		argv := helperCommand(t)
		go func() {
			output, err := Run(ctx, argv, Options{
				Env: helperEnv("block", "PROC_HELPER_IGNORE_TERM=1",
					"PROC_HELPER_STARTED="+started, "PROC_HELPER_DONE="+done),
				Grace: 30 * time.Millisecond,
			})
			results <- result{output: output, err: err}
		}()
		waitForFile(t, started, 2*time.Second)
		cancel()
		select {
		case got := <-results:
			var commandErr *Error
			if !errors.As(got.err, &commandErr) {
				t.Fatalf("err = %v (%T), want *Error", got.err, got.err)
			}
			if commandErr.ExitCode != 1 {
				t.Fatalf("ExitCode = %d, want 1", commandErr.ExitCode)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not return after canceling a term-ignoring child")
		}
		time.Sleep(180 * time.Millisecond)
		if _, statErr := os.Stat(done); statErr == nil {
			t.Fatal("term-ignoring child was not killed")
		}
	})
}
