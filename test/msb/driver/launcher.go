package driver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

const (
	// TuiReadyTimeout bounds how long a harness may take to reach its
	// full-screen TUI. The image prebuild pays the one-off microsandbox
	// runtime install, so this only has to absorb the VM start; the budget
	// stays generous for a cold host.
	TuiReadyTimeout = 180 * time.Second
	// prepareTimeout bounds the one-off launcher build and the per-harness
	// runner-image prebuild every subtest shares.
	prepareTimeout = 30 * time.Minute
	// prebuildConcurrency bounds how many harness images the suite builds and
	// loads at once. Each prebuild is dominated by the microsandbox image
	// transfer, which contends on disk, so the cap is intentionally small.
	prebuildConcurrency = 2
	// probeTimeout bounds a preflight or cleanup subprocess so a wedged docker
	// socket cannot hang the suite.
	probeTimeout = 30 * time.Second

	// kvmDevice is the Linux virtualization device microsandbox needs.
	kvmDevice = "/dev/kvm"
	// launcherPackage is the command the suite compiles and drives.
	launcherPackage = "github.com/inoio/agents-sandbox/cmd/agents-sandbox"
)

// prebuildImageTimeout bounds one runner image's build and load. The deadline is
// per image: a cold prebuild builds thirteen images, and a single slow image used
// to consume the whole shared budget and kill every later one.
var prebuildImageTimeout = 30 * time.Minute

// The suite creates one shared root, builds the launcher into it once, and
// prebuilds every harness image once. Each phase is guarded by its own
// sync.Once; the stored error is reported by every caller so a failed phase
// fails each harness instead of being silently retried.
var (
	prepareOnce     sync.Once
	prebuildOnce    sync.Once
	smokeRoot       string
	smokeRootReused bool
	// smokeRootLockRelease releases the exclusive lock a reused root is held
	// under; nil for a fresh root. Prepare registers its release so it runs after
	// the sandbox sweep that shares the root.
	smokeRootLockRelease func()
	smokeBinary          string
	errSmokePrepare      error
	errPrebuild          error
)

// Preflight skips the suite when the host cannot run it at all: an unsupported
// platform or Linux without KVM. It never fails, needs no root, and runs before
// anything is built, so a host that cannot run the suite pays nothing.
func Preflight(tb TB) {
	tb.Helper()

	switch runtime.GOOS {
	case "linux":
		if _, err := os.Stat(kvmDevice); err != nil {
			tb.Skipf("harness smoke tests need %s: %v", kvmDevice, err)
		}
	case "darwin":
		// Apple Silicon virtualization needs no host device.
	default:
		tb.Skipf("harness smoke tests need linux or darwin, not %s", runtime.GOOS)
	}
}

// PreflightDocker skips the suite when no docker daemon is reachable. The probe
// runs under the same isolated environment the child gets, so it can never
// certify a daemon the child cannot reach — a docker context the child does not
// inherit, or a HOME the child does not share, would otherwise pass here and
// fail every harness. It never fails.
func PreflightDocker(tb TB, root string) {
	tb.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()

	//testenv:allow the docker preflight probes the real daemon the child will use
	info := exec.CommandContext(ctx, "docker", "info")
	//testenv:allow the docker preflight must see the daemon the child will use
	info.Env = IsolatedEnv(root, root, os.Environ())
	if out, err := info.CombinedOutput(); err != nil {
		tb.Skipf("harness smoke tests need a reachable docker daemon: %v\n%s", err, out)
	}
}

// Prepare creates the shared root and compiles the launcher into it once for the
// whole suite, and returns both. A freshly created root is registered for
// removal as soon as it exists, so a skip (the docker preflight) or a failed
// build cannot leave the root and its compiled binary behind; a reused root
// (SmokeRootReuseEnv) is kept. Destroying the sandboxes inside the root stays
// separate: that needs the binary and a reachable docker daemon, so it runs only
// after the docker preflight.
func Prepare(tb TB) (root, binary string) {
	tb.Helper()

	prepareOnce.Do(CreateRootAndBuildBinary)
	// Release the reuse lock last: cleanups run LIFO, and the sandbox sweep
	// registered after Prepare must run while the lock is still held.
	if smokeRootLockRelease != nil {
		releaseLock := smokeRootLockRelease
		tb.Cleanup(func() { releaseLock() })
	}
	if smokeRoot != "" && !smokeRootReused {
		created := smokeRoot
		tb.Cleanup(func() { removeTempRoot(tb, created) })
	}
	if errSmokePrepare != nil {
		tb.Fatalf("prepare harness smoke suite: %v", errSmokePrepare)
	}
	return smokeRoot, smokeBinary
}

