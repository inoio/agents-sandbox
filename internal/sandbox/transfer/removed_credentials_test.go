package transfer

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// A reference in a secret-named record names a variable and holds no secret, so
// another setting may use it.
func TestAReferenceInASecretNamedListIsNoCredential(t *testing.T) {
	t.Parallel()
	document, refusal := parseUnitDocument(UnitFile{Path: unitJSON, Content: []byte(
		`{"records":[{"name":"API_KEY","value":["literal-value","{env:ACME_KEY}","${OTHER_KEY}",` +
			`"${FALLBACK_KEY:-fallback-value}","{env:ACME_KEY} literal-tail","{file:~/.keys/acme}","{file:acmekey}"]}]}`)})
	require.Nil(t, refusal)

	found := credentialsAt(document, [][]string{{"records"}})

	require.Subset(t, found, []string{
		"literal-value", "${FALLBACK_KEY:-fallback-value}", "{env:ACME_KEY} literal-tail", "{file:~/.keys/acme}",
		"{file:acmekey}",
	})
	require.NotContains(t, found, "{env:ACME_KEY}")
	require.NotContains(t, found, "${OTHER_KEY}")
}

// A reference a removed entry's reading extracts for its scheme word, or a pair,
// names a variable and holds no secret; text beside it may hold one, so it counts.
func TestABareReferenceInARemovedEntryIsNoCredential(t *testing.T) {
	t.Parallel()
	document, refusal := parseUnitDocument(UnitFile{Path: unitJSON, Content: []byte(
		`{"env":{"JIRA_TOKEN":"Bearer ${ACME_KEY}"},"headers":{"Cookie":"session=${ACME_KEY}"}}`)})
	require.Nil(t, refusal)

	found := credentialsAt(document, [][]string{{"env", "JIRA_TOKEN"}, {"headers", "Cookie"}})

	require.Subset(t, found, []string{"Bearer ${ACME_KEY}", "session=${ACME_KEY}"})
	require.NotContains(t, found, "${ACME_KEY}")
}

func TestASecretNamedListReadsNestedValuesOfEveryElement(t *testing.T) {
	t.Parallel()
	document, refusal := parseUnitDocument(UnitFile{Path: unitJSON, Content: []byte(
		`{"apiKeys":[{"note":"plainvaluefirst"},{"note":"plainvaluesecond"}]}`)})
	require.Nil(t, refusal)

	found := credentialsAt(document, [][]string{{"apiKeys"}})

	require.Subset(t, found, []string{"plainvaluefirst", "plainvaluesecond"})
}

func TestABareEnvReferenceUnderASecretKeyIsNoCredential(t *testing.T) {
	t.Parallel()
	for _, reference := range []string{"PLAINENVVALUE", "{file:/run/acme}", "!op read acme"} {
		document, refusal := parseUnitDocument(UnitFile{Path: unitJSON, Content: []byte(
			`{"apiKey":"` + reference + `"}`)})
		require.Nil(t, refusal)

		found := credentialsAt(document, [][]string{{"apiKey"}})

		require.Empty(t, found, reference)
	}
}

// A reference inside a subtree a secret-named key holds, beside a literal that
// gives the key's table away, names a variable like the whole value does, so it
// stays out of the removed settings' credentials.
func TestAReferenceInsideALeakingSecretSubtreeIsNoCredential(t *testing.T) {
	t.Parallel()
	document, refusal := parseUnitDocument(UnitFile{Path: unitJSON, Content: []byte(
		`{"apiKey":{"note":"literal-under-secret-key","fileRef":"{file:/run/secrets/acme}","bare":"BARE_SECRET_WORD"}}`,
	)})
	require.Nil(t, refusal)

	found := credentialsAt(document, [][]string{{"apiKey"}})

	require.Subset(t, found, []string{"literal-under-secret-key"})
	require.NotContains(t, found, "{file:/run/secrets/acme}")
	require.NotContains(t, found, "BARE_SECRET_WORD")
}

func TestACredentialStoreSelectorIsNoRemovedCredential(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"cli_auth_credentials_store", "mcp_oauth_credentials_store"} {
		for _, store := range secretshape.CredentialStores(key) {
			document, refusal := parseUnitDocument(UnitFile{
				Path:    "config.toml",
				Content: []byte(key + ` = "` + store + `"` + "\n"),
			})
			require.Nil(t, refusal)
			found := credentialsAt(document, [][]string{{key}})
			if diff := cmp.Diff([]string(nil), found); diff != "" {
				t.Errorf("%s = %q: %s", key, store, diff)
			}
		}
	}

	document, refusal := parseUnitDocument(UnitFile{
		Path:    "config.toml",
		Content: []byte(`cli_auth_credentials_store = "hunter2hunter2"` + "\n"),
	})
	require.Nil(t, refusal)
	found := credentialsAt(document, [][]string{{"cli_auth_credentials_store"}})
	if diff := cmp.Diff([]string{"hunter2hunter2"}, found); diff != "" {
		t.Errorf("secret literal: %s", diff)
	}
}

