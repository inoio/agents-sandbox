package pruning

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestPruneVolumes(t *testing.T) {
	old := time.Now().Add(-15 * 24 * time.Hour)

	home := func(name string) msb.VolumeHandle {
		return &msbtest.MockVolumeHandle{Name_: name, CreatedAt_: old}
	}

	t.Run("prunes stale slug volumes and keeps others", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		client := &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{
				home("agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143022"),
				home("agents-sandbox-home-kept-1mjusbm3wikhb0-20260806T143022"),
			},
		}
		msbtest.WithMsbMock(t, client)
		stateMap := PruneState{
			ToPrune: map[state.Key]msb.SandboxHandle{
				{Slug: "stale-1mjusbm3wikhb0", Agent: ""}: &msbtest.MockSandboxHandle{},
			},
			ToKeep: map[state.Key]msb.SandboxHandle{
				{Slug: "kept-1mjusbm3wikhb0", Agent: ""}: &msbtest.MockSandboxHandle{},
			},
		}
		ui := &termiotest.Mock{}
		r, err := PruneVolumes(context.Background(), stateMap, false, ui)
		if err != nil {
			t.Fatalf("PruneVolumes: %v", err)
		}
		if r.VolumesPruned != 1 {
			t.Errorf("VolumesPruned = %d, want 1", r.VolumesPruned)
		}
		if len(client.RemovedVolumes) != 1 ||
			client.RemovedVolumes[0] != "agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143022" {
			t.Errorf("RemovedVolumes = %v, want stale volume only", client.RemovedVolumes)
		}
	})

	t.Run("removes state when the last unreferenced volume for slug is removed", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		slug := "stale-1mjusbm3wikhb0"
		// The state records no home volume, so it does not reference the volume
		// below and the reference guard lets the volume be reclaimed; the state
		// then has nothing left to protect and is removed too.
		if err := seedHomeState(
			state.Key{Slug: slug, Agent: ""},
			state.HomeState{},
		); err != nil {
			t.Fatalf("seedHomeState: %v", err)
		}
		client := &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{home("agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143022")},
		}
		msbtest.WithMsbMock(t, client)
		stateMap := PruneState{
			ToPrune: map[state.Key]msb.SandboxHandle{{Slug: slug, Agent: ""}: &msbtest.MockSandboxHandle{}},
		}
		ui := &termiotest.Mock{}
		if _, err := PruneVolumes(context.Background(), stateMap, false, ui); err != nil {
			t.Fatalf("PruneVolumes: %v", err)
		}
		if _, err := state.ReadState(state.Key{Slug: slug, Agent: ""}); !errors.Is(err, state.ErrStateNotFound) {
			t.Errorf("state file for %s should be removed, got err=%v", slug, err)
		}
	})

	t.Run("keeps state when a volume for slug remains", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		slug := "stale-1mjusbm3wikhb0"
		if err := seedHomeState(
			state.Key{Slug: slug, Agent: ""},
			state.HomeState{HomeVolume: "agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143022"},
		); err != nil {
			t.Fatalf("seedHomeState: %v", err)
		}
		client := &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{
				home("agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143022"),
				home("agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143023"),
			},
			RemoveVolumeFn: func(_ context.Context, name string) error {
				if name == "agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143023" {
					return errors.New("boom")
				}
				return nil
			},
		}
		msbtest.WithMsbMock(t, client)
		stateMap := PruneState{
			ToPrune: map[state.Key]msb.SandboxHandle{{Slug: slug, Agent: ""}: &msbtest.MockSandboxHandle{}},
		}
		ui := &termiotest.Mock{}
		if _, err := PruneVolumes(context.Background(), stateMap, false, ui); err != nil {
			t.Fatalf("PruneVolumes: %v", err)
		}
		if _, err := state.ReadState(state.Key{Slug: slug, Agent: ""}); err != nil {
			t.Errorf("state file for %s should remain when a volume survives, got err=%v", slug, err)
		}
	})

	t.Run("dry run counts but does not delete", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		client := &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{home("agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143022")},
		}
		msbtest.WithMsbMock(t, client)
		stateMap := PruneState{
			ToPrune: map[state.Key]msb.SandboxHandle{
				{Slug: "stale-1mjusbm3wikhb0", Agent: ""}: &msbtest.MockSandboxHandle{},
			},
		}
		ui := &termiotest.Mock{}
		r, err := PruneVolumes(context.Background(), stateMap, true, ui)
		if err != nil {
			t.Fatalf("PruneVolumes: %v", err)
		}
		if r.VolumesPruned != 1 {
			t.Errorf("VolumesPruned = %d, want 1", r.VolumesPruned)
		}
		if len(client.RemovedVolumes) != 0 {
			t.Errorf("dry run removed volumes: %v", client.RemovedVolumes)
		}
	})

	t.Run("returns ListVolumes error", func(t *testing.T) {
		client := &msbtest.MockMsbClient{
			ListVolumesFn: func(context.Context) ([]msb.VolumeHandle, error) {
				return nil, errors.New("list boom")
			},
		}
		msbtest.WithMsbMock(t, client)
		ui := &termiotest.Mock{}
		_, err := PruneVolumes(context.Background(), PruneState{}, false, ui)
		if err == nil || !strings.Contains(err.Error(), "list boom") {
			t.Errorf("expected ListVolumes error, got %v", err)
		}
	})

	t.Run("skips unparseable and non-home volumes", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		client := &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{
				home("agents-sandbox-home-"),
				&msbtest.MockVolumeHandle{Name_: "some-other-volume", CreatedAt_: old},
			},
		}
		msbtest.WithMsbMock(t, client)
		ui := &termiotest.Mock{}
		r, err := PruneVolumes(
			context.Background(),
			PruneState{ToPrune: map[state.Key]msb.SandboxHandle{{Slug: "", Agent: ""}: &msbtest.MockSandboxHandle{}}},
			false,
			ui,
		)
		if err != nil {
			t.Fatalf("PruneVolumes: %v", err)
		}
		if r.VolumesPruned != 0 {
			t.Errorf("VolumesPruned = %d, want 0 (unparseable/non-home volumes)", r.VolumesPruned)
		}
		if len(client.RemovedVolumes) != 0 {
			t.Errorf("RemovedVolumes = %v, want none", client.RemovedVolumes)
		}
	})
}

