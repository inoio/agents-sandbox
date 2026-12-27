package scripts

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestChangelogPresenceTarget drives `make changelog-presence` against fixture
// git repositories with a copy of the checker the target runs. It pins the
// status handoff, the added-fragment presence rule, and the
// PR slug lookup (explicit or auto-detected through gh).
func TestChangelogPresenceTarget(t *testing.T) {
	t.Parallel()

	t.Run("branch mode accepts editing a fragment from the base", func(t *testing.T) {
		t.Parallel()
		repo := newChangelogPresenceRepo(t)
		repo.Write("changelog.d/1187.fixed.md", "Old entry. (#1187)\n")
		base := repo.Commit("base")
		repo.SetBranch("feature", base)
		repo.Checkout("feature")
		repo.Write("changelog.d/1187.fixed.md", "Edited entry. (#1187)\n")

		result := runRepositoryMake(t, repo.Dir(), nil,
			"MODE=branch", "BASE=main", "PR=1288", "changelog-presence")

		assertStatus(t, result, 0)
	})

	t.Run("an edited fragment does not count for a code change", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []string{"branch", "local"} {
			repo := newChangelogPresenceRepo(t)
			repo.Write("changelog.d/1187.fixed.md", "Old entry. (#1187)\n")
			repo.Write("internal/foo/foo.go", "package foo\n")
			base := repo.Commit("base")
			repo.SetBranch("feature", base)
			repo.Checkout("feature")
			repo.Write("changelog.d/1187.fixed.md", "Edited entry. (#1187)\n")
			repo.Write("internal/foo/foo.go", "package foo // x\n")

			result := runRepositoryMake(t, repo.Dir(), nil,
				"MODE="+mode, "BASE=main", "PR=1288", "changelog-presence")

			if result.Status == 0 {
				t.Fatalf("%s mode passed with only an edited fragment:\n%s", mode, result.Stdout)
			}
			assertContains(t, "output", result.Stdout+result.Stderr, "no changelog.d")
		}
	})

	t.Run("branch mode checks the auto-detected PR slug", func(t *testing.T) {
		t.Parallel()
		repo := newChangelogPresenceRepo(t)
		base := repo.Commit("base")
		repo.SetBranch("feature", base)
		repo.Checkout("feature")
		repo.Write("changelog.d/431.added.md", "Entry. (#431)\n")
		ghDir := fakePRNumberGh(t, "432")

		result := runRepositoryMake(t, repo.Dir(), map[string]string{
			"PATH": ghDir + string(os.PathListSeparator) + envOption("PATH"),
		}, "MODE=branch", "BASE=main", "changelog-presence")

		if result.Status == 0 {
			t.Fatalf("wrong slug passed with auto-detected PR:\n%s", result.Stdout)
		}
		assertContains(t, "output", result.Stdout+result.Stderr, "not the pull-request number '432'")
	})

	t.Run("branch mode accepts a fragment matching the auto-detected PR", func(t *testing.T) {
		t.Parallel()
		repo := newChangelogPresenceRepo(t)
		repo.Write("internal/foo/foo.go", "package foo\n")
		base := repo.Commit("base")
		repo.SetBranch("feature", base)
		repo.Checkout("feature")
		repo.Write("internal/foo/foo.go", "package foo // x\n")
		repo.Write("changelog.d/432.added.md", "Entry. (#432)\n")
		ghDir := fakePRNumberGh(t, "432")

		result := runRepositoryMake(t, repo.Dir(), map[string]string{
			"PATH": ghDir + string(os.PathListSeparator) + envOption("PATH"),
		}, "MODE=branch", "BASE=main", "changelog-presence")

		assertStatus(t, result, 0)
	})

	t.Run("explicit PR overrides the auto-detected number", func(t *testing.T) {
		t.Parallel()
		repo := newChangelogPresenceRepo(t)
		base := repo.Commit("base")
		repo.SetBranch("feature", base)
		repo.Checkout("feature")
		repo.Write("changelog.d/431.added.md", "Entry. (#431)\n")
		ghDir := fakePRNumberGh(t, "999")

		result := runRepositoryMake(t, repo.Dir(), map[string]string{
			"PATH": ghDir + string(os.PathListSeparator) + envOption("PATH"),
		}, "MODE=branch", "BASE=main", "PR=431", "changelog-presence")

		assertStatus(t, result, 0)
	})

	t.Run("branch mode accepts a branch-added fragment edited later", func(t *testing.T) {
		t.Parallel()
		repo := newChangelogPresenceRepo(t)
		base := repo.Commit("base")
		repo.SetBranch("feature", base)
		repo.Checkout("feature")
		repo.Write("changelog.d/432.added.md", "Entry. (#432)\n")
		repo.Commit("add fragment")
		repo.Write("changelog.d/432.added.md", "Refined entry. (#432)\n")

		result := runRepositoryMake(t, repo.Dir(), nil,
			"MODE=branch", "BASE=main", "PR=432", "changelog-presence")

		assertStatus(t, result, 0)
	})

	t.Run("local mode ignores a non-matching auto-detected PR slug", func(t *testing.T) {
		t.Parallel()
		repo := newChangelogPresenceRepo(t)
		base := repo.Commit("base")
		repo.SetBranch("feature", base)
		repo.Checkout("feature")
		repo.Write("changelog.d/1288.changed.md", "Entry. (#1288)\n")
		ghDir := fakePRNumberGh(t, "999")

		result := runRepositoryMake(t, repo.Dir(), map[string]string{
			"PATH": ghDir + string(os.PathListSeparator) + envOption("PATH"),
		}, "MODE=local", "changelog-presence")

		assertStatus(t, result, 0)
	})

	t.Run("local mode allows editing a fragment already at HEAD", func(t *testing.T) {
		t.Parallel()
		repo := newChangelogPresenceRepo(t)
		repo.Write("changelog.d/1288.changed.md", "Entry. (#1288)\n")
		base := repo.Commit("base")
		repo.SetBranch("feature", base)
		repo.Checkout("feature")
		repo.Write("changelog.d/1288.changed.md", "Refined entry. (#1288)\n")

		result := runRepositoryMake(t, repo.Dir(), nil,
			"MODE=local", "PR=1288", "changelog-presence")

		assertStatus(t, result, 0)
	})
}

