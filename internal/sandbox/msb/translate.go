package msb

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	msbSdk "github.com/superradcompany/microsandbox/sdk/go"
)

// The projection registers below name every exported field of an SDK struct a
// translator projects — both the option (input) structs and the return structs
// the phase-3 translators copy field for field. The drift test reflects over
// each struct and fails when a field is neither projected nor listed in the
// matching notModeled register, so an SDK release adding a field is caught here
// rather than silently ignored.
//
//nolint:goconst // The repeated strings are SDK field names the registers pin verbatim, not extractable constants.
var (
	execProjected = map[string]struct{}{
		"Cwd":        {},
		"Timeout":    {},
		"StdinPipe":  {},
		"StdinBytes": {},
		"TTY":        {},
		"User":       {},
		"Env":        {},
	}

	attachProjected = map[string]struct{}{
		"Cwd":        {},
		"User":       {},
		"Env":        {},
		"DetachKeys": {},
	}

	logProjected = map[string]struct{}{
		"Tail":    {},
		"Since":   {},
		"Until":   {},
		"Sources": {},
	}

	compactionProjected = map[string]struct{}{
		"Layers":       {},
		"DryRun":       {},
		"Disk":         {},
		"RootDiskOnly": {},
	}

	// execNotModeled names msbSdk.ExecConfig fields the launcher deliberately
	// drops.
	execNotModeled = map[string]string{
		"Rlimits": "the launcher sets no per-command resource limits",
	}

	// attachNotModeled names msbSdk.AttachConfig fields the launcher
	// deliberately drops.
	attachNotModeled = map[string]string{
		"Rlimits": "the launcher sets no per-attach resource limits",
	}

	// logNotModeled names msbSdk.LogOptions fields the launcher deliberately
	// drops. Empty today.
	logNotModeled = map[string]string{}

	// compactionNotModeled names msbSdk.DiskCompactionOptions fields the
	// launcher deliberately drops. Empty today.
	compactionNotModeled = map[string]string{}

	// storagePruneProjected names every field of msbSdk.StoragePruneOptions
	// the launcher projects onto PruneRequest.
	storagePruneProjected = map[string]struct{}{
		"DryRun":           {},
		"OlderThanSeconds": {},
	}

	// storagePruneNotModeled names msbSdk.StoragePruneOptions fields the
	// launcher deliberately drops. Empty today: every field is projected.
	storagePruneNotModeled = map[string]string{}

	// jobLogProjected names every field of msbSdk.JobLogOptions the launcher
	// projects onto JobLogQuery.
	jobLogProjected = map[string]struct{}{
		"Tail":       {},
		"Since":      {},
		"Until":      {},
		"Sources":    {},
		"FromCursor": {},
		"Follow":     {},
	}

	// jobLogNotModeled names msbSdk.JobLogOptions fields the launcher
	// deliberately drops. Empty today: every field is projected.
	jobLogNotModeled = map[string]string{}

	// storagePruneReportProjected names the msbSdk.StoragePruneReport fields
	// the launcher projects onto PruneReport. The notModeled register names the
	// rest, which PruneReport deliberately drops: the caller's DryRun echo.
	storagePruneReportProjected = map[string]struct{}{
		"FilesRemoved":           {},
		"LogicalBytesRemoved":    {},
		"PhysicalBytesReclaimed": {},
		"Entries":                {},
		"Truncated":              {},
	}
	storagePruneReportNotModeled = map[string]string{
		"DryRun": "the caller issued the prune, so the dry-run echo adds nothing",
	}

	// jobInfoProjected names every field of msbSdk.JobInfo the launcher
	// projects onto JobInfo; jobInfoNotModeled is empty because every field
	// is projected.
	jobInfoProjected = map[string]struct{}{
		"ID":            {},
		"RuntimeBootID": {},
		"Command":       {},
		"State":         {},
		"TTY":           {},
		"StdinClosed":   {},
		"PID":           {},
		"CreatedAt":     {},
		"StartedAt":     {},
		"FinishedAt":    {},
		"ExitCode":      {},
		"TimedOut":      {},
		"Failure":       {},
		"Error":         {},
	}
	jobInfoNotModeled = map[string]string{}

	// jobLogEntryProjected names every field of msbSdk.JobLogEntry the
	// launcher projects onto JobLogEntry; jobLogEntryNotModeled is empty
	// because every field is projected.
	jobLogEntryProjected = map[string]struct{}{
		"Timestamp": {},
		"Source":    {},
		"Data":      {},
		"Cursor":    {},
	}
	jobLogEntryNotModeled = map[string]string{}

	// logEntryProjected names every field of msbSdk.LogEntry the launcher
	// projects onto LogEntry; logEntryNotModeled is empty because every field
	// is projected.
	logEntryProjected = map[string]struct{}{
		"Source":    {},
		"SessionID": {},
		"Timestamp": {},
		"Data":      {},
		"Cursor":    {},
	}
	logEntryNotModeled = map[string]string{}

	// fsEntryProjected names every field of msbSdk.FsEntry the launcher
	// projects onto FsEntry; fsEntryNotModeled names the metadata fields the
	// launcher's entry model does not carry.
	fsEntryProjected = map[string]struct{}{
		"Path": {},
		"Kind": {},
		"Size": {},
		"Mode": {},
	}
	fsEntryNotModeled = map[string]string{
		"AccessTime": "the launcher lists entries without access timestamps",
		"GID":        "the launcher lists entries without owner group IDs",
		"ModTime":    "the launcher lists entries without modification timestamps",
		"UID":        "the launcher lists entries without owner user IDs",
	}

	// sandboxConfigProjected names every field of msbSdk.SandboxConfig the
	// adapter sets through a creation option.
	sandboxConfigProjected = map[string]struct{}{
		"Image":        {},
		"Labels":       {},
		"Volumes":      {},
		"Secrets":      {},
		"Env":          {},
		"Workdir":      {},
		"CPUs":         {},
		"MaxCPUs":      {},
		"MemoryMiB":    {},
		"MaxMemoryMiB": {},
		"Detached":     {},
		"NestedVirt":   {},
		"IdleTimeout":  {},
		"MaxDuration":  {},
		"PortBindings": {},
		"Network":      {},
		"RootDisk":     {},
		"Proxy":        {},
	}

	// sandboxConfigNotModeled names msbSdk.SandboxConfig fields the launcher
	// deliberately drops at creation. The reason is the contract: a field that
	// later becomes a launcher input is removed from here and added above.
	//nolint:gosec // G101: SDK field names, not credentials
	sandboxConfigNotModeled = map[string]string{
		"Name":                  "the launcher names the sandbox itself",
		"ImageFstype":           "the launcher uses OCI images, not raw disk images",
		"ImageBind":             "the launcher uses OCI images, not bind rootfs",
		"OCIUpperSizeMiB":       "deprecated SDK field; the launcher sets RootDisk",
		"CPUPlacement":          "host placement policy is left to the runtime default",
		"PlacementProfile":      "host placement profile is left to the runtime default",
		"THP":                   "transparent huge-page policy is left to the runtime default",
		"Shell":                 "the guest shell comes from the image",
		"SecurityProfile":       "the in-guest security profile is left to the runtime default",
		"DeploymentProfile":     "the deployment profile is left to the runtime default",
		"Hostname":              "hostname is left to the runtime",
		"User":                  "the guest user is set by the image and attach/exec requests",
		"Replace":               "a taken name fails closed; the launcher never replaces on create",
		"ReplaceWithTimeout":    "only meaningful with Replace, which the launcher does not set",
		"Ephemeral":             "the launcher manages the sandbox lifecycle explicitly",
		"Entrypoint":            "the image entrypoint is used",
		"Cmd":                   "the image cmd is used",
		"Init":                  "PID 1 init is left to the runtime default",
		"LogLevel":              "log level is left to the runtime default",
		"QuietLogs":             "quiet-logs is left to the runtime default",
		"Scripts":               "startup hooks come from the image",
		"MetricsSampleInterval": "metrics sampling is left to the runtime default",
		"DisableMetricsSample":  "metrics sampling is left to the runtime default",
		"Rlimits":               "the launcher sets no sandbox-wide resource limits",
		"PullPolicy":            "image pulling is driven by the launcher's image stage",
		"RegistryAuth":          "registry credentials are not passed by the launcher",
		"RegistryInsecure":      "plain-HTTP pulls are not used by the launcher",
		"RegistryCACerts":       "registry CA certificates are not passed by the launcher",
		"RegistryCACertPaths": "registry CA certificate paths are not passed by the " +
			"launcher",
		"Ports":             "the launcher publishes ports through explicit PortBindings",
		"PortsUDP":          "the launcher publishes ports through explicit PortBindings",
		"Vsock":             "vsock routes are not used by the launcher",
		"Patches":           "rootfs patches are not used by the launcher",
		"ociUpperSizeSet":   "unexported: set internally when a root disk size is provided",
		"registryAnonymous": "unexported: set internally by registry-auth options",
		"secretDefaults":    "unexported: built from each secret's per-secret passthrough settings",
	}

	// volumeConfigProjected names every field of msbSdk.VolumeConfig the
	// launcher projects onto VolumeSpec.
	volumeConfigProjected = map[string]struct{}{
		"Kind": {},
	}

	// volumeConfigNotModeled names msbSdk.VolumeConfig fields the launcher
	// deliberately drops at creation.
	volumeConfigNotModeled = map[string]string{
		"QuotaMiB": "the launcher creates unquoted directory volumes",
		"SizeMiB":  "the launcher creates directory volumes, not disk volumes",
		"Labels":   "the launcher does not label named volumes",
	}

	// modifyProjected names every field of msbSdk.ModifyOptions the launcher
	// projects onto ModifyOptions.
	modifyProjected = map[string]struct{}{
		"CPUs":            {},
		"MemoryMiB":       {},
		"RootDiskSizeMiB": {},
		"Policy":          {},
	}

	// modifyNotModeled names msbSdk.ModifyOptions fields the launcher
	// deliberately drops: the launcher only grows CPUs, memory and the root
	// disk live; everything else is applied by a recreate.
	modifyNotModeled = map[string]string{
		"MaxCPUs":       "the boot maximum is set at creation and never raised live",
		"MaxMemoryMiB":  "the boot maximum is set at creation and never raised live",
		"Env":           "env changes are baked in at creation, not patched live",
		"EnvRemove":     "env changes are baked in at creation, not patched live",
		"Labels":        "labels are set at creation and never patched live",
		"LabelsRemove":  "labels are set at creation and never patched live",
		"Workdir":       "the workdir is set at creation and never patched live",
		"Secrets":       "secrets are baked in at creation, not patched live",
		"SecretsRemove": "secrets are baked in at creation, not patched live",
		"Ports":         "published ports are recreated, not patched live",
		"PortsRemove":   "published ports are recreated, not patched live",
		"Mounts":        "mount changes are applied by a recreate, not live",
		"MountsRemove":  "mount changes are applied by a recreate, not live",
		"DryRun":        "the launcher always applies the modification it planned",
	}

	// sandboxModificationPlanProjected names the msbSdk.SandboxModificationPlan
	// field the launcher surfaces; the rest is notModeled.
	sandboxModificationPlanProjected = map[string]struct{}{
		"Conflicts": {},
	}
	sandboxModificationPlanNotModeled = map[string]string{
		"Sandbox":      "the caller already knows which sandbox it modified",
		"Status":       "the caller read the status before deciding to modify",
		"Applied":      "plan.applied is not guest completion; the tracked wait reports per-resource convergence",
		"Policy":       "the caller sets the policy it requested",
		"Changes":      "the launcher surfaces blocking conflicts, not the full change list",
		"Warnings":     "non-fatal planning warnings are not surfaced",
		"ResizeStatus": "convergence comes from the tracked wait's operations, not the plan's resize status",
	}

	// sandboxModificationResultProjected names every field of
	// msbSdk.SandboxModificationResult the launcher projects.
	sandboxModificationResultProjected = map[string]struct{}{
		"Plan":             {},
		"ResizeOperations": {},
	}
	sandboxModificationResultNotModeled = map[string]string{}

	// resizeOperationProjected names every field of msbSdk.ResizeOperation the
	// launcher carries; the launcher holds the whole operation to hand it back
	// to a bounded wait.
	resizeOperationProjected = map[string]struct{}{
		"ID":              {},
		"RuntimeBootID":   {},
		"Generation":      {},
		"RequestedTarget": {},
		"AcceptedTarget":  {},
		"Status":          {},
		"Outcome":         {},
		"Observation":     {},
	}
	resizeOperationNotModeled = map[string]string{}

	// resizeTargetProjected names every field of msbSdk.ResizeTarget the
	// launcher carries.
	resizeTargetProjected = map[string]struct{}{
		"Resource": {},
		"Online":   {},
		"TotalMiB": {},
	}
	resizeTargetNotModeled = map[string]string{}

	// resourceResizeStatusProjected names every field of
	// msbSdk.ResourceResizeStatus the launcher surfaces.
	resourceResizeStatusProjected = map[string]struct{}{
		"Resource":  {},
		"Requested": {},
		"Actual":    {},
		"Enforced":  {},
		"State":     {},
	}
	resourceResizeStatusNotModeled = map[string]string{}

	// diskCompactionResultProjected names every field of
	// msbSdk.DiskCompactionResult the launcher projects; DryRun is notModeled
	// because the caller issued the run and already knows whether it was one.
	diskCompactionResultProjected = map[string]struct{}{
		"InputLayers":       {},
		"SelectedLayers":    {},
		"OutputLayers":      {},
		"MaterializedBytes": {},
		"TotalUs":           {},
		"PauseUs":           {},
		"Disks":             {},
	}
	diskCompactionResultNotModeled = map[string]string{
		"DryRun": "the caller issued the run and already knows whether it was a dry run",
	}
)