// TestPruneVolumesNoVMVolumes pins that a home volume ages out independently of
// VM liveness (finding F30): a volume whose slug has no VM is reclaimed once
// older than the prune age, kept while fresh, and kept when its key has a kept
// VM or is retained by the invocation.
func TestPruneVolumesNoVMVolumes(t *testing.T) {
	t.Run("prunes an aged volume whose slug has no VM", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		client := &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{staleHomeHandle("agents-sandbox-home-orphan-1mjusbm3wikhb0-20260806T143022")},
		}
		msbtest.WithMsbMock(t, client)
		ui := &termiotest.Mock{}
		r, err := PruneVolumes(context.Background(), PruneState{Age: 7 * 24 * time.Hour}, false, ui)
		if err != nil {
			t.Fatalf("PruneVolumes: %v", err)
		}
		if r.VolumesPruned != 1 {
			t.Errorf("VolumesPruned = %d, want 1 (aged volume whose slug has no VM)", r.VolumesPruned)
		}
		if len(client.RemovedVolumes) != 1 {
			t.Errorf("RemovedVolumes = %v, want the orphaned volume", client.RemovedVolumes)
		}
	})

	t.Run("keeps a fresh volume whose slug has no VM", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		client := &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{
				&msbtest.MockVolumeHandle{
					Name_:      "agents-sandbox-home-orphan-1mjusbm3wikhb0-20260806T143022",
					CreatedAt_: time.Now(),
				},
			},
		}
		msbtest.WithMsbMock(t, client)
		ui := &termiotest.Mock{}
		r, err := PruneVolumes(context.Background(), PruneState{Age: 7 * 24 * time.Hour}, false, ui)
		if err != nil {
			t.Fatalf("PruneVolumes: %v", err)
		}
		if r.VolumesPruned != 0 || len(client.RemovedVolumes) != 0 {
			t.Errorf("a fresh volume must be kept: pruned=%d removed=%v", r.VolumesPruned, client.RemovedVolumes)
		}
	})

	t.Run("keeps a volume with an unknown creation time", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		client := &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{
				// A zero CreatedAt means the runtime does not know when the
				// volume was created; it must not be read as infinitely old.
				&msbtest.MockVolumeHandle{Name_: "agents-sandbox-home-orphan-1mjusbm3wikhb0-20260806T143022"},
			},
		}
		msbtest.WithMsbMock(t, client)
		ui := &termiotest.Mock{}
		r, err := PruneVolumes(context.Background(), PruneState{Age: 7 * 24 * time.Hour}, false, ui)
		if err != nil {
			t.Fatalf("PruneVolumes: %v", err)
		}
		if r.VolumesPruned != 0 || len(client.RemovedVolumes) != 0 {
			t.Errorf(
				"an unknown creation time must keep the volume: pruned=%d removed=%v",
				r.VolumesPruned,
				client.RemovedVolumes,
			)
		}
	})

	t.Run("keeps a kept VM's volume", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		client := &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{staleHomeHandle("agents-sandbox-home-live-1mjusbm3wikhb0-20260806T143022")},
		}
		msbtest.WithMsbMock(t, client)
		ui := &termiotest.Mock{}
		r, err := PruneVolumes(context.Background(), PruneState{
			Age: 7 * 24 * time.Hour,
			ToKeep: map[state.Key]msb.SandboxHandle{
				{Slug: "live-1mjusbm3wikhb0", Agent: ""}: &msbtest.MockSandboxHandle{},
			},
		}, false, ui)
		if err != nil {
			t.Fatalf("PruneVolumes: %v", err)
		}
		if r.VolumesPruned != 0 || len(client.RemovedVolumes) != 0 {
			t.Errorf("a kept VM's volume must survive: pruned=%d removed=%v", r.VolumesPruned, client.RemovedVolumes)
		}
	})

	t.Run("keeps a retained key's volume", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		client := &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{
				staleHomeHandle("agents-sandbox-home-about-to-run-1mjusbm3wikhb0-20260806T143022"),
			},
		}
		msbtest.WithMsbMock(t, client)
		ui := &termiotest.Mock{}
		r, err := PruneVolumes(context.Background(), PruneState{
			Age: 7 * 24 * time.Hour,
			RetainKeys: map[state.Key]struct{}{
				{Slug: "about-to-run-1mjusbm3wikhb0", Agent: ""}: {},
			},
		}, false, ui)
		if err != nil {
			t.Fatalf("PruneVolumes: %v", err)
		}
		if r.VolumesPruned != 0 || len(client.RemovedVolumes) != 0 {
			t.Errorf(
				"a retained key's volume must survive: pruned=%d removed=%v",
				r.VolumesPruned,
				client.RemovedVolumes,
			)
		}
	})
}

func TestPruneVolumesSkipsReferencedVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	old := time.Now().Add(-15 * 24 * time.Hour)
	const (
		slug   = "stale-1mjusbm3wikhb0"
		volume = "agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143022"
	)
	key := state.Key{Slug: slug, Agent: ""}
	if err := seedHomeState(key, state.HomeState{HomeVolume: volume}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: volume, CreatedAt_: old}},
	}
	msbtest.WithMsbMock(t, client)
	ui := &termiotest.Mock{}
	r, err := PruneVolumes(context.Background(), PruneState{
		ToPrune: map[state.Key]msb.SandboxHandle{key: &msbtest.MockSandboxHandle{}},
	}, false, ui)
	if err != nil {
		t.Fatalf("PruneVolumes: %v", err)
	}
	if r.VolumesPruned != 0 {
		t.Errorf("VolumesPruned = %d, want 0 (referenced volume kept)", r.VolumesPruned)
	}
	if len(r.Details) != 0 {
		t.Errorf("Details = %v, want none", r.Details)
	}
	if len(client.RemovedVolumes) != 0 {
		t.Errorf("RemovedVolumes = %v, want none", client.RemovedVolumes)
	}
	want := "keeping home volume " + volume + ": still owned by " + slug
	if len(ui.WarnCalls) != 1 || ui.WarnCalls[0] != want {
		t.Errorf("WarnCalls = %v, want [%q]", ui.WarnCalls, want)
	}
	if _, err := state.ReadState(key); err != nil {
		t.Errorf("state file for %s should survive, got err=%v", slug, err)
	}
}

func TestPruneVolumesStillRemovesUnreferencedVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	old := time.Now().Add(-15 * 24 * time.Hour)
	const (
		referencedSlug   = "stale-1mjusbm3wikhb0"
		referencedVolume = "agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143022"
		goneSlug         = "gone-1mjusbm3wikhb0"
		goneVolume       = "agents-sandbox-home-gone-1mjusbm3wikhb0-20260806T143022"
	)
	referencedKey := state.Key{Slug: referencedSlug, Agent: ""}
	if err := seedHomeState(referencedKey, state.HomeState{HomeVolume: referencedVolume}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{Name_: referencedVolume, CreatedAt_: old},
			&msbtest.MockVolumeHandle{Name_: goneVolume, CreatedAt_: old},
		},
	}
	resolutions := msbtest.WithCountingMsbMock(t, client)
	ui := &termiotest.Mock{}
	r, err := PruneVolumes(context.Background(), PruneState{
		ToPrune: map[state.Key]msb.SandboxHandle{
			referencedKey:               &msbtest.MockSandboxHandle{},
			{Slug: goneSlug, Agent: ""}: &msbtest.MockSandboxHandle{},
		},
	}, false, ui)
	if err != nil {
		t.Fatalf("PruneVolumes: %v", err)
	}
	if *resolutions != 1 {
		t.Errorf("msb.Get resolved %d times, want once per PruneVolumes", *resolutions)
	}
	if r.VolumesPruned != 1 {
		t.Errorf("VolumesPruned = %d, want 1 (only the unreferenced volume)", r.VolumesPruned)
	}
	if len(client.RemovedVolumes) != 1 || client.RemovedVolumes[0] != goneVolume {
		t.Errorf("RemovedVolumes = %v, want [%s]", client.RemovedVolumes, goneVolume)
	}
	if len(r.Details) != 1 || r.Details[0].Name != goneVolume {
		t.Errorf("Details = %v, want only %s", r.Details, goneVolume)
	}
	if _, err := state.ReadState(referencedKey); err != nil {
		t.Errorf("state file for %s should survive the prune, got err=%v", referencedSlug, err)
	}
}

