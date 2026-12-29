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

	"github.com/google/go-cmp/cmp"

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
	execFn       func(command string, args []string, req msb.ExecRequest) (msb.ShellResult, error)
	streamHandle msb.StreamHandle
	streamErr    error
	streamFn     func(command string, args []string, req msb.ExecRequest) (msb.StreamHandle, error)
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
	if s.execFn != nil {
		return s.execFn(command, args, req)
	}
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
	if s.streamFn != nil {
		return s.streamFn(command, args, req)
	}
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

type failingStreamHandle struct{ err error }

func (h failingStreamHandle) Recv(context.Context) (msb.StreamEvent, error) {
	return msb.StreamEvent{}, h.err
}

func (failingStreamHandle) Close() error { return nil }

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

func TestDoPassesUnixSocketToHelper(t *testing.T) {
	sandbox := newRecordingSandbox()
	sandbox.execResult = msbtest.NewTestResult(true, guest.ExitOK, "", "", []byte("OK"))

	got, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{
		Method:       http.MethodGet,
		URL:          "http://docker.invalid/_ping",
		UnixSocket:   "/var/run/docker.sock",
		Timeout:      2 * time.Second,
		FailOnStatus: true,
	})
	if err != nil || string(got) != "OK" {
		t.Fatalf("Do() = (%q, %v), want (OK, nil)", got, err)
	}
	if len(sandbox.execCalls) != 1 {
		t.Fatalf("Exec calls = %d, want 1", len(sandbox.execCalls))
	}
	wantArgs := []string{
		"http",
		"--method", "GET",
		"--unix-socket", "/var/run/docker.sock",
		"--timeout", "2s",
		"--fail-on-status",
		"http://docker.invalid/_ping",
	}
	if gotArgs := sandbox.execCalls[0].args; !equalStrings(gotArgs, wantArgs) {
		t.Fatalf("Exec args = %#v, want %#v", gotArgs, wantArgs)
	}
}

func TestDoPassesJSONArrayCountToHelper(t *testing.T) {
	sandbox := newRecordingSandbox()
	sandbox.execResult = msbtest.NewTestResult(true, guest.ExitOK, "", "", []byte("2\n"))

	got, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{
		Method:         http.MethodGet,
		URL:            "http://docker.invalid/containers/json?all=false",
		UnixSocket:     "/var/run/docker.sock",
		Timeout:        time.Second,
		FailOnStatus:   true,
		JSONArrayCount: true,
	})
	if err != nil || string(got) != "2\n" {
		t.Fatalf("Do() = (%q, %v), want (2\\n, nil)", got, err)
	}
	wantArgs := []string{
		"http",
		"--method", "GET",
		"--unix-socket", "/var/run/docker.sock",
		"--timeout", "1s",
		"--fail-on-status",
		"--json-array-count",
		"http://docker.invalid/containers/json?all=false",
	}
	if len(sandbox.execCalls) != 1 || !equalStrings(sandbox.execCalls[0].args, wantArgs) {
		t.Fatalf("Exec calls = %+v, want args %#v", sandbox.execCalls, wantArgs)
	}
}

func TestDoCurlFallbackRefusesJSONArrayCount(t *testing.T) {
	sandbox := newRecordingSandbox()
	sandbox.FSValue_ = msbtest.NewTestFS(nil)
	sandbox.execFn = func(command string, _ []string, _ msb.ExecRequest) (msb.ShellResult, error) {
		if command == guest.HelperPath {
			return nil, errors.New("helper missing")
		}
		t.Fatalf("unexpected fallback command %q: JSON array count must stay inside the guest", command)
		return nil, errors.New("unexpected fallback")
	}

	_, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{
		URL:            "http://docker.invalid/containers/json?all=false",
		UnixSocket:     "/var/run/docker.sock",
		JSONArrayCount: true,
	})
	if !errors.Is(err, guesthelper.ErrFailed) ||
		!strings.Contains(err.Error(), "JSON array count requires the guest helper") {
		t.Fatalf("Do() error = %v, want count-specific ErrFailed refusal", err)
	}
	if len(sandbox.execCalls) != 1 || sandbox.execCalls[0].command != guest.HelperPath {
		t.Fatalf("Exec calls = %+v, want only the helper attempt", sandbox.execCalls)
	}
}

