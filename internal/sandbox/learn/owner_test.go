package learn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/learnapply"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// withoutClaimPatience makes a learning run give up on a held owner lock at
// once, so a refusal test does not wait.
func withoutClaimPatience(t *testing.T) {
	t.Helper()
	orig := ownerClaimPatience
	ownerClaimPatience = 0
	t.Cleanup(func() { ownerClaimPatience = orig })
}

func TestCheckSetupReview(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := CheckSetupReview(key); err != nil {
		t.Fatalf("setup on a new home should be allowed: %v", err)
	}

	seedHomeVolume(t, key, "current-home")
	recordOrphanedSession(t, key, state.LearnSession{HomeVolume: "old-home"})
	if err := CheckSetupReview(key); err == nil || !strings.Contains(err.Error(), "resolve the home") {
		t.Fatalf("setup must leave the unresolved review alone, got %v", err)
	}

	recordOrphanedSession(t, key, state.LearnSession{HomeVolume: "current-home"})
	if err := CheckSetupReview(key); err == nil || !strings.Contains(err.Error(), ReviewCommand(key.Agent)) {
		t.Fatalf("setup with a pending review should name the review command, got %v", err)
	}

	if err := os.WriteFile(filepath.Join(state.KeyDir(key), "state.yaml"), []byte("["), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckSetupReview(key); !errors.Is(err, state.ErrStateUnparsable) {
		t.Fatalf("setup must report the underlying state error, got %v", err)
	}
}

func TestReserveSetupRefusesAnOwnedSession(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	release, err := ClaimSession(key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	if reservation, err := ReserveSetup(key); reservation.release != nil || !errors.Is(err, ErrSessionOwned) {
		t.Fatalf("ReserveSetup should refuse a held session, got reservation %v and error %v", reservation, err)
	}
}

func TestSetupReservationReleasesOwnership(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	reservation, err := ReserveSetup(key)
	if err != nil {
		t.Fatal(err)
	}
	reservation.Release()
	release, err := ClaimSession(key)
	if err != nil {
		t.Fatalf("session should be available after releasing its reservation: %v", err)
	}
	release()
}

func TestVerifySetupReservationAcceptsAnOrdinaryRun(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := VerifySetupReservation(t.Context(), key); err != nil {
		t.Fatalf("a run without a setup reservation must still be allowed: %v", err)
	}
}

func TestReserveSetupRechecksForReviewAndReleasesOnRefusal(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	seedHomeVolume(t, key, "vol")
	if err := CheckSetupReview(key); err != nil {
		t.Fatalf("pre-menu review check: %v", err)
	}
	// Another learning run can record its review while the setup menu is open.
	recordOrphanedSession(t, key, state.LearnSession{HomeVolume: "vol"})
	if reservation, err := ReserveSetup(key); reservation.release != nil || err == nil ||
		!strings.Contains(err.Error(), ReviewCommand(key.Agent)) {
		t.Fatalf("ReserveSetup should refuse the new review, got reservation %v and error %v", reservation, err)
	}
	release, err := ClaimSession(key)
	if err != nil {
		t.Fatalf("the refused setup left ownership held: %v", err)
	}
	release()
}

// TestCaptureBaselineOwnsTheSessionUntilClose pins that the run that records a
// learning session owns it until Close: meanwhile no one else can claim it, and
// a second run cannot record over it.
func TestCaptureBaselineOwnsTheSessionUntilClose(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withoutClaimPatience(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})

	owner := Passive(network.Policy{})
	if _, err := owner.CaptureBaseline(context.Background(), k, "opencode"); err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	recorded, _, _ := ReadSession(k)

	if _, err := ClaimSession(k); !errors.Is(err, ErrSessionOwned) {
		t.Fatalf("ClaimSession while the owner runs = %v, want ErrSessionOwned", err)
	}
	second := Passive(network.Policy{})
	if _, err := second.CaptureBaseline(context.Background(), k, "opencode"); !errors.Is(err, ErrSessionOwned) {
		t.Fatalf("second CaptureBaseline error = %v, want ErrSessionOwned", err)
	}
	if again, _, _ := ReadSession(k); !again.StartedAt.Equal(recorded.StartedAt) {
		t.Errorf("the second run replaced the owned record: %v, want %v", again.StartedAt, recorded.StartedAt)
	}

	owner.Close()

	release, err := ClaimSession(k)
	if err != nil {
		t.Fatalf("ClaimSession after Close = %v, want the session free", err)
	}
	release()
}

// TestCaptureBaselineWaitsOutABriefClaim pins that a learning run waits for a
// launcher that holds the owner lock only to look at the session, instead of
// being refused the session.
func TestCaptureBaselineWaitsOutABriefClaim(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	release, err := ClaimSession(k)
	if err != nil {
		t.Fatalf("ClaimSession: %v", err)
	}
	time.AfterFunc(100*time.Millisecond, release)

	run := Passive(network.Policy{})
	t.Cleanup(run.Close)
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode"); err != nil {
		t.Fatalf("CaptureBaseline = %v, want it to wait out the brief claim", err)
	}
}