// TestPruneVolumesKeepsLiveProjectVolumeWithLeftoverTask is the volume form of
// the Greptile P1: a leftover stopped task for a live project must not make the
// project's unrecorded (e.g. pre-reset) home volume prunable.
func TestPruneVolumesKeepsLiveProjectVolumeWithLeftoverTask(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "proj-1mjusbm3wikhb0"
	live := &msbtest.MockSandboxHandle{
		Name_:      slug + "-opencode",
		Status_:    msb.SandboxStatusRunning,
		UpdatedAt_: time.Now(),
	}
	task := &msbtest.MockSandboxHandle{
		Name_:      slug + "-opencode-1729000000000000000",
		Status_:    msb.SandboxStatusStopped,
		UpdatedAt_: time.Now(),
	}
	client := &msbtest.MockMsbClient{
		Sandboxes: []msb.SandboxHandle{live, task},
		Volumes:   []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: slug + "-opencode-20260806T143022"}},
	}
	msbtest.WithMsbMock(t, client)

	pruneState, err := buildPruneState(context.Background(), 7*24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	r, err := PruneVolumes(context.Background(), pruneState, false, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneVolumes: %v", err)
	}
	if r.VolumesPruned != 0 || len(client.RemovedVolumes) != 0 {
		t.Errorf(
			"a leftover task pruned the live project's volume: pruned=%d removed=%v",
			r.VolumesPruned,
			client.RemovedVolumes,
		)
	}
}

// TestPruneVolumesKeepsVolumeReferencedFromEitherSlug covers the migration
// window: while an adoption is pending the legacy repo-slug and the checkout-slug
// state directories both exist, and a home volume referenced from either must be
// kept. state.HomeVolumeReferences is slug-agnostic, so the guard must not
// assume the volume's own slug is the only one that can reference it.
func TestPruneVolumesKeepsVolumeReferencedFromEitherSlug(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		legacySlug   = "legacyrepo-1mjusbm3wikhb0"
		checkoutSlug = "checkoutrepo-2abcd"
		volume       = "agents-sandbox-home-legacyrepo-1mjusbm3wikhb0-20260806T143022"
	)
	for _, slug := range []string{legacySlug, checkoutSlug} {
		if err := seedHomeState(state.Key{Slug: slug, Agent: ""}, state.HomeState{HomeVolume: volume}); err != nil {
			t.Fatalf("seedHomeState(%s): %v", slug, err)
		}
	}
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{Name_: volume, CreatedAt_: time.Now().Add(-15 * 24 * time.Hour)},
		},
	}
	msbtest.WithMsbMock(t, client)
	ui := &termiotest.Mock{}
	r, err := PruneVolumes(context.Background(), PruneState{
		ToPrune: map[state.Key]msb.SandboxHandle{
			{Slug: legacySlug, Agent: ""}: &msbtest.MockSandboxHandle{},
		},
	}, false, ui)
	if err != nil {
		t.Fatalf("PruneVolumes: %v", err)
	}
	if r.VolumesPruned != 0 || len(client.RemovedVolumes) != 0 {
		t.Errorf("pruned %d volume(s), removed %v; want the volume kept", r.VolumesPruned, client.RemovedVolumes)
	}
	want := "keeping home volume " + volume + ": still owned by " + checkoutSlug + ", " + legacySlug
	if len(ui.WarnCalls) != 1 || ui.WarnCalls[0] != want {
		t.Errorf("WarnCalls = %v, want [%q]", ui.WarnCalls, want)
	}
	for _, slug := range []string{legacySlug, checkoutSlug} {
		if _, err := state.ReadState(state.Key{Slug: slug, Agent: ""}); err != nil {
			t.Errorf("state file for %s should survive, got err=%v", slug, err)
		}
	}
}

// TestPruneVolumesKeepsClaimOnlyVolume is the volume form of the Greptile P1:
// a home volume owned only by a root-state adoption claim (a lost-state adoption
// whose project state no longer exists) must not be pruned, even though no
// project state references it and its slug has no VM. Its owner is the checkout
// that adopted it, so it survives the claim.
func TestPruneVolumesKeepsClaimOnlyVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		legacySlug   = "claimonly-1mjusbm3wikhb0"
		checkoutSlug = "claimonlycheckout-2nkvtdn4xjlic1"
	)
	volume := naming.HomeVolumeName(legacySlug, "opencode", "20260101T000000")
	seedAdoptionClaim(t, legacySlug, "opencode", checkoutSlug, volume)
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{Name_: volume, CreatedAt_: time.Now().Add(-15 * 24 * time.Hour)},
		},
	}
	msbtest.WithMsbMock(t, client)
	ui := &termiotest.Mock{}
	r, err := PruneVolumes(context.Background(), PruneState{Age: 7 * 24 * time.Hour}, false, ui)
	if err != nil {
		t.Fatalf("PruneVolumes: %v", err)
	}
	if r.VolumesPruned != 0 || len(client.RemovedVolumes) != 0 {
		t.Errorf(
			"an adoption-claimed volume must survive: pruned=%d removed=%v",
			r.VolumesPruned,
			client.RemovedVolumes,
		)
	}
	want := "keeping home volume " + volume + ": still owned by " + checkoutSlug + "/opencode"
	if len(ui.WarnCalls) != 1 || ui.WarnCalls[0] != want {
		t.Errorf("WarnCalls = %v, want [%q]", ui.WarnCalls, want)
	}
}

// TestPruneVolumesPrunesVolumeNoClaimNames pins that an adoption claim protects
// only the volume it names: an unclaimed, unreferenced sibling volume is still
// reclaimed once older than the age.
func TestPruneVolumesPrunesVolumeNoClaimNames(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		legacySlug   = "claimonly-1mjusbm3wikhb0"
		checkoutSlug = "claimonlycheckout-2nkvtdn4xjlic1"
		otherSlug    = "otherproj-1mjusbm3wikhb0"
	)
	claimed := naming.HomeVolumeName(legacySlug, "opencode", "20260101T000000")
	other := naming.HomeVolumeName(otherSlug, "opencode", "20260101T000000")
	seedAdoptionClaim(t, legacySlug, "opencode", checkoutSlug, claimed)
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{Name_: other, CreatedAt_: time.Now().Add(-15 * 24 * time.Hour)},
		},
	}
	msbtest.WithMsbMock(t, client)
	ui := &termiotest.Mock{}
	r, err := PruneVolumes(context.Background(), PruneState{Age: 7 * 24 * time.Hour}, false, ui)
	if err != nil {
		t.Fatalf("PruneVolumes: %v", err)
	}
	if r.VolumesPruned != 1 || len(client.RemovedVolumes) != 1 || client.RemovedVolumes[0] != other {
		t.Errorf(
			"want only the unclaimed volume removed: pruned=%d removed=%v",
			r.VolumesPruned,
			client.RemovedVolumes,
		)
	}
}

