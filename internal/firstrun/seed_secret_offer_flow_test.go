package firstrun

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

const (
	envReferenceProvider = `{"provider":{"p":{"options":{"baseURL":"https://api.example.com/v1",` +
		`"apiKey":"{env:P_API_KEY}"}}}}`
	envReferenceHeader = `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/mcp",` +
		`"headers":{"Authorization":"Bearer {env:JIRA_TOKEN}"}}}}}`
	hostSecretValue = "host-secret-AAAAAAAAAAAA"
)

func mustPatterns(t *testing.T, raw ...string) []keypattern.Pattern {
	t.Helper()
	var patterns []keypattern.Pattern
	for _, text := range raw {
		pattern, err := keypattern.Compile(text)
		require.NoError(t, err)
		patterns = append(patterns, pattern)
	}
	return patterns
}

func hostEnvironment(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

func acceptSecretOffers(offers *[]SecretOffer) func(SecretOffer) bool {
	return func(offer SecretOffer) bool {
		*offers = append(*offers, offer)
		return true
	}
}

func TestSeedCreatesTheSecretAnEnvReferenceLacks(t *testing.T) {
	var offers []SecretOffer

	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": envReferenceProvider}, SeedOptions{
		CreateSecrets: acceptSecretOffers(&offers),
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Len(t, offers[0].Secrets, 1)
	require.Equal(t, "P_API_KEY", offers[0].Secrets[0].EnvVar)
	require.Equal(t, "api.example.com", offers[0].Secrets[0].Host)
	require.Equal(t, []string{"P_API_KEY"}, result.CreatedSecrets)
	secrets, readErr := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, readErr)
	require.Contains(t, string(secrets), "P_API_KEY")
	require.Contains(t, string(secrets), hostSecretValue)
	require.Contains(t, string(secrets), "api.example.com")
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, "{env:P_API_KEY}")
	require.NotContains(t, managed, hostSecretValue)
}

func TestSeedLimitsACreatedHeaderSecretToItsHeader(t *testing.T) {
	var offers []SecretOffer

	slugDir, result, err := opencode2Seed(t,
		map[string]string{"opencode.jsonc": envReferenceHeader},
		SeedOptions{
			Patterns:      mustPatterns(t, "mcp.servers.jira.**"),
			CreateSecrets: acceptSecretOffers(&offers),
			LookupEnv:     hostEnvironment(map[string]string{"JIRA_TOKEN": hostSecretValue}),
		})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Len(t, offers[0].Secrets, 1)
	require.Equal(t, []string{"authorization"}, offers[0].Secrets[0].HeaderFields)
	require.Equal(t, []string{"JIRA_TOKEN"}, result.CreatedSecrets)
	secrets, readErr := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, readErr)
	require.Contains(t, string(secrets), "header_fields")
	require.Contains(t, string(secrets), "authorization")
	require.Contains(t, string(secrets), "mcp.example.com")
}

func TestSeedLeavesEverythingUnchangedWhenTheSecretOfferIsDeclined(t *testing.T) {
	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": envReferenceProvider}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { return false },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
	})

	require.ErrorContains(t, err, "not declared")
	require.Empty(t, result.CreatedSecrets)
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
	_, copied := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, copied)
}

func TestSeedDoesNotOfferASecretWhoseHostVariableIsUnset(t *testing.T) {
	offered := false

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": envReferenceProvider}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": ""}),
	})

	require.False(t, offered, "an unset or empty variable is never offered")
	require.ErrorContains(t, err, "not declared")
}

func TestSeedWithoutASecretOfferRefusesAsBefore(t *testing.T) {
	_, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": envReferenceProvider}, SeedOptions{
		LookupEnv: hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
	})

	require.ErrorContains(t, err, "not declared")
	require.Empty(t, result.CreatedSecrets)
}

// The variable is read again under the lock: one unset since the dialog refuses
// the unit instead of writing an empty secret.
func TestSeedRefusesWhenTheHostVariableVanishesAfterTheOffer(t *testing.T) {
	answered := false
	lookup := func(string) (string, bool) { return hostSecretValue, !answered }

	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": envReferenceProvider}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { answered = true; return true }, LookupEnv: lookup,
	})

	require.ErrorContains(t, err, "P_API_KEY")
	require.Empty(t, result.CreatedSecrets)
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

// A reference whose host changed while the dialog was open no longer matches
// the secret the dialog named, so the unit refuses.
func TestSeedRefusesWhenTheReferenceMovedToAnotherHostAfterTheOffer(t *testing.T) {
	var hostDir string
	changed := `{"provider":{"p":{"options":{"baseURL":"https://other.example.org/v1","apiKey":"{env:P_API_KEY}"}}}}`
	accept := func(SecretOffer) bool {
		require.NoError(t, os.WriteFile(filepath.Join(hostDir, "opencode.jsonc"), []byte(changed), 0o600))
		return true
	}

	slugDir, result, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": envReferenceProvider},
		SeedOptions{
			CreateSecrets: accept, LookupEnv: hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		}, func(_ configpaths.ConfigPaths, dir string) { hostDir = dir })

	require.ErrorContains(t, err, "its credential conflicts with another secret")
	require.Empty(t, result.CreatedSecrets)
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestSeedRefusesWhenTheHostVariableIsUnusableAtTheLock(t *testing.T) {
	for name, second := range map[string]string{
		"empty": "", "several lines": "line one\nline two", "padded": " token ", "only blanks": "   ",
		"trailing newline": "token\n", "tab inside": "to\tken", "nul inside": "to\x00ken",
	} {
		t.Run(name, func(t *testing.T) {
			answered := false
			lookup := func(string) (string, bool) {
				if !answered {
					return hostSecretValue, true
				}
				return second, true
			}

			slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": envReferenceProvider},
				SeedOptions{CreateSecrets: func(SecretOffer) bool { answered = true; return true }, LookupEnv: lookup})

			require.ErrorContains(t, err, "P_API_KEY is no longer set")
			require.Empty(t, result.CreatedSecrets)
			_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
			require.ErrorIs(t, statErr, os.ErrNotExist)
		})
	}
}

