package scripts

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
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
	for _, directory := range []string{
		filepath.Join(root, "cmd", "devtool"),
		filepath.Join(root, "internal", "devtool"),
	} {
		err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				return nil
			}
			if _, err := os.ReadFile(path); err != nil {
				return fmt.Errorf("read %s: %w", path, err)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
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
