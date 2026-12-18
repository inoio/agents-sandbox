package analyser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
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

func exposedKeyFindingFor(t *testing.T, key readback.ExposedKey) Finding {
	t.Helper()
	//exhaustruct:ignore // only the exposed key matters
	findings := ObservationFindings(SessionFacts{
		ReadBack: readback.ReadBack{Exposed: []readback.ExposedKey{key}},
		Current:  narrowNone(),
	})
	require.Len(t, findings, 1)
	return findings[0]
}

func TestObservationFindingsMoveAnExposedCodexKeyIntoASecretAndAProvisionedStore(t *testing.T) {
	t.Parallel()

	finding := exposedKeyFindingFor(t, exposedCodexKey)

	require.Equal(t, "An API key is stored in plain text in ~/.codex/auth.json on the home volume.",
		finding.Evidence.Summary)
	require.Equal(t, []string{"api.openai.com"}, finding.Evidence.Destinations)
	require.NotEmpty(t, finding.EvidenceHash)
	require.Len(t, finding.Writes, 2)
	secret := finding.Writes[0]
	require.Equal(t, ScopePerSlugUser, secret.Scope)
	//exhaustruct:ignore // the value is resolved at apply time
	require.Equal(t, &SecretWrite{EnvVar: "OPENAI_API_KEY", Provider: "openai", Hosts: []string{"api.openai.com"}},
		secret.Secret())
	store := finding.Writes[1]
	require.Equal(t, &HomeFileWrite{
		Target:  ".codex/auth.json",
		Name:    "codex-auth.json",
		Content: []byte(provisionedCodexStore),
	}, store.HomeFile())
	for _, write := range finding.Writes {
		require.NotContains(t, write.Text, "sk-proj-real", "the key never reaches the proposal text")
	}
	require.NotContains(t, string(store.HomeFile().Content), "sk-proj-real")
}

func TestObservationFindingsMoveAnExposedClaudeKeyIntoASecretWithItsFollowUp(t *testing.T) {
	t.Parallel()

	finding := exposedKeyFindingFor(t, exposedClaudeKey)

	require.Len(t, finding.Writes, 2)
	require.Equal(t, "ANTHROPIC_API_KEY", finding.Writes[0].Secret().EnvVar)
	require.Nil(t, finding.Writes[0].HomeFile())
	require.True(t, writeOnlyRendersText(finding.Writes[1]))
	require.Equal(t, "Run /logout once.", finding.Writes[1].Text)
}

// TestObservationFindingsMoveAKeyOutOfAKeptRenewingLoginAndSaySo: a store the
// launcher keeps at startup cannot take the placeholder, so the proposal keeps
// its store write and adds the one-time instruction to remove the key in the VM.
func TestObservationFindingsMoveAKeyOutOfAKeptRenewingLoginAndSaySo(t *testing.T) {
	t.Parallel()
	key := exposedCodexKey
	key.FollowUp = "Remove OPENAI_API_KEY from ~/.codex/auth.json inside the VM."

	finding := exposedKeyFindingFor(t, key)

	require.Len(t, finding.Writes, 3)
	require.Equal(t, "OPENAI_API_KEY", finding.Writes[0].Secret().EnvVar)
	require.NotNil(t, finding.Writes[1].HomeFile())
	require.True(t, writeOnlyRendersText(finding.Writes[2]))
	require.Equal(t, key.FollowUp, finding.Writes[2].Text)
}

// TestObservationFindingsSkipAnExposedKeyForAConflictedName: a name two static
// sources claim with a different value, host, or header scope is ambiguous and is
// refused rather than migrated — including an exposed login store that holds a
// plain-text key for the same name. The exposed-key finding would otherwise emit
// both a secret write and its store-provisioning write for the refused name,
// contradicting the guarantee that a conflicted name is neither proposed nor
// substituted anywhere. The conflict's own report finding is still emitted.
func TestObservationFindingsSkipAnExposedKeyForAConflictedName(t *testing.T) {
	t.Parallel()

	findings := ObservationFindings(SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{
			Exposed: []readback.ExposedKey{exposedCodexKey},
			Static: []readback.Credential{
				staticCredential("sk-one", "api.openai.com"),
				staticCredential("sk-two", "api.openai.com"),
			},
		},
	})

	require.Len(t, findings, 1, "only the conflict's report finding is emitted")
	require.Empty(t, findings[0].Writes, "the conflicted name proposes no write")
	require.Contains(t, findings[0].Evidence.Summary, exposedCodexKey.EnvVar)
	require.Contains(t, findings[0].Evidence.Summary, "it is not migrated")
}

