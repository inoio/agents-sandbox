package docsexamples

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeFixture(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create fixture directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write fixture %s: %v", rel, err)
	}
}

func TestExtractMarkedExample(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "docs/configuration/networking.md",
		"# Ports\n\n<!-- doc-example: config -->\n```yaml\nports:\n  - \"3000\"\n```\n")

	examples, violations, err := Extract(root)
	if err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Extract() violations = %v, want none", violations)
	}
	want := []Example{{
		Path:   "docs/configuration/networking.md",
		Line:   4,
		Schema: SchemaConfig,
		Body:   "ports:\n  - \"3000\"\n",
	}}
	if !reflect.DeepEqual(examples, want) {
		t.Errorf("Extract() examples = %#v, want %#v", examples, want)
	}
}

func TestExtractRecognisesEverySchema(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "docs/file.md",
		"<!-- doc-example: config -->\n```yaml\nkey: config\n```\n\n"+
			"<!-- doc-example: secret -->\n```yml\nkey: secret\n```\n\n"+
			"<!-- doc-example: yaml -->\n~~~yaml\nkey: yaml\n~~~\n")

	examples, violations, err := Extract(root)
	if err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Extract() violations = %v, want none", violations)
	}
	wantSchemas := []Schema{SchemaConfig, SchemaSecret, SchemaYAML}
	if len(examples) != len(wantSchemas) {
		t.Fatalf("Extract() returned %d examples, want %d", len(examples), len(wantSchemas))
	}
	for i, wantSchema := range wantSchemas {
		if examples[i].Schema != wantSchema {
			t.Errorf("examples[%d].Schema = %q, want %q", i, examples[i].Schema, wantSchema)
		}
	}
}

func TestExtractAllowsBlankLineAndIndentedMarker(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "docs/page.md",
		"   <!-- doc-example: yaml -->\n\n```yaml\nkey: value\n```\n")

	examples, violations, err := Extract(root)
	if err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Extract() violations = %v, want none", violations)
	}
	if len(examples) != 1 {
		t.Fatalf("Extract() returned %d examples, want 1", len(examples))
	}
	if examples[0].Line != 3 {
		t.Errorf("example Line = %d, want 3", examples[0].Line)
	}
	if examples[0].Schema != SchemaYAML {
		t.Errorf("example Schema = %q, want %q", examples[0].Schema, SchemaYAML)
	}
}

func TestExtractRequiresKnownMarker(t *testing.T) {
	t.Run("missing marker", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md", "# Page\n\n```yaml\nkey: value\n```\n")

		_, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 1 {
			t.Fatalf("Extract() violations = %v, want one", violations)
		}
		if violations[0].Line != 3 {
			t.Errorf("violation Line = %d, want 3", violations[0].Line)
		}
		if !strings.Contains(violations[0].Message, "needs a <!-- doc-example: config|secret|yaml --> marker") {
			t.Errorf("violation Message = %q, want marker requirement", violations[0].Message)
		}
	})

	t.Run("unknown marker", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md", "<!-- doc-example: bogus -->\n```yaml\nkey: value\n```\n")

		_, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 1 {
			t.Fatalf("Extract() violations = %v, want one", violations)
		}
		if !strings.Contains(violations[0].Message, `unknown doc-example marker "bogus"`) {
			t.Errorf("violation Message = %q, want unknown marker", violations[0].Message)
		}
	})

	t.Run("malformed marker reports the invalid remainder", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md", "<!-- doc-example: config extra -->\n```yaml\nkey: value\n```\n")

		_, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 1 {
			t.Fatalf("Extract() violations = %v, want one", violations)
		}
		if !strings.Contains(violations[0].Message, `unknown doc-example marker "config extra"`) {
			t.Errorf("violation Message = %q, want full invalid marker", violations[0].Message)
		}
	})

	t.Run("marker separated by prose does not apply", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"<!-- doc-example: config -->\n\nSome prose.\n\n```yaml\nkey: value\n```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(examples) != 0 {
			t.Errorf("Extract() examples = %v, want none", examples)
		}
		if len(violations) != 1 {
			t.Fatalf("Extract() violations = %v, want one", violations)
		}
		if violations[0].Line != 5 {
			t.Errorf("violation Line = %d, want 5", violations[0].Line)
		}
		if !strings.Contains(violations[0].Message, "needs a <!-- doc-example: config|secret|yaml --> marker") {
			t.Errorf("violation Message = %q, want marker requirement", violations[0].Message)
		}
	})

	t.Run("list item fence missing marker", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"- ```yaml\n  ports:\n    - 3000\n  ```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(examples) != 0 {
			t.Errorf("Extract() examples = %v, want none", examples)
		}
		if len(violations) != 1 {
			t.Fatalf("Extract() violations = %v, want one", violations)
		}
		if violations[0].Line != 1 {
			t.Errorf("violation Line = %d, want 1", violations[0].Line)
		}
		if !strings.Contains(violations[0].Message, "fenced code blocks must start at top level") {
			t.Errorf("violation Message = %q, want top-level fence requirement", violations[0].Message)
		}
	})
}

