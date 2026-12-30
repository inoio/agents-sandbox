package braincheck

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	descriptionFieldPattern = regexp.MustCompile(`^([[:space:]]*)-[[:space:]]Description:[[:space:]]*(.*)$`)
	readIfFieldPattern      = regexp.MustCompile(`^([[:space:]]*)-[[:space:]]Read[[:space:]]If:[[:space:]]*(.*)$`)
)

func checkInjectedBudget(brain string) []string {
	surfaces := []struct {
		relative string
		maximum  int
	}{
		{"index/index.md", maxIndexBytes},
		{"operator.md", maxOperatorBytes},
	}
	var violations []string
	for _, surface := range surfaces {
		content, err := readFile(filepath.Join(brain, filepath.FromSlash(surface.relative)))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				violations = append(violations, surface.relative+": missing injected file")
			}
			continue
		}
		if len(content) > surface.maximum {
			violations = append(violations, fmt.Sprintf(
				"%s: %d bytes exceeds the %d-byte injected-surface budget",
				surface.relative, len(content), surface.maximum,
			))
		}
	}
	return violations
}

// CatalogSize returns the byte size of the root catalog when it exists.
func CatalogSize(root string) (int, bool) {
	content, err := os.ReadFile(filepath.Join(root, ".operator-shared", rootCatalogName))
	if err != nil {
		return 0, false
	}
	return len(content), true
}

func checkCatalogEntryBudget(brain string) []string {
	var violations []string
	for _, catalog := range catalogFiles(brain) {
		content, err := readFile(catalog)
		if err != nil {
			continue
		}
		relative := relativeToBrain(brain, catalog)
		violations = append(violations, catalogEntryBudgetViolations(relative, content)...)
	}
	return violations
}

func catalogEntryBudgetViolations(relative, content string) []string {
	lines := splitContentLines(content)
	var violations []string
	for index, line := range lines {
		key, maximum, indent, value := catalogEntryField(line)
		if key == "" {
			continue
		}
		next := index + 1
		for next < len(lines) && isBlankLine(lines[next]) {
			next++
		}
		if next < len(lines) && continuesIndented(lines[next], indent) {
			violations = append(violations, relative+": "+key+" continues on a following line")
			continue
		}
		if value == "" {
			violations = append(violations, relative+": "+key+" has no value on its label line")
			continue
		}
		if len(value) > maximum {
			violations = append(violations, fmt.Sprintf(
				"%s: %s is %d bytes, over the %d-byte limit (%s…)",
				relative, key, len(value), maximum, truncateRunes(value, 48),
			))
		}
	}
	return violations
}

func catalogEntryField(line string) (string, int, string, string) {
	if match := descriptionFieldPattern.FindStringSubmatch(line); match != nil {
		return "Description", maxDescriptionBytes, match[1], match[2]
	}
	if match := readIfFieldPattern.FindStringSubmatch(line); match != nil {
		return "Read If", maxReadIfBytes, match[1], match[2]
	}
	return "", 0, "", ""
}

func isBlankLine(line string) bool {
	return strings.IndexFunc(line, func(character rune) bool {
		return !unicode.IsSpace(character)
	}) == -1
}

func continuesIndented(line, indent string) bool {
	if !strings.HasPrefix(line, indent) {
		return false
	}
	rest := line[len(indent):]
	first, _ := utf8.DecodeRuneInString(rest)
	if !unicode.IsSpace(first) {
		return false
	}
	return !isBlankLine(line)
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="when len(runes)==limit both branches return the same slice"
	if len(runes) > limit {
		runes = runes[:limit]
	}
	return string(runes)
}
