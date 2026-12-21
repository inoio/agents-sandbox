package main

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/doctor/doctortest"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/upgrade"
)

// TestServeOnlyContextCancelWiring verifies that calling the cancel function
// from serveOnlyContext causes <-ctx.Done() to fire within a timeout.
func TestServeOnlyContextCancelWiring(t *testing.T) {
	ctx, cancel := serveOnlyContext(context.Background(), nil)
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(done)
	}()
	cancel()
	select {
	case <-done:
		// Success: context was cancelled.
	case <-time.After(500 * time.Millisecond):
		t.Error("ServeOnlyContext: cancel() did not cause ctx.Done() to fire")
	}
}

// TestServeOnlyContextNoStdinWatchWhenNotTerminal verifies that a nil stdin
// reader — the non-terminal case, per serveOnlyStdinReader — is not watched: a
// closed non-TTY stdin must not cancel the context mid-flight (#387).
func TestServeOnlyContextNoStdinWatchWhenNotTerminal(t *testing.T) {
	ctx, cancel := serveOnlyContext(context.Background(), nil)
	defer cancel()

	select {
	case <-ctx.Done():
		t.Fatal("context was cancelled; stdin EOF watcher must not be wired when stdin is not a terminal")
	case <-time.After(200 * time.Millisecond):
		// Success: the context stays alive for a non-terminal stdin.
	}
}

// TestServeOnlyContextCancelsOnStdinEOF verifies that the stdin EOF watcher
// cancels the context when a stdin reader is supplied (an interactive terminal's
// Ctrl-D).
func TestServeOnlyContextCancelsOnStdinEOF(t *testing.T) {
	ctx, cancel := serveOnlyContext(context.Background(), strings.NewReader(""))
	defer cancel()

	select {
	case <-ctx.Done():
		// Success: stdin EOF cancelled the context.
	case <-time.After(500 * time.Millisecond):
		t.Fatal("stdin EOF did not cancel the context")
	}
}

// TestServeOnlyStdinWatcherStopsOnRelease verifies that releasing the watcher
// ends its read loop: an idle, open stdin does not keep a goroutine behind that
// could consume a post-serve prompt's answer.
func TestServeOnlyStdinWatcherStopsOnRelease(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	t.Cleanup(func() { _ = writer.Close() })

	var eof atomic.Bool
	release := watchServeOnlyStdin(reader, func() { eof.Store(true) })
	release()
	// Closing the writer now would reach a still-reading watcher as EOF. It must
	// not, because release has already stopped it.
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	// Negative assertion: a released watcher must stay stopped across a poll
	// window, so the sleep is the window rather than an event wait.
	//testenv:allow negative assertion of a watcher staying stopped
	time.Sleep(2 * serveOnlyStdinPollInterval)
	if eof.Load() {
		t.Error("the stdin watcher read after release; a prompt would compete with it")
	}
	// A second release is a no-op.
	release()
}

// TestServeOnlyContextReleaseIsBounded pins that releasing the serve-only
// context returns promptly even when stdin stays open and idle: shutdown cannot
// block on a read that never returns.
func TestServeOnlyContextReleaseIsBounded(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	t.Cleanup(func() { _ = writer.Close() })

	ctx, release := serveOnlyContext(context.Background(), reader)
	released := make(chan struct{})
	go func() {
		release()
		close(released)
	}()
	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("release did not return while stdin stayed open")
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("release did not cancel the serve-only context")
	}
}

// TestRunServeOnlyWrapsContextForCancellation pins that the run path replaces
// the command context with the serve-only context when --serve-only is set: an
// interactive stdin EOF must cancel the context the upgrade check receives.
func TestRunServeOnlyWrapsContextForCancellation(t *testing.T) {
	initTestProjectDir(t)

	oldPrepare := prepareMSBRuntime
	prepareMSBRuntime = func(context.Context, termio.Logger, string) error { return nil }
	t.Cleanup(func() { prepareMSBRuntime = oldPrepare })

	origCheck := upgradeCheck
	t.Cleanup(func() { upgradeCheck = origCheck })
	var done <-chan struct{}
	upgradeCheck = func(ctx context.Context, _ upgrade.Options) (upgrade.Result, error) {
		done = ctx.Done()
		return upgrade.Result{Exit: true}, nil
	}

	restoreReader := serveOnlyStdinReader
	serveOnlyStdinReader = func() io.Reader { return strings.NewReader("") }
	t.Cleanup(func() { serveOnlyStdinReader = restoreReader })

	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, "run", "--serve-only")
	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if done == nil {
		t.Fatal("upgrade check did not run with a cancellable context")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("serve-only context was not cancelled on stdin EOF")
	}
}

