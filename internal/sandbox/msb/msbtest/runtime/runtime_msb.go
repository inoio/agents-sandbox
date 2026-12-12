//go:build msb

//deadcode:ignore reason="test support: an isolated microsandbox home and sandbox sweep for the msb-tagged tests"
package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/hostlock"
)

// msbHomeDirName is the final path segment of the private microsandbox home.
// The launcher's explicit local destination derives the home as
// <config UserDataDir>/msb, so the isolated test home must end in this segment
// for configpaths.MSBHome() to name it.
const msbHomeDirName = "msb"

// isolatedRuntimeHome is the microsandbox home the msb-tagged tests install the
// SDK-pinned runtime into. It is set in TestMain, before any SDK call, so the
// SDK's own resolution and FFI cache land there.
var isolatedRuntimeHome string

// isolatedRuntimeReady records that a real-client test resolved the runtime, so
// the post-test sweep only touches the SDK when tests actually ran. compile-all
// executes TestMain under -run=^$, where the runtime install must stay lazy.
var isolatedRuntimeReady bool

// DestroyTimeout bounds a test's best-effort sandbox teardown, so a wedged VM
// cannot hang the suite.
const DestroyTimeout = 30 * time.Second

// TestIdleTimeout is the out-of-process backstop for a sandbox a test creates:
// if the test binary is hard-killed (SIGKILL, an OOM, a CI timeout) neither its
// t.Cleanup Destroy nor the TestMain sweep runs, but the runtime still stops the
// idle VM instead of leaving it up forever. It exceeds TestJobsRoundTrip's
// three-minute context on purpose, so it can never fire during a legitimate run
// (the context cancels first); it stops the VM without removing the persisted
// sandbox, which is why Destroy and the sweep stay primary.
const TestIdleTimeout = 5 * time.Minute

// reuseLockSuffix names the lock file that serializes runs sharing a reused
// microsandbox home. The lock sits beside the home, not inside it, so it never
// lands in the runtime home.
const reuseLockSuffix = ".lock"

// reuseLockPath is the lock file that serializes runs sharing the reused home
// dir.
func reuseLockPath(dir string) string {
	return filepath.Join(filepath.Dir(dir), filepath.Base(dir)+reuseLockSuffix)
}

// sameLockFile reports whether both lock paths name the same file. A parent
// symlink makes the canonical and alias lock paths the same file, and taking
// the exclusive lock twice in one process would block forever.
func sameLockFile(first, second string) bool {
	if first == second {
		return true
	}
	firstInfo, err := os.Stat(first)
	if err != nil {
		return false
	}
	secondInfo, err := os.Stat(second)
	if err != nil {
		return false
	}
	return os.SameFile(firstInfo, secondInfo)
}

// acquireReuseLock blocks until this run holds the exclusive lock for the reused
// home dir, waiting out any other run that shares it. Two runs that share a home
// would otherwise race on the sandbox sweep: whichever finishes first destroys
// every sandbox in the home, including the other's live VMs. It returns the
// release.
func acquireReuseLock(dir string) (func(), error) {
	return hostlock.AcquireExclusive(filepath.Dir(dir), filepath.Base(dir)+reuseLockSuffix)
}

