// Package reconfig plans and resolves the reconfiguration of a project VM:
// which changes force a recreate, a daemon restart, or a live modification,
// and how to apply them given other attached clients.
package reconfig

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/termio"
)

const (
	changeLabelPublishedPorts     = "published port(s)"
	changeLabelNetworkPolicy      = "network policy"
	changeLabelBindMounts         = "host bind mounts"
	changeLabelImage              = "image"
	changeLabelHomeVolume         = "home volume"
	changeLabelEnv                = "environment variables"
	changeLabelSecrets            = "secrets"
	changeLabelAgentConfig        = "agent config"
	changeLabelMemoryAboveBootMax = "memory above boot maximum"
	changeLabelNestedVirt         = "nested virtualization"
)

// Notes shown for a fingerprinted setting whose entries are unchanged although
// its fingerprint differs: the change lies in what the entries leave out.
const (
	valuesChangedNote       = "values changed"
	secretValuesChangedNote = "values or other secret settings changed"
	networkRuleChangedNote  = "emitted rules changed (no configured entry differs)"
)

// Change describes one changed setting for display. A single value shows as
// Old → New; a set of values (mounts, network entries, ports, changed files)
// shows as Details lines. Env and secret values are never part of a Change.
//
//exhaustruct:ignore
type Change struct {
	Label   string
	Old     string
	New     string
	Details []string
}

// SettingDiff is a fingerprinted setting's change detection with the display
// entries recorded when the VM was created (Applied) and those of this run
// (Desired). AppliedRecorded is false when the VM's state predates recorded
// entries, so the previous value cannot be shown.
type SettingDiff struct {
	Changed         bool
	AppliedRecorded bool
	Applied         []string
	Desired         []string
}

// settingChange renders a changed setting: the removed and added entries, the
// note when the entries match, or every desired entry when the applied ones
// were never recorded.
func settingChange(label, sameEntriesNote string, diff SettingDiff) Change {
	if !diff.AppliedRecorded {
		details := []string{"(previous value not recorded)"}
		for _, entry := range diff.Desired {
			details = append(details, "+ "+entry)
		}
		return Change{Label: label, Details: details}
	}
	details := entryDiff(diff.Applied, diff.Desired)
	if len(details) == 0 {
		details = []string{sameEntriesNote}
	}
	return Change{Label: label, Details: details}
}

// entryDiff lists the entries only in applied as "- entry", then the entries
// only in desired as "+ entry", each in its input order.
func entryDiff(applied, desired []string) []string {
	var lines []string
	for _, entry := range applied {
		if !slices.Contains(desired, entry) {
			lines = append(lines, "- "+entry)
		}
	}
	for _, entry := range desired {
		if !slices.Contains(applied, entry) {
			lines = append(lines, "+ "+entry)
		}
	}
	return lines
}

// FormatSizeSpec returns the raw user spec verbatim when it matches valueMiB,
// else the normalized "<valueMiB>M" form.
func FormatSizeSpec(valueMiB uint32, raw string) string {
	if raw != "" && options.ParseMemory(raw) == valueMiB {
		return raw
	}
	return strconv.FormatUint(uint64(valueMiB), 10) + "M"
}

// SizeChange is a helper to create a Change with formatted size values.
func SizeChange(label string, old, newSize uint32, oldRaw, newRaw string) Change {
	return Change{
		Label: label,
		Old:   FormatSizeSpec(old, oldRaw),
		New:   FormatSizeSpec(newSize, newRaw),
	}
}

