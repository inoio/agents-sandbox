package scripts

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	scriptBytes, err := os.ReadFile(script)
	if err != nil {
		tb.Fatalf("read script %s: %v", script, err)
	}
	if strings.Contains(string(scriptBytes), "DEVTOOL_BIN") {
		trackDevtoolInputs(tb, script)
	}
	cmd := exec.CommandContext(ctx, "bash", append([]string{script}, args...)...)
	cmd.Dir = dir
	// RunScript roots the child in the caller's environment, then strips every
	// ambient git setting, so reading os.Environ here is the point of the helper.
	cmd.Env = withRaceExitSleepDisabled(
		overlayEnvironment(testutil.GitIsolationEnvironment(os.Environ()), extraEnv),
	) //testenv:allow the runner strips the ambient git settings from the caller's environment
	return cmd
}

// trackDevtoolInputs reads the devtool Go sources so a changed implementation
// invalidates the cached result of the targeted test that ran the shim.
func trackDevtoolInputs(tb testing.TB, script string) {
	tb.Helper()
	root := script
	for {
		root = filepath.Dir(root)
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		}
		if filepath.Dir(root) == root {
			tb.Fatalf("no go.mod found above %s", script)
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
			_, err := os.ReadFile(path)
			return err
		})
		if err != nil {
			tb.Fatalf("track devtool inputs: %v", err)
		}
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
