package viperconfig

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
)

// ConfigLayers returns the launcher-config layers from lowest to highest
// precedence, matching NewResolver's merge order and its documented precedence
// (generic user dir, groups outer to inner, per-slug user dir when slug is
// non-empty, project dir, env, flags). The file layers are a projection of the
// config scopes, so the order shown to the user and the order actually merged
// cannot drift. NewResolver merges the file layers from this slice.
func ConfigLayers(paths configpaths.ConfigPaths, slug string) []ConfigLayer {
	scopes := configpaths.ConfigScopesWithGroups(paths, slug)
	var layers []ConfigLayer
	for _, scope := range scopes {
		layers = append(layers, fileLayer(layerNameForScope(scope.Kind), scope.Dir))
	}
	layers = append(layers,
		ConfigLayer{Name: LayerNameEnv, Path: "", Present: false},
		ConfigLayer{Name: LayerNameFlags, Path: "", Present: false},
	)
	return layers
}

// scopeLayerNames maps each config scope kind to its config-file layer name.
// The map is exhaustive over ScopeKind, so a lookup cannot produce an unknown
// name for a kind ConfigScopes emits.
var scopeLayerNames = map[configpaths.ScopeKind]string{
	configpaths.ScopeGenericUser: LayerNameGenericUserConfig,
	configpaths.ScopeGroup:       LayerNameGroupConfig,
	configpaths.ScopePerSlugUser: LayerNamePerSlugUserConfig,
	configpaths.ScopeProject:     LayerNameProjectConfig,
}

// layerNameForScope maps a config scope kind to its config-file layer name.
func layerNameForScope(kind configpaths.ScopeKind) string {
	return scopeLayerNames[kind]
}

// fileLayer reports the directory of a config-file layer and whether a config
// file exists there.
func fileLayer(name, dir string) ConfigLayer {
	_, _, present := configpaths.FindConfigFile(dir)
	return ConfigLayer{Name: name, Path: dir, Present: present}
}

// commandAllowsRemovedEnv reports whether cmd is marked to remain usable while a
// removed launcher environment variable is present.
func commandAllowsRemovedEnv(cmd *cobra.Command) bool {
	return cmd != nil && cmd.Annotations[AnnotationAllowsRemovedEnv] == "true"
}

// removedAgentSelectorError refuses a containment command when the removed
// OPENCODE_SANDBOX_AGENT selected an agent and no explicit current selector
// replaces it, so stop/kill cannot silently act on the default agent's VM. A
// canonical AGENTS_SANDBOX_AGENT or an explicitly set --agent flag is an explicit
// selector; an empty removed value is ignored.
func removedAgentSelectorError(cmd *cobra.Command) error {
	removedAgent := os.Getenv(removedAgentEnvVar)
	if removedAgent == "" {
		return nil
	}
	if flag := findFlag(cmd, keyAgent); flag != nil && flag.Changed {
		if flag.Value.String() != "" {
			return nil
		}
	} else if os.Getenv(envVarName(EnvPrefix, keyAgent)) != "" {
		return nil
	}
	return fmt.Errorf(
		"OPENCODE_SANDBOX_AGENT was removed; pass --agent %q to target the VM it selected, or unset it",
		removedAgent,
	)
}

