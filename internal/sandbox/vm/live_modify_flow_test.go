package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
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
	creation.BeginLiveModify = func(LiveModifyKind) (string, bool, error) { return "live-token", false, nil }
	creation.CompleteLiveModify = func(LiveModifyKind, string) error { return nil }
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

type liveModifyRecorder struct {
	begins      []LiveModifyKind
	completes   []LiveModifyKind
	tokens      []string
	resumed     bool
	beginErr    error
	completeErr error
}

func installLiveModifyRecorder(creation *ProjectVMCreation) *liveModifyRecorder {
	recorder := &liveModifyRecorder{}
	creation.BeginLiveModify = func(kind LiveModifyKind) (string, bool, error) {
		recorder.begins = append(recorder.begins, kind)
		if recorder.beginErr != nil {
			return "", false, recorder.beginErr
		}
		token := kind.label() + "-token"
		recorder.tokens = append(recorder.tokens, token)
		return token, recorder.resumed, nil
	}
	creation.CompleteLiveModify = func(kind LiveModifyKind, _ string) error {
		recorder.completes = append(recorder.completes, kind)
		return recorder.completeErr
	}
	return recorder
}

func assertSingleLiveModify(t *testing.T, rec *liveModifyRecorder, kind LiveModifyKind, wantComplete bool) {
	t.Helper()
	if len(rec.begins) != 1 || rec.begins[0] != kind {
		t.Errorf("BeginLiveModify calls = %v, want [%v]", rec.begins, kind)
	}
	wantCompletes := 0
	if wantComplete {
		wantCompletes = 1
	}
	if len(rec.completes) != wantCompletes {
		t.Errorf("CompleteLiveModify calls = %v, want %d", rec.completes, wantCompletes)
	}
	if wantComplete && rec.completes[0] != kind {
		t.Errorf("CompleteLiveModify kind = %v, want %v", rec.completes[0], kind)
	}
}

func TestEnsureProjectVMLiveEnvModifiesRunningVM(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	f.connect(f.post)

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the connected VM", sb, boot)
	}
	if len(f.client.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none", f.client.CreatedSandboxes)
	}
	if f.existing.DidDestroy() || f.pre.DidDestroy() {
		t.Error("live env modify destroyed a VM")
	}
	if len(f.pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", f.pre.ModifiedOptions)
	}
	opts := f.pre.ModifiedOptions[0]
	if opts.Policy != msb.ModificationPolicyNoRestart {
		t.Errorf("Modify policy = %q, want %q", opts.Policy, msb.ModificationPolicyNoRestart)
	}
	if want := map[string]string{"HOST": "new", "ADDED": "new"}; !reflect.DeepEqual(opts.Env, want) {
		t.Errorf("Modify Env = %v, want %v", opts.Env, want)
	}
	if diff := cmp.Diff([]string{"GONE"}, opts.EnvRemove); diff != "" {
		t.Errorf("Modify EnvRemove = %v, want %v (-want +got):\n%s", opts.EnvRemove, []string{"GONE"}, diff)
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyEnv, false)
	if f.lock.held {
		t.Error("the project lock is still held after EnsureProjectVM returned")
	}
	if f.lock.acquires != 1 {
		t.Errorf("lock acquisitions = %d, want 1", f.lock.acquires)
	}
}

// TestEnsureProjectVMLiveEnvRemovesHostKeySharedWithSecret pins that removing a
// host env key that also names a secret still patches EnvRemove and verifies
// against the desired effective env (secret placeholders are not in spec.env).
func TestEnsureProjectVMLiveEnvRemovesHostKeySharedWithSecret(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	f.connect(f.post)
	f.creation.Env.Secrets = []msb.SecretEntry{
		{EnvVar: "GONE", Value: "secret-value", Placeholder: "$CUSTOM_PLACEHOLDER"},
	}

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(f.pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", f.pre.ModifiedOptions)
	}
	if diff := cmp.Diff([]string{"GONE"}, f.pre.ModifiedOptions[0].EnvRemove); diff != "" {
		t.Errorf(
			"Modify EnvRemove = %v, want %v (-want +got):\n%s",
			f.pre.ModifiedOptions[0].EnvRemove,
			[]string{"GONE"},
			diff,
		)
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyEnv, false)
}

// TestEnsureProjectVMLiveEnvModifiesStartingVMWritesPendingEnvRecord pins that a
// VM already in the active starting state writes the pending env record and
// leaves completion to the setup follow-up, because its fresh start may use
// old env.
func TestEnsureProjectVMLiveEnvModifiesStartingVMWritesPendingEnvRecord(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusStarting, true)
	f.connect(f.post)

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyEnv, false)
}

// TestEnsureProjectVMLiveEnvUnknownStatusConnectedDefersCompletion pins that a
// daemon env change whose captured status is unclassified still leaves the
// pending record for setup's daemon restart when connect-or-start reports an
// already-running VM.
func TestEnsureProjectVMLiveEnvUnknownStatusConnectedDefersCompletion(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatus("unclassified"), true)
	f.post.ConnectOrStartFn = func(context.Context) (msb.Sandbox, bool, error) {
		return f.wantSandbox, false, nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyEnv, false)
}

// TestEnsureProjectVMLiveMountsUnknownStatusConnectedMarksBootStarted pins that
// a changed mount modify whose captured status is unclassified still reports a
// booted VM when connect-or-start observes the restarted VM as connected, so
// boot-scoped setup runs and the pending record is not completed early.
func TestEnsureProjectVMLiveMountsUnknownStatusConnectedMarksBootStarted(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatus("unclassified"), true)
	f.post.ConnectOrStartFn = func(context.Context) (msb.Sandbox, bool, error) {
		return f.wantSandbox, false, nil
	}

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootStarted {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM booted", sb, boot)
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyMounts, false)
}

func TestEnsureProjectVMLiveEnvModifiesStoppedVM(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusStopped, true)
	f.connect(f.post)

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootStarted {
		t.Errorf("EnsureProjectVM = %v, %v; want the started VM", sb, boot)
	}
	if len(f.client.CreatedSandboxes) != 0 || f.existing.DidDestroy() {
		t.Errorf(
			"created %v, destroyed %v; want the existing VM kept",
			f.client.CreatedSandboxes,
			f.existing.DidDestroy(),
		)
	}
	if len(f.pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", f.pre.ModifiedOptions)
	}
	if f.pre.ModifiedOptions[0].Policy != msb.ModificationPolicyNoRestart {
		t.Errorf("Modify policy = %q, want %q", f.pre.ModifiedOptions[0].Policy, msb.ModificationPolicyNoRestart)
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyEnv, false)
}

