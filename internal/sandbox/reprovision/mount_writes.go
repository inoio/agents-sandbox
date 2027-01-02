package reprovision

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
)

// ErrMountConflict marks a provisioning failure the launch must stop on rather
// than the usual "provision failed (continuing)" warning: a provisioning write
// resolves into a bind mount, so continuing would write into the host
// directory behind the mount.
var ErrMountConflict = errors.New("provisioning would write into a bind mount")

// ErrHelperOutdated marks a guest helper that predates provisioning path
// resolution, so the running VM cannot judge provisioning against its mounts:
// the launch stops with recreation guidance instead of the usual
// "provision failed (continuing)" warning, and provisioning wrote nothing.
var ErrHelperOutdated = errors.New(
	"guest helper lacks provisioning path resolution; recreate the VM to adopt the current runner image",
)

// ErrPathResolution marks a provisioning-path resolution that came back
// without an answer — a refused exec, a non-zero exit, a garbled reply — so
// no provisioning write can be checked against the mounts: the launch stops
// instead of the usual "provision failed (continuing)" warning and booting
// with unprovisioned config on hooks that already sit in the home.
// Provisioning wrote nothing: the resolution runs before the first write or
// removal.
var ErrPathResolution = errors.New(
	"provisioning paths could not be checked against the mounts",
)

// mountWrite is one provisioning write: its VM path and its description in the
// mount-conflict error.
type mountWrite struct {
	vmPath string
	line   string
}

// conflictLine names the write and, when the in-VM resolution reached it
// through a symlink, that symlink.
func (w mountWrite) conflictLine(resolution pathResolution) string {
	if resolution.symlink == "" {
		return w.line
	}
	return w.line + " via symlink " + resolution.symlink
}

// noResolution is the resolution a lexical mount check can pass: it names no
// symlink, so a section header it feeds carries no symlink clause.
var noResolution = pathResolution{resolved: "", symlink: ""}

// ValidateMountWrites rejects provisioning that would write at or beneath a
// configured bind mount: a home file, a drop-in file beside the main config, a
// mirror file, or an agent state default. Main-config reconciliation and stale
// cleanup skip mounted paths and are not conflicts. Symlink-redirected writes
// are caught later in the VM by validateResolvedMountWrites.
func ValidateMountWrites(cf *ConfigFiles, configured mounts.Mounts) error {
	if cf == nil {
		return nil
	}
	writes := provisioningWrites(cf, cf.HomeFiles)
	var sections []string
	for _, rawTarget := range mounts.MountTargets(configured) {
		target := filepath.Clean(rawTarget)
		var conflicts []string
		for _, write := range writes {
			if isMountedPath(write.vmPath, []string{target}) {
				conflicts = append(conflicts, "  "+write.line)
			}
		}
		if len(conflicts) == 0 {
			continue
		}
		slices.Sort(conflicts)
		sections = append(sections, mountConflictSection(configured[rawTarget], target, conflicts, noResolution))
	}
	if len(sections) == 0 {
		return nil
	}
	message := strings.Join(sections, "\n") +
		"\nMount a subdirectory instead, or remove these entries or files."
	return errors.New(message)
}

// provisioningWrites lists the writes the mount-conflict checks judge: a home
// entry taken from homeFiles, a drop-in file beside the main config, a mirror
// file, and an agent state default, each with its conflict description; the
// main config itself is reconciliation's, not a conflict. The lexical pre-check
// passes the loading's home set, the in-VM validation this run's planned
// writes. The state default's temporary file and the written-home-files record
// are only in provisioningResolvedWrites: the temporary file shares the state
// file's directory, so the state line already matches any lexical mount
// target, and the record (/tmp/agents-sandbox-home-files.json) cannot sit
// under a valid configured target — targets under /tmp are refused and the
// pre-check does not index /workspace — so their own lexical entries can
// never fire.
func provisioningWrites(cf *ConfigFiles, homeFiles map[string][]byte) []mountWrite {
	var writes []mountWrite
	for _, vmPath := range slices.Sorted(maps.Keys(homeFiles)) {
		declaration := cf.HomeDeclarations[vmPath]
		key := declaration.Key
		if key == "" {
			key = strings.TrimPrefix(vmPath, VMHomeDir+"/")
		}
		line := fmt.Sprintf("home entry %q", key)
		if declaration.ConfigFile != "" {
			line += fmt.Sprintf(" (declared in %s)", declaration.ConfigFile)
		}
		writes = append(writes, mountWrite{vmPath: vmPath, line: line})
	}
	for _, vmPath := range slices.Sorted(maps.Keys(cf.filesBesideMainConfig(cf.Provisioned))) {
		writes = append(writes, mountWrite{
			vmPath: vmPath,
			line:   "drop-in file " + hostPathForDst(vmPath, cf.HostHome, VMHomeDir),
		})
	}
	for _, vmPath := range slices.Sorted(maps.Keys(cf.Mirror)) {
		hostPath := cf.MirrorHostPaths[vmPath]
		if hostPath == "" {
			hostPath = vmPath
		}
		writes = append(writes, mountWrite{vmPath: vmPath, line: "mirror file " + hostPath})
	}
	for _, stateDefault := range cf.StateDefaults {
		writes = append(writes, mountWrite{
			vmPath: stateDefault.VMPath,
			line:   "state default " + stateDefault.VMPath,
		})
	}
	return writes
}