// NewResolver builds a Resolver, loading config files, configuring the
// AGENTS_SANDBOX_ env prefix, binding config-backed flags on cmd, and
// validating. Config precedence (lowest to highest): generic user dir, groups
// outer to inner, per-slug user dir (when slug is non-empty), project dir, env,
// flags. The file layers and their order come from ConfigLayers so the merged
// order matches the order ConfigLayers reports. cmd may be nil to skip flag
// binding.
// A removed environment variable in the process environment fails the
// resolution with a migration error rather than being ignored, except on a
// command annotated with AnnotationAllowsRemovedEnv (stop and kill, so a running
// VM stays containable). On that containment path a removed
// OPENCODE_SANDBOX_AGENT still requires an explicit --agent or canonical
// selector, so the command cannot target the wrong VM.
func NewResolver(cmd *cobra.Command, paths configpaths.ConfigPaths, slug string) (*Resolver, error) {
	if commandAllowsRemovedEnv(cmd) {
		if err := removedAgentSelectorError(cmd); err != nil {
			return nil, err
		}
	} else if err := removedEnvVarError(); err != nil {
		return nil, err
	}
	v := viper.New()

	var fileValues []map[string]any
	mountFiles := make(map[string]string)
	for _, layer := range ConfigLayers(paths, slug) {
		// mergeDirFile with an empty path is a no-op, so the env and flag
		// layers need no guard here.
		values, path, err := mergeDirFile(v, layer.Path)
		if err != nil {
			return nil, err
		}
		fileValues = append(fileValues, values)
		recordMountLayerSources(mountFiles, path, values)
	}

	// Env vars are bound explicitly rather than through viper's AutomaticEnv:
	// AutomaticEnv resolves *any* key from the environment, so an
	// AGENTS_SANDBOX_<KEY> variable would override a config-file-only key
	// (env:"-") whenever a config file sets it. Binding only envKeys keeps
	// those keys config-file-only.
	for _, key := range envKeys {
		// Keys are non-empty constants, so binding cannot fail.
		v.MustBindEnv(key, envVarName(EnvPrefix, key))
	}

	if cmd != nil {
		bindConfigFlags(v, cmd)
	}

	// Non-flag defaults: host-config provisioning is opt-in. The first run
	// offers a guided path (learn mode) instead of dropping the host config in
	// unasked; copying host config, credentials included, is an explicit choice.
	// gomutants:disable-next-line STATEMENT_REMOVE reason="false is the zero viper already yields for an unset key, so the default cannot change the decoded value"
	v.SetDefault(keyProvisionHostConfig, false)

	validateFn := validate
	if commandAllowsRemovedEnv(cmd) {
		validateFn = validateAllowRemovedKeys
	}
	if err := validateFn(v); err != nil {
		return nil, err
	}

	cfg, err := decodeConfig(v)
	if err != nil {
		return nil, err
	}
	decodedMounts, err := mounts.DecodeMounts(v.Get("mounts"))
	if err != nil {
		return nil, fmt.Errorf("decode launcher config: %w", err)
	}
	assignMountConfigFiles(decodedMounts, mountFiles)
	cfg.Mounts = decodedMounts
	cfg.Notify = decodeNotify(v)
	if cfg.agentNetworks, err = resolveAgentNetworks(fileValues); err != nil {
		return nil, err
	}

	// Home layers share the launcher file layers' group-aware precedence:
	// generic user, groups outer to inner, per-slug, project.
	homeLayers, hasHome, err := homeconfig.LoadLayers(
		configpaths.ScopeDirs(configpaths.ConfigScopesWithGroups(paths, slug)),
	)
	if err != nil {
		return nil, fmt.Errorf("decode launcher config: %w", err)
	}
	cfg.Home = homeLayers
	cfg.hasHome = hasHome
	cfg.ConfigSlug = slug
	cfg.autoStopOnActiveSessionsSet = v.IsSet(keyAutoStopOnActiveSessions)
	cfg.autoStopMaxSessionRetriesSet = v.IsSet(keyAutoStopMaxSessionRetries)
	cfg.dockerSources = resolveDockerSources(cmd, fileValues)
	cfg.composeSources = resolveComposeSources(cmd, fileValues)
	return &Resolver{cfg: cfg, slug: slug}, nil
}

// decodeConfig decodes validated launcher config values into Config using the
// launcher's decode hooks.
func decodeConfig(v *viper.Viper) (Config, error) {
	var cfg Config
	if err := v.Unmarshal(&cfg, viper.DecodeHook(
		mapstructure.ComposeDecodeHookFunc(
			durationDecodeHook(),
			mapstructure.StringToTimeDurationHookFunc(),
			// Split comma-separated strings (env vars, CLI StringSlice flags)
			// into []string fields such as network.egress-allow and
			// network.dns-servers, and into []Profile for network.profile. It
			// also leniently accepts a scalar string for those list fields in
			// config files.
			stringToSliceDecodeHook(),
		),
	)); err != nil {
		return Config{}, fmt.Errorf("decode launcher config: %w", err)
	}
	return cfg, nil
}