func TestEnsureProjectVMLiveEnvModifyErrorFallsBackToRecreate(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	f.pre.ModifyErr = errors.New("modify failed")
	f.onlyPreLookup()

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil || boot != VMBootCreated {
		t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
	}
	if !f.existing.DidDestroy() {
		t.Error("fallback did not destroy the held VM")
	}
	if len(f.client.CreatedSandboxes) != 1 {
		t.Errorf("created sandboxes = %v, want one replacement", f.client.CreatedSandboxes)
	}
	if len(f.pre.ModifiedOptions) != 1 {
		t.Errorf("Modify calls = %+v, want one failed attempt", f.pre.ModifiedOptions)
	}
	if len(f.recorder.completes) != 0 {
		t.Errorf("CompleteLiveModify calls = %v, want none after a failed live modify", f.recorder.completes)
	}
	if want := "live env update failed: modify env: modify failed; recreating the project VM"; !warnsContaining(
		f.ui,
		want,
	) {
		t.Errorf("warnings = %v, want %q", f.ui.WarnCalls, want)
	}
	if f.lock.held {
		t.Error("the project lock is still held after EnsureProjectVM returned")
	}
	if f.lock.acquires != 2 {
		t.Errorf("lock acquisitions = %d, want live apply then recreate", f.lock.acquires)
	}
}

func TestEnsureProjectVMLiveEnvModifyErrorDefersWhenFallbackDisabled(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, false)
	f.connect(f.existing)
	f.onlyPreLookup()
	f.pre.ModifyErr = errors.New("modify failed")
	deferred := 0
	f.creation.OnLiveModifyDeferred = func() { deferred++ }

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(f.client.CreatedSandboxes) != 0 || f.existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want no recreate", f.client.CreatedSandboxes, f.existing.DidDestroy())
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if len(f.pre.ModifiedOptions) != 1 {
		t.Errorf("Modify calls = %+v, want one failed attempt", f.pre.ModifiedOptions)
	}
	if len(f.recorder.completes) != 0 {
		t.Errorf("CompleteLiveModify calls = %v, want none after a failed live modify", f.recorder.completes)
	}
	if want := "live env update failed: modify env: modify failed; keeping the current VM and deferring the change"; !warnsContaining(
		f.ui,
		want,
	) {
		t.Errorf("warnings = %v, want %q", f.ui.WarnCalls, want)
	}
	if warnings := strings.Join(f.ui.WarnCalls, "\n"); strings.Contains(warnings, "recreating the project VM") {
		t.Errorf("warnings = %v, must not recreate with fallback disabled", f.ui.WarnCalls)
	}
	if f.lock.held {
		t.Error("the project lock is still held after EnsureProjectVM returned")
	}
	if f.lock.acquires != 1 {
		t.Errorf("lock acquisitions = %d, want 1", f.lock.acquires)
	}
}

func TestEnsureProjectVMLiveEnvPlanConflictFallsBack(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	f.pre.Plan = &msb.SandboxModificationPlan{Conflicts: []msb.ModificationConflict{
		{Field: "env", Message: "requires restart"},
	}}
	f.onlyPreLookup()

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil || boot != VMBootCreated {
		t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
	}
	if !f.existing.DidDestroy() || len(f.client.CreatedSandboxes) != 1 {
		t.Errorf("destroyed=%v created=%v, want fallback recreate", f.existing.DidDestroy(), f.client.CreatedSandboxes)
	}
	if len(f.recorder.completes) != 0 {
		t.Errorf("CompleteLiveModify calls = %v, want none after a plan conflict", f.recorder.completes)
	}
	if !warnsContaining(f.ui, "recreating the project VM") {
		t.Errorf("warnings = %v, want the recreate fallback warning", f.ui.WarnCalls)
	}
}

func TestEnsureProjectVMLiveEnvAlreadyMatchingSkipsModify(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	f.connect(f.post)
	f.pre.Env = liveEnvDesiredEnv()

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(f.pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none when env already matches", f.pre.ModifiedOptions)
	}
	if len(f.client.CreatedSandboxes) != 0 || f.existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want no recreate", f.client.CreatedSandboxes, f.existing.DidDestroy())
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyEnv, false)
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
			f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, tc.fallback)
			f.connect(f.existing)
			f.pre.EnvErr = errors.New("config unreadable")
			f.onlyPreLookup()
			deferred := 0
			f.creation.OnLiveModifyDeferred = func() { deferred++ }

			sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if len(f.pre.ModifiedOptions) != 0 {
				t.Errorf("Modify calls = %+v, want none after a readback error", f.pre.ModifiedOptions)
			}
			if len(f.recorder.begins) != 0 || len(f.recorder.completes) != 0 {
				t.Errorf(
					"live modify callbacks begins=%v completes=%v, want none after a readback error",
					f.recorder.begins,
					f.recorder.completes,
				)
			}
			if tc.fallback {
				if sb == nil || boot != VMBootCreated {
					t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
				}
				if !f.existing.DidDestroy() || len(f.client.CreatedSandboxes) != 1 {
					t.Errorf(
						"destroyed=%v created=%v, want fallback recreate",
						f.existing.DidDestroy(),
						f.client.CreatedSandboxes,
					)
				}
				if deferred != 0 {
					t.Errorf("OnLiveModifyDeferred calls = %d, want 0", deferred)
				}
				if !warnsContaining(f.ui, "recreating the project VM") {
					t.Errorf("warnings = %v, want the recreate fallback warning", f.ui.WarnCalls)
				}
				return
			}
			if sb != f.wantSandbox || boot != VMBootConnected {
				t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
			}
			if len(f.client.CreatedSandboxes) != 0 || f.existing.DidDestroy() {
				t.Errorf(
					"created %v, destroyed %v; want no recreate",
					f.client.CreatedSandboxes,
					f.existing.DidDestroy(),
				)
			}
			if deferred != 1 {
				t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
			}
			if !warnsContaining(f.ui, "deferring") {
				t.Errorf("warnings = %v, want the deferred warning", f.ui.WarnCalls)
			}
		})
	}
}

func TestEnsureProjectVMLiveEnvCompletionErrorContinues(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	f.connect(f.post)
	f.creation.HasDaemon = false
	f.recorder.completeErr = errors.New("state write failed")

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(f.client.CreatedSandboxes) != 0 || f.existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want a fingerprint error to continue, not fall back",
			f.client.CreatedSandboxes, f.existing.DidDestroy())
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyEnv, true)
	if want := "persisting live env state: state write failed (continuing)"; !warnsContaining(f.ui, want) {
		t.Errorf("warnings = %v, want %q", f.ui.WarnCalls, want)
	}
}

