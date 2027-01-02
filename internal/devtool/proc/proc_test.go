package proc

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type fakeClock struct {
	mu             sync.Mutex
	current        time.Time
	sleeps         []time.Duration
	stops          int
	afterRequested chan time.Duration
	afterRelease   chan time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{
		current:        time.Unix(0, 0),
		afterRequested: make(chan time.Duration, 1),
		afterRelease:   make(chan time.Time, 1),
	}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current
}

func (c *fakeClock) NewTimer(delay time.Duration) (<-chan time.Time, func()) {
	c.afterRequested <- delay
	return c.afterRelease, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.stops++
	}
}

func (c *fakeClock) stopsSnapshot() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stops
}

func (c *fakeClock) Sleep(delay time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sleeps = append(c.sleeps, delay)
	c.current = c.current.Add(delay)
}

func (c *fakeClock) sleepsSnapshot() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.sleeps...)
}

func stubProcClock(t *testing.T, replacement clock) {
	t.Helper()
	previous := procClock
	procClock = replacement
	t.Cleanup(func() { procClock = previous })
}

func stubKill(t *testing.T, replacement func(pid int, signal syscall.Signal) error) {
	t.Helper()
	previous := kill
	kill = replacement
	t.Cleanup(func() { kill = previous })
}

func TestProcHelper(t *testing.T) {
	mode := os.Getenv("PROC_HELPER_MODE") //testenv:allow reads the helper-process guard the child sets
	if mode == "" {
		t.Skip("helper process only")
	}
	switch mode {
	case "echo":
		input, err := io.ReadAll(os.Stdin)
		if err != nil {
			os.Exit(2)
		}
		workingDir, _ := os.Getwd()
		value := os.Getenv("PROC_HELPER_VALUE") //testenv:allow reads the value the option-env test set
		_, _ = io.WriteString(os.Stdout, "stdin="+string(input)+"\nwd="+workingDir+"\nenv="+value+"\n")
		os.Exit(0)
	case "fail":
		_, _ = io.WriteString(os.Stdout, "partial\n")
		_, _ = io.WriteString(os.Stderr, "boom\n")
		os.Exit(7)
	case "fail-no-newline":
		_, _ = io.WriteString(os.Stdout, "partial\n")
		_, _ = io.WriteString(os.Stderr, "boom")
		os.Exit(7)
	case "signal":
		//testenv:allow the helper kills itself to exercise signaled-child reporting
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		os.Exit(1)
	case "pgid":
		if _, err := fmt.Fprintln(os.Stdout, syscall.Getpgrp()); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	case "ignore-term":
		signal.Ignore(syscall.SIGTERM)
		fifo := os.Getenv("PROC_HELPER_READY_FIFO") //testenv:allow reads the helper path the test set
		file, err := os.OpenFile(fifo, os.O_WRONLY, 0)
		if err != nil {
			os.Exit(2)
		}
		if _, err := fmt.Fprintln(file, os.Getpid()); err != nil {
			os.Exit(2)
		}
		if err := file.Close(); err != nil {
			os.Exit(2)
		}
		//testenv:allow the helper blocks until the parent kills its process group
		time.Sleep(24 * time.Hour)
		os.Exit(0)
	case "term-marker":
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM)
		if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
			os.Exit(2)
		}
		<-signals
		done := os.Getenv("PROC_HELPER_DONE") //testenv:allow reads the helper path the test set
		if err := os.WriteFile(done, []byte("term"), 0o600); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	case "term-exit":
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM)
		fifo := os.Getenv("PROC_HELPER_READY_FIFO") //testenv:allow reads the helper path the test set
		file, err := os.OpenFile(fifo, os.O_WRONLY, 0)
		if err != nil {
			os.Exit(2)
		}
		if _, err := fmt.Fprintln(file, os.Getpid()); err != nil {
			os.Exit(2)
		}
		if err := file.Close(); err != nil {
			os.Exit(2)
		}
		<-signals
		os.Exit(0)
	case "term-exit-42", "term-exit-zero-delayed":
		runTermExitHelper(mode)
	case "spawn":
		child := exec.Command(os.Args[0], "-test.run=^TestProcHelper$")
		//testenv:allow the re-exec'd helper child inherits the parent environment
		child.Env = withEnv(os.Environ(),
			"PROC_HELPER_MODE=term-marker",
			"PROC_HELPER_DONE="+os.Getenv("PROC_HELPER_DONE"), //testenv:allow forwards the helper path the test set
		)
		stdout, err := child.StdoutPipe()
		if err != nil {
			os.Exit(3)
		}
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil || line != "ready\n" {
			os.Exit(4)
		}
		os.Exit(0)
	case "spawn-wait-term":
		runSpawnWaitTermHelper()
	case "spawn-stdin-holder":
		runSpawnStdinHolderHelper()
	case "hold-stdin":
		//testenv:allow the helper intentionally outlives the parent with stdin open
		time.Sleep(24 * time.Hour)
		os.Exit(0)
	default:
		os.Exit(5)
	}
}

func runSpawnStdinHolderHelper() {
	child := exec.Command(os.Args[0], "-test.run=^TestProcHelper$")
	child.Env = helperEnv("hold-stdin")
	child.Stdin = os.Stdin
	if err := child.Start(); err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func runSpawnWaitTermHelper() {
	child := exec.Command(os.Args[0], "-test.run=^TestProcHelper$")
	//testenv:allow the re-exec'd helper child inherits the parent environment
	child.Env = withEnv(os.Environ(),
		"PROC_HELPER_MODE=term-marker",
		"PROC_HELPER_DONE="+os.Getenv("PROC_HELPER_DONE"), //testenv:allow forwards the helper path the test set
	)
	stdout, err := child.StdoutPipe()
	if err != nil {
		os.Exit(3)
	}
	if err := child.Start(); err != nil {
		os.Exit(3)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || line != "ready\n" {
		os.Exit(4)
	}
	childPIDPath := os.Getenv("PROC_HELPER_CHILD_PID") //testenv:allow writes the child pid for the test to clean up
	if err := os.WriteFile(childPIDPath, []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
		os.Exit(6)
	}
	fifo := os.Getenv("PROC_HELPER_READY_FIFO") //testenv:allow reads the helper path the test set
	file, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		os.Exit(2)
	}
	if _, err := fmt.Fprintln(file, os.Getpid()); err != nil {
		os.Exit(2)
	}
	if err := file.Close(); err != nil {
		os.Exit(2)
	}
	//testenv:allow the helper blocks until the parent cancels its process tree
	time.Sleep(24 * time.Hour)
	os.Exit(0)
}

func runTermExitHelper(mode string) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM)
	fifo := os.Getenv("PROC_HELPER_READY_FIFO") //testenv:allow reads the helper path the test set
	file, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		os.Exit(2)
	}
	if _, err := fmt.Fprintln(file, os.Getpid()); err != nil {
		os.Exit(2)
	}
	if err := file.Close(); err != nil {
		os.Exit(2)
	}
	<-signals
	if mode == "term-exit-zero-delayed" {
		//testenv:allow exits zero after the grace timer fires to exercise the timeout branch's canceled flag
		time.Sleep(50 * time.Millisecond)
		os.Exit(0)
	}
	os.Exit(42)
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
	env := []string{"PROC_HELPER_MODE=" + mode}
	if coverDir, ok := os.LookupEnv(
		"GOCOVERDIR",
	); ok { //testenv:allow forwards the coverage directory into the explicit helper environment
		env = append(env, "GOCOVERDIR="+coverDir)
	}
	return append(env, extra...)
}

func readReadyFIFO(t *testing.T, path string) int {
	t.Helper()
	type readyResult struct {
		pid int
		err error
	}
	ready := make(chan readyResult, 1)
	go func() {
		file, err := os.OpenFile(path, os.O_RDONLY, 0)
		if err != nil {
			ready <- readyResult{err: err}
			return
		}
		data, readErr := io.ReadAll(file)
		closeErr := file.Close()
		if readErr == nil {
			readErr = closeErr
		}
		if readErr != nil {
			ready <- readyResult{err: readErr}
			return
		}
		pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
		if parseErr != nil {
			ready <- readyResult{err: fmt.Errorf("parse helper pid %q: %w", data, parseErr)}
			return
		}
		ready <- readyResult{pid: pid}
	}()
	select {
	case got := <-ready:
		if got.err != nil {
			t.Fatalf("ready fifo: %v", got.err)
		}
		return got.pid
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for helper readiness")
		return 0
	}
}

