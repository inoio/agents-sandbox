package notify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper/guesthelpertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

// The per-connect seeding runs through the seam too: a fake whose Do answers
// the session-list request suppresses a child session, with no msb.Sandbox
// anywhere in the watcher.
func TestStubStreamsDrivesChildSeeding(t *testing.T) {
	const sessionListBody = `{"children":["ses_child"]}`
	seedRequest := guest.HTTPRequest{Method: http.MethodGet, URL: "http://127.0.0.1:4096/api/session"}
	spec := opencodeSpec()
	spec.SessionList = agent.NewSessionList(seedRequest, func(payload []byte) []agent.SessionRef {
		if string(payload) != sessionListBody {
			t.Errorf("seed payload = %q, want %q", payload, sessionListBody)
		}
		return []agent.SessionRef{{ID: "ses_child", ParentID: "ses_top"}}
	})
	stream := &streamStub{events: []msb.StreamEvent{
		{Kind: msb.StreamEventStdout, Data: sseBlockFor("message.part.updated", "ses_child")},
		{Kind: msb.StreamEventStdout, Data: sseBlockFor("session.idle", "ses_child")},
		{Kind: msb.StreamEventExited, ExitCode: 0},
	}}
	streams := &stubStreams{
		handle: stream,
		doOut:  map[string][]byte{seedRequest.URL: []byte(sessionListBody)},
	}
	backend := &recordBackend{}

	// The scripted exit ends the stream with an error; the assertion is on
	// notifications, not the error. Without the seed the child's busy/idle pair
	// would fire a done notification.
	_ = watchOnce(context.Background(), streams, NewTracker(spec), backend, spec)
	if backend.count() != 0 {
		t.Fatalf("seeded child notified: %+v", backend.got)
	}
}

func TestWatchOnceOpensStreamRequestAndSeedRequest(t *testing.T) {
	streamRequest := guest.HTTPRequest{
		Method: http.MethodGet,
		URL:    "http://127.0.0.1:4096/api/event",
		Header: http.Header{
			"Authorization": {"Basic b3BlbmNvZGU6b3BlbmNvZGU="},
		},
	}
	seedRequest := guest.HTTPRequest{
		Method: http.MethodGet,
		URL:    "http://127.0.0.1:4096/api/session",
		Header: http.Header{
			"Authorization": {"Basic b3BlbmNvZGU6b3BlbmNvZGU="},
		},
		Timeout:      30 * time.Second,
		FailOnStatus: true,
	}
	const seedBody = `{"data":[{"id":"ses_child","parentID":"ses_top"}]}`

	t.Run("seeds from the helper response", func(t *testing.T) {
		spec := opencode2Spec()
		spec.StreamRequest = streamRequest
		spec.SessionList = agent.NewSessionList(seedRequest, func(payload []byte) []agent.SessionRef {
			if string(payload) != seedBody {
				t.Errorf("seed payload = %q, want %q", payload, seedBody)
			}
			return []agent.SessionRef{{ID: "ses_child", ParentID: "ses_top"}}
		})
		stream := &streamStub{events: []msb.StreamEvent{
			{Kind: msb.StreamEventStdout, Data: sseBlockFor(execStarted, "ses_child")},
			{Kind: msb.StreamEventStdout, Data: sseBlockFor(execSucceeded, "ses_child")},
			{Kind: msb.StreamEventExited, ExitCode: 0},
		}}
		streams := &stubStreams{
			handle: stream,
			doOut:  map[string][]byte{seedRequest.URL: []byte(seedBody)},
		}
		backend := &recordBackend{}

		_ = watchOnce(context.Background(), streams, NewTracker(spec), backend, spec)

		if len(streams.opened) != 1 || !reflect.DeepEqual(streams.opened[0], streamRequest) {
			t.Errorf("OpenStream requests = %+v, want [%+v]", streams.opened, streamRequest)
		}
		if len(streams.seeded) != 1 || !reflect.DeepEqual(streams.seeded[0], seedRequest) {
			t.Errorf("Do requests = %+v, want [%+v]", streams.seeded, seedRequest)
		}
		if backend.count() != 0 {
			t.Fatalf("seeded child notified: %+v", backend.got)
		}
	})

	t.Run("ignores a failed seed request", func(t *testing.T) {
		spec := opencode2Spec()
		spec.StreamRequest = streamRequest
		spec.SessionList = agent.NewSessionList(seedRequest, func([]byte) []agent.SessionRef {
			t.Fatal("SessionList.Parse ran despite the Do error")
			return nil
		})
		stream := &streamStub{events: []msb.StreamEvent{
			{Kind: msb.StreamEventStdout, Data: sseBlockFor(execStarted, "ses_top")},
			{Kind: msb.StreamEventStdout, Data: sseBlockFor(execSucceeded, "ses_top")},
			{Kind: msb.StreamEventExited, ExitCode: 0},
		}}
		streams := &stubStreams{handle: stream, doErr: guesthelper.ErrHTTPStatus}
		backend := &recordBackend{}

		_ = watchOnce(context.Background(), streams, NewTracker(spec), backend, spec)

		if len(streams.opened) != 1 || !reflect.DeepEqual(streams.opened[0], streamRequest) {
			t.Errorf("OpenStream requests = %+v, want [%+v]", streams.opened, streamRequest)
		}
		if len(streams.seeded) != 1 || !reflect.DeepEqual(streams.seeded[0], seedRequest) {
			t.Errorf("Do requests = %+v, want [%+v]", streams.seeded, seedRequest)
		}
		if backend.count() != 1 || backend.notification().Trigger != TriggerDone {
			t.Fatalf("expected one done notification despite seed failure, got %+v", backend.got)
		}
	})
}