// provisioningResolvedWrites is provisioningWrites with the two writes only
// the in-VM resolution can judge: a state default's temporary file, which can
// be a symlink into a mount while its final directory is not, and the
// written-home-files record, which an in-VM symlink can redirect into
// /workspace and which only the pass that has no record of this start stores.
// The home entries are the pass's planned writes, so a pass whose record
// already holds them — an attach — judges none of them.
func provisioningResolvedWrites(cf *ConfigFiles, planned plannedHomeFiles) []mountWrite {
	writes := provisioningWrites(cf, planned.toWrite)
	for _, stateDefault := range cf.StateDefaults {
		// The temporary file a state default writes beside and renames over the
		// state file belongs to the same write.
		writes = append(writes, mountWrite{
			vmPath: stateDefault.VMPath + stateTempSuffix,
			line:   "state default " + stateDefault.VMPath + " (temporary file)",
		})
	}
	if planned.record != nil {
		writes = append(writes, mountWrite{
			vmPath: writtenHomeFilesPath,
			line:   "written home files record " + writtenHomeFilesPath,
		})
	}
	return writes
}

// pathResolution is one provisioning path's in-VM resolution: the location it
// resolves to (the realpath of an existing path — a symlink counts as
// existing — or the deepest existing ancestor plus the missing remainder) and
// the symlink that redirects the path, "" when there is none.
type pathResolution struct {
	resolved string
	symlink  string
}

// resolveVerb is the guest-helper verb the resolution asks for; it reads its
// paths NUL-delimited on stdin and answers one location and one redirecting
// symlink per path, NUL-delimited, in input order.
const resolveVerb = "resolve"

