// Package keypattern matches config key paths against the user's declared
// path patterns. A pattern is dot-separated segments: a literal, `*` (exactly
// one path segment), or `**` (any number, including none). Patterns and paths
// are compared in normalized form (NormalizeKeyPath), so one pattern covers a
// key however the harness spells its separators and case.
package keypattern

import (
	"errors"
	"strings"
	"unicode"
)

const (
	anySegment  = "*"
	anySegments = "**"
)

// Pattern is a compiled path pattern.
type Pattern struct {
	segments []string
}

// errMalformed and errNoLiteral are the compile errors. They never carry the
// pattern, which may name a credential path.
var (
	errMalformed = errors.New(
		"a path pattern is dot-separated segments of letters, digits, '_' or '-', or a whole '*' or '**' segment",
	)
	errNoLiteral = errors.New("a path pattern needs at least one literal segment")
)

// Compile parses raw into a Pattern, normalizing its literal segments.
func Compile(raw string) (Pattern, error) {
	var segments []string
	hasLiteral := false
	for segment := range strings.SplitSeq(raw, ".") {
		switch {
		case segment == anySegment || segment == anySegments:
			segments = append(segments, segment)
		case isLiteral(segment):
			normalized := NormalizeKeyPath(segment)
			if len(normalized) == 0 {
				// "_" or "-" alone names no key.
				return Pattern{}, errMalformed
			}
			hasLiteral = true
			segments = append(segments, normalized...)
		default:
			return Pattern{}, errMalformed
		}
	}
	if !hasLiteral {
		return Pattern{}, errNoLiteral
	}
	return Pattern{segments: segments}, nil
}

// isLiteral reports whether segment is a run of letters, digits, '_' and
// '-'. The empty segment is one too; it normalizes to nothing, which Compile
// refuses.
func isLiteral(segment string) bool {
	for _, r := range segment {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

// Match reports whether the normalized path matches the whole pattern.
func (p Pattern) Match(path []string) bool {
	// matched[j] reports whether the pattern consumed so far matches path[:j].
	// gomutants:disable-next-line INTEGER_INCREMENT reason="a longer table only adds an entry past the one the match reads"
	matched := make([]bool, len(path)+1)
	matched[0] = true
	for _, segment := range p.segments {
		next := make([]bool, len(path)+1)
		for j := range next {
			switch segment {
			case anySegments:
				next[j] = matched[j] || (j > 0 && next[j-1])
			case anySegment:
				next[j] = j > 0 && matched[j-1]
			default:
				//nolint:gosec // G602: j ranges over len(path)+1, so j-1 indexes path once j > 0
				next[j] = j > 0 && matched[j-1] && path[j-1] == segment
			}
		}
		matched = next
	}
	return matched[len(path)]
}

// String renders the normalized pattern.
//
//deadcode:ignore reason="the write-back baseline (Slice C Task 8) renders a held path; until then only tests read it"
func (p Pattern) String() string { return strings.Join(p.segments, ".") }

// NormalizeKeyPath splits a key on '.', '_', '-' and lower-to-upper case
// boundaries and lowercases each segment. A digit run is never split from its
// neighbours, and an acronym stays one segment ("APIKey" is "apikey").
func NormalizeKeyPath(key string) []string {
	var segments []string
	var current strings.Builder
	flush := func() {
		if current.Len() > 0 {
			segments = append(segments, current.String())
			current.Reset()
		}
	}
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="no rune near zero is lowercase, so any such start splits nothing"
	previous := rune(0)
	for _, r := range key {
		switch {
		case r == '.' || r == '_' || r == '-':
			flush()
		case unicode.IsUpper(r) && unicode.IsLower(previous):
			flush()
			current.WriteRune(unicode.ToLower(r))
		default:
			current.WriteRune(unicode.ToLower(r))
		}
		previous = r
	}
	flush()
	return segments
}
