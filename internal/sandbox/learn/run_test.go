package learn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// stubLearnReadback swaps the read-back seams so a test drives CaptureBaseline
// without a live microsandbox daemon or a real home volume.
func stubLearnReadback(t *testing.T, home string, manifest readback.Manifest) {
	t.Helper()
	origHome, origManifest := homeVolumePath, takeManifest
	homeVolumePath = func(context.Context, state.Key) (string, error) { return home, nil }
	takeManifest = func(string, string) (readback.Manifest, error) { return manifest, nil }
	t.Cleanup(func() { homeVolumePath, takeManifest = origHome, origManifest })
}

func seedHomeVolume(t *testing.T, k state.Key, volume string) {
	t.Helper()
	if err := state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.HomeVolume = volume
		return true, nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
}

type credentialObserver struct {
	identities []channel.CredentialIdentity
	homeKeys   func() []channel.CredentialIdentity
}

func (o *credentialObserver) Overlay() network.Policy { return network.Policy{} }
func (o *credentialObserver) SetCredentials(identities []channel.CredentialIdentity) {
	o.identities = append([]channel.CredentialIdentity(nil), identities...)
}

func (o *credentialObserver) SetHomeKeys(lookup func() []channel.CredentialIdentity) {
	o.homeKeys = lookup
}
func (o *credentialObserver) Stop() channel.Observation { return channel.Observation{} }

