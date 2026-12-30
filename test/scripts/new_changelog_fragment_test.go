package scripts

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

func TestNewChangelogFragment(t *testing.T) {
	t.Parallel()
	binDir := BinDir(t, "gh")

	t.Run("creates the next-numbered fragment", func(t *testing.T) {
		t.Parallel()
		repo := testutil.InitRepo(t)
		argvPath := filepath.Join(t.TempDir(), "argv.txt")

		result := runNewFragment(t, repo, binDir, argvPath, "1052", "added", "Entry text.")

		destination := filepath.Join(repo, "changelog.d", "1053.added.md")
		resolved, err := filepath.EvalSymlinks(repo)
		if err != nil {
			t.Fatalf("resolve repo path: %v", err)
		}
		want := filepath.Join(resolved, "changelog.d", "1053.added.md") + "\n"
		assertStatus(t, result, 0)
		if result.Stdout != want {
			t.Errorf("stdout = %q, want %q", result.Stdout, want)
		}
		if content := readText(t, destination); content != "Entry text. (#1053)\n" {
			t.Errorf("fragment = %q, want %q", content, "Entry text. (#1053)\n")
		}
		argv := readText(t, argvPath)
		assertContains(t, "argv", argv,
			"api repos/{owner}/{repo}/issues?state=all&sort=created&direction=desc&per_page=1")
		assertContains(t, "argv", argv, "if length == 0 then 0 else .[0].number end")
	})

	t.Run("explicit number skips the API", func(t *testing.T) {
		t.Parallel()
		repo := testutil.InitRepo(t)

		result := runNewFragment(t, repo, binDir, "", "fail", "fixed", "Fix.", "700")

		destination := filepath.Join(repo, "changelog.d", "700.fixed.md")
		assertStatus(t, result, 0)
		if content := readText(t, destination); content != "Fix. (#700)\n" {
			t.Errorf("fragment = %q, want %q", content, "Fix. (#700)\n")
		}
	})

	t.Run("keeps an existing reference", func(t *testing.T) {
		t.Parallel()
		repo := testutil.InitRepo(t)

		result := runNewFragment(t, repo, binDir, "", "fail", "fixed", "Fix. (#42)", "700")

		destination := filepath.Join(repo, "changelog.d", "700.fixed.md")
		assertStatus(t, result, 0)
		if content := readText(t, destination); content != "Fix. (#42)\n" {
			t.Errorf("fragment = %q, want %q", content, "Fix. (#42)\n")
		}
	})

	t.Run("empty repository numbers the first fragment one", func(t *testing.T) {
		t.Parallel()
		repo := testutil.InitRepo(t)

		result := runNewFragment(t, repo, binDir, "", "0", "docs", "First entry.")

		destination := filepath.Join(repo, "changelog.d", "1.docs.md")
		assertStatus(t, result, 0)
		if content := readText(t, destination); content != "First entry. (#1)\n" {
			t.Errorf("fragment = %q, want %q", content, "First entry. (#1)\n")
		}
	})

	t.Run("rejects an unknown type", func(t *testing.T) {
		t.Parallel()
		repo := testutil.InitRepo(t)

		result := runNewFragment(t, repo, binDir, "", "fail", "bogus", "Text.")

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "usage:")
		if _, err := os.Stat(filepath.Join(repo, "changelog.d")); !os.IsNotExist(err) {
			t.Errorf("changelog.d created on a rejected type: %v", err)
		}
	})

	t.Run("refuses to overwrite a fragment", func(t *testing.T) {
		t.Parallel()
		repo := testutil.InitRepo(t)
		destination := filepath.Join(repo, "changelog.d", "700.fixed.md")
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			t.Fatalf("create changelog.d: %v", err)
		}
		if err := os.WriteFile(destination, []byte("Existing.\n"), 0o644); err != nil {
			t.Fatalf("seed fragment: %v", err)
		}

		result := runNewFragment(t, repo, binDir, "", "fail", "fixed", "Fix.", "700")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "already exists")
		if content := readText(t, destination); content != "Existing.\n" {
			t.Errorf("fragment = %q, want it unchanged", content)
		}
	})

	t.Run("writes at the repository root from a subdirectory", func(t *testing.T) {
		t.Parallel()
		repo := testutil.InitRepo(t)
		subdirectory := filepath.Join(repo, "sub")
		if err := os.MkdirAll(subdirectory, 0o755); err != nil {
			t.Fatalf("create subdirectory: %v", err)
		}

		result := runNewFragment(t, subdirectory, binDir, "", "1052", "added", "Entry text.")

		destination := filepath.Join(repo, "changelog.d", "1053.added.md")
		resolved, err := filepath.EvalSymlinks(repo)
		if err != nil {
			t.Fatalf("resolve repo path: %v", err)
		}
		want := filepath.Join(resolved, "changelog.d", "1053.added.md") + "\n"
		assertStatus(t, result, 0)
		if result.Stdout != want {
			t.Errorf("stdout = %q, want %q", result.Stdout, want)
		}
		if content := readText(t, destination); content != "Entry text. (#1053)\n" {
			t.Errorf("fragment = %q, want %q", content, "Entry text. (#1053)\n")
		}
	})

	t.Run("treats a leading-zero latest number as decimal", func(t *testing.T) {
		t.Parallel()
		repo := testutil.InitRepo(t)

		result := runNewFragment(t, repo, binDir, "", "0100", "fixed", "Fix.")

		destination := filepath.Join(repo, "changelog.d", "101.fixed.md")
		assertStatus(t, result, 0)
		if content := readText(t, destination); content != "Fix. (#101)\n" {
			t.Errorf("fragment = %q, want %q", content, "Fix. (#101)\n")
		}
	})

	t.Run("rejects an invalid number", func(t *testing.T) {
		t.Parallel()
		repo := testutil.InitRepo(t)

		result := runNewFragment(t, repo, binDir, "", "fail", "fixed", "Fix.", "0")

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "positive integer")
		if _, err := os.Stat(filepath.Join(repo, "changelog.d")); !os.IsNotExist(err) {
			t.Errorf("changelog.d created for an invalid number: %v", err)
		}
	})

	t.Run("rejects a non-numeric API response", func(t *testing.T) {
		t.Parallel()
		repo := testutil.InitRepo(t)

		result := runNewFragment(t, repo, binDir, "", "garbage", "fixed", "Fix.")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "unusable API response")
		if _, err := os.Stat(filepath.Join(repo, "changelog.d")); !os.IsNotExist(err) {
			t.Errorf("changelog.d created for a non-numeric response: %v", err)
		}
	})

	t.Run("gh failure propagates", func(t *testing.T) {
		t.Parallel()
		repo := testutil.InitRepo(t)

		result := runNewFragment(t, repo, binDir, "", "fail", "fixed", "Fix.")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "network down")
	})

	t.Run("help", func(t *testing.T) {
		t.Parallel()
		result := RunDevtool(t, t.TempDir(), nil, "new-changelog-fragment", "--help")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Usage:")
		assertContains(t, "stdout", result.Stdout, "new-changelog-fragment")
		if result.Stderr != "" {
			t.Errorf("stderr = %q, want empty", result.Stderr)
		}
	})

	t.Run("usage errors", func(t *testing.T) {
		t.Parallel()
		for _, args := range [][]string{
			{"new-changelog-fragment"},
			{"new-changelog-fragment", "fixed"},
			{"new-changelog-fragment", "fixed", "Fix.", "700", "extra"},
		} {
			result := RunDevtool(t, t.TempDir(), nil, args...)

			assertStatus(t, result, 2)
			assertContains(t, "stderr", result.Stderr, "usage:")
			for _, fragmentType := range []string{"added", "changed", "deprecated", "docs", "fixed"} {
				assertContains(t, "stderr", result.Stderr, fragmentType)
			}
		}
	})
}