// Plan captures the reconfiguration decision for a project VM.
//
//exhaustruct:ignore
type Plan struct {
	Changes []Change
	// ServeHostPort is the resolved published host port for serve-only mode (0
	// when not serving).
	ServeHostPort int
	Recreate      bool
	// RecordingEnded reports that the only reason the plan recreates is the
	// end of the running VM's learn-mode recording: the observation overlay's
	// removal needs the recreate, but no configured setting differs, so no
	// change list accompanies it. PlanReconfig leaves it true only when no
	// change joined the recreate; the resolution then replaces the change list
	// with one line naming the recording end.
	RecordingEnded bool
	// ModifyEnv reports that environment variables changed, so the VM can be
	// modified live. Daemon agents also set RestartDaemons; daemonless agents
	// have no daemon to restart.
	ModifyEnv bool
	// ModifyMounts reports that only extra host bind mounts changed, so the VM
	// can be modified with a stop/start instead of recreated.
	ModifyMounts   bool
	RestartDaemons bool
	// PortsChanged reports whether the desired published port bindings differ
	// from the ones the existing VM carries.
	PortsChanged bool
	// NewSessionAgentConfig lists a daemonless agent's changed config files.
	// Provisioning already writes them and the agent reads them when it next
	// starts, so they need neither a restart nor a prompt, only a notice.
	NewSessionAgentConfig []string
}

func configChangeList(changes []Change) string {
	return changeListUnder("Project VM config changed:", changes)
}

// changeListUnder renders the changes as an indented list below heading.
func changeListUnder(heading string, changes []Change) string {
	lines := []string{heading}
	for _, c := range changes {
		switch {
		case c.Old != "" && c.New != "":
			lines = append(
				lines,
				"  - "+termio.EscapeControl(c.Label)+": "+termio.EscapeControl(c.Old)+" → "+termio.EscapeControl(c.New),
			)
		case len(c.Details) > 0:
			lines = append(lines, "  - "+termio.EscapeControl(c.Label)+":")
			for _, detail := range c.Details {
				lines = append(lines, "      "+termio.EscapeControl(detail))
			}
		default:
			lines = append(lines, "  - "+termio.EscapeControl(c.Label))
		}
	}
	return strings.Join(lines, "\n")
}

// warnAloneChange announces a change applied without asking because no other
// client is attached. It is a warning that lists every change with its resolved
// values, so a rebuild that e.g. adds a host mount is visible before the agent
// attaches.
func warnAloneChange(ui termio.Logger, action string, changes []Change) {
	heading := "Project VM config changed; " + action + " (no other client attached):"
	ui.Warn(changeListUnder(heading, changes))
}

// ChangeFlags carries the change detections that PlanReconfig cannot derive
// from the live VM config, because the microsandbox SDK does not round-trip
// these settings when reading an existing VM back. Each flag is computed by
// comparing a persisted fingerprint against the desired state.
type ChangeFlags struct {
	Image bool
	// ImageDigestOld and ImageDigestNew show what changed when the persisted
	// image reference is unchanged and only its digest changed.
	ImageDigestOld string
	ImageDigestNew string
	Env            SettingDiff
	Secrets        SettingDiff
	Network        SettingDiff
	Mounts         SettingDiff
	// AgentConfig lists the guest paths of agent config files that differ from
	// the running VM; empty means unchanged.
	AgentConfig []string
	// DaemonlessAgent reports that the agent runs no server, so an agent-config
	// change has nothing to restart.
	DaemonlessAgent bool
	// LearnRecording marks the persisted state of the running VM as one whose
	// creation used the learn-mode observation overlay. Its recording proxy is
	// launcher-owned, so when the persisted entries already describe the
	// entries this run wants, a fingerprint difference is the overlay's
	// removal: PlanReconfig reports it as the recording end.
	LearnRecording bool
	// BootMaxMemoryGrew reports that a freshly created VM would boot with a
	// higher memory maximum than the live one (the host gained RAM), so a
	// recreate can apply memory above the live maximum.
	BootMaxMemoryGrew bool
	// HostMaxMemoryMiB is the memory maximum a freshly created VM boots with
	// (the host's RAM); zero means unknown. A requested memory above it is shown
	// clamped to it, matching the creation-side clamp.
	HostMaxMemoryMiB uint32
}

