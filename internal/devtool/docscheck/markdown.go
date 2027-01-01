package docscheck

import (
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

type markdownLink struct {
	Line   int
	Target string
}

type lineText struct {
	Line int
	Text string
}

type parsedMarkdown struct {
	Links        []markdownLink
	Anchors      map[string]struct{}
	VisibleLines []lineText
}

var (
	frontMatterFencePattern  = regexp.MustCompile(`^---[ \t]*$`)
	jekyllLinkPattern        = regexp.MustCompile(`\]\(\s*(\{% link [^}]*\}[^)\s]*)\s*\)`)
	declaredHeadingIDPattern = regexp.MustCompile(`\{[ \t]*#([^}]*)\}[ \t]*$`)
	htmlAnchorPattern        = regexp.MustCompile(`<[a-zA-Z][^>]*[ \t]id="([^"]+)"`)
)

func parseMarkdown(content string) parsedMarkdown {
	source := []byte(rewriteJekyllLinks(blankFrontMatter(content)))
	document := goldmark.DefaultParser().Parse(text.NewReader(source))
	parser := &markdownParser{
		source:      source,
		lineStarts:  lineStarts(source),
		links:       nil,
		anchors:     map[string]struct{}{},
		usedSlugs:   map[string]int{},
		visible:     map[int]*strings.Builder{},
		currentLine: 1,
	}
	parser.walk(document)
	return parsedMarkdown{
		Links:        parser.links,
		Anchors:      parser.anchors,
		VisibleLines: parser.visibleLines(),
	}
}

type markdownParser struct {
	source      []byte
	lineStarts  []int
	links       []markdownLink
	anchors     map[string]struct{}
	usedSlugs   map[string]int
	visible     map[int]*strings.Builder
	currentLine int
}

func (p *markdownParser) walk(document ast.Node) {
	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := node.(type) {
		case *ast.Link:
			p.links = append(p.links, markdownLink{Line: p.lineOf(n.Pos()), Target: string(n.Destination)})
		case *ast.Image:
			p.links = append(p.links, markdownLink{Line: p.lineOf(n.Pos()), Target: string(n.Destination)})
		case *ast.AutoLink:
			target := string(n.URL(p.source))
			if n.AutoLinkType == ast.AutoLinkEmail {
				target = "mailto:" + target
			}
			p.links = append(p.links, markdownLink{Line: p.lineOf(n.Pos()), Target: target})
			return ast.WalkSkipChildren, nil
		case *ast.Heading:
			p.addHeadingAnchor(nodeText(n, p.source))
		case *ast.RawHTML:
			for index := range n.Segments.Len() {
				segment := n.Segments.At(index)
				p.collectHTMLAnchors(string(segment.Value(p.source)))
			}
			return ast.WalkSkipChildren, nil
		case *ast.HTMLBlock:
			p.collectHTMLBlockAnchors(n)
			return ast.WalkSkipChildren, nil
		case *ast.CodeSpan, *ast.FencedCodeBlock, *ast.CodeBlock:
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			p.appendText(n.Segment.Start, string(n.Segment.Value(p.source)))
		case *ast.String:
			p.appendLineText(p.currentLine, string(n.Value))
		}
		return ast.WalkContinue, nil
	})
}

func (p *markdownParser) addHeadingAnchor(headingText string) {
	if match := declaredHeadingIDPattern.FindStringSubmatch(headingText); match != nil {
		if match[1] != "" {
			p.anchors[match[1]] = struct{}{}
		}
		return
	}
	slug := slugifyHeading(headingText)
	if count, exists := p.usedSlugs[slug]; exists {
		count++
		p.usedSlugs[slug] = count
		slug = slug + "-" + itoa(count)
	} else {
		p.usedSlugs[slug] = 0
	}
	if slug != "" {
		p.anchors[slug] = struct{}{}
	}
}

func (p *markdownParser) collectHTMLBlockAnchors(block *ast.HTMLBlock) {
	for index := range block.Lines().Len() {
		segment := block.Lines().At(index)
		p.collectHTMLAnchors(string(segment.Value(p.source)))
	}
	if block.HasClosure() {
		p.collectHTMLAnchors(string(block.ClosureLine.Value(p.source)))
	}
}

