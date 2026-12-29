package view

import (
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/pruning"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestNewPruneReportJSONMapsCountsAndDetails(t *testing.T) {
	report := &pruning.StaleReport{
		PrunedSandboxes: 1, PrunedVolumes: 2, PrunedSandboxImages: 3, PrunedDockerImages: 4,
		Details: []pruning.StaleEntry{{Name: "vm", Slug: "s", Digest: "d", StaleFor: 90 * time.Second}},
	}
	got := NewPruneReportJSON(report, true)
	if !got.DryRun || got.Sandboxes != 1 || got.Volumes != 2 || got.Images != 3 || got.DockerImages != 4 {
		t.Errorf("counts = %+v", got)
	}
	if len(got.Details) != 1 || got.Details[0].StaleForSeconds != 90 || got.Details[0].Name != "vm" {
		t.Errorf("details = %+v", got.Details)
	}
}

func TestNewPruneReportJSONIncludesStorageAndImageReport(t *testing.T) {
	physical := uint64(4096)
	report := &pruning.StaleReport{
		SkippedImagesInUse:  4,
		ImageBytesReclaimed: &physical,
		Storage: pruning.StorageReport{
			FilesRemoved:           3,
			LogicalBytesRemoved:    12288,
			PhysicalBytesReclaimed: &physical,
		},
	}
	got := NewPruneReportJSON(report, false)
	if got.SkippedImagesInUse != 4 || got.ImageBytesReclaimed == nil || *got.ImageBytesReclaimed != physical {
		t.Errorf("image fields = %+v", got)
	}
	if got.RuntimeFilesRemoved != 3 || got.RuntimeLogicalBytesRemoved != 12288 ||
		got.RuntimePhysicalBytesReclaimed == nil {
		t.Errorf("storage fields = %+v", got)
	}

	encoded := marshal(t, got)
	for _, key := range []string{
		`"skipped_images_in_use":4`,
		`"image_bytes_reclaimed":4096`,
		`"runtime_files_removed":3`,
		`"runtime_logical_bytes_removed":12288`,
		`"runtime_physical_bytes_reclaimed":4096`,
	} {
		if !strings.Contains(encoded, key) {
			t.Errorf("JSON missing %s: %s", key, encoded)
		}
	}
}

func TestNewPruneReportJSONUnknownBytesMarshalNull(t *testing.T) {
	got := NewPruneReportJSON(&pruning.StaleReport{Storage: pruning.StorageReport{FilesRemoved: 1}}, false)
	encoded := marshal(t, got)
	for _, key := range []string{`"image_bytes_reclaimed":null`, `"runtime_physical_bytes_reclaimed":null`} {
		if !strings.Contains(encoded, key) {
			t.Errorf("unknown bytes must marshal as null, missing %s: %s", key, encoded)
		}
	}
}

func TestNewImageReportJSONIncludesNativeReport(t *testing.T) {
	physical := uint64(2048)
	got := NewImageReportJSON(
		pruning.ImageReport{MSBImagesPruned: 1, SkippedInUse: 4, BytesReclaimed: &physical},
		false,
	)
	if got.SkippedInUse != 4 || got.BytesReclaimed == nil || *got.BytesReclaimed != physical {
		t.Errorf("native fields = %+v", got)
	}
	encoded := marshal(t, got)
	for _, key := range []string{`"skipped_in_use":4`, `"bytes_reclaimed":2048`} {
		if !strings.Contains(encoded, key) {
			t.Errorf("JSON missing %s: %s", key, encoded)
		}
	}
}

