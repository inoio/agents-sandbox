package analyser

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// managedConfigTestPath is the opencode2 config path a default-form candidate
// carries.
const managedConfigTestPath = ".config/opencode/opencode.jsonc"

// writeManagedConfig writes content to rel under home, creating parent
// directories.

// managedConfigFindings derives the managed-config findings, which must not
// fail.
func managedConfigFindings(t *testing.T, f ManagedConfigFacts) []Finding {
	t.Helper()
	findings, err := ManagedConfigFindings(f)
	if err != nil {
		t.Fatalf("ManagedConfigFindings: %v", err)
	}
	return findings
}

func writeManagedConfig(t *testing.T, home, rel, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(home, rel)), 0o750))
	testutil.WriteFile(t, home, rel, content)
}

// testStaticCredential builds one static credential sourced from source.
func testStaticCredential(source, envVar, value string) readback.Credential {
	return readback.Credential{
		Kind:     readback.CredentialStatic,
		Source:   source,
		Provider: "openai",
		EnvVar:   envVar,
		Value:    value,
	}
}

// changedConfigBack builds a read-back whose single config path changed.
func changedConfigBack(configPath string, static ...readback.Credential) readback.ReadBack {
	return readback.ReadBack{
		ConfigPaths: []string{configPath},
		Changed:     []string{configPath},
		Static:      static,
	}
}

// TestManagedConfigReplacesStaticSecretValues pins the default write-back form:
// every occurrence of a static credential's value in a changed config file is
// replaced by its ${ENVVAR} placeholder, so the value never enters the finding.
func TestManagedConfigReplacesStaticSecretValues(t *testing.T) {
	home := t.TempDir()
	const secret = "sk-live-secret"
	writeManagedConfig(t, home, managedConfigTestPath, `{
  // the session's own provider entry
  "provider": { "openai": { "apiKey": "`+secret+`" } }
}
`)

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:          home,
		Agent:         "opencode2",
		SecretEnvVars: []string{"OPENAI_API_KEY"},
		ReadBack: changedConfigBack(
			managedConfigTestPath,
			testStaticCredential(managedConfigTestPath, "OPENAI_API_KEY", secret),
		),
	})

	require.Len(t, findings, 1)
	require.Equal(t, KindObservation, findings[0].Kind)
	require.NotEmpty(t, findings[0].EvidenceHash)
	write := findings[0].Writes[0]
	require.Equal(t, ScopePerSlugUser, write.Scope)
	require.NotNil(t, write.ManagedConfig())
	require.Equal(t, "opencode.jsonc", write.ManagedConfig().Name)
	require.Contains(t, string(write.ManagedConfig().Content), "${OPENAI_API_KEY}")
	require.NotContains(t, string(write.ManagedConfig().Content), secret)
}

// TestManagedConfigReplacesATopLevelEnvSecret: a qwen-code settings.json whose
// top-level env holds the key /auth saved is written back with the key's
// ${ENVVAR} placeholder, never the literal.
func TestManagedConfigReplacesATopLevelEnvSecret(t *testing.T) {
	home := t.TempDir()
	const configPath = ".qwen/settings.json"
	const secret = "sk-dashscope-inline"
	content := `{"env":{"DASHSCOPE_API_KEY":"` + secret + `","OPENAI_BASE_URL":"https://dashscope.example/v1"}}`
	writeManagedConfig(t, home, configPath, content)

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:          home,
		Agent:         "qwen-code",
		SecretEnvVars: []string{"DASHSCOPE_API_KEY"},
		ReadBack: changedConfigBack(
			configPath,
			readback.InlineCredentialsIn(configPath, []byte(content))...,
		),
	})

	require.Len(t, findings, 1)
	write := findings[0].Writes[0]
	require.NotNil(t, write.ManagedConfig())
	require.Equal(t, "settings.json", write.ManagedConfig().Name)
	require.Contains(t, string(write.ManagedConfig().Content), "${DASHSCOPE_API_KEY}")
	require.NotContains(t, string(write.ManagedConfig().Content), secret)
	require.Equal(t, []string{"DASHSCOPE_API_KEY"}, write.ManagedConfig().RequiresEnvVars)
}

// TestManagedConfigCopiesTheFileOfAHarnessWithoutAStrictWriteBack pins that
// the strict switch changes only a harness with a reviewed write-back policy.
func TestManagedConfigCopiesTheFileOfAHarnessWithoutAStrictWriteBack(t *testing.T) {
	home := t.TempDir()
	const configPath = ".qwen/settings.json"
	writeManagedConfig(t, home, configPath, `{"model":{"name":"qwen3"}}`)

	//exhaustruct:ignore // a qwen-code session under the strict switch
	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home: home, Agent: "qwen-code", StrictTransfer: true, ReadBack: changedConfigBack(configPath),
	})

	require.Len(t, findings, 1)
	require.JSONEq(t, `{"model":{"name":"qwen3"}}`, string(findings[0].Writes[0].ManagedConfig().Content))
}

// TestManagedConfigRefusesAnUnclassifiedSecret pins that the write-back applies
// the same guard as the host seed: a credential the walk does not classify (a
// header value in an env table) leaves the file uncopied instead of copying it
// verbatim into managed config.
func TestManagedConfigRefusesAnUnclassifiedSecret(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(
		t,
		home,
		managedConfigTestPath,
		`{"mcp": {"otel": {"environment": {"OTEL_EXPORTER_OTLP_HEADERS": "Authorization=Bearer abcdefgh12345678"}}}}`,
	)

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home: home, Agent: "opencode2", ReadBack: changedConfigBack(managedConfigTestPath),
	})

	require.Empty(t, findings)
}

// TestManagedConfigRefusesAQwenNestedEnvCredential: an MCP or hook entry's own
// env table is not classified, so an opaque literal there must refuse the whole
// settings file rather than copy it into managed config. The nested-table rule
// is judged at any depth, top-level `env` classification included.
func TestManagedConfigRefusesAQwenNestedEnvCredential(t *testing.T) {
	home := t.TempDir()
	const configPath = ".qwen/settings.json"
	content := `{
		"env": {"DASHSCOPE_API_KEY": "sk-dashscope-inline"},
		"mcpServers": {"files": {"command": "npx", "env": {"SERVICE_SETTING": "opaque-literal"}}}
	}`
	writeManagedConfig(t, home, configPath, content)

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:          home,
		Agent:         "qwen-code",
		SecretEnvVars: []string{"DASHSCOPE_API_KEY"},
		ReadBack: changedConfigBack(
			configPath,
			readback.InlineCredentialsIn(configPath, []byte(content))...,
		),
	})

	require.Empty(t, findings)
}

// The strict transfer for pi seeds only: the session's changed settings.json is
// named once and no finding copies it, so whatever the seed imported holds.
func TestManagedConfigNamesPiChangedSettingsAndProposesNothing(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, ".pi/agent/settings.json", `{"theme":"dark","quietStartup":true}`)
	ui := &termiotest.Mock{}

	findings, err := ManagedConfigFindings(ManagedConfigFacts{
		Home: home, Agent: "pi", StrictTransfer: true,
		ReadBack: changedConfigBack(".pi/agent/settings.json"), Logger: ui,
	})
	require.NoError(t, err)
	require.Empty(t, findings)
	require.Equal(t, []string{
		"Did not save changed .pi/agent/settings.json: the strict transfer for pi does not save changes yet. " +
			"Set them in your agents-sandbox config instead.",
	}, ui.WarnCalls, "the warning names the changed unit member once, never a value")
}

