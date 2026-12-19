package notify

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
)

// sessionBusyAware is implemented by backends that want to be told when a
// session returns to work, so in-flight dedup claims can be released.
type sessionBusyAware interface {
	SessionBusy(sessionID string)
}

// reconnectPolicy drives Watch's reconnect timing. fastRetries drops reconnect
// immediately (so we don't miss events on a blip), then backoff grows
// exponentially from backoffStart up to backoffMax with jitter. A connection
// that survives past longLived resets the streak, because the endpoint appears
// healthy again.
type reconnectPolicy struct {
	fastRetries  int
	backoffStart time.Duration
	backoffMax   time.Duration
	longLived    time.Duration
	jitter       func(time.Duration) time.Duration
}

// watchReconnectPolicy is the production policy. Tests replace it to make
// timing fast and jitter deterministic.
var watchReconnectPolicy = reconnectPolicy{
	fastRetries:  2,
	backoffStart: time.Second,
	backoffMax:   30 * time.Second,
	longLived:    30 * time.Second,
	jitter: func(d time.Duration) time.Duration {
		if d <= 0 {
			return d
		}
		//nolint:gosec // G404: jitter needn't be cryptographically secure
		return d/2 + time.Duration(rand.Int64N(int64(d)/2))
	},
}

// nextBackoff returns the delay before the next reconnect given the number of
// consecutive failed attempts and the previous backoff. The first
// fastRetries consecutive drops reconnect immediately (0 delay); afterwards
// backoff doubles from backoffStart up to backoffMax, with jitter applied.
func nextBackoff(consecutiveFails int, prev time.Duration) time.Duration {
	p := watchReconnectPolicy
	if consecutiveFails <= p.fastRetries {
		return 0
	}
	if prev == 0 {
		prev = p.backoffStart
	} else if prev < p.backoffMax {
		prev = min(prev*2, p.backoffMax)
	}
	return p.jitter(prev)
}

// watchClockSource is Watch's timing source: now reads the clock for the
// long-lived check, and wait blocks for the reconnect backoff (returning false
// when ctx ends first). watchClock is the production source; a test substitutes
// a fake to exercise the long-lived reset and the backoff without waiting them
// out, or to hold a stream open past longLived deterministically.
type watchClockSource struct {
	now  func() time.Time
	wait func(ctx context.Context, d time.Duration) bool
}

var watchClock = watchClockSource{
	now: time.Now,
	wait: func(ctx context.Context, d time.Duration) bool {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		}
	},
}

// summaryFirstDrops bounds how many early drops dropSummary retains.
const summaryFirstDrops = 3

// dropSummary accumulates a bounded report of stream drops so a long session
// with frequent drops doesn't grow an unbounded error. It keeps the first few
// drops, the running count, and the most recent drop.
//
//exhaustruct:ignore
type dropSummary struct {
	start time.Time
	count int
	first []string
	last  string
}

func (s *dropSummary) record(attempt int, reason string) {
	if s.start.IsZero() {
		s.start = time.Now()
	}
	entry := fmt.Sprintf("attempt %d: %s", attempt, reason)
	s.count++
	if len(s.first) < summaryFirstDrops {
		s.first = append(s.first, entry)
	}
	s.last = entry
}

// err returns the compound error summarizing all drops, or nil if none.
func (s *dropSummary) err() error {
	if s.count == 0 {
		return nil
	}
	parts := append([]string(nil), s.first...)
	if more := s.count - len(s.first); more > 0 {
		parts = append(parts, fmt.Sprintf("... %d more ...", more))
	}
	parts = append(parts, "last: "+s.last)
	over := time.Since(s.start).Round(time.Second)
	return fmt.Errorf("notify event stream dropped %d times over %s: %s",
		s.count, over, strings.Join(parts, "; "))
}

// StreamOpener opens the sandbox's agent event stream and runs the one-shot
// HTTP requests the watcher needs. It is the watcher's whole dependency on the
// sandbox: a fake carrying only these two operations drives Watch, without an
// msb.Sandbox, and production adapts one with SandboxStreamOpener. It is
// exported because it is Watch's parameter and the session package's tests
// substitute their own; an unexported interface would be unnameable there.
type StreamOpener interface {
	// OpenStream starts a long-running SSE request through the guest helper and
	// returns the handle for its output and exit events.
	OpenStream(ctx context.Context, request guest.HTTPRequest) (msb.StreamHandle, error)
	// Do runs a one-shot HTTP request through the guest helper and returns its
	// response body.
	Do(ctx context.Context, request guest.HTTPRequest) ([]byte, error)
}

// SandboxStreamOpener adapts an msb.Sandbox to StreamOpener, narrowing it to
// the two operations the watcher uses.
type SandboxStreamOpener struct {
	Sandbox msb.Sandbox
}

// OpenStream delegates to the guest helper through the sandbox.
func (s SandboxStreamOpener) OpenStream(ctx context.Context, request guest.HTTPRequest) (msb.StreamHandle, error) {
	return guesthelper.OpenStream(ctx, s.Sandbox, request)
}

// Do delegates to the guest helper through the sandbox.
func (s SandboxStreamOpener) Do(ctx context.Context, request guest.HTTPRequest) ([]byte, error) {
	return guesthelper.Do(ctx, s.Sandbox, request)
}

