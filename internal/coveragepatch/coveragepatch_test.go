package coveragepatch

import (
	"slices"
	"strings"
	"testing"
)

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