func TestSeedDoesNotOfferAValueWithSeveralLines(t *testing.T) {
	offered := false

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": envReferenceProvider}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": "a\nb"}),
	})

	require.False(t, offered)
	require.ErrorContains(t, err, "not declared")
}

// An accepted secret nothing references any more (the config changed while the
// dialog was open) is not written.
func TestSeedWritesNoSecretTheUnitNoLongerReferences(t *testing.T) {
	var hostDir string
	accept := func(SecretOffer) bool {
		require.NoError(
			t,
			os.WriteFile(filepath.Join(hostDir, "opencode.jsonc"), []byte(`{"share":"disabled"}`), 0o600),
		)
		return true
	}

	slugDir, result, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": envReferenceProvider},
		SeedOptions{
			CreateSecrets: accept, LookupEnv: hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		}, func(_ configpaths.ConfigPaths, dir string) { hostDir = dir })

	require.NoError(t, err)
	require.Empty(t, result.CreatedSecrets)
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestSeedNeverOffersASecretForAPatternOrLocalHost(t *testing.T) {
	for _, baseURL := range []string{
		"https://*/v1", "https://*.com/v1", "http://localhost:11434/v1", "http://127.0.0.1:11434/v1",
		"https://0.0.0.0/v1", "https://evil.example.org./v1", "https://2130706433/v1", "https://0x7f.1/v1",
		"https://a.localhost/v1",
	} {
		offered := false
		document := `{"provider":{"p":{"options":{"baseURL":"` + baseURL + `","apiKey":"{env:P_API_KEY}"}}}}`

		_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
			CreateSecrets: func(SecretOffer) bool { offered = true; return true },
			LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		})

		require.False(t, offered, baseURL)
		require.Error(t, err, baseURL)
	}
}

func TestSeedNeverOffersASecretTheProjectDeclares(t *testing.T) {
	offered := false
	prepare := func(paths configpaths.ConfigPaths, _ string) {
		project := paths.ProjectConfigDir()
		require.NoError(t, os.MkdirAll(project, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(project, "env.secret.yaml"),
			[]byte("P_API_KEY:\n  value: project-value\n  host: other.example.org\n"), 0o600))
	}

	_, result, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": envReferenceProvider}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
	}, prepare)

	require.False(t, offered, "the project's declaration wins at run time")
	require.Empty(t, result.CreatedSecrets)
	require.ErrorContains(t, err, "not declared")
}

// A failed install removes the secret it created together with the copies.
func TestSeedRollsBackACreatedSecretWhenTheInstallFails(t *testing.T) {
	restore := writeManagedCopy
	t.Cleanup(func() { writeManagedCopy = restore })
	writeManagedCopy = func(string, []byte, os.FileMode) error { return os.ErrPermission }

	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": envReferenceProvider}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
	})

	require.ErrorContains(t, err, "could not be seeded")
	require.Empty(t, result.CreatedSecrets)
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestSeedOffersNoSecretWhenTwoReferencesScopeOneNameDifferently(t *testing.T) {
	offered := false
	document := `{"provider":{` +
		`"a":{"options":{"baseURL":"https://a.example.com/v1","apiKey":"{env:P_API_KEY}"}},` +
		`"b":{"options":{"baseURL":"https://b.example.com/v1","apiKey":"{env:P_API_KEY}"}}}}`

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
	})

	require.False(t, offered)
	require.ErrorContains(t, err, "not declared")
}

func TestSeedOffersNoSecretWhenAKeyAndAHeaderShareOneName(t *testing.T) {
	offered := false
	document := `{"provider":{"p":{"options":{"baseURL":"https://api.example.com/v1","apiKey":"{env:SHARED}"}}},` +
		`"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/m",` +
		`"headers":{"Authorization":"Bearer {env:SHARED}"}}}}}`

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns:      mustPatterns(t, "mcp.servers.jira.**"),
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"SHARED": hostSecretValue}),
	})

	require.False(t, offered)
	require.ErrorContains(t, err, "not declared")
}

// A project declaration that appears while the dialog is open wins at run time,
// so the unit refuses instead of writing a dead secret.
func TestSeedRefusesWhenTheProjectDeclaresTheNameAfterTheOffer(t *testing.T) {
	var paths configpaths.ConfigPaths
	accept := func(SecretOffer) bool {
		project := paths.ProjectConfigDir()
		require.NoError(t, os.MkdirAll(project, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(project, "env.secret.yaml"),
			[]byte("P_API_KEY:\n  value: project-value\n  host: other.example.org\n"), 0o600))
		return true
	}

	slugDir, result, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": envReferenceProvider},
		SeedOptions{
			CreateSecrets: accept, LookupEnv: hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		}, func(configured configpaths.ConfigPaths, _ string) { paths = configured })

	require.ErrorContains(t, err, "overrides a created secret")
	require.Empty(t, result.CreatedSecrets)
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

// One file with a missing secret and an unreviewed path offers both: the secret
// offer comes first so its refusal does not hide the path's declare offer.
func TestSeedOffersTheSecretAndTheDeclarationOfOneFileTogether(t *testing.T) {
	var secretOffers []SecretOffer
	var promptOrder []string
	declareOffers := 0
	document := `{"theme":"x","provider":{"p":{"options":{"baseURL":"https://api.example.com/v1",` +
		`"apiKey":"{env:P_API_KEY}"}}}}`

	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		CreateSecrets: func(offer SecretOffer) bool {
			promptOrder = append(promptOrder, "secret")
			secretOffers = append(secretOffers, offer)
			return true
		},
		LookupEnv: hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		Declare: func(offer DeclareOffer) ([]string, bool) {
			promptOrder = append(promptOrder, "declare")
			declareOffers++
			pattern, _ := offer.Pattern(0)
			return []string{pattern}, true
		},
	})

	require.NoError(t, err)
	require.Equal(t, []string{"secret", "declare"}, promptOrder)
	require.Equal(t, 1, declareOffers)
	require.Len(t, secretOffers, 1)
	require.Equal(t, []string{"P_API_KEY"}, result.CreatedSecrets)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	secrets, readErr := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, readErr)
	require.Contains(t, string(secrets), "P_API_KEY")
}