func TestRunCapturesOutputOptionsAndError(t *testing.T) {
	ctx := context.Background()

	t.Run("captures stdout stderr dir env and stdin", func(t *testing.T) {
		dir := t.TempDir()
		resolvedDir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatalf("EvalSymlinks(%s): %v", dir, err)
		}
		argv := helperCommand(t)
		output, err := Run(ctx, argv, Options{
			Dir:   resolvedDir,
			Env:   helperEnv("echo", "PROC_HELPER_VALUE=value"),
			Stdin: []byte("hello"),
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		want := "stdin=hello\nwd=" + resolvedDir + "\nenv=value\n"
		if output.Stdout != want {
			t.Fatalf("stdout = %q, want %q", output.Stdout, want)
		}
		if output.Stderr != "" {
			t.Fatalf("stderr = %q, want empty", output.Stderr)
		}
	})

	for _, testCase := range []struct {
		name  string
		stdin []byte
	}{
		{name: "nil stdin", stdin: nil},
		{name: "explicitly empty stdin", stdin: []byte{}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			output, err := Run(ctx, []string{"/bin/cat"}, Options{Stdin: testCase.stdin})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if output != (Output{}) {
				t.Fatalf("Output = %+v, want empty output", output)
			}
		})
	}

	t.Run("preserves stderr and exit status", func(t *testing.T) {
		argv := helperCommand(t)
		output, err := Run(ctx, argv, Options{Env: helperEnv("fail")})
		var commandErr *Error
		if !errors.As(err, &commandErr) {
			t.Fatalf("err = %v (%T), want *Error", err, err)
		}
		if commandErr.Stderr != "boom\n" || commandErr.ExitCode != 7 || commandErr.Signaled {
			t.Fatalf("Error = %+v, want stderr boom, status 7, and no signal", commandErr)
		}
		if output.Stdout != "partial\n" || output.Stderr != "boom\n" {
			t.Fatalf("Output = %+v, want partial stdout and boom stderr", output)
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
		if commandErr.ExitCode != 1 || !commandErr.Signaled {
			t.Fatalf("Error = %+v, want status 1 and signaled", commandErr)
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
		var commandErr *Error
		if !errors.As(err, &commandErr) || commandErr.ExitCode != 1 {
			t.Fatalf("err = %v, want *Error with status 1", err)
		}
		if got := (&Error{ExitCode: 3}).Error(); got != "command exited with status 3" {
			t.Fatalf("Error() = %q, want status message", got)
		}
	})
}

type notifyingWriter struct {
	mutex    sync.Mutex
	buffer   bytes.Buffer
	notified chan struct{}
}

func newNotifyingWriter() *notifyingWriter {
	return &notifyingWriter{notified: make(chan struct{}, 1)}
}

func (w *notifyingWriter) Write(data []byte) (int, error) {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	written, err := w.buffer.Write(data)
	select {
	case w.notified <- struct{}{}:
	default:
	}
	return written, err
}

func (w *notifyingWriter) String() string {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	return w.buffer.String()
}

func TestRunStream(t *testing.T) {
	t.Run("streams live and cancels the process group", func(t *testing.T) {
		done := filepath.Join(t.TempDir(), "done")
		stdout := newNotifyingWriter()
		stderr := newNotifyingWriter()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		results := make(chan error, 1)
		go func() {
			results <- RunStream(
				ctx,
				helperCommand(t),
				Options{Env: helperEnv("term-marker", "PROC_HELPER_DONE="+done)},
				stdout,
				stderr,
			)
		}()
		select {
		case <-stdout.notified:
		case <-time.After(5 * time.Second):
			t.Fatal("RunStream did not stream helper output before exit")
		}
		if got := stdout.String(); !strings.Contains(got, "ready\n") {
			t.Fatalf("streamed stdout = %q, want ready line", got)
		}
		select {
		case err := <-results:
			t.Fatalf("RunStream returned before cancellation: %v", err)
		default:
		}
		cancel()
		select {
		case err := <-results:
			var commandErr *Error
			if !errors.As(err, &commandErr) {
				t.Fatalf("err = %v (%T), want *Error", err, err)
			}
			if commandErr.ExitCode != 1 {
				t.Fatalf("ExitCode = %d, want 1", commandErr.ExitCode)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("RunStream did not return after cancellation")
		}
		data, err := os.ReadFile(done)
		if err != nil {
			t.Fatalf("helper did not receive SIGTERM: %v", err)
		}
		if string(data) != "term" {
			t.Fatalf("descendant marker = %q, want term", data)
		}
	})

	t.Run("streams both writers and preserves exit status", func(t *testing.T) {
		stdout := newNotifyingWriter()
		stderr := newNotifyingWriter()
		err := RunStream(
			context.Background(),
			helperCommand(t),
			Options{Env: helperEnv("fail")},
			stdout,
			stderr,
		)
		var commandErr *Error
		if !errors.As(err, &commandErr) {
			t.Fatalf("err = %v (%T), want *Error", err, err)
		}
		if commandErr.ExitCode != 7 || commandErr.Signaled {
			t.Fatalf("Error = %+v, want status 7 and not signaled", commandErr)
		}
		if stdout.String() != "partial\n" || stderr.String() != "boom\n" {
			t.Fatalf("stdout = %q stderr = %q", stdout.String(), stderr.String())
		}
		if got := commandErr.Error(); got != "command exited with status 7" {
			t.Fatalf("Error() = %q, want status message", got)
		}
	})

	t.Run("discards nil writers", func(t *testing.T) {
		if err := RunStream(
			context.Background(), []string{"/bin/true"}, Options{}, nil, nil,
		); err != nil {
			t.Fatalf("RunStream: %v", err)
		}
	})
}

func TestRunStreamSetupErrors(t *testing.T) {
	t.Run("empty command fails", func(t *testing.T) {
		err := RunStream(context.Background(), nil, Options{}, nil, nil)
		var commandErr *Error
		if !errors.As(err, &commandErr) || commandErr.ExitCode != 1 {
			t.Fatalf("err = %v, want *Error with status 1", err)
		}
	})

	t.Run("canceled context does not start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := RunStream(ctx, []string{"touch", filepath.Join(t.TempDir(), "started")}, Options{}, nil, nil)
		var commandErr *Error
		if !errors.As(err, &commandErr) ||
			commandErr.ExitCode != 1 ||
			commandErr.Stderr != context.Canceled.Error() {
			t.Fatalf("err = %v, want canceled status 1", err)
		}
	})

	t.Run("forwards stdin", func(t *testing.T) {
		stdout := newNotifyingWriter()
		stderr := newNotifyingWriter()
		err := RunStream(
			context.Background(),
			helperCommand(t),
			Options{Stdin: []byte("hello"), Env: helperEnv("echo", "PROC_HELPER_VALUE=value")},
			stdout,
			stderr,
		)
		if err != nil {
			t.Fatalf("RunStream: %v", err)
		}
		if !strings.Contains(stdout.String(), "stdin=hello\n") {
			t.Fatalf("stdout = %q, want stdin echo", stdout.String())
		}
	})

	t.Run("start failure reports diagnostic and status", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing-command")
		err := RunStream(context.Background(), []string{missing}, Options{}, nil, nil)
		var commandErr *Error
		if !errors.As(err, &commandErr) {
			t.Fatalf("err = %v (%T), want *Error", err, err)
		}
		if commandErr.ExitCode != 2 || !strings.Contains(commandErr.Stderr, "missing-command") {
			t.Fatalf("Error = %+v, want start failure status 2", commandErr)
		}
	})

	t.Run("stdin file failure returns setup error", func(t *testing.T) {
		previous := createTempFile
		t.Cleanup(func() { createTempFile = previous })
		createTempFile = func(string, string) (*os.File, error) {
			return nil, errors.New("stdin temp failed")
		}
		err := RunStream(
			context.Background(),
			[]string{"/bin/true"},
			Options{Stdin: []byte("x")},
			nil,
			nil,
		)
		var commandErr *Error
		if !errors.As(err, &commandErr) || commandErr.ExitCode != 1 {
			t.Fatalf("err = %v, want setup error status 1", err)
		}
	})

	t.Run("stdout pipe failure returns setup error", func(t *testing.T) {
		previous := createPipe
		t.Cleanup(func() { createPipe = previous })
		createPipe = func() (*os.File, *os.File, error) {
			return nil, nil, errors.New("pipe failed")
		}
		err := RunStream(context.Background(), []string{"/bin/true"}, Options{}, nil, nil)
		var commandErr *Error
		if !errors.As(err, &commandErr) || commandErr.ExitCode != 2 {
			t.Fatalf("err = %v, want setup error status 2", err)
		}
	})

	t.Run("stderr pipe failure closes the first pipe", func(t *testing.T) {
		previous := createPipe
		t.Cleanup(func() { createPipe = previous })
		calls := 0
		createPipe = func() (*os.File, *os.File, error) {
			calls++
			if calls == 2 {
				return nil, nil, errors.New("stderr pipe failed")
			}
			return previous()
		}
		err := RunStream(context.Background(), []string{"/bin/true"}, Options{}, nil, nil)
		var commandErr *Error
		if !errors.As(err, &commandErr) || commandErr.ExitCode != 2 {
			t.Fatalf("err = %v, want setup error status 2", err)
		}
	})

	t.Run("cancellation during setup cleans pipes", func(t *testing.T) {
		previous := createPipe
		t.Cleanup(func() { createPipe = previous })
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		createPipe = func() (*os.File, *os.File, error) {
			reader, writer, err := previous()
			cancel()
			return reader, writer, err
		}
		err := RunStream(ctx, []string{"/bin/true"}, Options{Stdin: []byte("x")}, nil, nil)
		var commandErr *Error
		if !errors.As(err, &commandErr) || commandErr.ExitCode != 1 {
			t.Fatalf("err = %v, want canceled status 1", err)
		}
	})
}

func TestWaitCopiesClosesReadersOnTimeout(t *testing.T) {
	previous := streamDrainTimeout
	streamDrainTimeout = 10 * time.Millisecond
	t.Cleanup(func() { streamDrainTimeout = previous })
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer writer.Close()
	var process streamingProcess
	process.readers = []*os.File{reader}
	process.copies.Add(1)
	go copyStream(&process.copies, io.Discard, reader, &sync.Mutex{})
	process.waitCopies()
	if _, err := reader.Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("reader read after timeout = %v, want closed", err)
	}
	process.cleanup()
}