// TestWithServeOnlyStdin pins the CLI-boundary link the serve-only message
// depends on: opts records whether an interactive stdin (a non-nil reader) is
// watched, and the reader is handed on to the context. Without it the message
// would always offer Ctrl-D, which cannot work for a non-terminal stdin.
func TestWithServeOnlyStdin(t *testing.T) {
	interactive := strings.NewReader("")
	tests := []struct {
		name   string
		reader io.Reader
		want   bool
	}{
		{"terminal stdin is watched", interactive, true},
		{"non-terminal stdin is not watched", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			restore := serveOnlyStdinReader
			serveOnlyStdinReader = func() io.Reader { return tc.reader }
			t.Cleanup(func() { serveOnlyStdinReader = restore })

			opts, stdin := withServeOnlyStdin(options.RunOptions{})
			if opts.ServeOnlyStdinWatched != tc.want {
				t.Errorf("ServeOnlyStdinWatched = %v, want %v", opts.ServeOnlyStdinWatched, tc.want)
			}
			if stdin != tc.reader {
				t.Errorf("stdin = %v, want the resolved reader %v", stdin, tc.reader)
			}
		})
	}
}

// TestServeOnlyStdinReaderSelectsOnTerminal pins the default reader: it watches
// os.Stdin only when stdin is an interactive terminal, and returns nil otherwise
// so the context is not cancelled immediately (#387).
func TestServeOnlyStdinReaderSelectsOnTerminal(t *testing.T) {
	restore := serveOnlyIsTerminal
	t.Cleanup(func() { serveOnlyIsTerminal = restore })

	tests := []struct {
		name       string
		isTerminal bool
		wantStdin  bool
	}{
		{name: "interactive terminal watches stdin", isTerminal: true, wantStdin: true},
		{name: "non-terminal does not watch stdin", isTerminal: false, wantStdin: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			serveOnlyIsTerminal = func(int) bool { return tc.isTerminal }
			got := serveOnlyStdinReader()
			if tc.wantStdin && got != os.Stdin {
				t.Errorf("serveOnlyStdinReader() = %v, want os.Stdin", got)
			}
			if !tc.wantStdin && got != nil {
				t.Errorf("serveOnlyStdinReader() = %v, want nil", got)
			}
		})
	}
}

// TestRunServeOnlyDoesNotOfferFirstRunMenu pins the P1 ruling: a serve-only run
// returns before the learning after-run, so a learning choice would be recorded
// while the observation is dropped. The menu must not be offered there.
func TestRunServeOnlyDoesNotOfferFirstRunMenu(t *testing.T) {
	initTestProjectDir(t)

	menuCalled := false
	original := firstRunMenu
	firstRunMenu = func(loggerPrompterUI, *options.RunOptions, string, string) (learn.SetupReservation, error) {
		menuCalled = true
		return learn.SetupReservation{}, nil
	}
	t.Cleanup(func() { firstRunMenu = original })

	captured := captureSessionRun(t)
	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--serve-only")
	if err := root.Execute(); err != nil {
		t.Fatalf("run --serve-only: %v", err)
	}
	if menuCalled {
		t.Error("run --serve-only must not offer the first-run menu")
	}
	if captured().Learn {
		t.Error("run --serve-only must not start a learning session")
	}
}

// TestRunFuncServeOnlyReportsAFailedPreflight pins that a serve-only run whose
// prerequisite checks fail stops with the preflight error.
func TestRunFuncServeOnlyReportsAFailedPreflight(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	doctortest.MockedCheckAll(t, false)
	ui := &termiotest.Mock{}

	cmd := buildRunCmd(ui)
	cmd.SetContext(context.Background())
	if err := cmd.Flags().Set(flagServeOnly, "true"); err != nil {
		t.Fatalf("set serve-only: %v", err)
	}
	fn := runFunc(ui)
	if err := fn(cmd, nil); err == nil || err.Error() != "preflight failed" {
		t.Fatalf("expected preflight failure, got %v", err)
	}
}