// PlanReconfig computes the reconfiguration plan given the current VM config
// and the desired state. image is the structured identity of the runner image
// this run wants, so the comparison never parses a reference the launcher itself
// rendered; only the persisted cfg.Image is parsed, because it is read back from
// the VM. Returns a nil Plan when there is no existing config (first creation)
// or nothing needs to change.
func PlanReconfig(
	cfg *msb.SandboxConfig,
	image naming.ImageIdentity,
	opts options.RunOptions,
	flags ChangeFlags,
	homeVol string,
) *Plan {
	d := &Plan{}
	if cfg == nil {
		return d
	}

	// Recreation triggers (cannot be changed live).
	if imageRecreate(cfg, image, flags.Image) {
		d.addRecreate(imageChange(cfg, image, flags))
	}
	if change, ok := tmpSizeChange(cfg, opts); ok {
		d.addRecreate(change)
	}
	if change, ok := workspaceQuotaChange(cfg, opts); ok {
		d.addRecreate(change)
	}
	if homeVolumeChange(cfg, homeVol) {
		d.addRecreate(Change{
			Label: changeLabelHomeVolume,
			Old:   cfg.Volumes[mounts.VMHomeDir].Named,
			New:   homeVol,
		})
	}
	if change, ok := rootDiskChange(cfg, opts); ok {
		d.addRecreate(change)
	}
	if change, ok := nestedVirtChange(cfg, opts); ok {
		d.addRecreate(change)
	}
	// Memory above the boot maximum cannot be applied live. A recreate applies
	// it only when a fresh VM boots with a higher maximum; otherwise the memory
	// is clamped live, since a recreate would hit the same maximum and repeat on
	// every launch.
	if flags.BootMaxMemoryGrew && memoryAboveBootMax(cfg, opts) {
		d.addRecreate(memoryAboveBootMaxChange(cfg, opts, flags.HostMaxMemoryMiB))
	}

	// Port publish state (serve-only) must match; a mismatch requires recreate
	// since microsandbox applies a published-port change only with a restart.
	// Network policy is creation-only too; its comparison is fingerprint-based
	// (NetworkChanged) because the SDK does not round-trip network config.
	var portsChange Change
	d.ServeHostPort, portsChange, d.PortsChanged = publishReconfig(opts, cfg)
	if d.PortsChanged {
		d.addRecreate(portsChange)
	}
	if flags.Network.Changed {
		if flags.LearnRecording && networkRecordingEnd(flags.Network) {
			// The recording overlay's removal needs the recreate, but no
			// user-visible setting differs: the plan names the recording end
			// instead of a network-policy change.
			d.Recreate = true
			d.RecordingEnded = true
		} else {
			d.addRecreate(settingChange(changeLabelNetworkPolicy, networkRuleChangedNote, flags.Network))
		}
	}

	d.applyChangeTiers(flags)

	// Another change joined a recording-end recreate, so the change list shows
	// the changes and the recording end is no longer the recreate's only
	// reason.
	d.RecordingEnded = d.RecordingEnded && len(d.Changes) == 0

	return d
}

// networkRecordingEnd reports whether a network recreate of a VM whose state
// records for learn mode is only the observation overlay's removal: the
// display entries this run wants match the ones the VM recorded, so no
// configured setting differs. A state that never recorded entries cannot tell
// the two apart and is shown like today.
func networkRecordingEnd(diff SettingDiff) bool {
	if !diff.AppliedRecorded {
		return false
	}
	return len(entryDiff(diff.Applied, diff.Desired)) == 0
}

// applyChangeTiers assigns fingerprinted changes to the rebuild tier or their
// live modify tier.
func (d *Plan) applyChangeTiers(flags ChangeFlags) {
	// Secret changes are folded into the rebuild tier (baked into the VM at
	// creation).
	if !d.Recreate {
		d.applySecretRecreate(flags)
	}
	d.applyMountTier(flags)
	d.applyEnvTier(flags)
	d.applyAgentConfigTier(flags)
}

func (d *Plan) applyMountTier(flags ChangeFlags) {
	if !flags.Mounts.Changed {
		return
	}
	mountChange := settingChange(changeLabelBindMounts, valuesChangedNote, flags.Mounts)
	if d.Recreate || flags.Env.Changed {
		d.addRecreate(mountChange)
		return
	}
	d.ModifyMounts = true
	d.Changes = append(d.Changes, mountChange)
}

