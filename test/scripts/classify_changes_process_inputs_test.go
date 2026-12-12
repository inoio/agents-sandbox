package scripts

import (
	"os"
	"path/filepath"
	"testing"
)

// ciProcessInputs returns the files the KVM-only msb suite reads without
// compiling them: the host-side scripts its make targets execute, and the
// embedded image scripts the launcher copies into the VM at setup. A change to
// any of them can break a real harness start while touching no Go package.
func ciProcessInputs(tb testing.TB) []string {
	tb.Helper()
	root := repositoryRoot(tb)

	const embeddedImageData = "internal/sandbox/image/data"
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(embeddedImageData)))
	if err != nil {
		tb.Fatalf("list %s: %v", embeddedImageData, err)
	}
	inputs := []string{"Makefile", "scripts/with-run-lock.sh"}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		inputs = append(inputs, embeddedImageData+"/"+entry.Name())
	}
	return inputs
}

// TestClassifyChangesHarnessProcessInputs pins that the `harness` output covers
// everything the msb suite executes outside the Go build: the make targets that
// drive both suites, the run lock those targets take, and the image scripts the
// launcher embeds and copies into the VM.
func TestClassifyChangesHarnessProcessInputs(t *testing.T) {
	t.Parallel()
	for _, name := range ciProcessInputs(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			list := classifyChangesFixture(t, "harness-process-input.txt", name+"\n")

			assertClassifyChanges(t, runClassifyChanges(t, list), true, true, true)
		})
	}
}

// TestClassifyChangesHarnessExclusions pins the intended negative cases of the
// harness output. State, volume, and documentation changes are covered by the
// default suite, so they must not start the KVM-only suite; all except a
// docs/ path stay in `exec`, so the Go jobs still run.
func TestClassifyChangesHarnessExclusions(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		path     string
		wantCode bool
		wantExec bool
	}{
		{path: "internal/sandbox/state/state.go", wantCode: true, wantExec: true},
		{path: "internal/sandbox/volume/commit.go", wantCode: true, wantExec: true},
		{path: "docs/configuration/networking.md", wantCode: false, wantExec: true},
		{path: "README.md", wantCode: false, wantExec: false},
		{path: ".operator-shared/specs/ci/ci-pipeline.md", wantCode: false, wantExec: false},
	}
	for _, testCase := range testCases {
		t.Run(testCase.path, func(t *testing.T) {
			t.Parallel()
			list := classifyChangesFixture(t, "harness-exclusion.txt", testCase.path+"\n")

			assertClassifyChanges(t, runClassifyChanges(t, list), testCase.wantCode, testCase.wantExec, false)
		})
	}
}
