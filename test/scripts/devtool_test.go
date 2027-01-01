package scripts

import (
	"bytes"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestDevtoolLauncherCancellationListMatchesCommands pins that the launcher's
// honors_cancellation case list stays in sync with the cancellation-aware
// entries in cmd/devtool/registry.go.
func TestDevtoolLauncherCancellationListMatchesCommands(t *testing.T) {
	t.Parallel()
	root := repositoryRoot(t)
	launcher, err := os.ReadFile(filepath.Join(root, "scripts", "devtool.sh"))
	if err != nil {
		t.Fatalf("read devtool launcher: %v", err)
	}
	shellListPattern := regexp.MustCompile(`(?s)honors_cancellation\(\) \{\s*case "\$\{1:-\}" in\s*(.*?)\)`)
	shellMatch := shellListPattern.FindSubmatch(launcher)
	if shellMatch == nil {
		t.Fatal("could not find honors_cancellation in scripts/devtool.sh")
	}
	launcherCommands := strings.Split(string(shellMatch[1]), "|")

	registrySource, err := os.ReadFile(filepath.Join(root, "cmd", "devtool", "registry.go"))
	if err != nil {
		t.Fatalf("read devtool registry: %v", err)
	}
	entryPattern := regexp.MustCompile(`(?ms)^\t\{\n(.*?)^\t\},`)
	namePattern := regexp.MustCompile(`(?m)^\t\tname:\s*"([a-z0-9-]+)",`)
	cancelPattern := regexp.MustCompile(`(?m)^\t\tcancellationAware:\s+true,`)
	entries := entryPattern.FindAllSubmatch(registrySource, -1)
	if len(entries) == 0 {
		t.Fatal("could not find commands in cmd/devtool/registry.go")
	}
	commandSet := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		nameMatch := namePattern.FindSubmatch(entry[1])
		if nameMatch == nil {
			t.Fatal("registry entry is missing a name")
		}
		if cancelPattern.Match(entry[1]) {
			commandSet[string(nameMatch[1])] = struct{}{}
		}
	}
	launcherSet := make(map[string]struct{}, len(launcherCommands))
	for _, command := range launcherCommands {
		launcherSet[strings.TrimSpace(command)] = struct{}{}
	}
	for command := range commandSet {
		if _, ok := launcherSet[command]; !ok {
			t.Errorf("launcher honors_cancellation is missing %q", command)
		}
	}
	for command := range launcherSet {
		if _, ok := commandSet[command]; !ok {
			t.Errorf("launcher honors_cancellation lists unknown command %q", command)
		}
	}
}

func startLauncherCommand(t *testing.T, cmd *exec.Cmd) *commandWait {
	t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start launcher: %v", err)
	}
	waited := watchCommand(cmd)
	t.Cleanup(func() {
		_ = syscall.Kill(
			-cmd.Process.Pid,
			syscall.SIGKILL,
		) //testenv:allow reaps the launcher process group the test started
		select {
		case <-waited.done:
		case <-time.After(5 * time.Second):
		}
	})
	return waited
}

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
	realBinary := devtoolBinary(t)
	binDir := t.TempDir()
	testutil.WriteExecutable(t, filepath.Join(binDir, "go"), []byte(`#!/bin/sh
set -eu
if [ -n "${GOOS:-}" ] || [ -n "${GOARCH:-}" ]; then
  echo "fake go saw GOOS=${GOOS:-} GOARCH=${GOARCH:-}" >&2
  exit 1
fi
out=
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
cp "$FAKE_GO_BINARY_SOURCE" "$out"
`))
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
		"PATH": binDir + string(
			os.PathListSeparator,
		) + os.Getenv(
			"PATH",
		), //testenv:allow the fake go shim runs beside the caller's tools
		"FAKE_GO_BINARY_SOURCE": realBinary,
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
// letting the child outlive the launcher, across the cancellation-aware
// commands the launcher runs in the background.
func TestDevtoolLauncherForwardsSignalToBuiltChild(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name   string
		signal syscall.Signal
		want   int
		marker string
	}{
		{name: "TERM", signal: syscall.SIGTERM, want: 143, marker: "term"},
		{name: "HUP", signal: syscall.SIGHUP, want: 129, marker: "hup"},
	} {
		for _, command := range []string{
			"wait-for-review",
			"request-coderabbit-review",
			"wait-for-greptile",
			"enqueue-pr",
		} {
			args := []string{command, "42", strings.Repeat("a", 40)}
			t.Run(testCase.name+"/"+command, func(t *testing.T) {
				t.Parallel()
				testDevtoolLauncherForwardsSignal(t, testCase.signal, testCase.want, testCase.marker, args)
			})
		}
	}
}