func TestDoCurlFallbackPassesUnixSocket(t *testing.T) {
	sandbox := newRecordingSandbox()
	sandbox.FSValue_ = msbtest.NewTestFS(nil)
	sandbox.execFn = func(command string, _ []string, _ msb.ExecRequest) (msb.ShellResult, error) {
		if command == guest.HelperPath {
			return nil, errors.New("helper missing")
		}
		return msbtest.NewTestResult(
			true, 0, `[{"Id":"abc"}]`, "agents-sandbox-http-status:200", nil,
		), nil
	}

	got, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{
		Method:       http.MethodGet,
		URL:          "http://docker.invalid/containers/json",
		UnixSocket:   "/var/run/docker.sock",
		FailOnStatus: true,
	})
	if err != nil || string(got) != `[{"Id":"abc"}]` {
		t.Fatalf("Do() = (%q, %v), want containers body and nil", got, err)
	}
	wantCurlArgs := []string{
		"--silent", "--globoff", "--noproxy", "*",
		"--request", "GET",
		"--unix-socket", "/var/run/docker.sock",
		"--fail", "--write-out", "%{stderr}agents-sandbox-http-status:%{http_code}",
		"--", "http://docker.invalid/containers/json",
	}
	if len(sandbox.execCalls) != 2 {
		t.Fatalf("Exec calls = %d, want helper then curl", len(sandbox.execCalls))
	}
	if gotArgs := sandbox.execCalls[1].args; !equalStrings(gotArgs, wantCurlArgs) {
		t.Fatalf("curl args = %#v, want %#v", gotArgs, wantCurlArgs)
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
		{name: "usage", exitCode: guest.ExitUsage, want: guesthelper.ErrUsage},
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
			if tc.exitCode == guest.ExitUsage && !errors.Is(err, guesthelper.ErrFailed) {
				t.Fatalf("Do() error = %v, want usage error to also match ErrFailed", err)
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

func TestDoTreatsNilResultAsFailure(t *testing.T) {
	sandbox := newRecordingSandbox()
	sandbox.execFn = func(string, []string, msb.ExecRequest) (msb.ShellResult, error) {
		return nil, nil //nolint:nilnil // models an SDK nil-result probe
	}

	_, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{URL: "http://127.0.0.1:4096/info"})
	if !errors.Is(err, guesthelper.ErrFailed) {
		t.Fatalf("Do() error = %v, want errors.Is %v", err, guesthelper.ErrFailed)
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
	if got == nil {
		t.Fatal("OpenStream() handle = nil")
	}
	if _, recvErr := got.Recv(context.Background()); !errors.Is(recvErr, io.EOF) {
		t.Fatalf("OpenStream() Recv error = %v, want io.EOF from the helper handle", recvErr)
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
	if diff := cmp.Diff(msb.ExecRequest{}, call.req); diff != "" {
		t.Fatalf("ExecStream request = %+v, want zero (-want +got):\n%s", call.req, diff)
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
	sandbox.FSValue_ = msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")})
	sandbox.execErr = execErr

	_, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{URL: "http://127.0.0.1:1/"})
	if !errors.Is(err, execErr) {
		t.Fatalf("Do() error = %v, want %v", err, execErr)
	}
	if len(sandbox.execCalls) != 1 {
		t.Fatalf("Exec calls = %d, want only the helper attempt", len(sandbox.execCalls))
	}
}

func TestDoCurlFallbackReturnsExecError(t *testing.T) {
	helperErr := errors.New("helper missing")
	curlErr := errors.New("curl exec failed")
	sandbox := newRecordingSandbox()
	sandbox.FSValue_ = msbtest.NewTestFS(nil)
	sandbox.execFn = func(command string, _ []string, _ msb.ExecRequest) (msb.ShellResult, error) {
		if command == guest.HelperPath {
			return nil, helperErr
		}
		return nil, curlErr
	}

	_, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{URL: "http://127.0.0.1:1/"})
	if !errors.Is(err, curlErr) {
		t.Fatalf("Do() error = %v, want %v", err, curlErr)
	}
	if len(sandbox.execCalls) != 2 || sandbox.execCalls[1].command != "curl" {
		t.Fatalf("Exec calls = %+v, want helper then curl", sandbox.execCalls)
	}
}

func TestDoFallsBackToCurlWhenHelperMissing(t *testing.T) {
	helperErr := errors.New("exec failed: spawn helper: no such file or directory")
	body := []byte(`{"title":"hello"}`)
	target := "http://127.0.0.1:4096/session"
	request := guest.HTTPRequest{
		Method: http.MethodPost,
		URL:    target,
		Header: http.Header{
			"Content-Type":  {"application/json"},
			"Authorization": {"Basic dXNlcjpwYXNz"},
		},
		Body:         body,
		Timeout:      30 * time.Second,
		FailOnStatus: true,
		Include:      true,
	}
	wantCurlArgs := []string{
		"--silent", "--globoff", "--noproxy", "*",
		"--request", "POST",
		"--header", "Authorization: Basic dXNlcjpwYXNz",
		"--header", "Content-Type: application/json",
		"--max-time", "30",
		"--fail", "--write-out", "%{stderr}agents-sandbox-http-status:%{http_code}",
		"--include", "--raw",
		"--data-binary", "@-",
		"--", target,
	}
	for _, tc := range []struct {
		name  string
		reply func(string) (msb.ShellResult, error)
	}{
		{
			name: "helper exec fails",
			reply: func(command string) (msb.ShellResult, error) {
				if command == guest.HelperPath {
					return nil, helperErr
				}
				return msbtest.NewTestResult(true, 0, "response body", "agents-sandbox-http-status:200", nil), nil
			},
		},
		{
			name: "helper exits not found",
			reply: func(command string) (msb.ShellResult, error) {
				if command == guest.HelperPath {
					return msbtest.NewTestResult(false, 127, "", "not found", nil), nil
				}
				return msbtest.NewTestResult(true, 0, "response body", "agents-sandbox-http-status:200", nil), nil
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var shellCalls []string
			sandbox := newRecordingSandbox()
			sandbox.FSValue_ = msbtest.NewTestFS(nil)
			sandbox.ShellCalls = &shellCalls
			sandbox.execFn = func(command string, _ []string, _ msb.ExecRequest) (msb.ShellResult, error) {
				return tc.reply(command)
			}

			got, err := guesthelper.Do(context.Background(), sandbox, request)
			if err != nil {
				t.Fatalf("Do() error = %v", err)
			}
			if string(got) != "response body" {
				t.Fatalf("Do() = %q, want %q", got, "response body")
			}
			if len(sandbox.execCalls) != 2 {
				t.Fatalf("Exec calls = %d, want helper then curl", len(sandbox.execCalls))
			}
			first, second := sandbox.execCalls[0], sandbox.execCalls[1]
			if first.command != guest.HelperPath {
				t.Fatalf("first Exec command = %q, want %q", first.command, guest.HelperPath)
			}
			if second.command != "curl" {
				t.Fatalf("second Exec command = %q, want curl", second.command)
			}
			if !equalStrings(second.args, wantCurlArgs) {
				t.Fatalf("curl args = %#v, want %#v", second.args, wantCurlArgs)
			}
			if !bytes.Equal(second.req.StdinBytes, body) || second.req.StdinPipe {
				t.Fatalf(
					"curl stdin = %q pipe=%v, want body on StdinBytes",
					second.req.StdinBytes,
					second.req.StdinPipe,
				)
			}
			if len(shellCalls) != 0 {
				t.Fatalf("Shell calls = %#v, want none", shellCalls)
			}
		})
	}
}

func TestDoDoesNotFallBackWhenHelperExitsNotFound(t *testing.T) {
	sandbox := newRecordingSandbox()
	sandbox.FSValue_ = msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")})
	sandbox.execFn = func(command string, _ []string, _ msb.ExecRequest) (msb.ShellResult, error) {
		if command != guest.HelperPath {
			t.Fatalf("unexpected fallback command %q", command)
		}
		return msbtest.NewTestResult(false, 127, "", "not found", nil), nil
	}

	_, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{URL: "http://127.0.0.1:1/"})
	if !errors.Is(err, guesthelper.ErrFailed) {
		t.Fatalf("Do() error = %v, want errors.Is %v", err, guesthelper.ErrFailed)
	}
	if len(sandbox.execCalls) != 1 || sandbox.execCalls[0].command != guest.HelperPath {
		t.Fatalf("Exec calls = %+v, want only the helper attempt", sandbox.execCalls)
	}
}

func TestDoCurlFallbackDefaultsMethodAndDisablesGlobbing(t *testing.T) {
	target := "http://127.0.0.1:4096/items/{a,b}?q=[1]"
	body := []byte("payload")
	sandbox := newRecordingSandbox()
	sandbox.FSValue_ = msbtest.NewTestFS(nil)
	sandbox.execFn = func(command string, _ []string, _ msb.ExecRequest) (msb.ShellResult, error) {
		if command == guest.HelperPath {
			return nil, errors.New("helper missing")
		}
		return msbtest.NewTestResult(true, 0, "ok", "", nil), nil
	}

	got, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{URL: target, Body: body})
	if err != nil || string(got) != "ok" {
		t.Fatalf("Do() = (%q, %v), want (ok, nil)", got, err)
	}
	wantArgs := []string{
		"--silent", "--globoff", "--noproxy", "*",
		"--request", "GET",
		"--data-binary", "@-",
		"--", target,
	}
	if len(sandbox.execCalls) != 2 || !equalStrings(sandbox.execCalls[1].args, wantArgs) {
		t.Fatalf("curl args = %#v, want %#v", sandbox.execCalls[len(sandbox.execCalls)-1].args, wantArgs)
	}
	if !bytes.Equal(sandbox.execCalls[1].req.StdinBytes, body) {
		t.Fatalf("curl stdin = %q, want %q", sandbox.execCalls[1].req.StdinBytes, body)
	}
}

