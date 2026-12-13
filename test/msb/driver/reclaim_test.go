package driver

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// writeStateDocument writes a state.yaml under root at the given relative path,
// creating its ancestors.
func writeStateDocument(t *testing.T, root, relative, content string) {
	t.Helper()
	path := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("create state dir for %s: %v", relative, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", relative, err)
	}
}

// TestVolumeReferencesUnionBothStateFieldsAndEveryStateRoot pins the keep set's
// source: every persistent state root under the suite root is scanned, and a
// project state that sets both a home volume and a pending recovered volume
// keeps both, because home resolution prefers the recovered one.
func TestVolumeReferencesUnionBothStateFieldsAndEveryStateRoot(t *testing.T) {
	root := t.TempDir()
	writeStateDocument(t, root,
		filepath.Join("runs", "opencode", "state", "agents-sandbox", "proj-a", "opencode", "state.yaml"),
		"schema: 6\nhome_volume: vol-both\nrecovered_home_volume: vol-recovered\n")
	writeStateDocument(t, root,
		filepath.Join("runs", "pi", "state", "agents-sandbox", "proj-b", "state.yaml"),
		"home_volume: vol-legacy\n")
	writeStateDocument(t, root,
		filepath.Join("runs", "codex", "state", "agents-sandbox", "proj-c", "codex", "state.yaml"),
		"image_digest: sha256:abc\n")
	writeStateDocument(t, root,
		filepath.Join("state", "agents-sandbox", "state.yaml"),
		"schema: 4\nadopted_home_volumes:\n  legacy-key:\n    checkout_slug: proj-\n    volume: vol-adopted\n")

	references, err := volumeReferencesUnder(root)
	if err != nil {
		t.Fatalf("volumeReferencesUnder: %v", err)
	}
	want := []string{"vol-adopted", "vol-both", "vol-legacy", "vol-recovered"}
	got := mapKeys(references)
	sort.Strings(got)
	if !slices.Equal(got, want) {
		t.Errorf("references = %v, want %v", got, want)
	}
}

// TestVolumeReferencesFailsClosedOnUnparsableState pins the sweep's posture: a
// state it cannot parse leaves the references unprovable, so the sweep must
// refuse to remove anything rather than treat the volumes as unreferenced.
func TestVolumeReferencesFailsClosedOnUnparsableState(t *testing.T) {
	root := t.TempDir()
	writeStateDocument(t, root,
		filepath.Join("runs", "opencode", "state", "agents-sandbox", "proj-a", "opencode", "state.yaml"),
		"home_volume: [unclosed\n")

	if _, err := volumeReferencesUnder(root); err == nil {
		t.Fatal("volumeReferencesUnder accepted an unparsable state")
	}
}

// TestVolumeReferencesTreatsAMissingStateRootAsEmpty pins that a cold root, or a
// root whose state the budget reset removed, has no references to protect.
func TestVolumeReferencesTreatsAMissingStateRootAsEmpty(t *testing.T) {
	references, err := volumeReferencesUnder(t.TempDir())
	if err != nil {
		t.Fatalf("volumeReferencesUnder: %v", err)
	}
	if len(references) != 0 {
		t.Errorf("references = %v, want none", mapKeys(references))
	}
}

// TestDiskBudgetParsesAHumanSizeAndLeavesUnsetDisabled pins the budget env: a
// size such as 20G caps a reused root, and unset or invalid leaves the reset
// disabled rather than failing a suite on housekeeping.
func TestDiskBudgetParsesAHumanSizeAndLeavesUnsetDisabled(t *testing.T) {
	for _, test := range []struct {
		name      string
		value     string
		wantBytes uint64
		wantSet   bool
	}{
		{name: "gigabytes", value: "20G", wantBytes: 20 << 30, wantSet: true},
		{name: "megabytes", value: "512M", wantBytes: 512 << 20, wantSet: true},
		{name: "lowercase", value: "3g", wantBytes: 3 << 30, wantSet: true},
		{name: "unset", value: "", wantBytes: 0, wantSet: false},
		{name: "invalid", value: "twenty", wantBytes: 0, wantSet: false},
		{name: "zero", value: "0G", wantBytes: 0, wantSet: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(DiskBudgetEnv, test.value)
			gotBytes, gotSet := DiskBudget()
			if gotBytes != test.wantBytes || gotSet != test.wantSet {
				t.Errorf("DiskBudget = (%d, %v), want (%d, %v)",
					gotBytes, gotSet, test.wantBytes, test.wantSet)
			}
		})
	}
}

