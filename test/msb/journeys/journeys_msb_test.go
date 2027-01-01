//go:build msb

package journeys

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The make target's JOURNEY and HARNESS selection, which also narrows the
// prebuild to the images the selected cells drive.
const (
	journeySelectionEnv         = "AGENTS_SANDBOX_JOURNEYS_JOURNEY"
	harnessSelectionEnv         = "AGENTS_SANDBOX_JOURNEYS_HARNESS"
	shardSelectionEnv           = "AGENTS_SANDBOX_JOURNEYS_SHARD"
	journeyRuntimeWarmupTimeout = 10 * time.Minute
)

// TestHarnessJourneys drives each journey in the table against real
// microsandbox VMs: independent cells run in parallel, at most as many at once
// as driver.HarnessConcurrency allows (the startup smoke's limit) and only
// while the host's memory fits each one (driver.SlotPool). Cells that share a
// project (and so a VM home volume) keep their table order, and cells using
// fixed host callback ports (SerialHarnesses and any login/OAuth callback)
// never overlap. It requires /dev/kvm, a docker daemon,
// and network; the `msb` build tag keeps it out of the default test run, and
// driver.Preflight skips (never fails) on a host that cannot run it.
//
// The suite builds the launcher and prebuilds the runner images of the
// selected cells once, so a journey's budget only has to absorb its VM start. A step's error aborts its journey and names the failing step, so a
// scenario reads top-to-bottom and a failure points at one line.
//
// Each journey runs once per harness it lists, as TestHarnessJourneys/<journey>/
// <harness>. A journey uses the harness's shared project
// (driver.ProjectDir(root, harness)) unless it starts with a project-selection
// step. Journeys that stay on the shared project share one VM and home volume;
// the sweep runs at suite start and teardown. Per-journey state a step asserts must
// therefore live in that journey's isolated HOME (a fresh t.TempDir per run, via
// driver.IsolatedEnv), never in the shared volume or project dir.
func TestHarnessJourneys(t *testing.T) {
	suiteStarted := time.Now()
	driver.Preflight(t)
	journeys, selection, selected := journeySelection(t)
	if !selected {
		// The harness or journey selector belongs to another shard; this
		// matrix entry has nothing to run and must not pay for a suite root.
		t.Skipf("SHARD=%q selects no journey cell", os.Getenv(shardSelectionEnv))
		return
	}
	root, binary := driver.Prepare(t)
	rootReused := driver.SmokeRootReused()
	driver.PreflightDocker(t, root)
	warmupSucceeded := warmupSandboxRuntime(root, binary, journeyRuntimeWarmupTimeout, t.Logf)
	// Sweep reused-root leftovers before project setup. The bounded check only
	// runs now if the runtime warmup succeeded; otherwise prebuild may provision it.
	sandboxesSwept := driver.SweepSandboxes(t, root, binary, "journeys")
	// Register cleanup after the docker preflight so a skip touches nothing, but
	// before the prebuild so a prebuild failure cannot leak the root. Cleanups
	// run LIFO, so the volume sweep is registered first and runs after the
	// sandbox sweep that unpins its mounts.
	if rootReused {
		t.Cleanup(func() { driver.SweepVolumes(t, root, binary, "cleanup") })
	}
	t.Cleanup(func() { driver.SweepSandboxes(t, root, binary, "cleanup") })
	if warmupSucceeded {
		verifyNoSandboxes(t, root, binary, "after suite-start sweep")
	}
	if rootReused {
		// A journey cell keeps its state in the cell's t.TempDir, so the
		// volumes an earlier run left are unreferenced here, while the startup
		// suite's volumes are named by runs/<agent>/state and stay. A reset
		// already removed the whole msb home, volumes included.
		if !driver.EnforceDiskBudget(t, root, sandboxesSwept) {
			driver.SweepVolumes(t, root, binary, "journeys")
		}
	}
	if !rootReused {
		t.Cleanup(func() { driver.CleanupRunnerImagesFor(t, root, selection) })
	}
	driver.PrebuildImagesFor(t, root, selection)
	driver.SweepSandboxes(t, root, binary, "journeys after prebuild")
	verifyNoSandboxes(t, root, binary, "after project image prebuild")

	concurrency := driver.HarnessConcurrency()
	slots := driver.NewSlotPool(concurrency, t.Logf)
	t.Logf("running up to %d harness cells at once", concurrency)
	var logFirstCell sync.Once
	runScheduledCells(scheduleJourneyCells(journeys), concurrency, func(cell journeyCell) {
		logFirstCell.Do(func() {
			t.Logf("first journey cell started %s after suite start", time.Since(suiteStarted).Round(time.Millisecond))
		})
		t.Run(cell.journey.Name+"/"+cell.harness, func(t *testing.T) {
			runHarnessCell(slots, t, time.Now, func() {
				runJourney(
					t,
					journeyContext(t, root, binary, rootReused, cell.journey, cell.harness),
					cell.journey,
					time.Now,
				)
			})
		})
	})
}

