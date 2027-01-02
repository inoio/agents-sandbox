// Package homeconfig provisions arbitrary user files into a sandbox home
// directory from an optional home: key in the ordered config scopes.
// It supports the project's home-file provisioning without embedding any
// vendor-specific configuration.
package homeconfig

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/yamlfmt"
)

// ParseHomeSection parses the home manifest from raw YAML config-file data.
// JSON is a subset of YAML and parses too; JSON5/JSONC must be normalized by the
// caller. The boolean reports whether a top-level "home" key was present. path
// is used only for error messages.
//
//deadcode:ignore reason="exported parse seam kept for tests and FuzzParseHomeSection; the home read path shares homeSection"
func ParseHomeSection(data []byte, path string) (Manifest, bool, error) {
	root, err := configdecode.Decode(configdecode.FormatYAML, data)
	if err != nil {
		return nil, false, yamlfmt.WrapErr(path, err)
	}
	return homeSection(root, path)
}

// homeSection extracts the home manifest from a decoded config document. The
// boolean reports whether a top-level "home" key was present.
func homeSection(root map[string]any, path string) (Manifest, bool, error) {
	homeRaw, ok := root["home"]
	if !ok {
		return Manifest{}, false, nil
	}
	m, err := parseManifestValue(homeRaw, path)
	if err != nil {
		return nil, false, err
	}
	return m, true, nil
}

// parseManifestValue decodes a home value (a map of target to source) into a
// Manifest.
func parseManifestValue(raw any, path string) (Manifest, error) {
	m := Manifest{}
	if raw == nil {
		return m, nil
	}
	rawMap, ok := raw.(map[string]any)
	if !ok {
		// yaml.v3 decodes maps with non-string keys (e.g. numeric targets) into
		// map[any]any; accept them by stringifying each key.
		anyMap, ok := raw.(map[any]any)
		if !ok {
			return nil, fmt.Errorf("parse %s: home must be a map of target to source", path)
		}
		rawMap = make(map[string]any, len(anyMap))
		for k, v := range anyMap {
			rawMap[fmt.Sprint(k)] = v
		}
	}
	for target, v := range rawMap {
		e, err := parseEntry(v)
		if err != nil {
			// gomutants:disable-next-line ERRORF_WRAP reason="parseEntry errors are dynamic errors.New/fmt.Errorf values with no sentinel or typed cause, so no caller matches the chain and %v and %w yield the same message"
			return nil, fmt.Errorf("parse %s entry %q: %w", path, target, err)
		}
		m[target] = e
	}
	return m, nil
}

// ReadHomeFromConfigDir reads the config file in dir and returns its home
// manifest. The boolean reports whether a home key was present.
func ReadHomeFromConfigDir(dir string) (Manifest, bool, error) {
	_, m, present, err := readHomeFromConfigDir(dir)
	return m, present, err
}

// readHomeFromConfigDir reads dir's config file and also returns the file path
// that declared the manifest.
func readHomeFromConfigDir(dir string) (string, Manifest, bool, error) {
	path, _, ok, err := configdecode.FindFile(dir)
	if !ok {
		return "", Manifest{}, false, err
	}
	root, err := configdecode.DecodeFile(path, "config")
	if err != nil {
		return "", nil, false, err
	}
	m, present, err := homeSection(root, path)
	return path, m, present, err
}

// ParseHomeConfig returns the home manifest of the config file data read from
// path. The boolean reports whether a home key was present.
func ParseHomeConfig(path string, data []byte) (Manifest, bool, error) {
	root, err := configdecode.DecodeData(path, "config", data)
	if err != nil {
		return nil, false, err
	}
	return homeSection(root, path)
}

// HookPhase selects the boot phase in which a home hook runs.
type HookPhase string

const (
	HookPhaseStartup HookPhase = "startup"
	HookPhaseDocker  HookPhase = "docker"
	HookPhaseReady   HookPhase = "ready"
)