// TestApparentTreeSizeDoesNotFollowSymlinks pins the budget's measurement: a
// symlink is an entry, not its target, so a linked image store outside the root
// cannot inflate it.
func TestApparentTreeSizeDoesNotFollowSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "inside"), make([]byte, 128), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	size, err := apparentTreeSize(root)
	if err != nil {
		t.Fatalf("apparentTreeSize: %v", err)
	}
	if size != 128 {
		t.Errorf("apparentTreeSize = %d, want 128", size)
	}
}

// TestSweepVolumesRemovesOnlyVolumesNoStateOrLiveSandboxOwns pins the keep set:
// a volume a persistent state references or a remaining sandbox mounts is kept,
// and every other volume is force-removed.
func TestSweepVolumesRemovesOnlyVolumesNoStateOrLiveSandboxOwns(t *testing.T) {
	root := t.TempDir()
	writeStateDocument(t, root,
		filepath.Join("runs", "opencode", "state", "agents-sandbox", "proj-a", "opencode", "state.yaml"),
		"home_volume: vol-keep\n")
	log := filepath.Join(t.TempDir(), "calls")
	binary := writeFakeLauncher(t, `#!/bin/sh
printf '%s\n' "$*" >> '`+log+`'
case "$1 $2" in
"volume list")
  printf '[{"name":"vol-keep"},{"name":"vol-live"},{"name":"vol-stale"}]\n'
  ;;
"sandbox list")
  printf 'sb-1\n'
  ;;
"sandbox inspect")
  printf '{"mounts":[{"guest_path":"/home/dev","kind":"named","source":"vol-live","readonly":false}]}\n'
  ;;
esac
`)

	SweepVolumes(t, root, binary, "test")

	calls := readCalls(t, log)
	if removed := callArgs(calls, "volume remove"); !slices.Equal(removed, []string{"--force --yes vol-stale"}) {
		t.Errorf("removed = %v, want only vol-stale with --force --yes", removed)
	}
}

// TestSweepVolumesFailsClosedOnUnreadableState pins that no volume is removed
// when the state that would protect it cannot be parsed.
func TestSweepVolumesFailsClosedOnUnreadableState(t *testing.T) {
	root := t.TempDir()
	writeStateDocument(t, root,
		filepath.Join("state", "agents-sandbox", "proj-a", "opencode", "state.yaml"),
		"home_volume: [unclosed\n")
	log := filepath.Join(t.TempDir(), "calls")
	binary := writeFakeLauncher(t, `#!/bin/sh
printf '%s\n' "$*" >> '`+log+`'
case "$1 $2" in
"volume list")
  printf '[{"name":"vol-orphan"}]\n'
  ;;
esac
`)

	SweepVolumes(t, root, binary, "test")

	if removed := callArgs(readCalls(t, log), "volume remove"); len(removed) != 0 {
		t.Errorf("removed = %v, want nothing when a state is unreadable", removed)
	}
}

// TestSweepSandboxesDestroysProjectAndTaskSandboxes pins that the sweep covers
// both kinds, including the task sandboxes the default listing suppresses, and
// reports a clean root only once neither remains.
func TestSweepSandboxesDestroysProjectAndTaskSandboxes(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(t.TempDir(), "calls")
	removedMarker := filepath.Join(t.TempDir(), "removed")
	binary := writeFakeLauncher(t, `#!/bin/sh
printf '%s\n' "$*" >> '`+log+`'
case "$*" in
"sandbox list -q")
  [ -e '`+removedMarker+`' ] || printf 'project-1\n'
  ;;
"sandbox list -q --label org.agents-sandbox.type=task")
  [ -e '`+removedMarker+`' ] || printf 'task-1\n'
  ;;
"sandbox remove --force --yes project-1"|"sandbox remove --force --yes task-1")
  : > '`+removedMarker+`'
  ;;
esac
`)

	if clean := SweepSandboxes(t, root, binary, "test"); !clean {
		t.Error("SweepSandboxes = false, want a clean sweep of both kinds")
	}
	calls := readCalls(t, log)
	if removed := callArgs(calls, "sandbox remove"); !slices.Equal(removed, []string{
		"--force --yes project-1", "--force --yes task-1",
	}) {
		t.Errorf("removed = %v, want project-1 and task-1", removed)
	}
}

// TestSweepSandboxesReportsAnUnconfirmedSweep pins the budget reset's gate: a
// sandbox that survives its removal (or a listing that fails) makes the sweep
// report the root as not clean.
func TestSweepSandboxesReportsAnUnconfirmedSweep(t *testing.T) {
	root := t.TempDir()
	binary := writeFakeLauncher(t, `#!/bin/sh
case "$*" in
"sandbox list -q")
  printf 'project-1\n'
  ;;
esac
exit 0
`)

	if clean := SweepSandboxes(t, root, binary, "test"); clean {
		t.Error("SweepSandboxes = true, want false when a sandbox remains")
	}
}

