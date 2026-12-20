package maintenance

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/inoio/agents-sandbox/internal/termio"
)

var (
	drainTimeout = 5 * time.Second
	cancelGrace  = 2 * time.Second
)

type task struct {
	name      string
	run       func(context.Context, termio.Reporter) error
	recorder  *recorder
	done      chan struct{}
	cancel    context.CancelFunc
	outliving bool
	err       error
}

// Group runs named background tasks concurrently and replays their captured
// output after the session that owns the terminal has finished. Tasks never
// write to the terminal themselves.
type Group struct {
	ui      termio.Reporter
	tasks   []*task
	started bool
	drained bool
}

func New(
	ui termio.Reporter,
) *Group {
	//exhaustruct:ignore // only the UI is set; every other field starts zero
	return &Group{ui: ui}
}

// Register adds a bounded task, which Drain cancels when it outlives its
// timeout. Register must run before Start.
func (g *Group) Register(name string, run func(context.Context, termio.Reporter) error) {
	g.register(name, run, false)
}

// RegisterOutliving adds a task that survives the session and the bounded drain
// timeout. Drain cancels it only when its own context is cancelled. It must run
// before Start.
func (g *Group) RegisterOutliving(name string, run func(context.Context, termio.Reporter) error) {
	g.register(name, run, true)
}

func (g *Group) register(name string, run func(context.Context, termio.Reporter) error, outliving bool) {
	if g.started {
		panic("maintenance: Register after Start")
	}
	//exhaustruct:ignore // cancel is set by Start; err is set by the task's own goroutine
	g.tasks = append(g.tasks, &task{
		name:      name,
		run:       run,
		recorder:  &recorder{},
		done:      make(chan struct{}),
		outliving: outliving,
	})
}

// Start launches every registered task once. Each task gets its own context
// derived from the caller's without cancellation: a serve-only teardown must not
// abort work whose output is still pending replay.
func (g *Group) Start(ctx context.Context) {
	if g.started {
		return
	}
	g.started = true
	for _, t := range g.tasks {
		taskCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		t.cancel = cancel
		go func(t *task, taskCtx context.Context) {
			defer close(t.done)
			defer func() {
				if r := recover(); r != nil {
					t.err = fmt.Errorf("panic: %v", r)
				}
			}()
			t.err = t.run(taskCtx, t.recorder)
		}(t, taskCtx)
	}
}

func (g *Group) Started() bool { return g.started }

// Drain waits up to drainTimeout for bounded tasks and cancels those that
// outlive it. Outliving tasks may continue: Drain announces them, then waits
// for them to finish or for ctx to cancel them. Finally it replays every task's
// captured output in registration order and reports failures non-fatally.
func (g *Group) Drain(ctx context.Context) {
	if !g.started || g.drained {
		return
	}
	g.drained = true

	boundedTasks, outlivingTasks := g.partitionTasks()
	boundedTimedOutCh := make(chan bool, 1)
	outlivingCancelledCh := make(chan bool, 1)
	go func() {
		boundedTimedOutCh <- drainBounded(boundedTasks)
	}()
	go func() {
		outlivingCancelledCh <- drainOutliving(ctx, g.ui, outlivingTasks)
	}()
	boundedTimedOut := <-boundedTimedOutCh
	outlivingCancelled := <-outlivingCancelledCh

	for _, t := range g.tasks {
		t.recorder.replay(g.ui)
		select {
		case <-t.done:
			switch {
			case t.err == nil:
			case boundedTimedOut && !t.outliving && isContextError(t.err):
				g.ui.Warnf("maintenance: %s did not finish within %s", t.name, drainTimeout)
			case outlivingCancelled && t.outliving && isContextError(t.err):
				g.ui.Warnf("maintenance: %s cancelled; %s", t.name, cancellationOutcome(t.err))
			default:
				g.ui.Warnf("maintenance: %s: %v", t.name, t.err)
			}
		default:
			if t.outliving {
				g.ui.Warnf("maintenance: %s cancelled; %s", t.name, cancellationOutcome(t.err))
				continue
			}
			g.ui.Warnf("maintenance: %s did not finish within %s", t.name, drainTimeout)
		}
	}
}

