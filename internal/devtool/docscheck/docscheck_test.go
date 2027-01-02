package docscheck

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/docslink"
)

func TestCheckValidFixture(t *testing.T) {
	root := checkFixture(t)
	violations, err := Check(root)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("violations = %+v, want none", violations)
	}
}

func TestCheckAutoLinkHeadingFragment(t *testing.T) {
	root := checkFixture(t)
	appendFixtureFile(t, fixturePath(root, "docs/introduction.md"), "\n## <https://example.com>\n")
	appendFixtureFile(t, fixturePath(root, "docs/introduction.md"), "\n[Example](#httpsexamplecom)\n")
	violations, err := Check(root)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("violations = %+v, want none", violations)
	}
}

func TestCheckViolations(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, root string)
		want   string
	}{
		{
			name: "root docs markdown link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(t, fixturePath(root, "README.md"), "\n[Install](docs/install.md)\n")
			},
			want: "docs link 'docs/install.md' must be a rendered html link (https://inoio.github.io/agents-sandbox/...)",
		},
		{
			name: "root leading-slash docs link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(t, fixturePath(root, "README.md"), "\n[Install](/docs/install.md)\n")
			},
			want: "docs link '/docs/install.md' must be a rendered html link (https://inoio.github.io/agents-sandbox/...)",
		},
		{
			name: "root external link before broken link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "README.md"),
					"\n[External](https://example.com) [Gone](MISSING.md)\n",
				)
			},
			want: "link target 'MISSING.md' does not exist",
		},
		{
			name: "root site index dead fragment",
			mutate: func(t *testing.T, root string) {
				writeFixtureFile(t, fixturePath(root, "docs/index.md"), "# Home\n\n## Start\n")
				appendFixtureFile(t, fixturePath(root, "README.md"), "\n[Missing]("+siteURL("#nope")+")\n")
			},
			want: "fragment 'nope' matches no heading in docs/index.md",
		},
		{
			name: "root broken html link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "README.md"),
					"\n[Missing](https://inoio.github.io/agents-sandbox/nope.html)\n",
				)
			},
			want: "docs html link 'nope.md' does not exist",
		},
		{
			name: "root broken html directory link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "README.md"),
					"\n[Missing](https://inoio.github.io/agents-sandbox/nope/)\n",
				)
			},
			want: "docs html link 'nope/' has no source index page",
		},
		{
			name: "root anchored dead fragment",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "README.md"),
					"\n[Install]("+siteURL("install.html#the-base-image")+")\n",
				)
			},
			want: "fragment 'the-base-image' matches no heading in docs/install.md",
		},
		{
			name: "root jekyll link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "README.md"),
					"\n[Install]({% link install.md %})\n",
				)
			},
			want: "{% link %} tags only work under docs/; use a rendered docs html link",
		},
		{
			name: "root leading slash internal link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(t, fixturePath(root, "README.md"), "\n[Abs](/install.md)\n")
			},
			want: "internal link '/install.md' must be relative (no leading slash)",
		},
		{
			name: "root missing relative link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(t, fixturePath(root, "README.md"), "\n[Gone](MISSING.md)\n")
			},
			want: "link target 'MISSING.md' does not exist",
		},
		{
			name: "root reference link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "README.md"),
					"\n[Commands][ref]\n\n[ref]: https://inoio.github.io/agents-sandbox/nope.html\n",
				)
			},
			want: "docs html link 'nope.md' does not exist",
		},
		{
			name: "docs plain relative link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(t, fixturePath(root, "docs/introduction.md"), "\n[Plain](install.md)\n")
			},
			want: "internal link 'install.md' must use a Jekyll {% link %} tag",
		},
		{
			name: "docs broken jekyll link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(t, fixturePath(root, "docs/introduction.md"), "\n[Missing]({% link nope.md %})\n")
			},
			want: "{% link %} target 'nope.md' does not exist",
		},
		{
			name: "docs titled jekyll link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"\n[Missing]({% link nope.md %} \"Title\")\n",
				)
			},
			want: "{% link %} target 'nope.md' does not exist",
		},
		{
			name: "docs reference jekyll link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"\n[Missing][ref]\n\n[ref]: {% link nope.md %}\n",
				)
			},
			want: "{% link %} target 'nope.md' does not exist",
		},
		{
			name: "docs CRLF reference jekyll link",
			mutate: func(t *testing.T, root string) {
				writeFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"# Introduction\r\n\r\n[Missing][ref]\r\n\r\n[ref]: {% link nope.md %}\r\n",
				)
			},
			want: "{% link %} target 'nope.md' does not exist",
		},
		{
			name: "docs titled reference jekyll link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"\n[Missing][ref]\n\n[ref]: {% link nope.md %} \"Title\"\n",
				)
			},
			want: "{% link %} target 'nope.md' does not exist",
		},
		{
			name: "docs leading-slash jekyll link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(t, fixturePath(root, "docs/introduction.md"), "\n[Bad]({% link /install.md %})\n")
			},
			want: "{% link %} path '/install.md' must be relative (no leading slash)",
		},
		{
			name: "docs cross-page dead fragment",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"\n[Gone]({% link install.md %}#no-such-heading)\n",
				)
			},
			want: "fragment 'no-such-heading' matches no heading in docs/install.md",
		},
		{
			name: "docs in-page dead fragment",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(t, fixturePath(root, "docs/introduction.md"), "\n[Gone](#no-such-heading)\n")
			},
			want: "fragment 'no-such-heading' matches no heading in docs/introduction.md",
		},
		{
			name: "docs rendered html link dead fragment",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"\n[Rendered]("+siteURL("install.html#no-such-heading")+")\n",
				)
			},
			want: "fragment 'no-such-heading' matches no heading in docs/install.md",
		},
		{
			name: "docs rendered html directory index dead fragment",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"\n[Rendered]("+siteURL("configuration/#nope")+")\n",
				)
			},
			want: "fragment 'nope' matches no heading in docs/configuration/index.md",
		},
		{
			name: "docs rendered html missing directory index",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"\n[Rendered](https://inoio.github.io/agents-sandbox/missing/)\n",
				)
			},
			want: "docs html link 'missing/' has no source index page",
		},
		{
			name: "docs rendered html missing page",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"\n[Rendered](https://inoio.github.io/agents-sandbox/missing.html)\n",
				)
			},
			want: "docs html link 'missing.md' does not exist",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := checkFixture(t)
			tc.mutate(t, root)
			violations, err := Check(root)
			if err != nil {
				t.Fatalf("Check() error = %v", err)
			}
			if len(violations) != 1 {
				t.Fatalf("violations = %+v, want 1", violations)
			}
			if violations[0].Message != tc.want {
				t.Fatalf("message = %q, want %q", violations[0].Message, tc.want)
			}
		})
	}
}

