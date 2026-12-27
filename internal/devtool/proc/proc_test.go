package proc

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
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
	return c.afterRelease, func() {}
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
		//testenv:allow the helper kills itself to exercise signaled-child reporting
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		os.Exit(1)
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
		var commandErr *Error
		if !errors.As(err, &commandErr) || commandErr.ExitCode != 1 {
			t.Fatalf("err = %v, want *Error with status 1", err)
		}
		if got := (&Error{ExitCode: 3}).Error(); got != "command exited with status 3" {
			t.Fatalf("Error() = %q, want status message", got)
		}
		if got := Stderr(errors.New("plain")); got != "" {
			t.Fatalf("Stderr(plain) = %q, want empty", got)
		}
	})
}

func TestWaitForGroupGone(t *testing.T) {
	t.Run("times out against the injected clock", func(t *testing.T) {
		clock := newFakeClock()
		stubProcClock(t, clock)
		pgid := syscall.Getpgrp()
		if gone := waitForGroupGone(pgid, 25*time.Millisecond); gone {
			t.Fatal("waitForGroupGone reported the live test process group gone")
		}
		sleeps := clock.sleepsSnapshot()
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

	t.Run("returns immediately for a vanished group", func(t *testing.T) {
		clock := newFakeClock()
		stubProcClock(t, clock)
		if !waitForGroupGone(1<<30, time.Second) {
			t.Fatal("waitForGroupGone returned false for a vanished group")
		}
		if sleeps := clock.sleepsSnapshot(); len(sleeps) != 0 {
			t.Fatalf("slept %v for a vanished group", sleeps)
		}
	})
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

func TestRealClockTimerAndEarlyTermination(t *testing.T) {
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
		if got.err == nil {
			t.Fatal("canceled Run returned nil error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the child exited on SIGTERM")
	}
}

func TestCreateTempFailures(t *testing.T) {
	previous := createTempFile
	t.Cleanup(func() { createTempFile = previous })
	createTempFile = func(string, string) (*os.File, error) {
		return nil, errors.New("no temp files")
	}
	if _, err := Run(context.Background(), []string{"true"}, Options{}); err == nil ||
		!strings.Contains(err.Error(), "no temp files") {
		t.Fatalf("first temp failure err = %v, want no temp files", err)
	}

	calls := 0
	createTempFile = func(dir, pattern string) (*os.File, error) {
		calls++
		if calls == 2 {
			return nil, errors.New("second temp failed")
		}
		return os.CreateTemp(dir, pattern)
	}
	if _, err := Run(context.Background(), []string{"true"}, Options{}); err == nil ||
		!strings.Contains(err.Error(), "second temp failed") {
		t.Fatalf("second temp failure err = %v, want second temp failed", err)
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
