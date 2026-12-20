package coveragepatch

import (
	"slices"
	"testing"
)

func TestParseAddedLinesQuotedPathAndMalformedHeader(t *testing.T) {
	t.Parallel()

	quoted := `diff --git a/internal/quoted.go b/internal/quoted.go
--- a/internal/quoted.go
+++ "b/internal/quoted.go"
@@ -0,0 +1 @@
+package quoted
`
	if got := ParseAddedLines([]byte(quoted)); !slices.Equal(got["internal/quoted.go"], []int{1}) {
		t.Errorf("quoted added lines = %v, want [1]", got["internal/quoted.go"])
	}

	malformed := `diff --git a/bad.go b/bad.go
--- a/bad.go
+++ "b/unterminated
@@ -0,0 +1 @@
+package bad
`
	if got := ParseAddedLines([]byte(malformed)); len(got) != 0 {
		t.Errorf("malformed quoted path produced added lines: %v", got)
	}
}

func TestDiffPath(t *testing.T) {
	t.Parallel()

	cases := []struct {
		header string
		want   string
	}{
		{"b/internal/foo.go", "internal/foo.go"},
		{"b/space name.go\t", "space name.go"},
		{`"b/internal/quoted.go"`, "internal/quoted.go"},
		{`"b/unterminated.go`, ""},
		{"/dev/null", ""},
		{"/dev/null\r", ""},
	}
	for _, c := range cases {
		if got := diffPath(c.header); got != c.want {
			t.Errorf("diffPath(%q) = %q, want %q", c.header, got, c.want)
		}
	}
}

func TestHunkNewRange(t *testing.T) {
	t.Parallel()

	cases := []struct {
		line       string
		wantStart  int
		wantOld    int
		wantNew    int
		wantParsed bool
	}{
		{"@@ -1,2 +3,4 @@", 3, 2, 4, true},
		{"@@ -1 +2 @@", 2, 1, 1, true},
		{"@@ -1 +2", 2, 1, 1, true},
		{"@@ -0,0 +1,2 @@", 1, 0, 2, true},
		{"@@ short", 0, 0, 0, false},
		{"XX -1 +2 @@", 0, 0, 0, false},
		{"@@ -1,2 3,4 @@", 0, 0, 0, false},
		{"@@ -1,2 +x,4 @@", 0, 0, 0, false},
		{"@@ -x,2 +1,4 @@", 0, 0, 0, false},
		{"@@ -1,x +1,4 @@", 0, 0, 0, false},
		{"@@ x +2 @@", 0, 0, 0, false},
	}
	for _, c := range cases {
		start, oldCount, newCount, parsed := hunkNewRange(c.line)
		if start != c.wantStart || oldCount != c.wantOld || newCount != c.wantNew || parsed != c.wantParsed {
			t.Errorf(
				"hunkNewRange(%q) = (%d, %d, %d, %v), want (%d, %d, %d, %v)",
				c.line, start, oldCount, newCount, parsed,
				c.wantStart, c.wantOld, c.wantNew, c.wantParsed,
			)
		}
	}
}

func TestParseAddedLines(t *testing.T) {
	t.Parallel()

	diff := `diff --git a/internal/foo/foo.go b/internal/foo/foo.go
index 1111111..2222222 100644
--- a/internal/foo/foo.go
+++ b/internal/foo/foo.go
@@ -1,2 +1,3 @@ func x() {
 old
+added one
+added two
 context
@@ -10 +12,2 @@
+other
+again
@@ -20,0 +22 @@
+third
diff --git a/README.md b/README.md
index 3333333..4444444 100644
--- a/README.md
+++ b/README.md
@@ -1 +1,2 @@
+doc line
diff --git a/removed.go b/removed.go
deleted file mode 100644
--- a/removed.go
+++ /dev/null
@@ -1,2 +0,0 @@
-old one
-old two
diff --git a/new.go b/new.go
new file mode 100644
--- /dev/null
+++ b/new.go
@@ -0,0 +1,3 @@
+package p
+func f() {}
+++ not a header
`
	got := ParseAddedLines([]byte(diff))
	want := map[string][]int{
		"internal/foo/foo.go": {2, 3, 12, 13, 22},
		"new.go":              {1, 2, 3},
	}
	if len(got) != len(want) {
		t.Fatalf("files = %v, want %v", got, want)
	}
	for path, lines := range want {
		if !slices.Equal(got[path], lines) {
			t.Errorf("added lines for %s = %v, want %v", path, got[path], lines)
		}
	}
	if _, ok := got["README.md"]; ok {
		t.Errorf("non-Go file was included: %v", got["README.md"])
	}
	if _, ok := got["removed.go"]; ok {
		t.Errorf("deleted file was included: %v", got["removed.go"])
	}
}

func TestParseAddedLinesSpaceNameHeaderTab(t *testing.T) {
	t.Parallel()

	diff := "diff --git a/space name.go b/space name.go\n" +
		"--- a/space name.go\t\n" +
		"+++ b/space name.go\t\n" +
		"@@ -0,0 +1 @@\n" +
		"+package space\n"
	if got := ParseAddedLines([]byte(diff)); !slices.Equal(got["space name.go"], []int{1}) {
		t.Errorf("space-name added lines = %v, want [1]", got["space name.go"])
	}
}

func TestParseAddedLinesMultiFileWithoutDiffGitAndAddedPlusLines(t *testing.T) {
	t.Parallel()

	diff := `--- a/a.go
+++ b/a.go
@@ -0,0 +1,2 @@
+++ kept as content
+package a
--- a/b.go
+++ b/b.go
@@ -0,0 +5,2 @@
+package b
+func B() {}
`
	got := ParseAddedLines([]byte(diff))
	want := map[string][]int{
		"a.go": {1, 2},
		"b.go": {5, 6},
	}
	if len(got) != len(want) {
		t.Fatalf("files = %v, want %v", got, want)
	}
	for path, lines := range want {
		if !slices.Equal(got[path], lines) {
			t.Errorf("added lines for %s = %v, want %v", path, got[path], lines)
		}
	}
}

func TestParseAddedLinesMalformedSections(t *testing.T) {
	t.Parallel()

	diff := `diff --git a/one.go b/one.go
--- a/one.go
+++ b/one.go
+stray before hunk
@@ -0,0 +1 @@
+one
diff --git a/two.go b/two.go
@@ -0,0 +10 @@
+no header
`
	got := ParseAddedLines([]byte(diff))
	want := map[string][]int{"one.go": {1}}
	if len(got) != len(want) {
		t.Fatalf("files = %v, want %v", got, want)
	}
	if !slices.Equal(got["one.go"], want["one.go"]) {
		t.Errorf("added lines for one.go = %v, want %v", got["one.go"], want["one.go"])
	}
}

func TestParseAddedLinesSortsAndDeduplicates(t *testing.T) {
	t.Parallel()

	diff := `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -0,0 +5 @@
+five
@@ -0,0 +1,2 @@
+one
+two
@@ -0,0 +2 @@
+duplicate two
`
	got := ParseAddedLines([]byte(diff))
	want := []int{1, 2, 5}
	if !slices.Equal(got["a.go"], want) {
		t.Errorf("added lines = %v, want %v", got["a.go"], want)
	}
}
