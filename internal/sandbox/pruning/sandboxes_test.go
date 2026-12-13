package pruning

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func stoppedHandle(name string) *msbtest.MockSandboxHandle {
	return &msbtest.MockSandboxHandle{
		Name_:      name,
		Status_:    msb.SandboxStatusStopped,
		UpdatedAt_: time.Now().Add(-15 * 24 * time.Hour),
	}
}

// withLiveSandboxes installs an msb mock whose runtime holds handles, so the
// fresh lookup a prune makes under the project-VM lock finds them, on a mocked
// state root for the lock files.
func withLiveSandboxes(t *testing.T, handles ...msb.SandboxHandle) *msbtest.MockMsbClient {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	client := &msbtest.MockMsbClient{Sandboxes: handles}
	msbtest.WithMsbMock(t, client)
	return client
}

func TestRenderSandboxReport(t *testing.T) {
	ui := &termiotest.Mock{}
	RenderSandboxReport(ui, SandboxReport{
		VMsPruned: 1,
		Details: []StaleEntry{
			{Type: StaleTypeVM, Name: "agents-sandbox-vm-proj-1mjusbm3wikhb0", Slug: "proj-1mjusbm3wikhb0"},
		},
	}, false)
	if len(ui.OutCalls) != 1 || ui.OutCalls[0] != "Pruned 1 sandbox(es)" {
		t.Errorf("OutCalls = %v, want the summary", ui.OutCalls)
	}
	if len(ui.VerboseCalls) != 1 || !strings.Contains(ui.VerboseCalls[0], "agents-sandbox-vm-proj-1mjusbm3wikhb0") {
		t.Errorf("VerboseCalls = %v, want the detail line", ui.VerboseCalls)
	}

	empty := &termiotest.Mock{}
	RenderSandboxReport(empty, SandboxReport{}, true)
	if len(empty.OutCalls) != 1 || empty.OutCalls[0] != "dry-run: Would prune 0 sandbox(es)" {
		t.Errorf("OutCalls = %v, want the dry-run summary", empty.OutCalls)
	}
	if len(empty.VerboseCalls) != 0 {
		t.Errorf("VerboseCalls = %v, want none without details", empty.VerboseCalls)
	}
}

