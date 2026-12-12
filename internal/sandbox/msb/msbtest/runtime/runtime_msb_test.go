//go:build msb

package runtime

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/hostlock"
)

// TestSweepWithNoSandboxes pins that a sweep in an isolated home with nothing
// running is inert: it neither errors nor touches the SDK.
func TestSweepWithNoSandboxes(t *testing.T) {
	ready := isolatedRuntimeReady
	t.Cleanup(func() { isolatedRuntimeReady = ready })
	isolatedRuntimeReady = false

	if err := SweepIsolatedSandboxes(); err != nil {
		t.Fatalf("sweep: %v", err)
	}
}

// fakeSweepSandbox is a sweepSandbox that records its destruction.
type fakeSweepSandbox struct {
	name       string
	destroyErr error
	destroyed  bool
}

func (f *fakeSweepSandbox) Name() string { return f.name }

func (f *fakeSweepSandbox) Destroy(context.Context) error {
	f.destroyed = true
	return f.destroyErr
}

// TestSweepSandboxesDestroysEveryPage pins the sweep's page walk: every sandbox
// on every page is destroyed, and each page is requested with the cursor the
// previous page returned.
func TestSweepSandboxesDestroysEveryPage(t *testing.T) {
	first := &fakeSweepSandbox{name: "first"}
	second := &fakeSweepSandbox{name: "second"}
	nextCursor := "page-2"

	pages := []struct {
		sandboxes  []sweepSandbox
		nextCursor *string
	}{
		{sandboxes: []sweepSandbox{first}, nextCursor: &nextCursor},
		{sandboxes: []sweepSandbox{second}, nextCursor: nil},
	}
	var cursors []*string
	pageIndex := 0
	list := func(_ context.Context, cursor *string) ([]sweepSandbox, *string, error) {
		cursors = append(cursors, cursor)
		page := pages[pageIndex]
		pageIndex++
		return page.sandboxes, page.nextCursor, nil
	}

	if err := sweepSandboxes(list); err != nil {
		t.Fatalf("sweepSandboxes() error = %v", err)
	}
	if !first.destroyed || !second.destroyed {
		t.Errorf("destroyed = (%v, %v), want both sandboxes destroyed", first.destroyed, second.destroyed)
	}
	if len(cursors) != 2 || cursors[0] != nil || cursors[1] == nil || *cursors[1] != nextCursor {
		t.Errorf("list cursors = %v, want [nil, %q]", cursors, nextCursor)
	}
}

// TestSweepSandboxesReportsFailedDestroyAndKeepsSweeping pins the error
// aggregation: a sandbox that cannot be destroyed is named in the joined error
// and does not stop the sweep from destroying the sandboxes after it.
func TestSweepSandboxesReportsFailedDestroyAndKeepsSweeping(t *testing.T) {
	destroyErr := errors.New("destroy boom")
	wedged := &fakeSweepSandbox{name: "wedged", destroyErr: destroyErr}
	healthy := &fakeSweepSandbox{name: "healthy"}
	list := func(context.Context, *string) ([]sweepSandbox, *string, error) {
		return []sweepSandbox{wedged, healthy}, nil, nil
	}

	err := sweepSandboxes(list)
	if !errors.Is(err, destroyErr) {
		t.Fatalf("sweepSandboxes() error = %v, want it to wrap %v", err, destroyErr)
	}
	if !strings.Contains(err.Error(), "wedged") {
		t.Errorf("error %q does not name the sandbox it could not destroy", err)
	}
	if !healthy.destroyed {
		t.Error("a failed destroy stopped the sweep; later sandboxes must still be attempted")
	}
}

// TestSweepSandboxesReportsListFailure pins that a list failure aborts the sweep
// and is returned rather than swallowed.
func TestSweepSandboxesReportsListFailure(t *testing.T) {
	listErr := errors.New("list boom")
	list := func(context.Context, *string) ([]sweepSandbox, *string, error) {
		return nil, nil, listErr
	}

	if err := sweepSandboxes(list); !errors.Is(err, listErr) {
		t.Fatalf("sweepSandboxes() error = %v, want it to wrap %v", err, listErr)
	}
}

// TestInstallIsolatedRuntimeHomeSetsMSBHomeOnReuse pins that the reuse path
// points the SDK at the reused home. Setting only RuntimeConfig{Home: ...}
// would leave MSB_HOME at the real ~/.microsandbox, and sandbox creation — which
// resolves its storage root through MSB_HOME — would fail the "catalog ancestor
// permits path substitution" check on a reused home.
func TestInstallIsolatedRuntimeHomeSetsMSBHomeOnReuse(t *testing.T) {
	reuseDir := filepath.Join(t.TempDir(), msbHomeDirName)
	t.Setenv(reuseRuntimeHomeEnv, reuseDir)
	// Register MSB_HOME for restoration: it starts at the home TestMain
	// installed, and InstallIsolatedRuntimeHome overwrites it through setMSBHome.
	preserveMSBEnvironment(t)

	previousHome := isolatedRuntimeHome
	t.Cleanup(func() { isolatedRuntimeHome = previousHome })
	t.Cleanup(InstallIsolatedRuntimeHome())

	if got := os.Getenv("MSB_HOME"); got != reuseDir {
		t.Errorf("MSB_HOME = %q, want the reused home %q", got, reuseDir)
	}
	//testenv:allow asserts the store the isolated runtime home selects
	if got := os.Getenv("MSB_SECRET_STORE"); got != "file" {
		t.Errorf("MSB_SECRET_STORE = %q, want %q", got, "file")
	}
	if isolatedRuntimeHome != reuseDir {
		t.Errorf("isolatedRuntimeHome = %q, want %q", isolatedRuntimeHome, reuseDir)
	}
}