func (d *Plan) applyEnvTier(flags ChangeFlags) {
	if d.Recreate || !flags.Env.Changed {
		return
	}
	d.ModifyEnv = true
	d.Changes = append(d.Changes, settingChange(changeLabelEnv, valuesChangedNote, flags.Env))
	if !flags.DaemonlessAgent {
		d.RestartDaemons = true
	}
}

func (d *Plan) applyAgentConfigTier(flags ChangeFlags) {
	if d.Recreate || len(flags.AgentConfig) == 0 {
		return
	}
	if flags.DaemonlessAgent {
		d.NewSessionAgentConfig = flags.AgentConfig
		return
	}
	// Preserve the agent-config restart request even alongside a live mount
	// modify: a mount change that actually restarts the VM runs boot setup and
	// skips the restart, while an empty mount delta stays connected and still
	// restarts the daemon for the new config.
	d.RestartDaemons = true
	if !d.ModifyMounts {
		d.Changes = append(d.Changes, Change{Label: changeLabelAgentConfig, Details: flags.AgentConfig})
	}
}

// addRecreate records a change that can only be applied by recreating the VM.
func (d *Plan) addRecreate(change Change) {
	d.Recreate = true
	d.Changes = append(d.Changes, change)
}

// applySecretRecreate adds secret changes as recreation triggers.
func (d *Plan) applySecretRecreate(flags ChangeFlags) {
	if flags.Secrets.Changed {
		d.addRecreate(settingChange(changeLabelSecrets, secretValuesChangedNote, flags.Secrets))
	}
}

// imageChange describes an image recreate with the VM's persisted reference and
// the one this run wants, when they differ, or the old and new digest when only
// the digest changed under the same reference; a change without either keeps
// the bare label.
func imageChange(cfg *msb.SandboxConfig, image naming.ImageIdentity, flags ChangeFlags) Change {
	want := image.Ref()
	if cfg.Image != want {
		return Change{Label: changeLabelImage, Old: cfg.Image, New: want}
	}
	if flags.ImageDigestOld != "" && flags.ImageDigestOld != flags.ImageDigestNew {
		return Change{Label: changeLabelImage, Old: flags.ImageDigestOld, New: flags.ImageDigestNew}
	}
	return Change{Label: changeLabelImage}
}

// memoryAboveBootMaxChange describes the memory raise that needs a recreate,
// naming the memory a freshly created VM actually gets after clamping to the
// host maximum.
func memoryAboveBootMaxChange(cfg *msb.SandboxConfig, opts options.RunOptions, hostMaxMemoryMiB uint32) Change {
	want := options.ParseMemory(opts.Memory)
	if hostMaxMemoryMiB > 0 {
		want = min(want, hostMaxMemoryMiB)
	}
	return SizeChange(
		changeLabelMemoryAboveBootMax,
		cfg.MemoryMiB,
		want,
		"",
		opts.Memory,
	)
}

// imageRecreate reports whether the runner image differs from the configured one.
func imageRecreate(cfg *msb.SandboxConfig, image naming.ImageIdentity, flag bool) bool {
	if flag {
		return true
	}
	return image.Ref() != "" && cfg.Image != "" && !sameImageRef(cfg.Image, image)
}

// sameImageRef reports whether a persisted image reference names the same runner
// image as the given structured identity, tolerating the legacy prefixed,
// prefix-free and content-addressed spellings of one (slug, agent) so a VM
// created under one spelling is not recreated merely because the launcher now
// computes another. A digest-pinned or non-runner persisted reference names no
// (slug, agent) pair, so it is never the same image. Two content-addressed
// references are the same image only when their content ids match: the persisted
// image digest that normally gates a switch is recorded by the home action
// before the VM is replaced, so after a failed replacement the content ref is
// the remaining signal that the live VM is on the old content.
func sameImageRef(persisted string, image naming.ImageIdentity) bool {
	parsed := naming.ParseImageTag(persisted)
	if !isNameImage(parsed) {
		return false
	}
	if parsed.Slug != image.Slug || parsed.Agent != image.Agent {
		return false
	}
	// Both content-addressed: the content id decides.
	if parsed.ContentID != "" && image.ContentID != "" {
		return parsed.ContentID == image.ContentID
	}
	// At least one is a name/legacy spelling (the upgrade from a 0.6.0 or
	// pre-0.6 VM): same slug+agent is the same image.
	return true
}