func TestExtractSkipsIgnoredAndNonYAMLFences(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "docs/superpowers/guide.md", "<!-- doc-example: yaml -->\n```yaml\nsuperpowers: true\n```\n")
	writeFixture(t, root, "docs/_site/page.md", "```yaml\nsite: true\n```\n")
	writeFixture(t, root, "docs/vendor/readme.md", "```yaml\nvendor: true\n```\n")
	writeFixture(t, root, "docs/guide.md",
		"```sh\necho hi\n```\n\n```json\n{\"json\": true}\n```\n\n``x\nnot a fence\n\n"+
			"```ya`ml\nnot a fence either\n\n```\nplain\n```\n")
	writeFixture(t, root, "docs/notes.txt", "ignored\n")
	writeFixture(t, root, "README.md", "<!-- doc-example: config -->\n```yaml\nroot: true\n```\n")
	writeFixture(t, root, "docs/page.md", "<!-- doc-example: yaml -->\n```yaml\ndocs: true\n```\n")

	examples, violations, err := Extract(root)
	if err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Extract() violations = %v, want none", violations)
	}
	var paths []string
	for _, example := range examples {
		paths = append(paths, example.Path)
	}
	wantPaths := []string{"README.md", "docs/page.md"}
	if !reflect.DeepEqual(paths, wantPaths) {
		t.Errorf("Extract() example paths = %v, want %v", paths, wantPaths)
	}
}

func TestExtractHandlesFenceLengthsAndUnterminatedBlock(t *testing.T) {
	t.Run("nested shorter runs and tilde fences", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"````markdown\n"+
				"<!-- doc-example: yaml -->\n"+
				"```yaml\n"+
				"not-an-example: true\n"+
				"```\n"+
				"````\n\n"+
				"```sh\n"+
				"```yaml\n"+
				"not-an-example: either\n"+
				"```\n\n"+
				"<!-- doc-example: yaml -->\n"+
				"~~~yaml\n"+
				"key: value\n"+
				"~~~\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("Extract() violations = %v, want none", violations)
		}
		want := []Example{{
			Path:   "docs/page.md",
			Line:   14,
			Schema: SchemaYAML,
			Body:   "key: value\n",
		}}
		if !reflect.DeepEqual(examples, want) {
			t.Errorf("Extract() examples = %#v, want %#v", examples, want)
		}
	})

	t.Run("longer closing fence", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"<!-- doc-example: yaml -->\n~~~yaml\nkey: value\n~~~~~\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("Extract() violations = %v, want none", violations)
		}
		if len(examples) != 1 || examples[0].Body != "key: value\n" {
			t.Errorf("Extract() examples = %#v, want one with body %q", examples, "key: value\n")
		}
	})

	t.Run("unterminated", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"<!-- doc-example: yaml -->\n```yaml\nkey: [\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(examples) != 0 {
			t.Errorf("Extract() examples = %v, want none", examples)
		}
		if len(violations) != 1 {
			t.Fatalf("Extract() violations = %v, want one", violations)
		}
		if violations[0].Line != 2 {
			t.Errorf("violation Line = %d, want 2", violations[0].Line)
		}
		if violations[0].Message != "unterminated YAML example" {
			t.Errorf("violation Message = %q, want %q", violations[0].Message, "unterminated YAML example")
		}
	})
}