// InstallIsolatedRuntimeHome points the process at a microsandbox home and
// returns a cleanup that removes it. It is cheap — the runtime installs lazily
// in EnsureIsolatedRuntime, so compile-all's -run=^$ stays a no-op.
//
// A set reuseRuntimeHomeEnv reuses that directory and keeps it (the cleanup only
// releases the home's exclusive lock, held for the run so two runs sharing the
// home serialize their sandbox sweeps), so the image cache survives between
// runs and the runtime is reused when it matches the SDK pin. Otherwise a fresh
// temp home is created and removed. Both paths
// set MSB_HOME: the SDK resolves its FFI cache and all non-setup operations
// through MSB_HOME, so a reuse that only named the home in RuntimeConfig would
// leave sandbox creation pointed at the real ~/.microsandbox. Both paths also
// opt the fail-fast config resolver into serving configpaths.MSBHome() from
// MSB_HOME, so the launcher's explicit local sandbox/volume destination and the
// SDK's ambient one name this same home; the home is created under
// msbHomeDirName for that derivation.
//
// Without an isolated home the SDK resolves its default home (~/.microsandbox),
// so a stale runtime left there by a pre-decoupling agents-sandbox install or a
// manual msb would fail sandbox creation with "no tested sandbox launch contract
// for runtime <v>" after an SDK bump (specs/volumes/runtime-home-decoupling.md).
// The launcher repairs its own private home, not this one, so the tests must
// provision their own.
func InstallIsolatedRuntimeHome() func() {
	configpathstest.UseMSBHomeFromEnv()
	if dir := os.Getenv(reuseRuntimeHomeEnv); dir != "" {
		return installReusedRuntimeHome(dir)
	}
	base, err := os.MkdirTemp("", "agents-sandbox-msb-test-")
	if err != nil {
		panic(fmt.Sprintf("create isolated microsandbox home: %v", err))
	}
	home := filepath.Join(base, msbHomeDirName)
	if mkdirErr := os.MkdirAll(home, 0o750); mkdirErr != nil {
		panic(fmt.Sprintf("create isolated microsandbox home %s: %v", home, mkdirErr))
	}
	setMSBHome(home)
	isolatedRuntimeHome = home
	return func() { _ = os.RemoveAll(base) }
}

// installReusedRuntimeHome keeps an existing home and locks it for the run. It
// locks and names the canonical directory, so two aliases of one home share a
// single lock instead of converging it concurrently.
func installReusedRuntimeHome(dir string) func() {
	reuseHome, err := filepath.Abs(dir)
	if err != nil {
		panic(fmt.Sprintf("resolve reused microsandbox home %s: %v", dir, err))
	}
	if filepath.Base(reuseHome) != msbHomeDirName {
		panic(fmt.Sprintf(
			"reused microsandbox home %s must be named %q so configpaths.MSBHome() follows MSB_HOME",
			reuseHome, msbHomeDirName,
		))
	}
	//nolint:gosec // G703: the reusable home path is a local-iteration env var the developer sets
	if mkdirErr := os.MkdirAll(reuseHome, 0o750); mkdirErr != nil {
		panic(fmt.Sprintf("create reused microsandbox home %s: %v", reuseHome, mkdirErr))
	}
	// Lock the canonical directory so aliases of one home serialize, and also
	// the alias path so a run still on the pre-canonical layout waits for us.
	canonicalHome, err := filepath.EvalSymlinks(reuseHome)
	if err != nil {
		panic(fmt.Sprintf("canonicalize reused microsandbox home %s: %v", reuseHome, err))
	}
	canonicalRelease, err := acquireReuseLock(canonicalHome)
	if err != nil {
		panic(fmt.Sprintf("lock reused microsandbox home %s: %v", canonicalHome, err))
	}
	releases := []func(){canonicalRelease}
	if !sameLockFile(reuseLockPath(canonicalHome), reuseLockPath(reuseHome)) {
		aliasRelease, err := acquireReuseLock(reuseHome)
		if err != nil {
			canonicalRelease()
			panic(fmt.Sprintf("lock reused microsandbox home alias %s: %v", reuseHome, err))
		}
		releases = append(releases, aliasRelease)
	}
	// MSB_HOME keeps the validated `msb` basename; configpaths.MSBHome derives
	// the home from it.
	setMSBHome(reuseHome)
	isolatedRuntimeHome = reuseHome
	return func() {
		for _, release := range releases {
			release()
		}
	}
}

