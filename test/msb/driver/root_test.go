package driver

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/hostlock"
)

// TestSmokeRootStaysShortEnoughForSandboxSockets pins why the suite anchors its
// shared temp root at a short, fixed base instead of the host's TMPDIR:
// microsandbox derives its sandbox control-socket path from the private home
// under XDG_DATA_HOME (<root>/data/agents-sandbox/msb), and a long TMPDIR —
// macOS's default is ~49 bytes — pushes the derived path past a Unix socket's
// sun_path limit, failing every harness before its TUI with "sandbox runtime
// socket path is too long".
func TestSmokeRootStaysShortEnoughForSandboxSockets(t *testing.T) {
	// os.MkdirTemp appends nine random characters after the pattern.
	const mkdirTempSuffix = "123456789"
	root := filepath.Join(smokeRootBaseDefault, smokeRootPrefix+mkdirTempSuffix)
	if !RootFitsSandboxSocket(root) {
		t.Errorf(
			"the default suite root %q derives a %d-byte sandbox control-socket path, at or above the %d-byte sun_path limit; keep smokeRootBaseDefault, any %s override, and smokeRootPrefix short",
			root,
			len(MsbHomeUnderRoot(root))+sandboxSocketPathSuffix,
			sunPathLimit,
			smokeRootBaseEnv,
		)
	}
}

// The runtime home below a root plus the 52-byte socket suffix must stay under
// the platform's sun_path limit; the home adds 24 bytes to the root.
func TestRootFitsSandboxSocketUpToTheLongestRoot(t *testing.T) {
	longest := "/" + strings.Repeat("r", sunPathLimit-1-52-24-1)
	if !RootFitsSandboxSocket(longest) {
		t.Errorf("RootFitsSandboxSocket(%d bytes) = false, want true", len(longest))
	}
	if RootFitsSandboxSocket(longest + "r") {
		t.Errorf("RootFitsSandboxSocket(%d bytes) = true, want false", len(longest)+1)
	}
}

