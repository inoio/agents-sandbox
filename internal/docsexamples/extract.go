// Package docsexamples extracts marked YAML examples from the documentation
// corpus so a docs gate can validate them against production loaders.
package docsexamples

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// Schema names the validator that owns a marked YAML example.
type Schema string

const (
	SchemaConfig Schema = "config"
	SchemaSecret Schema = "secret"
	SchemaYAML   Schema = "yaml"
)

// Example is a fenced YAML block in a Markdown documentation file. Path is
// root-relative with slash separators, Line is the 1-based opening-fence line,
// and Body is the raw text between the fences including the newline before the
// closing fence.
type Example struct {
	Path   string
	Line   int
	Schema Schema
	Body   string
}

// Violation is a documentation corpus problem found during extraction. Line is
// 1-based.
type Violation struct {
	Path    string
	Line    int
	Message string
}

// String formats the violation as path:line: message.
func (v Violation) String() string {
	return fmt.Sprintf("%s:%d: %s", v.Path, v.Line, v.Message)
}

var (
	validMarkerPattern  = regexp.MustCompile(`^[ \t]*<!--[ \t]*doc-example:[ \t]*(config|secret|yaml)[ \t]*-->[ \t]*$`)
	markerPrefixPattern = regexp.MustCompile(`^[ \t]*<!--[ \t]*doc-example:`)
)

type markerStatus int

const (
	markerMissing markerStatus = iota
	markerValid
	markerUnknown
)

type openFence struct {
	marker     byte
	length     int
	yaml       bool
	blockquote bool
	line       int
	openIndex  int
	body       []string
}

// Extract scans root-level Markdown files and Markdown files under docs/,
// excluding docs/superpowers, docs/_site, and docs/vendor. Every YAML fence
// must carry a doc-example marker on its nearest preceding non-blank line.
// Examples and violations are ordered by path then line.
func Extract(root string) ([]Example, []Violation, error) {
	files, err := collectMarkdownFiles(root)
	if err != nil {
		return nil, nil, err
	}
	var examples []Example
	var violations []Violation
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, nil, err
		}
		fileExamples, fileViolations := extractFile(rel, string(data))
		examples = append(examples, fileExamples...)
		violations = append(violations, fileViolations...)
	}
	sort.SliceStable(examples, func(i, j int) bool {
		if examples[i].Path != examples[j].Path {
			return examples[i].Path < examples[j].Path
		}
		return examples[i].Line < examples[j].Line
	})
	sort.SliceStable(violations, func(i, j int) bool {
		if violations[i].Path != violations[j].Path {
			return violations[i].Path < violations[j].Path
		}
		return violations[i].Line < violations[j].Line
	})
	return examples, violations, nil
}

func collectMarkdownFiles(root string) ([]string, error) {
	rootFiles, err := rootMarkdownFiles(root)
	if err != nil {
		return nil, err
	}
	docsFiles, err := docsMarkdownFiles(root)
	if err != nil {
		return nil, err
	}
	return append(rootFiles, docsFiles...), nil
}

func rootMarkdownFiles(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		if entry.IsDir() || !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		files = append(files, entry.Name())
	}
	sort.Strings(files)
	return files, nil
}