// setMSBHome points the SDK at home and selects the file-backed host secret
// store. The SDK resolves its FFI cache and all non-setup operations through
// MSB_HOME; RuntimeConfig{Home: ...} alone only governs runtime setup. These
// tests create secret-configured sandboxes through the SDK directly, so they
// never run runtime.ApplyHome, and the keyring default fails to stage a literal
// secret on a headless host.
func setMSBHome(home string) {
	if err := os.Setenv("MSB_HOME", home); err != nil {
		panic(fmt.Sprintf("set MSB_HOME: %v", err))
	}
	if err := os.Setenv("MSB_SECRET_STORE", "file"); err != nil {
		panic(fmt.Sprintf("set MSB_SECRET_STORE: %v", err))
	}
	// The SDK resolver prefers these over the home. Clearing them keeps the
	// version probe inspecting the pair sandbox operations actually launch;
	// MSB_AGENTD_PATH in particular can run an old agentd under a pinned msb.
	for _, name := range isolatedRuntimeOverrides {
		if err := os.Unsetenv(name); err != nil {
			panic(fmt.Sprintf("unset %s: %v", name, err))
		}
	}
}

// isolatedRuntimeOverrides redirect SDK runtime resolution away from MSB_HOME.
var isolatedRuntimeOverrides = []string{
	"MSB_PATH",
	"MSB_LIBKRUNFW_PATH",
	"MSB_AGENTD_PATH",
	"MSB_CONFIG_PATH",
}

// IsolatedRuntimeHome is the home InstallIsolatedRuntimeHome installed, so a
// caller can hand it to a child process.
func IsolatedRuntimeHome() string { return isolatedRuntimeHome }

// EnsureIsolatedRuntime makes the runtime pair in the isolated home the
// SDK-pinned one, replacing a pair installed by another version or a partial
// install, and fails the test if it cannot. It converges once per process and
// must run before the test's first real SDK call.
func EnsureIsolatedRuntime(t *testing.T) {
	t.Helper()
	isolatedRuntimeConvergence.once.Do(func() {
		isolatedRuntimeConvergence.version, isolatedRuntimeConvergence.err = convergeIsolatedRuntime(
			context.Background(),
			isolatedRuntimeHome,
		)
	})
	if isolatedRuntimeConvergence.err != nil {
		t.Fatalf("converge isolated msb runtime in %s: %v", isolatedRuntimeHome, isolatedRuntimeConvergence.err)
	}
	isolatedRuntimeReady = true
}

// isolatedRuntimeConvergence runs convergence once per process and records the
// verified version; version stays empty until EnsureIsolatedRuntime has run.
var isolatedRuntimeConvergence struct {
	once    sync.Once
	version string
	err     error
}

// Version reports the microsandbox runtime version the isolated home converged
// on, so a failure can name it. It is empty before EnsureIsolatedRuntime runs.
func Version() string { return isolatedRuntimeConvergence.version }

// SweepIsolatedSandboxes best-effort destroys every sandbox left in the
// isolated runtime home after m.Run() returns. A test that reached its own
// cleanup leaves nothing; one that failed or panicked without reaching it would
// otherwise leak a detached VM whose runtime home the teardown is about to
// delete, unreachable from any later invocation. A hard kill (a -timeout
// expiry, SIGINT, SIGKILL) exits without returning from m.Run(), so the sweep
// cannot run and the sandbox's idle timeout is the backstop instead. The
// harness suite guards the same failure with its sandbox sweep
// (specs/testing/msb/harness-smoke-tests.md); this is the msb package's equivalent.
//
// Destroy stops and removes, because Remove requires an already-stopped
// sandbox. A failure is returned rather than swallowed, naming the home and
// each sandbox it could not destroy, so the caller can report it and keep the
// home reachable for manual cleanup. The sweep is a no-op when no test
// installed the runtime, keeping compile-all's -run=^$ inert.
func SweepIsolatedSandboxes() error {
	if !isolatedRuntimeReady {
		return nil
	}
	return sweepSandboxes(listSandboxesForSweep)
}

// sweepSandbox is one sandbox the sweep can destroy. The SDK's *SandboxHandle
// carries its Destroy options as variadics, so it does not satisfy the seam and
// is wrapped by sdkSweepSandbox.
type sweepSandbox interface {
	Name() string
	Destroy(ctx context.Context) error
}