func TestPruneSandboxes(t *testing.T) {
	t.Run("removes inactive sandboxes by identity and skips running", func(t *testing.T) {
		stopped := stoppedHandle("agents-sandbox-vm-proj1-1mjusbm3wikhb0")
		running := &msbtest.MockSandboxHandle{
			Name_:      "agents-sandbox-vm-proj2-1mjusbm3wikhb0",
			Status_:    msb.SandboxStatusRunning,
			UpdatedAt_: time.Now().Add(-15 * 24 * time.Hour),
		}
		task := stoppedHandle("agents-sandbox-task-fill-proj")

		withLiveSandboxes(t, stopped, running, task)
		ui := &termiotest.Mock{}
		pruneState := PruneState{
			ToPrune: map[state.Key]msb.SandboxHandle{
				{Slug: "proj1-1mjusbm3wikhb0", Agent: ""}: stopped,
				{Slug: "proj2-1mjusbm3wikhb0", Agent: ""}: running,
				{Slug: "fill", Agent: ""}:                 task,
			},
		}
		r, err := PruneSandboxes(context.Background(), pruneState, false, ui)
		if err != nil {
			t.Fatalf("PruneSandboxes: %v", err)
		}
		if r.VMsPruned != 2 {
			t.Errorf("VMsPruned = %d, want 2 (stopped vm + task)", r.VMsPruned)
		}
		if !stopped.DidRemove() || !task.DidRemove() {
			t.Errorf(
				"inactive sandboxes not removed via handle: stopped=%v task=%v",
				stopped.DidRemove(),
				task.DidRemove(),
			)
		}
		if running.DidRemove() {
			t.Errorf("running sandbox was removed")
		}
	})

	t.Run("dry run counts but does not delete", func(t *testing.T) {
		stopped := stoppedHandle("agents-sandbox-vm-proj1-1mjusbm3wikhb0")
		withLiveSandboxes(t, stopped)
		ui := &termiotest.Mock{}
		r, err := PruneSandboxes(
			context.Background(),
			PruneState{ToPrune: map[state.Key]msb.SandboxHandle{{Slug: "proj1-1mjusbm3wikhb0", Agent: ""}: stopped}},
			true,
			ui,
		)
		if err != nil {
			t.Fatalf("PruneSandboxes: %v", err)
		}
		if r.VMsPruned != 1 {
			t.Errorf("VMsPruned = %d, want 1", r.VMsPruned)
		}
		if stopped.DidRemove() {
			t.Errorf("dry run removed a sandbox")
		}
	})

	t.Run("skips active, transitional, and unknown statuses", func(t *testing.T) {
		starting := &msbtest.MockSandboxHandle{
			Name_:   "agents-sandbox-vm-starting",
			Status_: msb.SandboxStatusStarting,
		}
		unknown := &msbtest.MockSandboxHandle{
			Name_:   "agents-sandbox-vm-unknown",
			Status_: msb.SandboxStatus("future-status"),
		}
		withLiveSandboxes(t, starting, unknown)
		ui := &termiotest.Mock{}
		pruneState := PruneState{ToPrune: map[state.Key]msb.SandboxHandle{
			{Slug: "starting", Agent: ""}: starting,
			{Slug: "unknown", Agent: ""}:  unknown,
		}}
		r, err := PruneSandboxes(context.Background(), pruneState, false, ui)
		if err != nil {
			t.Fatalf("PruneSandboxes: %v", err)
		}
		if r.VMsPruned != 0 || starting.DidRemove() || unknown.DidRemove() {
			t.Fatalf("protected statuses were pruned: report=%+v", r)
		}
	})

	t.Run("empty state prunes nothing", func(t *testing.T) {
		withLiveSandboxes(t)
		ui := &termiotest.Mock{}
		r, err := PruneSandboxes(context.Background(), PruneState{}, false, ui)
		if err != nil {
			t.Fatalf("PruneSandboxes: %v", err)
		}
		if r.VMsPruned != 0 {
			t.Errorf("VMsPruned = %d, want 0", r.VMsPruned)
		}
	})

	t.Run("continues past a sandbox removal error", func(t *testing.T) {
		failing := stoppedHandle("agents-sandbox-vm-proj1-1mjusbm3wikhb0")
		failing.RemoveErr = errors.New("boom")
		ok := stoppedHandle("agents-sandbox-vm-proj2-1mjusbm3wikhb0")

		withLiveSandboxes(t, failing, ok)
		ui := &termiotest.Mock{}
		pruneState := PruneState{
			ToPrune: map[state.Key]msb.SandboxHandle{
				{Slug: "proj1-1mjusbm3wikhb0", Agent: ""}: failing,
				{Slug: "proj2-1mjusbm3wikhb0", Agent: ""}: ok,
			},
		}
		r, err := PruneSandboxes(context.Background(), pruneState, false, ui)
		if err != nil {
			t.Fatalf("PruneSandboxes: %v", err)
		}
		if r.VMsPruned != 1 {
			t.Errorf("VMsPruned = %d, want 1 (failed one is skipped)", r.VMsPruned)
		}
		if !ok.DidRemove() {
			t.Errorf("expected the non-failing sandbox to be removed")
		}
		if len(ui.WarnCalls) != 1 {
			t.Errorf("WarnCalls = %v, want 1 warn about the failed removal", ui.WarnCalls)
		}
	})

	t.Run("skips replaced and already-gone sandboxes without warning", func(t *testing.T) {
		replaced := stoppedHandle("agents-sandbox-vm-proj1-1mjusbm3wikhb0")
		replaced.RemoveErr = &msbSdk.Error{Kind: msbSdk.ErrSandboxReplaced, Message: "replaced"}
		gone := stoppedHandle("agents-sandbox-vm-proj2-1mjusbm3wikhb0")
		gone.RemoveErr = &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "gone"}
		ok := stoppedHandle("agents-sandbox-vm-proj3-1mjusbm3wikhb0")

		withLiveSandboxes(t, replaced, gone, ok)
		ui := &termiotest.Mock{}
		pruneState := PruneState{
			ToPrune: map[state.Key]msb.SandboxHandle{
				{Slug: "proj1-1mjusbm3wikhb0", Agent: ""}: replaced,
				{Slug: "proj2-1mjusbm3wikhb0", Agent: ""}: gone,
				{Slug: "proj3-1mjusbm3wikhb0", Agent: ""}: ok,
			},
		}
		r, err := PruneSandboxes(context.Background(), pruneState, false, ui)
		if err != nil {
			t.Fatalf("PruneSandboxes: %v", err)
		}
		if r.VMsPruned != 1 {
			t.Errorf("VMsPruned = %d, want 1 (replaced and gone are skipped)", r.VMsPruned)
		}
		if !ok.DidRemove() {
			t.Errorf("expected the non-replaced sandbox to be removed")
		}
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none for replaced/gone skips", ui.WarnCalls)
		}
	})

	t.Run("prunes stopped task sandboxes carried in Tasks", func(t *testing.T) {
		task := stoppedHandle("agents-sandbox-task-fill-1mjusbm3wikhb0-opencode-1729")
		withLiveSandboxes(t, task)
		ui := &termiotest.Mock{}
		r, err := PruneSandboxes(
			context.Background(),
			PruneState{Tasks: []msb.SandboxHandle{task}},
			false,
			ui,
		)
		if err != nil {
			t.Fatalf("PruneSandboxes: %v", err)
		}
		if r.VMsPruned != 1 || !task.DidRemove() {
			t.Errorf("task sandbox not pruned: pruned=%d removed=%v", r.VMsPruned, task.DidRemove())
		}
	})
}

