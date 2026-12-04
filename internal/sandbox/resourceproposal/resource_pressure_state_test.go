package resourceproposal

import (
	"errors"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

func seedResourcePressureState(t *testing.T, k state.Key, hs state.HomeState) {
	t.Helper()
	if err := state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		*cur = hs
		return true, nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
}

func TestRecordResourcePressureWritesExistingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedResourcePressureState(t, k, state.HomeState{HomeVolume: "vol"})

	seenAt := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	rp := state.ResourcePressureState{
		Kind:      "memory",
		Evidence:  "oom-log",
		Victim:    "opencode",
		OOMSeenAt: seenAt,
	}
	if err := recordResourcePressure(k, rp); err != nil {
		t.Fatalf("recordResourcePressure: %v", err)
	}

	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.ResourcePressure == nil {
		t.Fatal("ResourcePressure is nil")
	}
	if got.ResourcePressure.Kind != "memory" || got.ResourcePressure.Victim != "opencode" {
		t.Errorf("ResourcePressure = %+v", got.ResourcePressure)
	}
	if !got.ResourcePressure.OOMSeenAt.Equal(seenAt) {
		t.Errorf("OOMSeenAt = %v, want %v", got.ResourcePressure.OOMSeenAt, seenAt)
	}
	if got.HomeVolume != "vol" {
		t.Errorf("HomeVolume = %q, want preserved vol", got.HomeVolume)
	}
}

func TestRecordResourcePressureSkipsMissingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}

	if err := recordResourcePressure(k, state.ResourcePressureState{Kind: "memory"}); err != nil {
		t.Fatalf("recordResourcePressure: %v", err)
	}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want ErrStateNotFound (no state created)", err)
	}
}

func TestRecordResourcePressureSkipsUnchangedMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	rp := state.ResourcePressureState{Kind: "memory", OOMSeenAt: time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)}
	seedResourcePressureState(t, k, state.HomeState{ResourcePressure: &rp})

	if err := recordResourcePressure(k, rp); err != nil {
		t.Fatalf("recordResourcePressure: %v", err)
	}
}

func TestMarkResourcePressureOfferedPreservesFields(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seenAt := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	seedResourcePressureState(t, k, state.HomeState{
		HomeVolume:       "vol",
		ResourcePressure: &state.ResourcePressureState{Kind: "memory", Victim: "cat", OOMSeenAt: seenAt},
	})

	offeredAt := seenAt.Add(time.Hour)
	if err := markResourcePressureOffered(k, seenAt, offeredAt); err != nil {
		t.Fatalf("markResourcePressureOffered: %v", err)
	}

	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.ResourcePressure == nil {
		t.Fatal("ResourcePressure is nil")
	}
	if !got.ResourcePressure.OfferedAt.Equal(offeredAt) {
		t.Errorf("OfferedAt = %v, want %v", got.ResourcePressure.OfferedAt, offeredAt)
	}
	if got.ResourcePressure.Kind != "memory" || got.ResourcePressure.Victim != "cat" {
		t.Errorf("Kind/Victim not preserved: %+v", got.ResourcePressure)
	}
	if !got.ResourcePressure.OOMSeenAt.Equal(seenAt) {
		t.Errorf("OOMSeenAt = %v, want %v", got.ResourcePressure.OOMSeenAt, seenAt)
	}
}

func TestMarkResourcePressureOfferedSkipsNewerHit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	answeredSeenAt := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	newerSeenAt := answeredSeenAt.Add(time.Minute)
	seedResourcePressureState(t, k, state.HomeState{
		ResourcePressure: &state.ResourcePressureState{Kind: "memory", OOMSeenAt: newerSeenAt},
	})

	if err := markResourcePressureOffered(k, answeredSeenAt, answeredSeenAt.Add(time.Hour)); err != nil {
		t.Fatalf("markResourcePressureOffered: %v", err)
	}

	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.ResourcePressure == nil || !got.ResourcePressure.OfferedAt.IsZero() {
		t.Fatalf("a newer hit must stay unanswered, got %+v", got.ResourcePressure)
	}
}

func TestMarkResourcePressureOfferedSkipsAbsentMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedResourcePressureState(t, k, state.HomeState{HomeVolume: "vol"})

	if err := markResourcePressureOffered(k, time.Time{}, time.Now()); err != nil {
		t.Fatalf("markResourcePressureOffered: %v", err)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.ResourcePressure != nil {
		t.Fatalf("ResourcePressure = %+v, want nil", got.ResourcePressure)
	}
}

// TestMarkResourcePressureOfferedSkipsMissingState pins that answering with no
// state at all is a no-op and never creates a fingerprint-less state file.
func TestMarkResourcePressureOfferedSkipsMissingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}

	if err := markResourcePressureOffered(k, time.Time{}, time.Now()); err != nil {
		t.Fatalf("markResourcePressureOffered: %v", err)
	}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want ErrStateNotFound (no state created)", err)
	}
}