// A changed file pi's unit reads is named once under the strict switch, beside
// a changed settings file: models.json carries the reviewable providers now.
func TestManagedConfigNamesChangedPiUnitMembers(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, ".pi/agent/models.json", `{"providers":{"stub":{"apiKey":"sk-stub-key"}}}`)
	writeManagedConfig(t, home, ".pi/agent/settings.json", `{"theme":"dark","quietStartup":true}`)
	ui := &termiotest.Mock{}

	findings, err := ManagedConfigFindings(ManagedConfigFacts{
		Home: home, Agent: "pi", StrictTransfer: true,
		ReadBack: readback.ReadBack{
			ConfigPaths: []string{".pi/agent/settings.json", ".pi/agent/models.json"},
			Changed:     []string{".pi/agent/settings.json", ".pi/agent/models.json"},
		},
		Logger: ui,
	})
	require.NoError(t, err)
	require.Empty(t, findings)
	require.Equal(t, []string{
		"Did not save changed .pi/agent/settings.json, .pi/agent/models.json: the strict transfer for pi " +
			"does not save changes yet. Set them in your agents-sandbox config instead.",
	}, ui.WarnCalls, "the warning names the changed unit members once, never a value")
}

// A changed file pi's unit does not read is not pi's settings change: neither a
// finding nor the settings warning names it.
func TestManagedConfigWarnsNothingButChangedPiUnitMembers(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, ".pi/agent/mcp.json", `{"mcpServers":{"stub":{"type":"http",`+
		`"url":"https://mcp.example.net"}}}`)
	ui := &termiotest.Mock{}

	findings, err := ManagedConfigFindings(ManagedConfigFacts{
		Home: home, Agent: "pi", StrictTransfer: true,
		ReadBack: changedConfigBack(".pi/agent/mcp.json"), Logger: ui,
	})
	require.NoError(t, err)
	require.Empty(t, findings)
	require.Empty(t, ui.WarnCalls)
}

// An unchanged pi settings.json needs no warning even under the strict switch.
func TestManagedConfigWarnsNothingForAnUnchangedPiSettings(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, ".pi/agent/settings.json", `{"theme":"dark"}`)
	ui := &termiotest.Mock{}

	findings, err := ManagedConfigFindings(ManagedConfigFacts{
		Home: home, Agent: "pi", StrictTransfer: true,
		ReadBack: readback.ReadBack{ConfigPaths: []string{".pi/agent/settings.json"}, Changed: nil},
		Logger:   ui,
	})
	require.NoError(t, err)
	require.Empty(t, findings)
	require.Empty(t, ui.WarnCalls)
}

// The test fixtures of pi's own settings writes below.

// seededPiSettings is the settings.json the pi seed wrote into the per-slug
// config, and what the VM home held before the session.
const seededPiSettings = `{"theme":"dark","quietStartup":true}`

// rewritePiSettingsStateOnly renders pi's own save of 1.12.0 over
// seededPiSettings: the whole file re-indented, and the keys pi records about
// its own use appended — setLastChangelogVersion on the fresh interactive start,
// setRadiusIntroShown at the intro, setExtensionChangelogVersion beside a
// package extension's changelog, getOrCreateDeviceId, and the trackingId its
// analytics opt-in generates. Nothing a setting decides about is different.
const rewritePiSettingsStateOnly = `{
  "theme": "dark",
  "quietStartup": true,
  "lastChangelogVersion": "1.12.0",
  "radiusIntroShown": true,
  "extensionChangelogVersions": {"codemode": "1.12.0"},
  "deviceId": "0d9c1d33-9d68-4758-927c-5c047874b8a4",
  "trackingId": "a4890e4f-2f37-4f6a-9dd0-241b8a3f47bb"
}`

// writePerSlugPiMember writes the launcher-side pi config file the seed wrote,
// under the mock per-slug config scope.
func writePerSlugPiMember(t *testing.T, name, content string) {
	t.Helper()
	dir := filepath.Join(configpaths.Get().UserSlugConfigDir("slug"), "pi")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, name, content)
}

// piStrictFacts builds the pi facts of a strict learning run, with the mock
// per-slug scope and a home-relative read-back naming changed.
func piStrictFacts(home string, logger termio.Logger, changed ...string) ManagedConfigFacts {
	return ManagedConfigFacts{
		Home: home, Slug: "slug", Paths: configpaths.Get(), Agent: "pi",
		StrictTransfer: true, ReadBack: readback.ReadBack{
			ConfigPaths: []string{".pi/agent/settings.json", ".pi/agent/models.json"},
			Changed:     changed,
		},
		Logger: logger,
	}
}

// TestManagedConfigStaysSilentForAPiStateOnlyRewrite pins #1799: pi rewrites
// settings.json with its own state beside the imported settings, so a digest
// change whose settings still hold what the seed wrote is no change.
func TestManagedConfigStaysSilentForAPiStateOnlyRewrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writePerSlugPiMember(t, "settings.json", seededPiSettings)
	home := t.TempDir()
	writeManagedConfig(t, home, ".pi/agent/settings.json", rewritePiSettingsStateOnly)
	ui := &termiotest.Mock{}

	findings, err := ManagedConfigFindings(
		piStrictFacts(home, ui, ".pi/agent/settings.json"),
	)
	require.NoError(t, err)
	require.Empty(t, findings)
	if diff := cmp.Diff([]string(nil), ui.WarnCalls); diff != "" {
		t.Errorf("WarnCalls (-want +got):\n%s", diff)
	}
}

// A pi setting the user changed through the session still warns, whatever else
// pi rewrote around it.
func TestManagedConfigWarnsWhenAPiSessionChangesASetting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writePerSlugPiMember(t, "settings.json", seededPiSettings)
	home := t.TempDir()
	writeManagedConfig(t, home, ".pi/agent/settings.json", `{
  "theme": "dark",
  "quietStartup": true,
  "defaultProvider": "anthropic",
  "lastChangelogVersion": "1.12.0",
  "deviceId": "0d9c1d33-9d68-4758-927c-5c047874b8a4"
}`)
	ui := &termiotest.Mock{}

	findings, err := ManagedConfigFindings(
		piStrictFacts(home, ui, ".pi/agent/settings.json"),
	)
	require.NoError(t, err)
	require.Empty(t, findings)
	if diff := cmp.Diff([]string{
		"Did not save changed .pi/agent/settings.json: the strict transfer for pi does not save changes yet. " +
			"Set them in your agents-sandbox config instead.",
	}, ui.WarnCalls); diff != "" {
		t.Errorf("WarnCalls (-want +got):\n%s", diff)
	}
}

// A unit member pi never writes (models.json) warns while a state-only rewrite
// of the managed settings file stays quiet beside it.
func TestManagedConfigWarnsOnlyForTheChangedPiUnitMember(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writePerSlugPiMember(t, "settings.json", seededPiSettings)
	writePerSlugPiMember(t, "models.json", `{"providers":{"stub":{"baseUrl":"https://stub.example/v1"}}}`)
	home := t.TempDir()
	writeManagedConfig(t, home, ".pi/agent/settings.json", rewritePiSettingsStateOnly)
	writeManagedConfig(t, home, ".pi/agent/models.json",
		`{"providers":{"stub":{"baseUrl":"https://stub.example/v1","apiKey":"sk-user-new"}}}`)
	ui := &termiotest.Mock{}

	findings, err := ManagedConfigFindings(
		piStrictFacts(home, ui, ".pi/agent/models.json", ".pi/agent/settings.json"),
	)
	require.NoError(t, err)
	require.Empty(t, findings)
	if diff := cmp.Diff([]string{
		"Did not save changed .pi/agent/models.json: the strict transfer for pi does not save changes yet. " +
			"Set them in your agents-sandbox config instead.",
	}, ui.WarnCalls); diff != "" {
		t.Errorf("WarnCalls (-want +got):\n%s", diff)
	}
}

