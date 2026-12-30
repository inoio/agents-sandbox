package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	sandboxmsb "github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio"
)

func TestImagePruneNonInteractiveRequiresYes(t *testing.T) {
	m := &msbtest.MockMsbClient{}
	m.Images = append(m.Images, msbtest.MockImageHandle{
		Reference_:  "agents-sandbox/runner-orphan-1mjusbm3wikhb0:v1",
		LastUsedAt_: time.Now().Add(-30 * 24 * time.Hour),
	})

	cmd, _ := setupCommandFixtures(t, "image", "prune")
	msbtest.WithMsbMock(t, m)

	err := cmd.Execute()
	if !errors.Is(err, termio.ErrConfirmationRequired) {
		t.Fatalf("expected ErrConfirmationRequired, got: %v", err)
	}
	if len(m.RemovedImages) != 0 {
		t.Errorf("expected no removals, got: %v", m.RemovedImages)
	}
}

func TestImagePrune(t *testing.T) {
	// A two-day-old agent image of a key with no VM is a surplus variant: the 7d
	// default keeps it and a shorter --older-than reclaims it, so the removal
	// assertion discriminates the flag instead of matching a ref that parses
	// without an agent and is reclaimed on that alone.
	const imageRef = "agents-sandbox/runner-orphan-1mjusbm3wikhb0:opencode-latest"
	for _, tc := range []struct {
		name     string
		ageArgs  []string
		wantKept bool
	}{
		{name: "keeps a two-day-old image under the 7d default", ageArgs: nil, wantKept: true},
		{name: "removes a two-day-old image past --older-than 1d", ageArgs: []string{"--older-than", "1d"}, wantKept: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &msbtest.MockMsbClient{
				Images: []sandboxmsb.ImageHandle{
					msbtest.MockImageHandle{
						Reference_:  imageRef,
						LastUsedAt_: time.Now().Add(-2 * 24 * time.Hour),
					},
				},
			}
			args := append([]string{"image", "prune", "--yes"}, tc.ageArgs...)
			cmd, ui := setupCommandFixtures(t, args...)
			msbtest.WithMsbMock(t, m)
			dockertest.WithNoopDockerMock(t)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			wantPruned := 1
			if tc.wantKept {
				wantPruned = 0
			}
			wantSummary := fmt.Sprintf("Pruned %d runner image(s), 0 dangling docker image(s)", wantPruned)
			if !slices.Contains(ui.OutCalls, wantSummary) {
				t.Errorf("expected %q, got: %v", wantSummary, ui.OutCalls)
			}
			if tc.wantKept {
				if len(m.RemovedImages) != 0 {
					t.Errorf("expected no removals, got: %v", m.RemovedImages)
				}
				return
			}
			if len(m.RemovedImages) != 1 || m.RemovedImages[0].Ref != imageRef {
				t.Errorf("expected %q removed, got: %v", imageRef, m.RemovedImages)
			}
		})
	}

	// A command that removes no VM retires no key: the image a stale VM still
	// references survives, so image prune agrees with the batch prune keeping the
	// image of a VM it leaves in place.
	t.Run("keeps the image a stale VM still holds", func(t *testing.T) {
		const imageRef = "agents-sandbox/runner-stale-1mjusbm3wikhb0:opencode-latest"
		nativePruneRan := false
		m := &msbtest.MockMsbClient{
			Sandboxes: []sandboxmsb.SandboxHandle{
				&msbtest.MockSandboxHandle{
					Name_:      "agents-sandbox-vm-stale-1mjusbm3wikhb0",
					Status_:    sandboxmsb.SandboxStatusStopped,
					UpdatedAt_: time.Now().Add(-30 * 24 * time.Hour),
					Image_:     imageRef,
				},
			},
			Images: []sandboxmsb.ImageHandle{
				msbtest.MockImageHandle{
					Reference_:  imageRef,
					LastUsedAt_: time.Now().Add(-30 * 24 * time.Hour),
				},
			},
			ImagePruneFn: func(context.Context) (*sandboxmsb.ImagePruneReport, error) {
				nativePruneRan = true
				return &sandboxmsb.ImagePruneReport{}, nil
			},
		}
		cmd, ui := setupCommandFixtures(t, "image", "prune", "--yes")
		msbtest.WithMsbMock(t, m)
		dockertest.WithNoopDockerMock(t)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !slices.Contains(ui.OutCalls, "Pruned 0 runner image(s), 0 dangling docker image(s)") {
			t.Errorf("expected the stale VM's image to be kept, got: %v", ui.OutCalls)
		}
		if len(m.RemovedImages) != 0 {
			t.Errorf("expected no removals, got: %v", m.RemovedImages)
		}
		if !nativePruneRan {
			t.Error("expected the native image-data prune to still run")
		}
	})

	// The runtime's sweep takes no age and drops every ref no sandbox holds, so
	// it must wait while the launcher keeps one.
	t.Run("defers the native prune while a kept image has no VM", func(t *testing.T) {
		nativePruneRan := false
		m := &msbtest.MockMsbClient{
			Images: []sandboxmsb.ImageHandle{
				msbtest.MockImageHandle{
					Reference_:  "agents-sandbox/runner-idle-1mjusbm3wikhb0:opencode-latest",
					LastUsedAt_: time.Now().Add(-time.Hour),
				},
			},
			ImagePruneFn: func(context.Context) (*sandboxmsb.ImagePruneReport, error) {
				nativePruneRan = true
				return &sandboxmsb.ImagePruneReport{}, nil
			},
		}
		cmd, _ := setupCommandFixtures(t, "image", "prune", "--yes")
		msbtest.WithMsbMock(t, m)
		dockertest.WithNoopDockerMock(t)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if nativePruneRan {
			t.Error("the native image-data prune would reclaim the kept image")
		}
	})
}

