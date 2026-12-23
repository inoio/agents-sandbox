package agent

import (
	"path"
	"slices"
)

// ConfigUnit names the config files a harness reads together from one
// directory: the facts the strict config transfer, the launcher's managed
// config, and the home read-back must agree on. The profile's config file
// names and managed path and the transfer policy derive from it; the read-back
// and provisioning globs name the directory themselves and are pinned to it by
// tests.
type ConfigUnit struct {
	// Dir is the home-relative directory the files live in.
	Dir string
	// Files are the base names of every file the harness reads, in load order.
	Files []string
	// Uncopied are the Files the transfer checks but never copies.
	Uncopied []string
	// Managed is the copied file the launcher merges its config into.
	Managed string
}

// ConfigUnitProvider is the optional capability of a profile whose config files
// form a ConfigUnit.
type ConfigUnitProvider interface {
	ConfigUnit() ConfigUnit
}

// ConfigUnitOf returns the agent's ConfigUnit, if it declares one.
func ConfigUnitOf(a Agent) (ConfigUnit, bool) {
	provider, ok := a.(ConfigUnitProvider)
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="the explicit empty unit is the zero value; exhaustruct requires spelling it out"
		return ConfigUnit{Dir: "", Files: nil, Uncopied: nil, Managed: ""}, false
	}
	return provider.ConfigUnit(), true
}

// HomePaths are the unit's files, home-relative, in load order.
func (unit ConfigUnit) HomePaths() []string {
	paths := make([]string, 0, len(unit.Files))
	for _, name := range unit.Files {
		paths = append(paths, path.Join(unit.Dir, name))
	}
	return paths
}

// ManagedPath is the managed file, home-relative.
func (unit ConfigUnit) ManagedPath() string {
	return path.Join(unit.Dir, unit.Managed)
}

// Reads reports whether the harness reads the file with this base name.
func (unit ConfigUnit) Reads(name string) bool {
	return slices.Contains(unit.Files, name)
}

// Copies reports whether the transfer copies the file with this base name.
func (unit ConfigUnit) Copies(name string) bool {
	return unit.Reads(name) && !slices.Contains(unit.Uncopied, name)
}