func TestNextBackoffPhases(t *testing.T) {
	orig := watchReconnectPolicy
	watchReconnectPolicy = reconnectPolicy{
		fastRetries:  2,
		backoffStart: time.Second,
		backoffMax:   4 * time.Second,
		jitter:       func(d time.Duration) time.Duration { return d },
	}
	defer func() { watchReconnectPolicy = orig }()

	cases := []struct {
		fails int
		prev  time.Duration
		want  time.Duration
	}{
		{1, 0, 0},               // fast phase: 1st drop reconnects immediately
		{2, 0, 0},               // fast phase: 2nd drop reconnects immediately
		{3, 0, 1 * time.Second}, // backoff starts after fastRetries
		{4, 1 * time.Second, 2 * time.Second},
		{5, 2 * time.Second, 4 * time.Second}, // capped at backoffMax
		{6, 4 * time.Second, 4 * time.Second}, // stays capped
	}
	for _, tc := range cases {
		if got := nextBackoff(tc.fails, tc.prev); got != tc.want {
			t.Errorf("nextBackoff(%d, %v) = %v, want %v", tc.fails, tc.prev, got, tc.want)
		}
	}
}

func TestWatchNilSinkReturnsImmediately(t *testing.T) {
	if err := Watch(context.Background(), nil, opencodeSpec(), nil); err != nil {
		t.Fatalf("Watch with nil sink should return nil, got %v", err)
	}
}

func TestWatchRetriesUntilCancelled(t *testing.T) {
	orig := watchReconnectPolicy
	watchReconnectPolicy = reconnectPolicy{
		fastRetries:  100,
		backoffStart: time.Millisecond,
		backoffMax:   time.Millisecond,
		longLived:    0,
		jitter:       func(d time.Duration) time.Duration { return d },
	}
	defer func() { watchReconnectPolicy = orig }()

	var attempts atomic.Int32
	attempted := make(chan struct{}, 8)
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{})
	sb.(*msbtest.MockSandbox).FSValue_ = msbtest.NewTestFS(
		map[string][]byte{guest.HelperPath: []byte("helper")},
	)
	sb.(*msbtest.MockSandbox).ExecStreamFn = func(
		context.Context, string, []string, msb.ExecRequest,
	) (msb.StreamHandle, error) {
		attempts.Add(1)
		select {
		case attempted <- struct{}{}:
		default:
		}
		return nil, errors.New("helper failed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Watch(ctx, SandboxStreamOpener{Sandbox: sb}, opencodeSpec(), &recordBackend{}) }()

	for range 5 {
		select {
		case <-attempted:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for 5 reconnect attempts")
		}
	}
	cancel()
	err := <-done
	if err == nil {
		t.Fatal("expected a compound error after drops")
	}
	if !strings.Contains(err.Error(), "dropped") ||
		strings.Contains(err.Error(), "attempt 0: ") ||
		!strings.Contains(err.Error(), "attempt 1: ") || !strings.Contains(err.Error(), "attempt 2: ") {
		t.Errorf("error = %v, want the drops numbered from attempt 1", err)
	}
	if attempts.Load() < 5 {
		t.Errorf("expected >=5 attempts before cancel, got %d", attempts.Load())
	}
}

// fakeWatchClock is a self-advancing watchClockSource: wait moves the clock
// forward by the backoff instead of blocking, so a test measures the reconnect
// gaps without waiting them out. now reads the current instant; the test can
// advance it by hand to simulate a connection held open past longLived.
type fakeWatchClock struct {
	mu      sync.Mutex
	current time.Time
}

func (c *fakeWatchClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current
}

func (c *fakeWatchClock) wait(ctx context.Context, d time.Duration) bool {
	c.advance(d)
	return ctx.Err() == nil
}

func (c *fakeWatchClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.current = c.current.Add(d)
}

func TestWatchBackoffResetsAfterLongLived(t *testing.T) {
	// longLived must sit well above a failing call's latency and well below the
	// time the long-lived connection is held: a failing call that takes longer
	// than longLived looks long-lived and would wrongly reset the backoff,
	// skipping the wait this test measures.
	//
	// The reset is a strict comparison, so a connection held for exactly
	// longLived is not long-lived and must not reset the backoff.
	cases := []struct {
		name      string
		held      time.Duration
		wantReset bool
	}{
		{"held past longLived", 250 * time.Millisecond, true},
		{"held exactly longLived", 100 * time.Millisecond, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gapBackoff, gapAfterReset := longLivedBackoffGaps(t, tc.held)
			if reset := gapAfterReset < gapBackoff; reset != tc.wantReset {
				t.Errorf("backoff reset = %v, want %v (gapBackoff=%v gapAfterReset=%v)",
					reset, tc.wantReset, gapBackoff, gapAfterReset)
			}
		})
	}
}

