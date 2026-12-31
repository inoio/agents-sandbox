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

// ErrHelperOutdated marks an image that predates provisioning path resolution,
// so the running VM cannot judge provisioning against its mounts: the launch
// stops with recreation guidance instead of the usual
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
// writes. The state default's temporary file is only in
// provisioningResolvedWrites: the temporary file shares the state file's
// directory, so the state line already matches any lexical mount target, and
// its own lexical entry can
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

// provisioningResolvedWrites is provisioningWrites with the one write only the
// in-VM resolution can judge: a state default's temporary file, which can be a
// symlink into a mount while its final directory is not. The home entries are
// the pass's planned writes, so a keep-login target that holds a renewing login
// is not judged as a write.
func provisioningResolvedWrites(cf *ConfigFiles, homeFiles map[string][]byte) []mountWrite {
	writes := provisioningWrites(cf, homeFiles)
	for _, stateDefault := range cf.StateDefaults {
		// The temporary file a state default writes beside and renames over the
		// state file belongs to the same write.
		writes = append(writes, mountWrite{
			vmPath: stateDefault.VMPath + stateTempSuffix,
			line:   "state default " + stateDefault.VMPath + " (temporary file)",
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

// provisioningResolvedPaths returns the VM paths a provisioning run resolves
// before its first write or removal: every path it touches (a write, a cleanup
// path, the main config with its base, the state default's temporary file) plus
// all mount targets including /workspace. Its home writes are the loading's
// whole set rather than the pass's plan: the plan narrows what validation
// judges, while the request still carries every declared path, so a judged path
// never falls back to its lexical reading. They are sorted and deduplicated,
// which is also the resolution's input order.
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
	}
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

// resolveScriptMarker identifies the in-VM resolution program in the argument
// list so test doubles can answer it without importing this package.
const resolveScriptMarker = "agents-sandbox-resolve-paths"

// resolveScript resolves readlink-style paths inside the VM with the Python
// interpreter the runner image already provides. It follows the same walk as
// the kernel: dot components are noise, ".." climbs the resolved prefix, a
// symlink restarts from the target, a missing component (or a target through a
// regular file) resolves lexically onto the existing prefix, and the link hop
// bound stops a loop. For each path it prints its canonical location and the
// deepest symlink on the requested path, NUL-delimited.
const resolveScript = `# ` + resolveScriptMarker + `
import os
import stat
import sys

MAX_HOPS = 40

def parent_of(path):
    return os.path.dirname(path) or "/"

def join_child(parent, component):
    if parent == "/":
        return "/" + component
    return parent + "/" + component

def lexical_tail(current, components):
    for component in components:
        if component in ("", ".", "/"):
            continue
        if component == "..":
            current = parent_of(current)
        else:
            current = join_child(current, component)
    return current

def lstat_kind(path):
    try:
        info = os.lstat(path)
    except (FileNotFoundError, NotADirectoryError):
        return "missing"
    except OSError as err:
        raise RuntimeError("could not check %s: %s" % (path, err))
    return "symlink" if stat.S_ISLNK(info.st_mode) else "other"

def resolve(path):
    if not path.startswith("/"):
        raise ValueError("%r is not an absolute path" % path)
    remaining = path[1:].split("/")
    current = "/"
    raw_left = len(remaining)
    symlink = ""
    hops = 0
    while remaining:
        component = remaining.pop(0)
        raw = raw_left == len(remaining) + 1
        if raw:
            raw_left -= 1
        if component in ("", "."):
            continue
        if component == "..":
            current = parent_of(current)
            continue
        if component == "/":
            current = "/"
            continue
        next_path = join_child(current, component)
        kind = lstat_kind(next_path)
        if kind == "missing":
            current = lexical_tail(current, [component] + remaining)
            remaining = []
            break
        if kind == "other":
            current = next_path
            continue
        if raw:
            symlink = next_path
        if hops >= MAX_HOPS:
            current = lexical_tail(current, [component] + remaining)
            remaining = []
            break
        hops += 1
        try:
            target = os.readlink(next_path)
        except OSError as err:
            raise RuntimeError("could not read %s: %s" % (next_path, err))
        target_components = target[1:].split("/") if target.startswith("/") else target.split("/")
        if target.startswith("/"):
            remaining = ["/"] + target_components + remaining
        else:
            remaining = target_components + remaining
    return current, symlink

try:
    out = bytearray()
    for path in sys.argv[1:]:
        resolved, symlink = resolve(path)
        out.extend(os.fsencode(resolved))
        out.append(0)
        out.extend(os.fsencode(symlink))
        out.append(0)
    sys.stdout.buffer.write(out)
except Exception as err:
    sys.stderr.write("resolve failed: %s\n" % err)
    sys.exit(1)
`

// resolveProvisioningPaths resolves every provisioning path in one in-VM exec:
// the paths are handed to the resolution script, and the answer carries one
// location and one symlink per path, NUL-delimited, in input order. Anything
// that is not that answer — a refused exec, a non-zero exit, a garbled reply —
// is a resolution failure, so provisioning fails closed instead of working on
// unread paths. A usage exit names an image missing the resolution: the launch
// stops with ErrHelperOutdated recreation guidance before provisioning writes
// anything. Any other answerless resolution carries ErrPathResolution, which
// the setup treats as fatal like ErrMountConflict.
func resolveProvisioningPaths(
	ctx context.Context, sb msb.SandboxExecutor, cf *ConfigFiles,
) (map[string]pathResolution, error) {
	paths := provisioningResolvedPaths(cf)
	args := append([]string{"-c", resolveScript}, paths...)
	result, err := sb.Exec(
		ctx, "python3", args,
		msb.ExecRequest{User: guest.RootUser},
	)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve provisioning paths: %w", ErrPathResolution, err)
	}
	if result == nil {
		return nil, fmt.Errorf("%w: resolve provisioning paths: no result", ErrPathResolution)
	}
	if exitCode := result.ExitCode(); exitCode == 2 {
		return nil, ErrHelperOutdated
	} else if exitCode != 0 {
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

// parsePathResolutions parses the reply: one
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
// The writes judged come from this run's planned home files, so a keep-login
// target that holds a renewing login is not judged as a write. The error names the config
// file that declares the mount, the conflicting entry and the write's
// redirecting symlink as ValidateMountWrites does for lexical conflicts, and a
// mount target reached through a symlink names that symlink and where it
// leads.
// Stale cleanup and main-config reconciliation are not writes: provisioning
// skips the paths it resolves into mounts instead.
func validateResolvedMountWrites(
	cf *ConfigFiles, resolved map[string]pathResolution, homeFiles map[string][]byte,
) error {
	writes := provisioningResolvedWrites(cf, homeFiles)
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
