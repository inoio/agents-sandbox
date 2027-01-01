package vm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestEnsureProjectVMRecreateDefersForLateClientLease reproduces #1578: a
// client acquires its lease after planning saw zero clients but before the
// exclusive project lock, so the recreate defers and keeps the VM.
func TestEnsureProjectVMRecreateDefersForLateClientLease(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	connected := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: connected,
	}
	client := &msbtest.MockMsbClient{}
	creation := missingVMCreation(t, client, &ui)
	creation.Existing = existing
	creation.Config.Recreate = true

	var releaseLease func()
	creation.Seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
		release, err := state.AcquireClientLease(creation.Key)
		if err != nil {
			return nil, err
		}
		releaseLease = release
		return func() {}, nil
	}
	defer func() {
		if releaseLease != nil {
			releaseLease()
		}
	}()
	deferred := 0
	creation.OnRecreateDeferred = func() { deferred++ }
	applied := 0
	creation.ApplyHomeAction = func(context.Context) (string, error) {
		applied++
		return "new-home", nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != connected || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want connected existing VM", sb, boot)
	}
	if existing.DidDestroy() {
		t.Error("recreate destroyed the VM despite the late client lease")
	}
	if applied != 0 {
		t.Errorf("ApplyHomeAction calls = %d, want 0 on deferral", applied)
	}
	if len(client.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none", client.CreatedSandboxes)
	}
	if deferred != 1 {
		t.Errorf("OnRecreateDeferred calls = %d, want 1", deferred)
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, "1 active client(s) attached before recreate") ||
		!strings.Contains(warnings, "keeping the current VM and deferring the change") {
		t.Errorf("warnings = %v, want attached-client deferral", ui.WarnCalls)
	}
	if strings.Contains(warnings, "recreated") || strings.Contains(warnings, "recreating the project VM") {
		t.Errorf("warnings = %v, must not announce a recreate when deferring", ui.WarnCalls)
	}
}

// TestEnsureProjectVMRecreateDeferralFailsWhenTheKeptVMWillNotResolve pins that
// a deferred recreate does not run its deferral callback or warn when
// reconnecting the held VM fails: the error reaches the caller instead of
// reporting a kept VM that is not connected.
func TestEnsureProjectVMRecreateDeferralFailsWhenTheKeptVMWillNotResolve(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	connectErr := os.ErrPermission
	existing := &msbtest.MockSandboxHandle{
		Name_:      existingVMName,
		Status_:    msb.SandboxStatusRunning,
		ConnectErr: connectErr,
	}
	client := &msbtest.MockMsbClient{}
	creation := missingVMCreation(t, client, &ui)
	creation.Existing = existing
	creation.Config.Recreate = true

	var releaseLease func()
	creation.Seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
		release, err := state.AcquireClientLease(creation.Key)
		if err != nil {
			return nil, err
		}
		releaseLease = release
		return func() {}, nil
	}
	defer func() {
		if releaseLease != nil {
			releaseLease()
		}
	}()
	deferred := 0
	creation.OnRecreateDeferred = func() { deferred++ }
	applied := 0
	creation.ApplyHomeAction = func(context.Context) (string, error) {
		applied++
		return "new-home", nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err == nil || !strings.Contains(err.Error(), "connect or start sandbox") ||
		!errors.Is(err, connectErr) {
		t.Fatalf("EnsureProjectVM error = %v, want the kept-VM connect failure", err)
	}
	if sb != nil || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want no sandbox and VMBootConnected", sb, boot)
	}
	if existing.DidDestroy() {
		t.Error("recreate destroyed the VM despite the late client lease")
	}
	if applied != 0 {
		t.Errorf("ApplyHomeAction calls = %d, want 0 on deferral", applied)
	}
	if deferred != 0 {
		t.Errorf("OnRecreateDeferred calls = %d, want 0 when the held VM cannot resolve", deferred)
	}
	if len(client.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none", client.CreatedSandboxes)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("warnings = %v, want none when resolution fails", ui.WarnCalls)
	}
}