// longLivedBackoffGaps drives a watch through three fast failures and then a
// long-lived connection held for exactly held, and returns the reconnect gap
// before that connection and the one after it. The backoff is reset only when
// held exceeds longLived, making the second gap the fast reconnection, smaller
// than the first.
func longLivedBackoffGaps(t *testing.T, held time.Duration) (gapBackoff, gapAfterReset time.Duration) {
	t.Helper()
	orig := watchReconnectPolicy
	watchReconnectPolicy = reconnectPolicy{
		fastRetries:  2,
		backoffStart: time.Second,
		backoffMax:   4 * time.Second,
		longLived:    100 * time.Millisecond,
		jitter:       func(d time.Duration) time.Duration { return d },
	}
	defer func() { watchReconnectPolicy = orig }()

	clock := &fakeWatchClock{current: time.Unix(0, 0)}
	origClock := watchClock
	watchClock = watchClockSource{now: clock.now, wait: clock.wait}
	defer func() { watchClock = origClock }()

	release := make(chan struct{})
	invoked := make(chan time.Time, 8)
	var call int
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{})
	sb.(*msbtest.MockSandbox).ExecStreamFn = func(
		context.Context, string, []string, msb.ExecRequest,
	) (msb.StreamHandle, error) {
		invoked <- clock.now()
		call++
		switch {
		case call <= 3:
			return failHandle{}, nil
		case call == 4:
			// Long-lived connection: held open for held, then drops.
			return &gateHandle{release: release, event: msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 0}}, nil
		default:
			// The reconnect after the drop stays open until the test cancels.
			return &streamStub{}, nil
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Watch(ctx, SandboxStreamOpener{Sandbox: sb}, opencodeSpec(), &recordBackend{}) }()

	// Record each OpenStream invocation time as it happens.
	var times []time.Time
	record := func(when string) time.Time {
		select {
		case ts := <-invoked:
			times = append(times, ts)
			return ts
		case <-time.After(2 * time.Second):
			t.Fatalf("timeout waiting for %s invocation", when)
			return time.Time{}
		}
	}
	record("call 1")
	record("call 2")
	record("call 3")
	record("call 4") // long-lived connection now being held
	clock.advance(held)
	close(release)
	record("call 5") // reconnect after the long-lived drop
	cancel()
	<-done

	if len(times) != 5 {
		t.Fatalf("expected 5 invocations, got %d", len(times))
	}
	// gap(3->4) reflects backoffStart after the 3rd consecutive failure.
	gapBackoff = times[3].Sub(times[2])
	gapAfterReset = times[4].Sub(times[3])
	return gapBackoff, gapAfterReset
}

// TestWatchStopsDuringReconnectBackoff pins that cancelling the context while
// Watch waits out a reconnect backoff ends the watch. Jitter fires just before
// the wait and cancels the context, so the cancellation lands inside the wait
// rather than racing an immediate reconnect. The stream is opened exactly once:
// a watch that continued past the cancelled wait would reconnect and open it
// again.
func TestWatchStopsDuringReconnectBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	orig := watchReconnectPolicy
	watchReconnectPolicy = reconnectPolicy{
		fastRetries:  0,
		backoffStart: time.Hour,
		backoffMax:   time.Hour,
		longLived:    time.Hour,
		jitter: func(d time.Duration) time.Duration {
			cancel()
			return d
		},
	}
	defer func() { watchReconnectPolicy = orig }()

	var opened atomic.Int32
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{})
	sb.(*msbtest.MockSandbox).ExecStreamFn = func(
		context.Context, string, []string, msb.ExecRequest,
	) (msb.StreamHandle, error) {
		opened.Add(1)
		return failHandle{}, nil
	}
	err := Watch(ctx, SandboxStreamOpener{Sandbox: sb}, opencodeSpec(), &recordBackend{})
	if err == nil || !strings.Contains(err.Error(), "dropped") {
		t.Fatalf("Watch() error = %v, want a drop summary", err)
	}
	if got := opened.Load(); got != 1 {
		t.Fatalf("OpenStream opened %d times after cancel during backoff, want exactly 1", got)
	}
}

func TestWatchDrivesBackend(t *testing.T) {
	stream := &streamStub{
		events: []msb.StreamEvent{
			{Kind: msb.StreamEventStdout, Data: sseBlock("message.part.updated")},
			{Kind: msb.StreamEventStdout, Data: sseBlock("session.idle")},
		},
	}
	backend := &recordBackend{notify: make(chan struct{}, 4)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- Watch(ctx, &stubStreams{handle: stream}, opencodeSpec(), backend) }()

	// Wait for the done notification, then stop the watcher.
	select {
	case <-backend.notify:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the done notification")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Watch() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Watch did not return after cancel")
	}
	if backend.count() != 1 || backend.notification().Trigger != TriggerDone {
		t.Fatalf("expected one done notification, got %+v", backend.got)
	}
}

func TestWatchDedupClearsOnBusy(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stream := &streamStub{
		events: []msb.StreamEvent{
			{Kind: msb.StreamEventStdout, Data: sseBlockFor("message.part.updated", "ses_A")}, // busy
			{Kind: msb.StreamEventStdout, Data: sseBlockFor("session.idle", "ses_A")},         // done -> notify
			{Kind: msb.StreamEventStdout, Data: sseBlockFor("message.part.updated", "ses_A")}, // busy -> clear claim
			{Kind: msb.StreamEventStdout, Data: sseBlockFor("session.idle", "ses_A")},         // done -> notify again
		},
	}
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{ExecStreamHandle_: stream})
	inner := &recordBackend{notify: make(chan struct{}, 4)}
	dedup := NewDedup("watchslug-a", StateClaimer{}, allTriggersOn(), inner)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- Watch(ctx, SandboxStreamOpener{Sandbox: sb}, opencodeSpec(), dedup) }()

	for range 2 {
		select {
		case <-inner.notify:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for 2 notifications")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Watch() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Watch did not return after cancel")
	}
	if inner.count() != 2 {
		t.Fatalf("expected 2 notifications after clear-on-busy, got %d", inner.count())
	}
}

