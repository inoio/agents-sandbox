package pruning

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

var errBoom = errors.New("boom")

func TestBuildPruneState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	recent := time.Now().Add(-5 * time.Minute)
	stale := time.Now().Add(-15 * 24 * time.Hour)

	client := &msbtest.MockMsbClient{
		Sandboxes: []msb.SandboxHandle{
			// running -> never stale (kept)
			&msbtest.MockSandboxHandle{
				Name_:      "agents-sandbox-vm-proj1-1mjusbm3wikhb0",
				Status_:    msb.SandboxStatusRunning,
				UpdatedAt_: recent,
			},
			// stopped but fresh -> not yet stale (kept)
			&msbtest.MockSandboxHandle{
				Name_:      "agents-sandbox-vm-proj2-1mjusbm3wikhb0",
				Status_:    msb.SandboxStatusStopped,
				UpdatedAt_: recent,
			},
			// stale stopped -> prunable
			&msbtest.MockSandboxHandle{
				Name_:      "agents-sandbox-vm-proj3-1mjusbm3wikhb0",
				Status_:    msb.SandboxStatusStopped,
				UpdatedAt_: stale,
			},
			// task sandbox -> prunable regardless of age
			&msbtest.MockSandboxHandle{
				Name_:      "agents-sandbox-task-fill-1mjusbm3wikhb0-opencode-1729",
				Status_:    msb.SandboxStatusStopped,
				UpdatedAt_: recent,
			},
			// running task -> never stale
			&msbtest.MockSandboxHandle{
				Name_:      "agents-sandbox-task-fill2-1mjusbm3wikhb0-opencode-1729",
				Status_:    msb.SandboxStatusRunning,
				UpdatedAt_: stale,
			},
			// starting -> never stale while a runtime transition is in progress
			&msbtest.MockSandboxHandle{
				Name_:      "agents-sandbox-vm-proj4-1mjusbm3wikhb0",
				Status_:    msb.SandboxStatusStarting,
				UpdatedAt_: stale,
			},
			// unknown -> never prunable; fail closed for future statuses
			&msbtest.MockSandboxHandle{
				Name_:      "agents-sandbox-vm-proj5-1mjusbm3wikhb0",
				Status_:    msb.SandboxStatus("future-status"),
				UpdatedAt_: stale,
			},
		},
	}
	msbtest.WithMsbMock(t, client)

	pendingKey := state.Key{Slug: "pending-1mjusbm3wikhb0", Agent: "opencode"}
	pending := state.PendingImage{
		Status:          state.PendingImageStatusBuilding,
		SourceSignature: "sha256:pending",
		CreatedAt:       recent,
	}
	if err := state.WritePendingImage(pendingKey, pending); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	releaseJob, acquired, err := state.TryAcquirePendingImageJobLock(pendingKey)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	defer releaseJob()

	pruneState, err := buildPruneState(context.Background(), 7*24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	if got, ok := pruneState.PendingImages[pendingKey]; !ok ||
		got.Status != pending.Status || got.SourceSignature != pending.SourceSignature {
		t.Errorf("PendingImages = %+v, want marker %+v", pruneState.PendingImages, pending)
	}
	if _, ok := pruneState.LiveJobKeys[pendingKey]; !ok {
		t.Errorf("LiveJobKeys = %v, want %+v recorded as live", pruneState.LiveJobKeys, pendingKey)
	}
	if _, ok := pruneState.ToPrune[state.Key{Slug: "proj1-1mjusbm3wikhb0", Agent: ""}]; ok {
		t.Error("running VM must not be prunable")
	}
	if _, ok := pruneState.ToPrune[state.Key{Slug: "proj2-1mjusbm3wikhb0", Agent: ""}]; ok {
		t.Error("fresh stopped VM must not be prunable")
	}
	if _, ok := pruneState.ToPrune[state.Key{Slug: "proj3-1mjusbm3wikhb0", Agent: ""}]; !ok {
		t.Error("stale stopped VM must be prunable")
	}
	// Task sandboxes are kept out of the key maps and land in Tasks so a
	// leftover task can never mark its project stale.
	if len(pruneState.Tasks) != 1 ||
		pruneState.Tasks[0].Name() != "agents-sandbox-task-fill-1mjusbm3wikhb0-opencode-1729" {
		t.Errorf("Tasks = %v, want exactly the stopped task sandbox", pruneState.Tasks)
	}
	if _, ok := pruneState.ToPrune[state.Key{Slug: "fill-1mjusbm3wikhb0", Agent: "opencode"}]; ok {
		t.Error("a task sandbox must not enter ToPrune")
	}
	if _, ok := pruneState.ToPrune[state.Key{Slug: "proj4-1mjusbm3wikhb0", Agent: ""}]; ok {
		t.Error("starting VM must not be prunable")
	}
	if _, ok := pruneState.ToPrune[state.Key{Slug: "proj5-1mjusbm3wikhb0", Agent: ""}]; ok {
		t.Error("unknown-status VM must not be prunable")
	}
	// Kept VMs: live project VMs (running or not-yet-stale) are kept; a pruned VM
	// and task sandboxes never count as kept.
	if _, ok := pruneState.ToKeep[state.Key{Slug: "proj1-1mjusbm3wikhb0", Agent: ""}]; !ok {
		t.Error("running VM must be a kept VM")
	}
	if _, ok := pruneState.ToKeep[state.Key{Slug: "proj2-1mjusbm3wikhb0", Agent: ""}]; !ok {
		t.Error("fresh stopped VM must be a kept VM")
	}
	if _, ok := pruneState.ToKeep[state.Key{Slug: "proj3-1mjusbm3wikhb0", Agent: ""}]; ok {
		t.Error("stale stopped VM must not be a kept VM")
	}
	if _, ok := pruneState.ToKeep[state.Key{Slug: "fill-1mjusbm3wikhb0", Agent: "opencode"}]; ok {
		t.Error("task sandbox must not be a kept VM")
	}
	if _, ok := pruneState.ToKeep[state.Key{Slug: "fill2-1mjusbm3wikhb0", Agent: "opencode"}]; ok {
		t.Error("running task sandbox must not be a kept VM")
	}
}