// shortTempDir creates a unique, symlink-resolved directory under
// smokeRootBaseDefault. Its path leaves room for a short child under the sandbox
// socket budget on macOS, where /tmp resolves to /private/tmp.
func shortTempDir(t *testing.T) string {
	t.Helper()
	// mkdtemp (the ResolveSuiteRoot seam) with no prefix under the short
	// smokeRootBaseDefault, not t.TempDir: t.TempDir's test-named path under
	// TMPDIR is too long for the socket budget.
	dir, err := mkdtemp(smokeRootBaseDefault, "")
	if err != nil {
		t.Fatalf("create short temp dir: %v", err)
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("resolve short temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// TestResolveSuiteRootReusesEnv pins the reuse escape hatch: a set
// SmokeRootReuseEnv reuses (and creates) that directory, while an unset one
// creates a fresh temp root, and a reused path whose derived socket would exceed
// the budget is rejected.
func TestResolveSuiteRootReusesEnv(t *testing.T) {
	shortRoot := shortTempDir(t)

	t.Setenv(SmokeRootReuseEnv, shortRoot)
	root, reused, release, err := ResolveSuiteRoot()
	if err != nil {
		t.Fatalf("ResolveSuiteRoot: %v", err)
	}
	if !reused || root != shortRoot {
		t.Errorf("ResolveSuiteRoot = (%q, %v), want (%q, true)", root, reused, shortRoot)
	}
	if release == nil {
		t.Error("ResolveSuiteRoot returned no lock release for a reused root")
	} else {
		t.Cleanup(release)
	}

	tooLongBase, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve long-root fixture base: %v", err)
	}
	tooLongRoot := filepath.Join(tooLongBase, strings.Repeat("x", sunPathLimit))
	t.Setenv(SmokeRootReuseEnv, tooLongRoot)
	if _, reused, _, err := ResolveSuiteRoot(); err == nil {
		t.Error("ResolveSuiteRoot = nil error, want a too-long reuse path rejected")
	} else if reused {
		t.Error("ResolveSuiteRoot reported a rejected reuse path as reused")
	} else if want := fmt.Sprintf("%d-byte", len(MsbHomeUnderRoot(tooLongRoot))+sandboxSocketPathSuffix); !strings.Contains(err.Error(), want) {
		t.Errorf("ResolveSuiteRoot error %q does not report the derived path length %q", err, want)
	}

	t.Setenv(SmokeRootReuseEnv, "")
	root, reused, release, err = ResolveSuiteRoot()
	if err != nil {
		t.Fatalf("ResolveSuiteRoot: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if release != nil {
		t.Error("ResolveSuiteRoot returned a lock release for a fresh root, want nil")
	}
	if reused || root == "" {
		t.Errorf("ResolveSuiteRoot = (%q, %v), want a fresh, non-reused root", root, reused)
	}
}

func TestResolveSuiteRootRejectsRootsInsideACheckout(t *testing.T) {
	base := shortTempDir(t)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if err := os.MkdirAll(filepath.Join(base, ".git"), 0o750); err != nil {
		t.Fatal(err)
	}

	reuseRoot := filepath.Join(base, "reuse")
	t.Setenv(SmokeRootReuseEnv, reuseRoot)
	if _, reused, release, err := ResolveSuiteRoot(); err == nil ||
		!strings.Contains(err.Error(), "inside a Git repository") {
		t.Fatalf(
			"ResolveSuiteRoot reused checkout path: reused=%t release-present=%t error=%v",
			reused,
			release != nil,
			err,
		)
	} else if reused ||
		release != nil {
		t.Fatalf("rejected reuse root returned reused=%t release-present=%t", reused, release != nil)
	}
	if _, err := os.Stat(reuseRoot); !os.IsNotExist(err) {
		t.Errorf("rejected reuse root was created inside the checkout (stat error %v)", err)
	}
	bareRoot := filepath.Join(base, "b.git")
	if err := os.MkdirAll(bareRoot, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bareRoot, "config"), []byte("[core]\n\tbare = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bareRoot, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bareIdentity, err := git.ResolveIdentity(bareRoot)
	if err != nil {
		t.Fatalf("ResolveIdentity(%q): %v", bareRoot, err)
	}
	if !bareIdentity.Bare || bareIdentity.WorktreeRoot == "" {
		t.Fatalf("bare identity = %+v, want Bare and a non-empty WorktreeRoot", bareIdentity)
	}
	t.Setenv(SmokeRootReuseEnv, bareRoot)
	if _, reused, release, err := ResolveSuiteRoot(); err == nil ||
		!strings.Contains(err.Error(), "inside a Git repository") {
		t.Fatalf(
			"ResolveSuiteRoot bare checkout path: reused=%t release-present=%t error=%v",
			reused,
			release != nil,
			err,
		)
	} else if reused ||
		release != nil {
		t.Fatalf("rejected bare root returned reused=%t release-present=%t", reused, release != nil)
	}

	originalMkdtemp := mkdtemp
	called := false
	mkdtemp = func(rootBase, _ string) (string, error) {
		called = true
		created := filepath.Join(rootBase, "fresh")
		return created, os.Mkdir(created, 0o750)
	}
	t.Cleanup(func() { mkdtemp = originalMkdtemp })
	t.Setenv(SmokeRootReuseEnv, "")
	t.Setenv(smokeRootBaseEnv, base)
	if _, reused, release, err := ResolveSuiteRoot(); err == nil ||
		!strings.Contains(err.Error(), "inside a Git repository") {
		t.Fatalf(
			"ResolveSuiteRoot fresh checkout path: reused=%t release-present=%t error=%v",
			reused,
			release != nil,
			err,
		)
	} else if reused ||
		release != nil {
		t.Fatalf("rejected fresh root returned reused=%t release-present=%t", reused, release != nil)
	}
	if called {
		t.Error("fresh suite root was created below a Git repository before rejection")
	}
}

func TestResolveSuiteRootRejectsUnresolvedGitMetadata(t *testing.T) {
	root := shortTempDir(t)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	gitPointer := filepath.Join(root, ".git")
	if err := os.WriteFile(gitPointer, []byte("not a gitdir\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reuseRoot := filepath.Join(root, "cache")
	t.Setenv(SmokeRootReuseEnv, reuseRoot)

	if _, reused, release, err := ResolveSuiteRoot(); err == nil ||
		!strings.Contains(err.Error(), "unresolved Git metadata") {
		t.Fatalf("ResolveSuiteRoot accepted unresolved Git metadata: reused=%t release-present=%t error=%v",
			reused, release != nil, err)
	}
	if _, err := os.Stat(reuseRoot); !os.IsNotExist(err) {
		t.Errorf("rejected reuse root was created beside unresolved Git metadata (stat error %v)", err)
	}
}

func TestResolveSuiteRootRejectsFileAndLoopRoots(t *testing.T) {
	base := shortTempDir(t)
	fileRoot := filepath.Join(base, "f")
	if err := os.WriteFile(fileRoot, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	loopRoot := filepath.Join(base, "l")
	if err := os.Symlink("l", loopRoot); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name        string
		root        string
		wantMessage string
	}{
		{name: "file", root: fileRoot, wantMessage: "is not a directory"},
		{
			name:        "symlink loop",
			root:        loopRoot,
			wantMessage: "resolve reuse root symlinks",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(SmokeRootReuseEnv, test.root)
			if _, reused, release, err := ResolveSuiteRoot(); err == nil {
				t.Fatal("ResolveSuiteRoot accepted an invalid root")
			} else {
				if reused || release != nil {
					t.Errorf("rejected root returned reused=%t release-present=%t", reused, release != nil)
				}
				if !strings.Contains(err.Error(), test.wantMessage) {
					t.Errorf("ResolveSuiteRoot error = %v, want %q", err, test.wantMessage)
				}
				if test.name == "symlink loop" && errors.Unwrap(err) == nil {
					t.Errorf("ResolveSuiteRoot error = %v, want symlink-resolution cause preserved", err)
				}
			}
		})
	}
}

func TestResolveSuiteRootRejectsACreatedRootInsideARepository(t *testing.T) {
	base := shortTempDir(t)
	checkout := filepath.Join(base, "repo")
	if err := os.MkdirAll(filepath.Join(checkout, ".git"), 0o750); err != nil {
		t.Fatal(err)
	}
	createdRoot := filepath.Join(checkout, "smoke")
	if err := os.Mkdir(createdRoot, 0o750); err != nil {
		t.Fatal(err)
	}
	originalMkdtemp := mkdtemp
	mkdtemp = func(string, string) (string, error) { return createdRoot, nil }
	t.Cleanup(func() {
		mkdtemp = originalMkdtemp
		_ = os.RemoveAll(createdRoot)
	})
	t.Setenv(SmokeRootReuseEnv, "")
	t.Setenv(smokeRootBaseEnv, base)

	_, reused, release, err := ResolveSuiteRoot()
	if err == nil || !strings.Contains(err.Error(), "inside a Git repository") {
		t.Fatalf("ResolveSuiteRoot error = %v, want the created repository root refused", err)
	}
	if reused || release != nil {
		t.Errorf("rejected root returned reused=%t release-present=%t", reused, release != nil)
	}
	if _, statErr := os.Stat(createdRoot); !os.IsNotExist(statErr) {
		t.Errorf("rejected created root remains (stat error %v)", statErr)
	}
}

func TestResolveSuiteRootReportsFreshRootSymlinkResolutionFailure(t *testing.T) {
	base := shortTempDir(t)
	createdRoot := filepath.Join(base, "loop")
	if err := os.Symlink("loop", createdRoot); err != nil {
		t.Fatal(err)
	}
	originalMkdtemp := mkdtemp
	mkdtemp = func(string, string) (string, error) { return createdRoot, nil }
	t.Cleanup(func() { mkdtemp = originalMkdtemp })
	t.Setenv(SmokeRootReuseEnv, "")
	t.Setenv(smokeRootBaseEnv, base)

	_, reused, release, err := ResolveSuiteRoot()
	if err == nil || !strings.Contains(err.Error(), "resolve suite root symlinks") || errors.Unwrap(err) == nil {
		t.Fatalf("ResolveSuiteRoot error = %v, want wrapped symlink-resolution context", err)
	}
	if reused || release != nil {
		t.Errorf("rejected root returned reused=%t release-present=%t", reused, release != nil)
	}
	if _, statErr := os.Lstat(createdRoot); !os.IsNotExist(statErr) {
		t.Errorf("failed fresh root remains after resolution failure (lstat error %v)", statErr)
	}
}

func TestResolveSuiteRootPreservesGitDirectoryResolutionFailure(t *testing.T) {
	root := shortTempDir(t)
	gitPointer := "gitdir: " + filepath.Join(root, "missing.git") + "\n"
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte(gitPointer), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(SmokeRootReuseEnv, root)

	_, reused, release, err := ResolveSuiteRoot()
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "resolve suite root identity from") {
		t.Errorf("ResolveSuiteRoot error = %v, want the missing git-dir cause preserved", err)
	}
	if reused || release != nil {
		t.Errorf("rejected root returned reused=%t release-present=%t", reused, release != nil)
	}
}

func TestResolveSuiteRootCreatesPrivateReuseRoot(t *testing.T) {
	base := shortTempDir(t)
	setUmaskForTest(t, 0)
	reuseRoot := filepath.Join(base, "reuse")
	t.Setenv(SmokeRootReuseEnv, reuseRoot)

	root, reused, release, err := ResolveSuiteRoot()
	if err != nil {
		t.Fatalf("ResolveSuiteRoot: %v", err)
	}
	if release != nil {
		t.Cleanup(release)
	}
	if !reused || root != reuseRoot {
		t.Fatalf("ResolveSuiteRoot = (%q, reused=%t), want (%q, true)", root, reused, reuseRoot)
	}
	info, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o750 {
		t.Errorf("reuse root mode = %#o, want %#o", got, os.FileMode(0o750))
	}
}

func TestRejectGitMetadataReportsTheNearestAncestor(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("unresolved"), 0o600); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root, "nested", "child")
	if err := os.MkdirAll(directory, 0o750); err != nil {
		t.Fatal(err)
	}
	errFound := errors.New("metadata found")

	var got string
	err := rejectGitMetadata(directory, func(metadataDirectory string) error {
		got = metadataDirectory
		return errFound
	})
	if !errors.Is(err, errFound) || got != root {
		t.Errorf("rejectGitMetadata = (%v, reported %q), want the found error for nearest ancestor %q", err, got, root)
	}
}

func TestRejectGitMetadataIgnoresNonDirectoryAncestors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := rejectGitMetadata(filepath.Join(file, "child"), func(metadataDirectory string) error {
		return fmt.Errorf("unexpected metadata at %s", metadataDirectory)
	})
	if err != nil {
		t.Errorf("rejectGitMetadata below a file = %v, want no entry and no error", err)
	}
}

func TestRejectGitMetadataReportsAnUninspectableAncestor(t *testing.T) {
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(locked, 0o750); err != nil {
		t.Fatal(err)
	}
	lockDirectoryForTest(t, locked, 0o000)

	err := rejectGitMetadata(filepath.Join(locked, "child"), func(metadataDirectory string) error {
		return fmt.Errorf("unexpected metadata at %s", metadataDirectory)
	})
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), "inspect Git metadata") {
		t.Errorf("rejectGitMetadata error = %v, want the wrapped inspection failure", err)
	}
}

