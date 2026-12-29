package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestExecuteVersion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}

	if err := execute([]string{"version"}, ui); err != nil {
		t.Fatalf("execute version: %v", err)
	}
	if len(ui.OutCalls) == 0 {
		t.Fatal("expected version output")
	}
	if !strings.Contains(ui.OutCalls[0], "dev") {
		t.Errorf("expected dev version in output, got %q", ui.OutCalls[0])
	}
}

func TestExecuteTree(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}

	if err := execute([]string{"tree"}, ui); err != nil {
		t.Fatalf("execute tree: %v", err)
	}
	if len(ui.InfoCalls) == 0 {
		t.Fatal("expected tree output")
	}
	if ui.InfoCalls[0] != "agents-sandbox" {
		t.Errorf("expected root name as first tree line, got %q", ui.InfoCalls[0])
	}
}

// TestExecuteRootPreRunResolverError exercises the PersistentPreRunE error
// branch in buildRootCmd: an invalid resolver value (cpus > 255) makes
// launcherconfig.NewResolver fail, so execute must surface that error.
func TestExecuteRootPreRunResolverError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_CPUS", "999")
	ui := &termiotest.Mock{}

	if err := execute([]string{"version"}, ui); err == nil {
		t.Fatal("expected an error from an invalid resolver config")
	}
}

// TestExecuteFailsOnRemovedLegacyEnvVars pins that the removed
// OPENCODE_SANDBOX_ prefix and AGENTS_SANDBOX_DIND variable now fail the run
// with a migration error naming the replacement, and emit no deprecation
// warning.
func TestExecuteFailsOnRemovedLegacyEnvVars(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("OPENCODE_SANDBOX_CPUS", "4")
	t.Setenv("AGENTS_SANDBOX_DIND", "true")
	ui := &termiotest.Mock{}

	err := execute([]string{"version"}, ui)
	if err == nil {
		t.Fatal("expected a migration error for removed legacy env vars")
	}
	for _, want := range []string{
		"OPENCODE_SANDBOX_CPUS", "AGENTS_SANDBOX_CPUS",
		"AGENTS_SANDBOX_DIND", "AGENTS_SANDBOX_DOCKER",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	found := slices.ContainsFunc(ui.WarnCalls, func(w string) bool {
		return strings.Contains(w, "OPENCODE_SANDBOX_") || strings.Contains(w, "AGENTS_SANDBOX_DIND")
	})
	if found {
		t.Errorf("removed legacy env vars must not warn, got %v", ui.WarnCalls)
	}
}

// TestExecuteResolvesDockerComposeEnv pins that AGENTS_SANDBOX_DOCKER_COMPOSE
// resolves at the CLI boundary and its Compose-implies-Docker implication
// reaches the rendered Dockerfile.
func TestExecuteResolvesDockerComposeEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_DOCKER_COMPOSE", "true")
	ui := &termiotest.Mock{}

	if err := execute([]string{"build", "dockerfile"}, ui); err != nil {
		t.Fatalf("execute build dockerfile with AGENTS_SANDBOX_DOCKER_COMPOSE: %v", err)
	}
	if out := ui.StdOutBuffer.String(); !strings.Contains(out, "agents-sandbox-docker") {
		t.Errorf("build dockerfile with docker-compose env must include the docker stage; got:\n%s", out)
	}
}

// TestExecuteSilencesUsageAndErrors pins that execute suppresses cobra's own
// usage and error printing so main() is the sole reporter.
func TestExecuteSilencesUsageAndErrors(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}

	if err := execute([]string{"config", "agent", "bogus"}, ui); err == nil {
		t.Fatal("expected an unknown-agent error")
	}
	if got := ui.StdOutBuffer.String(); strings.Contains(got, "Usage:") {
		t.Errorf("cobra usage should be silenced, got %q", got)
	}
	if got := ui.StdErrBuffer.String(); strings.Contains(got, "unknown agent") {
		t.Errorf("cobra error printing should be silenced, got %q", got)
	}
}

// TestBuildRootCmdRoutesErrorToUIStderr pins that buildRootCmd wires cmd's error
// stream to the UI (execute no longer re-sets it).
func TestBuildRootCmdRoutesErrorToUIStderr(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	root := buildRootCmd(ui)
	root.SetArgs([]string{"config", "agent", "bogus"})

	if err := root.Execute(); err == nil {
		t.Fatal("expected an unknown-agent error")
	}
	if got := ui.StdErrBuffer.String(); !strings.Contains(got, "unknown agent") {
		t.Errorf("error output = %q, want it routed to the UI stderr", got)
	}
}