// TestDiscardServeOnlyInputDrainsThenReportsEOF pins the read loop over a pipe:
// buffered input is discarded (a non-zero read continues), and the zero-byte
// read that follows a closed writer reports EOF once.
func TestDiscardServeOnlyInputDrainsThenReportsEOF(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	if _, err := writer.WriteString("typed"); err != nil {
		t.Fatalf("write buffered input: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	stopped := make(chan struct{})
	t.Cleanup(func() { close(stopped) })
	reported := make(chan struct{}, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		discardServeOnlyInput(reader, stopped, func() { reported <- struct{}{} })
	}()

	select {
	case <-reported:
	case <-time.After(2 * time.Second):
		t.Fatal("the watcher never reported EOF after draining the buffered input")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the watcher kept reading after EOF")
	}
}

// byteThenEOFReader returns one byte together with io.EOF, then a bare EOF.
type byteThenEOFReader struct{ reads int }

func (r *byteThenEOFReader) Read(p []byte) (int, error) {
	r.reads++
	if r.reads == 1 {
		p[0] = 'x'
		return 1, io.EOF
	}
	return 0, io.EOF
}

// TestDiscardServeOnlyInputTreatsABytePlusErrorAsData pins the n>0 guard: a read
// that returns a byte and an error is discarded data, not EOF, so the watcher
// reads once more before reporting the terminal EOF.
func TestDiscardServeOnlyInputTreatsABytePlusErrorAsData(t *testing.T) {
	reader := &byteThenEOFReader{}
	reported := 0
	discardServeOnlyInput(reader, make(chan struct{}), func() { reported++ })

	if reader.reads != 2 {
		t.Errorf("reads = %d; want a second read after a byte-plus-error read", reader.reads)
	}
	if reported != 1 {
		t.Errorf("EOF reported %d times; want exactly once", reported)
	}
}

// TestServeOnlyContextReleaseStopsTheStdinWatcher pins the release wiring: after
// release, the stdin watcher no longer consumes input, so the byte written below
// stays readable instead of being discarded by a lingering watcher.
func TestServeOnlyContextReleaseStopsTheStdinWatcher(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	t.Cleanup(func() { _ = writer.Close() })

	_, release := serveOnlyContext(context.Background(), reader)
	release()
	if _, err := writer.WriteString("x"); err != nil {
		t.Fatalf("write after release: %v", err)
	}
	// Negative window: release returns only after the watcher stopped (or its
	// bounded grace expired), so give a mutant watcher time to consume the byte.
	//testenv:allow negative assertion that a released watcher leaves input unread
	time.Sleep(2 * serveOnlyStdinPollInterval)
	if err := reader.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	buffer := make([]byte, 1)
	n, err := reader.Read(buffer)
	if n != 1 || err != nil {
		t.Errorf("read after release = (%d, %v); want the unconsumed byte", n, err)
	}
}

// TestWaitForServeOnlyInputIdlePipeReportsNotReady pins one poll on an idle
// pipe: it reports not readable without blocking past its poll interval, so the
// watcher loops instead of reading.
func TestWaitForServeOnlyInputIdlePipeReportsNotReady(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	t.Cleanup(func() { _ = writer.Close() })

	start := time.Now()
	readable, err := waitForServeOnlyInput(reader.Fd())
	if err != nil {
		t.Fatalf("waitForServeOnlyInput: %v", err)
	}
	if readable {
		t.Error("an idle stdin reported readable")
	}
	if elapsed := time.Since(start); elapsed > 2*serveOnlyStdinPollInterval {
		t.Errorf("idle poll took %v, want at most one poll interval", elapsed)
	}
}

// TestDiscardServeOnlyInputStopsWhenReleased pins the stop check before a read:
// a released watcher returns without touching stdin.
func TestDiscardServeOnlyInputStopsWhenReleased(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	t.Cleanup(func() { _ = writer.Close() })

	stopped := make(chan struct{})
	close(stopped)
	done := make(chan struct{})
	go func() {
		defer close(done)
		discardServeOnlyInput(reader, stopped, func() {
			t.Error("a released stdin reported EOF")
		})
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the watcher did not stop on release")
	}
}

// fdOnlyServeOnlyReader exposes a descriptor the poll seam can drive, without a
// real terminal behind it.
type fdOnlyServeOnlyReader struct{ fd uintptr }

func (r fdOnlyServeOnlyReader) Fd() uintptr { return r.fd }

func (r fdOnlyServeOnlyReader) Read([]byte) (int, error) {
	return 0, io.EOF
}

// TestDiscardServeOnlyInputLoopsOnAnIdlePoll pins the not-ready branch: one poll
// that finds nothing readable loops instead of reading, and the next poll's EOF
// ends the watcher.
func TestDiscardServeOnlyInputLoopsOnAnIdlePoll(t *testing.T) {
	original := pollServeOnlyInput
	t.Cleanup(func() { pollServeOnlyInput = original })
	polls := 0
	pollServeOnlyInput = func([]unix.PollFd, int) (int, error) {
		polls++
		if polls == 1 {
			return 0, nil
		}
		return 1, nil
	}

	reported := make(chan struct{}, 1)
	discardServeOnlyInput(fdOnlyServeOnlyReader{fd: 0}, make(chan struct{}), func() { reported <- struct{}{} })
	select {
	case <-reported:
	default:
		t.Fatal("the watcher did not report EOF after an idle poll")
	}
	if polls < 2 {
		t.Errorf("polls = %d, want the loop to poll again after a not-ready result", polls)
	}
}

// TestDiscardServeOnlyInputReportsAConclusivePollError pins that a poll failure
// other than an interruption reports EOF instead of spinning.
func TestDiscardServeOnlyInputReportsAConclusivePollError(t *testing.T) {
	original := pollServeOnlyInput
	t.Cleanup(func() { pollServeOnlyInput = original })
	pollServeOnlyInput = func([]unix.PollFd, int) (int, error) { return -1, errors.New("poll boom") }

	reported := make(chan struct{}, 1)
	discardServeOnlyInput(fdOnlyServeOnlyReader{fd: 0}, make(chan struct{}), func() { reported <- struct{}{} })
	select {
	case <-reported:
	default:
		t.Fatal("a failed poll did not report EOF")
	}
}

// TestWaitForServeOnlyInputTreatsInterruptAsNotReady pins the EINTR branch: an
// interrupted poll is retried rather than read as EOF.
func TestWaitForServeOnlyInputTreatsInterruptAsNotReady(t *testing.T) {
	original := pollServeOnlyInput
	t.Cleanup(func() { pollServeOnlyInput = original })
	pollServeOnlyInput = func([]unix.PollFd, int) (int, error) { return -1, syscall.EINTR }

	readable, err := waitForServeOnlyInput(0)
	if err != nil {
		t.Errorf("waitForServeOnlyInput error = %v, want nil after an interrupt", err)
	}
	if readable {
		t.Error("waitForServeOnlyInput reported readable after an interrupt")
	}
}

// TestWaitForServeOnlyInputReportsAnUninterruptedPollError pins the error
// branch: a real poll failure is returned to the caller.
func TestWaitForServeOnlyInputReportsAnUninterruptedPollError(t *testing.T) {
	original := pollServeOnlyInput
	t.Cleanup(func() { pollServeOnlyInput = original })
	pollServeOnlyInput = func([]unix.PollFd, int) (int, error) { return -1, errors.New("poll boom") }

	readable, err := waitForServeOnlyInput(0)
	if err == nil || err.Error() != "poll boom" {
		t.Errorf("waitForServeOnlyInput error = %v, want poll boom", err)
	}
	if readable {
		t.Error("waitForServeOnlyInput reported readable after a poll error")
	}
}

// blockingServeOnlyReader blocks in Read until released, and exposes no file
// descriptor, like a reader a non-terminal test supplies directly. entered
// reports that Read is in flight, so a test can release a genuinely blocked
// watcher.
type blockingServeOnlyReader struct {
	entered chan<- struct{}
	release <-chan struct{}
}

func (r blockingServeOnlyReader) Read([]byte) (int, error) {
	r.entered <- struct{}{}
	<-r.release
	return 0, io.EOF
}

// TestServeOnlyStdinWatcherReleaseIsBoundedForABlockingReader pins the bounded
// release: a reader without a descriptor can block forever, so release gives up
// after the grace window instead of waiting for the goroutine.
func TestServeOnlyStdinWatcherReleaseIsBoundedForABlockingReader(t *testing.T) {
	releaseReader := make(chan struct{})
	t.Cleanup(func() { close(releaseReader) })
	entered := make(chan struct{}, 1)
	var eof atomic.Bool

	release := watchServeOnlyStdin(
		blockingServeOnlyReader{entered: entered, release: releaseReader},
		func() { eof.Store(true) },
	)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the watcher never blocked in Read")
	}
	released := make(chan struct{})
	go func() {
		release()
		close(released)
	}()
	select {
	case <-released:
	case <-time.After(2 * 5 * serveOnlyStdinPollInterval):
		t.Fatal("release waited indefinitely for a blocking reader")
	}
	if eof.Load() {
		t.Error("a released watcher reported EOF from a still-blocked reader")
	}
}
