package firstrun

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// TestSeedFromHostLeavesTheSecretFileEditInPlaceWhenAHeuristicSecretWriteConflicts
// pins the heuristic seed's conflict handling: a competing edit landing between
// parsing and installing aborts the host file's install without overwriting the
// edit or writing a managed copy, and the seed reports the changed secret file
// for reconciliation without claiming the file was migrated.
func TestSeedFromHostLeavesTheSecretFileEditInPlaceWhenAHeuristicSecretWriteConflicts(t *testing.T) {
	const competing = "OPERATOR:\n  value: user-secret-value\n  hosts: [mine.example]\n"
	for name, prepare := range map[string]func(t *testing.T, path string){
		"absent before the seed": func(*testing.T, string) {},
		"existing before the seed": func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, os.WriteFile(path,
				[]byte("PRE_SEED: {value: old-secret, hosts: [old.example]}\n"), 0o600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			restore := writeTransferSecret
			t.Cleanup(func() { writeTransferSecret = restore })
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
			scopeDir := paths.UserSlugConfigDir("widget-abc")
			secretFile := filepath.Join(scopeDir, "env.secret.yaml")
			prepare(t, secretFile)
			writeTransferSecret = func(dir string, credential readback.Credential) (envsecret.SecretEdit, error) {
				require.Equal(t, scopeDir, dir)
				require.NoError(t, os.WriteFile(secretFile, []byte(competing), 0o600))
				return envsecret.SecretEdit{}, fmt.Errorf("firstrun: write secret %s: secret %q in %s: %w",
					credential.EnvVar, credential.EnvVar, secretFile, envsecret.ErrSecretFileChanged)
			}

			result, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

			require.Error(t, err)
			require.Zero(t, result.Secrets)
			content, readErr := os.ReadFile(secretFile)
			require.NoError(t, readErr)
			require.Equal(t, competing, string(content), "the competing edit must survive")
			_, statErr := os.Stat(filepath.Join(scopeDir, "hermes", "config.yaml"))
			require.ErrorIs(t, statErr, os.ErrNotExist, "no managed copy is written")
			require.ErrorContains(t, err, secretFile)
			require.ErrorContains(t, err, "conflict")
			require.ErrorContains(t, err, "reconcile")
			require.ErrorContains(t, err, filepath.Join(hostHome, hermesHostConfigPath))
			require.NotContains(t, err.Error(), "the install wrote")
			require.NotContains(t, err.Error(), "user-secret-value")
			require.NotContains(t, err.Error(), "old-secret")
			require.NotContains(t, err.Error(), "sk-inline")
		})
	}
}
