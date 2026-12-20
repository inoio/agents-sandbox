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
// kept.
func TestPersistFingerprintsRecordsEveryFingerprintOnExistingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := seedHomeState(k, state.HomeState{
		HomeVolume:  "existing-vol",
		ImageDigest: "sha256:existing",
		EnvState:    state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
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

// TestPersistEnvStateChangesOnlyEnvFingerprint pins that a live env modify
// writes only the env fingerprint while keeping the other fingerprints and
// persisted home/image fields intact.
func TestPersistEnvStateChangesOnlyEnvFingerprint(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "envproj", Agent: "opencode2"}
	seeded := state.HomeState{
		HomeVolume:   "existing-vol",
		ImageDigest:  "sha256:existing",
		AgentVersion: "1.2.3",
		EnvState:     state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
		SecretState:  state.SecretState{Hash: "secret", Entries: []string{"PASS"}},
		NetworkState: state.NetworkState{Hash: "network", Entries: []string{"none"}},
		MountState:   state.MountState{Hash: "mount", Entries: []string{"/host ← /"}},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	newEnv := state.EnvState{Hash: "new-env", Entries: []string{"FOO"}}

	if _, err := persistEnvState(k, newEnv, false); err != nil {
		t.Fatalf("persistEnvState: %v", err)
	}

	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.EnvState = newEnv
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want only EnvState changed to %+v", *got, want)
	}
}

// TestPersistMountStateChangesOnlyMountFingerprint pins that a live mount
// modify writes only the mount fingerprint while keeping every other field.
func TestPersistMountStateChangesOnlyMountFingerprint(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "mountproj", Agent: "opencode2"}
	seeded := state.HomeState{
		HomeVolume:   "existing-vol",
		ImageDigest:  "sha256:existing",
		AgentVersion: "1.2.3",
		EnvState:     state.EnvState{Hash: "env", Entries: []string{"FOO"}},
		SecretState:  state.SecretState{Hash: "secret", Entries: []string{"PASS"}},
		NetworkState: state.NetworkState{Hash: "network", Entries: []string{"none"}},
		MountState:   state.MountState{Hash: "old-mount", Entries: []string{"/old ← /host/old"}},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	newMount := state.MountState{Hash: "new-mount", Entries: []string{"/host ← /"}}

	if _, err := persistMountState(k, newMount, false); err != nil {
		t.Fatalf("persistMountState: %v", err)
	}

	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.MountState = newMount
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want only MountState changed to %+v", *got, want)
	}
}

// TestLiveFingerprintWritersSkipMissingState pins that both selected live
// fingerprint writers are no-ops when no state file exists, so a first boot
// cannot create a fingerprint-only document with an empty home_volume.
func TestLiveFingerprintWritersSkipMissingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writers := []struct {
		name  string
		write func(state.Key) error
	}{
		{
			name: "persistEnvState",
			write: func(k state.Key) error {
				_, err := persistEnvState(k, state.EnvState{Hash: "h", Entries: []string{"FOO"}}, true)
				return err
			},
		},
		{
			name: "persistMountState",
			write: func(k state.Key) error {
				_, err := persistMountState(k, state.MountState{Hash: "h", Entries: []string{"/host ← /"}}, true)
				return err
			},
		},
	}
	for _, tc := range writers {
		t.Run(tc.name, func(t *testing.T) {
			k := state.Key{Slug: "missingproj", Agent: "opencode2"}
			if err := tc.write(k); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
				t.Fatalf("ReadState error = %v, want ErrStateNotFound (no state created)", err)
			}
			if _, err := os.Stat(filepath.Join(state.KeyDir(k), "state.yaml")); !os.IsNotExist(err) {
				t.Errorf("state.yaml exists after a missing-state write: err = %v", err)
			}
		})
	}
}

