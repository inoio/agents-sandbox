package state

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestNetworkFingerprintSurvivesStateRoundTrip pins that the network
// fingerprint persisted to disk still compares equal to the desired policy, so
// a run does not see a spurious "network policy changed" and rebuild the VM.
func TestNetworkFingerprintSurvivesStateRoundTrip(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := Key{Slug: "netproj-aBc1234D", Agent: "opencode"}
	policy := network.Policy{
		Profiles:    []network.Profile{network.ProfilePrivate},
		EgressAllow: []string{"api.example.com", "*.example.com"},
		DNSServers:  []string{"1.1.1.1"},
	}
	if err := writeState(k, HomeState{
		HomeVolume:   "vol",
		ImageDigest:  "sha256:abc",
		NetworkState: BuildNetworkState(policy),
	}); err != nil {
		t.Fatalf("writeState: %v", err)
	}

	st, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if NetworkChanged(st.NetworkState, policy) {
		t.Errorf("network fingerprint did not survive the state round trip: %+v", st.NetworkState)
	}
}

// TestRecordedEmptyEntriesSurviveStateRoundTrip pins that a setting recorded
// as empty (no mounts, no env) reads back as recorded-empty, not as absent:
// absent entries mean the state predates them, which hides the previous value
// when the setting later changes.
func TestRecordedEmptyEntriesSurviveStateRoundTrip(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := Key{Slug: "entriesproj-aBc1234D", Agent: "opencode"}
	if err := writeState(k, HomeState{
		HomeVolume: "vol",
		EnvState:   BuildEnvState(nil),
		MountState: BuildMountState(nil),
	}); err != nil {
		t.Fatalf("writeState: %v", err)
	}

	st, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st.EnvState.Entries == nil || st.MountState.Entries == nil {
		t.Errorf("empty entries read back as absent: env %#v, mounts %#v", st.EnvState.Entries, st.MountState.Entries)
	}
	if st.SecretState.Entries != nil {
		t.Errorf("an unrecorded fingerprint read back with entries %#v, want absent", st.SecretState.Entries)
	}
}

// TestHomeManifestSurvivesStateRoundTrip pins that HomeState.HomeManifest
// persists verbatim across a state write and read, and that an empty manifest
// is omitted from the YAML document.
func TestHomeManifestSurvivesStateRoundTrip(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := Key{Slug: "manifestproj-aBc1234D", Agent: "opencode"}
	manifest := `{"v":1,"e":[{"p":"config/app.conf","k":"file","m":420,"s":12,"t":42,"d":"` +
		strings.Repeat("a", 64) + `"}]}`
	if err := writeState(k, HomeState{
		HomeVolume:   "vol",
		ImageDigest:  "sha256:abc",
		HomeManifest: manifest,
	}); err != nil {
		t.Fatalf("writeState: %v", err)
	}

	st, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st.HomeManifest != manifest {
		t.Errorf("HomeManifest = %q, want %q", st.HomeManifest, manifest)
	}
	data, err := os.ReadFile(stateFile(k))
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	if !strings.Contains(string(data), "home_manifest:") {
		t.Errorf("state file omits home_manifest:\n%s", data)
	}

	emptyKey := Key{Slug: "emptymanifestproj-aBc1234D", Agent: "opencode"}
	if err := writeState(emptyKey, HomeState{HomeVolume: "vol", ImageDigest: "sha256:abc"}); err != nil {
		t.Fatalf("writeState empty: %v", err)
	}
	emptyData, err := os.ReadFile(stateFile(emptyKey))
	if err != nil {
		t.Fatalf("read empty state file: %v", err)
	}
	if strings.Contains(string(emptyData), "home_manifest") {
		t.Errorf("empty HomeManifest was not omitted:\n%s", emptyData)
	}
}

func TestStateFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := Key{Slug: "testproj-aBc1234D", Agent: "opencode"}
	f := stateFile(k)
	if filepath.Base(f) != "state.yaml" {
		t.Errorf("expected state.yaml basename, got %q", filepath.Base(f))
	}
	if !filepath.IsAbs(f) {
		t.Error("expected absolute path")
	}
}

func TestReadState_NoFileReturnsErrStateNotFound(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := Key{Slug: "nonexistentproj-xyz", Agent: "opencode"}
	result, err := ReadState(k)
	if !errors.Is(err, ErrStateNotFound) {
		t.Fatalf("expected ErrStateNotFound for missing file, got: %v", err)
	}
	if result != nil {
		t.Fatalf("expected nil result for missing file, got: %v", result)
	}
}

func TestWriteAndReadState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "myproj-aBc1234D", Agent: "opencode"}
	digest := "sha256:deadbeef1234"

	err := writeState(k, HomeState{
		HomeVolume:  "agents-sandbox-home-myproj-20260806T143022",
		ImageDigest: digest,
	})
	if err != nil {
		t.Fatalf("writeState: %v", err)
	}

	result, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if result.HomeVolume != "agents-sandbox-home-myproj-20260806T143022" {
		t.Errorf("HomeVolume = %q, want %q", result.HomeVolume, "agents-sandbox-home-myproj-20260806T143022")
	}
	if result.ImageDigest != digest {
		t.Errorf("ImageDigest = %q, want %q", result.ImageDigest, digest)
	}

	fpath := filepath.Join(configpaths.Get().UserStateDir(), k.Slug, k.Agent, "state.yaml")
	if _, err := os.Stat(fpath); err != nil {
		t.Errorf("state file should exist at %s: %v", fpath, err)
	}
}

func TestWriteStateCreatesDirectory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "newproj-a", Agent: "opencode"}

	err := writeState(k, HomeState{HomeVolume: "vol", ImageDigest: "d1"})
	if err != nil {
		t.Fatalf("writeState: %v", err)
	}

	dir := filepath.Join(configpaths.Get().UserStateDir(), k.Slug, k.Agent)
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("state dir should exist: %v", err)
	}
	if !info.IsDir() {
		t.Error("expected directory")
	}
}

func TestReadState_CorruptedYAML(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "corruptproj", Agent: "opencode"}

	sdir := KeyDir(k)
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, sdir, "state.yaml", "not: valid: yaml: [")

	_, err := ReadState(k)
	if !errors.Is(err, ErrStateUnparsable) {
		t.Fatalf("ReadState() error = %v, want ErrStateUnparsable", err)
	}
}

func TestNewHomeState(t *testing.T) {
	st := NewHomeState("vol", "sha256:digest")
	if st.HomeVolume != "vol" {
		t.Errorf("HomeVolume = %q, want vol", st.HomeVolume)
	}
	if st.ImageDigest != "sha256:digest" {
		t.Errorf("ImageDigest = %q, want sha256:digest", st.ImageDigest)
	}
	if st.EnvState.Hash != "" || len(st.EnvState.Entries) != 0 {
		t.Errorf("EnvState should be zeroed, got %+v", st.EnvState)
	}
	if st.SecretState.Hash != "" || len(st.SecretState.Entries) != 0 {
		t.Errorf("SecretState should be zeroed, got %+v", st.SecretState)
	}
}