type launcherSignalFixture struct {
	command  *exec.Cmd
	started  string
	signaled string
}

func newLauncherSignalFixture(
	t *testing.T,
	args []string,
	extraEnv map[string]string,
) launcherSignalFixture {
	t.Helper()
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
trap 'echo hup > "$LAUNCHER_TEST_SIGNAL"; exit 129' HUP
echo started > "$LAUNCHER_TEST_STARTED"
while :; do sleep 1; done
BINARY
chmod +x "$out"
`))

	started := filepath.Join(root, "started")
	signaled := filepath.Join(root, "signaled")
	environment := map[string]string{
		"DEVTOOL":           "",
		"DEVTOOL_REPO_ROOT": "",
		"PATH": binDir + string(
			os.PathListSeparator,
		) + os.Getenv(
			"PATH",
		), //testenv:allow the launcher build invokes go from PATH
		"LAUNCHER_TEST_STARTED": started,
		"LAUNCHER_TEST_SIGNAL":  signaled,
	}
	maps.Copy(environment, extraEnv)
	return launcherSignalFixture{
		command:  scriptCommand(t, checkout, environment, launcherPath, args...),
		started:  started,
		signaled: signaled,
	}
}

func testDevtoolLauncherForwardsSignal(
	t *testing.T,
	signal syscall.Signal,
	want int,
	marker string,
	args []string,
) {
	t.Helper()
	fixture := newLauncherSignalFixture(t, args, nil)
	waited := startLauncherCommand(t, fixture.command)
	waitFor(t, "the built child to start", func() bool {
		_, err := os.Stat(fixture.started)
		return err == nil
	})
	if err := fixture.command.Process.Signal(signal); err != nil {
		t.Fatalf("signal launcher: %v", err)
	}
	if status := waited.wait(t, 5*time.Second); status != want {
		t.Fatalf("launcher exit status = %d, want %d", status, want)
	}
	data, err := os.ReadFile(fixture.signaled)
	if err != nil {
		t.Fatalf("read child signal marker: %v", err)
	}
	if got := strings.TrimSpace(string(data)); got != marker {
		t.Fatalf("child received %q, want %s", got, marker)
	}
}

// TestDevtoolLauncherForwardsSignalWhenChildStartsBeforePIDCapture pins that a
// signal arriving after the background child reports ready but before the
// launcher assigns child_pid=$! is deferred and forwarded to that child.
func TestDevtoolLauncherForwardsSignalWhenChildStartsBeforePIDCapture(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name        string
		want        int
		marker      string
		shellSignal string
	}{
		{name: "TERM", want: 143, marker: "term", shellSignal: "TERM"},
		{name: "HUP", want: 129, marker: "hup", shellSignal: "HUP"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			bashEnvPath := filepath.Join(t.TempDir(), "inject-signal.sh")
			bashEnv := `inject_signal() {
	case "${BASH_COMMAND:-}" in
	'child_pid=$!')
		trap - DEBUG
		attempts=0
		while [ ! -f "$LAUNCHER_TEST_STARTED" ] && [ "$attempts" -lt 500 ]; do
			sleep 0.01
			attempts=$((attempts + 1))
		done
		kill -s "$LAUNCHER_TEST_FORWARD_SIGNAL" $$
		;;
	esac
}
trap inject_signal DEBUG
`
			if err := os.WriteFile(bashEnvPath, []byte(bashEnv), 0o600); err != nil {
				t.Fatalf("write bash env: %v", err)
			}
			fixture := newLauncherSignalFixture(
				t,
				[]string{"wait-for-review", "42", strings.Repeat("a", 40)},
				map[string]string{
					"BASH_ENV":                     bashEnvPath,
					"LAUNCHER_TEST_FORWARD_SIGNAL": testCase.shellSignal,
				},
			)
			waited := startLauncherCommand(t, fixture.command)
			waitFor(t, "the built child to start", func() bool {
				_, err := os.Stat(fixture.started)
				return err == nil
			})
			if status := waited.wait(t, 5*time.Second); status != testCase.want {
				t.Fatalf("launcher exit status = %d, want %d", status, testCase.want)
			}
			data, err := os.ReadFile(fixture.signaled)
			if err != nil {
				t.Fatalf("read child signal marker: %v", err)
			}
			if got := strings.TrimSpace(string(data)); got != testCase.marker {
				t.Fatalf("child received %q, want %s", got, testCase.marker)
			}
		})
	}
}

// TestDevtoolLauncherKeepsFirstDeferredSignalBeforePIDCapture pins that a
// second signal arriving before child_pid=$! does not replace the first
// deferred signal forwarded to the child.
func TestDevtoolLauncherKeepsFirstDeferredSignalBeforePIDCapture(t *testing.T) {
	t.Parallel()
	bashEnvPath := filepath.Join(t.TempDir(), "inject-signal.sh")
	bashEnv := `inject_signal() {
	case "${BASH_COMMAND:-}" in
	'child_pid=$!')
		trap - DEBUG
		attempts=0
		while [ ! -f "$LAUNCHER_TEST_STARTED" ] && [ "$attempts" -lt 500 ]; do
			sleep 0.01
			attempts=$((attempts + 1))
		done
		forward_signal 143 TERM
		forward_signal 129 HUP
		;;
	esac
}
trap inject_signal DEBUG
`
	if err := os.WriteFile(bashEnvPath, []byte(bashEnv), 0o600); err != nil {
		t.Fatalf("write bash env: %v", err)
	}
	fixture := newLauncherSignalFixture(
		t,
		[]string{"wait-for-review", "42", strings.Repeat("a", 40)},
		map[string]string{"BASH_ENV": bashEnvPath},
	)
	waited := startLauncherCommand(t, fixture.command)
	if status := waited.wait(t, 5*time.Second); status != 143 {
		t.Fatalf("launcher exit status = %d, want 143", status)
	}
	data, err := os.ReadFile(fixture.signaled)
	if err != nil {
		t.Fatalf("read child signal marker: %v", err)
	}
	if got := strings.TrimSpace(string(data)); got != "term" {
		t.Fatalf("child received %q, want term", got)
	}
}

// TestDevtoolLauncherStopsForegroundCommandOnCtrlC pins that a non-cancellation
// command keeps normal foreground Ctrl+C delivery, stopping the launcher and
// its git subprocess instead of leaving the child blocking on ignored SIGINT.
func TestDevtoolLauncherStopsForegroundCommandOnCtrlC(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	repoDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(repoDir, 0o750); err != nil {
		t.Fatalf("create repo dir: %v", err)
	}
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o750); err != nil {
		t.Fatalf("create bin dir: %v", err)
	}
	realBinary := devtoolBinary(t)
	testutil.WriteExecutable(t, filepath.Join(binDir, "go"), []byte(`#!/bin/sh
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
cp "$FAKE_GO_BINARY_SOURCE" "$out"
`))
	testutil.WriteExecutable(t, filepath.Join(binDir, "git"), []byte(`#!/bin/sh
