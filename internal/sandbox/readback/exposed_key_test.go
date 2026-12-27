package readback

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// codexExposedKey is what the read-back reports for a plain-text key in codex's
// auth.json: the key in memory, and the API-key store provisioned in its place.
var codexExposedKey = ExposedKey{
	Source:           ".codex/auth.json",
	Provider:         "openai",
	EnvVar:           "OPENAI_API_KEY",
	Hosts:            []string{"api.openai.com"},
	Value:            "sk-proj-real",
	ProvisionedStore: `{"auth_mode":"apikey","OPENAI_API_KEY":%q}` + "\n",
}

func TestReadReportsAPlainTextKeyInCodexsAuthJSON(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"api-key mode":       `{"auth_mode":"apikey","OPENAI_API_KEY":"sk-proj-real"}`,
		"no auth_mode field": `{"OPENAI_API_KEY":"sk-proj-real"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			writeFile(t, home, ".codex/auth.json", content)

			readBack, err := Read(home, "codex", Manifest{})

			require.NoError(t, err)
			require.Equal(t, []ExposedKey{codexExposedKey}, readBack.Exposed)
			require.Empty(t, readBack.Static, "the key is reported with its store, not as a static credential")
		})
	}
}

func TestReadReportsNoExposedKeyWithoutAPlainTextKey(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"chatgpt login":           `{"auth_mode":"chatgpt","OPENAI_API_KEY":null,"tokens":{"access_token":"x"}}`,
		"msb default placeholder": `{"auth_mode":"apikey","OPENAI_API_KEY":"$MSB_OPENAI_API_KEY"}`,
		"explicit placeholder":    `{"auth_mode":"apikey","OPENAI_API_KEY":"${OPENAI_API_KEY}"}`,
		"empty key":               `{"auth_mode":"apikey","OPENAI_API_KEY":""}`,
		"not a json object":       `["sk-proj-real"]`,
		"not json":                `OPENAI_API_KEY=sk-proj-real`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			writeFile(t, home, ".codex/auth.json", content)

			readBack, err := Read(home, "codex", Manifest{})

			require.NoError(t, err)
			require.Empty(t, readBack.Exposed)
		})
	}
}

// TestReadReportsNoExposedKeyForAnotherAgentsStore: another agent's login store
// is not inspected for the key, whatever it holds.
func TestReadReportsNoExposedKeyForAnotherAgentsStore(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeFile(t, home, ".codex/auth.json", `{"OPENAI_API_KEY":"sk-proj-real"}`)

	readBack, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Empty(t, readBack.Exposed)
}

// TestReadTellsTheUserHowToReplaceAKeyInAKeptRenewingLogin: keep-login preserves
// an existing renewing login at startup, so a store that holds one keeps its
// plain-text key instead of taking the placeholder store. The report says the
// key stays in the sandbox, and how to reach the placeholder there: in a VM that
// already has the secret, since the current one may predate it and a removed
// field would leave nothing to replace.
func TestReadTellsTheUserHowToReplaceAKeyInAKeptRenewingLogin(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeFile(t, home, ".codex/auth.json",
		`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-proj-real","tokens":{"access_token":"a","refresh_token":"r"}}`)

	readBack, err := Read(home, "codex", Manifest{})

	require.NoError(t, err)
	require.Len(t, readBack.Exposed, 1)
	followUp := readBack.Exposed[0].FollowUp
	require.Equal(t, keptRenewingLoginFollowUp(".codex/auth.json", "OPENAI_API_KEY"), followUp)
	require.Less(t, strings.Index(followUp, "start again"), strings.Index(followUp, "printenv"),
		"the environment is read after a start that applies the secret, since the current VM may predate it")
	require.Contains(t, followUp, "set OPENAI_API_KEY in ~/"+codexAuthPath+" to the output of "+
		"`printenv OPENAI_API_KEY`")
	require.Contains(t, followUp, "keeping its other fields")
	require.NotContains(t, followUp, "remove OPENAI_API_KEY", "a removed field leaves no placeholder to fill")
}