func TestCanonicalSuiteRootPathReportsUnresolvableAndUninspectablePaths(t *testing.T) {
	base := t.TempDir()
	dangling := filepath.Join(base, "dangling")
	if err := os.Symlink(filepath.Join(base, "missing"), dangling); err != nil {
		t.Fatal(err)
	}
	if _, err := canonicalSuiteRootPath(dangling); !errors.Is(err, fs.ErrNotExist) ||
		!strings.Contains(err.Error(), "resolve existing path") {
		t.Errorf("dangling symlink error = %v, want the wrapped resolution failure", err)
	}

	locked := filepath.Join(base, "locked")
	if err := os.Mkdir(locked, 0o750); err != nil {
		t.Fatal(err)
	}
	lockDirectoryForTest(t, locked, 0o000)
	if _, err := canonicalSuiteRootPath(filepath.Join(locked, "root")); !errors.Is(err, fs.ErrPermission) ||
		!strings.Contains(err.Error(), "inspect suite root path") {
		t.Errorf("uninspectable root error = %v, want the wrapped inspection failure", err)
	}
	if err := validateSuiteRootOutsideCheckout(filepath.Join(locked, "root")); !errors.Is(err, fs.ErrPermission) ||
		!strings.Contains(err.Error(), "inspect suite root ancestor") {
		t.Errorf("uninspectable ancestor error = %v, want the wrapped inspection failure", err)
	}
}