// provisioningResolvedPaths returns the VM paths a provisioning run resolves
// before its first write or removal: every path it touches (a write, a cleanup
// path, the main config with its base, the state defaults' temporary files and
// their recorded bases, and the written-home-files record every pass reads)
// plus all mount targets including /workspace. Its home writes are the loading's whole set rather
// than the pass's plan: planHomeFiles narrows what validation judges, while
// the request still carries every declared path, so a judged path never falls
// back to its lexical reading. They are sorted and deduplicated, which is also
// the resolution's input order; the written-home-files record makes the set
// nonempty for every pass, even one with nothing else to do.
func provisioningResolvedPaths(cf *ConfigFiles) []string {
	var touched []string
	for _, boundary := range []string{cf.MergedPath, cf.MergedBasePath} {
		if boundary != "" {
			touched = append(touched, boundary)
		}
	}
	for _, write := range provisioningWrites(cf, cf.HomeFiles) {
		touched = append(touched, write.vmPath)
	}
	for _, stateDefault := range cf.StateDefaults {
		touched = append(touched, stateDefault.VMPath+stateTempSuffix)
		// The owned table's base is resolved like the main config's base:
		// applyStateDefaults skips a write that resolves into a mount.
		if stateDefault.BasePath != "" {
			touched = append(touched, stateDefault.BasePath)
		}
	}
	for _, link := range cf.GuestHomeLinks {
		touched = append(touched, link.Path)
	}
	touched = append(touched, writtenHomeFilesPath)
	touched = append(touched, cf.Remove...)
	touched = append(touched, cf.Retired...)
	paths := append(provisionedMountTargets(cf.BindMounts), touched...)
	// An entry check — a write, a rename-over, or a remove — acts through the
	// parent alone, so each touched path's parent rides along and the answer
	// judges the entry's location the way the helper sees it.
	for _, touchedPath := range touched {
		paths = append(paths, filepath.Dir(touchedPath))
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

// provisionedMountTargets returns the bind mounts provisioning checks writes
// against: the configured guests plus the /workspace bind of the host repo,
// sorted.
func provisionedMountTargets(bindMounts mounts.Mounts) []string {
	targets := append(mounts.MountTargets(bindMounts), mounts.WorkspaceMountPath)
	slices.Sort(targets)
	return slices.Compact(targets)
}

// resolveProvisioningPaths resolves every provisioning path in one guest
// helper exec: the paths feed in over stdin, NUL-delimited, and the answer
// carries one location and one symlink per path, NUL-delimited, in input
// order. Anything that is not that answer — a refused exec, a helper that
// predates the verb, a non-zero exit, a garbled reply — is a resolution
// failure marked ErrPathResolution, which the setup treats as fatal like
// ErrMountConflict: the launch stops rather than provisioning on paths no
// mount check could see. A usage exit names a helper missing the verb:
// ErrHelperOutdated stops the launch with recreation guidance before
// provisioning writes anything.
func resolveProvisioningPaths(
	ctx context.Context, sb msb.SandboxExecutor, cf *ConfigFiles,
) (map[string]pathResolution, error) {
	paths := provisioningResolvedPaths(cf)
	result, err := sb.Exec(
		ctx, guest.HelperPath, []string{resolveVerb},
		msb.ExecRequest{User: guest.RootUser, StdinBytes: nulDelimited(paths)},
	)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve provisioning paths: %w", ErrPathResolution, err)
	}
	if result.ExitCode() == guest.ExitUsage {
		return nil, ErrHelperOutdated
	}
	if exitCode := result.ExitCode(); exitCode != guest.ExitOK {
		return nil, fmt.Errorf(
			"%w: resolve provisioning paths (exit code %d): %s",
			ErrPathResolution, exitCode, strings.TrimSpace(result.Stderr()),
		)
	}
	resolved, err := parsePathResolutions(paths, result.StdoutBytes())
	if err != nil {
		// gomutants:disable-next-line ERRORF_WRAP reason="the parse errors carry no sentinel a caller could match; errorlint requires the %w"
		return nil, fmt.Errorf("%w: resolve provisioning paths: %w", ErrPathResolution, err)
	}
	return resolved, nil
}

// nulDelimited encodes one path per NUL-terminated field, in list order.
func nulDelimited(paths []string) []byte {
	var payload []byte
	for _, path := range paths {
		payload = append(payload, path...)
		payload = append(payload, 0)
	}
	return payload
}

// parsePathResolutions parses the helper's reply: one
// `<location>\x00<symlink>\x00` pair per requested path, in request order. A
// missing, truncated, or extra field fails the resolution; an empty location
// is no location.
func parsePathResolutions(paths []string, stdout []byte) (map[string]pathResolution, error) {
	fields := bytes.Split(bytes.TrimSuffix(stdout, []byte{0}), []byte{0})
	if len(fields) != 2*len(paths) {
		return nil, fmt.Errorf(
			"the resolution answered %d fields, expected a location and a symlink per each of the %d requested paths",
			len(fields), len(paths),
		)
	}
	resolved := make(map[string]pathResolution, len(paths))
	for i, path := range paths {
		location, symlink := string(fields[2*i]), string(fields[2*i+1])
		if location == "" {
			return nil, fmt.Errorf("the resolution of %s is not a location", path)
		}
		resolved[path] = pathResolution{resolved: location, symlink: symlink}
	}
	return resolved, nil
}

// resolvedTo returns the path's resolved location, or the path itself when the
// resolution holds no entry for it (it behaves lexically).
func resolvedTo(resolved map[string]pathResolution, path string) string {
	if location, ok := resolved[path]; ok {
		return location.resolved
	}
	return path
}

// resolvedUnderMount reports whether one path's resolution lands at or beneath
// another path's resolution (the mount target's resolution).
func resolvedUnderMount(resolved map[string]pathResolution, path, target string) bool {
	relative, _ := filepath.Rel(resolvedTo(resolved, target), resolvedTo(resolved, path))
	return filepath.IsLocal(relative)
}

// entryUnderMount reports whether the directory entry a path names lands at or
// beneath the target's resolution. The entry is the parent's resolved
// location carrying the base name, because the kernel resolves an entry
// operation — a remove, a rename over it, a create — through the parent
// alone: it replaces or makes the entry even when the entry is itself a
// symlink that points elsewhere, which the path's own resolution cannot see.
func entryUnderMount(resolved map[string]pathResolution, path, target string) bool {
	entry := filepath.Join(resolvedTo(resolved, filepath.Dir(path)), filepath.Base(path))
	relative, _ := filepath.Rel(resolvedTo(resolved, target), entry)
	return filepath.IsLocal(relative)
}

// resolvedUnderMounts reports whether a path is at or beneath one of the
// mount targets' resolutions, either where a following operation — a write —
// reaches it (its fully resolved location) or where an entry operation — a
// remove, a rename over it, a create — acts on it (its directory entry).
func resolvedUnderMounts(resolved map[string]pathResolution, targets []string, path string) bool {
	for _, target := range targets {
		if resolvedUnderMount(resolved, path, target) || entryUnderMount(resolved, path, target) {
			return true
		}
	}
	return false
}

// validateResolvedMountWrites rejects provisioning writes that land at or
// beneath a configured bind mount or /workspace (ErrMountConflict), by their
// resolution or as a directory entry of a mounted directory (see
// resolvedUnderMounts): a symlink in the home volume, or a mount target
// reached through a symlink, moves the write into the mounted host directory.
// The writes judged come from the run's plan (planHomeFiles): an attach whose
// record of the VM start holds the home files has none, and keeps the file
// the VM since made of one — a symlink included. The error names the config
// file that declares the mount, the conflicting entry and the write's
// redirecting symlink as ValidateMountWrites does for lexical conflicts, and a
// mount target reached through a symlink names that symlink and where it
// leads.
// Stale cleanup and main-config reconciliation are not writes: provisioning
// skips the paths it resolves into mounts instead.
func validateResolvedMountWrites(cf *ConfigFiles, resolved map[string]pathResolution, planned plannedHomeFiles) error {
	writes := provisioningResolvedWrites(cf, planned)
	targets := provisionedMountTargets(cf.BindMounts)
	var sections []string
	for _, target := range targets {
		var conflicts []string
		for _, write := range writes {
			if !resolvedUnderMount(resolved, write.vmPath, target) &&
				!entryUnderMount(resolved, write.vmPath, target) {
				continue
			}
			conflicts = append(conflicts, "  "+write.conflictLine(resolved[write.vmPath]))
		}
		if len(conflicts) == 0 {
			continue
		}
		slices.Sort(conflicts)
		sections = append(sections, mountConflictSection(cf.BindMounts[target], target, conflicts, resolved[target]))
	}
	if len(sections) == 0 {
		return nil
	}
	message := strings.Join(sections, "\n") +
		"\nMount a subdirectory instead, or remove these entries or files."
	return fmt.Errorf("%w:\n%s", ErrMountConflict, message)
}

// mountConflictSection renders one offending mount and its sorted conflicts. A
// mount with no declaring details (the /workspace bind) names its target only.
// A target the in-VM resolution reached through a symlink names that symlink
// and where it leads; the lexical caller passes noResolution.
func mountConflictSection(
	mount mounts.BindMount,
	target string,
	conflicts []string,
	targetResolution pathResolution,
) string {
	details := mountConfiguredDetail(mount)
	if symlink := targetSymlinkDetail(targetResolution); symlink != "" {
		if details != "" {
			details += ", "
		}
		details += symlink
	}
	header := fmt.Sprintf("mount %q", target)
	if details != "" {
		header += fmt.Sprintf(" (%s)", details)
	}
	return header + " contains files the launcher would write:\n" + strings.Join(conflicts, "\n")
}

// mountConfiguredDetail names the mount's declaring host source and config
// file, the source spelled as the user configured it. A mount with no source
// and no declaring file (the /workspace bind) names nothing.
func mountConfiguredDetail(mount mounts.BindMount) string {
	source := mount.ConfiguredSource
	if source == "" {
		source = mount.Source
	}
	if mount.ConfigFile == "" {
		return source
	}
	return fmt.Sprintf("%s, declared in %s", source, mount.ConfigFile)
}

// targetSymlinkDetail names a mount target's redirecting symlink and where it
// leads, "" when the resolution holds no symlink.
func targetSymlinkDetail(targetResolution pathResolution) string {
	if targetResolution.symlink == "" {
		return ""
	}
	return fmt.Sprintf(
		"via symlink %s, which leads to %s",
		targetResolution.symlink, targetResolution.resolved,
	)
}