// Entry describes a single home mapping: the host source path and the
// optional hook metadata. A plain-string value is equivalent to an Entry with
// only Source set.
type Entry struct {
	Source string    // host source path, resolved like the plain string form
	Hook   HookPhase // optional boot phase; empty means no hook
	Root   bool      // optional; run the hook as root (default: the sandbox user, dev)
	// KeepLogin leaves the target in place when it holds a login the agent
	// renews (a refresh token), instead of overwriting it on every start.
	KeepLogin bool
	Detached  bool // optional; launch the hook as a runtime-owned detached job
	Order     int  // optional; ascending order within the hook's phase
}

// Manifest maps a VM-home-relative target path to its Entry.
type Manifest map[string]Entry

func parseEntry(v any) (Entry, error) {
	switch val := v.(type) {
	case nil:
		return Entry{}, nil
	case string:
		return Entry{Source: val, Hook: "", Root: false, KeepLogin: false, Detached: false, Order: 0}, nil
	case map[string]any:
		return parseEntryMapping(val)
	default:
		return Entry{}, fmt.Errorf("unsupported value type %T", v)
	}
}

// parseEntryMapping decodes the mapping form of a home value: its source and
// the optional hook, root, keep-login, detached, and order settings.
func parseEntryMapping(val map[string]any) (Entry, error) {
	var e Entry
	var err error
	if e.Source, err = optionalField[string](val, "source", "a string"); err != nil {
		return Entry{}, err
	}
	hook, err := optionalField[string](val, "hook", "a string")
	if err != nil {
		return Entry{}, err
	}
	if hook != "" && !isHookPhase(HookPhase(hook)) {
		return Entry{}, fmt.Errorf(
			"hook must be %q, %q, or %q, got %q",
			HookPhaseStartup,
			HookPhaseDocker,
			HookPhaseReady,
			hook,
		)
	}
	e.Hook = HookPhase(hook)
	if e.Root, err = optionalField[bool](val, "root", "a boolean"); err != nil {
		return Entry{}, err
	}
	if e.KeepLogin, err = optionalField[bool](val, "keep-login", "a boolean"); err != nil {
		return Entry{}, err
	}
	if _, ok := val["detached"]; ok {
		if e.Detached, err = optionalField[bool](val, "detached", "a boolean"); err != nil {
			return Entry{}, err
		}
		if e.Hook == "" {
			return Entry{}, errors.New("detached requires hook")
		}
	}
	if _, ok := val["order"]; ok {
		if e.Order, err = parseOrderField(val); err != nil {
			return Entry{}, err
		}
		if e.Hook == "" {
			return Entry{}, errors.New("order requires hook")
		}
	}
	return e, nil
}

func isHookPhase(phase HookPhase) bool {
	return phase == HookPhaseStartup || phase == HookPhaseDocker || phase == HookPhaseReady
}

// parseOrderField reads the optional integer order setting from the exact
// integer types the config decoders produce. A float is rejected even when it
// holds a whole value, because a fractional literal that rounds to a whole
// float64 would otherwise pass.
func parseOrderField(val map[string]any) (int, error) {
	integerError := errors.New("order must be an integer")
	switch order := val["order"].(type) {
	case int:
		return order, nil
	case int64:
		// int is 64-bit on every supported target platform, so every int64 fits.
		return int(order), nil
	case uint64:
		if order > math.MaxInt64 {
			return 0, integerError
		}
		return int(order), nil
	default:
		return 0, integerError
	}
}

// optionalField reads key from a mapping as a T, or T's zero value when it is
// absent; a present value of another type is an error naming kind.
func optionalField[T any](val map[string]any, key, kind string) (T, error) {
	var zero T
	raw, ok := val[key]
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="zero is T's zero value, which *new(T) is too"
		return zero, nil
	}
	typed, ok := raw.(T)
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="zero is T's zero value, which *new(T) is too"
		return zero, fmt.Errorf("%s must be %s", key, kind)
	}
	return typed, nil
}

// Layer pairs a home manifest with the config dir its relative sources resolve
// against and the config file that declared it.
type Layer struct {
	Manifest   Manifest
	Dir        string
	ConfigFile string
}

// Layers is an ordered set of home layers, one per config dir.
type Layers []Layer