func TestDoCurlFallbackRejectsThreeXXOnFailOnStatus(t *testing.T) {
	const secretURL = "http://127.0.0.1:4096/redirect?code=SECRET"
	sandbox := newRecordingSandbox()
	sandbox.FSValue_ = msbtest.NewTestFS(nil)
	sandbox.execFn = func(command string, _ []string, _ msb.ExecRequest) (msb.ShellResult, error) {
		if command == guest.HelperPath {
			return nil, errors.New("helper missing")
		}
		return msbtest.NewTestResult(
			true,
			0,
			"redirect body",
			"agents-sandbox-http-status:302",
			nil,
		), nil
	}

	_, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{
		Method:       http.MethodGet,
		URL:          secretURL,
		FailOnStatus: true,
	})
	if !errors.Is(err, guesthelper.ErrHTTPStatus) {
		t.Fatalf("Do() error = %v, want errors.Is %v", err, guesthelper.ErrHTTPStatus)
	}
	if strings.Contains(err.Error(), secretURL) || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("Do() error = %q, must not leak the URL", err)
	}
}

func TestDoCurlFallbackMapsExitCodesToSentinels(t *testing.T) {
	cases := []struct {
		name     string
		exitCode int
		want     error
	}{
		{name: "could not resolve", exitCode: 6, want: guesthelper.ErrConnect},
		{name: "could not connect", exitCode: 7, want: guesthelper.ErrConnect},
		{name: "timed out", exitCode: 28, want: guesthelper.ErrTimeout},
		{name: "http status", exitCode: 22, want: guesthelper.ErrHTTPStatus},
		{name: "other failure", exitCode: 1, want: guesthelper.ErrFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const (
				secretURL   = "http://127.0.0.1:4096/callback?code=SECRET-CODE"
				secretToken = "SECRET-HEADER"
			)
			sandbox := newRecordingSandbox()
			sandbox.FSValue_ = msbtest.NewTestFS(nil)
			sandbox.execFn = func(command string, _ []string, _ msb.ExecRequest) (msb.ShellResult, error) {
				if command == guest.HelperPath {
					return nil, errors.New("helper missing")
				}
				return msbtest.NewTestResult(
					false,
					tc.exitCode,
					"",
					"curl failed for "+secretURL,
					nil,
				), nil
			}

			_, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{
				Method: http.MethodGet,
				URL:    secretURL,
				Header: http.Header{"Authorization": {"Bearer " + secretToken}},
			})
			if err == nil || !errors.Is(err, tc.want) {
				t.Fatalf("Do() error = %v, want errors.Is %v", err, tc.want)
			}
			for _, leaked := range []string{secretURL, "SECRET-CODE", secretToken, "Authorization"} {
				if strings.Contains(err.Error(), leaked) {
					t.Fatalf("Do() error = %q, must not contain %q", err, leaked)
				}
			}
		})
	}
}