// TestPruneStateKeepsTaskOutOfProjectKey pins the regression Greptile found: a
// leftover stopped task sandbox for a live project must not mark that project
// stale. The task goes to Tasks; the running project VM stays in ToKeep and the
// project key never appears in ToPrune.
func TestPruneStateKeepsTaskOutOfProjectKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const slug = "myproj-1mjusbm3wikhb0"
	task := &msbtest.MockSandboxHandle{
		Name_:      slug + "-opencode-1729000000000000000",
		Status_:    msb.SandboxStatusStopped,
		UpdatedAt_: time.Now(),
	}
	project := &msbtest.MockSandboxHandle{
		Name_:      slug + "-opencode",
		Status_:    msb.SandboxStatusRunning,
		UpdatedAt_: time.Now(),
	}
	client := &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{task, project}}
	msbtest.WithMsbMock(t, client)

	pruneState, err := buildPruneState(context.Background(), 7*24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	key := state.Key{Slug: slug, Agent: "opencode"}
	if got := pruneState.ToKeep[key]; got != project {
		t.Errorf("ToKeep[%v] = %v, want the project VM", key, got)
	}
	if _, ok := pruneState.ToPrune[key]; ok {
		t.Error("a leftover task must not put its live project's key in ToPrune")
	}
	if len(pruneState.Tasks) != 1 || pruneState.Tasks[0] != task {
		t.Errorf("Tasks = %v, want [the task sandbox]", pruneState.Tasks)
	}
}

// TestPruneStateLabelBeatsLegacyNamePrefix pins the label-first classification:
// a project VM whose folder begins with the legacy task prefix is not a task
// when it carries the project type label, and a labelled task is a task.
func TestPruneStateLabelBeatsLegacyNamePrefix(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	project := &msbtest.MockSandboxHandle{
		Name_:      "agents-sandbox-task-1mjusbm3wikhb0-opencode",
		Status_:    msb.SandboxStatusRunning,
		UpdatedAt_: time.Now(),
		Cfg: &msb.SandboxConfig{Labels: map[string]string{
			naming.LabelType:  naming.SandboxTypeProject,
			naming.LabelSlug:  "agents-sandbox-task-1mjusbm3wikhb0",
			naming.LabelAgent: "opencode",
		}},
	}
	task := &msbtest.MockSandboxHandle{
		Name_:      "x-1mjusbm3wikhb0-opencode-1729000000000000000",
		Status_:    msb.SandboxStatusStopped,
		UpdatedAt_: time.Now(),
		Cfg: &msb.SandboxConfig{Labels: map[string]string{
			naming.LabelType:  naming.SandboxTypeTask,
			naming.LabelSlug:  "x-1mjusbm3wikhb0",
			naming.LabelAgent: "opencode",
		}},
	}
	client := &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{project, task}}
	msbtest.WithMsbMock(t, client)

	pruneState, err := buildPruneState(context.Background(), 7*24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	if _, ok := pruneState.ToKeep[state.Key{Slug: "agents-sandbox-task-1mjusbm3wikhb0", Agent: "opencode"}]; !ok {
		t.Errorf(
			"a project labelled project must be kept, got ToKeep=%v ToPrune=%v",
			pruneState.ToKeep,
			pruneState.ToPrune,
		)
	}
	if len(pruneState.Tasks) != 1 || pruneState.Tasks[0] != task {
		t.Errorf("Tasks = %v, want [the labelled task]", pruneState.Tasks)
	}
}

func TestBuildPruneState_AgeZero(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	client := &msbtest.MockMsbClient{
		Sandboxes: []msb.SandboxHandle{
			&msbtest.MockSandboxHandle{
				Name_:      "agents-sandbox-vm-proj-1mjusbm3wikhb0",
				Status_:    msb.SandboxStatusStopped,
				UpdatedAt_: time.Now(),
			},
		},
	}
	msbtest.WithMsbMock(t, client)

	pruneState, err := buildPruneState(context.Background(), 0)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	if _, ok := pruneState.ToPrune[state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: ""}]; !ok {
		t.Error("age 0 must make any stopped VM prunable")
	}
}

// TestBuildPruneStateRecordsRetainKeys pins that the current invocation's keys
// enter the snapshot with the VM classification, so every liveness input is
// built in one place.
func TestBuildPruneStateRecordsRetainKeys(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}

	pruneState, err := buildPruneState(context.Background(), time.Hour, key)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	if _, retained := pruneState.RetainKeys[key]; !retained || len(pruneState.RetainKeys) != 1 {
		t.Errorf("RetainKeys = %v, want exactly %v", pruneState.RetainKeys, key)
	}
}