func TestResolveSuiteRootCanonicalizesReusedRootSymlinks(t *testing.T) {
	checkout := shortTempDir(t)
	t.Cleanup(func() { _ = os.RemoveAll(checkout) })
	if err := os.MkdirAll(filepath.Join(checkout, ".git"), 0o750); err != nil {
		t.Fatal(err)
	}
	target := shortTempDir(t)
	t.Cleanup(func() { _ = os.RemoveAll(target) })
	alias := filepath.Join(checkout, "c")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}

	wantRoot := filepath.Join(target, "a", "b")
	t.Setenv(SmokeRootReuseEnv, filepath.Join(alias, "a", "b"))
	root, reused, release, err := ResolveSuiteRoot()
	if err != nil {
		t.Fatalf("ResolveSuiteRoot: %v", err)
	}
	t.Cleanup(release)
	if !reused || root != wantRoot {
		t.Errorf("ResolveSuiteRoot = (%q, reused=%t), want canonical root %q", root, reused, wantRoot)
	}
}

// TestSmokeRootBaseOverride pins that AGENTS_SANDBOX_MSB_ROOT_BASE moves a fresh
// suite root, so a host whose /tmp is a RAM-backed tmpfs can create roots on a
// disk-backed base. The mkdtemp seam keeps the returned root short enough for the
// socket budget regardless of the (necessarily short) base's own length.
func TestSmokeRootBaseOverride(t *testing.T) {
	base := shortTempDir(t)
	originalMkdtemp := mkdtemp
	t.Cleanup(func() { mkdtemp = originalMkdtemp })
	var gotBase, gotPrefix string
	var created string
	mkdtemp = func(base, prefix string) (string, error) {
		gotBase, gotPrefix = base, prefix
		created = filepath.Join(base, "root")
		return created, os.Mkdir(created, 0o750)
	}
	t.Cleanup(func() { _ = os.RemoveAll(created) })
	t.Setenv(SmokeRootReuseEnv, "")
	t.Setenv(smokeRootBaseEnv, base)

	root, reused, release, err := ResolveSuiteRoot()
	if err != nil {
		t.Fatalf("ResolveSuiteRoot: %v", err)
	}
	if release != nil {
		t.Error("ResolveSuiteRoot returned a lock release for a fresh root, want nil")
	}
	if reused {
		t.Error("ResolveSuiteRoot reused a root with the reuse env unset")
	}
	if gotBase != base {
		t.Errorf("ResolveSuiteRoot created under base %q, want the override %q", gotBase, base)
	}
	if gotPrefix != smokeRootPrefix {
		t.Errorf("ResolveSuiteRoot created with prefix %q, want %q", gotPrefix, smokeRootPrefix)
	}
	if want := filepath.Join(base, "root"); root != want {
		t.Errorf("ResolveSuiteRoot root = %q, want %q", root, want)
	}
}

