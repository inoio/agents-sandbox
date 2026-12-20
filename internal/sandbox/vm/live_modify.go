package vm

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// LiveModifyKind selects the live modification to apply to an existing project
// VM.
type LiveModifyKind uint8

const (
	// LiveModifyNone leaves the existing VM to the normal connect/start path.
	LiveModifyNone LiveModifyKind = iota
	// LiveModifyEnv updates environment variables for future execs.
	LiveModifyEnv
	// LiveModifyMounts updates extra configured bind mounts with a stop/start.
	LiveModifyMounts
)

// LivePending names the durable follow-up a successful live modification still
// owes: none, an agent daemon restart for new env, or boot-scoped setup after a
// mount-triggered restart.
type LivePending uint8

const (
	// LivePendingNone writes only the applied fingerprint.
	LivePendingNone LivePending = iota
	// LivePendingDaemonRestart writes the env fingerprint with the pending
	// daemon-restart marker.
	LivePendingDaemonRestart
	// LivePendingBootSetup writes the mount fingerprint with the pending
	// boot-setup marker.
	LivePendingBootSetup
)

// label returns the kind name used in live-modification warnings.
func (k LiveModifyKind) label() string {
	if k == LiveModifyEnv {
		return "env"
	}
	if k == LiveModifyMounts {
		return "mount"
	}
	return "none"
}

type liveModifyOutcome uint8

const (
	liveModifyApplied liveModifyOutcome = iota
	liveModifyDeferred
	liveModifyFallback
)

// liveModifyResult is the outcome of applyLiveModify. failure carries the
// modify failure for a liveModifyFallback, whose warning and client re-check
// happen later inside the exclusive recreate block.
//
//exhaustruct:ignore
type liveModifyResult struct {
	outcome liveModifyOutcome
	sb      msb.Sandbox
	boot    VMBoot
	failure error
}

// applyLiveModify applies the requested live modification to the existing VM
// under the exclusive project lock. It releases the lock before returning every
// outcome because a fallback recreate reacquires the same lock.
func applyLiveModify(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
) (liveModifyResult, error) {
	release, err := projectVMLock(creation.Seams)(creation.Key)
	if err != nil {
		return liveModifyResult{}, fmt.Errorf("acquire project flock: %w", err)
	}
	defer release()

	fresh, err := freshProjectVMHandle(ctx, creation, name)
	if err != nil {
		return liveFailure(ctx, creation, name, err)
	}

	switch creation.LiveModify {
	case LiveModifyEnv:
		return applyLiveEnvModify(ctx, creation, name, fresh)
	case LiveModifyMounts:
		return applyLiveMounts(ctx, creation, name, fresh)
	case LiveModifyNone:
		return liveFailure(ctx, creation, name, fmt.Errorf("no live modification requested"))
	default:
		return liveFailure(
			ctx,
			creation,
			name,
			fmt.Errorf("unsupported live modification kind %d", creation.LiveModify),
		)
	}
}

// freshProjectVMHandle looks the named VM up again and rejects a missing or
// replaced VM rather than adopting a different sandbox.
func freshProjectVMHandle(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
) (msb.SandboxHandle, error) {
	fresh, err := creation.Client.GetSandbox(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("re-check sandbox %q: %w", name, err)
	}
	if !sameVMHandle(creation.Existing, fresh) {
		return nil, fmt.Errorf("project VM %q was replaced by a different sandbox since it was checked", name)
	}
	return fresh, nil
}

// sameVMHandle compares two handles by stable ID when both carry one, falling
// back to the name for runtimes or mocks without IDs.
func sameVMHandle(existing, fresh msb.SandboxHandle) bool {
	if existing == nil || fresh == nil {
		return false
	}
	if existingID, freshID := existing.ID(), fresh.ID(); existingID != "" && freshID != "" {
		return existingID == freshID
	}
	return existing.Name() == fresh.Name()
}

// buildEnvModifyOptions computes the env patch from the live persisted env to
// the desired effective env. It sets only differing or absent desired keys and
// removes sorted live keys absent from the desired env.
func buildEnvModifyOptions(liveEnv, desired map[string]string) (msb.ModifyOptions, bool) {
	var opts msb.ModifyOptions
	for key, want := range desired {
		if got, ok := liveEnv[key]; !ok || got != want {
			if opts.Env == nil {
				opts.Env = make(map[string]string)
			}
			opts.Env[key] = want
		}
	}
	for key := range liveEnv {
		if _, ok := desired[key]; !ok {
			opts.EnvRemove = append(opts.EnvRemove, key)
		}
	}
	slices.Sort(opts.EnvRemove)
	if len(opts.Env) == 0 && len(opts.EnvRemove) == 0 {
		return msb.ModifyOptions{}, false
	}
	opts.Policy = msb.ModificationPolicyNoRestart
	return opts, true
}

