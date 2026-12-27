package keypattern

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func mustCompile(t *testing.T, raw string) Pattern {
	t.Helper()
	pattern, err := Compile(raw)
	require.NoError(t, err, raw)
	return pattern
}

func TestCompileRejectsAPatternWithoutAKey(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "**", ".**", "*"} {
		_, err := Compile(raw)
		require.Error(t, err, raw)
	}
}

func TestCompileRejectsMalformedPattern(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"a..b", "a.***", "**a", "a/", "a*", ".a", "a.", "a b", "mcp.*.command", "a.**.b", "**.a", "a.**.**",
	} {
		_, err := Compile(raw)
		require.Error(t, err, raw)
	}
}

func TestCompileErrorOmitsThePattern(t *testing.T) {
	t.Parallel()

	_, err := Compile("secret-looking.***")

	require.Error(t, err)
	require.NotContains(t, err.Error(), "secret-looking")
}

func TestMatchIsTheExactDecodedPath(t *testing.T) {
	t.Parallel()
	pattern := "mcp.srv.command"

	require.True(t, matches(t, pattern, []string{"mcp", "srv", "command"}, false))
	require.False(t, matches(t, pattern, []string{"mcp", "srv"}, false))
	require.False(t, matches(t, pattern, []string{"mcp", "srv", "command", "0"}, false))
	require.False(t, matches(t, pattern, []string{"mcp", "srv-other", "command"}, false))
	require.False(t, matches(t, pattern, []string{"mcp", "Srv", "command"}, false), "keys compare case-sensitively")
	require.False(t, matches(t, pattern, []string{"mcp", "srv", "command"}, true),
		"an exact pattern covers a scalar only, never a value that became an object or a list")
}

func TestMatchSubtreeCoversThePathAndEverythingBelow(t *testing.T) {
	t.Parallel()
	pattern := "mcp.srv.**"

	require.True(t, matches(t, pattern, []string{"mcp", "srv"}, true))
	require.True(t, matches(t, pattern, []string{"mcp", "srv", "command", "0"}, false))
	require.False(t, matches(t, pattern, []string{"mcp"}, true))
	require.False(t, matches(t, pattern, []string{"mcp", "srv-other"}, true), "a sibling sharing a prefix is not below")
	require.False(t, matches(t, pattern, []string{"mcp", "srv_other", "type"}, false))
}

func TestCompileAcceptsDigitsUnderscoresAndHyphensInAKey(t *testing.T) {
	t.Parallel()

	require.True(t, matches(t, "v2", []string{"v2"}, false))
	require.True(t, matches(t, "srv_name", []string{"srv_name"}, false))
	require.True(t, matches(t, "srv-name", []string{"srv-name"}, false))
	require.False(t, matches(t, "srv-name", []string{"srv", "name"}, false))
}

func TestNameableKeys(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"a", "mcpServers", "v2", "_", "-", "srv-name"} {
		require.True(t, Nameable(key), key)
	}
	for _, key := range []string{"", "*", "**", "a.b", "a/b", "a b"} {
		require.False(t, Nameable(key), key)
	}
}

func TestStringRendersTheWrittenPattern(t *testing.T) {
	t.Parallel()

	require.Equal(t, "mcp.srv.**", mustCompile(t, "mcp.srv.**").String())
	require.Equal(t, "theme", mustCompile(t, "theme").String())
}

func TestSetMatchesAnyOfItsPatterns(t *testing.T) {
	t.Parallel()
	set := NewSet([]Pattern{mustCompile(t, "theme"), mustCompile(t, "mcp.srv.**"), mustCompile(t, "a.b")})

	require.True(t, set.Match([]string{"theme"}, false))
	require.True(t, set.Match([]string{"mcp", "srv", "type"}, false))
	require.True(t, set.Match([]string{"a", "b"}, false))
	require.False(t, set.Match([]string{"a"}, true))
	require.False(t, set.Match([]string{"a", "b", "c"}, false))
	require.False(t, NewSet(nil).Match([]string{"theme"}, false))
	require.False(t, set.Match([]string{"a\x00b"}, false), "one key holding a NUL is not the path a.b")
	require.True(t, NewSet([]Pattern{mustCompile(t, "mcp.**")}).Match([]string{"mcp", "srv"}, true),
		"a subtree pattern of one key covers everything below that key")
	require.False(t, set.Match([]string{"mcp\x00srv", "type"}, false))
}

// matches reports whether the single pattern raw authorizes the node at path.
func matches(t *testing.T, raw string, path []string, container bool) bool {
	t.Helper()
	return NewSet([]Pattern{mustCompile(t, raw)}).Match(path, container)
}

func TestPatternPathNamesTheKeysWithoutTheSubtreeSegment(t *testing.T) {
	for raw, want := range map[string][]string{"theme": {"theme"}, "tui.**": {"tui"}, "a.b.c": {"a", "b", "c"}} {
		pattern, err := Compile(raw)
		if err != nil {
			t.Fatalf("Compile(%q): %v", raw, err)
		}
		if got := pattern.Path(); !slices.Equal(got, want) {
			t.Errorf("Compile(%q).Path() = %v, want %v", raw, got, want)
		}
	}
}

func TestSetKnowsWhatPatternsLieBelowAPath(t *testing.T) {
	t.Parallel()
	set := NewSet([]Pattern{mustCompile(t, "mcp.srv.**"), mustCompile(t, "theme")})

	require.True(t, set.Below([]string{"mcp"}))
	require.False(t, set.Below([]string{"mcp", "srv"}))
	require.False(t, set.Below([]string{"theme"}))
	require.False(t, set.Below([]string{"other"}))
	require.False(t, set.Below(nil), "consent for a member never names the document itself")
}
