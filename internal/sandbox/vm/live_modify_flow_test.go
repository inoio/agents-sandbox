package vm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func liveEnvOldEnv() map[string]string {
	return map[string]string{"HOST": "old", "GONE": "x", "IMG": "image"}
}

func liveEnvDesiredEnv() map[string]string {
	return map[string]string{"HOST": "new", "ADDED": "new", "IMG": "image"}
}

// liveEnvCreation is an existing-VM creation requesting the live env path. The
// desired effective env is {"HOST":"new","ADDED":"new","IMG":"image"}: the host
// asks for IMG=host-loses, but the image's ENV wins.
func liveEnvCreation(
	t *testing.T,
	client *msbtest.MockMsbClient,
	ui *termiotest.Mock,
	existing msb.SandboxHandle,
	fallbackRecreate bool,
) ProjectVMCreation {
	t.Helper()
	creation := missingVMCreation(t, client, ui)
	creation.Existing = existing
	creation.LiveModify = LiveModifyEnv
	creation.FallbackRecreate = fallbackRecreate
	creation.HasDaemon = true
	creation.MarkPendingEnvReconcile = func() error { return nil }
	creation.Env = envsecret.EnvSecrets{Vars: map[string]string{
		"HOST":  "new",
		"ADDED": "new",
		"IMG":   "host-loses",
	}}
	creation.Image.Env = map[string]string{"IMG": "image"}
	return creation
}

// getSandboxSequence returns handles in order and then reports not found, so a
// fallback's post-destroy re-check sees a free name.
func getSandboxSequence(handles ...msb.SandboxHandle) func(context.Context, string) (msb.SandboxHandle, error) {
	next := 0
	return func(context.Context, string) (msb.SandboxHandle, error) {
		if next < len(handles) {
			handle := handles[next]
			next++
			return handle, nil
		}
		return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "not found"}
	}
}

// nonReentrantLock models the production flock: re-entering while held fails
// instead of deadlocking, so a live path that forgot to release before fallback
// recreate fails fast.
type nonReentrantLock struct {
	held     bool
	acquires int
}

func (l *nonReentrantLock) acquire(options.ProjectVMKey) (func(), error) {
	if l.held {
		return nil, errors.New("project lock re-entered")
	}
	l.held = true
	l.acquires++
	return func() { l.held = false }, nil
}

func warnsContaining(ui *termiotest.Mock, want string) bool {
	return strings.Contains(strings.Join(ui.WarnCalls, "\n"), want)
}

type liveStateWrite struct {
	kind    LiveModifyKind
	pending LivePending
}

func TestEnsureProjectVMLiveEnvModifiesRunningVM(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	lock := &nonReentrantLock{}
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-running",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-running",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-running",
		Status_:   msb.SandboxStatusRunning,
		Env:       liveEnvDesiredEnv(),
		ConnectSb: wantSB,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	creation.Seams.ProjectVMLock = lock.acquire
	var writes []liveStateWrite
	creation.WriteLiveState = func(kind LiveModifyKind, pending LivePending) error {
		writes = append(writes, liveStateWrite{kind: kind, pending: pending})
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the connected VM", sb, boot)
	}
	if len(client.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none", client.CreatedSandboxes)
	}
	if existing.DidDestroy() || pre.DidDestroy() {
		t.Error("live env modify destroyed a VM")
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", pre.ModifiedOptions)
	}
	opts := pre.ModifiedOptions[0]
	if opts.Policy != msb.ModificationPolicyNoRestart {
		t.Errorf("Modify policy = %q, want %q", opts.Policy, msb.ModificationPolicyNoRestart)
	}
	if want := map[string]string{"HOST": "new", "ADDED": "new"}; !reflect.DeepEqual(opts.Env, want) {
		t.Errorf("Modify Env = %v, want %v", opts.Env, want)
	}
	if want := []string{"GONE"}; !slices.Equal(opts.EnvRemove, want) {
		t.Errorf("Modify EnvRemove = %v, want %v", opts.EnvRemove, want)
	}
	if !reflect.DeepEqual(writes, []liveStateWrite{{kind: LiveModifyEnv, pending: LivePendingDaemonRestart}}) {
		t.Errorf("live state writes = %+v, want Env with PendingDaemonRestart", writes)
	}
	if lock.held {
		t.Error("the project lock is still held after EnsureProjectVM returned")
	}
	if lock.acquires != 1 {
		t.Errorf("lock acquisitions = %d, want 1", lock.acquires)
	}
}

// TestEnsureProjectVMLiveEnvModifiesStartingVMWritesPendingRestart pins that a
// VM already in the active starting state owes a daemon restart after a live
// env change, just like a running VM, because its fresh start may use old env.
// TestEnsureProjectVMLiveEnvRemovesHostKeySharedWithSecret pins that removing a
// host env key that also names a secret still patches EnvRemove and verifies
// against the desired effective env (secret placeholders are not in spec.env).
func TestEnsureProjectVMLiveEnvRemovesHostKeySharedWithSecret(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-secret-placeholder",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-secret-placeholder",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-secret-placeholder",
		Status_:   msb.SandboxStatusRunning,
		Env:       liveEnvDesiredEnv(),
		ConnectSb: wantSB,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	creation.Env.Secrets = []msb.SecretEntry{
		{EnvVar: "GONE", Value: "secret-value", Placeholder: "$CUSTOM_PLACEHOLDER"},
	}
	var writes []liveStateWrite
	creation.WriteLiveState = func(kind LiveModifyKind, pending LivePending) error {
		writes = append(writes, liveStateWrite{kind: kind, pending: pending})
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", pre.ModifiedOptions)
	}
	if want := []string{"GONE"}; !slices.Equal(pre.ModifiedOptions[0].EnvRemove, want) {
		t.Errorf("Modify EnvRemove = %v, want %v", pre.ModifiedOptions[0].EnvRemove, want)
	}
	if !reflect.DeepEqual(writes, []liveStateWrite{{kind: LiveModifyEnv, pending: LivePendingDaemonRestart}}) {
		t.Errorf("live state writes = %+v, want Env with PendingDaemonRestart", writes)
	}
}

