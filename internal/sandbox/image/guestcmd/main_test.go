package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	mocks "github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

func TestMain(m *testing.M) {
	mocks.InitFailFastMocks(m)
}

func TestRunUnknownVerbIsUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"nope"}, strings.NewReader(""), &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "usage") {
		t.Fatalf("stderr = %q, want usage", stderr.String())
	}
}

func TestRunNoArgsIsUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(nil, strings.NewReader(""), &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "usage") {
		t.Fatalf("stderr = %q, want usage", stderr.String())
	}
}

func TestHelperExitConstantsMatchGuestContract(t *testing.T) {
	if exitOK != guest.ExitOK ||
		exitFailure != guest.ExitFailure ||
		exitUsage != guest.ExitUsage ||
		exitConnect != guest.ExitConnect ||
		exitTimeout != guest.ExitTimeout ||
		exitHTTPStatus != guest.ExitHTTPStatus {
		t.Fatalf(
			"helper exit constants (%d,%d,%d,%d,%d,%d) do not match guest contract (%d,%d,%d,%d,%d,%d)",
			exitOK,
			exitFailure,
			exitUsage,
			exitConnect,
			exitTimeout,
			exitHTTPStatus,
			guest.ExitOK,
			guest.ExitFailure,
			guest.ExitUsage,
			guest.ExitConnect,
			guest.ExitTimeout,
			guest.ExitHTTPStatus,
		)
	}
}