// TestInstallIsolatedRuntimeHomeAlignsConfigPaths pins the invariant the msb
// suite relies on: after installing the isolated home, configpaths.MSBHome() —
// from which the launcher's explicit local sandbox/volume destination is
// resolved — names that same home, so the adapter and the SDK's ambient
// MSB_HOME do not diverge. Both install paths are covered, because only the
// fresh path names the home itself and only the reuse path can record the two.
func TestInstallIsolatedRuntimeHomeAlignsConfigPaths(t *testing.T) {
	t.Run("fresh", func(t *testing.T) {
		// The default path takes no lock and creates its own home, so it is safe
		// even while the ambient AGENTS_SANDBOX_MSB_TEST_HOME of `make test-msb`
		// points elsewhere.
		t.Setenv(reuseRuntimeHomeEnv, "")
		installIsolatedRuntimeHomeAligningConfigPaths(t)
	})
	t.Run("reuse", func(t *testing.T) {
		// Point the reuse home at this test's own directory: with the ambient
		// AGENTS_SANDBOX_MSB_TEST_HOME set by `make test-msb`, the reuse branch
		// would otherwise block on the exclusive reuse lock the sibling msb
		// package's TestMain holds for its whole suite.
		reuseDir := filepath.Join(t.TempDir(), msbHomeDirName)
		t.Setenv(reuseRuntimeHomeEnv, reuseDir)
		installIsolatedRuntimeHomeAligningConfigPaths(t)
	})
}

// installIsolatedRuntimeHomeAligningConfigPaths installs the isolated home with
// the ambient environment already set up by the caller and asserts the alignment
// invariant, registering the MSB_HOME and isolatedRuntimeHome restoration.
func installIsolatedRuntimeHomeAligningConfigPaths(t *testing.T) {
	t.Helper()
	// Register MSB_HOME for restoration: it starts at the home TestMain
	// installed, and InstallIsolatedRuntimeHome overwrites it through setMSBHome.
	preserveMSBEnvironment(t)
	previousHome := isolatedRuntimeHome
	t.Cleanup(func() { isolatedRuntimeHome = previousHome })
	t.Cleanup(InstallIsolatedRuntimeHome())

	if got, want := configpaths.MSBHome(), IsolatedRuntimeHome(); got != want {
		t.Errorf("configpaths.MSBHome() = %q, want the isolated runtime home %q", got, want)
	}
}

// TestInstallIsolatedRuntimeHomeLocksReuseHome pins that a reused home is held
// under an exclusive lock for the run: two runs sharing a home serialize there
// instead of one run's sandbox sweep destroying the other's live VMs.
func TestInstallIsolatedRuntimeHomeLocksReuseHome(t *testing.T) {
	reuseDir := filepath.Join(t.TempDir(), msbHomeDirName)
	t.Setenv(reuseRuntimeHomeEnv, reuseDir)
	preserveMSBEnvironment(t)
	previousHome := isolatedRuntimeHome
	t.Cleanup(func() { isolatedRuntimeHome = previousHome })

	expectedLock := reuseLockPath(reuseDir)
	if canonical, evalErr := filepath.EvalSymlinks(reuseDir); evalErr == nil {
		expectedLock = reuseLockPath(canonical)
	}
	release := InstallIsolatedRuntimeHome()
	if !lockContended(t, expectedLock) {
		t.Error("the reuse lock is free while the run holds it, want it held")
	}
	release()
	if lockContended(t, expectedLock) {
		t.Error("the reuse lock is still held after release")
	}
}

// lockContended reports whether another open file description holds the lock at
// path.
func lockContended(t *testing.T, path string) bool {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open lock %s: %v", path, err)
	}
	defer f.Close()
	err = hostlock.ExclusiveNonBlocking(f)
	if err == nil {
		return false
	}
	if !hostlock.IsContention(err) {
		t.Fatalf("flock %s: %v", path, err)
	}
	return true
}

func TestParseMSBVersion(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		want    string
		wantErr bool
	}{
		{name: "plain", output: "msb 0.8.5\n", want: "0.8.5"},
		{name: "v prefix", output: "msb v0.8.5", want: "v0.8.5"},
		{name: "wrong tool", output: "agents-sandbox 1.0.0", wantErr: true},
		{name: "garbage version", output: "msb not-a-version", wantErr: true},
		{name: "empty", output: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseMSBVersion(tt.output)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseMSBVersion(%q) error = %v, wantErr %v", tt.output, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("parseMSBVersion(%q) = %q, want %q", tt.output, got, tt.want)
			}
		})
	}
}

func TestVersionsEqual(t *testing.T) {
	tests := []struct {
		name      string
		installed string
		required  string
		want      bool
		wantErr   bool
	}{
		{name: "equal", installed: "0.8.5", required: "0.8.5", want: true},
		{name: "v prefix equal", installed: "v0.8.5", required: "0.8.5", want: true},
		{name: "older", installed: "0.8.4", required: "0.8.5", want: false},
		{name: "newer", installed: "0.8.6", required: "0.8.5", want: false},
		{name: "invalid", installed: "nope", required: "0.8.5", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := versionsEqual(tt.installed, tt.required)
			if (err != nil) != tt.wantErr {
				t.Fatalf("versionsEqual(%q, %q) error = %v, wantErr %v", tt.installed, tt.required, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("versionsEqual(%q, %q) = %v, want %v", tt.installed, tt.required, got, tt.want)
			}
		})
	}
}

// preserveMSBEnvironment restores the SDK-affecting environment after a test,
// so a test that installs one home cannot leak overrides into the next.
func preserveMSBEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"MSB_HOME",
		"MSB_SECRET_STORE",
		"MSB_PATH",
		"MSB_LIBKRUNFW_PATH",
		"MSB_AGENTD_PATH",
		"MSB_CONFIG_PATH",
	} {
		previous, wasSet := os.LookupEnv(name)
		t.Cleanup(func() {
			if wasSet {
				//nolint:usetesting // restoring a possibly-unset variable is beyond t.Setenv's reach
				_ = os.Setenv(name, previous)
				return
			}
			_ = os.Unsetenv(name)
		})
	}
}