func TestEnsureProjectVMLiveEnvModifiesStartingVMWritesPendingRestart(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-starting",
		Status_: msb.SandboxStatusStarting,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-starting",
		Status_: msb.SandboxStatusStarting,
		Env:     liveEnvOldEnv(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-starting",
		Status_:   msb.SandboxStatusStarting,
		Env:       liveEnvDesiredEnv(),
		ConnectSb: wantSB,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	var writes []liveStateWrite
	creation.WriteLiveState = func(kind LiveModifyKind, pending LivePending) error {
		writes = append(writes, liveStateWrite{kind: kind, pending: pending})
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if !reflect.DeepEqual(writes, []liveStateWrite{{kind: LiveModifyEnv, pending: LivePendingDaemonRestart}}) {
		t.Errorf("live state writes = %+v, want Env with PendingDaemonRestart", writes)
	}
}

func TestEnsureProjectVMLiveEnvModifiesStoppedVM(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-stopped",
		Status_: msb.SandboxStatusStopped,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-stopped",
		Status_: msb.SandboxStatusStopped,
		Env:     liveEnvOldEnv(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-stopped",
		Status_: msb.SandboxStatusStopped,
		Env:     liveEnvDesiredEnv(),
		StartSb: wantSB,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	var writes []liveStateWrite
	creation.WriteLiveState = func(kind LiveModifyKind, pending LivePending) error {
		writes = append(writes, liveStateWrite{kind: kind, pending: pending})
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootStarted {
		t.Errorf("EnsureProjectVM = %v, %v; want the started VM", sb, boot)
	}
	if len(client.CreatedSandboxes) != 0 || existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want the existing VM kept", client.CreatedSandboxes, existing.DidDestroy())
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", pre.ModifiedOptions)
	}
	if pre.ModifiedOptions[0].Policy != msb.ModificationPolicyNoRestart {
		t.Errorf("Modify policy = %q, want %q", pre.ModifiedOptions[0].Policy, msb.ModificationPolicyNoRestart)
	}
	if !reflect.DeepEqual(writes, []liveStateWrite{{kind: LiveModifyEnv, pending: LivePendingNone}}) {
		t.Errorf("live state writes = %+v, want Env with no pending restart for a booted VM", writes)
	}
}

func TestEnsureProjectVMLiveEnvModifyErrorFallsBackToRecreate(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	lock := &nonReentrantLock{}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-error",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-error",
		Status_:   msb.SandboxStatusRunning,
		Env:       liveEnvOldEnv(),
		ModifyErr: errors.New("modify failed"),
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	creation.Seams.ProjectVMLock = lock.acquire
	fingerprints := 0
	creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
		fingerprints++
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil || boot != VMBootCreated {
		t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
	}
	if !existing.DidDestroy() {
		t.Error("fallback did not destroy the held VM")
	}
	if len(client.CreatedSandboxes) != 1 {
		t.Errorf("created sandboxes = %v, want one replacement", client.CreatedSandboxes)
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Errorf("Modify calls = %+v, want one failed attempt", pre.ModifiedOptions)
	}
	if fingerprints != 0 {
		t.Errorf("fingerprint writes = %d, want none after a failed live modify", fingerprints)
	}
	if want := "live env update failed: modify env: modify failed; recreating the project VM"; !warnsContaining(
		&ui,
		want,
	) {
		t.Errorf("warnings = %v, want %q", ui.WarnCalls, want)
	}
	if lock.held {
		t.Error("the project lock is still held after EnsureProjectVM returned")
	}
	if lock.acquires != 2 {
		t.Errorf("lock acquisitions = %d, want live apply then recreate", lock.acquires)
	}
}

func TestEnsureProjectVMLiveEnvModifyErrorDefersWhenFallbackDisabled(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	lock := &nonReentrantLock{}
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-defer",
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-defer",
		Status_:   msb.SandboxStatusRunning,
		Env:       liveEnvOldEnv(),
		ModifyErr: errors.New("modify failed"),
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
	creation := liveEnvCreation(t, client, &ui, existing, false)
	creation.Seams.ProjectVMLock = lock.acquire
	deferred := 0
	creation.OnLiveModifyDeferred = func() { deferred++ }
	fingerprints := 0
	creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
		fingerprints++
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(client.CreatedSandboxes) != 0 || existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want no recreate", client.CreatedSandboxes, existing.DidDestroy())
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Errorf("Modify calls = %+v, want one failed attempt", pre.ModifiedOptions)
	}
	if fingerprints != 0 {
		t.Errorf("fingerprint writes = %d, want none after a failed live modify", fingerprints)
	}
	if want := "live env update failed: modify env: modify failed; keeping the current VM and deferring the change"; !warnsContaining(
		&ui,
		want,
	) {
		t.Errorf("warnings = %v, want %q", ui.WarnCalls, want)
	}
	if warnings := strings.Join(ui.WarnCalls, "\n"); strings.Contains(warnings, "recreating the project VM") {
		t.Errorf("warnings = %v, must not recreate with fallback disabled", ui.WarnCalls)
	}
	if lock.held {
		t.Error("the project lock is still held after EnsureProjectVM returned")
	}
	if lock.acquires != 1 {
		t.Errorf("lock acquisitions = %d, want 1", lock.acquires)
	}
}

func TestEnsureProjectVMLiveEnvPlanConflictFallsBack(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-conflict",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-conflict",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
		Plan: &msb.SandboxModificationPlan{Conflicts: []msb.ModificationConflict{
			{Field: "env", Message: "requires restart"},
		}},
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	fingerprints := 0
	creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
		fingerprints++
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil || boot != VMBootCreated {
		t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
	}
	if !existing.DidDestroy() || len(client.CreatedSandboxes) != 1 {
		t.Errorf("destroyed=%v created=%v, want fallback recreate", existing.DidDestroy(), client.CreatedSandboxes)
	}
	if fingerprints != 0 {
		t.Errorf("fingerprint writes = %d, want none after a plan conflict", fingerprints)
	}
	if !warnsContaining(&ui, "recreating the project VM") {
		t.Errorf("warnings = %v, want the recreate fallback warning", ui.WarnCalls)
	}
}

func TestEnsureProjectVMLiveEnvAlreadyMatchingSkipsModify(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-stale",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-stale",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvDesiredEnv(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-stale",
		Status_:   msb.SandboxStatusRunning,
		Env:       liveEnvDesiredEnv(),
		ConnectSb: wantSB,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	var writes []liveStateWrite
	creation.WriteLiveState = func(kind LiveModifyKind, pending LivePending) error {
		writes = append(writes, liveStateWrite{kind: kind, pending: pending})
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none when env already matches", pre.ModifiedOptions)
	}
	if len(client.CreatedSandboxes) != 0 || existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want no recreate", client.CreatedSandboxes, existing.DidDestroy())
	}
	if !reflect.DeepEqual(writes, []liveStateWrite{{kind: LiveModifyEnv, pending: LivePendingDaemonRestart}}) {
		t.Errorf("live state writes = %+v, want Env repaired with a pending daemon restart marker", writes)
	}
}

func TestEnsureProjectVMLiveEnvReadErrorFallsBackOrDefers(t *testing.T) {
	cases := []struct {
		name     string
		fallback bool
	}{
		{name: "fallback recreate", fallback: true},
		{name: "defer", fallback: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			wantSB := &msbtest.MockSandbox{Name_: existingVMName}
			existing := &msbtest.MockSandboxHandle{
				Name_:     existingVMName,
				ID_:       "vm-read-error",
				Status_:   msb.SandboxStatusRunning,
				ConnectSb: wantSB,
			}
			pre := &msbtest.MockSandboxHandle{
				Name_:   existingVMName,
				ID_:     "vm-read-error",
				Status_: msb.SandboxStatusRunning,
				EnvErr:  errors.New("config unreadable"),
			}
			client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
			creation := liveEnvCreation(t, client, &ui, existing, tc.fallback)
			deferred := 0
			creation.OnLiveModifyDeferred = func() { deferred++ }
			fingerprints := 0
			creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
				fingerprints++
				return nil
			}

			sb, boot, err := EnsureProjectVM(context.Background(), creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if len(pre.ModifiedOptions) != 0 {
				t.Errorf("Modify calls = %+v, want none after a readback error", pre.ModifiedOptions)
			}
			if fingerprints != 0 {
				t.Errorf("fingerprint writes = %d, want none after a readback error", fingerprints)
			}
			if tc.fallback {
				if sb == nil || boot != VMBootCreated {
					t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
				}
				if !existing.DidDestroy() || len(client.CreatedSandboxes) != 1 {
					t.Errorf(
						"destroyed=%v created=%v, want fallback recreate",
						existing.DidDestroy(),
						client.CreatedSandboxes,
					)
				}
				if deferred != 0 {
					t.Errorf("OnLiveModifyDeferred calls = %d, want 0", deferred)
				}
				if !warnsContaining(&ui, "recreating the project VM") {
					t.Errorf("warnings = %v, want the recreate fallback warning", ui.WarnCalls)
				}
				return
			}
			if sb != wantSB || boot != VMBootConnected {
				t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
			}
			if len(client.CreatedSandboxes) != 0 || existing.DidDestroy() {
				t.Errorf("created %v, destroyed %v; want no recreate", client.CreatedSandboxes, existing.DidDestroy())
			}
			if deferred != 1 {
				t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
			}
			if !warnsContaining(&ui, "deferring") {
				t.Errorf("warnings = %v, want the deferred warning", ui.WarnCalls)
			}
		})
	}
}

func TestEnsureProjectVMLiveEnvFingerprintErrorContinues(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-fingerprint",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-fingerprint",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-fingerprint",
		Status_:   msb.SandboxStatusRunning,
		Env:       liveEnvDesiredEnv(),
		ConnectSb: wantSB,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	var fingerprints []LiveModifyKind
	creation.WriteLiveState = func(kind LiveModifyKind, _ LivePending) error {
		fingerprints = append(fingerprints, kind)
		return errors.New("state write failed")
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(client.CreatedSandboxes) != 0 || existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want a fingerprint error to continue, not fall back",
			client.CreatedSandboxes, existing.DidDestroy())
	}
	if !slices.Equal(fingerprints, []LiveModifyKind{LiveModifyEnv}) {
		t.Errorf("fingerprint writes = %v, want [LiveModifyEnv]", fingerprints)
	}
	if want := "persisting live env state: state write failed (continuing)"; !warnsContaining(&ui, want) {
		t.Errorf("warnings = %v, want %q", ui.WarnCalls, want)
	}
}