func TestCheckResolvesLinks(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, root string)
	}{
		{
			name: "root anchored html link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "README.md"),
					"\n[Install]("+siteURL("install.html#install")+")\n",
				)
			},
		},
		{
			name: "root titled html link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "README.md"),
					"\n[Titled](https://inoio.github.io/agents-sandbox/install.html \"title\")\n",
				)
			},
		},
		{
			name: "root reference angle-bracket link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "README.md"),
					"\n[Install][ref]\n\n[ref]: <"+siteURL("install.html#install")+">\n",
				)
			},
		},
		{
			name: "root same-file anchor and external links",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "README.md"),
					"\n[top](#top) [ext](https://opencode.ai) [mail](mailto:x@example.com)\n",
				)
			},
		},
		{
			name: "root directory index link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "README.md"),
					"\n[Configuration](https://inoio.github.io/agents-sandbox/configuration/)\n",
				)
			},
		},
		{
			name: "docs diagram svg link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"\n![diagram]({% link diagrams/arch.svg %})\n",
				)
			},
		},
		{
			name: "docs diagram puml link",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"\n![diagram]({% link diagrams/arch.puml %})\n",
				)
			},
		},
		{
			name: "docs non-diagram svg link",
			mutate: func(t *testing.T, root string) {
				writeFixtureFile(t, fixturePath(root, "docs/images/logo.svg"), "<svg/>\n")
				appendFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"\n![logo]({% link images/logo.svg %})\n",
				)
			},
		},
		{
			name: "docs diagram fragment ignored",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"\n![diagram]({% link diagrams/arch.svg %}#whatever)\n",
				)
			},
		},
		{
			name: "docs same-page reference fragment",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"\n[Top][here]\n\n[here]: #introduction\n",
				)
			},
		},
		{
			name: "docs jekyll cross-page fragment",
			mutate: func(t *testing.T, root string) {
				appendFixtureFile(
					t,
					fixturePath(root, "docs/introduction.md"),
					"\n[Install section]({% link install.md %}#install)\n",
				)
			},
		},
		{
			name: "root site index link",
			mutate: func(t *testing.T, root string) {
				writeFixtureFile(t, fixturePath(root, "docs/index.md"), "# Home\n\n## Start\n")
				appendFixtureFile(t, fixturePath(root, "README.md"), "\n[Start]("+siteURL("#start")+")\n")
			},
		},
		{
			name: "ignored docs trees",
			mutate: func(t *testing.T, root string) {
				writeFixtureFile(t, fixturePath(root, "docs/_site/note.md"), "[Missing]({% link nope.md %})\n")
				writeFixtureFile(t, fixturePath(root, "docs/vendor/bundle/README.md"), "[Missing](missing.md)\n")
				writeFixtureFile(t, fixturePath(root, "docs/superpowers/plan.md"), "[Missing](missing.md)\n")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := checkFixture(t)
			tc.mutate(t, root)
			violations, err := Check(root)
			if err != nil {
				t.Fatalf("Check() error = %v", err)
			}
			if len(violations) != 0 {
				t.Fatalf("violations = %+v, want none", violations)
			}
		})
	}
}

