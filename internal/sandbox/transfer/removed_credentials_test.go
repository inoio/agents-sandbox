package transfer

import (
	"testing"

	"github.com/stretchr/testify/require"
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
