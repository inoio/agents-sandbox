package scripts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// ScriptResult is the captured outcome of a shell script run through RunScript.
type ScriptResult struct {
	Stdout string
	Stderr string
	Status int
}

// RunScript runs `bash <script> <args...>` in dir and returns its captured
// output and exit status. The child environment roots at
// GitIsolationEnvironment(os.Environ()) with extraEnv overlaid, so a script that
// drives git cannot read or prompt through the developer's configuration even
// if the script itself forgets to isolate. It also disables the race runtime's
// exit delay for the child (see withRaceExitSleepDisabled). A failure to start
// bash at all is fatal; a non-zero exit status is returned in ScriptResult, not
// raised.
func RunScript(tb testing.TB, dir string, extraEnv map[string]string, script string, args ...string) ScriptResult {
	tb.Helper() // gomutants:disable STATEMENT_REMOVE reason="t.Helper only adjusts reported stack frames"
	cmd := scriptCommand(tb, dir, extraEnv, script, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	result := ScriptResult{Stdout: stdout.String(), Stderr: stderr.String(), Status: 0}
	// gomutants:disable-next-line BRANCH_IF reason="a start failure must stay fatal"
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		result.Status = exitErr.ExitCode()
		return result
	}
	if err != nil {
		tb.Fatalf("run %s: %v", script, err)
	}
	return result
}

// RunDevtool runs the built devtool entry point in dir with the same isolation
// and captured result as RunScript.
func RunDevtool(tb testing.TB, dir string, extraEnv map[string]string, args ...string) ScriptResult {
	tb.Helper()
	trackDevtoolInputs(tb, repositoryRoot(tb))
	cmd := exec.CommandContext(context.Background(), devtoolBinary(tb), args...)
	cmd.Dir = dir
	cmd.Env = withRaceExitSleepDisabled(
		overlayEnvironment(testutil.GitIsolationEnvironment(os.Environ()), isolatedConfigOverlay(extraEnv)),
	) //testenv:allow devtool runs against the same isolated environment as RunScript
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	result := ScriptResult{Stdout: stdout.String(), Stderr: stderr.String(), Status: 0}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		result.Status = exitErr.ExitCode()
		return result
	}
	if err != nil {
		tb.Fatalf("run devtool %v: %v", args, err)
	}
	return result
}

// scriptCommand builds the `bash <script> <args...>` command RunScript runs, so a
// harness that must hold the process - starting it, signaling it - runs it under
// the same isolation.
func scriptCommand(tb testing.TB, dir string, extraEnv map[string]string, script string, args ...string) *exec.Cmd {
	return scriptCommandContext(context.Background(), tb, dir, extraEnv, script, args...)
}

// scriptCommandContext is scriptCommand bound to ctx, so cancelling ctx kills
// the script. A caller that also needs its children killed sets SysProcAttr and
// Cancel before Start.
func scriptCommandContext(
	ctx context.Context,
	tb testing.TB,
	dir string,
	extraEnv map[string]string,
	script string,
	args ...string,
) *exec.Cmd {
	tb.Helper() // gomutants:disable STATEMENT_REMOVE reason="t.Helper only adjusts reported stack frames"
	// Read the script so cmd/go records it as a test-cache input: the child bash
	// opens it, which the test process cannot see, so without this a changed
	// script would be replayed from a stale cached test result.
	if _, err := os.ReadFile(script); err != nil {
		tb.Fatalf("read script %s: %v", script, err)
	}
	cmd := exec.CommandContext(ctx, "bash", append([]string{script}, args...)...)
	cmd.Dir = dir
	// RunScript roots the child in the caller's environment, then strips every
	// ambient git setting, so reading os.Environ here is the point of the helper.
	cmd.Env = withRaceExitSleepDisabled(
		overlayEnvironment(testutil.GitIsolationEnvironment(os.Environ()), isolatedConfigOverlay(extraEnv)),
	) //testenv:allow the runner strips the ambient git settings from the caller's environment
	return cmd
}

// devtoolInputTracker records the devtool build inputs once per test process.
// Go's testlog records file opens process-wide, so one read per path keys the
// whole package's test cache; re-reading on every RunDevtool call only adds IO.
type devtoolInputTracker struct {
	once sync.Once
	err  error
}

// track reads every devtool input under root at most once. All callers pass
// repositoryRoot, so the process-wide tracker is keyed to that repository.
func (tracker *devtoolInputTracker) track(root string) error {
	tracker.once.Do(func() {
		tracker.err = readDevtoolInputs(root)
	})
	return tracker.err
}

var repositoryDevtoolInputs devtoolInputTracker

