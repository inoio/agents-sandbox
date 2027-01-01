package readback

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestParsePiConfigValueReadsPisGrammar pins the config-value grammar pi
// 1.12.0's dist/core/resolve-config-value.js spells: a leading "!" runs a shell
// command, "$$" and "$!" escape a literal "$" and "!", and "${NAME}"/"$NAME"
// interpolate the named variable while every other dollar spelling stays
// literal. Escapes stay in the literals until PiUnescape resolves them.
func TestParsePiConfigValueReadsPisGrammar(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		value       string
		command     bool
		refs        []string
		literals    []string
		unescaped   []string
		isReference bool
	}{
		"a plain literal": {
			value: "acme-chat-8b", literals: []string{"acme-chat-8b"}, unescaped: []string{"acme-chat-8b"},
		},
		"a braced reference": {value: "${ACME_KEY}", refs: []string{"ACME_KEY"}, isReference: true},
		"a bare reference":   {value: "$ACME_KEY", refs: []string{"ACME_KEY"}, isReference: true},
		"a reference and a literal beside it": {
			value: "Bearer ${ACME_KEY}", refs: []string{"ACME_KEY"}, literals: []string{"Bearer "},
			unescaped: []string{"Bearer "},
		},
		"a literal before a bare reference": {
			value: "sk-mock $TOKEN", refs: []string{"TOKEN"}, literals: []string{"sk-mock "},
			unescaped: []string{"sk-mock "},
		},
		"two references": {value: "${A}$b", refs: []string{"A", "b"}, isReference: true},
		"an escaped dollar": {
			value: "$$top", literals: []string{"$$", "top"}, unescaped: []string{"$", "top"},
		},
		"an escaped bang": {
			value: "$!next", literals: []string{"$!", "next"}, unescaped: []string{"!", "next"},
		},
		"an escape before a bare reference": {
			value: "$$${ACME_KEY}", refs: []string{"ACME_KEY"}, literals: []string{"$$"},
			unescaped: []string{"$"},
		},
		"a braced name pi does not interpolate stays literal": {
			value: `${not-env}`, literals: []string{`${not-env}`}, unescaped: []string{`${not-env}`},
		},
		"a dollar without a variable name stays literal": {
			value: "$1abc", literals: []string{"$1abc"}, unescaped: []string{"$1abc"},
		},
		"an unterminated opening stays literal": {
			value: "abc ${ACME", literals: []string{"abc ${ACME"}, unescaped: []string{"abc ${ACME"},
		},
		"a command": {value: "!pass show pi", command: true, isReference: true},
		"a command with references spells no reference": {
			value: "!pass show $NAME", command: true, isReference: true,
		},
		"the file holds only escapes": {
			value: "$$$$$$$$", literals: []string{"$$", "$$", "$$", "$$"},
			unescaped: []string{"$", "$", "$", "$"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parsed := ParsePiConfigValue(test.value)
			require.Equal(t, test.command, parsed.Command)
			require.Equal(t, test.refs, parsed.Refs)
			require.Equal(t, test.literals, parsed.Literals)
			require.Equal(t, test.isReference, piIsReference(test.value))
			var unescaped []string
			for _, literal := range parsed.Literals {
				unescaped = append(unescaped, PiUnescape(literal))
			}
			require.Equal(t, test.unescaped, unescaped)
		})
	}
}

// TestPiUnescapeResolvesTheEscapes pins the unescape pi applies when it
// composes a literal: $$ to a dollar, $! to a bang, every other dollar alone.
func TestPiUnescapeResolvesTheEscapes(t *testing.T) {
	t.Parallel()
	for name, test := range map[string][2]string{
		"escaped dollar": {"$$top", "$top"},
		"escaped bang":   {"a$!b", "a!b"},
		"plain dollar":   {"$env", "$env"},
		"without either": {"plain text", "plain text"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test[1], PiUnescape(test[0]))
		})
	}
}