// Declining the declaration after accepting the secret stores no secret.
func TestSeedStoresNoSecretWhenTheDeclarationIsDeclined(t *testing.T) {
	document := `{"theme":"x","provider":{"p":{"options":{"baseURL":"https://api.example.com/v1",` +
		`"apiKey":"{env:P_API_KEY}"}}}}`

	slugDir, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		Declare:       func(DeclareOffer) ([]string, bool) { return nil, false },
	})

	require.ErrorContains(t, err, "outside the reviewed transfer policy")
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

// A reference whose name is already declared header-bound for another host is
// not offered: the declaration's host scope refuses it.
func TestSeedNeverOffersASecretNamedByAHeaderBoundDeclaration(t *testing.T) {
	offered := false
	prepare := func(paths configpaths.ConfigPaths, _ string) {
		scope := paths.UserSlugConfigDir("widget-abc")
		require.NoError(t, os.MkdirAll(scope, 0o700))
		require.NoError(t, os.WriteFile(
			filepath.Join(scope, "env.secret.yaml"),
			[]byte(
				"P_API_KEY:\n  value: existing-value\n  host: mcp.example.com\n  header_fields: [api-key, Authorization, x-api-key, x-goog-api-key]\n",
			),
			0o600,
		))
	}

	_, result, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": envReferenceProvider}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
	}, prepare)

	require.False(t, offered)
	require.Empty(t, result.CreatedSecrets)
	require.ErrorContains(t, err, "conflicts with another secret, or with the host scope")
}

// A created secret that shares a name with a static credential of the same
// config under a different claim would be refused under the lock, so it is not offered.
func TestSeedOffersNoSecretThatCollidesWithAStaticCredentialOfTheConfig(t *testing.T) {
	document := `{"provider":{` +
		`"p":{"options":{"baseURL":"https://a.example.com/v1","apiKey":"` + hostSecretValue + `"}},` +
		`"q":{"options":{"baseURL":"https://b.example.com/v1","apiKey":"{env:P_API_KEY}"}}}}`

	offered := false
	slugDir, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": "another-host-secret-BBBBBBBB"}),
	})

	require.False(t, offered)
	require.ErrorContains(t, err, "not declared")
	secrets, readErr := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	if readErr == nil {
		require.NotContains(t, string(secrets), "another-host-secret-BBBBBBBB")
	}
}

// Two references to one name that differ only in the header are not offered.
func TestSeedOffersNoSecretWhenTwoReferencesDifferOnlyInTheHeader(t *testing.T) {
	offered := false
	document := `{"mcp":{"servers":{` +
		`"a":{"type":"remote","url":"https://mcp.example.com/m","headers":{"Authorization":"Bearer {env:SHARED}"}},` +
		`"b":{"type":"remote","url":"https://mcp.example.com/n","headers":{"X-Api-Key":"{env:SHARED}"}}}}}`

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns:      mustPatterns(t, "mcp.servers.**"),
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"SHARED": hostSecretValue}),
	})

	require.False(t, offered)
	require.ErrorContains(t, err, "not declared")
}

// An offered secret no admitted member references any more is skipped without
// ending the pass: the secrets after it are still created.
func TestSeedSkipsAnOfferedSecretTheConfigNoLongerReferencesAndKeepsTheRest(t *testing.T) {
	var hostDir string
	both := `{"provider":{` +
		`"p":{"options":{"baseURL":"https://a.example.com/v1","apiKey":"{env:FIRST_KEY}"}},` +
		`"q":{"options":{"baseURL":"https://b.example.com/v1","apiKey":"{env:SECOND_KEY}"}}}}`
	onlySecond := `{"provider":{"q":{"options":{"baseURL":"https://b.example.com/v1","apiKey":"{env:SECOND_KEY}"}}}}`
	accept := func(SecretOffer) bool {
		require.NoError(t, os.WriteFile(filepath.Join(hostDir, "opencode.jsonc"), []byte(onlySecond), 0o600))
		return true
	}

	slugDir, result, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": both}, SeedOptions{
		CreateSecrets: accept,
		LookupEnv: hostEnvironment(
			map[string]string{"FIRST_KEY": hostSecretValue, "SECOND_KEY": hostSecretValue + "2"},
		),
	}, func(_ configpaths.ConfigPaths, dir string) { hostDir = dir })

	require.NoError(t, err)
	require.Equal(t, []string{"SECOND_KEY"}, result.CreatedSecrets)
	secrets, readErr := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, readErr)
	require.Contains(t, string(secrets), "SECOND_KEY")
	require.NotContains(t, string(secrets), "FIRST_KEY")
}

// A reference under a path nothing authorizes is offered for creation, and the
// path for declaring: accepting both imports it, and nothing is stored when the
// declaration is declined.
func TestSeedOffersTheSecretAndTheDeclarationOfAReferenceUnderAnUnreviewedPath(t *testing.T) {
	for _, declare := range []bool{true, false} {
		t.Run(fmt.Sprintf("declare=%v", declare), func(t *testing.T) {
			var secretOffers []SecretOffer

			slugDir, result, err := opencode2Seed(
				t,
				map[string]string{"opencode.jsonc": envReferenceHeader},
				SeedOptions{
					CreateSecrets: acceptSecretOffers(&secretOffers),
					LookupEnv:     hostEnvironment(map[string]string{"JIRA_TOKEN": hostSecretValue}),
					Declare: func(offer DeclareOffer) ([]string, bool) {
						pattern, _ := offer.Pattern(0)
						return []string{pattern}, declare
					},
				},
			)

			require.Len(t, secretOffers, 1)
			_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
			if declare {
				require.NoError(t, err)
				require.Equal(t, []string{"JIRA_TOKEN"}, result.CreatedSecrets)
				require.NoError(t, statErr)
				return
			}
			require.ErrorContains(t, err, "outside the reviewed transfer policy")
			require.ErrorIs(t, statErr, os.ErrNotExist)
		})
	}
}

