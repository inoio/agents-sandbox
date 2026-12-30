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
	marker     byte
	length     int
	indent     int
	yaml       bool
	containers []fenceContainer
	line       int
	openIndex  int
	body       []string
}

type containerKind int

const (
	blockquoteContainer containerKind = iota
	listItemContainer
)

type fenceContainer struct {
	kind  containerKind
	width int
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
	var previousContainers []fenceContainer
	var afterBlank bool
	var inComment bool

	for index := 0; index < len(lines); index++ {
		rawLine := lines[index]
		lineNumber := index + 1
		line := strings.TrimSuffix(rawLine, "\r")
		if fence == nil {
			wasInComment := inComment
			inComment = updateHTMLCommentState(line, inComment)
			if wasInComment || inComment {
				continue
			}
			if strings.TrimSpace(line) == "" {
				afterBlank = true
				continue
			}
			fence, previousContainers = openFenceForLine(
				line, lineNumber, index, previousContainers, !afterBlank,
			)
			afterBlank = false
			continue
		}
		if !lineContinuesContainers(line, fence.containers) {
			violations = appendUnterminatedYAML(violations, rel, fence)
			fence = nil
			index--
			continue
		}
		if isClosingFence(stripContainers(line, fence.containers), fence.marker, fence.length) {
			if fence.yaml {
				examples, violations = closeYAMLExample(examples, violations, rel, lines, fence)
			}
			fence = nil
			continue
		}
		if fence.yaml {
			fence.body = append(fence.body, stripIndent(stripContainers(line, fence.containers), fence.indent))
		}
	}

	violations = appendUnterminatedYAML(violations, rel, fence)
	return examples, violations
}

func updateHTMLCommentState(line string, inComment bool) bool {
	rest := line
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
		rest = rest[start+4:]
		inComment = true
	}
}

func openFenceForLine(
	line string,
	lineNumber, openIndex int,
	previous []fenceContainer,
	lazyAllowed bool,
) (*openFence, []fenceContainer) {
	recognition, containers := parseContainerPrefix(line)
	containers = extendListContainers(line, containers, previous)
	marker, length, info, ok := parseOpenFence(recognition)
	indent := leadingIndent(stripContainers(line, containers))
	if !ok || indent > 3 {
		if lazyAllowed && isLazyListContinuation(line, containers, previous) {
			return nil, previous
		}
		return nil, containers
	}
	return &openFence{
		marker:     marker,
		length:     length,
		indent:     indent,
		yaml:       isYAMLInfo(info),
		containers: containers,
		line:       lineNumber,
		openIndex:  openIndex,
		body:       nil,
	}, containers
}

