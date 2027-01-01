package docscheck

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/text"
)

func TestParseMarkdownLinks(t *testing.T) {
	t.Run("inline, image, title, angle, paren, jekyll, references", func(t *testing.T) {
		content := strings.Join([]string{
			"# Title",
			"",
			"[text](url) and ![alt](img.png)",
			"",
			`[titled](page.md "title")`,
			"",
			"[angle](<a b.md>)",
			"",
			"[paren](foo(1).md)",
			"",
			"[install]({% link install.md %})",
			"",
			"[sec]({% link install.md %}#install)",
			"",
			"[full][ref] and [ref]",
			"",
			"[ref]: target.md",
			"",
		}, "\n")
		got := parseMarkdown(content)
		want := []markdownLink{
			{Line: 3, Target: "url"},
			{Line: 3, Target: "img.png"},
			{Line: 5, Target: "page.md"},
			{Line: 7, Target: "a b.md"},
			{Line: 9, Target: "foo(1).md"},
			{Line: 11, Target: "{% link install.md %}"},
			{Line: 13, Target: "{% link install.md %}#install"},
			{Line: 15, Target: "target.md"},
			{Line: 15, Target: "target.md"},
		}
		if !slices.Equal(got.Links, want) {
			t.Fatalf("links = %+v, want %+v", got.Links, want)
		}
	})

	t.Run("unused definition is not a link", func(t *testing.T) {
		content := "[ref]: target.md\n"
		got := parseMarkdown(content)
		if len(got.Links) != 0 {
			t.Fatalf("links = %+v, want none", got.Links)
		}
	})

	t.Run("code blocks and spans are ignored", func(t *testing.T) {
		content := strings.Join([]string{
			"```md",
			"[fenced](fenced.md)",
			"```",
			"",
			"    [indented](indented.md)",
			"",
			"`[span](span.md)`",
			"",
			"~~~~",
			"[tilde](tilde.md)",
			"~~~~",
			"",
		}, "\n")
		got := parseMarkdown(content)
		if len(got.Links) != 0 {
			t.Fatalf("links = %+v, want none", got.Links)
		}
	})

	t.Run("email autolink is mailto", func(t *testing.T) {
		got := parseMarkdown("Mail <opensource@inoio.de>.\n")
		want := []markdownLink{{Line: 1, Target: "mailto:opensource@inoio.de"}}
		if !slices.Equal(got.Links, want) {
			t.Fatalf("links = %+v, want %+v", got.Links, want)
		}
	})

	t.Run("multiline link reports opening line", func(t *testing.T) {
		content := "Intro\n\n[multi\nline](dest.md)\n"
		got := parseMarkdown(content)
		want := []markdownLink{{Line: 3, Target: "dest.md"}}
		if !slices.Equal(got.Links, want) {
			t.Fatalf("links = %+v, want %+v", got.Links, want)
		}
	})
}