func TestWatchReconnectsOnStreamExit(t *testing.T) {
	origPolicy := watchReconnectPolicy
	defer func() { watchReconnectPolicy = origPolicy }()
	watchReconnectPolicy = reconnectPolicy{
		fastRetries:  100,
		backoffStart: time.Millisecond,
		backoffMax:   time.Millisecond,
		longLived:    0,
		jitter:       func(d time.Duration) time.Duration { return d },
	}

	var attempts atomic.Int32
	secondAttempt := make(chan struct{})
	spec := opencodeSpec()
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{})
	sb.(*msbtest.MockSandbox).ExecStreamFn = func(
		_ context.Context, command string, args []string, _ msb.ExecRequest,
	) (msb.StreamHandle, error) {
		n := attempts.Add(1)
		if command != guest.HelperPath {
			t.Errorf("ExecStream command = %q, want %q", command, guest.HelperPath)
		}
		if diff := cmp.Diff([]string{"sse", spec.StreamRequest.URL}, args); diff != "" {
			t.Errorf(
				"ExecStream args = %v, want %v (-want +got):\n%s",
				args,
				[]string{"sse", spec.StreamRequest.URL},
				diff,
			)
		}
		var events []msb.StreamEvent
		if n == 1 {
			// busy then idle so the tracker fires "done" on the first attempt.
			events = append(events,
				msb.StreamEvent{Kind: msb.StreamEventStdout, Data: sseBlock("message.part.updated")},
				msb.StreamEvent{Kind: msb.StreamEventStdout, Data: sseBlock("session.idle")},
			)
		}
		events = append(events, msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 0})
		if n == 2 {
			close(secondAttempt)
		}
		return &streamStub{events: events}, nil
	}
	backend := &recordBackend{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-secondAttempt
		cancel()
	}()
	streams := SandboxStreamOpener{Sandbox: sb}
	if err := Watch(ctx, streams, spec, backend); err != nil && !strings.Contains(err.Error(), "dropped") {
		t.Fatalf("Watch() error = %v", err)
	}
	if attempts.Load() < 2 {
		t.Errorf("expected reconnect (>=2 OpenStream calls), got %d", attempts.Load())
	}
	if backend.count() != 1 || backend.notification().Trigger != TriggerDone {
		t.Fatalf("expected one done notification, got %+v", backend.got)
	}
}

func TestWatchOnceSeedsChildrenFromListRequest(t *testing.T) {
	seedRequest := guest.HTTPRequest{
		Method:       http.MethodGet,
		URL:          "http://127.0.0.1:4096/api/session",
		Timeout:      30 * time.Second,
		FailOnStatus: true,
	}
	spec := opencodeSpec()
	spec.SessionList = agent.NewSessionList(seedRequest, func(payload []byte) []agent.SessionRef {
		if string(payload) != `{"data":[{"id":"ses_child","parentID":"ses_top"}]}` {
			t.Errorf("SessionListParse got %q", payload)
		}
		return []agent.SessionRef{{ID: "ses_child", ParentID: "ses_top"}}
	})
	stream := &streamStub{events: []msb.StreamEvent{
		{Kind: msb.StreamEventStdout, Data: sseBlockFor("message.part.updated", "ses_child")},
		{Kind: msb.StreamEventStdout, Data: sseBlockFor("session.idle", "ses_child")},
		{Kind: msb.StreamEventExited, ExitCode: 0},
	}}
	execCalls := &[]string{}
	shellCalls := &[]string{}
	sb := &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(seedRequest): msbtest.NewTestResult(
				true, 0, `{"data":[{"id":"ses_child","parentID":"ses_top"}]}`, "", nil,
			),
		},
		ExecCalls:         execCalls,
		ShellCalls:        shellCalls,
		ExecStreamHandle_: stream,
	}
	backend := &recordBackend{}
	// The scripted StreamEventExited ends the stream with an error; the
	// assertion is on notifications, not the error.
	_ = watchOnce(context.Background(), SandboxStreamOpener{Sandbox: sb}, NewTracker(spec), backend, spec)
	if backend.count() != 0 {
		t.Fatalf("seeded child notified: %+v", backend.got)
	}
	if len(*execCalls) != 1 || (*execCalls)[0] != guesthelpertest.ExecKey(seedRequest) {
		t.Errorf("Exec calls = %v, want [%s]", *execCalls, guesthelpertest.ExecKey(seedRequest))
	}
	if len(*shellCalls) != 0 {
		t.Errorf("Shell calls = %v, want none", *shellCalls)
	}
}

func TestWatchOnceSeedHelperErrorDoesNotBlockNotifications(t *testing.T) {
	seedRequest := guest.HTTPRequest{Method: http.MethodGet, URL: "http://127.0.0.1:4096/api/session"}
	spec := opencodeSpec()
	spec.SessionList = agent.NewSessionList(seedRequest, func([]byte) []agent.SessionRef {
		t.Fatal("SessionListParse ran despite the helper error")
		return nil
	})
	execCalls := &[]string{}
	shellCalls := &[]string{}
	sb := &recordingExecErrorSandbox{
		MockSandbox: &msbtest.MockSandbox{
			FSValue_:          msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")}),
			ShellCalls:        shellCalls,
			ExecStreamHandle_: seedFailureStream(),
		},
		execCalls: execCalls,
	}
	assertOneDoneNotification(t, SandboxStreamOpener{Sandbox: sb}, execCalls, shellCalls, spec)
}

// A seed request whose helper exits non-zero (a non-2xx status fails the
// request) is a Do error and must not block the stream either.
func TestWatchOnceSeedNonSuccessDoesNotBlockNotifications(t *testing.T) {
	seedRequest := guest.HTTPRequest{
		Method:       http.MethodGet,
		URL:          "http://127.0.0.1:4096/api/session",
		FailOnStatus: true,
	}
	spec := opencodeSpec()
	spec.SessionList = agent.NewSessionList(seedRequest, func([]byte) []agent.SessionRef {
		t.Fatal("SessionListParse ran despite the rejected response")
		return nil
	})
	execCalls := &[]string{}
	shellCalls := &[]string{}
	sb := &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(seedRequest): msbtest.NewTestResult(
				false, guest.ExitHTTPStatus, "", "status rejected", nil,
			),
		},
		ExecCalls:         execCalls,
		ShellCalls:        shellCalls,
		ExecStreamHandle_: seedFailureStream(),
	}
	assertOneDoneNotification(t, SandboxStreamOpener{Sandbox: sb}, execCalls, shellCalls, spec)
}