func (p *markdownParser) collectHTMLAnchors(rawHTML string) {
	for _, match := range htmlAnchorPattern.FindAllStringSubmatch(rawHTML, -1) {
		if match[1] != "" {
			p.anchors[match[1]] = struct{}{}
		}
	}
}

func (p *markdownParser) appendText(offset int, value string) {
	line := p.lineOf(offset)
	start := 0
	for index := range len(value) {
		if value[index] != '\n' {
			continue
		}
		p.appendLineText(line, value[start:index])
		line++
		start = index + 1
	}
	if start < len(value) {
		p.appendLineText(line, value[start:])
	}
	p.currentLine = line
}

func (p *markdownParser) appendLineText(line int, value string) {
	if value == "" {
		return
	}
	builder := p.visible[line]
	if builder == nil {
		builder = &strings.Builder{}
		p.visible[line] = builder
	}
	builder.WriteString(value)
}

func (p *markdownParser) visibleLines() []lineText {
	lines := make([]int, 0, len(p.visible))
	for line := range p.visible {
		lines = append(lines, line)
	}
	slices.Sort(lines)
	result := make([]lineText, 0, len(lines))
	for _, line := range lines {
		text := p.visible[line].String()
		if strings.TrimSpace(text) == "" {
			continue
		}
		result = append(result, lineText{Line: line, Text: text})
	}
	return result
}

func (p *markdownParser) lineOf(offset int) int {
	if offset < 0 {
		return 1
	}
	return sort.Search(len(p.lineStarts), func(index int) bool {
		return p.lineStarts[index] > offset
	})
}

func lineStarts(source []byte) []int {
	starts := []int{0}
	for index, value := range source {
		if value == '\n' {
			starts = append(starts, index+1)
		}
	}
	return starts
}

func slugifyHeading(headingText string) string {
	var builder strings.Builder
	for _, character := range headingText {
		switch {
		case character >= 'A' && character <= 'Z':
			builder.WriteRune(character + ('a' - 'A'))
		case character >= 'a' && character <= 'z',
			character >= '0' && character <= '9',
			character == '_',
			character == '-':
			builder.WriteRune(character)
		case character == ' ' || character == '\t':
			builder.WriteByte('-')
		}
	}
	return builder.String()
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	var digits [20]byte
	position := len(digits)
	for value > 0 {
		position--
		digits[position] = byte('0' + value%10)
		value /= 10
	}
	return string(digits[position:])
}

func blankFrontMatter(content string) string {
	firstLine, nextOffset := readLine(content, 0)
	if !frontMatterFencePattern.MatchString(strings.TrimSuffix(firstLine, "\n")) {
		return content
	}
	end := len(content)
	for offset := nextOffset; offset < len(content); {
		line, following := readLine(content, offset)
		if frontMatterFencePattern.MatchString(strings.TrimSuffix(line, "\n")) {
			end = following
			break
		}
		if following == offset {
			break
		}
		offset = following
	}
	blanked := []byte(content)
	for index := range end {
		if blanked[index] != '\n' {
			blanked[index] = ' '
		}
	}
	return string(blanked)
}

func readLine(content string, offset int) (string, int) {
	if offset >= len(content) {
		return "", offset
	}
	if newline := strings.IndexByte(content[offset:], '\n'); newline >= 0 {
		return content[offset : offset+newline+1], offset + newline + 1
	}
	return content[offset:], len(content)
}

func nodeText(node ast.Node, source []byte) string {
	var builder strings.Builder
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		switch typed := child.(type) {
		case *ast.Text:
			builder.Write(typed.Segment.Value(source))
		case *ast.String:
			builder.Write(typed.Value)
		default:
			builder.WriteString(nodeText(child, source))
		}
		if lineBreak, ok := child.(interface{ SoftLineBreak() bool }); ok && lineBreak.SoftLineBreak() {
			builder.WriteByte('\n')
		}
	}
	return builder.String()
}

func rewriteJekyllLinks(content string) string {
	return jekyllLinkPattern.ReplaceAllString(content, "](<$1>)")
}
