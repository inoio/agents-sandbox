package vm

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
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
	switch k {
	case LiveModifyEnv:
		return "env"
	case LiveModifyMounts:
		return "mount"
	case LiveModifyNone:
		return "none"
	}
	return "none"
}

type liveModifyOutcome uint8

const (
	liveModifyApplied liveModifyOutcome = iota
	liveModifyDeferred
	liveModifyFallback
)

// applyLiveModify applies the requested live modification to the existing VM
// under the exclusive project lock. It releases the lock before returning every
// outcome because a fallback recreate reacquires the same lock.
func applyLiveModify(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
) (liveModifyOutcome, msb.Sandbox, VMBoot, error) {
	release, err := projectVMLock(creation.Seams)(creation.Key)
	if err != nil {
		return liveModifyFallback, nil, VMBootConnected, fmt.Errorf("acquire project flock: %w", err)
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
	}
	return liveFailure(ctx, creation, name, fmt.Errorf("unknown live modification kind"))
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
) (liveModifyOutcome, msb.Sandbox, VMBoot, error) {
	liveEnv, err := fresh.ConfigEnv()
	if err != nil {
		return liveFailure(ctx, creation, name, fmt.Errorf("read live env: %w", err))
	}
	desired := buildProjectVMEnv(creation.Env.Vars, creation.Image.Env)
	opts, changed := buildEnvModifyOptions(liveEnv, desired)
	if changed {
		plan, modifyErr := fresh.Modify(ctx, opts)
		if modifyErr != nil {
			return liveFailure(ctx, creation, name, fmt.Errorf("modify env: %w", modifyErr))
		}
		if plan != nil && len(plan.Conflicts) > 0 {
			return liveFailure(ctx, creation, name, fmt.Errorf("modify env conflicts: %+v", plan.Conflicts))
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
	if creation.WriteLiveFingerprint != nil {
		if writeErr := creation.WriteLiveFingerprint(LiveModifyEnv); writeErr != nil {
			creation.UI.Warnf(
				"persisting live %s fingerprint: %v (continuing)",
				LiveModifyEnv.label(),
				writeErr,
			)
		}
	}
	sb, boot, err := resolveExistingVM(ctx, verified, creation.Options, name, creation.UI, nil)
	if err != nil {
		return liveModifyApplied, nil, VMBootConnected, err
	}
	return liveModifyApplied, sb, boot, nil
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
) (liveModifyOutcome, msb.Sandbox, VMBoot, error) {
	liveMounts, err := fresh.ConfigMounts()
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
		verified, err = modifyAndVerifyMounts(ctx, creation, name, fresh, opts)
		if err != nil {
			return liveFailure(ctx, creation, name, err)
		}
	}
	if creation.WriteLiveFingerprint != nil {
		if writeErr := creation.WriteLiveFingerprint(LiveModifyMounts); writeErr != nil {
			creation.UI.Warnf(
				"persisting live %s fingerprint: %v (continuing)",
				LiveModifyMounts.label(),
				writeErr,
			)
		}
	}
	sb, boot, err := resolveExistingVM(ctx, verified, creation.Options, name, creation.UI, nil)
	if err != nil {
		return liveModifyApplied, nil, VMBootConnected, err
	}
	if changed && originalStatus == msb.SandboxStatusRunning && boot == VMBootConnected {
		boot = VMBootStarted
	}
	return liveModifyApplied, sb, boot, nil
}

// modifyAndVerifyMounts applies the mount patch, re-resolves the handle, and
// confirms the persisted mounts match the desired configured mounts.
func modifyAndVerifyMounts(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
	fresh msb.SandboxHandle,
	opts msb.ModifyOptions,
) (msb.SandboxHandle, error) {
	plan, err := fresh.Modify(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("modify mounts: %w", err)
	}
	if plan != nil && len(plan.Conflicts) > 0 {
		return nil, fmt.Errorf("modify mounts conflicts: %+v", plan.Conflicts)
	}
	verified, err := freshProjectVMHandle(ctx, creation, name)
	if err != nil {
		return nil, err
	}
	postMounts, err := verified.ConfigMounts()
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

// liveFailure handles a failed live modification: recreate when allowed, or
// warn, notify the caller, and connect/start the current VM when fallback would
// disrupt attached clients.
func liveFailure(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
	cause error,
) (liveModifyOutcome, msb.Sandbox, VMBoot, error) {
	kindLabel := creation.LiveModify.label()
	if creation.FallbackRecreate {
		creation.UI.Warnf(
			"live %s update failed: %v; recreating the project VM",
			kindLabel,
			cause,
		)
		return liveModifyFallback, nil, VMBootConnected, nil
	}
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
		return liveModifyDeferred, nil, VMBootConnected, err
	}
	return liveModifyDeferred, sb, boot, nil
}
