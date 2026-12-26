package firstrun

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

const (
	codexKeyedConfig = "[model_providers.corp]\nbase_url = \"https://llm.corp.example/v1\"\nenv_key = \"CORP_KEY\"\n"
	codexHostKey     = "host-secret-AAAAAAAAAAAA"
)

func TestCodexSeedImportsAHookHoldingAValueTooShortForASecret(t *testing.T) {
	short := strings.Repeat("k", minimumSecretLength-1)

	result := seedCodexHookHolding(t, "CORP_KEY", short, short)

	require.Equal(t, 1, result.CodexHooks.Imported)
}

// seedCodexHookHolding seeds a host whose hook spells text and whose variable,
// named by the provider's env_key, is set to value.
func seedCodexHookHolding(t *testing.T, variable, value, text string) SeedResult {
	t.Helper()
	host := newCodexHost(t, map[string]string{
		".codex/config.toml": strings.ReplaceAll(codexKeyedConfig, "CORP_KEY", variable),
		".codex/hooks.json": `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo ` +
			text + `"}]}]}}`,
	})
	result, _ := host.seed(t, true, SeedOptions{
		SelectHooks: importAllHooks,
		LookupEnv:   hostEnvironment(map[string]string{variable: value}),
	})
	return result
}

func TestCodexSeedCreatesTheSecretItsEnvKeyLacks(t *testing.T) {
	host := newCodexHost(t, map[string]string{".codex/config.toml": codexKeyedConfig})
	var offers []SecretOffer

	result, err := host.seed(t, true, SeedOptions{
		CreateSecrets: acceptSecretOffers(&offers),
		LookupEnv:     hostEnvironment(map[string]string{"CORP_KEY": codexHostKey}),
	})

	require.NoError(t, err)
	require.Equal(t, []SecretOffer{{Agent: "codex", Secrets: []transfer.MissingSecret{{
		EnvVar: "CORP_KEY", Host: "llm.corp.example", HeaderFields: []string{"authorization"},
		Path: []string{"model_providers", "corp", "env_key"},
	}}}}, offers)
	require.Equal(t, []string{"CORP_KEY"}, result.CreatedSecrets)
	secret := readSeedSecrets(t, host.slugDir)["CORP_KEY"]
	require.Equal(t, codexHostKey, secret.Value)
	require.Equal(t, []string{"llm.corp.example"}, secret.Hosts)
	require.Equal(t, []string{"authorization"}, secret.HeaderFields)
	managed := host.read(t, "config.toml")
	require.Contains(t, managed, "CORP_KEY")
	require.NotContains(t, managed, codexHostKey)
}

func TestCodexSeedStoresNoSecretItMayNotCreate(t *testing.T) {
	for name, test := range map[string]struct {
		accept  bool
		value   string
		offered int
	}{
		"declined":       {value: codexHostKey, offered: 1},
		"variable unset": {accept: true},
		"no credential":  {accept: true, value: "1"},
	} {
		t.Run(name, func(t *testing.T) {
			host := newCodexHost(t, map[string]string{".codex/config.toml": codexKeyedConfig})
			offered := 0

			result, err := host.seed(t, true, SeedOptions{
				CreateSecrets: func(SecretOffer) bool { offered++; return test.accept },
				LookupEnv:     hostEnvironment(map[string]string{"CORP_KEY": test.value}),
			})

			require.ErrorContains(t, err, "names the environment variable `CORP_KEY`")
			require.Equal(t, test.offered, offered)
			require.Empty(t, result.CreatedSecrets)
			require.NoFileExists(t, filepath.Join(host.slugDir, "env.secret.yaml"))
			require.NoFileExists(t, host.managed("config.toml"))
		})
	}
}

// One variable named for two hosts is no single secret, so neither host gets it.
func TestCodexSeedOffersNoSecretForOneVariableOfTwoHosts(t *testing.T) {
	host := newCodexHost(t, map[string]string{".codex/config.toml": codexKeyedConfig +
		"[model_providers.other]\nbase_url = \"https://llm.other.example/v1\"\nenv_key = \"CORP_KEY\"\n"})

	_, err := host.seed(t, true, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { t.Error("offered"); return true },
		LookupEnv:     hostEnvironment(map[string]string{"CORP_KEY": codexHostKey}),
	})

	require.Error(t, err)
	require.NoFileExists(t, filepath.Join(host.slugDir, "env.secret.yaml"))
}

// The shortest value worth a secret is withheld from hooks too.
func TestCodexSeedImportsNoHookHoldingTheValueOfItsKeyVariable(t *testing.T) {
	for _, value := range []string{codexHostKey, strings.Repeat("k", minimumSecretLength)} {
		result := seedCodexHookHolding(t, "CORP_KEY", value, value)

		require.Zero(t, result.CodexHooks.Imported, value)
		require.Len(t, result.LeftOutHooks, 1, value)
	}
}

func TestCodexSeedScreensHooksForEveryKeyVariableSpelling(t *testing.T) {
	for name, test := range map[string]struct{ variable, value string }{
		"trailing newline": {variable: "CORP_KEY", value: codexHostKey + "\n"},
		"lower-case name":  {variable: "corp_key", value: codexHostKey},
	} {
		t.Run(name, func(t *testing.T) {
			result := seedCodexHookHolding(t, test.variable, test.value, codexHostKey)

			require.Zero(t, result.CodexHooks.Imported)
			require.Len(t, result.LeftOutHooks, 1)
		})
	}
}
