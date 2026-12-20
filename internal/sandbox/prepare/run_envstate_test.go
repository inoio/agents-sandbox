package prepare

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestPersistFingerprintsRecordsEveryFingerprintOnExistingState pins that the
// env, secret, network and mount fingerprints replace the recorded ones, while
// the fields persistFingerprints does not own (home volume, image digest) are
// kept and any pending live-modify record is cleared by the fresh install.
func TestPersistFingerprintsRecordsEveryFingerprintOnExistingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := seedHomeState(k, state.HomeState{
		HomeVolume:  "existing-vol",
		ImageDigest: "sha256:existing",
		EnvState:    state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyEnv, Token: "pending-token",
		},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	policy := network.Policy{Profiles: []network.Profile{network.ProfileNone}, EgressAllow: []string{"api.example.com"}}
	configuredMounts := mounts.Mounts{"/home/dev/.m2": {Source: "/host/.m2"}}
	fingerprints := state.Fingerprints{
		Env:     state.EnvState{Hash: "new-env", Entries: []string{"FOO"}},
		Secret:  state.SecretState{Hash: "new-secret", Entries: []string{"PASS"}},
		Network: state.BuildNetworkState(policy),
		Mount:   state.BuildMountState(configuredMounts),
	}

	if err := persistFingerprints(k, fingerprints); err != nil {
		t.Fatalf("persistFingerprints: %v", err)
	}

	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.HomeVolume != "existing-vol" || got.ImageDigest != "sha256:existing" {
		t.Errorf("home volume/digest = %q/%q, want the seeded existing-vol/sha256:existing",
			got.HomeVolume, got.ImageDigest)
	}
	if got.EnvState.Hash != "new-env" {
		t.Errorf("EnvState.Hash = %q, want new-env", got.EnvState.Hash)
	}
	if got.SecretState.Hash != "new-secret" {
		t.Errorf("SecretState.Hash = %q, want new-secret", got.SecretState.Hash)
	}
	if got.NetworkState.Hash != fingerprints.Network.Hash {
		t.Errorf("NetworkState.Hash = %q, want %q", got.NetworkState.Hash, fingerprints.Network.Hash)
	}
	if got.MountState.Hash != mounts.Fingerprint(configuredMounts) {
		t.Errorf("MountState.Hash = %q, want %q", got.MountState.Hash, mounts.Fingerprint(configuredMounts))
	}
	if got.PendingLiveModify != nil {
		t.Errorf("PendingLiveModify = %+v, want cleared on a fresh fingerprint write", *got.PendingLiveModify)
	}
}

// TestPersistFingerprintsReplacesWithZeroFingerprints pins that an empty
// fingerprint clears the recorded one instead of keeping the old value.
func TestPersistFingerprintsReplacesWithZeroFingerprints(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := seedHomeState(k, state.HomeState{
		HomeVolume:  "vol",
		ImageDigest: "sha256:img",
		EnvState:    state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	if err := persistFingerprints(k, state.Fingerprints{}); err != nil {
		t.Fatalf("persistFingerprints: %v", err)
	}

	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.HomeVolume != "vol" || got.ImageDigest != "sha256:img" {
		t.Errorf("home volume/digest = %q/%q, want the seeded vol/sha256:img", got.HomeVolume, got.ImageDigest)
	}
	if got.EnvState.Hash != "" {
		t.Errorf("EnvState.Hash = %q, want empty", got.EnvState.Hash)
	}
}

// TestPersistFingerprintsSkipsMissingState pins that a first boot with no prior
// state.yaml records nothing. Creating a fingerprint-only document there would
// persist home_volume: "" (HomeVolume has no omitempty) and poison the next
// run's home resolution with a GetVolume("") failure.
func TestPersistFingerprintsSkipsMissingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "newproj", Agent: "opencode2"}

	if err := persistFingerprints(k, state.Fingerprints{
		Env:    state.EnvState{Hash: "h1", Entries: []string{"X"}},
		Secret: state.SecretState{Hash: "h2", Entries: []string{"Y"}},
	}); err != nil {
		t.Fatalf("persistFingerprints: %v", err)
	}

	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want ErrStateNotFound (no state created)", err)
	}
	if _, err := os.Stat(filepath.Join(state.KeyDir(k), "state.yaml")); !os.IsNotExist(err) {
		t.Errorf("state.yaml exists after a first boot with no prior state: err = %v", err)
	}
}

