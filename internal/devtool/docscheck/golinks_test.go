package docscheck

import (
	"strings"
	"testing"
)

func TestParseGoDocTargets(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    []goDocTarget
	}{
		{
			name:    "qualified and unqualified calls",
			content: "package fixture\n\nvar _ = docslink.SectionURL(\"troubleshooting\", \"a\")\nvar _ = SectionURL(\"install\", \"b\")\n",
			want: []goDocTarget{
				{Line: 3, Page: "troubleshooting", Anchor: "a"},
				{Line: 4, Page: "install", Anchor: "b"},
			},
		},
		{
			name:    "mySectionURL ignored",
			content: "package fixture\n\nvar _ = mySectionURL(\"troubleshooting\", \"dead\")\n",
		},
		{
			name: "multiline and same-line calls",
			content: "package fixture\n\nvar _ = docslink.SectionURL(\n\t\"troubleshooting\",\n\t\"a\",\n)\n" +
				"var _ = []string{docslink.SectionURL(\"install\", \"b\"), SectionURL(\"troubleshooting\", \"c\")}\n",
			want: []goDocTarget{
				{Line: 3, Page: "troubleshooting", Anchor: "a"},
				{Line: 7, Page: "install", Anchor: "b"},
				{Line: 7, Page: "troubleshooting", Anchor: "c"},
			},
		},
		{
			name: "invalid arguments ignored",
			content: "package fixture\n\n" +
				"var _ = SectionURL(\"install\")\n" +
				"var _ = SectionURL(\"install\", \"a\", \"extra\")\n" +
				"var _ = SectionURL(\"in\"+\"stall\", \"a\")\n" +
				"var _ = SectionURL(page, \"a\")\n" +
				"var _ = SectionURL(\"bad page\", \"a\")\n" +
				"var _ = SectionURL(\"install\", \"bad/anchor\")\n",
		},
		{
			name: "non-identifier callees ignored",
			content: "package fixture\n\n" +
				"var _ = func(page, anchor string) string { return page }(\"install\", \"a\")\n" +
				"var _ = (SectionURL)(\"install\", \"b\")\n",
		},
		{
			name:    "raw and interpreted literal values",
			content: "package fixture\n\nvar _ = SectionURL(`troubleshooting`, `a`)\nvar _ = SectionURL(\"install\", \"b\")\n",
			want: []goDocTarget{
				{Line: 3, Page: "troubleshooting", Anchor: "a"},
				{Line: 4, Page: "install", Anchor: "b"},
			},
		},
		{
			name: "commented calls and urls ignored",
			content: "package fixture\n\n// var _ = SectionURL(\"troubleshooting\", \"dead\")\n" +
				"// const literal = \"" + siteURL("troubleshooting.html#dead") + "\"\n" +
				"var _ = 1 // SectionURL(\"install\", \"dead\")\n",
		},
		{
			name: "literal urls",
			content: "package fixture\n\n" +
				"const a = \"" + siteURL("troubleshooting.html#one") + "\"\n" +
				"const raw = `" + siteURL("install.html#two") + "`\n" +
				"var _ = []string{\"" + siteURL("troubleshooting.html#three") + "\", \"" + siteURL("troubleshooting.html#four") + "\"}\n",
			want: []goDocTarget{
				{Line: 3, Page: "troubleshooting", Anchor: "one"},
				{Line: 4, Page: "install", Anchor: "two"},
				{Line: 5, Page: "troubleshooting", Anchor: "four"},
				{Line: 5, Page: "troubleshooting", Anchor: "three"},
			},
		},
		{
			name: "multiline raw string line offset",
			content: "package fixture\n\nconst raw = `line one\nline two " + siteURL(
				"troubleshooting.html#later",
			) + "`\n",
			want: []goDocTarget{
				{Line: 4, Page: "troubleshooting", Anchor: "later"},
			},
		},
		{
			name: "sorted by line page anchor",
			content: "package fixture\n\nvar _ = []string{SectionURL(\"z\", \"b\"), SectionURL(\"a\", \"c\"), SectionURL(\"a\", \"a\")}\n" +
				"var _ = SectionURL(\"b\", \"a\")\n",
			want: []goDocTarget{
				{Line: 3, Page: "a", Anchor: "a"},
				{Line: 3, Page: "a", Anchor: "c"},
				{Line: 3, Page: "z", Anchor: "b"},
				{Line: 4, Page: "b", Anchor: "a"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseGoDocTargets("internal/fixture/fixture.go", tc.content)
			if err != nil {
				t.Fatalf("parseGoDocTargets() error = %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("targets = %+v, want %+v", got, tc.want)
			}
			for index := range got {
				if got[index] != tc.want[index] {
					t.Fatalf("targets = %+v, want %+v", got, tc.want)
				}
			}
		})
	}
}

func TestParseGoDocTargetsParseError(t *testing.T) {
	_, err := parseGoDocTargets("internal/fixture/bad.go", "package fixture\n\nfunc broken(\n")
	if err == nil {
		t.Fatal("parseGoDocTargets() error = nil, want parse error")
	}
}

func TestCheckGoLinks(t *testing.T) {
	t.Run("dead fragment", func(t *testing.T) {
		root := checkFixture(t)
		writeFixtureFile(
			t,
			fixturePath(root, "internal/fixture/fixture.go"),
			strings.ReplaceAll(checkFixtureGo, "docker-not-running", "dead-anchor"),
		)
		violations, err := Check(root)
		if err != nil {
			t.Fatalf("Check() error = %v", err)
		}
		want := []Violation{{
			Path:    "internal/fixture/fixture.go",
			Line:    5,
			Message: "fragment 'dead-anchor' matches no heading in docs/troubleshooting.md",
		}}
		if len(violations) != 1 || violations[0] != want[0] {
			t.Fatalf("violations = %+v, want %+v", violations, want)
		}
	})

	t.Run("missing page", func(t *testing.T) {
		root := checkFixture(t)
		appendFixtureFile(
			t,
			fixturePath(root, "internal/fixture/fixture.go"),
			"\nvar _ = docslink.SectionURL(\"nope\", \"whatever\")\n",
		)
		violations, err := Check(root)
		if err != nil {
			t.Fatalf("Check() error = %v", err)
		}
		want := Violation{
			Path:    "internal/fixture/fixture.go",
			Line:    7,
			Message: "doc link points at missing page docs/nope.md",
		}
		if len(violations) != 1 || violations[0] != want {
			t.Fatalf("violations = %+v, want %+v", violations, want)
		}
	})

	t.Run("raw string literal dead fragment", func(t *testing.T) {
		root := checkFixture(t)
		appendFixtureFile(
			t,
			fixturePath(root, "internal/fixture/fixture.go"),
			"\nconst literal = `"+siteURL("troubleshooting.html#dead-anchor")+"`\n",
		)
		violations, err := Check(root)
		if err != nil {
			t.Fatalf("Check() error = %v", err)
		}
		if len(violations) != 1 ||
			violations[0].Line != 7 ||
			!strings.Contains(violations[0].Message, "fragment 'dead-anchor'") {
			t.Fatalf("violations = %+v", violations)
		}
	})

	t.Run("commented links ignored", func(t *testing.T) {
		root := checkFixture(t)
		appendFixtureFile(
			t,
			fixturePath(root, "internal/fixture/fixture.go"),
			"\n// var _ = SectionURL(\"troubleshooting\", \"dead\")\n"+
				"// const url = \""+siteURL("troubleshooting.html#dead")+"\"\n",
		)
		violations, err := Check(root)
		if err != nil {
			t.Fatalf("Check() error = %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("violations = %+v, want none", violations)
		}
	})

	t.Run("parse error aborts check", func(t *testing.T) {
		root := checkFixture(t)
		writeFixtureFile(t, fixturePath(root, "internal/fixture/bad.go"), "package fixture\n\nfunc broken(\n")
		if _, err := Check(root); err == nil {
			t.Fatal("Check() error = nil, want parse error")
		}
	})

	t.Run("cmd and nested go files are scanned", func(t *testing.T) {
		root := checkFixture(t)
		writeFixtureFile(
			t,
			fixturePath(root, "cmd/app/main.go"),
			"package main\n\nconst url = \""+siteURL("troubleshooting.html#dead-anchor")+"\"\n",
		)
		violations, err := Check(root)
		if err != nil {
			t.Fatalf("Check() error = %v", err)
		}
		if len(violations) != 1 || violations[0].Path != "cmd/app/main.go" {
			t.Fatalf("violations = %+v", violations)
		}
	})
}

func TestGoSourceFiles(t *testing.T) {
	t.Run("skips non-directory tree", func(t *testing.T) {
		root := t.TempDir()
		writeFixtureFile(t, fixturePath(root, "cmd"), "not a directory\n")
		files, err := goSourceFiles(root)
		if err != nil {
			t.Fatalf("goSourceFiles() error = %v", err)
		}
		if len(files) != 0 {
			t.Fatalf("goSourceFiles() = %+v, want none", files)
		}
	})

	t.Run("propagates stat error", func(t *testing.T) {
		root := t.TempDir()
		rootFile := fixturePath(root, "rootfile")
		writeFixtureFile(t, rootFile, "x\n")
		if _, err := goSourceFiles(rootFile); err == nil {
			t.Fatal("goSourceFiles() error = nil, want stat error")
		}
	})
}

const checkFixtureGo = `package fixture

import "github.com/inoio/agents-sandbox/internal/docslink"

var _ = docslink.SectionURL("troubleshooting", "docker-not-running")
`