// resolveDockerSources snapshots every explicit docker source layer present:
// the --docker flag, AGENTS_SANDBOX_DOCKER, and the merged docker config key,
// highest precedence first. The config-file value is read from the file layers
// alone so env or flag overrides cannot mask what the files requested.
func resolveDockerSources(cmd *cobra.Command, fileValues []map[string]any) []DockerSourceValue {
	var sources []DockerSourceValue
	if value, changed := changedFlagBool(cmd, KeyDocker); changed {
		sources = append(sources, DockerSourceValue{Source: DockerSourceDockerFlag, Value: value})
	}
	if value, present := envBool(KeyDocker); present {
		sources = append(sources, DockerSourceValue{Source: DockerSourceDockerEnv, Value: value})
	}
	if value, present := configFileBool(fileValues, KeyDocker); present {
		sources = append(sources, DockerSourceValue{Source: DockerSourceDockerConfig, Value: value})
	}
	return sources
}

// resolveComposeSources snapshots every explicit docker-compose source layer
// present, mirroring resolveDockerSources.
func resolveComposeSources(cmd *cobra.Command, fileValues []map[string]any) []ComposeSourceValue {
	var sources []ComposeSourceValue
	if value, changed := changedFlagBool(cmd, KeyDockerCompose); changed {
		sources = append(sources, ComposeSourceValue{Source: ComposeSourceFlag, Value: value})
	}
	if value, present := envBool(KeyDockerCompose); present {
		sources = append(sources, ComposeSourceValue{Source: ComposeSourceEnv, Value: value})
	}
	if value, present := configFileBool(fileValues, KeyDockerCompose); present {
		sources = append(sources, ComposeSourceValue{Source: ComposeSourceConfig, Value: value})
	}
	return sources
}

// changedFlagBool reports whether the named bool flag was explicitly set on cmd
// and returns its value. viper binds the flag's value but cannot report which
// layer supplied it.
func changedFlagBool(cmd *cobra.Command, name string) (bool, bool) {
	if cmd == nil {
		return false, false
	}
	flag := findFlag(cmd, name)
	if flag == nil || !flag.Changed {
		return false, false
	}
	// An unparsable value resolves as an explicit false, matching ParseBool's
	// error return.
	value, _ := strconv.ParseBool(flag.Value.String())
	return value, true
}

// envBool reports whether the canonical env var for key is set and returns its
// boolean value.
func envBool(key string) (bool, bool) {
	raw := os.Getenv(envVarName(EnvPrefix, key))
	if raw == "" {
		return false, false
	}
	value, _ := strconv.ParseBool(raw)
	return value, true
}

// configFileBool reports whether the merged config-file layers set key and its
// effective boolean value. Only the file layers are consulted, so env and flag
// overrides leave the config snapshot intact.
func configFileBool(fileValues []map[string]any, key string) (bool, bool) {
	config := viper.New()
	for _, values := range fileValues {
		// MergeConfigMap never fails; a nil layer is a no-op and merging
		// normalizes the keys as a layer would.
		_ = config.MergeConfigMap(values)
	}
	if !config.InConfig(key) {
		return false, false
	}
	return config.GetBool(key), true
}

// NewResolverWithConfig builds a Resolver from an explicit Config. It is
// used by callers (notably cmd tests) that need a resolver with known values
// without touching config files or env.
//
//deadcode:ignore reason="construction seam for cmd tests; see doc comment"
func NewResolverWithConfig(cfg Config) *Resolver {
	return &Resolver{cfg: cfg, slug: ""}
}

// LayerSettings is one launcher config file parsed on its own: the resolved
// values the resolver sees, the explicit null leaf paths, and every raw leaf
// the decoded document holds with its lowercased mapping-key path.
type LayerSettings struct {
	Values    map[string]any
	NullPaths []string
	RawLeaves []RawLeaf
}

// RawLeaf is one leaf of a decoded config document: the mapping-key segments
// from the root, lowercased as viper normalizes them, and the leaf's value.
// Keeping the segments separate keeps a literal dotted key ("a.b") distinct
// from a nested path ("a", "b") and retains shadowed leaves in a projection.
type RawLeaf struct {
	KeyPath []string
	Value   any
}

