package vm

import (
	"context"
	"errors"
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

// ErrLiveModifyBasisChanged reports that the persisted state no longer matches
// the planning snapshot a live env or mount modification was decided from. A
// live begin that fails with this error propagates it directly instead of
// falling back to a recreate.
var ErrLiveModifyBasisChanged = errors.New("persisted state changed since planning")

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

	if creation.CheckLiveModifyBasis != nil {
		if checkErr := creation.CheckLiveModifyBasis(); checkErr != nil {
			return liveModifyResult{}, fmt.Errorf(
				"live %s modify basis validation failed: %w",
				creation.LiveModify.label(),
				checkErr,
			)
		}
	}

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
	liveEnv, err := fresh.ConfigEnv()
	if err != nil {
		return liveFailure(ctx, creation, name, fmt.Errorf("read live env: %w", err))
	}
	desired := buildProjectVMEnv(creation.Env.Vars, creation.Image.Env)
	opts, changed := buildEnvModifyOptions(liveEnv, desired)
	token, _, err := beginLiveModify(creation, LiveModifyEnv)
	if err != nil {
		return liveBeginFailure(ctx, creation, name, "env", err)
	}
	if changed {
		if modifyErr := modifyEnv(ctx, fresh, opts); modifyErr != nil {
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
	sb, boot, err := resolveExistingVM(
		ctx,
		creation.Client,
		verified,
		creation.Config,
		name,
		creation.UI,
		nil,
		creation.MarkBootSetupOwed,
	)
	if err != nil {
		return liveModifyResult{}, err
	}
	// A daemon VM owes a follow-up daemon restart or boot-scoped setup even when
	// the live delta was empty or the captured status was unclassified; only a
	// daemonless env change on an already-connected VM has no follow-up and
	// commits the verified fingerprint now.
	if !boot.Booted() && !creation.HasDaemon {
		completeLiveModify(creation, LiveModifyEnv, token)
	}
	return liveModifyResult{outcome: liveModifyApplied, sb: sb, boot: boot}, nil
}

// modifyEnv applies the env patch after the durable pending record was written.
func modifyEnv(ctx context.Context, fresh msb.SandboxHandle, opts msb.ModifyOptions) error {
	return modifyAndCheckConflicts(ctx, fresh, opts, "env")
}

// modifyAndCheckConflicts applies a live Modify and rejects any reported
// conflicts, naming the operation in the returned error.
func modifyAndCheckConflicts(
	ctx context.Context,
	fresh msb.SandboxHandle,
	opts msb.ModifyOptions,
	operation string,
) error {
	plan, modifyErr := fresh.Modify(ctx, opts)
	if modifyErr != nil {
		return fmt.Errorf("modify %s: %w", operation, modifyErr)
	}
	if plan != nil && len(plan.Conflicts) > 0 {
		return fmt.Errorf("modify %s conflicts: %+v", operation, plan.Conflicts)
	}
	return nil
}

// liveBeginFailure handles a failed pending-record write. A planning-basis
// mismatch is propagated directly, without fallback recreation, because the
// desired values were planned from stale state; any other failure keeps the
// existing fallback behavior.
func liveBeginFailure(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
	kind string,
	cause error,
) (liveModifyResult, error) {
	wrapped := fmt.Errorf("record pending live %s modify: %w", kind, cause)
	if errors.Is(cause, ErrLiveModifyBasisChanged) {
		return liveModifyResult{}, fmt.Errorf(
			"live %s modify basis validation failed: %w",
			creation.LiveModify.label(),
			wrapped,
		)
	}
	return liveFailure(ctx, creation, name, wrapped)
}

// beginLiveModify persists the durable pre-mutation pending record and returns
// its ownership token plus whether a record of the same kind was already
// pending. A missing writer or failed write fails closed before mutation.
func beginLiveModify(creation ProjectVMCreation, kind LiveModifyKind) (string, bool, error) {
	if creation.BeginLiveModify == nil {
		return "", false, fmt.Errorf("no pending live-modify writer configured")
	}
	return creation.BeginLiveModify(kind)
}

// completeLiveModify runs the immediate token-checked fingerprint commit for a
// live action with no setup follow-up, warning and leaving the record set when
// the state write fails.
func completeLiveModify(creation ProjectVMCreation, kind LiveModifyKind, token string) {
	if creation.CompleteLiveModify == nil {
		creation.UI.Warnf(
			"persisting live %s state: no live-modify completion callback configured (continuing)",
			kind.label(),
		)
		return
	}
	if err := creation.CompleteLiveModify(kind, token); err != nil {
		creation.UI.Warnf("persisting live %s state: %v (continuing)", kind.label(), err)
	}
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
	opts, changed, err := buildMountModifyOptions(liveMounts, creation.Config.Mounts)
	if err != nil {
		return liveFailure(ctx, creation, name, fmt.Errorf("plan live mounts: %w", err))
	}
	if changed {
		if guardResult, deferred, guardErr := guardMountRestartClients(ctx, creation, name); deferred {
			return guardResult, guardErr
		}
	}
	token, resumed, err := beginLiveModify(creation, LiveModifyMounts)
	if err != nil {
		return liveBeginFailure(ctx, creation, name, "mount", err)
	}
	verified := fresh
	if changed {
		verified, err = modifyAndVerifyMounts(ctx, creation, name, fresh, opts)
		if err != nil {
			return liveFailure(ctx, creation, name, err)
		}
	}
	sb, boot, err := resolveExistingVM(
		ctx,
		creation.Client,
		verified,
		creation.Config,
		name,
		creation.UI,
		nil,
		creation.MarkBootSetupOwed,
	)
	if err != nil {
		return liveModifyResult{}, err
	}
	// A changed mount modify stops and starts the VM; connect-or-start observes
	// the restarted VM as connected, so report a boot to run boot-scoped setup.
	// A booted/restarted VM or a resumed pending mount record commits after that
	// setup; a stale-fingerprint no-op with neither has no follow-up and commits
	// the verified fingerprint now.
	if changed && boot == VMBootConnected {
		boot = VMBootStarted
	}
	if !boot.Booted() && !resumed {
		completeLiveModify(creation, LiveModifyMounts, token)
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

// modifyAndVerifyMounts applies the mount patch, re-resolves the handle, and
// confirms the persisted mounts match the desired configured mounts. The pending
// record written before the call already makes the boot obligation durable.
func modifyAndVerifyMounts(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
	fresh msb.SandboxHandle,
	opts msb.ModifyOptions,
) (msb.SandboxHandle, error) {
	if err := modifyAndCheckConflicts(ctx, fresh, opts, "mounts"); err != nil {
		return nil, err
	}
	verified, err := freshProjectVMHandle(ctx, creation, name)
	if err != nil {
		return nil, err
	}
	postMounts, err := verified.ConfigMountsStrict()
	if err != nil {
		return nil, fmt.Errorf("verify live mounts: %w", err)
	}
	_, postChanged, err := buildMountModifyOptions(postMounts, creation.Config.Mounts)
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
	return keepExistingVMAfterLiveModify(ctx, creation, name, fmt.Sprintf(
		"live %s update deferred: %v; keeping the current VM and deferring the change",
		creation.LiveModify.label(),
		cause,
	))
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
	return keepExistingVMAfterLiveModify(ctx, creation, name, fmt.Sprintf(
		"live %s update failed: %v; keeping the current VM and deferring the change",
		creation.LiveModify.label(),
		cause,
	))
}

// keepExistingVMAfterLiveModify warns about a live change that did not apply,
// notifies the caller, and resolves the current VM to connect or start.
func keepExistingVMAfterLiveModify(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
	warning string,
) (liveModifyResult, error) {
	creation.UI.Warnf("%s", warning)
	if creation.OnLiveModifyDeferred != nil {
		creation.OnLiveModifyDeferred()
	}
	sb, boot, err := resolveExistingVM(
		ctx,
		creation.Client,
		creation.Existing,
		creation.Config,
		name,
		creation.UI,
		nil,
		creation.MarkBootSetupOwed,
	)
	if err != nil {
		return liveModifyResult{}, err
	}
	return liveModifyResult{outcome: liveModifyDeferred, sb: sb, boot: boot}, nil
}
