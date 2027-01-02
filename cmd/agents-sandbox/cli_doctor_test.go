//go:build linux

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/doctor"
	"github.com/inoio/agents-sandbox/internal/sandbox/doctor/doctortest"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func expectDoctorFailure(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected doctor to report a preflight failure; got nil error")
	}
	if !strings.Contains(err.Error(), "preflight failed") {
		t.Errorf("expected error 'preflight failed'; got: %v", err)
	}
}

func expectDoctorSuccess(t *testing.T, ui *termiotest.Mock, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("expected doctor to pass; got error: %v", err)
	}
	found := false
	for _, call := range ui.InfoCalls {
		if strings.TrimSpace(call) == "doctor: all checks passed" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected info 'doctor: all checks passed'; got: %v", ui.InfoCalls)
	}
}

func TestDoctorAllChecksFail(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "doctor")
	doctortest.MockedCheckAll(t, false)

	err := cmd.Execute()

	expectDoctorFailure(t, err)
}

func TestDoctorAllChecksPass(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, "doctor")
	doctortest.MockedEnsureInstalled(t, false)

	// msb must be resolvable for a clean pass: put a fake msb binary on PATH.
	binDir := t.TempDir()
	for _, name := range []string{"docker", "git", "msb"} {
		f, err := os.OpenFile(filepath.Join(binDir, name), os.O_CREATE|os.O_WRONLY, 0o755)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("#!/bin/sh\n"); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	t.Setenv("PATH", binDir)
	t.Setenv("HOME", t.TempDir())

	err := cmd.Execute()

	expectDoctorSuccess(t, ui, err)
}

func TestDoctorPointsTheSDKAtThePrivateRuntimeBeforeItsChecks(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "doctor")
	var events []string
	orig := applyPreviewHome
	applyPreviewHome = func() error { events = append(events, "home"); return nil }
	t.Cleanup(func() { applyPreviewHome = orig })
	origCheck := doctor.SetCheckAll(func(context.Context, docker.Client, termio.Logger) bool {
		events = append(events, "checks")
		return true
	})
	t.Cleanup(func() { doctor.SetCheckAll(origCheck) })

	if err := cmd.Execute(); err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if diff := cmp.Diff([]string{"home", "checks"}, events, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("events = %v, want the private home applied before the checks (-want +got):\n%s", events, diff)
	}
}

func TestDoctorReportsAPrivateHomeError(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "doctor")
	orig := applyPreviewHome
	applyPreviewHome = func() error { return errors.New("home boom") }
	t.Cleanup(func() { applyPreviewHome = orig })
	doctortest.MockedCheckAll(t, true)

	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "home boom") {
		t.Fatalf("doctor error = %v, want the private-home failure", err)
	}
}

func TestDoctorRefusesARuntimeHomeTooLongForSocketsBeforeInstalling(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "doctor")
	rejectRuntimeSocketPath(t)
	var checksRan bool
	origCheck := doctor.SetCheckAll(func(context.Context, docker.Client, termio.Logger) bool {
		checksRan = true
		return true
	})
	t.Cleanup(func() { doctor.SetCheckAll(origCheck) })

	err := cmd.Execute()

	if !errors.Is(err, errSocketPathTooLong) {
		t.Errorf("doctor error = %v, want the socket path refusal", err)
	}
	if checksRan {
		t.Error("doctor ran the prerequisite checks, which install the runtime, under a refused home")
	}
}