func TestImagePruneFormatUnknown(t *testing.T) {
	runPruneTestError(t, []string{"image", "prune", "--format", "yaml"}, "unsupported format")
}

func TestImagePruneFormatJSON(t *testing.T) {
	m := &msbtest.MockMsbClient{
		Images: []sandboxmsb.ImageHandle{
			msbtest.MockImageHandle{
				Reference_:  "agents-sandbox/runner-orphan-1mjusbm3wikhb0:v1",
				LastUsedAt_: time.Now().Add(-30 * 24 * time.Hour),
			},
		},
	}
	cmd, ui := setupCommandFixtures(t, "image", "prune", "--format", "json", "--yes")
	msbtest.WithMsbMock(t, m)
	dockertest.WithNoopDockerMock(t)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var got struct {
		DryRun       bool `json:"dry_run"`
		Images       int  `json:"images"`
		DockerImages int  `json:"docker_images"`
		Details      []struct {
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"details"`
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if err := json.Unmarshal([]byte(joined), &got); err != nil {
		t.Fatalf("json.Unmarshal: %v; output: %q", err, joined)
	}
	if got.Images != 1 || got.DockerImages != 0 || len(got.Details) != 1 {
		t.Fatalf("unexpected JSON: %+v", got)
	}
	if got.Details[0].Type != "msb-image" || got.Details[0].Name == "" {
		t.Errorf("unexpected detail: %+v", got.Details[0])
	}
}

// TestImagePruneFormatJSONIncludesNativeReport pins that the native image-prune
// report's skipped-in-use and reclaimed-bytes reach the JSON.
func TestImagePruneFormatJSONIncludesNativeReport(t *testing.T) {
	physical := uint64(2048)
	m := &msbtest.MockMsbClient{
		ImagePruneFn: func(context.Context) (*sandboxmsb.ImagePruneReport, error) {
			return &sandboxmsb.ImagePruneReport{SkippedInUse: 4, BytesReclaimed: &physical}, nil
		},
	}
	cmd, ui := setupCommandFixtures(t, "image", "prune", "--format", "json", "--yes")
	msbtest.WithMsbMock(t, m)
	dockertest.WithNoopDockerMock(t)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var got struct {
		SkippedInUse   uint32  `json:"skipped_in_use"`
		BytesReclaimed *uint64 `json:"bytes_reclaimed"`
	}
	joined := strings.Join(ui.OutCalls, "\n")
	if err := json.Unmarshal([]byte(joined), &got); err != nil {
		t.Fatalf("json.Unmarshal: %v; output: %q", err, joined)
	}
	if got.SkippedInUse != 4 || got.BytesReclaimed == nil || *got.BytesReclaimed != physical {
		t.Errorf("native report fields = %+v", got)
	}
}

func TestImagePruneInvalidAge(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "image", "prune", "--older-than", "bogus", "--yes")
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "invalid age") {
		t.Fatalf("expected invalid age error, got %v", err)
	}
}