// sweepPageLister returns one page of sandboxes and the cursor for the next
// page, or a nil cursor for the last page. It is the seam that lets
// sweepSandboxes be tested for multi-page walking and partial failures without a
// real runtime; production passes listSandboxesForSweep.
type sweepPageLister func(ctx context.Context, cursor *string) (sandboxes []sweepSandbox, nextCursor *string, err error)

// listSandboxesForSweep lists one SDK page of sandboxes, adapting each handle to
// the sweep's seam.
func listSandboxesForSweep(ctx context.Context, cursor *string) ([]sweepSandbox, *string, error) {
	var opts []msbSdk.SandboxListOption
	if cursor != nil {
		opts = append(opts, msbSdk.WithListCursor(*cursor))
	}
	page, err := msbSdk.ListSandboxesWith(ctx, opts...)
	if err != nil {
		return nil, nil, err
	}
	sandboxes := make([]sweepSandbox, len(page.Sandboxes))
	for i, handle := range page.Sandboxes {
		sandboxes[i] = sdkSweepSandbox{handle: handle}
	}
	return sandboxes, page.NextCursor, nil
}

// sdkSweepSandbox adapts a *msbSdk.Sandbox to sweepSandbox.
type sdkSweepSandbox struct{ handle *msbSdk.Sandbox }

func (s sdkSweepSandbox) Name() string { return s.handle.Name() }

func (s sdkSweepSandbox) Destroy(ctx context.Context) error { return s.handle.Destroy(ctx) }

// sweepSandboxes walks every page list yields, destroying each sandbox and
// joining the destroy failures, so one wedged sandbox does not stop the sweep.
func sweepSandboxes(list sweepPageLister) error {
	ctx, cancel := context.WithTimeout(context.Background(), DestroyTimeout)
	defer cancel()
	var destroyErrors []error
	var cursor *string
	for {
		sandboxes, nextCursor, err := list(ctx, cursor)
		if err != nil {
			return fmt.Errorf("list sandboxes in isolated runtime home %s: %w", isolatedRuntimeHome, err)
		}
		for _, sandbox := range sandboxes {
			if destroyErr := sandbox.Destroy(ctx); destroyErr != nil {
				destroyErrors = append(destroyErrors, fmt.Errorf(
					"destroy sandbox %s in isolated runtime home %s: %w",
					sandbox.Name(), isolatedRuntimeHome, destroyErr,
				))
			}
		}
		cursor = nextCursor
		if cursor == nil {
			break
		}
	}
	return errors.Join(destroyErrors...)
}

// runtimeProbeTimeout bounds the version probe, so a wedged wrapper cannot hang
// the suite before the first test.
const runtimeProbeTimeout = 10 * time.Second

// probeRuntimeVersion is the seam the convergence logic reads the installed
// runtime through; production execs the msb binary.
var probeRuntimeVersion = probeMSBVersion

// probeMSBVersion asks the installed msb binary for its own version. The
// installed binary, not a marker file, is the authority: it reports what the
// SDK will launch.
func probeMSBVersion(ctx context.Context, path string) (string, error) {
	probeContext, cancel := context.WithTimeout(ctx, runtimeProbeTimeout)
	defer cancel()
	command := exec.CommandContext(probeContext, path, "--version")
	// A child that leaves stdout open can otherwise hold Output() past the
	// deadline; WaitDelay closes it shortly after cancellation.
	command.WaitDelay = 2 * time.Second
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("run %s --version: %w", path, err)
	}
	return parseMSBVersion(string(output))
}

// parseMSBVersion extracts the version from the `msb <version>` line, requiring
// the same prefix and version shape the launcher's inspection accepts.
func parseMSBVersion(output string) (string, error) {
	trimmed := strings.TrimSpace(output)
	version, ok := strings.CutPrefix(trimmed, "msb ")
	if !ok {
		return "", fmt.Errorf("unexpected msb version output %q", trimmed)
	}
	version = strings.TrimSpace(version)
	if _, err := semver.NewVersion(version); err != nil {
		return "", fmt.Errorf("invalid msb version %q: %w", version, err)
	}
	return version, nil
}

