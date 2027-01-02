package coveragepatch

import (
	"fmt"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v4"
)

type codecovConfig struct {
	Ignore []string `yaml:"ignore"`
}

// ParseCodecovIgnore extracts the top-level ignore globs from a .codecov.yml
// document.
func ParseCodecovIgnore(config []byte) ([]string, error) {
	var parsed codecovConfig
	if err := yaml.Unmarshal(config, &parsed); err != nil {
		return nil, fmt.Errorf("parse .codecov.yml: %w", err)
	}
	return parsed.Ignore, nil
}

// ignorer matches repository-relative paths against Codecov ignore globs.
type ignorer struct {
	patterns []*regexp.Regexp
}

// newIgnorer compiles Codecov ignore patterns with ** path semantics. The
// generated expression is always valid because literal bytes are quoted.
func newIgnorer(patterns []string) *ignorer {
	compiled := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		compiled = append(compiled, regexp.MustCompile(globToRegexp(pattern)))
	}
	return &ignorer{patterns: compiled}
}

// Matches reports whether path matches any ignore pattern.
func (i *ignorer) Matches(path string) bool {
	for _, pattern := range i.patterns {
		if pattern.MatchString(path) {
			return true
		}
	}
	return false
}

// globToRegexp converts a slash-separated glob to an anchored regular
// expression. "*" and "?" stay within one path segment; "**" crosses segments
// and "**/" also matches zero directories.
func globToRegexp(pattern string) string {
	var builder strings.Builder
	builder.WriteString("^")
	runes := []rune(pattern)
	for index := 0; index < len(runes); {
		switch runes[index] {
		case '*':
			end := index
			for end < len(runes) && runes[end] == '*' {
				end++
			}
			if end-index >= 2 && end < len(runes) && runes[end] == '/' {
				builder.WriteString("(?:.*/)?")
				index = end + 1
				continue
			}
			if end-index >= 2 {
				builder.WriteString(".*")
			} else {
				builder.WriteString("[^/]*")
			}
			index = end
		case '?':
			builder.WriteString("[^/]")
			index++
		default:
			builder.WriteString(regexp.QuoteMeta(string(runes[index])))
			index++
		}
	}
	builder.WriteString("$")
	return builder.String()
}