func TestExtractPreservesYAMLBodyLinesBeginningWithGreaterThan(t *testing.T) {
	t.Run("plain fence", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"<!-- doc-example: config -->\n"+
				"```yaml\n"+
				"message: >\n"+
				"  > text\n"+
				"```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("Extract() violations = %v, want none", violations)
		}
		want := []Example{{
			Path:   "docs/page.md",
			Line:   2,
			Schema: SchemaConfig,
			Body:   "message: >\n  > text\n",
		}}
		if !reflect.DeepEqual(examples, want) {
			t.Errorf("Extract() examples = %#v, want %#v", examples, want)
		}
	})

	t.Run("four-space indented fence is ignored", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"    ```sh\n"+
				"    echo hi\n"+
				"    ```\n"+
				"\n"+
				"<!-- doc-example: config -->\n"+
				"```yaml\n"+
				"ports:\n"+
				"  - 3000\n"+
				"```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("Extract() violations = %v, want none", violations)
		}
		want := []Example{{
			Path:   "docs/page.md",
			Line:   6,
			Schema: SchemaConfig,
			Body:   "ports:\n  - 3000\n",
		}}
		if !reflect.DeepEqual(examples, want) {
			t.Errorf("Extract() examples = %#v, want %#v", examples, want)
		}
	})
}

func TestExtractKeepsIndentedBackticksInYAMLBody(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "docs/page.md",
		"<!-- doc-example: yaml -->\n"+
			"```yaml\n"+
			"message: |\n"+
			"    ```\n"+
			"```\n\n"+
			"<!-- doc-example: yaml -->\n"+
			"```yaml\n"+
			"ports: [3000\n"+
			"```\n")

	examples, violations, err := Extract(root)
	if err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Extract() violations = %v, want none", violations)
	}
	want := []Example{
		{Path: "docs/page.md", Line: 2, Schema: SchemaYAML, Body: "message: |\n    ```\n"},
		{Path: "docs/page.md", Line: 8, Schema: SchemaYAML, Body: "ports: [3000\n"},
	}
	if !reflect.DeepEqual(examples, want) {
		t.Errorf("Extract() examples = %#v, want %#v", examples, want)
	}
}

func TestExtractRejectsUnsupportedMarkdown(t *testing.T) {
	t.Run("multiline HTML comment is rejected", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"<!--\n"+
				"```sh\n"+
				"-->\n"+
				"\n"+
				"<!-- doc-example: yaml -->\n"+
				"```yaml\n"+
				"bad: [\n"+
				"```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 1 {
			t.Fatalf("Extract() violations = %v, want one", violations)
		}
		if violations[0].Line != 1 || violations[0].Message != "HTML comments must open and close on the same line" {
			t.Errorf("violation = %+v, want single-line HTML comment requirement at line 1", violations[0])
		}
		want := []Example{{
			Path:   "docs/page.md",
			Line:   6,
			Schema: SchemaYAML,
			Body:   "bad: [\n",
		}}
		if !reflect.DeepEqual(examples, want) {
			t.Errorf("Extract() examples = %#v, want %#v", examples, want)
		}
	})

	t.Run("non-top-level YAML fences are rejected", func(t *testing.T) {
		cases := map[string]struct {
			content string
			message string
		}{
			"blockquote": {
				content: "> <!-- doc-example: yaml -->\n> ```yaml\n> key: value\n> ```\n",
				message: "fenced code blocks must start at top level",
			},
			"list": {
				content: "- <!-- doc-example: yaml -->\n  ```yaml\n  key: value\n  ```\n",
				message: "YAML example must be a top-level fence starting at column 0",
			},
			"indented": {
				content: "<!-- doc-example: yaml -->\n  ```yaml\n  key: value\n  ```\n",
				message: "YAML example must be a top-level fence starting at column 0",
			},
		}
		for name, tc := range cases {
			t.Run(name, func(t *testing.T) {
				root := t.TempDir()
				writeFixture(t, root, "docs/page.md", tc.content)

				examples, violations, err := Extract(root)
				if err != nil {
					t.Fatalf("Extract() error = %v", err)
				}
				if len(examples) != 0 {
					t.Errorf("Extract() examples = %#v, want none", examples)
				}
				if len(violations) == 0 {
					t.Fatal("Extract() violations = empty, want a rejection")
				}
				if violations[0].Line != 2 || !strings.Contains(violations[0].Message, tc.message) {
					t.Errorf("violation = %+v, want %q at line 2", violations[0], tc.message)
				}
			})
		}
	})
}

