package scripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDevtoolLauncherPropagatesExternalExecutable pins that the launcher
// resolves an explicit DEVTOOL path as one word even under a checkout path
// containing spaces, exports the checkout root, and preserves the helper's
// exit status.
func TestDevtoolLauncherPropagatesExternalExecutable(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	fixture := filepath.Join(root, "checkout with space")
	scriptDir := filepath.Join(fixture, "scripts")
	if err := os.MkdirAll(scriptDir, 0o750); err != nil {
		t.Fatalf("create scripts dir: %v", err)
	}
	launcher, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "devtool.sh"))
	if err != nil {
		t.Fatalf("read devtool launcher: %v", err)
	}
	launcherPath := filepath.Join(scriptDir, "devtool.sh")
	if err := os.WriteFile(launcherPath, launcher, 0o755); err != nil {
		t.Fatalf("copy devtool launcher: %v", err)
	}
	fakeDir := filepath.Join(root, "fake tools")
	if err := os.MkdirAll(fakeDir, 0o750); err != nil {
		t.Fatalf("create fake tools dir: %v", err)
	}
	fake := filepath.Join(fakeDir, "devtool fake")
	if err := os.WriteFile(
		fake,
		[]byte("#!/bin/sh\nprintf '%s\\n' \"$*\"\nprintf '%s\\n' \"$DEVTOOL_REPO_ROOT\"\nexit 7\n"),
		0o755,
	); err != nil {
		t.Fatalf("write fake devtool: %v", err)
	}

	result := RunScript(t, fixture, map[string]string{
		"DEVTOOL":           fake,
		"DEVTOOL_REPO_ROOT": "",
	}, launcherPath, "changed-files", "local")

	assertStatus(t, result, 7)
	lines := strings.Split(strings.TrimRight(result.Stdout, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("stdout = %q, want two lines", result.Stdout)
	}
	if lines[0] != "changed-files local" {
		t.Errorf("args = %q, want %q", lines[0], "changed-files local")
	}
	wantRoot := fixture
	if resolved, err := filepath.EvalSymlinks(fixture); err == nil {
		wantRoot = resolved
	}
	if lines[1] != wantRoot {
		t.Errorf("DEVTOOL_REPO_ROOT = %q, want %q", lines[1], wantRoot)
	}
}

// TestDevtoolLauncherBuildsHostBinaryAndCleansTemp pins that the default
// launcher path builds a host executable regardless of exported cross-build
// variables, runs it from a temporary directory whose path contains spaces,
// and removes that directory afterwards.
func TestDevtoolLauncherBuildsHostBinaryAndCleansTemp(t *testing.T) {
	t.Parallel()
	trackDevtoolInputs(t, repositoryRoot(t))
	root := t.TempDir()
	repoDir := filepath.Join(root, "repo with space")
	if err := os.MkdirAll(repoDir, 0o750); err != nil {
		t.Fatalf("create repo dir: %v", err)
	}
	repo := NewAt(t, repoDir)
	repo.Write("internal/foo/foo.go", "package foo\n")
	repo.Commit("base")
	repo.Write("internal/foo/foo.go", "package foo // x\n")
	tempDir := filepath.Join(root, "tmp with space")
	if err := os.MkdirAll(tempDir, 0o750); err != nil {
		t.Fatalf("create temp dir: %v", err)
	}

	result := RunScript(t, repo.Dir(), map[string]string{
		"DEVTOOL":           "",
		"DEVTOOL_REPO_ROOT": "",
		"GOOS":              "windows",
		"GOARCH":            "amd64",
		"TMPDIR":            tempDir,
	}, filepath.Join(repositoryRoot(t), "scripts", "devtool.sh"), "changed-files", "local")

	assertStatus(t, result, 0)
	if !strings.Contains(result.Stdout, "internal/foo/foo.go") {
		t.Fatalf("stdout = %q, want the changed file", result.Stdout)
	}
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		t.Fatalf("read temp dir: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "agents-sandbox-devtool") {
			t.Fatalf("temporary build directory %s was not removed", entry.Name())
		}
	}
}

// TestDevtoolLauncherRejectsNonExecutableOverride pins the diagnostic for an
// explicit DEVTOOL that is not an executable file.
func TestDevtoolLauncherRejectsNonExecutableOverride(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing-devtool")
	result := RunScript(t, t.TempDir(), map[string]string{"DEVTOOL": missing},
		filepath.Join(repositoryRoot(t), "scripts", "devtool.sh"), "changed-files", "local")

	assertStatus(t, result, 1)
	if !strings.Contains(result.Stderr, "is not an executable file") {
		t.Fatalf("stderr = %q, want the executable-file diagnostic", result.Stderr)
	}
}
