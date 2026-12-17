package viperconfig

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

const agentTestSlug = "widget"

// unsetNetworkEnv keeps the developer's or CI's network environment out of a
// resolution.
func unsetNetworkEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{keyNetworkProfile, keyNetworkInterceptTLS, "network.egress-allow"} {
		for _, name := range EnvVarNames(key) {
			testutil.UnsetEnv(t, name)
		}
	}
}

func agentLock(profile string, hosts ...string) map[string]any {
	return map[string]any{"network": map[string]any{"profile": profile, "egress-allow": hosts}}
}

func resolveFor(t *testing.T, agentName string) network.Policy {
	t.Helper()
	r, err := NewResolver(nil, configpaths.Get(), agentTestSlug)
	require.NoError(t, err)
	return r.Config().NetworkFor(agentName)
}

// TestNetworkForAppliesOnlyTheAgentsLock: an agent's lock applies to its own
// sandbox; another agent keeps the shared policy.
func TestNetworkForAppliesOnlyTheAgentsLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetNetworkEnv(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserSlugConfigDir(agentTestSlug), "config.yaml", map[string]any{
		"network": map[string]any{"egress-allow": []string{"github.com"}},
		KeyAgents: map[string]any{
			"claude-code": map[string]any{"network": map[string]any{
				"profile": "none", "egress-allow": []string{"api.anthropic.com"}, "intercept-tls": "on",
			}},
		},
	})

	claude := resolveFor(t, "claude-code")
	require.Equal(t, []network.Profile{network.ProfileNone}, claude.Profiles)
	require.Equal(t, []string{"github.com", "api.anthropic.com"}, claude.EgressAllow)
	require.Equal(t, network.InterceptOn, claude.InterceptTLS)

	codex := resolveFor(t, "codex")
	require.Empty(t, codex.Profiles, "codex keeps the shared (default) profile")
	require.Equal(t, []string{"github.com"}, codex.EgressAllow)
}

// TestNetworkForKeepsTheProjectsSharedProfile: a higher layer's shared
// network.profile beats a lower layer's per-agent one, so the project scope
// still wins over the user's per-slug config.
func TestNetworkForKeepsTheProjectsSharedProfile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetNetworkEnv(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserSlugConfigDir(agentTestSlug), "config.yaml", map[string]any{
		KeyAgents: map[string]any{"codex": agentLock("none", "chatgpt.com")},
	})
	testutil.WriteYAML(t, cp.ProjectConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{"profile": "public"},
	})

	codex := resolveFor(t, "codex")

	require.Equal(t, []network.Profile{network.ProfilePublic}, codex.Profiles)
	require.Equal(t, []string{"chatgpt.com"}, codex.EgressAllow, "allow entries add up across layers")
}

// TestNetworkForKeepsTheProjectsSharedAllowList: a higher layer's shared
// network.egress-allow replaces a lower layer's per-agent entries, as it
// replaces a lower layer's shared list, so a user's config cannot widen a
// project's allow list.
func TestNetworkForKeepsTheProjectsSharedAllowList(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetNetworkEnv(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserSlugConfigDir(agentTestSlug), "config.yaml", map[string]any{
		KeyAgents: map[string]any{"codex": agentLock("none", "chatgpt.com")},
	})
	testutil.WriteYAML(t, cp.ProjectConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{"egress-allow": []string{"github.com"}},
	})

	codex := resolveFor(t, "codex")

	require.Equal(t, []network.Profile{network.ProfileNone}, codex.Profiles)
	require.Equal(t, []string{"github.com"}, codex.EgressAllow)
}

// TestAgentNetworkOverrideReturnsTheSectionsOwnValues: the override is what
// the agent's section sets after the layer rules, not the merged policy.
func TestAgentNetworkOverrideReturnsTheSectionsOwnValues(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetNetworkEnv(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{"egress-allow": []string{"github.com"}},
		KeyAgents: map[string]any{"codex": agentLock("public", "chatgpt.com")},
	})
	r, err := NewResolver(nil, configpaths.Get(), "")
	require.NoError(t, err)

	profiles, egressAllow := r.Config().AgentNetworkOverride("codex")
	require.Equal(t, []network.Profile{network.ProfilePublic}, profiles)
	require.Equal(t, []string{"chatgpt.com"}, egressAllow)

	profiles, egressAllow = r.Config().AgentNetworkOverride("pi")
	require.Nil(t, profiles)
	require.Nil(t, egressAllow)
}

// TestNetworkForPrefersTheAgentsEntryInTheSameLayer: within one file the
// agent's setting is the more specific one.
func TestNetworkForPrefersTheAgentsEntryInTheSameLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetNetworkEnv(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{"profile": "public"},
		KeyAgents: map[string]any{"codex": agentLock("none", "chatgpt.com")},
	})

	require.Equal(t, []network.Profile{network.ProfileNone}, resolveFor(t, "codex").Profiles)
}