// TestOwnerLockSurvivesStateRemoval pins that the owner lock lives outside the
// key's removable state dir: removing that dir does not free a held session.
func TestOwnerLockSurvivesStateRemoval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	release, err := ClaimSession(k)
	if err != nil {
		t.Fatalf("ClaimSession: %v", err)
	}
	t.Cleanup(release)

	if err := os.RemoveAll(state.KeyDir(k)); err != nil {
		t.Fatal(err)
	}

	if _, err := ClaimSession(k); !errors.Is(err, ErrSessionOwned) {
		t.Errorf("ClaimSession after removing the state dir = %v, want ErrSessionOwned", err)
	}
}

// TestFinishLeavesASessionAnotherRunOwns pins that a run refused the session by
// its owner reviews nothing in its after-run (it has no baseline) and neither
// records over nor clears the owner's record.
func TestFinishLeavesASessionAnotherRunOwns(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withoutClaimPatience(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-1")
	stubLearnReadback(t, "/home/vol", readback.Manifest{})
	stubFinishAnalysis(t)
	analysed := false
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult {
		analysed = true
		return nil
	}
	owner := Passive(network.Policy{})
	t.Cleanup(owner.Close)
	if _, err := owner.CaptureBaseline(context.Background(), k, "opencode"); err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	recorded, _, _ := ReadSession(k)

	second, err := Begin(network.Policy{Profiles: []network.Profile{network.ProfileNone}})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := second.CaptureBaseline(context.Background(), k, "opencode"); !errors.Is(err, ErrSessionOwned) {
		t.Fatalf("second CaptureBaseline error = %v, want ErrSessionOwned", err)
	}
	ui := &termiotest.Mock{}
	if err := second.Finish(context.Background(), FinishInput{
		Key: k, Slug: "proj", Agent: "opencode", Paths: configpaths.Get(), UI: ui,
	}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	second.Close()

	if analysed {
		t.Error("the refused run analysed a home it took no baseline of")
	}
	if len(ui.WarnCalls) != 1 {
		t.Errorf("WarnCalls = %v, want one note that the other launcher reviews the session", ui.WarnCalls)
	}
	after, found, _ := ReadSession(k)
	if !found || after.ArtefactPath != "" || !after.StartedAt.Equal(recorded.StartedAt) {
		t.Errorf("owner's record = %+v (found %v), want it untouched", after, found)
	}
}

// TestFinishKeepsTheRecordAfterAFailedBaseline pins that a run whose baseline
// failed after it claimed the session leaves the recorded session alone at its
// after-run: an unfinished session it meant to continue stays reviewable.
func TestFinishKeepsTheRecordAfterAFailedBaseline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHomeVolume(t, k, "vol-1")
	stubFinishAnalysis(t)
	startedAt := time.Date(2026, 12, 11, 16, 30, 0, 0, time.UTC)
	recordOrphanedSession(t, k, state.LearnSession{
		StartedAt: startedAt, HomeVolume: "vol-1", Baseline: []state.LearnManifestEntry{{Key: "f", Hash: "old"}},
	})
	origHome := homeVolumePath
	homeVolumePath = func(context.Context, state.Key) (string, error) { return "", errors.New("inspect failed") }
	t.Cleanup(func() { homeVolumePath = origHome })

	run, err := Begin(network.Policy{Profiles: []network.Profile{network.ProfileNone}})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := run.CaptureBaseline(context.Background(), k, "opencode"); err == nil {
		t.Fatal("CaptureBaseline succeeded, want the home failure")
	}
	if err := run.Finish(context.Background(), FinishInput{
		Key: k, Slug: "proj", Agent: "opencode", Paths: configpaths.Get(), UI: &termiotest.Mock{},
	}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	run.Close()

	after, found, _ := ReadSession(k)
	if !found || !after.StartedAt.Equal(startedAt) || len(after.Baseline) != 1 || after.ArtefactPath != "" {
		t.Errorf("record = %+v (found %v), want the unfinished session untouched", after, found)
	}
}

// breakOwnerLockDir puts a file where the key's lock dir belongs, so claiming
// the session fails for a reason other than contention.
func breakOwnerLockDir(t *testing.T, k state.Key) {
	t.Helper()
	dir := state.ProjectVMLockDir(k)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestClaimSessionFailures pins that a claim failing for a reason other than
// contention names the failing step and is not read as an owned session.
func TestClaimSessionFailures(t *testing.T) {
	k := state.Key{Slug: "proj", Agent: "opencode"}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T)
		want  string
	}{
		{"lock dir", func(t *testing.T) { breakOwnerLockDir(t, k) }, "create learn owner lock dir"},
		{"lock file", func(t *testing.T) {
			if err := os.MkdirAll(filepath.Join(state.ProjectVMLockDir(k), ownerLockName), 0o700); err != nil {
				t.Fatal(err)
			}
		}, "open learn owner lock"},
		{"flock", func(t *testing.T) {
			orig := lockOwnerFile
			lockOwnerFile = func(*os.File) error { return errors.New("flock boom") }
			t.Cleanup(func() { lockOwnerFile = orig })
		}, "lock learn owner lock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			tc.setup(t)

			release, err := ClaimSession(k)

			if release != nil || err == nil || errors.Is(err, ErrSessionOwned) ||
				!strings.Contains(err.Error(), tc.want) {
				t.Errorf("ClaimSession = %v, want an error containing %q", err, tc.want)
			}
			if errors.Unwrap(err) == nil {
				t.Errorf("ClaimSession error %v lost its underlying cause", err)
			}
		})
	}
}

// TestClaimSessionKeepsTheLockPrivate pins the owner lock's permissions: only
// the user can open its dir and file.
func TestClaimSessionKeepsTheLockPrivate(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	release, err := ClaimSession(k)
	if err != nil {
		t.Fatalf("ClaimSession: %v", err)
	}
	t.Cleanup(release)

	dirInfo, err := os.Stat(state.ProjectVMLockDir(k))
	if err != nil {
		t.Fatal(err)
	}
	fileInfo, err := os.Stat(filepath.Join(state.ProjectVMLockDir(k), ownerLockName))
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 || fileInfo.Mode().Perm() != 0o600 {
		t.Errorf("modes = dir %v, file %v; want 0700 and 0600", dirInfo.Mode().Perm(), fileInfo.Mode().Perm())
	}
}

func TestAnEmptySetupReservationReservesNoKey(t *testing.T) {
	ctx := SetupReservation{}.Context(t.Context())

	require.NoError(t, VerifySetupReservation(ctx, state.Key{Slug: "proj", Agent: "opencode"}))
}