// versionOffset derives a version that differs from the SDK pin by delta patch
// releases, so fixtures stay mismatches when the pin changes.
func versionOffset(t *testing.T, delta int) string {
	t.Helper()
	current, err := semver.NewVersion(msbSdk.SDKVersion())
	if err != nil {
		t.Fatalf("parse SDK version %q: %v", msbSdk.SDKVersion(), err)
	}
	patch := int(current.Patch()) + delta
	minor := current.Minor()
	if patch < 0 {
		minor--
		patch = 0
	}
	return semver.New(current.Major(), minor, uint64(patch), "", "").String()
}

// writeRuntimePair creates a complete runtime pair fixture under home.
func writeRuntimePair(t *testing.T, home string) {
	t.Helper()
	msbPath, libraryPath := homeRuntimePairPaths(home)
	for _, path := range []string{msbPath, libraryPath} {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// homeRuntime is the pair a home-owned resolution reports.
func homeRuntime(home string) msbSdk.ResolvedRuntime {
	msbPath, libraryPath := homeRuntimePairPaths(home)
	return msbSdk.ResolvedRuntime{
		MSBPath:       msbPath,
		LibkrunfwPath: libraryPath,
		Origin:        msbSdk.RuntimeOriginHome,
	}
}

// installsHomePair is an install seam that writes a complete pair, as the real
// installer does, then reports it.
func installsHomePair(
	t *testing.T,
	home string,
) func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
	t.Helper()
	return func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
		writeRuntimePair(t, home)
		return homeRuntime(home), nil
	}
}

// resolveAbsentThenHome reports a missing runtime once (before install) and the
// home pair afterwards.
func resolveAbsentThenHome(home string) func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) {
	calls := 0
	return func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) {
		calls++
		if calls == 1 {
			return msbSdk.ResolvedRuntime{}, &msbSdk.Error{Kind: msbSdk.ErrRuntimeNotInstalled}
		}
		return homeRuntime(home), nil
	}
}

// stubRuntimeSeams replaces the SDK calls convergence makes and restores them
// after the test, so the package stays idempotent under -count>1.
func stubRuntimeSeams(t *testing.T,
	resolve func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error),
	probe func(context.Context, string) (string, error),
	install func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error),
) {
	t.Helper()
	previousResolve, previousProbe, previousInstall := resolveRuntime, probeRuntimeVersion, installRuntime
	t.Cleanup(func() {
		resolveRuntime, probeRuntimeVersion, installRuntime = previousResolve, previousProbe, previousInstall
	})
	resolveRuntime, probeRuntimeVersion, installRuntime = resolve, probe, install
}

// TestConvergeIsolatedRuntimeKeepsMatchingPair pins the reused-home fast path:
// a pair already at the pin is used as-is, with no download.
func TestConvergeIsolatedRuntimeKeepsMatchingPair(t *testing.T) {
	home := t.TempDir()
	writeRuntimePair(t, home)
	pin := msbSdk.SDKVersion()
	installCalls := 0
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) { return homeRuntime(home), nil },
		func(context.Context, string) (string, error) { return pin, nil },
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			installCalls++
			return homeRuntime(home), nil
		},
	)

	got, err := convergeIsolatedRuntime(context.Background(), home)
	if err != nil {
		t.Fatalf("convergeIsolatedRuntime() error = %v", err)
	}
	if got != pin {
		t.Errorf("convergeIsolatedRuntime() = %q, want %q", got, pin)
	}
	if installCalls != 0 {
		t.Errorf("install called %d times for a matching pair, want 0", installCalls)
	}
}

// TestConvergeIsolatedRuntimeReplacesMismatchedPair pins that a complete pair
// from another version is replaced by the SDK installer without deleting it
// first, and that the pin is returned.
func TestConvergeIsolatedRuntimeReplacesMismatchedPair(t *testing.T) {
	pin := msbSdk.SDKVersion()
	for name, installed := range map[string]string{
		"older": versionOffset(t, -1),
		"newer": versionOffset(t, 1),
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			writeRuntimePair(t, home)
			version := installed
			var forced bool
			var pairPresentAtInstall bool
			stubRuntimeSeams(
				t,
				func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) { return homeRuntime(home), nil },
				func(context.Context, string) (string, error) { return version, nil },
				func(_ context.Context, _ msbSdk.RuntimeConfig, options msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
					forced = options.Force
					msbPath, libraryPath := homeRuntimePairPaths(home)
					msbInfo, msbErr := os.Stat(msbPath)
					libInfo, libErr := os.Stat(libraryPath)
					pairPresentAtInstall = msbErr == nil && libErr == nil && msbInfo.Mode().IsRegular() &&
						libInfo.Mode().IsRegular()
					version = pin
					return homeRuntime(home), nil
				},
			)

			got, err := convergeIsolatedRuntime(context.Background(), home)
			if err != nil {
				t.Fatalf("convergeIsolatedRuntime() error = %v", err)
			}
			if got != pin {
				t.Errorf("convergeIsolatedRuntime() = %q, want %q", got, pin)
			}
			if !forced {
				t.Error("Force is false, want the installer to replace the pair")
			}
			if !pairPresentAtInstall {
				t.Error("the complete pair was deleted before install; Force replaces it in place")
			}
		})
	}
}

// TestConvergeIsolatedRuntimeRepairsUnreadableVersion pins that a binary whose
// version cannot be read is replaced rather than accepted.
func TestConvergeIsolatedRuntimeRepairsUnreadableVersion(t *testing.T) {
	home := t.TempDir()
	writeRuntimePair(t, home)
	pin := msbSdk.SDKVersion()
	probeCalls := 0
	installCalls := 0
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) { return homeRuntime(home), nil },
		func(context.Context, string) (string, error) {
			probeCalls++
			if probeCalls == 1 {
				return "", errors.New("version probe failed")
			}
			return pin, nil
		},
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			installCalls++
			return homeRuntime(home), nil
		},
	)

	if _, err := convergeIsolatedRuntime(context.Background(), home); err != nil {
		t.Fatalf("convergeIsolatedRuntime() error = %v", err)
	}
	if installCalls != 1 {
		t.Errorf("install called %d times, want 1", installCalls)
	}
}