func TestPruneSandboxesVerboseAndDetails(t *testing.T) {
	replaced := stoppedHandle("agents-sandbox-vm-proj1-1mjusbm3wikhb0")
	replaced.RemoveErr = &msbSdk.Error{Kind: msbSdk.ErrSandboxReplaced, Message: "replaced"}
	ok := stoppedHandle("agents-sandbox-vm-proj2-1mjusbm3wikhb0")

	withLiveSandboxes(t, replaced, ok)
	ui := &termiotest.Mock{}
	pruneState := PruneState{ToPrune: map[state.Key]msb.SandboxHandle{
		{Slug: "proj1-1mjusbm3wikhb0"}: replaced,
		{Slug: "proj2-1mjusbm3wikhb0"}: ok,
	}}

	r, err := PruneSandboxes(context.Background(), pruneState, false, ui)
	if err != nil {
		t.Fatalf("PruneSandboxes: %v", err)
	}
	if len(ui.VerboseCalls) != 1 || !strings.Contains(ui.VerboseCalls[0], "was replaced by another sandbox") {
		t.Errorf("VerboseCalls = %v, want the replaced skip line", ui.VerboseCalls)
	}
	if len(r.Details) != 1 || r.Details[0].Name != ok.Name_ || r.Details[0].Slug != "proj2-1mjusbm3wikhb0" {
		t.Errorf("Details = %v, want the pruned sandbox entry", r.Details)
	}
}

// lockedVMName and lockedVMKey name the stale project VM the project-VM lock
// tests prune.
const lockedVMName = "agents-sandbox-vm-proj1-1mjusbm3wikhb0"

var lockedVMKey = state.Key{Slug: "proj1-1mjusbm3wikhb0", Agent: "opencode"}

// lockedVMState is a snapshot holding handle as the one stale project VM.
func lockedVMState(handle msb.SandboxHandle) PruneState {
	return PruneState{Age: 7 * 24 * time.Hour, ToPrune: map[state.Key]msb.SandboxHandle{lockedVMKey: handle}}
}

// pruneLockedVM prunes the snapshot holding handle, outside a dry run.
func pruneLockedVM(t *testing.T, handle msb.SandboxHandle, ui *termiotest.Mock) SandboxReport {
	t.Helper()
	report, err := PruneSandboxes(context.Background(), lockedVMState(handle), false, ui)
	if err != nil {
		t.Fatalf("PruneSandboxes: %v", err)
	}
	return report
}

// assertNothingPruned fails when the report counts a VM or snapshot was removed.
func assertNothingPruned(t *testing.T, report SandboxReport, snapshot *msbtest.MockSandboxHandle) {
	t.Helper()
	if report.VMsPruned != 0 || len(report.Details) != 0 {
		t.Errorf("report = %+v, want nothing pruned", report)
	}
	if snapshot.DidRemove() {
		t.Error("the skipped VM was removed")
	}
}

// assertLeftInPlace fails unless the locked VM's key is the only one left in place.
func assertLeftInPlace(t *testing.T, report SandboxReport) {
	t.Helper()
	if _, left := report.LeftInPlace[lockedVMKey]; !left || len(report.LeftInPlace) != 1 {
		t.Errorf("LeftInPlace = %v, want only the skipped VM's key", report.LeftInPlace)
	}
}