func TestPruneVolumesFailsClosedOnUnreadableState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		slug   = "stale-1mjusbm3wikhb0"
		volume = "agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143022"
	)
	dir := state.KeyDir(state.Key{Slug: slug, Agent: ""})
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.yaml"), []byte("home_volume: ["), 0o600); err != nil {
		t.Fatalf("write corrupt state: %v", err)
	}
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{Name_: volume, CreatedAt_: time.Now().Add(-15 * 24 * time.Hour)},
		},
	}
	msbtest.WithMsbMock(t, client)
	_, err := PruneVolumes(context.Background(), PruneState{
		ToPrune: map[state.Key]msb.SandboxHandle{{Slug: slug, Agent: ""}: &msbtest.MockSandboxHandle{}},
	}, false, &termiotest.Mock{})
	if err == nil || !strings.Contains(err.Error(), "scan project state references") {
		t.Fatalf("PruneVolumes() error = %v, want a fail-closed reference scan error", err)
	}
	if len(client.RemovedVolumes) != 0 {
		t.Errorf("RemovedVolumes = %v, want none removed on a reference scan error", client.RemovedVolumes)
	}
}

// staleHomeHandle returns a home volume handle old enough for prune to treat as
// stale. Tests only.
func staleHomeHandle(name string) msb.VolumeHandle {
	return &msbtest.MockVolumeHandle{Name_: name, CreatedAt_: time.Now().Add(-15 * 24 * time.Hour)}
}

// TestPruneVolumesFailsClosedOnUnreadableRootState pins the fail-closed root
// read: the launcher-global state can hold an adoption claim that owns a volume,
// so prune must not reclaim anything it cannot prove is unowned.
func TestPruneVolumesFailsClosedOnUnreadableRootState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	root := configpaths.Get().UserStateDir()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("mkdir state root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "state.yaml"), []byte("schema: [not-valid"), 0o600); err != nil {
		t.Fatalf("write corrupt root state: %v", err)
	}
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{
				Name_:      "agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143022",
				CreatedAt_: time.Now().Add(-15 * 24 * time.Hour),
			},
		},
	}
	msbtest.WithMsbMock(t, client)
	_, err := PruneVolumes(context.Background(), PruneState{Age: 7 * 24 * time.Hour}, false, &termiotest.Mock{})
	if err == nil {
		t.Fatal("PruneVolumes() error = nil, want a fail-closed root-state read error")
	}
	if len(client.RemovedVolumes) != 0 {
		t.Errorf("RemovedVolumes = %v, want none removed on a root-state read error", client.RemovedVolumes)
	}
}

// TestPruneVolumesKeepsStateWhoseRetainedReplacementAppearedAfterTheListSnapshot
// pins the #1043 data-loss race: the runtime volume list is a snapshot taken
// before a concurrent edit creates and records a retained replacement, so
// absence from the list proves nothing. The state is its only retention record
// and must survive because the replacement exists at the runtime when the state
// is decided.
func TestPruneVolumesKeepsStateWhoseRetainedReplacementAppearedAfterTheListSnapshot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		slug        = "late-retained-1mjusbm3wikhb0"
		staleVolume = "agents-sandbox-home-late-retained-1mjusbm3wikhb0-opencode-20260806T143022"
		newRetained = "agents-sandbox-home-late-retained-1mjusbm3wikhb0-opencode-20260806T143099"
	)
	key := state.Key{Slug: slug, Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{staleHomeHandle(staleVolume)},
	}
	client.RemoveVolumeFn = func(_ context.Context, name string) error {
		if name != staleVolume {
			return nil
		}
		client.Volumes = append(client.Volumes, staleHomeHandle(newRetained))
		return seedHomeState(key, state.HomeState{RetainedHomeVolumes: []string{newRetained}})
	}
	msbtest.WithMsbMock(t, client)
	ui := &termiotest.Mock{}
	r, err := PruneVolumes(context.Background(), PruneState{
		ToPrune: map[state.Key]msb.SandboxHandle{key: &msbtest.MockSandboxHandle{}},
	}, false, ui)
	if err != nil {
		t.Fatalf("PruneVolumes: %v", err)
	}
	if r.VolumesPruned != 1 || len(client.RemovedVolumes) != 1 || client.RemovedVolumes[0] != staleVolume {
		t.Fatalf("expected only the stale volume removed: report=%+v removed=%v", r, client.RemovedVolumes)
	}
	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("state whose retained replacement appeared after the snapshot must survive, got err=%v", err)
	}
	if diff := cmp.Diff([]string{newRetained}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
}

// TestPruneVolumesKeepsStateWhenRetainedLookupFails pins the fail-closed
// lookup: a transient error other than not-found must keep the state that
// records the retained replacement rather than treating the volume as gone.
func TestPruneVolumesKeepsStateWhenRetainedLookupFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		slug        = "lookup-fail-1mjusbm3wikhb0"
		staleVolume = "agents-sandbox-home-lookup-fail-1mjusbm3wikhb0-opencode-20260806T143022"
		retained    = "agents-sandbox-home-lookup-fail-1mjusbm3wikhb0-opencode-20260806T143099"
	)
	key := state.Key{Slug: slug, Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{
		RetainedHomeVolumes: []string{retained},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	client := &msbtest.MockMsbClient{
		Volumes:      []msb.VolumeHandle{staleHomeHandle(staleVolume)},
		GetVolumeErr: errors.New("daemon unavailable"),
	}
	msbtest.WithMsbMock(t, client)
	ui := &termiotest.Mock{}
	if _, err := PruneVolumes(context.Background(), PruneState{
		ToPrune: map[state.Key]msb.SandboxHandle{key: &msbtest.MockSandboxHandle{}},
	}, false, ui); err != nil {
		t.Fatalf("PruneVolumes: %v", err)
	}
	if _, err := state.ReadState(key); err != nil {
		t.Errorf("state must survive the failed retained-volume lookup, got err=%v", err)
	}
	if !warnContains(ui.WarnCalls, "failed to check the retained replacement volume") {
		t.Errorf("WarnCalls = %v, want the fail-closed lookup warning", ui.WarnCalls)
	}
}

func TestPruneVolumesKeepsStateWhenReferencedVolumeSiblingRemoved(t *testing.T) {
	// The guard holds back the referenced volume, so removed[key] == 1 while
	// exists[key] == 2, and the state names the surviving referenced volume.
	// removeStateForGoneKeys must not delete the state and orphan the referenced
	// volume for the next prune to reclaim: the count guard skips the key, and
	// the state-content guard would keep it anyway.
	configpathstest.WithMockConfigPaths(t)
	const (
		slug       = "stale-1mjusbm3wikhb0"
		referenced = "agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143022"
		sibling    = "agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143023"
	)
	if err := seedHomeState(
		state.Key{Slug: slug, Agent: ""},
		state.HomeState{HomeVolume: referenced},
	); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{staleHomeHandle(referenced), staleHomeHandle(sibling)},
	}
	msbtest.WithMsbMock(t, client)
	ui := &termiotest.Mock{}
	r, err := PruneVolumes(context.Background(), PruneState{
		ToPrune: map[state.Key]msb.SandboxHandle{{Slug: slug, Agent: ""}: &msbtest.MockSandboxHandle{}},
	}, false, ui)
	if err != nil {
		t.Fatalf("PruneVolumes: %v", err)
	}
	if r.VolumesPruned != 1 || len(r.Details) != 1 || r.Details[0].Name != sibling {
		t.Errorf("report = %+v, want only %s pruned", r, sibling)
	}
	if len(client.RemovedVolumes) != 1 || client.RemovedVolumes[0] != sibling {
		t.Errorf("RemovedVolumes = %v, want [%s]", client.RemovedVolumes, sibling)
	}
	if _, err := state.ReadState(state.Key{Slug: slug, Agent: ""}); err != nil {
		t.Errorf(
			"state file for %s should survive while referenced volume %s remains, got err=%v",
			slug,
			referenced,
			err,
		)
	}
}