func TestRunCanceledContextDoesNotStart(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	output, err := Run(ctx, []string{"touch", marker}, Options{})
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Start marker stat = %v, want not exist", statErr)
	}
	var commandErr *Error
	if !errors.As(err, &commandErr) {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}
	if commandErr.ExitCode != 1 || commandErr.Stderr != context.Canceled.Error() {
		t.Fatalf("Error = %+v, want status 1 and context canceled stderr", commandErr)
	}
	if output != (Output{}) {
		t.Fatalf("Output = %+v, want zero output", output)
	}
}

func TestRunCanceledDuringProcessFileSetupDoesNotStart(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	previous := createTempFile
	t.Cleanup(func() { createTempFile = previous })
	calls := 0
	var paths []string
	createTempFile = func(dir, pattern string) (*os.File, error) {
		calls++
		if calls == 2 {
			cancel()
		}
		file, err := os.CreateTemp(dir, pattern)
		if err != nil {
			return nil, err
		}
		paths = append(paths, file.Name())
		return file, nil
	}
	output, err := Run(ctx, []string{"touch", marker}, Options{})
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Start marker stat = %v, want not exist", statErr)
	}
	var commandErr *Error
	if !errors.As(err, &commandErr) {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}
	if commandErr.ExitCode != 1 || commandErr.Stderr != context.Canceled.Error() {
		t.Fatalf("Error = %+v, want status 1 and context canceled stderr", commandErr)
	}
	if output != (Output{}) {
		t.Fatalf("Output = %+v, want zero output", output)
	}
	if len(paths) != 2 {
		t.Fatalf("created %d temp files, want 2", len(paths))
	}
	assertTempPathsRemoved(t, paths)
}

func TestWaitForGroupGone(t *testing.T) {
	t.Run("times out against the injected clock", func(t *testing.T) {
		clock := newFakeClock()
		stubProcClock(t, clock)
		pgid := syscall.Getpgrp()
		if gone := waitForGroupGone(pgid, 25*time.Millisecond, nil); gone {
			t.Fatal("waitForGroupGone reported the live test process group gone")
		}
		sleeps := clock.sleepsSnapshot()
		if len(sleeps) == 0 || sleeps[0] != 10*time.Millisecond {
			t.Fatalf("first sleep = %v, want 10ms poll interval", sleeps)
		}
		var total time.Duration
		for _, delay := range sleeps {
			if delay > 10*time.Millisecond {
				t.Fatalf("sleep %s exceeds the poll interval", delay)
			}
			total += delay
		}
		if total != 25*time.Millisecond {
			t.Fatalf("slept %s, want the full 25ms timeout", total)
		}
	})

	t.Run("sleeps the final nanosecond before timeout", func(t *testing.T) {
		clock := newFakeClock()
		stubProcClock(t, clock)
		pgid := syscall.Getpgrp()
		if gone := waitForGroupGone(pgid, time.Nanosecond, nil); gone {
			t.Fatal("waitForGroupGone reported the live test process group gone")
		}
		sleeps := clock.sleepsSnapshot()
		if len(sleeps) != 1 || sleeps[0] != time.Nanosecond {
			t.Fatalf("sleeps = %v, want one 1ns sleep", sleeps)
		}
	})

	t.Run("returns immediately for a vanished group", func(t *testing.T) {
		clock := newFakeClock()
		stubProcClock(t, clock)
		if !waitForGroupGone(1<<30, time.Second, nil) {
			t.Fatal("waitForGroupGone returned false for a vanished group")
		}
		if sleeps := clock.sleepsSnapshot(); len(sleeps) != 0 {
			t.Fatalf("slept %v for a vanished group", sleeps)
		}
	})
}

