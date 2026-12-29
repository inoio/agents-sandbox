package session

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/opener"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper/guesthelpertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/prepare"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

const guestFetcherFailure = "replaying the login callback in the VM failed"

func callbackRequest(url string) guest.HTTPRequest {
	return guest.HTTPRequest{Method: http.MethodGet, URL: url, Timeout: 110 * time.Second, Include: true}
}

func assertEmptyGuestResponse(t *testing.T, response opener.GuestResponse) {
	t.Helper()
	if response.Status != 0 || response.Header != nil || len(response.Body) != 0 {
		t.Fatalf("response %+v, want the zero value", response)
	}
}

func TestGuestFetcherReplaysCallbackWithHelper(t *testing.T) {
	var calls []string
	sb := &msbtest.MockSandbox{ExecCalls: &calls}
	url := "http://127.0.0.1:43117/callback?code=secret"
	key := guesthelpertest.ExecKey(callbackRequest(url))
	wantResponse := "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 2\r\n\r\nok"
	sb.ExecOut = map[string]msb.ShellResult{key: msbtest.NewTestResult(true, 0, wantResponse, "", nil)}

	response, err := guestFetcher(sb)(context.Background(), url)

	if err != nil || response.Status != http.StatusOK ||
		response.Header.Get("Content-Type") != "text/plain" || string(response.Body) != "ok" {
		t.Fatalf("response %+v, err %v", response, err)
	}
	if len(calls) != 1 || calls[0] != key {
		t.Fatalf("calls %q, want [%s]", calls, key)
	}
}

func TestGuestFetcherRetriesOnIPv6WhenIPv4IsRefused(t *testing.T) {
	var calls []string
	sb := &msbtest.MockSandbox{ExecCalls: &calls}
	url := "http://127.0.0.1:1455/auth/callback?code=c"
	retried := "http://[::1]:1455/auth/callback?code=c"
	ipv4Key := guesthelpertest.ExecKey(callbackRequest(url))
	ipv6Key := guesthelpertest.ExecKey(callbackRequest(retried))
	wantResponse := "HTTP/1.1 200 OK\r\n\r\n"
	sb.ExecOut = map[string]msb.ShellResult{
		ipv4Key: msbtest.NewTestResult(false, 3, "", "", nil),
		ipv6Key: msbtest.NewTestResult(true, 0, wantResponse, "", nil),
	}

	response, err := guestFetcher(sb)(context.Background(), url)

	if err != nil || response.Status != http.StatusOK || len(response.Body) != 0 {
		t.Fatalf("response %+v, err %v", response, err)
	}
	if len(calls) != 2 || calls[0] != ipv4Key || calls[1] != ipv6Key {
		t.Fatalf("calls %q, want [%s %s]", calls, ipv4Key, ipv6Key)
	}
}

// TestGuestFetcherRetriesOnlyTheCallbackHost covers the IPv6 retry rewriting
// just the first 127.0.0.1, not a later occurrence in the query.
func TestGuestFetcherRetriesOnlyTheCallbackHost(t *testing.T) {
	var calls []string
	sb := &msbtest.MockSandbox{ExecCalls: &calls}
	url := "http://127.0.0.1:1455/auth/callback?u=http://127.0.0.1:9999/x"
	retried := "http://[::1]:1455/auth/callback?u=http://127.0.0.1:9999/x"
	ipv4Key := guesthelpertest.ExecKey(callbackRequest(url))
	ipv6Key := guesthelpertest.ExecKey(callbackRequest(retried))
	sb.ExecOut = map[string]msb.ShellResult{
		ipv4Key: msbtest.NewTestResult(false, 3, "", "", nil),
		ipv6Key: msbtest.NewTestResult(true, 0, "HTTP/1.1 200 OK\r\n\r\n", "", nil),
	}

	response, err := guestFetcher(sb)(context.Background(), url)
	if err != nil || response.Status != http.StatusOK || len(response.Body) != 0 {
		t.Fatalf("response %+v, err %v", response, err)
	}
	if len(calls) != 2 || calls[0] != ipv4Key || calls[1] != ipv6Key {
		t.Fatalf("calls %q, want only the callback host rewritten", calls)
	}
}

func TestGuestFetcherErrorsNeverContainTheCallbackURL(t *testing.T) {
	url := "http://127.0.0.1:1455/cb?code=secret"
	retried := "http://[::1]:1455/cb?code=secret"
	originalKey := guesthelpertest.ExecKey(callbackRequest(url))
	retriedKey := guesthelpertest.ExecKey(callbackRequest(retried))
	for _, testCase := range []struct {
		name string
		sb   *msbtest.MockSandbox
	}{
		{
			name: "timeout exit",
			sb: &msbtest.MockSandbox{ExecOut: map[string]msb.ShellResult{
				originalKey: msbtest.NewTestResult(false, 4, "partial secret", "timeout "+url, nil),
			}},
		},
		{
			name: "connect exit on both hosts",
			sb: &msbtest.MockSandbox{ExecOut: map[string]msb.ShellResult{
				originalKey: msbtest.NewTestResult(false, 3, "", "connect "+url, nil),
				retriedKey:  msbtest.NewTestResult(false, 3, "", "connect "+retried, nil),
			}},
		},
		{
			name: "operational failure exit",
			sb: &msbtest.MockSandbox{ExecOut: map[string]msb.ShellResult{
				originalKey: msbtest.NewTestResult(false, 1, "", "failed "+url, nil),
			}},
		},
		{
			name: "exec error",
			sb: &msbtest.MockSandbox{
				FSValue_: msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")}),
				ExecErr:  errors.New("exec failed for " + url),
			},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			response, err := guestFetcher(testCase.sb)(context.Background(), url)
			if err == nil || err.Error() != guestFetcherFailure {
				t.Fatalf("err = %v, want the generic failure", err)
			}
			assertEmptyGuestResponse(t, response)
		})
	}
}