func TestEnsureProjectVMLiveEnvVerificationMismatchFallsBack(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	f.post.Env = liveEnvOldEnv()

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil || boot != VMBootCreated {
		t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
	}
	if !f.existing.DidDestroy() || len(f.client.CreatedSandboxes) != 1 {
		t.Errorf("destroyed=%v created=%v, want fallback recreate", f.existing.DidDestroy(), f.client.CreatedSandboxes)
	}
	if len(f.recorder.completes) != 0 {
		t.Errorf("CompleteLiveModify calls = %v, want none when verification mismatches", f.recorder.completes)
	}
	if !warnsContaining(f.ui, "recreating the project VM") {
		t.Errorf("warnings = %v, want the recreate fallback warning", f.ui.WarnCalls)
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
			f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
			f.client.GetSandboxFn = tc.getHandle

			sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if sb == nil || boot != VMBootCreated {
				t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
			}
			if !f.existing.DidDestroy() || len(f.client.CreatedSandboxes) != 1 {
				t.Errorf(
					"destroyed=%v created=%v, want fallback recreate",
					f.existing.DidDestroy(),
					f.client.CreatedSandboxes,
				)
			}
			if len(f.recorder.completes) != 0 {
				t.Errorf("CompleteLiveModify calls = %v, want none after a fresh-handle failure", f.recorder.completes)
			}
			if !warnsContaining(f.ui, tc.wantWarn) || !warnsContaining(f.ui, "recreating the project VM") {
				t.Errorf("warnings = %v, want %q and the recreate fallback", f.ui.WarnCalls, tc.wantWarn)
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
	creation.BeginLiveModify = func(LiveModifyKind) (string, bool, error) { return "live-token", false, nil }
	creation.CompleteLiveModify = func(LiveModifyKind, string) error { return nil }
	creation.Config.Mounts = desired
	return creation
}

// liveFlowFixture builds the common existing/pre/post handle trio, lookup
// sequence, project lock, and live-modify recorder for the flow tests. Tests
// mutate its fields for scenario-specific errors, statuses, and callbacks.
type liveFlowFixture struct {
	ui          *termiotest.Mock
	lock        *nonReentrantLock
	wantSandbox *msbtest.MockSandbox
	existing    *msbtest.MockSandboxHandle
	pre         *msbtest.MockSandboxHandle
	post        *msbtest.MockSandboxHandle
	client      *msbtest.MockMsbClient
	creation    ProjectVMCreation
	recorder    *liveModifyRecorder
}

func newLiveFlowFixture(
	t *testing.T,
	kind LiveModifyKind,
	status msb.SandboxStatus,
	fallbackRecreate bool,
) *liveFlowFixture {
	t.Helper()
	ui := termiotest.NewTestMock(t)
	lock := &nonReentrantLock{}
	wantSandbox := &msbtest.MockSandbox{Name_: existingVMName}
	existing := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-live",
		Status_: status,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-live",
		Status_: status,
	}
	post := &msbtest.MockSandboxHandle{
		Name_:   existingVMName,
		ID_:     "vm-live",
		Status_: status,
	}
	client := &msbtest.MockMsbClient{}
	var creation ProjectVMCreation
	if kind == LiveModifyMounts {
		pre.Mounts = liveMountOldMounts()
		post.Mounts = liveMountDesiredConfigs()
		creation = liveMountCreation(t, client, &ui, existing, fallbackRecreate, liveMountDesiredMounts())
	} else {
		pre.Env = liveEnvOldEnv()
		post.Env = liveEnvDesiredEnv()
		creation = liveEnvCreation(t, client, &ui, existing, fallbackRecreate)
	}
	creation.Seams.ProjectVMLock = lock.acquire
	recorder := installLiveModifyRecorder(&creation)
	f := &liveFlowFixture{
		ui:          &ui,
		lock:        lock,
		wantSandbox: wantSandbox,
		existing:    existing,
		pre:         pre,
		post:        post,
		client:      client,
		creation:    creation,
		recorder:    recorder,
	}
	f.useSandboxSequence(pre, post)
	return f
}

// useSandboxSequence makes the client serve handles in order, then keep
// returning the last one while the held VM exists so the live-status re-check
// sees it; a destroyed VM reports absent for the fallback's post-destroy re-check.
func (f *liveFlowFixture) useSandboxSequence(handles ...msb.SandboxHandle) {
	next := getSandboxSequence(handles...)
	var last msb.SandboxHandle
	if len(handles) > 0 {
		last = handles[len(handles)-1]
	}
	f.client.GetSandboxFn = func(ctx context.Context, name string) (msb.SandboxHandle, error) {
		if f.existing.DidDestroy() {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "not found"}
		}
		handle, err := next(ctx, name)
		if err == nil || last == nil {
			return handle, err
		}
		if !msb.IsNotFound(err) {
			return nil, err
		}
		return last, nil
	}
}

// connect gives handle the fixture sandbox for its status-matched
// connect-or-start path, so a wrong-handle resolution returns a different
// sandbox.
func (f *liveFlowFixture) connect(handle *msbtest.MockSandboxHandle) {
	if handle.Status_ == msb.SandboxStatusRunning || handle.Status_ == msb.SandboxStatusStarting {
		handle.ConnectSb = f.wantSandbox
		return
	}
	handle.StartSb = f.wantSandbox
}

// onlyPreLookup restricts the fixture client to the pre handle while the held
// VM exists, and reports it absent once destroyed.
func (f *liveFlowFixture) onlyPreLookup() {
	f.useSandboxSequence(f.pre)
}

func TestEnsureProjectVMLiveMountsModifiesRunningVM(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatusRunning, true)
	f.connect(f.post)

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootStarted {
		t.Errorf("EnsureProjectVM = %v, %v; want the started VM", sb, boot)
	}
	if len(f.client.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none", f.client.CreatedSandboxes)
	}
	if f.existing.DidDestroy() || f.pre.DidDestroy() || f.post.DidDestroy() {
		t.Error("live mount modify destroyed a VM")
	}
	if len(f.pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", f.pre.ModifiedOptions)
	}
	opts := f.pre.ModifiedOptions[0]
	if opts.Policy != msb.ModificationPolicyRestart {
		t.Errorf("Modify policy = %q, want %q", opts.Policy, msb.ModificationPolicyRestart)
	}
	wantMounts := map[string]msb.MountConfig{
		"/data":  msb.Mount.Bind("/host/new", msb.MountOptions{Readonly: true}),
		"/added": msb.Mount.Bind("/host/added", msb.MountOptions{}),
	}
	if diff := cmp.Diff(wantMounts, opts.Mounts); diff != "" {
		t.Errorf("Modify Mounts = %+v, want %+v (-want +got):\n%s", opts.Mounts, wantMounts, diff)
	}
	if diff := cmp.Diff([]string{"/removed"}, opts.MountsRemove); diff != "" {
		t.Errorf("Modify MountsRemove = %v, want %v (-want +got):\n%s", opts.MountsRemove, []string{"/removed"}, diff)
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyMounts, false)
	if f.lock.held {
		t.Error("the project lock is still held after EnsureProjectVM returned")
	}
	if f.lock.acquires != 1 {
		t.Errorf("lock acquisitions = %d, want 1", f.lock.acquires)
	}
}