// The proxy resolves the home keys through the lookup the run installs; the run
// keeps the one value each env var resolved to, and none for a name the lookup
// returned two values for, so the after-run scopes only the key it saw.
func TestHomeKeyLookupKeepsTheValueItResolved(t *testing.T) {
	home := t.TempDir()
	store := filepath.Join(home, ".pi", "agent", "auth.json")
	writeStore := func(content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(store), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(store, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	observer := &credentialObserver{}
	run := &Run{observer: observer}
	run.watchHomeKeys(home, "pi")
	if observer.homeKeys == nil {
		t.Fatal("no home key lookup installed")
	}

	if got := run.resolvedHomeKeys(); len(got) != 0 {
		t.Fatalf("resolved before any lookup = %v, want none", got)
	}
	writeStore(`{"openrouter":{"type":"api_key","key":"first-key"},"groq":{"type":"api_key","key":"groq-key"}}`)
	identities := observer.homeKeys()
	want := []channel.CredentialIdentity{
		{EnvVar: "GROQ_API_KEY", Value: "groq-key"},
		{EnvVar: "OPENROUTER_API_KEY", Value: "first-key"},
	}
	if diff := cmp.Diff(want, identities); diff != "" {
		t.Fatalf("identities = %+v, want %+v (-want +got):\n%s", identities, want, diff)
	}
	if got := run.resolvedHomeKeys(); !reflect.DeepEqual(got, map[string]string{
		"GROQ_API_KEY":       analyser.HomeKeyDigest("groq-key"),
		"OPENROUTER_API_KEY": analyser.HomeKeyDigest("first-key"),
	}) {
		t.Fatalf("resolved = %v", got)
	}

	writeStore(`{"openrouter":{"type":"api_key","key":"second-key"},"groq":{"type":"api_key","key":"groq-key"}}`)
	observer.homeKeys()
	if got := run.resolvedHomeKeys(); !reflect.DeepEqual(got, map[string]string{
		"GROQ_API_KEY": analyser.HomeKeyDigest("groq-key"),
	}) {
		t.Fatalf("resolved after the key changed = %v, want only the unchanged one", got)
	}
}

// The baseline capture installs the home key lookup over the home it resolved.
func TestCaptureBaselineWatchesTheHomeKeys(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withoutClaimPatience(t)
	k := state.Key{Slug: "proj", Agent: "pi"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	observer := &credentialObserver{}
	run := &Run{observer: observer}

	if _, err := run.CaptureBaseline(context.Background(), k, "pi"); err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	defer run.Close()

	if observer.homeKeys == nil {
		t.Fatal("no home key lookup installed")
	}
}

// An unchanged store is not read again: the lookup returns what it read while
// the stores' stamp holds, and reads again once it changes.
func TestHomeKeyLookupReusesAnUnchangedStore(t *testing.T) {
	home := t.TempDir()
	store := filepath.Join(home, ".pi", "agent", "auth.json")
	if err := os.MkdirAll(filepath.Dir(store), 0o755); err != nil {
		t.Fatal(err)
	}
	stamped := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	write := func(key string) {
		t.Helper()
		if err := os.WriteFile(store, []byte(`{"openrouter":{"type":"api_key","key":"`+key+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(store, stamped, stamped); err != nil {
			t.Fatal(err)
		}
	}
	observer := &credentialObserver{}
	run := &Run{observer: observer}
	run.watchHomeKeys(home, "pi")
	write("key-one")
	observer.homeKeys()

	write("key-two")
	if got := observer.homeKeys()[0].Value; got != "key-one" {
		t.Fatalf("value for an unchanged stamp = %q, want the cached key-one", got)
	}
	stamped = stamped.Add(time.Second)
	write("key-two")
	if got := observer.homeKeys()[0].Value; got != "key-two" {
		t.Fatalf("value after the store changed = %q, want key-two", got)
	}
}

// The guest writes the stores, so the run records digests for a bounded number
// of names and at most two digests per name.
func TestHomeKeyRecordStaysBounded(t *testing.T) {
	var values homeKeyValues
	for index := range maxHomeKeyNames + 1 {
		values.record(fmt.Sprintf("KEY_%d", index), "value")
	}
	for _, value := range []string{"one", "two", "three"} {
		values.record("KEY_0", value)
	}

	if len(values.digests) != maxHomeKeyNames {
		t.Errorf("names recorded = %d, want %d", len(values.digests), maxHomeKeyNames)
	}
	if got := len(values.digests["KEY_0"]); got != 2 {
		t.Errorf("digests for one name = %d, want 2", got)
	}
}

func TestWatchHomeKeysOnPassiveRunIsNoOp(t *testing.T) {
	run := Passive(network.Policy{})
	run.watchHomeKeys(t.TempDir(), "pi")
	if got := run.resolvedHomeKeys(); len(got) != 0 {
		t.Fatalf("resolved = %v, want none", got)
	}
}

func TestSetCredentialsOnPassiveRunIsNoOp(t *testing.T) {
	run := Passive(network.Policy{})
	run.SetCredentials([]msb.SecretEntry{{
		EnvVar: "TOKEN", Value: "secret", Placeholder: "${TOKEN}",
	}})
}

func TestSetCredentialsProjectsHeaderFieldsAndValues(t *testing.T) {
	observer := &credentialObserver{}
	run := &Run{observer: observer}
	run.SetCredentials([]msb.SecretEntry{{
		EnvVar:      "TOKEN",
		Value:       "real",
		Allow:       []string{"api.example"},
		Placeholder: "${TOKEN}",
		Substitution: msb.SecretSubstitution{
			Headers:      nil,
			HeaderFields: []string{"Authorization", "X-API-Key"},
			Query:        false,
			Body:         false,
		},
	}})
	if len(observer.identities) != 1 {
		t.Fatalf("identities = %+v, want one", observer.identities)
	}
	identity := observer.identities[0]
	if identity.EnvVar != "TOKEN" || identity.Value != "real" || identity.Placeholder != "${TOKEN}" {
		t.Fatalf("identity = %+v, want projected secret", identity)
	}
	if diff := cmp.Diff(
		[]string{"Authorization", "X-API-Key"},
		identity.HeaderFields,
		cmpopts.EquateEmpty(),
	); diff != "" {
		t.Fatalf("header fields = %v, want the secret's fields (-want +got):\n%s", identity.HeaderFields, diff)
	}
	want := analyser.ConfiguredSecret{Value: "real", Hosts: []string{"api.example"}}
	if diff := cmp.Diff(want, run.secrets["TOKEN"]); diff != "" {
		t.Fatalf("kept secret = %+v, want %+v (-want +got):\n%s", run.secrets["TOKEN"], want, diff)
	}
}

// A secret that configures no placeholder is seen by the guest as microsandbox's
// default one.
func TestSetCredentialsUsesTheDefaultPlaceholder(t *testing.T) {
	observer := &credentialObserver{}
	run := &Run{observer: observer}
	run.SetCredentials([]msb.SecretEntry{{EnvVar: "TOKEN", Value: "real"}})
	if got := observer.identities[0].Placeholder; got != "$MSB_TOKEN" {
		t.Fatalf("placeholder = %q, want $MSB_TOKEN", got)
	}
}

func TestBeginOverlayChangesThePolicy(t *testing.T) {
	base := network.Policy{Profiles: []network.Profile{network.ProfileNone}}

	run, err := Begin(base)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer run.Stop()

	if run.Passive() {
		t.Error("Begin returned a passive Run, want an active channel")
	}
	overlay := run.Overlay()
	if overlay.Fingerprint() == base.Fingerprint() {
		t.Error("the overlay must change the policy fingerprint, so the VM is recreated")
	}
	if overlay.InterceptTLS != network.InterceptOn {
		t.Errorf("overlay InterceptTLS = %q, want %q", overlay.InterceptTLS, network.InterceptOn)
	}
}

func TestPassiveOverlayIsBaseUnchanged(t *testing.T) {
	base := network.Policy{
		Profiles:    []network.Profile{network.ProfileNone},
		EgressAllow: []string{"existing.example.com"},
	}

	run := Passive(base)
	if !run.Passive() {
		t.Error("Passive Run reports not passive")
	}
	overlay := run.Overlay()
	if overlay.Fingerprint() != base.Fingerprint() {
		t.Error("a passive overlay must be the base policy unchanged")
	}
	if len(overlay.EgressAllow) != 1 || overlay.EgressAllow[0] != "existing.example.com" {
		t.Errorf("passive overlay EgressAllow = %v, want the base's", overlay.EgressAllow)
	}
	if obs := run.Stop(); len(obs.Destinations) != 0 || len(obs.Attribution) != 0 {
		t.Errorf("passive Stop = %+v, want the zero Observation", obs)
	}
}

func TestCaptureBaselineRecordsTheSession(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-1")

	manifest := readback.Manifest{Entries: []readback.ManifestEntry{
		{Key: ".config/opencode/opencode.jsonc", Size: 12, Hash: "h1"},
		{Key: "opencode2:opencode2-sqlite", Hash: "p1"},
	}}
	stubLearnReadback(t, "/home/vol", manifest)

	run := Passive(network.Policy{})
	home, err := run.CaptureBaseline(context.Background(), k, "opencode")
	if err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	if home != "/home/vol" {
		t.Errorf("home = %q, want /home/vol", home)
	}

	recorded, ok, err := ReadSession(k)
	if err != nil || !ok {
		t.Fatalf("ReadLearnSession: ok=%v err=%v", ok, err)
	}
	if recorded.HomeVolume != "vol-1" {
		t.Errorf("HomeVolume = %q, want vol-1", recorded.HomeVolume)
	}
	if recorded.StartedAt.IsZero() {
		t.Error("StartedAt is zero")
	}
	if len(recorded.Baseline) != len(manifest.Entries) {
		t.Fatalf("Baseline = %+v, want %d entries", recorded.Baseline, len(manifest.Entries))
	}
	for i := range manifest.Entries {
		if recorded.Baseline[i].Key != manifest.Entries[i].Key ||
			recorded.Baseline[i].Size != manifest.Entries[i].Size ||
			recorded.Baseline[i].Hash != manifest.Entries[i].Hash {
			t.Errorf("Baseline[%d] = %+v, want %+v", i, recorded.Baseline[i], manifest.Entries[i])
		}
	}
}

// TestCaptureBaselineRemovesAnEarlierWriteBackBaseline pins that a new
// session never inherits the write-back baseline an earlier one recorded,
// whether this run records its own or not.
func TestCaptureBaselineRemovesAnEarlierWriteBackBaseline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{Entries: nil})
	if err := recordBaseline(k, transfer.EffectFingerprint{}); err != nil {
		t.Fatalf("RecordManagedBaseline: %v", err)
	}

	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode2"); err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}

	if _, err := ReadManagedBaseline(k); !errors.Is(err, ErrManagedBaselineMissing) {
		t.Errorf("ReadManagedBaseline() error = %v, want the earlier baseline gone", err)
	}
}

// TestCaptureBaselineRecordsTheSessionWhenItCannotRemoveAnEarlierBaseline pins
// that the strict baseline's cleanup never keeps a session from being recorded.
func TestCaptureBaselineRecordsTheSessionWhenItCannotRemoveAnEarlierBaseline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{Entries: nil})
	if err := os.MkdirAll(filepath.Join(managedBaselinePath(k), "blocked"), 0o700); err != nil {
		t.Fatal(err)
	}

	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	_, err := run.CaptureBaseline(context.Background(), k, "opencode2")
	if err != nil {
		t.Fatalf("CaptureBaseline() error = %v, want the session recorded", err)
	}
	if _, ok, err := ReadSession(k); err != nil || !ok {
		t.Errorf("ReadSession: ok=%v err=%v, want the session recorded", ok, err)
	}
}

// TestCaptureBaselineKeepsTheEarlierBaselineWhenItCannotRecordTheSession pins
// that a new session retires its predecessor's baseline only once its own
// record replaced the predecessor's.
func TestCaptureBaselineKeepsTheEarlierBaselineWhenItCannotRecordTheSession(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{Entries: nil})
	if err := recordBaseline(k, transfer.EffectFingerprint{}); err != nil {
		t.Fatal(err)
	}
	origRecord := recordLearnSession
	recordLearnSession = func(state.Key, state.LearnSession) error { return errors.New("disk full") }
	t.Cleanup(func() { recordLearnSession = origRecord })

	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	_, err := run.CaptureBaseline(context.Background(), k, "opencode2")

	if err == nil {
		t.Fatal("CaptureBaseline() error = nil, want the failed record")
	}
	if _, err := ReadManagedBaseline(k); err != nil {
		t.Errorf("ReadManagedBaseline: %v, want the earlier baseline kept", err)
	}
}

func TestCaptureBaselineNoHomeVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}

	origHome := homeVolumePath
	homeVolumePath = func(context.Context, state.Key) (string, error) {
		return "", fmt.Errorf("no home volume: %w", readback.ErrNoHomeVolume)
	}
	t.Cleanup(func() { homeVolumePath = origHome })

	run := Passive(network.Policy{})
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode"); !errors.Is(err, readback.ErrNoHomeVolume) {
		t.Fatalf("CaptureBaseline error = %v, want readback.ErrNoHomeVolume", err)
	}
	if _, ok, err := ReadSession(k); err != nil || ok {
		t.Errorf("ReadLearnSession = ok=%v err=%v, want nothing recorded", ok, err)
	}
}

// TestBeginPropagatesStartObservationFailure pins that Begin returns the nil Run
// and the channel's error, so the caller warns and falls back to Passive rather
// than driving a Run around a channel that never started.
func TestBeginPropagatesStartObservationFailure(t *testing.T) {
	orig := startObservation
	startObservation = func(string, network.Policy, time.Time) (channel.Observer, error) {
		return nil, errors.New("bind boom")
	}
	t.Cleanup(func() { startObservation = orig })

	run, err := Begin(network.Policy{Profiles: []network.Profile{network.ProfileNone}})
	if err == nil || !strings.Contains(err.Error(), "bind boom") {
		t.Fatalf("Begin error = %v, want the channel failure", err)
	}
	if run != nil {
		t.Errorf("Begin returned a Run %+v, want nil on failure", run)
	}
}

