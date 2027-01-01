package state

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
)

func TestFormatKeys(t *testing.T) {
	got := FormatKeys([]Key{
		{Slug: "legacy-aBc1234D"},
		{Slug: "proj-aBc1234D", Agent: "opencode"},
	})
	if got != "legacy-aBc1234D, proj-aBc1234D/opencode" {
		t.Fatalf("FormatKeys = %q, want %q", got, "legacy-aBc1234D, proj-aBc1234D/opencode")
	}
}

// TestFormatKeysSortsUnorderedInput pins the sort: the labels must come out
// ordered regardless of the order the reference map accumulated them.
func TestFormatKeysSortsUnorderedInput(t *testing.T) {
	got := FormatKeys([]Key{
		{Slug: "zeta-aBc1234D", Agent: "opencode"},
		{Slug: "alpha-aBc1234D"},
	})
	if got != "alpha-aBc1234D, zeta-aBc1234D/opencode" {
		t.Fatalf("FormatKeys = %q, want sorted %q", got, "alpha-aBc1234D, zeta-aBc1234D/opencode")
	}
}

// TestVolumeReferenceScansSkipsNonStateEntries pins the state-file filter: a
// stray file that is not state.yaml, and a directory named state.yaml, are not
// project state. Reading either as state would fail the whole removal scan
// closed.
func TestVolumeReferenceScansSkipsNonStateEntries(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	stray := Key{Slug: "stray-aBc1234D", Agent: "opencode"}
	if err := os.MkdirAll(KeyDir(stray), 0o700); err != nil {
		t.Fatalf("mkdir key dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(KeyDir(stray), "notes.txt"), []byte("not state"), 0o600); err != nil {
		t.Fatalf("write stray file: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(stateRoot(), "dirlike-aBc1234D", "state.yaml"), 0o700); err != nil {
		t.Fatalf("mkdir dir named state.yaml: %v", err)
	}

	references, _, err := VolumeReferenceScans()
	if err != nil {
		t.Fatalf("VolumeReferenceScans: %v", err)
	}
	if len(references) != 0 {
		t.Fatalf("references = %v, want empty (no real project state)", references)
	}
}

// TestVolumeReferenceScansSkipsTooDeepStateFile pins the layout guard: a
// state.yaml deeper than the two known layouts is not a project state. Reading
// it as the zero key would read the launcher-global root document instead.
func TestVolumeReferenceScansSkipsTooDeepStateFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	deep := filepath.Join(stateRoot(), "deep-aBc1234D", "opencode", "nested")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatalf("mkdir deep tree: %v", err)
	}
	if err := os.WriteFile(filepath.Join(deep, "state.yaml"), []byte("home_volume: vol\n"), 0o600); err != nil {
		t.Fatalf("write deep state: %v", err)
	}

	references, _, err := VolumeReferenceScans()
	if err != nil {
		t.Fatalf("VolumeReferenceScans: %v", err)
	}
	if len(references) != 0 {
		t.Fatalf("references = %v, want empty (state.yaml too deep is not a project state)", references)
	}
}

// TestVolumeReferenceScansErrorsOnUnreadableRoot pins the fail-closed walk: an
// unreadable state root surfaces as an error rather than being mistaken for the
// "no state root" no-op, which would let a destructive removal proceed.
func TestVolumeReferenceScansErrorsOnUnreadableRoot(t *testing.T) {
	requireNonRoot(t)
	configpathstest.WithMockConfigPaths(t)
	if err := os.Chmod(stateRoot(), 0o000); err != nil {
		t.Fatalf("chmod state root: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(stateRoot(), 0o750) })

	if _, _, err := VolumeReferenceScans(); err == nil {
		t.Fatal("VolumeReferenceScans() error = nil, want a walk error for an unreadable root")
	}
}

func TestVolumeReferenceScansScansBothLayouts(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	perAgent := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	legacy := Key{Slug: "legacy-aBc1234D"}
	vol := "agents-sandbox-home-proj-aBc1234D-opencode-20260812T123456"
	if err := writeState(perAgent, HomeState{HomeVolume: vol}); err != nil {
		t.Fatalf("write per-agent state: %v", err)
	}
	if err := writeState(legacy, HomeState{HomeVolume: vol}); err != nil {
		t.Fatalf("write legacy state: %v", err)
	}

	references, _, err := VolumeReferenceScans()
	if err != nil {
		t.Fatalf("VolumeReferenceScans: %v", err)
	}
	got := map[Key]bool{}
	for _, key := range references[vol] {
		got[key] = true
	}
	if len(got) != 2 || !got[perAgent] || !got[legacy] {
		t.Fatalf("references[%q] = %v, want the per-agent and legacy keys", vol, references[vol])
	}
}

func TestVolumeReferenceScansProtectsPendingRecoveredVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	vol := "agents-sandbox-home-legacy-aBc1234D-opencode-20260812T123456"
	if err := writeState(key, HomeState{RecoveredHomeVolume: vol}); err != nil {
		t.Fatalf("write state: %v", err)
	}

	references, _, err := VolumeReferenceScans()
	if err != nil {
		t.Fatalf("VolumeReferenceScans: %v", err)
	}
	keys := references[vol]
	if len(keys) != 1 || keys[0] != key {
		t.Fatalf("references[%q] = %v, want [%v]", vol, keys, key)
	}
}

func TestVolumeReferenceScansSkipsStateWithoutAVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	if err := writeState(key, HomeState{ImageDigest: "sha256:abc"}); err != nil {
		t.Fatalf("write state: %v", err)
	}

	references, _, err := VolumeReferenceScans()
	if err != nil {
		t.Fatalf("VolumeReferenceScans: %v", err)
	}
	if len(references) != 0 {
		t.Fatalf("references = %v, want empty (state records no home volume)", references)
	}
}