// Without a comparable changed member — the home no longer holds the file, or
// the launcher's per-slug copy is absent or does not parse — the branch warns as
// every digest change does: only both copies compared prove the write stayed
// inside pi's own state.
func TestManagedConfigWarnsForAPiChangeWithoutAComparableManagedCopy(t *testing.T) {
	cases := map[string]struct {
		managed string
		home    string
	}{
		"no managed copy":            {managed: "", home: rewritePiSettingsStateOnly},
		"a copy that does not parse": {managed: `{`, home: rewritePiSettingsStateOnly},
		"a gone home file":           {managed: seededPiSettings, home: ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			if tc.managed != "" {
				writePerSlugPiMember(t, "settings.json", tc.managed)
			}
			home := t.TempDir()
			if tc.home != "" {
				writeManagedConfig(t, home, ".pi/agent/settings.json", tc.home)
			}
			ui := &termiotest.Mock{}

			findings, err := ManagedConfigFindings(piStrictFacts(home, ui, ".pi/agent/settings.json"))
			require.NoError(t, err)
			require.Empty(t, findings)
			if diff := cmp.Diff([]string{
				"Did not save changed .pi/agent/settings.json: the strict transfer for pi does not save changes yet. " +
					"Set them in your agents-sandbox config instead.",
			}, ui.WarnCalls); diff != "" {
				t.Errorf("WarnCalls (-want +got):\n%s", diff)
			}
		})
	}
}

// With the strict switch off, pi keeps the heuristic write-back: a changed
// settings.json without credentials still proposes the managed copy.
func TestManagedConfigCopiesTheFileOfAnAgentWithoutAWriteBackPolicyOffTheSwitch(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, ".pi/agent/settings.json", `{"theme":"dark","quietStartup":true}`)

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home: home, Agent: "pi", ReadBack: changedConfigBack(".pi/agent/settings.json"),
	})

	require.Len(t, findings, 1)
	require.Contains(t, string(findings[0].Writes[0].ManagedConfig().Content), `"theme":"dark"`)
}

// TestManagedConfigSubstitutesAnUnboundTopLevelEnvKey: a top-level env key no
// entry binds (an envKey without an endpoint) is substituted like a bound one
// whenever its name is among the proposed secrets. This pins the finder's rule
// alone, with SecretEnvVars supplied by hand; it does not describe the session
// flow, where the name reaches SecretEnvVars only once an observation or the
// read-back scopes it (see learn.Findings and
// learn.TestFindingsRefusesAnUnboundQwenAuthKey).
func TestManagedConfigSubstitutesAnUnboundTopLevelEnvKey(t *testing.T) {
	home := t.TempDir()
	const configPath = ".qwen/settings.json"
	const secret = "sk-dashscope-inline"
	content := `{
		"env": {"DASHSCOPE_API_KEY": "` + secret + `"},
		"modelProviders": {"openai": [{"id": "qwen3-coder-plus", "envKey": "DASHSCOPE_API_KEY"}]}
	}`
	writeManagedConfig(t, home, configPath, content)

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:          home,
		Agent:         "qwen-code",
		SecretEnvVars: []string{"DASHSCOPE_API_KEY"},
		ReadBack: changedConfigBack(
			configPath,
			readback.InlineCredentialsIn(configPath, []byte(content))...,
		),
	})

	require.Len(t, findings, 1)
	write := findings[0].Writes[0]
	require.NotNil(t, write.ManagedConfig())
	require.Contains(t, string(write.ManagedConfig().Content), "${DASHSCOPE_API_KEY}")
	require.NotContains(t, string(write.ManagedConfig().Content), secret)
}

// TestManagedConfigSkipsLoginStores pins that a changed login store is never
// copied back: the store is a credential the agent refreshes, not a config file
// it authored, so no finding is emitted for it.
func TestManagedConfigSkipsLoginStores(t *testing.T) {
	home := t.TempDir()
	const loginPath = ".claude/.credentials.json"
	writeManagedConfig(t, home, loginPath, `{"claudeAiOauth": {"accessToken": "sk-login"}}`)

	readBack := readback.ReadBack{
		ConfigPaths: []string{loginPath},
		Changed:     []string{loginPath},
		Login: []readback.Credential{{
			Kind: readback.CredentialLogin, Source: loginPath, Provider: "claude-code",
		}},
	}

	findings := managedConfigFindings(t, ManagedConfigFacts{Home: home, Agent: "claude-code", ReadBack: readBack})

	require.Empty(t, findings)
}

// TestManagedConfigSkipsUnreadable pins that a candidate the write-back cannot
// read whole — a missing file or one over the read-back's cap — is reported
// through the logger and yields no finding, so a truncated or empty file is
// never written back.
func TestManagedConfigSkipsUnreadable(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		home := t.TempDir()
		logger := &termiotest.Mock{}

		findings := managedConfigFindings(t, ManagedConfigFacts{
			Home:     home,
			Agent:    "opencode2",
			ReadBack: changedConfigBack(managedConfigTestPath),
			Logger:   logger,
		})

		require.Empty(t, findings)
		require.NotEmpty(t, logger.WarnCalls, "a skipped candidate must be reported")
	})

	t.Run("over cap", func(t *testing.T) {
		home := t.TempDir()
		logger := &termiotest.Mock{}
		writeManagedConfig(t, home, managedConfigTestPath, strings.Repeat("a", readback.MaxHashedBytes+1))

		findings := managedConfigFindings(t, ManagedConfigFacts{
			Home:     home,
			Agent:    "opencode2",
			ReadBack: changedConfigBack(managedConfigTestPath),
			Logger:   logger,
		})

		require.Empty(t, findings)
		require.NotEmpty(t, logger.WarnCalls, "an over-cap candidate must be reported")
	})
}

// TestManagedConfigOnlyChangedFiles pins the candidate selection: only a config
// path the read-back saw change is written back. An unchanged config path and a
// changed key that is not a config path (a credential probe, keyed
// "<agent>:<probe>") both yield no finding.
func TestManagedConfigOnlyChangedFiles(t *testing.T) {
	home := t.TempDir()
	const unchangedPath = ".config/opencode/AGENTS.md"
	writeManagedConfig(t, home, managedConfigTestPath, "{\n  \"model\": \"sonnet\"\n}\n")
	writeManagedConfig(t, home, unchangedPath, "# unchanged\n")

	readBack := readback.ReadBack{
		ConfigPaths: []string{unchangedPath, managedConfigTestPath},
		Changed:     []string{"opencode2:opencode2-sqlite", managedConfigTestPath},
	}

	findings := managedConfigFindings(t, ManagedConfigFacts{Home: home, Agent: "opencode2", ReadBack: readBack})

	require.Len(t, findings, 1)
	require.Equal(t, "opencode.jsonc", findings[0].Writes[0].ManagedConfig().Name)
}

// TestManagedConfigOnlyChangedSnippetCandidates pins that the changed check is
// what admits a candidate, not the snippet match alone: two snippet-matching
// files, only one changed, yield exactly the changed one's finding.
func TestManagedConfigOnlyChangedSnippetCandidates(t *testing.T) {
	home := t.TempDir()
	const changedPath = ".config/opencode/opencode.jsonc"
	const unchangedPath = ".config/opencode/opencode.unchanged.jsonc"
	writeManagedConfig(t, home, changedPath, "{\n  \"model\": \"sonnet\"\n}\n")
	writeManagedConfig(t, home, unchangedPath, "{\n  \"model\": \"haiku\"\n}\n")

	readBack := readback.ReadBack{
		ConfigPaths: []string{unchangedPath, changedPath},
		Changed:     []string{changedPath},
	}

	findings := managedConfigFindings(t, ManagedConfigFacts{Home: home, Agent: "opencode2", ReadBack: readBack})

	require.Len(t, findings, 1)
	require.Equal(t, "opencode.jsonc", findings[0].Writes[0].ManagedConfig().Name)
}