// TestCaptureBaselineStateReadFailure pins that a state document that cannot be
// read (not merely missing) is reported, naming the key, rather than being
// treated as "no home volume".
func TestCaptureBaselineStateReadFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-alt")
	stubLearnReadback(t, "/home/alt", readback.Manifest{})
	testutil.WritePath(t, filepath.Join(state.KeyDir(k), "state.yaml"), "{ corrupt: [\n")

	run := Passive(network.Policy{})
	_, err := run.CaptureBaseline(context.Background(), k, "opencode")
	if err == nil || !strings.Contains(err.Error(), "read state for proj/opencode") {
		t.Fatalf("CaptureBaseline error = %v, want the wrapped state read failure", err)
	}
}

// TestCaptureBaselineManifestFailure pins that a manifest failure aborts before
// the session is recorded.
func TestCaptureBaselineManifestFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-1")

	origHome, origManifest := homeVolumePath, takeManifest
	homeVolumePath = func(context.Context, state.Key) (string, error) { return "/home/vol", nil }
	takeManifest = func(string, string) (readback.Manifest, error) {
		return readback.Manifest{}, errors.New("manifest boom")
	}
	t.Cleanup(func() { homeVolumePath, takeManifest = origHome, origManifest })

	run := Passive(network.Policy{})
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode"); err == nil ||
		!strings.Contains(err.Error(), "manifest boom") {
		t.Fatalf("CaptureBaseline error = %v, want the manifest failure", err)
	}
	if _, ok, err := ReadSession(k); err != nil || ok {
		t.Errorf("ReadLearnSession = ok=%v err=%v, want nothing recorded", ok, err)
	}
}