// TestConvergeIsolatedRuntimeInstallsWhenAbsent pins the fresh-home path.
func TestConvergeIsolatedRuntimeInstallsWhenAbsent(t *testing.T) {
	home := t.TempDir()
	pin := msbSdk.SDKVersion()
	installCalls := 0
	stubRuntimeSeams(
		t,
		resolveAbsentThenHome(home),
		func(context.Context, string) (string, error) { return pin, nil },
		func(ctx context.Context, config msbSdk.RuntimeConfig, options msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			installCalls++
			return installsHomePair(t, home)(ctx, config, options)
		},
	)

	if _, err := convergeIsolatedRuntime(context.Background(), home); err != nil {
		t.Fatalf("convergeIsolatedRuntime() error = %v", err)
	}
	if installCalls != 1 {
		t.Errorf("install called %d times, want 1", installCalls)
	}
}

// TestConvergeIsolatedRuntimeClearsIncompletePair pins that stray files from an
// interrupted install are removed, because the SDK installer refuses to force a
// partial pair. The firmware has the wrong patch release, which the exact-path
// completeness check must still treat as incomplete.
func TestConvergeIsolatedRuntimeClearsIncompletePair(t *testing.T) {
	home := t.TempDir()
	msbPath, libraryPath := homeRuntimePairPaths(home)
	if err := os.MkdirAll(filepath.Join(home, "bin"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(msbPath, []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "lib"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "lib", "libkrunfw.so.5.6.0"), []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	incompleteErr := &msbSdk.Error{
		Kind:    msbSdk.ErrRuntimeIncomplete,
		Message: "expected both " + msbPath + " and " + libraryPath,
	}
	pin := msbSdk.SDKVersion()
	resolveCalls := 0
	var pairCleared bool
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) {
			resolveCalls++
			if resolveCalls == 1 {
				return msbSdk.ResolvedRuntime{}, incompleteErr
			}
			return homeRuntime(home), nil
		},
		func(context.Context, string) (string, error) { return pin, nil },
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			_, msbErr := os.Stat(msbPath)
			libEntries, libErr := os.ReadDir(filepath.Join(home, "lib"))
			pairCleared = os.IsNotExist(msbErr) && libErr == nil && len(libEntries) == 0
			writeRuntimePair(t, home)
			return homeRuntime(home), nil
		},
	)

	if _, err := convergeIsolatedRuntime(context.Background(), home); err != nil {
		t.Fatalf("convergeIsolatedRuntime() error = %v", err)
	}
	if !pairCleared {
		t.Error("the incomplete pair still exists when install runs, want it removed first")
	}
}

// TestConvergeIsolatedRuntimeRefusesIncompleteWhileHomeRemnantExists pins that a
// configured override's incomplete pair is reported even when the home holds a
// stray remnant, which must survive: the override is what resolution rejected.
func TestConvergeIsolatedRuntimeRefusesIncompleteWhileHomeRemnantExists(t *testing.T) {
	home := t.TempDir()
	remnant := filepath.Join(home, "bin", "msb")
	if err := os.MkdirAll(filepath.Dir(remnant), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(remnant, []byte("remnant"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "msb")
	incompleteErr := &msbSdk.Error{
		Kind:    msbSdk.ErrRuntimeIncomplete,
		Message: "expected both " + outside + " and " + filepath.Join(filepath.Dir(outside), "libkrunfw.so.5.6.1"),
	}
	installCalls := 0
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) {
			return msbSdk.ResolvedRuntime{}, incompleteErr
		},
		func(context.Context, string) (string, error) { return "", nil },
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			installCalls++
			return homeRuntime(home), nil
		},
	)

	_, err := convergeIsolatedRuntime(context.Background(), home)
	if !msbSdk.IsKind(err, msbSdk.ErrRuntimeIncomplete) {
		t.Fatalf("convergeIsolatedRuntime() error = %v, want ErrRuntimeIncomplete", err)
	}
	if installCalls != 0 {
		t.Errorf("install called %d times for a foreign incomplete pair, want 0", installCalls)
	}
	if _, statErr := os.Stat(remnant); statErr != nil {
		t.Errorf("the home remnant was removed: %v", statErr)
	}
}

// TestConvergeIsolatedRuntimeRefusesSymlinkedPairDirectory pins that the repair
// never follows a symlinked bin/ or lib/ out of the home.
func TestConvergeIsolatedRuntimeRefusesSymlinkedPairDirectory(t *testing.T) {
	home := t.TempDir()
	outsideBin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(outsideBin, 0o750); err != nil {
		t.Fatal(err)
	}
	outsideMSB := filepath.Join(outsideBin, "msb")
	if err := os.WriteFile(outsideMSB, []byte("outside"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideBin, filepath.Join(home, "bin")); err != nil {
		t.Fatal(err)
	}
	msbPath, libraryPath := homeRuntimePairPaths(home)
	incompleteErr := &msbSdk.Error{
		Kind:    msbSdk.ErrRuntimeIncomplete,
		Message: "expected both " + msbPath + " and " + libraryPath,
	}
	installCalls := 0
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) {
			return msbSdk.ResolvedRuntime{}, incompleteErr
		},
		func(context.Context, string) (string, error) { return "", nil },
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			installCalls++
			return homeRuntime(home), nil
		},
	)

	if _, err := convergeIsolatedRuntime(context.Background(), home); err == nil {
		t.Fatal("convergeIsolatedRuntime() error = nil, want a refusal to remove through a symlink")
	}
	if installCalls != 0 {
		t.Errorf("install called %d times, want 0", installCalls)
	}
	if _, err := os.Stat(outsideMSB); err != nil {
		t.Errorf("the symlink target was modified: %v", err)
	}
}