// newChangelogPresenceRepo builds an empty fixture repository carrying a copy
// of the checker and devtool launcher the changelog-presence target invokes.
// They are committed as base members so the fixture repo's own diff never
// includes them; devtool is supplied through the DEVTOOL environment by
// runRepositoryMake.
func newChangelogPresenceRepo(t *testing.T) *Repo {
	t.Helper()
	repo := New(t)
	for _, relative := range []string{"ci/check-changelog.sh", "scripts/devtool.sh"} {
		data, err := os.ReadFile(filepath.Join(repositoryRoot(t), relative))
		if err != nil {
			t.Fatalf("read %s: %v", relative, err)
		}
		destination := filepath.Join(repo.Dir(), relative)
		if err := os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
			t.Fatalf("create %s: %v", filepath.Dir(destination), err)
		}
		testutil.WriteExecutable(t, destination, data)
	}
	return repo
}

// fakePRNumberGh creates a PATH directory with a gh stub that prints number for
// `gh pr view --json number --jq .number`.
func fakePRNumberGh(t *testing.T, number string) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "gh")
	source := "#!/bin/sh\nprintf '%s\\n' " + number + "\n"
	testutil.WriteExecutable(t, script, []byte(source))
	return dir
}

// runRepositoryMake runs a target from the repository Makefile inside dir,
// supplying the lazily built devtool binary through DEVTOOL.
func runRepositoryMake(t *testing.T, dir string, extraEnv map[string]string, args ...string) ScriptResult {
	t.Helper()
	root := repositoryRoot(t)
	if _, err := os.ReadFile(filepath.Join(root, "Makefile")); err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	trackDevtoolInputs(t, root)
	overlay := map[string]string{"DEVTOOL": devtoolBinary(t)}
	maps.Copy(overlay, extraEnv)
	return runMakeTarget(t, dir, overlay, args...)
}