func TestParseMarkdownHeadingsAndAnchors(t *testing.T) {
	t.Run("slugs, duplicates, declared ids, html anchors", func(t *testing.T) {
		content := strings.Join([]string{
			"---",
			"title: Example",
			"# frontmatter-heading",
			"---",
			"",
			"# Plain",
			"",
			"## `agents-sandbox doctor` fails",
			"",
			"## **Bold** x",
			"",
			"## [Foo][dest] bar",
			"",
			"## Foo",
			"",
			"## Foo",
			"",
			"## Foo",
			"",
			"## Declared {#bar}",
			"",
			"## -foo bar",
			"",
			"## 1. Turn off host-config fallback",
			"",
			"## foo_bar baz",
			"",
			"###### Six",
			"",
			"####### Seven",
			"",
			`<a id="docker-not-running"></a>`,
			"",
			"```html",
			`<a id="ghost"></a>`,
			"```",
			"",
			"[dest]: https://example.invalid",
			"",
		}, "\n")
		got := parseMarkdown(content)
		want := map[string]struct{}{
			"plain":                           {},
			"agents-sandbox-doctor-fails":     {},
			"bold-x":                          {},
			"foo-bar":                         {},
			"foo":                             {},
			"foo-1":                           {},
			"foo-2":                           {},
			"bar":                             {},
			"-foo-bar":                        {},
			"1-turn-off-host-config-fallback": {},
			"foo_bar-baz":                     {},
			"six":                             {},
			"docker-not-running":              {},
		}
		if !maps.Equal(got.Anchors, want) {
			t.Fatalf("anchors = %v, want %v", slices.Sorted(maps.Keys(got.Anchors)), slices.Sorted(maps.Keys(want)))
		}
	})

	t.Run("declared id does not consume derived slug", func(t *testing.T) {
		content := "## Foo {#bar}\n\n## Foo\n"
		got := parseMarkdown(content)
		want := map[string]struct{}{"bar": {}, "foo": {}}
		if !maps.Equal(got.Anchors, want) {
			t.Fatalf("anchors = %v, want %v", got.Anchors, want)
		}
	})

	t.Run("empty slug duplicate gets suffix", func(t *testing.T) {
		content := "## !!!\n\n## ???\n"
		got := parseMarkdown(content)
		want := map[string]struct{}{"-1": {}}
		if !maps.Equal(got.Anchors, want) {
			t.Fatalf("anchors = %v, want %v", got.Anchors, want)
		}
	})

	t.Run("html block anchors lines and closure", func(t *testing.T) {
		content := "<script>\n<a id=\"script-anchor\"></a>\n</script>\n\n<div>\n<a id=\"div-anchor\"></a>\n</div>\n"
		got := parseMarkdown(content)
		for _, anchor := range []string{"script-anchor", "div-anchor"} {
			if _, ok := got.Anchors[anchor]; !ok {
				t.Fatalf("anchors = %v, want %s", slices.Sorted(maps.Keys(got.Anchors)), anchor)
			}
		}
	})
}

func TestNodeTextJoinsSoftLineBreaks(t *testing.T) {
	source := []byte("line one\nline two\n===\n")
	document := goldmark.DefaultParser().Parse(text.NewReader(source))
	heading := document.FirstChild()
	if got := nodeText(heading, source); got != "line one\nline two" {
		t.Fatalf("nodeText() = %q, want %q", got, "line one\nline two")
	}
}

func TestLineOfNegativeOffset(t *testing.T) {
	parser := &markdownParser{lineStarts: []int{0, 5}}
	if got := parser.lineOf(-1); got != 1 {
		t.Fatalf("lineOf(-1) = %d, want 1", got)
	}
}

func TestParseMarkdownWithoutTrailingNewline(t *testing.T) {
	got := parseMarkdown("no trailing newline")
	want := []lineText{{Line: 1, Text: "no trailing newline"}}
	if !slices.Equal(got.VisibleLines, want) {
		t.Fatalf("visible lines = %+v, want %+v", got.VisibleLines, want)
	}
}

func TestParseMarkdownVisibleLines(t *testing.T) {
	content := strings.Join([]string{
		"---",
		"title: Example",
		"---",
		"",
		"# Title",
		"",
		"Plain **bold** and [label](missing.md) text.",
		"",
		"Use `code span` here and <a id=\"x\">html</a> markup and <https://example.com/path>.",
		"",
		"```text",
		"fenced harness",
		"```",
		"",
		"~~~~text",
		"tilde fence",
		"~~~~",
		"",
		"````markdown",
		"```console",
		"nested",
		"```",
		"````",
		"",
		"    indented code",
		"",
		"Last `cut` line.",
		"",
	}, "\n")
	got := parseMarkdown(content)
	want := []lineText{
		{Line: 5, Text: "Title"},
		{Line: 7, Text: "Plain bold and label text."},
		{Line: 9, Text: "Use  here and html markup and ."},
		{Line: 27, Text: "Last  line."},
	}
	if !slices.Equal(got.VisibleLines, want) {
		t.Fatalf("visible lines = %+v, want %+v", got.VisibleLines, want)
	}
}