type existsErrorFS struct {
	*msbtest.TestFS

	err error
}

func (f existsErrorFS) Exists(context.Context, string) (bool, error) {
	return false, f.err
}

func TestDoDoesNotFallBackWhenAvailabilityCheckFails(t *testing.T) {
	execErr := errors.New("exec failed")
	cases := []struct {
		name string
		exec func(t *testing.T, command string) (msb.ShellResult, error)
		want error
	}{
		{
			name: "exec error",
			exec: func(t *testing.T, command string) (msb.ShellResult, error) {
				if command != guest.HelperPath {
					t.Fatalf("unexpected fallback command %q", command)
				}
				return nil, execErr
			},
			want: execErr,
		},
		{
			name: "exit 127",
			exec: func(t *testing.T, command string) (msb.ShellResult, error) {
				if command != guest.HelperPath {
					t.Fatalf("unexpected fallback command %q", command)
				}
				return msbtest.NewTestResult(false, 127, "", "not found", nil), nil
			},
			want: guesthelper.ErrFailed,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sandbox := newRecordingSandbox()
			sandbox.FSValue_ = existsErrorFS{
				TestFS: msbtest.NewTestFS(nil),
				err:    errors.New("fs probe failed"),
			}
			sandbox.execFn = func(command string, _ []string, _ msb.ExecRequest) (msb.ShellResult, error) {
				return tc.exec(t, command)
			}

			_, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{URL: "http://127.0.0.1:1/"})
			if !errors.Is(err, tc.want) {
				t.Fatalf("Do() error = %v, want %v", err, tc.want)
			}
			if len(sandbox.execCalls) != 1 || sandbox.execCalls[0].command != guest.HelperPath {
				t.Fatalf("Exec calls = %+v, want only the helper attempt", sandbox.execCalls)
			}
		})
	}
}

func TestDoCurlFallbackFailsClosedWithoutStatusMarker(t *testing.T) {
	const (
		secretURL  = "http://127.0.0.1:4096/redirect?code=SECRET"
		secretBody = "redirect body SECRET"
	)
	sandbox := newRecordingSandbox()
	sandbox.FSValue_ = msbtest.NewTestFS(nil)
	sandbox.execFn = func(command string, _ []string, _ msb.ExecRequest) (msb.ShellResult, error) {
		if command == guest.HelperPath {
			return nil, errors.New("helper missing")
		}
		return msbtest.NewTestResult(true, 0, secretBody, "curl warning", nil), nil
	}

	_, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{
		Method:       http.MethodGet,
		URL:          secretURL,
		FailOnStatus: true,
	})
	if !errors.Is(err, guesthelper.ErrFailed) {
		t.Fatalf("Do() error = %v, want errors.Is %v", err, guesthelper.ErrFailed)
	}
	for _, leaked := range []string{secretURL, "SECRET", secretBody, "redirect body"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("Do() error = %q, must not contain %q", err, leaked)
		}
	}
}

func TestDoCurlFallbackFailsClosedOnMalformedStatusMarker(t *testing.T) {
	const (
		target = "http://127.0.0.1:4096/redirect?code=SECRET"
		body   = "redirect body SECRET"
	)
	cases := []struct {
		name   string
		stderr string
	}{
		{name: "missing status digits", stderr: "agents-sandbox-http-status:"},
		{name: "non-numeric status", stderr: "agents-sandbox-http-status: two-hundred"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sandbox := newRecordingSandbox()
			sandbox.FSValue_ = msbtest.NewTestFS(nil)
			sandbox.execFn = func(command string, _ []string, _ msb.ExecRequest) (msb.ShellResult, error) {
				if command == guest.HelperPath {
					return nil, errors.New("helper missing")
				}
				return msbtest.NewTestResult(true, 0, body, tc.stderr, nil), nil
			}

			_, err := guesthelper.Do(context.Background(), sandbox, guest.HTTPRequest{
				Method:       http.MethodGet,
				URL:          target,
				FailOnStatus: true,
			})
			if !errors.Is(err, guesthelper.ErrFailed) {
				t.Fatalf("Do() error = %v, want errors.Is %v", err, guesthelper.ErrFailed)
			}
			for _, leaked := range []string{target, "SECRET", body, "two-hundred"} {
				if strings.Contains(err.Error(), leaked) {
					t.Fatalf("Do() error = %q, must not contain %q", err, leaked)
				}
			}
		})
	}
}