func TestEnsureProjectVMLiveMountsModifiesStoppedVM(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatusStopped, true)
	f.connect(f.post)

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootStarted {
		t.Errorf("EnsureProjectVM = %v, %v; want the started VM", sb, boot)
	}
	if len(f.client.CreatedSandboxes) != 0 || f.existing.DidDestroy() {
		t.Errorf(
			"created %v, destroyed %v; want the existing VM kept",
			f.client.CreatedSandboxes,
			f.existing.DidDestroy(),
		)
	}
	if len(f.pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", f.pre.ModifiedOptions)
	}
	if f.pre.ModifiedOptions[0].Policy != msb.ModificationPolicyRestart {
		t.Errorf("Modify policy = %q, want %q", f.pre.ModifiedOptions[0].Policy, msb.ModificationPolicyRestart)
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyMounts, false)
}

// TestEnsureProjectVMLiveMountsModifiesStartingVMForcesBootStarted pins that a
// mount modify on an actively starting VM marks the boot obligation and reports
// VMBootStarted so boot-scoped setup runs after the restart.
func TestEnsureProjectVMLiveMountsModifiesStartingVMForcesBootStarted(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatusStarting, true)
	f.connect(f.post)

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootStarted {
		t.Errorf("EnsureProjectVM = %v, %v; want the restarted VM started", sb, boot)
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyMounts, false)
}

func TestEnsureProjectVMLiveMountsAlreadyMatchingSkipsModify(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatusRunning, true)
	f.connect(f.pre)
	f.onlyPreLookup()
	f.pre.Mounts = liveMountDesiredConfigs()

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(f.pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none when mounts already match", f.pre.ModifiedOptions)
	}
	if len(f.client.CreatedSandboxes) != 0 || f.existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want no recreate", f.client.CreatedSandboxes, f.existing.DidDestroy())
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyMounts, true)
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
			f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatusRunning, tc.fallback)
			f.connect(f.existing)
			f.creation.Config.Mounts = mounts.Mounts{"/data": {Source: "/host/data"}}
			f.pre.Mounts = tc.liveMounts
			f.pre.MountsStrictErr = tc.mountsStrictErr
			f.onlyPreLookup()
			deferred := 0
			f.creation.OnLiveModifyDeferred = func() { deferred++ }

			sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if len(f.pre.ModifiedOptions) != 0 {
				t.Errorf("Modify calls = %+v, want none after a read failure", f.pre.ModifiedOptions)
			}
			if len(f.recorder.begins) != 0 || len(f.recorder.completes) != 0 {
				t.Errorf(
					"live modify callbacks begins=%v completes=%v, want none after a read failure",
					f.recorder.begins,
					f.recorder.completes,
				)
			}
			if !warnsContaining(f.ui, tc.wantWarn) {
				t.Errorf("warnings = %v, want %q", f.ui.WarnCalls, tc.wantWarn)
			}
			if tc.fallback {
				if sb == nil || boot != VMBootCreated {
					t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
				}
				if !f.existing.DidDestroy() || len(f.client.CreatedSandboxes) != 1 {
					t.Errorf(
						"destroyed=%v created=%v, want fallback recreate",
						f.existing.DidDestroy(),
						f.client.CreatedSandboxes,
					)
				}
				if deferred != 0 {
					t.Errorf("OnLiveModifyDeferred calls = %d, want 0", deferred)
				}
				return
			}
			if sb != f.wantSandbox || boot != VMBootConnected {
				t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
			}
			if len(f.client.CreatedSandboxes) != 0 || f.existing.DidDestroy() {
				t.Errorf(
					"created %v, destroyed %v; want no recreate",
					f.client.CreatedSandboxes,
					f.existing.DidDestroy(),
				)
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
			f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatusRunning, true)
			f.pre.ModifyErr = tc.modifyErr
			f.pre.Plan = tc.plan
			f.onlyPreLookup()

			sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if sb == nil || boot != VMBootCreated {
				t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
			}
			if !f.existing.DidDestroy() || len(f.client.CreatedSandboxes) != 1 {
				t.Errorf(
					"destroyed=%v created=%v, want fallback recreate",
					f.existing.DidDestroy(),
					f.client.CreatedSandboxes,
				)
			}
			if len(f.pre.ModifiedOptions) != 1 {
				t.Errorf("Modify calls = %+v, want one failed attempt", f.pre.ModifiedOptions)
			}
			if len(f.recorder.completes) != 0 {
				t.Errorf("CompleteLiveModify calls = %v, want none after a failed live modify", f.recorder.completes)
			}
			if !warnsContaining(f.ui, tc.wantWarn) || !warnsContaining(f.ui, "recreating the project VM") {
				t.Errorf("warnings = %v, want %q and the recreate fallback", f.ui.WarnCalls, tc.wantWarn)
			}
			if f.lock.held || f.lock.acquires != 2 {
				t.Errorf(
					"lock held=%v acquisitions=%d, want released then reacquired once",
					f.lock.held,
					f.lock.acquires,
				)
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
				ID_:     "vm-live",
				Status_: msb.SandboxStatusRunning,
				Mounts:  liveMountOldMounts(),
			},
			wantWarn: "did not match desired state",
		},
		{
			name: "post-modify mounts read error",
			post: &msbtest.MockSandboxHandle{
				Name_:           existingVMName,
				ID_:             "vm-live",
				Status_:         msb.SandboxStatusRunning,
				MountsStrictErr: errors.New("verify unreadable"),
			},
			wantWarn: "verify live mounts",
		},
		{
			name: "post-modify extra non-bind mount",
			post: &msbtest.MockSandboxHandle{
				Name_:   existingVMName,
				ID_:     "vm-live",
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
			f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatusRunning, true)
			f.post = tc.post
			f.useSandboxSequence(f.pre, f.post)

			sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if sb == nil || boot != VMBootCreated {
				t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
			}
			if !f.existing.DidDestroy() || len(f.client.CreatedSandboxes) != 1 {
				t.Errorf(
					"destroyed=%v created=%v, want fallback recreate",
					f.existing.DidDestroy(),
					f.client.CreatedSandboxes,
				)
			}
			if len(f.recorder.begins) != 1 || len(f.recorder.completes) != 0 {
				t.Errorf(
					"live modify callbacks begins=%v completes=%v, want pending record recorded and no completion when verification fails",
					f.recorder.begins,
					f.recorder.completes,
				)
			}
			if !warnsContaining(f.ui, tc.wantWarn) || !warnsContaining(f.ui, "recreating the project VM") {
				t.Errorf("warnings = %v, want %q and the recreate fallback", f.ui.WarnCalls, tc.wantWarn)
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
			f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatusRunning, true)
			f.client.GetSandboxFn = tc.getHandle(f.pre)

			sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if sb == nil || boot != VMBootCreated {
				t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
			}
			if !f.existing.DidDestroy() || len(f.client.CreatedSandboxes) != 1 {
				t.Errorf(
					"destroyed=%v created=%v, want fallback recreate",
					f.existing.DidDestroy(),
					f.client.CreatedSandboxes,
				)
			}
			if len(f.recorder.completes) != 0 {
				t.Errorf("CompleteLiveModify calls = %v, want none after a fresh-handle failure", f.recorder.completes)
			}
			if !warnsContaining(f.ui, tc.wantWarn) || !warnsContaining(f.ui, "recreating the project VM") {
				t.Errorf("warnings = %v, want %q and the recreate fallback", f.ui.WarnCalls, tc.wantWarn)
			}
		})
	}
}