// TestNetworkForLetsTheEnvironmentWin: an environment variable beats every
// config file, the agent's section included.
func TestNetworkForLetsTheEnvironmentWin(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetNetworkEnv(t)
	t.Setenv(EnvVarNames(keyNetworkProfile)[0], "private")
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserSlugConfigDir(agentTestSlug), "config.yaml", map[string]any{
		KeyAgents: map[string]any{"codex": agentLock("none", "chatgpt.com")},
	})

	require.Equal(t, []network.Profile{network.ProfilePrivate}, resolveFor(t, "codex").Profiles)
}

func TestResolverRejectsAnInvalidAgentNetwork(t *testing.T) {
	for _, test := range []struct {
		name    string
		section any
		wantErr string
	}{
		{name: "an unknown profile", section: agentLock("closed"), wantErr: "agents.codex.network.profile"},
		{
			name:    "an unknown interception mode",
			section: map[string]any{"network": map[string]any{"intercept-tls": "sometimes"}},
			wantErr: "agents.codex.network.intercept-tls",
		},
		{
			name:    "a non-list allow entry",
			section: map[string]any{"network": map[string]any{"egress-allow": 3}},
			wantErr: "agents.codex.network.egress-allow",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			unsetNetworkEnv(t)
			testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
				KeyAgents: map[string]any{"codex": test.section},
			})

			_, err := NewResolver(nil, configpaths.Get(), "")

			require.ErrorContains(t, err, test.wantErr)
			require.Error(t, errors.Unwrap(err), "the setting's own error stays inspectable")
		})
	}
}

// TestResolverIgnoresASectionItCannotApply: learn writes the section, so an
// agent this build does not know, or a setting it does not support, must not
// stop every command for the repository.
func TestResolverIgnoresASectionItCannotApply(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetNetworkEnv(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		KeyAgents: map[string]any{
			"agent-from-a-newer-build": agentLock("none", "x.example"),
			"codex":                    map[string]any{"network": map[string]any{"egress-deny": []string{"y.example"}}},
			"pi":                       "none",
			"":                         agentLock("public"),
		},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")

	require.NoError(t, err)
	require.Equal(t, r.Config().Network, r.Config().NetworkFor("codex"))
	require.NotContains(t, r.Config().NetworkAgents(), "", "an empty name is no agent")
}

// TestNetworkForReadsDottedKeys: viper reads a dotted top-level key as its
// path, so the precedence rule must too.
func TestNetworkForReadsDottedKeys(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetNetworkEnv(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserSlugConfigDir(agentTestSlug), "config.yaml", map[string]any{
		"agents.codex.network.profile":      "none",
		"agents.codex.network.egress-allow": []string{"chatgpt.com"},
		"agents.pi.network.profile":         "none",
	})
	testutil.WriteYAML(t, cp.ProjectConfigDir(), "config.yaml", map[string]any{"network.profile": "public"})

	codex := resolveFor(t, "codex")
	require.Equal(t, []network.Profile{network.ProfilePublic}, codex.Profiles,
		"the project's dotted network.profile beats the per-slug agent profile")
	require.Equal(t, []string{"chatgpt.com"}, codex.EgressAllow)
}

func TestLayerAgentEgressAllowReadsOneFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetNetworkEnv(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{
		KeyAgents: map[string]any{"codex": agentLock("none", "generic.example")},
	})
	testutil.WriteYAML(t, cp.UserSlugConfigDir(agentTestSlug), "config.yaml", map[string]any{
		KeyAgents: map[string]any{"codex": agentLock("none", "slug.example")},
	})

	entries, err := LayerAgentEgressAllow(cp.UserSlugConfigDir(agentTestSlug), "codex")
	require.NoError(t, err)
	require.Equal(t, []string{"slug.example"}, entries)

	missing, err := LayerAgentEgressAllow(t.TempDir(), "codex")
	require.NoError(t, err)
	require.Empty(t, missing)
}

func TestAgentNetworkKey(t *testing.T) {
	require.Equal(t, "agents.codex.network.profile", AgentNetworkKey("codex", "profile"))
}

func TestParseAgentNetworkKey(t *testing.T) {
	agentName, sharedKey, ok := ParseAgentNetworkKey("agents.codex.network.egress-allow")
	require.True(t, ok)
	require.Equal(t, "codex", agentName)
	require.Equal(t, "network.egress-allow", sharedKey)

	for _, key := range []string{
		"network.profile", "agents.codex.env.FOO", "agents.codex.network", "agents.codex.network.proxy.url",
		"network.codex.network.profile", "agents.codex.env.profile", "agents..network.profile",
	} {
		_, _, ok := ParseAgentNetworkKey(key)
		require.False(t, ok, key)
	}
}

