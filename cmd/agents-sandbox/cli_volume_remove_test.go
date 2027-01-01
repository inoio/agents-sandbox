package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

const removeTestVolume = "agents-sandbox-home-proj-aBc1234D-opencode-20260812T123456"

func TestVolumeRemove(t *testing.T) {
	t.Run("removes an unreferenced volume", func(t *testing.T) {
		cmd, ui := setupCommandFixtures(t, "volume", "remove", "--yes", removeTestVolume)
		m := &msbtest.MockMsbClient{}
		msbtest.WithMsbMock(t, m)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("volume remove: %v", err)
		}
		if len(m.RemovedVolumes) != 1 || m.RemovedVolumes[0] != removeTestVolume {
			t.Errorf("RemovedVolumes = %v, want [%q]", m.RemovedVolumes, removeTestVolume)
		}
		if want := fmt.Sprintf("removed home volume %q", removeTestVolume); !slices.Contains(ui.InfoCalls, want) {
			t.Errorf("confirmation output %v does not contain %q", ui.InfoCalls, want)
		}
	})

	t.Run("rm alias removes", func(t *testing.T) {
		cmd, _ := setupCommandFixtures(t, "volume", "rm", "--yes", removeTestVolume)
		m := &msbtest.MockMsbClient{}
		msbtest.WithMsbMock(t, m)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("volume rm: %v", err)
		}
		if len(m.RemovedVolumes) != 1 {
			t.Errorf("RemovedVolumes = %v, want one", m.RemovedVolumes)
		}
	})

	t.Run("refuses a referenced volume", func(t *testing.T) {
		cmd, _ := setupCommandFixtures(t, "volume", "remove", removeTestVolume)
		m := &msbtest.MockMsbClient{}
		msbtest.WithMsbMock(t, m)
		if err := seedHomeState(
			state.Key{Slug: "proj-aBc1234D", Agent: "opencode"},
			state.HomeState{HomeVolume: removeTestVolume},
		); err != nil {
			t.Fatalf("seed state: %v", err)
		}
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Fatalf("expected refusal, got %v", err)
		}
		if len(m.RemovedVolumes) != 0 {
			t.Errorf("RemovedVolumes = %v, want none", m.RemovedVolumes)
		}
	})

	t.Run("force overrides the reference", func(t *testing.T) {
		cmd, ui := setupCommandFixtures(t, "volume", "remove", "--force", "--yes", removeTestVolume)
		m := &msbtest.MockMsbClient{}
		msbtest.WithMsbMock(t, m)
		if err := seedHomeState(
			state.Key{Slug: "proj-aBc1234D", Agent: "opencode"},
			state.HomeState{HomeVolume: removeTestVolume},
		); err != nil {
			t.Fatalf("seed state: %v", err)
		}
		if err := cmd.Execute(); err != nil {
			t.Fatalf("volume remove --force: %v", err)
		}
		if len(m.RemovedVolumes) != 1 {
			t.Errorf("RemovedVolumes = %v, want one", m.RemovedVolumes)
		}
		if want := fmt.Sprintf("removed home volume %q", removeTestVolume); !slices.Contains(ui.InfoCalls, want) {
			t.Errorf("confirmation output %v does not contain %q", ui.InfoCalls, want)
		}
	})

	t.Run("fails fast without --yes in non-interactive mode", func(t *testing.T) {
		cmd, _ := setupCommandFixtures(t, "volume", "remove", removeTestVolume)
		m := &msbtest.MockMsbClient{}
		msbtest.WithMsbMock(t, m)
		err := cmd.Execute()
		if !errors.Is(err, termio.ErrConfirmationRequired) {
			t.Fatalf("expected ErrConfirmationRequired, got: %v", err)
		}
		if len(m.RemovedVolumes) != 0 {
			t.Errorf("RemovedVolumes = %v, want none", m.RemovedVolumes)
		}
	})

	t.Run("refuses a referenced volume before prompting", func(t *testing.T) {
		cmd, ui := setupCommandFixtures(t, "volume", "remove", removeTestVolume)
		m := &msbtest.MockMsbClient{}
		msbtest.WithMsbMock(t, m)
		if err := seedHomeState(
			state.Key{Slug: "proj-aBc1234D", Agent: "opencode"},
			state.HomeState{HomeVolume: removeTestVolume},
		); err != nil {
			t.Fatalf("seed state: %v", err)
		}
		ui.IsInteractiveResult = true
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Fatalf("expected refusal, got %v", err)
		}
		if len(ui.ConfirmCalls) != 0 {
			t.Errorf("guard must run before the prompt, got %v", ui.ConfirmCalls)
		}
	})

	t.Run("-f shorthand overrides the reference", func(t *testing.T) {
		cmd, _ := setupCommandFixtures(t, "volume", "remove", "-f", "--yes", removeTestVolume)
		m := &msbtest.MockMsbClient{}
		msbtest.WithMsbMock(t, m)
		if err := seedHomeState(
			state.Key{Slug: "proj-aBc1234D", Agent: "opencode"},
			state.HomeState{HomeVolume: removeTestVolume},
		); err != nil {
			t.Fatalf("seed state: %v", err)
		}
		if err := cmd.Execute(); err != nil {
			t.Fatalf("volume remove -f: %v", err)
		}
		if len(m.RemovedVolumes) != 1 {
			t.Errorf("RemovedVolumes = %v, want one", m.RemovedVolumes)
		}
	})

	t.Run("requires at least one name", func(t *testing.T) {
		cmd, _ := setupCommandFixtures(t, "volume", "remove")
		if err := cmd.Execute(); err == nil {
			t.Fatal("expected an argument error")
		}
	})
}

// TestVolumeRemoveReleasesRetainedRecord pins the retained-replacement release
// contract (#1043): naming the volume a state retained from a failed edit
// removes it without --force (that record is the launcher's own pending keep,
// not a project dependency) and clears the record, while the project's
// recorded home stays untouched.
func TestVolumeRemoveReleasesRetainedRecord(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "volume", "remove", "--yes", removeTestVolume)
	m := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, m)
	if err := seedHomeState(
		state.Key{Slug: "proj-aBc1234D", Agent: "opencode"},
		state.HomeState{HomeVolume: "recorded-vol", RetainedHomeVolumes: []string{removeTestVolume}},
	); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	if err := cmd.Execute(); err != nil {
		t.Fatalf("volume remove of the retained replacement: %v", err)
	}
	if len(m.RemovedVolumes) != 1 || m.RemovedVolumes[0] != removeTestVolume {
		t.Errorf("RemovedVolumes = %v, want [%q]", m.RemovedVolumes, removeTestVolume)
	}
	after, err := state.ReadState(state.Key{Slug: "proj-aBc1234D", Agent: "opencode"})
	if err != nil {
		t.Fatalf("read state after the removal: %v", err)
	}
	if after.HomeVolume != "recorded-vol" {
		t.Errorf("HomeVolume = %q, want the recorded home unchanged", after.HomeVolume)
	}
	if len(after.RetainedHomeVolumes) != 0 {
		t.Errorf("RetainedHomeVolumes = %v, want the record released by the removal", after.RetainedHomeVolumes)
	}
}