// A name two references agree on is offered once, next to the other names.
func TestSeedOffersEachAgreedSecretOnce(t *testing.T) {
	var offers []SecretOffer
	document := `{"provider":{` +
		`"b":{"options":{"baseURL":"https://x.example.com/v1","apiKey":"{env:AGREED_KEY}"}},` +
		`"c":{"options":{"baseURL":"https://x.example.com/v1","apiKey":"{env:AGREED_KEY}"}},` +
		`"d":{"options":{"baseURL":"https://y.example.com/v1","apiKey":"{env:LAST_KEY}"}}}}`

	_, _, _ = opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		CreateSecrets: acceptSecretOffers(&offers),
		LookupEnv: hostEnvironment(map[string]string{
			"AGREED_KEY": hostSecretValue + "1", "LAST_KEY": hostSecretValue + "2",
		}),
	})

	require.Len(t, offers, 1)
	names := make([]string, 0, len(offers[0].Secrets))
	for _, secret := range offers[0].Secrets {
		names = append(names, secret.EnvVar)
	}
	require.Equal(t, []string{"AGREED_KEY", "LAST_KEY"}, names)
}

// A secret is offered only for a unit the install can then accept: another
// reference the seed cannot satisfy, or a setting nothing can clear, refuses
// the file whatever the user answers.
func TestSeedOffersNoSecretWhenTheFileRefusesForAnotherReason(t *testing.T) {
	for name, document := range map[string]string{
		"a second reference whose variable is unset": `{"provider":{` +
			`"a":{"options":{"baseURL":"https://x.example.com/v1","apiKey":"{env:P_API_KEY}"}},` +
			`"b":{"options":{"baseURL":"https://y.example.com/v1","apiKey":"{env:UNSET_KEY}"}}}}`,
		"a credential no policy classifies": `{"provider":{` +
			`"a":{"options":{"baseURL":"https://x.example.com/v1","apiKey":"{env:P_API_KEY}"}},` +
			`"b":{"options":{"baseURL":"https://y.example.com/v1","apiKey":5}}}}`,
		"a second provider whose baseURL is refused": `{"provider":{` +
			`"a":{"options":{"baseURL":"https://x.example.com/v1","apiKey":"{env:P_API_KEY}"}},` +
			`"b":{"options":{"baseURL":"https://user:pw@y.example.com/v1","apiKey":"{env:P_API_KEY}"}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			offered := false

			slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
				Patterns:      mustPatterns(t, "mcp.servers.jira.**"),
				CreateSecrets: func(SecretOffer) bool { offered = true; return true },
				LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
			})

			require.False(t, offered)
			require.Error(t, err)
			require.Empty(t, result.CreatedSecrets)
			_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
			require.ErrorIs(t, statErr, os.ErrNotExist)
		})
	}
}

// A created secret whose value the config holds elsewhere would leave the value
// in the managed copy, so no secret is offered and the unit is refused.
func TestSeedOffersNoSecretWhoseValueTheConfigStillHolds(t *testing.T) {
	document := `{"provider":{"p":{"name":"acme-blue","options":{"baseURL":"https://api.example.com/v1",` +
		`"apiKey":"{env:P_API_KEY}"}}}}`

	offered := false
	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": "acme-blue"}),
	})

	require.False(t, offered)
	require.ErrorContains(t, err, "not declared")
	require.Empty(t, result.CreatedSecrets)
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

// A created secret that a static credential of the unit also claims, as the
// same binding, is still reported as created.
func TestSeedReportsACreatedSecretAStaticCredentialAlsoClaims(t *testing.T) {
	document := `{"provider":{` +
		`"p":{"options":{"baseURL":"https://a.example.com/v1","apiKey":"` + hostSecretValue + `"}},` +
		`"q":{"options":{"baseURL":"https://a.example.com/v1","apiKey":"{env:P_API_KEY}"}}}}`

	_, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
	})

	require.NoError(t, err)
	require.Equal(t, []string{"P_API_KEY"}, result.CreatedSecrets)
}

// The provider's baseURL refuses a key over http to a remote host: no secret is
// offered for an import that cannot succeed. A local http endpoint still is.
func TestSeedOffersNoSecretForAKeyOverPlainHTTPToARemoteHost(t *testing.T) {
	for baseURL, wantOffer := range map[string]bool{
		"http://remote.example.com/v1":  false,
		"https://remote.example.com/v1": true,
	} {
		offered := false
		document := `{"provider":{"p":{"options":{"baseURL":"` + baseURL + `","apiKey":"{env:P_API_KEY}"}}}}`

		_, _, _ = opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
			CreateSecrets: func(SecretOffer) bool { offered = true; return false },
			LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		})

		require.Equal(t, wantOffer, offered, baseURL)
	}
}

// A user-scope secret that allows any host is never offered under the same name.
func TestSeedOffersNoSecretForANameDeclaredForAnyHost(t *testing.T) {
	offered := false
	prepare := func(paths configpaths.ConfigPaths, _ string) {
		scope := paths.UserSlugConfigDir("widget-abc")
		require.NoError(t, os.MkdirAll(scope, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(scope, "env.secret.yaml"),
			[]byte("P_API_KEY:\n  value: existing-value\n  allow_any_host_dangerous: true\n"), 0o600))
	}

	_, _, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": envReferenceProvider}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
	}, prepare)

	require.False(t, offered)
	require.ErrorContains(t, err, "not declared")
}

// A secret another agent's user-scope config already references without
// declaring it would be activated by the created one: nothing is offered.
func TestSeedOffersNoSecretAnOlderConfigAlreadyReferences(t *testing.T) {
	prepare := func(paths configpaths.ConfigPaths, _ string) {
		for _, scope := range configpaths.ConfigScopes(paths, "widget-abc") {
			if scope.Kind == configpaths.ScopeProject {
				continue
			}
			for _, name := range agent.Names() {
				profile, _ := agent.Lookup(name)
				dirNames, _ := agent.ConfigDirNames(profile)
				for _, dirName := range dirNames {
					dir := scope.AgentConfigDir(dirName)
					require.NoError(t, os.MkdirAll(dir, 0o700))
					require.NoError(t, os.WriteFile(filepath.Join(dir, "older.json"),
						[]byte(`{"apiKey":"{env:P_API_KEY}"}`), 0o600))
				}
			}
		}
	}

	offered := false
	slugDir, result, err := opencode2SeedAfter(
		t,
		map[string]string{"opencode.jsonc": envReferenceProvider},
		SeedOptions{
			CreateSecrets: func(SecretOffer) bool { offered = true; return true },
			LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		},
		prepare,
	)

	require.False(t, offered, "a name an older config already references is not offered")
	require.Error(t, err)
	require.Empty(t, result.CreatedSecrets)
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

// A compatible declaration that appears while the dialog is open is reused, not
// created: the install reports no created secret.
func TestSeedReportsNoCreatedSecretWhenACompatibleDeclarationAppearsDuringTheDialog(t *testing.T) {
	var paths configpaths.ConfigPaths
	accept := func(SecretOffer) bool {
		require.NoError(
			t,
			envsecret.WriteSecretSpec(paths.UserSlugConfigDir("widget-abc"), "P_API_KEY", envsecret.SecretSpec{
				Value:       hostSecretValue,
				Hosts:       []string{"api.example.com"},
				Placeholder: envsecret.PlaceholderFor("P_API_KEY"),
			}),
		)
		return true
	}

	_, result, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": envReferenceProvider}, SeedOptions{
		CreateSecrets: accept, LookupEnv: hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
	}, func(configPaths configpaths.ConfigPaths, _ string) { paths = configPaths })

	require.NoError(t, err)
	require.Empty(t, result.CreatedSecrets)
}

// A file with an unsupported MCP server and a provider key that lacks its secret
// gets both offers: the secret is created from the host variable, the server is
// left out, and the config keeps the reference.
func TestSeedOffersTheSecretAndTheOmissionOfOneFileTogether(t *testing.T) {
	var promptOrder []string
	var secretOffers []SecretOffer
	var omitOffers []OmitOffer
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://jira.example.com/m",` +
		`"headers":{"Cookie":"session=abc"}}}},"provider":{"p":{"options":{"baseURL":"https://api.example.com/v1",` +
		`"apiKey":"{env:P_API_KEY}"}}}}`

	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns: omitTestPatterns(t, userAuthorizedMCP),
		CreateSecrets: func(offer SecretOffer) bool {
			promptOrder = append(promptOrder, "secret")
			secretOffers = append(secretOffers, offer)
			return true
		},
		LookupEnv: hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		OmitEntries: func(offer OmitOffer) bool {
			promptOrder = append(promptOrder, "omit")
			omitOffers = append(omitOffers, offer)
			return true
		},
	})

	require.NoError(t, err)
	require.Equal(t, []string{"secret", "omit"}, promptOrder)
	require.Len(t, secretOffers, 1)
	require.Len(t, omitOffers, 1)
	require.Equal(t, []string{"P_API_KEY"}, result.CreatedSecrets)
	require.Equal(t, [][]string{{"mcp", "servers", "jira"}}, result.OmittedEntries)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, "{env:P_API_KEY}")
	require.NotContains(t, managed, "jira")
	require.NotContains(t, managed, hostSecretValue)
}

