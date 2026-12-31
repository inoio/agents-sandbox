package reprovision

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
)

// mountWrite is one provisioning write: its VM path and its description in the
// mount-conflict error.
type mountWrite struct {
	vmPath string
	line   string
}

// ValidateMountWrites rejects provisioning that would write at or beneath a
// configured bind mount: a home file, a drop-in file beside the main config, a
// mirror file, or an agent state default. Main-config reconciliation and stale
// cleanup skip mounted paths and are not conflicts.
func ValidateMountWrites(cf *ConfigFiles, configured mounts.Mounts) error {
	if cf == nil {
		return nil
	}
	writes := provisioningWrites(cf)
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
		sections = append(sections, mountConflictSection(configured[rawTarget], target, conflicts))
	}
	if len(sections) == 0 {
		return nil
	}
	message := strings.Join(sections, "\n") +
		"\nMount a subdirectory instead, or remove these entries or files."
	return errors.New(message)
}

// provisioningWrites lists every path provisioning writes with its conflict
// description, excluding the main config that reconciliation owns.
func provisioningWrites(cf *ConfigFiles) []mountWrite {
	var writes []mountWrite
	for _, vmPath := range slices.Sorted(maps.Keys(cf.HomeFiles)) {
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

// mountConflictSection renders one offending mount and its sorted conflicts.
func mountConflictSection(mount mounts.BindMount, target string, conflicts []string) string {
	source := mount.ConfiguredSource
	if source == "" {
		source = mount.Source
	}
	header := fmt.Sprintf("mount %q (%s", target, source)
	if mount.ConfigFile != "" {
		header += fmt.Sprintf(", declared in %s", mount.ConfigFile)
	}
	header += ") contains files the launcher would write:"
	return header + "\n" + strings.Join(conflicts, "\n")
}