// TestKeepImagePrecedence pins keepImage's first-match-wins order from
// specs/vm/lifecycle.md (kept-VM ref → kept VM with no ref → RetainKeys → ToPrune
// → agent within age → reclaim): each case sets up two conflicting rules and
// expects the earlier one to decide, so reordering the checks fails a case.
func TestKeepImagePrecedence(t *testing.T) {
	const ref = "proj-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31"
	const agentlessRef = "proj-1mjusbm3wikhb0-latest"
	key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
	retiredKey := map[state.Key]msb.SandboxHandle{key: &msbtest.MockSandboxHandle{}}
	recent := time.Now().Add(-time.Minute)
	aged := time.Now().Add(-48 * time.Hour)

	for _, tc := range []struct {
		name          string
		reference     string
		lastUsedAt    time.Time
		heldByKeptVM  bool
		keptVMRefLost bool
		retained      bool
		retired       bool
		want          bool
	}{
		{name: "kept-VM ref beats a retired key and age", reference: ref, lastUsedAt: aged, heldByKeptVM: true, retired: true, want: true},
		{name: "kept-VM ref beats a missing agent", reference: agentlessRef, lastUsedAt: aged, heldByKeptVM: true, want: true},
		{name: "unreadable kept-VM ref beats a retired key and age", reference: ref, lastUsedAt: aged, keptVMRefLost: true, retired: true, want: true},
		{name: "retained key beats a retired key and age", reference: ref, lastUsedAt: aged, retained: true, retired: true, want: true},
		{name: "retired key beats recent use", reference: ref, lastUsedAt: recent, retired: true, want: false},
		{name: "recent use keeps an agent ref of a VM-less key", reference: ref, lastUsedAt: recent, want: true},
		{name: "recent use does not keep an agent-less ref", reference: agentlessRef, lastUsedAt: recent, want: false},
		{name: "nothing retains an aged ref", reference: ref, lastUsedAt: aged, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pruneState := PruneState{Age: time.Hour}
			if tc.keptVMRefLost {
				pruneState.ToKeep = map[state.Key]msb.SandboxHandle{key: &msbtest.MockSandboxHandle{}}
			}
			if tc.retained {
				pruneState.RetainKeys = map[state.Key]struct{}{key: {}}
			}
			if tc.retired {
				pruneState.ToPrune = retiredKey
			}
			var keptImageRefs map[string]struct{}
			if tc.heldByKeptVM {
				keptImageRefs = map[string]struct{}{tc.reference: {}}
			}
			handle := &msbtest.MockImageHandle{Reference_: tc.reference, LastUsedAt_: tc.lastUsedAt}

			if got := keepImage(handle, naming.ParseImageTag(tc.reference), pruneState, keptImageRefs); got != tc.want {
				t.Errorf("keepImage = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestKeepImageKeepsKeyOfKeptVMWithUnknownRef pins the conservative guard for a
// kept VM whose image reference cannot be read: the VM exposes no ref, so it
// cannot be ruled out as the holder of any image of its key, and an aged-out
// variant of that key must survive rather than be reclaimed on the strength of a
// reference the prune never saw.
func TestKeepImageKeepsKeyOfKeptVMWithUnknownRef(t *testing.T) {
	key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
	pruneState := PruneState{
		Age:    time.Hour,
		ToKeep: map[state.Key]msb.SandboxHandle{key: &msbtest.MockSandboxHandle{}},
	}
	handle := &msbtest.MockImageHandle{
		Reference_:  "proj-1mjusbm3wikhb0:opencode.9f2c1a7b4d6e0f31",
		LastUsedAt_: time.Now().Add(-48 * time.Hour),
	}
	if !keepImageFor(handle, pruneState, nil) {
		t.Error("a kept VM with an unreadable image reference must keep its key's images")
	}
}

// TestVolumeOlderThan pins the age gate: a known creation time is older than a
// positive age only once enough time has passed, a non-positive age passes every
// volume with a known creation time (the gate is disabled), and a zero creation
// time is never older than the age however small the age.
func TestVolumeOlderThan(t *testing.T) {
	created := time.Now().Add(-2 * time.Hour)
	zero := time.Time{}

	for _, tc := range []struct {
		name      string
		createdAt time.Time
		age       time.Duration
		want      bool
	}{
		{name: "past the age", createdAt: created, age: time.Hour, want: true},
		{name: "within the age", createdAt: created, age: 3 * time.Hour, want: false},
		{name: "zero age disables the gate", createdAt: created, age: 0, want: true},
		{name: "negative age disables the gate", createdAt: created, age: -time.Hour, want: true},
		{name: "zero creation time is never old", createdAt: zero, age: time.Hour, want: false},
		{name: "zero creation time with a zero age", createdAt: zero, age: 0, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := volumeOlderThan(tc.createdAt, tc.age); got != tc.want {
				t.Errorf("volumeOlderThan(%v, %v) = %v, want %v", tc.createdAt, tc.age, got, tc.want)
			}
		})
	}
}

func TestBuildPruneStateRecordsAge(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})

	pruneState, err := buildPruneState(context.Background(), 24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	if pruneState.Age != 24*time.Hour {
		t.Errorf("Age = %v, want the prune threshold carried for image retention", pruneState.Age)
	}

	// The threshold is carried even when the snapshot fails, so a caller that
	// reports the error still sees the age it asked for.
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		ListSandboxesFn: func(_ context.Context, _ map[string]string) ([]msb.SandboxHandle, error) {
			return nil, errBoom
		},
	})
	pruneState, err = buildPruneState(context.Background(), 7*24*time.Hour)
	if !errors.Is(err, errBoom) {
		t.Fatalf("buildPruneState error = %v, want %v", err, errBoom)
	}
	if pruneState.Age != 7*24*time.Hour {
		t.Errorf("Age on the error return = %v, want the prune threshold", pruneState.Age)
	}
}

func TestBuildPruneState_SkipsUnparseableName(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	client := &msbtest.MockMsbClient{
		Sandboxes: []msb.SandboxHandle{
			// Vm-prefixed but with no slug remainder -> must be skipped.
			&msbtest.MockSandboxHandle{
				Name_:      "agents-sandbox-vm-",
				Status_:    msb.SandboxStatusStopped,
				UpdatedAt_: time.Now().Add(-15 * 24 * time.Hour),
			},
		},
	}
	msbtest.WithMsbMock(t, client)
	pruneState, err := buildPruneState(context.Background(), 7*24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	if len(pruneState.ToPrune)+len(pruneState.ToKeep) != 0 {
		t.Errorf("unparseable sandbox must not appear in PruneState, got %v", pruneState)
	}
}

func TestBuildPruneState_ListError(t *testing.T) {
	client := &msbtest.MockMsbClient{
		ListSandboxesFn: func(_ context.Context, _ map[string]string) ([]msb.SandboxHandle, error) {
			return nil, errBoom
		},
	}
	msbtest.WithMsbMock(t, client)
	_, err := buildPruneState(context.Background(), time.Hour)
	if err == nil {
		t.Fatal("expected error from ListSandboxes")
	}
}

// TestNoteIdentityPrefersLabelsOverName pins that a sandbox carrying the
// launcher's identity labels is classified from them, not from its name: the
// name below parses to a different slug and agent.
func TestNoteIdentityPrefersLabelsOverName(t *testing.T) {
	handle := &msbtest.MockSandboxHandle{
		Name_: "unparseable-name",
		Cfg: &msb.SandboxConfig{Labels: map[string]string{
			naming.LabelType:  naming.SandboxTypeProject,
			naming.LabelSlug:  "labeled-1mjusbm3wikhb0",
			naming.LabelAgent: "opencode",
		}},
	}
	want := naming.ArtifactInfo{Slug: "labeled-1mjusbm3wikhb0", Agent: "opencode"}
	if got := noteIdentity(handle); got != want {
		t.Errorf("noteIdentity() = %+v, want %+v", got, want)
	}
}

// TestNoteIdentityFallsBackOnConfigError pins that a config read error wins over
// a populated config: a handle that returns both labels and an error must use
// the name heuristic, not the labels.
func TestNoteIdentityFallsBackOnConfigError(t *testing.T) {
	handle := &msbtest.MockSandboxHandle{
		Name_: "unparseable-name",
		Cfg: &msb.SandboxConfig{Labels: map[string]string{
			naming.LabelType:  naming.SandboxTypeProject,
			naming.LabelSlug:  "labeled-1mjusbm3wikhb0",
			naming.LabelAgent: "opencode",
		}},
		ConfigErr: errBoom,
	}
	want := naming.SandboxIdentity(handle.Name(), nil)
	if got := noteIdentity(handle); got != want {
		t.Errorf("noteIdentity() = %+v, want the name-derived %+v", got, want)
	}
}

// TestKeySetReturnsNilForNoKeys pins keySet's nil-for-empty contract: a caller
// assigns the result straight into PruneState.RetainKeys, where nil is the
// "retain nothing" signal, so an empty input must not yield an empty map.
func TestKeySetReturnsNilForNoKeys(t *testing.T) {
	if got := keySet(nil); got != nil {
		t.Errorf("keySet(nil) = %v, want nil", got)
	}
	if got := keySet([]state.Key{}); got != nil {
		t.Errorf("keySet(empty) = %v, want nil", got)
	}

	keys := []state.Key{{Slug: "slug-1", Agent: "opencode"}}
	got := keySet(keys)
	if len(got) != 1 {
		t.Fatalf("keySet(%v) has %d entries, want 1", keys, len(got))
	}
	if _, ok := got[keys[0]]; !ok {
		t.Errorf("keySet(%v) = %v, want it to index the key", keys, got)
	}
}

// TestBuildPruneStateContinuesPastSkippedEntries pins that the loop keeps
// processing after an unparseable name and a task sandbox: a stale project VM
// after them must still be scheduled.
func TestBuildPruneStateContinuesPastSkippedEntries(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stale := &msbtest.MockSandboxHandle{
		Name_:      "agents-sandbox-vm-proj-1mjusbm3wikhb0",
		Status_:    msb.SandboxStatusStopped,
		UpdatedAt_: time.Now().Add(-15 * 24 * time.Hour),
	}
	client := &msbtest.MockMsbClient{Sandboxes: []msb.SandboxHandle{
		&msbtest.MockSandboxHandle{
			Name_:      "agents-sandbox-vm-",
			Status_:    msb.SandboxStatusStopped,
			UpdatedAt_: time.Now(),
		},
		&msbtest.MockSandboxHandle{
			Name_:      "agents-sandbox-task-fill-1mjusbm3wikhb0-opencode-1729",
			Status_:    msb.SandboxStatusStopped,
			UpdatedAt_: time.Now(),
		},
		stale,
	}}
	msbtest.WithMsbMock(t, client)

	pruneState, err := buildPruneState(context.Background(), 7*24*time.Hour)
	if err != nil {
		t.Fatalf("buildPruneState: %v", err)
	}
	if len(pruneState.ToPrune) != 1 {
		t.Fatalf("ToPrune = %v, want only the stale project VM", pruneState.ToPrune)
	}
	if _, ok := pruneState.ToPrune[state.Key{Slug: "proj-1mjusbm3wikhb0"}]; !ok {
		t.Errorf("stale VM missing from ToPrune: %v", pruneState.ToPrune)
	}
}

// TestPruneStateKeeping pins how the sandbox phase hands a VM it left in place
// to the later phases: its key is retained beside the invocation's own, so its
// images survive and the native image-data prune is deferred, and its listed
// reference counts as referenced. The snapshot it was derived from is unchanged.
func TestPruneStateKeeping(t *testing.T) {
	currentKey := state.Key{Slug: "current", Agent: "opencode"}
	inUseKey := state.Key{Slug: "busy", Agent: "opencode"}
	busy := &msbtest.MockSandboxHandle{Name_: "busy", Image_: "agents-sandbox/runner-busy@sha256:abc"}
	snapshot := PruneState{
		Age:        time.Hour,
		ToKeep:     map[state.Key]msb.SandboxHandle{},
		RetainKeys: keySet([]state.Key{currentKey}),
	}

	kept := snapshot.keeping(map[state.Key]msb.SandboxHandle{inUseKey: busy})

	for _, key := range []state.Key{currentKey, inUseKey} {
		if !kept.keepsVolume(key) {
			t.Errorf("key %v is not retained", key)
		}
	}
	if _, referenced := referencedImages(kept.ToKeep)[busy.Image_]; !referenced {
		t.Error("the listed VM's image is not referenced by a kept sandbox")
	}
	if _, leaked := snapshot.RetainKeys[inUseKey]; leaked || len(snapshot.ToKeep) != 0 {
		t.Error("keeping changed the snapshot it was derived from")
	}
	if kept.Age != snapshot.Age {
		t.Errorf("Age = %v, want the snapshot's %v", kept.Age, snapshot.Age)
	}
	if none := (PruneState{}).keeping(nil); !none.allowsNativeImagePrune() {
		t.Error("keeping nothing deferred the native image-data prune")
	}
}

// TestPruneStateWithoutVMRetirement pins the rule for a command that removes no
// VM: no key is retired, so a stale VM's listed reference counts as referenced
// and nothing of its key is reclaimed for retirement. The invocation's own
// retained keys survive, which keeps the native image-data prune deferred; a
// state that retains none still allows it; and the snapshot it was derived from
// is unchanged.
func TestPruneStateWithoutVMRetirement(t *testing.T) {
	staleKey := state.Key{Slug: "stale", Agent: "opencode"}
	keptKey := state.Key{Slug: "live", Agent: "opencode"}
	retainedKey := state.Key{Slug: "current", Agent: "opencode"}
	stale := &msbtest.MockSandboxHandle{Name_: "stale", Image_: "agents-sandbox/runner-stale@sha256:abc"}
	snapshot := PruneState{
		Age:        time.Hour,
		ToPrune:    map[state.Key]msb.SandboxHandle{staleKey: stale},
		ToKeep:     map[state.Key]msb.SandboxHandle{keptKey: &msbtest.MockSandboxHandle{Name_: "live"}},
		RetainKeys: keySet([]state.Key{retainedKey}),
	}

	retaining := snapshot.WithoutVMRetirement()

	if retaining.retires(staleKey) {
		t.Error("a stale VM is retired by a command that removes no VM")
	}
	if _, referenced := referencedImages(retaining.ToKeep)[stale.Image_]; !referenced {
		t.Error("the stale VM's image is not referenced by a kept sandbox")
	}
	if _, kept := retaining.ToKeep[keptKey]; !kept {
		t.Error("a kept VM's key was dropped")
	}
	if _, retained := retaining.RetainKeys[retainedKey]; !retained {
		t.Error("the invocation's retained key was dropped")
	}
	if retaining.allowsNativeImagePrune() {
		t.Error("a retained key must still defer the native image-data prune")
	}
	retentionless := snapshot
	retentionless.RetainKeys = nil
	if !retentionless.WithoutVMRetirement().allowsNativeImagePrune() {
		t.Error("no key is retained, so the native image-data prune must still run")
	}
	if _, still := snapshot.ToPrune[staleKey]; !still || len(snapshot.ToKeep) != 1 {
		t.Error("withoutVMRetirement changed the snapshot it was derived from")
	}
	if retaining.Age != snapshot.Age {
		t.Errorf("Age = %v, want the snapshot's %v", retaining.Age, snapshot.Age)
	}
}

func TestPruneStatePendingImageQueries(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode"}
	fresh := time.Now()
	old := fresh.Add(-2 * time.Hour)
	pending := state.PendingImage{Status: state.PendingImageStatusBuilding, CreatedAt: fresh}

	t.Run("hasLivePendingImage checks every marker", func(t *testing.T) {
		if (PruneState{Age: time.Hour}).hasLivePendingImage() {
			t.Error("hasLivePendingImage(empty) = true, want false")
		}
		if (PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{key: {CreatedAt: old}}}).hasLivePendingImage() {
			t.Error("hasLivePendingImage(expired) = true, want false")
		}
		if !(PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{key: pending}}).hasLivePendingImage() {
			t.Error("hasLivePendingImage(live) = false, want true")
		}
	})

	t.Run("hasLiveBuildingPendingImage needs live building status", func(t *testing.T) {
		cases := []struct {
			name     string
			pending  state.PendingImage
			wantLive bool
		}{
			{name: "live building", pending: pending, wantLive: true},
			{
				name:     "expired building",
				pending:  state.PendingImage{Status: state.PendingImageStatusBuilding, CreatedAt: old},
				wantLive: false,
			},
			{
				name:     "live built",
				pending:  state.PendingImage{Status: state.PendingImageStatusBuilt, CreatedAt: fresh},
				wantLive: false,
			},
		}
		for _, tc := range cases {
			got := (PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{key: tc.pending}}).hasLiveBuildingPendingImage()
			if got != tc.wantLive {
				t.Errorf("%s: hasLiveBuildingPendingImage = %v, want %v", tc.name, got, tc.wantLive)
			}
		}
	})
}