// A body the parser cannot read yields no child IDs; that must not block the
// stream, and the empty seed must not suppress the top-level session.
func TestWatchOnceSeedUnparsableDoesNotBlockNotifications(t *testing.T) {
	seedRequest := guest.HTTPRequest{Method: http.MethodGet, URL: "http://127.0.0.1:4096/api/session"}
	spec := opencodeSpec()
	spec.SessionList = agent.NewSessionList(seedRequest, func([]byte) []agent.SessionRef { return nil })
	execCalls := &[]string{}
	shellCalls := &[]string{}
	sb := &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(seedRequest): msbtest.NewTestResult(true, 0, "not json", "", nil),
		},
		ExecCalls:         execCalls,
		ShellCalls:        shellCalls,
		ExecStreamHandle_: seedFailureStream(),
	}
	assertOneDoneNotification(t, SandboxStreamOpener{Sandbox: sb}, execCalls, shellCalls, spec)
}

// recordingExecErrorSandbox records the Exec key and fails it, so a test can
// prove the seed helper request ran while the helper invocation itself failed.
type recordingExecErrorSandbox struct {
	*msbtest.MockSandbox

	execCalls *[]string
}

func (s *recordingExecErrorSandbox) Exec(
	_ context.Context, command string, args []string, _ msb.ExecRequest,
) (msb.ShellResult, error) {
	*s.execCalls = append(*s.execCalls, command+" "+strings.Join(args, " "))
	return nil, errors.New("boom")
}

// TestReconnectResetsChildLiveness pins the reconnect invariant: a child left
// live before a stream drop must not suppress the main session's done after the
// watcher reconnects, because a fresh stream has no replay of the child's
// settlement. The tracker is reused across the reconnect, exactly as Watch does.
func TestReconnectResetsChildLiveness(t *testing.T) {
	spec := opencode2Spec()
	tr := NewTracker(spec)
	tr.Handle(agent.StreamEvent{Type: sessionCreated, SessionID: "ses_root", Title: "root"})
	tr.Handle(agent.StreamEvent{Type: sessionCreated, SessionID: "ses_child", ParentID: "ses_root"})
	tr.Handle(agent.StreamEvent{Type: execStarted, SessionID: "ses_child"}) // child live

	stream := &queuedHandle{events: []msb.StreamEvent{
		{Kind: msb.StreamEventStdout, Data: sseBlockFor(execStarted, "ses_root")},
		{Kind: msb.StreamEventStdout, Data: sseBlockFor(execSucceeded, "ses_root")},
		{Kind: msb.StreamEventExited, ExitCode: 0},
	}}
	backend := &recordBackend{}
	_ = watchOnce(context.Background(), &stubStreams{handle: stream}, tr, backend, spec)

	if backend.count() != 1 {
		t.Fatalf("notifications after reconnect = %+v, want exactly one", backend.got)
	}
	got := backend.notification()
	if got.Trigger != TriggerDone || len(got.DoneReasons) != 0 {
		t.Fatalf("done after reconnect = %+v, want a plain done (the stale child was reset)", got)
	}
	if got.Title != "agents-sandbox: agent done" || got.Body != "in session 'root'" {
		t.Fatalf("message = %q / %q, want the plain done for the root", got.Title, got.Body)
	}
}

// TestReconnectClearsRunningShells pins the other half of the reset: a
// background shell left running across a drop no longer claims
// DoneCommandsRunning on the reconnected stream's done.
func TestReconnectClearsRunningShells(t *testing.T) {
	spec := opencode2Spec()
	tr := NewTracker(spec)
	tr.Handle(agent.StreamEvent{Type: sessionCreated, SessionID: "ses_root", Title: "root"})
	tr.Handle(agent.StreamEvent{Type: shellStarted, SessionID: "ses_root", ShellID: "sh_1", ShellBackground: true})

	stream := &queuedHandle{events: []msb.StreamEvent{
		{Kind: msb.StreamEventStdout, Data: sseBlockFor(execStarted, "ses_root")},
		{Kind: msb.StreamEventStdout, Data: sseBlockFor(execSucceeded, "ses_root")},
		{Kind: msb.StreamEventExited, ExitCode: 0},
	}}
	backend := &recordBackend{}
	_ = watchOnce(context.Background(), &stubStreams{handle: stream}, tr, backend, spec)

	if backend.count() != 1 {
		t.Fatalf("notifications after reconnect = %+v, want exactly one", backend.got)
	}
	if got := backend.notification(); len(got.DoneReasons) != 0 ||
		got.Title != "agents-sandbox: agent done" {
		t.Fatalf("done after reconnect = %+v, want a plain done (the stale shell was cleared)", got)
	}
}

// TestWatchOnceReportsCleanStreamEnd verifies a stream that ends cleanly is
// reported as a drop reason so Watch reconnects; unlike an exit code or a read
// error, a clean end is not an error in itself.
func TestWatchOnceReportsCleanStreamEnd(t *testing.T) {
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{ExecStreamHandle_: eofStreamHandle{}})
	spec := opencodeSpec()

	err := watchOnce(context.Background(), SandboxStreamOpener{Sandbox: sb}, NewTracker(spec), &recordBackend{}, spec)
	if err == nil || err.Error() != "stream ended cleanly" {
		t.Fatalf("watchOnce() error = %v, want %q", err, "stream ended cleanly")
	}
}

// TestHandleEventSameStepInputRequestsBothNotify drives the full path for the
// v2 gap: two approvals asked back to back in one step, with no step boundary
// between them. The first request claims the input token; the second carries a
// distinct envelope id, claims its own token, and notifies too.
func TestHandleEventSameStepInputRequestsBothNotify(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	sink := &sharedSink{}
	dedup := NewDedup("dedupinturn-b", StateClaimer{}, allTriggersOn(), sink)
	tr := NewTracker(opencode2Spec())
	sid := "ses_top"

	handleEvent(tr, dedup, agent.StreamEvent{Type: "session.execution.started", SessionID: sid})
	handleEvent(tr, dedup, agent.StreamEvent{Type: "permission.asked", SessionID: sid, EventID: "evt_1"})
	handleEvent(tr, dedup, agent.StreamEvent{Type: "permission.asked", SessionID: sid, EventID: "evt_2"})

	if sink.count() != 2 {
		t.Fatalf("expected both same-step input requests to notify, got %d", sink.count())
	}
}

