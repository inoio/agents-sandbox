package coveragepatch

import (
	"slices"
	"strings"
	"testing"
)

const codecovIgnoreConfig = `
coverage:
  ignore:
    - "**/testmock*.go"
    - "**/termiotest/mock.go"
    - "**/msbtest/runtime/*.go"
    - "**/testutil/testgit.go"
    - "test/**"
`

func TestParseCodecovIgnoreAndMatch(t *testing.T) {
	t.Parallel()

	patterns, err := ParseCodecovIgnore([]byte(codecovIgnoreConfig))
	if err != nil {
		t.Fatalf("ParseCodecovIgnore: %v", err)
	}
	wantPatterns := []string{
		"**/testmock*.go",
		"**/termiotest/mock.go",
		"**/msbtest/runtime/*.go",
		"**/testutil/testgit.go",
		"test/**",
	}
	if !slices.Equal(patterns, wantPatterns) {
		t.Fatalf("patterns = %q, want %q", patterns, wantPatterns)
	}

	ignored := newIgnorer(patterns)
	cases := []struct {
		path string
		want bool
	}{
		{"internal/foo/testmock.go", true},
		{"testmock.go", true},
		{"internal/foo/testmock_roles.go", true},
		{"internal/termio/termiotest/mock.go", true},
		{"termiotest/mock.go", true},
		{"internal/sandbox/msb/msbtest/runtime/probe.go", true},
		{"msbtest/runtime/probe.go", true},
		{"internal/testutil/testgit.go", true},
		{"testutil/testgit.go", true},
		{"test/scripts/foo.go", true},
		{"test/msb/driver/foo.go", true},
		{"internal/foo/mock.go", false},
		{"internal/foo/mytestmock.go", false},
		{"internal/termio/mock.go", false},
		{"internal/foo/msbtest/runtime/sub/probe.go", false},
		{"internal/testutil/testgit_test.go", false},
		{"testing/foo.go", false},
	}
	for _, c := range cases {
		if got := ignored.Matches(c.path); got != c.want {
			t.Errorf("Matches(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}

func TestIgnoreGlobQuestionAndDoubleStarWithoutSlash(t *testing.T) {
	t.Parallel()

	ignored := newIgnorer([]string{"internal/a?c.go", "internal/foo**bar.go"})
	if !ignored.Matches("internal/abc.go") {
		t.Error("? did not match one character")
	}
	if ignored.Matches("internal/ac.go") {
		t.Error("? matched zero characters")
	}
	if !ignored.Matches("internal/foo/x/bar.go") {
		t.Error("** without a trailing slash did not cross directories")
	}
}

func TestParseCodecovIgnoreRejectsMalformedConfig(t *testing.T) {
	t.Parallel()

	if _, err := ParseCodecovIgnore([]byte("coverage: [\n")); err == nil {
		t.Error("ParseCodecovIgnore accepted malformed YAML")
	}
}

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

func TestHunkNewStart(t *testing.T) {
	t.Parallel()

	cases := []struct {
		line string
		want int
		ok   bool
	}{
		{"@@ -1,2 +3,4 @@", 3, true},
		{"@@ -1 +2 @@", 2, true},
		{"@@ short", 0, false},
		{"@@ -1,2 3,4 @@", 0, false},
		{"@@ -1,2 +x,4 @@", 0, false},
	}
	for _, c := range cases {
		got, ok := hunkNewStart(c.line)
		if got != c.want || ok != c.ok {
			t.Errorf("hunkNewStart(%q) = (%d, %v), want (%d, %v)", c.line, got, ok, c.want, c.ok)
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

func TestEvaluateMixedBlocks(t *testing.T) {
	t.Parallel()

	profile := strings.Join([]string{
		"mode: count",
		"example.com/fixture/internal/foo/foo.go:1.1,1.10 1 1",
		"example.com/fixture/internal/foo/foo.go:2.1,3.5 2 0",
		"example.com/fixture/internal/foo/foo.go:4.1,4.2 1 0",
		"example.com/fixture/internal/foo/foo.go:4.3,4.9 1 1",
		"example.com/fixture/internal/foo/foo.go:5.1,5.5 0 1",
		"example.com/fixture/internal/ignored/testmock.go:1.1,1.5 1 0",
		"example.com/fixture/test/scripts/x.go:1.1,1.5 1 0",
		"example.com/fixture/internal/other/other.go:1.1,2.2 2 0",
		"",
	}, "\n")
	diff := `diff --git a/internal/foo/foo.go b/internal/foo/foo.go
--- a/internal/foo/foo.go
+++ b/internal/foo/foo.go
@@ -0,0 +1,7 @@
+line one
+line two
+line three
+line four
+line five
+comment
+line seven
diff --git a/internal/foo/foo_test.go b/internal/foo/foo_test.go
--- a/internal/foo/foo_test.go
+++ b/internal/foo/foo_test.go
@@ -0,0 +1 @@
+test line
diff --git a/internal/ignored/testmock.go b/internal/ignored/testmock.go
--- a/internal/ignored/testmock.go
+++ b/internal/ignored/testmock.go
@@ -0,0 +1 @@
+ignored line
diff --git a/test/scripts/x.go b/test/scripts/x.go
--- a/test/scripts/x.go
+++ b/test/scripts/x.go
@@ -0,0 +1 @@
+test infra line
diff --git a/internal/other/other.go b/internal/other/other.go
--- a/internal/other/other.go
+++ b/internal/other/other.go
@@ -0,0 +1,2 @@
+first
+second
diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -0,0 +1 @@
+doc
`
	result, err := Evaluate([]byte(diff), []byte(profile), []byte(codecovIgnoreConfig), "example.com/fixture")
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	want := Result{
		Total:   6,
		Covered: 2,
		Uncovered: []Location{
			{Path: "internal/foo/foo.go", Line: 2},
			{Path: "internal/foo/foo.go", Line: 3},
			{Path: "internal/other/other.go", Line: 1},
			{Path: "internal/other/other.go", Line: 2},
		},
	}
	if result.Total != want.Total || result.Covered != want.Covered || !slices.Equal(result.Uncovered, want.Uncovered) {
		t.Errorf("result = %+v, want %+v", result, want)
	}
}

func TestEvaluateClean(t *testing.T) {
	t.Parallel()

	profile := "mode: set\nexample.com/fixture/a.go:1.1,1.3 1 1\n"
	diff := `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -0,0 +1 @@
+covered
`
	result, err := Evaluate([]byte(diff), []byte(profile), []byte(codecovIgnoreConfig), "example.com/fixture")
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if result.Total != 1 || result.Covered != 1 || len(result.Uncovered) != 0 {
		t.Errorf("result = %+v, want 1/1 covered and no uncovered lines", result)
	}
}

func TestEvaluateNoCoverableLines(t *testing.T) {
	t.Parallel()

	profile := "mode: set\nexample.com/fixture/a.go:1.1,1.3 1 1\n"
	diff := `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -0,0 +2 @@
+comment outside a block
`
	result, err := Evaluate([]byte(diff), []byte(profile), []byte(codecovIgnoreConfig), "example.com/fixture")
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if result.Total != 0 || result.Covered != 0 || len(result.Uncovered) != 0 {
		t.Errorf("result = %+v, want no coverable added lines", result)
	}
}

func TestEvaluateAbsentProfileFileHasNoCoverableLines(t *testing.T) {
	t.Parallel()

	profile := "mode: set\nexample.com/fixture/covered.go:1.1,1.3 1 1\n"
	diff := `diff --git a/internal/added/added.go b/internal/added/added.go
--- /dev/null
+++ b/internal/added/added.go
@@ -0,0 +1,2 @@
+package added
+func Added() {}
`
	result, err := Evaluate([]byte(diff), []byte(profile), []byte(codecovIgnoreConfig), "example.com/fixture")
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if result.Total != 0 || result.Covered != 0 || len(result.Uncovered) != 0 {
		t.Errorf("result = %+v, want no coverable lines for a file absent from the profile", result)
	}
}

func TestEvaluateRejectsMalformedProfile(t *testing.T) {
	t.Parallel()

	cases := []string{
		"",
		"example.com/fixture/a.go:1.1,1.3 1 1\n",
		"mode: set\nexample.com/fixture/a.go:bad 1 1\n",
		"mode: set\nexample.com/fixture/a.go:1.1,1.3 nope 1\n",
		"mode: set\nexample.com/fixture/a.go:1.1,1.3 999999999999999999999999999999 1\n",
	}
	for _, profile := range cases {
		if _, err := Evaluate(nil, []byte(profile), nil, "example.com/fixture"); err == nil {
			t.Errorf("Evaluate accepted malformed profile %q", profile)
		}
	}
}

func TestNormalizeProfilePath(t *testing.T) {
	t.Parallel()

	cases := []struct {
		path       string
		modulePath string
		want       string
	}{
		{"example.com/fixture/internal/a.go", "example.com/fixture", "internal/a.go"},
		{"internal/a.go", "", "internal/a.go"},
		{"other.example/b.go", "example.com/fixture", "other.example/b.go"},
	}
	for _, c := range cases {
		if got := normalizeProfilePath(c.path, c.modulePath); got != c.want {
			t.Errorf("normalizeProfilePath(%q, %q) = %q, want %q", c.path, c.modulePath, got, c.want)
		}
	}
}
