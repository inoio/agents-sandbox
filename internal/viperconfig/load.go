package viperconfig

import (
	"fmt"
	"os"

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
// (generic user dir, per-slug user dir when slug is non-empty, project dir,
// env, flags). The file layers are a projection of the config scopes, so the
// order shown to the user and the order actually merged cannot drift.
// NewResolver merges the file layers from this slice.
func ConfigLayers(paths configpaths.ConfigPaths, slug string) []ConfigLayer {
	scopes := configpaths.ConfigScopes(paths, slug)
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
// validating. Config precedence (lowest to highest): generic user dir,
// per-slug user dir (when slug is non-empty), project dir, env, flags. The
// file layers and their order come from ConfigLayers so the merged order
// matches the order ConfigLayers reports. cmd may be nil to skip flag binding.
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

	mountFiles := make(map[string]string)
	for _, layer := range ConfigLayers(paths, slug) {
		// mergeDirFile with an empty path is a no-op, so the env and flag
		// layers need no guard here.
		values, path, err := mergeDirFile(v, layer.Path)
		if err != nil {
			return nil, err
		}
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

	homeLayers, hasHome, err := homeconfig.LoadLayers(
		configpaths.ScopeDirs(configpaths.ConfigScopes(paths, slug)),
	)
	if err != nil {
		return nil, fmt.Errorf("decode launcher config: %w", err)
	}
	cfg.Home = homeLayers
	cfg.hasHome = hasHome
	cfg.ConfigSlug = slug
	cfg.dockerSource = resolveDockerSource(v, cmd)
	return &Resolver{cfg: cfg, slug: slug}, nil
}

// resolveDockerSource reports the highest-precedence explicit docker source
// present: the --docker flag, AGENTS_SANDBOX_DOCKER, or the docker config key.
func resolveDockerSource(v *viper.Viper, cmd *cobra.Command) DockerSource {
	switch {
	case dockerFlagChanged(cmd):
		return DockerSourceDockerFlag
	case os.Getenv(envVarName(EnvPrefix, KeyDocker)) != "":
		return DockerSourceDockerEnv
	case v.InConfig(KeyDocker):
		return DockerSourceDockerConfig
	}
	return DockerSourceNone
}

// dockerFlagChanged reports whether the --docker flag was explicitly set on cmd,
// which viper cannot see because it binds the flag's value only.
func dockerFlagChanged(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	flag := findFlag(cmd, KeyDocker)
	return flag != nil && flag.Changed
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
// a merged layer, and returns the settings it sets (keys lowercased, nested
// maps kept).
func ParseLayerSettings(path string, data []byte) (map[string]any, error) {
	values, err := configdecode.DecodeData(path, "launcher config", data)
	if err != nil {
		return nil, err
	}
	v := viper.New()
	// MergeConfigMap never fails; merging normalizes the keys as a layer would.
	_ = v.MergeConfigMap(values)
	return v.AllSettings(), nil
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
	return values, path, v.MergeConfigMap(values)
}