func docsMarkdownFiles(root string) ([]string, error) {
	docsDir := filepath.Join(root, "docs")
	if _, statErr := os.Stat(docsDir); statErr != nil {
		if os.IsNotExist(statErr) {
			return nil, nil
		}
		return nil, statErr
	}
	var files []string
	walkErr := filepath.WalkDir(docsDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(docsDir, path)
		if relErr != nil {
			return relErr
		}
		if entry.IsDir() {
			if rel != "." && isIgnoredDocsDirectory(filepath.ToSlash(rel)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".md") {
			return nil
		}
		rootRel, rootErr := filepath.Rel(root, path)
		if rootErr != nil {
			return rootErr
		}
		files = append(files, filepath.ToSlash(rootRel))
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	sort.Strings(files)
	return files, nil
}

func isIgnoredDocsDirectory(rel string) bool {
	switch rel {
	case "superpowers", "_site", "vendor":
		return true
	}
	return false
}

func extractFile(rel, content string) ([]Example, []Violation) {
	lines := strings.Split(content, "\n")
	var examples []Example
	var violations []Violation
	var fence *openFence

	for index, rawLine := range lines {
		lineNumber := index + 1
		line := strings.TrimSuffix(rawLine, "\r")
		if fence == nil {
			marker, length, info, ok := parseOpenFence(recognitionLine(line))
			if !ok {
				continue
			}
			fence = &openFence{
				marker:     marker,
				length:     length,
				yaml:       isYAMLInfo(info),
				blockquote: hasBlockquotePrefix(line),
				line:       lineNumber,
				openIndex:  index,
				body:       nil,
			}
			continue
		}
		if isClosingFence(recognitionLine(line), fence.marker, fence.length) {
			if fence.yaml {
				examples, violations = closeYAMLExample(examples, violations, rel, lines, fence)
			}
			fence = nil
			continue
		}
		if fence.yaml {
			bodyLine := line
			if fence.blockquote {
				bodyLine = stripBlockquotePrefix(line)
			}
			fence.body = append(fence.body, bodyLine)
		}
	}

	if fence != nil && fence.yaml {
		violations = append(violations, Violation{
			Path:    rel,
			Line:    fence.line,
			Message: "unterminated YAML example",
		})
	}
	return examples, violations
}

func closeYAMLExample(
	examples []Example,
	violations []Violation,
	rel string,
	lines []string,
	fence *openFence,
) ([]Example, []Violation) {
	schema, unknownSchema, status := findMarker(lines, fence.openIndex)
	switch status {
	case markerValid:
		body := ""
		if len(fence.body) > 0 {
			body = strings.Join(fence.body, "\n") + "\n"
		}
		examples = append(examples, Example{
			Path:   rel,
			Line:   fence.line,
			Schema: schema,
			Body:   body,
		})
	case markerUnknown:
		violations = append(violations, Violation{
			Path:    rel,
			Line:    fence.line,
			Message: fmt.Sprintf("unknown doc-example marker %q", unknownSchema),
		})
	case markerMissing:
		violations = append(violations, Violation{
			Path:    rel,
			Line:    fence.line,
			Message: "YAML example needs a <!-- doc-example: config|secret|yaml --> marker",
		})
	}
	return examples, violations
}

// recognitionLine removes blockquote markers and leading whitespace so fences
// and markers match the way ci/check-docs.sh sees them.
func recognitionLine(line string) string {
	return strings.TrimLeft(stripBlockquotePrefix(line), " \t")
}

// hasBlockquotePrefix reports whether line starts with a blockquote marker,
// allowing leading whitespace before it.
func hasBlockquotePrefix(line string) bool {
	return strings.HasPrefix(strings.TrimLeft(line, " \t"), ">")
}

// stripBlockquotePrefix removes leading blockquote markers (`>` plus at most
// one optional following space per marker) while preserving indentation that
// belongs to the line's content, so quoted YAML keeps its structure.
func stripBlockquotePrefix(line string) string {
	rest := line
	for {
		trimmed := strings.TrimLeft(rest, " \t")
		if !strings.HasPrefix(trimmed, ">") {
			return rest
		}
		trimmed = strings.TrimPrefix(trimmed[1:], " ")
		rest = trimmed
	}
}

func parseOpenFence(line string) (byte, int, string, bool) {
	if len(line) < 3 || (line[0] != '`' && line[0] != '~') {
		return 0, 0, "", false
	}
	marker := line[0]
	length := 0
	for length < len(line) && line[length] == marker {
		length++
	}
	if length < 3 {
		return 0, 0, "", false
	}
	info := line[length:]
	if marker == '`' && strings.ContainsRune(info, '`') {
		return 0, 0, "", false
	}
	return marker, length, info, true
}

func isYAMLInfo(info string) bool {
	fields := strings.Fields(info)
	if len(fields) == 0 {
		return false
	}
	switch strings.ToLower(fields[0]) {
	case "yaml", "yml":
		return true
	}
	return false
}

func isClosingFence(line string, marker byte, length int) bool {
	trimmed := strings.TrimRightFunc(line, unicode.IsSpace)
	if len(trimmed) < length {
		return false
	}
	for index := range len(trimmed) {
		if trimmed[index] != marker {
			return false
		}
	}
	return true
}

func findMarker(lines []string, openIndex int) (Schema, string, markerStatus) {
	for index := openIndex - 1; index >= 0; index-- {
		line := strings.TrimSuffix(lines[index], "\r")
		candidate := strings.TrimSpace(stripBlockquotePrefix(line))
		if candidate == "" {
			continue
		}
		return parseMarker(candidate)
	}
	return "", "", markerMissing
}

func parseMarker(line string) (Schema, string, markerStatus) {
	if matches := validMarkerPattern.FindStringSubmatch(line); matches != nil {
		return Schema(matches[1]), "", markerValid
	}
	location := markerPrefixPattern.FindStringIndex(line)
	if location == nil {
		return "", "", markerMissing
	}
	rest := strings.TrimSpace(line[location[1]:])
	rest = strings.TrimSpace(strings.TrimSuffix(rest, "-->"))
	if fields := strings.Fields(rest); len(fields) > 0 {
		rest = fields[0]
	} else {
		rest = ""
	}
	return "", rest, markerUnknown
}