func TestGroupAlive(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		verify func(int) bool
		want   bool
	}{
		{name: "alive", err: nil, want: true},
		{name: "eperm", err: syscall.EPERM, want: true},
		{name: "esrch", err: syscall.ESRCH, want: false},
		{name: "other", err: errors.New("boom"), want: false},
		{name: "reused leader", err: nil, verify: func(int) bool { return false }, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubKill(t, func(int, syscall.Signal) error { return tc.err })
			if got := groupAlive(4242, tc.verify); got != tc.want {
				t.Fatalf("groupAlive = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestTerminateGroup(t *testing.T) {
	type killCall struct {
		pid    int
		signal syscall.Signal
	}

	t.Run("gone group returns without signals", func(t *testing.T) {
		clock := newFakeClock()
		stubProcClock(t, clock)
		var calls []killCall
		stubKill(t, func(pid int, signal syscall.Signal) error {
			calls = append(calls, killCall{pid: pid, signal: signal})
			return syscall.ESRCH
		})
		terminateGroup(4242, 25*time.Millisecond, nil)
		if len(calls) != 1 || calls[0].signal != 0 {
			t.Fatalf("kill calls = %+v, want a single existence probe", calls)
		}
	})

	t.Run("group gone after TERM returns before SIGKILL", func(t *testing.T) {
		clock := newFakeClock()
		stubProcClock(t, clock)
		alive := true
		var calls []killCall
		stubKill(t, func(pid int, signal syscall.Signal) error {
			calls = append(calls, killCall{pid: pid, signal: signal})
			if signal == 0 && !alive {
				return syscall.ESRCH
			}
			if signal == syscall.SIGTERM {
				alive = false
			}
			return nil
		})
		terminateGroup(4242, 25*time.Millisecond, nil)
		for _, call := range calls {
			if call.signal == syscall.SIGKILL {
				t.Fatalf("kill calls = %+v, want no SIGKILL after graceful exit", calls)
			}
		}
	})

	t.Run("term-ignoring group receives group SIGKILL", func(t *testing.T) {
		clock := newFakeClock()
		stubProcClock(t, clock)
		alive := true
		var calls []killCall
		stubKill(t, func(pid int, signal syscall.Signal) error {
			calls = append(calls, killCall{pid: pid, signal: signal})
			if signal == 0 && !alive {
				return syscall.ESRCH
			}
			if signal == syscall.SIGKILL {
				alive = false
			}
			return nil
		})
		terminateGroup(4242, 25*time.Millisecond, nil)
		found := false
		for _, call := range calls {
			if call.signal == syscall.SIGKILL {
				found = true
				if call.pid != -4242 {
					t.Fatalf("SIGKILL pid = %d, want group -4242", call.pid)
				}
			}
		}
		if !found {
			t.Fatalf("kill calls = %+v, want a SIGKILL", calls)
		}
	})
}

func TestFinishGroupPreservesCancellationGrace(t *testing.T) {
	type killCall struct {
		pid    int
		signal syscall.Signal
	}

	t.Run("waits remaining grace without a second SIGTERM", func(t *testing.T) {
		clock := newFakeClock()
		stubProcClock(t, clock)
		alive := true
		var calls []killCall
		stubKill(t, func(pid int, signal syscall.Signal) error {
			calls = append(calls, killCall{pid: pid, signal: signal})
			if signal == 0 && !alive {
				return syscall.ESRCH
			}
			if signal == syscall.SIGKILL {
				alive = false
			}
			return nil
		})
		deadline := clock.Now().Add(50 * time.Millisecond)
		finishGroup(
			4242,
			100*time.Millisecond,
			groupTermination{termSent: true, deadline: deadline},
			nil,
		)
		var slept time.Duration
		for _, delay := range clock.sleepsSnapshot() {
			slept += delay
		}
		if slept != 50*time.Millisecond {
			t.Fatalf("slept %s, want the remaining 50ms grace", slept)
		}
		var signals []syscall.Signal
		for _, call := range calls {
			signals = append(signals, call.signal)
			if call.signal == syscall.SIGTERM {
				t.Fatalf("kill calls = %+v, want no second SIGTERM", calls)
			}
		}
		if len(signals) < 2 || signals[len(signals)-2] != syscall.SIGKILL {
			t.Fatalf("kill calls = %+v, want SIGKILL after the remaining grace", calls)
		}
	})

	t.Run("already gone group sends no signal", func(t *testing.T) {
		clock := newFakeClock()
		stubProcClock(t, clock)
		var calls []killCall
		stubKill(t, func(pid int, signal syscall.Signal) error {
			calls = append(calls, killCall{pid: pid, signal: signal})
			return syscall.ESRCH
		})
		finishGroup(
			4242,
			time.Second,
			groupTermination{termSent: true, deadline: clock.Now().Add(time.Second)},
			nil,
		)
		if len(calls) != 1 || calls[0].signal != 0 {
			t.Fatalf("kill calls = %+v, want only an existence probe", calls)
		}
	})

	t.Run("group gone during remaining grace sends no SIGKILL", func(t *testing.T) {
		clock := newFakeClock()
		stubProcClock(t, clock)
		start := clock.Now()
		var calls []killCall
		stubKill(t, func(pid int, signal syscall.Signal) error {
			calls = append(calls, killCall{pid: pid, signal: signal})
			if signal == 0 && clock.Now().After(start) {
				return syscall.ESRCH
			}
			return nil
		})
		finishGroup(
			4242,
			time.Second,
			groupTermination{termSent: true, deadline: start.Add(50 * time.Millisecond)},
			nil,
		)
		for _, call := range calls {
			if call.signal != 0 {
				t.Fatalf("kill calls = %+v, want no signal after the group vanished", calls)
			}
		}
	})

	t.Run("already killed group is waited out without another signal", func(t *testing.T) {
		clock := newFakeClock()
		stubProcClock(t, clock)
		start := clock.Now()
		var calls []killCall
		stubKill(t, func(pid int, signal syscall.Signal) error {
			calls = append(calls, killCall{pid: pid, signal: signal})
			if signal == 0 && clock.Now().After(start) {
				return syscall.ESRCH
			}
			return nil
		})
		finishGroup(
			4242,
			time.Second,
			groupTermination{
				termSent: true,
				deadline: start,
				killSent: true,
			},
			nil,
		)
		if sleeps := clock.sleepsSnapshot(); len(sleeps) != 1 || sleeps[0] != 10*time.Millisecond {
			t.Fatalf("sleeps = %v, want one 10ms poll", sleeps)
		}
		for _, call := range calls {
			if call.signal != 0 {
				t.Fatalf("kill calls = %+v, want only existence probes", calls)
			}
		}
	})
}

func TestParseProcStatStartTime(t *testing.T) {
	for _, tc := range []struct {
		name   string
		line   string
		token  string
		wanted bool
	}{
		{
			name:   "valid stat",
			line:   "1234 (comm with ) paren) S 1 1234 1234 0 -1 4194304 0 0 0 0 0 0 0 0 20 0 1 0 98765 0",
			token:  "98765",
			wanted: true,
		},
		{name: "missing closing paren", line: "1234 comm S 1", wanted: false},
		{name: "too few fields", line: "1234 (comm) S 1 2", wanted: false},
		{
			name:   "non-numeric parent",
			line:   "1234 (comm) S nope 1234 1234 0 -1 4194304 0 0 0 0 0 0 0 0 20 0 1 0 98765 0",
			wanted: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, ok := parseProcStatStartTime([]byte(tc.line))
			if ok != tc.wanted || token != tc.token {
				t.Fatalf("parseProcStatStartTime = (%q, %t), want (%q, %t)", token, ok, tc.token, tc.wanted)
			}
		})
	}
}

func TestDescendantProcesses(t *testing.T) {
	previous := loadProcessChildren
	loadProcessChildren = func() map[int][]processIdentity {
		return map[int][]processIdentity{
			1: {{pid: 2, token: "a"}, {pid: 3, token: "b"}},
			2: {{pid: 4, token: "c"}, {pid: 1, token: "root"}},
		}
	}
	t.Cleanup(func() { loadProcessChildren = previous })
	got := descendantProcesses(1)
	want := []processIdentity{{pid: 2, token: "a"}, {pid: 3, token: "b"}, {pid: 4, token: "c"}}
	if !slices.Equal(got, want) {
		t.Fatalf("descendantProcesses = %v, want %v", got, want)
	}
}

func TestMergeProcesses(t *testing.T) {
	tracked := []processIdentity{{pid: 1, token: "a"}, {pid: 2, token: "b"}}
	merged := mergeProcesses(tracked, []processIdentity{{pid: 2, token: "b"}, {pid: 3, token: "c"}})
	want := []processIdentity{{pid: 1, token: "a"}, {pid: 2, token: "b"}, {pid: 3, token: "c"}}
	if !slices.Equal(merged, want) {
		t.Fatalf("mergeProcesses = %v, want %v", merged, want)
	}
}

func TestFinishProcesses(t *testing.T) {
	clock := newFakeClock()
	stubProcClock(t, clock)
	start := clock.Now()
	token, ok := processToken(os.Getpid())
	if !ok {
		t.Fatal("processToken current process unavailable")
	}
	type killCall struct {
		pid    int
		signal syscall.Signal
	}
	var calls []killCall
	stubKill(t, func(pid int, signal syscall.Signal) error {
		calls = append(calls, killCall{pid: pid, signal: signal})
		return nil
	})
	finishProcesses([]processIdentity{{pid: os.Getpid(), token: token}}, start, time.Second)
	if len(calls) != 1 || calls[0].pid != os.Getpid() || calls[0].signal != syscall.SIGKILL {
		t.Fatalf("kill calls = %+v, want one SIGKILL to the live process", calls)
	}
	if sleeps := clock.sleepsSnapshot(); len(sleeps) == 0 {
		t.Fatal("finishProcesses did not wait for the killed process to exit")
	}
}

func TestProcessToken(t *testing.T) {
	if token, ok := processToken(os.Getpid()); !ok || token == "" {
		t.Fatalf("processToken current = (%q, %t), want a start time", token, ok)
	}
	if token, ok := processToken(1 << 30); ok || token != "" {
		t.Fatalf("processToken missing = (%q, %t), want absent", token, ok)
	}
}

func TestPinProcess(t *testing.T) {
	current, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatalf("FindProcess current: %v", err)
	}
	verify, release := pinProcess(current)
	if !verify(os.Getpid()) {
		t.Fatal("pinProcess rejected the live process")
	}
	defer release()

	missingPID := 1 << 30
	missing, err := os.FindProcess(missingPID)
	if err != nil {
		t.Fatalf("FindProcess missing: %v", err)
	}
	verifyMissing, releaseMissing := pinProcess(missing)
	defer releaseMissing()
	if !verifyMissing(missingPID) {
		t.Fatal("pinProcess rejected a vanished process")
	}
	if !verify(missingPID) {
		t.Fatal("recorded process identity rejected a missing pid")
	}
}

func TestRunCleansUpProcessGroup(t *testing.T) {
	t.Run("normal exit kills remaining group members through SIGTERM", func(t *testing.T) {
		done := filepath.Join(t.TempDir(), "done")
		argv := helperCommand(t)
		_, err := Run(context.Background(), argv, Options{
			Env: helperEnv("spawn", "PROC_HELPER_DONE="+done),
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		data, err := os.ReadFile(done)
		if err != nil {
			t.Fatalf("descendant did not receive SIGTERM: %v", err)
		}
		if string(data) != "term" {
			t.Fatalf("descendant marker = %q, want term", data)
		}
	})

	t.Run("cancel terminates a term-ignoring process group after grace", func(t *testing.T) {
		clock := newFakeClock()
		stubProcClock(t, clock)
		fifo := filepath.Join(t.TempDir(), "ready.fifo")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatalf("Mkfifo: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		type result struct {
			output Output
			err    error
		}
		results := make(chan result, 1)
		argv := helperCommand(t)
		const grace = 37 * time.Millisecond
		go func() {
			output, err := Run(ctx, argv, Options{
				Env:   helperEnv("ignore-term", "PROC_HELPER_READY_FIFO="+fifo),
				Grace: grace,
			})
			results <- result{output: output, err: err}
		}()
		pid := readReadyFIFO(t, fifo)
		cancel()
		select {
		case gotGrace := <-clock.afterRequested:
			if gotGrace != grace {
				t.Fatalf("grace wait = %s, want %s", gotGrace, grace)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not wait for the grace period")
		}
		select {
		case got := <-results:
			t.Fatalf("Run returned before the grace timer fired: %+v", got)
		default:
		}
		clock.afterRelease <- time.Unix(1, 0)
		select {
		case got := <-results:
			var commandErr *Error
			if !errors.As(got.err, &commandErr) {
				t.Fatalf("err = %v (%T), want *Error", got.err, got.err)
			}
			if commandErr.ExitCode != 1 {
				t.Fatalf("ExitCode = %d, want 1", commandErr.ExitCode)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not return after the grace period expired")
		}
		//testenv:allow probes whether the canceled helper still exists
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("term-ignoring child %d still exists after cancellation: %v", pid, err)
		}
	})
}

func TestRunProcessGroupPlacement(t *testing.T) {
	parentGroup := syscall.Getpgrp()
	runPGID := func(t *testing.T, interactive bool) int {
		t.Helper()
		output, err := Run(context.Background(), helperCommand(t), Options{
			Env:         helperEnv("pgid"),
			Interactive: interactive,
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		pgid, parseErr := strconv.Atoi(strings.TrimSpace(output.Stdout))
		if parseErr != nil {
			t.Fatalf("parse helper pgid %q: %v", output.Stdout, parseErr)
		}
		return pgid
	}

	if got := runPGID(t, true); got != parentGroup {
		t.Fatalf("interactive child pgid = %d, want caller group %d", got, parentGroup)
	}
	if got := runPGID(t, false); got == parentGroup {
		t.Fatalf("non-interactive child pgid = %d, want a separate group", got)
	}
}

func TestRunInteractiveSkipsGroupCleanupOnNormalExit(t *testing.T) {
	stubKill(t, func(pid int, signal syscall.Signal) error {
		t.Errorf("unexpected signal %d to pid %d", signal, pid)
		return nil
	})
	if _, err := Run(
		context.Background(), []string{"/bin/true"}, Options{Interactive: true},
	); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestRunInteractiveCancelTerminatesAndReapsChild(t *testing.T) {
	type result struct {
		output Output
		err    error
	}
	t.Run("child exits on SIGTERM", func(t *testing.T) {
		fifo := filepath.Join(t.TempDir(), "ready.fifo")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatalf("Mkfifo: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		results := make(chan result, 1)
		go func() {
			output, err := Run(ctx, helperCommand(t), Options{
				Env:         helperEnv("term-exit", "PROC_HELPER_READY_FIFO="+fifo),
				Grace:       time.Second,
				Interactive: true,
			})
			results <- result{output: output, err: err}
		}()
		pid := readReadyFIFO(t, fifo)
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) }) //testenv:allow cleans up the real test child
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
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not return after the child exited on SIGTERM")
		}
		//testenv:allow probes whether the canceled helper still exists
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("canceled child %d still exists: %v", pid, err)
		}
	})

	t.Run("child ignoring SIGTERM is killed after grace", func(t *testing.T) {
		clock := newFakeClock()
		stubProcClock(t, clock)
		fifo := filepath.Join(t.TempDir(), "ready.fifo")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatalf("Mkfifo: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		results := make(chan result, 1)
		const grace = 37 * time.Millisecond
		go func() {
			output, err := Run(ctx, helperCommand(t), Options{
				Env:         helperEnv("ignore-term", "PROC_HELPER_READY_FIFO="+fifo),
				Grace:       grace,
				Interactive: true,
			})
			results <- result{output: output, err: err}
		}()
		pid := readReadyFIFO(t, fifo)
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) }) //testenv:allow cleans up the real test child
		cancel()
		select {
		case gotGrace := <-clock.afterRequested:
			if gotGrace != grace {
				t.Fatalf("grace wait = %s, want %s", gotGrace, grace)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not wait for the grace period")
		}
		clock.afterRelease <- time.Unix(1, 0)
		select {
		case got := <-results:
			var commandErr *Error
			if !errors.As(got.err, &commandErr) {
				t.Fatalf("err = %v (%T), want *Error", got.err, got.err)
			}
			if commandErr.ExitCode != 1 {
				t.Fatalf("ExitCode = %d, want 1", commandErr.ExitCode)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not return after the grace period expired")
		}
		//testenv:allow probes whether the canceled helper still exists
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("term-ignoring child %d still exists: %v", pid, err)
		}
	})
}

func TestRunInteractiveCancelTerminatesDescendants(t *testing.T) {
	done := filepath.Join(t.TempDir(), "done")
	childPIDPath := filepath.Join(t.TempDir(), "child.pid")
	fifo := filepath.Join(t.TempDir(), "ready.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		output Output
		err    error
	}
	results := make(chan result, 1)
	go func() {
		output, err := Run(ctx, helperCommand(t), Options{
			Env: helperEnv(
				"spawn-wait-term",
				"PROC_HELPER_DONE="+done,
				"PROC_HELPER_CHILD_PID="+childPIDPath,
				"PROC_HELPER_READY_FIFO="+fifo,
			),
			Grace:       time.Second,
			Interactive: true,
		})
		results <- result{output: output, err: err}
	}()
	pid := readReadyFIFO(t, fifo)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) }) //testenv:allow cleans up the real test child
	childPIDBytes, err := os.ReadFile(childPIDPath)
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	childPID, err := strconv.Atoi(string(childPIDBytes))
	if err != nil {
		t.Fatalf("parse child pid %q: %v", childPIDBytes, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(childPID, syscall.SIGKILL) }) //testenv:allow cleans up the real test descendant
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
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}
	data, err := os.ReadFile(done)
	if err != nil {
		t.Fatalf("descendant did not receive SIGTERM: %v", err)
	}
	if string(data) != "term" {
		t.Fatalf("descendant marker = %q, want term", data)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		//testenv:allow probes whether the canceled helper descendant still exists
		err := syscall.Kill(childPID, 0)
		if errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("descendant %d still exists after cancellation: %v", childPID, err)
		}
		time.Sleep(10 * time.Millisecond) //testenv:allow polls until the canceled helper descendant is reaped
	}
}