func warmupSandboxRuntime(root, binary string, timeout time.Duration, logf func(string, ...any)) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "sandbox", "list", "-q")
	//testenv:allow runtime warmup uses the same isolated suite home as prebuild
	command.Env = driver.IsolatedEnv(root, root, os.Environ())
	output, err := command.CombinedOutput()
	if err != nil {
		logf("runtime warmup failed; prebuild will provision it: %v\n%s", err, output)
		return false
	}
	return true
}

// verifyNoSandboxes asserts the sweep's contract that no project or task sandbox
// remains. It lists with --include-tasks, because the default listing hides the
// task sandboxes and would let a leftover one pass the assertion.
func verifyNoSandboxes(t *testing.T, root, binary, phase string) {
	t.Helper()
	list, cancelList := driver.BoundedLauncher(root, binary, "sandbox", "list", "-q", "--include-tasks")
	var stderr bytes.Buffer
	list.Stderr = &stderr
	output, err := list.Output()
	cancelList()
	if err != nil {
		t.Fatalf("%s: `sandbox list -q --include-tasks` failed: %v\n%s%s", phase, err, output, stderr.Bytes())
	}
	if remaining := strings.TrimSpace(string(output)); remaining != "" {
		t.Fatalf("%s: sandboxes remain:\n%s", phase, remaining)
	}
}

func TestWarmupSandboxRuntimeReportsSuccessAndFallback(t *testing.T) {
	if journeyRuntimeWarmupTimeout <= 30*time.Second {
		t.Fatalf("runtime warmup timeout = %s, want a long budget above the bounded probe", journeyRuntimeWarmupTimeout)
	}
	for _, test := range []struct {
		name        string
		script      string
		timeout     time.Duration
		wantSuccess bool
		wantLog     string
	}{
		{
			name:        "success",
			script:      "#!/bin/sh\n[ \"$1 $2 $3\" = 'sandbox list -q' ] || exit 91\nexit 0\n",
			timeout:     time.Second,
			wantSuccess: true,
		},
		{
			name:    "launcher failure falls back to prebuild",
			script:  "#!/bin/sh\nprintf 'runtime unavailable\\n' >&2\nexit 7\n",
			timeout: time.Second,
			wantLog: "prebuild will provision it",
		},
		{
			name:    "runtime timeout falls back to prebuild",
			script:  "#!/bin/sh\nwhile :; do :; done\n",
			timeout: 50 * time.Millisecond,
			wantLog: "prebuild will provision it",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			binary := filepath.Join(root, "launcher")
			if err := os.WriteFile(binary, []byte(test.script), 0o700); err != nil {
				t.Fatal(err)
			}
			var logs []string
			logf := func(format string, arguments ...any) {
				logs = append(logs, fmt.Sprintf(format, arguments...))
			}
			gotSuccess := warmupSandboxRuntime(root, binary, test.timeout, logf)
			if gotSuccess != test.wantSuccess {
				t.Errorf("warmup success = %v, want %v", gotSuccess, test.wantSuccess)
			}
			if test.wantLog != "" && !strings.Contains(strings.Join(logs, "\n"), test.wantLog) {
				t.Errorf("warmup logs = %v, want %q", logs, test.wantLog)
			}
		})
	}
}

// journeyContext builds the context one (journey, harness) run starts from: the
// journey's spec for the harness (journeySpec), its journey adapter, and a
// fresh HOME.
func journeyContext(t *testing.T, root, binary string, rootReused bool, journey Journey, harness string) *Context {
	t.Helper()
	spec, ok := driver.Specs[harness]
	if !ok {
		t.Fatalf("journey %q names harness %q with no smoke spec", journey.Name, harness)
	}
	adapter, ok := Harnesses[harness]
	if !ok {
		t.Fatalf("journey %q names harness %q with no journey adapter", journey.Name, harness)
	}
	return &Context{
		TB:                t,
		Root:              root,
		RootReused:        rootReused,
		Binary:            binary,
		Spec:              journeySpec(spec, journey, adapter),
		Agent:             harness,
		ProjectDockerfile: journey.ProjectDockerfile,
		Harness:           adapter,
		Home:              t.TempDir(),
		cleanupRegistrar:  t.Cleanup,
	}
}

// journeySelection returns the shard-filtered journeys and the images the make
// target's JOURNEY/HARNESS/SHARD selection drives. A selection that names no
// cell fails, so a typo cannot pass as an empty green run; a valid selection
// that belongs to another shard reports false so that shard skips cleanly.
func journeySelection(t *testing.T) ([]Journey, []driver.ProjectAgent, bool) {
	t.Helper()
	//testenv:allow the make target passes the JOURNEY/HARNESS/SHARD selection through the environment
	journey := os.Getenv(journeySelectionEnv)
	harness := os.Getenv(harnessSelectionEnv)
	shard := os.Getenv(shardSelectionEnv)
	if len(selectedProjectAgents(Journeys, journey, harness)) == 0 && (journey != "" || harness != "") {
		t.Fatalf("JOURNEY=%q HARNESS=%q selects no journey cell", journey, harness)
	}
	journeys, ok := journeysForHarnessGroup(Journeys, shard)
	if !ok {
		t.Fatalf("SHARD=%q names no harness group", shard)
	}
	selection := selectedProjectAgents(journeys, journey, harness)
	return journeys, selection, len(selection) > 0
}