// TestExecutePreviewHomeErrorPropagates pins that a previewing command surfaces
// the preview-home redirection error instead of swallowing it.
func TestExecutePreviewHomeErrorPropagates(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	orig := applyPreviewHome
	applyPreviewHome = func() error { return errors.New("preview home failed") }
	t.Cleanup(func() { applyPreviewHome = orig })

	ui := &termiotest.Mock{}
	err := execute([]string{"run", "--dry-run"}, ui)
	if err == nil || !strings.Contains(err.Error(), "preview home failed") {
		t.Fatalf("execute run --dry-run: error = %v, want the preview-home failure", err)
	}
}

func TestAutoPruneOutToVerboseRedirect(t *testing.T) {
	ui := &termiotest.Mock{}
	redirect := &autoPruneOutToVerboseRedirect{Reporter: ui}

	redirect.Out("plain message")
	redirect.Outf("formatted %d", 42)

	want := []string{"plain message", "formatted 42"}
	if len(ui.VerboseCalls) != len(want) {
		t.Fatalf("VerboseCalls = %v; want %v", ui.VerboseCalls, want)
	}
	for i := range want {
		if ui.VerboseCalls[i] != want[i] {
			t.Errorf("VerboseCalls[%d] = %q; want %q", i, ui.VerboseCalls[i], want[i])
		}
	}
}

// TestRunShellInvokeStartupAutoPrune pins that run and shell both reach the
// startup prune, pass their dry-run state through and retain the current
// invocation's runner-image keys, so a real run or shell reclaims stale
// sandboxes without reclaiming the image it is about to use, while a preview
// only reports what it would do.
func TestRunShellInvokeStartupAutoPrune(t *testing.T) {
	for _, command := range []string{cmdRun, cmdShell} {
		t.Run(command, func(t *testing.T) {
			initTestProjectDir(t)

			var called, gotDryRun bool
			var gotRetainKeys []state.Key
			original := autoPrune
			autoPrune = func(_ context.Context, _ docker.Client, _ time.Duration, dryRun bool, _ termio.Reporter, retainKeys ...state.Key) {
				called = true
				gotDryRun = dryRun
				gotRetainKeys = retainKeys
			}
			t.Cleanup(func() { autoPrune = original })

			mock := &msbtest.MockMsbClient{}
			root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{}, command, "--dry-run")
			if err := root.Execute(); err != nil {
				t.Fatalf("%s --dry-run: %v", command, err)
			}
			if !called {
				t.Fatalf("%s --dry-run did not invoke the startup auto-prune", command)
			}
			if !gotDryRun {
				t.Error("autoPrune dryRun = false, want true for --dry-run")
			}
			wantRetainKeys := currentRunImageKeys(defaultAgentName)
			if len(wantRetainKeys) == 0 || cmp.Diff(wantRetainKeys, gotRetainKeys) != "" {
				t.Errorf(
					"autoPrune retainKeys = %v, want the current invocation's keys %v (-want +got):\n%s",
					gotRetainKeys,
					wantRetainKeys,
					cmp.Diff(wantRetainKeys, gotRetainKeys),
				)
			}
		})
	}
}

// TestRunInvokesLearnArtefactPrune pins that the startup stages sweep abandoned
// learn artefacts (a session whose process died) behind the prune seam.
func TestRunInvokesLearnArtefactPrune(t *testing.T) {
	initTestProjectDir(t)

	var calls int
	original := pruneLearnArtefacts
	pruneLearnArtefacts = func(time.Time) (int, error) {
		calls++
		return 0, nil
	}
	t.Cleanup(func() { pruneLearnArtefacts = original })

	mock := &msbtest.MockMsbClient{}
	root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{}, cmdRun, "--dry-run-vm")
	if err := root.Execute(); err != nil {
		t.Fatalf("run --dry-run-vm: %v", err)
	}
	if calls != 1 {
		t.Errorf("pruneLearnArtefacts calls = %d, want 1", calls)
	}
}

// TestRunLearnArtefactPruneReportsVerbose pins the startup sweep's reporting: a
// sweep error and a non-zero removal count each emit one verbose line, and a
// zero-removal sweep stays silent.
func TestRunLearnArtefactPruneReportsVerbose(t *testing.T) {
	initTestProjectDir(t)

	cases := []struct {
		name     string
		removed  int
		err      error
		wantLine string
	}{
		{name: "removed", removed: 2, wantLine: "pruned 2 abandoned learn artefact(s)"},
		{name: "error", err: errors.New("boom"), wantLine: "learn artefact prune: boom"},
		{name: "none"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			original := pruneLearnArtefacts
			pruneLearnArtefacts = func(time.Time) (int, error) { return tc.removed, tc.err }
			t.Cleanup(func() { pruneLearnArtefacts = original })

			root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--dry-run-vm")
			if err := root.Execute(); err != nil {
				t.Fatalf("run --dry-run-vm: %v", err)
			}

			if tc.wantLine == "" {
				for _, line := range ui.VerboseCalls {
					if strings.Contains(line, "learn artefact") {
						t.Errorf("VerboseCalls = %v, want no prune line for a zero-removal sweep", ui.VerboseCalls)
					}
				}
				return
			}
			found := false
			for _, line := range ui.VerboseCalls {
				if strings.Contains(line, tc.wantLine) {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("VerboseCalls = %v, want %q", ui.VerboseCalls, tc.wantLine)
			}
		})
	}
}