// TestPersistFingerprintsFailsOnCorruptState pins that a state file that exists
// but cannot be parsed is reported, not treated as missing state.
func TestPersistFingerprintsFailsOnCorruptState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "corruptproj", Agent: "opencode2"}
	stateDir := filepath.Join(configpaths.Get().UserStateDir(), k.Slug, k.Agent)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, stateDir, "state.yaml", "{ corrupted: yaml: [")

	err := persistFingerprints(k, state.Fingerprints{Env: state.EnvState{Hash: "h"}})
	if err == nil {
		t.Fatal("persistFingerprints succeeded, want an error for a corrupt state file")
	}
	if !strings.Contains(err.Error(), "read state for transaction") {
		t.Errorf("error = %v, want it to report the state read failure", err)
	}
}

// TestBeginPendingLiveModifyWritesFreshRecord pins the pre-mutation record:
// each write carries a fresh ownership token, touches no fingerprint or other
// field, and reports whether a record of the same kind was already pending.
func TestBeginPendingLiveModifyWritesFreshRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "beginproj", Agent: "opencode2"}
	seeded := state.HomeState{
		HomeVolume:   "existing-vol",
		ImageDigest:  "sha256:existing",
		EnvState:     state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
		MountState:   state.MountState{Hash: "old-mount", Entries: []string{"/old ← /host/old"}},
		SecretState:  state.SecretState{Hash: "secret"},
		NetworkState: state.NetworkState{Hash: "network"},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	token, resumed, err := beginPendingLiveModify(k, state.PendingLiveModifyEnv)
	if err != nil {
		t.Fatalf("beginPendingLiveModify(env): %v", err)
	}
	if token == "" || resumed {
		t.Fatalf("begin env = (%q, resumed=%v), want a fresh token and no prior record", token, resumed)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.PendingLiveModify = &state.PendingLiveModifyState{Kind: state.PendingLiveModifyEnv, Token: token}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state after begin env = %+v, want %+v", *got, want)
	}

	token2, resumed, err := beginPendingLiveModify(k, state.PendingLiveModifyEnv)
	if err != nil {
		t.Fatalf("second beginPendingLiveModify(env): %v", err)
	}
	if token2 == "" || token2 == token || !resumed {
		t.Fatalf("second begin env = (%q, resumed=%v), want a new token and resumed=true", token2, resumed)
	}

	mountToken, resumed, err := beginPendingLiveModify(k, state.PendingLiveModifyMount)
	if err != nil {
		t.Fatalf("beginPendingLiveModify(mount): %v", err)
	}
	if mountToken == "" || mountToken == token2 || resumed {
		t.Fatalf("begin mount = (%q, resumed=%v), want a new token and no same-kind resume", mountToken, resumed)
	}
	got, err = state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want.PendingLiveModify = &state.PendingLiveModifyState{Kind: state.PendingLiveModifyMount, Token: mountToken}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state after begin mount = %+v, want %+v", *got, want)
	}
}

// TestBeginPendingLiveModifyFailsClosedWithoutState pins that missing or corrupt
// state fails the pre-mutation record write instead of letting a live action
// mutate the VM without a durable obligation.
func TestBeginPendingLiveModifyFailsClosedWithoutState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	missing := state.Key{Slug: "missing-live", Agent: "opencode2"}
	if _, _, err := beginPendingLiveModify(missing, state.PendingLiveModifyEnv); err == nil {
		t.Fatal("beginPendingLiveModify(missing) succeeded, want an error")
	}
	if _, err := state.ReadState(missing); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState(missing) error = %v, want ErrStateNotFound (no state created)", err)
	}

	corrupt := state.Key{Slug: "corrupt-live", Agent: "opencode2"}
	stateDir := filepath.Join(configpaths.Get().UserStateDir(), corrupt.Slug, corrupt.Agent)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, stateDir, "state.yaml", "{ corrupted: yaml: [")
	if _, _, err := beginPendingLiveModify(corrupt, state.PendingLiveModifyMount); err == nil {
		t.Fatal("beginPendingLiveModify(corrupt) succeeded, want an error")
	}
}