func TestGuestFetcherRejectsNonSuccessHelperExit(t *testing.T) {
	var calls []string
	sb := &msbtest.MockSandbox{ExecCalls: &calls}
	url := "http://127.0.0.1:1455/cb?code=secret"
	key := guesthelpertest.ExecKey(callbackRequest(url))
	sb.ExecOut = map[string]msb.ShellResult{
		key: msbtest.NewTestResult(
			false,
			5,
			"HTTP/1.1 500 Internal Server Error\r\n\r\n",
			"HTTP status 500",
			nil,
		),
	}

	response, err := guestFetcher(sb)(context.Background(), url)

	if err == nil || err.Error() != guestFetcherFailure {
		t.Fatalf("err = %v, want the generic failure", err)
	}
	assertEmptyGuestResponse(t, response)
	if len(calls) != 1 || calls[0] != key {
		t.Fatalf("calls %q, want only the IPv4 attempt", calls)
	}
}

func TestGuestFetcherDecodesChunkedResponse(t *testing.T) {
	var calls []string
	sb := &msbtest.MockSandbox{ExecCalls: &calls}
	url := "http://127.0.0.1:1455/cb?code=secret"
	key := guesthelpertest.ExecKey(callbackRequest(url))
	sb.ExecOut = map[string]msb.ShellResult{
		key: msbtest.NewTestResult(
			true,
			0,
			"HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nTransfer-Encoding: chunked\r\n\r\n"+
				"6\r\n<p>ok \r\n5\r\nlogin\r\n0\r\n\r\n",
			"",
			nil,
		),
	}

	response, err := guestFetcher(sb)(context.Background(), url)
	if err != nil {
		t.Fatalf("err %v", err)
	}
	if response.Status != http.StatusOK || response.Header.Get("Content-Type") != "text/html" ||
		string(response.Body) != "<p>ok login" {
		t.Fatalf("response %+v, want status 200, text/html, decoded body", response)
	}
}

func TestGuestFetcherRejectsMalformedFraming(t *testing.T) {
	url := "http://127.0.0.1:1455/cb?code=secret"
	key := guesthelpertest.ExecKey(callbackRequest(url))
	for _, raw := range []string{
		"not http at all",
		"",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nzz\r\n",
	} {
		t.Run(raw, func(t *testing.T) {
			sb := &msbtest.MockSandbox{ExecOut: map[string]msb.ShellResult{
				key: msbtest.NewTestResult(true, 0, raw, "", nil),
			}}

			response, err := guestFetcher(sb)(context.Background(), url)

			if err == nil || err.Error() != guestFetcherFailure {
				t.Fatalf("err = %v, want the generic failure", err)
			}
			assertEmptyGuestResponse(t, response)
		})
	}
}

func TestGuestFetcherToleratesTruncatedResponseBody(t *testing.T) {
	var calls []string
	sb := &msbtest.MockSandbox{ExecCalls: &calls}
	url := "http://127.0.0.1:1455/cb?code=secret"
	key := guesthelpertest.ExecKey(callbackRequest(url))
	sb.ExecOut = map[string]msb.ShellResult{
		key: msbtest.NewTestResult(true, 0, "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\npart", "", nil),
	}

	response, err := guestFetcher(sb)(context.Background(), url)

	if err != nil || response.Status != http.StatusOK || string(response.Body) != "part" {
		t.Fatalf("response %+v, err %v", response, err)
	}
}

func TestStartHostOpenerWatchesHomeVolumeAndReportsAfterStop(t *testing.T) {
	report := opener.Report{
		Refusals: []opener.Refusal{{Target: "file:///etc/passwd", Reason: "scheme not allowed"}},
		Omitted:  2,
	}
	watched := stubHostOpener(t, "/host/volumes/home-vol", report, errors.New("boom"))
	ui := &termiotest.Mock{}
	ses := &prepare.Session{Sandbox: &msbtest.MockSandbox{}, HomeVolume: "home-vol"}

	stop := startHostOpener(context.Background(), ses, true, ui)
	if len(ui.InfoCalls) != 0 {
		t.Fatalf("printed while attached: %v", ui.InfoCalls)
	}
	stop()

	if len(*watched) != 1 || (*watched)[0] != "/host/volumes/home-vol" {
		t.Fatalf("watched %v", *watched)
	}
	joined := strings.Join(ui.InfoCalls, "\n")
	if !strings.Contains(joined, "file:///etc/passwd (scheme not allowed)") || !strings.Contains(joined, "2 more") {
		t.Fatalf("info calls = %v", ui.InfoCalls)
	}
	if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "boom") {
		t.Fatalf("watch error not logged: %v", ui.VerboseCalls)
	}
}

