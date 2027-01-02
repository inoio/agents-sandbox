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

	t.Run("titled inline and reference jekyll links", func(t *testing.T) {
		content := strings.Join([]string{
			`[titled]({% link install.md %} "Title")`,
			"",
			"[single]({% link install.md %}#install 'Title')",
			"",
			"[paren]({% link install.md %} (Title))",
			"",
			"[ref][def] and [def]",
			"",
			"[def]: {% link gone.md %}",
			"",
			"[titled ref][titled]",
			"",
			`[titled]: {% link gone.md %}#install "Title"`,
			"",
		}, "\n")
		got := parseMarkdown(content)
		want := []markdownLink{
			{Line: 1, Target: "{% link install.md %}"},
			{Line: 3, Target: "{% link install.md %}#install"},
			{Line: 5, Target: "{% link install.md %}"},
			{Line: 7, Target: "{% link gone.md %}"},
			{Line: 7, Target: "{% link gone.md %}"},
			{Line: 11, Target: "{% link gone.md %}#install"},
		}
		if !slices.Equal(got.Links, want) {
			t.Fatalf("links = %+v, want %+v", got.Links, want)
		}
	})

	t.Run("unused definition is not a link", func(t *testing.T) {
		content := "[ref]: target.md\n\n[jekyll]: {% link gone.md %}\n"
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

	t.Run("multiline jekyll link preserves following line numbers", func(t *testing.T) {
		content := "[install](\n{% link install.md %})\n\n[gone](missing.md)\n"
		got := parseMarkdown(content)
		want := []markdownLink{
			{Line: 1, Target: "{% link install.md %}"},
			{Line: 4, Target: "missing.md"},
		}
		if !slices.Equal(got.Links, want) {
			t.Fatalf("links = %+v, want %+v", got.Links, want)
		}
	})
}

func TestParseMarkdownCRLFFrontMatter(t *testing.T) {
	content := "---\r\ntitle: harness\r\n---\r\n\r\n# Title\r\n\r\n[Install]({% link install.md %})\r\n"
	got := parseMarkdown(content)
	wantVisible := []lineText{
		{Line: 5, Text: "Title"},
		{Line: 7, Text: "Install"},
	}
	if !slices.Equal(got.VisibleLines, wantVisible) {
		t.Fatalf("visible lines = %+v, want %+v", got.VisibleLines, wantVisible)
	}
	wantLinks := []markdownLink{{Line: 7, Target: "{% link install.md %}"}}
	if !slices.Equal(got.Links, wantLinks) {
		t.Fatalf("links = %+v, want %+v", got.Links, wantLinks)
	}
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

	t.Run("empty declared id is ignored", func(t *testing.T) {
		got := parseMarkdown("## Title {#}\n")
		if len(got.Anchors) != 0 {
			t.Fatalf("anchors = %v, want none", got.Anchors)
		}
	})

	t.Run("autolink heading slug", func(t *testing.T) {
		got := parseMarkdown("## <https://example.com>\n")
		want := map[string]struct{}{"httpsexamplecom": {}}
		if !maps.Equal(got.Anchors, want) {
			t.Fatalf("anchors = %v, want %v", got.Anchors, want)
		}
	})

	t.Run("html block anchors lines and closure", func(t *testing.T) {
		content := "<script>\n<a id=\"script-anchor\"></a>\n<a id=\"closure-anchor\"></a></script>\n\n<div>\n<a id=\"div-anchor\"></a>\n</div>\n"
		got := parseMarkdown(content)
		for _, anchor := range []string{"script-anchor", "closure-anchor", "div-anchor"} {
			if _, ok := got.Anchors[anchor]; !ok {
				t.Fatalf("anchors = %v, want %s", slices.Sorted(maps.Keys(got.Anchors)), anchor)
			}
		}
	})
}

func TestCollectHTMLAnchors(t *testing.T) {
	parser := &markdownParser{anchors: map[string]struct{}{}}
	parser.collectHTMLAnchors(`<a id="one"></a><a id="two"></a>`)
	want := map[string]struct{}{"one": {}, "two": {}}
	if !maps.Equal(parser.anchors, want) {
		t.Fatalf("anchors = %v, want %v", maps.Keys(parser.anchors), maps.Keys(want))
	}
}

func TestMarkdownParserVisibleLinesSkipsBlankLines(t *testing.T) {
	parser := &markdownParser{visible: map[int]*strings.Builder{}}
	parser.appendLineText(4, "keep")
	parser.appendLineText(1, "   ")
	got := parser.visibleLines()
	want := []lineText{{Line: 4, Text: "keep"}}
	if !slices.Equal(got, want) {
		t.Fatalf("visible lines = %+v, want %+v", got, want)
	}
}

func TestLineStarts(t *testing.T) {
	cases := []struct {
		name   string
		source string
		want   []int
	}{
		{name: "two newlines", source: "a\nb\n", want: []int{0, 2, 4}},
		{name: "no newline", source: "abc", want: []int{0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := lineStarts([]byte(tc.source))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("lineStarts(%q) = %+v, want %+v", tc.source, got, tc.want)
			}
		})
	}
}

