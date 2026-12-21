package changed

import (
	"errors"
	"slices"
	"testing"
)

func TestFiles(t *testing.T) {
	t.Run("local modified and untracked", func(t *testing.T) {
		repo := newChangedRepo(t)
		write(t, repo, "internal/foo/foo.go", "package foo // changed\n")
		write(t, repo, "internal/new.go", "package new\n")

		got, err := Files(Options{Repo: repo, Mode: Local})
		if err != nil {
			t.Fatalf("Files: %v", err)
		}
		assertLines(t, got, "internal/foo/foo.go", "internal/new.go")
	})

	t.Run("status prefixes modified deleted and untracked", func(t *testing.T) {
		repo := newChangedRepo(t)
		write(t, repo, "internal/foo/foo.go", "package foo // changed\n")
		remove(t, repo, "docs/guide.md")
		write(t, repo, "internal/new.go", "package new\n")

		got, err := Files(Options{Repo: repo, Mode: Local, WithStatus: true})
		if err != nil {
			t.Fatalf("Files: %v", err)
		}
		assertLines(t, got,
			"M\tinternal/foo/foo.go",
			"D\tdocs/guide.md",
			"??\tinternal/new.go",
		)
	})

	t.Run("branch uses merge base", func(t *testing.T) {
		repo := newDivergedChangedRepo(t)
		got, err := Files(Options{Repo: repo, Base: "main", Mode: Branch})
		if err != nil {
			t.Fatalf("Files: %v", err)
		}
		assertLines(t, got, "internal/extra.go", "internal/foo/foo.go")
	})

	t.Run("missing base is ErrUnresolvableBase", func(t *testing.T) {
		repo := newChangedRepo(t)
		_, err := Files(Options{Repo: repo, Base: "no-such-ref", Mode: Branch})
		if !errors.Is(err, ErrUnresolvableBase) {
			t.Fatalf("err = %v, want ErrUnresolvableBase", err)
		}
	})

	t.Run("unborn local head lists untracked", func(t *testing.T) {
		repo := newUnbornRepo(t)
		write(t, repo, "new.go", "package new\n")
		got, err := Files(Options{Repo: repo, Mode: Local})
		if err != nil {
			t.Fatalf("Files: %v", err)
		}
		assertLines(t, got, "new.go")
	})
}

func TestMapTargets(t *testing.T) {
	all := []string{"validate-fmt", "lint", "lint-changed", "test", "compile-all"}
	cases := []struct {
		name  string
		files []string
		want  []string
	}{
		{
			name:  "go file",
			files: []string{"internal/foo/foo.go"},
			want:  []string{"compile-all", "docs-linkcheck", "lint-changed", "test", "validate-fmt"},
		},
		{
			name:  "module input drops scoped lint",
			files: []string{"go.mod", "internal/foo/foo.go"},
			want:  []string{"compile-all", "docs-linkcheck", "lint", "test", "validate-fmt"},
		},
		{
			name:  "nested go under cmd also matches cmd wildcard",
			files: []string{"cmd/sub/main.go"},
			want:  []string{"compile-all", "docs-linkcheck", "lint-changed", "test", "validate-fmt"},
		},
		{
			name:  "root markdown selects docs",
			files: []string{"README.md"},
			want:  []string{"docs-linkcheck"},
		},
		{
			name:  "nested markdown selects nothing",
			files: []string{".github/PULL_REQUEST_TEMPLATE.md"},
			want:  nil,
		},
		{
			name:  "operator brain selects brain check",
			files: []string{".operator-shared/specs/x.md"},
			want:  []string{"brain-check"},
		},
		{
			name:  "unknown path selects all targets",
			files: []string{"Makefile"},
			want:  []string{"compile-all", "lint", "test", "validate-fmt"},
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got := MapTargets(tt.files, all)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("MapTargets = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPackages(t *testing.T) {
	t.Run("modified Go selects its directory", func(t *testing.T) {
		repo := newChangedPackagesRepo(t)
		write(t, repo, "internal/foo/foo.go", "package foo // changed\n")
		write(t, repo, "internal/foo/extra.go", "package foo\n")
		got, err := Packages(repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		assertLines(t, got, "./internal/foo")
	})

	t.Run("module input selects the whole module", func(t *testing.T) {
		repo := newChangedPackagesRepo(t)
		write(t, repo, "go.mod", "module example.com/x\n")
		got, err := Packages(repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		assertLines(t, got, "./...")
	})

	t.Run("unresolvable base selects the whole module", func(t *testing.T) {
		repo := newChangedPackagesRepo(t)
		got, err := Packages(repo, "no-such-ref", Branch)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		assertLines(t, got, "./...")
	})

	t.Run("nested module and deleted package are skipped", func(t *testing.T) {
		repo := newChangedPackagesRepo(t)
		write(t, repo, "nested/module/main.go", "package main // x\n")
		remove(t, repo, "internal/solo/solo.go")
		got, err := Packages(repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		assertLines(t, got)
	})
}

func TestShellMatch(t *testing.T) {
	cases := []struct {
		pattern string
		name    string
		want    bool
	}{
		{"*.go", "internal/foo/foo.go", true},
		{"cmd/*.go", "cmd/app/main.go", true},
		{"cmd/*.go", "cmd/nested/app/main.go", true},
		{"*/*.md", ".github/PULL_REQUEST_TEMPLATE.md", true},
		{"*/*.md", "README.md", false},
		{"internal/*.go", "docs/readme.md", false},
	}
	for _, tc := range cases {
		if got := shellMatch(tc.pattern, tc.name); got != tc.want {
			t.Errorf("shellMatch(%q, %q) = %v, want %v", tc.pattern, tc.name, got, tc.want)
		}
	}
}

func TestSelectAll(t *testing.T) {
	got := SelectAll([]string{"validate-fmt", "lint", "lint-changed", "test"})
	want := []string{"lint", "test", "validate-fmt"}
	if !slices.Equal(got, want) {
		t.Fatalf("SelectAll = %v, want %v", got, want)
	}
}

func assertLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	sortedGot := slices.Clone(got)
	sortedWant := slices.Clone(want)
	slices.Sort(sortedGot)
	slices.Sort(sortedWant)
	if !slices.Equal(sortedGot, sortedWant) {
		t.Fatalf("lines = %v, want %v", got, want)
	}
}