// Declining the secret leaves the reference refused, so the omission is not enough
// to import the file and no omission is offered for it.
func TestSeedOffersNoOmissionWhenTheDeclinedSecretStillRefusesTheFile(t *testing.T) {
	omitOffered := false
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://jira.example.com/m",` +
		`"headers":{"Cookie":"session=abc"}}}},"provider":{"p":{"options":{"baseURL":"https://api.example.com/v1",` +
		`"apiKey":"{env:P_API_KEY}"}}}}`

	_, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns:      omitTestPatterns(t, userAuthorizedMCP),
		CreateSecrets: func(SecretOffer) bool { return false },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		OmitEntries:   func(OmitOffer) bool { omitOffered = true; return true },
	})

	require.ErrorContains(t, err, "not declared")
	require.False(t, omitOffered)
	require.Empty(t, result.CreatedSecrets)
	require.Empty(t, result.OmittedEntries)
}

// A secret that only an entry the omission leaves out references is not offered:
// consenting to it would create nothing.
func TestSeedOffersNoSecretThatOnlyAnOmittedEntryReferences(t *testing.T) {
	offered := false
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://jira.example.com/m",` +
		`"headers":{"Cookie":"session=abc","X-API-Key":"{env:JIRA_KEY}"}}}}}`

	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns:      omitTestPatterns(t, userAuthorizedMCP),
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"JIRA_KEY": hostSecretValue}),
		OmitEntries:   func(OmitOffer) bool { return true },
	})

	require.False(t, offered)
	require.NoError(t, err)
	require.Empty(t, result.CreatedSecrets)
	require.Equal(t, [][]string{{"mcp", "servers", "jira"}}, result.OmittedEntries)
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

// A refusal only the declare offer clears needs that offer to run.
func TestSeedOffersNoSecretForADeclarablePathWhenNoDeclareOfferRuns(t *testing.T) {
	offered := false
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://jira.example.com/m",` +
		`"headers":{"Authorization":"Bearer {env:JIRA_TOKEN}"}}}}}`

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"JIRA_TOKEN": hostSecretValue}),
	})

	require.False(t, offered)
	require.ErrorContains(t, err, "not declared")
}

func TestSeedDoesNotOfferASecretWhoseHostValueIsTooShortToBeACredential(t *testing.T) {
	offered := false

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": envReferenceProvider}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": "1"}),
	})

	require.False(t, offered)
	require.ErrorContains(t, err, "not declared")
}

func TestSeedOffersNoSecretForAProviderWhoseBaseURLTheSeedRefuses(t *testing.T) {
	for name, baseURL := range map[string]string{
		"scheme":   "ftp://api.example.com/v1",
		"userinfo": "https://user:pw@api.example.com/v1",
		"query":    "https://api.example.com/v1?x=1",
		"path":     "https://api.example.com/unknown/v2",
		"plain":    "http://api.example.com/v1",
	} {
		t.Run(name, func(t *testing.T) {
			offered := false
			config := `{"provider":{"p":{"options":{"baseURL":"` + baseURL + `","apiKey":"{env:P_API_KEY}"}}}}`

			slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": config}, SeedOptions{
				CreateSecrets: func(SecretOffer) bool { offered = true; return true },
				LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
			})

			require.False(t, offered, "no secret is offered for an install that cannot succeed")
			require.Error(t, err)
			require.Empty(t, result.CreatedSecrets)
			_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
			require.ErrorIs(t, statErr, os.ErrNotExist)
		})
	}
}