// TestImageReportJSONIncludesDockerDetails pins that the image-prune JSON
// details surface docker-image entries: the type rendered from StaleType, the
// image id as name and the stale age measured from Created.
func TestImageReportJSONIncludesDockerDetails(t *testing.T) {
	got := NewImageReportJSON(pruning.ImageReport{
		DockerImagesPruned: 1,
		Details: []pruning.StaleEntry{{
			Type:     pruning.StaleTypeDockerImage,
			Name:     "sha256:deadbeef",
			StaleFor: 48 * time.Hour,
		}},
	}, false)
	if got.DockerImages != 1 {
		t.Errorf("DockerImages = %d, want 1", got.DockerImages)
	}
	if len(got.Details) != 1 {
		t.Fatalf("Details = %v, want one entry", got.Details)
	}
	detail := got.Details[0]
	if detail.Type != "docker-image" {
		t.Errorf("Type = %q, want docker-image", detail.Type)
	}
	if detail.Name != "sha256:deadbeef" {
		t.Errorf("Name = %q, want the image id", detail.Name)
	}
	if detail.StaleForSeconds != int64((48 * time.Hour).Seconds()) {
		t.Errorf("StaleForSeconds = %d, want %d", detail.StaleForSeconds, int64((48 * time.Hour).Seconds()))
	}
}

// TestPruneReportJSONIncludesDockerDetails pins that the full prune-report JSON
// details carry docker-image entries alongside msb-image ones, each with its
// type string, identity and stale age.
func TestPruneReportJSONIncludesDockerDetails(t *testing.T) {
	got := NewPruneReportJSON(&pruning.StaleReport{
		PrunedSandboxImages: 1,
		PrunedDockerImages:  1,
		Details: []pruning.StaleEntry{
			{
				Type:     pruning.StaleTypeMsbImage,
				Name:     "agents-sandbox/runner-proj-1mjusbm3wikhb0:old",
				Slug:     "proj-1mjusbm3wikhb0",
				Digest:   "digest1",
				StaleFor: 7 * 24 * time.Hour,
			},
			{
				Type:     pruning.StaleTypeDockerImage,
				Name:     "sha256:deadbeef",
				StaleFor: 48 * time.Hour,
			},
		},
	}, false)
	if got.Images != 1 || got.DockerImages != 1 {
		t.Errorf("counts = %+v, want one msb and one docker image", got)
	}
	if len(got.Details) != 2 {
		t.Fatalf("Details = %v, want two entries", got.Details)
	}
	msbDetail, dockerDetail := got.Details[0], got.Details[1]
	if msbDetail.Type != "msb-image" || msbDetail.Name != "agents-sandbox/runner-proj-1mjusbm3wikhb0:old" ||
		msbDetail.Slug != "proj-1mjusbm3wikhb0" || msbDetail.Digest != "digest1" ||
		msbDetail.StaleForSeconds != int64((7*24*time.Hour).Seconds()) {
		t.Errorf("msb detail = %+v, want type, name, slug, digest and stale age", msbDetail)
	}
	if dockerDetail.Type != "docker-image" || dockerDetail.Name != "sha256:deadbeef" ||
		dockerDetail.Slug != "" || dockerDetail.StaleForSeconds != int64((48*time.Hour).Seconds()) {
		t.Errorf("docker detail = %+v, want type, id, no slug and stale age", dockerDetail)
	}
	encoded := marshal(t, got)
	for _, key := range []string{`"type":"msb-image"`, `"type":"docker-image"`, `"stale_for_seconds":604800`} {
		if !strings.Contains(encoded, key) {
			t.Errorf("JSON missing %s: %s", key, encoded)
		}
	}
}

func TestGroupReportJSONsKeepEmptyDetailsAsArray(t *testing.T) {
	values := []any{
		NewImageReportJSON(pruning.ImageReport{MSBImagesPruned: 1}, false),
		NewVolumeReportJSON(pruning.VolumeReport{VolumesPruned: 1}, false),
		NewSandboxReportJSON(pruning.SandboxReport{VMsPruned: 1}, false),
	}
	for _, value := range values {
		if got := marshal(t, value); !strings.Contains(got, `"details":[]`) {
			t.Errorf("empty details must marshal as [], got %s", got)
		}
	}
}

