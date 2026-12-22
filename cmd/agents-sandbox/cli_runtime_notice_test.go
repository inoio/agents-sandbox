package main

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtimemigration"
	"github.com/inoio/agents-sandbox/internal/sandbox/session"
)

func TestRunShowsRuntimeNoticeAfterPreparedSession(t *testing.T) {
	initTestProjectDir(t)
	var called, sessionReturned bool
	original := showRuntimeNotice
	showRuntimeNotice = func(runtimemigration.UI) {
		called = true
		if !sessionReturned {
			t.Error("the runtime notice was shown before the attach session returned")
		}
	}
	t.Cleanup(func() { showRuntimeNotice = original })

	originalSession := sessionRun
	sessionRun = func(ctx context.Context, opts options.RunOptions, _ options.Mode, _ session.UI) error {
		opts.StartMaintenance(ctx)
		sessionReturned = true
		return nil
	}
	t.Cleanup(func() { sessionRun = originalSession })

	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun)
	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !called {
		t.Error("the runtime notice was not shown after a prepared session")
	}
}

func TestRunSkipsRuntimeNoticeOnPreview(t *testing.T) {
	initTestProjectDir(t)
	var called bool
	original := showRuntimeNotice
	showRuntimeNotice = func(runtimemigration.UI) { called = true }
	t.Cleanup(func() { showRuntimeNotice = original })

	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--dry-run")
	if err := root.Execute(); err != nil {
		t.Fatalf("run --dry-run: %v", err)
	}
	if called {
		t.Error("the runtime notice was shown on a preview")
	}
}