// execOptions translates an ExecRequest into the SDK exec options. Options
// equal to the SDK defaults are omitted so a zero request yields no options.
// StdinBytes and StdinPipe are mutually exclusive: StdinBytes wins structurally
// and no stdin-option order or last-option-wins behaviour is relied on.
func execOptions(r ExecRequest) []msbSdk.ExecOption {
	var opts []msbSdk.ExecOption
	if r.User != "" {
		opts = append(opts, msbSdk.WithExecUser(r.User))
	}
	if r.Cwd != "" {
		opts = append(opts, msbSdk.WithExecCwd(r.Cwd))
	}
	if len(r.Env) > 0 {
		opts = append(opts, msbSdk.WithExecEnv(r.Env))
	}
	if r.TTY {
		opts = append(opts, msbSdk.WithExecTTY(r.TTY))
	}
	if r.Timeout != 0 {
		opts = append(opts, msbSdk.WithExecTimeout(r.Timeout))
	}
	if r.StdinBytes != nil {
		opts = append(opts, msbSdk.WithExecStdinBytes(r.StdinBytes))
	} else if r.StdinPipe {
		opts = append(opts, msbSdk.WithExecStdinPipe())
	}
	return opts
}

// attachOptions translates an AttachRequest into the SDK attach options,
// omitting options equal to the SDK defaults.
func attachOptions(r AttachRequest) []msbSdk.AttachOption {
	var opts []msbSdk.AttachOption
	if r.Cwd != "" {
		opts = append(opts, msbSdk.WithAttachCwd(r.Cwd))
	}
	if r.User != "" {
		opts = append(opts, msbSdk.WithAttachUser(r.User))
	}
	if len(r.Env) > 0 {
		opts = append(opts, msbSdk.WithAttachEnv(r.Env))
	}
	if r.DetachKeys != "" {
		opts = append(opts, msbSdk.WithAttachDetachKeys(r.DetachKeys))
	}
	return opts
}