func TestOpenStreamFallsBackToCurlWhenHelperMissing(t *testing.T) {
	const sseBody = "data: {}\n\n"
	target := "http://127.0.0.1:4096/event"
	request := guest.HTTPRequest{
		Method:  http.MethodGet,
		URL:     target,
		Header:  http.Header{"Authorization": {"Bearer token"}},
		Timeout: 5 * time.Second,
	}
	wantCurlArgs := []string{
		"--silent", "--globoff", "--noproxy", "*", "--no-buffer", "--include",
		"--header", "Authorization: Bearer token",
		"--max-time", "5",
		"--", target,
	}
	curlStream := func() msb.StreamHandle {
		return msbtest.NewScriptedStreamHandle(
			msb.StreamEvent{
				Kind: msb.StreamEventStdout,
				Data: []byte("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n"),
			},
			msb.StreamEvent{Kind: msb.StreamEventStdout, Data: []byte(sseBody)},
			msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 0},
		)
	}
	assertSSEStream := func(t *testing.T, stream msb.StreamHandle) {
		t.Helper()
		event, err := stream.Recv(context.Background())
		if err != nil || event.Kind != msb.StreamEventStdout || string(event.Data) != sseBody {
			t.Fatalf("Recv() = (%+v, %v), want the curl SSE body", event, err)
		}
		event, err = stream.Recv(context.Background())
		if err != nil || event.Kind != msb.StreamEventExited || event.ExitCode != 0 {
			t.Fatalf("Recv() = (%+v, %v), want the curl clean exit", event, err)
		}
	}
	t.Run("helper stream reports failed spawn", func(t *testing.T) {
		sandbox := newRecordingSandbox()
		sandbox.FSValue_ = msbtest.NewTestFS(nil)
		sandbox.streamFn = func(command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			if command == guest.HelperPath {
				return msbtest.NewScriptedStreamHandle(
					msb.StreamEvent{Kind: msb.StreamEventFailed, Failure: "spawn helper: no such file"},
				), nil
			}
			return curlStream(), nil
		}

		stream, err := guesthelper.OpenStream(context.Background(), sandbox, request)
		if err != nil {
			t.Fatalf("OpenStream() error = %v", err)
		}
		defer stream.Close()
		assertSSEStream(t, stream)
		if len(sandbox.streamCalls) != 2 {
			t.Fatalf("ExecStream calls = %d, want helper then curl", len(sandbox.streamCalls))
		}
		if sandbox.streamCalls[0].command != guest.HelperPath || sandbox.streamCalls[1].command != "curl" {
			t.Fatalf("ExecStream commands = %q, %q; want helper then curl",
				sandbox.streamCalls[0].command, sandbox.streamCalls[1].command)
		}
		if !equalStrings(sandbox.streamCalls[1].args, wantCurlArgs) {
			t.Fatalf("curl SSE args = %#v, want %#v", sandbox.streamCalls[1].args, wantCurlArgs)
		}
	})

	t.Run("helper stream start fails", func(t *testing.T) {
		sandbox := newRecordingSandbox()
		sandbox.FSValue_ = msbtest.NewTestFS(nil)
		sandbox.streamFn = func(command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			if command == guest.HelperPath {
				return nil, errors.New("spawn helper: no such file")
			}
			return curlStream(), nil
		}

		stream, err := guesthelper.OpenStream(context.Background(), sandbox, request)
		if err != nil {
			t.Fatalf("OpenStream() error = %v", err)
		}
		defer stream.Close()
		assertSSEStream(t, stream)
		if len(sandbox.streamCalls) != 2 || sandbox.streamCalls[1].command != "curl" {
			t.Fatalf("ExecStream calls = %+v, want helper failure then curl", sandbox.streamCalls)
		}
	})

	t.Run("helper stream exits 127", func(t *testing.T) {
		sandbox := newRecordingSandbox()
		sandbox.FSValue_ = msbtest.NewTestFS(nil)
		sandbox.streamFn = func(command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			if command == guest.HelperPath {
				return msbtest.NewScriptedStreamHandle(
					msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 127},
				), nil
			}
			return curlStream(), nil
		}

		stream, err := guesthelper.OpenStream(context.Background(), sandbox, request)
		if err != nil {
			t.Fatalf("OpenStream() error = %v", err)
		}
		defer stream.Close()
		assertSSEStream(t, stream)
		if len(sandbox.streamCalls) != 2 || sandbox.streamCalls[1].command != "curl" {
			t.Fatalf("ExecStream calls = %+v, want helper exit then curl", sandbox.streamCalls)
		}
		if !equalStrings(sandbox.streamCalls[1].args, wantCurlArgs) {
			t.Fatalf("curl SSE args = %#v, want %#v", sandbox.streamCalls[1].args, wantCurlArgs)
		}
	})
}

func TestOpenStreamFallbackCurlStartFailureLeavesClosedHandle(t *testing.T) {
	curlErr := errors.New("curl start failed")
	sandbox := newRecordingSandbox()
	sandbox.FSValue_ = msbtest.NewTestFS(nil)
	sandbox.streamFn = func(command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
		if command == guest.HelperPath {
			return msbtest.NewScriptedStreamHandle(
				msb.StreamEvent{Kind: msb.StreamEventFailed, Failure: "spawn helper: no such file"},
			), nil
		}
		return nil, curlErr
	}

	stream, err := guesthelper.OpenStream(
		context.Background(), sandbox, guest.HTTPRequest{URL: "http://127.0.0.1:4096/event"},
	)
	if err != nil {
		t.Fatalf("OpenStream() error = %v", err)
	}
	event, err := stream.Recv(context.Background())
	if !errors.Is(err, curlErr) || len(event.Data) != 0 {
		t.Fatalf("Recv() = (%+v, %v), want the curl start error", event, err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("Close() error = %v, want nil for an unconnected fallback handle", err)
	}
	event, err = stream.Recv(context.Background())
	if err == nil || err.Error() != "stream closed" || len(event.Data) != 0 {
		t.Fatalf("Recv() after failed fallback = (%+v, %v), want stream closed", event, err)
	}
	if len(sandbox.streamCalls) != 2 || sandbox.streamCalls[1].command != "curl" {
		t.Fatalf("ExecStream calls = %+v, want helper then curl", sandbox.streamCalls)
	}
}

func TestOpenStreamCurlFallbackPropagatesStreamRecvError(t *testing.T) {
	recvErr := errors.New("curl stream broken")
	stream, _ := openCurlFallbackSSERequest(
		t,
		guest.HTTPRequest{URL: "http://127.0.0.1:4096/event"},
		func() msb.StreamHandle {
			return failingStreamHandle{err: recvErr}
		},
	)

	event, err := stream.Recv(context.Background())
	if !errors.Is(err, recvErr) || len(event.Data) != 0 {
		t.Fatalf("Recv() = (%+v, %v), want %v", event, err, recvErr)
	}
}

func openCurlFallbackSSERequest(
	t *testing.T, request guest.HTTPRequest, curlStream func() msb.StreamHandle,
) (msb.StreamHandle, *recordingSandbox) {
	t.Helper()
	sandbox := newRecordingSandbox()
	sandbox.FSValue_ = msbtest.NewTestFS(nil)
	sandbox.streamFn = func(command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
		if command == guest.HelperPath {
			return nil, errors.New("spawn helper: no such file")
		}
		return curlStream(), nil
	}
	stream, err := guesthelper.OpenStream(context.Background(), sandbox, request)
	if err != nil {
		t.Fatalf("OpenStream() error = %v", err)
	}
	t.Cleanup(func() { _ = stream.Close() })
	return stream, sandbox
}

func openCurlFallbackSSEStream(
	t *testing.T, target string, chunks []string,
) (msb.StreamHandle, *recordingSandbox) {
	t.Helper()
	return openCurlFallbackSSERequest(
		t,
		guest.HTTPRequest{URL: target},
		func() msb.StreamHandle {
			events := make([]msb.StreamEvent, 0, len(chunks)+1)
			for _, chunk := range chunks {
				events = append(events, msb.StreamEvent{Kind: msb.StreamEventStdout, Data: []byte(chunk)})
			}
			events = append(events, msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 0})
			return msbtest.NewScriptedStreamHandle(events...)
		},
	)
}