func TestCheckReportsStableOrder(t *testing.T) {
	root := checkFixture(t)
	appendFixtureFile(t, fixturePath(root, "README.md"), "\n[Gone](MISSING.md)\n")
	appendFixtureFile(t, fixturePath(root, "docs/introduction.md"), "\n[Plain](install.md)\n")
	appendFixtureFile(t, fixturePath(root, "docs/install.md"), "\n[Bad]({% link nope.md %})\n")
	violations, err := Check(root)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	want := []Violation{
		{Path: "README.md", Line: 7, Message: "link target 'MISSING.md' does not exist"},
		{Path: "docs/install.md", Line: 3, Message: "{% link %} target 'nope.md' does not exist"},
		{Path: "docs/introduction.md", Line: 8, Message: "internal link 'install.md' must use a Jekyll {% link %} tag"},
	}
	if !slices.Equal(violations, want) {
		t.Fatalf("violations = %+v, want %+v", violations, want)
	}
}

func TestCheckReportsLinesAfterMultilineJekyllLink(t *testing.T) {
	root := checkFixture(t)
	writeFixtureFile(
		t,
		fixturePath(root, "docs/introduction.md"),
		"# Introduction\n\n[Install](\n{% link install.md %})\n\n[Plain](install.md)\n\nThe harness starts the agent.\n",
	)
	violations, err := Check(root)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	want := []Violation{
		{
			Path:    "docs/introduction.md",
			Line:    6,
			Message: "internal link 'install.md' must use a Jekyll {% link %} tag",
		},
		{
			Path:    "docs/introduction.md",
			Line:    8,
			Message: `terminology: "harness" is internal vocabulary; use "agent"`,
		},
	}
	if !slices.Equal(violations, want) {
		t.Fatalf("violations = %+v, want %+v", violations, want)
	}
}

func TestCheckMissingDocsTree(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, fixturePath(root, "README.md"), "# Root\n")
	violations, err := Check(root)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("violations = %+v, want none", violations)
	}
}

func TestCheckRootReadError(t *testing.T) {
	if _, err := Check(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("Check() error = nil, want read error")
	}
}

