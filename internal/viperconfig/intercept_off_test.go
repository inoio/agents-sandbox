package viperconfig

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

const (
	sharedInterceptOff  = "network:\n  intercept-tls: off\n"
	sharedInterceptAuto = "network:\n  intercept-tls: auto\n"
	codexInterceptOff   = "agents:\n  codex:\n    network:\n      intercept-tls: off\n"
	codexInterceptAuto  = "agents:\n  codex:\n    network:\n      intercept-tls: auto\n"
	codexInterceptKey   = "agents.codex.network.intercept-tls"
)

// TestFindInterceptOffNamesTheSettingInEffect pins that the named setting is
// the one the policy resolution uses, for every layer and the clearing rule of
// the agent sections: wherever the policy is off a source is named, and none is
// named where it is not.
func TestFindInterceptOffNamesTheSettingInEffect(t *testing.T) {
	const generic, perSlug, project = "generic", "per-slug", "project"
	for name, test := range map[string]struct {
		files    map[string]string
		env      string
		wantKey  string
		wantFile string
		wantEnv  bool
	}{
		"unset":                             {},
		"generic shared":                    {files: map[string]string{generic: sharedInterceptOff}, wantKey: keyNetworkInterceptTLS, wantFile: generic},
		"project shared":                    {files: map[string]string{project: sharedInterceptOff}, wantKey: keyNetworkInterceptTLS, wantFile: project},
		"highest shared wins":               {files: map[string]string{generic: sharedInterceptOff, perSlug: sharedInterceptOff}, wantKey: keyNetworkInterceptTLS, wantFile: perSlug},
		"agent beats shared in one file":    {files: map[string]string{perSlug: sharedInterceptOff + codexInterceptOff}, wantKey: codexInterceptKey, wantFile: perSlug},
		"agent beats a lower shared":        {files: map[string]string{generic: sharedInterceptOff, perSlug: codexInterceptOff}, wantKey: codexInterceptKey, wantFile: perSlug},
		"highest agent wins":                {files: map[string]string{generic: codexInterceptOff, project: codexInterceptOff}, wantKey: codexInterceptKey, wantFile: project},
		"a higher shared clears the agent":  {files: map[string]string{perSlug: codexInterceptOff, project: sharedInterceptOff}, wantKey: keyNetworkInterceptTLS, wantFile: project},
		"a higher shared auto clears it":    {files: map[string]string{perSlug: codexInterceptOff, project: sharedInterceptAuto}},
		"an agent auto overrides":           {files: map[string]string{generic: sharedInterceptOff, perSlug: codexInterceptAuto}},
		"another agent's section is unused": {files: map[string]string{perSlug: "agents:\n  pi:\n    network:\n      intercept-tls: off\n"}},
		"dotted keys":                       {files: map[string]string{perSlug: "agents.codex.network.intercept-tls: off\n"}, wantKey: codexInterceptKey, wantFile: perSlug},
		"environment":                       {files: map[string]string{perSlug: codexInterceptOff}, env: "off", wantEnv: true},
		"environment auto":                  {files: map[string]string{perSlug: codexInterceptOff}, env: "auto"},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			unsetNetworkEnv(t)
			paths := configpaths.Get()
			dirs := map[string]string{
				generic: paths.UserConfigDir(),
				perSlug: paths.UserSlugConfigDir(agentTestSlug),
				project: paths.ProjectConfigDir(),
			}
			for layer, content := range test.files {
				testutil.WriteFile(t, dirs[layer], "config.yaml", content)
			}
			envVar := EnvVarNames(keyNetworkInterceptTLS)[0]
			if test.env != "" {
				t.Setenv(envVar, test.env)
			}
			var want InterceptOffSource
			switch {
			case test.wantEnv:
				want.EnvVar = envVar
			case test.wantKey != "":
				want.Key, want.File = test.wantKey, filepath.Join(dirs[test.wantFile], "config.yaml")
			}

			source, found := FindInterceptOff(paths, agentTestSlug, "codex")

			isOff := resolveFor(t, "codex").InterceptTLS == network.InterceptOff
			require.Equal(t, isOff, found, "a source is named exactly when the policy is off")
			if found {
				require.Equal(t, want, source)
			}
		})
	}
}

// TestFindInterceptOffNamesNoUnreadableSetting pins that a value no policy
// could resolve names no source.
func TestFindInterceptOffNamesNoUnreadableSetting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetNetworkEnv(t)
	paths := configpaths.Get()
	testutil.WriteFile(t, paths.UserConfigDir(), "config.yaml", "network:\n  intercept-tls: never\n")

	_, found := FindInterceptOff(paths, agentTestSlug, "codex")

	require.False(t, found)
}