// TestEnsureProjectVMRecreateDefersOnIncompleteClientCount pins that a count
// error fails closed and keeps the existing VM.
func TestEnsureProjectVMRecreateDefersOnIncompleteClientCount(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	connected := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: connected,
	}
	client := &msbtest.MockMsbClient{}
	creation := missingVMCreation(t, client, &ui)
	creation.Existing = existing
	creation.Config.Recreate = true
	creation.Seams.ProjectVMLock = noProjectVMLock
	clientsPath := filepath.Join(state.KeyDir(creation.Key), "clients")
	if err := os.MkdirAll(filepath.Dir(clientsPath), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(clientsPath, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	deferred := 0
	creation.OnRecreateDeferred = func() { deferred++ }
	applied := 0
	creation.ApplyHomeAction = func(context.Context) (string, error) {
		applied++
		return "new-home", nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != connected || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want connected existing VM", sb, boot)
	}
	if existing.DidDestroy() {
		t.Error("recreate destroyed the VM despite an incomplete client count")
	}
	if applied != 0 {
		t.Errorf("ApplyHomeAction calls = %d, want 0 on deferral", applied)
	}
	if len(client.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none", client.CreatedSandboxes)
	}
	if deferred != 1 {
		t.Errorf("OnRecreateDeferred calls = %d, want 1", deferred)
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, "cannot confirm no active clients") {
		t.Errorf("warnings = %v, want incomplete-count deferral", ui.WarnCalls)
	}
}

// TestEnsureProjectVMRecreateAppliesHomeActionUnderLock pins that the home
// action runs under the exclusive lock after the client check and before the
// old VM is destroyed, and that its returned volume mounts on the replacement.
func TestEnsureProjectVMRecreateAppliesHomeActionUnderLock(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	lock := &lockRecorder{}
	destroyed := false
	held := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		Status_: msb.SandboxStatusRunning,
		DestroyFn: func(context.Context) error {
			destroyed = true
			return nil
		},
	}
	client := &msbtest.MockMsbClient{
		GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "not found"}
		},
	}
	creation := missingVMCreation(t, client, &ui)
	creation.Existing = held
	creation.Config.Recreate = true
	creation.Seams.ProjectVMLock = lock.acquire
	applied := 0
	creation.ApplyHomeAction = func(context.Context) (string, error) {
		applied++
		if !lock.held {
			t.Error("home action ran outside the exclusive project lock")
		}
		if destroyed {
			t.Error("home action ran after the old VM was destroyed")
		}
		return "new-home", nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil || boot != VMBootCreated {
		t.Errorf("EnsureProjectVM = %v, %v, want a recreated sandbox", sb, boot)
	}
	if applied != 1 {
		t.Errorf("ApplyHomeAction calls = %d, want 1", applied)
	}
	if !destroyed {
		t.Error("recreate did not destroy the held VM")
	}
	if len(client.CreatedSandboxCalls) != 1 {
		t.Fatalf("created sandbox calls = %d, want 1", len(client.CreatedSandboxCalls))
	}
	mount := client.CreatedSandboxCalls[0].Spec.Mounts[mounts.VMHomeDir]
	if mount.Named != "new-home" {
		t.Errorf("replacement home mount = %q, want the home action's new-home", mount.Named)
	}
}

// TestEnsureProjectVMCreateAppliesHomeActionUnderLock pins that a fresh VM over
// an existing home applies the home action under the project lock before the VM
// is created, mounts its returned volume, and creates nothing when it fails.
func TestEnsureProjectVMCreateAppliesHomeActionUnderLock(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	lock := &lockRecorder{}
	client := &msbtest.MockMsbClient{}
	creation := missingVMCreation(t, client, &ui)
	creation.Seams.ProjectVMLock = lock.acquire
	creation.ApplyHomeAction = func(context.Context) (string, error) {
		if !lock.held {
			t.Error("home action ran outside the exclusive project lock")
		}
		if len(client.CreatedSandboxes) != 0 {
			t.Error("home action ran after the project VM was created")
		}
		return "merged-home", nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil || boot != VMBootCreated {
		t.Errorf("EnsureProjectVM = %v, %v, want a created sandbox", sb, boot)
	}
	cfg := createdProjectVMConfig(t, client, ProjectVMName(creation.Key))
	if mount := cfg.Mounts[mounts.VMHomeDir]; mount.Named != "merged-home" {
		t.Errorf("created VM home mount = %q, want merged-home", mount.Named)
	}

	t.Run("failure aborts before creation", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		client := &msbtest.MockMsbClient{}
		creation := missingVMCreation(t, client, &ui)
		failure := errors.New("merge failed")
		creation.ApplyHomeAction = func(context.Context) (string, error) {
			return "", failure
		}

		sb, _, err := EnsureProjectVM(context.Background(), creation)
		if !errors.Is(err, failure) {
			t.Fatalf("EnsureProjectVM error = %v, want %v", err, failure)
		}
		if sb != nil {
			t.Errorf("EnsureProjectVM returned %v, want no sandbox", sb)
		}
		if len(client.CreatedSandboxes) != 0 {
			t.Errorf("created sandboxes = %v, want none after a failed home action", client.CreatedSandboxes)
		}
	})
}

// TestEnsureProjectVMRecreateAbortsWhenHomeActionFails pins that a failed home
// action keeps the held VM running and creates no replacement.
func TestEnsureProjectVMRecreateAbortsWhenHomeActionFails(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	failure := os.ErrPermission
	held := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		Status_: msb.SandboxStatusRunning,
	}
	client := &msbtest.MockMsbClient{}
	creation := missingVMCreation(t, client, &ui)
	creation.Existing = held
	creation.Config.Recreate = true
	creation.ApplyHomeAction = func(context.Context) (string, error) {
		return "", failure
	}

	sb, _, err := EnsureProjectVM(context.Background(), creation)
	if err == nil || !strings.Contains(err.Error(), failure.Error()) {
		t.Fatalf("EnsureProjectVM error = %v, want the home action failure", err)
	}
	if sb != nil {
		t.Errorf("EnsureProjectVM returned %v, want no sandbox", sb)
	}
	if held.DidDestroy() {
		t.Error("a failed home action destroyed the held VM")
	}
	if len(client.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none", client.CreatedSandboxes)
	}
}
