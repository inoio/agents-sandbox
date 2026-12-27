package interceptconflict

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

const (
	slug         = "widget-abc"
	interceptEnv = "AGENTS_SANDBOX_NETWORK_INTERCEPT_TLS"
	configFile   = "config.yaml"
	yamlSecrets  = "env.secret.yaml"
	secretValue  = "sk-never-shown"
	sharedOff    = "network:\n  intercept-tls: off\n"
	refusalStart = "network.intercept-tls: off cannot be combined with secrets: microsandbox re-enables interception to " +
		"substitute secret placeholders; remove the secret(s) or use auto/on\n"
	autoNote   = "auto, the default, intercepts only when a secret or network.tls-bypass is configured."
	removeNote = "  - Remove every secret listed above from its files. Whoever shares a file loses the secret too."
)

func codexLaunch(t *testing.T, mode network.InterceptMode) Launch {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, interceptEnv)
	return Launch{
		Paths: configpaths.Get(), Slug: slug, Agent: "codex", Policy: network.Policy{InterceptTLS: mode},
	}
}

func secretEntries(names ...string) []msb.SecretEntry {
	entries := make([]msb.SecretEntry, 0, len(names))
	for _, name := range names {
		entries = append(entries, msb.SecretEntry{EnvVar: name, Value: secretValue})
	}
	return entries
}

// TestValidateExplainsTheRefusal pins the whole message: every file that
// declares each secret and who shares it, the setting in effect, and the ways
// out.
func TestValidateExplainsTheRefusal(t *testing.T) {
	launch := codexLaunch(t, network.InterceptOff)
	generic, perSlug := launch.Paths.UserConfigDir(), launch.Paths.UserSlugConfigDir(slug)
	project := launch.Paths.ProjectConfigDir()
	testutil.WriteFile(t, perSlug, configFile, sharedOff)
	testutil.WriteFile(t, generic, "env.secret", "GITHUB_TOKEN="+secretValue+"@api.github.com\n")
	testutil.WriteFile(
		t,
		perSlug,
		yamlSecrets,
		"GITHUB_TOKEN: {value: "+secretValue+", host: api.github.com}\nOPENAI_API_KEY: {value: "+secretValue+", host: a.example}\n",
	)
	testutil.WriteFile(t, project, yamlSecrets, "TEAM_KEY: {value: "+secretValue+", host: t.example}\n")

	err := launch.Validate(secretEntries("GITHUB_TOKEN", "OPENAI_API_KEY", "TEAM_KEY", "GONE"))

	require.ErrorIs(t, err, network.ErrInterceptOffWithSecrets)
	require.Equal(t, refusalStart+
		"Secrets configured for codex:\n"+
		"  GITHUB_TOKEN from "+filepath.Join(generic, "env.secret")+" (shared by all your repositories) and "+
		filepath.Join(perSlug, yamlSecrets)+" (shared by every clone and agent of this repository)\n"+
		"  OPENAI_API_KEY from "+filepath.Join(perSlug, yamlSecrets)+
		" (shared by every clone and agent of this repository)\n"+
		"  TEAM_KEY from "+filepath.Join(project, yamlSecrets)+" (shared by every agent of this project)\n"+
		"  GONE\n"+
		"Interception is turned off by network.intercept-tls in "+filepath.Join(perSlug, configFile)+".\n"+
		"To start codex, do one of these:\n"+
		"  - Set it to auto there. "+autoNote+"\n"+
		removeNote+"\n"+
		"  - For one run, set "+interceptEnv+"=auto in the environment.", err.Error())
}

// TestValidateNamesTheEnvironment pins that a variable that turns interception
// off is named with its own remedy, which already covers a single run.
func TestValidateNamesTheEnvironment(t *testing.T) {
	launch := codexLaunch(t, network.InterceptOff)
	t.Setenv(interceptEnv, "off")

	err := launch.Validate(secretEntries("TOKEN"))

	require.EqualError(t, err, refusalStart+
		"Secrets configured for codex:\n  TOKEN\n"+
		"Interception is turned off by the environment variable "+interceptEnv+".\n"+
		"To start codex, do one of these:\n"+
		"  - Set "+interceptEnv+" to auto. "+autoNote+"\n"+
		removeNote)
}

// TestValidateNamesThePossibleSettingsOfAnUnknownSource pins the fallback: a
// setting that cannot be found is described by its keys, never by a guess at
// the file.
func TestValidateNamesThePossibleSettingsOfAnUnknownSource(t *testing.T) {
	err := codexLaunch(t, network.InterceptOff).Validate(secretEntries("TOKEN"))

	require.ErrorContains(t, err, "Interception is turned off by agents.codex.network.intercept-tls or "+
		"network.intercept-tls in the launcher config.\n")
}

// TestValidateEscapesNamesAndPaths pins that neither a secret name nor a path
// can write to the terminal.
func TestValidateEscapesNamesAndPaths(t *testing.T) {
	launch := codexLaunch(t, network.InterceptOff)
	launch.Slug = "wid\x1bget"
	dir := launch.Paths.UserSlugConfigDir(launch.Slug)
	testutil.WriteFile(t, dir, configFile, sharedOff)
	testutil.WriteFile(t, dir, "env.secret", "TO\x1bKEN=v@a.example\n")

	err := launch.Validate(secretEntries("TO\x1bKEN"))

	require.ErrorContains(t, err, `TO\x1bKEN from `)
	require.ErrorContains(t, err, `wid\x1bget/env.secret`)
	require.ErrorContains(t, err, `wid\x1bget/config.yaml`)
	require.NotContains(t, err.Error(), "\x1b")
}

// TestValidateKeepsTheOtherVerdicts pins that only the off-with-secrets refusal
// is reworded.
func TestValidateKeepsTheOtherVerdicts(t *testing.T) {
	require.NoError(t, codexLaunch(t, network.InterceptAuto).Validate(secretEntries("TOKEN")))
	launch := codexLaunch(t, network.InterceptOff)
	require.NoError(t, launch.Validate(nil))
	launch.Policy.DNSServers = []string{"garbage"}
	require.EqualError(t, launch.Validate(secretEntries("TOKEN")), launch.Policy.Validate().Error())
}

// TestSavedSecretWarning pins the save-time warning per source, and its absence
// where secrets work.
func TestSavedSecretWarning(t *testing.T) {
	for _, mode := range []network.InterceptMode{"", network.InterceptAuto, network.InterceptOn} {
		require.Empty(t, codexLaunch(t, mode).SavedSecretWarning(), "mode %q", mode)
	}

	launch := codexLaunch(t, network.InterceptOff)
	testutil.WriteFile(t, launch.Paths.UserConfigDir(), configFile, sharedOff)
	require.Equal(t, "TLS interception is off for codex in this checkout, by network.intercept-tls in "+
		filepath.Join(launch.Paths.UserConfigDir(), configFile)+
		". With a secret saved, codex starts only in learn mode. Set it to auto there.", launch.SavedSecretWarning())

	t.Setenv(interceptEnv, "off")
	require.Equal(t, "TLS interception is off for codex in this checkout, by the environment variable "+interceptEnv+
		". With a secret saved, codex starts only in learn mode. Set "+interceptEnv+" to auto.", launch.SavedSecretWarning())
}