func TestEnsureProjectVMLiveMountsCompletionErrorContinues(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatusRunning, true)
	f.connect(f.pre)
	f.pre.Mounts = liveMountDesiredConfigs()
	f.onlyPreLookup()
	f.recorder.completeErr = errors.New("state write failed")

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(f.client.CreatedSandboxes) != 0 || f.existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want a completion error to continue, not fall back",
			f.client.CreatedSandboxes, f.existing.DidDestroy())
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyMounts, true)
	if want := "persisting live mount state: state write failed (continuing)"; !warnsContaining(f.ui, want) {
		t.Errorf("warnings = %v, want %q", f.ui.WarnCalls, want)
	}
}

// TestEnsureProjectVMLiveEnvDaemonlessCompletesPendingRecord pins that a
// daemonless env change has no setup follow-up and commits the verified
// fingerprint while clearing the pending env record immediately.
func TestEnsureProjectVMLiveEnvDaemonlessCompletesPendingRecord(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	f.connect(f.post)
	f.creation.HasDaemon = false

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the connected VM", sb, boot)
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyEnv, true)
}

func TestEnsureProjectVMLiveEnvPostModifyHandleFailureFallsBack(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	calls := 0
	f.client.GetSandboxFn = func(context.Context, string) (msb.SandboxHandle, error) {
		calls++
		if calls == 1 {
			return f.pre, nil
		}
		return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "gone"}
	}

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil || boot != VMBootCreated {
		t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
	}
	if len(f.pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", f.pre.ModifiedOptions)
	}
	if len(f.recorder.completes) != 0 {
		t.Errorf("CompleteLiveModify calls = %v, want none after post-modify handle failure", f.recorder.completes)
	}
	if !warnsContaining(f.ui, "re-check sandbox") || !warnsContaining(f.ui, "recreating the project VM") {
		t.Errorf("warnings = %v, want re-check failure and recreate fallback", f.ui.WarnCalls)
	}
}

func TestEnsureProjectVMLiveEnvVerifyReadErrorFallsBack(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	f.post.EnvErr = errors.New("verify unreadable")

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil || boot != VMBootCreated {
		t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
	}
	if len(f.recorder.completes) != 0 {
		t.Errorf("CompleteLiveModify calls = %v, want none on verification read failure", f.recorder.completes)
	}
	if !warnsContaining(f.ui, "verify live env") || !warnsContaining(f.ui, "recreating the project VM") {
		t.Errorf("warnings = %v, want verify failure and recreate fallback", f.ui.WarnCalls)
	}
}

// TestEnsureProjectVMLiveEnvConnectFailureAfterModifyKeepsPendingRecord pins
// the durable follow-up path when connecting/restarting fails after the env was
// already modified: the pending env record was written before Modify, so the
// next launch resumes the daemon restart even though setup never ran.
func TestEnsureProjectVMLiveEnvConnectFailureAfterModifyKeepsPendingRecord(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	connectErr := errors.New("connect failed")
	f.post.ConnectErr = connectErr

	_, _, err := EnsureProjectVM(context.Background(), f.creation)
	if !errors.Is(err, connectErr) {
		t.Fatalf("EnsureProjectVM error = %v, want connect failure %v", err, connectErr)
	}
	if len(f.pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", f.pre.ModifiedOptions)
	}
	if len(f.recorder.begins) != 1 || f.recorder.begins[0] != LiveModifyEnv {
		t.Fatalf("BeginLiveModify calls = %v, want [env] recorded before connect", f.recorder.begins)
	}
	if len(f.recorder.completes) != 0 {
		t.Fatalf("CompleteLiveModify calls = %v, want none on connect failure", f.recorder.completes)
	}
	if f.existing.DidDestroy() || len(f.client.CreatedSandboxes) != 0 {
		t.Error("a failure after a successful env modify must not recreate the VM")
	}
}

func TestEnsureProjectVMLiveModifyLockFailureReturnsError(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	f.onlyPreLookup()
	lockErr := errors.New("lock boom")
	f.creation.Seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
		return nil, lockErr
	}

	_, _, err := EnsureProjectVM(context.Background(), f.creation)
	if !errors.Is(err, lockErr) {
		t.Fatalf("EnsureProjectVM error = %v, want lock failure %v", err, lockErr)
	}
	if len(f.pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none on lock failure", f.pre.ModifiedOptions)
	}
}

func TestEnsureProjectVMLiveModifyUnsupportedKindDefers(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, false)
	f.connect(f.existing)
	f.onlyPreLookup()
	f.creation.LiveModify = LiveModifyKind(99)
	deferred := 0
	f.creation.OnLiveModifyDeferred = func() { deferred++ }

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if !warnsContaining(f.ui, "unsupported live modification kind") || !warnsContaining(f.ui, "deferring the change") {
		t.Errorf("warnings = %v, want unsupported-kind deferral warning", f.ui.WarnCalls)
	}
}

func TestEnsureProjectVMLiveMountsStrictReadbackErrorRejectsBeforeStateWrite(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatusRunning, true)
	f.pre.MountsStrictErr = errors.New("unknown mount type: \"Future\" at guest \"/future\"")
	f.onlyPreLookup()

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb == nil || boot != VMBootCreated {
		t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
	}
	if len(f.pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none on strict readback error", f.pre.ModifiedOptions)
	}
	if len(f.recorder.begins) != 0 || len(f.recorder.completes) != 0 {
		t.Errorf(
			"live modify callbacks begins=%v completes=%v, want none on strict readback error",
			f.recorder.begins,
			f.recorder.completes,
		)
	}
	if !warnsContaining(f.ui, "read live mounts") || !warnsContaining(f.ui, "unknown mount type") {
		t.Errorf("warnings = %v, want strict readback error", f.ui.WarnCalls)
	}
}

func TestEnsureProjectVMLiveMountsConnectFailureAfterVerifyRetainsState(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatusRunning, true)
	connectErr := errors.New("connect failed")
	f.post.ConnectErr = connectErr

	_, _, err := EnsureProjectVM(context.Background(), f.creation)
	if !errors.Is(err, connectErr) {
		t.Fatalf("EnsureProjectVM error = %v, want connect failure %v", err, connectErr)
	}
	if len(f.recorder.begins) != 1 || f.recorder.begins[0] != LiveModifyMounts {
		t.Fatalf("BeginLiveModify calls = %v, want [mount] written before reconnect", f.recorder.begins)
	}
	if len(f.recorder.completes) != 0 {
		t.Fatalf("CompleteLiveModify calls = %v, want none on reconnect failure", f.recorder.completes)
	}
	if f.existing.DidDestroy() || len(f.client.CreatedSandboxes) != 0 {
		t.Error("a reconnect failure after mount modify must not recreate the VM")
	}
}

