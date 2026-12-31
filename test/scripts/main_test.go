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

	"github.com/inoio/agents-sandbox/internal/testutil"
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
	fakeBin := t.TempDir()
	testutil.WriteExecutable(t, filepath.Join(fakeBin, "go"), []byte(`#!/usr/bin/env bash
set -euo pipefail
out=
while [[ $# -gt 0 ]]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
[[ -n "$out" ]] || exit 2
printf '#!/bin/sh\nexit 0\n' >"$out"
chmod +x "$out"
`))
	t.Setenv(
		"PATH",
		fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
	) //testenv:allow the fake go shim runs beside the caller's tools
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

func TestDevtoolInputTrackerReadsOnce(t *testing.T) {
	t.Run("missing tracked input fails", func(t *testing.T) {
		tracker := devtoolInputTracker{}
		if err := tracker.track(t.TempDir()); err == nil {
			t.Fatal("track succeeded without the tracked inputs")
		}
	})

	t.Run("second track does not reread", func(t *testing.T) {
		root := t.TempDir()
		for _, relative := range []string{
			"Makefile",
			"go.mod",
			"go.sum",
			"cmd/devtool/main.go",
			"internal/devtool/example/example.go",
		} {
			path := filepath.Join(root, relative)
			if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
				t.Fatalf("create %s: %v", filepath.Dir(path), err)
			}
			if err := os.WriteFile(path, []byte("package example\n"), 0o600); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
		}
		binDir := t.TempDir()
		fakeGo := filepath.Join(binDir, "go")
		if err := os.WriteFile(
			fakeGo,
			[]byte("#!/bin/sh\nprintf '%s\\n' \"$FAKE_GO_LIST_OUTPUT\"\n"),
			0o755,
		); err != nil {
			t.Fatalf("write fake go: %v", err)
		}
		t.Setenv(
			"PATH",
			binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		) //testenv:allow the fake go must shadow the developer's go on PATH
		t.Setenv("FAKE_GO_LIST_OUTPUT", filepath.Join(root, "internal", "devtool", "example"))
		tracker := devtoolInputTracker{}
		if err := tracker.track(root); err != nil {
			t.Fatalf("first track: %v", err)
		}
		tracked := filepath.Join(root, "internal/devtool/example/example.go")
		if err := os.Remove(tracked); err != nil {
			t.Fatalf("remove tracked file: %v", err)
		}
		if err := os.Mkdir(tracked, 0o750); err != nil {
			t.Fatalf("replace tracked file with directory: %v", err)
		}
		if err := tracker.track(root); err != nil {
			t.Fatalf("second track re-read inputs: %v", err)
		}
	})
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
