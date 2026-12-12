// Package keypattern matches a decoded config key path against a user-written
// path pattern such as mcp.*.command or agent.**.permission.
//
// A pattern names segments separated by '.'. A segment is a literal, a `*`
// consuming exactly one normalized path segment, or a whole-segment `**`
// consuming zero or more. A pattern holds at least one literal segment, so a
// wildcard-only pattern authorizes nothing.
//
// There is one normalization rule: NormalizeKeyPath splits a key on '.', '_',
// '-', and camel-case boundaries, lowercases each segment, and keeps a digit
// run with its neighbours; every other character stays inside its word.
// Compile expands each literal segment through it, so apiKey compiles to the
// segments api and key, and Match compares against the normalized decoded path.
// Both spellings of one segment therefore match the same pattern, and a `*`
// spans one normalized segment, not one raw one: a server named myServer
// normalizes to my, server, so mcp.*.command does not match it and the pattern
// must spell mcp.*.*.command. A key such as `@scope/pkg` stays one segment, so
// mcp.*.pkg cannot reach inside it.
//
// Normalization is lossy across raw spellings (srv.example and srv-example
// share one normalized path), so a caller building a pattern from a decoded
// segment must refuse an entry whose normalization is not the identity rather
// than authorize a raw spelling the user never named.
package keypattern

import (
	"errors"
	"slices"
	"strings"
	"unicode"
)

const (
	wildcardLiteral = 1
	wildcardOne     = 2
	wildcardAny     = 3
)

// Pattern is a compiled key-path pattern. Its zero value matches nothing.
type Pattern struct {
	// segments holds the literal segments as normalized words and the
	// wildcards as wildcardLiteral, wildcardOne, or wildcardAny.
	segments []string
	// wildcards holds the per-segment kind, indexed with segments.
	wildcards []int
}

// Compile parses raw into a Pattern. It rejects an empty pattern, an empty
// segment, a wildcard that is not a whole segment, a segment holding a
// character that is not a key character (only '.' separates segments; '_' and
// '-' are word separators inside one, so `a/b` is malformed), and a pattern
// with no literal segment. Errors name the rejected shape, never the value.
func Compile(raw string) (Pattern, error) {
	if raw == "" {
		return Pattern{}, errors.New("keypattern: empty pattern")
	}
	var pattern Pattern
	for rawSegment := range strings.SplitSeq(raw, ".") {
		switch rawSegment {
		case "":
			return Pattern{}, errors.New("keypattern: empty pattern segment")
		case "**":
			pattern.appendWildcard(wildcardAny)
			continue
		case "*":
			pattern.appendWildcard(wildcardOne)
			continue
		}
		if strings.Contains(rawSegment, "*") {
			return Pattern{}, errors.New("keypattern: wildcard must be a whole segment")
		}
		if !isKeyWord(rawSegment) {
			return Pattern{}, errors.New("keypattern: pattern segment holds a non-key character")
		}
		for _, segment := range NormalizeKeyPath(rawSegment) {
			pattern.segments = append(pattern.segments, segment)
			pattern.wildcards = append(pattern.wildcards, wildcardLiteral)
		}
	}
	if !pattern.holdsLiteral() {
		return Pattern{}, errors.New("keypattern: pattern has no literal segment")
	}
	return pattern, nil
}

