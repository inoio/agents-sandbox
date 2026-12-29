package driver

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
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
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("references = %v, want %v (-want +got):\n%s", got, want, diff)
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

// TestCollectStateVolumeReferencesReadsOnlyStateDocuments pins the state walk's
// filter: a project directory that happens to be named state.yaml, and any file
// that is not a state document, are both left alone rather than read as state.
func TestCollectStateVolumeReferencesReadsOnlyStateDocuments(t *testing.T) {
	stateRoot := filepath.Join(t.TempDir(), launcherStateDirName)
	if err := os.MkdirAll(filepath.Join(stateRoot, "proj-a", stateDocumentName), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(stateRoot, "notes.txt"),
		[]byte("home_volume: [unclosed\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	references := map[string]struct{}{}
	if err := collectStateVolumeReferences(stateRoot, references); err != nil {
		t.Fatalf("collectStateVolumeReferences: %v", err)
	}
	if len(references) != 0 {
		t.Errorf("references = %v, want none", mapKeys(references))
	}
}

// TestCollectStateVolumeReferencesReportsAnUninspectableStateRoot pins the
// stat guard: a state root that cannot be inspected is an error the caller can
// report, not an empty state.
func TestCollectStateVolumeReferencesReportsAnUninspectableStateRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, stateDirName), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	stateRoot := filepath.Join(root, stateDirName, launcherStateDirName)

	err := collectStateVolumeReferences(stateRoot, map[string]struct{}{})
	if err == nil || !strings.Contains(err.Error(), "inspect state root") {
		t.Fatalf("collectStateVolumeReferences error = %v, want the failed inspection of %s", err, stateRoot)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("collectStateVolumeReferences error = %v, want the stat failure preserved", err)
	}
}

// TestCollectStateVolumeReferencesReportsAnUnreadableSubtree pins the walk's
// error arm: a state subtree the walk cannot enter aborts the scan instead of
// silently dropping the references it holds.
func TestCollectStateVolumeReferencesReportsAnUnreadableSubtree(t *testing.T) {
	stateRoot := filepath.Join(t.TempDir(), launcherStateDirName)
	sealed := filepath.Join(stateRoot, "proj-a")
	writeStateDocument(t, sealed, stateDocumentName, "home_volume: vol-sealed\n")
	lockDirectoryForTest(t, sealed, 0o000)

	err := collectStateVolumeReferences(stateRoot, map[string]struct{}{})
	if err == nil || !strings.Contains(err.Error(), "scan state references under") {
		t.Fatalf("collectStateVolumeReferences error = %v, want the walk failure", err)
	}
}

// TestCollectStateVolumeReferencesReportsAnUnreadableDocument pins the read
// guard: a state document that cannot be read fails the scan, so the sweep
// cannot treat its references as absent.
func TestCollectStateVolumeReferencesReportsAnUnreadableDocument(t *testing.T) {
	stateRoot := filepath.Join(t.TempDir(), launcherStateDirName)
	if err := os.MkdirAll(filepath.Join(stateRoot, "proj-a"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(
		filepath.Join(stateRoot, "proj-a", "absent"),
		filepath.Join(stateRoot, "proj-a", stateDocumentName),
	); err != nil {
		t.Fatal(err)
	}

	err := collectStateVolumeReferences(stateRoot, map[string]struct{}{})
	if err == nil || !strings.Contains(err.Error(), "scan state references under") {
		t.Fatalf("collectStateVolumeReferences error = %v, want the failed read", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("collectStateVolumeReferences error = %v, want the walk failure preserved", err)
	}
}

// TestCollectStateVolumeReferencesRefusesASymlinkedStateRoot pins the root
// guard: a state root that is a symlink is refused rather than walked, because
// the walk does not follow it and would report the references behind it as absent.
func TestCollectStateVolumeReferencesRefusesASymlinkedStateRoot(t *testing.T) {
	outside := t.TempDir()
	writeStateDocument(t, outside, filepath.Join("proj-a", stateDocumentName), "home_volume: vol-linked\n")
	stateRoot := filepath.Join(t.TempDir(), launcherStateDirName)
	if err := os.Symlink(outside, stateRoot); err != nil {
		t.Fatal(err)
	}

	references := map[string]struct{}{}
	err := collectStateVolumeReferences(stateRoot, references)
	if err == nil || !strings.Contains(err.Error(), "it is a symlink") {
		t.Fatalf("collectStateVolumeReferences(linked root) = %v, want a refusal", err)
	}
	if len(references) != 0 {
		t.Errorf("references = %v, want none from a refused state root", mapKeys(references))
	}
}

// TestCollectStateVolumeReferencesRefusesASymlinkedSubdirectory pins the walk's
// guard: a linked project directory is refused too, so the scan fails and the
// sweep cannot mistake the references it hides for absent ones.
func TestCollectStateVolumeReferencesRefusesASymlinkedSubdirectory(t *testing.T) {
	outside := t.TempDir()
	writeStateDocument(t, outside, stateDocumentName, "home_volume: vol-linked\n")
	stateRoot := filepath.Join(t.TempDir(), launcherStateDirName)
	if err := os.MkdirAll(filepath.Join(stateRoot, "proj-a"), 0o750); err != nil {
		t.Fatal(err)
	}
	writeStateDocument(t, stateRoot, filepath.Join("proj-a", stateDocumentName), "home_volume: vol-direct\n")
	if err := os.Symlink(outside, filepath.Join(stateRoot, "proj-b")); err != nil {
		t.Fatal(err)
	}

	references := map[string]struct{}{}
	err := collectStateVolumeReferences(stateRoot, references)
	if err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("collectStateVolumeReferences(linked subdir) = %v, want a refusal", err)
	}
}

// TestVolumeReferencesFailsClosedOnASymlinkedStateRoot pins the sweep-level
// consequence: a linked state root makes the keep set unprovable, so the sweep
// removes nothing.
func TestVolumeReferencesFailsClosedOnASymlinkedStateRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeStateDocument(t, outside,
		filepath.Join("proj-a", stateDocumentName), "home_volume: vol-linked\n")
	if err := os.MkdirAll(filepath.Join(root, stateDirName), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, stateDirName, launcherStateDirName)); err != nil {
		t.Fatal(err)
	}

	if _, err := volumeReferencesUnder(root); err == nil {
		t.Fatal("volumeReferencesUnder accepted a symlinked state root")
	}
}