// SmokeRootReused reports whether Prepare reused an existing suite root
// (SmokeRootReuseEnv) rather than creating a fresh one. A reused root keeps its
// microsandbox image cache, so the suite skips removing the runner images it
// shares with it.
func SmokeRootReused() bool {
	return smokeRootReused
}

// removeTempRoot deletes the suite's shared temp root. It runs in cleanup, so a
// failure is logged, never fatal.
func removeTempRoot(tb TB, root string) {
	tb.Helper()

	if err := os.RemoveAll(root); err != nil {
		tb.Logf("cleanup: remove temp root %s: %v", root, err)
	}
}

// CreateRootAndBuildBinary resolves the suite root and compiles the launcher
// into it.
func CreateRootAndBuildBinary() {
	root, reused, release, err := ResolveSuiteRoot()
	if err != nil {
		errSmokePrepare = err
		return
	}
	smokeRoot = root
	smokeRootReused = reused
	smokeRootLockRelease = release
	smokeBinary = filepath.Join(root, "agents-sandbox")
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o750); err != nil {
		errSmokePrepare = fmt.Errorf("create temp dir: %w", err)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), prepareTimeout)
	defer cancel()

	build := exec.CommandContext(ctx, "go", "build", "-o", smokeBinary, launcherPackage)
	if out, err := build.CombinedOutput(); err != nil {
		errSmokePrepare = fmt.Errorf("build launcher: %w\n%s", err, out)
	}
}

// PrebuildImages builds every image in SuiteProjectAgents once, so each
// subtest's budget only has to absorb its VM start rather than a cold image
// build. It is the first docker-dependent step, so it runs only after
// PreflightDocker has confirmed the child can reach a daemon.
func PrebuildImages(tb TB, root string) {
	tb.Helper()
	PrebuildImagesFor(tb, root, SuiteProjectAgents())
}

// PrebuildImagesFor builds the images of pairs once, for a suite that drives
// only some harnesses (the journeys under a HARNESS selection).
func PrebuildImagesFor(tb TB, root string, pairs []ProjectAgent) {
	tb.Helper()

	prebuildOnce.Do(func() { errPrebuild = BuildHarnessImages(tb, root, pairs) })
	if errPrebuild != nil {
		tb.Fatalf("prebuild harness images: %v", errPrebuild)
	}
}

// BuildHarnessImages builds every image in pairs in the same
// throwaway project directory its subtest will run from, so the project slug
// and agent identity match. The builds run up to prebuildConcurrency at a time;
// the isolated home pays for the microsandbox runtime install here, outside any
// harness's TUI budget. The env carries the environment's GitHub token when one
// is set, so its release resolutions authenticate.
func BuildHarnessImages(tb TB, root string, pairs []ProjectAgent) error {
	tb.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	//testenv:allow the prebuild runs under the host environment it authenticates from
	inherited := os.Environ()
	baseEnv := WithGitHubToken(IsolatedEnv(root, root, inherited), inherited)
	var fixtureProjectDirs []string
	defer func() {
		for _, projectDir := range fixtureProjectDirs {
			removeTestProjectDockerfile(projectDir)
		}
	}()
	for _, pair := range pairs {
		project, err := projectWithinRoot(root, pair.Project, true)
		if err != nil {
			return fmt.Errorf("create project dir for %s: %w", pair.Project, err)
		}
		if err := writeTestProjectDockerfile(project.Dir); err != nil {
			return fmt.Errorf("prepare test project %s: %w", pair.Project, err)
		}
		fixtureProjectDirs = append(fixtureProjectDirs, project.Dir)
		if err := approveTestProject(root, project.Dir); err != nil {
			return fmt.Errorf("approve test project %s: %w", pair.Project, err)
		}
	}

	buildErrors := make([]error, len(pairs))
	semaphore := make(chan struct{}, prebuildConcurrency)
	var builds sync.WaitGroup
	for index, pair := range pairs {
		builds.Go(func() {
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			project, err := projectWithinRoot(root, pair.Project, false)
			if err != nil {
				buildErrors[index] = fmt.Errorf("open project dir for %s: %w", pair.Project, err)
				return
			}

			args := ImageBuildArgs(pair.Agent, pair.Docker)
			imageCtx, imageCancel := context.WithTimeout(ctx, prebuildImageTimeout)
			defer imageCancel()
			build := exec.CommandContext(imageCtx, smokeBinary, args...)

			build.Dir = project.Dir
			build.Env = withImageCache(baseEnv, inherited, imageCacheVariant(pair))
			started := time.Now()
			out, err := build.CombinedOutput()
			if err != nil {
				buildErrors[index] = fmt.Errorf(
					"prebuild image for %s (project %s): %w\n%s",
					pair.Agent,
					pair.Project,
					err,
					out,
				)
				return
			}
			// The prebuild is the suite's dominant one-off cost (a docker build
			// plus an `EnsureLoaded` transfer of a multi-GB runner image into
			// the microsandbox cache); the per-image duration separates build
			// from transfer when -v is in use. The journeys report reads this
			// line as the image's build timing, so it is logged only when the
			// build succeeded: a failure has no build timing to report.
			tb.Logf(
				"prebuilt %s image for project %s in %s",
				pair.Agent,
				pair.Project,
				time.Since(started).Round(time.Millisecond),
			)
		})
	}
	builds.Wait()
	return finishHarnessImageBuilds(tb, root, buildErrors)
}

