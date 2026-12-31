package viperconfig

import (
	"fmt"
	"os"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
)

// InterceptOffSource is the one setting that turns TLS interception off for an
// agent: an environment variable, or a key in a launcher config file.
type InterceptOffSource struct {
	EnvVar string
	Key    string
	File   string
}

// FindInterceptOff returns the setting that makes NetworkFor(agentName) resolve
// intercept-tls to off. It reports false, with a source that is not the cause,
// when no setting it finds reads off.
func FindInterceptOff(paths configpaths.ConfigPaths, slug, agentName string) (InterceptOffSource, bool) {
	if envSets(keyNetworkInterceptTLS) {
		envVar := EnvVarNames(keyNetworkInterceptTLS)[0]
		return InterceptOffSource{EnvVar: envVar, Key: "", File: ""}, isInterceptOff(os.Getenv(envVar))
	}
	key := AgentNetworkKey(agentName, agentNetworkInterceptTLS)
	layer, value, found := agentInterceptLayer(paths, slug, key)
	if !found {
		key = keyNetworkInterceptTLS
		layer, value, _, _ = mergedLayerSetting(paths, slug, key)
	}
	return InterceptOffSource{EnvVar: "", Key: key, File: layer.file}, isInterceptOff(value)
}

// agentInterceptLayer returns the layer whose value of agentKey is in effect,
// by the rule of resolveAgentNetworks: a higher layer that sets the shared key
// clears it.
func agentInterceptLayer(paths configpaths.ConfigPaths, slug, agentKey string) (layerSetting, any, bool) {
	var owner layerSetting
	var value any
	found := false
	for _, layer := range readableSettingLayers(paths, slug) {
		settings := normalisedLayer(layer.values)
		if settings.IsSet(keyNetworkInterceptTLS) {
			found = false
		}
		if settings.IsSet(agentKey) {
			owner, value, found = layer, settings.Get(agentKey), true
		}
	}
	return owner, value, found
}

// isInterceptOff reports whether a raw setting reads off; an unset or malformed
// one parses to no mode.
func isInterceptOff(value any) bool {
	mode, _ := network.ParseInterceptMode(fmt.Sprint(value))
	return mode == network.InterceptOff
}
