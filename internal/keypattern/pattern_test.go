package keypattern_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/keypattern"
)

// TestCompileRejectsAPatternWithNoLiteralSegment pins that a pattern must name
// at least one concrete segment: wildcards alone authorize nothing.
func TestCompileRejectsAPatternWithNoLiteralSegment(t *testing.T) {
	for _, raw := range []string{"", "**", "*", "*.**"} {
		_, err := keypattern.Compile(raw)
		require.Errorf(t, err, "Compile(%q)", raw)
	}
	_, err := keypattern.Compile("mcp.*.command")
	require.NoError(t, err)
}

// TestCompileRejectsMalformedPattern pins the rejected grammar: an empty
// segment, a partly wildcard segment, an embedded `**`, and an adjacent `**`.
func TestCompileRejectsMalformedPattern(t *testing.T) {
	for _, raw := range []string{"a..b", "a.***.b", "**a", "a/"} {
		_, err := keypattern.Compile(raw)
		require.Errorf(t, err, "Compile(%q)", raw)
	}
}

// TestMatchLiteralAndOneSegmentWildcard pins that `*` consumes exactly one
// normalized path segment.
func TestMatchLiteralAndOneSegmentWildcard(t *testing.T) {
	mcpCommand, err := keypattern.Compile("mcp.*.command")
	require.NoError(t, err)

	require.True(t, mcpCommand.Match([]string{"mcp", "srv", "command"}))
	require.False(t, mcpCommand.Match([]string{"mcp", "srv", "x", "command"}))
}

// TestMatchDoubleStarAnyDepth pins that `**` consumes zero or more segments
// but never the leading literal segments that must precede it.
func TestMatchDoubleStarAnyDepth(t *testing.T) {
	permission, err := keypattern.Compile("agent.**.permission")
	require.NoError(t, err)

	require.True(t, permission.Match([]string{"agent", "build", "permission"}))
	require.True(t, permission.Match([]string{"agent", "a", "b", "permission"}))
	require.False(t, permission.Match([]string{"build", "permission"}))
}

// TestMatchIsWholePath pins that the whole decoded path must match: a pattern
// matching a prefix does not authorize a deeper path.
func TestMatchIsWholePath(t *testing.T) {
	mcpAny, err := keypattern.Compile("mcp.*")
	require.NoError(t, err)

	require.False(t, mcpAny.Match([]string{"mcp", "srv", "command"}))
}

// TestMatchNormalizesTheDecodedPath pins that the decoded path is normalized
// before matching, so every raw spelling of one normalized segment matches the
// same pattern.
func TestMatchNormalizesTheDecodedPath(t *testing.T) {
	beginPath, err := keypattern.Compile("mcp.*.beginPath")
	require.NoError(t, err)
	require.True(t, beginPath.Match([]string{"mcp", "srv", "beginPath"}))
	require.True(t, beginPath.Match([]string{"mcp", "srv", "begin_path"}))
	require.True(t, beginPath.Match([]string{"mcp", "srv", "begin-path"}))

	apiKey, err := keypattern.Compile("provider.*.options.apiKey")
	require.NoError(t, err)
	require.True(t, apiKey.Match([]string{"provider", "x", "options", "apiKey"}))

	rawSpellings := [][]string{
		{"provider", "x", "options", "apiKey"},
		{"provider", "x", "options", "api_key"},
		{"provider", "x", "options", "api-key"},
	}
	for _, spelling := range rawSpellings {
		require.Equal(t, apiKey.Match(rawSpellings[0]), apiKey.Match(spelling), "%v", spelling)
	}
}

// TestMatchStarConsumesOneNormalizedSegment pins that `*` spans one normalized
// segment, never a raw one: a segment that normalizes to two segments is not
// matched by one `*`.
func TestMatchStarConsumesOneNormalizedSegment(t *testing.T) {
	split, err := keypattern.Compile("mcp.*")
	require.NoError(t, err)

	require.False(t, split.Match([]string{"mcp", "beginPath"}))
	require.False(t, split.Match([]string{"mcp", "begin-path"}))
	require.True(t, split.Match([]string{"mcp", "begin"}))

	anyDepth, err := keypattern.Compile("mcp.**.command")
	require.NoError(t, err)
	require.True(t, anyDepth.Match([]string{"mcp", "begin", "path", "command"}))
}

// TestNormalizeKeyPathSplitsCaseAndSeparators pins the one normalization rule:
// separators and camelCase boundaries split, each segment is lowercased, digits
// stay with their neighbours, and a run of uppercase letters stays one word.
func TestNormalizeKeyPathSplitsCaseAndSeparators(t *testing.T) {
	for _, spelling := range []string{"mcpServers", "mcp_servers", "mcp-servers"} {
		require.Equal(t, []string{"mcp", "servers"}, keypattern.NormalizeKeyPath(spelling), "%q", spelling)
	}
	require.Equal(t, []string{"apikey"}, keypattern.NormalizeKeyPath("APIKey"))

	tests := map[string][]string{
		"beginPath":   {"begin", "path"},
		"mcp2Servers": {"mcp2", "servers"},
		"srv.example": {"srv", "example"},
		"srv-example": {"srv", "example"},
		"":            nil,
		"a..b":        {"a", "b"},
		"accessToken": {"access", "token"},
		"version2":    {"version2"},
		"V2Config":    {"v2", "config"},
	}
	for key, want := range tests {
		require.Equal(t, want, keypattern.NormalizeKeyPath(key), "%q", key)
	}
}

// TestStringRoundTripsTheWrittenForm pins that String renders a pattern over
// the normalized segments Match compares against, and that the rendering
// compiles back to the same written form.
func TestStringRoundTripsTheWrittenForm(t *testing.T) {
	tests := map[string]string{
		"mcp.*.command":       "mcp.*.command",
		"agent.**.permission": "agent.**.permission",
		"provider.*.apiKey":   "provider.*.api.key",
	}
	for raw, want := range tests {
		compiled, err := keypattern.Compile(raw)
		require.NoError(t, err)
		require.Equal(t, want, compiled.String(), "String() of %q", raw)

		recompiled, err := keypattern.Compile(compiled.String())
		require.NoError(t, err)
		require.Equal(t, want, recompiled.String())
	}
}

// TestMatchHandlesEmptyAndNilPaths pins that an empty path matches only a
// pattern with no required segment depth, which Compile refuses, so no
// compiled pattern matches an empty path.
func TestMatchHandlesEmptyAndNilPaths(t *testing.T) {
	for _, raw := range []string{"mcp", "mcp.*", "agent.**"} {
		compiled, err := keypattern.Compile(raw)
		require.NoError(t, err)
		require.False(t, compiled.Match(nil), "%q vs nil", raw)
		require.False(t, compiled.Match([]string{}), "%q vs empty", raw)
	}
}
