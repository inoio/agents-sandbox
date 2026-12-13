package firstrun

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// opencode2HostConfigPath is the opencode2 host config the strict-transfer
// seed tests write: opencode2's config.json is inspect-only, so a seedable
// member is opencode.json or opencode.jsonc.
const opencode2HostConfigPath = ".config/opencode/opencode.jsonc"

// opencode2SeedFacts builds the facts that name one opencode2 host config.
func opencode2SeedFacts(hostHome string, rel ...string) Facts {
	facts := Facts{Agent: "opencode2", Slug: "widget-abc"}
	for _, path := range rel {
		facts.HostFiles = append(facts.HostFiles, filepath.Join(hostHome, path))
	}
	return facts
}

// opencode2ProviderConfig is the reviewed provider-plus-permission shape the
// seed transfers whole: a static credential and an ordered permission rule.
const opencode2ProviderConfig = `{
  "$schema": "https://opencode.ai/config.json",
  "provider": {
    "provider": {
      "options": {
        "apiKey": "sk-seed-value",
        "baseURL": "https://api.provider.example/v1"
      }
    }
  },
  "permission": {
    "bash": {
      "git status": "allow",
      "git push": "ask"
    }
  }
}`

// opencode2ProviderWithKey is opencode2ProviderConfig with a different literal
// under the same derived env-var name.
func opencode2ProviderWithKey(key string) string {
	return strings.Replace(opencode2ProviderConfig, "sk-seed-value", key, 1)
}

// readSeedSecrets parses the per-slug env.secret.yaml through the loader the VM
// build uses, so the assertion is on the written secret, not a byte string.
func readSeedSecrets(t *testing.T, slugDir string) map[string]envsecret.SecretSpec {
	t.Helper()
	path := filepath.Join(slugDir, "env.secret.yaml")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	ui := termiotest.NewTestMock(t)
	return envsecret.ParseSecretSpecYAMLData(path, data, &ui)
}

// readSlugFile reads a file under the per-slug agent config dir, failing the
// test if it is absent.
func readSlugFile(t *testing.T, slugDir, agentDir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(slugDir, agentDir, name))
	require.NoError(t, err)
	return string(data)
}

// TestSeedTransfersTheOpencode2Unit pins the core strict-transfer contract: an
// opencode2 unit installs whole, its provider literal becomes the derived
// placeholder, its permission rule stays in source order, and the literal lands
// only in env.secret.yaml.
func TestSeedTransfersTheOpencode2Unit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)

	result, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath), paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 1, result.Secrets)
	slugDir := paths.UserSlugConfigDir("widget-abc")
	copied := readSlugFile(t, slugDir, "opencode2", "opencode.jsonc")
	require.Contains(t, copied, "${PROVIDER_API_KEY}")
	require.NotContains(t, copied, "sk-seed-value")
	require.Less(t, strings.Index(copied, `"git status"`), strings.Index(copied, `"git push"`),
		"the permission rule keeps source order")
	require.Equal(t, envsecret.SecretSpec{
		Value:       "sk-seed-value",
		Hosts:       []string{"api.provider.example"},
		Placeholder: "${PROVIDER_API_KEY}",
	}, readSeedSecrets(t, slugDir)["PROVIDER_API_KEY"])
}

// TestSeedRefusesTheWholeUnit pins unit completeness: one unparseable member
// leaves every member uninstalled, and the error names the refused file.
func TestSeedRefusesTheWholeUnit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.json",
		`{"permission":{},"permission":{}}`)
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"permission":{"bash":"allow"}}`)

	_, err := SeedFromHost(opencode2SeedFacts(hostHome, ".config/opencode/opencode.json", opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Error(t, err)
	require.Contains(t, err.Error(), "opencode.json")
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.json"))
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
}

// TestSeedRefusesTheWholeUnitForConfigJSONWithAFixedGroup pins O3: the
// inspect-only member refuses the whole unit when it holds a fixed group, so
// neither it nor the seedable sibling installs.
func TestSeedRefusesTheWholeUnitForConfigJSONWithAFixedGroup(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/config.json",
		`{"permissions":[{"action":"bash","resource":"*","effect":"allow"}]}`)
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"permission":{"bash":"allow"}}`)

	_, err := SeedFromHost(opencode2SeedFacts(hostHome, ".config/opencode/config.json", opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Error(t, err)
	require.Contains(t, err.Error(), "config.json")
	require.Contains(t, err.Error(), "fixed settings")
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "config.json"))
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
}

// TestSeedSkipsABenignConfigJSON pins the inspect-only exception: a config.json
// with no fixed group is reported as inspected-but-not-seeded while the
// seedable sibling installs.
func TestSeedSkipsABenignConfigJSON(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	configPath := filepath.Join(hostHome, ".config/opencode/config.json")
	writeHostFile(t, hostHome, ".config/opencode/config.json", `{"$schema":"https://opencode.ai/config.json"}`)
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"permission":{"bash":"allow"}}`)

	result, err := SeedFromHost(opencode2SeedFacts(hostHome, ".config/opencode/config.json", opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, []string{configPath}, result.InspectedOnly)
	require.FileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "opencode.jsonc"))
	require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "config.json"))
}

// TestSeedReportsAnUnsupportedJSON5Sibling pins that a probe-set file outside
// the unit is reported unsupported-file and is not a member: the unit installs.
func TestSeedReportsAnUnsupportedJSON5Sibling(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.json5", `{"permission":{"bash":"allow"}}`)
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"permission":{"bash":"allow"}}`)

	result, err := SeedFromHost(
		opencode2SeedFacts(hostHome, ".config/opencode/opencode.json5", opencode2HostConfigPath),
		paths,
		hostHome,
		SeedOptions{},
	)

	require.Error(t, err, "the json5 sibling is reported")
	require.Contains(t, err.Error(), "opencode.json5")
	require.FileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "opencode.jsonc"))
	require.Zero(t, result.Secrets)
}