// jobExecOptions translates a JobSpec into the SDK detached-job exec options.
// A job spec is an exec request, so the exec options are reused; the SDK's
// ExecOption implements JobExecOption.
//
// StdinPipe is asymmetric with a plain exec: ExecDetached defaults it to true
// (retained stdin pipes) while Exec defaults it to false. A zero JobSpec
// therefore keeps stdin piped, StdinPipe: true is redundant, and
// StdinPipe: false is not expressible (it would need WithExecStdinNull, which
// would overwrite the retained-pipe default no caller wants changed). See the
// JobSpec doc comment.
func jobExecOptions(s JobSpec) []msbSdk.JobExecOption {
	execOpts := execOptions(s.ExecRequest)
	if len(execOpts) == 0 {
		return nil
	}
	jobOpts := make([]msbSdk.JobExecOption, 0, len(execOpts))
	for _, opt := range execOpts {
		jobOpts = append(jobOpts, opt)
	}
	return jobOpts
}

// jobListOptions translates a JobQuery into the SDK detached-job listing
// options, omitting options equal to the SDK defaults.
func jobListOptions(q JobQuery) []msbSdk.JobListOption {
	var opts []msbSdk.JobListOption
	if q.All {
		opts = append(opts, msbSdk.WithAllJobs())
	}
	if q.Limit != 0 {
		opts = append(opts, msbSdk.WithJobLimit(q.Limit))
	}
	if q.Cursor != "" {
		opts = append(opts, msbSdk.WithJobCursor(q.Cursor))
	}
	return opts
}

// lifecycleOptions translates a LifecycleOptions into the SDK stop, kill and
// destroy options. A zero Timeout means unset, so no timeout option is emitted
// for any of the three; Force is meaningful only for destroy.
func lifecycleOptions(o LifecycleOptions) ([]msbSdk.StopOption, []msbSdk.KillOption, []msbSdk.DestroyOption) {
	var stop []msbSdk.StopOption
	var kill []msbSdk.KillOption
	var destroy []msbSdk.DestroyOption
	if o.Timeout != 0 {
		stop = append(stop, msbSdk.WithStopTimeout(o.Timeout))
		kill = append(kill, msbSdk.WithKillTimeout(o.Timeout))
		destroy = append(destroy, msbSdk.WithDestroyTimeout(o.Timeout))
	}
	if o.Force {
		destroy = append(destroy, msbSdk.WithDestroyForce())
	}
	return stop, kill, destroy
}