// Watch relays the in-VM SSE stream to the tracker and backend until ctx is
// cancelled. When the stream drops (clean end, exit, or connection failure) it
// reconnects with a fast-then-backoff policy (see watchReconnectPolicy). It
// returns a compound error summarizing the drops, or nil if the stream never
// dropped.
func Watch(ctx context.Context, streams StreamOpener, spec agent.EventStreamSpec, sink Backend) error {
	if sink == nil {
		return nil
	}
	tracker := NewTracker(spec)
	summary := &dropSummary{}
	var consecutiveFails int
	var backoff time.Duration
loop:
	for attempt := 1; ; attempt++ {
		start := watchClock.now()
		reason := watchOnce(ctx, streams, tracker, sink, spec)
		if ctx.Err() != nil {
			break loop
		}
		if watchClock.now().Sub(start) > watchReconnectPolicy.longLived {
			consecutiveFails = 0
			backoff = 0
		}
		consecutiveFails++
		summary.record(attempt, reason.Error())
		backoff = nextBackoff(consecutiveFails, backoff)
		if !watchClock.wait(ctx, backoff) {
			break loop
		}
	}
	return summary.err()
}

// watchOnce opens one SSE stream and feeds the tracker until it drops or ctx
// is cancelled. It returns nil if ctx was cancelled (not a drop), otherwise a
// non-nil error describing why the stream ended. SSE events are blocks of
// `event:`/`data:` lines separated by blank lines, so lines are accumulated
// and parsed one block at a time.
func watchOnce(
	ctx context.Context,
	streams StreamOpener,
	tracker *Tracker,
	sink Backend,
	spec agent.EventStreamSpec,
) error {
	handle, err := streams.OpenStream(ctx, spec.StreamRequest)
	if err != nil {
		return fmt.Errorf("opening stream: %w", err)
	}
	defer handle.Close()

	// A fresh stream has no replay, so in-flight subtree state from before a gap
	// is unreliable: clear every child's liveness and every running shell before
	// re-seeding, unconditionally, so a missed child settlement cannot suppress
	// or mislabel this connection's done. Top-level states persist.
	tracker.ResetTransient()

	// Seed the tracker with child sessions created before this stream opened.
	// Best-effort: a helper error (including a non-2xx status) or unparsable
	// body is ignored and the stream proceeds, since session.created still
	// teaches new children.
	if spec.SessionList != nil {
		if payload, err := streams.Do(ctx, spec.SessionList.Request()); err == nil {
			tracker.Seed(spec.SessionList.Parse(payload))
		}
	}

	scanner := bufio.NewScanner(&streamReader{ctx: ctx, handle: handle, chunk: make([]byte, 0), pos: 0})
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var block []string

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if e, ok := parseSSEBlock(spec.Parse, block); ok {
				handleEvent(tracker, sink, e)
			}
			block = nil
			continue
		}
		block = append(block, line)
	}
	if ctx.Err() != nil {
		return nil
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("reading stream: %w", err)
	}
	return errors.New("stream ended cleanly")
}

// handleEvent feeds one parsed event to the sink. When the session returns to
// work, a sessionBusyAware sink releases its in-flight dedup claims first, so a
// later transition for the session can notify again; then the tracker decides
// whether the event fires a notification.
func handleEvent(tracker *Tracker, sink Backend, e agent.StreamEvent) {
	if e.SessionID != "" && eventTypeIn(e.Type, tracker.spec.BusyEvents) {
		if aware, ok := sink.(sessionBusyAware); ok {
			aware.SessionBusy(e.SessionID)
		}
	}
	if n := tracker.Handle(e); n != nil {
		sink.Notify(*n)
	}
}

// appendNotifyLog appends one SSE block to notify.log in the current working
// directory for debugging.
/*func appendNotifyLog(block []string) error {
	f, err := os.OpenFile("notify.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, l := range block {
		if _, err := fmt.Fprintln(f, l); err != nil {
			return err
		}
	}
	return nil
}*/

// streamReader adapts a msb.StreamHandle to io.Reader by copying each
// stdout chunk into the read buffer. A clean stream end is surfaced as io.EOF
// (Recv returns io.EOF on ExecEventDone); a stream exit/failure surfaces as an
// error so the scanner stops and Watch can reconnect. Stderr is ignored.
type streamReader struct {
	ctx    context.Context
	handle msb.StreamHandle
	chunk  []byte
	pos    int
}

func (r *streamReader) Read(p []byte) (int, error) {
	for r.pos >= len(r.chunk) {
		ev, err := r.handle.Recv(r.ctx)
		if err != nil {
			return 0, err
		}
		switch ev.Kind {
		case msb.StreamEventStdout:
			r.chunk = ev.Data
			r.pos = 0
		case msb.StreamEventExited:
			return 0, fmt.Errorf("stream exited with code %d", ev.ExitCode)
		case msb.StreamEventFailed:
			return 0, errors.New("stream failed")
		case msb.StreamEventStderr:
			// Ignore stderr; keep reading stdout.
		}
	}
	n := copy(p, r.chunk[r.pos:])
	r.pos += n
	return n, nil
}

// parseSSEBlock extracts the data payload from one SSE block (the lines
// between blank lines) and delegates decoding to parse. Every agent's event
// stream emits a single "data:" line; a block with none carries no event.
func parseSSEBlock(parse func([]byte) (agent.StreamEvent, bool), lines []string) (agent.StreamEvent, bool) {
	var payload []byte
	for _, l := range lines {
		if rest, ok := strings.CutPrefix(l, "data:"); ok {
			payload = bytes.TrimSpace([]byte(rest))
		}
	}
	if len(payload) == 0 {
		return agent.StreamEvent{}, false
	}
	return parse(payload)
}
