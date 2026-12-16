package keypattern

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func mustCompile(t *testing.T, raw string) Pattern {
	t.Helper()
	pattern, err := Compile(raw)
	require.NoError(t, err, raw)
	return pattern
}

func TestCompileRejectsAPatternWithNoLiteralSegment(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "**", "*", "*.**"} {
		_, err := Compile(raw)
		require.Error(t, err, raw)
	}
	mustCompile(t, "mcp.*.command")
}

func TestCompileRejectsMalformedPattern(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"a..b", "a.***.b", "**a", "a/", "a*", ".a", "a.", "a b"} {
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

func TestMatchLiteralAndOneSegmentWildcard(t *testing.T) {
	t.Parallel()
	pattern := mustCompile(t, "mcp.*.command")

	require.True(t, pattern.Match([]string{"mcp", "srv", "command"}))
	require.False(t, pattern.Match([]string{"mcp", "srv", "x", "command"}))
	require.False(t, pattern.Match([]string{"mcp", "command"}))
}

func TestMatchDoubleStarAnyDepth(t *testing.T) {
	t.Parallel()
	pattern := mustCompile(t, "agent.**.permission")

	require.True(t, pattern.Match([]string{"agent", "build", "permission"}))
	require.True(t, pattern.Match([]string{"agent", "a", "b", "permission"}))
	require.True(t, pattern.Match([]string{"agent", "permission"}), "** consumes zero segments")
	require.False(t, pattern.Match([]string{"build", "permission"}))
	require.True(t, mustCompile(t, "a.**").Match([]string{"a", "b", "c"}))
	require.True(t, mustCompile(t, "**.b.**.c").Match([]string{"x", "b", "y", "z", "c"}))
	require.False(t, mustCompile(t, "**.b.**.c").Match([]string{"x", "b", "y", "z"}))
}

func TestMatchIsWholePath(t *testing.T) {
	t.Parallel()

	require.False(t, mustCompile(t, "mcp.*").Match([]string{"mcp", "srv", "command"}))
	require.False(t, mustCompile(t, "srv.command").Match([]string{"mcp", "srv", "command"}))
}

// A pattern's literal segments are normalized like the paths it matches, so a
// pattern spelled as the harness spells a key matches its normalized path.
func TestCompileNormalizesLiteralSegments(t *testing.T) {
	t.Parallel()
	pattern := mustCompile(t, "mcpServers.*.command")

	require.True(t, pattern.Match([]string{"mcp", "servers", "srv", "command"}))
	require.Equal(t, "mcp.servers.*.command", pattern.String())
}

func TestNormalizeKeyPathSplitsCaseAndSeparators(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"mcpServers", "mcp_servers", "mcp-servers", "mcp.servers"} {
		require.Equal(t, []string{"mcp", "servers"}, NormalizeKeyPath(key), key)
	}
	require.Equal(t, []string{"apikey"}, NormalizeKeyPath("APIKey"))
	require.Equal(t, []string{"v2config"}, NormalizeKeyPath("v2Config"), "a digit run is never split off")
	require.Equal(t, []string{"gpt4o", "mini"}, NormalizeKeyPath("gpt4o-mini"))
	require.Empty(t, NormalizeKeyPath(""))
}

func TestCompileRejectsALiteralThatNormalizesToNothing(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{"_.**", "**.-", "_", "-.*"} {
		_, err := Compile(raw)
		require.Error(t, err, raw)
	}
}

func TestCompileAcceptsDigitsUnderscoresAndHyphensInALiteral(t *testing.T) {
	t.Parallel()

	require.True(t, mustCompile(t, "v2").Match([]string{"v2"}))
	require.True(t, mustCompile(t, "srv_name").Match([]string{"srv", "name"}))
	require.True(t, mustCompile(t, "srv-name").Match([]string{"srv", "name"}))
}

func TestMatchALeadingOneSegmentWildcard(t *testing.T) {
	t.Parallel()
	pattern := mustCompile(t, "*.y")

	require.True(t, pattern.Match([]string{"x", "y"}))
	require.False(t, pattern.Match([]string{"y"}))
}
