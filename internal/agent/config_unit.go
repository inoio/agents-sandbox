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
	// ProviderKey is the top-level key whose entries declare the harness's
	// model providers.
	ProviderKey string
	// CredentialStores are the home-relative files that keep the harness's
	// login credentials outside its config.
	CredentialStores []string
	// Retired are the base names in Dir an earlier launcher copied and the
	// VM never writes, which provisioning leaves out.
	Retired []string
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
		return ConfigUnit{
			Dir: "", Files: nil, Uncopied: nil, Managed: "", ProviderKey: "", CredentialStores: nil, Retired: nil,
		}, false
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

// ReadBackPaths are the home-relative paths read back: every file in Dir and
// each credential store.
func (unit ConfigUnit) ReadBackPaths() []string {
	return append([]string{path.Join(unit.Dir, "*")}, unit.CredentialStores...)
}

// RetiredPaths are the home-relative paths of the retired files.
func (unit ConfigUnit) RetiredPaths() []string {
	paths := make([]string, 0, len(unit.Retired))
	for _, name := range unit.Retired {
		paths = append(paths, path.Join(unit.Dir, name))
	}
	return paths
}

// ProvisionRules provision every file in Dir except the given patterns and the
// retired files, then each credential store by its base name.
func (unit ConfigUnit) ProvisionRules(excluded ...string) []ProvisionRule {
	patterns := append([]string{"**"}, excluded...)
	for _, name := range unit.Retired {
		patterns = append(patterns, "!/"+name)
	}
	rules := []ProvisionRule{{Dir: unit.Dir, Patterns: patterns}}
	for _, store := range unit.CredentialStores {
		rules = append(rules, ProvisionRule{Dir: path.Dir(store), Patterns: []string{path.Base(store)}})
	}
	return rules
}