// finishHarnessImageBuilds joins the per-image build errors and, when every
// build succeeded, primes the suite image cache. The prime is skipped on a build
// failure: the cache would be primed against an incomplete image set, and the
// build failure is what the caller must see.
func finishHarnessImageBuilds(tb TB, root string, buildErrors []error) error {
	if err := errors.Join(buildErrors...); err != nil {
		return err
	}
	return primeSuiteImageCache(tb, root)
}

// realMsbGet captures the production microsandbox client factory before TestMain
// installs the fail-fast mock, so the prebuild's prime can drive the real SDK
// while every in-process seam in the suite keeps its fail-fast net.
var realMsbGet = msb.Get

// primeSuiteImageCache refreshes the runner-image cache in the suite's
// microsandbox home. It pays the one-time post-crossing reload the launcher runs
// before its first sandbox-creating command; without it the first harness's
// startup carries the multi-GB reload inside its readiness budget, which
// claude-code's scaled 75s marker wait does not survive on a cold root. It is a
// seam so the driver's unit tests drive the prebuild's call without a docker
// daemon or a runtime.
var primeSuiteImageCache = func(tb TB, root string) error {
	tb.Helper()
	home := suiteRuntimeHome(root)
	if err := pointRuntimeAt(root, home); err != nil {
		return fmt.Errorf("point the runtime at %s: %w", home, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), prepareTimeout)
	defer cancel()
	var ui cacheRefreshUI
	started := time.Now()
	report, err := image.RefreshRunnerImages(
		ctx,
		docker.RealClient(),
		realMsbGet(),
		ui,
		msb.PinnedRuntimeVersion(),
	)
	tb.Logf(
		"primed the runner image cache in %s in %s (%d reloaded, %d removed)",
		home,
		time.Since(started).Round(time.Millisecond),
		len(report.Reloaded),
		len(report.Removed),
	)
	if err != nil {
		return fmt.Errorf("prime the runner image cache: %w", err)
	}
	return nil
}

// suiteRuntimeHome is the microsandbox home IsolatedEnv points every harness's
// launcher at: the private "msb" dir under the shared XDG data dir, which is
// configpaths.MSBHome() for the isolated env.
func suiteRuntimeHome(root string) string {
	return filepath.Join(root, dataDirName, "agents-sandbox", "msb")
}

// pointRuntimeAt points the SDK and the launcher's path resolver at home. The
// SDK resolves its home from MSB_HOME; configpaths is overridden so MSBHome()
// names the suite's data dir rather than the host's. The override builds on the
// real resolver rather than configpathstest, because the shared driver must not
// link testing (TestDriverClosureLinksNoTesting).
//
// The home is left installed: no later in-process caller needs the host home,
// and the harness subprocesses build their own env (IsolatedEnv drops MSB_HOME),
// so the process-global value cannot leak into a run.
func pointRuntimeAt(root, home string) error {
	//testenv:allow the prebuild prime must point the real SDK at the suite's microsandbox home
	if err := os.Setenv("MSB_HOME", home); err != nil {
		return err
	}
	dataDir := filepath.Join(root, dataDirName, "agents-sandbox")
	installConfigPaths(func() configpaths.ConfigPaths {
		return suiteConfigPaths{ConfigPaths: configpaths.NewRealConfigPaths(), dataDir: dataDir}
	})
	return nil
}

