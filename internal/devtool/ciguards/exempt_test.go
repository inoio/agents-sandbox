package ciguards

import (
	"os"
	"path/filepath"
	"slices"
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

func TestGlobsFromChangelogCheck(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	missing := checker{root: dir, violations: nil}
	if got := missing.globsFromChangelogCheck(filepath.Join(dir, "missing.sh")); got != nil {
		t.Fatalf("globsFromChangelogCheck missing = %q, want nil", got)
	}
	if len(missing.violations) != 1 || missing.violations[0] != "check-changelog.sh: presence condition not found" {
		t.Fatalf("missing violations = %q", missing.violations)
	}
	conditionless := checker{root: dir, violations: nil}
	path := filepath.Join(dir, "conditionless.sh")
	if err := os.WriteFile(path, []byte("#!/usr/bin/env bash\ntrue\n"), 0o600); err != nil {
		t.Fatalf("write conditionless: %v", err)
	}
	if got := conditionless.globsFromChangelogCheck(path); got != nil {
		t.Fatalf("globsFromChangelogCheck conditionless = %q, want nil", got)
	}
	if len(conditionless.violations) != 1 ||
		conditionless.violations[0] != "check-changelog.sh: presence condition not found" {
		t.Fatalf("conditionless violations = %q", conditionless.violations)
	}
}