// trackDevtoolInputs reads the devtool Go sources and the build inputs Make
// uses so a changed implementation invalidates the cached result of the
// targeted test that ran the tool.
func trackDevtoolInputs(tb testing.TB, root string) {
	tb.Helper()
	if err := repositoryDevtoolInputs.track(root); err != nil {
		tb.Fatalf("track devtool inputs: %v", err)
	}
}

func readDevtoolInputs(root string) error {
	for _, path := range []string{
		filepath.Join(root, "Makefile"),
		filepath.Join(root, "go.mod"),
		filepath.Join(root, "go.sum"),
	} {
		if _, err := os.ReadFile(path); err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
	}
	paths, err := cachedDevtoolGoInputs(root)
	if err != nil {
		return err
	}
	for _, path := range paths {
		if _, err := os.ReadFile(path); err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
	}
	return nil
}

type devtoolGoInputsCacheEntry struct {
	once  sync.Once
	files []string
	err   error
}

var (
	devtoolGoInputsCacheMu sync.Mutex
	devtoolGoInputsCache   = map[string]*devtoolGoInputsCacheEntry{}
)

// cachedDevtoolGoInputs lists the Go files of every repo package cmd/devtool
// depends on, once per root. The input tracker and devtoolGoInputs share this
// cache, so the package list is resolved once per test binary for the
// repository root.
func cachedDevtoolGoInputs(root string) ([]string, error) {
	devtoolGoInputsCacheMu.Lock()
	entry := devtoolGoInputsCache[root]
	if entry == nil {
		entry = &devtoolGoInputsCacheEntry{}
		devtoolGoInputsCache[root] = entry
	}
	devtoolGoInputsCacheMu.Unlock()
	entry.once.Do(func() {
		entry.files, entry.err = listDevtoolGoInputs(root)
	})
	return entry.files, entry.err
}

// devtoolGoInputs lists the Go files of every repo package cmd/devtool depends
// on, so the caller can read them and invalidate the cached test result on any
// transitive dependency change.
func devtoolGoInputs(tb testing.TB, root string) []string {
	tb.Helper()
	files, err := cachedDevtoolGoInputs(root)
	if err != nil {
		tb.Fatalf("list devtool inputs: %v", err)
	}
	return files
}

func listDevtoolGoInputs(root string) ([]string, error) {
	cmd := exec.Command(
		"go", "list", "-deps",
		"-tags", "microsandbox_ffi_path",
		"-f", `{{if .Module}}{{if .Module.Main}}{{.Dir}}{{end}}{{end}}`,
		"./cmd/devtool",
	)
	cmd.Dir = root
	var stderr strings.Builder
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list -deps ./cmd/devtool: %w\n%s", err, stderr.String())
	}
	var directories []string
	for line := range strings.SplitSeq(string(output), "\n") {
		if directory := strings.TrimSpace(line); directory != "" {
			directories = append(directories, directory)
		}
	}
	sort.Strings(directories)
	var files []string
	for _, directory := range directories {
		entries, err := os.ReadDir(directory)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", directory, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				continue
			}
			files = append(files, filepath.Join(directory, entry.Name()))
		}
	}
	sort.Strings(files)
	return files, nil
}

func TestListDevtoolGoInputsParsesStdoutSeparatelyFromStderr(t *testing.T) {
	packageDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(packageDir, "example.go"), []byte("package example\n"), 0o644); err != nil {
		t.Fatalf("write example package: %v", err)
	}
	binDir := t.TempDir()
	fakeGo := filepath.Join(binDir, "go")
	script := "#!/bin/sh\n" +
		"echo 'go: downloading example.com/dep v1.0.0' >&2\n" +
		"printf '%s\\n' \"$FAKE_GO_LIST_OUTPUT\"\n"
	if err := os.WriteFile(fakeGo, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake go: %v", err)
	}
	t.Setenv(
		"PATH",
		binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
	) //testenv:allow the fake go must shadow the developer's go on PATH
	t.Setenv("FAKE_GO_LIST_OUTPUT", packageDir)

	files, err := listDevtoolGoInputs(t.TempDir())
	if err != nil {
		t.Fatalf("listDevtoolGoInputs() error = %v, want success with stderr diagnostics", err)
	}
	want := []string{filepath.Join(packageDir, "example.go")}
	if !slices.Equal(files, want) {
		t.Errorf("listDevtoolGoInputs() = %v, want %v", files, want)
	}
}