func TestStartHostOpenerSkipsWhenDisabledOrWithoutVM(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		enabled bool
		ses     *prepare.Session
	}{
		{"disabled", false, &prepare.Session{Sandbox: &msbtest.MockSandbox{}, HomeVolume: "home-vol"}},
		{"no sandbox", true, &prepare.Session{HomeVolume: "home-vol"}},
		{"no home volume", true, &prepare.Session{Sandbox: &msbtest.MockSandbox{}}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			watched := stubHostOpener(t, "/host/volumes/home-vol", opener.Report{}, nil)
			ui := &termiotest.Mock{}
			startHostOpener(context.Background(), testCase.ses, testCase.enabled, ui)()
			if len(*watched) != 0 {
				t.Fatalf("watcher started: %v", *watched)
			}
			if testCase.name == "no sandbox" &&
				!strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "sandbox nil true") {
				t.Fatalf("verbose calls = %v, want the skip reason to name the missing sandbox", ui.VerboseCalls)
			}
		})
	}
}

// TestStartHostOpenerSkipsWhenVolumePathLookupFails covers a lookup that fails
// while still returning a path: it must not start the watcher.
func TestStartHostOpenerSkipsWhenVolumePathLookupFails(t *testing.T) {
	watched := stubHostOpener(t, "/host/volumes/home-vol", opener.Report{}, nil)
	resolveHomeVolumePath = func(context.Context, string) (string, error) {
		return "/host/volumes/home-vol", errors.New("lookup failed")
	}
	startHostOpener(
		context.Background(),
		&prepare.Session{Sandbox: &msbtest.MockSandbox{}, HomeVolume: "home-vol"},
		true,
		&termiotest.Mock{},
	)()
	if len(*watched) != 0 {
		t.Fatalf("watcher started despite a lookup error: %v", *watched)
	}
}

func TestStartHostOpenerSkipsWhenVolumePathUnavailable(t *testing.T) {
	watched := stubHostOpener(t, "", opener.Report{}, nil)
	ui := &termiotest.Mock{}
	startHostOpener(
		context.Background(),
		&prepare.Session{Sandbox: &msbtest.MockSandbox{}, HomeVolume: "home-vol"},
		true,
		ui,
	)()
	if len(*watched) != 0 {
		t.Fatalf("watcher started: %v", *watched)
	}
	if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "home volume path unavailable") {
		t.Fatalf("verbose calls = %v", ui.VerboseCalls)
	}
}

// TestReportHostOpenerOmittedBoundaries pins the omission report: a zero count
// says nothing, a positive one counts.
func TestReportHostOpenerOmittedBoundaries(t *testing.T) {
	ui := &termiotest.Mock{}
	reportHostOpener(opener.Report{Omitted: 1}, nil, ui)
	if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), "1 more") {
		t.Fatalf("info calls = %v, want the one omitted target", ui.InfoCalls)
	}
	ui = &termiotest.Mock{}
	reportHostOpener(opener.Report{Omitted: 0}, nil, ui)
	if strings.Contains(strings.Join(ui.InfoCalls, "\n"), "more") {
		t.Fatalf("info calls = %v, want nothing for zero omissions", ui.InfoCalls)
	}
}

func TestResolveHomeVolumePathUsesVolumeHandle(t *testing.T) {
	client := &msbtest.MockMsbClient{}
	client.GetVolumeFn = func(_ context.Context, name string) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name, Path_: "/host/" + name}, nil
	}
	msbtest.WithMsbMock(t, client)
	got, err := resolveHomeVolumePath(context.Background(), "home-vol")
	if err != nil || got != "/host/home-vol" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestResolveHomeVolumePathReportsLookupFailure(t *testing.T) {
	sentinel := errors.New("no such volume")
	client := &msbtest.MockMsbClient{}
	client.SetGetVolumeErr(sentinel)
	msbtest.WithMsbMock(t, client)
	_, err := resolveHomeVolumePath(
		context.Background(),
		"home-vol",
	)
	if err == nil || !strings.Contains(err.Error(), "home-vol") {
		t.Fatalf("err = %v", err)
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want it to wrap the lookup error", err)
	}
}

// TestWatchHostOpenerServesUntilCancelled runs the production watch seam on an
// empty home volume: it must start and stop cleanly without opening anything.
func TestWatchHostOpenerServesUntilCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	report, err := watchHostOpener(ctx, t.TempDir(), &msbtest.MockSandbox{})
	if err != nil || len(report.Refusals) != 0 {
		t.Fatalf("report %+v, err %v", report, err)
	}
}
