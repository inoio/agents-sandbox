package prepare

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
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

// TestPersistFingerprintsClearsLiveRecordButKeepsBootOwedToken pins that a
// fresh VM install clears only the live-modify obligation: a boot-setup owed
// token written before the VM transition survives until setup completes it.
func TestPersistFingerprintsClearsLiveRecordButKeepsBootOwedToken(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := seedHomeState(k, state.HomeState{
		HomeVolume:  "vol",
		ImageDigest: "sha256:img",
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind:           state.PendingLiveModifyMount,
			Token:          "mount-token",
			BootSetupToken: "boot-token",
		},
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
	want := &state.PendingLiveModifyState{BootSetupToken: "boot-token"}
	if diff := cmp.Diff(want, got.PendingLiveModify); diff != "" {
		t.Errorf("PendingLiveModify = %+v, want boot-only record %+v (-want +got):\n%s",
			got.PendingLiveModify, want, diff)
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
// field, and same-kind writes report resumed and replace the token.
func TestBeginPendingLiveModifyWritesFreshRecord(t *testing.T) {
	for _, kind := range []state.PendingLiveModifyKind{state.PendingLiveModifyEnv, state.PendingLiveModifyMount} {
		t.Run(string(kind), func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "begin-" + string(kind), Agent: "opencode2"}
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

			basis := liveModifyBasisOf(seeded)
			token, resumed, err := beginPendingLiveModify(k, kind, basis)
			if err != nil {
				t.Fatalf("beginPendingLiveModify(%s): %v", kind, err)
			}
			if token == "" || resumed {
				t.Fatalf("begin %s = (%q, resumed=%v), want a fresh token and no prior record", kind, token, resumed)
			}
			got, err := state.ReadState(k)
			if err != nil {
				t.Fatalf("ReadState: %v", err)
			}
			want := seeded
			want.PendingLiveModify = &state.PendingLiveModifyState{Kind: kind, Token: token}
			if diff := cmp.Diff(want, *got); diff != "" {
				t.Errorf("state after begin %s = %+v, want %+v (-want +got):\n%s", kind, *got, want, diff)
			}

			nextBasis := liveModifyBasisOf(*got)
			token2, resumed, err := beginPendingLiveModify(k, kind, nextBasis)
			if err != nil {
				t.Fatalf("second beginPendingLiveModify(%s): %v", kind, err)
			}
			if token2 == "" || token2 == token || !resumed {
				t.Fatalf("second begin %s = (%q, resumed=%v), want a new token and resumed=true", kind, token2, resumed)
			}
			got, err = state.ReadState(k)
			if err != nil {
				t.Fatalf("ReadState: %v", err)
			}
			want.PendingLiveModify = &state.PendingLiveModifyState{Kind: kind, Token: token2}
			if diff := cmp.Diff(want, *got); diff != "" {
				t.Errorf("state after resumed begin %s = %+v, want %+v (-want +got):\n%s", kind, *got, want, diff)
			}
		})
	}
}

// TestBeginAndCompletePendingLiveModifyPreserveBootOwedToken pins that the
// shared pending record carries a live-modify obligation beside a boot-setup
// owed token: beginning overwrites only the live kind/token and completing
// clears only the live fields while the boot token remains.
func TestBeginAndCompletePendingLiveModifyPreserveBootOwedToken(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj-boot-shared", Agent: "opencode2"}
	seeded := state.HomeState{
		HomeVolume:  "vol",
		ImageDigest: "sha256:img",
		PendingLiveModify: &state.PendingLiveModifyState{
			BootSetupToken: "boot-token",
		},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	token, resumed, err := beginPendingLiveModify(
		k, state.PendingLiveModifyEnv, liveModifyBasisOf(seeded),
	)
	if err != nil {
		t.Fatalf("beginPendingLiveModify: %v", err)
	}
	if token == "" || resumed {
		t.Fatalf("begin = (%q, resumed=%v), want a fresh token over a boot-only record", token, resumed)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := &state.PendingLiveModifyState{
		Kind: state.PendingLiveModifyEnv, Token: token, BootSetupToken: "boot-token",
	}
	if diff := cmp.Diff(want, got.PendingLiveModify); diff != "" {
		t.Errorf("PendingLiveModify = %+v, want %+v (-want +got):\n%s", got.PendingLiveModify, want, diff)
	}
	if err := completePendingLiveModify(k, state.PendingLiveModifyEnv, token, state.Fingerprints{
		Env: state.EnvState{Hash: "env-new", Entries: []string{"A"}},
	}); err != nil {
		t.Fatalf("completePendingLiveModify: %v", err)
	}
	got, err = state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	wantAfter := &state.PendingLiveModifyState{BootSetupToken: "boot-token"}
	if diff := cmp.Diff(wantAfter, got.PendingLiveModify); diff != "" {
		t.Errorf("PendingLiveModify = %+v, want boot-only %+v (-want +got):\n%s",
			got.PendingLiveModify, wantAfter, diff)
	}
}

// TestBeginPendingLiveModifyRejectsOppositeKind pins that an unfinished record
// of one kind is never overwritten by a live action of the other kind: the
// transaction fails closed and leaves the record and every fingerprint intact.
func TestBeginPendingLiveModifyRejectsOppositeKind(t *testing.T) {
	for _, tc := range []struct {
		name      string
		existing  state.PendingLiveModifyKind
		requested state.PendingLiveModifyKind
	}{
		{name: "env to mount", existing: state.PendingLiveModifyEnv, requested: state.PendingLiveModifyMount},
		{name: "mount to env", existing: state.PendingLiveModifyMount, requested: state.PendingLiveModifyEnv},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "opposite-" + string(tc.existing) + "-" + string(tc.requested), Agent: "opencode2"}
			seeded := state.HomeState{
				HomeVolume:  "existing-vol",
				ImageDigest: "sha256:existing",
				EnvState:    state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
				MountState:  state.MountState{Hash: "old-mount", Entries: []string{"/old ← /host/old"}},
				PendingLiveModify: &state.PendingLiveModifyState{
					Kind: tc.existing, Token: "existing-token",
				},
			}
			if err := seedHomeState(k, seeded); err != nil {
				t.Fatalf("seedHomeState: %v", err)
			}

			basis := liveModifyBasisOf(seeded)
			token, resumed, err := beginPendingLiveModify(k, tc.requested, basis)
			if err == nil {
				t.Fatalf("beginPendingLiveModify(%s) succeeded with pending %s, want an error",
					tc.requested, tc.existing)
			}
			if token != "" || resumed {
				t.Errorf("begin = (%q, resumed=%v), want zero result on rejection", token, resumed)
			}
			got, err := state.ReadState(k)
			if err != nil {
				t.Fatalf("ReadState: %v", err)
			}
			if diff := cmp.Diff(seeded, *got); diff != "" {
				t.Errorf(
					"state = %+v, want rejected begin to leave %+v untouched (-want +got):\n%s",
					*got,
					seeded,
					diff,
				)
			}
		})
	}
}