func (g *Group) partitionTasks() ([]*task, []*task) {
	boundedTasks := make([]*task, 0, len(g.tasks))
	outlivingTasks := make([]*task, 0, len(g.tasks))
	for _, t := range g.tasks {
		if t.outliving {
			outlivingTasks = append(outlivingTasks, t)
			continue
		}
		boundedTasks = append(boundedTasks, t)
	}
	return boundedTasks, outlivingTasks
}

func drainBounded(boundedTasks []*task) bool {
	boundedDone := allTasksDone(boundedTasks)
	select {
	case <-boundedDone:
		return false
	case <-time.After(drainTimeout):
		for _, t := range boundedTasks {
			t.cancel()
		}
		select {
		case <-boundedDone:
		case <-time.After(cancelGrace):
		}
		return true
	}
}

func drainOutliving(ctx context.Context, ui termio.Reporter, outlivingTasks []*task) bool {
	var remaining []string
	for _, t := range outlivingTasks {
		select {
		case <-t.done:
		default:
			remaining = append(remaining, t.name)
		}
	}
	if len(remaining) == 0 {
		return false
	}
	ui.Outf("background maintenance still running: %s (press Ctrl-C to cancel)", strings.Join(remaining, ", "))
	outlivingDone := allTasksDone(outlivingTasks)
	select {
	case <-outlivingDone:
		return false
	case <-ctx.Done():
		for _, t := range outlivingTasks {
			t.cancel()
		}
		select {
		case <-outlivingDone:
		case <-time.After(cancelGrace):
		}
		return true
	}
}

func allTasksDone(tasks []*task) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		for _, t := range tasks {
			<-t.done
		}
		close(done)
	}()
	return done
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// cancellationOutcome names the state a cancelled outliving task kept. An
// error may report its own outcome through CancellationOutcome so a task that
// completed its build before cancellation is not described as keeping the
// current image; otherwise the task is assumed to have kept the current image.
func cancellationOutcome(err error) string {
	var reporter interface{ CancellationOutcome() string }
	if errors.As(err, &reporter) {
		if outcome := reporter.CancellationOutcome(); outcome != "" {
			return outcome
		}
	}
	return "kept current image"
}

type level uint8

const (
	levelOut level = iota
	levelWarn
	levelVerbose
)

type entry struct {
	level level
	text  string
}

// recorder is the Reporter a task writes into. It buffers everything until
// Drain replays it against the real UI.
type recorder struct {
	mu      sync.Mutex
	entries []entry
}

func (r *recorder) add(l level, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = append(r.entries, entry{level: l, text: text})
}

func (r *recorder) Out(msg string) { r.add(levelOut, msg) }

func (r *recorder) Outf(format string, args ...any) {
	r.add(levelOut, fmt.Sprintf(format, args...))
}

func (r *recorder) Warn(msg string) { r.add(levelWarn, msg) }

func (r *recorder) Warnf(format string, args ...any) {
	r.add(levelWarn, fmt.Sprintf(format, args...))
}

func (r *recorder) Verbose(msg string) { r.add(levelVerbose, msg) }

func (r *recorder) Verbosef(format string, args ...any) {
	r.add(levelVerbose, fmt.Sprintf(format, args...))
}

func (r *recorder) snapshot() []entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]entry(nil), r.entries...)
}

func (r *recorder) replay(ui termio.Reporter) {
	for _, e := range r.snapshot() {
		switch e.level {
		case levelOut:
			ui.Out(e.text)
		case levelWarn:
			ui.Warn(e.text)
		case levelVerbose:
			ui.Verbose(e.text)
		}
	}
}