// isNameImage reports whether info parsed to a recognizable project name
// reference: a slug and agent with no digest. A foreign or digest-pinned
// reference has no agent, while a content-addressed ref is still a name image.
func isNameImage(info naming.ArtifactInfo) bool {
	return info.Slug != "" && info.Agent != "" && info.Digest == ""
}

// tmpSizeChange reports the /tmp tmpfs size change, if any. It compares only an
// explicit tmp-size: an unset spec is the memory-derived default, and comparing
// that would recreate every existing VM whose memory is below the default.
func tmpSizeChange(cfg *msb.SandboxConfig, opts options.RunOptions) (Change, bool) {
	want, ok := options.ParseMemoryOK(opts.TmpSize)
	if !ok {
		return Change{}, false
	}
	// Mirror the creation-side clamp (vm.effectiveTmpSizeMiB): a tmp above the
	// live VM's boot maximum was created clamped to it, so comparing the raw
	// value would recreate the VM on every run.
	// gomutants:disable-next-line INTEGER_INCREMENT reason="MaxMemoryMiB is a VM memory in MiB and is always at least options.MinMemoryMiB, so >0 and >1 agree"
	if cfg.MaxMemoryMiB > 0 {
		want = min(want, cfg.MaxMemoryMiB)
	}
	tmp, ok := cfg.Volumes[mounts.TmpMountPath]
	if !ok || tmp.SizeMiB == want {
		return Change{}, false
	}
	return SizeChange("/tmp tmpfs size", tmp.SizeMiB, want, FormatSizeSpec(tmp.SizeMiB, ""), opts.TmpSize), true
}

// workspaceQuotaChange reports the /workspace write-quota change, if any.
func workspaceQuotaChange(cfg *msb.SandboxConfig, opts options.RunOptions) (Change, bool) {
	want, ok := options.ParseMemoryOK(opts.WorkspaceQuota)
	if !ok {
		return Change{}, false
	}
	ws, ok := cfg.Volumes[mounts.WorkspaceMountPath]
	if !ok || ws.QuotaMiB == want {
		return Change{}, false
	}
	return SizeChange(
		"/workspace write quota",
		ws.QuotaMiB,
		want,
		FormatSizeSpec(ws.QuotaMiB, ""),
		opts.WorkspaceQuota,
	), true
}

// homeVolumeChange reports whether the requested home volume differs from the
// one baked into the VM. A migration/reset points state at a new volume, which
// can only take effect by recreating the VM with the new volume mounted.
func homeVolumeChange(cfg *msb.SandboxConfig, homeVol string) bool {
	if homeVol == "" {
		return false
	}
	home, ok := cfg.Volumes[mounts.VMHomeDir]
	return ok && home.Named != homeVol
}

// rootDiskChange reports the root-disk size change, if any.
func rootDiskChange(cfg *msb.SandboxConfig, opts options.RunOptions) (Change, bool) {
	want, ok := options.ParseMemoryOK(opts.DiskSize)
	if !ok {
		return Change{}, false
	}
	// A managed root disk grows live (vm.reconcileResourceConfig); only a
	// decrease, or a disk whose size is not recorded, needs a recreate.
	if cfg.RootDisk != nil && cfg.RootDisk.SizeMiB <= want {
		return Change{}, false
	}
	// The display form normalises back to "<size>M", so passing no raw spec is
	// identical to re-formatting the current size.
	return SizeChange("root disk size", diskMiBOr0(cfg), want, "", opts.DiskSize), true
}

// nestedVirtChange reports a nested-virtualization setting that differs from the
// VM's. Both directions recreate, because the setting is applied at creation
// only. The live value is read back from the persisted config; nil means the
// provider left it unknown and never triggers (the unknown-values rule).
func nestedVirtChange(cfg *msb.SandboxConfig, opts options.RunOptions) (Change, bool) {
	if cfg.NestedVirt == nil || *cfg.NestedVirt == opts.NestedVirt {
		return Change{}, false
	}
	return Change{
		Label: changeLabelNestedVirt,
		Old:   nestedVirtState(*cfg.NestedVirt),
		New:   nestedVirtState(opts.NestedVirt),
	}, true
}