// TestReadPassesOverARenewingLoginAKeepLoginWouldNotKeep: only a non-empty
// refresh token keeps the store, so an empty one, a non-string one, or one a
// string merely mentions leaves the placeholder store written and needs no
// follow-up.
func TestReadPassesOverARenewingLoginAKeepLoginWouldNotKeep(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"only the key":               `{"auth_mode":"apikey","OPENAI_API_KEY":"sk-proj-real"}`,
		"empty refresh token":        `{"OPENAI_API_KEY":"sk-proj-real","tokens":{"refresh_token":""}}`,
		"refresh token not a string": `{"OPENAI_API_KEY":"sk-proj-real","refresh_token":7}`,
		"another field naming it":    `{"OPENAI_API_KEY":"sk-proj-real","note":"refresh_token"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			writeFile(t, home, ".codex/auth.json", content)

			readBack, err := Read(home, "codex", Manifest{})

			require.NoError(t, err)
			require.Equal(t, []ExposedKey{codexExposedKey}, readBack.Exposed,
				"a store keep-login writes needs no follow-up")
		})
	}
}

func TestReadDoesNotFollowAStoreSymlink(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	outside := filepath.Join(t.TempDir(), "host-file.json")
	require.NoError(t, os.WriteFile(outside, []byte(`{"OPENAI_API_KEY":"sk-proj-real"}`), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".codex"), 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(home, ".codex", "auth.json")))

	readBack, err := Read(home, "codex", Manifest{})

	require.NoError(t, err)
	require.Empty(t, readBack.Exposed, "a symlink the agent planted is never followed out of the home")
}

func TestReadReportsAKeyThroughAnInHomeStoreSymlink(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeFile(t, home, ".codex/stored-auth.json", `{"OPENAI_API_KEY":"sk-proj-real"}`)
	require.NoError(t, os.Symlink("stored-auth.json", filepath.Join(home, ".codex", "auth.json")))

	readBack, err := Read(home, "codex", Manifest{})

	require.NoError(t, err)
	require.Equal(t, []ExposedKey{codexExposedKey}, readBack.Exposed)
}

func TestReadDoesNotInspectAnOversizedStore(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	padding := strings.Repeat(" ", maxExposedKeyStoreBytes)
	writeFile(t, home, ".codex/auth.json", `{"OPENAI_API_KEY":"sk-proj-real"}`+padding)

	readBack, err := Read(home, "codex", Manifest{})

	require.NoError(t, err)
	require.Empty(t, readBack.Exposed)
}

func TestReadReportsAKeyAtTheStoreSizeBound(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	document := `{"OPENAI_API_KEY":"sk-proj-real"}`
	writeFile(t, home, ".codex/auth.json", document+strings.Repeat(" ", maxExposedKeyStoreBytes-len(document)))

	readBack, err := Read(home, "codex", Manifest{})

	require.NoError(t, err)
	require.Len(t, readBack.Exposed, 1)
}

func TestReadReportsAPlainTextKeyInClaudeCodesGlobalConfig(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeFile(t, home, ".claude.json", `{"hasCompletedOnboarding":true,"primaryApiKey":"sk-ant-real","projects":{}}`)

	readBack, err := Read(home, "claude-code", Manifest{})

	require.NoError(t, err)
	require.Equal(t, []ExposedKey{
		{
			Source:   ".claude.json",
			Provider: "anthropic",
			EnvVar:   "ANTHROPIC_API_KEY",
			Hosts:    []string{"api.anthropic.com"},
			Value:    "sk-ant-real",
			FollowUp: "Run /logout once in claude-code, so it drops the stored key, and answer Yes when it asks whether to use ANTHROPIC_API_KEY: its preselected No leaves the secret unused.",
		},
	}, readBack.Exposed)
	require.NotContains(t, readBack.ConfigPaths, ".claude.json", "the global config is never a write-back candidate")
}

func TestReadReportsNoExposedKeyInClaudeCodesConfigWithoutOne(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"subscription login": `{"hasCompletedOnboarding":true,"oauthAccount":{"emailAddress":"x"}}`,
		"placeholder":        `{"primaryApiKey":"$MSB_ANTHROPIC_API_KEY"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			writeFile(t, home, ".claude.json", content)

			readBack, err := Read(home, "claude-code", Manifest{})

			require.NoError(t, err)
			require.Empty(t, readBack.Exposed)
		})
	}
}

