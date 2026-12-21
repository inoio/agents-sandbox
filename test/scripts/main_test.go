package scripts

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	mocks "github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

var testDevtoolBinary string

func TestMain(m *testing.M) {
	Register("gh", fakeGhHandler)
	Register("pr-review-gate", fakeReviewGateHandler)
	Register("asb", surfaceSweepAsbHandler)
	Register("docker", surfaceSweepDockerHandler)
	Register("sleep", waitForChecksFakeSleep)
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
	devtoolDir, err := os.MkdirTemp("", "devtool-test-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create devtool test dir: %v\n", err)
		os.Exit(1)
	}
	binary := filepath.Join(devtoolDir, "devtool")
	testDevtoolBinary = binary
	build := exec.Command("go", "build", "-o", binary, "./cmd/devtool")
	build.Dir = repositoryRootForMain()
	build.Stdout = os.Stdout
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "build cmd/devtool: %v\n", err)
		os.Exit(1)
	}
	os.Setenv(
		"DEVTOOL",
		binary,
	) //testenv:allow every test and make invocation uses the same freshly built devtool binary
	mocks.InitFailFastMocks(m)
	_ = os.RemoveAll(devtoolDir)
}

func repositoryRootForMain() string {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "getwd: %v\n", err)
		os.Exit(1)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			fmt.Fprintln(os.Stderr, "no go.mod found above the working directory")
			os.Exit(1)
		}
		dir = parent
	}
}

// TestTrackScriptInputs makes every tracked shell script, every jq program a
// script runs, and the Makefile part of this package's test-cache key. The
// harnesses run their scripts as subprocesses, whose file opens the test process
// cannot observe (RunScript reads the script under test for the same reason), so
// without this a change to an invoked script, a jq program it runs, or to the
// Makefile a harness drives could replay a cached result. Reading them here
// records each through internal/testlog; a change to any input invalidates the
// whole package, and a deleted one merely re-runs rather than failing.
func TestTrackScriptInputs(t *testing.T) {
	t.Parallel()
	root := repositoryRoot(t)
	inputs := []string{
		filepath.Join(root, "Makefile"),
		filepath.Join(root, "go.mod"),
		filepath.Join(root, "go.sum"),
	}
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
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(entry.Name(), ".sh") || strings.HasSuffix(entry.Name(), ".jq") ||
			(strings.HasSuffix(entry.Name(), ".go") &&
				(strings.HasPrefix(relative, "cmd/devtool/") || strings.HasPrefix(relative, "internal/devtool/"))) {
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
}