// TestCaptureBaselineRecordFailure pins that a failure to record the session is
// returned, so the caller does not proceed to attach believing the after-run
// will find a record.
func TestCaptureBaselineRecordFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})

	orig := recordLearnSession
	recordLearnSession = func(state.Key, state.LearnSession) error { return errors.New("record boom") }
	t.Cleanup(func() { recordLearnSession = orig })

	run := Passive(network.Policy{})
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode"); err == nil ||
		!strings.Contains(err.Error(), "record boom") {
		t.Fatalf("CaptureBaseline error = %v, want the record failure", err)
	}
	release, err := ClaimSession(k)
	if err != nil {
		t.Fatalf("ClaimSession after the failed baseline = %v, want the session given up", err)
	}
	release()
}

// TestCaptureBaselineKeepsTheReplacedCaptureWhenRecordingFails pins that a
// saved capture is deleted only once the new record no longer names it.
func TestCaptureBaselineKeepsTheReplacedCaptureWhenRecordingFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	capture := filepath.Join(t.TempDir(), "capture.json")
	if err := os.WriteFile(capture, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	//exhaustruct:ignore // a saved session against the current home
	recordOrphanedSession(t, k, state.LearnSession{HomeVolume: "vol-1", ArtefactPath: capture})
	orig := recordLearnSession
	recordLearnSession = func(state.Key, state.LearnSession) error { return errors.New("record boom") }
	t.Cleanup(func() { recordLearnSession = orig })

	run := Passive(network.Policy{})
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode"); err == nil {
		t.Fatal("CaptureBaseline succeeded, want the record failure")
	}

	if _, err := os.Stat(capture); err != nil {
		t.Errorf("the capture the old record names was deleted: %v", err)
	}
}

func TestCaptureBaselineUsesSetupReservation(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	reservation, err := ReserveSetup(k)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reservation.Release)
	run := Passive(network.Policy{})
	defer run.Close()
	if home, err := run.CaptureBaseline(
		reservation.Context(t.Context()),
		k,
		k.Agent,
	); err != nil ||
		home != "/home/vol" {
		t.Fatalf("capture with an already-held reservation = %q, %v; want /home/vol", home, err)
	}
	if _, err := ClaimSession(k); !errors.Is(err, ErrSessionOwned) {
		t.Fatalf("setup must keep ownership through the run: %v", err)
	}
}

func TestCaptureBaselineRejectsASetupReservationForAnotherKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	reservedKey := state.Key{Slug: "proj", Agent: "opencode2"}
	preparedKey := state.Key{Slug: "other-proj", Agent: "opencode2"}
	seedHomeVolume(t, preparedKey, "other-vol")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	reservation, err := ReserveSetup(reservedKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reservation.Release)
	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	home, err := run.CaptureBaseline(reservation.Context(t.Context()), preparedKey, preparedKey.Agent)
	if home != "" || err == nil || !strings.Contains(err.Error(), "setup reservation does not match") {
		t.Fatalf("capture under another key's reservation = %q, %v; want a key mismatch", home, err)
	}
	if _, found, err := ReadSession(preparedKey); err != nil || found {
		t.Fatalf("capture without ownership wrote a session: found %v, error %v", found, err)
	}
}

func TestCaptureBaselineKeepsTheReviewIfPrepareRestoresItsHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	seedHomeVolume(t, key, "current-home")
	startedAt := time.Date(2026, 12, 11, 16, 30, 0, 0, time.UTC)
	reservation, err := ReserveSetup(key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reservation.Release)
	// State can be repaired after the early checks, restoring a saved review
	// alongside its home reference.
	seedHomeVolume(t, key, "recoverable-home")
	recordOrphanedSession(t, key, state.LearnSession{StartedAt: startedAt, HomeVolume: "recoverable-home"})
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	home, err := run.CaptureBaseline(reservation.Context(t.Context()), key, key.Agent)
	if home != "" || err == nil || !strings.Contains(err.Error(), ReviewCommand(key.Agent)) {
		t.Fatalf("capture when the saved review becomes current = %q, %v; want the review command", home, err)
	}
	if saved, found, err := ReadSession(key); err != nil || !found || !saved.StartedAt.Equal(startedAt) {
		t.Fatalf("capture changed the saved review: %+v (found %v, error %v)", saved, found, err)
	}
}