// versionsEqual reports semantic-version equality, so a `v` prefix or build
// metadata cannot turn a matching runtime into a permanent repair.
func versionsEqual(installed, required string) (bool, error) {
	installedVersion, err := semver.NewVersion(installed)
	if err != nil {
		return false, fmt.Errorf("invalid installed msb version %q: %w", installed, err)
	}
	requiredVersion, err := semver.NewVersion(required)
	if err != nil {
		return false, fmt.Errorf("invalid required msb version %q: %w", required, err)
	}
	return installedVersion.Equal(requiredVersion), nil
}

// runtimeInstallTimeout bounds a repair download, so a stalled network ends in
// a named error instead of the suite timeout.
const runtimeInstallTimeout = 15 * time.Minute

// runtimeRepairWriter receives the repair notice. It is stderr rather than a
// t.Logf, which a passing run hides: a silent repair would repeat the very
// staleness this guards against.
var runtimeRepairWriter io.Writer = os.Stderr

// The SDK setup calls are seams so convergence is testable without a runtime.
var (
	resolveRuntime = msbSdk.ResolveRuntime
	installRuntime = msbSdk.InstallRuntime
)

// convergeIsolatedRuntime makes the runtime pair in home the SDK-pinned one,
// repairing a complete pair from another version, an incomplete pair, or an
// absent pair. It returns the installed version.
func convergeIsolatedRuntime(ctx context.Context, home string) (string, error) {
	if home == "" {
		return "", errors.New("isolated microsandbox home is unset")
	}
	requiredVersion := msbSdk.SDKVersion()
	observation, err := observeIsolatedRuntime(ctx, home, requiredVersion)
	if err != nil {
		return "", err
	}
	if observation.matched {
		return observation.version, nil
	}
	if observation.announce {
		fmt.Fprintf(
			runtimeRepairWriter,
			"msb test home %s: runtime %s does not match pinned %s; reinstalling\n",
			home,
			observation.observed,
			requiredVersion,
		)
	}
	return installPinnedRuntime(ctx, home, requiredVersion)
}

// runtimeObservation is what resolution found in or selected over the home.
//
//exhaustruct:ignore
type runtimeObservation struct {
	version  string
	observed string
	matched  bool
	announce bool
}

// observeIsolatedRuntime resolves the home's runtime and classifies it against
// requiredVersion. A pair resolved outside the home (a paths.msb or
// MSB_CONFIG_PATH override) is refused rather than repaired: re-installing the
// home cannot change what resolution prefers, and deleting the resolved path
// could destroy a developer-provided runtime.
func observeIsolatedRuntime(ctx context.Context, home, requiredVersion string) (runtimeObservation, error) {
	resolved, resolveErr := resolveRuntime(msbSdk.RuntimeConfig{Home: home})
	switch {
	case resolveErr == nil:
		return observeResolvedPair(ctx, home, resolved, requiredVersion)
	case msbSdk.IsKind(resolveErr, msbSdk.ErrRuntimeIncomplete):
		return observeIncompletePair(home, resolveErr)
	case msbSdk.IsKind(resolveErr, msbSdk.ErrRuntimeNotInstalled):
		// A first install is the normal path, not a repair worth announcing.
		return runtimeObservation{observed: "absent"}, nil
	default:
		return runtimeObservation{}, fmt.Errorf("resolve msb runtime in %s: %w", home, resolveErr)
	}
}

