package docscheck

import (
	"slices"
	"testing"
)

func TestCheckTerminology(t *testing.T) {
	cases := []struct {
		name  string
		lines []lineText
		want  []Violation
	}{
		{
			name:  "clean prose",
			lines: []lineText{{Line: 1, Text: "The agent starts the VM."}},
		},
		{
			name:  "harness",
			lines: []lineText{{Line: 4, Text: "The harness starts the agent."}},
			want: []Violation{{
				Path:    "docs/introduction.md",
				Line:    4,
				Message: `terminology: "harness" is internal vocabulary; use "agent"`,
			}},
		},
		{
			name:  "harness inside word is ignored",
			lines: []lineText{{Line: 1, Text: "unharnessed harness_test"}},
		},
		{
			name:  "legacy prefix",
			lines: []lineText{{Line: 2, Text: "Set OPENCODE_SANDBOX_FOO."}},
			want: []Violation{{
				Path:    "docs/introduction.md",
				Line:    2,
				Message: "terminology: the OPENCODE_SANDBOX_ prefix was removed; use AGENTS_SANDBOX_",
			}},
		},
		{
			name: "filler words",
			lines: []lineText{
				{Line: 1, Text: "This is simply done, easy, and quickly."},
				{Line: 2, Text: "Let's begin."},
			},
			want: []Violation{
				{
					Path:    "docs/introduction.md",
					Line:    1,
					Message: `terminology: avoid the filler words "simply", "easy", "quickly", and "let's"`,
				},
				{
					Path:    "docs/introduction.md",
					Line:    2,
					Message: `terminology: avoid the filler words "simply", "easy", "quickly", and "let's"`,
				},
			},
		},
		{
			name:  "positional words",
			lines: []lineText{{Line: 3, Text: "See the note above or below."}},
			want: []Violation{{
				Path:    "docs/introduction.md",
				Line:    3,
				Message: `terminology: do not use positional "above"/"below"; name the section`,
			}},
		},
		{
			name:  "one violation per rule per line in rule order",
			lines: []lineText{{Line: 5, Text: "harness simply above harness easy below"}},
			want: []Violation{
				{
					Path:    "docs/introduction.md",
					Line:    5,
					Message: `terminology: "harness" is internal vocabulary; use "agent"`,
				},
				{
					Path:    "docs/introduction.md",
					Line:    5,
					Message: `terminology: avoid the filler words "simply", "easy", "quickly", and "let's"`,
				},
				{
					Path:    "docs/introduction.md",
					Line:    5,
					Message: `terminology: do not use positional "above"/"below"; name the section`,
				},
			},
		},
		{
			name:  "urls are scrubbed",
			lines: []lineText{{Line: 1, Text: "See https://example.com/harness/simply/above for details."}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := checkTerminology("docs/introduction.md", tc.lines)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("violations = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestCheckTerminologyThroughCheck(t *testing.T) {
	t.Run("prose violation reports source line", func(t *testing.T) {
		root := checkFixture(t)
		appendFixtureFile(t, fixturePath(root, "docs/introduction.md"), "\nThe harness starts the agent.\n")
		violations, err := Check(root)
		if err != nil {
			t.Fatalf("Check() error = %v", err)
		}
		want := []Violation{{
			Path:    "docs/introduction.md",
			Line:    8,
			Message: `terminology: "harness" is internal vocabulary; use "agent"`,
		}}
		if !slices.Equal(violations, want) {
			t.Fatalf("violations = %+v, want %+v", violations, want)
		}
	})

	t.Run("excluded constructs do not flag", func(t *testing.T) {
		root := checkFixture(t)
		appendFixtureFile(t, fixturePath(root, "docs/introduction.md"), "\n"+
			"The `harness` name and [x](https://example.com/harness) are fine.\n"+
			"\n```text\nharness simply above\n```\n\n> ```console\n> harness\n> ```\n"+
			"\n````markdown\n```console\nharness simply above\n```\n````\n"+
			"\n<a id=\"harness\" title=\"above\"></a> <https://example.com/harness>\n")
		violations, err := Check(root)
		if err != nil {
			t.Fatalf("Check() error = %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("violations = %+v, want none", violations)
		}
	})

	t.Run("legacy prefix on deprecations and upgrading", func(t *testing.T) {
		root := checkFixture(t)
		writeFixtureFile(
			t,
			fixturePath(root, "docs/deprecations.md"),
			"# Deprecations\n\nThe old prefix OPENCODE_SANDBOX_* was removed.\n",
		)
		writeFixtureFile(
			t,
			fixturePath(root, "docs/install/upgrading.md"),
			"# Upgrading\n\nThe old prefix OPENCODE_SANDBOX_* was removed.\n",
		)
		violations, err := Check(root)
		if err != nil {
			t.Fatalf("Check() error = %v", err)
		}
		want := []Violation{
			{
				Path:    "docs/deprecations.md",
				Line:    3,
				Message: "terminology: the OPENCODE_SANDBOX_ prefix was removed; use AGENTS_SANDBOX_",
			},
			{
				Path:    "docs/install/upgrading.md",
				Line:    3,
				Message: "terminology: the OPENCODE_SANDBOX_ prefix was removed; use AGENTS_SANDBOX_",
			},
		}
		if !slices.Equal(violations, want) {
			t.Fatalf("violations = %+v, want %+v", violations, want)
		}
	})

	t.Run("front matter and root markdown are ignored", func(t *testing.T) {
		root := checkFixture(t)
		writeFixtureFile(
			t,
			fixturePath(root, "docs/include.md"),
			"---\ntitle: harness simply above\n---\n\n# Clean\n",
		)
		appendFixtureFile(t, fixturePath(root, "README.md"), "\nThe harness is simply above.\n")
		violations, err := Check(root)
		if err != nil {
			t.Fatalf("Check() error = %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("violations = %+v, want none", violations)
		}
	})

	t.Run("crlf front matter is ignored", func(t *testing.T) {
		root := checkFixture(t)
		writeFixtureFile(
			t,
			fixturePath(root, "docs/include.md"),
			"---\r\ntitle: harness simply above\r\n---\r\n\r\n# Clean\r\n",
		)
		violations, err := Check(root)
		if err != nil {
			t.Fatalf("Check() error = %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("violations = %+v, want none", violations)
		}
	})

	t.Run("emphasis-split word is joined", func(t *testing.T) {
		root := checkFixture(t)
		appendFixtureFile(t, fixturePath(root, "docs/introduction.md"), "\nThe har**ness** starts.\n")
		violations, err := Check(root)
		if err != nil {
			t.Fatalf("Check() error = %v", err)
		}
		if len(violations) != 1 ||
			violations[0].Message != `terminology: "harness" is internal vocabulary; use "agent"` {
			t.Fatalf("violations = %+v, want harness terminology violation", violations)
		}
	})
}