func TestPruneStateTreatsHeldJobLockAsLive(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode"}
	old := time.Now().Add(-2 * time.Hour)
	building := state.PendingImage{Status: state.PendingImageStatusBuilding, CreatedAt: old}
	built := state.PendingImage{Status: state.PendingImageStatusBuilt, Ref: "pending-ref", CreatedAt: old}

	withLiveJob := PruneState{
		Age:           time.Hour,
		PendingImages: map[state.Key]state.PendingImage{key: building},
		LiveJobKeys:   map[state.Key]struct{}{key: {}},
	}
	if !withLiveJob.hasLivePendingImage() {
		t.Error("hasLivePendingImage = false, want true while a job lock is held")
	}
	if !withLiveJob.hasLiveBuildingPendingImage() {
		t.Error("hasLiveBuildingPendingImage = false, want true for an expired building marker with a live job")
	}
	if !withLiveJob.keepsPendingImage("any-ref", key) {
		t.Error("keepsPendingImage = false, want true for an expired building marker with a live job")
	}
	if withLiveJob.allowsNativeImagePrune() {
		t.Error("allowsNativeImagePrune = true, want false while a job lock is held")
	}

	builtWithLiveJob := PruneState{
		Age:           time.Hour,
		PendingImages: map[state.Key]state.PendingImage{key: built},
		LiveJobKeys:   map[state.Key]struct{}{key: {}},
	}
	if !builtWithLiveJob.hasLivePendingImage() {
		t.Error("hasLivePendingImage = false, want true for an expired built marker with a live job")
	}
	if !builtWithLiveJob.hasLiveBuildingPendingImage() {
		t.Error("hasLiveBuildingPendingImage = false, want true while a background-job lock is held")
	}
	if !builtWithLiveJob.keepsPendingImage("pending-ref", key) {
		t.Error("keepsPendingImage = false, want true for an expired built marker with a live job")
	}
	if builtWithLiveJob.allowsNativeImagePrune() {
		t.Error("allowsNativeImagePrune = true, want false for an expired built marker with a live job")
	}

	loadedWithLiveJob := PruneState{
		Age: time.Hour,
		PendingImages: map[state.Key]state.PendingImage{
			key: {Status: state.PendingImageStatusLoaded, Ref: "loaded-ref", CreatedAt: old},
		},
		LiveJobKeys: map[state.Key]struct{}{key: {}},
	}
	if !loadedWithLiveJob.hasLiveBuildingPendingImage() {
		t.Error("hasLiveBuildingPendingImage = false, want true for a loaded marker with a live job")
	}
	if (PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{key: built}}).hasLiveBuildingPendingImage() {
		t.Error("hasLiveBuildingPendingImage = true, want false for a built marker with no held lock")
	}
}

