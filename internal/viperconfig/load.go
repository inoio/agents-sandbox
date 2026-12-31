package viperconfig

import (
	"cmp"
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
		return nil, fmt.Errorf("decode launcher config: %w", err)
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

	// Home layers stay on the group-free scopes: group home layers are not
	// loaded while the launcher file layers read groups.
	homeLayers, hasHome, err := homeconfig.LoadLayers(
		configpaths.ScopeDirs(configpaths.ConfigScopes(paths, slug)),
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

// ParseLayerSettings parses the launcher config file data read from path like
// a merged layer, and returns the settings it sets (keys normalized, nested
// maps kept, explicit nulls preserved as nil). The values come from the same
// unmarked merge the resolver sees, so a literal dotted null does not hide the
// nested value the resolver resolves. An explicit null with no effective value
// is added at its path; one that conflicts with an effective value or an
// occupied ancestor is kept as a separate literal dotted entry so its clearing
// effect on lower layers stays in the projection.
func ParseLayerSettings(path string, data []byte) (map[string]any, error) {
	values, err := configdecode.DecodeData(path, "launcher config", data)
	if err != nil {
		return nil, err
	}
	nullPaths := nullSettingPaths(values)
	v := viper.New()
	// MergeConfigMap never fails; merging normalizes the keys as a layer would.
	// AllSettings drops nil values, which is the resolver's own view: a null
	// literal key is skipped in favour of a nested value beneath it.
	_ = v.MergeConfigMap(values)
	settings := v.AllSettings()
	for _, nullPath := range nullPaths {
		if _, ok := settingAtPath(settings, nullPath); ok {
			addClearingNullSetting(settings, nullPath)
			continue
		}
		if !addNullSetting(settings, nullPath) {
			settings[strings.Join(nullPath, ".")] = nil
		}
	}
	return settings, nil
}

// nullSettingPaths collects the dotted key paths of explicit null leaves in
// decoded config values. Keys split on dots the way viper's key delimiter does,
// so a literal dotted key and a nested mapping produce the same path. Paths are
// sorted shallow before deep, then lexically, so conflicting ancestor and
// descendant nulls produce one projection shape regardless of map iteration.
func nullSettingPaths(values map[string]any) [][]string {
	var paths [][]string
	collectNullSettingPaths(values, nil, &paths)
	slices.SortFunc(paths, func(a, b []string) int {
		if diff := cmp.Compare(len(a), len(b)); diff != 0 {
			return diff
		}
		return cmp.Compare(strings.Join(a, "."), strings.Join(b, "."))
	})
	return paths
}

func collectNullSettingPaths(values map[string]any, prefix []string, paths *[][]string) {
	for key, value := range values {
		segments := make([]string, 0, len(prefix)+1)
		segments = append(segments, prefix...)
		segments = append(segments, strings.Split(strings.ToLower(key), ".")...)
		switch typed := value.(type) {
		case nil:
			*paths = append(*paths, segments)
		case map[string]any:
			collectNullSettingPaths(typed, segments, paths)
		case map[any]any:
			converted := make(map[string]any, len(typed))
			for childKey, child := range typed {
				converted[fmt.Sprint(childKey)] = child
			}
			collectNullSettingPaths(converted, segments, paths)
		}
	}
}

// settingAtPath returns the effective value at path in the merged settings map
// and whether a non-nil value exists there.
func settingAtPath(settings map[string]any, path []string) (any, bool) {
	var current any = settings
	for _, segment := range path {
		mapping, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		value, exists := mapping[segment]
		if !exists {
			return nil, false
		}
		current = value
	}
	return current, current != nil
}

// addClearingNullSetting records an explicit null beside an effective value at
// the same path as root literal dotted key(s), so both contributions show in
// the projection entries. A single-segment path can conflict with a root
// mapping only through literal descendant keys, so that mapping is flattened to
// free the root key for the null.
func addClearingNullSetting(settings map[string]any, path []string) {
	key := strings.Join(path, ".")
	if mapping, ok := settings[key].(map[string]any); ok {
		delete(settings, key)
		flattenSettingMapping(settings, key, mapping)
	}
	settings[key] = nil
}

// flattenSettingMapping writes mapping's leaves into settings under literal
// dotted keys prefixed with prefix.
func flattenSettingMapping(settings map[string]any, prefix string, mapping map[string]any) {
	for key, value := range mapping {
		path := prefix + "." + key
		if nested, ok := value.(map[string]any); ok {
			flattenSettingMapping(settings, path, nested)
			continue
		}
		settings[path] = value
	}
}

// addNullSetting records nil at path in settings, creating intermediate
// mappings where no existing value occupies the path. It reports false when an
// occupied ancestor or leaf prevents nesting the null, so the caller can keep
// it as a literal dotted entry instead.
func addNullSetting(settings map[string]any, path []string) bool {
	current := settings
	for _, segment := range path[:len(path)-1] {
		next, ok := current[segment].(map[string]any)
		if !ok {
			if _, exists := current[segment]; exists {
				return false
			}
			next = map[string]any{}
			current[segment] = next
		}
		current = next
	}
	last := path[len(path)-1]
	if existing, exists := current[last]; exists {
		return existing == nil
	}
	current[last] = nil
	return true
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