// TestHandleEventRepeatedInputEventNotifiesOnce is the other direction: the
// same envelope id (a replayed event) claims the same token and notifies once.
func TestHandleEventRepeatedInputEventNotifiesOnce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	sink := &sharedSink{}
	dedup := NewDedup("dedupinturn-c", StateClaimer{}, allTriggersOn(), sink)
	tr := NewTracker(opencode2Spec())
	sid := "ses_top"

	handleEvent(tr, dedup, agent.StreamEvent{Type: "session.execution.started", SessionID: sid})
	handleEvent(tr, dedup, agent.StreamEvent{Type: "permission.asked", SessionID: sid, EventID: "evt_1"})
	handleEvent(tr, dedup, agent.StreamEvent{Type: "permission.asked", SessionID: sid, EventID: "evt_1"})

	if sink.count() != 1 {
		t.Fatalf("expected a repeat of the same input event to notify once, got %d", sink.count())
	}
}

// TestDedupGatedDoneDoesNotSpendClaim pins that a done the trigger config
// disables is dropped before claiming, so the later genuinely-quiet done still
// alerts. The sequence has no root busy event between the two dones (models a
// missed busy after a stream gap): with the old claim-before-gate order the
// classified done spent the (root, done) token and the quiet done was swallowed.
func TestDedupGatedDoneDoesNotSpendClaim(t *testing.T) {
	sink := &sharedSink{}
	cfg := Config{OnDone: true, OnInput: true}
	gated := &compositeBackend{cfg: cfg, parts: []Backend{sink}}
	dedup := NewDedup("quietdone-a", alwaysClaimer{}, cfg, gated)
	tr := NewTracker(opencode2Spec())
	const root = "ses_root"

	events := []agent.StreamEvent{
		{Type: execStarted, SessionID: root},                           // root busy
		{Type: sessionCreated, SessionID: "ses_child", ParentID: root}, // child linked
		{Type: execStarted, SessionID: "ses_child"},                    // child live
		{Type: execSucceeded, SessionID: root},                         // classified done: gated, must not claim
		{Type: execSucceeded, SessionID: "ses_child"},                  // child settles
		{Type: "permission.asked", SessionID: root, EventID: "evt_1"},  // input -> delivered
		{Type: execSucceeded, SessionID: root},                         // quiet done -> delivered
	}
	for _, e := range events {
		handleEvent(tr, dedup, e)
	}

	if sink.count() != 2 {
		t.Fatalf("delivered %d notifications, want the input and the quiet done: %+v", sink.count(), sink.got)
	}
	if got := sink.got[1]; got.Trigger != TriggerDone || len(got.DoneReasons) != 0 {
		t.Fatalf("second delivery = %+v, want a plain done", got)
	}
}

func TestParseSSEBlockDelegatesToSpecParse(t *testing.T) {
	var seen []byte
	parse := func(payload []byte) (agent.StreamEvent, bool) {
		seen = payload
		return agent.StreamEvent{Type: "x"}, true
	}
	got, ok := parseSSEBlock(parse, []string{"event: ping", "data:  {\"a\":1}  "})
	if !ok || got.Type != "x" {
		t.Fatalf("got %+v ok=%v, want delegated event", got, ok)
	}
	if string(seen) != `{"a":1}` {
		t.Errorf("parse payload = %q, want trimmed data line", seen)
	}
	if _, ok := parseSSEBlock(parse, []string{"event: ping", ": comment"}); ok {
		t.Error("a block with no data line must not be an event")
	}
}

func TestSandboxStreamOpenerDelegatesTypedRequests(t *testing.T) {
	handle := &streamStub{}
	streamRequest := guest.HTTPRequest{
		Method:  http.MethodGet,
		URL:     "http://127.0.0.1:4096/api/event",
		Header:  http.Header{"Authorization": {"Basic x"}},
		Timeout: 5 * time.Second,
	}
	seedRequest := guest.HTTPRequest{
		Method:       http.MethodGet,
		URL:          "http://127.0.0.1:4096/api/session",
		Header:       http.Header{"Authorization": {"Basic x"}},
		Timeout:      30 * time.Second,
		FailOnStatus: true,
	}
	const seedBody = `{"data":[]}`
	shellCalls := &[]string{}
	execCalls := &[]string{}
	var streamCmd string
	var streamArgs []string
	sb := &msbtest.MockSandbox{
		ShellCalls:      shellCalls,
		ShellStreamCmds: shellCalls,
		ExecCalls:       execCalls,
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(seedRequest): msbtest.NewTestResult(true, 0, seedBody, "", nil),
		},
		ExecStreamFn: func(
			_ context.Context, command string, args []string, _ msb.ExecRequest,
		) (msb.StreamHandle, error) {
			streamCmd = command
			streamArgs = args
			return handle, nil
		},
	}
	streams := SandboxStreamOpener{Sandbox: sb}

	got, err := streams.OpenStream(context.Background(), streamRequest)
	if err != nil || got == nil {
		t.Fatalf("OpenStream() = %v, %v, want a live handle", got, err)
	}
	wantArgs := []string{
		"sse", "--header", "Authorization: Basic x", "--timeout", "5s", streamRequest.URL,
	}
	if streamCmd != guest.HelperPath || cmp.Diff(wantArgs, streamArgs) != "" {
		t.Errorf(
			"ExecStream got %q %v, want %q %v (-want +got):\n%s",
			streamCmd,
			streamArgs,
			guest.HelperPath,
			wantArgs,
			cmp.Diff(wantArgs, streamArgs),
		)
	}

	payload, err := streams.Do(context.Background(), seedRequest)
	if err != nil || string(payload) != seedBody {
		t.Fatalf("Do() = %q, %v, want %q", payload, err, seedBody)
	}
	if want := guesthelpertest.ExecKey(seedRequest); len(*execCalls) != 1 || (*execCalls)[0] != want {
		t.Errorf("Exec calls = %v, want [%s]", *execCalls, want)
	}
	if len(*shellCalls) != 0 {
		t.Errorf("Shell/ShellStream calls = %v, want none", *shellCalls)
	}
}