// TestPruneSandboxesUnderTheProjectVMLock pins the destroy guard: a stale
// project VM is removed only under the non-blocking exclusive project-VM lock,
// judged by its status read again under that lock, and through the handle the
// snapshot resolved. A VM a creation or a starter holds and one used again
// since the snapshot are kept as in use; one already gone is skipped. None is
// counted.
func TestPruneSandboxesUnderTheProjectVMLock(t *testing.T) {
	t.Run("removes a stale VM and releases the lock", func(t *testing.T) {
		snapshot := stoppedHandle(lockedVMName)
		withLiveSandboxes(t, snapshot)
		ui := &termiotest.Mock{}

		if report := pruneLockedVM(t, snapshot, ui); report.VMsPruned != 1 || !snapshot.DidRemove() {
			t.Fatalf("report = %+v, removed = %v; want the stale VM pruned", report, snapshot.DidRemove())
		}
		release, ok, err := state.TryProjectVMLock(lockedVMKey)
		if err != nil || !ok {
			t.Fatalf("project-VM lock after the prune = (ok %v, %v), want it released", ok, err)
		}
		release()
	})

	t.Run("skips a VM whose creation holds the lock", func(t *testing.T) {
		snapshot := stoppedHandle(lockedVMName)
		withLiveSandboxes(t, snapshot)
		release, err := state.AcquireProjectVMLock(lockedVMKey)
		if err != nil {
			t.Fatalf("AcquireProjectVMLock: %v", err)
		}
		defer release()
		ui := &termiotest.Mock{}

		report := pruneLockedVM(t, snapshot, ui)
		assertNothingPruned(t, report, snapshot)
		assertLeftInPlace(t, report)
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none for a held lock", ui.WarnCalls)
		}
		if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), lockedVMName+" is in use") {
			t.Errorf("VerboseCalls = %v, want the in-use skip line", ui.VerboseCalls)
		}
	})

	t.Run("skips a VM a starter holds the lock for", func(t *testing.T) {
		snapshot := stoppedHandle(lockedVMName)
		withLiveSandboxes(t, snapshot)
		release, err := state.AcquireProjectVMLockShared(lockedVMKey)
		if err != nil {
			t.Fatalf("AcquireProjectVMLockShared: %v", err)
		}
		defer release()

		report := pruneLockedVM(t, snapshot, &termiotest.Mock{})
		assertNothingPruned(t, report, snapshot)
		assertLeftInPlace(t, report)
	})

	t.Run("skips a VM started since the snapshot", func(t *testing.T) {
		snapshot := stoppedHandle(lockedVMName)
		live := &msbtest.MockSandboxHandle{
			Name_:      lockedVMName,
			Status_:    msb.SandboxStatusRunning,
			UpdatedAt_: time.Now(),
		}
		withLiveSandboxes(t, live)
		ui := &termiotest.Mock{}

		report := pruneLockedVM(t, snapshot, ui)
		assertNothingPruned(t, report, snapshot)
		assertLeftInPlace(t, report)
		if live.DidRemove() {
			t.Error("the running VM was removed")
		}
		if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), lockedVMName+" was used since the prune began") {
			t.Errorf("VerboseCalls = %v, want the used-again skip line", ui.VerboseCalls)
		}
	})

	t.Run("skips a VM stopped again within the age", func(t *testing.T) {
		snapshot := stoppedHandle(lockedVMName)
		live := &msbtest.MockSandboxHandle{
			Name_:      lockedVMName,
			Status_:    msb.SandboxStatusStopped,
			UpdatedAt_: time.Now().Add(-time.Hour),
		}
		withLiveSandboxes(t, live)

		report := pruneLockedVM(t, snapshot, &termiotest.Mock{})
		assertNothingPruned(t, report, snapshot)
		assertLeftInPlace(t, report)
	})

	t.Run("removes through the snapshot handle, not the fresh lookup", func(t *testing.T) {
		snapshot := stoppedHandle(lockedVMName)
		live := stoppedHandle(lockedVMName)
		withLiveSandboxes(t, live)

		if report := pruneLockedVM(t, snapshot, &termiotest.Mock{}); report.VMsPruned != 1 {
			t.Fatalf("report = %+v, want the stale VM pruned", report)
		}
		if !snapshot.DidRemove() || live.DidRemove() {
			t.Errorf("removed snapshot = %v, fresh = %v; want only the identity-bound snapshot handle",
				snapshot.DidRemove(), live.DidRemove())
		}
	})

	t.Run("skips a VM already gone without warning", func(t *testing.T) {
		snapshot := stoppedHandle(lockedVMName)
		withLiveSandboxes(t)
		ui := &termiotest.Mock{}

		report := pruneLockedVM(t, snapshot, ui)
		assertNothingPruned(t, report, snapshot)
		if len(report.LeftInPlace) != 0 {
			t.Errorf("LeftInPlace = %v, want a VM already gone not kept", report.LeftInPlace)
		}
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none for a VM already gone", ui.WarnCalls)
		}
		if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), lockedVMName+" was already removed") {
			t.Errorf("VerboseCalls = %v, want the already-removed skip line", ui.VerboseCalls)
		}
	})

	t.Run("dry run counts a held VM without taking the lock", func(t *testing.T) {
		snapshot := stoppedHandle(lockedVMName)
		withLiveSandboxes(t, snapshot)
		release, err := state.AcquireProjectVMLock(lockedVMKey)
		if err != nil {
			t.Fatalf("AcquireProjectVMLock: %v", err)
		}
		defer release()

		report, err := PruneSandboxes(context.Background(), lockedVMState(snapshot), true, &termiotest.Mock{})
		if err != nil {
			t.Fatalf("PruneSandboxes: %v", err)
		}
		if report.VMsPruned != 1 || snapshot.DidRemove() {
			t.Errorf("dry run = %+v, removed = %v; want it counted from the snapshot and kept",
				report, snapshot.DidRemove())
		}
	})
}