// TestConvergeIsolatedRuntimeVerifiesResolvedPairAfterInstall pins that the
// post-install check reads the pair ordinary SDK resolution selects, not the
// installer's return value: an override that still wins is a failure.
func TestConvergeIsolatedRuntimeVerifiesResolvedPairAfterInstall(t *testing.T) {
	home := t.TempDir()
	outside := filepath.Join(t.TempDir(), "msb")
	if err := os.WriteFile(outside, []byte("outside"), 0o755); err != nil {
		t.Fatal(err)
	}
	resolveCalls := 0
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) {
			resolveCalls++
			if resolveCalls == 1 {
				return msbSdk.ResolvedRuntime{}, &msbSdk.Error{Kind: msbSdk.ErrRuntimeNotInstalled}
			}
			return msbSdk.ResolvedRuntime{
				MSBPath:       outside,
				LibkrunfwPath: filepath.Join(filepath.Dir(outside), "libkrunfw.so"),
				Origin:        msbSdk.RuntimeOriginConfiguration,
			}, nil
		},
		func(context.Context, string) (string, error) { return msbSdk.SDKVersion(), nil },
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			return homeRuntime(home), nil
		},
	)

	_, err := convergeIsolatedRuntime(context.Background(), home)
	if err == nil {
		t.Fatal("convergeIsolatedRuntime() error = nil, want a post-install resolution failure")
	}
	if !strings.Contains(err.Error(), outside) {
		t.Errorf("error %q does not name the resolved pair %q", err, outside)
	}
}

// TestConvergeIsolatedRuntimeRefusesForeignOrigin pins that a runtime resolved
// outside the home is reported, never deleted, because re-installing the home
// cannot change what resolution prefers.
func TestConvergeIsolatedRuntimeRefusesForeignOrigin(t *testing.T) {
	home := t.TempDir()
	outside := filepath.Join(t.TempDir(), "msb")
	if err := os.WriteFile(outside, []byte("developer runtime"), 0o755); err != nil {
		t.Fatal(err)
	}
	installCalls := 0
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) {
			return msbSdk.ResolvedRuntime{
				MSBPath:       outside,
				LibkrunfwPath: filepath.Join(filepath.Dir(outside), "libkrunfw.so"),
				Origin:        msbSdk.RuntimeOriginConfiguration,
			}, nil
		},
		func(context.Context, string) (string, error) { return msbSdk.SDKVersion(), nil },
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			installCalls++
			return homeRuntime(home), nil
		},
	)

	_, err := convergeIsolatedRuntime(context.Background(), home)
	if err == nil {
		t.Fatal("convergeIsolatedRuntime() error = nil, want a foreign-origin error")
	}
	if !strings.Contains(err.Error(), outside) {
		t.Errorf("error %q does not name the foreign runtime %q", err, outside)
	}
	if installCalls != 0 {
		t.Errorf("install called %d times for a foreign origin, want 0", installCalls)
	}
	if _, statErr := os.Stat(outside); statErr != nil {
		t.Errorf("the foreign runtime was removed: %v", statErr)
	}
}

// TestConvergeIsolatedRuntimePropagatesResolveError pins that an unrelated
// resolution failure is not treated as a repairable mismatch.
func TestConvergeIsolatedRuntimePropagatesResolveError(t *testing.T) {
	home := t.TempDir()
	resolveErr := errors.New("resolve boom")
	installCalls := 0
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) {
			return msbSdk.ResolvedRuntime{}, resolveErr
		},
		func(context.Context, string) (string, error) { return "", nil },
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			installCalls++
			return homeRuntime(home), nil
		},
	)

	_, err := convergeIsolatedRuntime(context.Background(), home)
	if !errors.Is(err, resolveErr) {
		t.Fatalf("convergeIsolatedRuntime() error = %v, want %v", err, resolveErr)
	}
	if installCalls != 0 {
		t.Errorf("install called %d times after a resolve error, want 0", installCalls)
	}
}

// TestConvergeIsolatedRuntimeReportsInstallError pins that an install failure
// is returned with the home named.
func TestConvergeIsolatedRuntimeReportsInstallError(t *testing.T) {
	home := t.TempDir()
	installErr := errors.New("download failed")
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) {
			return msbSdk.ResolvedRuntime{}, &msbSdk.Error{Kind: msbSdk.ErrRuntimeNotInstalled}
		},
		func(context.Context, string) (string, error) { return "", nil },
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			return msbSdk.ResolvedRuntime{}, installErr
		},
	)

	_, err := convergeIsolatedRuntime(context.Background(), home)
	if !errors.Is(err, installErr) {
		t.Fatalf("convergeIsolatedRuntime() error = %v, want %v", err, installErr)
	}
	if !strings.Contains(err.Error(), home) {
		t.Errorf("error %q does not name the home %q", err, home)
	}
}

// TestConvergeIsolatedRuntimeReportsPostInstallMismatch pins the postcondition:
// a runtime that still does not report the pin is a failure naming both
// versions.
func TestConvergeIsolatedRuntimeReportsPostInstallMismatch(t *testing.T) {
	home := t.TempDir()
	writeRuntimePair(t, home)
	pin := msbSdk.SDKVersion()
	stubRuntimeSeams(t,
		resolveAbsentThenHome(home),
		func(context.Context, string) (string, error) { return versionOffset(t, -1), nil },
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			return homeRuntime(home), nil
		},
	)

	_, err := convergeIsolatedRuntime(context.Background(), home)
	if err == nil {
		t.Fatal("convergeIsolatedRuntime() error = nil, want a post-install mismatch error")
	}
	for _, want := range []string{home, versionOffset(t, -1), pin} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