func TestKeepsPendingImageTable(t *testing.T) {
	live := time.Now()
	old := live.Add(-2 * time.Hour)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	otherKey := state.Key{Slug: "other", Agent: "opencode"}
	cases := []struct {
		name       string
		pruneState PruneState
		ref        string
		key        state.Key
		want       bool
	}{
		{
			name: "live building marker retains any ref of its key",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				key: {Status: state.PendingImageStatusBuilding, CreatedAt: live},
			}},
			ref: "anything", key: key, want: true,
		},
		{
			name: "expired building marker retains nothing",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				key: {Status: state.PendingImageStatusBuilding, CreatedAt: old},
			}},
			ref: "anything", key: key, want: false,
		},
		{
			name: "live built marker retains its own ref across keys",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				key: {Status: state.PendingImageStatusBuilt, Ref: "pending-ref", CreatedAt: live},
			}},
			ref: "pending-ref", key: otherKey, want: true,
		},
		{
			name: "live loaded marker retains its own ref",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				key: {Status: state.PendingImageStatusLoaded, Ref: "loaded-ref", CreatedAt: live},
			}},
			ref: "loaded-ref", key: otherKey, want: true,
		},
		{
			name: "live built marker retains its reused ref",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				key: {Status: state.PendingImageStatusBuilt, ReusedRef: "reused-ref", CreatedAt: live},
			}},
			ref: "reused-ref", key: otherKey, want: true,
		},
		{
			name: "live loaded marker retains its reused ref",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				key: {
					Status:    state.PendingImageStatusLoaded,
					Ref:       "loaded-ref",
					ReusedRef: "reused-ref",
					CreatedAt: live,
				},
			}},
			ref: "reused-ref", key: otherKey, want: true,
		},
		{
			name: "expired built marker with matching reused ref does not retain",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				key: {Status: state.PendingImageStatusBuilt, ReusedRef: "reused-ref", CreatedAt: old},
			}},
			ref: "reused-ref", key: key, want: false,
		},
		{
			name: "live built marker with mismatched reused ref does not retain",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				key: {
					Status:    state.PendingImageStatusBuilt,
					Ref:       "pending-ref",
					ReusedRef: "other-reused-ref",
					CreatedAt: live,
				},
			}},
			ref: "reused-ref", key: key, want: false,
		},
		{
			name: "live built marker with empty reused ref does not match empty ref",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				key: {Status: state.PendingImageStatusBuilt, ReusedRef: "", CreatedAt: live},
			}},
			ref: "", key: key, want: false,
		},
		{
			name: "expired built marker with matching ref does not retain",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				key: {Status: state.PendingImageStatusBuilt, Ref: "pending-ref", CreatedAt: old},
			}},
			ref: "pending-ref", key: key, want: false,
		},
		{
			name: "unknown-status marker sorted before later match does not stop search",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				{Slug: "a", Agent: "opencode"}: {Status: "other", Ref: "target", CreatedAt: live},
				{Slug: "z", Agent: "opencode"}: {Status: state.PendingImageStatusBuilt, Ref: "target", CreatedAt: live},
			}},
			ref: "target", key: key, want: true,
		},
		{
			name: "unknown-status live marker with matching ref does not retain",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				key: {Status: "other", Ref: "target", CreatedAt: live},
			}},
			ref: "target", key: key, want: false,
		},
		{
			name: "live built marker with different ref does not retain",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				key: {Status: state.PendingImageStatusBuilt, Ref: "pending-ref", CreatedAt: live},
			}},
			ref: "other-ref", key: key, want: false,
		},
		{
			name: "live built marker with empty ref does not match empty ref",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				key: {Status: state.PendingImageStatusBuilt, Ref: "", CreatedAt: live},
			}},
			ref: "", key: key, want: false,
		},
		{
			name: "live marker with unknown status is skipped while another retains",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				key:                     {Status: "other", Ref: "target", CreatedAt: live},
				otherKey:                {Status: state.PendingImageStatusBuilt, Ref: "target", CreatedAt: live},
				{Slug: "z", Agent: "a"}: {Status: state.PendingImageStatusLoaded, Ref: "target", CreatedAt: live},
			}},
			ref: "target", key: key, want: true,
		},
		{
			name: "expired first marker skipped while later live marker retains",
			pruneState: PruneState{Age: time.Hour, PendingImages: map[state.Key]state.PendingImage{
				{Slug: "a", Agent: "opencode"}: {Status: state.PendingImageStatusBuilt, Ref: "target", CreatedAt: old},
				{Slug: "z", Agent: "opencode"}: {Status: state.PendingImageStatusBuilt, Ref: "target", CreatedAt: live},
			}},
			ref: "target", key: key, want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.pruneState.keepsPendingImage(tc.ref, tc.key); got != tc.want {
				t.Errorf("keepsPendingImage(%q, %+v) = %v, want %v", tc.ref, tc.key, got, tc.want)
			}
		})
	}
}