func TestRealClockTimerAndEarlyTermination(t *testing.T) {
	if now := (realClock{}).Now(); now.IsZero() {
		t.Fatal("realClock.Now returned the zero time")
	}

	started := time.Now()
	(realClock{}).Sleep(20 * time.Millisecond)
	if elapsed := time.Since(started); elapsed < 10*time.Millisecond {
		t.Fatalf("realClock.Sleep returned after %s, want at least 10ms", elapsed)
	}

	timer, stop := (realClock{}).NewTimer(time.Millisecond)
	<-timer
	stop()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(ctx, []string{"true"}, Options{}); err == nil {
		t.Fatal("Run accepted a canceled context")
	}

	rtClock := newFakeClock()
	stubProcClock(t, rtClock)
	fifo := filepath.Join(t.TempDir(), "ready.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	cancelCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	type result struct {
		output Output
		err    error
	}
	results := make(chan result, 1)
	argv := helperCommand(t)
	go func() {
		output, err := Run(cancelCtx, argv, Options{
			Env:   helperEnv("term-exit", "PROC_HELPER_READY_FIFO="+fifo),
			Grace: time.Second,
		})
		results <- result{output: output, err: err}
	}()
	_ = readReadyFIFO(t, fifo)
	cancelRun()
	select {
	case got := <-results:
		var commandErr *Error
		if !errors.As(got.err, &commandErr) {
			t.Fatalf("err = %v (%T), want *Error", got.err, got.err)
		}
		if commandErr.ExitCode != 1 {
			t.Fatalf("ExitCode = %d, want 1", commandErr.ExitCode)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the child exited on SIGTERM")
	}
	if got := rtClock.stopsSnapshot(); got != 1 {
		t.Fatalf("grace timer stops = %d, want 1", got)
	}
}

func TestRunGraceBoundary(t *testing.T) {
	for _, tc := range []struct {
		name      string
		grace     time.Duration
		wantGrace time.Duration
	}{
		{name: "zero uses default", grace: 0, wantGrace: defaultGrace},
		{name: "one nanosecond is preserved", grace: time.Nanosecond, wantGrace: time.Nanosecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := newFakeClock()
			stubProcClock(t, clock)
			fifo := filepath.Join(t.TempDir(), "ready.fifo")
			if err := syscall.Mkfifo(fifo, 0o600); err != nil {
				t.Fatalf("Mkfifo: %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			type result struct {
				output Output
				err    error
			}
			results := make(chan result, 1)
			go func() {
				output, err := Run(ctx, helperCommand(t), Options{
					Env:   helperEnv("ignore-term", "PROC_HELPER_READY_FIFO="+fifo),
					Grace: tc.grace,
				})
				results <- result{output: output, err: err}
			}()
			pid := readReadyFIFO(t, fifo)
			cancel()
			select {
			case gotGrace := <-clock.afterRequested:
				if gotGrace != tc.wantGrace {
					t.Fatalf("grace wait = %s, want %s", gotGrace, tc.wantGrace)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Run did not wait for the grace period")
			}
			clock.afterRelease <- time.Unix(1, 0)
			select {
			case got := <-results:
				var commandErr *Error
				if !errors.As(got.err, &commandErr) || commandErr.ExitCode != 1 {
					t.Fatalf("err = %v, want *Error with status 1", got.err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Run did not return after the grace period")
			}
			killErr := syscall.Kill(pid, 0) //testenv:allow probes the real test child exited
			if !errors.Is(killErr, syscall.ESRCH) {
				t.Fatalf("term-ignoring child %d still exists: %v", pid, killErr)
			}
		})
	}
}

func TestRunPreservesExitCodeAfterTerm(t *testing.T) {
	rtClock := newFakeClock()
	stubProcClock(t, rtClock)
	fifo := filepath.Join(t.TempDir(), "ready.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		output Output
		err    error
	}
	results := make(chan result, 1)
	go func() {
		output, err := Run(ctx, helperCommand(t), Options{
			Env:   helperEnv("term-exit-42", "PROC_HELPER_READY_FIFO="+fifo),
			Grace: time.Second,
		})
		results <- result{output: output, err: err}
	}()
	pid := readReadyFIFO(t, fifo)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) }) //testenv:allow cleans up the real test child
	cancel()
	select {
	case got := <-results:
		var commandErr *Error
		if !errors.As(got.err, &commandErr) {
			t.Fatalf("err = %v (%T), want *Error", got.err, got.err)
		}
		if commandErr.ExitCode != 42 {
			t.Fatalf("ExitCode = %d, want 42", commandErr.ExitCode)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the child exited on SIGTERM")
	}
	if got := rtClock.stopsSnapshot(); got != 1 {
		t.Fatalf("grace timer stops = %d, want 1", got)
	}
}

func TestRunPreservesExitCodeAfterTimeoutKill(t *testing.T) {
	clock := newFakeClock()
	stubProcClock(t, clock)
	fifo := filepath.Join(t.TempDir(), "ready.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	type killCall struct {
		pid    int
		signal syscall.Signal
	}
	var calls []killCall
	droppedTerm := false
	stubKill(t, func(pid int, signal syscall.Signal) error {
		calls = append(calls, killCall{pid: pid, signal: signal})
		if signal == syscall.SIGTERM && !droppedTerm {
			droppedTerm = true
			return nil
		}
		if signal == syscall.SIGKILL {
			return syscall.Kill(pid, syscall.SIGTERM) //testenv:allow forwards signals to the real test child
		}
		return syscall.Kill(pid, signal) //testenv:allow forwards signals to the real test child
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		output Output
		err    error
	}
	results := make(chan result, 1)
	go func() {
		output, err := Run(ctx, helperCommand(t), Options{
			Env:   helperEnv("term-exit-42", "PROC_HELPER_READY_FIFO="+fifo),
			Grace: time.Second,
		})
		results <- result{output: output, err: err}
	}()
	pid := readReadyFIFO(t, fifo)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) }) //testenv:allow cleans up the real test child
	cancel()
	select {
	case gotGrace := <-clock.afterRequested:
		if gotGrace != time.Second {
			t.Fatalf("grace wait = %s, want 1s", gotGrace)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not wait for the grace period")
	}
	clock.afterRelease <- time.Unix(1, 0)
	select {
	case got := <-results:
		var commandErr *Error
		if !errors.As(got.err, &commandErr) {
			t.Fatalf("err = %v (%T), want *Error", got.err, got.err)
		}
		if commandErr.ExitCode != 42 {
			t.Fatalf("ExitCode = %d, want 42", commandErr.ExitCode)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the timeout branch")
	}
	foundTerm := false
	foundKill := false
	for _, call := range calls {
		if call.signal == syscall.SIGTERM {
			foundTerm = true
			if call.pid != -pid {
				t.Fatalf("SIGTERM pid = %d, want group -%d", call.pid, pid)
			}
		}
		if call.signal == syscall.SIGKILL {
			foundKill = true
			if call.pid != -pid {
				t.Fatalf("SIGKILL pid = %d, want group -%d", call.pid, pid)
			}
		}
	}
	if !foundTerm || !foundKill {
		t.Fatalf("kill calls = %+v, want SIGTERM and SIGKILL calls", calls)
	}
}

func TestRunTimeoutBranchReportsCanceledCleanExit(t *testing.T) {
	clock := newFakeClock()
	stubProcClock(t, clock)
	fifo := filepath.Join(t.TempDir(), "ready.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	stubKill(t, func(pid int, signal syscall.Signal) error {
		if signal == syscall.SIGKILL {
			return nil
		}
		return syscall.Kill(pid, signal) //testenv:allow forwards SIGTERM to the real test child
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		output Output
		err    error
	}
	results := make(chan result, 1)
	go func() {
		output, err := Run(ctx, helperCommand(t), Options{
			Env:   helperEnv("term-exit-zero-delayed", "PROC_HELPER_READY_FIFO="+fifo),
			Grace: time.Second,
		})
		results <- result{output: output, err: err}
	}()
	pid := readReadyFIFO(t, fifo)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) }) //testenv:allow cleans up the real test child
	cancel()
	select {
	case gotGrace := <-clock.afterRequested:
		if gotGrace != time.Second {
			t.Fatalf("grace wait = %s, want 1s", gotGrace)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not wait for the grace period")
	}
	clock.afterRelease <- time.Unix(1, 0)
	select {
	case got := <-results:
		var commandErr *Error
		if !errors.As(got.err, &commandErr) {
			t.Fatalf("err = %v, want *Error even when the child exits zero after cancellation", got.err)
		}
		if commandErr.ExitCode != 1 {
			t.Fatalf("ExitCode = %d, want 1", commandErr.ExitCode)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the timeout branch")
	}
}

func TestRunLargeStdinDoesNotDelayProcessGroupCleanup(t *testing.T) {
	started := time.Now()
	_, err := Run(context.Background(), helperCommand(t), Options{
		Env:   helperEnv("spawn-stdin-holder"),
		Stdin: bytes.Repeat([]byte("x"), 1<<20),
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("Run took %s, want prompt return despite the stdin-holding descendant", elapsed)
	}
}

func TestRunPropagatesCaptureReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name            string
		helper          string
		brokenCall      int
		wantStdout      string
		wantStderr      string
		wantErrorPrefix string
	}{
		{
			name:            "stderr read failure preserves stdout",
			helper:          "fail",
			brokenCall:      2,
			wantStdout:      "partial\n",
			wantStderr:      "",
			wantErrorPrefix: "proc: could not read captured output: read ",
		},
		{
			name:            "stdout read failure preserves stderr without newline",
			helper:          "fail-no-newline",
			brokenCall:      1,
			wantStdout:      "",
			wantStderr:      "boom",
			wantErrorPrefix: "boom\nproc: could not read captured output: read ",
		},
		{
			name:            "stdout read failure preserves stderr with newline",
			helper:          "fail",
			brokenCall:      1,
			wantStdout:      "",
			wantStderr:      "boom\n",
			wantErrorPrefix: "boom\nproc: could not read captured output: read ",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := createTempFile
			t.Cleanup(func() { createTempFile = previous })
			calls := 0
			createTempFile = func(dir, pattern string) (*os.File, error) {
				calls++
				file, err := os.CreateTemp(dir, pattern)
				if err != nil {
					return nil, err
				}
				if calls != tc.brokenCall {
					return file, nil
				}
				name := file.Name()
				if err := file.Close(); err != nil {
					t.Fatalf("close temp file: %v", err)
				}
				writeOnly, err := os.OpenFile(name, os.O_WRONLY, 0)
				if err != nil {
					t.Fatalf("open write-only temp file: %v", err)
				}
				return writeOnly, nil
			}
			output, err := Run(context.Background(), helperCommand(t), Options{
				Env: helperEnv(tc.helper),
			})
			if output.Stdout != tc.wantStdout || output.Stderr != tc.wantStderr {
				t.Fatalf(
					"Output = %+v, want stdout %q stderr %q",
					output,
					tc.wantStdout,
					tc.wantStderr,
				)
			}
			var commandErr *Error
			if !errors.As(err, &commandErr) {
				t.Fatalf("err = %v (%T), want *Error", err, err)
			}
			if commandErr.ExitCode != 7 {
				t.Fatalf("ExitCode = %d, want 7", commandErr.ExitCode)
			}
			if !strings.HasPrefix(commandErr.Stderr, tc.wantErrorPrefix) {
				t.Fatalf("Error.Stderr = %q, want prefix %q", commandErr.Stderr, tc.wantErrorPrefix)
			}
		})
	}
}