// suiteConfigPaths serves the suite's data dir while delegating every other path
// to the real resolver.
type suiteConfigPaths struct {
	configpaths.ConfigPaths

	dataDir string
}

func (p suiteConfigPaths) UserDataDir() string { return p.dataDir }

// cacheRefreshUI is the prebuild prime's UI: a silent termio.Logger and
// SpinnerFactory. The driver implements it locally rather than using termiotest,
// because the shared driver must not link testing.
type cacheRefreshUI struct{}

func (cacheRefreshUI) Info(string)             {}
func (cacheRefreshUI) Infof(string, ...any)    {}
func (cacheRefreshUI) Warn(string)             {}
func (cacheRefreshUI) Warnf(string, ...any)    {}
func (cacheRefreshUI) Error(string, error)     {}
func (cacheRefreshUI) Errorf(string, ...any)   {}
func (cacheRefreshUI) Verbose(string)          {}
func (cacheRefreshUI) Verbosef(string, ...any) {}
func (cacheRefreshUI) Spinner(string) termio.Spinner {
	return noopSpinner{}
}

func (cacheRefreshUI) Spinnerf(string, ...any) termio.Spinner {
	return noopSpinner{}
}

type noopSpinner struct{}

func (noopSpinner) Stop()           {}
func (noopSpinner) StopError(error) {}

// ImageBuildArgs is the launcher invocation that builds agentName's runner
// image in the current project dir, docker-enabled when docker is set.
func ImageBuildArgs(agentName string, docker bool) []string {
	args := []string{"build", agentFlag, agentName}
	if docker {
		args = append(args, "--docker")
	}
	return args
}

// projectImageBuilds caps concurrent BuildProjectImage calls at the prebuild's
// concurrency: parallel journey cells each build their own project's image,
// and every build shares the suite root's image store.
var projectImageBuilds = make(chan struct{}, prebuildConcurrency)

// BuildProjectImage builds agentName's runner image for projectDir, creating the
// dir, so a `run --no-rebuild` there finds its image. docker controls whether the
// in-VM engine is included. It returns the tag derived from the validated
// project identity.
func BuildProjectImage(root, binary, projectDir, agentName string, docker bool) (string, error) {
	return buildProjectImage(root, binary, projectDir, agentName, docker, testProjectDockerfile)
}

// buildProjectImage is BuildProjectImage with the project Dockerfile fixture
// that is written around the build and removed afterwards.
func buildProjectImage(
	root, binary, projectDir, agentName string,
	docker bool,
	projectDockerfile []byte,
) (string, error) {
	projectImageBuilds <- struct{}{}
	defer func() { <-projectImageBuilds }()
	projectName := filepath.Base(projectDir)
	if filepath.Clean(ProjectDir(root, projectName)) != filepath.Clean(projectDir) {
		return "", fmt.Errorf("project image path %s is outside suite root %s", projectDir, root)
	}
	project, err := projectWithinRoot(root, projectName, true)
	if err != nil {
		return "", fmt.Errorf("prepare project dir %s: %w", projectDir, err)
	}
	if err = writeProjectDockerfile(project.Dir, projectDockerfile); err != nil {
		return "", fmt.Errorf("prepare test project %s: %w", projectDir, err)
	}
	defer removeTestProjectDockerfile(project.Dir)
	if err = approveTestProject(root, project.Dir); err != nil {
		return "", fmt.Errorf("approve test project %s: %w", projectDir, err)
	}
	imageTag := project.runnerImageTag(agentName)
	ctx, cancel := context.WithTimeout(context.Background(), prepareTimeout)
	defer cancel()
	//testenv:allow the image build runs under the host environment it authenticates from
	inherited := os.Environ()
	args := ImageBuildArgs(agentName, docker)
	cacheVariant := imageCacheVariant(ProjectAgent{Agent: agentName, Docker: docker})
	buildEnv := withImageCache(
		WithGitHubToken(IsolatedEnv(root, root, inherited), inherited),
		inherited,
		cacheVariant,
	)
	out, err := RunCombinedOutput(func() *exec.Cmd {
		build := exec.CommandContext(ctx, binary, args...)
		build.Dir = projectDir
		build.Env = buildEnv
		return build
	})
	if err != nil {
		return imageTag, fmt.Errorf("build %s image for %s: %w\n%s", agentName, projectDir, err, out)
	}
	return imageTag, nil
}