// TestPruneVolumesKeepsRetainedVolumes pins the #1043 ownership guard: a
// replacement a failed edit retained in state is kept (and warned as a
// retained replacement) while the same age would reclaim an unreferenced home
// volume, and its state file survives with it.
func TestPruneVolumesKeepsRetainedVolumes(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		slug       = "proj-aBc1234D"
		retained   = "agents-sandbox-home-proj-aBc1234D-opencode-20260806T143022"
		goneHome   = "agents-sandbox-home-proj-aBc1234D-opencode-20260801T090000"
		otherAgent = "pi"
	)
	if err := seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: goneHome, RetainedHomeVolumes: []string{retained}},
	); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	// Record the same keep under the other agent key: one obsolete counterpart
	// must not block or change the retained volume's own verdict.
	if err := seedHomeState(
		state.Key{Slug: slug, Agent: otherAgent},
		state.HomeState{RetainedHomeVolumes: []string{retained}},
	); err != nil {
		t.Fatalf("seed second key state: %v", err)
	}
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{staleHomeHandle(retained)},
	}
	msbtest.WithMsbMock(t, client)
	ui := &termiotest.Mock{}

	r, err := PruneVolumes(context.Background(), PruneState{
		Age: 7 * 24 * time.Hour,
	}, false, ui)
	if err != nil {
		t.Fatalf("PruneVolumes: %v", err)
	}
	if r.VolumesPruned != 0 {
		t.Errorf("VolumesPruned = %d, want 0 (the retained replacement is kept)", r.VolumesPruned)
	}
	if len(client.RemovedVolumes) != 0 {
		t.Errorf("RemovedVolumes = %v, want none", client.RemovedVolumes)
	}
	wants := []string{
		fmt.Sprintf(
			"keeping home volume %s: still owned by %s/opencode (retained replacement), %s/pi (retained replacement)",
			retained,
			slug,
			slug,
		),
	}
	for _, want := range wants {
		if !warnContains(ui.WarnCalls, want) {
			t.Errorf("WarnCalls = %v, want %q", ui.WarnCalls, want)
		}
	}
	if _, err := state.ReadState(state.Key{Slug: slug, Agent: "opencode"}); err != nil {
		t.Errorf("the state of the kept volume's key must survive, got err=%v", err)
	}
}

func TestPruneVolumesDryRunWarnsOnReferencedVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		slug       = "stale-1mjusbm3wikhb0"
		referenced = "agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143022"
		sibling    = "agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143023"
	)
	if err := seedHomeState(
		state.Key{Slug: slug, Agent: ""},
		state.HomeState{HomeVolume: referenced},
	); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{staleHomeHandle(referenced), staleHomeHandle(sibling)},
	}
	msbtest.WithMsbMock(t, client)
	ui := &termiotest.Mock{}
	r, err := PruneVolumes(context.Background(), PruneState{
		ToPrune: map[state.Key]msb.SandboxHandle{{Slug: slug, Agent: ""}: &msbtest.MockSandboxHandle{}},
	}, true, ui)
	if err != nil {
		t.Fatalf("PruneVolumes: %v", err)
	}
	if r.VolumesPruned != 1 || len(r.Details) != 1 || r.Details[0].Name != sibling {
		t.Errorf("report = %+v, want only %s counted as would-prune", r, sibling)
	}
	if len(client.RemovedVolumes) != 0 {
		t.Errorf("dry run removed volumes: %v", client.RemovedVolumes)
	}
	want := "keeping home volume " + referenced + ": still owned by " + slug
	if len(ui.WarnCalls) != 1 || ui.WarnCalls[0] != want {
		t.Errorf("WarnCalls = %v, want [%q]", ui.WarnCalls, want)
	}
}

// TestCompareStateKey pins the ordering contract: slug first, then agent. Every
// branch must return a sign, since the stable iteration of removeStateForGoneKeys
// depends on it.
func TestCompareStateKey(t *testing.T) {
	a := state.Key{Slug: "a-1mjusbm3wikhb0", Agent: "opencode"}
	b := state.Key{Slug: "b-1mjusbm3wikhb0", Agent: "opencode"}
	c := state.Key{Slug: "a-1mjusbm3wikhb0", Agent: "pi"}

	if got := compareStateKey(a, b); got >= 0 {
		t.Errorf("compareStateKey(a, b) = %d, want < 0 (slug order)", got)
	}
	if got := compareStateKey(b, a); got <= 0 {
		t.Errorf("compareStateKey(b, a) = %d, want > 0 (slug order)", got)
	}
	if got := compareStateKey(a, c); got >= 0 {
		t.Errorf("compareStateKey(a, c) = %d, want < 0 (agent order, same slug)", got)
	}
	if got := compareStateKey(c, a); got <= 0 {
		t.Errorf("compareStateKey(c, a) = %d, want > 0 (agent order, same slug)", got)
	}
	if got := compareStateKey(a, a); got != 0 {
		t.Errorf("compareStateKey(a, a) = %d, want 0", got)
	}
}

func TestRenderVolumeReport(t *testing.T) {
	ui := &termiotest.Mock{}
	RenderVolumeReport(ui, VolumeReport{
		VolumesPruned: 1,
		Details: []StaleEntry{
			{
				Type: StaleTypeVolume,
				Name: "agents-sandbox-home-proj-1mjusbm3wikhb0-20260806T143022",
				Slug: "proj-1mjusbm3wikhb0",
			},
		},
	}, false)
	if len(ui.OutCalls) != 1 || ui.OutCalls[0] != "Pruned 1 home volume(s)" {
		t.Errorf("OutCalls = %v, want the summary", ui.OutCalls)
	}
	if len(ui.VerboseCalls) != 1 || !strings.Contains(ui.VerboseCalls[0], "proj-1mjusbm3wikhb0") {
		t.Errorf("VerboseCalls = %v, want the detail line", ui.VerboseCalls)
	}

	empty := &termiotest.Mock{}
	RenderVolumeReport(empty, VolumeReport{}, true)
	if len(empty.OutCalls) != 1 || empty.OutCalls[0] != "dry-run: Would prune 0 home volume(s)" {
		t.Errorf("OutCalls = %v, want the dry-run summary", empty.OutCalls)
	}
	if len(empty.VerboseCalls) != 0 {
		t.Errorf("VerboseCalls = %v, want none without details", empty.VerboseCalls)
	}
}