func TestOpenStreamCurlFallbackSkipsInterimOneXXHeaders(t *testing.T) {
	const (
		sseBody     = "data: {}\n\n"
		finalHeader = "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n"
	)
	cases := []struct {
		name   string
		chunks []string
	}{
		{
			name: "100 then 200",
			chunks: []string{
				"HTTP/1.1 100 Continue\r\n\r\n",
				finalHeader,
				sseBody,
			},
		},
		{
			name: "103 then 200",
			chunks: []string{
				"HTTP/1.1 103 Early Hints\r\nLink: </style.css>; rel=preload\r\n\r\n",
				finalHeader,
				sseBody,
			},
		},
		{
			name: "multiple interim blocks",
			chunks: []string{
				"HTTP/1.1 100 Continue\r\n\r\n",
				"HTTP/1.1 103 Early Hints\r\nLink: </style.css>; rel=preload\r\n\r\n",
				finalHeader,
				sseBody,
			},
		},
		{
			name: "split chunks inside interim block",
			chunks: []string{
				"HTTP/1.1 103 Early",
				" Hints\r\nLink: </style.css>; rel=preload\r\n\r\nHTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n",
				"\r\n",
				sseBody,
			},
		},
		{
			name: "interim final headers and body in one chunk",
			chunks: []string{
				"HTTP/1.1 103 Early Hints\r\nLink: </style.css>; rel=preload\r\n\r\n" +
					finalHeader + sseBody,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stream, sandbox := openCurlFallbackSSEStream(
				t, "http://127.0.0.1:4096/event", tc.chunks,
			)
			event, err := stream.Recv(context.Background())
			if err != nil || event.Kind != msb.StreamEventStdout || string(event.Data) != sseBody {
				t.Fatalf("Recv() = (%+v, %v), want the curl SSE body", event, err)
			}
			event, err = stream.Recv(context.Background())
			if err != nil || event.Kind != msb.StreamEventExited || event.ExitCode != 0 {
				t.Fatalf("Recv() = (%+v, %v), want the curl clean exit", event, err)
			}
			if len(sandbox.streamCalls) != 2 || sandbox.streamCalls[1].command != "curl" {
				t.Fatalf("ExecStream calls = %+v, want helper failure then curl", sandbox.streamCalls)
			}
		})
	}
}

func TestOpenStreamCurlFallbackRejectsNon2xxStatus(t *testing.T) {
	const (
		target     = "http://127.0.0.1:4096/event?token=SECRET"
		secretBody = "response body SECRET"
	)
	cases := []struct {
		name   string
		chunks []string
	}{
		{
			name: "split 302",
			chunks: []string{
				"HTTP/1.1 30",
				"2 Found\r\nLocation: /SECRET\r\nContent-Length: 20\r\n\r\n" + secretBody,
			},
		},
		{
			name: "101 switching protocols",
			chunks: []string{
				"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nLocation: /SECRET\r\n\r\n" +
					secretBody,
			},
		},
		{
			name: "103 then 404",
			chunks: []string{
				"HTTP/1.1 103 Early Hints\r\nLink: </style.css>; rel=preload\r\n\r\n",
				"HTTP/1.1 404 Not Found\r\nLocation: /SECRET\r\n\r\n" + secretBody,
			},
		},
		{
			name: "103 then 503",
			chunks: []string{
				"HTTP/1.1 103 Early Hints\r\nLink: </style.css>; rel=preload\r\n\r\n",
				"HTTP/1.1 503 Service Unavailable\r\nLocation: /SECRET\r\n\r\n" + secretBody,
			},
		},
		{
			name: "missing status line",
			chunks: []string{
				"NOTHTTP/1.1 200 OK\r\nLocation: /SECRET\r\n\r\n" + secretBody,
			},
		},
		{
			name: "short status line",
			chunks: []string{
				"HTTP/1.1\r\nLocation: /SECRET\r\n\r\n" + secretBody,
			},
		},
		{
			name: "non-numeric status",
			chunks: []string{
				"HTTP/1.1 twohundred OK\r\nLocation: /SECRET\r\n\r\n" + secretBody,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stream, sandbox := openCurlFallbackSSEStream(t, target, tc.chunks)
			event, err := stream.Recv(context.Background())
			if !errors.Is(err, guesthelper.ErrHTTPStatus) {
				t.Fatalf("Recv() = (%+v, %v), want errors.Is %v", event, err, guesthelper.ErrHTTPStatus)
			}
			if len(event.Data) != 0 {
				t.Fatalf("Recv() forwarded body %q on a rejected response", event.Data)
			}
			for _, leaked := range []string{
				target, "SECRET", secretBody, "Location", "Early Hints", "Switching Protocols",
			} {
				if strings.Contains(err.Error(), leaked) {
					t.Fatalf("Recv() error = %q, must not contain %q", err, leaked)
				}
			}
			event, err = stream.Recv(context.Background())
			if !errors.Is(err, guesthelper.ErrHTTPStatus) || len(event.Data) != 0 {
				t.Fatalf("sticky Recv() = (%+v, %v), want the same ErrHTTPStatus", event, err)
			}
			if len(sandbox.streamCalls) != 2 || sandbox.streamCalls[1].command != "curl" {
				t.Fatalf("ExecStream calls = %+v, want helper failure then curl", sandbox.streamCalls)
			}
		})
	}
}