// TestSmokeRootBaseOverrideRejectsLongBase pins that a base which cannot fit the
// socket budget is reported at resolution, not left to fail a harness later.
func TestSmokeRootBaseOverrideRejectsLongBase(t *testing.T) {
	longBase := filepath.Join(t.TempDir(), strings.Repeat("x", sunPathLimit))
	if err := os.MkdirAll(longBase, 0o750); err != nil {
		t.Fatal(err)
	}
	t.Setenv(SmokeRootReuseEnv, "")
	t.Setenv(smokeRootBaseEnv, longBase)

	root, reused, release, err := ResolveSuiteRoot()
	if err == nil {
		t.Fatal("ResolveSuiteRoot = nil error, want a too-long base rejected")
	}
	if !strings.Contains(err.Error(), smokeRootBaseEnv) {
		t.Errorf("ResolveSuiteRoot error %q, want it to name %s", err, smokeRootBaseEnv)
	}
	if root != "" || reused || release != nil {
		t.Errorf("ResolveSuiteRoot = (%q, %v, release %v), want zero values on failure", root, reused, release != nil)
	}
}

// TestResolveSuiteRootMakesTheReuseRootAbsolute pins that a relative reuse root
// is resolved before use: the image prebuild runs the launcher with the project
// directory as its working directory, so a relative smokeBinary path would look
// for the binary beneath the project dir instead of where it was built.
func TestResolveSuiteRootMakesTheReuseRootAbsolute(t *testing.T) {
	workDir := shortTempDir(t)
	t.Chdir(workDir)

	t.Setenv(SmokeRootReuseEnv, "r")
	root, reused, release, err := ResolveSuiteRoot()
	if err != nil {
		t.Fatalf("ResolveSuiteRoot: %v", err)
	}
	t.Cleanup(release)
	if !reused {
		t.Fatal("ResolveSuiteRoot did not reuse the configured root")
	}
	if !filepath.IsAbs(root) {
		t.Errorf("ResolveSuiteRoot root = %q, want an absolute path", root)
	}
	if want := filepath.Join(workDir, "r"); root != want {
		t.Errorf("ResolveSuiteRoot root = %q, want %q", root, want)
	}
}