// ParseLayerSettings parses the launcher config file data read from path like
// a merged layer and reports its resolved values, its explicit null paths, and
// every raw leaf of the decoded document. The values come from the same
// unmarked merge the resolver sees, so a literal dotted key does not hide the
// nested value the resolver resolves. Nulls and raw leaves are collected from
// the decoded document and kept apart from the resolved values, so neither can
// overwrite the other in the projection.
func ParseLayerSettings(path string, data []byte) (LayerSettings, error) {
	return parseLayerSettings(path, data, false)
}

// ParseGroupLayerSettings is ParseLayerSettings for a project-group launcher
// config file. It refuses recursively case-colliding sibling keys before any
// merge, because viper normalizes keys case-insensitively and would otherwise
// pick one of them in map-iteration order, so an approval and the resolver
// could see different values in the same bytes.
func ParseGroupLayerSettings(path string, data []byte) (LayerSettings, error) {
	return parseLayerSettings(path, data, true)
}

func parseLayerSettings(path string, data []byte, rejectCaseCollisions bool) (LayerSettings, error) {
	values, err := configdecode.DecodeData(path, "launcher config", data)
	if err != nil {
		return LayerSettings{}, err
	}
	if rejectCaseCollisions {
		if err := rejectCaseCollidingKeys(path, values); err != nil {
			return LayerSettings{}, err
		}
	}
	v := viper.New()
	// MergeConfigMap never fails; merging normalizes the keys as a layer would.
	_ = v.MergeConfigMap(values)
	rawLeaves := collectRawLeaves(values)
	if rejectCaseCollisions {
		if err := validateRawLeafEncoding(path, rawLeaves); err != nil {
			return LayerSettings{}, err
		}
	}
	var nullPaths []string
	for _, leaf := range rawLeaves {
		if leaf.Value == nil {
			nullPaths = append(nullPaths, strings.Join(leaf.KeyPath, "."))
		}
	}
	return LayerSettings{
		Values:    v.AllSettings(),
		NullPaths: sortedUniqueStrings(nullPaths),
		RawLeaves: rawLeaves,
	}, nil
}

// rawMappingEntry is one raw key/value pair of a decoded mapping, with a
// non-string key stringified as viper normalizes it.
type rawMappingEntry struct {
	key   string
	value any
}

// rawMappingEntries returns value's entries when it is a decoded mapping.
func rawMappingEntries(value any) ([]rawMappingEntry, bool) {
	var entries []rawMappingEntry
	switch typed := value.(type) {
	case map[string]any:
		for key, nested := range typed {
			entries = append(entries, rawMappingEntry{key: key, value: nested})
		}
	case map[any]any:
		for key, nested := range typed {
			entries = append(entries, rawMappingEntry{key: fmt.Sprint(key), value: nested})
		}
	default:
		return nil, false
	}
	return entries, true
}

// rejectCaseCollidingKeys refuses a decoded document whose sibling mapping keys
// collide after viper's lowercasing (including stringified non-string keys and
// mappings inside sequences), naming the file and the conflicting keys.
func rejectCaseCollidingKeys(path string, values map[string]any) error {
	return rejectCaseCollidingKeysIn(path, "", values)
}

func rejectCaseCollidingKeysIn(path, prefix string, value any) error {
	if items, ok := value.([]any); ok {
		for _, item := range items {
			if err := rejectCaseCollidingKeysIn(path, prefix, item); err != nil {
				return err
			}
		}
		return nil
	}
	entries, _ := rawMappingEntries(value)
	slices.SortFunc(entries, func(a, b rawMappingEntry) int { return strings.Compare(a.key, b.key) })
	seen := make(map[string]string, len(entries))
	for _, entry := range entries {
		normalized := strings.ToLower(entry.key)
		if previous, exists := seen[normalized]; exists {
			location := ""
			if prefix != "" {
				location = " at " + prefix
			}
			return fmt.Errorf(
				"parse group launcher config %s: keys %q and %q%s both normalize to %q",
				path, previous, entry.key, location, normalized,
			)
		}
		seen[normalized] = entry.key
	}
	for _, entry := range entries {
		normalized := strings.ToLower(entry.key)
		childPrefix := normalized
		if prefix != "" {
			childPrefix = prefix + "." + normalized
		}
		if err := rejectCaseCollidingKeysIn(path, childPrefix, entry.value); err != nil {
			return err
		}
	}
	return nil
}