// isKeyWord reports whether a literal segment holds only letters, digits, '_',
// or '-'. Any other character is not part of a key word.
func isKeyWord(rawSegment string) bool {
	for _, r := range rawSegment {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

// appendWildcard records one wildcard segment, which carries no literal text.
func (p *Pattern) appendWildcard(kind int) {
	p.segments = append(p.segments, "")
	p.wildcards = append(p.wildcards, kind)
}

// holdsLiteral reports whether the pattern names at least one literal segment.
func (p Pattern) holdsLiteral() bool {
	return slices.Contains(p.wildcards, wildcardLiteral)
}

// String renders the compiled pattern over its normalized segments, so it can
// be written back and compiled again to the same pattern.
func (p Pattern) String() string {
	rendered := make([]string, len(p.segments))
	for index, kind := range p.wildcards {
		switch kind {
		case wildcardAny:
			rendered[index] = "**"
		case wildcardOne:
			rendered[index] = "*"
		default:
			rendered[index] = p.segments[index]
		}
	}
	return strings.Join(rendered, ".")
}

// Match reports whether the whole decoded path matches the pattern. The path
// is normalized through NormalizeKeyPath before matching, so each element
// contributes its own normalized segments. An empty or nil path, and a zero
// Pattern, never match.
func (p Pattern) Match(path []string) bool {
	if len(p.segments) == 0 {
		return false
	}
	normalized := make([]string, 0, len(path))
	for _, key := range path {
		normalized = append(normalized, NormalizeKeyPath(key)...)
	}
	if len(normalized) == 0 {
		return false
	}
	return p.matchesNormalized(normalized)
}

// matchesNormalized runs a two-row dynamic program over the pattern and path
// indexes: a literal consumes one matching segment, `*` consumes one segment,
// and `**` consumes zero or more.
func (p Pattern) matchesNormalized(path []string) bool {
	// previous[pathIndex] reports whether the pattern prefix before the
	// current pattern segment matches the path prefix of length pathIndex.
	previous := make([]bool, len(path)+1)
	previous[0] = true
	for patternIndex := range p.segments {
		current := make([]bool, len(path)+1)
		switch p.wildcards[patternIndex] {
		case wildcardAny:
			matched := false
			for pathIndex := range current {
				matched = matched || previous[pathIndex]
				current[pathIndex] = matched
			}
		case wildcardOne:
			for pathIndex := 1; pathIndex <= len(path); pathIndex++ {
				current[pathIndex] = previous[pathIndex-1]
			}
		default:
			for pathIndex := 1; pathIndex <= len(path); pathIndex++ {
				current[pathIndex] = previous[pathIndex-1] && path[pathIndex-1] == p.segments[patternIndex]
			}
		}
		previous = current
	}
	return previous[len(path)]
}

// NormalizeKeyPath splits key into its lowercased word segments on '.', '_',
// '-', and camel-case boundaries, keeping a digit run with its neighbours.
// A word starts at an uppercase letter following a lowercase letter or a
// digit, so mcpServers yields mcp and servers while a run of uppercase letters
// stays one word: APIKey yields apikey. Empty segments between separators are
// not emitted.
//
// Only '.', '_', and '-' separate words; every other character stays inside
// its word, so `@scope/pkg` is one segment. The result is lowercased, which
// makes it lossy for such a key: it is not the identity.
func NormalizeKeyPath(key string) []string {
	if key == "" {
		return nil
	}
	var segments []string
	var current strings.Builder
	flush := func() {
		if current.Len() > 0 {
			segments = append(segments, current.String())
			current.Reset()
		}
	}
	runes := []rune(key)
	for index, r := range runes {
		if isWordSeparator(r) {
			flush()
			continue
		}
		if unicode.IsUpper(r) && startsWordAt(runes, index) {
			flush()
		}
		current.WriteRune(unicode.ToLower(r))
	}
	flush()
	return segments
}

// isWordSeparator reports whether r separates words in a key. Only these three
// characters do; any other punctuation belongs to its word.
func isWordSeparator(r rune) bool {
	return r == '.' || r == '_' || r == '-'
}

// startsWordAt reports whether the uppercase rune at index begins a new word:
// an uppercase letter after a lowercase letter or a digit. A digit never starts
// a word, so a digit run stays with its neighbours.
func startsWordAt(runes []rune, index int) bool {
	if index == 0 {
		return false
	}
	previous := runes[index-1]
	return unicode.IsLower(previous) || unicode.IsDigit(previous)
}