// TestBeginPendingLiveModifyFailsClosedWithoutState pins that missing or corrupt
// state fails the pre-mutation record write instead of letting a live action
// mutate the VM without a durable obligation.
func TestBeginPendingLiveModifyFailsClosedWithoutState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	missing := state.Key{Slug: "missing-live", Agent: "opencode2"}
	if _, _, err := beginPendingLiveModify(
		missing,
		state.PendingLiveModifyEnv,
		liveModifyBasis{},
	); !errors.Is(
		err,
		vm.ErrLiveModifyBasisChanged,
	) ||
		!errors.Is(err, state.ErrStateNotFound) ||
		!strings.Contains(err.Error(), "re-run to plan the live modification") {
		t.Fatalf(
			"beginPendingLiveModify(missing) error = %v, want ErrLiveModifyBasisChanged wrapping ErrStateNotFound with re-run guidance",
			err,
		)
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
	if _, _, err := beginPendingLiveModify(
		corrupt,
		state.PendingLiveModifyMount,
		liveModifyBasis{},
	); !errors.Is(
		err,
		vm.ErrLiveModifyBasisChanged,
	) ||
		!errors.Is(err, state.ErrStateUnparsable) ||
		!strings.Contains(err.Error(), "re-run to plan the live modification") {
		t.Fatalf(
			"beginPendingLiveModify(corrupt) error = %v, want ErrLiveModifyBasisChanged wrapping ErrStateUnparsable with re-run guidance",
			err,
		)
	}

	// Any other read error also fails closed as a basis change, not just the
	// sentinel missing/unparsable errors.
	unreadable := state.Key{Slug: "unreadable-live", Agent: "opencode2"}
	unreadableDir := filepath.Join(configpaths.Get().UserStateDir(), unreadable.Slug, unreadable.Agent)
	if err := os.MkdirAll(filepath.Join(unreadableDir, "state.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := beginPendingLiveModify(
		unreadable,
		state.PendingLiveModifyEnv,
		liveModifyBasis{},
	); !errors.Is(
		err,
		vm.ErrLiveModifyBasisChanged,
	) ||
		!strings.Contains(err.Error(), "re-run to plan the live modification") {
		t.Fatalf(
			"beginPendingLiveModify(unreadable) error = %v, want ErrLiveModifyBasisChanged wrapping the read error with re-run guidance",
			err,
		)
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
			if diff := cmp.Diff(want, *got); diff != "" {
				t.Errorf("state = %+v, want %+v (-want +got):\n%s", *got, want, diff)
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
	if diff := cmp.Diff(seeded, *got); diff != "" {
		t.Errorf(
			"state = %+v, want newer-owned record and old fingerprint untouched %+v (-want +got):\n%s",
			*got,
			seeded,
			diff,
		)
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
	if diff := cmp.Diff(seeded, *got); diff != "" {
		t.Errorf("state = %+v, want same-kind guard to leave %+v untouched (-want +got):\n%s", *got, seeded, diff)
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

// TestCompletePendingLiveModifyUnknownKindFailsClosed pins that a matching
// token whose stored record has an unknown kind is rejected without writing a
// fingerprint or clearing the record.
func TestCompletePendingLiveModifyUnknownKindFailsClosed(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "complete-unknown-kind", Agent: "opencode2"}
	seeded := state.HomeState{
		HomeVolume:  "vol",
		ImageDigest: "sha256:existing",
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyKind("future"), Token: "owned-token",
		},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	err := completePendingLiveModify(
		k,
		state.PendingLiveModifyKind("future"),
		"owned-token",
		state.Fingerprints{Env: state.EnvState{Hash: "new-env"}},
	)
	if err == nil || !strings.Contains(err.Error(), "unknown pending live-modify kind") {
		t.Fatalf("completePendingLiveModify unknown kind error = %v, want unknown-kind rejection", err)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if diff := cmp.Diff(seeded, *got); diff != "" {
		t.Errorf(
			"state = %+v, want unknown-kind completion to leave %+v untouched (-want +got):\n%s",
			*got,
			seeded,
			diff,
		)
	}
}

// TestOwnsPendingLiveModifyChecksKindAndToken pins the ownership check used
// before setup's live follow-up: only the persisted record with the same kind
// and token is owned, and a missing or corrupt state fails closed with an error.
func TestOwnsPendingLiveModifyChecksKindAndToken(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "owns-pending", Agent: "opencode2"}
	if err := seedHomeState(k, state.HomeState{
		HomeVolume: "vol",
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyEnv, Token: "token-a",
		},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	if owned, err := ownsPendingLiveModify(k, state.PendingLiveModifyEnv, "token-a"); err != nil || !owned {
		t.Errorf("owns matching record = (%v, %v), want (true, nil)", owned, err)
	}
	if owned, err := ownsPendingLiveModify(k, state.PendingLiveModifyEnv, "token-b"); err != nil || owned {
		t.Errorf("owns stale token = (%v, %v), want (false, nil)", owned, err)
	}
	if owned, err := ownsPendingLiveModify(k, state.PendingLiveModifyMount, "token-a"); err != nil || owned {
		t.Errorf("owns different kind = (%v, %v), want (false, nil)", owned, err)
	}
	if err := completePendingLiveModify(k, state.PendingLiveModifyEnv, "token-a", state.Fingerprints{
		Env: state.EnvState{Hash: "done"},
	}); err != nil {
		t.Fatalf("completePendingLiveModify: %v", err)
	}
	if owned, err := ownsPendingLiveModify(k, state.PendingLiveModifyEnv, "token-a"); err != nil || owned {
		t.Errorf("owns cleared record = (%v, %v), want (false, nil)", owned, err)
	}

	missing := state.Key{Slug: "owns-missing", Agent: "opencode2"}
	if owned, err := ownsPendingLiveModify(missing, state.PendingLiveModifyEnv, "token"); err == nil || owned {
		t.Errorf("owns missing state = (%v, %v), want (false, error)", owned, err)
	}
}

// TestLiveModifyBasisMatchesPersistedState pins the planning-time snapshot
// comparison: equal env/mount fingerprints and pending live kind/token match,
// a boot-setup token change is ignored, and any env, mount or pending-live
// change since planning is rejected.
func TestLiveModifyBasisMatchesPersistedState(t *testing.T) {
	base := state.HomeState{
		EnvState:   state.EnvState{Hash: "env-1", Entries: []string{"A", "B"}},
		MountState: state.MountState{Hash: "mount-1", Entries: []string{"/data"}},
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyEnv, Token: "token-a",
		},
	}
	basis := liveModifyBasisOf(base)
	if !basis.matches(base) {
		t.Fatal("basis does not match the state it was taken from")
	}
	for name, mutate := range map[string]func(*state.HomeState){
		"env hash":        func(hs *state.HomeState) { hs.EnvState.Hash = "env-2" },
		"env entries":     func(hs *state.HomeState) { hs.EnvState.Entries = []string{"A", "C"} },
		"mount hash":      func(hs *state.HomeState) { hs.MountState.Hash = "mount-2" },
		"mount entries":   func(hs *state.HomeState) { hs.MountState.Entries = []string{"/other"} },
		"pending cleared": func(hs *state.HomeState) { hs.PendingLiveModify = nil },
		"pending token":   func(hs *state.HomeState) { hs.PendingLiveModify.Token = "token-b" },
		"pending kind":    func(hs *state.HomeState) { hs.PendingLiveModify.Kind = state.PendingLiveModifyMount },
	} {
		changed := base
		pending := *base.PendingLiveModify
		changed.PendingLiveModify = &pending
		mutate(&changed)
		if basis.matches(changed) {
			t.Errorf("basis matched state after %s changed", name)
		}
	}
	withoutPending := base
	withoutPending.PendingLiveModify = nil
	noPendingBasis := liveModifyBasisOf(withoutPending)
	if !noPendingBasis.matches(withoutPending) {
		t.Error("basis without a pending record does not match the same state")
	}
	if noPendingBasis.matches(base) {
		t.Error("basis without a pending record matched a state with a pending record")
	}
	withBootToken := base
	bootPending := *base.PendingLiveModify
	bootPending.BootSetupToken = "boot-token"
	withBootToken.PendingLiveModify = &bootPending
	if !basis.matches(withBootToken) {
		t.Error("basis rejected a boot-setup token change")
	}
	bootOnly := state.HomeState{
		EnvState:   base.EnvState,
		MountState: base.MountState,
		PendingLiveModify: &state.PendingLiveModifyState{
			BootSetupToken: "boot-token",
		},
	}
	if !noPendingBasis.matches(bootOnly) {
		t.Error("basis without a pending record rejected a boot-token-only record")
	}
}

// TestBeginPendingLiveModifyIgnoresConcurrentBootTokenClaim pins that a boot
// token claimed between planning and the live begin does not invalidate the
// planning basis: the claim changes neither live kind/token nor fingerprints, so
// the begin proceeds and preserves the newer boot token.
func TestBeginPendingLiveModifyIgnoresConcurrentBootTokenClaim(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj-boot-claim-race", Agent: "opencode2"}
	seeded := state.HomeState{
		HomeVolume: "vol",
		PendingLiveModify: &state.PendingLiveModifyState{
			BootSetupToken: "earlier-boot-token",
		},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	basis := liveModifyBasisOf(seeded)
	if err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		cur.PendingLiveModify.BootSetupToken = "concurrent-boot-token"
		return true, nil
	}); err != nil {
		t.Fatalf("WithHomeState: %v", err)
	}
	token, resumed, err := beginPendingLiveModify(k, state.PendingLiveModifyEnv, basis)
	if err != nil {
		t.Fatalf("beginPendingLiveModify after concurrent boot claim: %v", err)
	}
	if token == "" || resumed {
		t.Fatalf("begin = (%q, resumed=%v), want a fresh token and no prior live record", token, resumed)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := &state.PendingLiveModifyState{
		Kind: state.PendingLiveModifyEnv, Token: token, BootSetupToken: "concurrent-boot-token",
	}
	if diff := cmp.Diff(want, got.PendingLiveModify); diff != "" {
		t.Errorf("PendingLiveModify = %+v, want %+v (-want +got):\n%s", got.PendingLiveModify, want, diff)
	}
}

// TestCheckLiveModifyBasisFailsClosedOnChangedOrMissingState pins the lock-time
// re-read: unchanged state passes, a newer env commit or missing state fails
// closed with an error naming the stale planning state.
func TestCheckLiveModifyBasisFailsClosedOnChangedOrMissingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "live-basis", Agent: "opencode2"}
	seeded := state.HomeState{
		HomeVolume: "vol",
		EnvState:   state.EnvState{Hash: "env-1", Entries: []string{"A"}},
		MountState: state.MountState{Hash: "mount-1", Entries: []string{"/data"}},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	basis := liveModifyBasisOf(seeded)
	if err := checkLiveModifyBasis(k, basis); err != nil {
		t.Errorf("checkLiveModifyBasis on unchanged state = %v, want nil", err)
	}
	if err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		cur.EnvState = state.EnvState{Hash: "env-2", Entries: []string{"A", "B"}}
		return true, nil
	}); err != nil {
		t.Fatalf("WithHomeState: %v", err)
	}
	if err := checkLiveModifyBasis(k, basis); err == nil ||
		!strings.Contains(err.Error(), "changed since planning") {
		t.Errorf("checkLiveModifyBasis after state change = %v, want a changed-since-planning error", err)
	}
	missing := state.Key{Slug: "live-basis-missing", Agent: "opencode2"}
	if err := checkLiveModifyBasis(missing, basis); !errors.Is(err, state.ErrStateNotFound) ||
		!strings.Contains(err.Error(), "re-run to plan the live modification") {
		t.Errorf("checkLiveModifyBasis on missing state = %v, want ErrStateNotFound with re-run guidance", err)
	}

	corrupt := state.Key{Slug: "live-basis-corrupt", Agent: "opencode2"}
	corruptDir := filepath.Join(configpaths.Get().UserStateDir(), corrupt.Slug, corrupt.Agent)
	if err := os.MkdirAll(corruptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, corruptDir, "state.yaml", "{ corrupted: yaml: [")
	if err := checkLiveModifyBasis(corrupt, basis); err == nil ||
		!strings.Contains(err.Error(), "re-run to plan the live modification") {
		t.Errorf("checkLiveModifyBasis on corrupt state = %v, want a read error with re-run guidance", err)
	}
}

// TestBeginPendingLiveModifyRejectsCompletionBetweenCheckAndWrite pins the
// atomic basis check: another launch that completes its pending record between
// the early lock-time check and the pending-record write must not have its
// committed fingerprint overwritten by this launch's stale planning basis.
func TestBeginPendingLiveModifyRejectsCompletionBetweenCheckAndWrite(t *testing.T) {
	for _, kind := range []state.PendingLiveModifyKind{state.PendingLiveModifyEnv, state.PendingLiveModifyMount} {
		t.Run(string(kind), func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "race-" + string(kind), Agent: "opencode2"}
			seeded := state.HomeState{
				HomeVolume:  "vol",
				ImageDigest: "sha256:img",
				EnvState:    state.EnvState{Hash: "env-old", Entries: []string{"OLD"}},
				MountState:  state.MountState{Hash: "mount-old", Entries: []string{"/old"}},
				PendingLiveModify: &state.PendingLiveModifyState{
					Kind: kind, Token: "other-launch",
				},
			}
			if err := seedHomeState(k, seeded); err != nil {
				t.Fatalf("seedHomeState: %v", err)
			}
			basis := liveModifyBasisOf(seeded)
			if err := checkLiveModifyBasis(k, basis); err != nil {
				t.Fatalf("early checkLiveModifyBasis: %v", err)
			}
			committed := state.Fingerprints{
				Env:   state.EnvState{Hash: "env-new", Entries: []string{"NEW"}},
				Mount: state.MountState{Hash: "mount-new", Entries: []string{"/new"}},
			}
			if err := completePendingLiveModify(k, kind, "other-launch", committed); err != nil {
				t.Fatalf("completePendingLiveModify by other launch: %v", err)
			}
			afterCompletion, err := state.ReadState(k)
			if err != nil {
				t.Fatalf("ReadState: %v", err)
			}
			if afterCompletion.PendingLiveModify != nil {
				t.Fatalf("PendingLiveModify after completion = %+v, want nil", *afterCompletion.PendingLiveModify)
			}

			token, resumed, err := beginPendingLiveModify(k, kind, basis)
			if !errors.Is(err, vm.ErrLiveModifyBasisChanged) {
				t.Fatalf("beginPendingLiveModify after concurrent completion = %v, want ErrLiveModifyBasisChanged", err)
			}
			if token != "" || resumed {
				t.Errorf("begin after concurrent completion = (%q, resumed=%v), want zero result", token, resumed)
			}
			got, err := state.ReadState(k)
			if err != nil {
				t.Fatalf("ReadState: %v", err)
			}
			if diff := cmp.Diff(*afterCompletion, *got); diff != "" {
				t.Errorf("state after rejected begin (-want +got):\n%s", diff)
			}
			if kind == state.PendingLiveModifyEnv && got.EnvState.Hash != "env-new" {
				t.Errorf("EnvState.Hash = %q, want the concurrently committed env-new", got.EnvState.Hash)
			}
			if kind == state.PendingLiveModifyMount && got.MountState.Hash != "mount-new" {
				t.Errorf("MountState.Hash = %q, want the concurrently committed mount-new", got.MountState.Hash)
			}
		})
	}
}