// TestResolveSuiteRootLocksTheReuseRoot pins that a reused root is held under an
// exclusive lock for the run's lifetime: two runs sharing a root serialize there
// instead of one run's sandbox sweep destroying the other's live VMs.
func TestResolveSuiteRootLocksTheReuseRoot(t *testing.T) {
	shortRoot := shortTempDir(t)
	t.Setenv(SmokeRootReuseEnv, shortRoot)

	_, reused, release, err := ResolveSuiteRoot()
	if err != nil {
		t.Fatalf("ResolveSuiteRoot: %v", err)
	}
	if !reused {
		t.Fatal("ResolveSuiteRoot did not reuse the configured root")
	}
	if release == nil {
		t.Fatal("ResolveSuiteRoot returned no lock release for a reused root")
	}

	if !lockContended(t, ReuseLockPath(shortRoot)) {
		t.Error("the reuse lock is free while the run holds it, want it held")
	}
	release()
	if lockContended(t, ReuseLockPath(shortRoot)) {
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

// TestResolveSuiteRootReportsTheAbsFailure pins that a reuse root that cannot be
// resolved against the working directory (a deleted CWD) is reported, not
// mistaken for a successful reuse.
func TestResolveSuiteRootReportsTheAbsFailure(t *testing.T) {
	originalAbsPath := absPath
	t.Cleanup(func() { absPath = originalAbsPath })
	absPath = func(string) (string, error) { return "", syscall.ENOENT }

	t.Setenv(SmokeRootReuseEnv, "r")
	_, reused, release, err := ResolveSuiteRoot()
	if err == nil {
		t.Fatal("ResolveSuiteRoot = nil error, want the resolution failure reported")
	}
	if !errors.Is(err, syscall.ENOENT) {
		t.Errorf("ResolveSuiteRoot error %q, want it to wrap the filesystem cause ENOENT", err)
	}
	if !strings.Contains(err.Error(), "resolve reuse root") {
		t.Errorf("ResolveSuiteRoot error %q, want it to name the reuse-root resolution", err)
	}
	if reused || release != nil {
		t.Errorf("ResolveSuiteRoot = (reused %v, release %v), want neither on failure", reused, release != nil)
	}
}

// TestResolveSuiteRootReportsTheLockFailure pins that a reuse root whose lock
// cannot be taken is reported, not returned as a locked reuse root with a nil
// release.
func TestResolveSuiteRootReportsTheLockFailure(t *testing.T) {
	shortRoot := shortTempDir(t)
	// A directory where the lock file belongs makes the lock open fail.
	lockPath := ReuseLockPath(shortRoot)
	if err := os.MkdirAll(lockPath, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(lockPath) })

	t.Setenv(SmokeRootReuseEnv, shortRoot)
	_, reused, release, err := ResolveSuiteRoot()
	if err == nil {
		t.Fatal("ResolveSuiteRoot = nil error, want the lock failure reported")
	}
	if !errors.Is(err, syscall.EISDIR) {
		t.Errorf("ResolveSuiteRoot error %q, want it to wrap the filesystem cause EISDIR", err)
	}
	if !strings.Contains(err.Error(), "lock reuse root") {
		t.Errorf("ResolveSuiteRoot error %q, want it to name the reuse-root lock", err)
	}
	if reused || release != nil {
		t.Errorf("ResolveSuiteRoot = (reused %v, release %v), want neither on failure", reused, release != nil)
	}
}

// TestResolveSuiteRootReportsCreateFailures pins both failure surfaces: a reuse
// root that cannot be created (a file where its parent must be), and a temp root
// that cannot be created. Each error preserves the filesystem cause and names
// the surface, so a run reports why it failed.
func TestResolveSuiteRootReportsCreateFailures(t *testing.T) {
	t.Run("reuse root cannot be created", func(t *testing.T) {
		// A file where the reuse root's parent must be makes MkdirAll fail; the
		// path stays short so it passes the sun_path budget check first.
		blocker := filepath.Join(shortTempDir(t), "f")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}

		t.Setenv(SmokeRootReuseEnv, filepath.Join(blocker, "c"))
		_, reused, release, err := ResolveSuiteRoot()
		if err == nil {
			t.Fatal("ResolveSuiteRoot = nil error, want the create failure reported")
		}
		if !errors.Is(err, syscall.ENOTDIR) {
			t.Errorf("ResolveSuiteRoot error %q, want it to wrap the filesystem cause ENOTDIR", err)
		}
		if !strings.Contains(err.Error(), "create reuse root") {
			t.Errorf("ResolveSuiteRoot error %q, want it to name the reuse-root creation", err)
		}
		if reused || release != nil {
			t.Errorf("ResolveSuiteRoot = (reused %v, release %v), want neither on failure", reused, release != nil)
		}
	})

	t.Run("temp root cannot be created", func(t *testing.T) {
		originalMkdtemp := mkdtemp
		t.Cleanup(func() { mkdtemp = originalMkdtemp })
		mkdtemp = func(string, string) (string, error) { return "", syscall.ENOSPC }

		t.Setenv(SmokeRootReuseEnv, "")
		_, reused, release, err := ResolveSuiteRoot()
		if err == nil {
			t.Fatal("ResolveSuiteRoot = nil error, want the temp-root failure reported")
		}
		if !errors.Is(err, syscall.ENOSPC) {
			t.Errorf("ResolveSuiteRoot error %q, want it to wrap the filesystem cause ENOSPC", err)
		}
		if reused || release != nil {
			t.Errorf("ResolveSuiteRoot = (reused %v, release %v), want neither on failure", reused, release != nil)
		}
	})
}