// A plain-text login key and a static credential propose the same env secret,
// so a pair that disagrees on the value or the host set is ambiguous and the name
// is refused. The login key carries no header-field hint, so the static
// credential's header hint alone never makes the pair disagree.
func TestObservationFindingsRefuseAnExposedKeyThatDisagreesWithAStaticCredential(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		static       readback.Credential
		wantConflict bool
	}{
		"different value":      {staticCredential("sk-other", "api.openai.com"), true},
		"different hosts":      {staticCredential(exposedCodexKey.Value, "proxy.example"), true},
		"same value and hosts": {staticCredential(exposedCodexKey.Value, "api.openai.com"), false},
		"empty static value":   {staticCredential("", "proxy.example"), false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			findings := ObservationFindings(SessionFacts{
				Current: narrowNone(),
				ReadBack: readback.ReadBack{
					Static:  []readback.Credential{tc.static},
					Exposed: []readback.ExposedKey{exposedCodexKey},
				},
			})

			if tc.wantConflict {
				require.Len(t, findings, 1, "only the conflict's report finding is emitted")
				require.Empty(t, findings[0].Writes, "the conflicted name proposes no write")
				require.Contains(t, findings[0].Evidence.Summary, "it is not migrated")
				return
			}
			require.NotEmpty(t, findings)
			require.NotEmpty(t, findings[len(findings)-1].Writes, "an agreeing login key is still moved")
			require.NotNil(t, findings[len(findings)-1].Writes[0].Secret())
		})
	}
}

// Two login stores holding different keys for one env-var name are as ambiguous
// as two static credentials; with no static source to report it, the conflict is
// reported once by the exposed-key findings.
func TestObservationFindingsRefuseTwoExposedKeysThatDisagree(t *testing.T) {
	t.Parallel()

	other := exposedCodexKey
	other.Source = ".config/other/auth.json"
	other.Value = "sk-proj-other"

	findings := ObservationFindings(SessionFacts{
		Current:  narrowNone(),
		ReadBack: readback.ReadBack{Exposed: []readback.ExposedKey{exposedCodexKey, other}},
	})

	require.Len(t, findings, 1, "one report per conflicted name")
	require.Empty(t, findings[0].Writes)
	require.Contains(t, findings[0].Evidence.Summary, exposedCodexKey.EnvVar)
}

// TestObservationFindingsKeepAnExposedKeyForAnUnconflictedName: the skip is
// scoped to the conflicted name alone, so an exposed key whose env-var name no
// static conflict claims still produces its secret and store writes even while a
// different name is conflicted.
func TestObservationFindingsKeepAnExposedKeyForAnUnconflictedName(t *testing.T) {
	t.Parallel()

	conflictedFirst := staticCredential("sk-one", "api.anthropic.com")
	conflictedFirst.EnvVar = "ANTHROPIC_API_KEY"
	conflictedSecond := staticCredential("sk-two", "api.anthropic.com")
	conflictedSecond.EnvVar = "ANTHROPIC_API_KEY"

	findings := ObservationFindings(SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{
			Exposed: []readback.ExposedKey{exposedCodexKey},
			Static:  []readback.Credential{conflictedFirst, conflictedSecond},
		},
	})

	require.Len(t, findings, 2, "the conflict report and the unconflicted exposed key")
	require.Empty(t, findings[0].Writes, "the conflicted name proposes no write")
	require.Len(t, findings[1].Writes, 2, "an unconflicted exposed key keeps its secret and store writes")
	require.Equal(t, "OPENAI_API_KEY", findings[1].Writes[0].Secret().EnvVar)
}

func TestProvisionedStoreName(t *testing.T) {
	t.Parallel()
	for source, name := range map[string]string{
		".codex/auth.json":      "codex-auth.json",
		"./.codex//auth.json":   "codex-auth.json",
		".config/tool/key.json": "config-tool-key.json",
	} {
		require.Equal(t, name, provisionedStoreName(source), source)
	}
}