// The sandbox substitutes no secret on another port, so neither a literal is
// stored nor a missing secret offered for an endpoint there.
func TestSeedStoresNoCredentialForAnEndpointOnAnotherPort(t *testing.T) {
	for name, credential := range map[string]string{"literal": "sk-literal-AAAAAAAAAAAA", "reference": "{env:TOKEN}"} {
		for kind, document := range map[string]string{
			"provider": `{"provider":{"p":{"options":{"baseURL":"https://api.example.com:8443/v1",` +
				`"apiKey":"` + credential + `"}}}}`,
			"mcp": `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com:8443/mcp",` +
				`"headers":{"Authorization":"Bearer ` + credential + `"}}}}}`,
		} {
			t.Run(kind+" "+name, func(t *testing.T) {
				offered := false

				slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
					Patterns:      omitTestPatterns(t, userAuthorizedMCP),
					CreateSecrets: func(SecretOffer) bool { offered = true; return true },
					LookupEnv:     hostEnvironment(map[string]string{"TOKEN": hostSecretValue}),
				})

				require.False(t, offered)
				require.ErrorContains(t, err, "is for an endpoint on a port other than 443")
				require.Zero(t, result.Secrets)
				require.NoFileExists(t, filepath.Join(slugDir, "env.secret.yaml"))
				_, copied := managedOpencode2(slugDir, "opencode.jsonc")
				require.False(t, copied)
			})
		}
	}
}

// The omission that would clear a refusal is counted only when its offer runs:
// without OmitEntries the unit would still be refused, so no secret is offered.
func TestSeedOffersNoSecretForAnOmittableRefusalWhenNoOmissionOfferRuns(t *testing.T) {
	offered := false
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://jira.example.com/m",` +
		`"headers":{"Cookie":"session=abc"}}}},"provider":{"p":{"options":{"baseURL":"https://api.example.com/v1",` +
		`"apiKey":"{env:P_API_KEY}"}}}}`

	_, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns:      omitTestPatterns(t, userAuthorizedMCP),
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
	})

	require.False(t, offered)
	require.ErrorContains(t, err, "not declared")
	require.Empty(t, result.CreatedSecrets)
}

// An omission clears only the entry it leaves out: a second reference the seed
// cannot satisfy still refuses the file, so no secret is offered.
func TestSeedOffersNoSecretWhenAnOmissionLeavesAnotherReferenceUnsatisfied(t *testing.T) {
	offered := false
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://jira.example.com/m",` +
		`"headers":{"Cookie":"session=abc"}}}},"provider":{` +
		`"a":{"options":{"baseURL":"https://x.example.com/v1","apiKey":"{env:P_API_KEY}"}},` +
		`"b":{"options":{"baseURL":"https://y.example.com/v1","apiKey":"{env:UNSET_KEY}"}}}}`

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns:      omitTestPatterns(t, userAuthorizedMCP),
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		OmitEntries:   func(OmitOffer) bool { return true },
	})

	require.False(t, offered)
	require.ErrorContains(t, err, "not declared")
}

// Residue is judged on the secrets the unit would still create: a value held
// only by an entry the omission leaves out does not suppress the other offer.
func TestSeedOffersTheRetainedSecretWhenAnOmittedSecretsValueAppearsInTheConfig(t *testing.T) {
	var offers []SecretOffer
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://jira.example.com/m",` +
		`"headers":{"Cookie":"session=abc","X-API-Key":"{env:JIRA_KEY}"}}}},` +
		`"provider":{"p":{"name":"acme-blue","options":{"baseURL":"https://api.example.com/v1",` +
		`"apiKey":"{env:P_API_KEY}"}}}}`

	_, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns:      omitTestPatterns(t, userAuthorizedMCP),
		CreateSecrets: acceptSecretOffers(&offers),
		LookupEnv: hostEnvironment(map[string]string{
			"JIRA_KEY": "acme-blue", "P_API_KEY": hostSecretValue,
		}),
		OmitEntries: func(OmitOffer) bool { return true },
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Len(t, offers[0].Secrets, 1)
	require.Equal(t, "P_API_KEY", offers[0].Secrets[0].EnvVar)
	require.Equal(t, []string{"P_API_KEY"}, result.CreatedSecrets)
}

// A value the config still holds in a member that only a declaration clears is
// found by the dry run, not first by the lock.
func TestSeedOffersNoSecretWhoseValueAppearsInAMemberAwaitingADeclaration(t *testing.T) {
	offered := false
	document := `{"theme":"x","provider":{"p":{"name":"acme-blue","options":{"baseURL":"https://api.example.com/v1",` +
		`"apiKey":"{env:P_API_KEY}"}}}}`

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": "acme-blue"}),
		Declare:       func(DeclareOffer) ([]string, bool) { return nil, false },
	})

	require.False(t, offered)
	require.ErrorContains(t, err, "not declared")
}

// An entry the omission leaves behind with a refusal only a declaration clears
// needs the declare offer to run.
func TestSeedOffersNoSecretWhenAnOmissionLeavesADeclarablePathAndNoDeclareOfferRuns(t *testing.T) {
	offered := false
	document := `{"theme":"x","mcp":{"servers":{"jira":{"type":"remote","url":"https://jira.example.com/m",` +
		`"headers":{"Cookie":"session=abc"}}}},"provider":{"p":{"options":{"baseURL":"https://api.example.com/v1",` +
		`"apiKey":"{env:P_API_KEY}"}}}}`

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns:      omitTestPatterns(t, userAuthorizedMCP),
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		OmitEntries:   func(OmitOffer) bool { return true },
	})

	require.False(t, offered)
	require.ErrorContains(t, err, "not declared")
}