// TestManagedConfigContinuesPastASkippedCandidate pins that a candidate the
// write-back cannot sanitize is skipped, not treated as the end of the set: an
// unreadable file followed by a readable one still yields the readable one's
// finding.
func TestManagedConfigContinuesPastASkippedCandidate(t *testing.T) {
	home := t.TempDir()
	const unreadablePath = ".config/opencode/opencode.missing.jsonc"
	const validPath = ".config/opencode/opencode.jsonc"
	writeManagedConfig(t, home, validPath, "{\n  \"model\": \"sonnet\"\n}\n")

	readBack := readback.ReadBack{
		ConfigPaths: []string{unreadablePath, validPath},
		Changed:     []string{unreadablePath, validPath},
	}

	findings := managedConfigFindings(t, ManagedConfigFacts{Home: home, Agent: "opencode2", ReadBack: readBack})

	require.Len(t, findings, 1)
	require.Equal(t, "opencode.jsonc", findings[0].Writes[0].ManagedConfig().Name)
}

// TestManagedConfigSkipsAnUnreadableDecodableEmptyCandidate pins that the
// unreadable/over-cap refusal is what stops an empty write, not the value-remains
// check: a missing hermes config.yaml (a format that decodes an empty document
// without error) yields no finding, rather than an empty-content one.
func TestManagedConfigSkipsAnUnreadableDecodableEmptyCandidate(t *testing.T) {
	home := t.TempDir()
	logger := &termiotest.Mock{}
	const configPath = ".hermes/config.yaml"
	require.True(t, snippetNameMatches("hermes", configPath), "the premise: hermes merges this snippet")

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:     home,
		Agent:    "hermes",
		ReadBack: changedConfigBack(configPath),
		Logger:   logger,
	})

	require.Empty(t, findings)
	require.NotEmpty(t, logger.WarnCalls, "an unreadable candidate must be reported")
}

// TestManagedConfigSkipsAnUnsubstitutableCredentialOnADecodableFormat pins that
// the substitution refusal is what stops the write, not the value-remains check:
// a hermes config.yaml whose credential is not proposed as a secret yields no
// finding, rather than an empty-content one.
func TestManagedConfigSkipsAnUnsubstitutableCredentialOnADecodableFormat(t *testing.T) {
	home := t.TempDir()
	const configPath = ".hermes/config.yaml"
	writeManagedConfig(t, home, configPath, "model: sonnet\n")
	logger := &termiotest.Mock{}
	require.True(t, snippetNameMatches("hermes", configPath), "the premise: hermes merges this snippet")

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:  home,
		Agent: "hermes",
		// The credential has a value but no proposed secret, so it cannot be
		// replaced by a placeholder.
		ReadBack: changedConfigBack(
			configPath,
			testStaticCredential(configPath, "OPENAI_API_KEY", "sk-unlisted"),
		),
		Logger: logger,
	})

	require.Empty(t, findings)
	require.NotEmpty(t, logger.WarnCalls, "a credential that cannot be replaced must be reported")
}

// TestManagedConfigNeverCarriesAValue pins invariant 3: no field of the finding
// — evidence, write text, target name, or content — holds the static value.
func TestManagedConfigNeverCarriesAValue(t *testing.T) {
	home := t.TempDir()
	const secret = "sk-never-persisted"
	writeManagedConfig(t, home, managedConfigTestPath, "{\n  \"apiKey\": \""+secret+"\"\n}\n")

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:          home,
		Agent:         "opencode2",
		SecretEnvVars: []string{"OPENAI_API_KEY"},
		ReadBack: changedConfigBack(
			managedConfigTestPath,
			testStaticCredential(managedConfigTestPath, "OPENAI_API_KEY", secret),
		),
	})

	require.Len(t, findings, 1)
	finding := findings[0]
	passwordFields := []string{
		finding.Evidence.Summary,
		strings.Join(finding.Evidence.Destinations, "\n"),
		strings.Join(finding.Evidence.Denied, "\n"),
		finding.Evidence.Channel,
		strings.Join(finding.Evidence.HeaderFields, "\n"),
		keyOf(finding.Writes[0]),
		finding.Writes[0].Text,
		finding.Writes[0].ManagedConfig().Name,
		string(finding.Writes[0].ManagedConfig().Content),
	}
	for _, field := range passwordFields {
		require.NotContains(t, field, secret)
	}
}

// TestManagedConfigSkipsAValueItCannotReplace pins the safety net: when a static
// value survives the substitution — here a native-form value that is not the
// right-hand side of an assignment — the file is reported and no finding is
// emitted, so a value never reaches the finding by omission.
func TestManagedConfigSkipsAValueItCannotReplace(t *testing.T) {
	home := t.TempDir()
	const configPath = ".kimi-code/config.toml"
	const secret = "sk-kimi-secret"
	writeManagedConfig(t, home, configPath, "# note that merely mentions "+secret+"\n")
	logger := &termiotest.Mock{}

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:  home,
		Agent: "kimi-code",
		ReadBack: changedConfigBack(
			configPath,
			testStaticCredential(configPath, "MOONSHOT_API_KEY", secret),
		),
		SecretEnvVars: []string{"MOONSHOT_API_KEY"},
		Logger:        logger,
	})

	require.Empty(t, findings)
	require.NotEmpty(t, logger.WarnCalls, "a value the substitution could not replace must be reported")
}

// TestManagedConfigSkipsCredentialStoreForAnyAgent pins invariant 2 for a store
// scoped to another agent: opencode2 inherits and provisions
// .local/share/opencode/auth.json, whose login rule is scoped to agent
// "opencode", so it is absent from Login[] yet present in ConfigPaths. The
// agent-independent store predicate must still refuse it, or the raw credential
// store would be copied back.
func TestManagedConfigSkipsCredentialStoreForAnyAgent(t *testing.T) {
	home := t.TempDir()
	const authPath = ".local/share/opencode/auth.json"
	writeManagedConfig(t, home, authPath, `{"access_token": "sk-store"}`)

	readBack := readback.ReadBack{
		ConfigPaths: []string{authPath},
		Changed:     []string{authPath},
		// Deliberately no Login entry: the store is scoped to agent "opencode",
		// so opencode2's read-back does not classify it a login.
	}

	findings := managedConfigFindings(t, ManagedConfigFacts{Home: home, Agent: "opencode2", ReadBack: readBack})

	require.Empty(t, findings)
}

// TestManagedConfigSkipsAnEscapedStaticValue pins the decode-based safety net: a
// value stored in its escaped form (JSON's \" here, because the value holds a
// quote) is missed by the literal substitution and by a literal search, so only
// the decoded check stops it from reaching the finding.
func TestManagedConfigSkipsAnEscapedStaticValue(t *testing.T) {
	home := t.TempDir()
	const secret = `sk-a"b`
	// The file stores the quote escaped, so the raw bytes hold `sk-a\"b`.
	writeManagedConfig(t, home, managedConfigTestPath, "{\n  \"apiKey\": \"sk-a\\\"b\"\n}\n")
	logger := &termiotest.Mock{}

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:  home,
		Agent: "opencode2",
		ReadBack: changedConfigBack(
			managedConfigTestPath,
			testStaticCredential(managedConfigTestPath, "OPENAI_API_KEY", secret),
		),
		Logger: logger,
	})

	require.Empty(t, findings)
	require.NotEmpty(t, logger.WarnCalls, "an escaped value the substitution missed must be reported")
}

