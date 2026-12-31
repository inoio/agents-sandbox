package scripts

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	mocks "github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

var (
	testDevtoolOnce   sync.Once
	testDevtoolBinary string
	testDevtoolDir    string
	errDevtoolBuild   error
)

func TestMain(m *testing.M) {
	Register("gh", fakeGhHandler)
	Register("asb", surfaceSweepAsbHandler)
	Register("docker", surfaceSweepDockerHandler)
	Register("faketool", func(args []string) (string, string, int) {
		return "out:" + strings.Join(args, ","), "err\n", 3
	})
	// A fake exits through syscall.Exit, not os.Exit: this harness package has
	// only _test.go files, so its test binary carries no coverage metadata and
	// the Go coverage runtime's exit hook would print "program not built with
	// -cover" to the fake's stderr under `go test -cover` (the codecov and
	// mutation runs). The raw exit skips that hook.
	if status := Dispatch(); status >= 0 {
		syscall.Exit(status)
	}
	mocks.InitFailFastMocks(m)
	if testDevtoolDir != "" {
		_ = os.RemoveAll(testDevtoolDir)
	}
}

// devtoolBinary builds cmd/devtool once for the tests that consume it. Keeping
// the build out of TestMain means an unrelated test selection, such as the
// changelog checker tests, never depends on successfully producing the helper.
func devtoolBinary(tb testing.TB) string {
	tb.Helper()
	root := repositoryRoot(tb)
	testDevtoolOnce.Do(func() {
		//nolint:usetesting // shared package-wide by lazy devtool tests; per-test cleanup would remove it while parallel tests still run
		dir, err := os.MkdirTemp("", "devtool-test-")
		if err != nil {
			errDevtoolBuild = fmt.Errorf("create devtool test dir: %w", err)
			return
		}
		testDevtoolDir = dir
		binary := filepath.Join(dir, "devtool")
		build := exec.Command("go", "build", "-tags", "microsandbox_ffi_path", "-o", binary, "./cmd/devtool")
		build.Dir = root
		output, err := build.CombinedOutput()
		if err != nil {
			errDevtoolBuild = fmt.Errorf("build cmd/devtool: %w\n%s", err, output)
			return
		}
		testDevtoolBinary = binary
	})
	if errDevtoolBuild != nil {
		tb.Fatalf("%v", errDevtoolBuild)
	}
	return testDevtoolBinary
}

// TestWaitHarnessesBuildDevtoolOnConstruction pins that both wait harnesses
// build devtool before returning, so the one-time build never lands inside a
// deadline subtest's elapsed measurement. It is serial: no parallel test runs
// concurrently with a top-level non-parallel test, so resetting the shared
// build state is safe, and the original state is restored afterwards.
func TestWaitHarnessesBuildDevtoolOnConstruction(t *testing.T) {
	savedBinary, savedDir, savedErr := testDevtoolBinary, testDevtoolDir, errDevtoolBuild
	removeNewDir := func() {
		if testDevtoolDir != "" && testDevtoolDir != savedDir {
			_ = os.RemoveAll(testDevtoolDir)
		}
	}
	t.Cleanup(func() {
		removeNewDir()
		testDevtoolBinary = savedBinary
		testDevtoolDir = savedDir
		errDevtoolBuild = savedErr
		testDevtoolOnce = sync.Once{}
		if savedBinary != "" {
			testDevtoolOnce.Do(func() {})
		}
	})

	cases := []struct {
		name      string
		construct func(*testing.T)
	}{
		{"wait-for-checks", func(t *testing.T) { newWaitForChecksHarness(t) }},
		{"wait-for-review", func(t *testing.T) { newWaitForReviewHarness(t) }},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			removeNewDir()
			testDevtoolOnce = sync.Once{}
			testDevtoolBinary = ""
			testDevtoolDir = ""
			errDevtoolBuild = nil

			testCase.construct(t)

			if testDevtoolBinary == "" {
				t.Fatalf("constructor returned without building devtool")
			}
		})
	}
}

// TestTrackScriptInputs makes every tracked shell script and the Makefile part
// of this package's test-cache key. The harnesses run their scripts as
// subprocesses, whose file opens the test process cannot observe (RunScript
// reads the script under test for the same reason), so without this a change to
// an invoked script or to the Makefile a harness drives could replay a cached
// result. Reading them here records each through internal/testlog; a change to
// any input invalidates the whole package, and a deleted one merely re-runs
// rather than failing.
func TestTrackScriptInputs(t *testing.T) {
	t.Parallel()
	root := repositoryRoot(t)
	inputs := []string{
		filepath.Join(root, "Makefile"),
		filepath.Join(root, "go.mod"),
		filepath.Join(root, "go.sum"),
	}
	inputs = append(inputs, devtoolGoInputs(t, root)...)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(entry.Name(), ".sh") {
			inputs = append(inputs, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	for _, path := range inputs {
		if _, err := os.ReadFile(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("read %s: %v", path, err)
		}
	}
	if len(inputs) < 2 {
		t.Fatalf("found %d inputs under %s; expected the Makefile and at least one script", len(inputs), root)
	}
	hasTransitiveDependency := false
	for _, path := range inputs {
		relative, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatalf("relative path for %s: %v", path, err)
		}
		if strings.HasSuffix(relative, ".go") &&
			!strings.HasPrefix(relative, "cmd/devtool/") &&
			!strings.HasPrefix(relative, "internal/devtool/") {
			hasTransitiveDependency = true
			break
		}
	}
	if !hasTransitiveDependency {
		t.Fatal("tracked Go inputs contain no transitive cmd/devtool dependency")
	}
}