// TestRootFitsSandboxSocketBoundary pins the strict boundary of the sun_path
// budget predicate: a root whose derived control-socket path is one byte short
// of the limit fits, and one whose path reaches the limit does not.
func TestRootFitsSandboxSocketBoundary(t *testing.T) {
	// MsbHomeUnderRoot appends a fixed suffix to root, and the derived socket
	// path adds sandboxSocketPathSuffix; `len(appended)` isolates the suffix
	// length for the boundary computation.
	appended := len(MsbHomeUnderRoot("x")) - len("x")
	fitsLen := sunPathLimit - sandboxSocketPathSuffix - appended - 1
	rootOfLength := func(n int) string { return "/" + strings.Repeat("a", n-1) }

	if !RootFitsSandboxSocket(rootOfLength(fitsLen)) {
		t.Errorf("RootFitsSandboxSocket rejected a %d-byte root, want the tightest fitting root accepted", fitsLen)
	}
	if RootFitsSandboxSocket(rootOfLength(fitsLen + 1)) {
		t.Errorf("RootFitsSandboxSocket accepted a %d-byte root, want one reaching the limit rejected", fitsLen+1)
	}
}

// TestHarnessConcurrencyForFreeMemory pins the memory-derived parallel-harness
// count when the CPU count is unknown: as many smoke VMs as fit after the host
// reserve, floored, and never fewer than one.
func TestHarnessConcurrencyForFreeMemory(t *testing.T) {
	perVM := SmokeWorkingSetMiB
	tests := []struct {
		name    string
		freeMiB int
		want    int
	}{
		{"plenty of headroom", 32 * 1024, (32*1024 - HarnessHostReserveMiB) / perVM},
		{"exactly the reserve", HarnessHostReserveMiB, 1},
		{"below the reserve", 512, 1},
		{"one smoke VM fits", HarnessHostReserveMiB + perVM, 1},
		{"a partial VM does not round up", HarnessHostReserveMiB + 3*perVM + perVM - 1, 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := HarnessConcurrencyFor(ConcurrencyInput{FreeMiB: tc.freeMiB}); got != tc.want {
				t.Errorf("HarnessConcurrencyFor(free=%d) = %d, want %d", tc.freeMiB, got, tc.want)
			}
		})
	}
}

// TestHarnessConcurrencyForCPULoad pins the CPU bound: the count is the CPUs
// left after the 1-minute load, divided by cpusPerHarness, never below one, and
// it wins only when it is smaller than the memory bound.
func TestHarnessConcurrencyForCPULoad(t *testing.T) {
	plenty := 64 * 1024 // memory is not the bound here
	tests := []struct {
		name  string
		cpus  int
		load1 float64
		want  int
	}{
		{"an idle host uses every CPU", 24, 0, 12},
		{"half the CPUs busy", 24, 12, 6},
		{"most CPUs busy", 24, 14, 5},
		{"a fractional load rounds up", 24, 13.1, 5},
		{"a fully loaded host floors at one", 24, 24, 1},
		{"an overloaded host floors at one", 24, 40, 1},
		{"a single idle CPU floors at one", 1, 0, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := HarnessConcurrencyFor(ConcurrencyInput{FreeMiB: plenty, CPUs: tc.cpus, Load1: tc.load1})
			if got != tc.want {
				t.Errorf("HarnessConcurrencyFor(cpus=%d, load=%v) = %d, want %d", tc.cpus, tc.load1, got, tc.want)
			}
		})
	}
	// An unknown CPU count falls back to the memory bound.
	if got, want := HarnessConcurrencyFor(
		ConcurrencyInput{FreeMiB: plenty},
	), harnessConcurrencyByMemory(
		plenty,
	); got != want {
		t.Errorf("HarnessConcurrencyFor with no CPUs = %d, want the memory bound %d", got, want)
	}
}

// TestHarnessRunArgsCapTheSmokeMemory pins that a harness smoke run boots its VM
// at the smoke memory, not the launcher's larger default, passes --yes so the
// launcher's first-run setup menu never blocks the pty before the harness, and
// passes --no-rebuild so the run reuses the suite's prebuilt image without the
// agent upgrade check (which, against the run's fresh machine-global state,
// re-resolves each agent's latest release every run).
func TestHarnessRunArgsCapTheSmokeMemory(t *testing.T) {
	got := HarnessRunArgs("opencode", "none")
	want := []string{
		"run",
		"--agent",
		"opencode",
		"--network",
		"none",
		"--memory",
		SmokeMemorySpec(),
		"--yes",
		"--no-rebuild",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("HarnessRunArgs = %v, want %v (-want +got):\n%s", got, want, diff)
	}
}

// TestDockerStorageShellArgsReuseThePrebuiltImage pins that the docker-storage
// sibling's `shell` reuses the suite's prebuilt image too: it drives a
// docker-enabled opencode VM under the given network with --no-rebuild, so it
// makes no release-resolution request.
func TestDockerStorageShellArgsReuseThePrebuiltImage(t *testing.T) {
	got := DockerStorageShellArgs("none")
	want := []string{"shell", "--agent", dockerStorageAgentName, "--docker", "--network", "none", "--no-rebuild"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("DockerStorageShellArgs = %v, want %v (-want +got):\n%s", got, want, diff)
	}
}