func TestOpenStreamCurlFallbackRejectsOversizedHeaders(t *testing.T) {
	const (
		target       = "http://127.0.0.1:4096/event?token=SECRET-URL"
		secretHeader = "SECRET-HEADER"
		secret       = "SECRET"
	)
	stream, _ := openCurlFallbackSSERequest(
		t,
		guest.HTTPRequest{
			URL:    target,
			Header: http.Header{"X-Secret-Header": {"Bearer " + secretHeader}},
		},
		func() msb.StreamHandle {
			return msbtest.NewScriptedStreamHandle(
				msb.StreamEvent{
					Kind: msb.StreamEventStdout,
					Data: []byte("HTTP/1.1 103 Early Hints\r\nX-Fill: " + strings.Repeat("a", 6<<20)),
				},
				msb.StreamEvent{
					Kind: msb.StreamEventStdout,
					Data: []byte(strings.Repeat("b", 4<<20) + strings.Repeat("c", 1024) + secret +
						"\r\n\r\nHTTP/1.1 200 OK\r\n\r\nbody"),
				},
				msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 0},
			)
		},
	)
	for attempt := 1; attempt <= 2; attempt++ {
		event, err := stream.Recv(context.Background())
		if !errors.Is(err, guesthelper.ErrFailed) {
			t.Fatalf("Recv %d = (%+v, %v), want errors.Is %v", attempt, event, err, guesthelper.ErrFailed)
		}
		if len(event.Data) != 0 {
			t.Fatalf("Recv %d forwarded body %q on an oversized header", attempt, event.Data)
		}
		for _, leaked := range []string{
			target, "SECRET-URL", "X-Secret-Header", secretHeader, "SECRET",
		} {
			if strings.Contains(err.Error(), leaked) {
				t.Fatalf("Recv %d error = %q, must not contain %q", attempt, err, leaked)
			}
		}
	}
}

func TestOpenStreamCurlFallbackRejectsUnterminatedOversizedHeaders(t *testing.T) {
	const target = "http://127.0.0.1:4096/event?token=SECRET"
	stream, _ := openCurlFallbackSSEStream(
		t, target,
		[]string{"HTTP/1.1 200 OK\r\nX-Fill: " + strings.Repeat("a", (10<<20)+1)},
	)

	event, err := stream.Recv(context.Background())
	if !errors.Is(err, guesthelper.ErrFailed) {
		t.Fatalf("Recv() = (%+v, %v), want errors.Is %v", event, err, guesthelper.ErrFailed)
	}
	if len(event.Data) != 0 {
		t.Fatalf("Recv() forwarded body %q on an oversized header", event.Data)
	}
	if strings.Contains(err.Error(), target) || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("Recv() error = %q, must not contain the request URL", err)
	}
}

func TestOpenStreamCurlFallbackAcceptsLargeBodyAfterSmallHeaders(t *testing.T) {
	const largeBodySize = (10 << 20) + 1
	makeBody := func(fill byte) []byte {
		body := make([]byte, largeBodySize)
		for index := range body {
			body[index] = fill
		}
		return body
	}
	cases := []struct {
		name   string
		events func() []msb.StreamEvent
		fill   byte
	}{
		{
			name: "header and body in one event",
			events: func() []msb.StreamEvent {
				header := []byte("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n")
				chunk := make([]byte, 0, len(header)+largeBodySize)
				chunk = append(chunk, header...)
				chunk = append(chunk, makeBody('x')...)
				return []msb.StreamEvent{
					{Kind: msb.StreamEventStdout, Data: chunk},
					{Kind: msb.StreamEventExited, ExitCode: 0},
				}
			},
			fill: 'x',
		},
		{
			name: "incomplete header then body suffix in next event",
			events: func() []msb.StreamEvent {
				prefix := []byte("HTTP/1.1 200 OK\r\n")
				rest := make([]byte, 0, 2+largeBodySize)
				rest = append(rest, "\r\n"...)
				rest = append(rest, makeBody('y')...)
				return []msb.StreamEvent{
					{Kind: msb.StreamEventStdout, Data: prefix},
					{Kind: msb.StreamEventStdout, Data: rest},
					{Kind: msb.StreamEventExited, ExitCode: 0},
				}
			},
			fill: 'y',
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stream, _ := openCurlFallbackSSERequest(
				t,
				guest.HTTPRequest{URL: "http://127.0.0.1:4096/event"},
				func() msb.StreamHandle {
					return msbtest.NewScriptedStreamHandle(tc.events()...)
				},
			)
			event, err := stream.Recv(context.Background())
			if err != nil || event.Kind != msb.StreamEventStdout || len(event.Data) != largeBodySize {
				t.Fatalf("Recv() = (kind %d, len %d, err %v), want %d body bytes",
					event.Kind, len(event.Data), err, largeBodySize)
			}
			if event.Data[0] != tc.fill || event.Data[len(event.Data)-1] != tc.fill {
				t.Fatalf("body ends = (%q, %q), want fill %q",
					event.Data[0], event.Data[len(event.Data)-1], tc.fill)
			}
			event, err = stream.Recv(context.Background())
			if err != nil || event.Kind != msb.StreamEventExited || event.ExitCode != 0 {
				t.Fatalf("Recv() = (%+v, %v), want the curl clean exit", event, err)
			}
		})
	}
}