func applyLiveEnvModify(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
	fresh msb.SandboxHandle,
) (liveModifyResult, error) {
	originalStatus := fresh.Status()
	liveEnv, err := fresh.ConfigEnv()
	if err != nil {
		return liveFailure(ctx, creation, name, fmt.Errorf("read live env: %w", err))
	}
	desired := buildProjectVMEnv(creation.Env.Vars, creation.Image.Env)
	opts, changed := buildEnvModifyOptions(liveEnv, desired)
	if changed {
		if modifyErr := markAndModifyEnv(ctx, creation, fresh, opts); modifyErr != nil {
			return liveFailure(ctx, creation, name, modifyErr)
		}
	}
	verified, err := freshProjectVMHandle(ctx, creation, name)
	if err != nil {
		return liveFailure(ctx, creation, name, err)
	}
	got, err := verified.ConfigEnv()
	if err != nil {
		return liveFailure(ctx, creation, name, fmt.Errorf("verify live env: %w", err))
	}
	if !maps.Equal(got, desired) {
		return liveFailure(ctx, creation, name, fmt.Errorf("live env did not match desired state after modify"))
	}
	// A running daemon VM owes a restart even on a stale-fingerprint no-op: the
	// live env may already match after a modify whose state write failed, so the
	// launch that records the fingerprint must also record the daemon obligation.
	pending := LivePendingNone
	if creation.HasDaemon && msb.IsSandboxActive(originalStatus) {
		pending = LivePendingDaemonRestart
	}
	if creation.WriteLiveState != nil {
		if writeErr := creation.WriteLiveState(LiveModifyEnv, pending); writeErr != nil {
			creation.UI.Warnf(
				"persisting live %s state: %v (continuing)",
				LiveModifyEnv.label(),
				writeErr,
			)
		}
	}
	sb, boot, err := resolveExistingVM(ctx, verified, creation.Options, name, creation.UI, nil)
	if err != nil {
		return liveModifyResult{}, err
	}
	return liveModifyResult{outcome: liveModifyApplied, sb: sb, boot: boot}, nil
}

// markAndModifyEnv records the durable env-reconciliation marker before Modify
// can mutate the VM, then applies the env patch.
func markAndModifyEnv(
	ctx context.Context,
	creation ProjectVMCreation,
	fresh msb.SandboxHandle,
	opts msb.ModifyOptions,
) error {
	if creation.MarkPendingEnvReconcile != nil {
		if markErr := creation.MarkPendingEnvReconcile(); markErr != nil {
			return fmt.Errorf("mark pending env reconcile: %w", markErr)
		}
	}
	plan, modifyErr := fresh.Modify(ctx, opts)
	if modifyErr != nil {
		return fmt.Errorf("modify env: %w", modifyErr)
	}
	if plan != nil && len(plan.Conflicts) > 0 {
		return fmt.Errorf("modify env conflicts: %+v", plan.Conflicts)
	}
	return nil
}

// isManagedMountTarget reports whether the target is one of the launcher's
// fixed project VM mounts, which live mount modification never touches.
func isManagedMountTarget(target string) bool {
	switch target {
	case mounts.VMHomeDir, mounts.WorkspaceMountPath, mounts.TmpMountPath:
		return true
	default:
		return false
	}
}

// normalizedStatVirtualization maps the unset default onto the concrete value
// the runtime persists.
func normalizedStatVirtualization(value msb.StatVirtualization) msb.StatVirtualization {
	if value == msb.StatVirtualizationDefault {
		return msb.StatVirtualizationStrict
	}
	return value
}

// normalizedHostPermissions maps the unset default onto the concrete value the
// runtime persists.
func normalizedHostPermissions(value msb.HostPermissions) msb.HostPermissions {
	if value == msb.HostPermissionsDefault {
		return msb.HostPermissionsPrivate
	}
	return value
}