func TestEnsureProjectVMLiveFailureDeferResolveErrorReturnsError(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, false)
	f.onlyPreLookup()
	connectErr := errors.New("connect failed")
	f.existing.ConnectErr = connectErr
	f.pre.EnvErr = errors.New("env unreadable")
	deferred := 0
	f.creation.OnLiveModifyDeferred = func() { deferred++ }

	_, _, err := EnsureProjectVM(context.Background(), f.creation)
	if !errors.Is(err, connectErr) {
		t.Fatalf("EnsureProjectVM error = %v, want connect failure %v", err, connectErr)
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if !warnsContaining(f.ui, "deferring the change") || warnsContaining(f.ui, "recreating the project VM") {
		t.Errorf("warnings = %v, want deferral without recreate warning", f.ui.WarnCalls)
	}
}

// TestEnsureProjectVMLiveFallbackClientAttachBeforeDestroyDefers pins the fresh
// attached-client check inside the exclusive recreate block: a client that
// attaches between the live-modify lock and the recreate lock makes the
// fallback defer with state unchanged and no recreate warning.
func TestEnsureProjectVMLiveFallbackClientAttachBeforeDestroyDefers(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	f.connect(f.existing)
	f.onlyPreLookup()
	f.pre.ModifyErr = errors.New("modify failed")
	var leaseRelease func()
	defer func() {
		if leaseRelease != nil {
			leaseRelease()
		}
	}()
	held := false
	acquires := 0
	f.creation.Seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
		if held {
			return nil, errors.New("project lock re-entered")
		}
		held = true
		acquires++
		if acquires == 2 {
			release, err := state.AcquireClientLease(f.creation.Key)
			if err != nil {
				return nil, err
			}
			leaseRelease = release
		}
		return func() { held = false }, nil
	}
	deferred := 0
	f.creation.OnLiveModifyDeferred = func() { deferred++ }

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if acquires != 2 {
		t.Errorf("lock acquisitions = %d, want live modify then fallback recreate", acquires)
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if len(f.recorder.completes) != 0 {
		t.Errorf("CompleteLiveModify calls = %v, want none on deferred fallback", f.recorder.completes)
	}
	if f.existing.DidDestroy() || len(f.client.CreatedSandboxes) != 0 {
		t.Error("attached-client fallback destroyed or recreated the VM")
	}
	warnings := strings.Join(f.ui.WarnCalls, "\n")
	if !strings.Contains(warnings, "deferring the change") {
		t.Errorf("warnings = %v, want the deferral warning", f.ui.WarnCalls)
	}
	if strings.Contains(warnings, "recreating the project VM") {
		t.Errorf("warnings = %v, must not announce a recreate when deferring", f.ui.WarnCalls)
	}
}

func TestApplyLiveModifyNoneKindDefers(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, false)
	f.connect(f.existing)
	f.onlyPreLookup()
	f.creation.LiveModify = LiveModifyNone
	deferred := 0
	f.creation.OnLiveModifyDeferred = func() { deferred++ }

	result, err := applyLiveModify(context.Background(), f.creation, existingVMName)
	if err != nil {
		t.Fatalf("applyLiveModify: %v", err)
	}
	if result.outcome != liveModifyDeferred || result.sb != f.wantSandbox || result.boot != VMBootConnected {
		t.Errorf("applyLiveModify = %+v, want deferred existing VM", result)
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if !warnsContaining(f.ui, "no live modification requested") {
		t.Errorf("warnings = %v, want no-live-modification failure", f.ui.WarnCalls)
	}
}

// TestEnsureProjectVMLiveMountsDefersWhenClientAttachedBeforeRestart pins the
// apply-lock client re-check: a client lease acquired after planning makes the
// mount modify defer without stopping/restarting the VM, mutating state, or
// writing a pending live-modify record.
func TestEnsureProjectVMLiveMountsDefersWhenClientAttachedBeforeRestart(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatusRunning, true)
	f.connect(f.existing)
	f.onlyPreLookup()
	release, err := state.AcquireClientLease(f.creation.Key)
	if err != nil {
		t.Fatalf("AcquireClientLease: %v", err)
	}
	defer release()

	deferred := 0
	f.creation.OnLiveModifyDeferred = func() { deferred++ }

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(f.pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none when a client is attached", f.pre.ModifiedOptions)
	}
	if len(f.recorder.begins) != 0 || len(f.recorder.completes) != 0 {
		t.Errorf(
			"live modify callbacks begins=%v completes=%v, want none on deferred mount modify",
			f.recorder.begins,
			f.recorder.completes,
		)
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if f.existing.DidDestroy() || len(f.client.CreatedSandboxes) != 0 {
		t.Error("deferred mount modify destroyed or recreated the VM")
	}
	warnings := strings.Join(f.ui.WarnCalls, "\n")
	if !strings.Contains(warnings, "live mount update deferred") ||
		!strings.Contains(warnings, "deferring the change") {
		t.Errorf("warnings = %v, want the deferral warning", f.ui.WarnCalls)
	}
	if strings.Contains(warnings, "recreating the project VM") {
		t.Errorf("warnings = %v, must not announce a recreate when deferring", f.ui.WarnCalls)
	}
}