func TestReadDevtoolInputsSharesCachedGoInputs(t *testing.T) {
	root := t.TempDir()
	for _, relative := range []string{"Makefile", "go.mod", "go.sum"} {
		if err := os.WriteFile(filepath.Join(root, relative), []byte("x\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", relative, err)
		}
	}
	packageDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(packageDir, "example.go"), []byte("package example\n"), 0o644); err != nil {
		t.Fatalf("write example package: %v", err)
	}
	countFile := filepath.Join(t.TempDir(), "go-invocations")
	binDir := t.TempDir()
	fakeGo := filepath.Join(binDir, "go")
	script := "#!/bin/sh\n" +
		"printf x >> \"$FAKE_GO_COUNT\"\n" +
		"printf '%s\\n' \"$FAKE_GO_LIST_OUTPUT\"\n"
	if err := os.WriteFile(fakeGo, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake go: %v", err)
	}
	t.Setenv(
		"PATH",
		binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
	) //testenv:allow the fake go must shadow the developer's go on PATH
	t.Setenv("FAKE_GO_LIST_OUTPUT", packageDir)
	t.Setenv("FAKE_GO_COUNT", countFile)

	if err := readDevtoolInputs(root); err != nil {
		t.Fatalf("readDevtoolInputs() error = %v", err)
	}
	files := devtoolGoInputs(t, root)
	want := []string{filepath.Join(packageDir, "example.go")}
	if !slices.Equal(files, want) {
		t.Errorf("devtoolGoInputs() = %v, want %v", files, want)
	}
	if got := readText(t, countFile); got != "x" {
		t.Errorf("go list ran %d times, want once", len(got))
	}
}

func TestListDevtoolGoInputsReportsStderrOnFailure(t *testing.T) {
	binDir := t.TempDir()
	fakeGo := filepath.Join(binDir, "go")
	script := "#!/bin/sh\necho 'module lookup failed' >&2\nexit 1\n"
	if err := os.WriteFile(fakeGo, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake go: %v", err)
	}
	t.Setenv(
		"PATH",
		binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
	) //testenv:allow the fake go must shadow the developer's go on PATH

	_, err := listDevtoolGoInputs(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "module lookup failed") {
		t.Fatalf("listDevtoolGoInputs() error = %v, want failure naming stderr", err)
	}
}

// withRaceExitSleepDisabled ensures environ's GORACE disables the race runtime's
// exit delay (`atexit_sleep_ms`, 1000 ms by default). A fake command is a
// re-exec of the race-instrumented test binary, and every clean exit of one
// sleeps that long, so without this the migrated harnesses pay a second per fake
// invocation — minutes across a package under `-race`. Only the exit delay is
// dropped; race detection itself stays on. Other GORACE options are preserved,
// and an explicit atexit_sleep_ms is left alone.
func withRaceExitSleepDisabled(environ []string) []string {
	const (
		gorace      = "GORACE"
		atexitSleep = "atexit_sleep_ms"
	)
	for i, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name != gorace {
			continue
		}
		if strings.Contains(value, atexitSleep) {
			return environ
		}
		environ[i] = entry + " " + atexitSleep + "=0"
		return environ
	}
	return append(environ, gorace+"="+atexitSleep+"=0")
}

// isolatedConfigOverlay keeps GitIsolationEnvironment's core.attributesFile
// neutralization in place when a caller adds its own GIT_CONFIG_COUNT triplets:
// it appends the attributes entry at the caller's count, so the caller's entries
// keep their indices and values, and count is taken from the caller's own
// GIT_CONFIG_COUNT (0 when absent or unparsable).
func isolatedConfigOverlay(overlay map[string]string) map[string]string {
	result := make(map[string]string, len(overlay)+3)
	for name, value := range overlay {
		if name == "GIT_CONFIG_COUNT" {
			continue
		}
		result[name] = value
	}
	count, err := strconv.Atoi(overlay["GIT_CONFIG_COUNT"])
	if err != nil || count < 0 {
		count = 0
	}
	result["GIT_CONFIG_COUNT"] = strconv.Itoa(count + 1)
	result["GIT_CONFIG_KEY_"+strconv.Itoa(count)] = "core.attributesFile"
	result["GIT_CONFIG_VALUE_"+strconv.Itoa(count)] = os.DevNull
	return result
}

// overlayEnvironment returns base with overlay applied: an entry whose key
// appears in overlay is dropped first, so the child sees exactly one entry per
// key rather than base's value shadowed by a duplicate.
func overlayEnvironment(base []string, overlay map[string]string) []string {
	out := make([]string, 0, len(base)+len(overlay))
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if _, overridden := overlay[name]; overridden {
			continue
		}
		out = append(out, entry)
	}
	for name, value := range overlay {
		out = append(out, name+"="+value)
	}
	return out
}