// TestApplySavesAnExposedCodexKeyAsASecretAndAKeepLoginHomeEntry applies the
// proposal end to end: the key lands in env.secret.yaml under the placeholder
// the provisioned store carries, and the per-slug config maps auth.json to the
// provisioned copy with keep-login, as homeconfig reads it back.
func TestApplySavesAnExposedCodexKeyAsASecretAndAKeepLoginHomeEntry(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, answered := interactiveUI()

	results := Apply([]Finding{exposedKeyFindingFor(t, exposedCodexKey)}, ApplyOptions{
		Paths: cp, Slug: testSlug, Agent: "codex", UI: ui, Mode: options.ModeRun,
		SecretValue: func(write SecretWrite) (string, bool) {
			return exposedCodexKey.Value, write.EnvVar == exposedCodexKey.EnvVar
		},
	})

	require.Equal(t, OutcomeApplied, results[0].Outcome, results[0].Err)
	require.Equal(t, 1, *answered, "the secret and the store are accepted together")
	slugDir := cp.UserSlugConfigDir(testSlug)
	require.Equal(t, []string{slugDir, slugDir}, results[0].WroteDirs)
	info, statErr := os.Stat(filepath.Join(slugDir, "home", "codex-auth.json"))
	require.NoError(t, statErr)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "the provisioned store is private")
	specs := envsecret.ParseSecretSpecYAML(filepath.Join(slugDir, "env.secret.yaml"), &termiotest.Mock{})
	require.Equal(t, "sk-proj-real", specs["OPENAI_API_KEY"].Value)
	require.Equal(t, "${OPENAI_API_KEY}", specs["OPENAI_API_KEY"].Placeholder)
	require.Equal(t, []string{"api.openai.com"}, specs["OPENAI_API_KEY"].Hosts)

	files, missing, _, err := homeconfig.BuildHomeFilesWithModes([]string{slugDir}, "/home/dev", nil)
	require.NoError(t, err)
	require.Empty(t, missing)
	provisioned := files["/home/dev/.codex/auth.json"]
	require.JSONEq(t, provisionedCodexStore, string(provisioned.Data))
	require.True(t, provisioned.KeepLogin)
}

func TestApplyRefusesAProjectScopeHomeFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui, _ := interactiveUI()
	//exhaustruct:ignore // only the scope and the home file matter
	finding := Finding{Writes: []Write{{
		Scope:  ScopeProject,
		Action: &HomeFileWrite{Target: ".codex/auth.json", Name: "codex-auth.json", Content: []byte("{}")},
	}}}

	results := Apply([]Finding{finding}, ApplyOptions{
		Paths: configpaths.Get(), Slug: testSlug, CheckoutSlug: "checkout", UI: ui, Mode: options.ModeRun,
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome)
	require.Contains(t, results[0].Note, "per-slug user scope")
}

func TestApplyRefusesAnUneditableHomeConfigBeforeWriting(t *testing.T) {
	for _, entry := range []struct {
		name, config string
	}{
		{"config.json", `{}`},
		{"config.jsonc", `{/* config */}`},
		{"config.json5", `{}`},
		{"config.yaml", "home: [\n"},
		{"config.yml", "- not a mapping\n"},
		{"config.yaml", "home: scalar\n"},
	} {
		t.Run(entry.name+entry.config, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			dir := paths.UserSlugConfigDir(testSlug)
			require.NoError(t, os.MkdirAll(dir, 0o700))
			path := filepath.Join(dir, entry.name)
			require.NoError(t, os.WriteFile(path, []byte(entry.config), 0o600))
			ui, _ := interactiveUI()
			results := Apply([]Finding{exposedKeyFindingFor(t, exposedCodexKey)}, ApplyOptions{
				Paths: paths, Slug: testSlug, Agent: "codex", UI: ui, Mode: options.ModeRun,
				SecretValue: func(SecretWrite) (string, bool) { return exposedCodexKey.Value, true },
			})
			require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
			content, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, entry.config, string(content))
			require.NoFileExists(t, filepath.Join(dir, "env.secret.yaml"))
			require.NoDirExists(t, filepath.Join(dir, "home"))
		})
	}
}

