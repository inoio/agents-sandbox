package viperconfig

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/spf13/viper"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
)

// KeyAgents is the config-file-only section of per-agent settings:
// agents.<agent>.network holds the network settings that apply to that agent's
// sandbox only.
const KeyAgents = "agents"

// Per-agent network settings: the ones a learned network lock writes.
const (
	agentNetworkProfile      = "profile"
	agentNetworkEgressAllow  = "egress-allow"
	agentNetworkInterceptTLS = "intercept-tls"
)

const keyNetworkEgressAllow = "network.egress-allow"

// ParseAgentNetworkKey splits an agents.<agent>.network.<setting> key into the
// agent and the shared network key the setting stands in for, such as
// network.profile; ok is false for any other key.
func ParseAgentNetworkKey(key string) (string, string, bool) {
	parts := strings.Split(key, ".")
	if len(parts) != 4 || parts[0] != KeyAgents || parts[1] == "" || parts[2] != "network" {
		return "", "", false
	}
	return parts[1], "network." + parts[3], true
}

// AgentNetworkKey returns the config key of an agent's network setting, such
// as agents.codex.network.profile.
func AgentNetworkKey(agentName, setting string) string {
	return KeyAgents + "." + agentName + ".network." + setting
}

// agentNetwork is one agent's network settings as resolved across the config
// layers. profiles and interceptTLS hold the value of the highest layer that
// sets the agent's entry; egressAllow is the entries of every layer. A higher
// layer that sets the shared network key clears each of them, so a project's
// network.profile or network.egress-allow still beats a user's per-agent one,
// as it beats a user's shared one.
type agentNetwork struct {
	profiles     []network.Profile
	egressAllow  []string
	interceptTLS network.InterceptMode
}

// resolveAgentNetworks resolves agents.<agent>.network across the decoded
// config files, lowest precedence first. Each layer is normalised as viper
// merges it, so a nested and a dotted key (network.profile: none at the top
// level) count alike. A section for an agent this build does not know, and a
// setting other than profile, egress-allow, and intercept-tls, are ignored:
// learn mode writes the section, so it may name an agent a newer or older
// build has and must not stop every command for the repository.
func resolveAgentNetworks(layers []map[string]any) (map[string]agentNetwork, error) {
	resolved := map[string]agentNetwork{}
	for _, values := range layers {
		layer := normalisedLayer(values)
		sharedProfile := layer.IsSet(keyNetworkProfile)
		sharedAllow := layer.IsSet(keyNetworkEgressAllow)
		sharedIntercept := layer.IsSet(keyNetworkInterceptTLS)
		for name, entry := range resolved {
			if sharedProfile {
				entry.profiles = nil
			}
			if sharedAllow {
				entry.egressAllow = nil
			}
			if sharedIntercept {
				entry.interceptTLS = ""
			}
			resolved[name] = entry
		}
		for _, name := range layerAgentNames(layer) {
			entry, err := mergeAgentNetwork(resolved[name], name, layer)
			if err != nil {
				return nil, err
			}
			resolved[name] = entry
		}
	}
	return resolved, nil
}

// normalisedLayer merges one config file's values into a fresh viper, which
// lowercases the keys and resolves a dotted key to its path.
func normalisedLayer(values map[string]any) *viper.Viper {
	layer := viper.New()
	// MergeConfigMap never fails; merging normalises the keys as a layer would.
	_ = layer.MergeConfigMap(values)
	return layer
}