// TestManagedConfigRefusesAValueFromAnotherSource pins the global retention
// check: a candidate is any file the read-back's glob declared (opencode2's
// .config/opencode/* includes AGENTS.md), while substitution is per-file. A
// static value classified from a different file can therefore appear verbatim
// in the candidate; the whole static set, not just the candidate's own
// credentials, must refuse it.
func TestManagedConfigRefusesAValueFromAnotherSource(t *testing.T) {
	home := t.TempDir()
	const sourcePath = ".config/opencode/opencode.jsonc"
	const candidatePath = ".config/opencode/opencode.json5"
	const secret = "sk-cross-source"
	writeManagedConfig(t, home, candidatePath, "{\n  \"note\": \""+secret+"\"\n}\n")
	logger := &termiotest.Mock{}

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:  home,
		Agent: "opencode2",
		ReadBack: readback.ReadBack{
			ConfigPaths: []string{candidatePath},
			Changed:     []string{candidatePath},
			Static:      []readback.Credential{testStaticCredential(sourcePath, "OPENAI_API_KEY", secret)},
		},
		Logger: logger,
	})

	require.Empty(t, findings)
	require.NotEmpty(t, logger.WarnCalls, "a value from another source that survives must be reported")
}

// TestManagedConfigRefusesACredentialWithNoEnvVar pins the empty-env-var
// refusal: a static credential the read-back could not name cannot be replaced
// by a placeholder, so its file yields no finding rather than the raw value.
func TestManagedConfigRefusesACredentialWithNoEnvVar(t *testing.T) {
	home := t.TempDir()
	const secret = "sk-unscoped"
	writeManagedConfig(t, home, managedConfigTestPath, "{\n  \"apiKey\": \""+secret+"\"\n}\n")
	logger := &termiotest.Mock{}

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:     home,
		Agent:    "opencode2",
		ReadBack: changedConfigBack(managedConfigTestPath, testStaticCredential(managedConfigTestPath, "", secret)),
		Logger:   logger,
	})

	require.Empty(t, findings)
	require.NotEmpty(t, logger.WarnCalls, "a credential with no env-var name must be reported")
}

// TestManagedConfigUsesNativeEnvIndirection pins the per-harness escape (#749):
// kimi reads no key from the process environment, so its write-back rewrites
// "api_key = \"<value>\"" to "api_key_env = \"<ENVVAR>\"" and emits no ${VAR}
// literal.
func TestManagedConfigUsesNativeEnvIndirection(t *testing.T) {
	home := t.TempDir()
	const configPath = ".kimi-code/config.toml"
	const secret = "sk-kimi-secret"
	writeManagedConfig(t, home, configPath, `api_key = "`+secret+`"`+"\n")

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:  home,
		Agent: "kimi-code",
		ReadBack: changedConfigBack(
			configPath,
			testStaticCredential(configPath, "MOONSHOT_API_KEY", secret),
		),
		SecretEnvVars: []string{"MOONSHOT_API_KEY"},
	})

	require.Len(t, findings, 1)
	content := string(findings[0].Writes[0].ManagedConfig().Content)
	require.Contains(t, content, `api_key_env = "MOONSHOT_API_KEY"`)
	require.NotContains(t, content, "${", "the native form is not a ${VAR} literal")
	require.NotContains(t, content, secret)
}

// TestManagedConfigNativeIndirectionRewritesKeyForms pins the native rewrite's
// key handling for a quoted key ("api_key" = "…") and a dotted key
// (providers.x.api_key = "…"): the whole key token is replaced, including a
// quoted key's closing quote, so no dangling quote corrupts the output.
func TestManagedConfigNativeIndirectionRewritesKeyForms(t *testing.T) {
	const configPath = ".kimi-code/config.toml"
	const secret = "sk-kimi-secret"

	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "unquoted key",
			content: `api_key = "` + secret + `"` + "\n",
			want:    `api_key_env = "MOONSHOT_API_KEY"`,
		},
		{
			name:    "quoted key",
			content: `"api_key" = "` + secret + `"` + "\n",
			want:    `api_key_env = "MOONSHOT_API_KEY"`,
		},
		{
			name:    "dotted key",
			content: `providers.x.api_key = "` + secret + `"` + "\n",
			want:    `providers.x.api_key_env = "MOONSHOT_API_KEY"`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			writeManagedConfig(t, home, configPath, test.content)

			findings := managedConfigFindings(t, ManagedConfigFacts{
				Home:  home,
				Agent: "kimi-code",
				ReadBack: changedConfigBack(
					configPath,
					testStaticCredential(configPath, "MOONSHOT_API_KEY", secret),
				),
				SecretEnvVars: []string{"MOONSHOT_API_KEY"},
			})

			require.Len(t, findings, 1)
			content := string(findings[0].Writes[0].ManagedConfig().Content)
			require.Contains(t, content, test.want)
			require.NotContains(t, content, secret)
		})
	}
}

// TestManagedConfigIgnoresAStaticCredentialWithNoValue pins that a static
// credential with no value is not a secret: it contributes nothing to the
// substitution, so the file is written back rather than refused.
func TestManagedConfigIgnoresAStaticCredentialWithNoValue(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath, "{\n  \"model\": \"sonnet\"\n}\n")

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:  home,
		Agent: "opencode2",
		ReadBack: changedConfigBack(
			managedConfigTestPath,
			testStaticCredential(managedConfigTestPath, "OPENAI_API_KEY", ""),
		),
	})

	require.Len(t, findings, 1)
	require.NotContains(t, string(findings[0].Writes[0].ManagedConfig().Content), "${")
	require.Empty(t, findings[0].Writes[0].ManagedConfig().RequiresEnvVars,
		"a substituteless file declares no dependency")
}

// TestManagedConfigUnknownAgentUsesTheDefaultPlaceholder pins that an Agent name
// resolving to no profile falls back to the default ${ENVVAR} form rather than a
// harness-specific one.
func TestManagedConfigUnknownAgentUsesTheDefaultPlaceholder(t *testing.T) {
	home := t.TempDir()
	const secret = "sk-unknown-agent"
	writeManagedConfig(t, home, managedConfigTestPath, "{\n  \"apiKey\": \""+secret+"\"\n}\n")

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:          home,
		Agent:         "no-such-agent",
		SecretEnvVars: []string{"OPENAI_API_KEY"},
		ReadBack: changedConfigBack(
			managedConfigTestPath,
			testStaticCredential(managedConfigTestPath, "OPENAI_API_KEY", secret),
		),
	})

	require.Len(t, findings, 1)
	require.Contains(t, string(findings[0].Writes[0].ManagedConfig().Content), "${OPENAI_API_KEY}")
}

// TestManagedConfigRecordsTheReferencedSecrets pins that a managed-config finding
// carries the env-var names its content references: the dependency the applier
// checks, so the file is installed only once each is declared.
func TestManagedConfigRecordsTheReferencedSecrets(t *testing.T) {
	home := t.TempDir()
	const secret = "sk-referenced"
	writeManagedConfig(t, home, managedConfigTestPath, "{\n  \"apiKey\": \""+secret+"\"\n}\n")

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:          home,
		Agent:         "opencode2",
		SecretEnvVars: []string{"OPENAI_API_KEY"},
		ReadBack: changedConfigBack(
			managedConfigTestPath,
			testStaticCredential(managedConfigTestPath, "OPENAI_API_KEY", secret),
		),
	})

	require.Len(t, findings, 1)
	require.Equal(t, []string{"OPENAI_API_KEY"}, findings[0].Writes[0].ManagedConfig().RequiresEnvVars)
}