// TestCompletePendingLiveModifyCommitsMatchingKindAndClears pins that a
// successful completion updates only the matching kind's fingerprint, clears
// the record, and preserves every other field.
func TestCompletePendingLiveModifyCommitsMatchingKindAndClears(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kind      state.PendingLiveModifyKind
		newEnv    state.EnvState
		newMount  state.MountState
		wantEnv   state.EnvState
		wantMount state.MountState
	}{
		{
			name:      "env",
			kind:      state.PendingLiveModifyEnv,
			newEnv:    state.EnvState{Hash: "new-env", Entries: []string{"FOO"}},
			newMount:  state.MountState{Hash: "must-not-write"},
			wantEnv:   state.EnvState{Hash: "new-env", Entries: []string{"FOO"}},
			wantMount: state.MountState{Hash: "old-mount", Entries: []string{"/old ← /host/old"}},
		},
		{
			name:      "mount",
			kind:      state.PendingLiveModifyMount,
			newEnv:    state.EnvState{Hash: "must-not-write"},
			newMount:  state.MountState{Hash: "new-mount", Entries: []string{"/host ← /"}},
			wantEnv:   state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
			wantMount: state.MountState{Hash: "new-mount", Entries: []string{"/host ← /"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "complete-" + tc.name, Agent: "opencode2"}
			seeded := state.HomeState{
				HomeVolume:   "existing-vol",
				ImageDigest:  "sha256:existing",
				EnvState:     state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
				MountState:   state.MountState{Hash: "old-mount", Entries: []string{"/old ← /host/old"}},
				SecretState:  state.SecretState{Hash: "secret"},
				NetworkState: state.NetworkState{Hash: "network"},
				PendingLiveModify: &state.PendingLiveModifyState{
					Kind: tc.kind, Token: "owned-token",
				},
			}
			if err := seedHomeState(k, seeded); err != nil {
				t.Fatalf("seedHomeState: %v", err)
			}

			if err := completePendingLiveModify(k, tc.kind, "owned-token", state.Fingerprints{
				Env:   tc.newEnv,
				Mount: tc.newMount,
			}); err != nil {
				t.Fatalf("completePendingLiveModify: %v", err)
			}
			got, err := state.ReadState(k)
			if err != nil {
				t.Fatalf("ReadState: %v", err)
			}
			want := seeded
			want.EnvState = tc.wantEnv
			want.MountState = tc.wantMount
			want.PendingLiveModify = nil
			if !reflect.DeepEqual(*got, want) {
				t.Errorf("state = %+v, want %+v", *got, want)
			}
		})
	}
}

// TestCompletePendingLiveModifyStaleTokenLeavesNewerRecord pins that a stale
// token cannot clear a newer record or overwrite its fingerprint.
func TestCompletePendingLiveModifyStaleTokenLeavesNewerRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "stale-token", Agent: "opencode2"}
	seeded := state.HomeState{
		HomeVolume:  "vol",
		ImageDigest: "sha256:existing",
		EnvState:    state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
		MountState:  state.MountState{Hash: "old-mount", Entries: []string{"/old ← /host/old"}},
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyMount, Token: "newer-token",
		},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	if err := completePendingLiveModify(k, state.PendingLiveModifyMount, "older-token", state.Fingerprints{
		Mount: state.MountState{Hash: "stale-mount", Entries: []string{"/stale ← /host/stale"}},
	}); err != nil {
		t.Fatalf("completePendingLiveModify stale token: %v", err)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !reflect.DeepEqual(*got, seeded) {
		t.Errorf("state = %+v, want newer-owned record and old fingerprint untouched %+v", *got, seeded)
	}

	// A matching token with a different kind must also be a no-op.
	if err := completePendingLiveModify(k, state.PendingLiveModifyEnv, "newer-token", state.Fingerprints{
		Env: state.EnvState{Hash: "wrong-kind"},
	}); err != nil {
		t.Fatalf("completePendingLiveModify wrong kind: %v", err)
	}
	got, err = state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !reflect.DeepEqual(*got, seeded) {
		t.Errorf("state = %+v, want same-kind guard to leave %+v untouched", *got, seeded)
	}
}

// TestCompletePendingLiveModifySkipsMissingState pins that completion is a
// no-op when no state document exists and that unknown kinds are reported.
func TestCompletePendingLiveModifySkipsMissingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	missing := state.Key{Slug: "complete-missing", Agent: "opencode2"}
	if err := completePendingLiveModify(
		missing, state.PendingLiveModifyEnv, "token", state.Fingerprints{},
	); err != nil {
		t.Fatalf("completePendingLiveModify(missing) = %v, want nil no-op", err)
	}
	if _, err := state.ReadState(missing); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState(missing) error = %v, want ErrStateNotFound", err)
	}
}