// TestPruneSandboxesWarnsOnLockOrLookupFailure pins the guard's failures: a
// lock, a fresh lookup, or a removal that fails warns and leaves the VM in
// place without counting it, so the later phases keep what it references.
func TestPruneSandboxesWarnsOnLockOrLookupFailure(t *testing.T) {
	t.Run("warns and skips when the fresh lookup fails", func(t *testing.T) {
		snapshot := stoppedHandle(lockedVMName)
		withLiveSandboxes(t).SetGetSandboxErr(errors.New("lookup boom"))
		ui := &termiotest.Mock{}

		report := pruneLockedVM(t, snapshot, ui)
		assertNothingPruned(t, report, snapshot)
		assertLeftInPlace(t, report)
		if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "lookup boom") {
			t.Errorf("WarnCalls = %v, want the lookup failure", ui.WarnCalls)
		}
	})

	t.Run("warns and skips when the lock cannot be taken", func(t *testing.T) {
		snapshot := stoppedHandle(lockedVMName)
		withLiveSandboxes(t, snapshot)
		orig := tryProjectVMLock
		tryProjectVMLock = func(state.Key) (func(), bool, error) { return nil, false, errors.New("lock boom") }
		t.Cleanup(func() { tryProjectVMLock = orig })
		ui := &termiotest.Mock{}

		report := pruneLockedVM(t, snapshot, ui)
		assertNothingPruned(t, report, snapshot)
		assertLeftInPlace(t, report)
		if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "lock boom") {
			t.Errorf("WarnCalls = %v, want the lock failure", ui.WarnCalls)
		}
	})

	t.Run("warns and leaves the VM in place when its removal fails", func(t *testing.T) {
		snapshot := stoppedHandle(lockedVMName)
		snapshot.RemoveErr = errors.New("remove boom")
		withLiveSandboxes(t, snapshot)
		ui := &termiotest.Mock{}

		report := pruneLockedVM(t, snapshot, ui)
		assertNothingPruned(t, report, snapshot)
		assertLeftInPlace(t, report)
		if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "remove boom") {
			t.Errorf("WarnCalls = %v, want the removal failure", ui.WarnCalls)
		}
	})

	t.Run("a VM replaced under its name is left in place", func(t *testing.T) {
		snapshot := stoppedHandle(lockedVMName)
		snapshot.RemoveErr = &msbSdk.Error{Kind: msbSdk.ErrSandboxReplaced, Message: "replaced"}
		withLiveSandboxes(t, snapshot)
		ui := &termiotest.Mock{}

		report := pruneLockedVM(t, snapshot, ui)
		assertNothingPruned(t, report, snapshot)
		assertLeftInPlace(t, report)
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none for a replaced VM", ui.WarnCalls)
		}
	})

	t.Run("a VM gone by its removal is not left in place", func(t *testing.T) {
		snapshot := stoppedHandle(lockedVMName)
		snapshot.RemoveErr = &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "gone"}
		withLiveSandboxes(t, snapshot)
		ui := &termiotest.Mock{}

		report := pruneLockedVM(t, snapshot, ui)
		assertNothingPruned(t, report, snapshot)
		if len(report.LeftInPlace) != 0 {
			t.Errorf("LeftInPlace = %v, want a VM already gone not kept", report.LeftInPlace)
		}
		if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), lockedVMName+" was already removed") {
			t.Errorf("VerboseCalls = %v, want the already-removed skip line", ui.VerboseCalls)
		}
	})
}

