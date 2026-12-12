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
// run with its neighbours. Compile expands each literal segment through it, so
// apiKey compiles to the segments api and key, and Match compares against the
// normalized decoded path. Both spellings of one segment therefore match the
// same pattern, and a `*` spans one normalized segment, not one raw one: a
// server named myServer normalizes to my, server, so mcp.*.command does not
// match it and the pattern must spell mcp.*.*.command.
//
// Normalization is lossy across raw spellings (srv.example and srv-example
// share one normalized path), so a caller building a pattern from a decoded
// segment must refuse an entry whose normalization is not the identity rather
// than authorize a raw spelling the user never named.
package keypattern

import (
	"errors"
	"fmt"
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
// segment, a wildcard that is not a whole segment, a segment that is not a key
// word (one holding a separator other than '.', such as `a/b`), and a pattern
// with no literal segment.
func Compile(raw string) (Pattern, error) {
	if raw == "" {
		return Pattern{}, errors.New("keypattern: empty pattern")
	}
	var pattern Pattern
	for rawSegment := range strings.SplitSeq(raw, ".") {
		switch rawSegment {
		case "":
			return Pattern{}, fmt.Errorf("keypattern: empty segment in %q", raw)
		case "**":
			pattern.appendWildcard(wildcardAny)
			continue
		case "*":
			pattern.appendWildcard(wildcardOne)
			continue
		}
		if strings.Contains(rawSegment, "*") {
			return Pattern{}, fmt.Errorf("keypattern: wildcard must be a whole segment in %q", raw)
		}
		if !isKeyWord(rawSegment) {
			return Pattern{}, fmt.Errorf("keypattern: segment %q is not a key word in %q", rawSegment, raw)
		}
		for _, segment := range NormalizeKeyPath(rawSegment) {
			pattern.segments = append(pattern.segments, segment)
			pattern.wildcards = append(pattern.wildcards, wildcardLiteral)
		}
	}
	if !pattern.holdsLiteral() {
		return Pattern{}, fmt.Errorf("keypattern: %q has no literal segment", raw)
	}
	return pattern, nil
}

// isKeyWord reports whether a literal segment is made only of key words: a
// separator other than '.' (such as the '/' of `a/b`) is not a key character,
// so a segment holding one is a malformed pattern rather than a word.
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
// contributes its own normalized segments. An empty path never matches.
func (p Pattern) Match(path []string) bool {
	normalized := make([]string, 0, len(path))
	for _, key := range path {
		normalized = append(normalized, NormalizeKeyPath(key)...)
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
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
			continue
		case unicode.IsUpper(r) && startsWordAt(runes, index):
			flush()
		}
		current.WriteRune(unicode.ToLower(r))
	}
	flush()
	return segments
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