// TestSeedRefusesAV1V2PairSplitAcrossTheUnit pins the cross-file spelling
// check: the v1 and v2 spellings of one pair in different members refuse the
// unit as an ambiguous document.
func TestSeedRefusesAV1V2PairSplitAcrossTheUnit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.json", `{"permission":{"bash":"allow"}}`)
	writeHostFile(t, hostHome, opencode2HostConfigPath,
		`{"permissions":[{"action":"bash","resource":"*","effect":"allow"}]}`)

	_, err := SeedFromHost(opencode2SeedFacts(hostHome, ".config/opencode/opencode.json", opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Error(t, err)
	require.Contains(t, err.Error(), "ambiguous")
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.json"))
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
}

// TestSeedRefusesAV1V2PairSplitAcrossAnAgent pins the structural-parent scan:
// one agent's v1 permission in one member and its v2 permission in the other
// refuse the unit as an ambiguous document.
func TestSeedRefusesAV1V2PairSplitAcrossAnAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, secondOpencode2ConfigPath,
		`{"agent":{"build":{"permission":{"bash":"allow"}}}}`)
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"agent":{"build":{"permissions":[]}}}`)

	_, err := SeedFromHost(opencode2SeedFacts(hostHome, secondOpencode2ConfigPath, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Error(t, err)
	require.Contains(t, err.Error(), "ambiguous")
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.json"))
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
}

// TestSeedAcceptsTheSameSpellingInBothMembers pins that only a split pair is
// ambiguous: the same spelling at the same parent in two files is one setting.
func TestSeedAcceptsTheSameSpellingInBothMembers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, secondOpencode2ConfigPath, `{"permission":{"bash":"allow"}}`)
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"permission":{"edit":"ask"}}`)

	_, err := SeedFromHost(opencode2SeedFacts(hostHome, secondOpencode2ConfigPath, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.FileExists(t, filepath.Join(slugDir, "opencode2", "opencode.json"))
	require.FileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
}

// TestSeedAcceptsAPairSpellingAsAProviderModelID pins that the cross-file scan
// is structural: a provider or model id named like a pair member is not a pair.
func TestSeedAcceptsAPairSpellingAsAProviderModelID(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, secondOpencode2ConfigPath,
		`{"provider":{"acme":{"models":{"snapshot":{}}}}}`)
	writeHostFile(t, hostHome, opencode2HostConfigPath,
		`{"provider":{"acme":{"models":{"snapshot":{}}}}}`)

	_, err := SeedFromHost(opencode2SeedFacts(hostHome, secondOpencode2ConfigPath, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.NoError(t, err)
}

// TestSeedRendersASameFilePairOnce pins that a member whose own walk refused
// both spellings is not reported again as a cross-file conflict.
func TestSeedRendersASameFilePairOnce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, secondOpencode2ConfigPath, `{"permission":{},"permissions":[]}`)
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"permission":{"bash":"allow"}}`)

	_, err := SeedFromHost(opencode2SeedFacts(hostHome, secondOpencode2ConfigPath, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Error(t, err)
	require.Equal(t, 1, strings.Count(err.Error(), "ambiguous"), "one refusal renders once: %v", err)
}

// TestSeedOffersNothingWhenAFixedSiblingRefusesTheUnit pins the offer gate: an
// unsupported-path member is not offered when an inspect-only sibling holds a
// fixed group, and no pattern is appended.
func TestSeedOffersNothingWhenAFixedSiblingRefusesTheUnit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/config.json",
		`{"permissions":[{"action":"bash","resource":"*","effect":"allow"}]}`)
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"mcp":{"srv":{}}}`)
	offered := false

	_, err := SeedFromHost(
		opencode2SeedFacts(hostHome, ".config/opencode/config.json", opencode2HostConfigPath),
		paths,
		hostHome,
		SeedOptions{Declare: func(DeclareOffer) ([]string, bool) {
			offered = true
			return []string{"0"}, true
		}},
	)

	require.Error(t, err)
	require.False(t, offered, "a refused unit never offers")
	require.Empty(t, learnpatterns.Load(paths, "widget-abc", "opencode2").Patterns)
}

// TestSeedOffersNothingWhenAMemberCouldNotBeRead pins the read-failure gate: an
// unreadable unit member suppresses the offer even when a sibling is declarable
// and no other member blocks it.
func TestSeedOffersNothingWhenAMemberCouldNotBeRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"mcp":{"srv":{}}}`)
	writeHostFile(t, hostHome, secondOpencode2ConfigPath, `{"mcp":{"other":{}}}`)
	require.NoError(t, os.Chmod(filepath.Join(hostHome, secondOpencode2ConfigPath), 0o000))
	offered := false

	_, err := SeedFromHost(
		opencode2SeedFacts(hostHome, opencode2HostConfigPath, secondOpencode2ConfigPath),
		paths,
		hostHome,
		SeedOptions{Declare: func(DeclareOffer) ([]string, bool) {
			offered = true
			return []string{"0"}, true
		}},
	)

	require.Error(t, err)
	require.False(t, offered, "a member that could not be read suppresses the offer")
	require.Empty(t, learnpatterns.Load(paths, "widget-abc", "opencode2").Patterns)
}

// TestSeedOffersASharedPathOnce pins the per-round recompute: two declarable
// members sharing one decoded path offer it once, because the first acceptance
// appends the pattern that covers the second member's copy. The second member's
// deeper child is its own entry and still offered.
func TestSeedOffersASharedPathOnce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, secondOpencode2ConfigPath, `{"mcp":{"srv":{}}}`)
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"mcp":{"srv":{"enabled":true}}}`)
	var offered [][2]string

	result, err := SeedFromHost(
		opencode2SeedFacts(hostHome, secondOpencode2ConfigPath, opencode2HostConfigPath),
		paths,
		hostHome,
		SeedOptions{Declare: func(offer DeclareOffer) ([]string, bool) {
			offered = append(offered, [2]string{filepath.Base(offer.HostPath), strings.Join(offer.Paths[0], ".")})
			return []string{"0"}, true
		}},
	)

	require.NoError(t, err)
	require.Equal(t, [][2]string{
		{"opencode.json", "mcp.<key 1>"},
		{"opencode.jsonc", "mcp.<key 1>.enabled"},
	}, offered, "the shared mcp entry is offered once; the deeper child is its own entry")
	require.Len(t, learnpatterns.Load(paths, "widget-abc", "opencode2").Patterns, 2)
	require.Contains(t, strings.Join(result.Diagnostics, "\n"), "user-approved path")
}

// TestSeedDoesNotOfferAMemberAdmissionRefuses pins the admission gate: a
// member whose credential another unit member claims differently is never
// installable, so the offer never runs and no pattern is appended for it.
func TestSeedDoesNotOfferAMemberAdmissionRefuses(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, secondOpencode2ConfigPath, `{"mcp":{"srv":{}},`+opencode2ProviderConfig[1:])
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"mcp":{"srv":{}},`+opencode2ProviderWithKey("sk-other")[1:])
	offered := false

	_, err := SeedFromHost(
		opencode2SeedFacts(hostHome, secondOpencode2ConfigPath, opencode2HostConfigPath),
		paths,
		hostHome,
		SeedOptions{Declare: func(DeclareOffer) ([]string, bool) {
			offered = true
			return []string{"0"}, true
		}},
	)

	require.Error(t, err)
	require.False(t, offered, "a member admission would refuse is never offered")
	require.Empty(t, learnpatterns.Load(paths, "widget-abc", "opencode2").Patterns)
}

// TestRefusedUnitLeavesAnOlderManagedCopyByteUnchanged pins that a refused unit
// neither replaces nor partially rewrites a managed copy an earlier run wrote.
func TestRefusedUnitLeavesAnOlderManagedCopyByteUnchanged(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/config.json",
		`{"permissions":[{"action":"bash","resource":"*","effect":"allow"}]}`)
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"permission":{"bash":"allow"}}`)
	agentDir := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2")
	require.NoError(t, os.MkdirAll(agentDir, 0o700))
	older := []byte("{\"older\":true}\n")
	require.NoError(t, os.WriteFile(filepath.Join(agentDir, "opencode.jsonc"), older, 0o600))

	_, err := SeedFromHost(
		opencode2SeedFacts(hostHome, ".config/opencode/config.json", opencode2HostConfigPath),
		paths,
		hostHome,
		SeedOptions{},
	)

	require.Error(t, err)
	unchanged, readErr := os.ReadFile(filepath.Join(agentDir, "opencode.jsonc"))
	require.NoError(t, readErr)
	require.Equal(t, older, unchanged, "the refused unit leaves the older managed copy untouched")
}

