package maintenance

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/inoio/agents-sandbox/internal/termio"
)

var (
	drainTimeout = 5 * time.Second
	cancelGrace  = 2 * time.Second
)

type task struct {
	name     string
	run      func(context.Context, termio.Reporter) error
	recorder *recorder
	done     chan struct{}
	err      error
}

// Group runs named background tasks concurrently and replays their captured
// output after the session that owns the terminal has finished. Tasks never
// write to the terminal themselves.
type Group struct {
	ui        termio.Reporter
	tasks     []*task
	cancel    context.CancelFunc
	started   bool
	drained   bool
	cancelled bool
}

func New(
	ui termio.Reporter,
) *Group {
	//exhaustruct:ignore // only the UI is set; every other field starts zero
	return &Group{ui: ui}
}

// Register adds a task. Register must run before Start.
func (g *Group) Register(name string, run func(context.Context, termio.Reporter) error) {
	if g.started {
		panic("maintenance: Register after Start")
	}
	//exhaustruct:ignore // err is set by the task's own goroutine
	g.tasks = append(g.tasks, &task{name: name, run: run, recorder: &recorder{}, done: make(chan struct{})})
}

// Start launches every registered task once. The tasks outlive the caller's
// context: a serve-only teardown must not abort work whose output is still
// pending replay.
func (g *Group) Start(ctx context.Context) {
	if g.started {
		return
	}
	g.started = true
	groupCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	g.cancel = cancel
	for _, t := range g.tasks {
		go func(t *task) {
			defer close(t.done)
			defer func() {
				if r := recover(); r != nil {
					t.err = fmt.Errorf("panic: %v", r)
				}
			}()
			t.err = t.run(groupCtx, t.recorder)
		}(t)
	}
}

func (g *Group) Started() bool { return g.started }

// Drain waits a bounded time for the tasks, cancels what outlived the bound,
// then replays every task's captured output in registration order.
func (g *Group) Drain() {
	if !g.started || g.drained {
		return
	}
	g.drained = true

	allDone := make(chan struct{})
	go func() {
		for _, t := range g.tasks {
			<-t.done
		}
		close(allDone)
	}()

	select {
	case <-allDone:
	case <-time.After(drainTimeout):
		g.cancelled = true
		g.cancel()
		select {
		case <-allDone:
		case <-time.After(cancelGrace):
		}
	}

	for _, t := range g.tasks {
		t.recorder.replay(g.ui)
		select {
		case <-t.done:
			switch {
			case t.err == nil:
			case g.cancelled && (errors.Is(t.err, context.Canceled) || errors.Is(t.err, context.DeadlineExceeded)):
				g.ui.Warnf("maintenance: %s did not finish within %s", t.name, drainTimeout)
			default:
				g.ui.Warnf("maintenance: %s: %v", t.name, t.err)
			}
		default:
			g.ui.Warnf("maintenance: %s did not finish within %s", t.name, drainTimeout)
		}
	}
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