func TestCheckSiteLinkMissingIndexPages(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(
		t,
		fixturePath(root, "README.md"),
		"[Index](https://inoio.github.io/agents-sandbox/#start)\n",
	)
	writeFixtureFile(t, fixturePath(root, "CONTRIBUTING.md"), "# Contributing\n")
	violations, err := Check(root)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	want := []Violation{{
		Path:    "README.md",
		Line:    1,
		Message: "docs html link 'https://inoio.github.io/agents-sandbox/#start' has no source index page",
	}}
	if !slices.Equal(violations, want) {
		t.Fatalf("violations = %+v, want %+v", violations, want)
	}
}

func TestCheckReportsReadErrors(t *testing.T) {
	sentinel := errors.New("read failed")
	t.Run("root markdown", func(t *testing.T) {
		root := checkFixture(t)
		stubReadError(t, fixturePath(root, "README.md"), sentinel)
		if _, err := Check(root); !errors.Is(err, sentinel) {
			t.Fatalf("Check() error = %v, want %v", err, sentinel)
		}
	})
	t.Run("docs markdown", func(t *testing.T) {
		root := checkFixture(t)
		stubReadError(t, fixturePath(root, "docs/introduction.md"), sentinel)
		if _, err := Check(root); !errors.Is(err, sentinel) {
			t.Fatalf("Check() error = %v, want %v", err, sentinel)
		}
	})
	t.Run("go source", func(t *testing.T) {
		root := checkFixture(t)
		stubReadError(t, fixturePath(root, "internal/fixture/fixture.go"), sentinel)
		if _, err := Check(root); !errors.Is(err, sentinel) {
			t.Fatalf("Check() error = %v, want %v", err, sentinel)
		}
	})
	t.Run("deferred docs page", func(t *testing.T) {
		root := checkFixture(t)
		writeFixtureFile(t, fixturePath(root, "docs/superpowers/hidden.md"), "# Hidden\n")
		appendFixtureFile(
			t,
			fixturePath(root, "README.md"),
			"\n[Hidden]("+siteURL("superpowers/hidden.html#hidden")+")\n",
		)
		stubReadError(t, fixturePath(root, "docs/superpowers/hidden.md"), sentinel)
		if _, err := Check(root); !errors.Is(err, sentinel) {
			t.Fatalf("Check() error = %v, want %v", err, sentinel)
		}
	})
}

func TestCheckReportsWalkErrors(t *testing.T) {
	sentinel := errors.New("walk failed")
	t.Run("docs tree", func(t *testing.T) {
		root := checkFixture(t)
		previous := walkDirectory
		t.Cleanup(func() { walkDirectory = previous })
		walkDirectory = func(path string, fn fs.WalkDirFunc) error {
			return fn(path, nil, sentinel)
		}
		if _, err := Check(root); !errors.Is(err, sentinel) {
			t.Fatalf("Check() error = %v, want %v", err, sentinel)
		}
	})
	t.Run("go tree", func(t *testing.T) {
		root := checkFixture(t)
		previous := walkDirectory
		t.Cleanup(func() { walkDirectory = previous })
		walkDirectory = func(path string, fn fs.WalkDirFunc) error {
			if filepath.Base(path) == "internal" {
				return fn(path, nil, sentinel)
			}
			return previous(path, fn)
		}
		if _, err := Check(root); !errors.Is(err, sentinel) {
			t.Fatalf("Check() error = %v, want %v", err, sentinel)
		}
	})
}

func TestCheckPropagatesDocsStatError(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, fixturePath(root, "README.md"), "# Root\n")
	if err := os.Symlink("docs", fixturePath(root, "docs")); err != nil {
		t.Fatalf("symlink docs: %v", err)
	}
	if _, err := Check(root); err == nil {
		t.Fatal("Check() error = nil, want docs stat error")
	}
}