// TestSeedRequiresAPreexistingReferenceDeclaration pins the dependency rule: a
// pre-existing reference needs a compatible user-scope declaration like an
// introduced one, and a satisfied reference writes no new secret.
func TestSeedRequiresAPreexistingReferenceDeclaration(t *testing.T) {
	configReference := `{"provider":{"openai":{"options":{"apiKey":"${EXISTING}",` +
		`"baseURL":"https://api.openai.com/v1"}}}}`

	t.Run("without a declaration", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, opencode2HostConfigPath, configReference)

		_, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath), paths, hostHome, SeedOptions{})

		require.Error(t, err)
		require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "opencode.jsonc"))
	})

	t.Run("with a compatible declaration", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, opencode2HostConfigPath, configReference)
		require.NoError(t, envsecret.WriteSecretSpec(paths.UserConfigDir(), "EXISTING", envsecret.SecretSpec{
			Value: "sk-existing", Hosts: []string{"api.openai.com"}, Placeholder: "${EXISTING}",
		}))
		before, err := os.ReadFile(filepath.Join(paths.UserConfigDir(), "env.secret.yaml"))
		require.NoError(t, err)

		result, err := SeedFromHost(
			opencode2SeedFacts(hostHome, opencode2HostConfigPath),
			paths,
			hostHome,
			SeedOptions{},
		)

		require.NoError(t, err)
		require.Zero(t, result.Secrets)
		require.FileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "opencode.jsonc"))
		after, err := os.ReadFile(filepath.Join(paths.UserConfigDir(), "env.secret.yaml"))
		require.NoError(t, err)
		require.Equal(t, before, after, "the satisfied reference writes no new secret")
	})
}

// TestSeedOffersToDeclareOnlyUnsupportedPaths pins the offer boundary: only an
// all-unsupported-path file offers, the display location is rendered, and the
// pattern comes from the decoded path. An excluded-path refusal offers nothing.
func TestSeedOffersToDeclareOnlyUnsupportedPaths(t *testing.T) {
	t.Run("an unsupported path", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, opencode2HostConfigPath, `{"mcp":{"srv":{}}}`)
		var offers []DeclareOffer

		_, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath), paths, hostHome,
			SeedOptions{Declare: func(offer DeclareOffer) ([]string, bool) {
				offers = append(offers, offer)
				return nil, false
			}})

		require.Error(t, err, "the undeclared path keeps the file unseeded")
		require.Len(t, offers, 1)
		require.Equal(t, [][]string{{"mcp", "<key 1>"}}, offers[0].Paths)
		pattern, ok := offers[0].Pattern(0)
		require.True(t, ok)
		require.Equal(t, "mcp.srv", pattern)
	})

	t.Run("an excluded path", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, opencode2HostConfigPath,
			`{"mcp":{"srv":{"headers":{"Authorization":"Bearer sk-mcp-secret"}}}}`)
		called := false

		_, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath), paths, hostHome,
			SeedOptions{Declare: func(DeclareOffer) ([]string, bool) {
				called = true
				return nil, false
			}})

		require.Error(t, err)
		require.False(t, called, "an excluded-path refusal is never declarable")
	})
}

// TestSeedRefusesANormalizationAmbiguousOffer pins the identity rule: two server
// names that normalize to one segment sequence are not offered a pattern, while
// a stable name in the same offer is. Each unrepresentable entry is diagnosed
// value-free.
func TestSeedRefusesANormalizationAmbiguousOffer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath,
		`{"mcp":{"srv_example":{},"srv-example":{},"srv":{}}}`)
	var offer DeclareOffer

	result, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath), paths, hostHome,
		SeedOptions{Declare: func(got DeclareOffer) ([]string, bool) {
			if len(offer.Paths) == 0 {
				offer = got
			}
			return []string{"0", "1", "2"}, true
		}})

	require.Error(t, err, "the remaining refused entries keep the unit unseeded")
	require.Len(t, offer.Paths, 3)
	_, ok := offer.Pattern(0)
	require.False(t, ok, "srv_example does not normalize to itself")
	_, ok = offer.Pattern(1)
	require.False(t, ok, "srv-example does not normalize to itself")
	pattern, ok := offer.Pattern(2)
	require.True(t, ok)
	require.Equal(t, "mcp.srv", pattern)
	require.Len(t, result.Diagnostics, 2, "each unrepresentable entry is diagnosed")
	for _, diagnostic := range result.Diagnostics {
		require.NotContains(t, diagnostic, "srv_example")
		require.NotContains(t, diagnostic, "srv-example")
	}
}

// TestDeclareOfferPatternRejectsAnUnspellableSegment pins the compiler check: a
// decoded segment the pattern compiler cannot spell is never offered, even when
// its normalization happens to be the identity.
func TestDeclareOfferPatternRejectsAnUnspellableSegment(t *testing.T) {
	offer := DeclareOffer{
		Paths:   [][]string{{"plugin", "<key 1>"}},
		decoded: [][]string{{"plugin", "@scope/pkg"}},
	}

	_, ok := offer.Pattern(0)

	require.False(t, ok, "a segment holding '@' or '/' cannot be written as a pattern")
}