func TestReadCapturedWrapsErrors(t *testing.T) {
	t.Run("seek failure wraps ESPIPE", func(t *testing.T) {
		readFile, writeFile, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		t.Cleanup(func() {
			_ = readFile.Close()
			_ = writeFile.Close()
		})
		if _, err := readCaptured(writeFile); !errors.Is(err, syscall.ESPIPE) {
			t.Fatalf("readCaptured on a pipe = %v, want ESPIPE", err)
		}
	})

	t.Run("read failure wraps EBADF", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "write-only")
		writeOnly, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatalf("open write-only file: %v", err)
		}
		t.Cleanup(func() { _ = writeOnly.Close() })
		if data, err := readCaptured(writeOnly); data != nil || !errors.Is(err, syscall.EBADF) {
			t.Fatalf("readCaptured on write-only file = (%q, %v), want nil data and EBADF", data, err)
		}
	})
}

func TestRunPropagatesCaptureSeekFailure(t *testing.T) {
	previous := createTempFile
	t.Cleanup(func() { createTempFile = previous })
	calls := 0
	createTempFile = func(dir, pattern string) (*os.File, error) {
		calls++
		if calls == 1 {
			readFile, writeFile, err := os.Pipe()
			if err != nil {
				t.Fatalf("os.Pipe: %v", err)
			}
			t.Cleanup(func() { _ = readFile.Close() })
			return writeFile, nil
		}
		return os.CreateTemp(dir, pattern)
	}
	_, err := Run(context.Background(), []string{"/bin/true"}, Options{})
	var commandErr *Error
	if !errors.As(err, &commandErr) {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}
	if commandErr.ExitCode != 1 || !strings.Contains(commandErr.Stderr, "seek") {
		t.Fatalf("Error = %+v, want status 1 with seek failure", commandErr)
	}
}

