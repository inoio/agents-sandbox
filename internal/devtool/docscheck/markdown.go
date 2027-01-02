package docscheck

import (
	"regexp"
	"slices"
	"sort"
	"strconv"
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
	frontMatterFencePattern = regexp.MustCompile(`^---[ \t]*$`)
	jekyllLinkPattern       = regexp.MustCompile(
		`\]\((\s*)(\{% link [^}]*\}[^)\s]*)(\s+(?:"[^"]*"|'[^']*'|\([^)]*\)))?(\s*)\)`,
	)
	jekyllReferencePattern = regexp.MustCompile(
		`(?m)(^[ \t]{0,3}\[[^\]]+\]:[ \t]*)(\{% link [^}]*\}[^\s]*)([ \t]+(?:"[^"]*"|'[^']*'|\([^)]*\)))?[ \t]*(\r?)$`,
	)
	declaredHeadingIDPattern = regexp.MustCompile(`\{[ \t]*#([^}]*)\}[ \t]*$`)
	htmlAnchorPattern        = regexp.MustCompile(`<[a-zA-Z][^>]*[ \t]id="([^"]+)"`)
)

func parseMarkdown(content string) parsedMarkdown {
	source := []byte(rewriteJekyllLinks(blankFrontMatter(content)))
	document := goldmark.DefaultParser().Parse(text.NewReader(source))
	parser := &markdownParser{
		source:     source,
		lineStarts: lineStarts(source),
		links:      nil,
		anchors:    map[string]struct{}{},
		usedSlugs:  map[string]int{},
		visible:    map[int]*strings.Builder{},
	}
	parser.walk(document)
	return parsedMarkdown{
		Links:        parser.links,
		Anchors:      parser.anchors,
		VisibleLines: parser.visibleLines(),
	}
}

type markdownParser struct {
	source     []byte
	lineStarts []int
	links      []markdownLink
	anchors    map[string]struct{}
	usedSlugs  map[string]int
	visible    map[int]*strings.Builder
}

func (p *markdownParser) walk(document ast.Node) {
	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			// gomutants:disable-next-line RETURN_ZERO reason="goldmark treats every status other than WalkStop and WalkSkipChildren as continue, so zero behaves as WalkContinue"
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
		case *ast.Heading:
			p.addHeadingAnchor(nodeText(n, p.source))
		case *ast.RawHTML:
			for index := range n.Segments.Len() {
				segment := n.Segments.At(index)
				p.collectHTMLAnchors(string(segment.Value(p.source)))
			}
		case *ast.HTMLBlock:
			p.collectHTMLBlockAnchors(n)
		case *ast.CodeSpan, *ast.FencedCodeBlock, *ast.CodeBlock:
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			p.appendLineText(p.lineOf(n.Segment.Start), string(n.Segment.Value(p.source)))
		}
		// gomutants:disable-next-line RETURN_ZERO reason="goldmark treats every status other than WalkStop and WalkSkipChildren as continue, so zero behaves as WalkContinue"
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
		slug = slug + "-" + strconv.Itoa(count)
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
	// gomutants:disable-next-line INTEGER_INCREMENT reason="regexp treats every negative FindAll limit as all matches, so -2 matches -1"
	for _, match := range htmlAnchorPattern.FindAllStringSubmatch(rawHTML, -1) {
		p.anchors[match[1]] = struct{}{}
	}
}

func (p *markdownParser) appendLineText(line int, value string) {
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
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY,INTEGER_INCREMENT reason="lineStarts starts at 0, so offset 0 falls through sort.Search to line 1 exactly as the early return does"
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

func blankFrontMatter(content string) string {
	firstLine, nextOffset := readLine(content, 0)
	if !isFrontMatterFence(firstLine) {
		return content
	}
	end := len(content)
	// readLine advances offset to len(content), so the scan ends at EOF without re-reading an empty tail.
	for offset := nextOffset; offset != len(content); {
		line, following := readLine(content, offset)
		if isFrontMatterFence(line) {
			end = following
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

func isFrontMatterFence(line string) bool {
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimSuffix(line, "\r")
	return frontMatterFencePattern.MatchString(line)
}

func readLine(content string, offset int) (string, int) {
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="at offset == len(content), slicing yields an empty line with no newline and returns offset == len(content), identical to the guard"
	if offset >= len(content) {
		return "", offset
	}
	if newline := strings.IndexByte(content[offset:], '\n'); newline >= 0 {
		return content[offset : offset+newline+1], offset + newline + 1
	}
	return content[offset:], len(content)
}

func nodeText(node ast.Node, source []byte) string {
	if link, ok := node.(*ast.AutoLink); ok {
		return string(link.Label(source))
	}
	var builder strings.Builder
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		if text, ok := child.(*ast.Text); ok {
			builder.Write(text.Segment.Value(source))
		} else {
			builder.WriteString(nodeText(child, source))
		}
		if lineBreak, ok := child.(interface{ SoftLineBreak() bool }); ok && lineBreak.SoftLineBreak() {
			builder.WriteByte('\n')
		}
	}
	return builder.String()
}

func rewriteJekyllLinks(content string) string {
	content = jekyllLinkPattern.ReplaceAllString(content, "]($1<$2>$3$4)")
	return jekyllReferencePattern.ReplaceAllString(content, "$1<$2>$3$4")
}
