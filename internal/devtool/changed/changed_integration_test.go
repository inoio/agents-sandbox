//go:build integration

package changed

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	devtoolgit "github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func isolateGitEnvironment(t *testing.T) {
	t.Helper()
	original := os.Environ()
	isolated := testutil.GitIsolationEnvironment(original)
	originalValues := make(map[string]string, len(original))
	for _, entry := range original {
		name, value, _ := strings.Cut(entry, "=")
		originalValues[name] = value
	}
	isolatedValues := make(map[string]string, len(isolated))
	for _, entry := range isolated {
		name, value, _ := strings.Cut(entry, "=")
		isolatedValues[name] = value
	}
	for name, value := range originalValues {
		if _, kept := isolatedValues[name]; !kept {
			_ = os.Unsetenv(name)
			//nolint:usetesting // t.Setenv from a cleanup registers its own cleanup that undoes the restore
			t.Cleanup(func() { _ = os.Setenv(name, value) })
		}
	}
	for name, value := range isolatedValues {
		if previous, existed := originalValues[name]; !existed || previous != value {
			t.Setenv(name, value)
		}
	}
}

func TestIntegrationFiles(t *testing.T) {
	isolateGitEnvironment(t)

	t.Run("local modified and untracked", func(t *testing.T) {
		repo := newChangedRepo(t)
		write(t, repo, "internal/foo/foo.go", "package foo // changed\n")
		write(t, repo, "internal/new.go", "package new\n")

		got, err := Files(context.Background(), devtoolgit.DefaultRunner(), Options{Repo: repo, Mode: Local})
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

		got, err := Files(
			context.Background(),
			devtoolgit.DefaultRunner(),
			Options{Repo: repo, Mode: Local, WithStatus: true},
		)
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
		got, err := Files(
			context.Background(),
			devtoolgit.DefaultRunner(),
			Options{Repo: repo, Base: "main", Mode: Branch},
		)
		if err != nil {
			t.Fatalf("Files: %v", err)
		}
		assertLines(t, got, "internal/extra.go", "internal/foo/foo.go")
	})

	t.Run("missing base is ErrUnresolvableBase", func(t *testing.T) {
		repo := newChangedRepo(t)
		_, err := Files(
			context.Background(),
			devtoolgit.DefaultRunner(),
			Options{Repo: repo, Base: "no-such-ref", Mode: Branch},
		)
		if !errors.Is(err, ErrUnresolvableBase) {
			t.Fatalf("err = %v, want ErrUnresolvableBase", err)
		}
	})

	t.Run("unborn local head lists untracked", func(t *testing.T) {
		repo := newUnbornRepo(t)
		write(t, repo, "new.go", "package new\n")
		got, err := Files(context.Background(), devtoolgit.DefaultRunner(), Options{Repo: repo, Mode: Local})
		if err != nil {
			t.Fatalf("Files: %v", err)
		}
		assertLines(t, got, "new.go")
	})

	t.Run("branch diff failure is returned", func(t *testing.T) {
		repo := newChangedRepo(t)
		corruptIndex(t, repo)
		_, err := Files(
			context.Background(),
			devtoolgit.DefaultRunner(),
			Options{Repo: repo, Base: "main", Mode: Branch},
		)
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
		if _, err := Files(
			context.Background(),
			devtoolgit.DefaultRunner(),
			Options{Repo: repo, Mode: Local},
		); err == nil {
			t.Fatal("expected an error from the failing diff")
		}
	})

	t.Run("untracked listing failure is returned", func(t *testing.T) {
		repo := newUnbornRepo(t)
		corruptIndex(t, repo)
		if _, err := Files(
			context.Background(),
			devtoolgit.DefaultRunner(),
			Options{Repo: repo, Mode: Local},
		); err == nil {
			t.Fatal("expected an error from the failing untracked listing")
		}
	})

	t.Run("unknown mode is rejected", func(t *testing.T) {
		_, err := Files(
			context.Background(),
			devtoolgit.DefaultRunner(),
			Options{Repo: newUnbornRepo(t), Mode: Mode("bogus")},
		)
		if err == nil || !strings.Contains(err.Error(), "unknown mode: bogus") {
			t.Fatalf("err = %v, want unknown mode", err)
		}
	})
}

func TestIntegrationPackages(t *testing.T) {
	isolateGitEnvironment(t)

	t.Run("modified Go selects its directory", func(t *testing.T) {
		repo := newChangedPackagesRepo(t)
		write(t, repo, "internal/foo/foo.go", "package foo // changed\n")
		write(t, repo, "internal/foo/extra.go", "package foo\n")
		got, err := Packages(context.Background(), devtoolgit.DefaultRunner(), repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		assertLines(t, got, "./internal/foo")
	})

	t.Run("module input selects the whole module", func(t *testing.T) {
		repo := newChangedPackagesRepo(t)
		write(t, repo, "go.mod", "module example.com/x\n")
		got, err := Packages(context.Background(), devtoolgit.DefaultRunner(), repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		assertLines(t, got, "./...")
	})

	t.Run("unresolvable base selects the whole module", func(t *testing.T) {
		repo := newChangedPackagesRepo(t)
		got, err := Packages(context.Background(), devtoolgit.DefaultRunner(), repo, "no-such-ref", Branch)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		assertLines(t, got, "./...")
	})

	t.Run("nested module and deleted package are skipped", func(t *testing.T) {
		repo := newChangedPackagesRepo(t)
		write(t, repo, "nested/module/main.go", "package main // x\n")
		remove(t, repo, "internal/solo/solo.go")
		got, err := Packages(context.Background(), devtoolgit.DefaultRunner(), repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		assertLines(t, got)
	})

	t.Run("non-Go change selects nothing", func(t *testing.T) {
		repo := newChangedPackagesRepo(t)
		write(t, repo, "README.md", "# t2\n")
		got, err := Packages(context.Background(), devtoolgit.DefaultRunner(), repo, "", Local)
		if err != nil {
			t.Fatalf("Packages: %v", err)
		}
		assertLines(t, got)
	})

	t.Run("git failure propagates", func(t *testing.T) {
		repo := newChangedPackagesRepo(t)
		corruptIndex(t, repo)
		if _, err := Packages(context.Background(), devtoolgit.DefaultRunner(), repo, "", Local); err == nil {
			t.Fatal("expected the git failure")
		}
	})
}

func TestIntegrationFullTargets(t *testing.T) {
	t.Run("reads targets with MAKEFLAGS cleared", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "Makefile", "print-check-targets:\n\t@echo \"lint test lint-changed\"\n")
		t.Setenv("MAKEFLAGS", "-j2")
		got, err := FullTargets(context.Background(), proc.Default(), dir, "")
		if err != nil {
			t.Fatalf("FullTargets: %v", err)
		}
		want := []string{"lint", "test", "lint-changed"}
		if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
			t.Fatalf("FullTargets = %v, want %v", got, want)
		}
	})

	t.Run("make failure is reported", func(t *testing.T) {
		if _, err := FullTargets(context.Background(), proc.Default(), t.TempDir(), ""); err == nil {
			t.Fatal("expected make to fail without a Makefile")
		}
	})

	t.Run("empty target list is rejected", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "Makefile", "print-check-targets:\n\t@:\n")
		_, err := FullTargets(context.Background(), proc.Default(), dir, "")
		if err == nil || err.Error() != "empty target list" {
			t.Fatalf("err = %v, want empty target list", err)
		}
	})
}