func TestClearExpiredPendingImagesCollectsAllErrorsAndSkipsLive(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	live := time.Now()
	old := live.Add(-2 * time.Hour)
	liveKey := state.Key{Slug: "0live", Agent: "opencode"}
	oldKeys := []state.Key{
		{Slug: "a", Agent: "opencode"},
		{Slug: "b", Agent: "opencode"},
	}
	setup := func(t *testing.T) PruneState {
		t.Helper()
		configpathstest.WithMockConfigPaths(t)
		for _, key := range oldKeys {
			if err := state.WritePendingImage(key, state.PendingImage{
				Status: state.PendingImageStatusBuilt, CreatedAt: old,
			}); err != nil {
				t.Fatalf("WritePendingImage(%+v): %v", key, err)
			}
		}
		if err := state.WritePendingImage(liveKey, state.PendingImage{
			Status: state.PendingImageStatusBuilt, CreatedAt: live,
		}); err != nil {
			t.Fatalf("WritePendingImage(live): %v", err)
		}
		return PruneState{
			Age: time.Hour,
			PendingImages: map[state.Key]state.PendingImage{
				liveKey:    {Status: state.PendingImageStatusBuilt, CreatedAt: live},
				oldKeys[0]: {Status: state.PendingImageStatusBuilt, CreatedAt: old},
				oldKeys[1]: {Status: state.PendingImageStatusBuilt, CreatedAt: old},
			},
		}
	}

	t.Run("success clears expired and leaves live", func(t *testing.T) {
		pruneState := setup(t)
		if errs := pruneState.clearExpiredPendingImages(); len(errs) != 0 {
			t.Fatalf("clearExpiredPendingImages() = %v, want no errors", errs)
		}
		for _, key := range oldKeys {
			if _, err := state.ReadPendingImage(key); !errors.Is(err, state.ErrPendingImageNotFound) {
				t.Errorf("expired marker %+v still present: %v", key, err)
			}
		}
		if _, err := state.ReadPendingImage(liveKey); err != nil {
			t.Errorf("live marker was cleared: %v", err)
		}
		for _, key := range oldKeys {
			release, acquired, err := state.TryAcquirePendingImageJobLock(key)
			if err != nil || !acquired {
				t.Errorf("TryAcquirePendingImageJobLock(%+v) after clear = (acquired %v, %v), want released lock",
					key, acquired, err)
				continue
			}
			release()
		}
	})

	t.Run("leaves a live background job marker untouched", func(t *testing.T) {
		pruneState := setup(t)
		liveJob := state.PendingImage{
			Status:    state.PendingImageStatusBuilding,
			CreatedAt: live,
		}
		if err := state.WritePendingImage(oldKeys[0], liveJob); err != nil {
			t.Fatalf("WritePendingImage(liveJob): %v", err)
		}
		release, acquired, err := state.TryAcquirePendingImageJobLock(oldKeys[0])
		if err != nil || !acquired {
			t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
		}
		if errs := pruneState.clearExpiredPendingImages(); len(errs) != 0 {
			t.Fatalf("clearExpiredPendingImages() = %v, want no errors", errs)
		}
		got, err := state.ReadPendingImage(oldKeys[0])
		if err != nil {
			t.Fatalf("ReadPendingImage(liveJob): %v", err)
		}
		if got.Status != liveJob.Status {
			t.Errorf("live job marker = %+v, want %+v left intact", got, liveJob)
		}
		if _, err := state.ReadPendingImage(oldKeys[1]); !errors.Is(err, state.ErrPendingImageNotFound) {
			t.Errorf("expired marker without live job still present: %v", err)
		}
		release()
		pruneState = setup(t)
		if errs := pruneState.clearExpiredPendingImages(); len(errs) != 0 {
			t.Fatalf("clearExpiredPendingImages(after release) = %v, want no errors", errs)
		}
		if _, err := state.ReadPendingImage(oldKeys[0]); !errors.Is(err, state.ErrPendingImageNotFound) {
			t.Errorf("marker after job release = %v, want cleared", err)
		}
	})

	t.Run("collects every clear error", func(t *testing.T) {
		pruneState := setup(t)
		removeErr := errors.New("remove boom")
		calls := 0
		restore := state.OverridePendingImageRemoveForTest(func(string) error {
			calls++
			return removeErr
		})
		defer restore()
		errs := pruneState.clearExpiredPendingImages()
		if len(errs) != 2 {
			t.Fatalf("clearExpiredPendingImages() returned %d errors, want 2: %v", len(errs), errs)
		}
		if calls != 2 {
			t.Errorf("remove calls = %d, want 2 expired markers", calls)
		}
		for _, err := range errs {
			if !errors.Is(err, removeErr) {
				t.Errorf("error = %v, want %v", err, removeErr)
			}
		}
	})
}