// LoadLayers reads the home manifest from each config dir's config file, one
// Layer per dir in order (later layers override earlier ones per target). The
// boolean reports whether any config file declared a home key.
func LoadLayers(dirs []string) ([]Layer, bool, error) {
	layers := make([]Layer, 0, len(dirs))
	has := false
	for _, dir := range dirs {
		path, m, present, err := readHomeFromConfigDir(dir)
		if err != nil {
			return nil, false, err
		}
		if present {
			has = true
		}
		layers = append(layers, Layer{Manifest: m, Dir: dir, ConfigFile: path})
	}
	return layers, has, nil
}

// resolveLayerSources resolves each layer's sources against that layer's own
// config dir.
func resolveLayerSources(layers []Layer) []Layer {
	for i := range layers {
		out := make(Manifest, len(layers[i].Manifest))
		for target, e := range layers[i].Manifest {
			e.Source = ResolveManifestSource(target, e.Source, layers[i].Dir)
			out[target] = e
		}
		layers[i].Manifest = out
	}
	return layers
}

// mergedEntry is one winning home manifest entry after merging, carrying the
// raw target spelling and declaring config file for provenance.
type mergedEntry struct {
	entry      Entry
	target     string
	configFile string
}

// mergeLayers resolves every target to its canonical VM path before merging, so
// two spellings of one VM target (for example a group "b" and a project "./b")
// are one mapping and the later layer wins. Within one layer, sorted raw target
// order keeps the same later-spelling winner as before.
func mergeLayers(layers []Layer, homeBase string, reserved []string) (map[string]mergedEntry, error) {
	merged := make(map[string]mergedEntry)
	for _, layer := range layers {
		for _, target := range slices.Sorted(maps.Keys(layer.Manifest)) {
			vmPath, err := ResolveVMTarget(homeBase, target, reserved)
			if err != nil {
				return nil, err
			}
			merged[vmPath] = mergedEntry{
				entry:      layer.Manifest[target],
				target:     target,
				configFile: layer.ConfigFile,
			}
		}
	}
	return merged, nil
}

// mergeHookLayers resolves targets to canonical VM paths for BuildHooks. A
// non-hook entry with an invalid target is skipped here, as before; the
// home-files loader reports it.
func mergeHookLayers(
	layers []Layer, homeBase string, reserved []string,
) (map[string]mergedEntry, error) {
	merged := make(map[string]mergedEntry)
	for _, layer := range layers {
		for _, target := range slices.Sorted(maps.Keys(layer.Manifest)) {
			entry := layer.Manifest[target]
			vmPath, err := ResolveVMTarget(homeBase, target, reserved)
			if err != nil {
				if entry.Hook == "" {
					continue
				}
				return nil, err
			}
			merged[vmPath] = mergedEntry{
				entry:      entry,
				target:     target,
				configFile: layer.ConfigFile,
			}
		}
	}
	return merged, nil
}

// ResolveManifestSource resolves a manifest source value to a host path.
//
//	empty            -> host $HOME/<target>
//	starts with "/"  -> absolute
//	starts with "~"  -> host $HOME/<rest>
//	otherwise        -> relative to manifestDir
func ResolveManifestSource(target, source, manifestDir string) string {
	switch {
	case source == "":
		home, _ := configpaths.Get().UserHomeDir()
		return filepath.Join(home, target)
	case strings.HasPrefix(source, "/"):
		return source
	case strings.HasPrefix(source, "~"):
		home, _ := configpaths.Get().UserHomeDir()
		return filepath.Join(home, strings.TrimPrefix(source, "~"))
	default:
		return filepath.Join(manifestDir, source)
	}
}

// ResolveVMTarget validates a VM-home-relative target and returns its absolute
// path under homeBase. It rejects empty targets, absolute paths, `~`-prefixed
// paths (targets are already home-relative), paths that escape homeBase (e.g.
// ".." traversal), and any target listed in reserved. The reserved entries are
// home-relative paths the manifest must not target (e.g., the agent's merged
// config path); when reserved is empty, no target is rejected.
func ResolveVMTarget(homeBase, relTarget string, reserved []string) (string, error) {
	if relTarget == "" {
		return "", errors.New("home manifest target must not be empty")
	}
	if filepath.IsAbs(relTarget) {
		return "", fmt.Errorf("home manifest target %q must be relative to the home directory", relTarget)
	}
	if strings.HasPrefix(relTarget, "~") {
		return "", fmt.Errorf(
			"home manifest target %q must not start with ~; targets are already relative to the home directory",
			relTarget,
		)
	}
	clean := filepath.Clean(relTarget)
	if slices.Contains(reserved, clean) {
		return "", fmt.Errorf(
			"home manifest target %q is reserved and cannot be provisioned from the config file home: key",
			relTarget,
		)
	}
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("home manifest target %q escapes the home directory", relTarget)
	}
	home := filepath.Clean(homeBase)
	abs := filepath.Join(home, clean)
	if abs != home && !strings.HasPrefix(abs, home+string(filepath.Separator)) {
		return "", fmt.Errorf("home manifest target %q is not within the home directory", relTarget)
	}
	return abs, nil
}