child_pid=
trap 'if [ -n "$child_pid" ]; then kill "$child_pid" 2>/dev/null; wait "$child_pid" 2>/dev/null; fi; echo stopped > "$CTRLC_STOPPED"; exit 130' INT TERM
(
	echo started > "$CTRLC_STARTED"
	exec sleep 300
) &
child_pid=$!
wait "$child_pid"
`))
	started := filepath.Join(root, "started")
	stopped := filepath.Join(root, "stopped")
	cmd := scriptCommand(t, repoDir, map[string]string{
		"DEVTOOL":               "",
		"DEVTOOL_REPO_ROOT":     "",
		"FAKE_GO_BINARY_SOURCE": realBinary,
		"PATH": binDir + string(
			os.PathListSeparator,
		) + os.Getenv(
			"PATH",
		), //testenv:allow the launcher build invokes go and git from PATH
		"CTRLC_STARTED": started,
		"CTRLC_STOPPED": stopped,
	}, filepath.Join(repositoryRoot(t), "scripts", "devtool.sh"), "changed-files", "local")
	waited := startLauncherCommand(t, cmd)
	waitFor(t, "the foreground git child to start", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	if err := syscall.Kill(
		-cmd.Process.Pid,
		syscall.SIGINT,
	); err != nil { //testenv:allow simulates terminal Ctrl+C to the test's launcher group
		t.Fatalf("send SIGINT to launcher group: %v", err)
	}
	if status := waited.wait(t, 5*time.Second); status != 130 {
		t.Fatalf("launcher exit status = %d, want 130", status)
	}
	waitFor(t, "the foreground git child to stop", func() bool {
		_, err := os.Stat(stopped)
		return err == nil
	})
	data, err := os.ReadFile(stopped)
	if err != nil {
		t.Fatalf("read foreground child stop marker: %v", err)
	}
	if got := strings.TrimSpace(string(data)); got != "stopped" {
		t.Fatalf("foreground child marker = %q, want stopped", got)
	}
}

// TestDevtoolLauncherStopsCleanupOnCtrlC pins that cleanup-merged-branches is
// cancellation-aware for its foreground git children, so Ctrl+C tears down a
// slow fetch instead of leaving it orphaned.
func TestDevtoolLauncherStopsCleanupOnCtrlC(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	repoDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(repoDir, 0o750); err != nil {
		t.Fatalf("create repo dir: %v", err)
	}
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o750); err != nil {
		t.Fatalf("create bin dir: %v", err)
	}
	realBinary := devtoolBinary(t)
	testutil.WriteExecutable(t, filepath.Join(binDir, "go"), []byte(`#!/bin/sh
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
cp "$FAKE_GO_BINARY_SOURCE" "$out"
`))
	testutil.WriteExecutable(t, filepath.Join(binDir, "git"), []byte(`#!/bin/sh