// TestMainProcess exercises the real main() entrypoint in a subprocess so that
// os.Exit is not invoked in the test process itself. It covers both the
// successful version path, generic error path, and sandbox exit-code propagation.
func TestMainProcess(t *testing.T) {
	t.Run("version exits zero with output", func(t *testing.T) {
		out, exitCode, helperTempDir := runMainHelper(t, []string{"version"})
		if exitCode != 0 {
			t.Fatalf("exit code = %d, want 0; output: %s", exitCode, out)
		}
		if !strings.Contains(out, "agents-sandbox") {
			t.Errorf("expected version output, got %q", out)
		}
		assertHelperTempDirIsParentOwned(t, helperTempDir)
	})

	t.Run("error exits non-zero", func(t *testing.T) {
		out, exitCode, helperTempDir := runMainHelper(t, []string{"run", "--agent", "bogus"})
		if exitCode != 1 {
			t.Fatalf("exit code = %d, want 1; output: %s", exitCode, out)
		}
		if !strings.Contains(out, "Error") {
			t.Errorf("expected main to report the error, got %q", out)
		}
		assertHelperTempDirIsParentOwned(t, helperTempDir)
	})

	t.Run("sandbox exit error propagates code", func(t *testing.T) {
		out, exitCode, helperTempDir := runTestHelperProcess(t, "TestMainHelperProcessExitError",
			"GO_WANT_MAIN_HELPER=1",
		)
		if exitCode != 5 {
			t.Errorf("exit code = %d, want 5; output: %s", exitCode, out)
		}
		assertHelperTempDirIsParentOwned(t, helperTempDir)
	})
}

// runMainHelper re-executes the test binary with GO_WANT_MAIN_HELPER=1 so the
// helper test bodies below run main() in a clean process.
func runMainHelper(t *testing.T, args []string) (string, int, string) {
	t.Helper()
	return runTestHelperProcess(t, "TestMainHelperProcess",
		"GO_WANT_MAIN_HELPER=1",
		"GO_MAIN_ARGS="+strings.Join(args, ","),
	)
}

func runTestHelperProcess(t *testing.T, testName string, environmentOverrides ...string) (string, int, string) {
	t.Helper()
	helperTempDir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run="+testName)
	//testenv:allow the helper inherits the parent environment and gets a parent-owned TMPDIR
	childEnvironment := os.Environ()
	childEnvironment = append(childEnvironment, "TMPDIR="+helperTempDir)
	childEnvironment = append(childEnvironment, environmentOverrides...)
	cmd.Env = childEnvironment
	out, err := cmd.CombinedOutput()
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return string(out), exitErr.ExitCode(), helperTempDir
		}
		t.Fatalf("running helper: %v", err)
	}
	return string(out), 0, helperTempDir
}

func assertHelperTempDirIsParentOwned(t *testing.T, helperTempDir string) {
	t.Helper()
	entries, err := os.ReadDir(helperTempDir)
	if err != nil {
		t.Fatalf("read helper temp dir %s: %v", helperTempDir, err)
	}
	if !slices.ContainsFunc(entries, os.DirEntry.IsDir) {
		t.Fatalf("helper process did not create a temp directory under parent-owned %s", helperTempDir)
	}
}

func TestMainHelperProcess(t *testing.T) {
	//testenv:allow reads the helper-process guard the child sets
	if os.Getenv("GO_WANT_MAIN_HELPER") != "1" {
		t.Skip("helper process only")
	}
	//testenv:allow reads the helper-process guard the child sets
	args := strings.Split(os.Getenv("GO_MAIN_ARGS"), ",")
	configpathstest.WithMockConfigPaths(t)
	os.Args = append([]string{"agents-sandbox"}, args...)
	main()
	os.Exit(0)
}

// TestMainHelperProcessExitError runs main() against a mock sandbox that exits
// with code 5, so main's sandbox.ExitError branch (os.Exit with the exit code)
// is exercised in a subprocess.
func TestMainHelperProcessExitError(t *testing.T) {
	//testenv:allow reads the helper-process guard the child sets
	if os.Getenv("GO_WANT_MAIN_HELPER") != "1" {
		t.Skip("helper process only")
	}
	initTestProjectDir(t)
	mock := &msbtest.MockMsbClient{}
	setupRunMocks(t, mock, &msbtest.MockSandbox{AttachCode: 5}, "run")
	os.Args = []string{"agents-sandbox", "run"}
	main()
	os.Exit(0)
}