// bindMountMatches reports whether a live bind mount already matches the desired
// bind descriptor.
func bindMountMatches(live, desired msb.MountConfig) bool {
	return live.Kind == desired.Kind &&
		live.Bind == desired.Bind &&
		live.Readonly == desired.Readonly &&
		live.Noexec == desired.Noexec &&
		live.Nosuid == desired.Nosuid &&
		live.Nodev == desired.Nodev &&
		normalizedStatVirtualization(live.StatVirtualization) ==
			normalizedStatVirtualization(desired.StatVirtualization) &&
		normalizedHostPermissions(live.HostPermissions) ==
			normalizedHostPermissions(desired.HostPermissions) &&
		live.QuotaMiB == desired.QuotaMiB &&
		mountOwnersEqual(live.Owner, desired.Owner)
}

func mountOwnersEqual(live, desired *msb.MountOwner) bool {
	if live == nil || desired == nil {
		return live == desired
	}
	return *live == *desired
}

// buildMountModifyOptions computes the extra-bind-mount patch from the live
// persisted mounts to the desired configured mounts. Managed targets are ignored,
// every other live mount must be a bind, differing desired binds are added or
// replaced, and no-longer-desired live binds are removed in sorted order.
func buildMountModifyOptions(
	live map[string]msb.MountConfig,
	desired mounts.Mounts,
) (msb.ModifyOptions, bool, error) {
	liveTargets := slices.Sorted(maps.Keys(live))
	for _, target := range liveTargets {
		if isManagedMountTarget(target) {
			continue
		}
		if live[target].Kind != msb.MountKindBind {
			return msb.ModifyOptions{}, false, fmt.Errorf(
				"live mount %q is not a bind mount (kind %d)",
				target,
				live[target].Kind,
			)
		}
	}

	var opts msb.ModifyOptions
	for _, target := range slices.Sorted(maps.Keys(desired)) {
		wanted := desired[target]
		desiredConfig := msb.Mount.Bind(wanted.Source, msb.MountOptions{Readonly: wanted.Readonly})
		if liveConfig, ok := live[target]; ok && bindMountMatches(liveConfig, desiredConfig) {
			continue
		}
		if opts.Mounts == nil {
			opts.Mounts = make(map[string]msb.MountConfig)
		}
		opts.Mounts[target] = desiredConfig
	}
	for _, target := range liveTargets {
		if isManagedMountTarget(target) {
			continue
		}
		if _, ok := desired[target]; ok {
			continue
		}
		opts.MountsRemove = append(opts.MountsRemove, target)
	}
	if len(opts.Mounts) == 0 && len(opts.MountsRemove) == 0 {
		return msb.ModifyOptions{}, false, nil
	}
	opts.Policy = msb.ModificationPolicyRestart
	return opts, true, nil
}

func applyLiveMounts(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
	fresh msb.SandboxHandle,
) (liveModifyResult, error) {
	liveMounts, err := fresh.ConfigMountsStrict()
	if err != nil {
		return liveFailure(ctx, creation, name, fmt.Errorf("read live mounts: %w", err))
	}
	originalStatus := fresh.Status()
	opts, changed, err := buildMountModifyOptions(liveMounts, creation.Options.Mounts)
	if err != nil {
		return liveFailure(ctx, creation, name, fmt.Errorf("plan live mounts: %w", err))
	}
	verified := fresh
	if changed {
		if guardResult, deferred, guardErr := guardMountRestartClients(ctx, creation, name); deferred {
			return guardResult, guardErr
		}
		verified, err = modifyAndVerifyMounts(ctx, creation, name, fresh, opts, originalStatus)
		if err != nil {
			return liveFailure(ctx, creation, name, err)
		}
	}
	pending := LivePendingNone
	if changed {
		pending = LivePendingBootSetup
	}
	if creation.WriteLiveState != nil {
		if writeErr := creation.WriteLiveState(LiveModifyMounts, pending); writeErr != nil {
			creation.UI.Warnf(
				"persisting live %s state: %v (continuing)",
				LiveModifyMounts.label(),
				writeErr,
			)
		}
	}
	sb, boot, err := resolveExistingVM(ctx, verified, creation.Options, name, creation.UI, nil)
	if err != nil {
		return liveModifyResult{}, err
	}
	if changed && msb.IsSandboxActive(originalStatus) && boot == VMBootConnected {
		boot = VMBootStarted
	}
	return liveModifyResult{outcome: liveModifyApplied, sb: sb, boot: boot}, nil
}