func TestSandboxStreamOpenerPropagatesErrors(t *testing.T) {
	boom := errors.New("boom")
	shellCalls := &[]string{}
	sb := &msbtest.MockSandbox{
		FSValue_:   msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")}),
		ShellCalls: shellCalls,
		ExecErr:    boom,
		ExecCalls:  &[]string{},
		ExecStreamFn: func(context.Context, string, []string, msb.ExecRequest) (msb.StreamHandle, error) {
			return nil, boom
		},
	}
	streams := SandboxStreamOpener{Sandbox: sb}

	if _, err := streams.OpenStream(
		context.Background(), guest.HTTPRequest{URL: "http://127.0.0.1:4096/api/event"},
	); !errors.Is(err, boom) {
		t.Errorf("OpenStream() error = %v, want %v", err, boom)
	}
	if _, err := streams.Do(
		context.Background(), guest.HTTPRequest{URL: "http://127.0.0.1:4096/api/session"},
	); !errors.Is(err, boom) {
		t.Errorf("Do() error = %v, want %v", err, boom)
	}
	if len(*shellCalls) != 0 {
		t.Errorf("Shell calls = %v, want none", *shellCalls)
	}
}

// TestStreamReader pins how a shell stream becomes an io.Reader: stdout is
// read across calls in pieces as small as the caller's buffer, stderr is
// skipped, an exited or failed stream ends the read with an error naming it, and
// a receive error is returned as is.
func TestStreamReader(t *testing.T) {
	recvFailed := errors.New("recv failed")
	cases := []struct {
		name    string
		events  []msb.StreamEvent
		recvErr error
		bufSize int
		want    string
		wantErr func(error) bool
	}{
		{
			name:    "stdout in pieces",
			events:  []msb.StreamEvent{{Kind: msb.StreamEventStdout, Data: []byte("abcdef")}},
			recvErr: io.EOF,
			bufSize: 2,
			want:    "abcdef",
			wantErr: func(err error) bool { return errors.Is(err, io.EOF) },
		},
		{
			name: "stderr skipped",
			events: []msb.StreamEvent{
				{Kind: msb.StreamEventStderr, Data: []byte("noise")},
				{Kind: msb.StreamEventStdout, Data: []byte("hello")},
			},
			recvErr: recvFailed,
			bufSize: 16,
			want:    "hello",
			wantErr: func(err error) bool { return errors.Is(err, recvFailed) },
		},
		{
			name:    "exited",
			events:  []msb.StreamEvent{{Kind: msb.StreamEventExited, ExitCode: 3}},
			bufSize: 16,
			wantErr: func(err error) bool { return err != nil && err.Error() == "stream exited with code 3" },
		},
		{
			name:    "failed",
			events:  []msb.StreamEvent{{Kind: msb.StreamEventFailed}},
			bufSize: 16,
			wantErr: func(err error) bool { return err != nil && err.Error() == "stream failed" },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &streamReader{ctx: context.Background(), handle: &queuedHandle{events: tc.events, err: tc.recvErr}}
			buf := make([]byte, tc.bufSize)
			var got strings.Builder
			var err error
			for {
				var n int
				n, err = r.Read(buf)
				got.Write(buf[:n])
				if err != nil {
					break
				}
			}
			if got.String() != tc.want || !tc.wantErr(err) {
				t.Errorf("read %q, ended with %v; want %q", got.String(), err, tc.want)
			}
		})
	}
}

func TestDropSummaryBounded(t *testing.T) {
	s := &dropSummary{}
	for i := 1; i <= 10; i++ {
		s.record(i, "reason")
	}
	if s.count != 10 {
		t.Fatalf("count = %d, want 10", s.count)
	}
	if len(s.first) != summaryFirstDrops {
		t.Fatalf("first len = %d, want %d", len(s.first), summaryFirstDrops)
	}
	err := s.err()
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"dropped 10 times", "attempt 10: reason", "7 more"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err.Error(), want)
		}
	}
}

func TestDropSummaryNilWhenNoDrops(t *testing.T) {
	if err := (&dropSummary{}).err(); err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
}

// sseBlockFor builds an SSE block carrying a sessionID, so dedup is exercised.
func sseBlockFor(typ, sessionID string) []byte {
	return []byte(
		"data: {\"directory\":\"/workspace\",\"project\":\"p\",\"payload\":{\"id\":\"evt\",\"type\":\"" + typ + "\",\"properties\":{\"sessionID\":\"" + sessionID + "\"}}}\n\n",
	)
}

// sseBlock wraps typ in the envelope shape opencode's /global/event stream
// emits: a single data line whose type lives under payload.type.
func sseBlock(typ string) []byte {
	return []byte(
		"data: {\"directory\":\"/workspace\",\"project\":\"cb78d2f0026e9b81b438a362c1fc4dd57422a98d\",\"payload\":{\"id\":\"evt\",\"type\":\"" + typ + "\",\"properties\":{}}}\n\n",
	)
}

// seedFailureStream is a top-level turn whose only notification is the closing
// done, so any test asserting exactly one TriggerDone notification proves a
// failed seed did not block the stream.
func seedFailureStream() *streamStub {
	return &streamStub{events: []msb.StreamEvent{
		{Kind: msb.StreamEventStdout, Data: sseBlockFor("message.part.updated", "ses_top")},
		{Kind: msb.StreamEventStdout, Data: sseBlockFor("session.idle", "ses_top")},
		{Kind: msb.StreamEventExited, ExitCode: 0},
	}}
}