// TestSweepVolumesFailsClosedOnASymlinkedRunHome pins the run-home arm: a runs
// entry that is a symlink is not a state home the enumeration can name, so the
// sweep cannot prove any volume unreferenced and removes none.
func TestSweepVolumesFailsClosedOnASymlinkedRunHome(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, runsDirName), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, runsDirName, "opencode")); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "calls")
	binary := writeFakeLauncher(t, `#!/bin/sh
printf '%s\n' "$*" >> '`+log+`'
case "$1 $2" in
"volume list")
  printf '[{"name":"vol-orphan"}]\n'
  ;;
esac
`)

	recorder := &recordingTB{TB: t}
	SweepVolumes(recorder, root, binary, "test")

	if removed := callArgs(readCalls(t, log), "volume remove"); len(removed) != 0 {
		t.Errorf("removed = %v, want nothing when a run home is a symlink", removed)
	}
	if len(recorder.logs) != 1 || !strings.Contains(recorder.logs[0], "is a symlink") {
		t.Errorf("logs = %q, want one report of the symlinked run home", recorder.logs)
	}
}

// TestCollectProjectVolumesPreservesTheParseCause pins the wrap: a project
// state the sweep cannot parse must carry the parser's cause, not just its
// message.
func TestCollectProjectVolumesPreservesTheParseCause(t *testing.T) {
	err := collectProjectVolumes(stateDocumentName, []byte("home_volume: [unclosed\n"), map[string]struct{}{})
	if err == nil {
		t.Fatal("collectProjectVolumes accepted an unparsable state")
	}
	if errors.Unwrap(err) == nil || !strings.Contains(err.Error(), "parse state "+stateDocumentName) {
		t.Errorf("collectProjectVolumes error = %v, want the parse failure wrapped", err)
	}
}

// TestCollectAdoptedVolumesReportsAnUnparsableDocument pins the root state's
// parse guard: an adoption document the sweep cannot parse is an error, so a
// legacy volume it might name is never treated as unowned.
func TestCollectAdoptedVolumesReportsAnUnparsableDocument(t *testing.T) {
	err := collectAdoptedVolumes(stateDocumentName, []byte("adopted_home_volumes: [unclosed\n"), map[string]struct{}{})
	if err == nil {
		t.Fatal("collectAdoptedVolumes accepted an unparsable state")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("collectAdoptedVolumes error = %v, want the parse failure wrapped", err)
	}
}

// TestPersistentStateRootsCoversTheRootAndEveryRunHome pins the exact roots a
// sweep scans: the root state home first, then one per harness run, with no
// placeholder entry for an absent run home.
func TestPersistentStateRootsCoversTheRootAndEveryRunHome(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, runsDirName, "opencode"), 0o750); err != nil {
		t.Fatal(err)
	}

	stateRoots, err := persistentStateRoots(root)
	if err != nil {
		t.Fatalf("persistentStateRoots: %v", err)
	}
	want := []string{
		filepath.Join(root, stateDirName, launcherStateDirName),
		filepath.Join(root, runsDirName, "opencode", stateDirName, launcherStateDirName),
	}
	if diff := cmp.Diff(want, stateRoots); diff != "" {
		t.Errorf("state roots = %v, want %v (-want +got):\n%s", stateRoots, want, diff)
	}
}

// TestPersistentStateRootsReportsUnreadableRunHomes pins the run-home guard: a
// runs entry that cannot be listed fails the derivation rather than yielding a
// root list that omits every run's state.
func TestPersistentStateRootsReportsUnreadableRunHomes(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, runsDirName), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := persistentStateRoots(root); err == nil {
		t.Fatal("persistentStateRoots accepted an unreadable runs directory")
	} else if !strings.Contains(err.Error(), "read run homes under "+root) || errors.Unwrap(err) == nil {
		t.Errorf("persistentStateRoots error = %v, want the listing failure wrapped", err)
	}
}

// TestDiskBudgetParsesAHumanSizeAndLeavesUnsetDisabled pins the budget env: a
// size such as 20G caps a reused root, and unset, invalid, or zero leaves the
// reset disabled rather than failing a suite on housekeeping.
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