// TestLiveFingerprintWritersFailOnCorruptState pins that both selected live
// fingerprint writers report an unparsable state file instead of treating it
// as missing state.
func TestLiveFingerprintWritersFailOnCorruptState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writers := []struct {
		name  string
		write func(state.Key) error
	}{
		{
			name: "persistEnvState",
			write: func(k state.Key) error {
				_, err := persistEnvState(k, state.EnvState{Hash: "h"}, true)
				return err
			},
		},
		{
			name: "persistMountState",
			write: func(k state.Key) error {
				_, err := persistMountState(k, state.MountState{Hash: "h"}, true)
				return err
			},
		},
	}
	for _, tc := range writers {
		t.Run(tc.name, func(t *testing.T) {
			k := state.Key{Slug: "corruptliveproj", Agent: "opencode2"}
			stateDir := filepath.Join(configpaths.Get().UserStateDir(), k.Slug, k.Agent)
			if err := os.MkdirAll(stateDir, 0o700); err != nil {
				t.Fatal(err)
			}
			testutil.WriteFile(t, stateDir, "state.yaml", "{ corrupted: yaml: [")

			err := tc.write(k)
			if err == nil {
				t.Fatalf("%s succeeded, want an error for a corrupt state file", tc.name)
			}
			if !strings.Contains(err.Error(), "read state for transaction") {
				t.Errorf("error = %v, want it to report the state read failure", err)
			}
		})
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

// TestPersistEnvStateSetsPendingDaemonRestartInSameTransaction pins that a
// pending env write sets the marker together with EnvState while preserving
// every other field, including a pending boot-setup marker.
func TestPersistEnvStateSetsPendingDaemonRestartInSameTransaction(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "envpending", Agent: "opencode2"}
	seeded := state.HomeState{
		HomeVolume:       "existing-vol",
		ImageDigest:      "sha256:existing",
		EnvState:         state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
		SecretState:      state.SecretState{Hash: "secret", Entries: []string{"PASS"}},
		NetworkState:     state.NetworkState{Hash: "network", Entries: []string{"none"}},
		MountState:       state.MountState{Hash: "mount", Entries: []string{"/host ← /"}},
		PendingBootSetup: true,
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	newEnv := state.EnvState{Hash: "new-env", Entries: []string{"FOO"}}

	token, err := persistEnvState(k, newEnv, true)
	if err != nil {
		t.Fatalf("persistEnvState: %v", err)
	}
	if token == "" {
		t.Fatal("persistEnvState pending token is empty, want an ownership token")
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.EnvState = newEnv
	want.PendingDaemonRestart = true
	want.PendingDaemonRestartToken = token
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want %+v", *got, want)
	}
}

// TestPersistEnvStateWithoutPendingPreservesMarker pins the set-only contract:
// a false pending flag must not clear an already persisted daemon-restart marker.
func TestPersistEnvStateWithoutPendingPreservesMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "envpreserve", Agent: "opencode2"}
	seeded := state.HomeState{
		HomeVolume:                "existing-vol",
		ImageDigest:               "sha256:existing",
		EnvState:                  state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
		PendingDaemonRestart:      true,
		PendingDaemonRestartToken: "existing-token",
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	newEnv := state.EnvState{Hash: "new-env", Entries: []string{"FOO"}}

	if _, err := persistEnvState(k, newEnv, false); err != nil {
		t.Fatalf("persistEnvState: %v", err)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.EnvState = newEnv
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want %+v (existing PendingDaemonRestart preserved)", *got, want)
	}
}

// TestPersistMountStateSetsPendingBootSetupInSameTransaction pins that a
// pending mount write sets the marker together with MountState while preserving
// every other field, including a pending daemon-restart marker.
func TestPersistMountStateSetsPendingBootSetupInSameTransaction(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "mountpending", Agent: "opencode2"}
	seeded := state.HomeState{
		HomeVolume:           "existing-vol",
		ImageDigest:          "sha256:existing",
		EnvState:             state.EnvState{Hash: "env", Entries: []string{"FOO"}},
		SecretState:          state.SecretState{Hash: "secret", Entries: []string{"PASS"}},
		NetworkState:         state.NetworkState{Hash: "network", Entries: []string{"none"}},
		MountState:           state.MountState{Hash: "old-mount", Entries: []string{"/old ← /host/old"}},
		PendingDaemonRestart: true,
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	newMount := state.MountState{Hash: "new-mount", Entries: []string{"/host ← /"}}

	token, err := persistMountState(k, newMount, true)
	if err != nil {
		t.Fatalf("persistMountState: %v", err)
	}
	if token == "" {
		t.Fatal("persistMountState pending token is empty, want an ownership token")
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.MountState = newMount
	want.PendingBootSetup = true
	want.PendingBootSetupToken = token
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want %+v", *got, want)
	}
}