func TestRunStdinTempFailures(t *testing.T) {
	t.Run("create failure", func(t *testing.T) {
		previous := createTempFile
		t.Cleanup(func() { createTempFile = previous })
		createTempFile = func(string, string) (*os.File, error) {
			return nil, errors.New("no stdin temp")
		}
		_, err := Run(context.Background(), []string{"/bin/true"}, Options{Stdin: []byte("x")})
		var commandErr *Error
		if !errors.As(err, &commandErr) || commandErr.ExitCode != 1 ||
			!strings.Contains(commandErr.Stderr, "no stdin temp") {
			t.Fatalf("err = %v, want *Error with stdin temp failure", err)
		}
	})

	t.Run("write failure", func(t *testing.T) {
		previous := createTempFile
		t.Cleanup(func() { createTempFile = previous })
		createTempFile = func(dir, pattern string) (*os.File, error) {
			file, err := os.CreateTemp(dir, pattern)
			if err != nil {
				return nil, err
			}
			name := file.Name()
			if err := file.Close(); err != nil {
				t.Fatalf("close temp file: %v", err)
			}
			readOnly, err := os.OpenFile(name, os.O_RDONLY, 0)
			if err != nil {
				t.Fatalf("open read-only temp file: %v", err)
			}
			return readOnly, nil
		}
		_, err := Run(context.Background(), []string{"/bin/true"}, Options{Stdin: []byte("x")})
		var commandErr *Error
		if !errors.As(err, &commandErr) || commandErr.ExitCode != 1 || commandErr.Stderr == "" {
			t.Fatalf("err = %v, want *Error with stdin write failure", err)
		}
	})

	t.Run("seek failure", func(t *testing.T) {
		previous := createTempFile
		t.Cleanup(func() { createTempFile = previous })
		calls := 0
		createTempFile = func(dir, pattern string) (*os.File, error) {
			calls++
			if calls > 1 {
				return os.CreateTemp(dir, pattern)
			}
			readFile, writeFile, err := os.Pipe()
			if err != nil {
				t.Fatalf("os.Pipe: %v", err)
			}
			t.Cleanup(func() { _ = readFile.Close() })
			return writeFile, nil
		}
		_, err := Run(context.Background(), []string{"/bin/true"}, Options{Stdin: []byte("x")})
		var commandErr *Error
		if !errors.As(err, &commandErr) || commandErr.ExitCode != 1 || commandErr.Stderr == "" {
			t.Fatalf("err = %v, want *Error with stdin seek failure", err)
		}
	})
}

func TestCreateTempFailures(t *testing.T) {
	previous := createTempFile
	t.Cleanup(func() { createTempFile = previous })
	createTempFile = func(string, string) (*os.File, error) {
		return nil, errors.New("no temp files")
	}
	_, err := Run(context.Background(), []string{"true"}, Options{})
	var commandErr *Error
	if !errors.As(err, &commandErr) || commandErr.ExitCode != 1 ||
		!strings.Contains(commandErr.Stderr, "no temp files") {
		t.Fatalf("first temp failure err = %v, want *Error status 1 with no temp files", err)
	}

	calls := 0
	createTempFile = func(dir, pattern string) (*os.File, error) {
		calls++
		if calls == 2 {
			return nil, errors.New("second temp failed")
		}
		return os.CreateTemp(dir, pattern)
	}
	commandErr = nil
	_, err = Run(context.Background(), []string{"true"}, Options{})
	if !errors.As(err, &commandErr) || commandErr.ExitCode != 1 ||
		!strings.Contains(commandErr.Stderr, "second temp failed") {
		t.Fatalf("second temp failure err = %v, want *Error status 1 with second temp failed", err)
	}
}