func TestFingerprintsApply(t *testing.T) {
	f := Fingerprints{
		Env:     EnvState{Hash: "env"},
		Secret:  SecretState{Hash: "secret"},
		Network: NetworkState{Hash: "network"},
		Mount:   MountState{Hash: "mount"},
	}
	st := f.Apply(NewHomeState("vol", "sha256:digest"))
	if st.HomeVolume != "vol" || st.ImageDigest != "sha256:digest" {
		t.Errorf("Apply must preserve home volume/digest, got %+v", st)
	}
	if st.EnvState.Hash != "env" || st.SecretState.Hash != "secret" ||
		st.NetworkState.Hash != "network" || st.MountState.Hash != "mount" {
		t.Errorf("Apply did not copy all fingerprints, got %+v", st)
	}
	if st.LearnRecording {
		t.Errorf("Apply without a recording fingerprint must clear the marker, got %+v", st)
	}
	for index, want := range []bool{true, false} {
		applied := Fingerprints{LearnRecording: want}.Apply(NewHomeState("vol", "sha256:digest"))
		if applied.LearnRecording != want {
			t.Fatalf(
				"Apply with LearnRecording %v wrote marker %v (case %d)",
				want, applied.LearnRecording, index,
			)
		}
	}
}

func TestRemoveHomeStateIf(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "myproj", Agent: "opencode"}

	writeState(k, HomeState{HomeVolume: "vol", ImageDigest: "d1"})

	statePath := filepath.Join(configpaths.Get().UserStateDir(), k.Slug, k.Agent, "state.yaml")
	if _, err := os.Stat(statePath); os.IsNotExist(err) {
		t.Fatal("state file should exist before RemoveHomeStateIf")
	}

	RemoveHomeStateIf(k, removeAlways)

	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Errorf("state file should be removed, but still exists")
	}
	stDir := filepath.Join(configpaths.Get().UserStateDir(), k.Slug, k.Agent)
	if _, err := os.Stat(stDir); !os.IsNotExist(err) {
		t.Errorf("state dir should be removed, but still exists")
	}
}

// TestRemoveHomeStateIfKeepsWhenPredicateFalse pins that the decision runs
// before any removal: a false predicate leaves the state in place untouched.
func TestRemoveHomeStateIfKeepsWhenPredicateFalse(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "keepme", Agent: "opencode"}
	if err := writeState(k, HomeState{HomeVolume: "vol"}); err != nil {
		t.Fatal(err)
	}
	if err := RemoveHomeStateIf(k, func(*HomeState) bool { return false }); err != nil {
		t.Fatalf("RemoveHomeStateIf: %v", err)
	}
	if _, err := ReadState(k); err != nil {
		t.Errorf("state must survive a false predicate, got err=%v", err)
	}
}

// TestRemoveHomeStateIfMissingSkipsPredicate pins that a missing document is a
// no-op and never consulted: there is nothing to protect and nothing to remove.
func TestRemoveHomeStateIfMissingSkipsPredicate(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "nofile", Agent: "opencode"}
	called := false
	if err := RemoveHomeStateIf(k, func(*HomeState) bool { called = true; return true }); err != nil {
		t.Fatalf("RemoveHomeStateIf on missing state: %v", err)
	}
	if called {
		t.Error("predicate must not run when there is no document")
	}
}

// TestRemoveHomeStateIfUnreadableFailsClosed pins that an unparsable document is
// returned as an error and never removed: an unknown document is not discarded.
func TestRemoveHomeStateIfUnreadableFailsClosed(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "corrupt", Agent: "opencode"}
	dir := KeyDir(k)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.yaml"), []byte("home_volume: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	if err := RemoveHomeStateIf(k, func(*HomeState) bool { called = true; return true }); err == nil {
		t.Fatal("expected an error for an unparsable document")
	}
	if called {
		t.Error("predicate must not run on an unreadable document")
	}
	if _, err := os.Stat(filepath.Join(dir, "state.yaml")); err != nil {
		t.Errorf("unparsable state must survive, got err=%v", err)
	}
}