// The install refuses when a managed copy already exists, so no secret is
// offered for a unit that could not install.
func TestSeedOffersNoSecretWhenAManagedCopyAlreadyExists(t *testing.T) {
	offered := false
	prepare := func(paths configpaths.ConfigPaths, _ string) {
		managed := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2")
		require.NoError(t, os.MkdirAll(managed, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(managed, "opencode.jsonc"), []byte("{}"), 0o600))
	}

	_, result, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": envReferenceProvider}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
	}, prepare)

	require.False(t, offered)
	require.ErrorContains(t, err, "already exists")
	require.Empty(t, result.CreatedSecrets)
}

// An invalid secret file refuses the install, so nothing is offered.
func TestSeedOffersNoSecretWhenASecretFileIsInvalid(t *testing.T) {
	offered := false
	prepare := func(paths configpaths.ConfigPaths, _ string) {
		scope := paths.UserSlugConfigDir("widget-abc")
		require.NoError(t, os.MkdirAll(scope, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(scope, "env.secret.yaml"), []byte("OTHER: [unclosed"), 0o600))
	}

	_, _, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": envReferenceProvider}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
	}, prepare)

	require.False(t, offered)
	require.Error(t, err)
}

// Consenting to the secret and then declining the omission leaves the unit
// refused: nothing is created or reported.
func TestSeedCreatesNothingWhenTheOmissionIsDeclinedAfterTheSecretIsAccepted(t *testing.T) {
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://jira.example.com/m",` +
		`"headers":{"Cookie":"session=abc"}}}},"provider":{"p":{"options":{"baseURL":"https://api.example.com/v1",` +
		`"apiKey":"{env:P_API_KEY}"}}}}`

	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns:      omitTestPatterns(t, userAuthorizedMCP),
		CreateSecrets: func(SecretOffer) bool { return true },
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		OmitEntries:   func(OmitOffer) bool { return false },
	})

	require.Error(t, err)
	require.Empty(t, result.CreatedSecrets)
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

// After an omission drops one secret, the residue check still applies to the
// secret that stays.
func TestSeedOffersNoRetainedSecretWhoseValueTheConfigHoldsAfterAnOmissionDropsAnother(t *testing.T) {
	offered := false
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://jira.example.com/m",` +
		`"headers":{"Cookie":"session=abc","X-API-Key":"{env:JIRA_KEY}"}}}},` +
		`"provider":{"p":{"name":"acme-blue","options":{"baseURL":"https://api.example.com/v1",` +
		`"apiKey":"{env:P_API_KEY}"}}}}`

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns:      omitTestPatterns(t, userAuthorizedMCP),
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv: hostEnvironment(map[string]string{
			"JIRA_KEY": hostSecretValue, "P_API_KEY": "acme-blue",
		}),
		OmitEntries: func(OmitOffer) bool { return true },
	})

	require.False(t, offered)
	require.ErrorContains(t, err, "not declared")
}

// Declining the secret does not refuse a file whose only unsatisfied reference
// sits in an omittable entry: the omission offer then leaves that entry out.
func TestSeedLeavesOutTheEntryWhoseOnlySecretOfferWasDeclined(t *testing.T) {
	omitOffered := false
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://jira.example.com/m",` +
		`"headers":{"X-API-Key":"{env:JIRA_KEY}"}}}}}`

	_, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns:      omitTestPatterns(t, userAuthorizedMCP),
		CreateSecrets: func(SecretOffer) bool { return false },
		LookupEnv:     hostEnvironment(map[string]string{"JIRA_KEY": hostSecretValue}),
		OmitEntries:   func(OmitOffer) bool { omitOffered = true; return true },
	})

	require.NoError(t, err)
	require.True(t, omitOffered)
	require.Empty(t, result.CreatedSecrets)
	require.Equal(t, [][]string{{"mcp", "servers", "jira"}}, result.OmittedEntries)
}

// A reopened setup joins the existing agent config files, so a host config that
// overlaps one is refused before any secret is offered; one that does not is
// offered as usual.
func TestSeedOffersNoSecretWhenAReopenedSetupOverlapsAnExistingAgentConfig(t *testing.T) {
	for _, test := range []struct {
		name      string
		file      string
		existing  string
		wantOffer bool
	}{
		{"overlapping top-level key", "opencode2/opencode-extra.jsonc", `{"provider":{}}`, false},
		{"unreadable snippet", "opencode2/opencode-extra.jsonc", `{"provider":`, false},
		{"config directory is a file", "opencode2", "Not a directory\n", false},
		{"independent top-level key", "opencode2/opencode-extra.jsonc", `{"share":"manual"}`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", envReferenceProvider)
			facts, err := BuildFacts("opencode2", "widget-abc", hostHome,
				Gates{Learn: true, StrictTransfer: true}, paths)
			require.NoError(t, err)
			writeHostFile(t, paths.UserConfigDir(), test.file, test.existing)
			facts.ReopenSetup(paths, hostHome, false)
			offered := false

			result, err := SeedFromHost(facts, paths, hostHome, SeedOptions{
				CreateSecrets: func(SecretOffer) bool { offered = true; return true },
				LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
			})

			require.Equal(t, test.wantOffer, offered)
			if test.wantOffer {
				require.NoError(t, err)
				require.Len(t, result.CreatedSecrets, 1)
			} else {
				require.Error(t, err)
				require.Empty(t, result.CreatedSecrets)
			}
		})
	}
}

// A static credential of the config that an existing declaration claims for
// another host refuses the unit, so the other reference's secret is not offered.
func TestSeedOffersNoSecretWhenAStaticCredentialConflictsWithADeclaration(t *testing.T) {
	document := `{"provider":{` +
		`"p":{"options":{"baseURL":"https://a.example.com/v1","apiKey":"` + hostSecretValue + `"}},` +
		`"q":{"options":{"baseURL":"https://b.example.com/v1","apiKey":"{env:Q_API_KEY}"}}}}`
	prepare := func(paths configpaths.ConfigPaths, _ string) {
		require.NoError(t, envsecret.WriteSecretSpec(paths.UserSlugConfigDir("widget-abc"), "P_API_KEY",
			envsecret.SecretSpec{
				Value: "another-host-secret-BBBBBBBB", Hosts: []string{"other.example.com"},
				Placeholder: envsecret.PlaceholderFor("P_API_KEY"),
			}))
	}
	offered := false

	_, _, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		CreateSecrets: func(SecretOffer) bool { offered = true; return true },
		LookupEnv:     hostEnvironment(map[string]string{"Q_API_KEY": hostSecretValue}),
	}, prepare)

	require.False(t, offered)
	require.Error(t, err)
}