// TestNewRemovalPlanJSONMapsArtifacts pins the --format json shape of a purge
// plan: every artifact list is carried over, keys are rendered slug/agent, and
// the dry-run flag is preserved.
func TestNewRemovalPlanJSONMapsArtifacts(t *testing.T) {
	plan := &pruning.RemovalPlan{
		Slugs:          []string{"myproj-1mjusbm3wikhb0"},
		Keys:           []state.Key{{Slug: "myproj-1mjusbm3wikhb0", Agent: "opencode"}},
		Sandboxes:      []string{"myproj-1mjusbm3wikhb0-opencode"},
		Volumes:        []string{"myproj-1mjusbm3wikhb0-opencode-20260812T123456"},
		Images:         []string{"myproj-1mjusbm3wikhb0:opencode-latest"},
		StateFiles:     []string{"/state/myproj-1mjusbm3wikhb0/opencode/state.yaml"},
		Claims:         []string{"myproj-1mjusbm3wikhb0/token"},
		AdoptionClaims: []string{"myproj-1mjusbm3wikhb0/opencode"},
	}
	got := NewRemovalPlanJSON(plan, true)
	if !got.DryRun {
		t.Errorf("DryRun = false, want true")
	}
	for name, pair := range map[string][2][]string{
		"Slugs":          {plan.Slugs, got.Slugs},
		"Sandboxes":      {plan.Sandboxes, got.Sandboxes},
		"Volumes":        {plan.Volumes, got.Volumes},
		"Images":         {plan.Images, got.Images},
		"StateFiles":     {plan.StateFiles, got.StateFiles},
		"Claims":         {plan.Claims, got.Claims},
		"AdoptionClaims": {plan.AdoptionClaims, got.AdoptionClaims},
	} {
		if diff := cmp.Diff(pair[0], pair[1]); diff != "" {
			t.Errorf("%s (-want +got):\n%s", name, diff)
		}
	}
	if diff := cmp.Diff([]string{"myproj-1mjusbm3wikhb0/opencode"}, got.Keys); diff != "" {
		t.Errorf("Keys (-want +got):\n%s", diff)
	}
	encoded := marshal(t, got)
	for _, key := range []string{
		`"dry_run":true`,
		`"slugs":["myproj-1mjusbm3wikhb0"]`,
		`"keys":["myproj-1mjusbm3wikhb0/opencode"]`,
		`"volumes":["myproj-1mjusbm3wikhb0-opencode-20260812T123456"]`,
		`"state_files":["/state/myproj-1mjusbm3wikhb0/opencode/state.yaml"]`,
		`"adoption_claims":["myproj-1mjusbm3wikhb0/opencode"]`,
	} {
		if !strings.Contains(encoded, key) {
			t.Errorf("JSON missing %s: %s", key, encoded)
		}
	}
}

// TestNewRemovalPlanJSONLegacyKeyRendersSlugOnly pins that a key with no agent
// (the legacy agent-less state file) renders as the bare slug in the keys list.
func TestNewRemovalPlanJSONLegacyKeyRendersSlugOnly(t *testing.T) {
	got := NewRemovalPlanJSON(&pruning.RemovalPlan{
		Keys: []state.Key{{Slug: "myproj-1mjusbm3wikhb0", Agent: ""}},
	}, false)
	if diff := cmp.Diff([]string{"myproj-1mjusbm3wikhb0"}, got.Keys); diff != "" {
		t.Errorf("Keys (-want +got):\n%s", diff)
	}
}

// TestNewRemovalPlanJSONEmptyArtifactsMarshalAsArrays pins that an empty plan
// never emits null for an artifact list, so consumers can range over the keys.
func TestNewRemovalPlanJSONEmptyArtifactsMarshalAsArrays(t *testing.T) {
	got := NewRemovalPlanJSON(&pruning.RemovalPlan{}, false)
	encoded := marshal(t, got)
	for _, key := range []string{
		`"slugs":[]`, `"keys":[]`, `"sandboxes":[]`, `"volumes":[]`,
		`"images":[]`, `"state_files":[]`, `"claims":[]`, `"adoption_claims":[]`,
	} {
		if !strings.Contains(encoded, key) {
			t.Errorf("empty artifact must marshal as [], missing %s: %s", key, encoded)
		}
	}
}