// InstallProjectDockerfile writes projectDockerfile into projectDir and approves
// it under both the suite state and the journey's isolated homeBase state. The
// suite approval covers prebuild-style commands; the home approval covers the
// journey's launcher invocations, so a later command such as `volume migrate`
// or `shell` uses the same custom-base image without asking to approve the
// restored project config.
func InstallProjectDockerfile(root, homeBase, projectDir string, projectDockerfile []byte) error {
	projectName := filepath.Base(projectDir)
	if filepath.Clean(ProjectDir(root, projectName)) != filepath.Clean(projectDir) {
		return fmt.Errorf("project image path %s is outside suite root %s", projectDir, root)
	}
	project, err := projectWithinRoot(root, projectName, true)
	if err != nil {
		return fmt.Errorf("prepare project dir %s: %w", projectDir, err)
	}
	if err := writeProjectDockerfile(project.Dir, projectDockerfile); err != nil {
		return fmt.Errorf("write test project Dockerfile %s: %w", projectDir, err)
	}
	for _, stateRoot := range []string{root, homeBase} {
		if err := approveProjectConfigUnder(stateRoot, project.Dir); err != nil {
			return fmt.Errorf("approve test project %s: %w", projectDir, err)
		}
	}
	return nil
}

// SweepSandboxes best-effort destroys any sandbox left in the isolated home. It
// runs at suite start — so a reused root never carries a previous run's
// stopped-but-persisted VM into this run's subtests — and again at teardown, so
// a failed harness cannot leak a VM pointing at a home the suite is about to
// delete. when names the phase in its log lines. The root's own removal is
// registered by Prepare and runs after this. It reports whether it listed every
// project and task sandbox and left neither, which the budget reset requires
// before it may delete the home a running VM is using. It logs failures and
// never fails the test.
//
// Task sandboxes are listed with the project VMs through `--include-tasks`,
// because the default listing suppresses them; a prefill, copy, or edit task
// mounts the volumes it touches, so leaving it out would let the volume sweep
// remove a live one. Destroying task leftovers at start also stops a killed
// prefill from pinning a volume across runs.
func SweepSandboxes(tb TB, root, binary, when string) bool {
	tb.Helper()

	names, listed := listEverySandboxNameWithLog(tb, root, binary, when)
	if !listed {
		return false
	}
	removed := true
	for _, name := range names {
		// --yes is required: without it the non-interactive remove blocks on
		// its confirmation prompt and fails.
		remove, cancelRemove := BoundedLauncher(root, binary, "sandbox", "remove", "--force", "--yes", name)
		removeOut, removeErr := remove.CombinedOutput()
		cancelRemove()
		if removeErr != nil {
			tb.Logf("%s: remove sandbox %s: %v\n%s", when, name, removeErr, removeOut)
			removed = false
		}
	}
	if !removed {
		return false
	}
	remaining, listed := listEverySandboxNameWithLog(tb, root, binary, when)
	if !listed {
		return false
	}
	if len(remaining) > 0 {
		tb.Logf("%s: sandboxes remain after the sweep: %s", when, strings.Join(remaining, ", "))
		return false
	}
	return true
}

// listEverySandboxNameWithLog returns every sandbox name, logging a listing
// failure and reporting it as not listed.
func listEverySandboxNameWithLog(tb TB, root, binary, when string) ([]string, bool) {
	// gomutants:disable-next-line STATEMENT_REMOVE reason="Helper only shifts the location a listing failure reports; no behaviour depends on it"
	tb.Helper()

	names, err := listEverySandboxName(root, binary)
	if err != nil {
		tb.Logf("%s: list sandboxes: %v", when, err)
		return nil, false
	}
	return names, true
}

// listEverySandboxName returns every sandbox name in the isolated home, task
// sandboxes included whatever names or labels identify them: the default listing
// hides a task sandbox, so a sweep would otherwise miss one that pins a volume.
func listEverySandboxName(root, binary string) ([]string, error) {
	out, err := launcherOutput(root, binary, "sandbox", "list", "-q", "--include-tasks")
	if err != nil {
		return nil, err
	}
	return sandboxNames(string(out)), nil
}

