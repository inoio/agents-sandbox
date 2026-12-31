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

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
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

const (
	containerFenceMessage  = "fenced code blocks must start at top level, not inside a blockquote or list"
	columnZeroFenceMessage = "YAML example must be a top-level fence starting at column 0"
	unclosedCommentMessage = "HTML comments must open and close on the same line"
)

var (
	validMarkerPattern  = regexp.MustCompile(`^[ \t]*<!--[ \t]*doc-example:[ \t]*(config|secret|yaml)[ \t]*-->[ \t]*$`)
	markerPrefixPattern = regexp.MustCompile(`^[ \t]*<!--[ \t]*doc-example:`)
	listMarkerPattern   = regexp.MustCompile(`^(?:[-+*]|[0-9]+[.)])[ \t]+`)
	readFile            = os.ReadFile
	walkDir             = filepath.WalkDir
)

type markerStatus int

const (
	markerMissing markerStatus = iota
	markerValid
	markerUnknown
)

type byteSpan struct {
	start int
	stop  int
}

// Extract scans root-level Markdown files and Markdown files under docs/,
// excluding docs/superpowers, docs/_site, and docs/vendor. Every top-level
// column-0 YAML fence parsed from Markdown must carry a doc-example marker on
// its nearest preceding non-blank line; fences Goldmark keeps inside raw HTML
// blocks are not parsed. Examples and violations are ordered by path then line.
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
	lineStarts := lineStartOffsets(lines)
	source := []byte(content)
	document := goldmark.DefaultParser().Parse(text.NewReader(source))

	var examples []Example
	var violations []Violation
	fenceLines := make([]bool, len(lines))
	var codeSpans []byteSpan

	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch typed := node.(type) {
		case *ast.CodeSpan:
			for child := typed.FirstChild(); child != nil; child = child.NextSibling() {
				if span, ok := child.(*ast.Text); ok && span.Segment.Len() > 0 {
					codeSpans = append(codeSpans, byteSpan{start: span.Segment.Start, stop: span.Segment.Stop})
				}
			}
		case *ast.FencedCodeBlock:
			fenceExamples, fenceViolations := processFence(rel, typed, lines, lineStarts, source)
			examples = append(examples, fenceExamples...)
			violations = append(violations, fenceViolations...)
			openLine := lineIndex(lineStarts, typed.Pos())
			lastLine := min(len(lines)-1, openLine+typed.Lines().Len())
			for line := openLine; line <= lastLine; line++ {
				fenceLines[line] = true
			}
		}
		return ast.WalkContinue, nil
	})

	violations = append(violations, commentViolations(rel, lines, lineStarts, fenceLines, codeSpans)...)
	sort.SliceStable(violations, func(i, j int) bool {
		return violations[i].Line < violations[j].Line
	})
	return examples, violations
}

func lineStartOffsets(lines []string) []int {
	starts := make([]int, len(lines))
	offset := 0
	for index, line := range lines {
		starts[index] = offset
		offset += len(line) + 1
	}
	return starts
}

func lineIndex(starts []int, offset int) int {
	return sort.Search(len(starts), func(i int) bool { return starts[i] > offset }) - 1
}

func processFence(
	rel string,
	fence *ast.FencedCodeBlock,
	lines []string,
	lineStarts []int,
	source []byte,
) ([]Example, []Violation) {
	openLine := lineIndex(lineStarts, fence.Pos())
	rawLine := strings.TrimSuffix(lines[openLine], "\r")
	info := ""
	if fence.Info != nil {
		info = string(fence.Info.Segment.Value(source))
	}
	if !isYAMLInfo(info) {
		if lineHasContainerPrefix(rawLine) {
			return nil, []Violation{{Path: rel, Line: openLine + 1, Message: containerFenceMessage}}
		}
		return nil, nil
	}
	parentDocument := fence.Parent() != nil && fence.Parent().Kind() == ast.KindDocument
	atColumnZero := fence.Pos() == lineStarts[openLine]
	if !parentDocument || !atColumnZero {
		message := columnZeroFenceMessage
		if lineHasContainerPrefix(rawLine) {
			message = containerFenceMessage
		}
		return nil, []Violation{{Path: rel, Line: openLine + 1, Message: message}}
	}

	bodyLineCount := fence.Lines().Len()
	if !fenceHasClosingLine(lines, openLine, bodyLineCount) {
		return nil, []Violation{{Path: rel, Line: openLine + 1, Message: "unterminated YAML example"}}
	}

	body := ""
	if bodyLineCount > 0 {
		bodyLines := make([]string, bodyLineCount)
		for index := range bodyLineCount {
			bodyLines[index] = strings.TrimSuffix(lines[openLine+1+index], "\r")
		}
		body = strings.Join(bodyLines, "\n") + "\n"
	}

	schema, unknownSchema, status := findMarker(lines, openLine)
	if status == markerValid {
		return []Example{{
			Path:   rel,
			Line:   openLine + 1,
			Schema: schema,
			Body:   body,
		}}, nil
	}
	message := "YAML example needs a <!-- doc-example: config|secret|yaml --> marker"
	if status == markerUnknown {
		message = fmt.Sprintf("unknown doc-example marker %q", unknownSchema)
	}
	return nil, []Violation{{Path: rel, Line: openLine + 1, Message: message}}
}

// A closed fence leaves its closing line after the parsed body; an unclosed
// top-level fence consumes the rest of the file, leaving only the trailing
// empty element produced by a final newline.
func fenceHasClosingLine(lines []string, openLine, bodyLineCount int) bool {
	closingLine := openLine + bodyLineCount + 1
	return closingLine < len(lines) && lines[closingLine] != ""
}

func lineHasContainerPrefix(line string) bool {
	rest := strings.TrimLeft(line, " \t")
	return strings.HasPrefix(rest, ">") || listMarkerPattern.MatchString(rest)
}

func commentViolations(
	rel string,
	lines []string,
	lineStarts []int,
	fenceLines []bool,
	codeSpans []byteSpan,
) []Violation {
	var violations []Violation
	for index, raw := range lines {
		if fenceLines[index] {
			continue
		}
		line := strings.TrimSuffix(raw, "\r")
		if hasUnclosedHTMLComment(line, lineStarts[index], codeSpans) {
			violations = append(violations, Violation{
				Path:    rel,
				Line:    index + 1,
				Message: unclosedCommentMessage,
			})
		}
	}
	return violations
}

func hasUnclosedHTMLComment(line string, lineStart int, codeSpans []byteSpan) bool {
	offset := 0
	for {
		start := strings.Index(line[offset:], "<!--")
		if start < 0 {
			return false
		}
		open := offset + start
		if inCodeSpan(lineStart+open, codeSpans) {
			offset = open + len("<!--")
			continue
		}
		end := strings.Index(line[open+len("<!--"):], "-->")
		if end < 0 {
			return true
		}
		offset = open + len("<!--") + end + len("-->")
	}
}

func inCodeSpan(offset int, codeSpans []byteSpan) bool {
	for _, span := range codeSpans {
		if offset >= span.start && offset < span.stop {
			return true
		}
	}
	return false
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
