package learnapply

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// exposedCodexKey is a read-back report of a plain-text key in codex's auth.json.
var exposedCodexKey = readback.ExposedKey{
	Source:           ".codex/auth.json",
	Provider:         "openai",
	EnvVar:           "OPENAI_API_KEY",
	Hosts:            []string{"api.openai.com"},
	Value:            "sk-proj-real",
	ProvisionedStore: `{"auth_mode":"apikey","OPENAI_API_KEY":%q}` + "\n",
}

// exposedClaudeKey is a read-back report of a /login key in claude-code's
// global config, which needs no provisioned file.
var exposedClaudeKey = readback.ExposedKey{
	Source:   ".claude.json",
	Provider: "anthropic",
	EnvVar:   "ANTHROPIC_API_KEY",
	Hosts:    []string{"api.anthropic.com"},
	Value:    "sk-ant-real",
	FollowUp: "Run /logout once.",
}

// provisionedCodexStore is the auth.json the proposal provisions: the secret's
// explicit placeholder in place of the key.
const provisionedCodexStore = `{"auth_mode":"apikey","OPENAI_API_KEY":"${OPENAI_API_KEY}"}` + "\n"

func exposedKeyFindingFor(t *testing.T, key readback.ExposedKey) analyser.Finding {
	t.Helper()
	//exhaustruct:ignore // only the exposed key matters
	findings := analyser.ObservationFindings(analyser.SessionFacts{
		ReadBack: readback.ReadBack{Exposed: []readback.ExposedKey{key}},
		Current:  narrowNone(),
	})
	require.Len(t, findings, 1)
	return findings[0]
}

const strictSlug = "widget-abc"

// strictFacts builds the facts of an opencode2 session whose home holds
// candidate as opencode.jsonc, started from baseline.
func strictFacts(t *testing.T, baseline, candidate string) (analyser.ManagedConfigFacts, *termiotest.Mock) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath, candidate)
	ui := &termiotest.Mock{}
	return analyser.ManagedConfigFacts{
		Paths: configpaths.Get(), Slug: strictSlug, Home: home, Agent: "opencode2",
		ReadBack: changedConfigBack(managedConfigTestPath), Logger: ui, StrictTransfer: true,
		Baseline: strictBaseline(t, baseline), BaselineMembers: []string{},
	}, ui
}

func perSlugAgentDir(paths configpaths.ConfigPaths) string {
	scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir(strictSlug)}
	return scope.AgentConfigDir("opencode2")
}

// errManagedContentRead is the read failure failManagedContentReads injects.
var errManagedContentRead = errors.New("read fault")

// failManagedContentReads makes every read of a managed config at its
// destination fail.
func failManagedContentReads(t *testing.T) {
	t.Helper()
	orig := readManagedFile
	readManagedFile = func(string) ([]byte, bool, error) { return nil, false, errManagedContentRead }
	t.Cleanup(func() { readManagedFile = orig })
}

// managedConfigFindings derives the managed-config findings, which must not
// fail.
func managedConfigFindings(t *testing.T, f analyser.ManagedConfigFacts) []analyser.Finding {
	t.Helper()
	findings, err := analyser.ManagedConfigFindings(f)
	if err != nil {
		t.Fatalf("ManagedConfigFindings: %v", err)
	}
	return findings
}

// configFacts builds the harden facts over a fresh mock config tree, with the
// ordered scopes and a test logger.
func configFacts(t *testing.T, cfg *viperconfig.Config) analyser.ConfigFacts {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	if cfg == nil {
		cfg = &viperconfig.Config{}
	}
	return analyser.ConfigFacts{
		Paths:  paths,
		Slug:   testSlug,
		Config: cfg,
		Scopes: configpaths.ConfigScopes(paths, testSlug),
		Logger: &termiotest.Mock{},
	}
}

func strictBaseline(t *testing.T, content string) transfer.EffectFingerprint {
	t.Helper()
	policy, ok := transfer.WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
	require.NoError(t, err)
	fingerprint, err := transfer.FingerprintEffect(policy, document)
	require.NoError(t, err)
	return fingerprint
}

// managedConfigTestPath is the opencode2 config path a default-form candidate
// carries.
const managedConfigTestPath = ".config/opencode/opencode.jsonc"

func writeManagedConfig(t *testing.T, home, rel, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(home, rel)), 0o750))
	testutil.WriteFile(t, home, rel, content)
}

// changedConfigBack builds a read-back whose single config path changed.
func changedConfigBack(configPath string, static ...readback.Credential) readback.ReadBack {
	return readback.ReadBack{
		ConfigPaths: []string{configPath},
		Changed:     []string{configPath},
		Static:      static,
	}
}

// narrowNone is a current policy that is already as narrow as a proposal can
// get: the terminal `none` profile with no extra allow entries. Tests use it to
// silence the network diff and exercise the secret findings alone.
func narrowNone() network.Policy {
	return network.Policy{Profiles: []network.Profile{network.ProfileNone}}
}
