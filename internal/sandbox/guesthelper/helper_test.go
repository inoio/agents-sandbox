package guesthelper_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

type recordedExec struct {
	command string
	args    []string
	req     msb.ExecRequest
}

type recordingSandbox struct {
	*msbtest.MockSandbox

	execCalls    []recordedExec
	streamCalls  []recordedExec
	execResult   msb.ShellResult
	execErr      error
	streamHandle msb.StreamHandle
	streamErr    error
}

func newRecordingSandbox() *recordingSandbox {
	return &recordingSandbox{MockSandbox: &msbtest.MockSandbox{}}
}

func (s *recordingSandbox) Exec(
	_ context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	s.execCalls = append(s.execCalls, recordedExec{
		command: command,
		args:    append([]string(nil), args...),
		req:     req,
	})
	if s.execErr != nil {
		return nil, s.execErr
	}
	if s.execResult != nil {
		return s.execResult, nil
	}
	return msbtest.NewTestResult(true, guest.ExitOK, "", "", nil), nil
}

func (s *recordingSandbox) ExecStream(
	_ context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.StreamHandle, error) {
	s.streamCalls = append(s.streamCalls, recordedExec{
		command: command,
		args:    append([]string(nil), args...),
		req:     req,
	})
	if s.streamErr != nil {
		return nil, s.streamErr
	}
	return s.streamHandle, nil
}

type stubStreamHandle struct{}

func (stubStreamHandle) Recv(context.Context) (msb.StreamEvent, error) {
	return msb.StreamEvent{}, io.EOF
}

func (stubStreamHandle) Close() error { return nil }

func TestDoBuildsDirectHelperArgvAndPassesStdin(t *testing.T) {
	var shellCalls []string
	sandbox := newRecordingSandbox()
	sandbox.ShellCalls = &shellCalls
	sandbox.execResult = msbtest.NewTestResult(true, guest.ExitOK, "", "", []byte("response body"))

	body := []byte(`{"title":"hello"}`)
	target := "http://127.0.0.1:4096/session"
	got, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{
		Method: http.MethodPost,
		URL:    target,
		Header: http.Header{
			"Content-Type":  {"application/json"},
			"Authorization": {"Basic dXNlcjpwYXNz"},
		},
		Body:         body,
		Timeout:      30 * time.Second,
		FailOnStatus: true,
	})
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	if string(got) != "response body" {
		t.Fatalf("Do() = %q, want %q", got, "response body")
	}
	if len(sandbox.execCalls) != 1 {
		t.Fatalf("Exec calls = %d, want 1", len(sandbox.execCalls))
	}
	call := sandbox.execCalls[0]
	if call.command != guest.HelperPath {
		t.Fatalf("Exec command = %q, want %q", call.command, guest.HelperPath)
	}
	wantArgs := []string{
		"http",
		"--method", "POST",
		"--header", "Authorization: Basic dXNlcjpwYXNz",
		"--header", "Content-Type: application/json",
		"--timeout", "30s",
		"--fail-on-status",
		"--body-stdin",
		target,
	}
	if !equalStrings(call.args, wantArgs) {
		t.Fatalf("Exec args = %#v, want %#v", call.args, wantArgs)
	}
	if !bytes.Equal(call.req.StdinBytes, body) {
		t.Fatalf("StdinBytes = %q, want %q", call.req.StdinBytes, body)
	}
	if call.req.StdinPipe {
		t.Fatal("StdinPipe = true, want false")
	}
	if len(shellCalls) != 0 {
		t.Fatalf("Shell calls = %#v, want none", shellCalls)
	}
}