// TestEnforceDiskBudgetResetsAnOverBudgetReusedRoot pins the reset: over budget,
// the msb home and every persistent state root are removed together, so no state
// outlives the volumes it names, while the retained project data stays, and the
// run reports what it reclaimed.
func TestEnforceDiskBudgetResetsAnOverBudgetReusedRoot(t *testing.T) {
	t.Setenv(DiskBudgetEnv, "1M")
	root := t.TempDir()
	createFileOfSize(t, filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin"), 2<<20)
	createFileOfSize(t, filepath.Join(root, "runs", "opencode", "state", "agents-sandbox", "proj-a", "state.yaml"), 1)
	createFileOfSize(t, filepath.Join(root, "state", "agents-sandbox", "state.yaml"), 1)
	createFileOfSize(t, filepath.Join(root, "projects", "proj-a", "README.md"), 16)

	recorder := &recordingTB{TB: t}
	if !EnforceDiskBudget(recorder, root, true) {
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
	if len(recorder.logs) != 1 ||
		!strings.Contains(recorder.logs[0], "exceeded the") ||
		!strings.Contains(recorder.logs[0], "reclaimed") {
		t.Errorf("logs = %q, want one report of the reset and its reclaimed size", recorder.logs)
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

	recorder := &recordingTB{TB: t}
	if EnforceDiskBudget(recorder, root, true) {
		t.Error("EnforceDiskBudget = true, want a skip when the retained data alone is over budget")
	}

	if _, err := os.Stat(msbHome); err != nil {
		t.Errorf("msb home was removed although the retained data is over budget: %v", err)
	}
	if len(recorder.logs) != 1 || !strings.Contains(recorder.logs[0], "at or over the") {
		t.Errorf("logs = %q, want one skip report naming the budget", recorder.logs)
	}
}

// TestEnforceDiskBudgetKeepsARootWhoseRetainedDataFillsTheBudget pins the bound's
// boundary: retained data exactly equal to the budget leaves the reset nothing
// to gain, so it must skip rather than remove the cache.
func TestEnforceDiskBudgetKeepsARootWhoseRetainedDataFillsTheBudget(t *testing.T) {
	t.Setenv(DiskBudgetEnv, "1M")
	root := t.TempDir()
	msbHome := filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin")
	createFileOfSize(t, msbHome, 4096)
	createFileOfSize(t, filepath.Join(root, "projects", "proj-a", "blob.bin"), 1<<20)

	if EnforceDiskBudget(&recordingTB{TB: t}, root, true) {
		t.Error("EnforceDiskBudget = true, want a skip when the retained data exactly fills the budget")
	}

	if _, err := os.Stat(msbHome); err != nil {
		t.Errorf("msb home was removed although the retained data fills the budget: %v", err)
	}
}

// TestEnforceDiskBudgetLeavesARootExactlyAtBudget pins the under-budget
// boundary: a root whose total is exactly the budget is inside it, so no reset
// happens even though removing the cache would empty most of it.
func TestEnforceDiskBudgetLeavesARootExactlyAtBudget(t *testing.T) {
	t.Setenv(DiskBudgetEnv, "1M")
	root := t.TempDir()
	msbHome := filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin")
	createFileOfSize(t, msbHome, 1<<20-4096)
	createFileOfSize(t, filepath.Join(root, "projects", "proj-a", "blob.bin"), 4096)

	if EnforceDiskBudget(&recordingTB{TB: t}, root, true) {
		t.Error("EnforceDiskBudget = true, want a root exactly at budget left alone")
	}

	if _, err := os.Stat(msbHome); err != nil {
		t.Errorf("msb home was removed from a root exactly at budget: %v", err)
	}
}

// TestEnforceDiskBudgetLeavesAnUnconfiguredBudgetAlone pins the disabled
// default: without a budget the function returns before it measures anything, so
// it reports nothing even for a root that dwarfs any configured budget.
func TestEnforceDiskBudgetLeavesAnUnconfiguredBudgetAlone(t *testing.T) {
	t.Setenv(DiskBudgetEnv, "")
	root := t.TempDir()
	msbHome := filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin")
	createFileOfSize(t, msbHome, 2<<20)

	recorder := &recordingTB{TB: t}
	if EnforceDiskBudget(recorder, root, true) {
		t.Error("EnforceDiskBudget = true, want an unconfigured budget to disable the reset")
	}

	if len(recorder.logs) != 0 {
		t.Errorf("logs = %q, want none without a configured budget", recorder.logs)
	}
	if _, err := os.Stat(msbHome); err != nil {
		t.Errorf("msb home was removed without a configured budget: %v", err)
	}
}

// TestEnforceDiskBudgetReportsAnUnmeasurableRoot pins the abandoned reset: a
// root the size walk cannot measure is left alone, and the failure is reported.
func TestEnforceDiskBudgetReportsAnUnmeasurableRoot(t *testing.T) {
	t.Setenv(DiskBudgetEnv, "1M")
	holder := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(holder, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(holder, "root")

	recorder := &recordingTB{TB: t}
	if EnforceDiskBudget(recorder, root, true) {
		t.Error("EnforceDiskBudget = true, want an unmeasurable root left alone")
	}

	if len(recorder.logs) != 1 || !strings.Contains(recorder.logs[0], "budget: measure "+root) {
		t.Errorf("logs = %q, want one report of the failed measurement", recorder.logs)
	}
}

// TestEnforceDiskBudgetReportsAnUnmeasurableRetainedSize pins the bound's own
// guard: when the retained data cannot be measured the reset must stand down,
// not read the unmeasured data as zero and remove the cache anyway.
func TestEnforceDiskBudgetReportsAnUnmeasurableRetainedSize(t *testing.T) {
	t.Setenv(DiskBudgetEnv, "1M")
	root := t.TempDir()
	msbHome := filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin")
	createFileOfSize(t, msbHome, 2<<20)
	if err := os.WriteFile(filepath.Join(root, runsDirName), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	recorder := &recordingTB{TB: t}
	if EnforceDiskBudget(recorder, root, true) {
		t.Error("EnforceDiskBudget = true, want a skip when the retained data cannot be measured")
	}

	if _, err := os.Stat(msbHome); err != nil {
		t.Errorf("msb home was removed although the retained data could not be measured: %v", err)
	}
	if len(recorder.logs) != 1 || !strings.Contains(recorder.logs[0], "measure retained data under "+root) {
		t.Errorf("logs = %q, want one report of the failed retained measurement", recorder.logs)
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

	recorder := &recordingTB{TB: t}
	if EnforceDiskBudget(recorder, root, false) {
		t.Error("EnforceDiskBudget = true, want a skip without a confirmed sweep")
	}

	if _, err := os.Stat(msbHome); err != nil {
		t.Errorf("msb home was removed without a confirmed sweep: %v", err)
	}
	if len(recorder.logs) != 1 || !strings.Contains(recorder.logs[0], "did not confirm the root is idle") {
		t.Errorf("logs = %q, want one report of the unconfirmed sweep", recorder.logs)
	}
}

// TestEnforceDiskBudgetKeepsTheVolumeSweepAfterAPartialReset pins the reset's
// completion gate: a state home behind a symlinked runs/ ancestor is refused rather
// than followed, the reset reports a partial removal, and it does not claim the
// volume sweep can be skipped.
func TestEnforceDiskBudgetKeepsTheVolumeSweepAfterAPartialReset(t *testing.T) {
	t.Setenv(DiskBudgetEnv, "1M")
	root := t.TempDir()
	createFileOfSize(t, filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin"), 2<<20)
	outside := t.TempDir()
	outsideState := filepath.Join(outside, "opencode", stateDirName, "agents-sandbox", "proj-a", stateDocumentName)
	createFileOfSize(t, outsideState, 8)
	if err := os.Symlink(outside, filepath.Join(root, runsDirName)); err != nil {
		t.Fatal(err)
	}

	recorder := &recordingTB{TB: t}
	if EnforceDiskBudget(recorder, root, true) {
		t.Error("EnforceDiskBudget = true, want a partial reset to keep the volume sweep")
	}
	if _, err := os.Stat(outsideState); err != nil {
		t.Errorf("the reset deleted data outside the root: %v", err)
	}
	logs := strings.Join(recorder.logs, "\n")
	if !strings.Contains(logs, filepath.Join(root, runsDirName)) ||
		!strings.Contains(logs, "is a symlink") ||
		!strings.Contains(logs, "the volume sweep still runs") {
		t.Errorf("logs = %q, want the refused path and the partial reset reported", recorder.logs)
	}
}

// TestEnforceDiskBudgetLeavesAnUnderBudgetRoot pins that a root inside its budget
// is left untouched.
func TestEnforceDiskBudgetLeavesAnUnderBudgetRoot(t *testing.T) {
	t.Setenv(DiskBudgetEnv, "2M")
	root := t.TempDir()
	msbHome := filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin")
	createFileOfSize(t, msbHome, 1<<20)

	if EnforceDiskBudget(&recordingTB{TB: t}, root, true) {
		t.Error("EnforceDiskBudget = true, want an under-budget root left alone")
	}

	if _, err := os.Stat(msbHome); err != nil {
		t.Errorf("msb home was removed from an under-budget root: %v", err)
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

// TestApparentTreeSizeTreatsAMissingPathAsZero pins the walk's root arm: a path
// that no longer exists is an empty tree, which is what the budget measures on a
// cold root.
func TestApparentTreeSizeTreatsAMissingPathAsZero(t *testing.T) {
	size, err := apparentTreeSize(filepath.Join(t.TempDir(), "absent"))
	if err != nil {
		t.Fatalf("apparentTreeSize: %v", err)
	}
	if size != 0 {
		t.Errorf("apparentTreeSize = %d, want 0 for a missing path", size)
	}
}

// TestApparentTreeSizeReportsAWalkFailure pins the propagated walk error: a path
// the walk cannot enter is an error, not a zero-size tree.
func TestApparentTreeSizeReportsAWalkFailure(t *testing.T) {
	holder := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(holder, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if size, err := apparentTreeSize(filepath.Join(holder, "tree")); err == nil || size != 0 {
		t.Errorf("apparentTreeSize = %d, %v; want the walk failure and no size", size, err)
	}
}

// TestApparentTreeSizeReportsAnUnreadableEntry pins the entry guard: an entry
// whose size cannot be read fails the measurement instead of being counted as
// absent, which would understate the tree and let an over-budget root through.
func TestApparentTreeSizeReportsAnUnreadableEntry(t *testing.T) {
	root := t.TempDir()
	sealed := filepath.Join(root, "sealed")
	createFileOfSize(t, filepath.Join(sealed, "entry"), 4096)
	// Read-only without search: the walk lists the entry but cannot stat it.
	lockDirectoryForTest(t, sealed, 0o400)

	if size, err := apparentTreeSize(root); err == nil || size != 0 {
		t.Errorf("apparentTreeSize = %d, %v; want the unreadable entry reported and no size", size, err)
	}
}

// TestSubtractFloorZeroNeverUnderflows pins the floor: a part the whole walk
// missed subtracts to zero rather than wrapping around.
func TestSubtractFloorZeroNeverUnderflows(t *testing.T) {
	if got := subtractFloorZero(10, 20); got != 0 {
		t.Errorf("subtractFloorZero(10, 20) = %d, want 0", got)
	}
	if got := subtractFloorZero(20, 10); got != 10 {
		t.Errorf("subtractFloorZero(20, 10) = %d, want 10", got)
	}
	if got := subtractFloorZero(10, 10); got != 0 {
		t.Errorf("subtractFloorZero(10, 10) = %d, want 0", got)
	}
}

// TestRetainedTreeSizeReportsAnUnmeasurableRoot pins the whole-tree measurement:
// a root the walk cannot enter has no retained size to compare with the budget.
func TestRetainedTreeSizeReportsAnUnmeasurableRoot(t *testing.T) {
	root := t.TempDir()
	createFileOfSize(t, filepath.Join(root, "projects", "proj-a", "blob.bin"), 4096)
	sealed := filepath.Join(root, "projects", "proj-b")
	createFileOfSize(t, filepath.Join(sealed, "blob.bin"), 4096)
	lockDirectoryForTest(t, sealed, 0o000)

	if size, err := retainedTreeSize(root); err == nil || size != 0 {
		t.Errorf("retainedTreeSize = %d, %v; want the walk failure and no size", size, err)
	}
}

// TestRetainedTreeSizeReportsUnreadableRunHomes pins the run-home derivation: a
// retained size that cannot enumerate every state home is an error, not a bound
// computed from a partial set.
func TestRetainedTreeSizeReportsUnreadableRunHomes(t *testing.T) {
	root := t.TempDir()
	createFileOfSize(t, filepath.Join(root, "projects", "proj-a", "blob.bin"), 4096)
	if err := os.WriteFile(filepath.Join(root, runsDirName), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	if size, err := retainedTreeSize(root); err == nil || size != 0 {
		t.Errorf("retainedTreeSize = %d, %v; want the run-home failure and no size", size, err)
	}
}

// TestRetainedTreeSizeReportsAnUnmeasurableCachePath pins that a cache path the
// walk cannot measure fails the bound instead of subtracting zero.
func TestRetainedTreeSizeReportsAnUnmeasurableCachePath(t *testing.T) {
	root := t.TempDir()
	createFileOfSize(t, filepath.Join(root, "data", "agents-sandbox"), 16)
	createFileOfSize(t, filepath.Join(root, "projects", "proj-a", "blob.bin"), 4096)

	if size, err := retainedTreeSize(root); err == nil || size != 0 {
		t.Errorf("retainedTreeSize = %d, %v; want the cache-path failure and no size", size, err)
	}
}

// TestResetReusedRootCachesSumsEveryRemovedPath pins the reclaimed total: each
// removed cache path contributes its own size, the retained data is left out, and
// the reset reports itself complete.
func TestResetReusedRootCachesSumsEveryRemovedPath(t *testing.T) {
	root := t.TempDir()
	createFileOfSize(t, filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin"), 4096)
	createFileOfSize(t, filepath.Join(root, "state", "agents-sandbox", "state.yaml"), 2048)
	createFileOfSize(
		t,
		filepath.Join(root, "runs", "opencode", "state", "agents-sandbox", "proj-a", "state.yaml"),
		1024,
	)
	createFileOfSize(t, filepath.Join(root, "projects", "proj-a", "README.md"), 512)

	recorder := &recordingTB{TB: t}
	reclaimed, complete := resetReusedRootCaches(recorder, root)
	if reclaimed != 4096+2048+1024 {
		t.Errorf("reclaimed = %d, want %d", reclaimed, 4096+2048+1024)
	}
	if !complete {
		t.Errorf("complete = false, want a fully removable cache reported complete (logs: %q)", recorder.logs)
	}
	if len(recorder.logs) != 0 {
		t.Errorf("logs = %q, want none for a fully removable cache", recorder.logs)
	}
	if _, err := os.Stat(filepath.Join(root, "projects", "proj-a", "README.md")); err != nil {
		t.Errorf("retained data was removed: %v", err)
	}
}

// TestResetReusedRootCachesReportsUnreadableRunHomes pins the best-effort
// contract for the run-home derivation: the failure is reported, the msb home the
// reset could name is still removed, and the reset is not reported complete.
func TestResetReusedRootCachesReportsUnreadableRunHomes(t *testing.T) {
	root := t.TempDir()
	createFileOfSize(t, filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin"), 4096)
	if err := os.WriteFile(filepath.Join(root, runsDirName), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	recorder := &recordingTB{TB: t}
	reclaimed, complete := resetReusedRootCaches(recorder, root)
	if reclaimed != 4096 {
		t.Errorf("reclaimed = %d, want the msb home's 4096 bytes", reclaimed)
	}
	if complete {
		t.Error("complete = true, want a reset that could not enumerate the run homes reported incomplete")
	}
	if len(recorder.logs) != 1 || !strings.Contains(recorder.logs[0], "read run homes under "+root) {
		t.Errorf("logs = %q, want one report of the unreadable run homes", recorder.logs)
	}
	if _, err := os.Stat(filepath.Join(root, "data", "agents-sandbox", "msb")); !os.IsNotExist(err) {
		t.Errorf("msb home survived the reset: %v", err)
	}
}

// TestResetReusedRootCachesReportsASymlinkedRunHome pins the reset's side of the
// same gap: a runs entry that is a symlink is reported instead of skipped, the
// paths the reset can name still go, and the reset is not reported complete.
func TestResetReusedRootCachesReportsASymlinkedRunHome(t *testing.T) {
	root := t.TempDir()
	createFileOfSize(t, filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin"), 4096)
	linked := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, runsDirName), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linked, filepath.Join(root, runsDirName, "opencode")); err != nil {
		t.Fatal(err)
	}

	recorder := &recordingTB{TB: t}
	reclaimed, complete := resetReusedRootCaches(recorder, root)
	if reclaimed != 4096 {
		t.Errorf("reclaimed = %d, want the msb home's 4096 bytes", reclaimed)
	}
	if complete {
		t.Error("complete = true, want a reset that could not enumerate the run homes reported incomplete")
	}
	if len(recorder.logs) != 1 || !strings.Contains(recorder.logs[0], "is a symlink") {
		t.Errorf("logs = %q, want one report of the symlinked run home", recorder.logs)
	}
	if _, err := os.Stat(filepath.Join(root, "data", "agents-sandbox", "msb")); !os.IsNotExist(err) {
		t.Errorf("msb home survived the reset: %v", err)
	}
	if _, err := os.Stat(linked); err != nil {
		t.Errorf("the reset removed the linked run home: %v", err)
	}
}

// TestResetReusedRootCachesRemovesADanglingStateLink pins the shape the symlink
// allowance exists for: a state home that is a dangling symlink is removed as a
// link, so the reset is complete and the next run's home creation does not fail on
// the leftover link.
func TestResetReusedRootCachesRemovesADanglingStateLink(t *testing.T) {
	root := t.TempDir()
	createFileOfSize(t, filepath.Join(root, "data", "agents-sandbox", "msb", "image.bin"), 4096)
	stateHome := filepath.Join(root, runsDirName, "opencode", stateDirName)
	if err := os.MkdirAll(filepath.Dir(stateHome), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "absent"), stateHome); err != nil {
		t.Fatal(err)
	}

	recorder := &recordingTB{TB: t}
	reclaimed, complete := resetReusedRootCaches(recorder, root)
	if reclaimed != 4096 {
		t.Errorf("reclaimed = %d, want the msb home's 4096 bytes", reclaimed)
	}
	if !complete {
		t.Errorf("complete = false, want the dangling state link removed (logs: %q)", recorder.logs)
	}
	if _, err := os.Lstat(stateHome); !os.IsNotExist(err) {
		t.Errorf("the dangling state link survived the reset: %v", err)
	}
}

// TestResetReusedRootCachesLogsAMeasureAndRemoveFailure pins the best-effort
// contract: a path that can be neither measured nor removed is reported twice and
// skipped, the remaining cache paths still go, and the reset is not reported
// complete.
func TestResetReusedRootCachesLogsAMeasureAndRemoveFailure(t *testing.T) {
	root := t.TempDir()
	createFileOfSize(t, filepath.Join(root, "data", "agents-sandbox"), 16)
	createFileOfSize(t, filepath.Join(root, "state", "agents-sandbox", "state.yaml"), 8)
	msbHome := MsbHomeUnderRoot(root)

	recorder := &recordingTB{TB: t}
	reclaimed, complete := resetReusedRootCaches(recorder, root)
	if reclaimed != 8 {
		t.Errorf("reclaimed = %d, want the state home's 8 bytes after the skipped cache path", reclaimed)
	}
	if complete {
		t.Error("complete = true, want a reset with a failed removal reported incomplete")
	}
	if len(recorder.logs) != 2 {
		t.Fatalf("logs = %q, want one measure failure and one remove failure", recorder.logs)
	}
	if !strings.Contains(recorder.logs[0], "budget: measure "+msbHome) {
		t.Errorf("first log = %q, want the failed measurement of %s", recorder.logs[0], msbHome)
	}
	if !strings.Contains(recorder.logs[1], "budget: remove "+msbHome) {
		t.Errorf("second log = %q, want the failed removal of %s", recorder.logs[1], msbHome)
	}
	if _, err := os.Stat(filepath.Join(root, "state")); !os.IsNotExist(err) {
		t.Errorf("state home survived the reset: %v", err)
	}
}

// TestRemoveWithinRootRemovesOnlyInsideTheRoot pins the reset's base rule: a path
// that is already gone needs no removal and is no error, a path under the root is
// removed, and a final symlink — dangling or not — is removed as a link whatever it
// points at.
func TestRemoveWithinRootRemovesOnlyInsideTheRoot(t *testing.T) {
	root := t.TempDir()
	createFileOfSize(t, filepath.Join(root, "state", stateDocumentName), 8)

	if err := removeWithinRoot(root, filepath.Join(root, "absent")); err != nil {
		t.Errorf("removeWithinRoot(missing) = %v, want no error", err)
	}
	if err := removeWithinRoot(root, filepath.Join(root, "state")); err != nil {
		t.Fatalf("removeWithinRoot(inside) = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "state")); !os.IsNotExist(err) {
		t.Errorf("an inside path survived: %v", err)
	}

	outside := t.TempDir()
	createFileOfSize(t, filepath.Join(outside, "kept"), 8)
	if err := os.MkdirAll(filepath.Join(root, runsDirName), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, runsDirName, "opencode")); err != nil {
		t.Fatal(err)
	}
	if err := removeWithinRoot(root, filepath.Join(root, runsDirName, "opencode")); err != nil {
		t.Fatalf("removeWithinRoot(final symlink) = %v, want the link removed", err)
	}
	if _, err := os.Lstat(filepath.Join(root, runsDirName, "opencode")); !os.IsNotExist(err) {
		t.Errorf("the final symlink survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "kept")); err != nil {
		t.Errorf("the final symlink's target was deleted: %v", err)
	}

	dangling := filepath.Join(root, runsDirName, "dangling")
	if err := os.Symlink(filepath.Join(outside, "absent"), dangling); err != nil {
		t.Fatal(err)
	}
	if err := removeWithinRoot(root, dangling); err != nil {
		t.Fatalf("removeWithinRoot(dangling symlink) = %v, want the link removed", err)
	}
	if _, err := os.Lstat(dangling); !os.IsNotExist(err) {
		t.Errorf("the dangling symlink survived: %v", err)
	}
}

// TestRemoveWithinRootRefusesALinkedComponent pins the containment rule: a path
// with a symlinked component between the root and its parent is refused before
// anything is deleted, whether the link resolves outside the root or back inside
// it, while a leaf that is absent under such an ancestor needs no removal either.
func TestRemoveWithinRootRefusesALinkedComponent(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	createFileOfSize(t, filepath.Join(outside, "kept"), 8)

	via := filepath.Join(root, "via")
	if err := os.Symlink(outside, via); err != nil {
		t.Fatal(err)
	}
	requireRemoveRefusal(t, removeWithinRoot(root, filepath.Join(via, "kept")), via, "is a symlink")
	if _, err := os.Stat(filepath.Join(outside, "kept")); err != nil {
		t.Errorf("a linked-ancestor path was deleted: %v", err)
	}
	if err := removeWithinRoot(root, filepath.Join(via, "absent")); err != nil {
		t.Errorf("removeWithinRoot(linked ancestor, absent leaf) = %v, want no error", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "kept")); err != nil {
		t.Errorf("an absent leaf under a linked ancestor removed something: %v", err)
	}

	innerTarget := filepath.Join(root, "projects", "p")
	createFileOfSize(t, filepath.Join(innerTarget, "agents-sandbox", "msb", "image.bin"), 8)
	if err := os.Symlink(innerTarget, filepath.Join(root, "data")); err != nil {
		t.Fatal(err)
	}
	innerLink := filepath.Join(root, "data")
	requireRemoveRefusal(
		t,
		removeWithinRoot(root, filepath.Join(innerLink, "agents-sandbox", "msb")),
		innerLink,
		"is a symlink",
	)
	if _, err := os.Stat(filepath.Join(innerTarget, "agents-sandbox", "msb", "image.bin")); err != nil {
		t.Errorf("the inner link's target was deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "projects", "p", "agents-sandbox", "msb")); err != nil {
		t.Errorf("the real path behind the inner link was deleted: %v", err)
	}
}

// TestRemoveWithinRootRefusesANonCleanPath pins the spelling rule: a path outside
// the root is refused, and so is a non-clean one, because filepath.Dir cleans a ".."
// out while the kernel resolves it after whatever the component before it resolved
// to. A ".." after a symlinked component would therefore delete beside the link's
// target, and a trailing ".." would empty the root itself.
func TestRemoveWithinRootRefusesANonCleanPath(t *testing.T) {
	outer := t.TempDir()
	root := filepath.Join(outer, "root")
	if err := os.MkdirAll(root, 0o750); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(outer, "sibling")
	createFileOfSize(t, sibling, 8)
	victim := filepath.Join(root, "victim", "kept")
	createFileOfSize(t, victim, 8)

	requireRemoveRefusal(t, removeWithinRoot(root, filepath.Join(root, "..", "sibling")), "is not under")
	if _, err := os.Stat(sibling); err != nil {
		t.Errorf("a path outside the root was deleted: %v", err)
	}

	separator := string(filepath.Separator)
	linkTarget := filepath.Join(outer, "holder", "sub")
	if err := os.MkdirAll(linkTarget, 0o750); err != nil {
		t.Fatal(err)
	}
	outsideVictim := filepath.Join(outer, "holder", "victim", "kept")
	createFileOfSize(t, outsideVictim, 8)
	if err := os.Symlink(linkTarget, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	dotted := root + separator + "link" + separator + ".." + separator + "victim" + separator + "kept"
	requireRemoveRefusal(t, removeWithinRoot(root, dotted), "is not clean")
	if _, err := os.Stat(outsideVictim); err != nil {
		t.Errorf("a dotted path through a link deleted outside the root: %v", err)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("a dotted path through a link deleted inside the root: %v", err)
	}

	if err := os.MkdirAll(filepath.Join(root, "x"), 0o750); err != nil {
		t.Fatal(err)
	}
	requireRemoveRefusal(t, removeWithinRoot(root, root+separator+"x"+separator+".."), "is not clean")
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("a trailing parent emptied the root: %v", err)
	}
}

// TestRemoveWithinRootDoesNotInspectTheRoot pins that the walk starts below the
// root: a child of a root reached through a symlink is still removed, because the
// root itself may legitimately be a link (macOS /var, for one).
func TestRemoveWithinRootDoesNotInspectTheRoot(t *testing.T) {
	realRoot := filepath.Join(t.TempDir(), "real-root")
	if err := os.MkdirAll(filepath.Join(realRoot, "state"), 0o750); err != nil {
		t.Fatal(err)
	}
	createFileOfSize(t, filepath.Join(realRoot, "state", stateDocumentName), 8)
	linkedRoot := filepath.Join(t.TempDir(), "linked-root")
	if err := os.Symlink(realRoot, linkedRoot); err != nil {
		t.Fatal(err)
	}

	if err := removeWithinRoot(linkedRoot, filepath.Join(linkedRoot, "state")); err != nil {
		t.Fatalf("removeWithinRoot(linked root) = %v, want the child removed through the root link", err)
	}
	if _, err := os.Stat(filepath.Join(realRoot, "state")); !os.IsNotExist(err) {
		t.Errorf("a child under a linked root survived: %v", err)
	}
}

// requireRemoveRefusal fails unless err names every fragment, which is how the
// refusal cases pin both the rule and the path it reported.
func requireRemoveRefusal(t *testing.T, err error, fragments ...string) {
	t.Helper()

	if err == nil {
		t.Fatal("removeWithinRoot = nil, want a refusal")
	}
	for _, fragment := range fragments {
		if !strings.Contains(err.Error(), fragment) {
			t.Errorf("removeWithinRoot = %v, want a refusal containing %q", err, fragment)
		}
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

	recorder := &recordingTB{TB: t}
	SweepVolumes(recorder, root, binary, "test")

	if removed := callArgs(readCalls(t, log), "volume remove"); len(removed) != 0 {
		t.Errorf("removed = %v, want nothing when a state is unreadable", removed)
	}
	if len(recorder.logs) != 1 || !strings.Contains(recorder.logs[0], "parse state") {
		t.Errorf("logs = %q, want one report of the unprovable keep set", recorder.logs)
	}
}

// TestSweepVolumesFailsClosedOnUnreadableRunHomes pins the keep set's other
// source: when the run homes cannot be listed, the sweep cannot prove any volume
// unreferenced, so it removes none.
func TestSweepVolumesFailsClosedOnUnreadableRunHomes(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, runsDirName), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "calls")
	binary := writeFakeLauncher(t, `#!/bin/sh
printf '%s\n' "$*" >> '`+log+`'
case "$1 $2" in
"volume list")
  printf '[{"name":"vol-orphan"}]\n'
  ;;
esac
`)

	recorder := &recordingTB{TB: t}
	SweepVolumes(recorder, root, binary, "test")

	if removed := callArgs(readCalls(t, log), "volume remove"); len(removed) != 0 {
		t.Errorf("removed = %v, want nothing when the run homes are unreadable", removed)
	}
	if len(recorder.logs) != 1 || !strings.Contains(recorder.logs[0], "read run homes under "+root) {
		t.Errorf("logs = %q, want one report of the unreadable run homes", recorder.logs)
	}
}

// TestSweepVolumesReportsAListingFailure pins the listing gate: a volume listing
// that cannot run leaves the sweep nothing to remove, and the child's own failure
// is what it reports, not a misread of an empty listing.
func TestSweepVolumesReportsAListingFailure(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls")
	binary := writeFakeLauncher(t, `#!/bin/sh
printf '%s\n' "$*" >> '`+log+`'
case "$1 $2" in
"volume list")
  printf 'volume-list-broke\n' >&2
  exit 3
  ;;
esac
`)

	recorder := &recordingTB{TB: t}
	SweepVolumes(recorder, t.TempDir(), binary, "test")

	if removed := callArgs(readCalls(t, log), "volume remove"); len(removed) != 0 {
		t.Errorf("removed = %v, want nothing when the listing fails", removed)
	}
	if len(recorder.logs) != 1 || !strings.Contains(recorder.logs[0], "volume-list-broke") {
		t.Errorf("logs = %q, want one report of the failed listing", recorder.logs)
	}
}

// TestSweepVolumesReportsASandboxListFailure pins the mounted-volume gate: a
// sandbox listing that cannot run leaves the sweep unable to prove a volume
// unmounted, so it removes nothing.
func TestSweepVolumesReportsASandboxListFailure(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls")
	binary := writeFakeLauncher(t, `#!/bin/sh
printf '%s\n' "$*" >> '`+log+`'
case "$1 $2" in
"volume list")
  printf '[{"name":"vol-orphan"}]\n'
  ;;
"sandbox list")
  printf 'sandbox-list-broke\n' >&2
  exit 4
  ;;
esac
`)

	recorder := &recordingTB{TB: t}
	SweepVolumes(recorder, t.TempDir(), binary, "test")

	if removed := callArgs(readCalls(t, log), "volume remove"); len(removed) != 0 {
		t.Errorf("removed = %v, want nothing when the sandbox listing fails", removed)
	}
	if len(recorder.logs) != 1 || !strings.Contains(recorder.logs[0], "sandbox-list-broke") {
		t.Errorf("logs = %q, want one report of the failed sandbox listing", recorder.logs)
	}
}

// TestSweepVolumesReportsASandboxInspectFailure pins the mount-inspection gate: a
// sandbox whose mounts cannot be read leaves the sweep unable to prove a volume
// unmounted, so it removes nothing.
func TestSweepVolumesReportsASandboxInspectFailure(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls")
	binary := writeFakeLauncher(t, `#!/bin/sh
printf '%s\n' "$*" >> '`+log+`'
case "$1 $2" in
"volume list")
  printf '[{"name":"vol-orphan"}]\n'
  ;;
"sandbox list")
  printf 'sb-1\n'
  ;;
"sandbox inspect")
  printf 'sandbox-inspect-broke\n' >&2
  exit 5
  ;;
esac
`)

	recorder := &recordingTB{TB: t}
	SweepVolumes(recorder, t.TempDir(), binary, "test")

	if removed := callArgs(readCalls(t, log), "volume remove"); len(removed) != 0 {
		t.Errorf("removed = %v, want nothing when a sandbox inspection fails", removed)
	}
	if len(recorder.logs) != 1 || !strings.Contains(recorder.logs[0], "sandbox-inspect-broke") {
		t.Errorf("logs = %q, want one report of the failed inspection", recorder.logs)
	}
}

// TestSweepVolumesLogsARemovalFailureAndContinues pins the per-volume arm: a
// failed removal is reported with the child's stderr, the volume is not reported
// as removed, and the sweep goes on to the next one.
func TestSweepVolumesLogsARemovalFailureAndContinues(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls")
	binary := writeFakeLauncher(t, `#!/bin/sh
printf '%s\n' "$*" >> '`+log+`'
case "$*" in
"volume list --format json")
  printf '[{"name":"vol-stuck"},{"name":"vol-stale"}]\n'
  ;;
"volume remove --force --yes vol-stuck")
  printf 'volume-remove-broke\n' >&2
  exit 6
  ;;
esac
`)

	recorder := &recordingTB{TB: t}
	SweepVolumes(recorder, t.TempDir(), binary, "test")

	if removed := callArgs(readCalls(t, log), "volume remove"); !slices.Equal(removed, []string{
		"--force --yes vol-stuck", "--force --yes vol-stale",
	}) {
		t.Errorf("removed = %v, want both volumes attempted", removed)
	}
	logs := strings.Join(recorder.logs, "\n")
	if !strings.Contains(logs, "remove volume vol-stuck") || !strings.Contains(logs, "volume-remove-broke") {
		t.Errorf("logs = %q, want the failed removal with docker's output", recorder.logs)
	}
	if strings.Contains(logs, "removed unreferenced home volume vol-stuck") {
		t.Errorf("logs = %q, want no removal reported for the failed volume", recorder.logs)
	}
	if !strings.Contains(logs, "removed unreferenced home volume vol-stale") {
		t.Errorf("logs = %q, want the successful removal reported", recorder.logs)
	}
}

// TestMountedVolumeNamesKeepsOnlyNamedMounts pins the mount filter: a named mount
// pins its source, a bind mount does not, and an empty source is no volume at all.
// The bind mount comes first, so skipping the loop's entry cannot stand in for
// skipping the whole list.
func TestMountedVolumeNamesKeepsOnlyNamedMounts(t *testing.T) {
	binary := writeFakeLauncher(t, `#!/bin/sh
case "$1 $2" in
"sandbox list")
  printf 'sb-1\n'
  ;;
"sandbox inspect")
  printf '%s\n' '{"mounts":[{"kind":"bind","source":"vol-bind"},{"kind":"named","source":"vol-named"},{"kind":"named","source":""}]}'
  ;;
esac
`)

	mounted, err := mountedVolumeNames(t.TempDir(), binary)
	if err != nil {
		t.Fatalf("mountedVolumeNames: %v", err)
	}
	if want := map[string]struct{}{"vol-named": {}}; !maps.Equal(mounted, want) {
		t.Errorf("mounted = %v, want %v", mapKeys(mounted), mapKeys(want))
	}
}

// TestListVolumeNamesReportsALaunchFailure pins the listing pass-through: a
// launcher that cannot list volumes is reported with its own stderr, not as a
// parse failure of an output it never produced.
func TestListVolumeNamesReportsALaunchFailure(t *testing.T) {
	binary := writeFakeLauncher(t, `#!/bin/sh
printf 'volume-list-broke\n' >&2
exit 3
`)

	_, err := listVolumeNames(t.TempDir(), binary)
	if err == nil || !strings.Contains(err.Error(), "volume-list-broke") {
		t.Fatalf("listVolumeNames error = %v, want the launcher failure", err)
	}
}

// TestListVolumeNamesPreservesTheJSONSyntaxCause pins the parse wrap: an
// unparsable listing carries the syntax error, not just its message.
func TestListVolumeNamesPreservesTheJSONSyntaxCause(t *testing.T) {
	binary := writeFakeLauncher(t, `#!/bin/sh
printf 'not json\n'
`)

	_, err := listVolumeNames(t.TempDir(), binary)
	if err == nil || !strings.Contains(err.Error(), "parse `volume list --format json`") {
		t.Fatalf("listVolumeNames error = %v, want the parse failure", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("listVolumeNames error = %v, want the syntax error preserved", err)
	}
}

// TestInspectSandboxMountsReportsALaunchFailure pins the inspection
// pass-through: a launcher that cannot inspect a sandbox is reported with its own
// stderr, not as a parse failure of an output it never produced.
func TestInspectSandboxMountsReportsALaunchFailure(t *testing.T) {
	binary := writeFakeLauncher(t, `#!/bin/sh
printf 'sandbox-inspect-broke\n' >&2
exit 4
`)

	_, err := inspectSandboxMounts(t.TempDir(), binary, "sb-1")
	if err == nil || !strings.Contains(err.Error(), "sandbox-inspect-broke") {
		t.Fatalf("inspectSandboxMounts error = %v, want the launcher failure", err)
	}
}

// TestInspectSandboxMountsPreservesTheJSONSyntaxCause pins the inspection parse
// wrap: an unparsable inspection carries the syntax error, not just its message.
func TestInspectSandboxMountsPreservesTheJSONSyntaxCause(t *testing.T) {
	binary := writeFakeLauncher(t, `#!/bin/sh
printf 'not json\n'
`)

	_, err := inspectSandboxMounts(t.TempDir(), binary, "sb-1")
	if err == nil || !strings.Contains(err.Error(), "parse `sandbox inspect sb-1 --format json`") {
		t.Fatalf("inspectSandboxMounts error = %v, want the parse failure", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("inspectSandboxMounts error = %v, want the syntax error preserved", err)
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