// TestSmokeVMCPUsFromValue pins the per-VM vCPU cap parsing: a positive 8-bit
// integer caps the VM, and every other value (unset, zero, non-numeric, or
// beyond a uint8) leaves the launcher's default.
func TestSmokeVMCPUsFromValue(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		want  uint8
	}{
		{"unset", "", 0},
		{"zero", "0", 0},
		{"positive", "2", 2},
		{"padded", "  3  ", 3},
		{"non-numeric", "abc", 0},
		{"negative", "-1", 0},
		{"beyond uint8", "256", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := smokeVMCPUsFromValue(tc.value); got != tc.want {
				t.Errorf("smokeVMCPUsFromValue(%q) = %d, want %d", tc.value, got, tc.want)
			}
		})
	}
}

// TestWithVMCPUsAppendsOnlyWhenCapped pins that a zero cap leaves the argv
// untouched (so a host run is unchanged) and a non-zero cap appends the
// launcher's --cpus flag with the value.
func TestWithVMCPUsAppendsOnlyWhenCapped(t *testing.T) {
	base := []string{"run", "--agent", "opencode"}
	if got := WithVMCPUs(append([]string(nil), base...), 0); !slices.Equal(got, base) {
		t.Errorf("WithVMCPUs(cpus 0) = %v, want %v", got, base)
	}
	got := WithVMCPUs(append([]string(nil), base...), 2)
	want := []string{"run", "--agent", "opencode", "--cpus", "2"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("WithVMCPUs(cpus 2) = %v, want %v (-want +got):\n%s", got, want, diff)
	}
}

// TestTimeoutFactorFromValue pins the smoke timeout-factor parsing: a positive,
// finite float scales the ceilings, and every other value (unset, zero,
// negative, NaN, infinite, non-numeric) leaves them at 1, so a host run is
// unchanged.
func TestTimeoutFactorFromValue(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		want  float64
	}{
		{"unset", "", 1},
		{"zero", "0", 1},
		{"negative", "-2", 1},
		{"non-numeric", "fast", 1},
		{"nan", "NaN", 1},
		{"positive-inf", "+Inf", 1},
		{"negative-inf", "-Inf", 1},
		{"whole", "2", 2},
		{"fractional", "1.5", 1.5},
		{"padded", "  3  ", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := timeoutFactorFromValue(tc.value); got != tc.want {
				t.Errorf("timeoutFactorFromValue(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

// TestScaleTimeout pins the ceiling scaler: a factor of 1 is the identity (so a
// host run's ceilings are byte-for-byte unchanged — pinned on a duration beyond
// float64's exact-integer range, where a multiply/round trip would drift) and
// other factors multiply.
func TestScaleTimeout(t *testing.T) {
	const long = 3000 * time.Hour
	if got := ScaleTimeout(long, 1); got != long {
		t.Errorf("ScaleTimeout(f=1) = %s, want the exact %s", got, long)
	}
	if got := ScaleTimeout(15*time.Second, 2); got != 30*time.Second {
		t.Errorf("ScaleTimeout(f=2) = %s, want 30s", got)
	}
	if got := ScaleTimeout(15*time.Second, 0.5); got != 7500*time.Millisecond {
		t.Errorf("ScaleTimeout(f=0.5) = %s, want 7.5s", got)
	}
}

// TestSandboxNames pins the `sandbox list -q` parser the start/teardown sweep
// uses: one trimmed name per non-blank line, and empty output yields no names.
func TestSandboxNames(t *testing.T) {
	if got := sandboxNames(""); got != nil {
		t.Errorf("sandboxNames(\"\") = %v, want nil", got)
	}
	got := sandboxNames("a\n\n  b  \n")
	want := []string{"a", "b"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("sandboxNames = %v, want %v (-want +got):\n%s", got, want, diff)
	}
}

// TestHarnessMemoryMiB pins the memory the count is sized from: the available
// figure when the host reports it, else the total in MiB (macOS reports none).
func TestHarnessMemoryMiB(t *testing.T) {
	if got := harnessMemoryMiB(12000, true, 64); got != 12000 {
		t.Errorf("harnessMemoryMiB with a known available figure = %d, want 12000", got)
	}
	if got := harnessMemoryMiB(0, false, 64); got != 64*1024 {
		t.Errorf("harnessMemoryMiB with no available figure = %d, want the total %d", got, 64*1024)
	}
}