// logOptions translates a LogQuery into the SDK log filter.
func logOptions(q LogQuery) msbSdk.LogOptions {
	return msbSdk.LogOptions{
		Tail:    q.Tail,
		Since:   q.Since,
		Until:   q.Until,
		Sources: logSources(q.Sources),
	}
}

// logSources maps launcher log sources to the SDK's. A nil input stays nil so
// the SDK applies its default source set.
func logSources(sources []LogSource) []msbSdk.LogSource {
	if sources == nil {
		return nil
	}
	out := make([]msbSdk.LogSource, 0, len(sources))
	for _, source := range sources {
		out = append(out, msbSdk.LogSource(source))
	}
	return out
}

// compactionOptions translates a CompactionRequest into the SDK disk
// compaction selection.
func compactionOptions(r CompactionRequest) msbSdk.DiskCompactionOptions {
	return msbSdk.DiskCompactionOptions{
		Layers:       r.Layers,
		DryRun:       r.DryRun,
		Disk:         r.Disk,
		RootDiskOnly: r.RootDiskOnly,
	}
}

// storagePruneOptions translates a PruneRequest into the SDK prune selection.
func storagePruneOptions(req PruneRequest) msbSdk.StoragePruneOptions {
	return msbSdk.StoragePruneOptions{
		DryRun:           req.DryRun,
		OlderThanSeconds: req.OlderThanSeconds,
	}
}

// pruneReportFrom translates the SDK prune report, keeping the reclaimed totals
// and the per-backing outcomes the launcher surfaces. A nil report stays nil.
func pruneReportFrom(report *msbSdk.StoragePruneReport) *PruneReport {
	if report == nil {
		return nil
	}
	return &PruneReport{
		FilesRemoved:           report.FilesRemoved,
		LogicalBytesRemoved:    report.LogicalBytesRemoved,
		PhysicalBytesReclaimed: report.PhysicalBytesReclaimed,
		Entries:                report.Entries,
		Truncated:              report.Truncated,
	}
}

// jobLogOptions translates a JobLogQuery into the SDK detached-job log filter.
func jobLogOptions(q JobLogQuery) msbSdk.JobLogOptions {
	return msbSdk.JobLogOptions{
		Tail:       q.Tail,
		Since:      q.Since,
		Until:      q.Until,
		Sources:    jobOutputSources(q.Sources),
		FromCursor: q.FromCursor,
		Follow:     q.Follow,
	}
}

// jobOutputSources translates the launcher's string log-source filter onto the
// SDK's typed enum, preserving nil as nil.
func jobOutputSources(sources []string) []msbSdk.JobOutputSource {
	if sources == nil {
		return nil
	}
	out := make([]msbSdk.JobOutputSource, len(sources))
	for i, source := range sources {
		out[i] = msbSdk.JobOutputSource(source)
	}
	return out
}

// jobInfoFrom translates the SDK job metadata field for field. A nil info
// stays nil.
func jobInfoFrom(info *msbSdk.JobInfo) *JobInfo {
	if info == nil {
		return nil
	}
	return &JobInfo{
		ID:            info.ID,
		RuntimeBootID: info.RuntimeBootID,
		Command:       info.Command,
		State:         string(info.State),
		TTY:           info.TTY,
		StdinClosed:   info.StdinClosed,
		PID:           info.PID,
		CreatedAt:     info.CreatedAt,
		StartedAt:     info.StartedAt,
		FinishedAt:    info.FinishedAt,
		ExitCode:      info.ExitCode,
		TimedOut:      info.TimedOut,
		Failure:       info.Failure,
		Error:         info.Error,
	}
}

// jobInfosFrom translates a slice of SDK job metadata, preserving nil as nil.
func jobInfosFrom(infos []msbSdk.JobInfo) []JobInfo {
	if infos == nil {
		return nil
	}
	out := make([]JobInfo, len(infos))
	for i, info := range infos {
		out[i] = *jobInfoFrom(&info)
	}
	return out
}

// jobLogEntriesFrom translates a slice of SDK job log entries, preserving nil
// as nil.
func jobLogEntriesFrom(entries []msbSdk.JobLogEntry) []JobLogEntry {
	if entries == nil {
		return nil
	}
	out := make([]JobLogEntry, len(entries))
	for i, entry := range entries {
		out[i] = JobLogEntry{
			Timestamp: entry.Timestamp,
			Source:    string(entry.Source),
			Data:      entry.Data,
			Cursor:    entry.Cursor,
		}
	}
	return out
}

// logEntriesFrom translates a slice of SDK sandbox log entries, preserving nil
// as nil.
func logEntriesFrom(entries []msbSdk.LogEntry) []LogEntry {
	if entries == nil {
		return nil
	}
	out := make([]LogEntry, len(entries))
	for i, entry := range entries {
		out[i] = LogEntry{
			Source:    LogSource(entry.Source),
			SessionID: entry.SessionID,
			Timestamp: entry.Timestamp,
			Data:      entry.Data,
			Cursor:    entry.Cursor,
		}
	}
	return out
}

// fsEntriesFrom translates a slice of SDK filesystem entries, preserving nil as
// nil. The SDK kind becomes the launcher's string kind.
func fsEntriesFrom(entries []msbSdk.FsEntry) []FsEntry {
	if entries == nil {
		return nil
	}
	out := make([]FsEntry, len(entries))
	for i, entry := range entries {
		out[i] = FsEntry{
			Path: entry.Path,
			Kind: string(entry.Kind),
			Size: entry.Size,
			Mode: entry.Mode,
		}
	}
	return out
}

// sandboxStatusFrom translates the SDK sandbox status onto the launcher enum.
// The launcher mirrors every SDK value, so a raw conversion preserves an
// unknown status rather than collapsing it to a known one.
func sandboxStatusFrom(status msbSdk.SandboxStatus) SandboxStatus {
	return SandboxStatus(status)
}

// backendKindFrom translates the SDK context kind onto the launcher enum. The
// SDK names the cloud destination "remote" while the launcher keeps its "cloud"
// spelling, so the translation is explicit rather than a raw conversion.
func backendKindFrom(kind msbSdk.ContextKind) BackendKind {
	switch kind {
	case msbSdk.ContextLocal:
		return BackendLocal
	case msbSdk.ContextRemote:
		return BackendCloud
	default:
		return BackendKind(kind)
	}
}