// launcherOutput runs a launcher subcommand under the isolated environment and
// returns its stdout, folding the child's stderr into the error.
func launcherOutput(root, binary string, args ...string) ([]byte, error) {
	cmd, cancel := BoundedLauncher(root, binary, args...)
	defer cancel()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("`%s`: %w\n%s", strings.Join(args, " "), err, stderr.Bytes())
	}
	return out, nil
}

// BoundedLauncher builds a launcher subcommand under the isolated environment
// with a bounded timeout, so a wedged socket cannot hang teardown. The caller
// must invoke the returned cancel once the command completes.
func BoundedLauncher(root, binary string, args ...string) (*exec.Cmd, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	cmd := exec.CommandContext(ctx, binary, args...)
	//testenv:allow the cleanup subprocess runs under the suite's isolated home
	cmd.Env = IsolatedEnv(root, root, os.Environ())
	return cmd, cancel
}

// The quit loop taps the harness's key in pairs until the process exits (see
// Quit). quitPressInterval keeps the two presses of a pair within the window a
// repeated-key exit's "press again" prompt allows — qwen-code's was measured
// under 1.2s, and a slower cadence stops the exit chaining — while
// quitRetryInterval spaces the pairs out, so a harness that has caught the quit
// can finish tearing down (and emit its alternate-screen leave) before the loop
// writes another press. QuitTimeout bounds the whole sequence.
const (
	QuitPressInterval = 400 * time.Millisecond
	quitRetryInterval = 2 * time.Second
	QuitTimeout       = 15 * time.Second
)

// ExitSaveTimeout bounds how long the launcher may take to exit after its learn
// exit prompt is answered. Answering "Save all" runs the after-run analysis and
// save path before the process exits, which can outlast the quit budget on a
// cold host — so the post-answer wait gets its own, larger bound rather than
// failing a run that is still working.
const ExitSaveTimeout = TuiReadyTimeout

// quitIntervalAfterPress returns the wait before the next quit press: a pair's
// two presses are one QuitPressInterval apart, and the even press ends the pair,
// after which the loop waits quitRetryInterval for the harness to exit or to
// signal its teardown.
func quitIntervalAfterPress(presses int) time.Duration {
	if presses%2 == 0 {
		return quitRetryInterval
	}
	return QuitPressInterval
}

// Quit taps the harness's key in pairs until the process exits and returns its
// exit code. Tapping on is what a user does, and it is what the harnesses need:
// the press that lands can be ignored because the TUI painted its screen before
// it accepted input (opencode draws its footer while it is still loading), and a
// harness whose exit is a repeated key — claude-code announces "Press Ctrl-C
// again to exit" — needs the taps to keep coming.
//
// Two measured facts shape the cadence. A repeated-key exit must chain: the
// arm and fire presses have to stay within the window its "press again" prompt
// allows, and qwen-code's was measured at under 1.2s (a 0.8s gap still chained,
// a 1.2s gap did not). And a harness that has caught the quit restores its
// terminal as it tears down, so a press written while it does is no longer a
// keystroke but the SIGINT a cooked terminal makes of it — qwen-code's slow
// "Agent powering down" teardown is killed this way, its clean exit reported as
// -1 (which os.Exit(-1) turns into the launcher's 255). A slow teardown can
// outlast one press interval, so a fixed cadence writes the next press into
// that window.
//
// So presses come in pairs: the two presses of a pair are kept one
// QuitPressInterval (400ms) apart, well inside the chaining window, and every
// pair is followed by quitRetryInterval (2s) before the next pair. The pair
// itself delivers an arm and a fire when the harness needs two presses; a slow
// teardown gets the 2s to finish, and its alternate-screen leave to appear, so
// the loop stops — see TeardownStarted — before it writes another press.
//
// The loop stops tapping once either teardown signal appears and only waits for
// the exit:
//
//   - the alternate screen came back (TuiLeft): the harness's own, guest-side
//     teardown signal, emitted while it restores its terminal. It is the only
//     signal visible before the guest exits, which is when qwen-code's slow
//     teardown gets tapped past.
//   - the test pty is back in cooked mode (Session's inRawMode): the launcher's
//     msb attach holds the pty raw for the session and restores it on the way
//     out, which covers a normal-buffer harness (claude-code) that emits no
//     alternate-screen sequence. It cannot stand in for the guest's restore,
//     though: the attach owns the host pty and only restores it after the guest
//     process has already exited, so it never observes the guest's earlier
//     restore.
func Quit(ses *Session, spec Spec) (int, error) {
	budget := ScaleTimeout(QuitTimeout, SmokeTimeoutFactor())
	deadline := time.Now().Add(budget)
	interval := QuitPressInterval
	for presses := 1; ; presses++ {
		if TeardownStarted(ses, presses) {
			return waitExitWithin(ses, deadline, budget, presses, spec)
		}
		if err := ses.Write(spec.QuitKey); err != nil {
			return 0, fmt.Errorf("press %#x: %w", spec.QuitKey, err)
		}
		code, err := ses.WaitExit(interval)
		if err == nil {
			return code, nil
		}
		if !time.Now().Before(deadline) {
			return 0, quitTimeoutError(presses, spec, budget, err)
		}
		interval = quitIntervalAfterPress(presses)
	}
}