func TestDoMapsExitCodesToSentinels(t *testing.T) {
	cases := []struct {
		name     string
		exitCode int
		want     error
	}{
		{name: "connect", exitCode: guest.ExitConnect, want: guesthelper.ErrConnect},
		{name: "timeout", exitCode: guest.ExitTimeout, want: guesthelper.ErrTimeout},
		{name: "http status", exitCode: guest.ExitHTTPStatus, want: guesthelper.ErrHTTPStatus},
		{name: "usage", exitCode: guest.ExitUsage, want: guesthelper.ErrFailed},
		{name: "failure", exitCode: guest.ExitFailure, want: guesthelper.ErrFailed},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const (
				secretCode   = "SECRET-URL-CODE"
				secretHeader = "SECRET-HEADER-TOKEN"
				secretBody   = "SECRET-BODY"
			)
			reason := "helper reason for exit code"
			sandbox := newRecordingSandbox()
			sandbox.execResult = msbtest.NewTestResult(
				false,
				tc.exitCode,
				"",
				" \n"+reason+"\n  ",
				nil,
			)

			_, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{
				Method: http.MethodPost,
				URL:    "https://example.test/callback?code=" + secretCode,
				Header: http.Header{"Authorization": {"Bearer " + secretHeader}},
				Body:   []byte(secretBody),
			})
			if err == nil {
				t.Fatal("Do() error = nil, want error")
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("Do() error = %v, want errors.Is %v", err, tc.want)
			}
			if !strings.Contains(err.Error(), reason) {
				t.Fatalf("Do() error = %q, want trimmed stderr reason %q", err, reason)
			}
			if strings.Contains(err.Error(), "\n") || !strings.HasSuffix(err.Error(), ": "+reason) {
				t.Fatalf("Do() error = %q, want sanitized stderr", err)
			}
			for _, leaked := range []string{
				"https://example.test",
				secretCode,
				secretHeader,
				secretBody,
				"Authorization",
			} {
				if strings.Contains(err.Error(), leaked) {
					t.Fatalf("Do() error = %q, must not contain %q", err, leaked)
				}
			}
		})
	}
}

func TestDoEmptyStderrExitError(t *testing.T) {
	sandbox := newRecordingSandbox()
	sandbox.execResult = msbtest.NewTestResult(false, guest.ExitFailure, "", " \n\t ", nil)

	_, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{
		Method: http.MethodGet,
		URL:    "http://127.0.0.1:4096/info",
	})
	if !errors.Is(err, guesthelper.ErrFailed) {
		t.Fatalf("Do() error = %v, want errors.Is %v", err, guesthelper.ErrFailed)
	}
	if got := err.Error(); got != "guest helper failed (exit code 1)" {
		t.Fatalf("Do() error = %q, want bare exit reason", got)
	}
}

func TestOpenStreamBuildsSSEArgv(t *testing.T) {
	handle := &stubStreamHandle{}
	var shellCalls []string
	sandbox := newRecordingSandbox()
	sandbox.ShellCalls = &shellCalls
	sandbox.streamHandle = handle

	target := "http://127.0.0.1:4096/event?code=value"
	got, err := guesthelper.OpenStream(context.Background(), sandbox, guest.HTTPRequest{
		URL: target,
		Header: http.Header{
			"X-Test":        {"two"},
			"Authorization": {"Bearer token"},
		},
		Timeout: 110 * time.Second,
	})
	if err != nil {
		t.Fatalf("OpenStream() error = %v", err)
	}
	if got != handle {
		t.Fatalf("OpenStream() handle = %v, want %v", got, handle)
	}
	if len(sandbox.streamCalls) != 1 {
		t.Fatalf("ExecStream calls = %d, want 1", len(sandbox.streamCalls))
	}
	call := sandbox.streamCalls[0]
	if call.command != guest.HelperPath {
		t.Fatalf("ExecStream command = %q, want %q", call.command, guest.HelperPath)
	}
	wantArgs := []string{
		"sse",
		"--header", "Authorization: Bearer token",
		"--header", "X-Test: two",
		"--timeout", "1m50s",
		target,
	}
	if !equalStrings(call.args, wantArgs) {
		t.Fatalf("ExecStream args = %#v, want %#v", call.args, wantArgs)
	}
	if !reflect.DeepEqual(call.req, msb.ExecRequest{}) {
		t.Fatalf("ExecStream request = %+v, want zero", call.req)
	}
	if len(sandbox.execCalls) != 0 {
		t.Fatalf("Exec calls = %d, want 0", len(sandbox.execCalls))
	}
	if len(shellCalls) != 0 {
		t.Fatalf("Shell calls = %#v, want none", shellCalls)
	}
}