// TestRemoveStateForGoneKeysProcessesKeysAfterASkippedOne pins that a key held
// back by the exists guard does not stop later keys from being processed: the
// iteration visits keys in a stable order, so "gone" is removed though "kept"
// is skipped.
// TestPruneVolumesKeepsStateCommittedAfterTheSnapshot reproduces #335
// deterministically: prune snapshots the volumes and references, sweeps, and
// only afterwards removes state. A concurrent run that commits a freshly created
// home volume to the state in that window must not have its state removed. The
// volume listing never contains the new volume, so the old removed >= exists
// decision deleted the state that named it and orphaned the volume.
func TestPruneVolumesKeepsStateCommittedAfterTheSnapshot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		slug          = "stale-1mjusbm3wikhb0"
		staleVolume   = "agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143022"
		concurrentVol = "agents-sandbox-home-stale-1mjusbm3wikhb0-20260806T143099"
	)
	key := state.Key{Slug: slug, Agent: ""}
	// The snapshot sees a key whose state records no volume and one reclaimable
	// volume, exactly the shape the race begins from.
	if err := seedHomeState(key, state.HomeState{}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{staleHomeHandle(staleVolume)},
		RemoveVolumeFn: func(_ context.Context, name string) error {
			if name != staleVolume {
				return nil
			}
			// A concurrent run commits a fresh home volume to state after prune's
			// snapshots but before its state removal.
			return seedHomeState(key, state.HomeState{HomeVolume: concurrentVol})
		},
	}
	msbtest.WithMsbMock(t, client)
	ui := &termiotest.Mock{}
	r, err := PruneVolumes(context.Background(), PruneState{
		ToPrune: map[state.Key]msb.SandboxHandle{key: &msbtest.MockSandboxHandle{}},
	}, false, ui)
	if err != nil {
		t.Fatalf("PruneVolumes: %v", err)
	}
	if r.VolumesPruned != 1 || len(client.RemovedVolumes) != 1 || client.RemovedVolumes[0] != staleVolume {
		t.Fatalf("expected only the stale volume removed: report=%+v removed=%v", r, client.RemovedVolumes)
	}
	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("state committed after the snapshot must survive, got err=%v", err)
	}
	if st.HomeVolume != concurrentVol {
		t.Errorf("state HomeVolume = %q, want %q", st.HomeVolume, concurrentVol)
	}
}

func TestRemoveStateForGoneKeysProcessesKeysAfterASkippedOne(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	kept := state.Key{Slug: "aaaa-kept"}
	gone := state.Key{Slug: "bbbb-gone"}
	for _, k := range []state.Key{kept, gone} {
		if err := seedHomeState(k, state.HomeState{}); err != nil {
			t.Fatalf("seedHomeState(%v): %v", k, err)
		}
	}
	ui := &termiotest.Mock{}
	removeStateForGoneKeys(
		context.Background(),
		ui,
		map[state.Key]int{kept: 1, gone: 1},
		map[state.Key]int{kept: 2, gone: 0},
	)
	if _, err := state.ReadState(kept); err != nil {
		t.Errorf("kept key state must survive, got %v", err)
	}
	if _, err := state.ReadState(gone); !errors.Is(err, state.ErrStateNotFound) {
		t.Errorf("gone key state must be removed, got %v", err)
	}
}

func TestRemoveStateForGoneKeysWarnsOnRemoveError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "prunewarn-a"}
	// A non-empty directory named state.yaml makes the state unreadable, so
	// RemoveHomeStateIf returns an error and prune warns rather than discarding
	// a document it cannot parse.
	stateYAML := filepath.Join(state.KeyDir(k), "state.yaml")
	if err := os.MkdirAll(stateYAML, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateYAML, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ui := &termiotest.Mock{}
	removeStateForGoneKeys(context.Background(), ui, map[state.Key]int{k: 1}, nil)
	if len(ui.WarnCalls) == 0 {
		t.Error("expected a warning when state removal fails")
	}
}

// TestRemoveStateForGoneKeysProcessesKeysAfterAFailedOne pins that a failed
// state removal skips only its own key: the failing key sorts first, and the
// later key is still processed, so one unreadable state never decides whether
// another is reclaimed.
func TestRemoveStateForGoneKeysProcessesKeysAfterAFailedOne(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	failing := state.Key{Slug: "aaaa-failing"}
	succeeding := state.Key{Slug: "bbbb-succeeding"}
	// A non-empty directory named state.yaml makes the state unreadable, so
	// RemoveHomeStateIf fails for the failing key.
	stateYAML := filepath.Join(state.KeyDir(failing), "state.yaml")
	if err := os.MkdirAll(stateYAML, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateYAML, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := seedHomeState(succeeding, state.HomeState{}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	ui := &termiotest.Mock{}
	removeStateForGoneKeys(
		context.Background(),
		ui,
		map[state.Key]int{failing: 1, succeeding: 1},
		map[state.Key]int{failing: 0, succeeding: 0},
	)
	if !warnContains(ui.WarnCalls, "failed to remove state file for key") {
		t.Errorf("WarnCalls = %v, want the removal failure warning", ui.WarnCalls)
	}
	if _, err := state.ReadState(succeeding); !errors.Is(err, state.ErrStateNotFound) {
		t.Errorf("the later key must still be processed after the failed one, got %v", err)
	}
}

func TestCountVolumesByKeySkipsForeign(t *testing.T) {
	handles := []msb.VolumeHandle{
		&msbtest.MockVolumeHandle{Name_: "foreign-volume"},
		&msbtest.MockVolumeHandle{Name_: "agents-sandbox-home-proj-1mjusbm3wikhb0-20260812T123456"},
	}
	exists := countVolumesByKey(handles)
	if len(exists) != 1 {
		t.Fatalf("exists = %v, want only the parsed home volume key", exists)
	}
	if got := exists[state.Key{Slug: "proj-1mjusbm3wikhb0"}]; got != 1 {
		t.Errorf("exists[proj] = %d, want 1", got)
	}
}

// TestPruneHomeVolumesSkipsAndContinues pins that a foreign volume, a volume
// whose key is not being pruned, a still-referenced volume, and a failed
// removal each skip only themselves: a later prunable volume is still removed.
func TestPruneHomeVolumesSkipsAndContinues(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	old := time.Now().Add(-15 * 24 * time.Hour)
	vol := func(name string) msb.VolumeHandle {
		return &msbtest.MockVolumeHandle{Name_: name, CreatedAt_: old}
	}
	const (
		foreign = "foreign-volume"
		kept    = "agents-sandbox-home-kept-1mjusbm3wikhb0-20260812T123456"
		ref     = "agents-sandbox-home-ref-1mjusbm3wikhb0-20260812T123456"
		fail    = "agents-sandbox-home-fail-1mjusbm3wikhb0-20260812T123456"
		ok      = "agents-sandbox-home-ok-1mjusbm3wikhb0-20260812T123456"
	)
	handles := []msb.VolumeHandle{vol(foreign), vol(kept), vol(ref), vol(fail), vol(ok)}

	client := &msbtest.MockMsbClient{RemoveVolumeFn: func(_ context.Context, name string) error {
		if name == fail {
			return errors.New("boom")
		}
		return nil
	}}

	pruneState := PruneState{
		ToPrune: map[state.Key]msb.SandboxHandle{
			{Slug: "ref-1mjusbm3wikhb0"}:  &msbtest.MockSandboxHandle{},
			{Slug: "fail-1mjusbm3wikhb0"}: &msbtest.MockSandboxHandle{},
			{Slug: "ok-1mjusbm3wikhb0"}:   &msbtest.MockSandboxHandle{},
		},
		ToKeep: map[state.Key]msb.SandboxHandle{
			{Slug: "kept-1mjusbm3wikhb0"}: &msbtest.MockSandboxHandle{},
		},
	}
	references := map[string][]state.Key{ref: {{Slug: "still-active"}}}
	ui := &termiotest.Mock{}
	report := &VolumeReport{}

	removed := pruneHomeVolumes(
		context.Background(), client, handles, pruneState,
		volume.NewVolumeOwnership(references, nil, nil), false, ui, report)

	if report.VolumesPruned != 1 {
		t.Errorf(
			"VolumesPruned = %d, want 1 (only the unreferenced, successfully removed volume)",
			report.VolumesPruned,
		)
	}
	if _, found := removed[state.Key{Slug: "ok-1mjusbm3wikhb0"}]; !found {
		t.Errorf("removed = %v, want the ok key", removed)
	}
	// The failing removal is attempted first, the ok volume second: both must be
	// attempted, so a break-on-error mutant would drop the ok call.
	if len(client.RemovedVolumes) != 2 || client.RemovedVolumes[1] != ok {
		t.Errorf("RemovedVolumes = %v, want the failing then the ok removal attempt", client.RemovedVolumes)
	}
	if !warnContains(ui.WarnCalls, "failed to remove home volume") {
		t.Errorf("WarnCalls = %v, want the removal failure warning", ui.WarnCalls)
	}
	if len(report.Details) != 1 || report.Details[0].Name != ok || report.Details[0].Slug != "ok-1mjusbm3wikhb0" {
		t.Errorf("Details = %v, want the ok volume entry", report.Details)
	}
}

// TestPruneHomeVolumesSkipsForeignEvenWithEmptyKey pins that a foreign volume is
// skipped before its (empty) key is looked up: an empty key in ToPrune must not
// turn it into a prune candidate.
func TestPruneHomeVolumesSkipsForeignEvenWithEmptyKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	client := &msbtest.MockMsbClient{}
	handles := []msb.VolumeHandle{
		&msbtest.MockVolumeHandle{Name_: "foreign-volume", CreatedAt_: time.Now()},
	}
	pruneState := PruneState{ToPrune: map[state.Key]msb.SandboxHandle{
		{}: &msbtest.MockSandboxHandle{},
	}}
	report := &VolumeReport{}

	pruneHomeVolumes(context.Background(), client, handles, pruneState, nil, false, &termiotest.Mock{}, report)

	if report.VolumesPruned != 0 || len(client.RemovedVolumes) != 0 {
		t.Errorf("a foreign volume must be skipped: report=%+v removed=%v", report, client.RemovedVolumes)
	}
}

func TestRemoveStateForGoneKeysRemovesEveryKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	keys := []state.Key{
		{Slug: "a-1mjusbm3wikhb0"},
		{Slug: "b-1mjusbm3wikhb0"},
		{Slug: "c-1mjusbm3wikhb0"},
	}
	// A state that records no home volume is the one prune removes; the loop
	// must process every such key.
	for _, k := range keys {
		if err := seedHomeState(k, state.HomeState{}); err != nil {
			t.Fatalf("seedHomeState: %v", err)
		}
	}
	removed := map[state.Key]int{}
	for _, k := range keys {
		removed[k] = 1
	}

	removeStateForGoneKeys(context.Background(), &termiotest.Mock{}, removed, map[state.Key]int{})

	for _, k := range keys {
		if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
			t.Errorf("state for %v should be removed, got err=%v", k, err)
		}
	}
}