// TestEnsureProjectVMLiveMountsDefersOnClientCountError pins that an incomplete
// active-client count before a mount restart fails closed: the modify defers
// without calling Modify or writing state.
func TestEnsureProjectVMLiveMountsDefersOnClientCountError(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatusRunning, true)
	f.connect(f.existing)
	f.onlyPreLookup()
	if err := os.MkdirAll(state.KeyDir(f.creation.Key), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(state.KeyDir(f.creation.Key), "clients"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	deferred := 0
	f.creation.OnLiveModifyDeferred = func() { deferred++ }

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(f.pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none on an incomplete client count", f.pre.ModifiedOptions)
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if !warnsContaining(f.ui, "checking active clients") || !warnsContaining(f.ui, "deferring the change") {
		t.Errorf("warnings = %v, want count-error deferral", f.ui.WarnCalls)
	}
	if f.existing.DidDestroy() || len(f.client.CreatedSandboxes) != 0 {
		t.Error("count-error deferral destroyed or recreated the VM")
	}
}

// TestEnsureProjectVMLiveFallbackDefersOnClientCountError pins that the
// fallback recreate guard fails closed when the active-client count is
// incomplete, leaving the VM and state untouched.
func TestEnsureProjectVMLiveFallbackDefersOnClientCountError(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	f.connect(f.existing)
	f.onlyPreLookup()
	f.pre.ModifyErr = errors.New("modify failed")
	if err := os.MkdirAll(state.KeyDir(f.creation.Key), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(state.KeyDir(f.creation.Key), "clients"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	deferred := 0
	f.creation.OnLiveModifyDeferred = func() { deferred++ }

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if deferred != 1 {
		t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
	}
	if f.existing.DidDestroy() || len(f.client.CreatedSandboxes) != 0 {
		t.Error("incomplete-count fallback destroyed or recreated the VM")
	}
	warnings := strings.Join(f.ui.WarnCalls, "\n")
	if !strings.Contains(warnings, "cannot confirm no active clients") ||
		!strings.Contains(warnings, "deferring the change") {
		t.Errorf("warnings = %v, want fail-closed deferral warning", f.ui.WarnCalls)
	}
	if strings.Contains(warnings, "recreating the project VM") {
		t.Errorf("warnings = %v, must not announce a recreate when deferring", f.ui.WarnCalls)
	}
}

// TestEnsureProjectVMLiveMountsRecordsPendingBeforeModify pins that a mount
// modify writes the durable pending record before Modify can mutate the VM, for
// running, starting, and stopped VMs alike, and that a verification failure
// leaves the record without completing it.
func TestEnsureProjectVMLiveMountsRecordsPendingBeforeModify(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   msb.SandboxStatus
		wantBoot VMBoot
	}{
		{name: "running VM", status: msb.SandboxStatusRunning, wantBoot: VMBootConnected},
		{name: "starting VM", status: msb.SandboxStatusStarting, wantBoot: VMBootConnected},
		{name: "stopped VM", status: msb.SandboxStatusStopped, wantBoot: VMBootStarted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLiveFlowFixture(t, LiveModifyMounts, tc.status, false)
			f.connect(f.existing)
			f.post.MountsStrictErr = errors.New("post-modify readback failed")
			begin := f.creation.BeginLiveModify
			f.creation.BeginLiveModify = func(kind LiveModifyKind) (string, bool, error) {
				if len(f.pre.ModifiedOptions) != 0 {
					t.Errorf("BeginLiveModify ran after Modify: %+v", f.pre.ModifiedOptions)
				}
				return begin(kind)
			}

			sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if sb != f.wantSandbox || boot != tc.wantBoot {
				t.Errorf("EnsureProjectVM = %v, %v; want the existing VM at boot %v", sb, boot, tc.wantBoot)
			}
			assertSingleLiveModify(t, f.recorder, LiveModifyMounts, false)
			if !warnsContaining(f.ui, "verify live mounts") || !warnsContaining(f.ui, "deferring the change") {
				t.Errorf("warnings = %v, want verification-failure deferral", f.ui.WarnCalls)
			}
		})
	}
}

// TestEnsureProjectVMLiveModifyPendingWriteFailureSkipsMutation pins that a
// failed pre-mutation pending-record write aborts before Modify or any follow-up
// and follows the defer rule without touching the VM.
func TestEnsureProjectVMLiveModifyPendingWriteFailureSkipsMutation(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind LiveModifyKind
	}{
		{name: "env", kind: LiveModifyEnv},
		{name: "mounts", kind: LiveModifyMounts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLiveFlowFixture(t, tc.kind, msb.SandboxStatusRunning, false)
			f.connect(f.existing)
			f.onlyPreLookup()
			deferred := 0
			f.creation.OnLiveModifyDeferred = func() { deferred++ }
			f.recorder.beginErr = errors.New("record write failed")

			sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if sb != f.wantSandbox || boot != VMBootConnected {
				t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
			}
			if len(f.pre.ModifiedOptions) != 0 {
				t.Errorf("Modify calls = %+v, want none after a pending-record write failure", f.pre.ModifiedOptions)
			}
			if len(f.recorder.completes) != 0 {
				t.Errorf(
					"CompleteLiveModify calls = %v, want none after a pending-record write failure",
					f.recorder.completes,
				)
			}
			if deferred != 1 {
				t.Errorf("OnLiveModifyDeferred calls = %d, want 1", deferred)
			}
			if !warnsContaining(f.ui, "record pending live") || !warnsContaining(f.ui, "record write failed") {
				t.Errorf("warnings = %v, want pending-record failure warning", f.ui.WarnCalls)
			}
			if warnsContaining(f.ui, "recreating the project VM") {
				t.Errorf("warnings = %v, must not recreate when fallback is disabled", f.ui.WarnCalls)
			}
		})
	}
}

// TestEnsureProjectVMLiveModifyPendingWriteFailureFallsBackToRecreate pins
// that a failed pre-mutation pending-record write aborts before Modify or any
// follow-up and, when recreate fallback is enabled, destroys the existing VM
// and recreates it from new config without completing the pending record.
func TestEnsureProjectVMLiveModifyPendingWriteFailureFallsBackToRecreate(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind LiveModifyKind
	}{
		{name: "env", kind: LiveModifyEnv},
		{name: "mounts", kind: LiveModifyMounts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLiveFlowFixture(t, tc.kind, msb.SandboxStatusRunning, true)
			f.onlyPreLookup()
			deferred := 0
			f.creation.OnLiveModifyDeferred = func() { deferred++ }
			f.recorder.beginErr = errors.New("record write failed")

			sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
			if err != nil {
				t.Fatalf("EnsureProjectVM: %v", err)
			}
			if sb == nil || boot != VMBootCreated {
				t.Errorf("EnsureProjectVM = %v, %v; want a recreated VM", sb, boot)
			}
			if !f.existing.DidDestroy() {
				t.Error("fallback did not destroy the existing VM")
			}
			if len(f.client.CreatedSandboxes) != 1 {
				t.Errorf("created sandboxes = %v, want one replacement", f.client.CreatedSandboxes)
			}
			if len(f.pre.ModifiedOptions) != 0 {
				t.Errorf("Modify calls = %+v, want none after a pending-record write failure", f.pre.ModifiedOptions)
			}
			if len(f.recorder.begins) != 1 {
				t.Errorf("BeginLiveModify calls = %v, want one failed attempt", f.recorder.begins)
			}
			if len(f.recorder.completes) != 0 {
				t.Errorf(
					"CompleteLiveModify calls = %v, want none after a pending-record write failure",
					f.recorder.completes,
				)
			}
			if deferred != 0 {
				t.Errorf("OnLiveModifyDeferred calls = %d, want none on recreate fallback", deferred)
			}
			if !warnsContaining(f.ui, "record pending live") || !warnsContaining(f.ui, "record write failed") ||
				!warnsContaining(f.ui, "recreating the project VM") {
				t.Errorf("warnings = %v, want pending-record failure and recreate fallback", f.ui.WarnCalls)
			}
			if f.lock.held {
				t.Error("the project lock is still held after EnsureProjectVM returned")
			}
			if f.lock.acquires != 2 {
				t.Errorf("lock acquisitions = %d, want live apply then recreate", f.lock.acquires)
			}
		})
	}
}

// TestEnsureProjectVMLiveMountsResumedPendingRecordRunsFollowUp pins that a
// mount live action resuming a pending record mints a fresh token and leaves the
// record for boot-scheduled setup even when the live mounts already match.
func TestEnsureProjectVMLiveMountsResumedPendingRecordRunsFollowUp(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyMounts, msb.SandboxStatusRunning, true)
	f.connect(f.existing)
	f.connect(f.pre)
	f.pre.Mounts = liveMountDesiredConfigs()
	f.onlyPreLookup()
	f.recorder.resumed = true

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want the existing VM connected", sb, boot)
	}
	if len(f.pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none when mounts already match", f.pre.ModifiedOptions)
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyMounts, false)
}