for argument in "$@"; do
	if [ "$argument" = "fetch" ]; then
		child_pid=
		trap 'if [ -n "$child_pid" ]; then kill "$child_pid" 2>/dev/null; wait "$child_pid" 2>/dev/null; fi; echo stopped > "$CTRLC_STOPPED"; exit 143' INT TERM
		(
			echo started > "$CTRLC_STARTED"
			exec sleep 300
		) &
		child_pid=$!
		wait "$child_pid"
	fi
done
exit 0
`))
	started := filepath.Join(root, "started")
	stopped := filepath.Join(root, "stopped")
	cmd := scriptCommand(t, repoDir, map[string]string{
		"DEVTOOL":               "",
		"DEVTOOL_REPO_ROOT":     "",
		"FAKE_GO_BINARY_SOURCE": realBinary,
		"PATH": binDir + string(
			os.PathListSeparator,
		) + os.Getenv(
			"PATH",
		), //testenv:allow the launcher build invokes go and git from PATH
		"CTRLC_STARTED": started,
		"CTRLC_STOPPED": stopped,
	}, filepath.Join(repositoryRoot(t), "scripts", "devtool.sh"),
		"cleanup-merged-branches", "--yes", "--no-gh")
	waited := startLauncherCommand(t, cmd)
	waitFor(t, "the cleanup git fetch child to start", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	if err := syscall.Kill(
		-cmd.Process.Pid,
		syscall.SIGINT,
	); err != nil { //testenv:allow simulates terminal Ctrl+C to the test's launcher group
		t.Fatalf("send SIGINT to launcher group: %v", err)
	}
	if status := waited.wait(t, 5*time.Second); status != 130 {
		t.Fatalf("launcher exit status = %d, want 130", status)
	}
	waitFor(t, "the cleanup git fetch child to stop", func() bool {
		_, err := os.Stat(stopped)
		return err == nil
	})
	data, err := os.ReadFile(stopped)
	if err != nil {
		t.Fatalf("read cleanup child stop marker: %v", err)
	}
	if got := strings.TrimSpace(string(data)); got != "stopped" {
		t.Fatalf("cleanup child marker = %q, want stopped", got)
	}
}

// TestDevtoolLauncherPreservesStdin pins that both the foreground and the
// background cancellation-aware launch paths preserve standard input, so
// --body-file /dev/stdin keeps working through the launcher.
func TestDevtoolLauncherPreservesStdin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
	}{
		{
			name: "background cancellation-aware command",
			args: []string{"wait-for-review", "42", strings.Repeat("a", 40)},
		},
		{name: "foreground command", args: []string{"changed-files", "local"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			binDir := filepath.Join(root, "bin")
			if err := os.MkdirAll(binDir, 0o750); err != nil {
				t.Fatalf("create bin dir: %v", err)
			}
			testutil.WriteExecutable(t, filepath.Join(binDir, "go"), []byte(`#!/bin/sh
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
cat
BINARY
chmod +x "$out"
`))
			stdinPath := filepath.Join(root, "body.md")
			if err := os.WriteFile(stdinPath, []byte("review body\n"), 0o600); err != nil {
				t.Fatalf("write stdin fixture: %v", err)
			}
			stdinFile, err := os.Open(stdinPath)
			if err != nil {
				t.Fatalf("open stdin fixture: %v", err)
			}
			t.Cleanup(func() { _ = stdinFile.Close() })
			cmd := scriptCommand(t, root, map[string]string{
				"DEVTOOL":           "",
				"DEVTOOL_REPO_ROOT": "",
				"PATH": binDir + string(
					os.PathListSeparator,
				) + os.Getenv(
					"PATH",
				), //testenv:allow the launcher build invokes go from PATH
			}, filepath.Join(repositoryRoot(t), "scripts", "devtool.sh"), tc.args...)
			cmd.Stdin = stdinFile
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			waited := startLauncherCommand(t, cmd)
			if status := waited.wait(t, 5*time.Second); status != 0 {
				t.Fatalf(
					"launcher status = %d, want 0; stderr=%q",
					status,
					stderr.String(),
				)
			}
			if stdout.String() != "review body\n" {
				t.Fatalf("stdout = %q, want the stdin body", stdout.String())
			}
		})
	}
}
