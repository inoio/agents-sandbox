package interceptconflict

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// clonePaths are the config paths of one clone: the user scopes are shared, the
// project config is its own.
type clonePaths struct {
	configpaths.ConfigPaths

	projectDir string
}

func (c clonePaths) ProjectConfigDir() string { return c.projectDir }

// launchCodex resolves the config and secret files and validates the launch, as
// a run does.
func launchCodex(t *testing.T, paths configpaths.ConfigPaths) error {
	t.Helper()
	resolver, err := viperconfig.NewResolver(nil, paths, slug)
	require.NoError(t, err)
	loaded, err := envsecret.LoadEnvAndSecrets(termio.DiscardLogger(), configpaths.ConfigScopes(paths, slug), nil)
	require.NoError(t, err)
	return Launch{
		Paths: paths, Slug: slug, Agent: "codex", Policy: resolver.Config().NetworkFor("codex").Effective(),
	}.Validate(loaded.Secrets)
}

// TestLaunchRefusalNamesTheCauseAndWorkingRemedies drives each place that can
// turn interception off, with a lower layer off as well, and follows the
// remedies the refusal names.
func TestLaunchRefusalNamesTheCauseAndWorkingRemedies(t *testing.T) {
	const agentOff = "agents:\n  codex:\n    network:\n      intercept-tls: off\n"
	const agentAuto = "agents:\n  codex:\n    network:\n      intercept-tls: auto\n"
	const sharedAuto = "network:\n  intercept-tls: auto\n"
	for name, test := range map[string]struct {
		dir       func(configpaths.ConfigPaths) string
		off, auto string
		cause     string
	}{
		"generic": {
			dir: configpaths.ConfigPaths.UserConfigDir, off: sharedOff, auto: sharedAuto,
			cause: "by network.intercept-tls in ",
		},
		"checkout": {
			dir: configpaths.ConfigPaths.ProjectConfigDir, off: sharedOff, auto: sharedAuto,
			cause: "by network.intercept-tls in ",
		},
		"agent": {
			dir: func(paths configpaths.ConfigPaths) string { return paths.UserSlugConfigDir(slug) },
			off: agentOff, auto: agentAuto, cause: "by agents.codex.network.intercept-tls in ",
		},
	} {
		t.Run(name, func(t *testing.T) {
			paths := codexLaunch(t, "").Paths
			testutil.WriteFile(t, paths.UserConfigDir(), configFile, sharedOff)
			testutil.WriteFile(t, test.dir(paths), configFile, test.off)
			testutil.WriteFile(t, paths.UserSlugConfigDir(slug), yamlSecrets,
				"TOKEN: {value: "+secretValue+", host: a.example}\n")

			err := launchCodex(t, paths)

			require.ErrorIs(t, err, network.ErrInterceptOffWithSecrets)
			require.ErrorContains(t, err, test.cause+filepath.Join(test.dir(paths), configFile)+".")
			require.ErrorContains(t, err, "TOKEN from "+filepath.Join(paths.UserSlugConfigDir(slug), yamlSecrets))
			require.NotContains(t, err.Error(), secretValue)

			t.Run("auto for one run", func(t *testing.T) {
				t.Setenv(interceptEnv, "auto")
				require.NoError(t, launchCodex(t, paths))
			})
			testutil.WriteFile(t, test.dir(paths), configFile, test.auto)
			require.NoError(t, launchCodex(t, paths), "auto in the named file starts the agent")
			testutil.WriteFile(t, test.dir(paths), configFile, test.off)
			testutil.WriteFile(t, paths.UserSlugConfigDir(slug), yamlSecrets, "")
			require.NoError(t, launchCodex(t, paths), "removing the secret starts the agent")
		})
	}
}

// TestLaunchRefusalFollowsTheEnvironment pins that a variable that turns
// interception off is the cause named, over a config file that has it on auto.
func TestLaunchRefusalFollowsTheEnvironment(t *testing.T) {
	paths := codexLaunch(t, "").Paths
	testutil.WriteFile(t, paths.UserSlugConfigDir(slug), yamlSecrets, "TOKEN: {value: v, host: a.example}\n")
	require.NoError(t, launchCodex(t, paths), "auto starts with a secret")
	t.Setenv(interceptEnv, "off")

	require.ErrorContains(t, launchCodex(t, paths), "by the environment variable "+interceptEnv+".")
}

// TestLaunchRefusalHitsOnlyTheCloneWithInterceptionOff pins that a secret in
// the shared per-repository scope stops the clone that turned interception off
// and no other.
func TestLaunchRefusalHitsOnlyTheCloneWithInterceptionOff(t *testing.T) {
	shared := codexLaunch(t, "").Paths
	learning := clonePaths{ConfigPaths: shared, projectDir: t.TempDir()}
	withoutInterception := clonePaths{ConfigPaths: shared, projectDir: t.TempDir()}
	testutil.WriteFile(t, withoutInterception.projectDir, configFile, sharedOff)
	require.NoError(t, launchCodex(t, withoutInterception))

	testutil.WriteFile(t, shared.UserSlugConfigDir(slug), yamlSecrets, "TOKEN: {value: v, host: a.example}\n")

	require.NoError(t, launchCodex(t, learning))
	err := launchCodex(t, withoutInterception)
	require.ErrorIs(t, err, network.ErrInterceptOffWithSecrets)
	require.ErrorContains(t, err, filepath.Join(withoutInterception.projectDir, configFile))
	require.ErrorContains(t, err, "shared by every clone and agent of this repository")
}
