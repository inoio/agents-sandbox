package secretshape

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// wordValues returns each word's value, marking a word that ends a command
// with a trailing "|".
func wordValues(words []shellWord) []string {
	values := make([]string, 0, len(words))
	for _, word := range words {
		if word.endsCommand {
			values = append(values, word.value+"|")
			continue
		}
		values = append(values, word.value)
	}
	return values
}

// wordsOf returns the words splitCommandLine finds in line.
func wordsOf(line string) []shellWord {
	words, _ := splitCommandLine(line)
	return words
}

func TestSplitCommandLineWords(t *testing.T) {
	t.Parallel()
	for line, want := range map[string][]string{
		"curl -u alice:pw x":            {"curl", "-u", "alice:pw", "x"},
		"curl -u 'alice: pw' x":         {"curl", "-u", "alice: pw", "x"},
		`curl "https://x/a;b" -u a:b`:   {"curl", "https://x/a;b", "-u", "a:b"},
		`curl "https://x/a\";b" -u a:b`: {"curl", `https://x/a";b`, "-u", "a:b"},
		"curl '-u' a:b":                 {"curl", "-u", "a:b"},
		`curl -u "alice:"'$pw' x`:       {"curl", "-u", "alice:$pw", "x"},
		`a\ b c`:                        {"a b", "c"},
		`a\`:                            {`a\`},
		`a\x`:                           {"ax"},
		`\x y`:                          {"x", "y"},
		`'a\' b`:                        {`a\`, "b"},
		`"a\b"`:                         {`a\b`},
		"a '' b":                        {"a", "", "b"},
		"cd /tmp;curl x":                {"cd", "/tmp|", "curl", "x"},
		"a && b | c":                    {"a|", "b|", "c"},
		"a&&b":                          {"a|", "b"},
		"curl x # -u a:b":               {"curl", "x"},
		"a#b c":                         {"a#b", "c"},
		"curl x?a=1&b=2 & y":            {"curl", "x?a=1&b=2|", "y"},
		"t=$(curl x) y":                 {"t=$(curl x)", "y"},
		"$(b) c":                        {"$(b)", "c"},
		"a<b >c 2>&1 d":                 {"a", "b", "c", "2", "1", "d"},
		"a<<EOF b":                      {"a", "EOF", "b"},
		"a >|b":                         {"a", "b"},
		`"a>b"`:                         {"a>b"},
		"a) $(b)":                       {"a|", "$(b)"},
		"a\nb":                          {"a|", "b"},
		"# x\ncurl y":                   {"curl", "y"},
		"a $'b' $\"c\"":                 {"a", "b", "c"},
		"a $(b (c) d)e f":               {"a", "$(b (c) d)e", "f"},
		"a $(b c":                       {"a", "$|", "b", "c"},
		"Don't curl x":                  {"Don't", "curl", "x"},
		`say "hi`:                       {"say", `"hi`},
		"say \"a # b\" c":               {"say", "a # b", "c"},
		"curl -u `id`:pw x":             {"curl", "-u", "`id`:pw", "x"},
		"a `b c":                        {"a|", "b", "c"},
		"a `b` c":                       {"a", "`b`", "c"},
		"a `` b":                        {"a", "``", "b"},
		"":                              {},
	} {
		require.Equal(t, want, wordValues(wordsOf(line)), line)
	}
}

// TestSplitBackgroundedCommandLineEndsACommandAtAnInWordAmpersand pins the
// second reading: an unquoted, unescaped '&' ends its command even inside a
// word, while a quoted, escaped, or redirection '&' does not.
func TestSplitBackgroundedCommandLineEndsACommandAtAnInWordAmpersand(t *testing.T) {
	t.Parallel()
	for line, want := range map[string][]string{
		"done&curl x":    {"done|", "curl", "x"},
		"curl x?a=1&b=2": {"curl", "x?a=1|", "b=2"},
		"a 2>&1 b":       {"a", "2", "1", "b"},
		"a &>out b":      {"a", "out", "b"},
		"a <&0 b":        {"a", "0", "b"},
		`a\>&b c`:        {"a>|", "b", "c"},
		`a\&b c`:         {"a&b", "c"},
		"'a&b' c":        {"a&b", "c"},
	} {
		require.Equal(t, want, wordValues(splitBackgroundedCommandLine(line)), line)
	}
}

// dollarsLiteral reports, for each '$' in the word, whether it stays literal.
func dollarsLiteral(word shellWord) []bool {
	var marks []bool
	for index := range len(word.value) {
		if word.value[index] == '$' {
			marks = append(marks, word.literal[index])
		}
	}
	return marks
}

func TestSplitCommandLineMarksWhereADollarStaysLiteral(t *testing.T) {
	t.Parallel()
	for line, want := range map[string][]bool{
		"a$x":      {false},
		"'$y'":     {true},
		`"$z"`:     {false},
		`"\$w"`:    {true},
		`\$v`:      {true},
		"$":        {true},
		"a$ b":     {true},
		`"$"`:      {true},
		`"$ x"`:    {true},
		"$1$?${x}": {false, false, false},
		"$(x)":     {false},
	} {
		require.Equal(t, want, dollarsLiteral(wordsOf(line)[0]), line)
	}
	require.Equal(t, []bool{true}, dollarsLiteral(argumentWord("$p")))
}