// TestRemovalPlanRenderNamesVolumes pins that the human renderer names every
// artifact the purge will delete, so the confirmation covers exactly what is
// removed.
func TestRemovalPlanRenderNamesVolumes(t *testing.T) {
	ui := termiotest.Mock{}
	plan := &pruning.RemovalPlan{
		Slugs:          []string{"myproj-1mjusbm3wikhb0"},
		Sandboxes:      []string{"myproj-1mjusbm3wikhb0-opencode"},
		Volumes:        []string{"myproj-1mjusbm3wikhb0-opencode-20260812T123456"},
		Images:         []string{"myproj-1mjusbm3wikhb0:opencode-latest"},
		StateFiles:     []string{"/state/myproj-1mjusbm3wikhb0/opencode/state.yaml"},
		Claims:         []string{"myproj-1mjusbm3wikhb0/token"},
		AdoptionClaims: []string{"myproj-1mjusbm3wikhb0/opencode"},
	}
	RenderRemovalPlan(plan, &ui, false)
	rendered := strings.Join(ui.PrintCalls, "\n")
	for _, want := range []string{
		"Purge will remove:",
		"project: myproj-1mjusbm3wikhb0",
		"sandboxes:",
		"- myproj-1mjusbm3wikhb0-opencode",
		"home volumes:",
		"- myproj-1mjusbm3wikhb0-opencode-20260812T123456",
		"runner images:",
		"- myproj-1mjusbm3wikhb0:opencode-latest",
		"state files:",
		"- /state/myproj-1mjusbm3wikhb0/opencode/state.yaml",
		"claims:",
		"- myproj-1mjusbm3wikhb0/token",
		"adoption claims:",
		"- myproj-1mjusbm3wikhb0/opencode",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("render missing %q:\n%s", want, rendered)
		}
	}
}

// TestRemovalPlanRenderDryRunPhrasesWouldRemove pins the dry-run wording, so a
// preview never reads as a committed deletion.
func TestRemovalPlanRenderDryRunPhrasesWouldRemove(t *testing.T) {
	ui := termiotest.Mock{}
	RenderRemovalPlan(&pruning.RemovalPlan{
		Slugs:   []string{"myproj-1mjusbm3wikhb0"},
		Volumes: []string{"myproj-1mjusbm3wikhb0-opencode-20260812T123456"},
	}, &ui, true)
	rendered := strings.Join(ui.PrintCalls, "\n")
	if !strings.Contains(rendered, "Purge would remove:") {
		t.Errorf("dry run must phrase as 'would remove', got:\n%s", rendered)
	}
}

// TestRemovalPlanRenderListsEverySlug pins the multi-project form, which a
// cwd-implicit purge produces when the checkout has legacy repo slugs.
func TestRemovalPlanRenderListsEverySlug(t *testing.T) {
	ui := termiotest.Mock{}
	RenderRemovalPlan(&pruning.RemovalPlan{
		Slugs:   []string{"myproj-1mjusbm3wikhb0", "legacy-1mjusbm3wikhb0"},
		Volumes: []string{"myproj-1mjusbm3wikhb0-opencode-20260812T123456"},
	}, &ui, false)
	rendered := strings.Join(ui.PrintCalls, "\n")
	for _, want := range []string{"projects:", "- myproj-1mjusbm3wikhb0", "- legacy-1mjusbm3wikhb0"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("render missing %q:\n%s", want, rendered)
		}
	}
}

// TestRemovalPlanRenderEmptyPlanPrintsOnlyHeader pins that a plan with no
// artifacts (a degenerate plan never produced by PlanRemoval) renders only the
// header and no artifact lines.
func TestRemovalPlanRenderEmptyPlanPrintsOnlyHeader(t *testing.T) {
	ui := termiotest.Mock{}
	RenderRemovalPlan(&pruning.RemovalPlan{}, &ui, false)
	rendered := strings.Join(ui.PrintCalls, "\n")
	if !strings.Contains(rendered, "Purge will remove:") || strings.Contains(rendered, "- ") {
		t.Errorf("empty plan must render only the header, got:\n%s", rendered)
	}
}