// volumeKindFrom translates the SDK volume kind onto the launcher enum.
func volumeKindFrom(kind msbSdk.VolumeKind) VolumeKind {
	return VolumeKind(kind)
}

// volumeKindTo translates the launcher volume kind onto the SDK enum.
func volumeKindTo(kind VolumeKind) msbSdk.VolumeKind {
	return msbSdk.VolumeKind(kind)
}

// sandboxConfigFrom projects the SDK's persisted-config inspection onto the
// launcher model. A nil inspection stays nil. The mounts and published ports
// are absent from the projection; a consumer that needs them reads
// ConfigMounts/ConfigPorts (specs/vm/live-mount-readback.md). The observation
// itself is captured by the adapter; this projection always succeeds, reporting
// a zero value for a field the provider left unavailable.
func sandboxConfigFrom(inspection *msbSdk.SandboxConfigInspection) *SandboxConfig {
	if inspection == nil {
		return nil
	}
	spec := inspection.Spec
	image, rootDisk := decodeInspectionRootfs(spec.Image)
	return &SandboxConfig{
		Image:        image,
		Labels:       spec.Labels,
		CPUs:         derefUint8(spec.Resources.CPUs),
		MaxCPUs:      derefUint8(spec.Resources.MaxCPUs),
		MemoryMiB:    spec.Resources.MemoryMiB,
		MaxMemoryMiB: derefUint32(spec.Resources.MaxMemoryMiB),
		NestedVirt:   spec.Resources.NestedVirt,
		RootDisk:     rootDisk,
	}
}

// imageFromInspection recovers just the image reference the identity exposes.
func imageFromInspection(spec msbSdk.SandboxInspectionSpec) string {
	image, _ := decodeInspectionRootfs(spec.Image)
	return image
}

// persistedRootDisk mirrors the SDK's root-disk descriptor as the persisted
// spec serializes it (an internally tagged enum keyed by kind).
type persistedRootDisk struct {
	Kind    string `json:"kind"`
	SizeMiB uint32 `json:"size_mib"`
}

// decodeInspectionRootfs recovers the image reference and the root-disk size
// from the inspection's raw RootfsSource JSON. The SDK reports the source in the
// persisted externally-tagged form (for example
// {"Oci":{"reference":"alpine:3.19","root_disk":{"kind":"managed","size_mib":8192}}}),
// which the launcher's read-back model flattens to an image string plus an
// optional root-disk size. An absent, unrecognized or malformed source yields
// zero values rather than an error, because the launcher only compares them; a
// failed decode leaves the destination at its zero value and no tagged key
// matches, so every decode error falls through to the same empty result and
// needs no guard.
func decodeInspectionRootfs(raw json.RawMessage) (string, *RootDiskConfig) {
	var plain string
	if err := json.Unmarshal(raw, &plain); err == nil {
		return plain, nil
	}
	var tagged map[string]json.RawMessage
	_ = json.Unmarshal(raw, &tagged)
	if value, ok := tagged["Oci"]; ok {
		var source struct {
			Reference string             `json:"reference"`
			RootDisk  *persistedRootDisk `json:"root_disk"`
		}
		_ = json.Unmarshal(value, &source)
		var rootDisk *RootDiskConfig
		if source.RootDisk != nil {
			rootDisk = &RootDiskConfig{SizeMiB: source.RootDisk.SizeMiB}
		}
		return source.Reference, rootDisk
	}
	if value, ok := tagged["Bind"]; ok {
		var source struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(value, &source)
		return source.Path, nil
	}
	if value, ok := tagged["DiskImage"]; ok {
		var source struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(value, &source)
		return source.Path, nil
	}
	return "", nil
}

// derefUint8 and derefUint32 report zero for a value the provider left
// unavailable, matching the launcher's read-back zero-value convention.
func derefUint8(value *uint8) uint8 {
	if value == nil {
		return 0
	}
	return *value
}

func derefUint32(value *uint32) uint32 {
	if value == nil {
		return 0
	}
	return *value
}

// modifyOptions translates a launcher modification request into the SDK
// options. A zero field is omitted, so it leaves the current value unchanged.
func modifyOptions(opts ModifyOptions) msbSdk.ModifyOptions {
	//nolint:exhaustruct_v5 // the launcher models only the fields it sets; the rest stay zero (unchanged)
	return msbSdk.ModifyOptions{
		CPUs:            opts.CPUs,
		MemoryMiB:       opts.MemoryMiB,
		RootDiskSizeMiB: opts.RootDiskSizeMiB,
		Policy:          msbSdk.ModificationPolicy(opts.Policy),
	}
}

// modificationPlanFrom projects the SDK modification plan onto the launcher
// model, keeping only the blocking conflicts. A nil plan stays nil.
func modificationPlanFrom(plan *msbSdk.SandboxModificationPlan) *SandboxModificationPlan {
	if plan == nil {
		return nil
	}
	return &SandboxModificationPlan{
		Conflicts: plan.Conflicts,
	}
}

// sandboxModificationResultFrom projects the SDK modification result, keeping
// the plan and translating the accepted resize operations. A nil result stays
// nil.
func sandboxModificationResultFrom(result *msbSdk.SandboxModificationResult) *SandboxModificationResult {
	if result == nil {
		return nil
	}
	return &SandboxModificationResult{
		Plan:       modificationPlanFrom(&result.Plan),
		Operations: resizeOperationsFrom(result.ResizeOperations),
	}
}

// resizeOperationsFrom translates SDK resize operations. A nil slice stays nil.
func resizeOperationsFrom(operations []msbSdk.ResizeOperation) []ResizeOperation {
	if operations == nil {
		return nil
	}
	out := make([]ResizeOperation, len(operations))
	for i, operation := range operations {
		out[i] = resizeOperationFrom(operation)
	}
	return out
}