// TestPersistMountStateWithoutPendingPreservesMarker pins the set-only
// contract: a false pending flag must not clear an already persisted
// boot-setup marker.
func TestPersistMountStateWithoutPendingPreservesMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "mountpreserve", Agent: "opencode2"}
	seeded := state.HomeState{
		HomeVolume:            "existing-vol",
		ImageDigest:           "sha256:existing",
		MountState:            state.MountState{Hash: "old-mount", Entries: []string{"/old ← /host/old"}},
		PendingBootSetup:      true,
		PendingBootSetupToken: "existing-boot-token",
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	newMount := state.MountState{Hash: "new-mount", Entries: []string{"/host ← /"}}

	if _, err := persistMountState(k, newMount, false); err != nil {
		t.Fatalf("persistMountState: %v", err)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.MountState = newMount
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want %+v (existing PendingBootSetup preserved)", *got, want)
	}
}

// TestPersistPendingBootSetupSetsOnlyMarker pins the set-only boot marker
// write: it records PendingBootSetup and its ownership token while leaving the
// mount fingerprint and every other field untouched.
func TestPersistPendingBootSetupSetsOnlyMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "bootmarker", Agent: "opencode2"}
	seeded := state.HomeState{
		HomeVolume:   "existing-vol",
		ImageDigest:  "sha256:existing",
		EnvState:     state.EnvState{Hash: "env", Entries: []string{"FOO"}},
		MountState:   state.MountState{Hash: "old-mount", Entries: []string{"/old ← /host/old"}},
		SecretState:  state.SecretState{Hash: "secret"},
		NetworkState: state.NetworkState{Hash: "network"},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	token, err := persistPendingBootSetup(k)
	if err != nil {
		t.Fatalf("persistPendingBootSetup: %v", err)
	}
	if token == "" {
		t.Fatal("persistPendingBootSetup token is empty, want an ownership token")
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.PendingBootSetup = true
	want.PendingBootSetupToken = token
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want %+v", *got, want)
	}
}

// TestPersistPendingEnvReconcileSetsMarkerUntilVerifiedStateClears pins the
// reconciliation obligation around a live env modify: the set-only marker
// leaves EnvState untouched, a missing state is a no-op, and a verified
// persistEnvState or recreate fingerprint write clears it.
func TestPersistPendingEnvReconcileSetsMarkerUntilVerifiedStateClears(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "envreconcile", Agent: "opencode2"}
	seeded := state.HomeState{
		HomeVolume:   "existing-vol",
		ImageDigest:  "sha256:existing",
		EnvState:     state.EnvState{Hash: "old-env", Entries: []string{"FOO=old"}},
		MountState:   state.MountState{Hash: "mount"},
		SecretState:  state.SecretState{Hash: "secret"},
		NetworkState: state.NetworkState{Hash: "network"},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	if err := persistPendingEnvReconcile(k); err != nil {
		t.Fatalf("persistPendingEnvReconcile: %v", err)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	marked := seeded
	marked.PendingEnvReconcile = true
	if !reflect.DeepEqual(*got, marked) {
		t.Errorf("state after mark = %+v, want %+v", *got, marked)
	}

	verifiedEnv := state.EnvState{Hash: "new-env", Entries: []string{"FOO=new"}}
	if _, err := persistEnvState(k, verifiedEnv, false); err != nil {
		t.Fatalf("persistEnvState: %v", err)
	}
	got, err = state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := marked
	want.EnvState = verifiedEnv
	want.PendingEnvReconcile = false
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state after verified write = %+v, want %+v", *got, want)
	}

	if err := persistPendingEnvReconcile(k); err != nil {
		t.Fatalf("second persistPendingEnvReconcile: %v", err)
	}
	if err := persistFingerprints(k, state.Fingerprints{Env: state.EnvState{Hash: "recreated"}}); err != nil {
		t.Fatalf("persistFingerprints: %v", err)
	}
	got, err = state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingEnvReconcile {
		t.Errorf("state after recreate fingerprints = %+v, want PendingEnvReconcile cleared", *got)
	}

	missing := state.Key{Slug: "missing-reconcile", Agent: "opencode2"}
	if err := persistPendingEnvReconcile(missing); err != nil {
		t.Fatalf("persistPendingEnvReconcile(missing) error = %v, want no-op", err)
	}
	if _, err := state.ReadState(missing); !errors.Is(err, state.ErrStateNotFound) {
		t.Errorf("ReadState(missing) error = %v, want ErrStateNotFound", err)
	}
}

func TestPersistPendingBootSetupMissingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "missing-boot-marker", Agent: "opencode2"}

	token, err := persistPendingBootSetup(k)
	if err != nil || token != "" {
		t.Fatalf("persistPendingBootSetup(missing) = (%q, %v), want empty token and nil error", token, err)
	}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Errorf("ReadState(missing) error = %v, want ErrStateNotFound", err)
	}
}