// runNewFragment executes devtool new-changelog-fragment in repo with a fake gh
// on PATH, returning its captured result. latest feeds the fake's latest-number
// response; "fail" makes it exit non-zero and "garbage" prints a non-numeric
// response.
func runNewFragment(t *testing.T, repo, binDir, argvPath, latest string, args ...string) ScriptResult {
	t.Helper()
	env := map[string]string{
		"NEW_CHANGELOG_FRAGMENT_FAKE_GH": latest,
		"PATH":                           binDir + string(os.PathListSeparator) + envOption("PATH"),
	}
	if argvPath != "" {
		env["GH_ARGV"] = argvPath
	}
	full := append([]string{"new-changelog-fragment"}, args...)
	return RunDevtool(t, repo, env, full...)
}

// newChangelogFragmentFakeGh serves the command's single `gh api` call, exiting
// non-zero for "fail", printing a non-numeric response for "garbage", and
// otherwise printing the configured latest number.
func newChangelogFragmentFakeGh(_ []string) (handled bool, stdout, stderr string, status int) {
	response := envOption("NEW_CHANGELOG_FRAGMENT_FAKE_GH")
	if response == "" {
		return false, "", "", 0
	}
	if response == "fail" {
		return true, "", "gh: network down\n", 1
	}
	if response == "garbage" {
		return true, "not-a-number\n", "", 0
	}
	return true, response + "\n", "", 0
}