// TestRemoveHomeRuntimePair pins the removal scope: everything under bin/ and
// only the libkrunfw files under lib/, so the per-version FFI cache survives.
func TestRemoveHomeRuntimePair(t *testing.T) {
	home := t.TempDir()
	files := []string{
		filepath.Join(home, "bin", "msb"),
		filepath.Join(home, "bin", "msb.stage-1"),
		filepath.Join(home, "lib", "libkrunfw.so"),
		filepath.Join(home, "lib", "libkrunfw.so.5.6.1"),
		filepath.Join(home, "lib", "v0.8.5", "libmsb.so"),
	}
	for _, path := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := removeHomeRuntimePair(home); err != nil {
		t.Fatalf("removeHomeRuntimePair() error = %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(home, "bin"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("bin/ still holds %d entries, want none", len(entries))
	}
	libEntries, err := os.ReadDir(filepath.Join(home, "lib"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range libEntries {
		if strings.HasPrefix(entry.Name(), "libkrunfw") {
			t.Errorf("lib/%s survives, want every libkrunfw file removed", entry.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(home, "lib", "v0.8.5", "libmsb.so")); err != nil {
		t.Errorf("the per-version FFI cache was removed: %v", err)
	}
}

func TestSetMSBHomeClearsRuntimeOverrides(t *testing.T) {
	preserveMSBEnvironment(t)
	for _, name := range []string{"MSB_PATH", "MSB_LIBKRUNFW_PATH", "MSB_AGENTD_PATH", "MSB_CONFIG_PATH"} {
		t.Setenv(name, "/somewhere/"+name)
	}

	setMSBHome(t.TempDir())

	for _, name := range []string{"MSB_PATH", "MSB_LIBKRUNFW_PATH", "MSB_AGENTD_PATH", "MSB_CONFIG_PATH"} {
		if value, ok := os.LookupEnv(name); ok {
			t.Errorf("%s = %q after setMSBHome, want it unset", name, value)
		}
	}
	if got := os.Getenv("MSB_HOME"); got == "" {
		t.Error("MSB_HOME is empty after setMSBHome")
	}
	if got := os.Getenv("MSB_SECRET_STORE"); got != "file" {
		t.Errorf("MSB_SECRET_STORE = %q, want file", got)
	}
}

func TestVersionBeforeConvergenceIsEmpty(t *testing.T) {
	previous := isolatedRuntimeConvergence.version
	t.Cleanup(func() { isolatedRuntimeConvergence.version = previous })
	isolatedRuntimeConvergence.version = ""
	if got := Version(); got != "" {
		t.Errorf("Version() = %q before convergence, want empty", got)
	}
}

// TestConvergeIsolatedRuntimeAnnouncesRepair pins that a repair is visible on a
// passing run, not only in a failure: the issue was a silent stale runtime.
func TestConvergeIsolatedRuntimeAnnouncesRepair(t *testing.T) {
	home := t.TempDir()
	writeRuntimePair(t, home)
	pin := msbSdk.SDKVersion()
	mismatch := versionOffset(t, -1)
	var notice bytes.Buffer
	previousWriter := runtimeRepairWriter
	t.Cleanup(func() { runtimeRepairWriter = previousWriter })
	runtimeRepairWriter = &notice
	probeCalls := 0
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) { return homeRuntime(home), nil },
		func(context.Context, string) (string, error) {
			probeCalls++
			if probeCalls == 1 {
				return mismatch, nil
			}
			return pin, nil
		},
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			return homeRuntime(home), nil
		},
	)

	if _, err := convergeIsolatedRuntime(context.Background(), home); err != nil {
		t.Fatalf("convergeIsolatedRuntime() error = %v", err)
	}
	for _, want := range []string{home, mismatch, pin} {
		if !strings.Contains(notice.String(), want) {
			t.Errorf("repair notice %q does not name %q", notice.String(), want)
		}
	}
}

// TestConvergeIsolatedRuntimeColdInstallIsSilent pins that a normal first
// install is not announced as a repair: only a mismatch or a partial pair is.
func TestConvergeIsolatedRuntimeColdInstallIsSilent(t *testing.T) {
	home := t.TempDir()
	pin := msbSdk.SDKVersion()
	var notice bytes.Buffer
	previousWriter := runtimeRepairWriter
	t.Cleanup(func() { runtimeRepairWriter = previousWriter })
	runtimeRepairWriter = &notice
	stubRuntimeSeams(t,
		resolveAbsentThenHome(home),
		func(context.Context, string) (string, error) { return pin, nil },
		installsHomePair(t, home),
	)

	if _, err := convergeIsolatedRuntime(context.Background(), home); err != nil {
		t.Fatalf("convergeIsolatedRuntime() error = %v", err)
	}
	if notice.Len() != 0 {
		t.Errorf("cold install wrote %q, want no repair notice", notice.String())
	}
}

// TestConvergeIsolatedRuntimeKeepsMatchingPairSilent pins that a matching
// reused home says nothing and probes exactly once.
func TestConvergeIsolatedRuntimeKeepsMatchingPairSilent(t *testing.T) {
	home := t.TempDir()
	writeRuntimePair(t, home)
	pin := msbSdk.SDKVersion()
	var notice bytes.Buffer
	previousWriter := runtimeRepairWriter
	t.Cleanup(func() { runtimeRepairWriter = previousWriter })
	runtimeRepairWriter = &notice
	probeCalls := 0
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) { return homeRuntime(home), nil },
		func(context.Context, string) (string, error) {
			probeCalls++
			return pin, nil
		},
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			return homeRuntime(home), nil
		},
	)

	if _, err := convergeIsolatedRuntime(context.Background(), home); err != nil {
		t.Fatalf("convergeIsolatedRuntime() error = %v", err)
	}
	if probeCalls != 1 {
		t.Errorf("probe called %d times for a matching pair, want 1", probeCalls)
	}
	if notice.Len() != 0 {
		t.Errorf("matching pair wrote %q, want no repair notice", notice.String())
	}
}

