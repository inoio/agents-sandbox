package guesthelpertest

import (
	"net/http"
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
