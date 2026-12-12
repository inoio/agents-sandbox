package learn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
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

// learnSnapshotFiles lists the recorded snapshots a run left for slug.
func learnSnapshotFiles(t *testing.T, slug string) []string {
	t.Helper()
	dir := filepath.Join(configpaths.Get().UserStateDir(), learnSnapshotDirName, slug)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("read the learn snapshot dir: %v", err)
	}
	files := make([]string, 0, len(entries))
	for _, entry := range entries {
		files = append(files, entry.Name())
	}
	return files
}

// writePriorSnapshot writes a snapshot file a prior record names.
func writePriorSnapshot(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "prior.config.json")
	if err := os.WriteFile(path, []byte(`{"path":"p","content":"{}"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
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
}

func (o *credentialObserver) Overlay() network.Policy { return network.Policy{} }
func (o *credentialObserver) SetCredentials(identities []channel.CredentialIdentity) {
	o.identities = append([]channel.CredentialIdentity(nil), identities...)
}
func (o *credentialObserver) Stop() channel.Observation { return channel.Observation{} }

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
	if !slices.Equal(identity.HeaderFields, []string{"Authorization", "X-API-Key"}) {
		t.Fatalf("header fields = %v, want the secret's fields", identity.HeaderFields)
	}
	want := analyser.ConfiguredSecret{Value: "real", Hosts: []string{"api.example"}}
	if got := run.secrets["TOKEN"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("kept secret = %+v, want %+v", got, want)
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
	home, err := run.CaptureBaseline(context.Background(), k, "opencode", AgentConfigSnapshot{})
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

func TestCaptureBaselineNoHomeVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}

	origHome := homeVolumePath
	homeVolumePath = func(context.Context, state.Key) (string, error) {
		return "", fmt.Errorf("no home volume: %w", readback.ErrNoHomeVolume)
	}
	t.Cleanup(func() { homeVolumePath = origHome })

	run := Passive(network.Policy{})
	if _, err := run.CaptureBaseline(
		context.Background(),
		k,
		"opencode",
		AgentConfigSnapshot{},
	); !errors.Is(
		err,
		readback.ErrNoHomeVolume,
	) {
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
	_, err := run.CaptureBaseline(context.Background(), k, "opencode", AgentConfigSnapshot{})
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
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode", AgentConfigSnapshot{}); err == nil ||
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
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode", AgentConfigSnapshot{}); err == nil ||
		!strings.Contains(err.Error(), "record boom") {
		t.Fatalf("CaptureBaseline error = %v, want the record failure", err)
	}
	release, err := ClaimSession(k)
	if err != nil {
		t.Fatalf("ClaimSession after the failed baseline = %v, want the session given up", err)
	}
	release()
}

// TestCaptureBaselineRemovesTheSnapshotWhenRecordingFails pins that the snapshot
// a failed record would have named is deleted again, so the state tree does not
// accumulate a file no record names.
func TestCaptureBaselineRemovesTheSnapshotWhenRecordingFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})

	orig := recordLearnSession
	recordLearnSession = func(state.Key, state.LearnSession) error { return errors.New("record boom") }
	t.Cleanup(func() { recordLearnSession = orig })

	run := Passive(network.Policy{})
	_, err := run.CaptureBaseline(context.Background(), k, "opencode2", AgentConfigSnapshot{
		Path:    "/home/dev/.config/opencode2/opencode.json",
		Content: []byte(`{"model":"demo/model"}`),
	})
	if err == nil || !strings.Contains(err.Error(), "record boom") {
		t.Fatalf("CaptureBaseline error = %v, want the record failure", err)
	}
	if files := learnSnapshotFiles(t, k.Slug); len(files) != 0 {
		t.Errorf("snapshots after the failed record = %v, want the just-written one removed", files)
	}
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
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode", AgentConfigSnapshot{}); err == nil {
		t.Fatal("CaptureBaseline succeeded, want the record failure")
	}

	if _, err := os.Stat(capture); err != nil {
		t.Errorf("the capture the old record names was deleted: %v", err)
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
	if _, err := run.CaptureBaseline(context.Background(), k, "claude-code", AgentConfigSnapshot{}); err != nil {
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

// TestCaptureBaselineReplacesTheContinuedSnapshot pins that continuing an
// unfinished session deletes the snapshot the previous record named, which the
// new present snapshot replaces.
func TestCaptureBaselineReplacesTheContinuedSnapshot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "claude-code"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})

	priorSnapshot := writePriorSnapshot(t)
	//exhaustruct:ignore // only the fields the continuation reads
	recordOrphanedSession(t, k, state.LearnSession{
		StartedAt:        time.Date(2026, 12, 11, 16, 30, 0, 0, time.UTC),
		HomeVolume:       "vol-1",
		AgentConfigPath:  priorSnapshot,
		AgentConfigState: state.LearnBaselinePresent,
	})

	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	if _, err := run.CaptureBaseline(context.Background(), k, "claude-code", AgentConfigSnapshot{
		Path:    "/home/dev/.config/claude-code/settings.json",
		Content: []byte(`{"model":"demo"}`),
	}); err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	if _, err := os.Stat(priorSnapshot); !os.IsNotExist(err) {
		t.Errorf("the continued session's prior snapshot still exists: %v", err)
	}
	recorded, _, _ := ReadSession(k)
	if recorded.AgentConfigState != state.LearnBaselinePresent || recorded.AgentConfigPath == "" {
		t.Fatalf(
			"recorded snapshot = %q/%q, want the new present capture",
			recorded.AgentConfigPath,
			recorded.AgentConfigState,
		)
	}
	replacement := LoadAgentConfigSnapshot(recorded)
	if replacement.State != state.LearnBaselinePresent ||
		replacement.Path != "/home/dev/.config/claude-code/settings.json" ||
		len(replacement.Content) == 0 ||
		!strings.Contains(string(replacement.Content), "demo") {
		t.Errorf("replacement snapshot = %+v, want the new content recorded", replacement)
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
			record.AgentConfigPath = writePriorSnapshot(t)
			recordOrphanedSession(t, k, record)

			run := Passive(network.Policy{})
			t.Cleanup(run.Close)
			if _, err := run.CaptureBaseline(
				context.Background(),
				k,
				"claude-code",
				AgentConfigSnapshot{},
			); err != nil {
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
			if _, err := os.Stat(record.AgentConfigPath); !os.IsNotExist(err) {
				t.Errorf("the replaced record's snapshot still exists: %v", err)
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
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode", AgentConfigSnapshot{}); err == nil {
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
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode", AgentConfigSnapshot{}); err != nil {
		t.Fatalf("CaptureBaseline = %v, want the installed record accepted", err)
	}

	if !run.sessionRecorded {
		t.Error("the run does not count the installed record as its own")
	}
	if _, err := ClaimSession(k); !errors.Is(err, ErrSessionOwned) {
		t.Errorf("ClaimSession = %v, want the run to keep owning the session", err)
	}
}

// TestCaptureBaselineWritesNoCredentialLiteral pins that the recorded snapshot
// holds the credential's placeholder rather than the launcher literal, and that
// the file is owner-only.
func TestCaptureBaselineWritesNoCredentialLiteral(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})

	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	_, err := run.CaptureBaseline(context.Background(), k, "opencode2", AgentConfigSnapshot{
		Path: "/home/dev/.config/opencode2/opencode.json",
		Content: []byte(`{"provider":{"demo":{"options":{
			"baseURL":"https://api.example","apiKey":"sk_live_abcdefghijklmnop"}}}}`),
	})
	if err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	recorded, ok, err := ReadSession(k)
	if err != nil || !ok {
		t.Fatalf("ReadSession: ok=%v err=%v", ok, err)
	}
	if recorded.AgentConfigState != state.LearnBaselinePresent {
		t.Fatalf("AgentConfigState = %q, want present", recorded.AgentConfigState)
	}
	if recorded.AgentConfigPath == "" {
		t.Fatal("AgentConfigPath is empty, want a recorded snapshot")
	}
	content, err := os.ReadFile(recorded.AgentConfigPath)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if strings.Contains(string(content), "sk_live_abcdefghijklmnop") {
		t.Errorf("snapshot holds the raw credential: %s", content)
	}
	if !strings.Contains(string(content), "${DEMO_API_KEY}") {
		t.Errorf("snapshot = %s, want the credential placeholder", content)
	}
	info, err := os.Stat(recorded.AgentConfigPath)
	if err != nil {
		t.Fatalf("stat snapshot: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("snapshot mode = %o, want 600", perm)
	}
}

// TestCaptureBaselineRecordsTheSnapshotBeforeAttach pins that the initial
// session record already carries the present state and an owner-only snapshot
// file when CaptureBaseline returns, so a crash before attach leaves a usable
// baseline.
func TestCaptureBaselineRecordsTheSnapshotBeforeAttach(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})

	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode2", AgentConfigSnapshot{
		Path:    "/home/dev/.config/opencode2/opencode.json",
		Content: []byte(`{"model":"demo/model"}`),
	}); err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}

	recorded, ok, err := ReadSession(k)
	if err != nil || !ok {
		t.Fatalf("ReadSession: ok=%v err=%v", ok, err)
	}
	if recorded.AgentConfigState != state.LearnBaselinePresent || recorded.AgentConfigPath == "" {
		t.Fatalf("recorded baseline = %q at %q, want present with a snapshot path",
			recorded.AgentConfigState, recorded.AgentConfigPath)
	}
	if _, err := os.Stat(recorded.AgentConfigPath); err != nil {
		t.Errorf("snapshot not written before attach: %v", err)
	}
}

// TestCaptureBaselineRecordsAVerifiedEmptyBaseline pins that empty launcher
// content records the empty state with no snapshot file.
func TestCaptureBaselineRecordsAVerifiedEmptyBaseline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})

	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode2", AgentConfigSnapshot{
		Path: "/home/dev/.config/opencode2/opencode.json",
	}); err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}

	recorded, ok, err := ReadSession(k)
	if err != nil || !ok {
		t.Fatalf("ReadSession: ok=%v err=%v", ok, err)
	}
	if recorded.AgentConfigState != state.LearnBaselineEmpty {
		t.Errorf("AgentConfigState = %q, want empty", recorded.AgentConfigState)
	}
	if recorded.AgentConfigPath != "" {
		t.Errorf("AgentConfigPath = %q, want none for an empty baseline", recorded.AgentConfigPath)
	}
	if files := learnSnapshotFiles(t, k.Slug); len(files) != 0 {
		t.Errorf("snapshots for an empty baseline = %v, want none", files)
	}
}

// TestCaptureBaselineRecordsAnUnrecordableBaseline pins that launcher content
// holding a credential the transform cannot replace records the unrecordable
// state and writes no snapshot file.
func TestCaptureBaselineRecordsAnUnrecordableBaseline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})

	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode2", AgentConfigSnapshot{
		Path:    "/home/dev/.config/opencode2/opencode.json",
		Content: []byte(`{"provider":{"demo":{"options":{"apiKey":"sk_live_abcdefghijklmnop"}}}}`),
	}); err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}

	recorded, ok, err := ReadSession(k)
	if err != nil || !ok {
		t.Fatalf("ReadSession: ok=%v err=%v", ok, err)
	}
	if recorded.AgentConfigState != state.LearnBaselineUnrecordable {
		t.Errorf("AgentConfigState = %q, want unrecordable", recorded.AgentConfigState)
	}
	if recorded.AgentConfigPath != "" {
		t.Errorf("AgentConfigPath = %q, want none for an unrecordable baseline", recorded.AgentConfigPath)
	}
}
