package backport

import "testing"

func TestBodyReferences(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		number int
		url    string
		want   bool
	}{
		{name: "number in text", body: "Backport of #7.", number: 7, url: "https://github.com/o/r/pull/7", want: true},
		{name: "longer number does not match", body: "Backport of #70.", number: 7, url: "", want: false},
		{name: "unicode letter after number", body: "Backport of #7é.", number: 7, url: "", want: false},
		{name: "unicode letter before number", body: "é#7", number: 7, url: "", want: false},
		{name: "unicode letter-number after number", body: "Backport of #7\u2163.", number: 7, url: "", want: false},
		{name: "unicode alphabetic mark after number", body: "Backport of #7\u05b0.", number: 7, url: "", want: false},
		{
			name:   "unicode letter-number after url",
			body:   "https://github.com/o/r/pull/7\u2163",
			number: 7,
			url:    "https://github.com/o/r/pull/7",
			want:   false,
		},
		{
			name:   "unicode alphabetic mark after url",
			body:   "https://github.com/o/r/pull/7\u05b0",
			number: 7,
			url:    "https://github.com/o/r/pull/7",
			want:   false,
		},
		{name: "punctuation after number", body: "Backport of #7.", number: 7, url: "", want: true},
		{name: "space after number", body: "#7 next", number: 7, url: "", want: true},
		{name: "dash after number", body: "#7-fix", number: 7, url: "", want: true},
		{name: "letter after number", body: "#7a", number: 7, url: "", want: false},
		{name: "uppercase letter after number", body: "#7Z", number: 7, url: "", want: false},
		{name: "letter before number", body: "a#7", number: 7, url: "", want: false},
		{name: "underscore before number", body: "_#7", number: 7, url: "", want: false},
		{name: "underscore after number", body: "#7_", number: 7, url: "", want: false},
		{name: "number in parentheses", body: "fix (#7)", number: 7, url: "", want: true},
		{name: "number on its own line", body: "line\n#7\nline", number: 7, url: "", want: true},
		{name: "number at exact end", body: "#7", number: 7, url: "", want: true},
		{
			name:   "url at exact end",
			body:   "https://github.com/o/r/pull/7",
			number: 7,
			url:    "https://github.com/o/r/pull/7",
			want:   true,
		},
		{
			name:   "url followed by punctuation",
			body:   "see https://github.com/o/r/pull/7.",
			number: 7,
			url:    "https://github.com/o/r/pull/7",
			want:   true,
		},
		{
			name:   "url followed by newline",
			body:   "https://github.com/o/r/pull/7\nnext",
			number: 7,
			url:    "https://github.com/o/r/pull/7",
			want:   true,
		},
		{
			name:   "url inside longer word",
			body:   "xhttps://github.com/o/r/pull/7",
			number: 7,
			url:    "https://github.com/o/r/pull/7",
			want:   false,
		},
		{
			name:   "url followed by word char",
			body:   "https://github.com/o/r/pull/7more",
			number: 7,
			url:    "https://github.com/o/r/pull/7",
			want:   false,
		},
		{
			name:   "url followed by unicode letter",
			body:   "https://github.com/o/r/pull/7é",
			number: 7,
			url:    "https://github.com/o/r/pull/7",
			want:   false,
		},
		{
			name:   "url prefix in longer number",
			body:   "https://github.com/o/r/pull/70",
			number: 7,
			url:    "https://github.com/o/r/pull/7",
			want:   false,
		},
		{name: "empty url ignored", body: "no reference here", number: 7, url: "", want: false},
		{name: "empty body", body: "", number: 7, url: "https://github.com/o/r/pull/7", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := BodyReferences(test.body, test.number, test.url); got != test.want {
				t.Fatalf("BodyReferences(%q, %d, %q) = %v, want %v", test.body, test.number, test.url, got, test.want)
			}
		})
	}
}

func TestContainsWord(t *testing.T) {
	if !containsWord("a###", "##") {
		t.Fatal("containsWord(a###, ##) = false, want true for overlapping match after a rejected boundary")
	}
}

func TestDebtLine(t *testing.T) {
	debt := Debt{Number: 7, Title: "Fix", URL: "u", Missing: 2, OpenURL: "o"}
	if got, want := debt.Line(), "#7\tFix\tu\tmissing:2\topen:o"; got != want {
		t.Fatalf("Line() = %q, want %q", got, want)
	}
	noOpen := Debt{Number: 7, Title: "Fix", URL: "u", Missing: 1}
	if got, want := noOpen.Line(), "#7\tFix\tu\tmissing:1\topen:"; got != want {
		t.Fatalf("Line() = %q, want %q", got, want)
	}
	escaped := Debt{Number: 7, Title: "a\tb\nc\rd\\e", URL: "u", Missing: 1}
	if got, want := escaped.Line(), "#7\ta\\tb\\nc\\rd\\\\e\tu\tmissing:1\topen:"; got != want {
		t.Fatalf("Line() = %q, want %q", got, want)
	}
}

func TestFormatting(t *testing.T) {
	if got, want := BranchName("backport/", 7, "0.1"), "backport/7-0.1"; got != want {
		t.Fatalf("BranchName = %q, want %q", got, want)
	}
	if got, want := PullRequestTitle(7, "0.1"), "Backport #7 to 0.1"; got != want {
		t.Fatalf("PullRequestTitle = %q, want %q", got, want)
	}
	body := PullRequestBody([]string{"fix", "second"}, 7, "")
	if want := "fix\nsecond\nBackport of #7."; body != want {
		t.Fatalf("PullRequestBody = %q, want %q", body, want)
	}
	tracked := PullRequestBody([]string{"fix"}, 7, "42")
	if want := "fix\nBackport of #7.\nPart of #42."; tracked != want {
		t.Fatalf("PullRequestBody tracker = %q, want %q", tracked, want)
	}
	if got, want := BackportNote(7, "0.1"), "Backport of #7 to the 0.1 line."; got != want {
		t.Fatalf("BackportNote = %q, want %q", got, want)
	}
	for _, test := range []struct {
		url  string
		want string
	}{
		{url: "https://x/pull/99", want: "99"},
		{url: "https://x/pull/1", want: "1"},
		{url: "https://x/pull/9", want: "9"},
		{url: "https://x/pull/0", want: "0"},
		{url: "0", want: "0"},
		{url: "", want: ""},
		{url: "https://x/pull/no-number", want: ""},
	} {
		if got := BackportNumber(test.url); got != test.want {
			t.Errorf("BackportNumber(%q) = %q, want %q", test.url, got, test.want)
		}
	}
	for _, value := range []string{
		"https://x/pull/99/",
		"https://x/pull/99/files",
		"https://x/pull/99?x=a",
	} {
		if got := BackportNumber(value); got != "" {
			t.Errorf("BackportNumber(%q) = %q, want empty", value, got)
		}
	}
}