func TestExtractRejectsUnsupportedPrefixesAndInlineCode(t *testing.T) {
	t.Run("container-prefixed non-YAML fence is rejected", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"- ```sh\n"+
				"  echo hi\n"+
				"  ```\n"+
				"\n"+
				"<!-- doc-example: yaml -->\n"+
				"```yaml\n"+
				"bad: [\n"+
				"```\n")

		_, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) == 0 {
			t.Fatal("Extract() violations = empty, want container fence rejection")
		}
		if violations[0].Line != 1 ||
			!strings.Contains(violations[0].Message, "fenced code blocks must start at top level") {
			t.Errorf("violation = %+v, want container fence rejection at line 1", violations[0])
		}
	})

	t.Run("comment opener inside inline code is allowed", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"Start the block with `<!--`.\n\n"+
				"<!-- doc-example: yaml -->\n"+
				"```yaml\n"+
				"key: value\n"+
				"```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("Extract() violations = %v, want none", violations)
		}
		if len(examples) != 1 {
			t.Fatalf("Extract() returned %d examples, want 1", len(examples))
		}
	})

	t.Run("unmatched backtick does not hide comment opener", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"Use a literal ` then <!--\n"+
				"text -->\n")

		_, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 1 {
			t.Fatalf("Extract() violations = %v, want one", violations)
		}
		if violations[0].Line != 1 || violations[0].Message != "HTML comments must open and close on the same line" {
			t.Errorf("violation = %+v, want single-line HTML comment requirement at line 1", violations[0])
		}
	})

	t.Run("mismatched backtick runs do not hide comment opener", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"``a ``` <!-- `\n"+
				"<!-- doc-example: yaml -->\n"+
				"```yaml\n"+
				"key: value\n"+
				"```\n")

		_, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 1 {
			t.Fatalf("Extract() violations = %v, want one", violations)
		}
		if violations[0].Line != 1 || violations[0].Message != "HTML comments must open and close on the same line" {
			t.Errorf("violation = %+v, want single-line HTML comment requirement at line 1", violations[0])
		}
	})

	t.Run("rejected indented YAML fence does not hide later examples", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"  ```yaml\n"+
				"  key: value\n"+
				"  ```\n"+
				"\n"+
				"<!-- doc-example: config -->\n"+
				"```yaml\n"+
				"ports:\n"+
				"  - 3000\n"+
				"```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 1 || violations[0].Line != 1 {
			t.Fatalf("Extract() violations = %v, want top-level rejection at line 1", violations)
		}
		want := []Example{{
			Path:   "docs/page.md",
			Line:   6,
			Schema: SchemaConfig,
			Body:   "ports:\n  - 3000\n",
		}}
		if !reflect.DeepEqual(examples, want) {
			t.Errorf("Extract() examples = %#v, want %#v", examples, want)
		}
	})

	t.Run("literal comment opener in fence info string is allowed", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"<!-- doc-example: yaml -->\n"+
				"```yaml <!--\n"+
				"bad: [\n"+
				"```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("Extract() violations = %v, want none", violations)
		}
		want := []Example{{
			Path:   "docs/page.md",
			Line:   2,
			Schema: SchemaYAML,
			Body:   "bad: [\n",
		}}
		if !reflect.DeepEqual(examples, want) {
			t.Errorf("Extract() examples = %#v, want %#v", examples, want)
		}
	})

	t.Run("four-space indented shell fence is ignored", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"    ```sh\n"+
				"    echo hi\n"+
				"    ```\n"+
				"\n"+
				"<!-- doc-example: config -->\n"+
				"```yaml\n"+
				"ports:\n"+
				"  - 3000\n"+
				"```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("Extract() violations = %v, want none", violations)
		}
		want := []Example{{
			Path:   "docs/page.md",
			Line:   6,
			Schema: SchemaConfig,
			Body:   "ports:\n  - 3000\n",
		}}
		if !reflect.DeepEqual(examples, want) {
			t.Errorf("Extract() examples = %#v, want %#v", examples, want)
		}
	})
}