// TestCaptureBaselineContinuesAnUnfinishedSession pins that a learning run
// over an orphaned session whose observation was lost keeps that session's
// start and baseline, so its after-run covers the home changes of both.
func TestCaptureBaselineContinuesAnUnfinishedSession(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "claude-code"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{Entries: []readback.ManifestEntry{{Key: "now", Hash: "n"}}})
	startedAt := time.Date(2026, 12, 11, 16, 30, 0, 0, time.UTC)
	baseline := []state.LearnManifestEntry{{Key: "then", Hash: "t"}}
	recordOrphanedSession(t, k, state.LearnSession{StartedAt: startedAt, HomeVolume: "vol-1", Baseline: baseline})

	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	if _, err := run.CaptureBaseline(context.Background(), k, "claude-code"); err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}

	recorded, _, _ := ReadSession(k)
	if !recorded.StartedAt.Equal(startedAt) || len(recorded.Baseline) != 1 || recorded.Baseline[0].Key != "then" {
		t.Errorf("record = %+v, want the unfinished session's start and baseline", recorded)
	}
	if len(run.baseline.Entries) != 1 || run.baseline.Entries[0].Key != "then" {
		t.Errorf("run baseline = %+v, want the unfinished session's", run.baseline)
	}
	if from, continued := run.ContinuedFrom(); !continued || !from.Equal(startedAt) {
		t.Errorf("ContinuedFrom = %v, %v; want %v, true", from, continued, startedAt)
	}
}

// TestCaptureBaselineStartsAfreshOverAnUnusableSession pins that a learning
// run does not continue a session it cannot extend: one taken against a home
// volume since recreated, or one whose observation was saved for review, which
// it replaces and whose capture it deletes.
func TestCaptureBaselineStartsAfreshOverAnUnusableSession(t *testing.T) {
	for _, tc := range []struct {
		name          string
		recordVolume  string
		savedCapture  bool
		captureRemove bool
	}{
		{"home volume recreated", "vol-0", false, false},
		{"observation saved", "vol-1", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "proj", Agent: "claude-code"}
			seedHomeVolume(t, k, "vol-1")
			stubLearnReadback(
				t,
				"/home/vol",
				readback.Manifest{Entries: []readback.ManifestEntry{{Key: "now", Hash: "n"}}},
			)
			//exhaustruct:ignore // only the fields the decision reads
			record := state.LearnSession{
				StartedAt:  time.Date(2026, 12, 11, 16, 30, 0, 0, time.UTC),
				HomeVolume: tc.recordVolume,
				Baseline:   []state.LearnManifestEntry{{Key: "then", Hash: "t"}},
			}
			if tc.savedCapture {
				record.ArtefactPath = filepath.Join(t.TempDir(), "capture.json")
				if err := os.WriteFile(record.ArtefactPath, []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			recordOrphanedSession(t, k, record)

			run := Passive(network.Policy{})
			t.Cleanup(run.Close)
			if _, err := run.CaptureBaseline(context.Background(), k, "claude-code"); err != nil {
				t.Fatalf("CaptureBaseline: %v", err)
			}

			if _, continued := run.ContinuedFrom(); continued {
				t.Error("ContinuedFrom reports a continuation for a fresh session")
			}
			recorded, _, _ := ReadSession(k)
			if len(recorded.Baseline) != 1 || recorded.Baseline[0].Key != "now" {
				t.Errorf("record baseline = %+v, want a fresh one", recorded.Baseline)
			}
			var wantReplacedAt time.Time
			if tc.captureRemove {
				wantReplacedAt = record.StartedAt
			}
			replacedAt, replaced := run.ReplacedSavedSession()
			if replaced != tc.captureRemove || !replacedAt.Equal(wantReplacedAt) {
				t.Errorf(
					"ReplacedSavedSession = %v, %v; want %v, %v",
					replacedAt,
					replaced,
					wantReplacedAt,
					tc.captureRemove,
				)
			}
			if tc.captureRemove {
				if _, err := os.Stat(record.ArtefactPath); !os.IsNotExist(err) {
					t.Errorf("the replaced capture still exists: %v", err)
				}
			}
		})
	}
}

