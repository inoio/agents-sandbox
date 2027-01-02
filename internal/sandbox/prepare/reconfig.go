package prepare

import (
	"context"
	"errors"
	"fmt"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/sandbox/reconfig"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/resourceproposal"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// unreadableVMConfigChangeLabel names the forced recreate when an existing VM's
// config cannot be read: the change detectors have nothing to compare against,
// so the VM must be recreated rather than reused with possibly stale image,
// env, or network settings (specs/vm/reconfig-decision.md).
const unreadableVMConfigChangeLabel = "unreadable VM config"

// pendingHomeSyncChangeLabel names the forced recreate when a recorded home
// volume still has a pending keep sync against the current image.
const pendingHomeSyncChangeLabel = "pending home volume sync"

// reconfigDecision is the resolved reconfiguration plan for a project VM. Named
// fields replace the former positional (recreate, restart, homeVol,
// serveHostPort) return, so a caller reads which decision it is holding.
//
//exhaustruct:ignore
type reconfigDecision struct {
	Recreate bool
	Restart  bool
	// ModifyEnv reports whether only environment variables changed and can be
	// applied live, restarting the agent daemon when one runs.
	ModifyEnv bool
	// ModifyMounts reports whether only extra host bind mounts changed and can
	// be applied live with a stop/start of the existing VM.
	ModifyMounts bool
	// FallbackRecreate allows a failed live modify to fall back to recreating
	// the VM instead of deferring the change.
	FallbackRecreate bool
	// PortsChanged reports whether the requested user ports differ from the
	// bindings the existing VM carries. When the VM is kept despite a ports
	// change, the change is deferred to the next recreate.
	PortsChanged bool
	// ServePortDeferred reports whether a kept VM in serve-only mode has no
	// reachable serve binding — it publishes none, or its config could not be
	// read — so the agent server is unreachable until the VM is recreated.
	ServePortDeferred bool
	// HomeAction is the resolved home-volume disposition when the image
	// digest changed and the VM is recreated or will be created fresh over an
	// existing home volume; nil when no home action applies.
	// applyReconfigHomeAction applies it.
	HomeAction    *volume.VolumeAction
	ServeHostPort int
}

// existingServeHostPort returns the host port the running VM's config
// publishes for the agent guest port, resolved by the same live-config rule
// serveBindingReachable uses, or fallback when it carries no candidate (a
// freshly created VM, a config whose bindings are all claimed by this run's
// user mappings, or one whose bindings name another guest port).
func existingServeHostPort(cfg *msb.SandboxConfig, fallback int, mappings []ports.PortMapping) int {
	if cfg == nil {
		return fallback
	}
	if port, ok := ports.LiveServeHostPort(cfg.PortBindings, mappings); ok {
		return port
	}
	return fallback
}

// serveBindingReachable reports whether the kept live VM's config publishes a
// binding the serve-only agent server is reachable on, resolved the way
// existingServeHostPort and ports.ResolveServeHostPort resolve a live config:
// a tag-matched serve binding, or the fallback for a read-back that lost the
// guest port. An unreadable config leaves the bindings unknown, and a VM whose
// bindings carry no candidate (e.g. one created by a shell run) has the agent
// server unreachable — either way it is not reachable until the VM is
// recreated. A reachable binding stays reachable even when this run's desired
// host port differs: existingServeHostPort keeps the live port.
func serveBindingReachable(live liveProjectVM, mappings []ports.PortMapping) bool {
	if live.configUnreadable || live.config == nil {
		return false
	}
	_, ok := ports.LiveServeHostPort(live.config.PortBindings, mappings)
	return ok
}

// liveProjectVM is what the launcher reads from the existing project VM before
// planning its reconfiguration. The zero value means no project VM exists.
//
//exhaustruct:ignore
type liveProjectVM struct {
	// handle is the project VM the decision is read from; vm.EnsureProjectVM
	// reuses it rather than looking the VM up again, so a recreate destroys
	// exactly this VM (specs/identity/sandbox-identity.md).
	handle           msb.SandboxHandle
	config           *msb.SandboxConfig
	configUnreadable bool
	// agentConfigFiles holds the agent config files read from the running VM,
	// keyed by guest path; nil when the VM could not be connected.
	agentConfigFiles map[string][]byte
}

// readLiveProjectVM reads the facts the reconfiguration decision compares
// against: the project VM's handle, its persisted config, and the agent config
// files currently in the VM. Reading the files attaches to the VM once and
// detaches before returning. A lookup error that cannot confirm the VM absent
// is returned, so it is never mistaken for "no VM".
func readLiveProjectVM(
	ctx context.Context,
	client msb.Client,
	k state.Key,
	agentConfigPaths []string,
	ui termio.Logger,
) (liveProjectVM, error) {
	handle, found, lookupErr := vm.FindProjectVM(ctx, client, k)
	if lookupErr != nil {
		return liveProjectVM{}, fmt.Errorf("locate project VM: %w", lookupErr)
	}
	if !found {
		return liveProjectVM{}, nil
	}
	config, configUnreadable := readExistingVMConfig(handle, k, ui)
	return liveProjectVM{
		handle:           handle,
		config:           config,
		configUnreadable: configUnreadable,
		agentConfigFiles: readAgentConfigFiles(ctx, handle, agentConfigPaths, ui),
	}, nil
}

// readAgentConfigFiles connects to the VM, reads the agent config files at
// paths, and detaches. A VM that cannot be connected (e.g. a stopped one)
// yields nil. The detach runs under the caller's context without its
// cancellation, so a cancelled run still releases the attach.
func readAgentConfigFiles(
	ctx context.Context,
	handle msb.SandboxHandle,
	paths []string,
	ui termio.Logger,
) map[string][]byte {
	sb, connectErr := handle.Connect(ctx)
	if connectErr != nil {
		ui.Verbosef("connecting to existing VM failed: %v (continuing)", connectErr)
		return nil
	}
	defer func() {
		if detachErr := sb.Detach(context.WithoutCancel(ctx)); detachErr != nil {
			ui.Verbosef("failed to detach live sandbox handle: %v", detachErr)
		}
	}()
	return reprovision.ReadVMConfig(ctx, sb, paths, ui)
}

// buildReconfigPlan computes the pure reconfiguration plan from the live VM
// facts and desired configuration: it compares the persisted fingerprints and
// image digest against this run's values and forces a recreate when the live
// config could not be read. It has no prompts or side effects; the final
// decision plans from one computation.
func buildReconfigPlan(
	opts options.RunOptions,
	configuredMounts mounts.Mounts,
	imageInfo image.ImageInfo, homeVol string, hs state.HomeState,
	cfs *reprovision.ConfigFiles,
	env envsecret.EnvSecrets,
	live liveProjectVM,
) (*reconfig.Plan, bool) {
	imageChanged := hs.ImageDigest != imageInfo.Digest

	var changedAgentConfig []string
	if len(live.agentConfigFiles) > 0 {
		changedAgentConfig = reprovision.ChangedAgentConfigPaths(cfs, live.agentConfigFiles)
	}

	desired := desiredFingerprints(opts, env, configuredMounts)
	envChanged := state.EnvChanged(hs.EnvState, env.Vars)
	secretsChanged := state.SecretsChanged(hs.SecretState, env.Secrets)
	networkChanged := state.NetworkChanged(hs.NetworkState, opts.Network)
	mountsChanged := state.MountsChanged(hs.MountState, configuredMounts)
	pendingEnv := hs.PendingLiveModify != nil && hs.PendingLiveModify.Kind == state.PendingLiveModifyEnv
	pendingMount := hs.PendingLiveModify != nil && hs.PendingLiveModify.Kind == state.PendingLiveModifyMount
	plan := reconfig.PlanReconfig(
		live.config,
		imageInfo.Identity,
		opts,
		reconfig.ChangeFlags{
			Image:          imageChanged,
			ImageDigestOld: hs.ImageDigest,
			ImageDigestNew: imageInfo.Digest,
			Env:            settingDiff(envChanged || pendingEnv, hs.EnvState, desired.Env),
			Secrets:        settingDiff(secretsChanged, hs.SecretState, desired.Secret),
			// Not desired.Network: a starting learning run lists its overlay.
			Network:           settingDiff(networkChanged, hs.NetworkState, state.BuildNetworkState(opts.Network)),
			Mounts:            settingDiff(mountsChanged || pendingMount, hs.MountState, desired.Mount),
			AgentConfig:       changedAgentConfig,
			DaemonlessAgent:   isDaemonless(opts.ResolvedAgent),
			BootMaxMemoryGrew: bootMaxMemoryGrew(live),
			HostMaxMemoryMiB:  vm.BootMaxMemoryMiB(),
			LearnRecording:    hs.LearnRecording,
		},
		homeVol,
	)

	// An unreadable config leaves PlanReconfig with nothing to compare, so its
	// change detectors are all skipped. Force a recreate through the normal
	// resolution path (plan.Recreate + a change label), which still prompts when
	// other clients are attached, instead of silently reusing a VM whose image,
	// env, or network may differ.
	if live.configUnreadable {
		plan.Recreate = true
		plan.Changes = append([]reconfig.Change{{Label: unreadableVMConfigChangeLabel}}, plan.Changes...)
	}
	return plan, imageChanged
}

// resolveReconfigDecision computes the reconfiguration decision from the live
// VM facts readLiveProjectVM read: it compares the persisted fingerprints,
// resolves the recreate/restart choice against any attached clients, and —
// when the VM will be recreated for a changed image — resolves the home-volume
// action. It neither touches the VM nor has home-volume side effects;
// applyReconfigHomeAction applies the resolved action. The desired env and
// secrets are the caller's single load (envsecret.LoadEnvAndSecrets), so the
// change comparison and the VM creation it leads to agree on one reading of
// the host files.
func resolveReconfigDecision(
	ctx context.Context,
	volumes *volume.Manager,
	k state.Key,
	opts options.RunOptions,
	configuredMounts mounts.Mounts,
	imageInfo image.ImageInfo, homeVol string, hs state.HomeState,
	cfs *reprovision.ConfigFiles,
	env envsecret.EnvSecrets,
	live liveProjectVM,
	homePolicy volume.ImageChangePolicy,
	ui promptUI,
) (reconfigDecision, error) {
	// Detect whether the project's image digest changed since the last run. The
	// home-volume prompt is deferred until the rebuild decision below confirms
	// we are actually switching to the new image.
	plan, imageChanged := buildReconfigPlan(opts, configuredMounts, imageInfo, homeVol, hs, cfs, env, live)
	if imageChanged {
		ui.Verbosef("image digest changed: %s -> %s", hs.ImageDigest, imageInfo.Digest)
	}
	// A pending home sync mutates the mounted volume, so an existing VM must
	// recreate under the same safety checks as an image change even when its
	// image already matches.
	if hs.PendingHomeSync && live.handle != nil && !plan.Recreate {
		plan.Recreate = true
		plan.Changes = append(
			[]reconfig.Change{{Label: pendingHomeSyncChangeLabel}},
			plan.Changes...,
		)
	}

	otherClients := state.CountActiveClients(k)
	if plan.RecordingEnded && otherClients > 0 && learnSessionOwned(k) {
		// A recording-only recreate waits while its owner and an attached client remain.
		plan.Recreate = false
	}
	actions, err := reconfig.ResolveReconfig(ctx, ui, plan, otherClients, plan.Changes)
	if err != nil {
		return reconfigDecision{}, err
	}

	// ResolveReconfig reports a daemon restart only when the plan does not
	// recreate, so actions.Restart already implies !actions.Recreate && !plan.Recreate.
	portsChanged := plan.PortsChanged
	serveHostPort := plan.ServeHostPort
	servePortDeferred := false
	if !actions.Recreate && portsChanged {
		// A kept VM defers the ports change and keeps serving on its existing
		// agent binding; the freshly probed port applies at the next recreate.
		serveHostPort = existingServeHostPort(live.config, serveHostPort, opts.Ports)
	}
	// In serve-only mode a kept VM is unreachable whenever it has no live serve
	// binding to keep: the ports change was deferred away from a VM that never
	// published one, or the config could not be read at all. A differing — but
	// published — host port stays reachable through existingServeHostPort.
	if !actions.Recreate && opts.ServeOnly && live.handle != nil && !serveBindingReachable(live, opts.Ports) {
		servePortDeferred = true
	}
	decision := reconfigDecision{
		Recreate:          actions.Recreate,
		Restart:           actions.Restart,
		ModifyEnv:         actions.ModifyEnv,
		ModifyMounts:      actions.ModifyMounts,
		FallbackRecreate:  actions.FallbackRecreate,
		PortsChanged:      portsChanged,
		ServePortDeferred: servePortDeferred,
		ServeHostPort:     serveHostPort,
	}
	// The home-volume question only matters when we are actually switching to
	// the new image, so it is asked after the rebuild decision instead of up
	// front. When the rebuild is deferred (keep current VM) or no state exists
	// yet (fresh home already created), the prompt is skipped. With no project
	// VM, an existing home volume is still switched to the new image by the VM
	// created this run, so it takes the same home action.
	creatingOverExistingHome := live.handle == nil && homeVol != ""
	if (imageChanged || hs.PendingHomeSync) && (decision.Recreate || creatingOverExistingHome) {
		action := volumes.ResolveHomeAction(ui, hs.ImageDigest, imageInfo.Digest, homePolicy)
		decision.HomeAction = &action
	}

	return decision, nil
}

// learnSessionOwned reports whether another launcher holds the learn owner lock.
func learnSessionOwned(k state.Key) bool {
	release, err := learn.ClaimSession(k)
	if err == nil {
		release()
	}
	return errors.Is(err, learn.ErrSessionOwned)
}

// settingDiff pairs a fingerprinted setting's change detection with the entries
// recorded for the running VM and those of this run. Absent (nil) entries are a
// state written before entries were recorded.
func settingDiff(changed bool, applied, desired state.FingerprintState) reconfig.SettingDiff {
	return reconfig.SettingDiff{
		Changed:         changed,
		AppliedRecorded: applied.Entries != nil,
		Applied:         applied.Entries,
		Desired:         desired.Entries,
	}
}

// detectAndOfferMemoryRaise detects a memory-limit hit from the live project
// VM's system log and metrics and offers a raise. It reads what only the
// prepare path knows (the VM's configured and boot-maximum memory) and
// delegates the detection, dedup, prompt, and persistence to the shared
// resourceproposal core, so the next-launch and post-attach paths share one
// anti-nag state machine (specs/resources/resource-limit-proposal.md). It
// returns the shared outcome: the persisted memory setting, whether the
// enable-auto-grow offer was accepted, and the persisted memory-autogrow.max
// ceiling the run that accepted the raise supervises against.
func detectAndOfferMemoryRaise(
	ctx context.Context,
	live liveProjectVM,
	k state.Key,
	opts options.RunOptions,
	hs state.HomeState,
	paths configpaths.ConfigPaths,
	ui promptUI,
) resourceproposal.MemoryRaiseOutcome {
	if live.handle == nil {
		return resourceproposal.MemoryRaiseOutcome{}
	}
	currentMiB := uint32(0)
	if live.config != nil {
		currentMiB = live.config.MemoryMiB
	}
	hostAvailableMiB, hostAvailableKnown := hostfigures.AvailableMemoryMiB()
	return resourceproposal.DetectAndOfferMemoryRaise(resourceproposal.MemoryRaiseRequest{
		Context:  ctx,
		Key:      k,
		Observer: live.handle,
		Marker:   hs.ResourcePressure,
		Limits: resourceproposal.MemoryLimits{
			CurrentMiB: currentMiB,
			// The enable offer derives its ceiling from the memory this run
			// will apply, never from the VM's recorded limit: an unpinned growth
			// leaves the record above the configured value, and the next
			// launch's reconcile shrinks it back.
			FallbackCurrentMiB: options.ParseMemory(opts.Memory),
			BootMaxMiB:         offerMemoryCeilingMiB(live),
			AutogrowBootMaxMiB: bootMaxMemoryMiB(live),
			HostAvailableMiB:   hostAvailableMiB,
			HostAvailableKnown: hostAvailableKnown,
			AutogrowEnabled:    opts.MemoryAutogrowEnabled,
			AutogrowMaxMiB:     memoryAutogrowMaxMiB(opts),
		},
		WitnessedHeadroomTrip: false,
		OOMOnly:               false,
		Options:               opts,
		Paths:                 paths,
		UI:                    ui,
	})
}

// bootMaxMemoryGrew reports whether a freshly created VM would boot with a
// higher memory maximum than the live one.
func bootMaxMemoryGrew(live liveProjectVM) bool {
	return live.config != nil && vm.BootMaxMemoryMiB() > live.config.MaxMemoryMiB
}

// bootMaxMemoryMiB is the live VM's boot maximum (host RAM at creation), the
// hard cap on a live resize and so the ceiling for the auto-grow path. It is 0
// when unknown, which the ceiling resolver reads as "no clamp".
func bootMaxMemoryMiB(live liveProjectVM) uint32 {
	if live.config == nil {
		return 0
	}
	return live.config.MaxMemoryMiB
}

// offerMemoryCeilingMiB is the maximum a memory raise may suggest: the live VM's
// maximum, or the host's current maximum when that is higher. A raise above the
// live maximum is honoured by a recreate that boots with the host's RAM (the
// boot-maximum-grew change), so the offer must not be capped at the stale
// pre-recreate figure.
func offerMemoryCeilingMiB(live liveProjectVM) uint32 {
	liveMaxMiB := bootMaxMemoryMiB(live)
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="at equality the branch returns hostMaxMiB and the fall-through returns the same liveMaxMiB, so > and >= agree"
	if hostMaxMiB := vm.BootMaxMemoryMiB(); hostMaxMiB > liveMaxMiB {
		return hostMaxMiB
	}
	return liveMaxMiB
}

// memoryAutogrowMaxMiB is the configured explicit auto-grow ceiling, or zero
// when unset: unlike a memory size, an empty ceiling means "derive one".
func memoryAutogrowMaxMiB(opts options.RunOptions) uint32 {
	ceilingMiB, _ := options.ParseMemoryOK(opts.MemoryAutogrowMax)
	return ceilingMiB
}

// applyReconfigHomeAction applies the home-volume action the decision resolved
// and returns the home volume to mount. A nil HomeAction means no home-volume
// change applies, so the current volume is returned unchanged. A "quit" action
// aborts the run with a vm.ExitError. A real run calls this under the exclusive
// project lock only after the attached-client check confirms its recreate
// proceeds, so a deferred recreate leaves home state untouched; a skipVM
// prepare leaves a migrate or reset uncommitted, because applying it would
// spawn a throwaway VM.
func applyReconfigHomeAction(
	ctx context.Context,
	client msb.Client,
	volumes *volume.Manager,
	k state.Key,
	homeVol string,
	imageInfo image.ImageInfo,
	skipVM bool,
	decision reconfigDecision,
	ui opsUI,
) (string, error) {
	if decision.HomeAction == nil {
		return homeVol, nil
	}
	if *decision.HomeAction == volume.ActionQuit {
		ui.Infof("exiting as requested by user")
		return "", &vm.ExitError{Code: 1}
	}
	newVol, err := volumes.ApplyHomeAction(ctx, client, k, homeVol, imageInfo, *decision.HomeAction, skipVM, ui)
	if err != nil {
		return "", fmt.Errorf("apply home action: %w", err)
	}
	return newVol, nil
}

// readExistingVMConfig reads the existing project VM's config, including its
// live mounts. A failed Config read is surfaced as a warning and reported as
// unreadable, so the caller can force a recreate instead of silently reusing a
// VM whose image, env, or network may differ (specs/vm/reconfig-decision.md).
func readExistingVMConfig(
	handle msb.SandboxHandle,
	k state.Key,
	ui termio.Logger,
) (*msb.SandboxConfig, bool) {
	cfg, configReadErr := handle.Config()
	configUnreadable := configReadErr != nil
	if configUnreadable {
		ui.Warnf(
			"reading the existing VM config for %s failed: %v; treating the VM as changed (a recreate is required)",
			vm.ProjectVMName(k), configReadErr,
		)
	}
	applyLiveMounts(cfg, handle, ui)
	applyLivePorts(cfg, handle, ui)
	return cfg, configUnreadable
}

// applyLiveMounts fills cfg.Volumes with the mounts the persisted config
// records, which the SDK's Config() drops (specs/vm/live-mount-readback.md). Until
// it runs, cfg.Volumes is empty and the size/quota/home detectors see nothing. A
// read failure is reported at verbose level and leaves cfg.Volumes untouched, so
// the decision proceeds without the mount-based detectors instead of aborting
// the run.
func applyLiveMounts(cfg *msb.SandboxConfig, handle msb.SandboxHandle, ui termio.Logger) {
	if cfg == nil {
		return
	}
	liveMounts, err := handle.ConfigMounts()
	if err != nil {
		ui.Verbosef("reading VM mounts failed: %v (continuing)", err)
		return
	}
	cfg.Volumes = liveMounts
}

// applyLivePorts fills cfg.PortBindings with the published ports the persisted
// config records, which the SDK's Config() drops just like mounts
// (specs/vm/live-mount-readback.md). Until it runs, cfg.PortBindings is empty and
// the ports detectors would see every run as changed. A read failure is
// reported at verbose level and leaves the bindings untouched, so the decision
// degrades instead of aborting the run.
func applyLivePorts(cfg *msb.SandboxConfig, handle msb.SandboxHandle, ui termio.Logger) {
	if cfg == nil {
		return
	}
	livePorts, err := handle.ConfigPorts()
	if err != nil {
		ui.Verbosef("reading VM ports failed: %v (continuing)", err)
		return
	}
	cfg.PortBindings = livePorts
}

// detectAndOfferDiskRaise offers the project's recorded, unanswered disk hits
// (the next launch does not probe; the VM may be stopped) and returns opts with
// any accepted size, so this run applies it (specs/resources/resource-limit-proposal.md
// §1e, §5).
func detectAndOfferDiskRaise(
	k state.Key,
	opts options.RunOptions,
	hs state.HomeState,
	paths configpaths.ConfigPaths,
	ui promptUI,
) options.RunOptions {
	raised := resourceproposal.DetectAndOfferDiskRaise(
		k,
		nil,
		hs.DiskPressure,
		resourceproposal.WithHostFreeSpace(resourceproposal.RunDiskLimits(opts)),
		opts,
		paths,
		ui,
	)
	if setting, ok := raised["disk-size"]; ok {
		opts.DiskSize = setting
	}
	if setting, ok := raised["workspace-quota"]; ok {
		opts.WorkspaceQuota = setting
	}
	if setting, ok := raised["tmp-size"]; ok {
		opts.TmpSize = setting
	}
	return opts
}

// isDaemonless reports whether the resolved agent runs no server, so an
// agent-config change has nothing to restart. An unresolved agent is not
// assumed daemonless.
func isDaemonless(resolved agent.Resolved) bool {
	return resolved.Profile != nil && resolved.Daemon == nil
}