func TestExtractRejectsMarkerInDifferentContainer(t *testing.T) {
	t.Run("quoted marker before top-level fence", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"> <!-- doc-example: config -->\n"+
				"```yaml\n"+
				"key: value\n"+
				"```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(examples) != 0 {
			t.Errorf("Extract() examples = %v, want none", examples)
		}
		if len(violations) != 1 {
			t.Fatalf("Extract() violations = %v, want one", violations)
		}
		if violations[0].Line != 2 {
			t.Errorf("violation Line = %d, want 2", violations[0].Line)
		}
		if !strings.Contains(violations[0].Message, "needs a <!-- doc-example: config|secret|yaml --> marker") {
			t.Errorf("violation Message = %q, want marker requirement", violations[0].Message)
		}
	})

	t.Run("quoted marker before list fence", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"> <!-- doc-example: config -->\n"+
				"- ```yaml\n"+
				"  key: value\n"+
				"  ```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(examples) != 0 {
			t.Errorf("Extract() examples = %v, want none", examples)
		}
		if len(violations) != 1 {
			t.Fatalf("Extract() violations = %v, want one", violations)
		}
		if violations[0].Line != 2 {
			t.Errorf("violation Line = %d, want 2", violations[0].Line)
		}
		if !strings.Contains(violations[0].Message, "fenced code blocks must start at top level") {
			t.Errorf("violation Message = %q, want top-level fence requirement", violations[0].Message)
		}
	})
}

func TestExtractHandlesContainerFences(t *testing.T) {
	t.Run("unclosed list-item fence ends with its list item", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"- item\n"+
				"\n"+
				"  ```sh\n"+
				"  echo hi\n"+
				"\n"+
				"<!-- doc-example: yaml -->\n"+
				"```yaml\n"+
				"bad: [\n"+
				"```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("Extract() violations = %v, want none", violations)
		}
		want := []Example{{
			Path:   "docs/page.md",
			Line:   7,
			Schema: SchemaYAML,
			Body:   "bad: [\n",
		}}
		if !reflect.DeepEqual(examples, want) {
			t.Errorf("Extract() examples = %#v, want %#v", examples, want)
		}
	})

	t.Run("closed list-item console fence is ignored", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"- item\n"+
				"\n"+
				"  ```console\n"+
				"  echo hi\n"+
				"  ```\n"+
				"\n"+
				"<!-- doc-example: yaml -->\n"+
				"```yaml\n"+
				"key: value\n"+
				"```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("Extract() violations = %v, want none", violations)
		}
		want := []Example{{
			Path:   "docs/page.md",
			Line:   8,
			Schema: SchemaYAML,
			Body:   "key: value\n",
		}}
		if !reflect.DeepEqual(examples, want) {
			t.Errorf("Extract() examples = %#v, want %#v", examples, want)
		}
	})
}

func TestExtractReportsFilesystemErrors(t *testing.T) {
	t.Run("missing root", func(t *testing.T) {
		if _, _, err := Extract(filepath.Join(t.TempDir(), "missing")); err == nil {
			t.Fatal("Extract() error = nil, want missing-root error")
		}
	})

	t.Run("docs stat error", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Symlink("docs", filepath.Join(root, "docs")); err != nil {
			t.Fatalf("symlink docs loop: %v", err)
		}
		if _, _, err := Extract(root); err == nil {
			t.Fatal("Extract() error = nil, want docs stat error")
		}
	})

	t.Run("markdown read error", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "README.md", "# Readme\n")
		original := readFile
		t.Cleanup(func() { readFile = original })
		readFile = func(string) ([]byte, error) { return nil, errors.New("read failed") }
		if _, _, err := Extract(root); err == nil || !strings.Contains(err.Error(), "read failed") {
			t.Fatalf("Extract() error = %v, want read error", err)
		}
	})

	t.Run("walk callback error", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md", "# Page\n")
		original := walkDir
		t.Cleanup(func() { walkDir = original })
		walkDir = func(root string, walkFn fs.WalkDirFunc) error {
			return walkFn(root, nil, errors.New("walk failed"))
		}
		if _, _, err := Extract(root); err == nil || !strings.Contains(err.Error(), "walk failed") {
			t.Fatalf("Extract() error = %v, want walk error", err)
		}
	})

	t.Run("walk relative path error", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md", "# Page\n")
		original := walkDir
		t.Cleanup(func() { walkDir = original })
		walkDir = func(_ string, walkFn fs.WalkDirFunc) error {
			return walkFn("unrelated", nil, nil)
		}
		if _, _, err := Extract(root); err == nil {
			t.Fatal("Extract() error = nil, want relative-path error")
		}
	})
}