func TestReadDoesNotFollowASymlinkedStoreDirectory(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	outside := t.TempDir()
	require.NoError(
		t,
		os.WriteFile(filepath.Join(outside, "auth.json"), []byte(`{"OPENAI_API_KEY":"sk-proj-real"}`), 0o600),
	)
	require.NoError(t, os.Symlink(outside, filepath.Join(home, ".codex")))

	readBack, err := Read(home, "codex", Manifest{})

	require.NoError(t, err)
	require.Empty(t, readBack.Exposed, "a symlinked parent directory never leads the read out of the home")
}

func TestExposedKeysDoNotBlockOnAStoreFIFO(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".codex"), 0o755))
	require.NoError(t, syscall.Mkfifo(filepath.Join(home, ".codex", "auth.json"), 0o600))

	// exposedKeys alone: the manifest's own hashing of the declared path is a
	// separate read.
	require.Empty(t, exposedKeys(home, "codex"))
}

func TestExposedKeysReportNothingForAMissingHome(t *testing.T) {
	t.Parallel()

	require.Empty(t, exposedKeys(filepath.Join(t.TempDir(), "gone"), "codex"))
}

// piOpenRouterKey is what the read-back reports for a key pi's /login stored
// for openrouter: no hosts, since the store names no endpoint and the session
// learns them, no provisioned store, and the /login step that points pi at the
// secret.
var piOpenRouterKey = ExposedKey{
	Source:   ".pi/agent/auth.json",
	Provider: "openrouter",
	EnvVar:   "OPENROUTER_API_KEY",
	Value:    "sk-or-v1-real",
	FollowUp: piLoginFollowUp("openrouter", "OPENROUTER_API_KEY"),
}

func TestReadReportsEachKeyPisLoginStored(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeFile(t, home, ".pi/agent/auth.json", `{
		"anthropic":{"type":"oauth","refresh":"r","access":"a","expires":1},
		"openrouter":{"type":"api_key","key":"sk-or-v1-real"},
		"vercel-ai-gateway":{"type":"api_key","key":"vck-real"}}`)

	readBack, err := Read(home, "pi", Manifest{})

	require.NoError(t, err)
	gateway := ExposedKey{
		Source:   ".pi/agent/auth.json",
		Provider: "vercel-ai-gateway",
		EnvVar:   "VERCEL_AI_GATEWAY_API_KEY",
		Value:    "vck-real",
		FollowUp: piLoginFollowUp("vercel-ai-gateway", "VERCEL_AI_GATEWAY_API_KEY"),
	}
	require.Equal(t, []ExposedKey{piOpenRouterKey, gateway}, readBack.Exposed)
	require.Empty(t, readBack.Static, "the keys are reported with their store, not as static credentials")
	require.Len(t, readBack.Login, 1, "the OAuth entry stays a login")
}