func TestCheckerPageCaches(t *testing.T) {
	root := checkFixture(t)
	checker := &checker{
		root:    root,
		docsDir: filepath.Join(root, "docs"),
		pages:   map[string]parsedMarkdown{},
	}
	reads := 0
	previous := readFile
	t.Cleanup(func() { readFile = previous })
	readFile = func(path string) ([]byte, error) {
		reads++
		if reads > 1 {
			return nil, errors.New("unexpected reread")
		}
		return previous(path)
	}
	first, err := checker.page("docs/install.md")
	if err != nil {
		t.Fatalf("page() error = %v", err)
	}
	if _, ok := first.Anchors["install"]; !ok {
		t.Fatalf("first page anchors = %v, want install", first.Anchors)
	}
	if _, err := checker.page("docs/install.md"); err != nil {
		t.Fatalf("second page() error = %v", err)
	}
	if reads != 1 {
		t.Fatalf("readFile calls = %d, want 1", reads)
	}
}

func TestRootMarkdownFiles(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, fixturePath(root, "README.md"), "# Readme\n")
	writeFixtureFile(t, fixturePath(root, "B.md"), "# B\n")
	writeFixtureFile(t, fixturePath(root, "notes.txt"), "notes\n")
	if err := os.MkdirAll(fixturePath(root, "folder.md"), 0o755); err != nil {
		t.Fatalf("mkdir folder.md: %v", err)
	}
	files, err := rootMarkdownFiles(root)
	if err != nil {
		t.Fatalf("rootMarkdownFiles() error = %v", err)
	}
	want := []string{"B.md", "README.md"}
	if !slices.Equal(files, want) {
		t.Fatalf("rootMarkdownFiles() = %+v, want %+v", files, want)
	}
}

func TestDocsMarkdownFiles(t *testing.T) {
	t.Run("filters and sorts markdown files", func(t *testing.T) {
		root := t.TempDir()
		writeFixtureFile(t, fixturePath(root, "docs/page.md"), "# Page\n")
		writeFixtureFile(t, fixturePath(root, "docs/note.txt"), "note\n")
		writeFixtureFile(t, fixturePath(root, "docs/a.md"), "# A\n")
		writeFixtureFile(t, fixturePath(root, "docs/a/nested.md"), "# Nested\n")
		if err := os.Symlink("page.md", fixturePath(root, "docs/link.md")); err != nil {
			t.Fatalf("symlink link.md: %v", err)
		}
		files, err := docsMarkdownFiles(root)
		if err != nil {
			t.Fatalf("docsMarkdownFiles() error = %v", err)
		}
		want := []string{"docs/a.md", "docs/a/nested.md", "docs/page.md"}
		if !slices.Equal(files, want) {
			t.Fatalf("docsMarkdownFiles() = %+v, want %+v", files, want)
		}
	})

	t.Run("propagates walk errors", func(t *testing.T) {
		root := t.TempDir()
		writeFixtureFile(t, fixturePath(root, "docs/page.md"), "# Page\n")
		sentinel := errors.New("walk failed")
		previous := walkDirectory
		t.Cleanup(func() { walkDirectory = previous })
		walkDirectory = func(path string, walk fs.WalkDirFunc) error {
			return walk(path, nil, sentinel)
		}
		files, err := docsMarkdownFiles(root)
		if !errors.Is(err, sentinel) {
			t.Fatalf("docsMarkdownFiles() error = %v, want %v", err, sentinel)
		}
		if files != nil {
			t.Fatalf("docsMarkdownFiles() = %+v, want nil", files)
		}
	})
}

func TestIsRegularFile(t *testing.T) {
	root := t.TempDir()
	file := fixturePath(root, "file.md")
	writeFixtureFile(t, file, "x\n")
	if !isRegularFile(file) {
		t.Fatal("isRegularFile(file) = false, want true")
	}
	if isRegularFile(root) {
		t.Fatal("isRegularFile(directory) = true, want false")
	}
	if isRegularFile(fixturePath(root, "missing.md")) {
		t.Fatal("isRegularFile(missing) = true, want false")
	}
}

func TestDocsMarkdownFilesPropagatesStatError(t *testing.T) {
	root := t.TempDir()
	file := fixturePath(root, "note.txt")
	writeFixtureFile(t, file, "x\n")
	files, err := docsMarkdownFiles(file)
	if err == nil {
		t.Fatal("docsMarkdownFiles() error = nil, want stat error")
	}
	if files != nil {
		t.Fatalf("docsMarkdownFiles() = %+v, want nil", files)
	}
}