// TestRequiredEnvVarsSelectsOnlyAllowedNonEmptyNames pins the dependency set: an
// empty name is not a placeholder and a name the analysis does not allow is not
// substituted, so neither can become a dependency the applier checks.
func TestRequiredEnvVarsSelectsOnlyAllowedNonEmptyNames(t *testing.T) {
	names := requiredEnvVars([]readback.Credential{
		testStaticCredential(managedConfigTestPath, "", "sk-nameless"),
		testStaticCredential(managedConfigTestPath, "OTHER_KEY", "sk-other"),
		testStaticCredential(managedConfigTestPath, "OPENAI_API_KEY", "sk-openai"),
	}, map[string]bool{"OPENAI_API_KEY": true})

	require.Equal(t, []string{"OPENAI_API_KEY"}, names)
}

// TestManagedConfigRefusesAConflictedNameEvenWhenAllowed: a file holding a
// credential whose env-var name two sources claim with different values, hosts,
// or header scopes is refused whole, even when the name is allowed (say by an
// exposed-key finding), because substituting it would scope one value to the
// other's hosts.
func TestManagedConfigRefusesAConflictedNameEvenWhenAllowed(t *testing.T) {
	home := t.TempDir()
	const secret = "sk-one"
	writeManagedConfig(t, home, managedConfigTestPath, "{\n  \"apiKey\": \""+secret+"\"\n}\n")
	logger := &termiotest.Mock{}

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:          home,
		Agent:         "opencode2",
		SecretEnvVars: []string{"OPENAI_API_KEY"},
		Logger:        logger,
		ReadBack: changedConfigBack(
			managedConfigTestPath,
			testStaticCredential(managedConfigTestPath, "OPENAI_API_KEY", secret),
			testStaticCredential(".env", "OPENAI_API_KEY", "sk-other"),
		),
	})

	require.Empty(t, findings, "a conflicted name is refused, not substituted")
	require.Len(t, logger.WarnCalls, 1, "the refusal is reported")
	require.Contains(t, logger.WarnCalls[0], "OPENAI_API_KEY")
	require.Contains(t, logger.WarnCalls[0], managedConfigTestPath)
}

// TestManagedConfigRefusesAHeaderOnlyConflictedName: a file holding a credential
// whose env-var name two sources claim with the same value and hosts but a
// different header field is refused whole — the write-back shares the proposal's
// conflict rule, so the header scope the proposal refuses is one the write-back
// will not substitute.
func TestManagedConfigRefusesAHeaderOnlyConflictedName(t *testing.T) {
	home := t.TempDir()
	const secret = "sk-same"
	writeManagedConfig(t, home, managedConfigTestPath, "{\n  \"apiKey\": \""+secret+"\"\n}\n")
	logger := &termiotest.Mock{}

	inFile := testStaticCredential(managedConfigTestPath, "OPENAI_API_KEY", secret)
	inFile.Field = "authorization"
	inEnv := testStaticCredential(".env", "OPENAI_API_KEY", secret)
	inEnv.Field = "x-api-key"

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:          home,
		Agent:         "opencode2",
		SecretEnvVars: []string{"OPENAI_API_KEY"},
		Logger:        logger,
		ReadBack:      changedConfigBack(managedConfigTestPath, inFile, inEnv),
	})

	require.Empty(t, findings, "a header-only conflict is refused, not substituted")
	require.Len(t, logger.WarnCalls, 1, "the refusal is reported")
	require.Contains(t, logger.WarnCalls[0], "OPENAI_API_KEY")
}

// TestManagedConfigKeepsGoingAfterAConflictedFile: a refused file does not stop
// the batch; a later changed file with an agreeing credential is still written
// back.
func TestManagedConfigKeepsGoingAfterAConflictedFile(t *testing.T) {
	home := t.TempDir()
	const conflictedValue = "sk-conflicted"
	writeManagedConfig(t, home, managedConfigTestPath, "{\n  \"apiKey\": \""+conflictedValue+"\"\n}\n")
	const cleanPath = ".config/opencode/opencode.clean.jsonc"
	const cleanValue = "sk-clean"
	writeManagedConfig(t, home, cleanPath, "{\n  \"apiKey\": \""+cleanValue+"\"\n}\n")

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:          home,
		Agent:         "opencode2",
		SecretEnvVars: []string{"OPENAI_API_KEY", "MOONSHOT_API_KEY"},
		ReadBack: readback.ReadBack{
			ConfigPaths: []string{managedConfigTestPath, cleanPath},
			Changed:     []string{managedConfigTestPath, cleanPath},
			Static: []readback.Credential{
				testStaticCredential(managedConfigTestPath, "OPENAI_API_KEY", conflictedValue),
				testStaticCredential(".env", "OPENAI_API_KEY", "sk-other"),
				testStaticCredential(cleanPath, "MOONSHOT_API_KEY", cleanValue),
			},
		},
	})

	require.Len(t, findings, 1, "the conflicted file is refused and the clean one is processed")
	require.Equal(t, "opencode.clean.jsonc", findings[0].Writes[0].ManagedConfig().Name)
}

// TestManagedConfigSkipsANonSnippetName pins that a candidate the agent's
// snippet pattern does not match is not proposed: provisioning merges only
// snippet-matching files, so opencode's config-family "config.json" (a mirror
// name, not a snippet) would be a managed write the next run never reads. The
// snippet-matching sibling is still proposed.
func TestManagedConfigSkipsANonSnippetName(t *testing.T) {
	home := t.TempDir()
	const mirrorPath = ".config/opencode/config.json"
	const snippetPath = ".config/opencode/opencode.jsonc"
	writeManagedConfig(t, home, mirrorPath, "{\n  \"model\": \"sonnet\"\n}\n")
	writeManagedConfig(t, home, snippetPath, "{\n  \"model\": \"sonnet\"\n}\n")
	logger := &termiotest.Mock{}

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:  home,
		Agent: "opencode2",
		ReadBack: readback.ReadBack{
			ConfigPaths: []string{mirrorPath, snippetPath},
			Changed:     []string{mirrorPath, snippetPath},
		},
		Logger: logger,
	})

	require.Len(t, findings, 1)
	require.Equal(t, "opencode.jsonc", findings[0].Writes[0].ManagedConfig().Name)
	require.NotEmpty(t, logger.WarnCalls, "a non-snippet candidate must be reported")
}

// TestManagedConfigRefusesAFileThatDoesNotDecode pins the decode-error safety
// net: a candidate with a known format whose content does not parse cannot be
// walked for an escaped value, so it is reported and no finding is emitted — a
// value must never reach the managed config by omission.
func TestManagedConfigRefusesAFileThatDoesNotDecode(t *testing.T) {
	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath, "[1, 2\n")
	logger := &termiotest.Mock{}

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:     home,
		Agent:    "opencode2",
		ReadBack: changedConfigBack(managedConfigTestPath),
		Logger:   logger,
	})

	require.Empty(t, findings)
	require.NotEmpty(t, logger.WarnCalls, "an undecodable candidate must be reported")
}

// TestManagedConfigRefusesACredentialThatWillNotBeASecret pins the placeholder
// invariant: the write-back substitutes a credential only when the analysis will
// propose it as an env.secret.yaml entry. A credential that will not become a
// secret leaves the file refused, so it never carries an orphan ${ENVVAR}
// placeholder (the harness would send the literal) or a raw sibling value.
func TestManagedConfigRefusesACredentialThatWillNotBeASecret(t *testing.T) {
	home := t.TempDir()
	const secret = "sk-unscoped"
	writeManagedConfig(t, home, managedConfigTestPath, "{\n  \"apiKey\": \""+secret+"\"\n}\n")
	logger := &termiotest.Mock{}

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:  home,
		Agent: "opencode2",
		ReadBack: changedConfigBack(
			managedConfigTestPath,
			testStaticCredential(managedConfigTestPath, "OPENAI_API_KEY", secret),
		),
		// No SecretEnvVars: the credential has no host, so no secret is proposed.
		Logger: logger,
	})

	require.Empty(t, findings)
	require.NotEmpty(t, logger.WarnCalls, "a credential that will not be a secret must be reported")
}