func TestClearExpiredPendingImagesSkipsLiveProbeAndContinuesAfterLockError(t *testing.T) {
	t.Run("live marker skips job lock probe", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "live-broken", Agent: "opencode"}
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusBuilt, CreatedAt: time.Now(),
		}); err != nil {
			t.Fatalf("WritePendingImage: %v", err)
		}
		lockDir := state.ProjectVMLockDir(key)
		if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lockDir, []byte("not a dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		pruneState := PruneState{
			Age: time.Hour,
			PendingImages: map[state.Key]state.PendingImage{
				key: {Status: state.PendingImageStatusBuilt, CreatedAt: time.Now()},
			},
		}
		if errs := pruneState.clearExpiredPendingImages(); len(errs) != 0 {
			t.Fatalf("clearExpiredPendingImages() = %v, want the live marker skipped before any lock probe", errs)
		}
		if _, err := state.ReadPendingImage(key); err != nil {
			t.Errorf("live marker was cleared: %v", err)
		}
	})

	t.Run("lock error on one key still clears remaining expired markers", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		bad := state.Key{Slug: "a-bad", Agent: "opencode"}
		good := state.Key{Slug: "z-good", Agent: "opencode"}
		old := time.Now().Add(-2 * time.Hour)
		if err := state.WritePendingImage(good, state.PendingImage{
			Status: state.PendingImageStatusBuilt, CreatedAt: old,
		}); err != nil {
			t.Fatalf("WritePendingImage(good): %v", err)
		}
		lockDir := state.ProjectVMLockDir(bad)
		if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lockDir, []byte("not a dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		pruneState := PruneState{
			Age: time.Hour,
			PendingImages: map[state.Key]state.PendingImage{
				bad:  {Status: state.PendingImageStatusBuilt, CreatedAt: old},
				good: {Status: state.PendingImageStatusBuilt, CreatedAt: old},
			},
		}
		errs := pruneState.clearExpiredPendingImages()
		if len(errs) != 1 {
			t.Fatalf("clearExpiredPendingImages() = %v, want one lock error", errs)
		}
		if _, err := state.ReadPendingImage(good); !errors.Is(err, state.ErrPendingImageNotFound) {
			t.Errorf("ReadPendingImage(good) = %v, want cleared after earlier key's lock error", err)
		}
	})
}

func TestClearExpiredPendingImagesPreservesFreshReplacement(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "replaced", Agent: "opencode"}
	now := time.Now()
	if err := state.WritePendingImage(key, state.PendingImage{
		Status: state.PendingImageStatusBuilt, Ref: "fresh-ref", CreatedAt: now,
	}); err != nil {
		t.Fatalf("WritePendingImage replacement: %v", err)
	}
	pruneState := PruneState{
		Age: time.Hour,
		PendingImages: map[state.Key]state.PendingImage{
			key: {Status: state.PendingImageStatusBuilt, Ref: "old-ref", CreatedAt: now.Add(-2 * time.Hour)},
		},
	}
	if errs := pruneState.clearExpiredPendingImages(); len(errs) != 0 {
		t.Fatalf("clearExpiredPendingImages() = %v, want no errors", errs)
	}
	got, err := state.ReadPendingImage(key)
	if err != nil {
		t.Fatalf("ReadPendingImage: %v, want fresh replacement preserved", err)
	}
	if got.Ref != "fresh-ref" {
		t.Errorf("marker Ref = %q, want fresh-ref preserved", got.Ref)
	}
}

func TestSortedPendingImageKeysOrdersSameSlugByAgent(t *testing.T) {
	keys := sortedPendingImageKeys(map[state.Key]state.PendingImage{
		{Slug: "proj", Agent: "pi"}:    {},
		{Slug: "proj", Agent: "codex"}: {},
		{Slug: "alpha", Agent: "pi"}:   {},
	})
	want := []state.Key{
		{Slug: "alpha", Agent: "pi"},
		{Slug: "proj", Agent: "codex"},
		{Slug: "proj", Agent: "pi"},
	}
	if len(keys) != len(want) {
		t.Fatalf("sortedPendingImageKeys = %v, want %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Errorf("sortedPendingImageKeys[%d] = %+v, want %+v", i, keys[i], want[i])
		}
	}
	if got := comparePendingImageKeys(
		state.Key{Slug: "alpha", Agent: "pi"},
		state.Key{Slug: "proj", Agent: "pi"},
	); got >= 0 {
		t.Errorf("comparePendingImageKeys(alpha, proj) = %d, want negative by slug", got)
	}
	if got := comparePendingImageKeys(
		state.Key{Slug: "proj", Agent: "codex"},
		state.Key{Slug: "proj", Agent: "pi"},
	); got >= 0 {
		t.Errorf("comparePendingImageKeys(codex, pi) = %d, want negative by agent", got)
	}
}

func TestBuildPruneStatePropagatesPendingImageError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
	path := state.PendingImagePath(key)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir marker dir: %v", err)
	}
	if err := os.WriteFile(path, []byte("status: [\n"), 0o600); err != nil {
		t.Fatalf("write corrupt marker: %v", err)
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})

	if _, err := buildPruneState(context.Background(), 24*time.Hour); err == nil {
		t.Fatal("buildPruneState error = nil, want pending-image load error")
	}
}