// TestSeedDoesNotOfferAWildcardSegment pins that a decoded wildcard segment is
// never written as a pattern, so accepting it authorizes no sibling.
func TestSeedDoesNotOfferAWildcardSegment(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"**":{}}`)
	var offer DeclareOffer

	result, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath), paths, hostHome,
		SeedOptions{Declare: func(got DeclareOffer) ([]string, bool) {
			offer = got
			return []string{"0"}, true
		}})

	require.Error(t, err)
	_, ok := offer.Pattern(0)
	require.False(t, ok)
	require.Len(t, result.Diagnostics, 1)
	require.Empty(t, learnpatterns.Load(paths, "widget-abc", "opencode2").Patterns)
}

// TestSeedWritesTheDeclaredPatternOnAcceptanceAndReWalks pins the acceptance
// path: the decoded pattern is appended to the per-slug scope and the same run
// re-walks the file into the managed copy.
func TestSeedWritesTheDeclaredPatternOnAcceptanceAndReWalks(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"mcp":{"srv":{}}}`)

	result, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath), paths, hostHome,
		SeedOptions{Declare: func(DeclareOffer) ([]string, bool) { return []string{"0"}, true }})

	require.NoError(t, err)
	require.FileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "opencode.jsonc"))
	patterns := learnpatterns.Load(paths, "widget-abc", "opencode2").Patterns
	require.Len(t, patterns, 1)
	require.Equal(t, "mcp.srv", patterns[0].String(), "the decoded pattern, not the rendered location")
	require.Contains(t, strings.Join(result.Diagnostics, "\n"), "user-approved path")
}

// TestSeedReportsARefusedAppendAndKeepsTheMemberRefused pins that a refused
// pattern append is reported value-free and the member stays refused unchanged,
// so unreviewed content stays uninstalled rather than the run failing hard.
func TestSeedReportsARefusedAppendAndKeepsTheMemberRefused(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, os.MkdirAll(slugDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(slugDir, "config.jsonc"), []byte("{}"), 0o600))
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"mcp":{"srv":{}}}`)

	result, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath), paths, hostHome,
		SeedOptions{Declare: func(DeclareOffer) ([]string, bool) { return []string{"0"}, true }})

	require.Error(t, err, "the path stays refused")
	require.NotEmpty(t, result.Diagnostics, "the refused append is reported value-free")
	require.NotContains(t, strings.Join(result.Diagnostics, "\n"), "mcp")
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
}

// TestSeedReportsAUserApprovedPath pins the provenance marker on a successful
// tier-admitted location and its absence on an excluded path.
func TestSeedReportsAUserApprovedPath(t *testing.T) {
	t.Run("a tier-admitted path", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, opencode2HostConfigPath, `{"mcp":{"srv":{}}}`)

		result, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath), paths, hostHome,
			SeedOptions{Declare: func(DeclareOffer) ([]string, bool) { return []string{"0"}, true }})

		require.NoError(t, err)
		require.Contains(t, strings.Join(result.Diagnostics, "\n"), "user-approved path mcp.<key 1>")
	})

	t.Run("an excluded path", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, opencode2HostConfigPath,
			`{"mcp":{"srv":{"headers":{"Authorization":"Bearer sk-mcp-secret"}}}}`)

		result, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath), paths, hostHome,
			SeedOptions{Declare: func(DeclareOffer) ([]string, bool) { return []string{"0"}, true }})

		require.Error(t, err)
		require.NotContains(t, strings.Join(result.Diagnostics, "\n"), "user-approved")
	})
}

// TestSeedFromHostDropsLoginEntry pins invariant 2: a login store is never
// copied into the managed scope and writes no secret.
func TestSeedFromHostDropsLoginEntry(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".local/share/opencode/auth.json",
		`{"openai":{"type":"api","key":"sk-oauth-secret"}}`)

	result, err := SeedFromHost(opencode2SeedFacts(hostHome, ".local/share/opencode/auth.json"),
		paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Zero(t, result.Secrets)
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "auth.json"))
	require.NoFileExists(t, filepath.Join(slugDir, "env.secret.yaml"))
}

// TestSeedFromHostWritesOnlyThePerSlugScope pins that the seed never writes to
// the project scope: both the managed copy and the secret stay under the
// per-slug user scope.
func TestSeedFromHostWritesOnlyThePerSlugScope(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)

	_, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath), paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(paths.ProjectConfigDir(), "opencode2", "opencode.jsonc"))
	require.NoFileExists(t, filepath.Join(paths.ProjectConfigDir(), "env.secret.yaml"))
	require.FileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "opencode.jsonc"))
}

// TestSeedFromHostSilentlySkipsANonConfigFile pins the expected-skip contract:
// an agent's provision rules select broadly (`**`), so a `.txt` in the tree is
// skipped silently rather than reported as a failure.
func TestSeedFromHostSilentlySkipsANonConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)
	writeHostFile(t, hostHome, ".config/opencode/notes.txt", "provider: moonshot\napi_key: sk-raw\n")

	migrated, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath, ".config/opencode/notes.txt"),
		paths, hostHome, SeedOptions{})

	require.NoError(t, err, "a non-config file is an expected skip, not a failure")
	require.Equal(t, 1, migrated.Secrets)
	require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "notes.txt"))
}

// TestSeedFromHostRefusesAnMCPAuthorizationHeader pins the Critical guard: an
// MCP entry's Authorization header is excluded by the policy, so the whole unit
// stays out of the managed scope.
func TestSeedFromHostRefusesAnMCPAuthorizationHeader(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath,
		`{"mcp":{"github":{"headers":{"Authorization":"Bearer sk-mcp-secret"}}}}`)

	migrated, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err, "a raw Authorization header must refuse the file")
	require.NoFileExists(t,
		filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "opencode.jsonc"))
}

// TestSeedFromHostRefusesAnUndeclaredAccessToken pins the guard for a provider
// option outside the reviewed set: its raw value refuses the file.
func TestSeedFromHostRefusesAnUndeclaredAccessToken(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath,
		`{"provider":{"openai":{"options":{"accessToken":"sk-raw-inline",`+
			`"baseURL":"https://api.openai.com/v1"}}}}`)

	migrated, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err)
	require.NoFileExists(t,
		filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "opencode.jsonc"))
}

// TestSeedFromHostRefusesAnUndeclaredSecretArray pins the guard for a
// secret-shaped key holding an array of raw strings.
func TestSeedFromHostRefusesAnUndeclaredSecretArray(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"apiKeys":["sk-raw"]}`)

	migrated, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err)
	require.NoFileExists(t,
		filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "opencode.jsonc"))
}