func TestEnsureProjectVMLiveEnvVerificationMismatchFallsBack(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-mismatch",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-mismatch",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-mismatch",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	fingerprints := 0
	creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
		fingerprints++
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil || boot != VMBootCreated {
		t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
	}
	if !existing.DidDestroy() || len(client.CreatedSandboxes) != 1 {
		t.Errorf("destroyed=%v created=%v, want fallback recreate", existing.DidDestroy(), client.CreatedSandboxes)
	}
	if fingerprints != 0 {
		t.Errorf("fingerprint writes = %d, want none when verification mismatches", fingerprints)
	}
	if !warnsContaining(&ui, "recreating the project VM") {
		t.Errorf("warnings = %v, want the recreate fallback warning", ui.WarnCalls)
	}
}

func TestEnsureProjectVMLiveEnvFreshHandleFailureFallsBack(t *testing.T) {
	cases := []struct {
		name      string
		getHandle func(context.Context, string) (msb.SandboxHandle, error)
		wantWarn  string
	}{
		{
			name: "missing fresh handle",
			getHandle: func(context.Context, string) (msb.SandboxHandle, error) {
				return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "not found"}
			},
			wantWarn: "re-check sandbox",
		},
		{
			name: "replaced fresh handle",
			getHandle: getSandboxSequence(&msbtest.MockSandboxHandle{
				Name_: existingVMName,
				ID_:   "vm-replacement",
			}),
			wantWarn: "replaced by a different sandbox",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			existing := &msbtest.MockSandboxHandle{
				Name_:   existingVMName,
				ID_:     "vm-original",
				Status_: msb.SandboxStatusRunning,
			}
			client := &msbtest.MockMsbClient{GetSandboxFn: tc.getHandle}
			creation := liveEnvCreation(t, client, &ui, existing, true)
			fingerprints := 0
			creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
				fingerprints++
				return nil
			}

			sb, boot, err := EnsureProjectVM(context.Background(), creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if sb == nil || boot != VMBootCreated {
				t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
			}
			if !existing.DidDestroy() || len(client.CreatedSandboxes) != 1 {
				t.Errorf(
					"destroyed=%v created=%v, want fallback recreate",
					existing.DidDestroy(),
					client.CreatedSandboxes,
				)
			}
			if fingerprints != 0 {
				t.Errorf("fingerprint writes = %d, want none after a fresh-handle failure", fingerprints)
			}
			if !warnsContaining(&ui, tc.wantWarn) || !warnsContaining(&ui, "recreating the project VM") {
				t.Errorf("warnings = %v, want %q and the recreate fallback", ui.WarnCalls, tc.wantWarn)
			}
		})
	}
}

func liveMountRuntimeDefaults(readonly bool) msb.MountOptions {
	return msb.MountOptions{
		Readonly:           readonly,
		StatVirtualization: msb.StatVirtualizationStrict,
		HostPermissions:    msb.HostPermissionsPrivate,
	}
}

func liveMountOldMounts() map[string]msb.MountConfig {
	return map[string]msb.MountConfig{
		mounts.VMHomeDir:          msb.Mount.Named("home", liveMountRuntimeDefaults(false)),
		mounts.WorkspaceMountPath: msb.Mount.Bind("/repo", liveMountRuntimeDefaults(false)),
		mounts.TmpMountPath:       msb.Mount.Tmpfs(msb.TmpfsOptions{}),
		"/data":                   msb.Mount.Bind("/host/old", liveMountRuntimeDefaults(false)),
		"/removed":                msb.Mount.Bind("/host/removed", liveMountRuntimeDefaults(true)),
	}
}

func liveMountDesiredMounts() mounts.Mounts {
	return mounts.Mounts{
		"/data":  {Source: "/host/new", Readonly: true},
		"/added": {Source: "/host/added"},
	}
}

func liveMountDesiredConfigs() map[string]msb.MountConfig {
	return map[string]msb.MountConfig{
		mounts.VMHomeDir:          msb.Mount.Named("home", liveMountRuntimeDefaults(false)),
		mounts.WorkspaceMountPath: msb.Mount.Bind("/repo", liveMountRuntimeDefaults(false)),
		mounts.TmpMountPath:       msb.Mount.Tmpfs(msb.TmpfsOptions{}),
		"/data":                   msb.Mount.Bind("/host/new", liveMountRuntimeDefaults(true)),
		"/added":                  msb.Mount.Bind("/host/added", liveMountRuntimeDefaults(false)),
	}
}

// liveMountCreation is an existing-VM creation requesting the live mount path.
func liveMountCreation(
	t *testing.T,
	client *msbtest.MockMsbClient,
	ui *termiotest.Mock,
	existing msb.SandboxHandle,
	fallbackRecreate bool,
	desired mounts.Mounts,
) ProjectVMCreation {
	t.Helper()
	creation := missingVMCreation(t, client, ui)
	creation.Existing = existing
	creation.LiveModify = LiveModifyMounts
	creation.FallbackRecreate = fallbackRecreate
	creation.Options.Mounts = desired
	return creation
}