// resizeOperationsTo translates launcher resize operations back to the SDK
// form the bounded wait re-reads. A nil slice stays nil.
func resizeOperationsTo(operations []ResizeOperation) []msbSdk.ResizeOperation {
	if operations == nil {
		return nil
	}
	out := make([]msbSdk.ResizeOperation, len(operations))
	for i, operation := range operations {
		out[i] = msbSdk.ResizeOperation{
			ID:              operation.ID,
			RuntimeBootID:   operation.RuntimeBootID,
			Generation:      operation.Generation,
			RequestedTarget: resizeTargetTo(operation.RequestedTarget),
			AcceptedTarget:  resizeTargetTo(operation.AcceptedTarget),
			Status:          resizeStatusTo(operation.Status),
			Outcome:         msbSdk.ResizeOutcome(operation.Outcome),
			Observation:     msbSdk.ResizeObservation(operation.Observation),
		}
	}
	return out
}

func resizeOperationFrom(operation msbSdk.ResizeOperation) ResizeOperation {
	return ResizeOperation{
		ID:              operation.ID,
		RuntimeBootID:   operation.RuntimeBootID,
		Generation:      operation.Generation,
		RequestedTarget: resizeTargetFrom(operation.RequestedTarget),
		AcceptedTarget:  resizeTargetFrom(operation.AcceptedTarget),
		Status:          resizeStatusFrom(operation.Status),
		Outcome:         string(operation.Outcome),
		Observation:     string(operation.Observation),
	}
}

func resizeTargetFrom(target msbSdk.ResizeTarget) ResizeTarget {
	return ResizeTarget{
		Resource: ResizeResource(target.Resource),
		Online:   target.Online,
		TotalMiB: target.TotalMiB,
	}
}

func resizeTargetTo(target ResizeTarget) msbSdk.ResizeTarget {
	return msbSdk.ResizeTarget{
		Resource: string(target.Resource),
		Online:   target.Online,
		TotalMiB: target.TotalMiB,
	}
}

func resizeStatusFrom(status msbSdk.ResourceResizeStatus) ResizeStatus {
	return ResizeStatus{
		Resource:  resizeResourceFrom(status.Resource),
		Requested: status.Requested,
		Actual:    status.Actual,
		Enforced:  status.Enforced,
		State:     resizeConvergenceFrom(status.State),
	}
}

func resizeStatusTo(status ResizeStatus) msbSdk.ResourceResizeStatus {
	return msbSdk.ResourceResizeStatus{
		Resource:  msbSdk.ResourceKind(status.Resource),
		Requested: status.Requested,
		Actual:    status.Actual,
		Enforced:  status.Enforced,
		State:     msbSdk.ResourceConvergenceState(status.State),
	}
}

// resizeStatusesFrom translates a bounded wait's per-resource convergence
// results. A nil slice stays nil.
func resizeStatusesFrom(statuses []msbSdk.ResourceResizeStatus) []ResizeStatus {
	if statuses == nil {
		return nil
	}
	out := make([]ResizeStatus, len(statuses))
	for i, status := range statuses {
		out[i] = resizeStatusFrom(status)
	}
	return out
}

func resizeResourceFrom(resource msbSdk.ResourceKind) ResizeResource {
	return ResizeResource(resource)
}

func resizeConvergenceFrom(state msbSdk.ResourceConvergenceState) ResizeConvergence {
	return ResizeConvergence(state)
}

// diskCompactionResultFrom projects the SDK compaction result. A nil result
// stays nil.
func diskCompactionResultFrom(result *msbSdk.DiskCompactionResult) *DiskCompactionResult {
	if result == nil {
		return nil
	}
	return &DiskCompactionResult{
		InputLayers:       result.InputLayers,
		SelectedLayers:    result.SelectedLayers,
		OutputLayers:      result.OutputLayers,
		MaterializedBytes: result.MaterializedBytes,
		TotalUs:           result.TotalUs,
		PauseUs:           result.PauseUs,
		Disks:             result.Disks,
	}
}

// sandboxOptions translates a SandboxSpec into the SDK option list in the order
// the launcher has always emitted it: image, labels, mounts, secrets, env,
// workdir, CPUs and memory bounds, detached, idle timeout, an optional maximum
// lifetime, then an optional managed root disk, port bindings, the network
// policy, and an optional outbound proxy. Options equal to the SDK defaults are
// omitted, so a spec that
// sets nothing but a network policy (the throwaway task sandboxes) does not
// accidentally detach, bound, or size the sandbox. A network profile or proxy
// protocol the runtime rejects fails the whole translation.
func sandboxOptions(spec SandboxSpec) ([]msbSdk.SandboxOption, error) {
	if spec.Network.InterceptTLS == InterceptOff && len(spec.Secrets) > 0 {
		return nil, errors.New(
			"network.intercept-tls: off cannot be combined with secrets: microsandbox " +
				"re-enables interception to substitute secret placeholders; remove the " +
				"secret(s) or use auto/on",
		)
	}
	network, err := networkConfig(spec.Network)
	if err != nil {
		return nil, err
	}
	opts := []msbSdk.SandboxOption{msbSdk.WithImage(spec.Image)}
	if len(spec.Labels) > 0 {
		opts = append(opts, msbSdk.WithLabels(spec.Labels))
	}
	if len(spec.Mounts) > 0 {
		opts = append(opts, msbSdk.WithMounts(mountConfigs(spec.Mounts)))
	}
	if len(spec.Secrets) > 0 {
		opts = append(opts, msbSdk.WithSecrets(secretEntries(spec.Secrets)...))
	}
	if len(spec.Env) > 0 {
		opts = append(opts, msbSdk.WithEnv(spec.Env))
	}
	if spec.Workdir != "" {
		opts = append(opts, msbSdk.WithWorkdir(spec.Workdir))
	}
	opts = append(opts, resourceOptions(spec)...)
	if spec.Detached {
		opts = append(opts, msbSdk.WithDetached())
	}
	if spec.NestedVirt {
		opts = append(opts, msbSdk.WithNestedVirt(true))
	}
	if spec.IdleTimeout != 0 {
		opts = append(opts, msbSdk.WithIdleTimeout(spec.IdleTimeout))
	}
	if spec.MaxDuration != 0 {
		opts = append(opts, msbSdk.WithMaxDuration(spec.MaxDuration))
	}
	if spec.RootDiskMiB > 0 {
		opts = append(opts, msbSdk.WithRootDisk(msbSdk.RootDisk.Managed(spec.RootDiskMiB)))
	}
	if len(spec.Ports) > 0 {
		opts = append(opts, msbSdk.WithPortBindings(portBindings(spec.Ports)...))
	}
	// The launcher always configures a network policy for a project VM (its
	// default is deny-by-default egress), so the network option is emitted even
	// for an empty spec.
	opts = append(opts, msbSdk.WithNetwork(network))
	// A zero ProxySpec means no proxy, so only a configured one is emitted.
	if proxy := spec.Network.Proxy; !proxy.Empty() {
		option, err := sandboxProxyOption(proxy)
		if err != nil {
			return nil, err
		}
		opts = append(opts, option)
	}
	return opts, nil
}

