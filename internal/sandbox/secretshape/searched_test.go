package secretshape

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSearchedValuesReturnsEachLiteralSecretOfADocument(t *testing.T) {
	for name, test := range map[string]struct {
		document any
		want     []string
	}{
		"secret-named key": {map[string]any{"api_key": "literal-key"}, []string{"literal-key"}},
		"list under one":   {map[string]any{"api_keys": []any{"first-key", "second-key", 1}}, []string{"first-key", "second-key"}},
		"env table": {
			map[string]any{"env": map[string]any{"CORP": "literal-env", "LOG_LEVEL": "debug", "REF": "${CORP}"}},
			[]string{"literal-env"},
		},
		"nested in a table": {
			map[string]any{"env": map[string]any{"CORP": []any{"listed", "${REF}", map[string]any{"a": "nested"}}}},
			[]string{"listed", "nested"},
		},
		"headers": {
			map[string]any{"http_headers": map[string]any{
				"Accept": "application/json", "Authorization": "Key header-token",
				"X-Title": "My Great Application", "Cookie": "${SESSION}",
			}},
			[]string{"Key header-token", "header-token", "My Great Application"},
		},
		"flags": {
			map[string]any{"args": []any{
				"--api-key", "spaced-value", "--token=joined-value", "--key-file", "/etc/corp/key.pem",
				"--max-tokens", "4096", "--token-env", "CORP_TOKEN", "--model", "gpt-5", "--verbose",
			}},
			[]string{
				"spaced-value", "joined-value",
				// It also looks like a secret as a whole.
				"--token=joined-value",
			},
		},
		"header flags": {
			map[string]any{"args": []any{
				"-H", "X-Corp: flag-header", "--header=Authorization: Bearer joined-header",
				"--header", "Accept: application/json", "Authorization: Token bare-header", "Note: ordinary words",
			}},
			[]string{
				"flag-header", "joined-header", "bare-header",
				// These also look like a secret as a whole.
				"--header=Authorization: Bearer joined-header", "Authorization: Token bare-header",
			},
		},
		"assignments": {
			map[string]any{"args": []any{"-e", "CORP=assigned-value", "--env=CORP=env-value", "LOG_LEVEL=debug"}},
			[]string{"assigned-value", "env-value", "--env=CORP=env-value"},
		},
		"urls": {
			map[string]any{
				"url": "https://bob:url-password@host.example/mcp?api_key=query-value&sig=azure-sig&page=ordinary",
				"args": []any{
					"--endpoint=https://host.example/?token=flag-query", "https://host.example/?auth=bare-query",
				},
				"plain": "https://host.example/mcp",
			},
			[]string{
				"url-password", "query-value", "azure-sig", "flag-query", "bare-query",
				// These also look like a secret as a whole.
				"https://bob:url-password@host.example/mcp?api_key=query-value&sig=azure-sig&page=ordinary",
				"--endpoint=https://host.example/?token=flag-query", "https://host.example/?auth=bare-query",
			},
		},
		"no value to search for": {
			map[string]any{
				"args": []any{
					"Authorization: ", "--token=", "CERT_FILE=/etc/corp/client.pem",
				},
				"url": "https://host.example/?token=",
				// A relative path is no URL to take apart.
				"nested": []any{[]any{"/relative?token=not-a-url"}},
			},
			nil,
		},
		"a value given with its flag takes no other": {
			map[string]any{"args": []any{"--token=${CORP}", "serve-command"}}, nil,
		},
		"assignment after a flag": {
			map[string]any{"args": []any{"--verbose", "API_KEY=1234"}}, []string{"1234"},
		},
		"words of an env value": {
			map[string]any{"env": map[string]any{"API_KEY": "correct horse battery"}},
			[]string{"correct horse battery"},
		},
		"bare upper-case values that name no variable": {
			map[string]any{
				"env":  map[string]any{"CORP": []any{"NESTEDWORD"}},
				"args": []any{"--header", "Authorization: Bearer HEADERWORD"},
				"url":  "https://bob:PASSWORDWORD@host.example/mcp?api_key=QUERYWORD",
			},
			[]string{
				"NESTEDWORD", "HEADERWORD", "PASSWORDWORD", "QUERYWORD",
				// These also look like a secret as a whole.
				"Authorization: Bearer HEADERWORD", "https://bob:PASSWORDWORD@host.example/mcp?api_key=QUERYWORD",
			},
		},
		"a user name that is the token": {
			map[string]any{"args": []any{[]any{
				"https://opaque-user-token@host.example/mcp", "http://plain-user-token@host.example/mcp",
				"ssh://deploy-user@host.example/repo",
			}}},
			[]string{"opaque-user-token", "plain-user-token"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.ElementsMatch(t, test.want, SearchedValues(test.document))
		})
	}
}

func TestSearchedValuesAreSortedAndNamedOnce(t *testing.T) {
	document := []any{
		map[string]any{"api_key": "second-key"},
		map[string]any{"api_key": "first-key"},
		map[string]any{"api_key": "second-key"},
	}

	require.Equal(t, []string{"first-key", "second-key"}, SearchedValues(document))
}