func TestRemoveHomeStateIf_LegacySlugOnly(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	slug := "legacyproj"

	// Legacy agent-less state lives directly under the slug dir.
	sdir := filepath.Join(configpaths.Get().UserStateDir(), slug)
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, sdir, "state.yaml", "home_volume: vol\n")

	// A sibling per-agent state dir and the per-project claims dir must survive.
	agentDir := filepath.Join(sdir, "opencode")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	claimsDir := filepath.Join(sdir, "claims")
	if err := os.MkdirAll(claimsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := RemoveHomeStateIf(Key{Slug: slug, Agent: ""}, removeAlways); err != nil {
		t.Fatalf("RemoveHomeStateIf legacy: %v", err)
	}

	// Legacy state file removed, sibling state and claims survive.
	if _, err := os.Stat(filepath.Join(sdir, "state.yaml")); !os.IsNotExist(err) {
		t.Errorf("legacy state file should be removed")
	}
	if _, err := os.Stat(agentDir); err != nil {
		t.Errorf("sibling per-agent dir should survive: %v", err)
	}
	if _, err := os.Stat(claimsDir); err != nil {
		t.Errorf("claims dir should survive: %v", err)
	}
}

func TestRemoveHomeStateIf_LegacyMissing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "missingproj", Agent: ""}
	if err := RemoveHomeStateIf(k, removeAlways); err != nil {
		t.Fatalf("RemoveHomeStateIf on missing legacy state should be a no-op, got: %v", err)
	}
}

func TestRemoveHomeStateIfRemovesStateButKeepsLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()
	if err := writeState(k, HomeState{HomeVolume: "vol"}); err != nil {
		t.Fatal(err)
	}
	if err := RemoveHomeStateIf(k, removeAlways); err != nil {
		t.Fatalf("RemoveHomeStateIf: %v", err)
	}
	if _, err := ReadState(k); !errors.Is(err, ErrStateNotFound) {
		t.Fatalf("state still present: %v", err)
	}
	if _, err := os.Stat(homeLockPath(k)); err != nil {
		t.Fatalf("lock file must survive removal: %v", err)
	}
}

// removeAlways is the unconditional predicate the tests that exercise removal
// itself use, mirroring the plain "remove the state" semantics.
func removeAlways(*HomeState) bool { return true }

func TestWriteAndReadState_EnvSecretRoundTrip(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "myproj-abc123", Agent: "opencode"}

	input := HomeState{
		HomeVolume:  "agents-sandbox-home-myproj",
		ImageDigest: "sha256:feedface",
		EnvState: EnvState{
			Hash:    "sha256:envhash",
			Entries: []string{"DB_URL", "API_KEY"},
		},
		SecretState: SecretState{
			Hash:    "sha256:secrethash",
			Entries: []string{"db_password", "api_secret"},
		},
	}

	if err := writeState(k, input); err != nil {
		t.Fatalf("writeState: %v", err)
	}

	result, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}

	if result.EnvState.Hash != input.EnvState.Hash {
		t.Errorf("EnvState.Hash = %q, want %q", result.EnvState.Hash, input.EnvState.Hash)
	}
	if len(result.EnvState.Entries) != len(input.EnvState.Entries) {
		t.Fatalf("EnvState.Entries length = %d, want %d", len(result.EnvState.Entries), len(input.EnvState.Entries))
	}
	for i, want := range input.EnvState.Entries {
		if result.EnvState.Entries[i] != want {
			t.Errorf("EnvState.Entries[%d] = %q, want %q", i, result.EnvState.Entries[i], want)
		}
	}
	if result.SecretState.Hash != input.SecretState.Hash {
		t.Errorf("SecretState.Hash = %q, want %q", result.SecretState.Hash, input.SecretState.Hash)
	}
	if len(result.SecretState.Entries) != len(input.SecretState.Entries) {
		t.Fatalf(
			"SecretState.Entries length = %d, want %d",
			len(result.SecretState.Entries),
			len(input.SecretState.Entries),
		)
	}
	for i, want := range input.SecretState.Entries {
		if result.SecretState.Entries[i] != want {
			t.Errorf("SecretState.Entries[%d] = %q, want %q", i, result.SecretState.Entries[i], want)
		}
	}
}