func TestRunCleansTemporaryFiles(t *testing.T) {
	t.Run("success removes every temporary file", func(t *testing.T) {
		dir := t.TempDir()
		previous := createTempFile
		t.Cleanup(func() { createTempFile = previous })
		var paths []string
		createTempFile = func(_, pattern string) (*os.File, error) {
			file, err := os.CreateTemp(dir, pattern)
			if err == nil {
				paths = append(paths, file.Name())
			}
			return file, err
		}
		if _, err := Run(context.Background(), []string{"/bin/true"}, Options{Stdin: []byte("x")}); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if len(paths) != 3 {
			t.Fatalf("created %d temp files, want 3", len(paths))
		}
		assertTempPathsRemoved(t, paths)
	})

	t.Run("stdin write failure removes the created file", func(t *testing.T) {
		dir := t.TempDir()
		previous := createTempFile
		t.Cleanup(func() { createTempFile = previous })
		var paths []string
		createTempFile = func(_, pattern string) (*os.File, error) {
			file, err := os.CreateTemp(dir, pattern)
			if err != nil {
				return nil, err
			}
			paths = append(paths, file.Name())
			name := file.Name()
			if err := file.Close(); err != nil {
				t.Fatalf("close temp file: %v", err)
			}
			return os.OpenFile(name, os.O_RDONLY, 0)
		}
		if _, err := Run(context.Background(), []string{"/bin/true"}, Options{Stdin: []byte("x")}); err == nil {
			t.Fatal("Run succeeded, want stdin write failure")
		}
		if len(paths) != 1 {
			t.Fatalf("created %d temp files, want 1", len(paths))
		}
		assertTempPathsRemoved(t, paths)
	})

	t.Run("stdin seek failure closes the created file", func(t *testing.T) {
		previous := createTempFile
		t.Cleanup(func() { createTempFile = previous })
		readFile, writeFile, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		t.Cleanup(func() { _ = readFile.Close() })
		createTempFile = func(string, string) (*os.File, error) { return writeFile, nil }
		if _, err := Run(context.Background(), []string{"/bin/true"}, Options{Stdin: []byte("x")}); err == nil {
			t.Fatal("Run succeeded, want stdin seek failure")
		}
		if _, err := writeFile.WriteString("x"); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("write to stdin temp file after cleanup = %v, want closed", err)
		}
	})

	t.Run("stdout create failure removes the stdin file", func(t *testing.T) {
		dir := t.TempDir()
		previous := createTempFile
		t.Cleanup(func() { createTempFile = previous })
		var paths []string
		calls := 0
		createTempFile = func(_, pattern string) (*os.File, error) {
			calls++
			if calls == 2 {
				return nil, errors.New("stdout create failed")
			}
			file, err := os.CreateTemp(dir, pattern)
			if err == nil {
				paths = append(paths, file.Name())
			}
			return file, err
		}
		if _, err := Run(context.Background(), []string{"/bin/true"}, Options{Stdin: []byte("x")}); err == nil {
			t.Fatal("Run succeeded, want stdout create failure")
		}
		if len(paths) != 1 {
			t.Fatalf("created %d temp files, want 1", len(paths))
		}
		assertTempPathsRemoved(t, paths)
	})

	t.Run("stderr create failure removes both earlier files", func(t *testing.T) {
		dir := t.TempDir()
		previous := createTempFile
		t.Cleanup(func() { createTempFile = previous })
		var paths []string
		calls := 0
		createTempFile = func(_, pattern string) (*os.File, error) {
			calls++
			if calls == 3 {
				return nil, errors.New("stderr create failed")
			}
			file, err := os.CreateTemp(dir, pattern)
			if err == nil {
				paths = append(paths, file.Name())
			}
			return file, err
		}
		if _, err := Run(context.Background(), []string{"/bin/true"}, Options{Stdin: []byte("x")}); err == nil {
			t.Fatal("Run succeeded, want stderr create failure")
		}
		if len(paths) != 2 {
			t.Fatalf("created %d temp files, want 2", len(paths))
		}
		assertTempPathsRemoved(t, paths)
	})
}

func assertTempPathsRemoved(t *testing.T, paths []string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("temporary file %s still exists after cleanup: %v", path, err)
		}
	}
}

func TestRunKillsTermIgnoringDescendantAfterGrace(t *testing.T) {
	start := time.Now()
	if _, err := Run(
		context.Background(),
		[]string{"/bin/sh", "-c", "(trap '' TERM; sleep 30) &"},
		Options{Grace: 40 * time.Millisecond},
	); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Run took %s, want termination after grace", elapsed)
	}
}

func TestHelpers(t *testing.T) {
	signaled := &Error{Stderr: "boom", ExitCode: 128, Signaled: true}
	//testenv:allow the command produces a real *exec.ExitError with stderr for the helper tests
	command := exec.Command("/bin/sh", "-c", "printf 'raw stderr' >&2; exit 7")
	_, exitErr := command.Output()
	if _, ok := errors.AsType[*exec.ExitError](exitErr); !ok {
		t.Fatalf("command error = %v (%T), want *exec.ExitError", exitErr, exitErr)
	}
	//testenv:allow the command produces a real zero-exit ProcessState for the helper tests
	zeroCommand := exec.Command("/bin/true")
	if err := zeroCommand.Run(); err != nil {
		t.Fatalf("run true: %v", err)
	}
	zeroExitErr := &exec.ExitError{ProcessState: zeroCommand.ProcessState}

	tests := []struct {
		name         string
		err          error
		wantStderr   string
		wantExitCode int
		wantSignaled bool
	}{
		{
			name:         "signaled proc error",
			err:          signaled,
			wantStderr:   "boom",
			wantExitCode: 128,
			wantSignaled: true,
		},
		{
			name:         "wrapped signaled proc error",
			err:          fmt.Errorf("wrap: %w", signaled),
			wantStderr:   "boom",
			wantExitCode: 128,
			wantSignaled: true,
		},
		{
			name:         "proc error not signaled",
			err:          &Error{Stderr: "failed", ExitCode: 3},
			wantStderr:   "failed",
			wantExitCode: 3,
			wantSignaled: false,
		},
		{
			name:         "wrapped proc error",
			err:          fmt.Errorf("wrap: %w", &Error{Stderr: "inner", ExitCode: 4}),
			wantStderr:   "inner",
			wantExitCode: 4,
			wantSignaled: false,
		},
		{
			name:         "zero exit code clamps to one",
			err:          &Error{Stderr: "zero", ExitCode: 0},
			wantStderr:   "zero",
			wantExitCode: 1,
			wantSignaled: false,
		},
		{
			name:         "negative exit code clamps to one",
			err:          &Error{Stderr: "negative", ExitCode: -1},
			wantStderr:   "negative",
			wantExitCode: 1,
			wantSignaled: false,
		},
		{
			name:         "plain error",
			err:          errors.New("plain"),
			wantStderr:   "",
			wantExitCode: 1,
			wantSignaled: false,
		},
		{
			name:         "exec exit error",
			err:          exitErr,
			wantStderr:   "raw stderr",
			wantExitCode: 7,
			wantSignaled: false,
		},
		{
			name:         "zero exit exec exit error clamps to one",
			err:          zeroExitErr,
			wantStderr:   "",
			wantExitCode: 1,
			wantSignaled: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Stderr(tt.err); got != tt.wantStderr {
				t.Errorf("Stderr(%v) = %q, want %q", tt.err, got, tt.wantStderr)
			}
			if got := ExitStatus(tt.err); got != tt.wantExitCode {
				t.Errorf("ExitStatus(%v) = %d, want %d", tt.err, got, tt.wantExitCode)
			}
			if got := Signaled(tt.err); got != tt.wantSignaled {
				t.Errorf("Signaled(%v) = %t, want %t", tt.err, got, tt.wantSignaled)
			}
		})
	}

	if got := (&Error{ExitCode: 3}).Error(); got != "command exited with status 3" {
		t.Fatalf("Error() = %q, want command fallback", got)
	}
	if got := (&Error{Name: "git", ExitCode: 128}).Error(); got != "git exited with status 128" {
		t.Fatalf("Error() = %q, want git fallback", got)
	}
	if got := (&Error{Name: "gh", ExitCode: 4}).Error(); got != "gh exited with status 4" {
		t.Fatalf("Error() = %q, want gh fallback", got)
	}
}

func TestRunnerFuncAndDefault(t *testing.T) {
	type contextKey struct{}
	ctx := context.WithValue(context.Background(), contextKey{}, "marker")
	wantOutput := Output{Stdout: "out", Stderr: "err"}
	wantErr := errors.New("boom")
	argv := []string{"echo", "hi"}
	opts := Options{
		Dir:   "/dir",
		Env:   []string{"A=B"},
		Stdin: []byte("in"),
		Grace: time.Second,
	}
	var sameContext bool
	var gotArgv []string
	var gotOpts Options
	runner := RunnerFunc(func(passed context.Context, argv []string, opts Options) (Output, error) {
		sameContext = passed == ctx
		gotArgv, gotOpts = argv, opts
		return wantOutput, wantErr
	})

	output, err := runner.Run(ctx, argv, opts)
	if output != wantOutput || !errors.Is(err, wantErr) {
		t.Fatalf("RunnerFunc.Run = (%+v, %v), want (%+v, %v)", output, err, wantOutput, wantErr)
	}
	if !sameContext {
		t.Fatal("RunnerFunc did not forward the context")
	}
	if !slices.Equal(gotArgv, argv) {
		t.Fatalf("argv = %v, want %v", gotArgv, argv)
	}
	if gotOpts.Dir != opts.Dir || !slices.Equal(gotOpts.Env, opts.Env) ||
		string(gotOpts.Stdin) != string(opts.Stdin) || gotOpts.Grace != opts.Grace {
		t.Fatalf("options = %+v, want %+v", gotOpts, opts)
	}

	output, err = Default().Run(context.Background(), []string{"printf", "x"}, Options{})
	if err != nil {
		t.Fatalf("Default().Run: %v", err)
	}
	if output != (Output{Stdout: "x"}) {
		t.Fatalf("Default().Run output = %+v, want stdout x", output)
	}
}