func TestOpenStreamDoesNotFallBackWhenHelperPresent(t *testing.T) {
	request := guest.HTTPRequest{URL: "http://127.0.0.1:4096/event"}
	for _, tc := range []struct {
		name  string
		event msb.StreamEvent
	}{
		{
			name:  "failed event",
			event: msb.StreamEvent{Kind: msb.StreamEventFailed, Failure: "permission denied"},
		},
		{
			name:  "exit 127",
			event: msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 127},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sandbox := newRecordingSandbox()
			sandbox.FSValue_ = msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")})
			sandbox.streamFn = func(command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
				if command != guest.HelperPath {
					t.Fatalf("unexpected fallback command %q", command)
				}
				return msbtest.NewScriptedStreamHandle(tc.event), nil
			}

			stream, err := guesthelper.OpenStream(context.Background(), sandbox, request)
			if err != nil {
				t.Fatalf("OpenStream() error = %v", err)
			}
			defer stream.Close()
			event, err := stream.Recv(context.Background())
			if err != nil {
				t.Fatalf("Recv() error = %v", err)
			}
			if diff := cmp.Diff(tc.event, event); diff != "" {
				t.Fatalf("Recv() = %+v, want the helper's %+v (-want +got):\n%s", event, tc.event, diff)
			}
			if len(sandbox.streamCalls) != 1 {
				t.Fatalf("ExecStream calls = %d, want only the helper", len(sandbox.streamCalls))
			}
		})
	}
}

func TestOpenStreamDoesNotFallBackWhenHelperStartFailsWithHelperPresent(t *testing.T) {
	startErr := errors.New("helper start refused")
	sandbox := newRecordingSandbox()
	sandbox.FSValue_ = msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")})
	sandbox.streamFn = func(command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
		if command != guest.HelperPath {
			t.Fatalf("unexpected fallback command %q", command)
		}
		return nil, startErr
	}

	_, err := guesthelper.OpenStream(
		context.Background(), sandbox, guest.HTTPRequest{URL: "http://127.0.0.1:4096/event"},
	)
	if !errors.Is(err, startErr) {
		t.Fatalf("OpenStream() error = %v, want %v", err, startErr)
	}
	if len(sandbox.streamCalls) != 1 {
		t.Fatalf("ExecStream calls = %d, want only the helper", len(sandbox.streamCalls))
	}
}

func TestOpenStreamDoesNotFallBackWhenAvailabilityCheckFails(t *testing.T) {
	request := guest.HTTPRequest{URL: "http://127.0.0.1:4096/event"}
	t.Run("nonzero exit", func(t *testing.T) {
		sandbox := newRecordingSandbox()
		sandbox.FSValue_ = existsErrorFS{
			TestFS: msbtest.NewTestFS(nil),
			err:    errors.New("fs probe failed"),
		}
		exited := msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 127}
		sandbox.streamFn = func(command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			if command != guest.HelperPath {
				t.Fatalf("unexpected fallback command %q", command)
			}
			return msbtest.NewScriptedStreamHandle(exited), nil
		}

		stream, err := guesthelper.OpenStream(context.Background(), sandbox, request)
		if err != nil {
			t.Fatalf("OpenStream() error = %v", err)
		}
		defer stream.Close()
		event, err := stream.Recv(context.Background())
		if err != nil || !reflect.DeepEqual(event, exited) {
			t.Fatalf("Recv() = (%+v, %v), want %+v", event, err, exited)
		}
		if len(sandbox.streamCalls) != 1 {
			t.Fatalf("ExecStream calls = %d, want only the helper", len(sandbox.streamCalls))
		}
	})

	t.Run("synchronous start error", func(t *testing.T) {
		startErr := errors.New("helper start refused")
		sandbox := newRecordingSandbox()
		sandbox.FSValue_ = existsErrorFS{
			TestFS: msbtest.NewTestFS(nil),
			err:    errors.New("fs probe failed"),
		}
		sandbox.streamFn = func(command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			if command != guest.HelperPath {
				t.Fatalf("unexpected fallback command %q", command)
			}
			return nil, startErr
		}

		_, err := guesthelper.OpenStream(context.Background(), sandbox, request)
		if !errors.Is(err, startErr) {
			t.Fatalf("OpenStream() error = %v, want %v", err, startErr)
		}
		if len(sandbox.streamCalls) != 1 {
			t.Fatalf("ExecStream calls = %d, want only the helper", len(sandbox.streamCalls))
		}
	})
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