// TestConvergeIsolatedRuntimePropagatesIncompleteOverride pins that a partial
// pair selected by a configuration override is reported, not repaired by
// deleting the home's pair: re-installing cannot change what resolution prefers.
func TestConvergeIsolatedRuntimePropagatesIncompleteOverride(t *testing.T) {
	home := t.TempDir()
	installCalls := 0
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) {
			return msbSdk.ResolvedRuntime{}, &msbSdk.Error{
				Kind:    msbSdk.ErrRuntimeIncomplete,
				Message: "configured paths.msb has no matching libkrunfw",
			}
		},
		func(context.Context, string) (string, error) { return "", nil },
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			installCalls++
			return homeRuntime(home), nil
		},
	)

	_, err := convergeIsolatedRuntime(context.Background(), home)
	if err == nil {
		t.Fatal("convergeIsolatedRuntime() error = nil, want the incomplete-override error")
	}
	if !msbSdk.IsKind(err, msbSdk.ErrRuntimeIncomplete) {
		t.Errorf("error %v does not wrap ErrRuntimeIncomplete", err)
	}
	if installCalls != 0 {
		t.Errorf("install called %d times for a foreign incomplete pair, want 0", installCalls)
	}
}

// TestConvergeIsolatedRuntimeRejectsEmptyHome pins that the destructive repair
// path cannot run without a home, where its relative paths would target the CWD.
func TestConvergeIsolatedRuntimeRejectsEmptyHome(t *testing.T) {
	installCalls := 0
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) { return homeRuntime(""), nil },
		func(context.Context, string) (string, error) { return "", nil },
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			installCalls++
			return msbSdk.ResolvedRuntime{}, nil
		},
	)

	if _, err := convergeIsolatedRuntime(context.Background(), ""); err == nil {
		t.Fatal("convergeIsolatedRuntime with an empty home returned nil, want an error")
	}
	if installCalls != 0 {
		t.Errorf("install called %d times for an unset home, want 0", installCalls)
	}
}

// TestInstallIsolatedRuntimeHomeLocksCanonicalReuseHome pins that two aliases
// of one home share the canonical home's lock, so their convergences serialize.
func TestInstallIsolatedRuntimeHomeLocksCanonicalReuseHome(t *testing.T) {
	base := t.TempDir()
	canonical := filepath.Join(base, "real", msbHomeDirName)
	if err := os.MkdirAll(canonical, 0o750); err != nil {
		t.Fatal(err)
	}
	aliasDir := filepath.Join(base, "alias")
	if err := os.MkdirAll(aliasDir, 0o750); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(aliasDir, msbHomeDirName)
	if err := os.Symlink(canonical, alias); err != nil {
		t.Fatal(err)
	}
	preserveMSBEnvironment(t)
	previousHome := isolatedRuntimeHome
	t.Cleanup(func() { isolatedRuntimeHome = previousHome })
	t.Setenv(reuseRuntimeHomeEnv, alias)

	release := InstallIsolatedRuntimeHome()
	if got := IsolatedRuntimeHome(); got != alias {
		t.Errorf("IsolatedRuntimeHome() = %q, want the validated alias %q", got, alias)
	}
	canonicalLock := reuseLockPath(canonical)
	if resolvedCanonical, evalErr := filepath.EvalSymlinks(canonical); evalErr == nil {
		canonicalLock = reuseLockPath(resolvedCanonical)
	}
	if !lockContended(t, canonicalLock) {
		t.Error("the canonical home's lock is free while the alias run holds it")
	}
	if !lockContended(t, reuseLockPath(alias)) {
		t.Error("the alias home's lock is free while the alias run holds it")
	}
	release()
}

// writeOutsideFile creates a file outside any home and returns its path.
func writeOutsideFile(t *testing.T) string {
	t.Helper()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("outside"), 0o755); err != nil {
		t.Fatal(err)
	}
	return outside
}

// replacePairFileWithLink writes a complete pair, then replaces the pair file
// path selects with a link to target, keeping bin/ and lib/ real directories.
func replacePairFileWithLink(
	t *testing.T,
	home string,
	selectPairFile func(msbPath, libraryPath string) string,
	target func(home string) string,
) {
	t.Helper()
	writeRuntimePair(t, home)
	msbPath, libraryPath := homeRuntimePairPaths(home)
	linked := selectPairFile(msbPath, libraryPath)
	if err := os.Remove(linked); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target(home), linked); err != nil {
		t.Fatal(err)
	}
}

func msbPathOf(msbPath, _ string) string { return msbPath }

func libraryPathOf(_, libraryPath string) string { return libraryPath }

// symlinkedPairFileCase is one pair file linked out of the home: a name and the
// preparation that replaces that file with a link.
type symlinkedPairFileCase struct {
	name    string
	prepare func(t *testing.T, home string)
}

// symlinkedPairFileCases are the home's pair files linked to an external file,
// which must be refused. bin/ and lib/ stay real directories, so only the
// resolved file target betrays the escape.
func symlinkedPairFileCases() []symlinkedPairFileCase {
	linkMSBOutside := func(t *testing.T, home string) {
		replacePairFileWithLink(t, home, msbPathOf, func(string) string { return writeOutsideFile(t) })
	}
	linkLibraryOutside := func(t *testing.T, home string) {
		replacePairFileWithLink(t, home, libraryPathOf, func(string) string { return writeOutsideFile(t) })
	}
	return []symlinkedPairFileCase{
		{name: "msb binary to an external file", prepare: linkMSBOutside},
		{name: "firmware library to an external file", prepare: linkLibraryOutside},
	}
}