func TestSlugifyHeading(t *testing.T) {
	cases := []struct {
		heading string
		want    string
	}{
		{heading: "A", want: "a"},
		{heading: "Z", want: "z"},
		{heading: "a{b", want: "ab"},
		{heading: "0", want: "0"},
		{heading: "9", want: "9"},
		{heading: "a\tb", want: "a-b"},
		{heading: "Foo_bar-baz", want: "foo_bar-baz"},
	}
	for _, tc := range cases {
		if got := slugifyHeading(tc.heading); got != tc.want {
			t.Fatalf("slugifyHeading(%q) = %q, want %q", tc.heading, got, tc.want)
		}
	}
}

func TestBlankFrontMatter(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "lf",
			content: "---\ntitle: harness\n---\n# Title\n",
			want:    "   \n              \n   \n# Title\n",
		},
		{
			name:    "crlf",
			content: "---\r\ntitle: harness\r\n---\r\n# Title\r\n",
			want:    "    \n               \n    \n# Title\r\n",
		},
		{
			name:    "no front matter",
			content: "# Title\n",
			want:    "# Title\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := blankFrontMatter(tc.content); got != tc.want {
				t.Fatalf("blankFrontMatter() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReadLine(t *testing.T) {
	cases := []struct {
		name          string
		content       string
		offset        int
		wantLine      string
		wantFollowing int
	}{
		{name: "line with newline", content: "a\nb\n", offset: 0, wantLine: "a\n", wantFollowing: 2},
		{name: "second line", content: "a\nb\n", offset: 2, wantLine: "b\n", wantFollowing: 4},
		{name: "leading newline", content: "\nrest", offset: 0, wantLine: "\n", wantFollowing: 1},
		{name: "last line without newline", content: "a\nb", offset: 0, wantLine: "a\n", wantFollowing: 2},
		{name: "remaining line without newline", content: "abc", offset: 1, wantLine: "bc", wantFollowing: 3},
		{name: "at end", content: "abc", offset: 3, wantLine: "", wantFollowing: 3},
		{name: "past end", content: "abc", offset: 5, wantLine: "", wantFollowing: 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			line, following := readLine(tc.content, tc.offset)
			if line != tc.wantLine || following != tc.wantFollowing {
				t.Fatalf(
					"readLine(%q, %d) = (%q, %d), want (%q, %d)",
					tc.content,
					tc.offset,
					line,
					following,
					tc.wantLine,
					tc.wantFollowing,
				)
			}
		})
	}
}

func TestRewriteJekyllLinksPreservesCRLF(t *testing.T) {
	content := "[ref]: {% link install.md %}\r\n"
	got := rewriteJekyllLinks(content)
	want := "[ref]: <{% link install.md %}>\r\n"
	if got != want {
		t.Fatalf("rewriteJekyllLinks() = %q, want %q", got, want)
	}
}

func TestNodeTextAutoLink(t *testing.T) {
	source := []byte("## <https://example.com>\n")
	document := goldmark.DefaultParser().Parse(text.NewReader(source))
	heading := document.FirstChild()
	if got := nodeText(heading, source); got != "https://example.com" {
		t.Fatalf("nodeText() = %q, want %q", got, "https://example.com")
	}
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