// stopCountingObserver counts Stop calls.
type stopCountingObserver struct {
	fixedObserver

	stops *int
}

func (o stopCountingObserver) Stop() channel.Observation {
	*o.stops++
	return channel.Observation{}
}

// TestCloseStopsTheChannel pins that Close stops the observation channel, so
// a run that ends before its after-run does not leave the proxy running.
func TestCloseStopsTheChannel(t *testing.T) {
	stops := 0
	run := &Run{observer: stopCountingObserver{stops: &stops}}

	run.Close()

	if stops != 1 {
		t.Errorf("Stop calls = %d, want 1", stops)
	}
}

// TestCaptureBaselineForgetsTheContinuationWhenRecordingFails pins that a run
// whose record could not be written does not report a continuation.
func TestCaptureBaselineForgetsTheContinuationWhenRecordingFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	recordOrphanedSession(t, k, state.LearnSession{
		StartedAt: time.Date(2026, 12, 11, 16, 30, 0, 0, time.UTC), HomeVolume: "vol-1",
		Baseline: []state.LearnManifestEntry{{Key: "f", Hash: "old"}},
	})
	orig := recordLearnSession
	recordLearnSession = func(state.Key, state.LearnSession) error { return errors.New("record boom") }
	t.Cleanup(func() { recordLearnSession = orig })

	run := Passive(network.Policy{})
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode"); err == nil {
		t.Fatal("CaptureBaseline succeeded, want the record failure")
	}

	if _, continued := run.ContinuedFrom(); continued {
		t.Error("ContinuedFrom reports a continuation the run never recorded")
	}
}

// TestCaptureBaselineKeepsAnInstalledRecord pins that a record write that
// installed the record and failed only to make it durable counts as recorded:
// the run keeps owning the session and its after-run updates the record.
func TestCaptureBaselineKeepsAnInstalledRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withoutClaimPatience(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	orig := recordLearnSession
	recordLearnSession = func(key state.Key, record state.LearnSession) error {
		if err := orig(key, record); err != nil {
			return err
		}
		return fmt.Errorf("sync state dir: %w", atomicwrite.ErrInstalled)
	}
	t.Cleanup(func() { recordLearnSession = orig })

	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode"); err != nil {
		t.Fatalf("CaptureBaseline = %v, want the installed record accepted", err)
	}

	if !run.sessionRecorded {
		t.Error("the run does not count the installed record as its own")
	}
	if _, err := ClaimSession(k); !errors.Is(err, ErrSessionOwned) {
		t.Errorf("ClaimSession = %v, want the run to keep owning the session", err)
	}
}

func TestCaptureBaselineKeepsAPendingReviewFromImplicitLearning(t *testing.T) {
	for name, testCase := range map[string]struct {
		continuing, explicit bool
		record               state.LearnSession
		refused              bool
	}{
		"first-run choice":           {record: state.LearnSession{HomeVolume: "vol-1"}, refused: true},
		"continued session":          {continuing: true, record: state.LearnSession{HomeVolume: "vol-1"}},
		"continued saved capture":    {continuing: true, record: state.LearnSession{HomeVolume: "vol-1", ArtefactPath: "capture.json"}, refused: true},
		"continued but home changed": {continuing: true, record: state.LearnSession{HomeVolume: "vol-0"}, refused: true},
		"explicit learning":          {explicit: true, record: state.LearnSession{HomeVolume: "vol-1"}},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "proj", Agent: "opencode2"}
			seedHomeVolume(t, key, "vol-1")
			recordOrphanedSession(t, key, testCase.record)
			stubLearnReadback(t, "/home/vol", readback.Manifest{})
			run := Passive(network.Policy{})
			t.Cleanup(run.Close)
			ctx := t.Context()
			if !testCase.explicit {
				ctx = WithImplicitLearning(ctx, testCase.continuing)
			}

			_, err := run.CaptureBaseline(ctx, key, key.Agent)

			if testCase.refused {
				require.ErrorIs(t, err, ErrPendingReview)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestCaptureBaselineStartsImplicitLearningWithoutAReview(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	seedHomeVolume(t, key, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	run := Passive(network.Policy{})
	t.Cleanup(run.Close)

	_, err := run.CaptureBaseline(WithImplicitLearning(t.Context(), false), key, key.Agent)

	require.NoError(t, err)
}
