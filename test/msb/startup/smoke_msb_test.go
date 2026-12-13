//go:build msb

package startup

import (
	"os"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// TestHarnessSmoke starts every registered harness the way a user does
// (`agents-sandbox run --agent <name>`) inside a real microsandbox VM and
// asserts it reaches its full-screen TUI, exits 0 on its quit key, and never
// reports a daemon timeout. A sibling subtest runs the docker-storage smoke
// (runDockerStorageDriverSmoke) in the same suite. It requires KVM, a docker
// daemon, and network; the `msb` build tag keeps it out of the default test run.
//
// The checks run in order so an environment that cannot run the suite skips
// before paying for it: the platform/`/dev/kvm` preflight first (no build), then
// the shared root and binary, then the isolated-env docker preflight, then the
// image prebuild (the first docker-dependent step), then the harnesses.
//
// The per-harness subtests run in parallel, bounded by driver.HarnessConcurrency
// (the host's free memory and CPUs) and admitted by a memory-gated pool
// (driver.SlotPool) that re-checks the host's memory at every grant; each gets
// its own prepared HOME
// tree (driver.HomeBase) while sharing the root's microsandbox home, so the image
// cache stays common.
//
//nolint:tparallel // top-level tests share the suite root and docker/VM state and must not overlap
func TestHarnessSmoke(t *testing.T) {
	driver.Preflight(t)
	root, binary := driver.Prepare(t)
	driver.PreflightDocker(t, root)
	// Clear a reused root's leftovers before anything starts: a previous run
	// that was killed, or whose teardown could not list, leaves a
	// stopped-but-persisted sandbox that the next run's EnsureProjectVM would
	// restart, paying the whole start cost again and skewing the timing.
	sandboxesSwept := driver.SweepSandboxes(t, root, binary, "startup")
	// Register cleanup after the docker preflight so a skip touches nothing, but
	// before the prebuild so a prebuild failure cannot leak the root. t.Cleanup,
	// not defer: it must run after the parallel subtests, which resume only once
	// this function returns. Cleanups run LIFO, so the volume sweep is
	// registered first and runs after the sandbox sweep that unpins its mounts.
	if driver.SmokeRootReused() {
		t.Cleanup(func() { driver.SweepVolumes(t, root, binary, "cleanup") })
	}
	t.Cleanup(func() { driver.SweepSandboxes(t, root, binary, "cleanup") })
	if driver.SmokeRootReused() {
		if !driver.EnforceDiskBudget(t, root, sandboxesSwept) {
			driver.SweepVolumes(t, root, binary, "startup")
		}
	}
	if !driver.SmokeRootReused() {
		t.Cleanup(func() { driver.CleanupRunnerImages(t, root) })
	}
	driver.PrebuildImages(t, root)

	driver.SpaceLaunches(driver.LaunchSpacing)
	slots := driver.NewSlotPool(driver.HarnessConcurrency(), t.Logf)
	t.Logf("running up to %d smoke subtests in parallel", driver.HarnessConcurrency())
	for _, name := range agent.Names() {
		spec, ok := driver.Specs[name]
		if !ok {
			t.Fatalf("harness %q has no smoke-test spec", name)
		}
		network := spec.NetworkOrDefault()
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			acquireHarnessSlot(t, slots)
			homeBase := driver.HomeBase(root, name)
			if err := driver.PrepareHome(homeBase); err != nil {
				t.Fatalf("prepare %s home: %v", name, err)
			}
			profile, _ := agent.Lookup(name)
			if err := spec.Seeds.Apply(homeBase, profile.ConfigDirName()); err != nil {
				t.Fatalf("seed %s home: %v", name, err)
			}
			ses := driver.MustLaunch(
				t,
				driver.ProjectDir(root, name),
				driver.IsolatedEnv(root, homeBase, os.Environ()),
				append(
					[]string{binary},
					driver.WithVMCPUs(driver.HarnessRunArgs(name, network), driver.SmokeVMCPUs())...)...,
			)
			if err := driver.WaitReady(ses, spec); err != nil {
				t.Fatalf(
					"harness %s did not reach its TUI: %v\n--- output ---\n%s",
					name,
					err,
					driver.StripANSI(ses.Output()),
				)
			}
			code, err := driver.Quit(ses, spec)
			if err != nil {
				t.Fatalf("harness %s did not exit: %v\n--- output ---\n%s",
					name, err, driver.StripANSI(ses.Output()))
			}
			if code != 0 {
				t.Fatalf("harness %s exited %d, want 0\n--- output ---\n%s", name, code, driver.StripANSI(ses.Output()))
			}
			if driver.SawDaemonTimeout(ses.Output()) {
				t.Fatalf("harness %s reported a daemon timeout:\n%s", name, driver.StripANSI(ses.Output()))
			}
		})
	}

	// The docker-storage smoke is not a harness (the table's key set must equal
	// agent.Names()), so it runs as a sibling subtest: it shares the suite root,
	// home, prebuild, and cleanup, and overlaps the harnesses through the same
	// slot pool.
	t.Run("docker-storage-driver", func(t *testing.T) {
		t.Parallel()
		acquireHarnessSlot(t, slots)
		runDockerStorageDriverSmoke(t, root, binary)
	})
}

// acquireHarnessSlot takes a slot from the suite's pool for the calling subtest's
// whole life, ending the subtest when the host's memory cannot hold its VM. The
// pool's release is registered with t.Cleanup, not deferred, so it runs after
// the subtest's own cleanups (a leaked VM is swept first) and always frees.
func acquireHarnessSlot(t *testing.T, slots *driver.SlotPool) {
	t.Helper()
	release, err := slots.Acquire()
	if err != nil {
		t.Fatalf("acquire a harness slot: %v", err)
	}
	t.Cleanup(release)
}