// TestEnsureProjectVMLiveEnvRecordsPendingBeforeModify pins that the durable
// pending record is written before Modify can mutate the VM.
func TestEnsureProjectVMLiveEnvRecordsPendingBeforeModify(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, true)
	f.connect(f.existing)
	f.connect(f.post)
	begin := f.creation.BeginLiveModify
	f.creation.BeginLiveModify = func(kind LiveModifyKind) (string, bool, error) {
		if len(f.pre.ModifiedOptions) != 0 {
			t.Errorf("BeginLiveModify ran after Modify: %+v", f.pre.ModifiedOptions)
		}
		return begin(kind)
	}

	sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
	if err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	if sb != f.wantSandbox || boot != VMBootConnected {
		t.Errorf("EnsureProjectVM = %v, %v; want connected VM", sb, boot)
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyEnv, false)
	if len(f.pre.ModifiedOptions) != 1 {
		t.Errorf("Modify calls = %+v, want one", f.pre.ModifiedOptions)
	}
}

// TestEnsureProjectVMLiveEnvVerificationFailureKeepsPendingRecord pins that a
// verification failure after Modify leaves the pending record without
// completing or committing a fingerprint.
func TestEnsureProjectVMLiveEnvVerificationFailureKeepsPendingRecord(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, false)
	f.connect(f.existing)
	f.post.Env = liveEnvOldEnv()

	if _, _, err := EnsureProjectVM(context.Background(), f.creation); err != nil {
		t.Fatalf("EnsureProjectVM: %v", err)
	}
	assertSingleLiveModify(t, f.recorder, LiveModifyEnv, false)
	if len(f.pre.ModifiedOptions) != 1 {
		t.Errorf("Modify calls = %+v, want one", f.pre.ModifiedOptions)
	}
	if !warnsContaining(f.ui, "live env did not match desired state after modify") {
		t.Errorf("warnings = %v, want verification mismatch warning", f.ui.WarnCalls)
	}
}

func TestDeferLiveModifyResolveFailureReturnsError(t *testing.T) {
	f := newLiveFlowFixture(t, LiveModifyEnv, msb.SandboxStatusRunning, false)
	f.client.GetSandboxFn = getSandboxSequence(f.existing)
	connectErr := errors.New("connect failed")
	f.existing.ConnectErr = connectErr

	if _, err := deferLiveModify(
		context.Background(),
		f.creation,
		existingVMName,
		errors.New("boom"),
	); !errors.Is(
		err,
		connectErr,
	) {
		t.Fatalf("deferLiveModify error = %v, want connect failure %v", err, connectErr)
	}
}

// TestEnsureProjectVMLiveModifyStaleBasisAbortsBeforeMutation pins that a
// failing live-modify basis check aborts the run fail-closed under the project
// lock before a pending record is written, the VM is modified, or a recreate
// fallback is used.
func TestEnsureProjectVMLiveModifyStaleBasisAbortsBeforeMutation(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind LiveModifyKind
	}{
		{name: "env", kind: LiveModifyEnv},
		{name: "mounts", kind: LiveModifyMounts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLiveFlowFixture(t, tc.kind, msb.SandboxStatusRunning, true)
			f.connect(f.post)
			staleBasisErr := errors.New("state changed since planning")
			f.creation.CheckLiveModifyBasis = func() error {
				return staleBasisErr
			}

			sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
			if err == nil {
				t.Fatalf("EnsureProjectVM = %v, %v, nil; want a fail-closed error", sb, boot)
			}
			if !errors.Is(err, staleBasisErr) {
				t.Errorf("error = %v, want the basis failure %v wrapped", err, staleBasisErr)
			}
			if !strings.Contains(err.Error(), "basis validation failed") ||
				!strings.Contains(err.Error(), "state changed since planning") {
				t.Errorf("error = %v, want the neutral basis-validation failure", err)
			}
			if sb != nil {
				t.Errorf("sandbox = %v, want nil on a fail-closed error", sb)
			}
			if len(f.pre.ModifiedOptions) != 0 {
				t.Errorf("Modify calls = %+v, want none after a stale-basis failure", f.pre.ModifiedOptions)
			}
			if len(f.recorder.begins) != 0 {
				t.Errorf("BeginLiveModify calls = %v, want none after a stale-basis failure", f.recorder.begins)
			}
			if len(f.recorder.completes) != 0 {
				t.Errorf("CompleteLiveModify calls = %v, want none after a stale-basis failure", f.recorder.completes)
			}
			if len(f.client.CreatedSandboxes) != 0 || f.existing.DidDestroy() || f.pre.DidDestroy() {
				t.Error("the stale live modify recreated or destroyed the existing VM")
			}
		})
	}
}

// TestEnsureProjectVMLiveModifyBasisMismatchAtBeginPropagatesWithoutFallback
// pins that a pending-record write rejected because the persisted state changed
// since planning aborts the run directly, even when fallback recreation is
// allowed, without modifying or recreating the VM.
func TestEnsureProjectVMLiveModifyBasisMismatchAtBeginPropagatesWithoutFallback(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind LiveModifyKind
	}{
		{name: "env", kind: LiveModifyEnv},
		{name: "mounts", kind: LiveModifyMounts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLiveFlowFixture(t, tc.kind, msb.SandboxStatusRunning, true)
			f.connect(f.post)
			f.recorder.beginErr = fmt.Errorf("begin: %w", ErrLiveModifyBasisChanged)

			sb, boot, err := EnsureProjectVM(context.Background(), f.creation)
			if err == nil {
				t.Fatalf("EnsureProjectVM = %v, %v, nil; want a fail-closed basis error", sb, boot)
			}
			if !errors.Is(err, ErrLiveModifyBasisChanged) {
				t.Errorf("error = %v, want ErrLiveModifyBasisChanged wrapped", err)
			}
			if !strings.Contains(err.Error(), "basis validation failed") {
				t.Errorf("error = %v, want neutral basis-validation wording", err)
			}
			if sb != nil {
				t.Errorf("sandbox = %v, want nil on a fail-closed error", sb)
			}
			if len(f.pre.ModifiedOptions) != 0 {
				t.Errorf("Modify calls = %+v, want none after a basis mismatch", f.pre.ModifiedOptions)
			}
			if len(f.client.CreatedSandboxes) != 0 || f.existing.DidDestroy() || f.pre.DidDestroy() {
				t.Error("a basis mismatch at record creation fell back to recreating the VM")
			}
			if len(f.recorder.completes) != 0 {
				t.Errorf("CompleteLiveModify calls = %v, want none", f.recorder.completes)
			}
			if f.lock.held {
				t.Error("the project lock is still held after EnsureProjectVM returned")
			}
		})
	}
}