// guardMountRestartClients re-checks attached clients under the exclusive apply
// lock before a mount modify can stop and start the VM. Client lease acquisition
// takes the same project-VM lock shared, so no client can attach between this
// count and the modify; an attached client or an incomplete count defers the
// change without mutating the VM or its state.
func guardMountRestartClients(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
) (liveModifyResult, bool, error) {
	active, countErr := state.CountActiveClientsChecked(creation.Key)
	if countErr != nil {
		result, err := deferLiveModify(
			ctx,
			creation,
			name,
			fmt.Errorf("checking active clients before mount restart: %w", countErr),
		)
		return result, true, err
	}
	if active > 0 {
		result, err := deferLiveModify(
			ctx,
			creation,
			name,
			fmt.Errorf("%d active client(s) attached before mount restart", active),
		)
		return result, true, err
	}
	return liveModifyResult{}, false, nil
}

// modifyAndVerifyMounts applies the mount patch, records the set-only
// boot-setup marker as soon as a running VM has been restarted (before
// verification), re-resolves the handle, and confirms the persisted mounts
// match the desired configured mounts.
func modifyAndVerifyMounts(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
	fresh msb.SandboxHandle,
	opts msb.ModifyOptions,
	originalStatus msb.SandboxStatus,
) (msb.SandboxHandle, error) {
	plan, err := fresh.Modify(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("modify mounts: %w", err)
	}
	if plan != nil && len(plan.Conflicts) > 0 {
		return nil, fmt.Errorf("modify mounts conflicts: %+v", plan.Conflicts)
	}
	if msb.IsSandboxActive(originalStatus) && creation.MarkPendingBootSetup != nil {
		if markErr := creation.MarkPendingBootSetup(); markErr != nil {
			creation.UI.Warnf("persisting pending boot setup state: %v (continuing)", markErr)
		}
	}
	verified, err := freshProjectVMHandle(ctx, creation, name)
	if err != nil {
		return nil, err
	}
	postMounts, err := verified.ConfigMountsStrict()
	if err != nil {
		return nil, fmt.Errorf("verify live mounts: %w", err)
	}
	_, postChanged, err := buildMountModifyOptions(postMounts, creation.Options.Mounts)
	if err != nil {
		return nil, fmt.Errorf("verify live mounts: %w", err)
	}
	if postChanged {
		return nil, fmt.Errorf("live mounts did not match desired state after modify")
	}
	return verified, nil
}

// deferLiveModify keeps the current VM connected and defers a live change that
// must not proceed (for example because a client attached before a mount
// restart). It runs under the exclusive apply lock and leaves fingerprints and
// markers untouched.
func deferLiveModify(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
	cause error,
) (liveModifyResult, error) {
	creation.UI.Warnf(
		"live %s update deferred: %v; keeping the current VM and deferring the change",
		creation.LiveModify.label(),
		cause,
	)
	if creation.OnLiveModifyDeferred != nil {
		creation.OnLiveModifyDeferred()
	}
	sb, boot, err := resolveExistingVM(ctx, creation.Existing, creation.Options, name, creation.UI, nil)
	if err != nil {
		return liveModifyResult{}, err
	}
	return liveModifyResult{outcome: liveModifyDeferred, sb: sb, boot: boot}, nil
}

// liveFailure handles a failed live modification: when fallback is allowed it
// returns the failure for EnsureProjectVM's exclusive recreate block to warn
// and re-check attached clients; otherwise it warns, notifies the caller, and
// connects/starts the current VM.
func liveFailure(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
	cause error,
) (liveModifyResult, error) {
	if creation.FallbackRecreate {
		return liveModifyResult{outcome: liveModifyFallback, failure: cause}, nil
	}
	kindLabel := creation.LiveModify.label()
	creation.UI.Warnf(
		"live %s update failed: %v; keeping the current VM and deferring the change",
		kindLabel,
		cause,
	)
	if creation.OnLiveModifyDeferred != nil {
		creation.OnLiveModifyDeferred()
	}
	sb, boot, err := resolveExistingVM(ctx, creation.Existing, creation.Options, name, creation.UI, nil)
	if err != nil {
		return liveModifyResult{}, err
	}
	return liveModifyResult{outcome: liveModifyDeferred, sb: sb, boot: boot}, nil
}