func assertOneDoneNotification(
	t *testing.T,
	streams StreamOpener,
	execCalls *[]string,
	shellCalls *[]string,
	spec agent.EventStreamSpec,
) {
	t.Helper()
	backend := &recordBackend{}
	_ = watchOnce(context.Background(), streams, NewTracker(spec), backend, spec)
	if want := guesthelpertest.ExecKey(spec.SessionList.Request()); len(*execCalls) != 1 || (*execCalls)[0] != want {
		t.Fatalf("expected the seed helper request to run, got %v want [%s]", *execCalls, want)
	}
	if len(*shellCalls) != 0 {
		t.Fatalf("Shell calls = %v, want none", *shellCalls)
	}
	if backend.count() != 1 || backend.notification().Trigger != TriggerDone {
		t.Fatalf("expected one done notification despite seed failure, got %+v", backend.got)
	}
}

// TestWatchOnceReportsWhyTheStreamEnded pins the reason a stream drop carries:
// a stream that cannot be opened or read keeps its cause, a cancelled watch is
// not a drop.
func TestWatchOnceReportsWhyTheStreamEnded(t *testing.T) {
	spec := opencodeSpec()
	readFailed := errors.New("read failed")
	t.Run("read failure", func(t *testing.T) {
		streams := &stubStreams{handle: &queuedHandle{err: readFailed}}
		err := watchOnce(context.Background(), streams, NewTracker(spec), &recordBackend{}, spec)
		if !errors.Is(err, readFailed) || !strings.Contains(err.Error(), "reading stream") {
			t.Fatalf("watchOnce() error = %v, want the read failure wrapping %v", err, readFailed)
		}
	})
	t.Run("open failure", func(t *testing.T) {
		openFailed := errors.New("open failed")
		sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{
			ExecStreamFn: func(context.Context, string, []string, msb.ExecRequest) (msb.StreamHandle, error) {
				return nil, openFailed
			},
		})
		sb.(*msbtest.MockSandbox).FSValue_ = msbtest.NewTestFS(
			map[string][]byte{guest.HelperPath: []byte("helper")},
		)
		err := watchOnce(
			context.Background(),
			SandboxStreamOpener{Sandbox: sb},
			NewTracker(spec),
			&recordBackend{},
			spec,
		)
		if !errors.Is(err, openFailed) || !strings.Contains(err.Error(), "opening stream") {
			t.Fatalf("watchOnce() error = %v, want the open failure wrapping %v", err, openFailed)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		streams := &stubStreams{handle: &queuedHandle{err: readFailed}}
		if err := watchOnce(ctx, streams, NewTracker(spec), &recordBackend{}, spec); err != nil {
			t.Fatalf("watchOnce() on a cancelled watch = %v, want nil", err)
		}
	})
}

// TestDropSummaryAtTheBound pins that exactly summaryFirstDrops drops are all
// listed with no "more" marker, and that the elapsed time runs from the first
// drop.
func TestDropSummaryAtTheBound(t *testing.T) {
	s := &dropSummary{}
	for i := 1; i <= summaryFirstDrops; i++ {
		s.record(i, "reason")
	}
	err := s.err()
	if err == nil || strings.Contains(err.Error(), "more") || !strings.Contains(err.Error(), "over 0s") ||
		!strings.Contains(err.Error(), fmt.Sprintf("dropped %d times", summaryFirstDrops)) {
		t.Fatalf("summary = %v, want %d drops over 0s with no more marker", err, summaryFirstDrops)
	}
	for i := 1; i <= summaryFirstDrops; i++ {
		if !strings.Contains(err.Error(), fmt.Sprintf("attempt %d: reason", i)) {
			t.Errorf("summary = %v, want attempt %d listed", err, i)
		}
	}
}

// busyRecorder is a sink that records the sessions it is told are busy.
type busyRecorder struct {
	recordBackend

	busy []string
}

func (b *busyRecorder) SessionBusy(sessionID string) { b.busy = append(b.busy, sessionID) }

// TestHandleEventReleasesClaimsOnlyForBusySessions pins that a busy event with
// a session tells a dedup sink the session is busy again, and that a busy event
// without a session or any other event does not.
func TestHandleEventReleasesClaimsOnlyForBusySessions(t *testing.T) {
	tracker := NewTracker(opencodeSpec())
	sink := &busyRecorder{}
	handleEvent(tracker, sink, agent.StreamEvent{Type: "message.part.updated"})
	handleEvent(tracker, sink, agent.StreamEvent{Type: "session.idle", SessionID: "ses_1"})
	handleEvent(tracker, sink, agent.StreamEvent{Type: "message.part.updated", SessionID: "ses_1"})
	if diff := cmp.Diff([]string{"ses_1"}, sink.busy, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("busy sessions = %v, want only ses_1 from its busy event (-want +got):\n%s", sink.busy, diff)
	}
}

// TestWatchOnceReadsLongEventLines pins that an event line longer than the
// scanner's default 64 KiB token is still read, so a large payload does not end
// the stream.
func TestWatchOnceReadsLongEventLines(t *testing.T) {
	spec := opencodeSpec()
	pad := strings.Repeat("x", 100*1024)
	long := "data: {\"payload\":{\"type\":\"session.idle\",\"properties\":{\"sessionID\":\"ses_1\"},\"pad\":\"" + pad + "\"}}\n\n"
	stream := &queuedHandle{
		events: []msb.StreamEvent{
			{Kind: msb.StreamEventStdout, Data: sseBlockFor("message.part.updated", "ses_1")},
			{Kind: msb.StreamEventStdout, Data: []byte(long)},
		},
		err: io.EOF,
	}
	sink := &recordBackend{}
	err := watchOnce(context.Background(), &stubStreams{handle: stream}, NewTracker(spec), sink, spec)
	if err == nil || err.Error() != "stream ended cleanly" {
		t.Fatalf("watchOnce() = %v, want the stream read to its end", err)
	}
	if sink.count() != 1 {
		t.Errorf("notifications = %d, want the done from the long event", sink.count())
	}
}
