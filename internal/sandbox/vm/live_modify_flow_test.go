package vm

import (
	"context"
	"errors"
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
	var fingerprints []LiveModifyKind
	creation.WriteLiveFingerprint = func(kind LiveModifyKind) error {
		fingerprints = append(fingerprints, kind)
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
	if !slices.Equal(fingerprints, []LiveModifyKind{LiveModifyEnv}) {
		t.Errorf("fingerprint writes = %v, want [LiveModifyEnv]", fingerprints)
	}
	if lock.held {
		t.Error("the project lock is still held after EnsureProjectVM returned")
	}
	if lock.acquires != 1 {
		t.Errorf("lock acquisitions = %d, want 1", lock.acquires)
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
	var fingerprints []LiveModifyKind
	creation.WriteLiveFingerprint = func(kind LiveModifyKind) error {
		fingerprints = append(fingerprints, kind)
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
	if !slices.Equal(fingerprints, []LiveModifyKind{LiveModifyEnv}) {
		t.Errorf("fingerprint writes = %v, want [LiveModifyEnv]", fingerprints)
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
	creation.WriteLiveFingerprint = func(LiveModifyKind) error {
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
	creation.WriteLiveFingerprint = func(LiveModifyKind) error {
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
	creation.WriteLiveFingerprint = func(LiveModifyKind) error {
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
	var fingerprints []LiveModifyKind
	creation.WriteLiveFingerprint = func(kind LiveModifyKind) error {
		fingerprints = append(fingerprints, kind)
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
	if !slices.Equal(fingerprints, []LiveModifyKind{LiveModifyEnv}) {
		t.Errorf("fingerprint writes = %v, want [LiveModifyEnv]", fingerprints)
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
			creation.WriteLiveFingerprint = func(LiveModifyKind) error {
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
	creation.WriteLiveFingerprint = func(kind LiveModifyKind) error {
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
	if want := "persisting live env fingerprint: state write failed (continuing)"; !warnsContaining(&ui, want) {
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
	creation.WriteLiveFingerprint = func(LiveModifyKind) error {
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
			creation.WriteLiveFingerprint = func(LiveModifyKind) error {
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
	var fingerprints []LiveModifyKind
	creation.WriteLiveFingerprint = func(kind LiveModifyKind) error {
		fingerprints = append(fingerprints, kind)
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
	if !slices.Equal(fingerprints, []LiveModifyKind{LiveModifyMounts}) {
		t.Errorf("fingerprint writes = %v, want [LiveModifyMounts]", fingerprints)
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
	var fingerprints []LiveModifyKind
	creation.WriteLiveFingerprint = func(kind LiveModifyKind) error {
		fingerprints = append(fingerprints, kind)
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
	if !slices.Equal(fingerprints, []LiveModifyKind{LiveModifyMounts}) {
		t.Errorf("fingerprint writes = %v, want [LiveModifyMounts]", fingerprints)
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
	var fingerprints []LiveModifyKind
	creation.WriteLiveFingerprint = func(kind LiveModifyKind) error {
		fingerprints = append(fingerprints, kind)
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
	if !slices.Equal(fingerprints, []LiveModifyKind{LiveModifyMounts}) {
		t.Errorf("fingerprint writes = %v, want [LiveModifyMounts]", fingerprints)
	}
}

func TestEnsureProjectVMLiveMountsReadFailureFallsBackOrDefers(t *testing.T) {
	cases := []struct {
		name       string
		fallback   bool
		liveMounts map[string]msb.MountConfig
		mountsErr  error
		wantWarn   string
	}{
		{
			name:      "config mounts read error falls back",
			fallback:  true,
			mountsErr: errors.New("mounts unreadable"),
			wantWarn:  "read live mounts",
		},
		{
			name:      "config mounts read error defers",
			fallback:  false,
			mountsErr: errors.New("mounts unreadable"),
			wantWarn:  "deferring",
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
				Name_:     existingVMName,
				ID_:       "vm-read-error",
				Status_:   msb.SandboxStatusRunning,
				Mounts:    tc.liveMounts,
				MountsErr: tc.mountsErr,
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
			creation.WriteLiveFingerprint = func(LiveModifyKind) error {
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
			creation.WriteLiveFingerprint = func(LiveModifyKind) error {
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
				Name_:     existingVMName,
				ID_:       "vm-verify",
				Status_:   msb.SandboxStatusRunning,
				MountsErr: errors.New("verify unreadable"),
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
			creation.WriteLiveFingerprint = func(LiveModifyKind) error {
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
			creation.WriteLiveFingerprint = func(LiveModifyKind) error {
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
	creation.WriteLiveFingerprint = func(kind LiveModifyKind) error {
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
	if want := "persisting live mount fingerprint: state write failed (continuing)"; !warnsContaining(&ui, want) {
		t.Errorf("warnings = %v, want %q", ui.WarnCalls, want)
	}
}