func TestCheckDocsPathIsFile(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, fixturePath(root, "README.md"), "# Root\n")
	writeFixtureFile(t, fixturePath(root, "docs"), "not a directory\n")
	violations, err := Check(root)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("violations = %+v, want none", violations)
	}
}

func TestExtractJekyllTarget(t *testing.T) {
	cases := []struct {
		target   string
		wantPath string
		wantRest string
	}{
		{target: "{% link install.md %}", wantPath: "install.md"},
		{target: "{% link install.md %}#install", wantPath: "install.md", wantRest: "install"},
		{target: "{% link install.md", wantPath: "install.md"},
	}
	for _, testCase := range cases {
		path, rest := extractJekyllTarget(testCase.target)
		if path != testCase.wantPath || rest != testCase.wantRest {
			t.Fatalf(
				"extractJekyllTarget(%q) = (%q, %q), want (%q, %q)",
				testCase.target,
				path,
				rest,
				testCase.wantPath,
				testCase.wantRest,
			)
		}
	}
}

func stubReadError(tb testing.TB, unreadable string, sentinel error) {
	tb.Helper()
	previous := readFile
	tb.Cleanup(func() { readFile = previous })
	readFile = func(path string) ([]byte, error) {
		if path == unreadable {
			return nil, sentinel
		}
		return previous(path)
	}
}

func checkFixture(tb testing.TB) string {
	tb.Helper()
	root := tb.TempDir()
	writeFixtureFile(tb, fixturePath(root, "README.md"), `# Root

- [Intro](https://inoio.github.io/agents-sandbox/introduction.html)
- [Configuration](https://inoio.github.io/agents-sandbox/configuration/)
- [Contributing](CONTRIBUTING.md)
`)
	writeFixtureFile(tb, fixturePath(root, "CONTRIBUTING.md"), "")
	writeFixtureFile(tb, fixturePath(root, "docs/introduction.md"), `# Introduction

See [Install]({% link install.md %}) and [Launcher]({% link configuration/launcher.md %}).

- [top](#introduction)
- [Install section]({% link install.md %}#install)
`)
	writeFixtureFile(tb, fixturePath(root, "docs/install.md"), "# Install\n")
	writeFixtureFile(tb, fixturePath(root, "docs/configuration/index.md"), "# Configuration\n")
	writeFixtureFile(tb, fixturePath(root, "docs/configuration/launcher.md"), "# Launcher\n")
	writeFixtureFile(tb, fixturePath(root, "docs/diagrams/arch.puml"), "@startuml\n@enduml\n")
	writeFixtureFile(tb, fixturePath(root, "internal/fixture/fixture.go"), checkFixtureGo)
	writeFixtureFile(tb, fixturePath(root, "docs/troubleshooting.md"), "# Troubleshooting\n\n## Docker not running\n")
	return root
}

func siteURL(path string) string {
	return docslink.BaseURL + "/" + path
}

func fixturePath(root, rel string) string {
	return filepath.Join(root, filepath.FromSlash(rel))
}

func writeFixtureFile(tb testing.TB, path, content string) {
	tb.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		tb.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		tb.Fatalf("write %s: %v", path, err)
	}
}

func appendFixtureFile(tb testing.TB, path, content string) {
	tb.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		tb.Fatalf("open %s: %v", path, err)
	}
	if _, err := file.WriteString(content); err != nil {
		tb.Fatalf("append %s: %v", path, err)
	}
	if err := file.Close(); err != nil {
		tb.Fatalf("close %s: %v", path, err)
	}
}

func TestViolationString(t *testing.T) {
	got := Violation{Path: "docs/install.md", Line: 4, Message: "bad"}.String()
	if got != "docs/install.md:4: bad" {
		t.Fatalf("String() = %q", got)
	}
	if !strings.Contains(got, "docs/install.md") {
		t.Fatalf("String() = %q", got)
	}
}