// TestManagedConfigNativeIndirectionLeavesAnEnvTableKey pins that the native
// rewrite does not rename an assignment whose key is already the env-var name.
// kimi's env-table entry KIMI_API_KEY = "<value>" must keep its key and take the
// ${ENVVAR} placeholder; renaming it to api_key_env would drop the credential.
func TestManagedConfigNativeIndirectionLeavesAnEnvTableKey(t *testing.T) {
	home := t.TempDir()
	const configPath = ".kimi-code/config.toml"
	const secret = "sk-declared"
	writeManagedConfig(t, home, configPath, "[providers.x.env]\nKIMI_API_KEY = \""+secret+"\"\n")

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:  home,
		Agent: "kimi-code",
		ReadBack: changedConfigBack(
			configPath,
			testStaticCredential(configPath, "KIMI_API_KEY", secret),
		),
		SecretEnvVars: []string{"KIMI_API_KEY"},
	})

	require.Len(t, findings, 1)
	content := string(findings[0].Writes[0].ManagedConfig().Content)
	require.Contains(t, content, `KIMI_API_KEY = "${KIMI_API_KEY}"`)
	require.NotContains(t, content, "api_key_env", "the env-var key is not renamed to the indirection key")
	require.NotContains(t, content, secret)
}

// TestManagedConfigReplacesPrefixValuesLongestFirst pins the substitution order:
// when one value is a prefix of another in the same file, the longer value is
// replaced first, so the shorter one cannot corrupt it into a placeholder
// followed by the longer value's tail.
func TestManagedConfigReplacesPrefixValuesLongestFirst(t *testing.T) {
	home := t.TempDir()
	const short = "sk-abc"
	const long = "sk-abcdef"
	writeManagedConfig(t, home, managedConfigTestPath, "{\n  \"a\": \""+short+"\",\n  \"b\": \""+long+"\"\n}\n")

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:          home,
		Agent:         "opencode2",
		SecretEnvVars: []string{"A_API_KEY", "B_API_KEY"},
		ReadBack: changedConfigBack(
			managedConfigTestPath,
			testStaticCredential(managedConfigTestPath, "A_API_KEY", short),
			testStaticCredential(managedConfigTestPath, "B_API_KEY", long),
		),
	})

	require.Len(t, findings, 1)
	content := string(findings[0].Writes[0].ManagedConfig().Content)
	require.Contains(t, content, "${B_API_KEY}", "the longer value keeps its own placeholder")
	require.NotContains(t, content, "${A_API_KEY}def", "the shorter value must not corrupt the longer one")
	require.NotContains(t, content, short)
	require.NotContains(t, content, long)
}

// TestManagedConfigRefusesAnEscapedValueInAnArray pins the decoded check's array
// walk: a value stored in its escaped form (the value holds a quote) inside a
// JSON array is missed by the literal search, so only the decoded walk refuses
// it.
func TestManagedConfigRefusesAnEscapedValueInAnArray(t *testing.T) {
	home := t.TempDir()
	const secret = `sk-a"b`
	// The array element stores the quote escaped, so the raw bytes hold `sk-a\"b`.
	writeManagedConfig(t, home, managedConfigTestPath, "{\n  \"keys\": [\"sk-a\\\"b\"]\n}\n")
	logger := &termiotest.Mock{}

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:  home,
		Agent: "opencode2",
		ReadBack: changedConfigBack(
			managedConfigTestPath,
			testStaticCredential(managedConfigTestPath, "OPENAI_API_KEY", secret),
		),
		SecretEnvVars: []string{"OPENAI_API_KEY"},
		Logger:        logger,
	})

	require.Empty(t, findings)
	require.NotEmpty(t, logger.WarnCalls, "an escaped value in an array must be reported")
}

// TestManagedConfigIgnoresAnEmptyValueEvenWhenProposedAsASecret pins that an
// empty value is never a secret and never substituted: even with its env-var
// name proposed as a secret, the file is written back byte-for-byte, never
// corrupted by a replace of the empty string and never refused by the
// value-remains check.
func TestManagedConfigIgnoresAnEmptyValueEvenWhenProposedAsASecret(t *testing.T) {
	home := t.TempDir()
	const content = "{\n  \"model\": \"sonnet\"\n}\n"
	writeManagedConfig(t, home, managedConfigTestPath, content)

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:          home,
		Agent:         "opencode2",
		SecretEnvVars: []string{"OPENAI_API_KEY"},
		ReadBack: changedConfigBack(
			managedConfigTestPath,
			testStaticCredential(managedConfigTestPath, "OPENAI_API_KEY", ""),
		),
	})

	require.Len(t, findings, 1)
	require.JSONEq(t, content, string(findings[0].Writes[0].ManagedConfig().Content))
}

// TestManagedConfigRefusesAnEscapedStaticValueInAKey pins the decoded walk's
// key check: a value stored in its escaped form as a JSON key (the value holds a
// quote) is missed by the literal search, so only the decoded walk catches it
// and refuses the file.
func TestManagedConfigRefusesAnEscapedStaticValueInAKey(t *testing.T) {
	home := t.TempDir()
	const secret = `sk-a"b`
	// The key stores the quote escaped, so the raw bytes hold `sk-a\"b`.
	writeManagedConfig(t, home, managedConfigTestPath, "{\n  \"sk-a\\\"b\": \"x\"\n}\n")
	logger := &termiotest.Mock{}

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:          home,
		Agent:         "opencode2",
		SecretEnvVars: []string{"OPENAI_API_KEY"},
		ReadBack: changedConfigBack(
			managedConfigTestPath,
			testStaticCredential(managedConfigTestPath, "OPENAI_API_KEY", secret),
		),
		Logger: logger,
	})

	require.Empty(t, findings)
	require.NotEmpty(t, logger.WarnCalls, "an escaped value stored as a key must be reported")
}

// TestManagedConfigRefusesAYAMLFileWithANonStringKey pins the strict transfer
// policy: a YAML mapping with a non-string key is ambiguous, so the file is
// refused whole rather than written back with the strict check bypassed.
func TestManagedConfigRefusesAYAMLFileWithANonStringKey(t *testing.T) {
	home := t.TempDir()
	const configPath = ".hermes/config.yaml"
	writeManagedConfig(t, home, configPath, "model:\n  provider: openai\n  123: x\n")

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:     home,
		Agent:    "hermes",
		ReadBack: changedConfigBack(configPath),
	})

	require.Empty(t, findings)
}

// TestManagedConfigRefusesAnEscapedValueBehindANonStringKey pins the decoded
// walk against YAML's nested map[any]any: a mapping that has a non-string key
// decodes to map[any]any rather than map[string]any, so an escaped value beneath
// it is missed by the literal search and only the walk can refuse the file.
func TestManagedConfigRefusesAnEscapedValueBehindANonStringKey(t *testing.T) {
	home := t.TempDir()
	const configPath = ".hermes/config.yaml"
	const secret = `sk-a"b`
	// The value is stored escaped and the enclosing mapping has an int key, so
	// it decodes to map[any]any.
	writeManagedConfig(t, home, configPath, "model:\n  provider: openai\n  api_key: \"sk-a\\\"b\"\n  123: x\n")
	logger := &termiotest.Mock{}

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Home:          home,
		Agent:         "hermes",
		SecretEnvVars: []string{"OPENAI_API_KEY"},
		ReadBack: changedConfigBack(
			configPath,
			testStaticCredential(configPath, "OPENAI_API_KEY", secret),
		),
		Logger: logger,
	})

	require.Empty(t, findings)
	require.NotEmpty(t, logger.WarnCalls, "an escaped value behind a non-string key must be reported")
}

