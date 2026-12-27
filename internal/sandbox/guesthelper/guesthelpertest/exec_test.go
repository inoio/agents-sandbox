package guesthelpertest

import (
	"bufio"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
)

func TestExecKeyJoinsHelperPathAndHTTPArgs(t *testing.T) {
	request := guest.HTTPRequest{
		Method:       http.MethodPost,
		URL:          "http://127.0.0.1:4096/session",
		Header:       http.Header{"X-Test": {"value"}},
		Timeout:      5 * time.Second,
		FailOnStatus: true,
		Include:      true,
	}
	want := guest.HelperPath +
		" http --method POST --header X-Test: value --timeout 5s --fail-on-status --include " +
		"http://127.0.0.1:4096/session"
	if got := ExecKey(request); got != want {
		t.Errorf("ExecKey() = %q, want %q", got, want)
	}
}

func TestIncludedResponseIsACompleteHTTPResponse(t *testing.T) {
	result := IncludedResponse(http.StatusBadRequest, `{"message":"no"}`)
	if result.ExitCode() != guest.ExitOK {
		t.Errorf("exit code = %d, want %d", result.ExitCode(), guest.ExitOK)
	}
	response, err := http.ReadResponse(bufio.NewReader(strings.NewReader(result.Stdout())), nil)
	if err != nil {
		t.Fatalf("ReadResponse: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if response.Status != "400 Bad Request" || string(body) != `{"message":"no"}` {
		t.Errorf("response = %q %q, want 400 Bad Request with the body", response.Status, body)
	}
}