// TestVolumeReferenceScansSplitHomeAndRetainedRoles pins the role split the
// combined scan reports: a state's settled home (or pending recovery) is the
// home reference, its retained replacement is a separate entry, and states
// that carry only one of the roles surface only there.
func TestVolumeReferenceScansSplitHomeAndRetainedRoles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	perAgent := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	legacy := Key{Slug: "legacy-aBc1234D"}
	retained := "agents-sandbox-home-proj-aBc1234D-opencode-20260812T123456"
	homeVolume := "agents-sandbox-home-proj-aBc1234D-opencode-20260812T120000"
	if err := writeState(
		perAgent,
		HomeState{HomeVolume: homeVolume, RetainedHomeVolumes: []string{retained}},
	); err != nil {
		t.Fatalf("write per-agent state: %v", err)
	}
	if err := writeState(
		legacy,
		HomeState{RecoveredHomeVolume: homeVolume, RetainedHomeVolumes: []string{retained}},
	); err != nil {
		t.Fatalf("write legacy state: %v", err)
	}
	if err := writeState(
		Key{Slug: "settled-aBc1234D", Agent: "opencode"},
		HomeState{HomeVolume: homeVolume},
	); err != nil {
		t.Fatalf("write settled state: %v", err)
	}
	settled := Key{Slug: "settled-aBc1234D", Agent: "opencode"}

	homes, retainedReferences, err := VolumeReferenceScans()
	if err != nil {
		t.Fatalf("VolumeReferenceScans: %v", err)
	}
	homeKeys := map[Key]bool{}
	for _, key := range homes[homeVolume] {
		homeKeys[key] = true
	}
	if len(homeKeys) != 3 || !homeKeys[perAgent] || !homeKeys[legacy] || !homeKeys[settled] {
		t.Fatalf(
			"home references[%q] = %v, want the per-agent, legacy, and settled keys",
			homeVolume,
			homes[homeVolume],
		)
	}
	if _, pending := homes[retained]; pending {
		t.Errorf("the retained replacement %q must not surface as a home reference", retained)
	}
	retainedKeys := map[Key]bool{}
	for _, key := range retainedReferences[retained] {
		retainedKeys[key] = true
	}
	if len(retainedKeys) != 2 || !retainedKeys[perAgent] || !retainedKeys[legacy] {
		t.Fatalf(
			"retained references[%q] = %v, want the per-agent and legacy keys",
			retained,
			retainedReferences[retained],
		)
	}
	if _, settled := retainedReferences[homeVolume]; settled {
		t.Errorf("the recorded home volume %q must not surface as a retained record", homeVolume)
	}
}

func TestVolumeReferenceScansReportsEveryRetainedRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	if err := writeState(key, HomeState{
		RetainedHomeVolumes: []string{"vol-retained-a", "vol-retained-b"},
	}); err != nil {
		t.Fatalf("write state: %v", err)
	}

	_, retainedReferences, err := VolumeReferenceScans()
	if err != nil {
		t.Fatalf("VolumeReferenceScans: %v", err)
	}
	for _, name := range []string{"vol-retained-a", "vol-retained-b"} {
		if keys := retainedReferences[name]; len(keys) != 1 || keys[0] != key {
			t.Errorf("retained references[%q] = %v, want [%v]", name, keys, key)
		}
	}
}

func TestVolumeReferenceScansIgnoresRootState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := writeRootState(RootState{Migrations: map[string]Migration{
		"runtime_home": {Status: MigrationCompleted},
	}}); err != nil {
		t.Fatalf("write root state: %v", err)
	}

	references, _, err := VolumeReferenceScans()
	if err != nil {
		t.Fatalf("VolumeReferenceScans: %v", err)
	}
	if len(references) != 0 {
		t.Fatalf("references = %v, want empty (root state is not a project state)", references)
	}
}

