package braincheck

import (
	"slices"
	"testing"
)

func TestSplitContentLines(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		want    []string
	}{
		{name: "empty content is nil", content: "", want: nil},
		{name: "trailing newline is stripped", content: "a\nb\n", want: []string{"a", "b"}},
		{name: "final line without newline", content: "a\nb", want: []string{"a", "b"}},
		{name: "only newline is one empty line", content: "\n", want: []string{""}},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			if got := splitContentLines(testCase.content); !slices.Equal(got, testCase.want) {
				t.Fatalf("splitContentLines(%q) = %#v, want %#v", testCase.content, got, testCase.want)
			}
		})
	}
}

func TestFrontmatterValue(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		key     string
		want    string
	}{
		{
			name:    "missing opening delimiter",
			content: "description: 'Demo.'\n",
			key:     "description",
			want:    "",
		},
		{
			name:    "value from frontmatter",
			content: "---\ndescription:   'Demo.'\nread_if: 'Working.'\n---\n",
			key:     "description",
			want:    "'Demo.'",
		},
		{
			name:    "strips leading spaces and tabs",
			content: "---\ndescription: \t  'Demo.'\n---\n",
			key:     "description",
			want:    "'Demo.'",
		},
		{
			name:    "stops at closing delimiter",
			content: "---\nread_if: 'Working.'\n---\ndescription: 'After.'\n",
			key:     "description",
			want:    "",
		},
		{
			name:    "first occurrence wins",
			content: "---\ndescription: 'First.'\ndescription: 'Second.'\n---\n",
			key:     "description",
			want:    "'First.'",
		},
		{
			name:    "key must start at column zero",
			content: "---\n description: 'Indented.'\n---\n",
			key:     "description",
			want:    "",
		},
		{
			name:    "unterminated frontmatter still scans",
			content: "---\ndescription: 'No close.'\n",
			key:     "description",
			want:    "'No close.'",
		},
		{
			name:    "key without value yields empty",
			content: "---\ndescription:\n---\n",
			key:     "description",
			want:    "",
		},
		{
			name:    "final line without newline",
			content: "---\ndescription: 'Last.'",
			key:     "description",
			want:    "'Last.'",
		},
		{
			name:    "empty content",
			content: "",
			key:     "description",
			want:    "",
		},
		{
			name:    "non-delimiter first line is ignored",
			content: "notes\ndescription: 'Second.'\n",
			key:     "description",
			want:    "",
		},
		{
			name:    "missing key without closing delimiter yields empty",
			content: "---\nread_if: 'Working.'\n",
			key:     "description",
			want:    "",
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			if got := frontmatterValue(testCase.content, testCase.key); got != testCase.want {
				t.Fatalf("frontmatterValue() = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestFrontmatterKeyProblems(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		want    []string
	}{
		{
			name:    "valid quoted values",
			content: "---\ndescription: 'Demo.'\nread_if: 'Working on the demo.'\n---\n",
			want:    nil,
		},
		{
			name:    "escaped quote passes",
			content: "---\ndescription: 'It''s the demo.'\nread_if: 'Working.'\n---\n",
			want:    nil,
		},
		{
			name:    "multiple spaces and tabs after key pass",
			content: "---\ndescription: \t  'Demo.'\nread_if:\t\t'Working.'\n---\n",
			want:    nil,
		},
		{
			name:    "hash and colon inside quotes pass",
			content: "---\ndescription: 'Demo: issue #144.'\nread_if: 'Working.'\n---\n",
			want:    nil,
		},
		{
			name:    "first line must be delimiter",
			content: "description: unquoted\n",
			want:    nil,
		},
		{
			name:    "closing delimiter ends scanning",
			content: "---\ndescription: 'Demo.'\n---\ndescription: unquoted\n",
			want:    nil,
		},
		{
			name:    "indented key is ignored",
			content: "---\n description: unquoted\n---\n",
			want:    nil,
		},
		{
			name:    "unquoted value",
			content: "---\ndescription: Demo.\n---\n",
			want:    []string{"description: the value must be a single-quoted string on the key line"},
		},
		{
			name:    "double quoted value",
			content: "---\ndescription: \"Demo.\"\n---\n",
			want:    []string{"description: the value must be a single-quoted string on the key line"},
		},
		{
			name:    "comment value",
			content: "---\ndescription: # TODO\n---\n",
			want:    []string{"description: the value must be a single-quoted string on the key line"},
		},
		{
			name:    "block scalar",
			content: "---\ndescription: >\n---\n",
			want:    []string{"description: the value must be a single-quoted string on the key line"},
		},
		{
			name:    "unquoted colon",
			content: "---\ndescription: Demo: private home.\n---\n",
			want:    []string{"description: the value must be a single-quoted string on the key line"},
		},
		{
			name:    "unquoted hash",
			content: "---\ndescription: Demo #144.\n---\n",
			want:    []string{"description: the value must be a single-quoted string on the key line"},
		},
		{
			name:    "anchor value",
			content: "---\ndescription: &desc 'Demo.'\n---\n",
			want:    []string{"description: the value must be a single-quoted string on the key line"},
		},
		{
			name:    "lone single quote fails",
			content: "---\ndescription: '\n---\n",
			want:    []string{"description: the value must be a single-quoted string on the key line"},
		},
		{
			name:    "empty quoted value",
			content: "---\ndescription: ''\n---\n",
			want:    []string{"description: the value is empty"},
		},
		{
			name:    "read_if reports its own key",
			content: "---\nread_if: Working.\n---\n",
			want:    []string{"read_if: the value must be a single-quoted string on the key line"},
		},
		{
			name:    "missing value",
			content: "---\ndescription:\n---\n",
			want:    []string{"description: the value must follow the key on the same line"},
		},
		{
			name:    "no space after colon",
			content: "---\ndescription:'Demo.'\n---\n",
			want:    []string{"description: the value must follow the key on the same line"},
		},
		{
			name:    "continuation after valid key",
			content: "---\ndescription: 'Demo.'\n  continued\n---\n",
			want:    []string{"description: the value must be on the key line"},
		},
		{
			name:    "tab continuation after valid key",
			content: "---\ndescription: 'Demo.'\n\tcontinued\n---\n",
			want:    []string{"description: the value must be on the key line"},
		},
		{
			name:    "invalid key does not arm continuation",
			content: "---\ndescription: unquoted\n  continued\n---\n",
			want:    []string{"description: the value must be a single-quoted string on the key line"},
		},
		{
			name:    "missing value does not arm continuation",
			content: "---\ndescription:\n  'Demo.'\n---\n",
			want:    []string{"description: the value must follow the key on the same line"},
		},
		{
			name:    "empty quoted value does not arm continuation",
			content: "---\ndescription: ''\n  continued\n---\n",
			want:    []string{"description: the value is empty"},
		},
		{
			name:    "blank line clears continuation",
			content: "---\ndescription: 'Demo.'\n\n  continued\n---\n",
			want:    nil,
		},
		{
			name:    "multiple findings stay in line order",
			content: "---\ndescription: unquoted\nread_if: ''\n---\n",
			want: []string{
				"description: the value must be a single-quoted string on the key line",
				"read_if: the value is empty",
			},
		},
		{
			name:    "final line without newline",
			content: "---\ndescription: unquoted",
			want:    []string{"description: the value must be a single-quoted string on the key line"},
		},
		{
			name:    "empty content",
			content: "",
			want:    nil,
		},
		{
			name:    "non-delimiter first line is ignored",
			content: "notes\ndescription: unquoted\n",
			want:    nil,
		},
		{
			name:    "tab immediately after colon passes",
			content: "---\ndescription:\t'Demo.'\n---\n",
			want:    nil,
		},
		{
			name:    "invalid key after valid key does not arm continuation",
			content: "---\ndescription: 'Demo.'\nread_if: unquoted\n  continued\n---\n",
			want:    []string{"read_if: the value must be a single-quoted string on the key line"},
		},
		{
			name:    "missing value does not stop scanning",
			content: "---\ndescription:\nread_if: unquoted\n---\n",
			want: []string{
				"description: the value must follow the key on the same line",
				"read_if: the value must be a single-quoted string on the key line",
			},
		},
		{
			name:    "single space continuation after valid key",
			content: "---\ndescription: 'Demo.'\n \n---\n",
			want:    []string{"description: the value must be on the key line"},
		},
		{
			name:    "single tab continuation after valid key",
			content: "---\ndescription: 'Demo.'\n\t\n---\n",
			want:    []string{"description: the value must be on the key line"},
		},
		{
			name:    "unindented text after valid key is not continuation",
			content: "---\ndescription: 'Demo.'\nnotes\n---\n",
			want:    nil,
		},
		{
			name:    "continuation clears after reporting once",
			content: "---\ndescription: 'Demo.'\n  first\n  second\n---\n",
			want:    []string{"description: the value must be on the key line"},
		},
		{
			name:    "continuation does not stop scanning",
			content: "---\ndescription: 'Demo.'\n  continued\nread_if: unquoted\n---\n",
			want: []string{
				"description: the value must be on the key line",
				"read_if: the value must be a single-quoted string on the key line",
			},
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			got := frontmatterKeyProblems(testCase.content)
			if !slices.Equal(got, testCase.want) {
				t.Fatalf("frontmatterKeyProblems() = %q, want %q", got, testCase.want)
			}
		})
	}
}