// TestSeedFromHostRefusesAPluralSecretFamilyKey pins the guard for a plural
// secret-list key outside the reviewed policy.
func TestSeedFromHostRefusesAPluralSecretFamilyKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"tokens":["sk-raw"]}`)

	migrated, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err)
	require.NoFileExists(t,
		filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "opencode.jsonc"))
}

// TestSeedFromHostLeavesAnUnscopableFileUnseeded pins the no-raw-value guard: a
// credential with no derivable host is refused, so the whole unit is left
// unseeded rather than copied with its raw value.
func TestSeedFromHostLeavesAnUnscopableFileUnseeded(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath,
		`{"provider":{"zzzunknown":{"options":{"apiKey":"sk-inline"}}}}`)

	migrated, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err)
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
	require.NoFileExists(t, filepath.Join(slugDir, "env.secret.yaml"))
}

// TestSeedFromHostRejectsAnEmptySlug pins that the seed needs a repo slug for
// the per-slug scope it writes into: without one there is nowhere to seed.
func TestSeedFromHostRejectsAnEmptySlug(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	migrated, err := SeedFromHost(Facts{Agent: "opencode2"}, configpaths.Get(), t.TempDir(), SeedOptions{})

	require.Error(t, err)
	require.Zero(t, migrated.Secrets)
}

// TestSeedFromHostRejectsAnUnknownAgent pins that the seed resolves the agent
// profile before touching the host config.
func TestSeedFromHostRejectsAnUnknownAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	migrated, err := SeedFromHost(
		Facts{Agent: "not-a-registered-agent", Slug: "widget-abc"},
		configpaths.Get(),
		t.TempDir(),
		SeedOptions{},
	)

	require.Error(t, err)
	require.Zero(t, migrated.Secrets)
}

// TestSeedFromHostRejectsAnInvalidAgentConfigDirName pins that the seed
// surfaces ConfigDirNames' invalid-name refusal rather than writing into a
// wrong or parent-traversing scope.
func TestSeedFromHostRejectsAnInvalidAgentConfigDirName(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	agent.Register(badConfigDirAgent{})

	migrated, err := SeedFromHost(
		Facts{Agent: badConfigDirAgent{}.Name(), Slug: "widget-abc"},
		configpaths.Get(),
		t.TempDir(),
		SeedOptions{},
	)

	require.Error(t, err)
	require.Zero(t, migrated.Secrets)
	require.Error(t, errors.Unwrap(err), "the config-dir-names error must be wrapped, not flattened")
}

// TestSeedFromHostReportsAnOverCapFile pins the bounded read: a host file over
// the read-back cap is left unseeded and reported rather than loaded raw.
func TestSeedFromHostReportsAnOverCapFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, strings.Repeat("x", readback.MaxHashedBytes+1))

	migrated, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err)
}

// TestSeedFromHostReportsAnUnwritableSecretFile pins the secret-write failure
// path: a per-slug secret file the writer cannot edit refuses the run, so no
// placeholder is written without its secret.
func TestSeedFromHostReportsAnUnwritableSecretFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, os.WriteFile(
		filepath.Join(scopeDir, "env.secret.yaml"),
		[]byte("\tnot: [valid"),
		0o600,
	))

	migrated, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err)
}

// TestWriteSeedSecretsPreservesTheCause pins the ERRORF_WRAP contract of the
// shared secret writer: a write failure keeps its cause reachable.
func TestWriteSeedSecretsPreservesTheCause(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "env.secret.yaml"), []byte("\tnot: [valid"), 0o600))

	err := writeSeedSecrets(dir, []readback.Credential{{
		EnvVar: "PROVIDER_API_KEY", Value: "sk-seed-value", Hosts: []string{"api.provider.example"},
	}})

	require.Error(t, err)
	require.Error(t, errors.Unwrap(err), "the secret-write error must be wrapped, not flattened")
}

// TestSeedFromHostReportsAFailedManagedWrite pins the managed-config write
// failure: when the target cannot be written, the file is left unseeded and
// reported.
func TestSeedFromHostReportsAFailedManagedWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"permission":{"bash":"allow"}}`)
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, os.WriteFile(filepath.Join(scopeDir, "opencode2"), []byte("x"), 0o644))

	migrated, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err)
}

// TestSeedHostFilePreservesTheManagedWriteCause pins the ERRORF_WRAP contract of
// the managed-config write: the OS cause stays reachable through the wrapper.
func TestSeedHostFilePreservesTheManagedWriteCause(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, `{"permission":{"bash":"allow"}}`)
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	targetDir := filepath.Join(scopeDir, "opencode2")
	require.NoError(t, os.WriteFile(targetDir, []byte("x"), 0o644))

	migrated, err := seedOneFile(testSeedRun(paths, scopeDir, targetDir), seedCandidate{
		hostPath: filepath.Join(hostHome, opencode2HostConfigPath),
		path:     opencode2HostConfigPath,
	})

	require.Error(t, err)
	require.Zero(t, migrated)
	require.ErrorIs(t, err, syscall.ENOTDIR, "the OS cause must stay reachable through the wrapper")
}