// nestedVirtState renders a nested-virtualization flag for display.
func nestedVirtState(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// publishReconfig returns the resolved serve-only host port, the published
// ports change, and whether the desired bindings differ from the VM's.
func publishReconfig(opts options.RunOptions, cfg *msb.SandboxConfig) (int, Change, bool) {
	want := desiredPublishBindings(opts, cfg)
	hostPort, _ := ports.ServeHostBinding(want)
	if ports.BindingsEqual(want, cfg.PortBindings) {
		return hostPort, Change{}, false
	}
	change := Change{
		Label:   changeLabelPublishedPorts,
		Details: entryDiff(describeBindings(cfg.PortBindings), describeBindings(want)),
	}
	return hostPort, change, true
}

// describeBindings renders port bindings as sorted "<bind>:<host> → <guest>/<protocol>" lines.
func describeBindings(bindings []msb.PortBinding) []string {
	lines := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		lines = append(lines, fmt.Sprintf("%s:%d → %d/%s",
			binding.Bind, binding.HostPort, binding.GuestPort, binding.Protocol))
	}
	sort.Strings(lines)
	return lines
}

// memoryAboveBootMax reports whether the desired memory exceeds the VM's boot
// maximum (host RAM at creation): no live modification is possible above it.
func memoryAboveBootMax(cfg *msb.SandboxConfig, opts options.RunOptions) bool {
	return opts.Memory != "" && cfg.MaxMemoryMiB > 0 &&
		options.ParseMemory(opts.Memory) > cfg.MaxMemoryMiB
}

// UI is the role set reconfiguration resolution needs: level logging and
// interactive prompts.
type UI interface {
	termio.Logger
	termio.Prompter
}

// ApplyActions names what a resolved reconfiguration should apply: a VM
// recreate, a live env or mount modify, a daemon restart, or neither.
// FallbackRecreate allows a failed live modify to fall back to recreate
// instead of deferring the change.
type ApplyActions struct {
	Recreate         bool
	ModifyEnv        bool
	ModifyMounts     bool
	Restart          bool
	FallbackRecreate bool
}

// ResolveReconfig resolves a Plan into concrete apply actions based on the
// number of other attached clients.
func ResolveReconfig(
	ctx context.Context,
	ui UI,
	plan *Plan,
	otherClientCount int,
	changes []Change,
) (ApplyActions, error) {
	_ = ctx
	if plan.Recreate {
		return resolveRecreate(ui, otherClientCount, changes, plan.RecordingEnded)
	}
	if plan.ModifyMounts {
		return resolveMountModify(ui, plan, otherClientCount, changes)
	}
	if plan.RestartDaemons || plan.ModifyEnv {
		return resolveDaemonRestartOrEnvModify(ui, plan, otherClientCount, changes)
	}
	announceNewSessionAgentConfig(ui, plan)
	return ApplyActions{}, nil
}

// announceNewSessionAgentConfig tells the user which daemonless agent config
// files applied to the agent's next start.
func announceNewSessionAgentConfig(ui termio.Logger, plan *Plan) {
	if len(plan.NewSessionAgentConfig) == 0 {
		return
	}
	ui.Infof("agent config changed (%s); it is written for the agent's next start",
		strings.Join(plan.NewSessionAgentConfig, ", "))
}

// recordingEndNotice is the one line a recreate whose only change is the end of
// the VM's learn-mode recording is announced with, instead of a change list.
const recordingEndNotice = "Rebuilding the project VM (learn mode recording ended)"