// TestNetworkForResolvesInterceptionPerLayer: the agent's intercept-tls
// replaces the shared one in its layer, a higher layer's shared intercept-tls
// clears it, and an agent section without one keeps the shared value.
func TestNetworkForResolvesInterceptionPerLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetNetworkEnv(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{
		KeyAgents: map[string]any{
			"codex": map[string]any{"network": map[string]any{"intercept-tls": "on"}},
			"pi":    map[string]any{"network": map[string]any{"intercept-tls": "on"}},
		},
	})
	testutil.WriteYAML(t, cp.UserSlugConfigDir(agentTestSlug), "config.yaml", map[string]any{
		"network": map[string]any{"intercept-tls": "off"},
		KeyAgents: map[string]any{
			"pi":          map[string]any{"network": map[string]any{"intercept-tls": "on"}},
			"claude-code": agentLock("none", "api.anthropic.com"),
		},
	})

	require.Equal(t, network.InterceptOff, resolveFor(t, "codex").InterceptTLS,
		"the per-slug shared value clears the generic agent value")
	require.Equal(t, network.InterceptOn, resolveFor(t, "pi").InterceptTLS, "the same layer's agent value wins")
	require.Equal(t, network.InterceptOff, resolveFor(t, "claude-code").InterceptTLS,
		"a section without intercept-tls keeps the shared value")

	t.Setenv(EnvVarNames(keyNetworkInterceptTLS)[0], "auto")
	require.Equal(t, network.InterceptAuto, resolveFor(t, "pi").InterceptTLS, "the environment wins")
}

func TestNetworkAgentsListsTheSectionsSorted(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetNetworkEnv(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"memory": "4GiB",
		KeyAgents: map[string]any{
			"pi":            agentLock("none"),
			"codex":         agentLock("none"),
			"unknown-agent": agentLock("none"),
		},
	})
	r, err := NewResolver(nil, configpaths.Get(), "")
	require.NoError(t, err)

	require.Equal(t, []string{"codex", "pi"}, r.Config().NetworkAgents())
}

func TestLayerAgentEgressAllowReportsAFileItCannotRead(t *testing.T) {
	for _, test := range []struct {
		name    string
		content string
		wantErr string
	}{
		{name: "invalid YAML", content: "agents: [unclosed\n", wantErr: "invalid YAML"},
		{
			name:    "a malformed allow list",
			content: "agents:\n  codex:\n    network:\n      egress-allow: 3\n",
			wantErr: "agents.codex.network.egress-allow",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(test.content), 0o600))

			entries, err := LayerAgentEgressAllow(dir, "codex")

			require.ErrorContains(t, err, test.wantErr)
			require.Empty(t, entries)
		})
	}
}

// TestNetworkForUnionsTheAgentsListsOfEveryLayer: each layer keeps its own
// entries, so the generic and per-slug lists add up rather than one replacing
// the other through a map the merge shares.
func TestNetworkForUnionsTheAgentsListsOfEveryLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetNetworkEnv(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{
		KeyAgents: map[string]any{"codex": agentLock("none", "generic.example")},
	})
	testutil.WriteYAML(t, cp.UserSlugConfigDir(agentTestSlug), "config.yaml", map[string]any{
		KeyAgents: map[string]any{"codex": agentLock("none", "slug.example")},
	})

	require.ElementsMatch(t, []string{"generic.example", "slug.example"}, resolveFor(t, "codex").EgressAllow)
}

// TestLayerSetsReadsOneFileNormalised: a dotted key counts like a nested one,
// and a file that is missing or unreadable sets nothing.
func TestLayerSetsReadsOneFileNormalised(t *testing.T) {
	dotted := t.TempDir()
	testutil.WriteFile(t, dotted, "config.yaml", "agents.codex.network.profile: none\n")
	unreadable := t.TempDir()
	testutil.WriteFile(t, unreadable, "config.yaml", "agents: [unclosed\n")

	require.True(t, LayerSets(dotted, "agents.codex.network.profile"))
	require.False(t, LayerSets(dotted, "agents.codex.network.egress-allow"))
	require.False(t, LayerSets(unreadable, "agents.codex.network.profile"))
	require.False(t, LayerSets(t.TempDir(), "agents.codex.network.profile"))
}

// TestLayerAgentNamesSkipsUnsetKeys pins that a known agent key present in the
// layer's flattened key set but holding null is not treated as a configured
// agent, while a sibling agent with a set key is still returned.
func TestLayerAgentNamesSkipsUnsetKeys(t *testing.T) {
	layer := normalisedLayer(map[string]any{
		KeyAgents: map[string]any{
			"codex": map[string]any{"network": map[string]any{"profile": nil}},
			"pi":    agentLock("none"),
		},
	})
	require.Contains(t, layer.AllKeys(), "agents.codex.network.profile")
	require.False(t, layer.IsSet("agents.codex.network.profile"))

	names := layerAgentNames(layer)
	require.NotContains(t, names, "codex")
	require.Contains(t, names, "pi")
}
