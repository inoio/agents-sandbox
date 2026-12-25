package firstrun

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestWithCreatedSecretsScopesEachSecretAsOfferedAndLeavesTheInputUntouched(t *testing.T) {
	declared := envsecret.TransferDeclarations{
		Hosts:               map[string][]string{"OLD": {"old.example.com"}},
		HeaderBound:         map[string]envsecret.HeaderScope{},
		LiteralPlaceholders: nil, ProjectOwned: nil, AnyHost: nil,
	}

	result := withCreatedSecrets(declared, []transfer.MissingSecret{
		{EnvVar: "TOKEN", Host: "b.example.com", HeaderFields: []string{"authorization"}, Path: nil},
		{EnvVar: "KEY", Host: "a.example.com", HeaderFields: nil, Path: nil},
	})

	require.Equal(t, map[string][]string{"OLD": {"old.example.com"}, "KEY": {"a.example.com"}}, result.Hosts)
	require.Equal(t, map[string]envsecret.HeaderScope{
		"TOKEN": {Hosts: []string{"b.example.com"}, Fields: []string{"authorization"}},
	}, result.HeaderBound)
	require.Equal(t, map[string][]string{"OLD": {"old.example.com"}}, declared.Hosts, "the input is not changed")
	require.Empty(t, declared.HeaderBound, "the input is not changed")
}

func TestUsableSecretValue(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		value  string
		usable bool
	}{
		"token":               {"sk-abcdef123456", true},
		"exactly eight":       {"abcdefgh", true},
		"seven bytes":         {"abcdefg", false},
		"empty":               {"", false},
		"one digit":           {"1", false},
		"padded":              {" abcdefghij", false},
		"trailing newline":    {"abcdefghij\n", false},
		"inner newline":       {"abcdef\nghij", false},
		"invalid utf-8":       {"abcdef\xffghij", false},
		"zero width space":    {"abcdef\u200bghij", false},
		"soft hyphen":         {"abcdef\u00adghij", false},
		"line separator":      {"abcdef\u2028ghij", false},
		"paragraph separator": {"abcdef\u2029ghij", false},
		"byte order mark":     {"abcdef\ufeffghij", false},
		"non-ascii letters":   {"schlüssel-äöü-123", true},
		"too long":            {strings.Repeat("a", 8193), false},
		"longest allowed":     {strings.Repeat("a", 8192), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.usable, usableSecretValue(tc.value))
		})
	}
}