func TestApplyRefusesAnExistingHomeTargetBeforeWriting(t *testing.T) {
	for _, project := range []bool{false, true} {
		t.Run(map[bool]string{false: "per-slug", true: "project"}[project], func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			slugDir := paths.UserSlugConfigDir(testSlug)
			dir := slugDir
			if project {
				dir = paths.ProjectConfigDir()
			}
			require.NoError(t, os.MkdirAll(dir, 0o700))
			path := filepath.Join(dir, "config.yaml")
			original := "home:\n  ./.codex/auth.json: mine.json\n"
			require.NoError(t, os.WriteFile(path, []byte(original), 0o600))
			ui, _ := interactiveUI()
			results := Apply([]Finding{exposedKeyFindingFor(t, exposedCodexKey)}, ApplyOptions{
				Paths: paths, Slug: testSlug, Agent: "codex", UI: ui, Mode: options.ModeRun,
				SecretValue: func(SecretWrite) (string, bool) { return exposedCodexKey.Value, true },
			})
			require.Equal(t, OutcomeSkipped, results[0].Outcome)
			require.Contains(t, results[0].Note, "already")
			content, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, original, string(content))
			require.NoFileExists(t, filepath.Join(slugDir, "env.secret.yaml"))
			require.NoDirExists(t, filepath.Join(slugDir, "home"))
		})
	}
}

// TestApplyRefusesASourceAnotherMappingProvisions: the home file the finding
// writes is a source another target already provisions, so replacing it would
// change what that mapping installs, even if the finding's own mapping is later
// dropped. The finding is skipped before anything is written, and the existing
// source keeps its bytes. The mapping may sit in either scope that can address
// the file, and reach it through a path, a symlink, or a hard link.
//
// perSlugSource stands in for the per-slug config dir, which an absolute project
// source names directly: the two dirs are not siblings.
func TestApplyRefusesASourceAnotherMappingProvisions(t *testing.T) {
	const perSlugSource = "<per-slug-config-dir>"
	for _, entry := range []struct {
		name    string
		project bool
		config  string
		// link creates the other mapping's source, when it is not the home file
		// itself; source is the mapping's relative source then, and dangling
		// leaves the home file absent so the link points at a path not there yet.
		link     func(t *testing.T, slugDir, source string)
		source   string
		dangling bool
	}{
		{
			name:   "a relative source in the per-slug scope",
			config: "home:\n  .config/codex: home/codex-auth.json\n",
		},
		{
			name:    "the per-slug file from the project scope",
			project: true,
			config:  "home:\n  .config/codex: " + perSlugSource + "/home/codex-auth.json\n",
		},
		{
			name:   "a symlinked source pointing at the file",
			source: "home/other.json",
			link: func(t *testing.T, slugDir, source string) {
				require.NoError(t, os.Symlink("codex-auth.json", filepath.Join(slugDir, source)))
			},
			config: "home:\n  .config/codex: home/other.json\n",
		},
		{
			name:     "a dangling symlinked source pointing at the file",
			source:   "home/other.json",
			dangling: true,
			link: func(t *testing.T, slugDir, source string) {
				require.NoError(t, os.Symlink("codex-auth.json", filepath.Join(slugDir, source)))
			},
			config: "home:\n  .config/codex: home/other.json\n",
		},
		{
			name:   "a hard link to the file",
			source: "home/other.json",
			link: func(t *testing.T, slugDir, source string) {
				require.NoError(t, os.Link(filepath.Join(slugDir, "home", "codex-auth.json"),
					filepath.Join(slugDir, source)))
			},
			config: "home:\n  .config/codex: home/other.json\n",
		},
	} {
		t.Run(entry.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			slugDir := cp.UserSlugConfigDir(testSlug)
			homeDir := filepath.Join(slugDir, "home")
			require.NoError(t, os.MkdirAll(homeDir, 0o700))
			const existing = `{"provisioned":"by-another-mapping"}`
			if !entry.dangling {
				require.NoError(t, os.WriteFile(filepath.Join(homeDir, "codex-auth.json"), []byte(existing), 0o600))
			}
			if entry.link != nil {
				entry.link(t, slugDir, entry.source)
			}
			configDir := slugDir
			if entry.project {
				configDir = cp.ProjectConfigDir()
			}
			config := strings.ReplaceAll(entry.config, perSlugSource, slugDir)
			require.NoError(t, os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(config), 0o600))
			ui, answered := interactiveUI()

			results := Apply([]Finding{exposedKeyFindingFor(t, exposedCodexKey)}, ApplyOptions{
				Paths: cp, Slug: testSlug, Agent: "codex", UI: ui, Mode: options.ModeRun,
				SecretValue: func(SecretWrite) (string, bool) { return exposedCodexKey.Value, true },
			})

			require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
			require.Contains(t, results[0].Note, ".config/codex")
			require.Contains(t, results[0].Note, "home/codex-auth.json")
			require.Zero(t, *answered, "the finding is refused before its prompt")
			require.NoFileExists(t, filepath.Join(slugDir, "env.secret.yaml"))
			if !entry.dangling {
				content, err := os.ReadFile(filepath.Join(homeDir, "codex-auth.json"))
				require.NoError(t, err)
				require.JSONEq(t, existing, string(content), "the source another mapping provisions is left as it is")
			}
			after, err := os.ReadFile(filepath.Join(configDir, "config.yaml"))
			require.NoError(t, err)
			require.Equal(t, config, string(after), "the other mapping is left as it is")
		})
	}
}

