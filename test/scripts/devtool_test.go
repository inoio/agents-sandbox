package scripts

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/testutil"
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
	testutil.WriteExecutable(t, launcherPath, launcher)
	fakeDir := filepath.Join(root, "fake tools")
	if err := os.MkdirAll(fakeDir, 0o750); err != nil {
		t.Fatalf("create fake tools dir: %v", err)
	}
	fake := filepath.Join(fakeDir, "devtool fake")
	testutil.WriteExecutable(
		t,
		fake,
		[]byte("#!/bin/sh\nprintf '%s\\n' \"$*\"\nprintf '%s\\n' \"$DEVTOOL_REPO_ROOT\"\nexit 7\n"),
	)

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

// TestDevtoolLauncherForwardsSignalToBuiltChild pins that a signal delivered
// only to the launcher is forwarded to the built devtool child instead of
// letting the child outlive the launcher.
func TestDevtoolLauncherForwardsSignalToBuiltChild(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	checkout := filepath.Join(root, "checkout")
	scriptDir := filepath.Join(checkout, "scripts")
	if err := os.MkdirAll(scriptDir, 0o750); err != nil {
		t.Fatalf("create scripts dir: %v", err)
	}
	launcher, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "devtool.sh"))
	if err != nil {
		t.Fatalf("read devtool launcher: %v", err)
	}
	launcherPath := filepath.Join(scriptDir, "devtool.sh")
	testutil.WriteExecutable(t, launcherPath, launcher)

	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o750); err != nil {
		t.Fatalf("create bin dir: %v", err)
	}
	fakeGo := filepath.Join(binDir, "go")
	testutil.WriteExecutable(t, fakeGo, []byte(`#!/bin/sh
out=
while [ $# -gt 0 ]; do
	case "$1" in
	-o)
		out=$2
		shift 2
		;;
	*)
		shift
		;;
	esac
done
cat >"$out" <<'BINARY'
#!/bin/sh
trap 'echo term > "$LAUNCHER_TEST_SIGNAL"; exit 143' TERM
echo started > "$LAUNCHER_TEST_STARTED"
while :; do sleep 1; done
BINARY
chmod +x "$out"
`))

	started := filepath.Join(root, "started")
	signaled := filepath.Join(root, "signaled")
	cmd := scriptCommand(t, checkout, map[string]string{
		"DEVTOOL":           "",
		"DEVTOOL_REPO_ROOT": "",
		"PATH": binDir + string(
			os.PathListSeparator,
		) + os.Getenv(
			"PATH",
		), //testenv:allow the launcher build invokes go from PATH
		"LAUNCHER_TEST_STARTED": started,
		"LAUNCHER_TEST_SIGNAL":  signaled,
	}, launcherPath, "wait-for-review", "42", strings.Repeat("a", 40))
	if err := cmd.Start(); err != nil {
		t.Fatalf("start launcher: %v", err)
	}
	waitFor(t, "the built child to start", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal launcher: %v", err)
	}
	if status := waitForReviewExitStatus(t, cmd, 5*time.Second); status != 143 {
		t.Fatalf("launcher exit status = %d, want 143", status)
	}
	data, err := os.ReadFile(signaled)
	if err != nil {
		t.Fatalf("read child signal marker: %v", err)
	}
	if got := strings.TrimSpace(string(data)); got != "term" {
		t.Fatalf("child received %q, want term", got)
	}
}