func TestClearExpiredPendingImageLeaveOfferedVersionsUntouched(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "upgrade-expired", Agent: "opencode"}
	if err := state.WithHomeState(key, func(hs *state.HomeState, _ bool) (bool, error) {
		hs.OfferedVersions = []string{"1.5.0", "2.0.0"}
		return true, nil
	}); err != nil {
		t.Fatalf("seed HomeState: %v", err)
	}
	// A marker written before trigger was dropped still carries the legacy
	// trigger field; expiry clears it without touching offered state.
	markerPath := state.PendingImagePath(key)
	if err := os.MkdirAll(filepath.Dir(markerPath), 0o700); err != nil {
		t.Fatalf("mkdir marker dir: %v", err)
	}
	if err := os.WriteFile(markerPath, []byte(
		"schema: 1\nstatus: building\ntrigger: upgrade\nagent_version: \"2.0.0\"\ncreated_at: "+
			time.Now().UTC().Add(-2*time.Hour).Format(time.RFC3339Nano)+"\n",
	), 0o600); err != nil {
		t.Fatalf("write expired marker: %v", err)
	}
	pending := state.PendingImage{
		Status: state.PendingImageStatusBuilding, AgentVersion: "2.0.0",
		CreatedAt: time.Now().Add(-2 * time.Hour),
	}
	pruneState := PruneState{
		Age:           time.Hour,
		PendingImages: map[state.Key]state.PendingImage{key: pending},
	}
	if errs := pruneState.clearExpiredPendingImages(); len(errs) != 0 {
		t.Fatalf("clearExpiredPendingImages() = %v, want no errors", errs)
	}
	hs, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !hs.Offered("2.0.0") || !hs.Offered("1.5.0") {
		t.Errorf("OfferedVersions = %v, want offered versions untouched", hs.OfferedVersions)
	}
	if _, err := state.ReadPendingImage(key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("ReadPendingImage = %v, want expired marker cleared", err)
	}
}

func TestClearExpiredPendingImageKeepsLiveJobMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "upgrade-live", Agent: "opencode"}
	if err := state.WithHomeState(key, func(hs *state.HomeState, _ bool) (bool, error) {
		hs.OfferedVersions = []string{"2.0.0"}
		return true, nil
	}); err != nil {
		t.Fatalf("seed HomeState: %v", err)
	}
	releaseJob, acquired, err := state.TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	pending := state.PendingImage{
		Status:       state.PendingImageStatusBuilding,
		AgentVersion: "2.0.0", CreatedAt: time.Now().Add(-2 * time.Hour),
	}
	if err := state.WritePendingImage(key, pending); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	pruneState := PruneState{
		Age:           time.Hour,
		PendingImages: map[state.Key]state.PendingImage{key: pending},
	}
	if errs := pruneState.clearExpiredPendingImages(); len(errs) != 0 {
		t.Fatalf("clearExpiredPendingImages() = %v, want no errors", errs)
	}
	if got, err := state.ReadPendingImage(key); err != nil || got.Status != pending.Status {
		t.Errorf("ReadPendingImage = (%+v, %v), want live job's marker preserved", got, err)
	}
	hs, err := state.ReadState(key)
	if err != nil || !hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v (err %v), want offered version untouched", hs.OfferedVersions, err)
	}
	releaseJob()
}

func TestClearExpiredPendingImageLockError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "lock-error", Agent: "opencode"}
	lockDir := state.ProjectVMLockDir(key)
	if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
		t.Fatalf("mkdir lock parent: %v", err)
	}
	if err := os.WriteFile(lockDir, []byte("not a dir"), 0o600); err != nil {
		t.Fatalf("write lock dir file: %v", err)
	}
	pending := state.PendingImage{
		Status: state.PendingImageStatusBuilding, CreatedAt: time.Now().Add(-2 * time.Hour),
	}
	pruneState := PruneState{
		Age:           time.Hour,
		PendingImages: map[state.Key]state.PendingImage{key: pending},
	}
	errs := pruneState.clearExpiredPendingImages()
	if len(errs) != 1 {
		t.Fatalf("clearExpiredPendingImages() = %v, want one lock error", errs)
	}
}

func TestBuildPruneStatePropagatesPendingImageJobLockError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode"}
	if err := state.WritePendingImage(key, state.PendingImage{
		Status: state.PendingImageStatusBuilt, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	lockDir := state.ProjectVMLockDir(key)
	if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
		t.Fatalf("mkdir lock parent: %v", err)
	}
	if err := os.WriteFile(lockDir, []byte("not a dir"), 0o600); err != nil {
		t.Fatalf("write lock dir file: %v", err)
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})

	if _, err := buildPruneState(context.Background(), 24*time.Hour); err == nil {
		t.Fatal("buildPruneState error = nil, want pending-image job lock error")
	}
}

func TestPendingImageJobProbeKeysIncludesLockWithoutMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	lockOnly := state.Key{Slug: "proj", Agent: "pi"}
	release, acquired, err := state.TryAcquirePendingImageJobLock(lockOnly)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	defer release()
	markerOnly := state.Key{Slug: "proj", Agent: "opencode"}

	keys, err := pendingImageJobProbeKeys(map[state.Key]state.PendingImage{
		markerOnly: {Status: state.PendingImageStatusBuilding, CreatedAt: time.Now()},
	})
	if err != nil {
		t.Fatalf("pendingImageJobProbeKeys: %v", err)
	}
	if len(keys) != 2 || keys[0] != markerOnly || keys[1] != lockOnly {
		t.Fatalf("pendingImageJobProbeKeys = %v, want [%v %v]", keys, markerOnly, lockOnly)
	}
	live, err := state.LivePendingImageJobKeys(keys)
	if err != nil {
		t.Fatalf("LivePendingImageJobKeys: %v", err)
	}
	if _, ok := live[lockOnly]; !ok {
		t.Errorf("live keys = %v, want lock-only key %v reported held", live, lockOnly)
	}
}

func TestBuildPruneStatePropagatesPendingImageLockEnumerationError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	root := filepath.Dir(filepath.Dir(state.KeyDir(state.Key{Slug: "proj", Agent: "opencode"})))
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("mkdir state root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "locks"), []byte("not a dir"), 0o600); err != nil {
		t.Fatalf("write locks file: %v", err)
	}
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	if _, err := buildPruneState(context.Background(), 24*time.Hour); err == nil {
		t.Fatal("buildPruneState error = nil, want lock enumeration error")
	}
}

func TestMarkerlessLiveJobKeyProtectsAsBuilding(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode"}
	pruneState := PruneState{
		Age:           time.Hour,
		PendingImages: map[state.Key]state.PendingImage{},
		LiveJobKeys:   map[state.Key]struct{}{key: {}},
	}
	if !pruneState.hasLiveBuildingPendingImage() {
		t.Error("hasLiveBuildingPendingImage = false, want true for a markerless live job lock")
	}
	if !pruneState.keepsPendingImage("any-ref", key) {
		t.Error("keepsPendingImage = false, want true for a markerless live job lock")
	}
}