// TestSeedHostFileReportsZeroOnEachFailure pins the returned migration count on
// every failure path.
func TestSeedHostFileReportsZeroOnEachFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()

	cases := map[string]string{
		"over the read cap":        strings.Repeat("x", readback.MaxHashedBytes+1),
		"an undecodable config":    `{"permission":{},"permission":{}}`,
		"an unscopable credential": `{"provider":{"zzzunknown":{"options":{"apiKey":"sk-inline"}}}}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, opencode2HostConfigPath, content)
			scopeDir := paths.UserSlugConfigDir("slug-" + strings.ReplaceAll(name, " ", "-"))
			candidate := seedCandidate{
				hostPath: filepath.Join(hostHome, opencode2HostConfigPath),
				path:     opencode2HostConfigPath,
			}
			migrated, err := seedOneFile(
				testSeedRun(paths, scopeDir, filepath.Join(scopeDir, "opencode2")), candidate)
			require.Error(t, err)
			require.Zero(t, migrated)
		})
	}

	t.Run("an unwritable secret file", func(t *testing.T) {
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)
		scopeDir := paths.UserSlugConfigDir("slug-secret")
		require.NoError(t, os.WriteFile(filepath.Join(scopeDir, "env.secret.yaml"), []byte("\tnot: [valid"), 0o600))
		candidate := seedCandidate{
			hostPath: filepath.Join(hostHome, opencode2HostConfigPath),
			path:     opencode2HostConfigPath,
		}
		migrated, err := seedOneFile(
			testSeedRun(paths, scopeDir, filepath.Join(scopeDir, "opencode2")), candidate)
		require.Error(t, err)
		require.Zero(t, migrated)
	})

	t.Run("a failed managed write", func(t *testing.T) {
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)
		scopeDir := paths.UserSlugConfigDir("slug-managed")
		targetDir := filepath.Join(scopeDir, "opencode2")
		require.NoError(t, os.WriteFile(targetDir, []byte("x"), 0o644))
		candidate := seedCandidate{
			hostPath: filepath.Join(hostHome, opencode2HostConfigPath),
			path:     opencode2HostConfigPath,
		}
		migrated, err := seedOneFile(testSeedRun(paths, scopeDir, targetDir), candidate)
		require.Error(t, err)
		require.Zero(t, migrated)
	})
}

// TestHostRelativePathFallsBackOutsideHome pins the fallback: a path outside the
// host home is reduced to its base name.
func TestHostRelativePathFallsBackOutsideHome(t *testing.T) {
	hostHome := t.TempDir()

	got := hostRelativePath(hostHome, filepath.Join(t.TempDir(), "elsewhere", "config.yaml"))

	require.Equal(t, "config.yaml", got)
}

// TestHostRelativePathFallsBackWhenRelFails pins the fallback for a host home
// and path that cannot be relativized.
func TestHostRelativePathFallsBackWhenRelFails(t *testing.T) {
	got := hostRelativePath("relative/home", filepath.Join(string(filepath.Separator), "abs", "config.yaml"))

	require.Equal(t, "config.yaml", got)
}

// TestHostRelativePathFallsBackAboveHome pins the parent case.
func TestHostRelativePathFallsBackAboveHome(t *testing.T) {
	hostHome := filepath.Join(t.TempDir(), "home")

	got := hostRelativePath(hostHome, filepath.Dir(hostHome))

	require.Equal(t, filepath.Base(filepath.Dir(hostHome)), got)
}

// TestSeedFromHostSeedsEveryFileInTheList pins the accumulator: every seed-set
// member is installed, so the returned count is the sum.
func TestSeedFromHostSeedsEveryFileInTheList(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.json", opencode2ProviderConfig)
	writeHostFile(t, hostHome, opencode2HostConfigPath,
		`{"provider":{"other":{"options":{"apiKey":"sk-other",`+
			`"baseURL":"https://api.other.example/v1"}}}}`)

	migrated, err := SeedFromHost(
		opencode2SeedFacts(hostHome, ".config/opencode/opencode.json", opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 2, migrated.Secrets, "both unit members contribute to the count")
}

// TestSeedFromHostContinuesPastASkippedFile pins that a skip does not end the
// loop.
func TestSeedFromHostContinuesPastASkippedFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()

	t.Run("an inline-credential store", func(t *testing.T) {
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, ".local/share/opencode/auth.json", `{"openai":{"type":"api","key":"sk-a"}}`)
		writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)

		migrated, err := SeedFromHost(
			opencode2SeedFacts(hostHome, ".local/share/opencode/auth.json", opencode2HostConfigPath),
			paths, hostHome, SeedOptions{})

		require.NoError(t, err)
		require.Equal(t, 1, migrated.Secrets)
	})

	t.Run("a non-config file", func(t *testing.T) {
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, ".config/opencode/notes.txt", "provider: moonshot\napi_key: sk-raw\n")
		writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)

		migrated, err := SeedFromHost(
			opencode2SeedFacts(hostHome, ".config/opencode/notes.txt", opencode2HostConfigPath),
			paths, hostHome, SeedOptions{})

		require.NoError(t, err)
		require.Equal(t, 1, migrated.Secrets)
	})

	t.Run("a non-probed config file", func(t *testing.T) {
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, ".config/opencode/settings.yaml", "model:\n  provider: openai\n")
		writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)

		migrated, err := SeedFromHost(
			opencode2SeedFacts(hostHome, ".config/opencode/settings.yaml", opencode2HostConfigPath),
			paths, hostHome, SeedOptions{})

		require.Equal(t, 1, migrated.Secrets)
		require.Error(t, err, "the non-probed file is still reported")
		require.Contains(t, err.Error(), "merges no snippet")
	})
}

func TestTruncatedListNamesTheFirstTenPaths(t *testing.T) {
	paths := make([]string, 12)
	for i := range paths {
		paths[i] = fmt.Sprintf("/home/dev/.claude/skills/s%02d.md", i)
	}

	require.Equal(t, strings.Join(paths[:10], ", "), truncatedList(paths[:10]), "ten paths are all named")
	require.Equal(t, strings.Join(paths[:10], ", ")+", and 2 more", truncatedList(paths))
}

func TestSeedSkipsReportsASingleOverCapFile(t *testing.T) {
	err := seedSkips{overCapInstructions: 1}.err()

	require.EqualError(t, err, fmt.Sprintf(
		"firstrun: skipped 1 instruction file(s) over the seed cap of %d files and %d bytes",
		maxSeedInstructionFiles, maxSeedInstructionBytes))
}

// testSeedRun is the seed run one host file needs, with no other candidate
// claiming a name and no managed copy replaced.
func testSeedRun(paths configpaths.ConfigPaths, scopeDir, targetDir string) seedRun {
	policy, _ := readback.PolicyFor("opencode2")
	return seedRun{
		agentName:       "opencode2",
		policy:          policy,
		paths:           paths,
		slug:            filepath.Base(scopeDir),
		scopeDir:        scopeDir,
		targetDir:       targetDir,
		declaredEnvVars: map[string][]string{},
		conflicted:      map[string]bool{},
	}
}

// seedOneFile prepares, checks, admits, and installs one seed-set member alone.
func seedOneFile(run seedRun, candidate seedCandidate) (int, error) {
	file, err := run.prepareHostFile(candidate, false, run.patterns)
	if err != nil {
		return 0, err
	}
	if refusals := run.unitRefusals(
		seedCandidateSet{seed: []seedCandidate{candidate}},
		[]preparedFile{file},
	); len(refusals) > 0 {
		return 0, errors.New(strings.Join(refusals, "; "))
	}
	admitted, refused := run.admit([]preparedFile{file})
	if len(refused) > 0 {
		return 0, errors.New(refused[0])
	}
	if len(admitted) == 0 {
		return 0, errors.New("no admitted file")
	}
	return run.installHostFile(admitted[0])
}

// secondOpencode2ConfigPath is a second seed-set member the opencode2 merge reads.
const secondOpencode2ConfigPath = ".config/opencode/opencode.json"

// TestSeedFromHostRefusesANameTwoFilesClaimDifferently pins that two host files
// deriving one env-var name with different values seed neither, in either file
// order: no first or last value wins, and no secret is written.
func TestSeedFromHostRefusesANameTwoFilesClaimDifferently(t *testing.T) {
	for _, order := range [][]string{
		{opencode2HostConfigPath, secondOpencode2ConfigPath},
		{secondOpencode2ConfigPath, opencode2HostConfigPath},
	} {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)
		writeHostFile(t, hostHome, secondOpencode2ConfigPath, opencode2ProviderWithKey("sk-other"))

		migrated, err := SeedFromHost(opencode2SeedFacts(hostHome, order...), paths, hostHome, SeedOptions{})

		require.Error(t, err)
		require.Contains(t, err.Error(), "opencode.json")
		require.NotContains(t, err.Error(), "sk-")
		require.Zero(t, migrated.Secrets)
		slugDir := paths.UserSlugConfigDir("widget-abc")
		require.NoFileExists(t, filepath.Join(slugDir, "env.secret.yaml"))
		require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.json"))
		require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
	}
}

// TestSeedFromHostSeedsANameTwoFilesClaimAlike pins the positive control: two
// files that claim one name with the same binding both seed, sharing one
// declaration.
func TestSeedFromHostSeedsANameTwoFilesClaimAlike(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)
	writeHostFile(t, hostHome, secondOpencode2ConfigPath, opencode2ProviderConfig)

	migrated, err := SeedFromHost(
		opencode2SeedFacts(hostHome, opencode2HostConfigPath, secondOpencode2ConfigPath),
		paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 2, migrated.Secrets)
	secrets := readSeedSecrets(t, paths.UserSlugConfigDir("widget-abc"))
	require.Equal(t, "sk-seed-value", secrets["PROVIDER_API_KEY"].Value)
}

// opencode2NamedProviderConfig is opencode2ProviderConfig with a chosen provider
// id, so a test can make two ids derive one env-var name.
const opencode2NamedProviderConfig = `{
  "$schema": "https://opencode.ai/config.json",
  "provider": {
    "%s": {
      "options": {
        "apiKey": "%s",
        "baseURL": "https://api.provider.example/v1"
      }
    }
  },
  "permission": {
    "bash": {
      "git status": "allow",
      "git push": "ask"
    }
  }
}`

// opencode2ProviderNamed is opencode2NamedProviderConfig for one provider id and
// literal key.
func opencode2ProviderNamed(providerID, key string) string {
	return fmt.Sprintf(opencode2NamedProviderConfig, providerID, key)
}

// TestSeedFromHostRefusesTwoProvidersDerivingOneName pins G3's collision rule:
// a-b and a.b both derive A_B_API_KEY, so the name is claimed by two different
// providers even when value and host scope agree, and neither file seeds.
func TestSeedFromHostRefusesTwoProvidersDerivingOneName(t *testing.T) {
	for _, order := range [][]string{
		{opencode2HostConfigPath, secondOpencode2ConfigPath},
		{secondOpencode2ConfigPath, opencode2HostConfigPath},
	} {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderNamed("a-b", "sk-shared-value"))
		writeHostFile(t, hostHome, secondOpencode2ConfigPath, opencode2ProviderNamed("a.b", "sk-shared-value"))

		migrated, err := SeedFromHost(opencode2SeedFacts(hostHome, order...), paths, hostHome, SeedOptions{})

		require.Error(t, err)
		require.Contains(t, err.Error(), "A_B_API_KEY")
		require.Contains(t, err.Error(), "opencode.jsonc", "both claiming files refuse")
		require.Contains(t, err.Error(), "opencode.json", "both claiming files refuse")
		require.NotContains(t, err.Error(), "sk-")
		require.Zero(t, migrated.Secrets)
		slugDir := paths.UserSlugConfigDir("widget-abc")
		require.NoFileExists(t, filepath.Join(slugDir, "env.secret.yaml"))
		require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.json"))
		require.NoFileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
	}
}

// TestSeedFromHostSeedsOneProviderAcrossTwoFiles pins that the collision rule
// stays an identity rule: the same provider id deriving one name in two files,
// with the same binding, still seeds both.
func TestSeedFromHostSeedsOneProviderAcrossTwoFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	config := opencode2ProviderNamed("a-b", "sk-shared-value")
	writeHostFile(t, hostHome, opencode2HostConfigPath, config)
	writeHostFile(t, hostHome, secondOpencode2ConfigPath, config)

	migrated, err := SeedFromHost(
		opencode2SeedFacts(hostHome, opencode2HostConfigPath, secondOpencode2ConfigPath),
		paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 2, migrated.Secrets)
	secrets := readSeedSecrets(t, paths.UserSlugConfigDir("widget-abc"))
	require.Equal(t, "sk-shared-value", secrets["A_B_API_KEY"].Value)
}

// TestSeedFromHostKeepsADifferentUserSecret pins that a name a user scope
// already declares differently leaves the file unseeded and the declaration as
// the user wrote it.
func TestSeedFromHostKeepsADifferentUserSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)
	require.NoError(t, envsecret.WriteSecretSpec(paths.UserConfigDir(), "PROVIDER_API_KEY", envsecret.SecretSpec{
		Value: "sk-users-own", Hosts: []string{"api.provider.example"}, Placeholder: "${PROVIDER_API_KEY}",
	}))
	before, err := os.ReadFile(filepath.Join(paths.UserConfigDir(), "env.secret.yaml"))
	require.NoError(t, err)

	migrated, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Error(t, err)
	require.Zero(t, migrated.Secrets)
	require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "env.secret.yaml"))
	after, err := os.ReadFile(filepath.Join(paths.UserConfigDir(), "env.secret.yaml"))
	require.NoError(t, err)
	require.Equal(t, before, after)
}

// TestSeedFromHostReusesTheSameUserSecret pins that a name a user scope already
// declares as the same binding seeds the config without rewriting the secret.
func TestSeedFromHostReusesTheSameUserSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)
	slugDir := paths.UserSlugConfigDir("widget-abc")
	testSecrets := "# mine\nPROVIDER_API_KEY:\n  value: sk-seed-value\n  hosts: [api.provider.example]\n" +
		"  placeholder: ${PROVIDER_API_KEY}\n"
	require.NoError(t, os.WriteFile(filepath.Join(slugDir, "env.secret.yaml"), []byte(testSecrets), 0o600))

	migrated, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 1, migrated.Secrets)
	require.FileExists(t, filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
	after, err := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, err)
	require.Equal(t, testSecrets, string(after))
}

// TestSeedFromHostRefusesToActivateAnOlderManagedConfig pins that a new secret
// is not written when a managed config already references its name without a
// declaration.
func TestSeedFromHostRefusesToActivateAnOlderManagedConfig(t *testing.T) {
	for _, name := range []string{"older.jsonc", "opencode.jsonc"} {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)
		agentDir := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2")
		require.NoError(t, os.MkdirAll(agentDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(agentDir, name),
			[]byte("apiKey: ${PROVIDER_API_KEY}\n"), 0o600))

		_, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath),
			paths, hostHome, SeedOptions{})

		require.Error(t, err, name)
		require.Contains(t, err.Error(), filepath.Join(agentDir, name), name)
		require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "env.secret.yaml"), name)
	}
}

// TestSeedFromHostTakesTheSlugLock pins that the seed writes under the per-slug
// lock the learn applier takes, and writes nothing when it cannot take it.
func TestSeedFromHostTakesTheSlugLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)
	restore := acquireSeedLock
	t.Cleanup(func() { acquireSeedLock = restore })
	var locked []string
	acquireSeedLock = func(slug, name string) (func(), error) {
		locked = append(locked, slug+"/"+name)
		return func() {}, nil
	}

	_, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath), paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, []string{"widget-abc/" + secretbinding.LockName}, locked)

	acquireSeedLock = func(string, string) (func(), error) { return nil, errors.New("lock unavailable") }

	_, err = SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath), paths, hostHome, SeedOptions{})

	require.ErrorContains(t, err, "lock unavailable")
}

// TestSeedFromHostRefusesWhenTheBindingStateCannotBeRead pins that a user
// secret file the seed cannot parse refuses the run rather than assume the name
// is free.
func TestSeedFromHostRefusesWhenTheBindingStateCannotBeRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)
	require.NoError(
		t,
		os.WriteFile(filepath.Join(paths.UserConfigDir(), "env.secret.yaml"), []byte("\tnot: [valid"), 0o600),
	)

	migrated, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath),
		paths, hostHome, SeedOptions{})

	require.Error(t, err)
	require.Zero(t, migrated.Secrets)
}

// TestSeedFromHostWrapsTheLockError pins that a lock failure keeps its cause.
func TestSeedFromHostWrapsTheLockError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, opencode2HostConfigPath, opencode2ProviderConfig)
	restore := acquireSeedLock
	t.Cleanup(func() { acquireSeedLock = restore })
	unavailable := errors.New("lock unavailable")
	acquireSeedLock = func(string, string) (func(), error) { return nil, unavailable }

	_, err := SeedFromHost(opencode2SeedFacts(hostHome, opencode2HostConfigPath),
		configpaths.Get(), hostHome, SeedOptions{})

	require.ErrorIs(t, err, unavailable)
}

// TestInstallHostFileWritesNoCopyWithoutItsSecrets pins that a file whose
// secrets cannot be written gets no managed copy referencing them.
func TestInstallHostFileWritesNoCopyWithoutItsSecrets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	targetDir := filepath.Join(scopeDir, "opencode2")
	run := testSeedRun(paths, scopeDir, targetDir)
	candidate := seedCandidate{hostPath: "/host/opencode.jsonc", path: "opencode.jsonc"}
	prepared := preparedFile{
		seedCandidate: candidate,
		result: readback.TransferResult{
			Content: []byte("apiKey: ${KEY}\n"),
			Credentials: []readback.Credential{{
				EnvVar: "KEY", Value: "", Hosts: []string{"a.example"},
			}},
		},
	}
	file := admittedFile{
		preparedFile: prepared,
		newBindings:  []readback.Credential{{EnvVar: "KEY", Value: "", Hosts: []string{"a.example"}}},
	}

	_, err := run.installHostFile(file)

	require.Error(t, err)
	require.NoFileExists(t, filepath.Join(targetDir, "opencode.jsonc"))
}

// seedFactsFor builds the facts that name one host config file for agentName.
func seedFactsFor(agentName, hostHome string, rel ...string) Facts {
	facts := Facts{Agent: agentName, Slug: "widget-abc"}
	for _, path := range rel {
		facts.HostFiles = append(facts.HostFiles, filepath.Join(hostHome, path))
	}
	return facts
}

// TestSeedReportsAnUnsupportedHarnessOnce pins the per-run report for a harness
// with no reviewed policy: automatic transfer is unavailable, the config is not
// copied, the instruction files still copy, and the one returned error names the
// harness instead of a per-file skip.
func TestSeedReportsAnUnsupportedHarnessOnce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".codex/config.toml", "model = \"gpt-5\"\n")
	writeHostFile(t, hostHome, ".codex/AGENTS.md", "Use two spaces.\n")

	result, err := SeedFromHost(
		seedFactsFor("codex", hostHome, ".codex/config.toml", ".codex/AGENTS.md"),
		paths,
		hostHome,
		SeedOptions{},
	)

	require.Error(t, err)
	require.Contains(t, err.Error(), "codex")
	require.Contains(t, err.Error(), "automatic config transfer is not available")
	require.Equal(t, 1, result.InstructionFiles)
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoFileExists(t, filepath.Join(slugDir, "codex", "config.toml"))
	require.FileExists(t, filepath.Join(slugDir, "codex", "AGENTS.md"))
}

// TestSeedTierOnlyStillTransfersADeclaredPath pins that a harness with no
// reviewed policy still transfers a path the user declared, and still reports
// that automatic transfer is unavailable.
func TestSeedTierOnlyStillTransfersADeclaredPath(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".hermes/config.yaml", "model: demo/model\n")

	pattern, err := keypattern.Compile("model")
	require.NoError(t, err)
	_, err = SeedFromHost(
		seedFactsFor("hermes", hostHome, ".hermes/config.yaml"),
		paths,
		hostHome,
		SeedOptions{Patterns: []keypattern.Pattern{pattern}},
	)

	require.Error(t, err)
	require.Contains(t, err.Error(), "hermes")
	require.Contains(t, err.Error(), "automatic config transfer is not available")
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.FileExists(t, filepath.Join(slugDir, "hermes", "config.yaml"))
	require.Contains(t, readSlugFile(t, slugDir, "hermes", "config.yaml"), "demo/model")
}

// TestSeedReportsThePathARefusedPatternDidNotAdmit pins the no-policy report
// once the user declared a path: a two-key document whose authorized key
// installs nothing because a sibling key refuses reports that refusal, so the
// user learns what blocked the install.
func TestSeedReportsThePathARefusedPatternDidNotAdmit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".hermes/config.yaml", "model: demo/model\ntheme: dark\n")

	pattern, err := keypattern.Compile("model")
	require.NoError(t, err)
	_, err = SeedFromHost(
		seedFactsFor("hermes", hostHome, ".hermes/config.yaml"),
		paths,
		hostHome,
		SeedOptions{Patterns: []keypattern.Pattern{pattern}},
	)

	require.Error(t, err)
	require.Contains(t, err.Error(), "Did not copy `.hermes/config.yaml`")
	require.Contains(t, err.Error(), "outside the reviewed transfer policy")
	require.NotContains(t, err.Error(), "dark", "the refusal stays value-free")
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoFileExists(t, filepath.Join(slugDir, "hermes", "config.yaml"))
}

// TestNoHeuristicTransferRemains pins the retirement: a harness with no policy
// and no declared path copies no config, even one whose values the retired
// heuristic could have substituted.
func TestNoHeuristicTransferRemains(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".hermes/config.yaml",
		"provider:\n  api_key: sk-seed-value\n  base_url: https://api.example/v1\n")

	_, err := SeedFromHost(
		seedFactsFor("hermes", hostHome, ".hermes/config.yaml"),
		paths,
		hostHome,
		SeedOptions{},
	)

	require.Error(t, err)
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoFileExists(t, filepath.Join(slugDir, "hermes", "config.yaml"))
	require.NoFileExists(t, filepath.Join(slugDir, "env.secret.yaml"))
}