// observeResolvedPair classifies a resolved pair: it must belong to the home,
// and its reported version decides between reuse and repair.
func observeResolvedPair(
	ctx context.Context,
	home string,
	resolved msbSdk.ResolvedRuntime,
	requiredVersion string,
) (runtimeObservation, error) {
	for _, name := range []string{"bin", "lib"} {
		if err := refuseSymlinkedDirectory(filepath.Join(home, name)); err != nil {
			return runtimeObservation{}, err
		}
	}
	if !runtimePairIsHomeOwned(home, resolved) {
		return runtimeObservation{}, fmt.Errorf(
			"microsandbox runtime in %s resolves to %s (%s), not the isolated home; unset MSB_CONFIG_PATH or remove paths.msb from %s",
			home,
			resolved.MSBPath,
			resolved.Origin,
			filepath.Join(home, "config.json"),
		)
	}
	version, probeErr := probeRuntimeVersion(ctx, resolved.MSBPath)
	if probeErr != nil {
		return runtimeObservation{observed: fmt.Sprintf("unreadable version: %v", probeErr), announce: true}, nil
	}
	equal, compareErr := versionsEqual(version, requiredVersion)
	if compareErr == nil && equal {
		return runtimeObservation{version: version, observed: version, matched: true}, nil
	}
	observed := version
	if compareErr != nil {
		observed = fmt.Sprintf("%s (%v)", version, compareErr)
	}
	return runtimeObservation{observed: observed, announce: true}, nil
}

// observeIncompletePair clears a partial pair only when the home itself holds
// it and the resolver's error names the home's paths. Resolution reports the
// same error for a configured override, which a home repair cannot fix and
// whose stray home files must survive.
func observeIncompletePair(home string, resolveErr error) (runtimeObservation, error) {
	state, err := homeRuntimePairState(home)
	if err != nil {
		return runtimeObservation{}, err
	}
	if state != runtimePairPartial || !incompleteErrorNamesHome(home, resolveErr) {
		return runtimeObservation{}, fmt.Errorf("resolve msb runtime in %s: %w", home, resolveErr)
	}
	if err := removeHomeRuntimePair(home); err != nil {
		return runtimeObservation{}, fmt.Errorf("remove incomplete msb runtime pair in %s: %w", home, err)
	}
	return runtimeObservation{observed: "incomplete pair", announce: true}, nil
}

// runtimePairState is how much of the platform-specific runtime pair a home
// holds.
type runtimePairState int

const (
	runtimePairAbsent runtimePairState = iota
	runtimePairPartial
	runtimePairComplete
)

// homeRuntimePairPaths is the pair the SDK installs into home. The firmware
// name is platform-specific and version-pinned, so a different patch release is
// not a complete pair.
func homeRuntimePairPaths(home string) (string, string) {
	switch goruntime.GOOS {
	case "darwin":
		return filepath.Join(home, "bin", "msb"), filepath.Join(home, "lib", "libkrunfw.5.dylib")
	case "windows":
		return filepath.Join(home, "bin", "msb.exe"), filepath.Join(home, "lib", "libkrunfw.dll")
	default:
		return filepath.Join(home, "bin", "msb"), filepath.Join(home, "lib", "libkrunfw.so.5.6.1")
	}
}

// homeRuntimePairState reports whether the home holds both, one, or neither of
// the exact pair files.
func homeRuntimePairState(home string) (runtimePairState, error) {
	msbPath, libraryPath := homeRuntimePairPaths(home)
	msbPresent, err := regularFilePresent(msbPath)
	if err != nil {
		return runtimePairAbsent, err
	}
	libraryPresent, err := regularFilePresent(libraryPath)
	if err != nil {
		return runtimePairAbsent, err
	}
	switch {
	case msbPresent && libraryPresent:
		return runtimePairComplete, nil
	case msbPresent || libraryPresent:
		return runtimePairPartial, nil
	default:
		return runtimePairAbsent, nil
	}
}