func isLazyListContinuation(line string, containers, previous []fenceContainer) bool {
	if len(previous) <= len(containers) {
		return false
	}
	for index, container := range containers {
		if previous[index] != container {
			return false
		}
	}
	for _, container := range previous[len(containers):] {
		if container.kind != listItemContainer {
			return false
		}
	}
	remainder := strings.TrimLeft(stripContainers(line, containers), " \t")
	if remainder == "" || listMarkerPattern.MatchString(remainder) {
		return false
	}
	return remainder[0] != '#' && remainder[0] != '>'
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
	schema, unknownSchema, status := findMarker(lines, fence.openIndex, fence.containers)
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

// parseContainerPrefix removes Markdown blockquote and list-item prefixes from
// line and returns the remaining content together with the containers it
// crossed. List-item containers record the content column for dedenting body
// lines.
func parseContainerPrefix(line string) (string, []fenceContainer) {
	rest := line
	var containers []fenceContainer
	for {
		trimmed := strings.TrimLeft(rest, " \t")
		if strings.HasPrefix(trimmed, ">") {
			containers = append(containers, fenceContainer{kind: blockquoteContainer, width: 0})
			rest = strings.TrimPrefix(strings.TrimPrefix(trimmed, ">"), " ")
			continue
		}
		if location := listMarkerPattern.FindStringIndex(trimmed); location != nil {
			width := len(rest) - len(trimmed) + location[1]
			containers = append(containers, fenceContainer{kind: listItemContainer, width: width})
			rest = trimmed[location[1]:]
			continue
		}
		return strings.TrimLeft(rest, " \t"), containers
	}
}

// lineContinuesContainers reports whether line still belongs to the Markdown
// containers that opened a fence. Blank lines continue list items, not a
// blockquote's lazy continuation.
func lineContinuesContainers(line string, containers []fenceContainer) bool {
	rest := line
	for index, container := range containers {
		if strings.TrimSpace(rest) == "" {
			return blankContinuesContainers(containers[index:])
		}
		if container.kind == blockquoteContainer {
			if !strings.HasPrefix(strings.TrimLeft(rest, " \t"), ">") {
				return false
			}
			rest = stripBlockquoteMarker(rest)
			continue
		}
		if leadingIndent(rest) < container.width {
			return false
		}
		rest = stripIndent(rest, container.width)
	}
	return true
}

func blankContinuesContainers(containers []fenceContainer) bool {
	for _, container := range containers {
		if container.kind == blockquoteContainer {
			return false
		}
	}
	return true
}

// stripContainers removes the prefixes of the containers that opened a fence
// from a body line, preserving indentation and blockquote markers that belong
// to the line's content.
func stripContainers(line string, containers []fenceContainer) string {
	rest := line
	for _, container := range containers {
		rest = stripContainer(rest, container)
	}
	return rest
}

func stripContainer(line string, container fenceContainer) string {
	if container.kind == blockquoteContainer {
		return stripBlockquoteMarker(line)
	}
	return stripIndent(line, container.width)
}

// extendListContainers appends trailing list-item containers from the previous
// non-blank line when line is indented enough to continue those items, as when
// a fence sits under a marker that starts a list item.
func extendListContainers(line string, containers, previous []fenceContainer) []fenceContainer {
	if len(previous) <= len(containers) {
		return containers
	}
	for index, container := range containers {
		if previous[index] != container {
			return containers
		}
	}
	requiredIndent := 0
	for _, container := range previous[len(containers):] {
		if container.kind != listItemContainer {
			return containers
		}
		requiredIndent += container.width
	}
	if leadingIndent(stripContainers(line, containers)) < requiredIndent {
		return containers
	}
	extended := make([]fenceContainer, 0, len(previous))
	extended = append(extended, containers...)
	return append(extended, previous[len(containers):]...)
}

func leadingIndent(line string) int {
	indent := 0
	for indent < len(line) && (line[indent] == ' ' || line[indent] == '\t') {
		indent++
	}
	return indent
}

func stripBlockquoteMarker(line string) string {
	trimmed := strings.TrimLeft(line, " \t")
	return strings.TrimPrefix(strings.TrimPrefix(trimmed, ">"), " ")
}

func stripIndent(line string, width int) string {
	removed := 0
	for removed < width && removed < len(line) && (line[removed] == ' ' || line[removed] == '\t') {
		removed++
	}
	return line[removed:]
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

func findMarker(lines []string, openIndex int, fenceContainers []fenceContainer) (Schema, string, markerStatus) {
	for index := openIndex - 1; index >= 0; index-- {
		line := strings.TrimSuffix(lines[index], "\r")
		recognition, containers := parseContainerPrefix(line)
		candidate := strings.TrimSpace(recognition)
		if candidate == "" {
			continue
		}
		if !markerContainersEncloseFence(containers, fenceContainers) {
			return "", "", markerMissing
		}
		return parseMarker(candidate)
	}
	return "", "", markerMissing
}

// markerContainersEncloseFence reports whether the marker's container stack
// matches the fence's or an enclosing prefix of it, so a marker inside a
// blockquote or list item cannot mark a fence at a shallower container level.
func markerContainersEncloseFence(markerContainers, fenceContainers []fenceContainer) bool {
	if len(markerContainers) > len(fenceContainers) {
		return false
	}
	for index, container := range markerContainers {
		if fenceContainers[index] != container {
			return false
		}
	}
	return true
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