// TestApplyReplacesASourceNoMappingProvisions: a home file in the scope's home
// directory that no manifest entry resolves to, such as one left behind by a
// dropped mapping, is the finding's to replace.
func TestApplyReplacesASourceNoMappingProvisions(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	slugDir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, os.MkdirAll(filepath.Join(slugDir, configpaths.HomeFileDirName), 0o700))
	source := filepath.Join(slugDir, configpaths.HomeFileDirName, "codex-auth.json")
	require.NoError(t, os.WriteFile(source, []byte(`{"provisioned":"by-another-mapping"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(slugDir, configpaths.HomeFileDirName, "codex-cli.json"),
		[]byte(`{"target":"x"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(slugDir, "config.yaml"),
		[]byte("home:\n  .config/codex: home/codex-cli.json\n"), 0o600))
	ui, _ := interactiveUI()

	results := Apply([]Finding{exposedKeyFindingFor(t, exposedCodexKey)}, ApplyOptions{
		Paths: cp, Slug: testSlug, Agent: "codex", UI: ui, Mode: options.ModeRun,
		SecretValue: func(SecretWrite) (string, bool) { return exposedCodexKey.Value, true },
	})

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	content, err := os.ReadFile(source)
	require.NoError(t, err)
	require.JSONEq(t, provisionedCodexStore, string(content))
}

func TestApplyRefusesAHomeFileNameThatLeavesItsDirectory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	ui, answered := interactiveUI()
	//exhaustruct:ignore // only the home file matters
	finding := Finding{Writes: []Write{{
		Scope:  ScopePerSlugUser,
		Action: &HomeFileWrite{Target: ".codex/auth.json", Name: "../escape.json", Content: []byte("{}")},
	}}}

	results := Apply([]Finding{finding}, ApplyOptions{
		Paths: paths, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome)
	require.Contains(t, results[0].Note, "not a single file name")
	require.Contains(t, results[0].Note, "../escape.json")
	require.Empty(t, results[0].WroteDirs)
	require.Zero(t, *answered)
	require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir(testSlug), "config.yaml"))
}

func TestApplyFailsAHomeFileItCannotWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	slugDir := cp.UserSlugConfigDir(testSlug)
	// A file where the home/ directory belongs makes the write fail.
	require.NoError(t, os.MkdirAll(slugDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(slugDir, "home"), nil, 0o600))
	ui, _ := interactiveUI()
	//exhaustruct:ignore // only the home file matters
	finding := Finding{Writes: []Write{{
		Scope:  ScopePerSlugUser,
		Action: &HomeFileWrite{Target: ".codex/auth.json", Name: "codex-auth.json", Content: []byte("{}")},
	}}}

	results := Apply([]Finding{finding}, ApplyOptions{Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun})

	require.Equal(t, OutcomeFailed, results[0].Outcome)
	require.Contains(t, results[0].Err, "write home file home/codex-auth.json")
}
