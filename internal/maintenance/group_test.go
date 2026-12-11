package maintenance

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/termio"
)

type recordingReporter struct {
	mu    sync.Mutex
	lines []string
}

func (r *recordingReporter) append(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, line)
}

func (r *recordingReporter) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.lines)
}

func (r *recordingReporter) Out(msg string) { r.append("out:" + msg) }
func (r *recordingReporter) Outf(format string, a ...any) {
	r.append("out:" + fmt.Sprintf(format, a...))
}
func (r *recordingReporter) Warn(msg string) { r.append("warn:" + msg) }
func (r *recordingReporter) Warnf(format string, a ...any) {
	r.append("warn:" + fmt.Sprintf(format, a...))
}
func (r *recordingReporter) Verbose(msg string) { r.append("verbose:" + msg) }
func (r *recordingReporter) Verbosef(format string, a ...any) {
	r.append("verbose:" + fmt.Sprintf(format, a...))
}

var _ termio.Reporter = (*recordingReporter)(nil)

func TestGroupReplaysAfterDrainInRegistrationOrder(t *testing.T) {
	ui := &recordingReporter{}
	group := New(ui)
	releaseFirst := make(chan struct{})
	group.Register("first", func(_ context.Context, out termio.Reporter) error {
		<-releaseFirst
		out.Out("first line")
		return nil
	})
	group.Register("second", func(_ context.Context, out termio.Reporter) error {
		out.Out("second line")
		return nil
	})

	group.Start(context.Background())
	// Let the second task finish before releasing the first.
	//testenv:allow the ordering test needs the second task to complete first
	time.Sleep(20 * time.Millisecond)
	if got := ui.snapshot(); len(got) != 0 {
		t.Fatalf("output before Drain = %v, want none", got)
	}
	close(releaseFirst)
	group.Drain()

	want := []string{"out:first line", "out:second line"}
	if got := ui.snapshot(); !slices.Equal(got, want) {
		t.Errorf("output = %v, want %v", got, want)
	}
}

func TestGroupMapsReporterMethodsToTheRealUI(t *testing.T) {
	ui := &recordingReporter{}
	group := New(ui)
	group.Register("task", func(_ context.Context, out termio.Reporter) error {
		out.Outf("out %d", 1)
		out.Warnf("warn %d", 2)
		out.Verbosef("verbose %d", 3)
		return nil
	})

	group.Start(context.Background())
	group.Drain()

	want := []string{"out:out 1", "warn:warn 2", "verbose:verbose 3"}
	if got := ui.snapshot(); !slices.Equal(got, want) {
		t.Errorf("output = %v, want %v", got, want)
	}
}

func TestGroupReportsTaskErrorNonFatally(t *testing.T) {
	ui := &recordingReporter{}
	group := New(ui)
	group.Register("boom", func(context.Context, termio.Reporter) error { return errors.New("boom") })
	group.Register("fine", func(_ context.Context, out termio.Reporter) error { out.Out("ok"); return nil })

	group.Start(context.Background())
	group.Drain()

	want := []string{"warn:maintenance: boom: boom", "out:ok"}
	if got := ui.snapshot(); !slices.Equal(got, want) {
		t.Errorf("output = %v, want %v", got, want)
	}
}

func TestGroupRecoversTaskPanic(t *testing.T) {
	ui := &recordingReporter{}
	group := New(ui)
	group.Register("panics", func(context.Context, termio.Reporter) error { panic("kaboom") })

	group.Start(context.Background())
	group.Drain()

	if got := ui.snapshot(); len(got) != 1 || !strings.Contains(got[0], "panic: kaboom") {
		t.Errorf("output = %v, want one panic warning", got)
	}
}

func TestGroupWaitsForNaturalCompletion(t *testing.T) {
	ui := &recordingReporter{}
	group := New(ui)
	group.Register("slow", func(_ context.Context, out termio.Reporter) error {
		//testenv:allow a genuinely slow task pins that Drain waits for natural completion
		time.Sleep(20 * time.Millisecond)
		out.Out("done")
		return nil
	})

	group.Start(context.Background())
	group.Drain()

	if got := ui.snapshot(); !slices.Equal(got, []string{"out:done"}) {
		t.Errorf("output = %v, want the natural completion", got)
	}
}

func TestGroupCancelsAndNamesTaskThatOutlivesTheBound(t *testing.T) {
	originalTimeout, originalGrace := drainTimeout, cancelGrace
	drainTimeout, cancelGrace = 10*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { drainTimeout, cancelGrace = originalTimeout, originalGrace })

	ui := &recordingReporter{}
	group := New(ui)
	release := make(chan struct{})
	defer close(release)
	group.Register("stuck", func(ctx context.Context, _ termio.Reporter) error {
		<-ctx.Done()
		<-release
		return ctx.Err()
	})

	group.Start(context.Background())
	group.Drain()

	if got := ui.snapshot(); len(got) != 1 || !strings.Contains(got[0], "did not finish within") {
		t.Errorf("output = %v, want the bounded timeout line", got)
	}
}

func TestGroupDoesNotReportDrainCancellationAsFailure(t *testing.T) {
	originalTimeout, originalGrace := drainTimeout, cancelGrace
	drainTimeout, cancelGrace = 10*time.Millisecond, time.Second
	t.Cleanup(func() { drainTimeout, cancelGrace = originalTimeout, originalGrace })

	ui := &recordingReporter{}
	group := New(ui)
	group.Register("cancelled", func(ctx context.Context, _ termio.Reporter) error {
		<-ctx.Done()
		return ctx.Err()
	})

	group.Start(context.Background())
	group.Drain()

	for _, line := range ui.snapshot() {
		if strings.Contains(line, "cancelled: context canceled") {
			t.Errorf("output = %v, must not report a drain cancellation as a failure", ui.snapshot())
		}
	}
}

func TestGroupIgnoresCallerContextCancellation(t *testing.T) {
	originalTimeout := drainTimeout
	drainTimeout = 10 * time.Millisecond
	t.Cleanup(func() { drainTimeout = originalTimeout })

	ui := &recordingReporter{}
	group := New(ui)
	started := make(chan struct{})
	group.Register("detached", func(ctx context.Context, out termio.Reporter) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})

	ctx, cancel := context.WithCancel(context.Background())
	group.Start(ctx)
	<-started
	cancel()
	//testenv:allow the pause gives the cancelled caller a chance to leak into the task
	time.Sleep(10 * time.Millisecond)
	if got := ui.snapshot(); len(got) != 0 {
		t.Fatalf("output after caller cancel = %v, want none; the task must still run", got)
	}
	group.Drain()
}

func TestGroupDrainAndStartAreIdempotent(t *testing.T) {
	ui := &recordingReporter{}
	group := New(ui)
	var runs int
	group.Register("once", func(_ context.Context, out termio.Reporter) error {
		runs++
		out.Out("once")
		return nil
	})

	group.Start(context.Background())
	group.Start(context.Background())
	group.Drain()
	group.Drain()

	if runs != 1 {
		t.Errorf("runs = %d, want 1", runs)
	}
	if got := ui.snapshot(); !slices.Equal(got, []string{"out:once"}) {
		t.Errorf("output = %v, want one replay", got)
	}
}

func TestGroupRejectsRegisterAfterStart(t *testing.T) {
	group := New(&recordingReporter{})
	group.Start(context.Background())
	defer func() {
		if recover() == nil {
			t.Error("Register after Start did not panic")
		}
	}()
	group.Register("late", func(context.Context, termio.Reporter) error { return nil })
}