// HomeFile contains a home-provisioning source's content and ordinary Unix
// permission bits.
type HomeFile struct {
	Data []byte
	Mode os.FileMode
	// KeepLogin is the entry's keep-login flag: provisioning leaves a target
	// that holds a renewing login in place.
	KeepLogin bool
	// Key is the home: entry's target key as declared in ConfigFile.
	Key        string
	ConfigFile string
}

// BuildHomeFilesWithModes loads the home manifests from dirs in order, merges
// them (later dirs win per resolved VM target), resolves each entry, and reads
// the host source files. It returns the desired home files keyed by absolute VM
// path, the resolved source paths that could not be read (missing files), and
// whether any manifest existed. A missing host source file is skipped, not
// fatal; its resolved path is reported so callers can warn. The reserved list
// holds home-relative VM paths the manifest must not target (e.g., the agent's
// merged config path); when empty, no target is reserved. Each returned file
// carries its source's ordinary Unix permission bits.
func BuildHomeFilesWithModes(
	dirs []string,
	homeBase string,
	reserved []string,
) (map[string]HomeFile, []string, bool, error) {
	layers, has, err := LoadLayers(dirs)
	if err != nil {
		return nil, nil, false, err
	}
	resolved := resolveLayerSources(layers)
	merged, err := mergeLayers(resolved, homeBase, reserved)
	if err != nil {
		return nil, nil, false, err
	}
	// An empty merged manifest short-circuits to an empty (non-nil) map, which is
	// exactly what the general path below returns for zero entries; the boundary
	// and branch mutations there are unobservable.
	// gomutants:disable-next-line INTEGER_DECREMENT,BRANCH_IF reason="with zero entries the early return and the general path both yield an empty non-nil map, a nil missing slice, and the same has flag"
	if len(merged) == 0 {
		return map[string]HomeFile{}, nil, has, nil
	}
	files := make(map[string]HomeFile)
	var missing []string
	for _, vmPath := range slices.Sorted(maps.Keys(merged)) {
		e := merged[vmPath]
		info, infoErr := os.Stat(e.entry.Source)
		if infoErr != nil {
			// An approved source that is gone must stop the run, not go missing.
			if goneErr := projectguard.Missing(e.entry.Source); goneErr != nil {
				return nil, nil, false, goneErr
			}
			missing = append(missing, e.entry.Source)
			continue
		}
		data, rErr := projectguard.ReadFile(e.entry.Source, os.ReadFile)
		if rErr != nil {
			missing = append(missing, e.entry.Source)
			continue
		}
		files[vmPath] = HomeFile{
			Data:       data,
			Mode:       info.Mode().Perm(),
			KeepLogin:  e.entry.KeepLogin,
			Key:        e.target,
			ConfigFile: e.configFile,
		}
	}
	// Reaching here means merged has at least one entry, which requires a layer
	// that declared a home key, so has is always true here.
	// gomutants:disable-next-line RETURN_TRUE reason="a non-empty merged manifest is only possible when a layer declared a home key, which sets has, so forcing has true changes nothing"
	return files, missing, has, nil
}

// DescribeLayers resolves each layer's sources and returns the (VM target,
// host source) pairs sorted by VM target, independent of whether the source
// files exist.
func DescribeLayers(layers []Layer, homeBase string, reserved []string) ([][2]string, error) {
	resolved := resolveLayerSources(layers)
	merged, err := mergeLayers(resolved, homeBase, reserved)
	if err != nil {
		return nil, err
	}
	pairs := make([][2]string, 0, len(merged))
	for vmPath, e := range merged {
		pairs = append(pairs, [2]string{vmPath, e.entry.Source})
	}
	sort.Slice(pairs, func(i, j int) bool { return describePairLess(pairs[i], pairs[j]) })
	return pairs, nil
}