// resourceOptions translates the CPU and memory bounds, each omitted when zero
// so a spec that sets none does not size the sandbox.
func resourceOptions(spec SandboxSpec) []msbSdk.SandboxOption {
	var opts []msbSdk.SandboxOption
	if spec.CPUs != 0 {
		opts = append(opts, msbSdk.WithCPUs(spec.CPUs))
	}
	if spec.MaxCPUs != 0 {
		opts = append(opts, msbSdk.WithMaxCPUs(spec.MaxCPUs))
	}
	if spec.MemoryMiB != 0 {
		opts = append(opts, msbSdk.WithMemory(spec.MemoryMiB))
	}
	if spec.MaxMemoryMiB != 0 {
		opts = append(opts, msbSdk.WithMaxMemory(spec.MaxMemoryMiB))
	}
	return opts
}

// sandboxProxyOption builds the SDK proxy option for a launcher proxy spec,
// selecting the protocol-specific constructor and attaching credentials when
// both a username and a password environment variable are set. An unknown
// protocol, or a lone username/password-env, fails the whole translation rather
// than dropping the proxy or its credentials.
func sandboxProxyOption(proxy ProxySpec) (msbSdk.SandboxOption, error) {
	var outboundProxy *msbSdk.OutboundProxy
	switch proxy.Protocol {
	case ProxyHTTPConnect:
		outboundProxy = msbSdk.HTTPConnectProxy(proxy.Address)
	case ProxySOCKS5:
		outboundProxy = msbSdk.SOCKS5Proxy(proxy.Address)
	case ProxySOCKS4:
		outboundProxy = msbSdk.SOCKS4Proxy(proxy.Address)
	default:
		return nil, fmt.Errorf("unknown proxy protocol %q (want %s)", proxy.Protocol, ProxyProtocolsHint)
	}
	// The SDK's Credentials needs both halves; a lone credential is rejected as
	// the launcher's Proxy.validate does, rather than reaching the VM anonymous.
	if (proxy.Username == "") != (proxy.PasswordEnv == "") {
		return nil, errors.New("username and password-env must be set together")
	}
	if proxy.Username != "" {
		outboundProxy = outboundProxy.Credentials(
			proxy.Username, msbSdk.SecretSourceEnv(proxy.PasswordEnv),
		)
	}
	return msbSdk.WithProxy(outboundProxy), nil
}

// mountConfigs translates a guest-path-keyed map of mount descriptors,
// preserving nil as nil.
func mountConfigs(mounts map[string]MountConfig) map[string]msbSdk.MountConfig {
	if mounts == nil {
		return nil
	}
	out := make(map[string]msbSdk.MountConfig, len(mounts))
	for target, mount := range mounts {
		out[target] = mountConfig(mount)
	}
	return out
}

// mountConfig rebuilds the SDK mount descriptor for a launcher descriptor via
// the SDK factory matching its kind, copying exactly the fields the descriptor
// carries.
func mountConfig(m MountConfig) msbSdk.MountConfig {
	options := msbSdk.MountOptions{
		Readonly:           m.Readonly,
		Noexec:             m.Noexec,
		Nosuid:             m.Nosuid,
		Nodev:              m.Nodev,
		StatVirtualization: msbSdk.StatVirtualization(m.StatVirtualization),
		HostPermissions:    msbSdk.HostPermissions(m.HostPermissions),
		Owner:              sdkMountOwner(m.Owner),
	}
	switch m.Kind {
	case MountKindBind:
		options.QuotaMiB = m.QuotaMiB
		return msbSdk.Mount.Bind(m.Bind, options)
	case MountKindNamed:
		return msbSdk.Mount.Named(m.Named, options)
	case MountKindTmpfs:
		return msbSdk.Mount.Tmpfs(msbSdk.TmpfsOptions{
			SizeMiB:  m.SizeMiB,
			Readonly: m.Readonly,
			Noexec:   m.Noexec,
			Nosuid:   m.Nosuid,
			Nodev:    m.Nodev,
		})
	case MountKindDisk:
		return msbSdk.Mount.Disk(m.Disk, msbSdk.DiskOptions{
			Format:   m.Format,
			Fstype:   m.Fstype,
			Readonly: m.Readonly,
			Noexec:   m.Noexec,
			Nosuid:   m.Nosuid,
			Nodev:    m.Nodev,
		})
	case MountKindOwned:
		return msbSdk.Mount.Owned(msbSdk.OwnedVolumeOptions{
			Kind:               volumeKindTo(VolumeKind(m.Owned)),
			SizeMiB:            m.SizeMiB,
			QuotaMiB:           m.QuotaMiB,
			Readonly:           m.Readonly,
			Noexec:             m.Noexec,
			Nosuid:             m.Nosuid,
			Nodev:              m.Nodev,
			StatVirtualization: msbSdk.StatVirtualization(m.StatVirtualization),
			HostPermissions:    msbSdk.HostPermissions(m.HostPermissions),
			Owner:              sdkMountOwner(m.Owner),
		})
	default:
		return msbSdk.MountConfig{}
	}
}

// sdkMountOwner translates a launcher mount owner, preserving nil.
func sdkMountOwner(owner *MountOwner) *msbSdk.MountOwner {
	if owner == nil {
		return nil
	}
	return &msbSdk.MountOwner{UID: owner.UID, GID: owner.GID}
}