// TestRemoveStateForGoneKeysKeepsStateNamingAVolume pins the #335 guard at the
// unit level: even when the count guard would remove the state, a state that
// names a home volume is kept, so a concurrently created volume is never
// orphaned.
func TestRemoveStateForGoneKeysKeepsStateNamingAVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	kept := state.Key{Slug: "names-a-volume"}
	if err := seedHomeState(kept, state.HomeState{HomeVolume: "vol-1"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	removeStateForGoneKeys(
		context.Background(),
		&termiotest.Mock{},
		map[state.Key]int{kept: 1},
		map[state.Key]int{kept: 1},
	)

	if _, err := state.ReadState(kept); err != nil {
		t.Errorf("state naming a home volume must survive, got err=%v", err)
	}
}

// TestRemoveStateForGoneKeysKeepsStateNamingARecoveredVolume pins that a pending
// recovered-volume marker (#144) protects the state just as a settled home
// volume does: the state names a volume the project still expects to recover, so
// discarding it would lose the marker.
func TestRemoveStateForGoneKeysKeepsStateNamingARecoveredVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	kept := state.Key{Slug: "pending-recovery"}
	if err := seedHomeState(kept, state.HomeState{RecoveredHomeVolume: "vol-pending"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	removeStateForGoneKeys(
		context.Background(),
		&termiotest.Mock{},
		map[state.Key]int{kept: 1},
		map[state.Key]int{kept: 1},
	)

	if _, err := state.ReadState(kept); err != nil {
		t.Errorf("state naming a pending recovered volume must survive, got err=%v", err)
	}
}

// TestRemoveStateForGoneKeysKeepsStateNamingARetainedVolume pins that a
// retained replacement record (#1043) protects the state exactly like the
// other recorded pointers: discarding it would orphan the failed edit's kept
// replacement, which prune still keeps.
func TestRemoveStateForGoneKeysKeepsStateNamingARetainedVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	kept := state.Key{Slug: "names-a-retained"}
	if err := seedHomeState(kept, state.HomeState{RetainedHomeVolumes: []string{"vol-retained"}}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "vol-retained"}},
	})

	removeStateForGoneKeys(
		context.Background(),
		&termiotest.Mock{},
		map[state.Key]int{kept: 1},
		map[state.Key]int{kept: 1},
	)

	if _, err := state.ReadState(kept); err != nil {
		t.Errorf("state naming a retained replacement must survive, got err=%v", err)
	}
}

