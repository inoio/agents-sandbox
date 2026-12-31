package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestLaunchCommand(t *testing.T) {
	if launchCommand(nil) {
		t.Error("a nil command must not launch")
	}
	if !launchCommand(&cobra.Command{Use: naming.Prefix}) {
		t.Errorf("the bare root command (implied run) must launch")
	}
	for _, name := range []string{cmdRun, cmdShell} {
		if !launchCommand(&cobra.Command{Use: name}) {
			t.Errorf("%s must launch", name)
		}
	}
	for _, name := range []string{cmdList, cmdImage, cmdPrune, cmdDoctor, cmdBuild, cmdMigrate, cmdReset, cmdEdit} {
		if launchCommand(&cobra.Command{Use: name}) {
			t.Errorf("%s must not launch", name)
		}
	}
}

func TestCommandRefreshesImageCache(t *testing.T) {
	if commandRefreshesImageCache(nil) {
		t.Error("a nil command must not refresh")
	}
	if !commandRefreshesImageCache(&cobra.Command{Use: naming.Prefix}) {
		t.Errorf("the bare root command (implied run) must refresh")
	}
	for _, name := range []string{cmdRun, cmdShell, cmdMigrate, cmdReset, cmdEdit} {
		if !commandRefreshesImageCache(&cobra.Command{Use: name}) {
			t.Errorf("%s must refresh", name)
		}
	}
	for _, name := range []string{cmdList, cmdImage, cmdPrune, cmdDoctor, cmdBuild} {
		if commandRefreshesImageCache(&cobra.Command{Use: name}) {
			t.Errorf("%s must not refresh", name)
		}
	}
}

// TestRunImageCacheRefreshWarnsOnFailure pins that a refresh failure never
// aborts the command: the error is surfaced as a warning and swallowed.
func TestRunImageCacheRefreshWarnsOnFailure(t *testing.T) {
	oldRefresh := refreshImageCache
	refreshImageCache = func(context.Context, image.CacheRefreshUI) (image.CacheRefreshReport, error) {
		return image.CacheRefreshReport{}, errors.New("cache walk failed")
	}
	t.Cleanup(func() { refreshImageCache = oldRefresh })

	ui := &termiotest.Mock{}
	runImageCacheRefresh(context.Background(), ui)

	if len(ui.WarnCalls) != 1 {
		t.Fatalf("WarnCalls = %v, want a single warning", ui.WarnCalls)
	}
	if !strings.Contains(ui.WarnCalls[0], "cache walk failed") {
		t.Errorf("warning %q must name the refresh error", ui.WarnCalls[0])
	}
}

// TestPreflightRefreshesImageCache drives the root preflight through a real
// command: a sandbox-creating command must refresh the runner image cache after
// a successful runtime preparation, and an inspecting command must not.
func TestPreflightRefreshesImageCache(t *testing.T) {
	oldPrepare := prepareMSBRuntime
	prepareMSBRuntime = func(context.Context, termio.Logger, string) error { return nil }
	t.Cleanup(func() { prepareMSBRuntime = oldPrepare })

	oldRefresh := refreshImageCache
	t.Cleanup(func() { refreshImageCache = oldRefresh })

	t.Run("matching command refreshes", func(t *testing.T) {
		initTestProjectDir(t)
		var calls int
		refreshImageCache = func(context.Context, image.CacheRefreshUI) (image.CacheRefreshReport, error) {
			calls++
			return image.CacheRefreshReport{}, nil
		}

		root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{AttachCode: 0}, cmdRun)
		if err := root.Execute(); err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		if calls != 1 {
			t.Errorf("refreshImageCache calls = %d, want 1", calls)
		}
	})

	t.Run("bare root refreshes", func(t *testing.T) {
		initTestProjectDir(t)
		var calls int
		refreshImageCache = func(context.Context, image.CacheRefreshUI) (image.CacheRefreshReport, error) {
			calls++
			return image.CacheRefreshReport{}, nil
		}

		root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{AttachCode: 0})
		if err := root.Execute(); err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		if calls != 1 {
			t.Errorf("refreshImageCache calls = %d, want 1 for the implied root run", calls)
		}
	})

	t.Run("non-matching command does not refresh", func(t *testing.T) {
		var calls int
		refreshImageCache = func(context.Context, image.CacheRefreshUI) (image.CacheRefreshReport, error) {
			calls++
			return image.CacheRefreshReport{}, nil
		}

		root, _ := setupCommandFixtures(t, cmdList)
		if err := root.Execute(); err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		if calls != 0 {
			t.Errorf("refreshImageCache calls = %d, want 0", calls)
		}
	})

	t.Run("dry-run preview does not refresh", func(t *testing.T) {
		initTestProjectDir(t)
		var calls int
		refreshImageCache = func(context.Context, image.CacheRefreshUI) (image.CacheRefreshReport, error) {
			calls++
			return image.CacheRefreshReport{}, nil
		}

		mock := &msbtest.MockMsbClient{}
		root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{}, cmdRun, "--dry-run")
		setupAbsentImagePreviewMocks(t, mock)
		if err := root.Execute(); err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		if calls != 0 {
			t.Errorf("refreshImageCache calls = %d, want 0 on a preview", calls)
		}
	})
}
