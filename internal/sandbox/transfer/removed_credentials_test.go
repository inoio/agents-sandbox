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