func TestExtractWithoutDocsDirectory(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "README.md", "# Readme\n")

	examples, violations, err := Extract(root)
	if err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	if len(examples) != 0 || len(violations) != 0 {
		t.Fatalf("Extract() = %v, %v; want no examples or violations", examples, violations)
	}
}

func TestExtractOrdersViolationsByPathAndLine(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "docs/a.md", "```yaml\nkey: value\n```\n\n```yaml\nkey: other\n```\n")
	writeFixture(t, root, "docs/b.md", "```yaml\nkey: value\n```\n")

	_, violations, err := Extract(root)
	if err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	want := []Violation{
		{Path: "docs/a.md", Line: 1, Message: "YAML example needs a <!-- doc-example: config|secret|yaml --> marker"},
		{Path: "docs/a.md", Line: 5, Message: "YAML example needs a <!-- doc-example: config|secret|yaml --> marker"},
		{Path: "docs/b.md", Line: 1, Message: "YAML example needs a <!-- doc-example: config|secret|yaml --> marker"},
	}
	if !reflect.DeepEqual(violations, want) {
		t.Errorf("Extract() violations = %#v, want %#v", violations, want)
	}
}

func TestExtractHTMLBlockFenceBoundary(t *testing.T) {
	t.Run("fence kept inside HTML block is outside the contract", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"<details markdown=\"1\">\n"+
				"<!-- doc-example: config -->\n"+
				"```yaml\n"+
				"ports:\n"+
				"  - 3000\n"+
				"```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(examples) != 0 || len(violations) != 0 {
			t.Fatalf("Extract() = %v, %v; want no examples or violations", examples, violations)
		}
	})

	t.Run("unmarked fence kept inside HTML block is outside the contract", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"<div>\n"+
				"```yaml\n"+
				"ports:\n"+
				"  - 3000\n"+
				"```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(examples) != 0 || len(violations) != 0 {
			t.Fatalf("Extract() = %v, %v; want no examples or violations", examples, violations)
		}
	})

	t.Run("closing-token HTML block keeps fence past blank line", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"<pre>\n"+
				"\n"+
				"<!-- doc-example: yaml -->\n"+
				"```yaml\n"+
				"key: value\n"+
				"```\n"+
				"</pre>\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(examples) != 0 || len(violations) != 0 {
			t.Fatalf("Extract() = %v, %v; want no examples or violations", examples, violations)
		}
	})

	t.Run("fence parsed as top-level Markdown is checked", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "docs/page.md",
			"<div markdown=\"1\">\n"+
				"\n"+
				"<!-- doc-example: yaml -->\n"+
				"```yaml\n"+
				"key: value\n"+
				"```\n")

		examples, violations, err := Extract(root)
		if err != nil {
			t.Fatalf("Extract() error = %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("Extract() violations = %v, want none", violations)
		}
		if len(examples) != 1 || examples[0].Line != 4 {
			t.Fatalf("Extract() examples = %v, want one at line 4", examples)
		}
	})
}

func TestViolationString(t *testing.T) {
	violation := Violation{Path: "docs/page.md", Line: 4, Message: "broken"}
	if got, want := violation.String(), "docs/page.md:4: broken"; got != want {
		t.Errorf("Violation.String() = %q, want %q", got, want)
	}
}