// TestEnforceDiskBudgetResetsAnOverBudgetReusedRoot pins the reset: over budget,
// the msb home and every persistent state root are removed together, so no state
// outlives the volumes it names, while the retained project data stays.
func TestEnforceDiskBudgetResetsAnOverBudgetReusedRoot(t *testing.T) {
	t.Setenv(DiskBudgetEnv, "1M")
	root := t.TempDir()
	createFileOfSize(t, filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin"), 2<<20)
	createFileOfSize(t, filepath.Join(root, "runs", "opencode", "state", "agents-sandbox", "proj-a", "state.yaml"), 1)
	createFileOfSize(t, filepath.Join(root, "state", "agents-sandbox", "state.yaml"), 1)
	createFileOfSize(t, filepath.Join(root, "projects", "proj-a", "README.md"), 16)

	if !EnforceDiskBudget(t, root, true) {
		t.Fatal("EnforceDiskBudget = false, want an over-budget root reset")
	}

	for _, removed := range []string{
		filepath.Join(root, "data", "agents-sandbox", "msb"),
		filepath.Join(root, "runs", "opencode", "state"),
		filepath.Join(root, "state"),
	} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Errorf("%s survived the budget reset: %v", removed, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "projects", "proj-a", "README.md")); err != nil {
		t.Errorf("retained project data was removed: %v", err)
	}
}

// TestEnforceDiskBudgetKeepsARootWhoseRetainedDataIsTooLarge pins the reset's
// bound: when the data the reset would keep is itself at or over the budget,
// removing the cache cannot bring the root under it, so nothing is removed.
func TestEnforceDiskBudgetKeepsARootWhoseRetainedDataIsTooLarge(t *testing.T) {
	t.Setenv(DiskBudgetEnv, "1M")
	root := t.TempDir()
	msbHome := filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin")
	createFileOfSize(t, msbHome, 1<<20)
	createFileOfSize(t, filepath.Join(root, "projects", "proj-a", "blob.bin"), 2<<20)

	if EnforceDiskBudget(t, root, true) {
		t.Error("EnforceDiskBudget = true, want a skip when the retained data alone is over budget")
	}

	if _, err := os.Stat(msbHome); err != nil {
		t.Errorf("msb home was removed although the retained data is over budget: %v", err)
	}
}

// TestEnforceDiskBudgetSkipsAnUnconfirmedSweep pins that the reset stands down
// when the start sandbox sweep could not prove the root idle: a killed suite's
// VM could still be running against the home the reset would delete.
func TestEnforceDiskBudgetSkipsAnUnconfirmedSweep(t *testing.T) {
	t.Setenv(DiskBudgetEnv, "1M")
	root := t.TempDir()
	msbHome := filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin")
	createFileOfSize(t, msbHome, 2<<20)

	if EnforceDiskBudget(t, root, false) {
		t.Error("EnforceDiskBudget = true, want a skip without a confirmed sweep")
	}

	if _, err := os.Stat(msbHome); err != nil {
		t.Errorf("msb home was removed without a confirmed sweep: %v", err)
	}
}

// TestEnforceDiskBudgetLeavesAnUnderBudgetRoot pins that a root inside its budget
// is left untouched.
func TestEnforceDiskBudgetLeavesAnUnderBudgetRoot(t *testing.T) {
	t.Setenv(DiskBudgetEnv, "2M")
	root := t.TempDir()
	msbHome := filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin")
	createFileOfSize(t, msbHome, 1<<20)

	if EnforceDiskBudget(t, root, true) {
		t.Error("EnforceDiskBudget = true, want an under-budget root left alone")
	}

	if _, err := os.Stat(msbHome); err != nil {
		t.Errorf("msb home was removed from an under-budget root: %v", err)
	}
}

// writeFakeLauncher writes an executable launcher stand-in.
func writeFakeLauncher(t *testing.T, script string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "launcher")
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake launcher: %v", err)
	}
	return binary
}

// readCalls returns the recorded launcher invocations, one per line; a sweep
// that never reached the launcher records none.
func readCalls(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read launcher calls: %v", err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// callArgs returns the arguments after the named command for every recorded
// call that invoked it, preserving order.
func callArgs(calls []string, command string) []string {
	var args []string
	for _, call := range calls {
		if rest, ok := strings.CutPrefix(call, command+" "); ok {
			args = append(args, rest)
		}
	}
	return args
}

// createFileOfSize writes a file of size bytes, creating its ancestors.
func createFileOfSize(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("create dir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// mapKeys returns a set's keys, built so a test can sort and compare them.
func mapKeys(set map[string]struct{}) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	return keys
}
