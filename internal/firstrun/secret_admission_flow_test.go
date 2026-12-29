package firstrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/learnapply"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

const (
	secretAdmissionEnvVar   = "XAI_API_KEY"
	secretAdmissionHost     = "api.x.ai"
	secretAdmissionValue    = "matrix-secret-value"
	secretAdmissionConfig   = `{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1","apiKey":"matrix-secret-value"}}}}`
	secretAdmissionSettings = ".config/opencode/opencode.jsonc"
)

func TestSecretAdmissionMatrix(t *testing.T) {
	declarations := []struct {
		name     string
		admitted bool
		prepare  func(*testing.T, configpaths.ConfigPaths) configpaths.ConfigPaths
	}{
		{
			name:     "generic user YAML",
			admitted: true,
			prepare: func(t *testing.T, paths configpaths.ConfigPaths) configpaths.ConfigPaths {
				writeSecretAdmissionDeclaration(t, paths.UserConfigDir())
				return paths
			},
		},
		{
			name:     "per-slug user YAML",
			admitted: true,
			prepare: func(t *testing.T, paths configpaths.ConfigPaths) configpaths.ConfigPaths {
				writeSecretAdmissionDeclaration(t, paths.UserSlugConfigDir("widget-abc"))
				return paths
			},
		},
		{
			name:     "project YAML",
			admitted: false,
			prepare: func(t *testing.T, paths configpaths.ConfigPaths) configpaths.ConfigPaths {
				writeSecretAdmissionDeclaration(t, paths.UserConfigDir())
				writeSecretAdmissionFile(t, paths.ProjectConfigDir(), "env.secret.yaml",
					secretAdmissionEnvVar+":\n  value: project-value\n  host: "+secretAdmissionHost+"\n")
				return paths
			},
		},
		{
			name:     "project legacy env.secret",
			admitted: false,
			prepare: func(t *testing.T, paths configpaths.ConfigPaths) configpaths.ConfigPaths {
				writeSecretAdmissionDeclaration(t, paths.UserConfigDir())
				writeSecretAdmissionFile(t, paths.ProjectConfigDir(), "env.secret",
					secretAdmissionEnvVar+"=project-value@"+secretAdmissionHost+"\n")
				return paths
			},
		},
		{
			name:     "unapproved project secret",
			admitted: false,
			prepare: func(t *testing.T, paths configpaths.ConfigPaths) configpaths.ConfigPaths {
				writeSecretAdmissionDeclaration(t, paths.UserConfigDir())
				projectDir := paths.ProjectConfigDir()
				writeSecretAdmissionFile(t, projectDir, "env.secret.yaml",
					secretAdmissionEnvVar+":\n  value: project-value\n  host: "+secretAdmissionHost+"\n")
				t.Cleanup(projectguard.Install([]string{projectDir}, nil))
				return configpaths.WithoutProjectLayer(paths)
			},
		},
		{
			name:     "unreadable project secret",
			admitted: false,
			prepare: func(t *testing.T, paths configpaths.ConfigPaths) configpaths.ConfigPaths {
				writeSecretAdmissionDeclaration(t, paths.UserConfigDir())
				require.NoError(t, os.Mkdir(filepath.Join(paths.ProjectConfigDir(), "env.secret.yaml"), 0o700))
				return paths
			},
		},
	}
	flows := []struct {
		name    string
		attempt func(*testing.T, configpaths.ConfigPaths) bool
	}{
		{name: "import strict", attempt: func(t *testing.T, paths configpaths.ConfigPaths) bool {
			return secretAdmissionImport(t, paths, true)
		}},
		{name: "import heuristic", attempt: func(t *testing.T, paths configpaths.ConfigPaths) bool {
			return secretAdmissionImport(t, paths, false)
		}},
		{name: "learn", attempt: secretAdmissionLearn},
	}

	for _, declaration := range declarations {
		for _, flow := range flows {
			t.Run(declaration.name+"/"+flow.name, func(t *testing.T) {
				configpathstest.WithMockConfigPaths(t)
				paths := declaration.prepare(t, configpaths.Get())

				require.Equal(t, declaration.admitted, flow.attempt(t, paths),
					"whether this flow admits the declared name")
				if !declaration.admitted {
					secretPath := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "env.secret.yaml")
					_, err := os.Stat(secretPath)
					require.ErrorIs(t, err, os.ErrNotExist, "a refused name writes no per-slug secret")
				}
			})
		}
	}
}

func secretAdmissionImport(t *testing.T, paths configpaths.ConfigPaths, strict bool) bool {
	t.Helper()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, secretAdmissionSettings, secretAdmissionConfig)
	facts := Facts{
		Agent:          "opencode2",
		Slug:           "widget-abc",
		StrictTransfer: strict,
		HostFiles:      []string{filepath.Join(hostHome, secretAdmissionSettings)},
	}
	_, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})
	if err != nil && strings.Contains(err.Error(), secretAdmissionValue) {
		t.Error("seed error exposed a credential value")
	}
	managedPath := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "opencode.jsonc")
	_, err = os.Stat(managedPath)
	return err == nil
}

func secretAdmissionLearn(t *testing.T, paths configpaths.ConfigPaths) bool {
	t.Helper()
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "a", nil }
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "a static credential is available"},
		Kind:     analyser.KindObservation,
		Writes: []analyser.Write{{
			Scope: analyser.ScopePerSlugUser,
			Action: &analyser.SecretWrite{
				EnvVar:   secretAdmissionEnvVar,
				Provider: "xai",
				Hosts:    []string{secretAdmissionHost},
			},
		}},
	}
	results := learnapply.Apply([]analyser.Finding{finding}, learnapply.ApplyOptions{
		Paths: paths,
		Slug:  "widget-abc",
		UI:    ui,
		Mode:  options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) {
			return secretAdmissionValue, true
		},
	})
	require.Len(t, results, 1)
	if strings.Contains(results[0].Note+results[0].Err, secretAdmissionValue) {
		t.Error("learn result exposed a credential value")
	}
	return results[0].Outcome == learnapply.OutcomeApplied || results[0].Outcome == learnapply.OutcomeNotApplicable
}

func writeSecretAdmissionDeclaration(t *testing.T, dir string) {
	t.Helper()
	require.NoError(t, envsecret.WriteSecretSpec(dir, secretAdmissionEnvVar, envsecret.SecretSpec{
		Value:       secretAdmissionValue,
		Hosts:       []string{secretAdmissionHost},
		Placeholder: envsecret.PlaceholderFor(secretAdmissionEnvVar),
	}))
}

func writeSecretAdmissionFile(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
}