func TestHomeState_ZeroEnvSecretOmitted(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "emptyproj", Agent: "opencode"}

	err := writeState(k, HomeState{
		HomeVolume:  "vol",
		ImageDigest: "d1",
	})
	if err != nil {
		t.Fatalf("writeState: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(configpaths.Get().UserStateDir(), k.Slug, k.Agent, "state.yaml"))
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}

	content := string(data)
	if strings.Contains(content, "env_state") {
		t.Error("expected env_state to be omitted from YAML when zero")
	}
	if strings.Contains(content, "secret_state") {
		t.Error("expected secret_state to be omitted from YAML when zero")
	}
}

func TestWriteAndReadState_MountRoundTrip(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "mountproj-abc123", Agent: "opencode"}

	input := HomeState{
		HomeVolume:  "agents-sandbox-home-mountproj",
		ImageDigest: "sha256:feedface",
		MountState: MountState{
			Hash:    "sha256:mounthash",
			Entries: []string{"/home/dev/.m2"},
		},
	}
	if err := writeState(k, input); err != nil {
		t.Fatalf("writeState: %v", err)
	}

	result, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if result.MountState.Hash != input.MountState.Hash {
		t.Errorf("MountState.Hash = %q, want %q", result.MountState.Hash, input.MountState.Hash)
	}
	if len(result.MountState.Entries) != 1 || result.MountState.Entries[0] != "/home/dev/.m2" {
		t.Errorf("MountState.Entries = %v, want [/home/dev/.m2]", result.MountState.Entries)
	}
}

func TestHomeStateUpgradeFieldsRoundTrip(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "proj", Agent: "opencode"}
	if err := writeState(k, HomeState{
		HomeVolume: "vol", ImageDigest: "d1",
		AgentVersion: "1.2.3", AgentSource: "tool", DockerSource: "user",
		OfferedVersions: []string{"2.0.0"},
	}); err != nil {
		t.Fatalf("writeState: %v", err)
	}
	got, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.AgentVersion != "1.2.3" || got.AgentSource != "tool" || got.DockerSource != "user" {
		t.Fatalf("upgrade fields = %+v", got)
	}
	if !got.Offered("2.0.0") || got.Offered("3.0.0") {
		t.Fatalf("OfferedVersions = %v", got.OfferedVersions)
	}
}

func TestHomeStateMarkOffered(t *testing.T) {
	var hs HomeState
	hs.MarkOffered("2.0.0")
	hs.MarkOffered("2.0.0")
	if !hs.Offered("2.0.0") {
		t.Error("expected 2.0.0 offered")
	}
	if len(hs.OfferedVersions) != 1 {
		t.Errorf("MarkOffered must not duplicate, got %v", hs.OfferedVersions)
	}
}

// TestLearnRecordingRoundTrips pins that the recording marker survives a state
// write and read: a learning VM's next run must still see that the VM recorded.
// A state without the field reads as false, so older states keep working.
func TestLearnRecordingRoundTrips(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "learnrec", Agent: "opencode"}
	if err := writeState(k, HomeState{HomeVolume: "vol", ImageDigest: "d1", LearnRecording: true}); err != nil {
		t.Fatalf("writeState: %v", err)
	}
	got, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !got.LearnRecording {
		t.Fatalf("LearnRecording = false, want true after the round trip")
	}
	if err := writeState(k, HomeState{HomeVolume: "vol", ImageDigest: "d1", LearnRecording: false}); err != nil {
		t.Fatalf("writeState: %v", err)
	}
	if got, err = ReadState(k); err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.LearnRecording {
		t.Fatalf("LearnRecording = true, want false after it was cleared")
	}
}

func TestStateKeyScopesDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	root := configpaths.Get().UserStateDir()
	k := Key{Slug: "proj-aBc1234D", Agent: "pi"}
	if err := writeState(k, HomeState{HomeVolume: "vol", ImageDigest: "d1"}); err != nil {
		t.Fatalf("writeState: %v", err)
	}
	// State lands under <root>/<slug>/<agent>/, not <root>/<slug>/.
	if _, err := os.Stat(filepath.Join(root, "proj-aBc1234D", "pi", "state.yaml")); err != nil {
		t.Errorf("expected state under slug/agent dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "proj-aBc1234D", "state.yaml")); !os.IsNotExist(err) {
		t.Errorf("expected no state under legacy slug dir: %v", err)
	}
	got, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.HomeVolume != "vol" || got.ImageDigest != "d1" {
		t.Errorf("ReadState = %+v, want vol/d1", got)
	}
	// A different agent has no state.
	if _, err := ReadState(Key{Slug: "proj-aBc1234D", Agent: "opencode"}); err == nil {
		t.Error("expected ErrStateNotFound for the other agent")
	}
}

func TestKeyDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	got := KeyDir(Key{Slug: "s-abc", Agent: "opencode"})
	want := filepath.Join(configpaths.Get().UserStateDir(), "s-abc", "opencode")
	if got != want {
		t.Errorf("KeyDir = %q, want %q", got, want)
	}
}

func TestReadState_NonNotFoundReadError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "dirslate-a", Agent: "opencode"}

	// A directory at the state file path makes os.ReadFile fail with a
	// non-"not exist" error, distinct from ErrStateNotFound.
	if err := os.MkdirAll(stateFile(k), 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := ReadState(k); err == nil {
		t.Fatal("expected error when state file path is a directory")
	} else {
		if _, ok := errors.AsType[*fs.PathError](err); !ok {
			t.Fatalf("ReadState() error = %v, want a wrapped *fs.PathError", err)
		}
	}
}

// TestParseHomeStateTypeErrorIsUnparsable pins the typed-unmarshal failure: a
// document that passes the schema header but whose field has the wrong shape is
// refused with an ErrStateUnparsable error wrapping the yaml type error, not
// accepted with a partial state and a nil error.
func TestParseHomeStateTypeErrorIsUnparsable(t *testing.T) {
	_, err := parseHomeState([]byte("home_volume: {a: b}\n"))
	if !errors.Is(err, ErrStateUnparsable) {
		t.Fatalf("parseHomeState() error = %v, want ErrStateUnparsable", err)
	}
	if _, ok := errors.AsType[*yaml.LoadErrors](err); !ok {
		t.Fatalf("parseHomeState() error = %v, want the underlying *yaml.LoadErrors wrapped", err)
	}
}

// TestReadStateTypeErrorWrapsTypeError pins that the typed-unmarshal failure
// survives ReadState's wrapping as a retrievable *yaml.LoadErrors.
func TestReadStateTypeErrorWrapsTypeError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "typecorrupt-a", Agent: "opencode"}
	if err := os.MkdirAll(KeyDir(k), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stateFile(k), []byte("home_volume: {a: b}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := ReadState(k)
	if !errors.Is(err, ErrStateUnparsable) {
		t.Fatalf("ReadState() error = %v, want ErrStateUnparsable", err)
	}
	if _, ok := errors.AsType[*yaml.LoadErrors](err); !ok {
		t.Fatalf("ReadState() error = %v, want the underlying *yaml.LoadErrors wrapped", err)
	}
}

// TestWriteState_MarshalError covers the marshal failure via the seam: the
// concrete HomeState shape cannot make yaml.Marshal fail.
func TestWriteState_MarshalError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	wantErr := errors.New("marshal boom")
	orig := marshalHomeState
	marshalHomeState = func(any) ([]byte, error) { return nil, wantErr }
	t.Cleanup(func() { marshalHomeState = orig })

	if err := writeState(Key{Slug: "proj", Agent: "opencode"}, HomeState{HomeVolume: "vol"}); !errors.Is(err, wantErr) {
		t.Fatalf("writeState() error = %v, want %v", err, wantErr)
	}
}