// TestPruneVolumesDropsStateWhoseOnlyRetainedVolumeIsGone pins that a stale
// retained record whose volume no longer exists does not keep a state that
// volume prune would otherwise drop.
func TestPruneVolumesDropsStateWhoseOnlyRetainedVolumeIsGone(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		slug         = "gone-1mjusbm3wikhb0"
		volume       = "agents-sandbox-home-gone-1mjusbm3wikhb0-opencode-20260806T143022"
		goneRetained = "agents-sandbox-home-gone-1mjusbm3wikhb0-opencode-20251201T000000"
	)
	key := state.Key{Slug: slug, Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{
		RetainedHomeVolumes: []string{goneRetained},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	client := &msbtest.MockMsbClient{Volumes: []msb.VolumeHandle{staleHomeHandle(volume)}}
	msbtest.WithMsbMock(t, client)
	ui := &termiotest.Mock{}
	r, err := PruneVolumes(context.Background(), PruneState{Age: 7 * 24 * time.Hour}, false, ui)
	if err != nil {
		t.Fatalf("PruneVolumes: %v", err)
	}
	if r.VolumesPruned != 1 || len(client.RemovedVolumes) != 1 || client.RemovedVolumes[0] != volume {
		t.Fatalf("expected the stale volume removed: report=%+v removed=%v", r, client.RemovedVolumes)
	}
	if _, err := state.ReadState(key); !errors.Is(err, state.ErrStateNotFound) {
		t.Errorf("state whose only retained volume is gone should be dropped, err=%v", err)
	}
}

// TestRetainedVolumeGoneHelpersIgnoreEmptyNames pins that an empty retained
// entry is skipped by the gone-name helpers and never keeps a state.
func TestRetainedVolumeGoneHelpersIgnoreEmptyNames(t *testing.T) {
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	runtimeGone, err := goneRetainedNamesInRuntime(context.Background(), []string{"", "gone"})
	if err != nil {
		t.Fatalf("goneRetainedNamesInRuntime: %v", err)
	}
	if len(runtimeGone) != 1 {
		t.Errorf("goneRetainedNamesInRuntime = %v, want only \"gone\"", runtimeGone)
	}
	if !stateHasNoLiveVolume(
		&state.HomeState{RetainedHomeVolumes: []string{"", "gone"}},
		runtimeGone,
	) {
		t.Error("an empty retained entry must not keep the state")
	}
	if stateHasNoLiveVolume(
		&state.HomeState{RetainedHomeVolumes: []string{"", "live"}},
		runtimeGone,
	) {
		t.Error("an empty retained entry must not hide a later live retained volume")
	}
}

func TestGoneRetainedNamesInRuntimeHandlesExistingGoneAndErrors(t *testing.T) {
	t.Run("continues past an existing volume to a gone one", func(t *testing.T) {
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "present"}},
		})
		gone, err := goneRetainedNamesInRuntime(context.Background(), []string{"present", "gone"})
		if err != nil {
			t.Fatalf("goneRetainedNamesInRuntime: %v", err)
		}
		want := map[string]struct{}{"gone": {}}
		if diff := cmp.Diff(want, gone); diff != "" {
			t.Errorf("gone retained names differ (-want +got):\n%s", diff)
		}
	})

	t.Run("continues past an existing volume to a transient error and wraps it", func(t *testing.T) {
		cause := errors.New("daemon unavailable")
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
			GetVolumeFn: func(_ context.Context, name string) (msb.VolumeHandle, error) {
				if name == "present" {
					return &msbtest.MockVolumeHandle{Name_: name}, nil
				}
				var handle msb.VolumeHandle
				return handle, cause
			},
		})
		gone, err := goneRetainedNamesInRuntime(context.Background(), []string{"present", "broken"})
		if !errors.Is(err, cause) {
			t.Fatalf("error = %v, want it to wrap %v", err, cause)
		}
		if gone != nil {
			t.Errorf("gone retained names = %v, want nil on error", gone)
		}
	})
}

// TestStateHasNoLiveVolumeInRuntime pins the runtime decision: a state that
// records a live home volume is kept from the recorded pointer alone, without
// consulting the runtime, so a retained lookup error cannot surface for it; a
// retained lookup that fails for any reason other than not-found fails closed,
// keeping the state and returning the error.
func TestStateHasNoLiveVolumeInRuntime(t *testing.T) {
	cause := errors.New("daemon unavailable")
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{GetVolumeErr: cause})

	t.Run("a recorded volume keeps the state without consulting the runtime", func(t *testing.T) {
		for _, cur := range []state.HomeState{
			{HomeVolume: "vol-settled", RetainedHomeVolumes: []string{"vol-retained"}},
			{RecoveredHomeVolume: "vol-recovered", RetainedHomeVolumes: []string{"vol-retained"}},
		} {
			removable, err := stateHasNoLiveVolumeInRuntime(context.Background(), &cur)
			if err != nil {
				t.Errorf("stateHasNoLiveVolumeInRuntime(%+v) = %v, want no error", cur, err)
			}
			if removable {
				t.Errorf("state %+v records a live volume, want not removable", cur)
			}
		}
	})

	t.Run("a retained lookup error fails closed", func(t *testing.T) {
		removable, err := stateHasNoLiveVolumeInRuntime(context.Background(), &state.HomeState{
			RetainedHomeVolumes: []string{"vol-retained"},
		})
		if !errors.Is(err, cause) {
			t.Errorf("error = %v, want it to wrap %v", err, cause)
		}
		if removable {
			t.Error("a failed retained lookup must not mark the state removable")
		}
	})
}

// TestStateHasNoLiveVolumeKeepsRecordedVolumes pins that a recorded settled or
// pending-recovery home volume keeps the state on its own, with no retained
// record left to consult.
func TestStateHasNoLiveVolumeKeepsRecordedVolumes(t *testing.T) {
	for _, cur := range []state.HomeState{
		{HomeVolume: "vol-settled"},
		{RecoveredHomeVolume: "vol-recovered"},
	} {
		if stateHasNoLiveVolume(&cur, nil) {
			t.Errorf("state %+v records a live volume, want not removable", cur)
		}
	}
}

func warnContains(warnings []string, substr string) bool {
	for _, w := range warnings {
		if strings.Contains(w, substr) {
			return true
		}
	}
	return false
}

// TestCountVolumesByKeyBothSchemes pins that a legacy-prefixed and a
// prefix-free volume are both classified, and a foreign name is not.
func TestCountVolumesByKeyBothSchemes(t *testing.T) {
	handles := []msb.VolumeHandle{
		&msbtest.MockVolumeHandle{Name_: "agents-sandbox-home-myproj-1mjusbm3wikhb0-opencode-20260812T123456"},
		&msbtest.MockVolumeHandle{Name_: "myproj-1mjusbm3wikhb0-opencode-20260812T123457"},
		&msbtest.MockVolumeHandle{Name_: "some-other-volume"},
	}

	exists := countVolumesByKey(handles)
	if got := exists[state.Key{Slug: "myproj-1mjusbm3wikhb0", Agent: "opencode"}]; got != 2 {
		t.Errorf("count = %d, want 2 (legacy + prefix-free)", got)
	}
	if len(exists) != 1 {
		t.Errorf("exists = %v, want only the home-volume key", exists)
	}
}

// TestPruneVolumesKeepsMalformedClaimVolume pins that a volume named by a
// malformed adoption claim is never pruned: the claim fails closed like it does
// in purge and volume removal.
func TestPruneVolumesKeepsMalformedClaimVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const volume = "agents-sandbox-home-malformedprune-1mjusbm3wikhb0-20260101T000000"
	if _, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		txn.State().AdoptedHomeVolumes = map[string]state.AdoptedHomeVolume{
			"no-separator": {CheckoutSlug: "checkout", Volume: volume},
		}
		return txn.Commit()
	}); err != nil {
		t.Fatalf("seed malformed claim: %v", err)
	}
	client := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{Name_: volume, CreatedAt_: time.Now().Add(-15 * 24 * time.Hour)},
		},
	}
	msbtest.WithMsbMock(t, client)
	ui := &termiotest.Mock{}
	r, err := PruneVolumes(context.Background(), PruneState{Age: 7 * 24 * time.Hour}, false, ui)
	if err != nil {
		t.Fatalf("PruneVolumes: %v", err)
	}
	if r.VolumesPruned != 0 || len(client.RemovedVolumes) != 0 {
		t.Errorf(
			"a malformed-claimed volume must survive: pruned=%d removed=%v",
			r.VolumesPruned,
			client.RemovedVolumes,
		)
	}
	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "malformed adoption claim") {
		t.Errorf("WarnCalls = %v, want a malformed-claim warning", ui.WarnCalls)
	}
}
