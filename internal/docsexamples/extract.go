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
	readFile            = os.ReadFile
	walkDir             = filepath.WalkDir
)

type markerStatus int

const (
	markerMissing markerStatus = iota
	markerValid
	markerUnknown
)

type openFence struct {
	marker    byte
	length    int
	yaml      bool
	line      int
	openIndex int
	body      []string
}

type skippedFence struct {
	marker byte
	length int
}

func (f *skippedFence) closes(line string) bool {
	rest, _ := stripContainerPrefixes(line)
	return isClosingFence(rest, f.marker, f.length)
}

func skippedFenceFor(line string) *skippedFence {
	rest := line
	containerPrefixed := containerPrefixedFence(line)
	if containerPrefixed {
		rest, _ = stripContainerPrefixes(line)
	}
	marker, length, _, ok := parseOpenFence(strings.TrimLeft(rest, " \t"))
	if !ok || (!containerPrefixed && !nonTopLevelYAMLFence(line)) {
		return nil
	}
	return &skippedFence{marker: marker, length: length}
}

var listMarkerPattern = regexp.MustCompile(`^(?:[-+*]|[0-9]+[.)])[ \t]+`)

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
		data, err := readFile(filepath.Join(root, filepath.FromSlash(rel)))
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
	walkErr := walkDir(docsDir, func(path string, entry fs.DirEntry, err error) error {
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
		files = append(files, filepath.ToSlash(filepath.Join("docs", rel)))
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
	var skippedFence *skippedFence

	for index := range lines {
		line := strings.TrimSuffix(lines[index], "\r")
		lineNumber := index + 1
		if fence == nil {
			if skippedFence != nil {
				if skippedFence.closes(line) {
					skippedFence = nil
				}
				continue
			}
			fence = openLineFence(line, lineNumber, index)
			if fence != nil {
				continue
			}
			violations = appendLineViolations(violations, rel, lineNumber, line)
			skippedFence = skippedFenceFor(line)
			continue
		}
		if isClosingFence(line, fence.marker, fence.length) {
			if fence.yaml {
				examples, violations = closeYAMLExample(examples, violations, rel, lines, fence)
			}
			fence = nil
			continue
		}
		if fence.yaml {
			fence.body = append(fence.body, line)
		}
	}

	violations = appendUnterminatedYAML(violations, rel, fence)
	return examples, violations
}

func appendLineViolations(violations []Violation, rel string, lineNumber int, line string) []Violation {
	if containerPrefixedFence(line) {
		return append(violations, Violation{
			Path:    rel,
			Line:    lineNumber,
			Message: "fenced code blocks must start at top level, not inside a blockquote or list",
		})
	}
	if nonTopLevelYAMLFence(line) {
		return append(violations, Violation{
			Path:    rel,
			Line:    lineNumber,
			Message: "YAML example must be a top-level fence starting at column 0",
		})
	}
	if hasUnclosedHTMLComment(line) {
		return append(violations, Violation{
			Path:    rel,
			Line:    lineNumber,
			Message: "HTML comments must open and close on the same line",
		})
	}
	return violations
}

func openLineFence(line string, lineNumber, openIndex int) *openFence {
	marker, length, info, ok := parseOpeningFence(line)
	yaml := isYAMLInfo(info)
	if !ok || (yaml && !startsAtColumnZero(line)) {
		return nil
	}
	return &openFence{
		marker:    marker,
		length:    length,
		yaml:      yaml,
		line:      lineNumber,
		openIndex: openIndex,
		body:      nil,
	}
}

func parseOpeningFence(line string) (byte, int, string, bool) {
	content := strings.TrimLeft(line, " ")
	if len(line)-len(content) > 3 {
		return 0, 0, "", false
	}
	return parseOpenFence(content)
}

func startsAtColumnZero(line string) bool {
	return len(line) > 0 && (line[0] == '`' || line[0] == '~')
}

func stripContainerPrefixes(line string) (string, bool) {
	rest := line
	hadContainer := false
	for {
		rest = strings.TrimLeft(rest, " \t")
		if strings.HasPrefix(rest, ">") {
			hadContainer = true
			rest = strings.TrimPrefix(rest[1:], " ")
			continue
		}
		location := listMarkerPattern.FindStringIndex(rest)
		if location == nil {
			return rest, hadContainer
		}
		hadContainer = true
		rest = rest[location[1]:]
	}
}

func containerPrefixedFence(line string) bool {
	rest, hadContainer := stripContainerPrefixes(line)
	if !hadContainer {
		return false
	}
	_, _, _, ok := parseOpenFence(rest)
	return ok
}

func nonTopLevelYAMLFence(line string) bool {
	rest, _ := stripContainerPrefixes(line)
	_, _, info, ok := parseOpenFence(rest)
	return ok && isYAMLInfo(info)
}

func hasUnclosedHTMLComment(line string) bool {
	rest := line
	inComment := false
	for {
		if inComment {
			end := strings.Index(rest, "-->")
			if end < 0 {
				return true
			}
			rest = rest[end+3:]
			inComment = false
			continue
		}
		start := strings.Index(rest, "<!--")
		if start < 0 {
			return false
		}
		if tick := strings.IndexByte(rest[:start], '`'); tick >= 0 {
			rest = skipInlineCodeSpan(rest[tick:])
			continue
		}
		rest = rest[start+4:]
		inComment = true
	}
}

func skipInlineCodeSpan(rest string) string {
	run := 0
	for run < len(rest) && rest[run] == '`' {
		run++
	}
	after := rest[run:]
	for offset := 0; offset < len(after); {
		index := strings.IndexByte(after[offset:], '`')
		if index < 0 {
			return after
		}
		position := offset + index
		closingRun := 0
		for position+closingRun < len(after) && after[position+closingRun] == '`' {
			closingRun++
		}
		if closingRun == run {
			return after[position+closingRun:]
		}
		offset = position + closingRun
	}
	return after
}

func appendUnterminatedYAML(violations []Violation, rel string, fence *openFence) []Violation {
	if fence == nil || !fence.yaml {
		return violations
	}
	return append(violations, Violation{
		Path:    rel,
		Line:    fence.line,
		Message: "unterminated YAML example",
	})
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
	content := strings.TrimLeft(line, " ")
	if len(line)-len(content) > 3 {
		return false
	}
	trimmed := strings.TrimRightFunc(content, unicode.IsSpace)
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
		candidate := strings.TrimSpace(strings.TrimSuffix(lines[index], "\r"))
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
	return "", rest, markerUnknown
}
