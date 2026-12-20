package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/session"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

func TestRunStartsRegisteredMaintenanceAfterSessionPrepare(t *testing.T) {
	initTestProjectDir(t)

	var mu sync.Mutex
	sessionStarted := false
	prunedAfterStart := false

	originalPrune := autoPrune
	autoPrune = func(_ context.Context, _ docker.Client, _ time.Duration, _ bool, _ termio.Reporter, _ ...state.Key) {
		mu.Lock()
		defer mu.Unlock()
		prunedAfterStart = sessionStarted
	}
	t.Cleanup(func() { autoPrune = originalPrune })

	originalSession := sessionRun
	sessionRun = func(ctx context.Context, opts options.RunOptions, _ options.Mode, _ session.UI) error {
		mu.Lock()
		sessionStarted = true
		mu.Unlock()
		opts.StartMaintenance(ctx)
		return nil
	}
	t.Cleanup(func() { sessionRun = originalSession })

	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun)
	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !prunedAfterStart {
		t.Error("the prune task ran before the session started maintenance")
	}
}

func TestRunDryRunVMStillRunsARealPrune(t *testing.T) {
	initTestProjectDir(t)

	var called, gotDryRun bool
	originalPrune := autoPrune
	autoPrune = func(_ context.Context, _ docker.Client, _ time.Duration, dryRun bool, _ termio.Reporter, _ ...state.Key) {
		called, gotDryRun = true, dryRun
	}
	t.Cleanup(func() { autoPrune = originalPrune })

	originalSession := sessionRun
	sessionRun = func(ctx context.Context, opts options.RunOptions, _ options.Mode, _ session.UI) error {
		opts.StartMaintenance(ctx)
		return nil
	}
	t.Cleanup(func() { sessionRun = originalSession })

	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--dry-run-vm")
	if err := root.Execute(); err != nil {
		t.Fatalf("run --dry-run-vm: %v", err)
	}
	if !called {
		t.Fatal("--dry-run-vm did not run the prune")
	}
	if gotDryRun {
		t.Error("--dry-run-vm prune ran in dry-run mode, want a real sweep")
	}
}