// regularFilePresent reports whether path is an existing regular file.
func regularFilePresent(path string) (bool, error) {
	info, err := os.Stat(path)
	if err == nil {
		return info.Mode().IsRegular(), nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("stat %s: %w", path, err)
}

// incompleteErrorNamesHome reports whether the resolver's incomplete-pair error
// names one of the home's pair paths, so a configured override's error is not
// mistaken for the home's own.
func incompleteErrorNamesHome(home string, resolveErr error) bool {
	msbPath, libraryPath := homeRuntimePairPaths(home)
	message := resolveErr.Error()
	return strings.Contains(message, msbPath) || strings.Contains(message, libraryPath)
}

// installPinnedRuntime installs requiredVersion into home and verifies the
// installed pair reports it.
func installPinnedRuntime(ctx context.Context, home, requiredVersion string) (string, error) {
	installContext, cancel := context.WithTimeout(ctx, runtimeInstallTimeout)
	defer cancel()
	if _, err := installRuntime(
		installContext,
		msbSdk.RuntimeConfig{Home: home},
		msbSdk.InstallOptions{Force: true},
	); err != nil {
		return "", fmt.Errorf(
			"install msb runtime %s in %s within %s: %w",
			requiredVersion,
			home,
			runtimeInstallTimeout,
			err,
		)
	}
	// Verify what ordinary SDK resolution selects, not only what the installer
	// returned: an override that still wins would leave the tests on it.
	resolved, err := resolveRuntime(msbSdk.RuntimeConfig{Home: home})
	if err != nil {
		return "", fmt.Errorf("resolve msb runtime in %s after installing: %w", home, err)
	}
	if !runtimePairIsHomeOwned(home, resolved) {
		return "", fmt.Errorf(
			"microsandbox runtime in %s resolves to %s (%s) after installing %s, not the isolated home",
			home,
			resolved.MSBPath,
			resolved.Origin,
			requiredVersion,
		)
	}
	installedVersion, err := probeRuntimeVersion(installContext, resolved.MSBPath)
	if err != nil {
		return "", fmt.Errorf("read version of msb runtime installed in %s: %w", home, err)
	}
	equal, err := versionsEqual(installedVersion, requiredVersion)
	if err != nil {
		return "", fmt.Errorf("compare msb runtime in %s with %s: %w", home, requiredVersion, err)
	}
	if !equal {
		return "", fmt.Errorf("msb runtime in %s is %s after installing %s", home, installedVersion, requiredVersion)
	}
	return installedVersion, nil
}

// runtimePairIsHomeOwned reports whether resolution selected files inside the
// home. The origin alone is not enough: an alias or an unusual config could
// report a home origin while naming a pair elsewhere.
func runtimePairIsHomeOwned(home string, resolved msbSdk.ResolvedRuntime) bool {
	if resolved.Origin != msbSdk.RuntimeOriginHome && resolved.Origin != msbSdk.RuntimeOriginInstalled {
		return false
	}
	return pathWithin(home, resolved.MSBPath) && pathWithin(home, resolved.LibkrunfwPath)
}

// pathWithin reports whether path is the home or lies under it.
func pathWithin(home, path string) bool {
	resolvedHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return false
	}
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(resolvedHome, resolvedPath)
	if err != nil {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) &&
		!filepath.IsAbs(relative)
}

// removeHomeRuntimePair deletes the home's runtime pair - every entry in bin/
// and every libkrunfw file in lib/ - while leaving the per-version FFI cache
// and the runtime database alone. It is used only when resolution reports a
// partial pair, which the SDK installer refuses to replace.
func removeHomeRuntimePair(home string) error {
	for _, name := range []string{"bin", "lib"} {
		if err := refuseSymlinkedDirectory(filepath.Join(home, name)); err != nil {
			return err
		}
	}
	if err := removeEntriesExcept(filepath.Join(home, "bin"), func(string) bool { return true }); err != nil {
		return err
	}
	return removeEntriesExcept(
		filepath.Join(home, "lib"),
		func(name string) bool { return strings.HasPrefix(name, "libkrunfw") },
	)
}

// refuseSymlinkedDirectory rejects a pair directory that is not a real
// directory. Following it would delete entries outside the home.
func refuseSymlinkedDirectory(dir string) error {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory; refusing to remove through it", dir)
	}
	return nil
}

// removeEntriesExcept removes the entries of dir that keep selects, tolerating
// a missing dir.
func removeEntriesExcept(dir string, keep func(name string) bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read %s: %w", dir, err)
	}
	for _, entry := range entries {
		if !keep(entry.Name()) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %s: %w", filepath.Join(dir, entry.Name()), err)
		}
	}
	return nil
}