// QuitUntilMarker taps the harness's key in pairs like Quit, but ends once the
// launcher prints marker, for a run whose launcher prompts after the harness
// left. It taps nothing once the harness left (its alternate-screen leave since
// the call, or the restored terminal): a Ctrl-C on the restored terminal
// is for the launcher, which holds back only the first before its prompt. The harness can still leave between
// that check and the press that follows it at once.
func QuitUntilMarker(ses *Session, key []byte, marker string, budget time.Duration) error {
	deadline := time.Now().Add(budget)
	nextPress := time.Now()
	outputBefore := len(ses.Output())
	presses := 0
	harnessLeft := false
	for !outputHasMarker(ses, marker) {
		if ses.HasExited() {
			return fmt.Errorf("session exited before %q appeared (presses of %#x: %d, harness left: %t)",
				marker, key, presses, harnessLeft)
		}
		// The launcher's prompt may make the terminal raw again, so this latches.
		harnessLeft = harnessLeft || TuiLeft(ses.Output()[outputBefore:]) || !ses.inRawMode()
		if !harnessLeft && !time.Now().Before(nextPress) {
			if err := ses.Write(key); err != nil {
				return fmt.Errorf("press %#x: %w", key, err)
			}
			presses++
			nextPress = time.Now().Add(quitIntervalAfterPress(presses))
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%q never appeared within %s (presses of %#x: %d, harness left: %t)\noutput tail:\n%s",
				marker, budget, key, presses, harnessLeft, ses.QuitOutputTail())
		}
		// gomutants:disable-next-line STATEMENT_REMOVE reason="the sleep only sets the poll cadence; without it the loop polls faster with the same outcome"
		time.Sleep(ptyPollInterval) //testenv:allow polls a live pty
	}
	return nil
}

// waitExitWithin waits out the remaining quit budget for a process that has
// begun tearing down, returning its exit code or the same timeout error the
// tapping loop reports.
func waitExitWithin(
	ses *Session,
	deadline time.Time,
	budget time.Duration,
	presses int,
	spec Spec,
) (int, error) {
	code, err := ses.WaitExit(time.Until(deadline))
	if err == nil {
		return code, nil
	}
	return 0, quitTimeoutError(presses, spec, budget, err)
}

// quitTimeoutError reports that a harness did not exit within budget after
// presses taps of its key.
func quitTimeoutError(presses int, spec Spec, budget time.Duration, err error) error {
	return fmt.Errorf("%d presses of %#x within %s did not exit it: %w",
		presses, spec.QuitKey, budget, err)
}

// WaitReady blocks until the harness can be driven with its quit key. A harness
// with a readiness marker announces its UI as soon as that line is printed; one
// that takes over the alternate screen announces it with the screen; one that
// keeps the terminal's normal buffer and has neither marker is given the
// launcher's start-up time instead.
func WaitReady(ses *Session, spec Spec) error {
	factor := SmokeTimeoutFactor()
	if spec.ReadyMarker != "" {
		return ses.WaitForMarker(spec.ReadyMarker, ScaleTimeout(spec.ReadyTimeout(), factor))
	}
	if spec.KeepsNormalBuffer {
		return ses.WaitSettled(ScaleTimeout(spec.ReadyTimeout(), factor))
	}
	return ses.WaitForTUI(ScaleTimeout(TuiReadyTimeout, factor))
}