// TestPruneSandboxesTasks pins the task phase: a stopped task sandbox is
// counted and, outside a dry run, removed; a running one is left alone.
func TestPruneSandboxesTasks(t *testing.T) {
	t.Run("dry run counts a stopped task without removing it", func(t *testing.T) {
		task := stoppedHandle("agents-sandbox-task-fill-1mjusbm3wikhb0-opencode-1729")
		withLiveSandboxes(t, task)

		report, err := PruneSandboxes(
			context.Background(),
			PruneState{Tasks: []msb.SandboxHandle{task}},
			true,
			&termiotest.Mock{},
		)
		if err != nil {
			t.Fatalf("PruneSandboxes: %v", err)
		}
		if report.VMsPruned != 1 || task.DidRemove() {
			t.Errorf("dry run = %+v, removed = %v; want the task counted and kept", report, task.DidRemove())
		}
	})

	t.Run("leaves a running task alone", func(t *testing.T) {
		task := &msbtest.MockSandboxHandle{
			Name_:   "agents-sandbox-task-fill-1mjusbm3wikhb0-opencode-1730",
			Status_: msb.SandboxStatusRunning,
		}
		withLiveSandboxes(t, task)

		report, err := PruneSandboxes(
			context.Background(),
			PruneState{Tasks: []msb.SandboxHandle{task}},
			false,
			&termiotest.Mock{},
		)
		if err != nil {
			t.Fatalf("PruneSandboxes: %v", err)
		}
		if report.VMsPruned != 0 || task.DidRemove() {
			t.Errorf("report = %+v, removed = %v; want the running task kept", report, task.DidRemove())
		}
	})

	t.Run("a running task does not stop the sweep", func(t *testing.T) {
		running := &msbtest.MockSandboxHandle{
			Name_:   "agents-sandbox-task-fill-1mjusbm3wikhb0-opencode-1731",
			Status_: msb.SandboxStatusRunning,
		}
		stopped := stoppedHandle("agents-sandbox-task-fill-1mjusbm3wikhb0-opencode-1732")
		withLiveSandboxes(t, running, stopped)

		report, err := PruneSandboxes(
			context.Background(),
			PruneState{Tasks: []msb.SandboxHandle{running, stopped}},
			false,
			&termiotest.Mock{},
		)
		if err != nil {
			t.Fatalf("PruneSandboxes: %v", err)
		}
		if report.VMsPruned != 1 || !stopped.DidRemove() {
			t.Errorf("report = %+v, removed = %v; want the stopped task after the running one pruned",
				report, stopped.DidRemove())
		}
	})
}

// TestPruneSandboxesDryRunCountsEveryStaleVM pins that a dry run walks every
// stale project VM rather than stopping after the first.
func TestPruneSandboxesDryRunCountsEveryStaleVM(t *testing.T) {
	first := stoppedHandle("agents-sandbox-vm-proj1-1mjusbm3wikhb0")
	second := stoppedHandle("agents-sandbox-vm-proj2-1mjusbm3wikhb0")
	withLiveSandboxes(t, first, second)

	report, err := PruneSandboxes(context.Background(), PruneState{ToPrune: map[state.Key]msb.SandboxHandle{
		{Slug: "proj1-1mjusbm3wikhb0", Agent: "opencode"}: first,
		{Slug: "proj2-1mjusbm3wikhb0", Agent: "opencode"}: second,
	}}, true, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("PruneSandboxes: %v", err)
	}
	if report.VMsPruned != 2 || first.DidRemove() || second.DidRemove() {
		t.Errorf("dry run = %+v; want both stale VMs counted and none removed", report)
	}
}