func TestDoIsDeterministicForHeaderMaps(t *testing.T) {
	sandbox := newRecordingSandbox()
	sandbox.execResult = msbtest.NewTestResult(true, guest.ExitOK, "", "", []byte("ok"))

	target := "http://127.0.0.1:4096/loaded"
	request := guest.HTTPRequest{
		Method: http.MethodGet,
		URL:    target,
		Header: http.Header{
			"X-Zebra":       {"first", "second"},
			"Authorization": {"Bearer token"},
			"Content-Type":  {"application/json"},
		},
		Include: true,
	}
	wantArgs := []string{
		"http",
		"--method", "GET",
		"--header", "Authorization: Bearer token",
		"--header", "Content-Type: application/json",
		"--header", "X-Zebra: first",
		"--header", "X-Zebra: second",
		"--include",
		target,
	}

	for range 20 {
		if _, err := guesthelper.Do(context.Background(), sandbox, request); err != nil {
			t.Fatalf("Do() error = %v", err)
		}
	}
	if len(sandbox.execCalls) != 20 {
		t.Fatalf("Exec calls = %d, want 20", len(sandbox.execCalls))
	}
	for i, call := range sandbox.execCalls {
		if !equalStrings(call.args, wantArgs) {
			t.Fatalf("Exec args on call %d = %#v, want %#v", i, call.args, wantArgs)
		}
	}
}

func TestDoReturnsExecError(t *testing.T) {
	execErr := errors.New("exec failed")
	sandbox := newRecordingSandbox()
	sandbox.execErr = execErr

	_, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{URL: "http://127.0.0.1:1/"})
	if !errors.Is(err, execErr) {
		t.Fatalf("Do() error = %v, want %v", err, execErr)
	}
}

func TestHTTPArgsTimeoutBoundary(t *testing.T) {
	cases := []struct {
		name        string
		timeout     time.Duration
		wantTimeout string
	}{
		{name: "zero", timeout: 0},
		{name: "negative", timeout: -time.Nanosecond},
		{name: "one nanosecond", timeout: time.Nanosecond, wantTimeout: "1ns"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := guesthelper.HTTPArgs(guest.HTTPRequest{
				URL:     "http://127.0.0.1:4096/info",
				Timeout: tc.timeout,
			})
			want := []string{"http"}
			if tc.wantTimeout != "" {
				want = append(want, "--timeout", tc.wantTimeout)
			}
			want = append(want, "http://127.0.0.1:4096/info")
			if !equalStrings(args, want) {
				t.Errorf("HTTPArgs(args) = %#v, want %#v", args, want)
			}
		})
	}
}

func TestOpenStreamTimeoutBoundary(t *testing.T) {
	cases := []struct {
		name        string
		timeout     time.Duration
		wantTimeout string
	}{
		{name: "zero", timeout: 0},
		{name: "negative", timeout: -time.Nanosecond},
		{name: "one nanosecond", timeout: time.Nanosecond, wantTimeout: "1ns"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sandbox := newRecordingSandbox()
			sandbox.streamHandle = &stubStreamHandle{}
			if _, err := guesthelper.OpenStream(context.Background(), sandbox, guest.HTTPRequest{
				URL:     "http://127.0.0.1:4096/event",
				Timeout: tc.timeout,
			}); err != nil {
				t.Fatalf("OpenStream() error = %v", err)
			}
			if len(sandbox.streamCalls) != 1 {
				t.Fatalf("ExecStream calls = %d, want 1", len(sandbox.streamCalls))
			}
			want := []string{"sse"}
			if tc.wantTimeout != "" {
				want = append(want, "--timeout", tc.wantTimeout)
			}
			want = append(want, "http://127.0.0.1:4096/event")
			if got := sandbox.streamCalls[0].args; !equalStrings(got, want) {
				t.Errorf("ExecStream args = %#v, want %#v", got, want)
			}
		})
	}
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