// layerAgentNames returns the known agents a layer sets an agents.<agent>.network
// setting for.
func layerAgentNames(layer *viper.Viper) []string {
	var names []string
	for _, key := range layer.AllKeys() {
		name, _, isAgentKey := ParseAgentNetworkKey(key)
		if !isAgentKey || !layer.IsSet(key) {
			continue
		}
		if _, known := agent.Lookup(name); known && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// mergeAgentNetwork applies one layer's agents.<name>.network settings over
// the lower layers' entry.
func mergeAgentNetwork(entry agentNetwork, name string, layer *viper.Viper) (agentNetwork, error) {
	if key := AgentNetworkKey(name, agentNetworkProfile); layer.IsSet(key) {
		names, err := profileEntries(layer.Get(key))
		if err == nil {
			entry.profiles, err = network.ParseProfiles(names)
		}
		if err != nil {
			return agentNetwork{}, fmt.Errorf("launcher config %s: %w", key, err)
		}
	}
	if key := AgentNetworkKey(name, agentNetworkEgressAllow); layer.IsSet(key) {
		entries, err := stringListEntries(layer.Get(key), "a list of hosts")
		if err != nil {
			return agentNetwork{}, fmt.Errorf("launcher config %s: %w", key, err)
		}
		entry.egressAllow = append(slices.Clone(entry.egressAllow), entries...)
	}
	if key := AgentNetworkKey(name, agentNetworkInterceptTLS); layer.IsSet(key) {
		mode, err := network.ParseInterceptMode(fmt.Sprint(layer.Get(key)))
		if err != nil {
			return agentNetwork{}, fmt.Errorf("launcher config %s: %w", key, err)
		}
		entry.interceptTLS = mode
	}
	return entry, nil
}

// LayerAgentEgressAllow returns the agents.<agent>.network.egress-allow
// entries the config file in dir itself holds, without the other layers'.
func LayerAgentEgressAllow(dir, agentName string) ([]string, error) {
	path, _, found, err := configdecode.FindFile(dir)
	if !found {
		// gomutants:disable-next-line RETURN_ERROR_NIL reason="FindFile errs only for an approved project config that is gone, and the learn lock reads the per-slug user dir"
		return nil, err
	}
	values, err := configdecode.DecodeFile(path, "launcher config")
	if err != nil {
		return nil, err
	}
	entry, err := mergeAgentNetwork(
		agentNetwork{profiles: nil, egressAllow: nil, interceptTLS: ""},
		agentName,
		normalisedLayer(values),
	)
	return entry.egressAllow, err
}

// NetworkFor returns the network policy agentName's sandbox runs under: the
// shared network settings, with the agent's agents.<agent>.network profile and
// intercept-tls in their place and its egress-allow entries added. An
// environment variable that sets the shared key still wins, as it wins over
// every config file.
func (c *Config) NetworkFor(agentName string) network.Policy {
	policy := c.Network
	entry := c.agentNetworks[agentName]
	if entry.profiles != nil && !envSets(keyNetworkProfile) {
		policy.Profiles = slices.Clone(entry.profiles)
	}
	if entry.interceptTLS != "" && !envSets(keyNetworkInterceptTLS) {
		policy.InterceptTLS = entry.interceptTLS
	}
	policy.EgressAllow = slices.Concat(policy.EgressAllow, entry.egressAllow)
	return policy
}

// AgentNetworkOverride returns the profile and egress-allow entries agentName's
// own section sets after the layer rules, nil where it sets none.
func (c *Config) AgentNetworkOverride(agentName string) ([]network.Profile, []string) {
	entry := c.agentNetworks[agentName]
	return slices.Clone(entry.profiles), slices.Clone(entry.egressAllow)
}

// LayerSets reports whether dir's config file sets key, its keys normalised the
// way the agents.<agent>.network resolution reads each layer, so a dotted key
// counts like a nested one. A file that cannot be found or read sets nothing.
func LayerSets(dir, key string) bool {
	path, _, found, _ := configdecode.FindFile(dir)
	// gomutants:disable-next-line BRANCH_IF reason="decoding the empty path of a missing file fails, which also returns false"
	if !found {
		return false
	}
	values, err := configdecode.DecodeFile(path, "launcher config")
	// gomutants:disable-next-line BRANCH_IF reason="a failed decode returns no values, which set no key"
	if err != nil {
		return false
	}
	return normalisedLayer(values).IsSet(key)
}

// NetworkAgents returns the agents an agents.<agent>.network section names,
// sorted.
func (c *Config) NetworkAgents() []string {
	return slices.Sorted(maps.Keys(c.agentNetworks))
}

// envSets reports whether an environment variable sets key.
func envSets(key string) bool {
	return slices.ContainsFunc(EnvVarNames(key), func(name string) bool { return os.Getenv(name) != "" })
}