// missingStatePaths overrides only UserStateDir so the state root is genuinely
// absent: the shared mock recreates the directory on every UserStateDir call, so
// it cannot exercise the "user deleted launcher state" path on its own.
type missingStatePaths struct {
	configpaths.ConfigPaths

	stateDir string
}

func (m missingStatePaths) UserStateDir() string { return m.stateDir }

func TestVolumeReferenceScansEmptyWhenNoStateDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	base := configpaths.Get()
	configpaths.Get = func() configpaths.ConfigPaths {
		return missingStatePaths{ConfigPaths: base, stateDir: filepath.Join(t.TempDir(), "absent")}
	}

	references, _, err := VolumeReferenceScans()
	if err != nil {
		t.Fatalf("VolumeReferenceScans: %v", err)
	}
	if len(references) != 0 {
		t.Fatalf("references = %v, want empty", references)
	}
}

func TestVolumeReferenceScansErrorsOnUnreadableDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: chmod 0 does not block directory reads")
	}
	configpathstest.WithMockConfigPaths(t)
	blocked := filepath.Join(configpaths.Get().UserStateDir(), "blocked")
	if err := os.MkdirAll(blocked, 0o000); err != nil {
		t.Fatalf("mkdir blocked: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o750) })
	if _, _, err := VolumeReferenceScans(); err == nil {
		t.Fatal("VolumeReferenceScans() error = nil, want a walk error")
	} else {
		if _, ok := errors.AsType[*fs.PathError](err); !ok {
			t.Fatalf("HomeVolumeReferences() error = %v, want a wrapped *fs.PathError", err)
		}
	}
}

func TestVolumeReferenceScansErrorsOnCorruptStateFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := KeyDir(Key{Slug: "proj-aBc1234D", Agent: "opencode"})
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.yaml"), []byte("home_volume: ["), 0o600); err != nil {
		t.Fatalf("write corrupt state: %v", err)
	}
	if _, _, err := VolumeReferenceScans(); err == nil {
		t.Fatal("VolumeReferenceScans() error = nil, want a parse failure to fail closed")
	}
}

func TestImageReferencesScansPerAgentStates(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	if err := writeState(key, HomeState{ImageDigest: "sha256:abc"}); err != nil {
		t.Fatalf("write per-agent state: %v", err)
	}

	references, err := ImageReferences()
	if err != nil {
		t.Fatalf("ImageReferences: %v", err)
	}
	ref := naming.RunnerImageRef(key.Slug, key.Agent)
	keys := references[ref]
	if len(keys) != 1 || keys[0] != key {
		t.Fatalf("references[%q] = %v, want [%v]", ref, keys, key)
	}
	// A project also owns the pre-change prefixed reference an earlier version's
	// image sits under, so a legacy image is not removable while the state exists.
	legacy := naming.DockerImageRef(key.Slug, key.Agent)
	legacyKeys := references[legacy]
	if len(legacyKeys) != 1 || legacyKeys[0] != key {
		t.Fatalf("references[%q] = %v, want [%v]", legacy, legacyKeys, key)
	}
}

func TestImageReferencesIgnoresLegacyAgentlessState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	legacy := Key{Slug: "legacy-aBc1234D"}
	if err := writeState(legacy, HomeState{HomeVolume: "vol"}); err != nil {
		t.Fatalf("write legacy state: %v", err)
	}

	references, err := ImageReferences()
	if err != nil {
		t.Fatalf("ImageReferences: %v", err)
	}
	if len(references) != 0 {
		t.Fatalf("references = %v, want empty (no per-agent runner ref for a legacy key)", references)
	}
}

func TestImageReferencesErrorsOnUnreadableDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: chmod 0 does not block directory reads")
	}
	configpathstest.WithMockConfigPaths(t)
	blocked := filepath.Join(configpaths.Get().UserStateDir(), "blocked")
	if err := os.MkdirAll(blocked, 0o000); err != nil {
		t.Fatalf("mkdir blocked: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o750) })
	if _, err := ImageReferences(); err == nil {
		t.Fatal("ImageReferences() error = nil, want a walk error")
	}
}

func TestImageReferencesErrorsOnCorruptStateFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := KeyDir(Key{Slug: "proj-aBc1234D", Agent: "opencode"})
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.yaml"), []byte("image_digest: ["), 0o600); err != nil {
		t.Fatalf("write corrupt state: %v", err)
	}
	if _, err := ImageReferences(); err == nil {
		t.Fatal("ImageReferences() error = nil, want a parse failure to fail closed")
	}
}
