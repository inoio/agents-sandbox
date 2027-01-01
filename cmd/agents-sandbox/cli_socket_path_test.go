package main

import (
	"context"
	"errors"
	"testing"

	"github.com/inoio/agents-sandbox/internal/termio"
)

var errSocketPathTooLong = errors.New("runtime home too long")

func rejectRuntimeSocketPath(t *testing.T) {
	t.Helper()
	original := checkRuntimeSocketPath
	checkRuntimeSocketPath = func() error { return errSocketPathTooLong }
	t.Cleanup(func() { checkRuntimeSocketPath = original })
}

func TestSandboxCreatingCommandsRefuseALongSocketPathBeforePreparing(t *testing.T) {
	for _, args := range [][]string{{}, {cmdRun}, {cmdShell}, {cmdRun, "--dry-run-vm"}} {
		initTestProjectDir(t)
		rejectRuntimeSocketPath(t)
		original := prepareMSBRuntime
		prepareMSBRuntime = func(context.Context, termio.Logger, string) error {
			t.Errorf("%q: the runtime was prepared", args)
			return nil
		}
		t.Cleanup(func() { prepareMSBRuntime = original })
		cmd, ui := setupCommandFixtures(t, args...)

		if err := cmd.Execute(); !errors.Is(err, errSocketPathTooLong) {
			t.Errorf("%q: error = %v, want the socket path refusal", args, err)
		}
		if len(ui.ConfirmCalls) != 0 {
			t.Errorf("%q: asked %v before refusing", args, ui.ConfirmCalls)
		}
	}
}

func TestPreviewAndReadOnlyCommandsIgnoreALongSocketPath(t *testing.T) {
	for _, args := range [][]string{{cmdRun, "--dry-run"}, {"list"}} {
		initTestProjectDir(t)
		rejectRuntimeSocketPath(t)
		cmd, _ := setupCommandFixtures(t, args...)

		if err := cmd.Execute(); errors.Is(err, errSocketPathTooLong) {
			t.Errorf("%q: refused for the socket path", args)
		}
	}
}