func TestEnsureProjectVMLiveMountsModifiesRunningVM(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	lock := &nonReentrantLock{}
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-running",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-running",
		Status_: msb.SandboxStatusRunning,
		Mounts:  liveMountOldMounts(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-running",
		Status_:   msb.SandboxStatusRunning,
		Mounts:    liveMountDesiredConfigs(),
		ConnectSb: wantSB,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveMountCreation(t, client, &ui, existing, true, liveMountDesiredMounts())
	creation.Seams.ProjectVMLock = lock.acquire
	var writes []liveStateWrite
	creation.WriteLiveState = func(kind LiveModifyKind, pending LivePending) error {
		writes = append(writes, liveStateWrite{kind: kind, pending: pending})
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootStarted {
		t.Errorf("EnsureProjectVM = %v, %v; want the started VM", sb, boot)
	}
	if len(client.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none", client.CreatedSandboxes)
	}
	if existing.DidDestroy() || pre.DidDestroy() || post.DidDestroy() {
		t.Error("live mount modify destroyed a VM")
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", pre.ModifiedOptions)
	}
	opts := pre.ModifiedOptions[0]
	if opts.Policy != msb.ModificationPolicyRestart {
		t.Errorf("Modify policy = %q, want %q", opts.Policy, msb.ModificationPolicyRestart)
	}
	wantMounts := map[string]msb.MountConfig{
		"/data":  msb.Mount.Bind("/host/new", msb.MountOptions{Readonly: true}),
		"/added": msb.Mount.Bind("/host/added", msb.MountOptions{}),
	}
	if !reflect.DeepEqual(opts.Mounts, wantMounts) {
		t.Errorf("Modify Mounts = %+v, want %+v", opts.Mounts, wantMounts)
	}
	if want := []string{"/removed"}; !slices.Equal(opts.MountsRemove, want) {
		t.Errorf("Modify MountsRemove = %v, want %v", opts.MountsRemove, want)
	}
	if !reflect.DeepEqual(writes, []liveStateWrite{{kind: LiveModifyMounts, pending: LivePendingBootSetup}}) {
		t.Errorf("live state writes = %+v, want Mounts with PendingBootSetup", writes)
	}
	if lock.held {
		t.Error("the project lock is still held after EnsureProjectVM returned")
	}
	if lock.acquires != 1 {
		t.Errorf("lock acquisitions = %d, want 1", lock.acquires)
	}
}

func TestEnsureProjectVMLiveMountsModifiesStoppedVM(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-stopped",
		Status_: msb.SandboxStatusStopped,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-stopped",
		Status_: msb.SandboxStatusStopped,
		Mounts:  liveMountOldMounts(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-stopped",
		Status_: msb.SandboxStatusStopped,
		Mounts:  liveMountDesiredConfigs(),
		StartSb: wantSB,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveMountCreation(t, client, &ui, existing, true, liveMountDesiredMounts())
	var writes []liveStateWrite
	creation.WriteLiveState = func(kind LiveModifyKind, pending LivePending) error {
		writes = append(writes, liveStateWrite{kind: kind, pending: pending})
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootStarted {
		t.Errorf("EnsureProjectVM = %v, %v; want the started VM", sb, boot)
	}
	if len(client.CreatedSandboxes) != 0 || existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want the existing VM kept", client.CreatedSandboxes, existing.DidDestroy())
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", pre.ModifiedOptions)
	}
	if pre.ModifiedOptions[0].Policy != msb.ModificationPolicyRestart {
		t.Errorf("Modify policy = %q, want %q", pre.ModifiedOptions[0].Policy, msb.ModificationPolicyRestart)
	}
	if !reflect.DeepEqual(writes, []liveStateWrite{{kind: LiveModifyMounts, pending: LivePendingBootSetup}}) {
		t.Errorf("live state writes = %+v, want Mounts with PendingBootSetup", writes)
	}
}

// TestEnsureProjectVMLiveMountsModifiesStartingVMForcesBootStarted pins that a
// mount modify on an actively starting VM marks the boot obligation and reports
// VMBootStarted so boot-scoped setup runs after the restart.
func TestEnsureProjectVMLiveMountsModifiesStartingVMForcesBootStarted(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-mount-starting",
		Status_: msb.SandboxStatusStarting,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-mount-starting",
		Status_: msb.SandboxStatusStarting,
		Mounts:  liveMountOldMounts(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-mount-starting",
		Status_:   msb.SandboxStatusStarting,
		Mounts:    liveMountDesiredConfigs(),
		ConnectSb: wantSB,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveMountCreation(t, client, &ui, existing, true, liveMountDesiredMounts())
	marks := 0
	creation.MarkPendingBootSetup = func() error {
		marks++
		return nil
	}
	var writes []liveStateWrite
	creation.WriteLiveState = func(kind LiveModifyKind, pending LivePending) error {
		writes = append(writes, liveStateWrite{kind: kind, pending: pending})
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootStarted {
		t.Errorf("EnsureProjectVM = %v, %v; want the restarted VM started", sb, boot)
	}
	if marks != 1 {
		t.Errorf("MarkPendingBootSetup calls = %d, want 1", marks)
	}
	if !reflect.DeepEqual(writes, []liveStateWrite{{kind: LiveModifyMounts, pending: LivePendingBootSetup}}) {
		t.Errorf("live state writes = %+v, want Mounts with PendingBootSetup", writes)
	}
}

func TestEnsureProjectVMLiveMountsAlreadyMatchingSkipsModify(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-stale",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-stale",
		Status_:   msb.SandboxStatusRunning,
		Mounts:    liveMountDesiredConfigs(),
		ConnectSb: wantSB,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
	creation := liveMountCreation(t, client, &ui, existing, true, liveMountDesiredMounts())
	var writes []liveStateWrite
	creation.WriteLiveState = func(kind LiveModifyKind, pending LivePending) error {
		writes = append(writes, liveStateWrite{kind: kind, pending: pending})
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none when mounts already match", pre.ModifiedOptions)
	}
	if len(client.CreatedSandboxes) != 0 || existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want no recreate", client.CreatedSandboxes, existing.DidDestroy())
	}
	if !reflect.DeepEqual(writes, []liveStateWrite{{kind: LiveModifyMounts, pending: LivePendingNone}}) {
		t.Errorf("live state writes = %+v, want Mounts repaired with no new pending marker", writes)
	}
}

func TestEnsureProjectVMLiveMountsReadFailureFallsBackOrDefers(t *testing.T) {
	cases := []struct {
		name            string
		fallback        bool
		liveMounts      map[string]msb.MountConfig
		mountsStrictErr error
		wantWarn        string
	}{
		{
			name:            "config mounts read error falls back",
			fallback:        true,
			mountsStrictErr: errors.New("mounts unreadable"),
			wantWarn:        "read live mounts",
		},
		{
			name:            "config mounts read error defers",
			fallback:        false,
			mountsStrictErr: errors.New("mounts unreadable"),
			wantWarn:        "deferring",
		},
		{
			name:     "non-bind extra mount falls back",
			fallback: true,
			liveMounts: map[string]msb.MountConfig{
				"/data": msb.Mount.Named("volume", msb.MountOptions{}),
			},
			wantWarn: "recreating the project VM",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			wantSB := &msbtest.MockSandbox{Name_: existingVMName}
			existing := &msbtest.MockSandboxHandle{
				Name_:     existingVMName,
				ID_:       "vm-read-error",
				Status_:   msb.SandboxStatusRunning,
				ConnectSb: wantSB,
			}
			pre := &msbtest.MockSandboxHandle{
				Name_:           existingVMName,
				ID_:             "vm-read-error",
				Status_:         msb.SandboxStatusRunning,
				Mounts:          tc.liveMounts,
				MountsStrictErr: tc.mountsStrictErr,
			}
			client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
			creation := liveMountCreation(
				t,
				client,
				&ui,
				existing,
				tc.fallback,
				mounts.Mounts{"/data": {Source: "/host/data"}},
			)
			deferred := 0
			creation.OnLiveModifyDeferred = func() { deferred++ }
			fingerprints := 0
			creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
				fingerprints++
				return nil
			}

			sb, boot, err := EnsureProjectVM(context.Background(), creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if len(pre.ModifiedOptions) != 0 {
				t.Errorf("Modify calls = %+v, want none after a read failure", pre.ModifiedOptions)
			}
			if fingerprints != 0 {
				t.Errorf("fingerprint writes = %d, want none after a read failure", fingerprints)
			}
			if !warnsContaining(&ui, tc.wantWarn) {
				t.Errorf("warnings = %v, want %q", ui.WarnCalls, tc.wantWarn)
			}
			if tc.fallback {
				if sb == nil || boot != VMBootCreated {
					t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
				}
				if !existing.DidDestroy() || len(client.CreatedSandboxes) != 1 {
					t.Errorf(
						"destroyed=%v created=%v, want fallback recreate",
						existing.DidDestroy(),
						client.CreatedSandboxes,
					)
				}
				if deferred != 0 {
					t.Errorf("OnLiveModifyDeferred calls = %d, want 0", deferred)
				}
				return
			}
			if sb != wantSB || boot != VMBootConnected {
				t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
			}
			if len(client.CreatedSandboxes) != 0 || existing.DidDestroy() {
				t.Errorf("created %v, destroyed %v; want no recreate", client.CreatedSandboxes, existing.DidDestroy())
			}
			if deferred != 1 {
				t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
			}
		})
	}
}

func TestEnsureProjectVMLiveMountsModifyFailureFallsBack(t *testing.T) {
	cases := []struct {
		name      string
		modifyErr error
		plan      *msb.SandboxModificationPlan
		wantWarn  string
	}{
		{
			name:      "modify error",
			modifyErr: errors.New("modify failed"),
			wantWarn:  "modify mounts: modify failed",
		},
		{
			name: "plan conflict",
			plan: &msb.SandboxModificationPlan{Conflicts: []msb.ModificationConflict{
				{Field: "mounts", Message: "unsupported"},
			}},
			wantWarn: "modify mounts conflicts",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			lock := &nonReentrantLock{}
			existing := &msbtest.MockSandboxHandle{
				Name_:   existingVMName,
				ID_:     "vm-modify-error",
				Status_: msb.SandboxStatusRunning,
			}
			pre := &msbtest.MockSandboxHandle{
				Name_:     existingVMName,
				ID_:       "vm-modify-error",
				Status_:   msb.SandboxStatusRunning,
				Mounts:    liveMountOldMounts(),
				ModifyErr: tc.modifyErr,
				Plan:      tc.plan,
			}
			client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
			creation := liveMountCreation(t, client, &ui, existing, true, liveMountDesiredMounts())
			creation.Seams.ProjectVMLock = lock.acquire
			fingerprints := 0
			creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
				fingerprints++
				return nil
			}

			sb, boot, err := EnsureProjectVM(context.Background(), creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if sb == nil || boot != VMBootCreated {
				t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
			}
			if !existing.DidDestroy() || len(client.CreatedSandboxes) != 1 {
				t.Errorf(
					"destroyed=%v created=%v, want fallback recreate",
					existing.DidDestroy(),
					client.CreatedSandboxes,
				)
			}
			if len(pre.ModifiedOptions) != 1 {
				t.Errorf("Modify calls = %+v, want one failed attempt", pre.ModifiedOptions)
			}
			if fingerprints != 0 {
				t.Errorf("fingerprint writes = %d, want none after a failed live modify", fingerprints)
			}
			if !warnsContaining(&ui, tc.wantWarn) || !warnsContaining(&ui, "recreating the project VM") {
				t.Errorf("warnings = %v, want %q and the recreate fallback", ui.WarnCalls, tc.wantWarn)
			}
			if lock.held || lock.acquires != 2 {
				t.Errorf("lock held=%v acquisitions=%d, want released then reacquired once", lock.held, lock.acquires)
			}
		})
	}
}

func TestEnsureProjectVMLiveMountsVerificationFailureFallsBack(t *testing.T) {
	cases := []struct {
		name     string
		post     *msbtest.MockSandboxHandle
		wantWarn string
	}{
		{
			name: "post-modify mounts mismatch",
			post: &msbtest.MockSandboxHandle{
				Name_:   existingVMName,
				ID_:     "vm-verify",
				Status_: msb.SandboxStatusRunning,
				Mounts:  liveMountOldMounts(),
			},
			wantWarn: "did not match desired state",
		},
		{
			name: "post-modify mounts read error",
			post: &msbtest.MockSandboxHandle{
				Name_:           existingVMName,
				ID_:             "vm-verify",
				Status_:         msb.SandboxStatusRunning,
				MountsStrictErr: errors.New("verify unreadable"),
			},
			wantWarn: "verify live mounts",
		},
		{
			name: "post-modify extra non-bind mount",
			post: &msbtest.MockSandboxHandle{
				Name_:   existingVMName,
				ID_:     "vm-verify",
				Status_: msb.SandboxStatusRunning,
				Mounts: map[string]msb.MountConfig{
					"/weird": msb.Mount.Named("volume", msb.MountOptions{}),
				},
			},
			wantWarn: "verify live mounts",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			existing := &msbtest.MockSandboxHandle{
				Name_:   existingVMName,
				ID_:     "vm-verify",
				Status_: msb.SandboxStatusRunning,
			}
			pre := &msbtest.MockSandboxHandle{
				Name_:   existingVMName,
				ID_:     "vm-verify",
				Status_: msb.SandboxStatusRunning,
				Mounts:  liveMountOldMounts(),
			}
			client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, tc.post)}
			creation := liveMountCreation(t, client, &ui, existing, true, liveMountDesiredMounts())
			fingerprints := 0
			creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
				fingerprints++
				return nil
			}

			sb, boot, err := EnsureProjectVM(context.Background(), creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if sb == nil || boot != VMBootCreated {
				t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
			}
			if !existing.DidDestroy() || len(client.CreatedSandboxes) != 1 {
				t.Errorf(
					"destroyed=%v created=%v, want fallback recreate",
					existing.DidDestroy(),
					client.CreatedSandboxes,
				)
			}
			if fingerprints != 0 {
				t.Errorf("fingerprint writes = %d, want none when verification fails", fingerprints)
			}
			if !warnsContaining(&ui, tc.wantWarn) || !warnsContaining(&ui, "recreating the project VM") {
				t.Errorf("warnings = %v, want %q and the recreate fallback", ui.WarnCalls, tc.wantWarn)
			}
		})
	}
}

