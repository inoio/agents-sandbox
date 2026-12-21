package changed

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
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

	t.Run("branch diff failure is returned", func(t *testing.T) {
		repo := newChangedRepo(t)
		corruptIndex(t, repo)
		_, err := Files(Options{Repo: repo, Base: "main", Mode: Branch})
		if err == nil {
			t.Fatal("expected an error from the failing diff")
		}
		if errors.Is(err, ErrUnresolvableBase) {
			t.Fatalf("err = %v, want the git failure rather than ErrUnresolvableBase", err)
		}
	})

	t.Run("local diff failure is returned", func(t *testing.T) {
		repo := newChangedRepo(t)
		corruptIndex(t, repo)
		if _, err := Files(Options{Repo: repo, Mode: Local}); err == nil {
			t.Fatal("expected an error from the failing diff")
		}
	})

	t.Run("untracked listing failure is returned", func(t *testing.T) {
		repo := newUnbornRepo(t)
		corruptIndex(t, repo)
		if _, err := Files(Options{Repo: repo, Mode: Local}); err == nil {
			t.Fatal("expected an error from the failing untracked listing")
		}
	})

	t.Run("unknown mode is rejected", func(t *testing.T) {
		_, err := Files(Options{Repo: newUnbornRepo(t), Mode: Mode("bogus")})
		if err == nil || !strings.Contains(err.Error(), "unknown mode: bogus") {
			t.Fatalf("err = %v, want unknown mode", err)
		}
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
		{
			name:  "empty path is skipped",
			files: []string{"", "README.md"},
			want:  []string{"docs-linkcheck"},
		},
		{
			name:  "exact named group selects its targets",
			files: []string{"ci/check-docs.sh"},
			want:  []string{"docs-linkcheck", "docs-linkcheck-test", "shell-portability", "shellcheck"},
		},
		{
			name:  "workflow selects actionlint and ci guards",
			files: []string{".github/workflows/ci.yml"},
			want:  []string{"actionlint", "ci-guards-check"},
		},
		{
			name:  "deadcode check selects its test",
			files: []string{"ci/deadcodecheck/report.txt"},
			want:  []string{"deadcode-test"},
		},
		{
			name:  "image data shell script selects the full check set",
			files: []string{"internal/sandbox/image/data/xdg-open.sh"},
			want: []string{
				"compile-all",
				"lint",
				"shell-portability",
				"shellcheck",
				"test",
				"validate-fmt",
			},
		},
		{
			name:  "shell script selects shell targets",
			files: []string{"scripts/foo.sh"},
			want:  []string{"shell-portability", "shellcheck"},
		},
		{
			name:  "devtool CLI selects changed harness tests",
			files: []string{"cmd/devtool/main.go"},
			want: []string{
				"changed-files-test",
				"changed-packages-test",
				"changed-targets-test",
				"compile-all",
				"docs-linkcheck",
				"lint-changed",
				"test",
				"validate-fmt",
			},
		},
		{
			name:  "devtool changed package selects changed harness tests",
			files: []string{"internal/devtool/changed/changed.go"},
			want: []string{
				"changed-files-test",
				"changed-packages-test",
				"changed-targets-test",
				"compile-all",
				"docs-linkcheck",
				"lint-changed",
				"test",
				"validate-fmt",
			},
		},
		{
			name:  "docs page selects docs",
			files: []string{"docs/guide.md"},
			want:  []string{"docs-linkcheck"},
		},
		{
			name:  "changelog fragment selects changelog",
			files: []string{"changelog.d/999.changed.md"},
			want:  []string{"changelog-check"},
		},
		{
			name:  "ignored config selects nothing",
			files: []string{".agents-sandbox/Dockerfile"},
			want:  nil,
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

	t.Run("non-Go change selects nothing", func(t *testing.T) {
		repo := newChangedPackagesRepo(t)
		write(t, repo, "README.md", "# t2\n")
		got, err := Packages(repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		assertLines(t, got)
	})

	t.Run("git failure propagates", func(t *testing.T) {
		repo := newChangedPackagesRepo(t)
		corruptIndex(t, repo)
		if _, err := Packages(repo, "", Local); err == nil {
			t.Fatal("expected the git failure")
		}
	})
}

func TestHasGoFile(t *testing.T) {
	t.Run("missing directory", func(t *testing.T) {
		if hasGoFile(filepath.Join(t.TempDir(), "missing")) {
			t.Fatal("hasGoFile reported a Go file in a missing directory")
		}
	})

	t.Run("no Go files", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "README.md", "# t\n")
		if hasGoFile(dir) {
			t.Fatal("hasGoFile reported a Go file in a non-Go directory")
		}
	})

	t.Run("dotfile is skipped", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, ".hidden.go", "package hidden\n")
		if hasGoFile(dir) {
			t.Fatal("hasGoFile counted a dotfile Go source")
		}
	})

	t.Run("Go file beside non-Go files", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "README.md", "# t\n")
		write(t, dir, "foo.go", "package foo\n")
		if !hasGoFile(dir) {
			t.Fatal("hasGoFile missed the Go file")
		}
	})
}

func TestFullTargets(t *testing.T) {
	t.Run("reads targets with MAKEFLAGS cleared", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "Makefile", "print-check-targets:\n\t@echo \"lint test lint-changed\"\n")
		t.Setenv("MAKEFLAGS", "-j2")
		got, err := FullTargets(dir, "")
		if err != nil {
			t.Fatalf("FullTargets: %v", err)
		}
		want := []string{"lint", "test", "lint-changed"}
		if !slices.Equal(got, want) {
			t.Fatalf("FullTargets = %v, want %v", got, want)
		}
	})

	t.Run("make failure is reported", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := FullTargets(dir, ""); err == nil {
			t.Fatal("expected make to fail without a Makefile")
		}
	})

	t.Run("empty target list is rejected", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "Makefile", "print-check-targets:\n\t@:\n")
		_, err := FullTargets(dir, "")
		if err == nil || err.Error() != "empty target list" {
			t.Fatalf("err = %v, want empty target list", err)
		}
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
		{"docs/*", "docs/", true},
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
