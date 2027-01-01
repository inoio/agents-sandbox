package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	devtoolgit "github.com/inoio/agents-sandbox/internal/devtool/git"
)

func TestRunCIGuardsHelp(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"somepath", "--help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := runCIGuards(context.Background(), args, &stdout, &stderr, envMap(), func() (string, error) {
				t.Error("working directory must not be resolved for help")
				return "", nil
			})
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			if !strings.Contains(stdout.String(), "devtool ci-guards") ||
				!strings.Contains(stdout.String(), "Usage:") {
				t.Fatalf("stdout = %q, want help", stdout.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunCIGuardsUsageErrors(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantStderr string
	}{
		{
			name:       "unknown flag",
			args:       []string{"--bogus"},
			wantStderr: "ci-guards: unknown flag: --bogus\nusage: ci-guards [ROOT]\n",
		},
		{
			name:       "extra argument",
			args:       []string{"/a", "/b"},
			wantStderr: "ci-guards: unexpected argument: /b\nusage: ci-guards [ROOT]\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := runCIGuards(context.Background(), tc.args, &stdout, &stderr, envMap(), func() (string, error) {
				t.Error("working directory must not be resolved for usage errors")
				return "", nil
			})
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if stderr.String() != tc.wantStderr {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tc.wantStderr)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

func TestRunCIGuardsRootSelection(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		env   map[string]string
		getwd func() (string, error)
		want  string
	}{
		{
			name: "explicit root overrides environment",
			args: []string{"/arg-root"},
			env:  map[string]string{"DEVTOOL_REPO_ROOT": "/env-root"},
			getwd: func() (string, error) {
				t.Error("working directory must not be read when a root is given")
				return "", nil
			},
			want: "/arg-root",
		},
		{
			name: "environment root",
			env:  map[string]string{"DEVTOOL_REPO_ROOT": "/env-root"},
			getwd: func() (string, error) {
				t.Error("working directory must not be read when DEVTOOL_REPO_ROOT is set")
				return "", nil
			},
			want: "/env-root",
		},
		{
			name:  "working directory",
			getwd: func() (string, error) { return "/current-root", nil },
			want:  "/current-root",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var captured string
			previous := ciGuards
			ciGuards = func(_ context.Context, _ devtoolgit.Runner, root string) []string {
				captured = root
				return nil
			}
			t.Cleanup(func() { ciGuards = previous })
			var stdout, stderr bytes.Buffer
			status := runCIGuards(
				context.Background(),
				tc.args,
				&stdout,
				&stderr,
				envValues(tc.env),
				tc.getwd,
			)
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			if captured != tc.want {
				t.Fatalf("checked root = %q, want %q", captured, tc.want)
			}
			if stdout.Len() != 0 || stderr.Len() != 0 {
				t.Fatalf("stdout = %q, stderr = %q, want both empty", stdout.String(), stderr.String())
			}
		})
	}
}

func TestRunCIGuardsWorkingDirectoryFailure(t *testing.T) {
	previous := ciGuards
	ciGuards = func(context.Context, devtoolgit.Runner, string) []string {
		t.Error("checker must not run without a root")
		return nil
	}
	t.Cleanup(func() { ciGuards = previous })
	var stdout, stderr bytes.Buffer
	status := runCIGuards(
		context.Background(),
		nil,
		&stdout,
		&stderr,
		envMap(),
		func() (string, error) { return "", errors.New("nope") },
	)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	want := "ci-guards: cannot determine working directory: nope\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestRegisteredCIGuardsCommand(t *testing.T) {
	var entry *command
	for index := range commands {
		if commands[index].name == "ci-guards" {
			entry = &commands[index]
			break
		}
	}
	if entry == nil {
		t.Fatal("ci-guards command is not registered")
	}
	var capturedRoot string
	previousCheck := ciGuards
	ciGuards = func(_ context.Context, _ devtoolgit.Runner, root string) []string {
		capturedRoot = root
		return nil
	}
	t.Cleanup(func() { ciGuards = previousCheck })
	previousWorkingDirectory := workingDirectory
	workingDirectory = func() (string, error) { return "/registered-root", nil }
	t.Cleanup(func() { workingDirectory = previousWorkingDirectory })

	var stdout, stderr bytes.Buffer
	status := entry.run(commandContext{
		ctx:    context.Background(),
		args:   nil,
		stdout: &stdout,
		stderr: &stderr,
		getenv: envMap(),
	})
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if capturedRoot != "/registered-root" {
		t.Fatalf("checked root = %q, want /registered-root", capturedRoot)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("stdout = %q, stderr = %q, want both empty", stdout.String(), stderr.String())
	}
}

func TestRunCIGuardsViolations(t *testing.T) {
	cases := []struct {
		name       string
		violations []string
		wantStatus int
		wantStdout string
		wantStderr string
	}{
		{
			name:       "clean",
			wantStatus: 0,
		},
		{
			name:       "single violation",
			violations: []string{"only"},
			wantStatus: 1,
			wantStdout: "ci-guards: 1 violation(s) found\n",
			wantStderr: "ci-guards: only\n",
		},
		{
			name:       "violations",
			violations: []string{"first", "second\n    + diff"},
			wantStatus: 1,
			wantStdout: "ci-guards: 2 violation(s) found\n",
			wantStderr: "ci-guards: first\nci-guards: second\n    + diff\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			previous := ciGuards
			ciGuards = func(context.Context, devtoolgit.Runner, string) []string {
				return tc.violations
			}
			t.Cleanup(func() { ciGuards = previous })
			var stdout, stderr bytes.Buffer
			status := runCIGuards(
				context.Background(),
				[]string{"/root"},
				&stdout,
				&stderr,
				envMap(),
				func() (string, error) { return "", nil },
			)
			if status != tc.wantStatus {
				t.Fatalf("status = %d, want %d", status, tc.wantStatus)
			}
			if stdout.String() != tc.wantStdout {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tc.wantStdout)
			}
			if stderr.String() != tc.wantStderr {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}