func TestReadReportsNoPiKeyThatIsNotALiteral(t *testing.T) {
	t.Parallel()
	for name, entry := range map[string]string{
		"a command":         `{"type":"api_key","key":"!printenv OPENROUTER_API_KEY"}`,
		"a plain reference": `{"type":"api_key","key":"$OPENROUTER_API_KEY"}`,
		"a reference":       `{"type":"api_key","key":"${OPENROUTER_API_KEY}"}`,
		"a placeholder":     `{"type":"api_key","key":"$MSB_OPENROUTER_API_KEY"}`,
		"an empty key":      `{"type":"api_key","key":""}`,
		"a non-string key":  `{"type":"api_key","key":7}`,
		"an oauth entry":    `{"type":"oauth","key":"sk-or-v1-real"}`,
		"not an object":     `"sk-or-v1-real"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			writeFile(t, home, ".pi/agent/auth.json", `{"openrouter":`+entry+`}`)

			readBack, err := Read(home, "pi", Manifest{})

			require.NoError(t, err)
			require.Empty(t, readBack.Exposed)
		})
	}
}

func TestPiLoginFollowUpPointsPiAtTheSecret(t *testing.T) {
	t.Parallel()

	followUp := piLoginFollowUp("openrouter", "OPENROUTER_API_KEY")

	require.Contains(t, followUp, "/login openrouter")
	require.Contains(t, followUp, "`!printenv OPENROUTER_API_KEY`")
	require.Less(t, strings.Index(followUp, "start again"), strings.Index(followUp, "/login"),
		"the key is entered in a VM that already has the secret")
}

func TestLearnedHostKeysAreTheKeysWithoutHosts(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeFile(t, home, ".pi/agent/auth.json", `{"openrouter":{"type":"api_key","key":"sk-or-v1-real"}}`)
	writeFile(t, home, ".codex/auth.json", `{"OPENAI_API_KEY":"sk-proj-real"}`)

	require.Equal(t, []ExposedKey{piOpenRouterKey}, LearnedHostKeys(home, "pi"))
	require.Empty(t, LearnedHostKeys(home, "codex"), "codex's key has a declared host")
}

// The provider id is the guest's own JSON member name and reaches the apply
// prompt, so an id that is not a plain identifier, such as one carrying a
// terminal escape or a line break, is not reported.
func TestReadReportsNoPiKeyUnderAProviderIDThatIsNotAPlainIdentifier(t *testing.T) {
	t.Parallel()
	for name, provider := range map[string]string{
		"a terminal escape": `open\u001b[1A\u001b[2Krouter`,
		"a line break":      `open\nrouter`,
		"a space":           `open router`,
		"a leading dot":     `.openrouter`,
		"empty":             ``,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			writeFile(t, home, ".pi/agent/auth.json", `{"`+provider+`":{"type":"api_key","key":"sk-real"}}`)

			readBack, err := Read(home, "pi", Manifest{})

			require.NoError(t, err)
			require.Empty(t, readBack.Exposed)
		})
	}
}

func TestReadReportsAPiKeyUnderADottedProviderID(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeFile(t, home, ".pi/agent/auth.json", `{"vercel-ai.gateway_2":{"type":"api_key","key":"sk-real"}}`)

	readBack, err := Read(home, "pi", Manifest{})

	require.NoError(t, err)
	require.Len(t, readBack.Exposed, 1)
	require.Equal(t, "VERCEL_AI_GATEWAY_2_API_KEY", readBack.Exposed[0].EnvVar)
}

// The stamp changes whenever a home key store is rewritten, so a caller can
// skip re-reading an unchanged store, and it is the same for an unchanged one.
func TestHomeKeyStampFollowsTheStore(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	empty := HomeKeyStamp(home, "pi")
	require.Equal(t, empty, HomeKeyStamp(home, "pi"))

	writeFile(t, home, ".pi/agent/auth.json", `{"openrouter":{"type":"api_key","key":"first"}}`)
	written := HomeKeyStamp(home, "pi")
	require.NotEqual(t, empty, written)
	require.Equal(t, written, HomeKeyStamp(home, "pi"))

	writeFile(t, home, ".pi/agent/auth.json", `{"openrouter":{"type":"api_key","key":"second-key"}}`)
	require.NotEqual(t, written, HomeKeyStamp(home, "pi"))
	require.Empty(t, HomeKeyStamp(home, "codex"), "codex has no home key store")
	require.Empty(t, HomeKeyStamp(filepath.Join(home, "missing"), "pi"), "a missing home holds no store")
}

// A store reached through an in-home symlink is stamped by its target, which is
// what the read decodes, so a key added to the target changes the stamp; a
// symlink that leads out of the home stamps nothing, as its read is refused.
func TestHomeKeyStampFollowsASymlinkedStoreInsideTheHome(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeFile(t, home, ".pi/agent/real-auth.json", `{}`)
	require.NoError(t, os.Symlink("real-auth.json", filepath.Join(home, ".pi/agent/auth.json")))
	empty := HomeKeyStamp(home, "pi")
	require.NotEmpty(t, empty)

	writeFile(t, home, ".pi/agent/real-auth.json", `{"openrouter":{"type":"api_key","key":"first"}}`)
	require.NotEqual(t, empty, HomeKeyStamp(home, "pi"))

	outside := filepath.Join(t.TempDir(), "auth.json")
	require.NoError(t, os.WriteFile(outside, []byte(`{}`), 0o600))
	escaping := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(escaping, ".pi/agent"), 0o700))
	require.NoError(t, os.Symlink(outside, filepath.Join(escaping, ".pi/agent/auth.json")))
	require.Empty(t, HomeKeyStamp(escaping, "pi"))
}

func TestOpencodeAuthStoreIsAClassifiedLoginStore(t *testing.T) {
	t.Parallel()

	store, ok := loginStoreFor(".local/share/opencode/auth.json")

	require.True(t, ok)
	require.Equal(t, "opencode", store.provider)
}