// TestConvergeIsolatedRuntimeRefusesSymlinkedPairFileOnReuse pins that a
// resolved pair whose files are links out of the home is refused before it is
// probed: the pair directories are real, so only the resolved target betrays it.
func TestConvergeIsolatedRuntimeRefusesSymlinkedPairFileOnReuse(t *testing.T) {
	for _, tc := range symlinkedPairFileCases() {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			tc.prepare(t, home)
			probes, installCalls := 0, 0
			stubRuntimeSeams(t,
				func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) { return homeRuntime(home), nil },
				func(context.Context, string) (string, error) {
					probes++
					return msbSdk.SDKVersion(), nil
				},
				func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
					installCalls++
					return homeRuntime(home), nil
				},
			)

			_, err := convergeIsolatedRuntime(context.Background(), home)
			if err == nil {
				t.Fatal("convergeIsolatedRuntime() error = nil, want a refusal of the linked pair file")
			}
			if probes != 0 {
				t.Errorf("the linked pair file was probed %d times, want 0", probes)
			}
			if installCalls != 0 {
				t.Errorf("install called %d times for a linked pair file, want 0", installCalls)
			}
		})
	}
}

// TestConvergeIsolatedRuntimeAcceptsPairFileLinkedInsideHome pins the other side
// of containment: a pair file that resolves inside the home is still a reuse.
func TestConvergeIsolatedRuntimeAcceptsPairFileLinkedInsideHome(t *testing.T) {
	home := t.TempDir()
	replacePairFileWithLink(t, home, msbPathOf, func(home string) string {
		internal := filepath.Join(home, "msb-target")
		if err := os.WriteFile(internal, []byte("fixture"), 0o755); err != nil {
			t.Fatal(err)
		}
		return internal
	})
	probes, installCalls := 0, 0
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) { return homeRuntime(home), nil },
		func(context.Context, string) (string, error) {
			probes++
			return msbSdk.SDKVersion(), nil
		},
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			installCalls++
			return homeRuntime(home), nil
		},
	)

	if _, err := convergeIsolatedRuntime(context.Background(), home); err != nil {
		t.Fatalf("convergeIsolatedRuntime() error = %v, want the home-internal link reused", err)
	}
	if probes != 1 {
		t.Errorf("probe called %d times, want 1", probes)
	}
	if installCalls != 0 {
		t.Errorf("install called %d times for a matching pair, want 0", installCalls)
	}
}

// TestConvergeIsolatedRuntimeRefusesDanglingPairFile pins that a pair file linked
// to a missing target resolves nowhere, so it is refused rather than probed.
func TestConvergeIsolatedRuntimeRefusesDanglingPairFile(t *testing.T) {
	home := t.TempDir()
	replacePairFileWithLink(t, home, msbPathOf, func(string) string {
		return filepath.Join(t.TempDir(), "missing")
	})
	probes, installCalls := 0, 0
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) { return homeRuntime(home), nil },
		func(context.Context, string) (string, error) {
			probes++
			return msbSdk.SDKVersion(), nil
		},
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			installCalls++
			return homeRuntime(home), nil
		},
	)

	if _, err := convergeIsolatedRuntime(context.Background(), home); err == nil {
		t.Fatal("convergeIsolatedRuntime() error = nil, want a refusal of the dangling pair file")
	}
	if probes != 0 {
		t.Errorf("the dangling pair file was probed %d times, want 0", probes)
	}
	if installCalls != 0 {
		t.Errorf("install called %d times for a dangling pair file, want 0", installCalls)
	}
}

// TestConvergeIsolatedRuntimeRefusesSymlinkedPairOnReuse pins that a resolved
// pair is not trusted through a symlinked pair directory either.
func TestConvergeIsolatedRuntimeRefusesSymlinkedPairOnReuse(t *testing.T) {
	home := t.TempDir()
	outsideBin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(outsideBin, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideBin, filepath.Join(home, "bin")); err != nil {
		t.Fatal(err)
	}
	installCalls := 0
	stubRuntimeSeams(t,
		func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error) { return homeRuntime(home), nil },
		func(context.Context, string) (string, error) { return msbSdk.SDKVersion(), nil },
		func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error) {
			installCalls++
			return homeRuntime(home), nil
		},
	)

	if _, err := convergeIsolatedRuntime(context.Background(), home); err == nil {
		t.Fatal("convergeIsolatedRuntime() error = nil, want a symlinked-directory refusal")
	}
	if installCalls != 0 {
		t.Errorf("install called %d times, want 0", installCalls)
	}
}

// TestProbeMSBVersionBoundsOutputWait pins the WaitDelay: a child that leaves
// stdout open must not extend the probe past cancellation for long.
func TestProbeMSBVersionBoundsOutputWait(t *testing.T) {
	script := filepath.Join(t.TempDir(), "msb")
	content := "#!/bin/sh\nsleep 30 &\nwait\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	if _, err := probeMSBVersion(ctx, script); err == nil {
		t.Fatal("probeMSBVersion() error = nil, want a cancelled probe")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("probeMSBVersion took %s after a 200ms deadline; WaitDelay is not bounding it", elapsed)
	}
}

// TestInstallIsolatedRuntimeHomeHandlesSymlinkedParent pins that a home whose
// parent is a symlink does not try to lock the same file twice and deadlock.
func TestInstallIsolatedRuntimeHomeHandlesSymlinkedParent(t *testing.T) {
	base := t.TempDir()
	realParent := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(realParent, msbHomeDirName), 0o750); err != nil {
		t.Fatal(err)
	}
	aliasParent := filepath.Join(base, "aliased")
	if err := os.Symlink(realParent, aliasParent); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(aliasParent, msbHomeDirName)
	preserveMSBEnvironment(t)
	previousHome := isolatedRuntimeHome
	t.Cleanup(func() { isolatedRuntimeHome = previousHome })
	t.Setenv(reuseRuntimeHomeEnv, alias)

	done := make(chan func(), 1)
	go func() { done <- InstallIsolatedRuntimeHome() }()
	select {
	case release := <-done:
		release()
	case <-time.After(5 * time.Second):
		t.Fatal("InstallIsolatedRuntimeHome blocked re-locking one file through a symlinked parent")
	}
	if got := IsolatedRuntimeHome(); got != alias {
		t.Errorf("IsolatedRuntimeHome() = %q, want the configured alias %q", got, alias)
	}
}