func resolveRecreate(ui UI, otherClientCount int, changes []Change, recordingEnded bool) (ApplyActions, error) {
	if recordingEnded && len(changes) == 0 {
		if otherClientCount == 0 {
			ui.Warnf("%s", recordingEndNotice)
			return ApplyActions{
				Recreate:         true,
				ModifyEnv:        false,
				ModifyMounts:     false,
				Restart:          false,
				FallbackRecreate: false,
			}, nil
		}
		key, err := PromptRecordingEnd(ui, otherClientCount)
		if err != nil {
			return ApplyActions{}, nil //nolint:nilerr // brief: swallow select errors
		}
		if key == quitKey {
			return ApplyActions{}, errors.New("config apply aborted by user")
		}
		return ApplyActions{}, nil // keep
	}
	if otherClientCount == 0 {
		warnAloneChange(ui, "rebuilding the project VM", changes)
		return ApplyActions{
			Recreate:         true,
			ModifyEnv:        false,
			ModifyMounts:     false,
			Restart:          false,
			FallbackRecreate: false,
		}, nil
	}
	key, err := PromptA(ui, changes, otherClientCount)
	if err != nil {
		return ApplyActions{}, nil //nolint:nilerr // brief: swallow select errors
	}
	if key == quitKey {
		return ApplyActions{}, errors.New("config apply aborted by user")
	}
	return ApplyActions{}, nil // keep
}

func resolveMountModify(
	ui UI,
	plan *Plan,
	otherClientCount int,
	changes []Change,
) (ApplyActions, error) {
	if otherClientCount == 0 {
		warnAloneChange(ui, "restarting the project VM", changes)
		announceNewSessionAgentConfig(ui, plan)
		return ApplyActions{
			Recreate:         false,
			ModifyEnv:        false,
			ModifyMounts:     true,
			Restart:          plan.RestartDaemons,
			FallbackRecreate: true,
		}, nil
	}
	key, err := PromptRestartVM(ui, changes, otherClientCount)
	if err != nil {
		return ApplyActions{}, nil //nolint:nilerr // brief: swallow select errors
	}
	if key == quitKey {
		return ApplyActions{}, errors.New("config apply aborted by user")
	}
	announceNewSessionAgentConfig(ui, plan)
	return ApplyActions{}, nil // keep
}

func resolveDaemonRestartOrEnvModify(
	ui UI,
	plan *Plan,
	otherClientCount int,
	changes []Change,
) (ApplyActions, error) {
	if otherClientCount == 0 {
		action := "restarting the agent daemon"
		if !plan.RestartDaemons {
			action = "updating environment variables for new commands"
		}
		warnAloneChange(ui, action, changes)
		announceNewSessionAgentConfig(ui, plan)
		return ApplyActions{
			Recreate:         false,
			ModifyEnv:        plan.ModifyEnv,
			ModifyMounts:     false,
			Restart:          plan.RestartDaemons,
			FallbackRecreate: plan.ModifyEnv,
		}, nil
	}
	if !plan.RestartDaemons {
		ui.Infof("environment variables changed; they apply to new commands in the running VM")
		announceNewSessionAgentConfig(ui, plan)
		return ApplyActions{
			Recreate:         false,
			ModifyEnv:        plan.ModifyEnv,
			ModifyMounts:     false,
			Restart:          false,
			FallbackRecreate: false,
		}, nil
	}
	key, err := PromptB(ui, changes, otherClientCount)
	if err != nil {
		return ApplyActions{}, nil //nolint:nilerr // brief: swallow select errors
	}
	if key == quitKey {
		return ApplyActions{}, errors.New("config apply aborted by user")
	}
	if key != restartKey {
		return ApplyActions{}, nil // keep
	}
	return ApplyActions{
		Recreate:         false,
		ModifyEnv:        plan.ModifyEnv,
		ModifyMounts:     false,
		Restart:          true,
		FallbackRecreate: false,
	}, nil
}

func diskMiBOr0(cfg *msb.SandboxConfig) uint32 {
	if cfg.RootDisk == nil {
		return 0
	}
	return cfg.RootDisk.SizeMiB
}

// desiredPublishBindings returns the port bindings agents-sandbox wants on the
// project VM, composed by the single ports authority: the serve-only agent
// binding (with its resolved host port) plus the user-published mappings.
func desiredPublishBindings(opts options.RunOptions, cfg *msb.SandboxConfig) []msb.PortBinding {
	return ports.PublishBindings(
		opts.ServeOnly, ports.ResolveServeHostPort(cfg, opts.ServeOnly, opts.Ports), opts.Ports,
	)
}
