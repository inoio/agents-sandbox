package ciguards

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAlternationParts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		body string
		want []string
	}{
		{
			body: `^(docs/|\.agents/)|\.md$|^\.gitignore$`,
			want: []string{`^(docs/|\.agents/)`, `\.md$`, `^\.gitignore$`},
		},
		{body: `docs/|\.operator-shared/|Formula/`, want: []string{"docs/", `\.operator-shared/`, "Formula/"}},
		{body: `a`, want: []string{"a"}},
		{body: `a|`, want: []string{"a"}},
	}
	for _, tc := range cases {
		if got := alternationParts(tc.body); !slices.Equal(got, tc.want) {
			t.Errorf("alternationParts(%q) = %q, want %q", tc.body, got, tc.want)
		}
	}
}

func TestDirPrefixGlobs(t *testing.T) {
	t.Parallel()
	got := dirPrefixGlobs(`docs/|\.operator-shared/|Formula/`)
	want := []string{"docs/**", ".operator-shared/**", "Formula/**"}
	if !slices.Equal(got, want) {
		t.Fatalf("dirPrefixGlobs = %q, want %q", got, want)
	}
}

func TestRawConstant(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "rules.go")
	content := "package classify\nconst (\n\tPattern = `abc` + x\n)\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write rules: %v", err)
	}
	if got, ok := rawConstant(path, "Pattern"); !ok || got != "abc" {
		t.Fatalf("rawConstant = %q, %v; want abc, true", got, ok)
	}
	if _, ok := rawConstant(path, "Missing"); ok {
		t.Fatal("rawConstant(missing) succeeded")
	}
	bad := filepath.Join(dir, "bad.go")
	if err := os.WriteFile(bad, []byte("const Pattern = \"abc\"\n"), 0o600); err != nil {
		t.Fatalf("write bad: %v", err)
	}
	if _, ok := rawConstant(bad, "Pattern"); ok {
		t.Fatal("rawConstant accepted a non-raw literal")
	}
	if _, ok := rawConstant(filepath.Join(dir, "missing.go"), "Pattern"); ok {
		t.Fatal("rawConstant accepted a missing file")
	}
}

func TestContainsTrimmedLine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "classify.go")
	if err := os.WriteFile(path, []byte("  if code || docsPattern.MatchString(path) {\n"), 0o600); err != nil {
		t.Fatalf("write classify: %v", err)
	}
	if !containsTrimmedLine(path, "if code || docsPattern.MatchString(path) {") {
		t.Fatal("containsTrimmedLine missed the trimmed line")
	}
	if containsTrimmedLine(path, "missing") {
		t.Fatal("containsTrimmedLine matched an absent line")
	}
	if containsTrimmedLine(filepath.Join(dir, "missing.go"), "anything") {
		t.Fatal("containsTrimmedLine accepted a missing file")
	}
}

func TestGlobsFromPathsIgnore(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "workflow.yml")
	content := "on:\n  push:\n    paths-ignore:\n      - 'docs/**'\n      - '.gitignore'\n  pull_request:\n    paths-ignore:\n      - '**.md'\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write workflow: %v", err)
	}
	want := []string{"docs/**", ".gitignore", "--block--", "**.md"}
	if got := globsFromPathsIgnore(path); !slices.Equal(got, want) {
		t.Fatalf("globsFromPathsIgnore = %q, want %q", got, want)
	}
	if got := globsFromPathsIgnore(filepath.Join(filepath.Dir(path), "missing.yml")); got != nil {
		t.Fatalf("globsFromPathsIgnore missing = %q, want nil", got)
	}
}

func TestAssertPathsIgnoreBlocks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.yml")
	if err := os.WriteFile(empty, []byte("on:\n  push:\n"), 0o600); err != nil {
		t.Fatalf("write empty: %v", err)
	}
	emptyChecker := checker{root: dir, violations: nil}
	emptyChecker.assertPathsIgnoreBlocks("empty.yml", empty, 0)
	if len(emptyChecker.violations) != 0 {
		t.Fatalf("empty violations = %q, want none", emptyChecker.violations)
	}
	one := filepath.Join(dir, "one.yml")
	if err := os.WriteFile(one, []byte("on:\n  push:\n    paths-ignore:\n      - '**.md'\n"), 0o600); err != nil {
		t.Fatalf("write one: %v", err)
	}
	oneChecker := checker{root: dir, violations: nil}
	oneChecker.assertPathsIgnoreBlocks("one.yml", one, 1)
	if len(oneChecker.violations) != 1 ||
		!strings.HasPrefix(
			oneChecker.violations[0],
			"one.yml block 1: the non-code path set differs from the canonical set",
		) {
		t.Fatalf("one violations = %q", oneChecker.violations)
	}
	two := filepath.Join(dir, "two.yml")
	if err := os.WriteFile(
		two,
		[]byte(
			"on:\n  push:\n    paths-ignore:\n      - '**.md'\n  pull_request:\n    paths-ignore:\n      - '.gitignore'\n",
		),
		0o600,
	); err != nil {
		t.Fatalf("write two: %v", err)
	}
	twoChecker := checker{root: dir, violations: nil}
	twoChecker.assertPathsIgnoreBlocks("two.yml", two, 2)
	if len(twoChecker.violations) != 2 ||
		!strings.HasPrefix(
			twoChecker.violations[0],
			"two.yml block 1: the non-code path set differs from the canonical set",
		) ||
		!strings.HasPrefix(
			twoChecker.violations[1],
			"two.yml block 2: the non-code path set differs from the canonical set",
		) {
		t.Fatalf("two violations = %q", twoChecker.violations)
	}
}

func TestCanonicalDifference(t *testing.T) {
	t.Parallel()
	got := canonicalDifference([]string{"a", "b", "c"}, []string{"b", "d", "e"})
	want := "    - a\n    - c\n    + d\n    + e"
	if got != want {
		t.Fatalf("canonicalDifference = %q, want %q", got, want)
	}
	if got := canonicalDifference([]string{"a", "b"}, []string{"a", "b"}); got != "" {
		t.Fatalf("canonicalDifference equal = %q, want empty", got)
	}
}