// portBindings translates launcher port bindings, preserving nil as nil.
func portBindings(bindings []PortBinding) []msbSdk.PortBinding {
	if bindings == nil {
		return nil
	}
	out := make([]msbSdk.PortBinding, len(bindings))
	for i, binding := range bindings {
		out[i] = msbSdk.PortBinding{
			Bind:      binding.Bind,
			HostPort:  binding.HostPort,
			GuestPort: binding.GuestPort,
			Protocol:  msbSdk.PortProtocol(binding.Protocol),
		}
	}
	return out
}

// secretEntries translates launcher secret entries, preserving nil as nil.
func secretEntries(entries []SecretEntry) []msbSdk.SecretEntry {
	if entries == nil {
		return nil
	}
	out := make([]msbSdk.SecretEntry, len(entries))
	for i, entry := range entries {
		out[i] = secretEntry(entry)
	}
	return out
}

// secretEntry rebuilds the SDK secret entry through the SDK's Secret.Env
// factory, which folds Passthrough into AllowPlaceholderFor + Passthrough.
func secretEntry(e SecretEntry) msbSdk.SecretEntry {
	return msbSdk.Secret.Env(e.EnvVar, e.Value, msbSdk.SecretEnvOptions{
		Allow:               e.Allow,
		AllowPlaceholderFor: e.Passthrough,
		Placeholder:         e.Placeholder,
		RequireTLSIdentity:  e.RequireTLSIdentity,
		Substitution: msbSdk.SecretSubstitution{
			Headers:      e.Substitution.Headers,
			HeaderFields: e.Substitution.HeaderFields,
			Query:        e.Substitution.Query,
			Body:         e.Substitution.Body,
		},
		ViolationAction: msbSdk.ViolationAction(e.ViolationAction),
	})
}

// networkConfig composes the SDK network policy from a launcher NetworkSpec.
// It reproduces the launcher's rule order: the gateway-DNS rule first only when
// a composable profile is present, then the egress-deny carve-outs, then the
// profile allow rules, then the explicit egress-allow rules (first match wins).
// It also projects the TLS-interception policy: disable-strict passes through,
// and the TLS config is emitted when interception is on, or under auto when a
// bypass host or an upstream CA bundle is configured (either is what makes
// interception active), and left nil otherwise.
func networkConfig(spec NetworkSpec) (*msbSdk.NetworkConfig, error) {
	profiles := make([]msbSdk.NetworkProfile, 0, len(spec.Profiles))
	for _, profile := range spec.Profiles {
		profiles = append(profiles, msbSdk.NetworkProfile(profile))
	}
	cfg, err := msbSdk.NetworkPolicy.FromProfilesChecked(profiles...)
	if err != nil {
		return nil, err
	}
	// FromProfilesChecked returns the gateway-DNS rule first, then the profile
	// allow rules. Drop that DNS rule and re-emit it at the front so the deny
	// carve-outs can sit between them; no profile selects no rules at all.
	profileRules := cfg.Rules
	if len(profiles) > 0 {
		profileRules = cfg.Rules[1:]
	}
	if len(spec.DNSServers) > 0 {
		cfg.DNS = &msbSdk.DNSConfig{Nameservers: spec.DNSServers}
	}
	denyRules := make([]msbSdk.PolicyRule, 0, len(spec.EgressDeny))
	for _, destination := range spec.EgressDeny {
		denyRules = append(denyRules, networkEgressRule(msbSdk.PolicyActionDeny, destination))
	}
	allowRules := make([]msbSdk.PolicyRule, 0, len(spec.EgressAllow))
	for _, destination := range spec.EgressAllow {
		allowRules = append(allowRules, networkEgressRule(msbSdk.PolicyActionAllow, destination))
	}
	var gatewayDNSRules []msbSdk.PolicyRule
	if len(profiles) > 0 {
		gatewayDNSRules = []msbSdk.PolicyRule{msbSdk.Rule.AllowDNS()}
	}
	cfg.Rules = slices.Concat(gatewayDNSRules, denyRules, profileRules, allowRules)
	cfg.DisableStrict = spec.DisableStrict
	pools := guestPoolsForHost()
	cfg.IPv4Pool = pools.IPv4.String()
	cfg.IPv6Pool = pools.IPv6.String()
	switch spec.InterceptTLS {
	case InterceptOn:
		cfg.TLS = tlsConfig(spec.TLSBypass, spec.UpstreamCACerts)
	case InterceptAuto, "":
		if len(spec.TLSBypass) > 0 || len(spec.UpstreamCACerts) > 0 {
			cfg.TLS = tlsConfig(spec.TLSBypass, spec.UpstreamCACerts)
		}
	case InterceptOff:
		// off leaves TLS nil: no interception config means microsandbox does
		// not intercept, and no secret may be configured alongside it.
	}
	return cfg, nil
}

// tlsConfig builds the SDK TLS-interception config. It models the bypass hosts
// and the upstream CA bundle paths (the learn-mode channel's CA, which the
// runtime trusts when verifying re-originated upstream connections); the
// remaining SDK TLS fields keep their defaults.
//
//nolint:exhaustruct_v5 // the launcher sets only bypass and upstream CAs; the rest keep SDK defaults
func tlsConfig(bypass, upstreamCACerts []string) *msbSdk.TLSConfig {
	return &msbSdk.TLSConfig{Bypass: bypass, UpstreamCACerts: upstreamCACerts}
}

// networkEgressRule builds one explicit egress policy rule.
func networkEgressRule(action msbSdk.PolicyAction, destination string) msbSdk.PolicyRule {
	var rule msbSdk.PolicyRule
	rule.Action = action
	rule.Direction = msbSdk.PolicyDirectionEgress
	rule.Destination = destination
	return rule
}

// volumeOptions translates a VolumeSpec into the SDK creation options.
func volumeOptions(spec VolumeSpec) []msbSdk.VolumeOption {
	return []msbSdk.VolumeOption{msbSdk.WithVolumeKind(volumeKindTo(spec.Kind))}
}