func TestNamedCredentialsAreThoseANameAFlagOrAShapeGivesAway(t *testing.T) {
	t.Parallel()

	found := NamedCredentials(unitJSON, []byte(`{
  "apiKey": "value-of-a-key",
  "server": {"args": ["--api-key", "value-of-a-flag", "--password", "/etc/keys/password"]},
  "inputs": [{"name": "API_KEY", "value": "value-of-a-record"}, {"name": "project", "value": "value-of-a-name"}],
  "env": {"APP_ENV": "value-of-a-word", "API_KEY_FILE": "~/.ssh/id_ed25519"},
  "note": "ghp_0123456789abcdefghijklmnopqrstuvwxyz"
}`))

	require.Subset(t, found, []string{
		"value-of-a-key", "value-of-a-flag", "value-of-a-record", "ghp_0123456789abcdefghijklmnopqrstuvwxyz",
	})
	for _, plain := range []string{
		"value-of-a-name", "value-of-a-word", "/etc/keys/password", "~/.ssh/id_ed25519",
	} {
		require.NotContains(t, found, plain)
	}
	require.Empty(t, NamedCredentials(unitJSON, []byte(`{`)))
}

func TestNamedCredentialsIncludeTheFlagValuesInsideACommandString(t *testing.T) {
	t.Parallel()

	found := NamedCredentials(unitJSON, []byte(`{
  "command": "tool --api-key value-of-a-flag --verbose",
  "args": ["-c", "sh -c 'tool --token \"value-of-a-quoted-flag\" --quiet'"],
  "helper": "tool --password --non-interactive --secret $FROM_ENVIRONMENT --password-stdin plain-word-after end"
}`))

	require.Subset(t, found, []string{"value-of-a-flag", "value-of-a-quoted-flag"})
	for _, plain := range []string{"--non-interactive", "$FROM_ENVIRONMENT", "plain-word-after"} {
		require.NotContains(t, found, plain)
	}
}

func TestNamedCredentialsIncludeTheValuesNestedUnderASecretName(t *testing.T) {
	t.Parallel()

	found := NamedCredentials(unitJSON, []byte(`{
  "apiKey": {"primary": "value-of-a-primary", "more": [{"backup": "value-of-a-backup"}]},
  "credentials": {"type": "service_account", "url": "https://example.com/token", "env": "ACME_API_KEY",
    "file": "keys/acme.json", "provider": "acme-provider", "source": "environment", "name": "acme-account"},
  "maxTokens": {"default": "value-of-a-count"},
  "source": {"clientSecret": {"type": "service_account", "value": "value-after-a-type"}},
  "token": {"primary": "${ACME_NESTED_TOKEN}"},
  "keybinds": {"submit": "shift+enter"}
}`))

	require.Subset(t, found, []string{"value-of-a-primary", "value-of-a-backup", "value-after-a-type"})
	for _, plain := range []string{
		"service_account", "https://example.com/token", "ACME_API_KEY", "keys/acme.json", "acme-provider",
		"environment", "acme-account", "value-of-a-count", "shift+enter", "${ACME_NESTED_TOKEN}",
	} {
		require.NotContains(t, found, plain)
	}
}

func TestProviderOfPathReturnsTheLastSegmentOfAOneSegmentProviderEntry(t *testing.T) {
	t.Parallel()
	policy := singleSegmentProviderPolicy{}

	if diff := cmp.Diff("provider", providerOfPath(policy, []string{"provider", "x"})); diff != "" {
		t.Errorf("provider (-want +got):\n%s", diff)
	}
}

type singleSegmentProviderPolicy struct{ TransferPolicy }

func (singleSegmentProviderPolicy) ProviderEntry(string) []string { return []string{"provider"} }

func TestLocatedCredentialsDropAProgramPathHelper(t *testing.T) {
	t.Parallel()
	document, refusal := parseUnitDocument(UnitFile{
		Path: unitJSON, Content: []byte(`{"apiKeyHelper":"/opt/tools/print-key"}`),
	})
	require.Nil(t, refusal)

	found := credentialsAt(document, [][]string{{"apiKeyHelper"}})

	if diff := cmp.Diff([]string(nil), found); diff != "" {
		t.Errorf("credentials (-want +got):\n%s", diff)
	}
}

func TestRemovedValuesIgnoreAnEmptyValue(t *testing.T) {
	t.Parallel()
	var found removedValues

	found.add("", []string{"env", "ANTHROPIC_API_KEY"})

	if diff := cmp.Diff([]string{}, collisionValues(found)); diff != "" {
		t.Errorf("credential values (-want +got):\n%s", diff)
	}
}

func credentialsAt(document *configdecode.TransferDocument, paths [][]string) []string {
	return credentialValues(locatedCredentialsAt(document, paths))
}

// A boolean is no credential, whatever its key names: collected, it would hide
// every other `true` or `false` in the unit.
func TestABooleanUnderASecretKeyIsNoCredential(t *testing.T) {
	require.Empty(t, NamedCredentials(".pi/agent/models.json",
		[]byte(`{"authHeader":true,"apiKeys":{"token":false},"secrets":["true","false"]}`)))
	document, refusal := parseUnitDocument(UnitFile{Path: unitJSON, Content: []byte(
		`{"authHeader":true,"apiKeys":{"token":false}}`)})
	require.Nil(t, refusal)
	require.Empty(t, locatedDocumentCredentials("", document))
}

func TestNeitherBooleanWordIsAPossibleCredential(t *testing.T) {
	t.Parallel()
	var values removedValues

	values.add("true", []string{"token"})
	values.add("false", []string{"token"})

	require.Empty(t, values)
}