func TestSplitCommandLineReturnsTheEmbeddedText(t *testing.T) {
	t.Parallel()
	for line, want := range map[string][]string{
		"a $(b c) d":           {"b c"},
		"# x\n# y":             {" x", " y"},
		"a $(b":                nil,
		"a $(b $(c)) # d e":    {"b $(c)", " d e"},
		"# curl -u a:b":        {" curl -u a:b"},
		"a#b":                  nil,
		`a "$(b)"`:             nil,
		"curl -u $(printf a):": {"printf a"},
		"a $(b # c )\n) d":     {"b # c )\n"},
		"a $(b#c) d":           {"b#c"},
		"a $(b# )\n) d":        {"b# "},
		"a $(b\\|#c) d":        {"b\\|#c"},
		"a $(b\\\\|#c)\n) d":   {"b\\\\|#c)\n"},
		"a `b c`:d e":          {"b c"},
		"a `b\\`c` d":          {"b\\`c"},
		"a $(b '#)' c) d":      {"b '#)' c"},
		"a $(b # c)":           {" c)"},
		"a $(b `c #)` d) e":    {"b `c #)` d"},
	} {
		_, embedded := splitCommandLine(line)
		require.Equal(t, want, embedded, line)
	}
}

func TestIsWholeExpansion(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		"$PASS":                     true,
		"$1":                        true,
		"$?":                        true,
		"${PASS}":                   true,
		"${PASS:-x}":                false,
		"${PASS:-$OTHER}":           true,
		"${PASS-${OTHER}}":          true,
		"${PASS:?unset}":            true,
		"${PASS:+x}":                false,
		"${PASS:-}":                 true,
		"${#PASS}":                  false,
		"${PASS:-$1}":               true,
		"${PASS:-$(pass show api)}": true,
		"${PASS:-\\$FALLBACK}":      false,
		"${PASS:-${A:-x}}":          false,
		"${PASS:?x}y}":              false,
		"${PASS}}":                  false,
		"${PASS:=}":                 true,
		"$(pass show)":              true,
		"$PASS-x":                   false,
		"${PASS}x":                  false,
		"$(pass)x":                  false,
		"`pass show api`":           true,
		"`pass`x":                   false,
		"x`pass`":                   false,
		"`pass":                     false,
		"${PASS":                    false,
		"$(pass":                    false,
		"$":                         false,
		"x$PASS":                    false,
		"":                          false,
	} {
		require.Equal(t, want, isWholeExpansion(wordsOf(`"` + text + `"`)[0]), text)
	}
	require.False(t, isWholeExpansion(wordsOf("'$PASS'")[0]))
	require.False(t, isWholeExpansion(wordsOf(`$KEY\hunter2`)[0]))
	require.False(t, isWholeExpansion(wordsOf(`$KEY'x'`)[0]))
	require.False(t, isWholeExpansion(wordsOf(`$KEY"x"`)[0]))
	require.False(t, isWholeExpansion(wordsOf(`$KEY""x`)[0]))
	require.False(t, isWholeExpansion(wordsOf(`"$KEY"x`)[0]))
	require.True(t, isWholeExpansion(wordsOf(`$KEY""`)[0]))
	require.True(t, isWholeExpansion(wordsOf(`""$KEY`)[0]))
	require.True(t, isWholeExpansion(wordsOf(`"$KEY"`)[0]))
	require.True(t, isWholeExpansion(wordsOf("`pass show api`")[0]))
	require.True(t, isWholeExpansion(wordsOf("$$")[0]))
}

func TestJoinContinuedLines(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"a\\\nb":     "ab",
		"a\\\r\nb":   "ab",
		"a\\\\\nb":   "a\\\\\nb",
		"a\\\\\\\nb": "a\\\\b",
		"a\\b\\\nc":  "a\\bc",
		"a\\":        "a\\",
		"a\\\rb":     "a\\\rb",
		"\\\n\\\nx":  "x",
	} {
		require.Equal(t, want, joinContinuedLines(text), text)
	}
}

func TestShellScannerEnd(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		line  string
		start int
		want  int
	}{
		"single quote":                      {"'a\\'b", 0, 3},
		"unpaired single quote":             {"'ab", 0, -1},
		"double quote":                      {`"a"b`, 0, 2},
		"single quote inside double quotes": {`"a'"b'"`, 0, 3},
		"parenthesis inside double quotes":  {`"a)b"`, 0, 4},
		"escaped double quote":              {`"a\"b"`, 0, 5},
		"substitution inside double quotes": {`"$(printf "a")"x`, 0, 14},
		"unclosed substitution in quotes":   {`"$(a"`, 0, -1},
		"substitution":                      {"$(a)b", 1, 3},
		"nested parentheses":                {"$(a (b) c)d", 1, 9},
		"quoted parenthesis":                {"$(a ')' b)c", 1, 9},
		"double-quoted parenthesis":         {`$(a ")" b)c`, 1, 9},
		"escaped parenthesis":               {`$(a \) b)c`, 1, 8},
		"unpaired quote in a substitution":  {"$(a ' b)c", 1, 7},
		"nested substitution":               {"$(a $(b) c)d", 1, 10},
		"unclosed nested substitution":      {"$(a $(b c)", 1, -1},
		"unclosed substitution":             {"$(a", 1, -1},
		"comment mark in a backtick body":   {"$(a `b #)` c)d", 1, 12},
		"comment mark in a quoted backtick": {"\"`a #`\"", 0, 6},
	} {
		require.Equal(t, test.want, newShellScanner(test.line).end(test.start), name)
	}
}

func TestShellScannerReadsUnclosedOpenersOnce(t *testing.T) {
	t.Parallel()
	line := strings.Repeat("$(", 100000)
	scanner := newShellScanner(line)

	require.Equal(t, -1, scanner.end(1))
	require.Len(t, scanner.ends, len(line)/2)
}