// TestRenderRetiredProjectsNamesEachWithAHint pins the retired-project listing:
// every slug is named and pointed at the purge command, and an empty list prints
// nothing (so an ordinary prune keeps its previous output).
func TestRenderRetiredProjectsNamesEachWithAHint(t *testing.T) {
	ui := termiotest.Mock{}
	RenderRetiredProjects(&ui, []string{"one-1mjusbm3wikhb0", "two-1mjusbm3wikhb0"})
	rendered := strings.Join(ui.OutCalls, "\n")
	for _, want := range []string{
		"retired project: one-1mjusbm3wikhb0 (purge with: prune --purge one-1mjusbm3wikhb0)",
		"retired project: two-1mjusbm3wikhb0 (purge with: prune --purge two-1mjusbm3wikhb0)",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("render missing %q:\n%s", want, rendered)
		}
	}

	empty := termiotest.Mock{}
	RenderRetiredProjects(&empty, nil)
	if len(empty.OutCalls) != 0 {
		t.Errorf("no retired project should print nothing, got %v", empty.OutCalls)
	}
}

// TestNewPruneReportJSONIncludesRuntimeMemoryEntries pins that the
// runtime-memory phase's per-backing outcomes and truncated flag reach the JSON,
// with an unmeasured byte count as null.
func TestNewPruneReportJSONIncludesRuntimeMemoryEntries(t *testing.T) {
	logical := uint64(2048)
	entryErr := "locked by a running sandbox"
	got := NewPruneReportJSON(&pruning.StaleReport{
		Storage: pruning.StorageReport{
			FilesRemoved: 1,
			Truncated:    true,
			Entries: []msb.PruneEntry{
				{Path: "/home/.msb/branch/one", Kind: "branch_memory", LogicalBytes: &logical, State: "removed"},
				{Path: "/home/.msb/branch/locked", Kind: "branch_memory", State: "error", Error: &entryErr},
			},
		},
	}, false)
	if !got.RuntimeTruncated {
		t.Error("RuntimeTruncated = false, want true")
	}
	if len(got.RuntimeMemoryEntries) != 2 {
		t.Fatalf("RuntimeMemoryEntries = %+v, want two entries", got.RuntimeMemoryEntries)
	}
	if got.RuntimeMemoryEntries[0].LogicalBytes == nil || *got.RuntimeMemoryEntries[0].LogicalBytes != logical {
		t.Errorf("first entry = %+v, want the logical byte count", got.RuntimeMemoryEntries[0])
	}
	if got.RuntimeMemoryEntries[0].AllocatedBytes != nil {
		t.Errorf("first entry allocated = %v, want nil", got.RuntimeMemoryEntries[0].AllocatedBytes)
	}
	if got.RuntimeMemoryEntries[1].Error == nil || *got.RuntimeMemoryEntries[1].Error != entryErr {
		t.Errorf("second entry = %+v, want the entry error", got.RuntimeMemoryEntries[1])
	}
	encoded := marshal(t, got)
	for _, key := range []string{
		`"runtime_memory_entries":[`,
		`"path":"/home/.msb/branch/one"`,
		`"logical_bytes":2048`,
		`"allocated_bytes":null`,
		`"error":"locked by a running sandbox"`,
		`"runtime_truncated":true`,
	} {
		if !strings.Contains(encoded, key) {
			t.Errorf("JSON missing %s: %s", key, encoded)
		}
	}
}

// TestNewPruneReportJSONEmptyRuntimeEntriesMarshalArray pins that a clean
// runtime-memory phase marshals runtime_memory_entries as [] not null.
func TestNewPruneReportJSONEmptyRuntimeEntriesMarshalArray(t *testing.T) {
	encoded := marshal(t, NewPruneReportJSON(&pruning.StaleReport{}, false))
	if !strings.Contains(encoded, `"runtime_memory_entries":[]`) {
		t.Errorf("empty entries must marshal as []: %s", encoded)
	}
}