func TestWriteState_MkdirAllError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "blockedstate-a", Agent: "opencode"}

	if err := os.MkdirAll(stateRoot(), 0o700); err != nil {
		t.Fatal(err)
	}
	// A file where the slug dir should live makes MkdirAll fail.
	testutil.WritePath(t, filepath.Join(stateRoot(), k.Slug), "not a directory")

	if err := writeState(k, HomeState{HomeVolume: "vol"}); err == nil {
		t.Fatal("expected error when the state dir cannot be created")
	}
}

func TestWriteState_RenameErrorCleansTemp(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "renproj-a", Agent: "opencode"}

	sdir := KeyDir(k)
	// A directory at the final state file path makes os.Rename fail.
	if err := os.MkdirAll(filepath.Join(sdir, "state.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := writeState(k, HomeState{HomeVolume: "vol"}); err == nil {
		t.Fatal("expected error when the state file cannot be renamed")
	} else if _, ok := errors.AsType[*os.LinkError](err); !ok {
		t.Fatalf("writeState() error = %v, want a wrapped *os.LinkError", err)
	}

	// The unique temp file should have been cleaned up after the failed rename.
	matches, err := filepath.Glob(filepath.Join(sdir, ".state.yaml.*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("leftover temp files = %v, want none", matches)
	}
}

func TestRemoveHomeStateIf_LegacyRemoveError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses the read-only directory permission this test relies on")
	}
	configpathstest.WithMockConfigPaths(t)
	slug := "legacyerrproj"

	sdir := filepath.Join(configpaths.Get().UserStateDir(), slug)
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sdir, "state.yaml"), []byte("home_volume: vol\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A read-only slug dir lets the document be read but makes os.Remove fail,
	// so the removal error branch is hit rather than an unreadable-document one.
	if err := os.Chmod(sdir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sdir, 0o700) })

	if err := RemoveHomeStateIf(Key{Slug: slug, Agent: ""}, removeAlways); err == nil {
		t.Fatal("expected error when the legacy state file cannot be removed")
	}
}

func TestRemoveHomeStateIfLockError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	wantErr := errors.New("mkdir boom")
	orig := mkdirHomeLock
	mkdirHomeLock = func(string, os.FileMode) error { return wantErr }
	t.Cleanup(func() { mkdirHomeLock = orig })

	if err := RemoveHomeStateIf(Key{Slug: "proj", Agent: "opencode"}, removeAlways); !errors.Is(err, wantErr) {
		t.Fatalf("RemoveHomeStateIf() error = %v, want %v", err, wantErr)
	}
}

// TestWriteInstalled pins the contract callers rely on to avoid rolling back an
// installed write: it recognizes the atomicwrite marker through the error
// wrapping the state writer adds.
func TestWriteInstalled(t *testing.T) {
	installed := fmt.Errorf("write state file: %w: sync dir boom", atomicwrite.ErrInstalled)
	if !WriteInstalled(installed) {
		t.Errorf("WriteInstalled(%v) = false, want true", installed)
	}
	if WriteInstalled(errors.New("plain boom")) {
		t.Error("WriteInstalled(plain error) = true, want false")
	}
}

func TestHomeStateLoginShellRoundTrips(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "proj", Agent: "opencode"}
	if err := writeState(k, HomeState{
		HomeVolume: "vol",
		LoginShell: &LoginShellState{ImageDigest: "sha256:abc", Shell: "/usr/bin/zsh"},
	}); err != nil {
		t.Fatalf("writeState: %v", err)
	}

	got, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.LoginShell == nil {
		t.Fatal("LoginShell = nil, want the recorded shell")
	}
	if *got.LoginShell != (LoginShellState{ImageDigest: "sha256:abc", Shell: "/usr/bin/zsh"}) {
		t.Errorf("LoginShell = %+v, want {sha256:abc /usr/bin/zsh}", *got.LoginShell)
	}
}