// describePairLess orders (VM target, host source) pairs by VM target.
func describePairLess(a, b [2]string) bool { return a[0] < b[0] }

// HookSpec describes a single hook entry: the provisioned VM target, its
// resolved host source, whether the source declares a shebang, the user it
// runs as, its boot phase, and how it launches. The hook is executed directly
// in the VM, where the kernel applies the shebang; without one it falls back
// to /bin/sh.
type HookSpec struct {
	Target     string    // absolute VM path to the provisioned script
	Source     string    // resolved host source path
	HasShebang bool      // source begins with a #! line; without one the hook runs via /bin/sh
	Root       bool      // run as root; false runs as the sandbox user (dev)
	Phase      HookPhase // boot phase; empty is treated as startup
	Detached   bool      // launch as a runtime-owned detached job
	Order      int       // ascending order within the phase
}

// hasShebang reports whether data begins with a `#!` marker, so the VM kernel
// resolves the script's interpreter.
func hasShebang(data []byte) bool {
	return len(data) >= 2 && data[0] == '#' && data[1] == '!'
}

// BuildHooks returns the merged manifest's hook entries whose host source
// exists, sorted by phase, order, and VM target. Manifests are read from dirs
// in order, with later dirs winning per target. A hook whose host source is
// missing is skipped (its script will not have been provisioned), while an
// approved source that is gone is refused through projectguard. Each source is
// read once through projectguard, and a refused or unreadable source is
// skipped with the violation recorded. The reserved list holds home-relative VM
// paths the manifest must not target (e.g., the agent's merged config path);
// when empty, no target is reserved.
func BuildHooks(dirs []string, homeBase string, reserved []string) ([]HookSpec, error) {
	layers, _, err := LoadLayers(dirs)
	if err != nil {
		return nil, err
	}
	resolved := resolveLayerSources(layers)
	merged, err := mergeHookLayers(resolved, homeBase, reserved)
	if err != nil {
		return nil, err
	}
	var hooks []HookSpec
	for _, vmPath := range slices.Sorted(maps.Keys(merged)) {
		e := merged[vmPath].entry
		if e.Hook == "" {
			continue
		}
		if _, err := os.Stat(e.Source); err != nil {
			// An approved source that is gone must stop the run, not go missing.
			if goneErr := projectguard.Missing(e.Source); goneErr != nil {
				return nil, goneErr
			}
			continue
		}
		data, readErr := projectguard.ReadFile(e.Source, os.ReadFile)
		if readErr != nil {
			// Provisioning skips this source; a refusal is recorded by the guard.
			continue
		}
		hooks = append(hooks, HookSpec{
			Target:     vmPath,
			Source:     e.Source,
			HasShebang: hasShebang(data),
			Root:       e.Root,
			Phase:      e.Hook,
			Detached:   e.Detached,
			Order:      e.Order,
		})
	}
	sort.Slice(hooks, func(i, j int) bool { return hookSpecLess(hooks[i], hooks[j]) })
	return hooks, nil
}

// hookSpecLess orders hooks by boot phase, then explicit order, then VM target.
func hookSpecLess(a, b HookSpec) bool {
	aRank, bRank := hookPhaseRank(a.Phase), hookPhaseRank(b.Phase)
	if aRank != bRank {
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="the preceding != guard excludes equal ranks, so < and <= agree here"
		return aRank < bRank
	}
	if a.Order != b.Order {
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="the preceding != guard excludes equal orders, so < and <= agree here"
		return a.Order < b.Order
	}
	return a.Target < b.Target
}

// hookPhaseRank orders the boot phases; an empty phase is startup.
func hookPhaseRank(phase HookPhase) int {
	switch phase {
	case HookPhaseStartup, "":
		return 0
	case HookPhaseDocker:
		return 1
	case HookPhaseReady:
		return 2
	default:
		return 3
	}
}