func TestEnsureProjectVMLiveMountsFreshHandleFailureFallsBack(t *testing.T) {
	cases := []struct {
		name      string
		getHandle func(msb.SandboxHandle) func(context.Context, string) (msb.SandboxHandle, error)
		wantWarn  string
	}{
		{
			name: "missing fresh handle",
			getHandle: func(msb.SandboxHandle) func(context.Context, string) (msb.SandboxHandle, error) {
				return func(context.Context, string) (msb.SandboxHandle, error) {
					return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "not found"}
				}
			},
			wantWarn: "re-check sandbox",
		},
		{
			name: "replaced fresh handle",
			getHandle: func(pre msb.SandboxHandle) func(context.Context, string) (msb.SandboxHandle, error) {
				return getSandboxSequence(
					pre,
					&msbtest.MockSandboxHandle{Name_: existingVMName, ID_: "vm-replacement"},
				)
			},
			wantWarn: "replaced by a different sandbox",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			existing := &msbtest.MockSandboxHandle{
				Name_:   existingVMName,
				ID_:     "vm-original",
				Status_: msb.SandboxStatusRunning,
			}
			pre := &msbtest.MockSandboxHandle{
				Name_:   existingVMName,
				ID_:     "vm-original",
				Status_: msb.SandboxStatusRunning,
				Mounts:  liveMountOldMounts(),
			}
			client := &msbtest.MockMsbClient{GetSandboxFn: tc.getHandle(pre)}
			creation := liveMountCreation(t, client, &ui, existing, true, liveMountDesiredMounts())
			fingerprints := 0
			creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
				fingerprints++
				return nil
			}

			sb, boot, err := EnsureProjectVM(context.Background(), creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if sb == nil || boot != VMBootCreated {
				t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
			}
			if !existing.DidDestroy() || len(client.CreatedSandboxes) != 1 {
				t.Errorf(
					"destroyed=%v created=%v, want fallback recreate",
					existing.DidDestroy(),
					client.CreatedSandboxes,
				)
			}
			if fingerprints != 0 {
				t.Errorf("fingerprint writes = %d, want none after a fresh-handle failure", fingerprints)
			}
			if !warnsContaining(&ui, tc.wantWarn) || !warnsContaining(&ui, "recreating the project VM") {
				t.Errorf("warnings = %v, want %q and the recreate fallback", ui.WarnCalls, tc.wantWarn)
			}
		})
	}
}

func TestEnsureProjectVMLiveMountsFingerprintErrorContinues(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-fingerprint",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-fingerprint",
		Status_: msb.SandboxStatusRunning,
		Mounts:  liveMountOldMounts(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-fingerprint",
		Status_:   msb.SandboxStatusRunning,
		Mounts:    liveMountDesiredConfigs(),
		ConnectSb: wantSB,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveMountCreation(t, client, &ui, existing, true, liveMountDesiredMounts())
	var fingerprints []LiveModifyKind
	creation.WriteLiveState = func(kind LiveModifyKind, _ LivePending) error {
		fingerprints = append(fingerprints, kind)
		return errors.New("state write failed")
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootStarted {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM started", sb, boot)
	}
	if len(client.CreatedSandboxes) != 0 || existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want a fingerprint error to continue, not fall back",
			client.CreatedSandboxes, existing.DidDestroy())
	}
	if !slices.Equal(fingerprints, []LiveModifyKind{LiveModifyMounts}) {
		t.Errorf("fingerprint writes = %v, want [LiveModifyMounts]", fingerprints)
	}
	if want := "persisting live mount state: state write failed (continuing)"; !warnsContaining(&ui, want) {
		t.Errorf("warnings = %v, want %q", ui.WarnCalls, want)
	}
}

func TestEnsureProjectVMLiveEnvDaemonlessWritesNoPendingRestart(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-running",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-running",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-running",
		Status_:   msb.SandboxStatusRunning,
		Env:       liveEnvDesiredEnv(),
		ConnectSb: wantSB,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	creation.HasDaemon = false
	var writes []liveStateWrite
	creation.WriteLiveState = func(kind LiveModifyKind, pending LivePending) error {
		writes = append(writes, liveStateWrite{kind: kind, pending: pending})
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the connected VM", sb, boot)
	}
	if !reflect.DeepEqual(writes, []liveStateWrite{{kind: LiveModifyEnv, pending: LivePendingNone}}) {
		t.Errorf("live state writes = %+v, want Env with no pending daemon restart for a daemonless agent", writes)
	}
}

