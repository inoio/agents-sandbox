// Package keypattern matches config key paths against the user's declared
// path patterns. A pattern is dot-separated member names, compared exactly
// with the decoded key path; a final `**` segment also matches every path
// below the named one.
package keypattern

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// subtree is the final segment that also matches every path below the pattern.
const subtree = "**"

// Pattern is a compiled path pattern.
type Pattern struct {
	segments []string
	subtree  bool
}

// errMalformed is the compile error. It never carries the pattern, which may
// name a credential path.
var errMalformed = errors.New(
	"a path pattern is dot-separated keys of letters, digits, '_' or '-'; a final segment of two stars " +
		"also matches everything below",
)

// Compile parses raw into a Pattern.
func Compile(raw string) (Pattern, error) {
	segments := strings.Split(raw, ".")
	all := strings.HasSuffix(raw, "."+subtree)
	if all {
		segments = segments[:len(segments)-1]
	}
	for _, segment := range segments {
		if !Nameable(segment) {
			return Pattern{}, errMalformed
		}
	}
	return Pattern{segments: segments, subtree: all}, nil
}

// Nameable reports whether a pattern can spell key as one segment: a
// non-empty run of letters, digits, '_' and '-'.
func Nameable(key string) bool {
	return key != "" && !strings.ContainsFunc(key, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-'
	})
}

// Set indexes patterns so a match costs one lookup per path segment, however
// many patterns the user accepted.
type Set struct {
	exact   map[string]bool
	subtree map[string]bool
	// above holds every path some pattern lies below.
	above map[string]bool
}

// NewSet indexes patterns.
func NewSet(patterns []Pattern) Set {
	set := Set{exact: map[string]bool{}, subtree: map[string]bool{}, above: map[string]bool{}}
	for _, pattern := range patterns {
		for length := 1; length < len(pattern.segments); length++ {
			set.above[pathKey(pattern.segments[:length])] = true
		}
		if pattern.subtree {
			set.subtree[pathKey(pattern.segments)] = true
		} else {
			set.exact[pathKey(pattern.segments)] = true
		}
	}
	return set
}

// Match reports whether a pattern in the set authorizes the node at path: a
// subtree pattern covers its own path and everything below it, while an exact
// pattern covers only a scalar at its path, so a value that becomes an object
// or a list is never admitted by the consent given for a single value.
func (s Set) Match(path []string, container bool) bool {
	if !container && s.exact[pathKey(path)] {
		return true
	}
	// gomutants:disable-next-line INTEGER_DECREMENT reason="Compile refuses a pattern that is only **, so no subtree pattern is empty"
	for length := 1; length <= len(path); length++ {
		if s.subtree[pathKey(path[:length])] {
			return true
		}
	}
	return false
}

// Below reports whether a pattern in the set names something below path.
func (s Set) Below(path []string) bool {
	return s.above[pathKey(path)]
}

// Path returns the keys the pattern names, without a final subtree segment.
func (p Pattern) Path() []string { return slices.Clone(p.segments) }

// pathKey spells a key path unambiguously: each key is quoted, so a decoded
// key holding a separator never spells the same path as several keys.
func pathKey(path []string) string { return fmt.Sprintf("%q", path) }

// String renders the pattern as written.
func (p Pattern) String() string {
	if p.subtree {
		return strings.Join(p.segments, ".") + "." + subtree
	}
	return strings.Join(p.segments, ".")
}