// snippetlessAgent is a registered stub that does not implement
// agent.ConfigMerger, so tests can drive the "no snippet pattern" branch.
type snippetlessAgent struct{ name string }

func (a snippetlessAgent) Name() string             { return a.name }
func (snippetlessAgent) ConfigDirName() string      { return "snippetless" }
func (snippetlessAgent) Experimental() bool         { return false }
func (snippetlessAgent) ImageSpec() agent.ImageSpec { return agent.ImageSpec{} }

// withSnippetlessAgent registers the stub under name for the test, restoring the
// built-in afterward.
func withSnippetlessAgent(t *testing.T, name string) {
	t.Helper()
	original, ok := agent.Lookup(name)
	if !ok {
		t.Fatalf("%s must be a registered agent", name)
	}
	agent.Register(snippetlessAgent{name: name})
	t.Cleanup(func() { agent.Register(original) })
}

// TestSnippetNameMatchesIsPermissiveWithoutASnippetPattern pins the guard: an
// agent that declares no snippet pattern is not second-guessed, so a candidate
// is not dropped on a pattern the agent never stated.
func TestSnippetNameMatchesIsPermissiveWithoutASnippetPattern(t *testing.T) {
	withSnippetlessAgent(t, "codex")

	require.True(t, snippetNameMatches("codex", ".config/codex/anything.txt"))
}

func TestStrictWriteBackOnlyUnderTheSwitch(t *testing.T) {
	facts, ui := strictFacts(t, `{"share":"manual"}`, `{"share":"auto"}`)
	facts.StrictTransfer = false

	require.Len(t, managedConfigFindings(t, facts), 1, "the heuristic write-back copies the file")
	require.Empty(t, ui.WarnCalls)
}

func TestReadManagedFile(t *testing.T) {
	directory := t.TempDir()

	t.Run("a regular file is read whole", func(t *testing.T) {
		path := filepath.Join(directory, "regular.json")
		require.NoError(t, os.WriteFile(path, []byte(`{"a":1}`), 0o600))
		content, ok, err := ReadManagedFile(path)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, `{"a":1}`, string(content))
	})

	t.Run("a missing file reads nothing and is no error", func(t *testing.T) {
		content, ok, err := ReadManagedFile(filepath.Join(directory, "missing.json"))
		require.NoError(t, err)
		require.False(t, ok)
		require.Nil(t, content)
	})

	t.Run("a dangling symlink reads nothing and is no error", func(t *testing.T) {
		path := filepath.Join(directory, "dangling.json")
		require.NoError(t, os.Symlink(filepath.Join(directory, "nowhere"), path))
		_, ok, err := ReadManagedFile(path)
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("a directory is a special entry and reads nothing", func(t *testing.T) {
		content, ok, err := ReadManagedFile(directory)
		require.NoError(t, err)
		require.False(t, ok)
		require.Nil(t, content)
	})

	t.Run("a FIFO is refused rather than waited on", func(t *testing.T) {
		path := filepath.Join(directory, "fifo.json")
		require.NoError(t, syscall.Mkfifo(path, 0o600))
		_, ok, err := ReadManagedFile(path)
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("an open failure other than absence is returned", func(t *testing.T) {
		file := filepath.Join(directory, "plain.txt")
		require.NoError(t, os.WriteFile(file, nil, 0o600))
		content, ok, err := ReadManagedFile(filepath.Join(file, "child.json"))
		require.Error(t, err)
		require.False(t, ok)
		require.Nil(t, content)
	})

	t.Run("a file past the cap is read one byte beyond it", func(t *testing.T) {
		path := filepath.Join(directory, "large.json")
		require.NoError(t, os.WriteFile(path, make([]byte, readback.MaxHashedBytes+10), 0o600))
		content, ok, err := ReadManagedFile(path)
		require.NoError(t, err)
		require.True(t, ok)
		require.Len(t, content, readback.MaxHashedBytes+1)
	})

	t.Run("a read fault is returned with ok false", func(t *testing.T) {
		path := filepath.Join(directory, "fault.json")
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
		original := readManagedContent
		t.Cleanup(func() { readManagedContent = original })
		readManagedContent = func(io.Reader) ([]byte, error) { return nil, errors.New("i/o fault") }
		content, ok, err := ReadManagedFile(path)
		require.ErrorContains(t, err, "i/o fault")
		require.False(t, ok)
		require.Nil(t, content)
	})
}

func TestStrictCodexWriteBackRefusesWithoutABaseline(t *testing.T) {
	const configPath = ".codex/config.toml"
	configpathstest.WithMockConfigPaths(t)
	home := t.TempDir()
	writeManagedConfig(t, home, configPath, `model = "gpt-5.6"`)
	logger := &termiotest.Mock{}

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Paths: configpaths.Get(), Slug: "slug", Home: home, Agent: "codex", Logger: logger,
		StrictTransfer: true, ReadBack: changedConfigBack(configPath),
	})

	require.Empty(t, findings)
	require.Equal(t, []string{transfer.RenderBaseline("codex", transfer.ReasonBaselineMissing)}, logger.WarnCalls)
}

func TestCodexSessionConfigIsStillWrittenBackWithoutTheSwitch(t *testing.T) {
	const configPath = ".codex/config.toml"
	const session = "model = \"a\"\n[hooks.state.x]\ntrusted_hash = \"h\"\n"
	configpathstest.WithMockConfigPaths(t)
	home := t.TempDir()
	writeManagedConfig(t, home, configPath, session)

	findings := managedConfigFindings(t, ManagedConfigFacts{
		Paths: configpaths.Get(), Slug: "slug", Home: home, Agent: "codex", ReadBack: changedConfigBack(configPath),
	})

	require.Len(t, findings, 1)
	require.Equal(t, session, string(findings[0].Writes[0].ManagedConfig().Content))
}

// TestManagedConfigNeverCarriesAPiHeaderToken: a token pi sends under a header
// name that marks no secret is classified, so no file of the session that holds
// it is written back, and its provider and MCP files are never copied.
func TestManagedConfigNeverCarriesAPiHeaderToken(t *testing.T) {
	const token = "q7Rk2mVx9TzLp4Ws"
	cases := map[string]struct {
		settings string
		want     []string
	}{
		"settings without the token": {`{"theme":"dark"}`, []string{"settings.json"}},
		"settings holding the token": {`{"shellCommandPrefix":"export T=` + token + `;"}`, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			writeManagedConfig(t, home, ".pi/agent/settings.json", tc.settings)
			writeManagedConfig(t, home, ".pi/agent/models.json",
				`{"providers":{"acme":{"baseUrl":"https://api.acme.example","headers":{"X-Trace":"`+token+`"}}}}`)
			writeManagedConfig(t, home, ".pi/agent/mcp.json",
				`{"mcpServers":{"r":{"url":"https://mcp.example.com","headers":{"X-Session":"`+token+`"}}}}`)
			readBack, err := readback.Read(home, "pi", readback.Manifest{})
			require.NoError(t, err)

			findings := managedConfigFindings(t, ManagedConfigFacts{
				Home: home, Agent: "pi", ReadBack: readBack,
				SecretEnvVars: []string{"ACME_X_TRACE", "MCP_R_X_SESSION"},
			})

			var written []string
			for _, finding := range findings {
				config := finding.Writes[0].ManagedConfig()
				written = append(written, config.Name)
				require.NotContains(t, string(config.Content), token)
			}
			require.Equal(t, tc.want, written)
		})
	}
}