func TestEnsureProjectVMLiveEnvPostModifyHandleFailureFallsBack(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-post-fresh",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-post-fresh",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
	}
	calls := 0
	client := &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
		calls++
		if calls == 1 {
			return pre, nil
		}
		return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "gone"}
	}}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	writes := 0
	creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
		writes++
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil || boot != VMBootCreated {
		t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", pre.ModifiedOptions)
	}
	if writes != 0 {
		t.Errorf("live state writes = %d, want none after post-modify handle failure", writes)
	}
	if !warnsContaining(&ui, "re-check sandbox") || !warnsContaining(&ui, "recreating the project VM") {
		t.Errorf("warnings = %v, want re-check failure and recreate fallback", ui.WarnCalls)
	}
}

func TestEnsureProjectVMLiveEnvVerifyReadErrorFallsBack(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-verify-env",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-verify-env",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-verify-env",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvDesiredEnv(),
		EnvErr:  errors.New("verify unreadable"),
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	writes := 0
	creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
		writes++
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil || boot != VMBootCreated {
		t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
	}
	if writes != 0 {
		t.Errorf("live state writes = %d, want none on verification read failure", writes)
	}
	if !warnsContaining(&ui, "verify live env") || !warnsContaining(&ui, "recreating the project VM") {
		t.Errorf("warnings = %v, want verify failure and recreate fallback", ui.WarnCalls)
	}
}

// TestEnsureProjectVMLiveEnvConnectFailureAfterModifyKeepsPendingRestart pins
// the durable restart path when connecting/restarting fails after the env was
// already modified: the state write carrying PendingDaemonRestart happened
// before the connect failure so the next launch retries the daemon restart.
func TestEnsureProjectVMLiveEnvConnectFailureAfterModifyKeepsPendingRestart(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	connectErr := errors.New("connect failed")
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-after-env",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-after-env",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:      existingVMName,
		ID_:        "vm-after-env",
		Status_:    msb.SandboxStatusRunning,
		Env:        liveEnvDesiredEnv(),
		ConnectErr: connectErr,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	var writes []liveStateWrite
	creation.WriteLiveState = func(kind LiveModifyKind, pending LivePending) error {
		writes = append(writes, liveStateWrite{kind: kind, pending: pending})
		return nil
	}

	_, _, err := EnsureProjectVM(context.Background(), creation)
	if !errors.Is(err, connectErr) {
		t.Fatalf("EnsureProjectVM error = %v, want connect failure %v", err, connectErr)
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", pre.ModifiedOptions)
	}
	if !reflect.DeepEqual(writes, []liveStateWrite{{kind: LiveModifyEnv, pending: LivePendingDaemonRestart}}) {
		t.Fatalf("live state writes = %+v, want Env with PendingDaemonRestart persisted before connect", writes)
	}
	if existing.DidDestroy() || len(client.CreatedSandboxes) != 0 {
		t.Error("a failure after a successful env modify must not recreate the VM")
	}
}

func TestEnsureProjectVMLiveModifyLockFailureReturnsError(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	lockErr := errors.New("lock boom")
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-lock",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-lock",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	creation.Seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
		return nil, lockErr
	}

	_, _, err := EnsureProjectVM(context.Background(), creation)
	if !errors.Is(err, lockErr) {
		t.Fatalf("EnsureProjectVM error = %v, want lock failure %v", err, lockErr)
	}
	if len(pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none on lock failure", pre.ModifiedOptions)
	}
}

func TestEnsureProjectVMLiveModifyUnsupportedKindDefers(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-kind",
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-kind",
		Status_: msb.SandboxStatusRunning,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
	creation := liveEnvCreation(t, client, &ui, existing, false)
	creation.LiveModify = LiveModifyKind(99)
	deferred := 0
	creation.OnLiveModifyDeferred = func() { deferred++ }

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if !warnsContaining(&ui, "unsupported live modification kind") || !warnsContaining(&ui, "deferring the change") {
		t.Errorf("warnings = %v, want unsupported-kind deferral warning", ui.WarnCalls)
	}
}

func TestEnsureProjectVMLiveMountsStrictReadbackErrorRejectsBeforeStateWrite(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-strict",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:           existingVMName,
		ID_:             "vm-strict",
		Status_:         msb.SandboxStatusRunning,
		Mounts:          liveMountOldMounts(),
		MountsStrictErr: errors.New("unknown mount type: \"Future\" at guest \"/future\""),
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
	creation := liveMountCreation(t, client, &ui, existing, true, liveMountDesiredMounts())
	writes := 0
	creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
		writes++
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil || boot != VMBootCreated {
		t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
	}
	if len(pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none on strict readback error", pre.ModifiedOptions)
	}
	if writes != 0 {
		t.Errorf("live state writes = %d, want none on strict readback error", writes)
	}
	if !warnsContaining(&ui, "read live mounts") || !warnsContaining(&ui, "unknown mount type") {
		t.Errorf("warnings = %v, want strict readback error", ui.WarnCalls)
	}
}

