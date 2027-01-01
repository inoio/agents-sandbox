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

// TestParsePiTemplateTextKeepsABangLiteral pins the lexing that skips the
// command branch: pi runs a command from the first character of a whole value
// only, so text that follows a prefix the import keeps has no command to name
// and its leading "!" stays template text, while escapes and interpolations
// read as ParsePiConfigValue's literals do.
func TestParsePiTemplateTextKeepsABangLiteral(t *testing.T) {
	t.Parallel()
	behind := ParsePiTemplateText("Bearer !abc123")
	require.Equal(t, []string{"Bearer !abc123"}, behind.Literals)
	require.Empty(t, behind.Refs)
	require.False(t, behind.Command)

	head := ParsePiTemplateText("!abc123")
	require.Equal(t, []string{"!abc123"}, head.Literals)

	parsed := ParsePiTemplateText("Bearer $$x${OTHER}")
	require.Equal(t, []string{"Bearer ", "$$", "x"}, parsed.Literals)
	require.Equal(t, []string{"OTHER"}, parsed.Refs)
}

// TestPiConfigRefsNamesPisInterpolation pins the names of the tokens pi's own
// resolver interpolates out of any text, what a file whose references the
// reference screen cannot decode needs: bare and braced spellings keep names,
// the $$ and $! escapes stay out of it.
func TestPiConfigRefsNamesPisInterpolation(t *testing.T) {
	t.Parallel()
	for name, want := range map[string][]string{
		"a plain literal":           nil,
		"only escapes":              nil,
		"a bare reference":          {"ACME_KEY"},
		"a braced reference":        {"ACME_KEY"},
		"a bare and a braced name":  {"A", "B_GOAL"},
		"a braced name pi skips":    nil,
		"names of every spelling":   {"a", "B", "Numbers"},
		"two spellings of one name": {"ACME_KEY", "ACME_KEY"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, want, PiConfigRefs(piRefsTextFor(name)))
		})
	}
}

// piRefsTextFor pairs each PiConfigRefs case with its text, so the table keys
// name what the token pass reads instead of the refs it returns.
func piRefsTextFor(name string) string {
	switch name {
	case "a plain literal":
		return "plain text beside it"
	case "only escapes":
		return "$$top $!next"
	case "a bare reference":
		return "Bearer $ACME_KEY"
	case "a braced reference":
		return "Bearer ${ACME_KEY}"
	case "a bare and a braced name":
		return "$A and ${B_GOAL}"
	case "a braced name pi skips":
		return `${not-env}`
	case "names of every spelling":
		return "$a ${B} ${not-env} $1x tokencount $Numbers"
	case "two spellings of one name":
		return "$ACME_KEY and ${ACME_KEY} interpolated"
	}
	return name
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