// validateRawLeafEncoding refuses a group raw leaf the approval projection
// cannot encode unambiguously, such as a non-finite number whose JSON encoding
// fails and would otherwise render as an empty value.
func validateRawLeafEncoding(path string, leaves []RawLeaf) error {
	for _, leaf := range leaves {
		if _, err := json.Marshal(leaf.Value); err != nil {
			return fmt.Errorf(
				"parse group launcher config %s: value at %s cannot be JSON-encoded for group approval: %w",
				path, strings.Join(leaf.KeyPath, "."), err,
			)
		}
	}
	return nil
}

// collectRawLeaves returns every leaf of the decoded document sorted by its
// lowercased key-segment path and value. A non-root empty mapping is a leaf of
// its own with a normalized empty-object value, because viper's settings view
// drops it even though it can replace an inherited value.
func collectRawLeaves(values map[string]any) []RawLeaf {
	var leaves []RawLeaf
	collectRawLeavesAt(nil, values, &leaves)
	slices.SortFunc(leaves, compareRawLeaves)
	return leaves
}

func collectRawLeavesAt(prefix []string, value any, leaves *[]RawLeaf) {
	entries, isMapping := rawMappingEntries(value)
	if !isMapping {
		*leaves = append(*leaves, RawLeaf{KeyPath: prefix, Value: value})
		return
	}
	if len(entries) == 0 {
		if len(prefix) > 0 {
			*leaves = append(*leaves, RawLeaf{KeyPath: prefix, Value: map[string]any{}})
		}
		return
	}
	for _, entry := range entries {
		path := make([]string, len(prefix)+1)
		copy(path, prefix)
		path[len(prefix)] = strings.ToLower(entry.key)
		collectRawLeavesAt(path, entry.value, leaves)
	}
}

func compareRawLeaves(a, b RawLeaf) int {
	if order := slices.Compare(a.KeyPath, b.KeyPath); order != 0 {
		return order
	}
	return strings.Compare(rawLeafValue(a.Value), rawLeafValue(b.Value))
}

func rawLeafValue(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func sortedUniqueStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	slices.Sort(values)
	return slices.Compact(values)
}

// recordMountLayerSources records the config file that supplied each mount
// target in one layer's snapshot, so later layers overwrite earlier sources.
func recordMountLayerSources(sources map[string]string, path string, values map[string]any) {
	rawMounts, _ := values["mounts"].(map[string]any)
	for target := range rawMounts {
		sources[target] = path
	}
}

// assignMountConfigFiles stamps each decoded mount with its declaring config
// file.
func assignMountConfigFiles(decodedMounts mounts.Mounts, sources map[string]string) {
	for target, mount := range decodedMounts {
		mount.ConfigFile = sources[target]
		decodedMounts[target] = mount
	}
}

// mergeDirFile merges dir's launcher config into v and returns that file's own
// settings, with normalized keys, and its path.
func mergeDirFile(v *viper.Viper, dir string) (map[string]any, string, error) {
	path, _, ok, err := configdecode.FindFile(dir)
	if !ok {
		return nil, "", err
	}
	values, err := configdecode.DecodeFile(path, "launcher config")
	if err != nil {
		return nil, "", err
	}
	// Viper keeps the nested maps it merges and a later layer's merge writes
	// into them, so the layer's own values are snapshotted first. The snapshot
	// preserves explicit nulls, which AllSettings drops but a higher layer's
	// null still clears a lower layer's value during the merge.
	own := layerSnapshot(values)
	return own, path, v.MergeConfigMap(values)
}

// layerSnapshot returns a private, key-normalized copy of one decoded config
// layer with explicit null values preserved.
func layerSnapshot(values map[string]any) map[string]any {
	snapshot := make(map[string]any, len(values))
	for key, value := range values {
		snapshot[strings.ToLower(key)] = snapshotValue(value)
	}
	return snapshot
}

func snapshotValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return layerSnapshot(typed)
	case map[any]any:
		snapshot := make(map[string]any, len(typed))
		for key, nested := range typed {
			snapshot[strings.ToLower(fmt.Sprint(key))] = snapshotValue(nested)
		}
		return snapshot
	case []any:
		snapshot := make([]any, len(typed))
		for i, item := range typed {
			snapshot[i] = snapshotValue(item)
		}
		return snapshot
	default:
		return value
	}
}