func TestEnsureProjectVMLiveMountsConnectFailureAfterVerifyRetainsState(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	connectErr := errors.New("connect failed")
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-mount-connect",
		Status_: msb.SandboxStatusRunning,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-mount-connect",
		Status_: msb.SandboxStatusRunning,
		Mounts:  liveMountOldMounts(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:      existingVMName,
		ID_:        "vm-mount-connect",
		Status_:    msb.SandboxStatusRunning,
		Mounts:     liveMountDesiredConfigs(),
		ConnectErr: connectErr,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveMountCreation(t, client, &ui, existing, true, liveMountDesiredMounts())
	var writes []liveStateWrite
	creation.WriteLiveState = func(kind LiveModifyKind, pending LivePending) error {
		writes = append(writes, liveStateWrite{kind: kind, pending: pending})
		return nil
	}

	_, _, err := EnsureProjectVM(context.Background(), creation)
	if !errors.Is(err, connectErr) {
		t.Fatalf("EnsureProjectVM error = %v, want connect failure %v", err, connectErr)
	}
	if !reflect.DeepEqual(writes, []liveStateWrite{{kind: LiveModifyMounts, pending: LivePendingBootSetup}}) {
		t.Fatalf("live state writes = %+v, want Mounts with PendingBootSetup written before reconnect", writes)
	}
	if existing.DidDestroy() || len(client.CreatedSandboxes) != 0 {
		t.Error("a reconnect failure after mount modify must not recreate the VM")
	}
}

func TestEnsureProjectVMLiveFailureDeferResolveErrorReturnsError(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	connectErr := errors.New("connect failed")
	existing := &msbtest.MockSandboxHandle{
		Name_:      existingVMName,
		ID_:        "vm-defer-error",
		Status_:    msb.SandboxStatusRunning,
		ConnectErr: connectErr,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-defer-error",
		Status_: msb.SandboxStatusRunning,
		EnvErr:  errors.New("env unreadable"),
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
	creation := liveEnvCreation(t, client, &ui, existing, false)
	deferred := 0
	creation.OnLiveModifyDeferred = func() { deferred++ }

	_, _, err := EnsureProjectVM(context.Background(), creation)
	if !errors.Is(err, connectErr) {
		t.Fatalf("EnsureProjectVM error = %v, want connect failure %v", err, connectErr)
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if !warnsContaining(&ui, "deferring the change") || warnsContaining(&ui, "recreating the project VM") {
		t.Errorf("warnings = %v, want deferral without recreate warning", ui.WarnCalls)
	}
}

// TestEnsureProjectVMLiveFallbackClientAttachBeforeDestroyDefers pins the fresh
// attached-client check inside the exclusive recreate block: a client that
// attaches between the live-modify lock and the recreate lock makes the
// fallback defer with state unchanged and no recreate warning.
func TestEnsureProjectVMLiveFallbackClientAttachBeforeDestroyDefers(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-race",
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-race",
		Status_:   msb.SandboxStatusRunning,
		Env:       liveEnvOldEnv(),
		ModifyErr: errors.New("modify failed"),
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	var leaseRelease func()
	defer func() {
		if leaseRelease != nil {
			leaseRelease()
		}
	}()
	held := false
	acquires := 0
	creation.Seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
		if held {
			return nil, errors.New("project lock re-entered")
		}
		held = true
		acquires++
		if acquires == 2 {
			release, err := state.AcquireClientLease(creation.Key)
			if err != nil {
				return nil, err
			}
			leaseRelease = release
		}
		return func() { held = false }, nil
	}
	deferred := 0
	creation.OnLiveModifyDeferred = func() { deferred++ }
	writes := 0
	creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
		writes++
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if acquires != 2 {
		t.Errorf("lock acquisitions = %d, want live modify then fallback recreate", acquires)
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if writes != 0 {
		t.Errorf("live state writes = %d, want none on deferred fallback", writes)
	}
	if existing.DidDestroy() || len(client.CreatedSandboxes) != 0 {
		t.Error("attached-client fallback destroyed or recreated the VM")
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, "deferring the change") {
		t.Errorf("warnings = %v, want the deferral warning", ui.WarnCalls)
	}
	if strings.Contains(warnings, "recreating the project VM") {
		t.Errorf("warnings = %v, must not announce a recreate when deferring", ui.WarnCalls)
	}
}

func TestApplyLiveModifyNoneKindDefers(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-none-kind",
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-none-kind",
		Status_: msb.SandboxStatusRunning,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
	creation := liveEnvCreation(t, client, &ui, existing, false)
	creation.LiveModify = LiveModifyNone
	deferred := 0
	creation.OnLiveModifyDeferred = func() { deferred++ }

	result, err := applyLiveModify(context.Background(), creation, existingVMName)
	if err != nil {
		t.Fatalf("applyLiveModify: %v", err)
	}
	if result.outcome != liveModifyDeferred || result.sb != wantSB || result.boot != VMBootConnected {
		t.Errorf("applyLiveModify = %+v, want deferred existing VM", result)
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if !warnsContaining(&ui, "no live modification requested") {
		t.Errorf("warnings = %v, want no-live-modification failure", ui.WarnCalls)
	}
}

// TestEnsureProjectVMLiveMountsDefersWhenClientAttachedBeforeRestart pins the
// apply-lock client re-check: a client lease acquired after planning makes the
// mount modify defer without stopping/restarting the VM, mutating state, or
// writing a pending marker.
func TestEnsureProjectVMLiveMountsDefersWhenClientAttachedBeforeRestart(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-mount-client",
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-mount-client",
		Status_: msb.SandboxStatusRunning,
		Mounts:  liveMountOldMounts(),
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
	creation := liveMountCreation(t, client, &ui, existing, true, liveMountDesiredMounts())
	release, err := state.AcquireClientLease(creation.Key)
	if err != nil {
		t.Fatalf("AcquireClientLease: %v", err)
	}
	defer release()

	deferred := 0
	creation.OnLiveModifyDeferred = func() { deferred++ }
	writes := 0
	creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
		writes++
		return nil
	}
	marks := 0
	creation.MarkPendingBootSetup = func() error {
		marks++
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none when a client is attached", pre.ModifiedOptions)
	}
	if writes != 0 || marks != 0 {
		t.Errorf("state writes=%d boot marks=%d, want none on deferred mount modify", writes, marks)
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if existing.DidDestroy() || len(client.CreatedSandboxes) != 0 {
		t.Error("deferred mount modify destroyed or recreated the VM")
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, "live mount update deferred") ||
		!strings.Contains(warnings, "deferring the change") {
		t.Errorf("warnings = %v, want the deferral warning", ui.WarnCalls)
	}
	if strings.Contains(warnings, "recreating the project VM") {
		t.Errorf("warnings = %v, must not announce a recreate when deferring", ui.WarnCalls)
	}
}

// TestEnsureProjectVMLiveMountsDefersOnClientCountError pins that an incomplete
// active-client count before a mount restart fails closed: the modify defers
// without calling Modify or writing state.
func TestEnsureProjectVMLiveMountsDefersOnClientCountError(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-mount-count-error",
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-mount-count-error",
		Status_: msb.SandboxStatusRunning,
		Mounts:  liveMountOldMounts(),
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
	creation := liveMountCreation(t, client, &ui, existing, true, liveMountDesiredMounts())
	if err := os.MkdirAll(state.KeyDir(creation.Key), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(state.KeyDir(creation.Key), "clients"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	deferred := 0
	creation.OnLiveModifyDeferred = func() { deferred++ }

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none on an incomplete client count", pre.ModifiedOptions)
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if !warnsContaining(&ui, "checking active clients") || !warnsContaining(&ui, "deferring the change") {
		t.Errorf("warnings = %v, want count-error deferral", ui.WarnCalls)
	}
	if existing.DidDestroy() || len(client.CreatedSandboxes) != 0 {
		t.Error("count-error deferral destroyed or recreated the VM")
	}
}

// TestEnsureProjectVMLiveFallbackDefersOnClientCountError pins that the
// fallback recreate guard fails closed when the active-client count is
// incomplete, leaving the VM and state untouched.
func TestEnsureProjectVMLiveFallbackDefersOnClientCountError(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-fallback-count-error",
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-fallback-count-error",
		Status_:   msb.SandboxStatusRunning,
		Env:       liveEnvOldEnv(),
		ModifyErr: errors.New("modify failed"),
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	if err := os.MkdirAll(state.KeyDir(creation.Key), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(state.KeyDir(creation.Key), "clients"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	deferred := 0
	creation.OnLiveModifyDeferred = func() { deferred++ }

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if existing.DidDestroy() || len(client.CreatedSandboxes) != 0 {
		t.Error("incomplete-count fallback destroyed or recreated the VM")
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, "cannot confirm no active clients") ||
		!strings.Contains(warnings, "deferring the change") {
		t.Errorf("warnings = %v, want fail-closed deferral warning", ui.WarnCalls)
	}
	if strings.Contains(warnings, "recreating the project VM") {
		t.Errorf("warnings = %v, must not announce a recreate when deferring", ui.WarnCalls)
	}
}

// TestEnsureProjectVMLiveMountsMarksPendingBootSetupBeforeVerification pins that
// a running VM restarted by a mount modify records the boot-setup marker before
// post-modify verification, so a verification or later failure cannot lose the
// boot obligation; a stopped VM does not set the marker before verification.
func TestEnsureProjectVMLiveMountsMarksPendingBootSetupBeforeVerification(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    msb.SandboxStatus
		wantMarks int
		wantBoot  VMBoot
	}{
		{name: "running VM", status: msb.SandboxStatusRunning, wantMarks: 1, wantBoot: VMBootConnected},
		{name: "starting VM", status: msb.SandboxStatusStarting, wantMarks: 1, wantBoot: VMBootConnected},
		{name: "stopped VM", status: msb.SandboxStatusStopped, wantMarks: 0, wantBoot: VMBootStarted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			wantSB := &msbtest.MockSandbox{Name_: existingVMName}
			existing := &msbtest.MockSandboxHandle{
				Name_:     existingVMName,
				ID_:       "vm-mount-mark",
				Status_:   tc.status,
				ConnectSb: wantSB,
				StartSb:   wantSB,
			}
			pre := &msbtest.MockSandboxHandle{
				Name_:   existingVMName,
				ID_:     "vm-mount-mark",
				Status_: tc.status,
				Mounts:  liveMountOldMounts(),
			}
			post := &msbtest.MockSandboxHandle{
				Name_:           existingVMName,
				ID_:             "vm-mount-mark",
				Status_:         tc.status,
				Mounts:          liveMountDesiredConfigs(),
				MountsStrictErr: errors.New("post-modify readback failed"),
			}
			client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
			creation := liveMountCreation(t, client, &ui, existing, false, liveMountDesiredMounts())
			marks := 0
			creation.MarkPendingBootSetup = func() error {
				marks++
				if len(pre.ModifiedOptions) != 1 {
					t.Errorf("MarkPendingBootSetup ran before Modify: %+v", pre.ModifiedOptions)
				}
				return nil
			}
			writes := 0
			creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
				writes++
				return nil
			}

			sb, boot, err := EnsureProjectVM(context.Background(), creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if sb != wantSB || boot != tc.wantBoot {
				t.Errorf("EnsureProjectVM = %v, %v; want the existing VM at boot %v", sb, boot, tc.wantBoot)
			}
			if marks != tc.wantMarks {
				t.Errorf("MarkPendingBootSetup calls = %d, want %d", marks, tc.wantMarks)
			}
			if writes != 0 {
				t.Errorf("WriteLiveState calls = %d, want none on verification failure", writes)
			}
			if !warnsContaining(&ui, "verify live mounts") || !warnsContaining(&ui, "deferring the change") {
				t.Errorf("warnings = %v, want verification-failure deferral", ui.WarnCalls)
			}
		})
	}
}

// TestEnsureProjectVMLiveMountsStateWriteFailureKeepsMarkerAndWarns pins that a
// combined live-state write failure after a running mount restart warns and
// continues while the earlier set-only boot marker remains recorded, and that a
// marker-write failure likewise warns without failing the run.
func TestEnsureProjectVMLiveMountsStateWriteFailureKeepsMarkerAndWarns(t *testing.T) {
	t.Run("combined live state write fails after marker", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		wantSB := &msbtest.MockSandbox{Name_: existingVMName}
		existing := &msbtest.MockSandboxHandle{
			Name_:   existingVMName,
			ID_:     "vm-mount-write-error",
			Status_: msb.SandboxStatusRunning,
		}
		pre := &msbtest.MockSandboxHandle{
			Name_:   existingVMName,
			ID_:     "vm-mount-write-error",
			Status_: msb.SandboxStatusRunning,
			Mounts:  liveMountOldMounts(),
		}
		post := &msbtest.MockSandboxHandle{
			Name_:     existingVMName,
			ID_:       "vm-mount-write-error",
			Status_:   msb.SandboxStatusRunning,
			Mounts:    liveMountDesiredConfigs(),
			ConnectSb: wantSB,
		}
		client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
		creation := liveMountCreation(t, client, &ui, existing, true, liveMountDesiredMounts())
		var calls []string
		creation.MarkPendingBootSetup = func() error {
			calls = append(calls, "mark")
			return nil
		}
		writeErr := errors.New("state write failed")
		creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
			calls = append(calls, "write")
			return writeErr
		}

		sb, boot, err := EnsureProjectVM(context.Background(), creation)
		if err != nil {
			t.Fatalf("EnsureProjectVM: %v", err)
		}
		if sb != wantSB || boot != VMBootStarted {
			t.Errorf("EnsureProjectVM = %v, %v; want the restarted VM", sb, boot)
		}
		if !reflect.DeepEqual(calls, []string{"mark", "write"}) {
			t.Errorf("state callback order = %v, want mark before write", calls)
		}
		if !warnsContaining(&ui, "persisting live mount state") || !warnsContaining(&ui, "state write failed") {
			t.Errorf("warnings = %v, want the state-write failure warning", ui.WarnCalls)
		}
		if warnsContaining(&ui, "recreating the project VM") {
			t.Errorf("warnings = %v, must not recreate after a state-write warning", ui.WarnCalls)
		}
	})

	t.Run("set-only marker write fails and warns", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		wantSB := &msbtest.MockSandbox{Name_: existingVMName}
		existing := &msbtest.MockSandboxHandle{
			Name_:   existingVMName,
			ID_:     "vm-mark-write-error",
			Status_: msb.SandboxStatusRunning,
		}
		pre := &msbtest.MockSandboxHandle{
			Name_:   existingVMName,
			ID_:     "vm-mark-write-error",
			Status_: msb.SandboxStatusRunning,
			Mounts:  liveMountOldMounts(),
		}
		post := &msbtest.MockSandboxHandle{
			Name_:     existingVMName,
			ID_:       "vm-mark-write-error",
			Status_:   msb.SandboxStatusRunning,
			Mounts:    liveMountDesiredConfigs(),
			ConnectSb: wantSB,
		}
		client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
		creation := liveMountCreation(t, client, &ui, existing, true, liveMountDesiredMounts())
		creation.MarkPendingBootSetup = func() error {
			return errors.New("marker write failed")
		}
		creation.WriteLiveState = func(LiveModifyKind, LivePending) error { return nil }

		sb, boot, err := EnsureProjectVM(context.Background(), creation)
		if err != nil {
			t.Fatalf("EnsureProjectVM: %v", err)
		}
		if sb != wantSB || boot != VMBootStarted {
			t.Errorf("EnsureProjectVM = %v, %v; want the restarted VM", sb, boot)
		}
		if !warnsContaining(&ui, "persisting pending boot setup state") ||
			!warnsContaining(&ui, "marker write failed") {
			t.Errorf("warnings = %v, want the marker-write failure warning", ui.WarnCalls)
		}
	})
}

// TestEnsureProjectVMLiveEnvMarksReconcileBeforeModify pins that the durable
// env-reconciliation marker is written before Modify can mutate the VM.
func TestEnsureProjectVMLiveEnvMarksReconcileBeforeModify(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-env-reconcile",
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-env-reconcile",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-env-reconcile",
		Status_:   msb.SandboxStatusRunning,
		Env:       liveEnvDesiredEnv(),
		ConnectSb: wantSB,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveEnvCreation(t, client, &ui, existing, true)
	marks := 0
	creation.MarkPendingEnvReconcile = func() error {
		marks++
		if len(pre.ModifiedOptions) != 0 {
			t.Errorf("MarkPendingEnvReconcile ran after Modify: %+v", pre.ModifiedOptions)
		}
		return nil
	}
	creation.WriteLiveState = func(LiveModifyKind, LivePending) error { return nil }

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want connected VM", sb, boot)
	}
	if marks != 1 {
		t.Errorf("MarkPendingEnvReconcile calls = %d, want 1", marks)
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Errorf("Modify calls = %+v, want one", pre.ModifiedOptions)
	}
}

// TestEnsureProjectVMLiveEnvReconcileMarkerFailureSkipsModify pins that a
// failed durable marker write aborts before mutating the VM.
func TestEnsureProjectVMLiveEnvReconcileMarkerFailureSkipsModify(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-env-marker-error",
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-env-marker-error",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre)}
	creation := liveEnvCreation(t, client, &ui, existing, false)
	markErr := errors.New("marker write failed")
	creation.MarkPendingEnvReconcile = func() error { return markErr }
	creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
		t.Error("WriteLiveState ran after marker write failed")
		return nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != wantSB || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want existing VM connected", sb, boot)
	}
	if len(pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none after marker failure", pre.ModifiedOptions)
	}
	if !warnsContaining(&ui, markErr.Error()) || !warnsContaining(&ui, "mark pending env reconcile") {
		t.Errorf("warnings = %v, want marker failure warning", ui.WarnCalls)
	}
}

// TestEnsureProjectVMLiveEnvVerificationFailureKeepsReconcileMarker pins that
// a verification failure after Modify leaves the marker written and skips the
// verified state write, so the next launch can reconcile even after the host
// env is restored.
func TestEnsureProjectVMLiveEnvVerificationFailureKeepsReconcileMarker(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	wantSB := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:     existingVMName,
		ID_:       "vm-env-verify-fail",
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-env-verify-fail",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
	}
	post := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-env-verify-fail",
		Status_: msb.SandboxStatusRunning,
		Env:     liveEnvOldEnv(),
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
	creation := liveEnvCreation(t, client, &ui, existing, false)
	marked := false
	creation.MarkPendingEnvReconcile = func() error {
		marked = true
		return nil
	}
	creation.WriteLiveState = func(LiveModifyKind, LivePending) error {
		t.Error("WriteLiveState ran after verification failure")
		return nil
	}

	if _, _, err := EnsureProjectVM(context.Background(), creation); err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if !marked {
		t.Error("MarkPendingEnvReconcile did not run before Modify")
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Errorf("Modify calls = %+v, want one", pre.ModifiedOptions)
	}
	if !warnsContaining(&ui, "live env did not match desired state after modify") {
		t.Errorf("warnings = %v, want verification mismatch warning", ui.WarnCalls)
	}
}

func TestDeferLiveModifyResolveFailureReturnsError(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	connectErr := errors.New("connect failed")
	existing := &msbtest.MockSandboxHandle{
		Name_:      existingVMName,
		ID_:        "vm-defer-fail",
		Status_:    msb.SandboxStatusRunning,
		ConnectErr: connectErr,
	}
	client := &msbtest.MockMsbClient{}
	creation := liveEnvCreation(t, client, &ui, existing, false)

	if _, err := deferLiveModify(
		context.Background(),
		creation,
		existingVMName,
		errors.New("boom"),
	); !errors.Is(
		err,
		connectErr,
	) {
		t.Fatalf("deferLiveModify error = %v, want connect failure %v", err, connectErr)
	}
}
