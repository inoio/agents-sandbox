package scripts

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
)

// TestChangelogHistory drives ci/changelog-history.sh against real git fixtures:
// the history it prints must let ci/check-changelog.sh exempt only paths every
// touching commit attributes to a dependency bot. Rename detection and merge
// conflict-resolution edits are the two cases a plain `git log --name-only`
// gets wrong.
func TestChangelogHistory(t *testing.T) {
	t.Parallel()

	t.Run("clean merge keeps the bot exemption", func(t *testing.T) {
		t.Parallel()
		repo := New(t)
		repo.Write("go.mod", "base\n")
		base := repo.Commit("base")

		repo.SetBranch("bot", base)
		repo.Checkout("bot")
		repo.Write("go.mod", "bumped\n")
		bot := repo.CommitAs("dependabot[bot]", "49699333+dependabot[bot]@users.noreply.github.com", "Bump go.mod")

		repo.Checkout("main")
		repo.Write("docs/note.md", "note\n")
		mainTip := repo.Commit("note")

		merge := repo.MergeCommit("Merge bot branch", mainTip, bot)

		history := runChangelogHistory(t, repo, base, merge)
		assertStatus(t, history, 0)
		assertContains(t, "stdout", history.Stdout, "go.mod")
		assertContains(t, "stdout", history.Stdout, "\x1edependabot[bot]")

		result := changelogWithHistory(t, repo.Dir(), history.Stdout, "go.mod")
		assertStatus(t, result, 0)
	})

	t.Run("clean merge of separate bot hunks keeps the exemption", func(t *testing.T) {
		t.Parallel()
		repo := New(t)
		repo.Write("go.mod", "a=base\nb=base\nc=base\nd=base\ne=base\n")
		base := repo.Commit("base")

		repo.SetBranch("bot-one", base)
		repo.Checkout("bot-one")
		repo.Write("go.mod", "a=bot\nb=base\nc=base\nd=base\ne=base\n")
		botOne := repo.CommitAs("dependabot[bot]", "49699333+dependabot[bot]@users.noreply.github.com", "Bump a")

		repo.SetBranch("bot-two", base)
		repo.Checkout("bot-two")
		repo.Write("go.mod", "a=base\nb=base\nc=base\nd=base\ne=bot\n")
		botTwo := repo.CommitAs("dependabot[bot]", "49699333+dependabot[bot]@users.noreply.github.com", "Bump e")

		// The union is what Git merges automatically; the merge commit's tree
		// matches it, so the merge contributes no authorship of its own.
		repo.SetBranch("union", botOne)
		repo.Checkout("union")
		repo.Write("go.mod", "a=bot\nb=base\nc=base\nd=base\ne=bot\n")
		union := repo.Commit("union")

		repo.Checkout("bot-one")
		merge := repo.MergeCommitWithTreeAs(
			"Test User", "test@example.com", "Merge bot branches", botOne, botTwo, union,
		)

		history := runChangelogHistory(t, repo, base, merge)
		assertStatus(t, history, 0)
		if strings.Contains(history.Stdout, "\x1eTest User") {
			t.Errorf("history attributes the clean merge to the merger:\n%s", history.Stdout)
		}

		result := changelogWithHistory(t, repo.Dir(), history.Stdout, "go.mod")
		assertStatus(t, result, 0)
	})

	t.Run("merge conflict-resolution edit needs a fragment", func(t *testing.T) {
		t.Parallel()
		repo := New(t)
		repo.Write("go.mod", "base\n")
		base := repo.Commit("base")

		repo.SetBranch("bot", base)
		repo.Checkout("bot")
		repo.Write("go.mod", "bumped\n")
		bot := repo.CommitAs("dependabot[bot]", "49699333+dependabot[bot]@users.noreply.github.com", "Bump go.mod")

		// A merge's own resolution can differ from both parents. The tree
		// source is reachable from neither parent, so only --cc attributes it.
		repo.SetBranch("resolution", bot)
		repo.Checkout("resolution")
		repo.Write("go.mod", "resolved\n")
		resolved := repo.Commit("resolve")

		repo.Checkout("main")
		mainTip := repo.Commit("note")
		merge := repo.MergeCommitWithTreeAs(
			"Test User", "test@example.com", "Merge bot branch", mainTip, bot, resolved,
		)

		history := runChangelogHistory(t, repo, base, merge)
		assertStatus(t, history, 0)
		assertContains(t, "stdout", history.Stdout, "\x1eTest User")

		result := changelogWithHistory(t, repo.Dir(), history.Stdout, "go.mod")
		assertStatus(t, result, 1)
		assertContains(t, "output", changelogOutput(result), "no changelog.d")
	})

	t.Run("force update gives no attribution", func(t *testing.T) {
		t.Parallel()
		repo := New(t)
		repo.Write("go.mod", "base\n")
		first := repo.Commit("base")
		repo.Write("go.mod", "bumped\n")
		bot := repo.CommitAs("dependabot[bot]", "49699333+dependabot[bot]@users.noreply.github.com", "Bump go.mod")

		// Moving from the bot tip back to its parent is not a descendant
		// update: the endpoint diff also drops the bot commit, so one-sided
		// attribution must not exempt the path.
		history := runChangelogHistory(t, repo, bot, first)
		assertStatus(t, history, 0)
		if strings.TrimSpace(history.Stdout) != "" {
			t.Errorf("history attributed a non-descendant update:\n%s", history.Stdout)
		}

		result := changelogWithHistory(t, repo.Dir(), history.Stdout, "go.mod")
		assertStatus(t, result, 1)
		assertContains(t, "output", changelogOutput(result), "no changelog.d")
	})

	t.Run("rename lists both paths", func(t *testing.T) {
		t.Parallel()
		repo := New(t)
		repo.Write("old.go", "package old\n")
		base := repo.Commit("base")

		repo.SetBranch("bot", base)
		repo.Checkout("bot")
		repo.Rename("old.go", "new.go")
		renamed := repo.CommitAs("dependabot[bot]", "49699333+dependabot[bot]@users.noreply.github.com", "Rename")

		history := runChangelogHistory(t, repo, base, renamed)
		assertStatus(t, history, 0)
		assertContains(t, "stdout", history.Stdout, "old.go")
		assertContains(t, "stdout", history.Stdout, "new.go")

		result := changelogWithHistory(t, repo.Dir(), history.Stdout, "old.go", "new.go")
		assertStatus(t, result, 0)
	})
}

// runChangelogHistory runs ci/changelog-history.sh over BASE..HEAD in the repo.
func runChangelogHistory(t *testing.T, repo *Repo, base, head plumbing.Hash) ScriptResult {
	t.Helper()
	script := filepath.Join(repositoryRoot(t), "ci", "changelog-history.sh")
	return RunScript(t, repo.Dir(), nil, script, base.String(), head.String())
}

// changelogWithHistory runs the checker with a --changed list and the history
// text the script printed.
func changelogWithHistory(t *testing.T, root, history string, paths ...string) ScriptResult {
	t.Helper()
	historyFile := filepath.Join(t.TempDir(), "history.txt")
	writeDoc(t, historyFile, history)
	args := append(changelogChangedPath(t, paths...), "--history", historyFile)
	return runChangelog(t, root, args...)
}
