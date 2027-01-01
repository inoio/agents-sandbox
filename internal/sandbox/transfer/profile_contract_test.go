package transfer

import (
	"path"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
)

// TestOpencode2PolicyAndProfileSupportTheSameFiles pins that the policy and the
// profile read one file set: every file the policy copies is one the profile's
// merged config supersedes, and a config name the profile does not copy is
// outside the unit rather than silently half-supported.
func TestOpencode2PolicyAndProfileSupportTheSameFiles(t *testing.T) {
	t.Parallel()
	profile, ok := agent.Lookup("opencode2")
	require.True(t, ok)
	_, ok = profile.(agent.ConfigMerger)
	require.True(t, ok)
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)

	unit, ok := agent.ConfigUnitOf(profile)
	require.True(t, ok)
	require.Equal(t, unit.HomePaths(), policy.UnitFiles())
	require.Equal(t, unit.ManagedPath(), policy.ManagedFile())
	require.True(t, policy.FileSupported(policy.ManagedFile()))
	// config.json is the v1 name opencode2 no longer reads: it is outside the
	// unit, so the transfer never reads or copies it.
	require.False(t, policy.FileSupported(path.Join(unit.Dir, "config.json")))
	require.False(t, policy.UnitMember(path.Join(unit.Dir, "config.json")))

	// The names the profile accepts beyond the unit stay outside it.
	for _, name := range []string{"opencode.json5", "opencode.yaml", "opencode.yml"} {
		require.False(t, policy.UnitMember(path.Join(".config/opencode", name)), name)
	}
}

func TestConfigUnitOfStopsForAnAgentWithoutAUnit(t *testing.T) {
	t.Parallel()

	require.PanicsWithValue(
		t,
		"transfer: no agent profile named no-such-agent",
		func() { configUnitOf("no-such-agent") },
	)
	require.PanicsWithValue(t, "transfer: agent goose declares no config unit",
		func() { configUnitOf("goose") }, "a profile that declares no unit")
}

// TestPiPolicyAndProfileSupportTheSameFiles pins that the pi policy and the
// profile read one file set: every file the policy copies is one the profile's
// merged config supersedes, and the files pi reads beside settings.json are
// outside the unit until their reviewed rows land.
func TestPiPolicyAndProfileSupportTheSameFiles(t *testing.T) {
	t.Parallel()
	profile, ok := agent.Lookup("pi")
	require.True(t, ok)
	policy, ok := PolicyFor("pi")
	require.True(t, ok)

	unit, ok := agent.ConfigUnitOf(profile)
	require.True(t, ok)
	for _, home := range unit.HomePaths() {
		require.True(t, policy.FileSupported(home), home)
		require.True(t, policy.UnitMember(home), home)
	}
	require.True(t, policy.FileSupported(unit.ManagedPath()))
	// models.json and mcp.json join the unit in a later PR: before that, the
	// policy never reads or copies them, and one the profile names outside the
	// unit stays outside it.
	for _, name := range []string{"models.json", "mcp.json", "auth.json", "keybindings.json"} {
		require.False(t, policy.FileSupported(path.Join(unit.Dir, name)), name)
		require.False(t, policy.UnitMember(path.Join(unit.Dir, name)), name)
	}
	// The seed is the policy's only direction until the reviewed save lands.
	_, writeBack := WriteBackPolicyFor("pi")
	require.False(t, writeBack, "pi declares no write-back policy")
}