// A secret file that turns invalid while the dialog is open refuses the unit
// and creates nothing.
func TestSeedRefusesWhenTheSecretFileTurnsInvalidAfterTheOffer(t *testing.T) {
	var paths configpaths.ConfigPaths
	accept := func(SecretOffer) bool {
		scope := paths.UserSlugConfigDir("widget-abc")
		require.NoError(t, os.MkdirAll(scope, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(scope, "env.secret.yaml"), []byte("OTHER: [unclosed"), 0o600))
		return true
	}

	_, result, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": envReferenceProvider},
		SeedOptions{
			CreateSecrets: accept, LookupEnv: hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		}, func(configured configpaths.ConfigPaths, _ string) { paths = configured })

	require.Error(t, err)
	require.Empty(t, result.CreatedSecrets)
}

// Only a reopened setup joins existing agent config files; a first run offers
// the secret whatever the user scopes hold.
func TestSeedOffersTheSecretOutsideAReopenedSetupDespiteAnExistingAgentConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", envReferenceProvider)
	facts, err := BuildFacts("opencode2", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	writeHostFile(t, paths.UserConfigDir(), "opencode2/opencode-extra.jsonc", `{"provider":{}}`)
	var offers []SecretOffer

	result, err := SeedFromHost(facts, paths, hostHome, SeedOptions{
		CreateSecrets: acceptSecretOffers(&offers),
		LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Len(t, result.CreatedSecrets, 1)
}

// The reviewed GitHub server needs no pattern: its entry is admitted as
// written, the token reference is the only offer, and the config keeps it.
func TestSeedImportsTheReviewedGitHubServerAfterOfferingItsTokenSecret(t *testing.T) {
	const config = `{"mcp":{"servers":{"github":{"type":"remote","url":"https://api.githubcopilot.com/mcp/",` +
		`"oauth":false,"headers":{"Authorization":"Bearer {env:GITHUB_PAT}"}}}}}`
	var offers []SecretOffer

	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": config}, SeedOptions{
		CreateSecrets: acceptSecretOffers(&offers),
		LookupEnv:     hostEnvironment(map[string]string{"GITHUB_PAT": hostSecretValue}),
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Equal(t, "api.githubcopilot.com", offers[0].Secrets[0].Host)
	require.Equal(t, []string{"authorization"}, offers[0].Secrets[0].HeaderFields)
	require.Equal(t, []string{"GITHUB_PAT"}, result.CreatedSecrets)
	managed, found := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, found)
	require.Contains(t, managed, "Bearer {env:GITHUB_PAT}")
	require.NotContains(t, managed, hostSecretValue)
}

// TestSeedLimitsAProviderKeyToAuthenticationHeaders: both an imported literal
// key and a created one are declared with the authentication headers.
func TestSeedLimitsAProviderKeyToAuthenticationHeaders(t *testing.T) {
	var offers []SecretOffer
	for name, document := range map[string]string{
		"X_API_KEY": opencode2ProviderConfig,
		"P_API_KEY": envReferenceProvider,
	} {
		slugDir, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
			CreateSecrets: acceptSecretOffers(&offers),
			LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		})

		require.NoError(t, err)
		specs, err := envsecret.DeclaredSecretSpecs(slugDir, name)
		require.NoError(t, err)
		require.Len(t, specs, 1)
		require.Equal(t, modelsdev.KeyHeaders(), specs[0].HeaderFields, name)
	}
}

// TestSeedOffersTheSecretsOfNativeProviders: the providers.<id> form takes a
// key from settings.apiKey or from its env list, and both are offered.
func TestSeedOffersTheSecretsOfNativeProviders(t *testing.T) {
	for reference, document := range map[string]string{
		"settings.apiKey": `{"providers":{"p":{"settings":{"baseURL":"https://llm.example.com/v1",` +
			`"apiKey":"{env:P_API_KEY}"}}}}`,
		"env": `{"providers":{"p":{"env":["P_API_KEY"],"settings":{"baseURL":"https://llm.example.com/v1"}}}}`,
	} {
		var offers []SecretOffer
		slugDir, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
			CreateSecrets: acceptSecretOffers(&offers),
			LookupEnv:     hostEnvironment(map[string]string{"P_API_KEY": hostSecretValue}),
		})

		require.NoError(t, err, reference)
		require.Len(t, offers, 1, reference)
		specs, err := envsecret.DeclaredSecretSpecs(slugDir, "P_API_KEY")
		require.NoError(t, err, reference)
		require.Len(t, specs, 1, reference)
		require.Equal(t, modelsdev.KeyHeaders(), specs[0].HeaderFields, reference)
		installed, err := os.ReadFile(filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
		require.NoError(t, err, reference)
		require.NotContains(t, string(installed), hostSecretValue, reference)
	}
}

// TestSeedReusesAnUnlimitedDeclarationOfAnImportedKey: a declaration from an
// earlier import without header_fields covers the key and is not rewritten.
func TestSeedReusesAnUnlimitedDeclarationOfAnImportedKey(t *testing.T) {
	earlier := "X_API_KEY:\n  value: sk-x-literal\n  host: api.x.example\n  placeholder: ${X_API_KEY}\n"

	slugDir, _, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": opencode2ProviderConfig},
		SeedOptions{}, func(paths configpaths.ConfigPaths, _ string) {
			dir := paths.UserSlugConfigDir("widget-abc")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "env.secret.yaml"), []byte(earlier), 0o600))
		})

	require.NoError(t, err)
	secrets, readErr := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, readErr)
	require.Equal(t, earlier, string(secrets))
}
