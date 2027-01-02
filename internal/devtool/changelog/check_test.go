package changelog

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCheckShape(t *testing.T) {
	t.Parallel()
	t.Run("valid names", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "432.added.md", "431.fixed.md")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 0)
	})
	t.Run("valid ordinal names", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "103.added-1.md", "103.added-2.md", "103.changed-1.md")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 0)
	})
	t.Run("non-numeric ordinal", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "103.changed-x.md")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "changelog.d/103.changed-x.md: does not match")
	})
	t.Run("unknown type", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "432.feature.md")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "changelog.d/432.feature.md: unknown type 'feature'")
	})
	t.Run("missing type", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "432.md")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "does not match")
	})
	t.Run("wrong suffix", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "432.added.txt")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "does not match")
	})
	t.Run("empty directory", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 0)
	})
	t.Run("absent directory", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 0)
	})
	t.Run("ignored names", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "README.md", ".gitkeep")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 0)
	})
	t.Run("valid held names", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "held/1001.changed.md", "held/1033.fixed-1.md")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 0)
	})
	t.Run("held unknown type", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "held/1001.feature.md")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "changelog.d/held/1001.feature.md: unknown type")
	})
	t.Run("held malformed name", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "held/note.md")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "changelog.d/held/note.md: does not match")
	})
	for _, name := range []string{"432.added.md", "held/432.added.md"} {
		t.Run("list marker: "+name, func(t *testing.T) {
			t.Parallel()
			dir := newCheckFixture(t, name)
			writeCheckFile(t, filepath.Join(dir, "changelog.d", name), "- An entry. (#432)\n")
			result := runCheck(t, CheckOptions{Root: dir})
			assertCheckStatus(t, result, 1)
			assertCheckContains(t, result, "changelog.d/"+name+": starts with '- '")
		})
	}
	t.Run("list marker below the first line", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		writeCheckFile(t, filepath.Join(dir, "changelog.d", "432.added.md"), "An entry:\n  - a detail. (#432)\n")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 0)
	})
	t.Run("unexpected subdirectory", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "sub/432.added.md")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "changelog.d/sub/: only held/ may be a subdirectory")
	})
	t.Run("subdirectory below held", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "held/sub/432.added.md")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "changelog.d/held/sub/: no subdirectory below held/")
	})
	t.Run("reports violation summary count", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "432.feature.md", "note.md")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 1)
		if !strings.Contains(result.stdout, "changelog: 2 violation(s) found") {
			t.Fatalf("stdout = %q, want violation summary count", result.stdout)
		}
	})
	t.Run("non-regular entry before malformed fragment", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "0sub/entry.txt", "103.changed-x.md")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "changelog.d/0sub/: only held/ may be a subdirectory")
		assertCheckContains(t, result, "changelog.d/103.changed-x.md: does not match")
	})
	t.Run("ignored entry before malformed fragment", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, ".gitkeep", "103.changed-x.md")
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "changelog.d/103.changed-x.md: does not match")
	})
}

func TestCheckPresenceAndSlug(t *testing.T) {
	t.Parallel()
	t.Run("code, no fragment", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		result := runCheck(t, CheckOptions{Root: dir, ChangedFile: changedStatusFile(t, "A\tinternal/foo/foo.go")})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "no changelog.d")
	})
	t.Run("dependency bot author, no fragment", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tgo.mod", "A\tgo.sum"),
			Author:      "dependabot[bot]",
		})
		assertCheckStatus(t, result, 0)
	})
	t.Run("dependency bot app author", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\t.github/workflows/ci.yml"),
			Author:      "app/dependabot",
		})
		assertCheckStatus(t, result, 0)
	})
	t.Run("dependency bot still checks fragment shape", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "432.feature.md")
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tgo.mod"),
			Author:      "dependabot[bot]",
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "unknown type")
	})
	t.Run("human author still needs a fragment", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tinternal/foo/foo.go"),
			Author:      "octocat",
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "no changelog.d")
	})
	t.Run("code, with fragment", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "432.added.md")
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tinternal/foo/foo.go", "A\tchangelog.d/432.added.md"),
		})
		assertCheckStatus(t, result, 0)
	})
	exempt := map[string][]string{
		"docs only":            {"docs/commands.md"},
		"markdown only":        {"README.md"},
		"gitignore only":       {".gitignore"},
		"idea only":            {".idea/.name"},
		"coderabbit config":    {".coderabbit.yaml"},
		"release PR all md":    {"CHANGELOG.md", "changelog.d/432.added.md"},
		"test-only change":     {"internal/foo/foo_test.go", "internal/foo/foo_internal_test.go"},
		"operator brain only":  {".operator-shared/specs/ci/ci-pipeline.md"},
		"agents tooling only":  {".agents/skills/maintain/SKILL.md"},
		"opencode config only": {"opencode.jsonc"},
		"formula only":         {"Formula/agents-sandbox.rb"},
		"issue template only":  {".github/ISSUE_TEMPLATE/bug.md"},
		"agents-sandbox only":  {".agents-sandbox/Dockerfile"},
	}
	for name, paths := range exempt {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := newCheckFixture(t)
			result := runCheck(t, CheckOptions{Root: dir, ChangedFile: addedStatusFile(t, paths...)})
			assertCheckStatus(t, result, 0)
		})
	}
	t.Run("workflow change", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\t.github/workflows/ci.yml"),
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "no changelog.d")
	})
	t.Run("code plus test", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tinternal/foo/foo.go", "A\tinternal/foo/foo_test.go"),
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "no changelog.d")
	})
	t.Run("code, only changelog README", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "README.md")
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tinternal/foo/foo.go", "A\tchangelog.d/README.md"),
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "no changelog.d")
	})
	t.Run("code, only held fragment", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "held/432.added.md")
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tinternal/foo/foo.go", "A\tchangelog.d/held/432.added.md"),
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "no changelog.d")
	})
	t.Run("code, fragment only deleted", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tinternal/foo/foo.go", "A\tchangelog.d/432.added.md"),
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "no changelog.d")
	})
	t.Run("slug matches the PR number", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "432.added.md")
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tinternal/foo/foo.go", "A\tchangelog.d/432.added.md"),
			PullRequest: "432",
		})
		assertCheckStatus(t, result, 0)
	})
	t.Run("slug is not the PR number", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "431.added.md")
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tinternal/foo/foo.go", "A\tchangelog.d/431.added.md"),
			PullRequest: "432",
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "changelog.d/431.added.md: slug '431' is not the pull-request number '432'")
	})
	t.Run("release PR deleting fragments", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tCHANGELOG.md", "A\tchangelog.d/432.added.md"),
			PullRequest: "500",
		})
		assertCheckStatus(t, result, 0)
	})
	t.Run("status form requires a fragment for code", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "M\tinternal/foo/foo.go"),
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "no changelog.d")
	})
	t.Run("status form counts an added fragment", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "432.added.md")
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tchangelog.d/432.added.md", "M\tinternal/foo/foo.go"),
		})
		assertCheckStatus(t, result, 0)
	})
	t.Run("status form counts an untracked fragment", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "432.added.md")
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "??\tchangelog.d/432.added.md"),
		})
		assertCheckStatus(t, result, 0)
	})
	for _, status := range []string{"M", "T"} {
		t.Run("accepts an existing fragment changed under any slug: "+status, func(t *testing.T) {
			t.Parallel()
			dir := newCheckFixture(t, "1187.fixed.md", "held/1188.fixed.md", "1288.added.md")
			result := runCheck(t, CheckOptions{
				Root: dir,
				ChangedFile: changedStatusFile(t,
					status+"\tchangelog.d/1187.fixed.md",
					status+"\tchangelog.d/held/1188.fixed.md",
					"A\tchangelog.d/1288.added.md",
					"M\tinternal/foo/foo.go",
				),
				PullRequest: "1288",
			})
			assertCheckStatus(t, result, 0)
		})
		t.Run("does not count an existing fragment as the change's own: "+status, func(t *testing.T) {
			t.Parallel()
			dir := newCheckFixture(t, "1187.fixed.md")
			result := runCheck(t, CheckOptions{
				Root:        dir,
				ChangedFile: changedStatusFile(t, status+"\tchangelog.d/1187.fixed.md", "M\tinternal/foo/foo.go"),
			})
			assertCheckStatus(t, result, 1)
			assertCheckContains(t, result, "no changelog.d")
		})
	}
	t.Run("holds an unknown status to the slug and does not count it", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "1187.fixed.md")
		result := runCheck(t, CheckOptions{
			Root: dir,
			ChangedFile: changedStatusFile(t,
				"U\tchangelog.d/1187.fixed.md",
				"M\tinternal/foo/foo.go",
			),
			PullRequest: "1288",
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "no changelog.d")
		assertCheckContains(t, result, "not the pull-request number")
	})
	t.Run("fails closed on a changed line without a status", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		result := runCheck(t, CheckOptions{Root: dir, ChangedFile: changedStatusFile(t, "docs/index.md")})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "'docs/index.md': changed-list line has no status")
	})
	t.Run("blank changed line is ignored", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		result := runCheck(t, CheckOptions{Root: dir, ChangedFile: changedStatusFile(t, "", "A\tdocs/index.md", "")})
		assertCheckStatus(t, result, 0)
	})
	t.Run("unreadable changed file fails and prints shape violations", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "432.feature.md")
		result := runCheck(t, CheckOptions{Root: dir, ChangedFile: filepath.Join(dir, "missing.txt")})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "cannot read changed-status file")
		if !strings.Contains(result.stdout, "unknown type 'feature'") {
			t.Fatalf("stdout = %q, want shape violation before the unreadable changed-list error", result.stdout)
		}
	})
	t.Run("status form ignores a modified non-fragment file", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "README.md")
		result := runCheck(t, CheckOptions{Root: dir, ChangedFile: changedStatusFile(t, "M\tchangelog.d/README.md")})
		assertCheckStatus(t, result, 0)
	})
	t.Run("status form checks an added fragment slug", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "431.added.md")
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tchangelog.d/431.added.md"),
			PullRequest: "432",
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "not the pull-request number")
	})
	t.Run("status form skips a deleted fragment", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "D\tchangelog.d/432.added.md"),
			PullRequest: "432",
		})
		assertCheckStatus(t, result, 0)
	})
	t.Run("status form counts a tab-padded fragment path", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "432.added.md")
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tinternal/foo/foo.go", "A\t\tchangelog.d/432.added.md"),
		})
		assertCheckStatus(t, result, 0)
	})
	t.Run("blank changed line does not stop the code check", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "", "A\tinternal/foo/foo.go"),
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "no changelog.d")
	})
	t.Run("untracked fragment counts alongside a code change", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "432.added.md")
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tinternal/foo/foo.go", "??\tchangelog.d/432.added.md"),
		})
		assertCheckStatus(t, result, 0)
	})
	t.Run("ignored fragment before added fragment keeps counting", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "README.md", "432.added.md")
		result := runCheck(t, CheckOptions{
			Root: dir,
			ChangedFile: changedStatusFile(t,
				"A\tinternal/foo/foo.go",
				"A\tchangelog.d/README.md",
				"A\tchangelog.d/432.added.md",
			),
		})
		assertCheckStatus(t, result, 0)
	})
	t.Run("non-markdown changed file does not count as a fragment", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "432.changed.txt")
		result := runCheck(t, CheckOptions{
			Root: dir,
			ChangedFile: changedStatusFile(t,
				"A\tinternal/foo/foo.go",
				"A\tchangelog.d/432.changed.txt",
			),
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "no changelog.d")
	})
	t.Run("slug check continues past a modified file", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "431.added.md")
		result := runCheck(t, CheckOptions{
			Root: dir,
			ChangedFile: changedStatusFile(t,
				"M\tREADME.md",
				"A\tchangelog.d/431.added.md",
			),
			PullRequest: "432",
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "not the pull-request number")
	})
	t.Run("slug check continues past a missing fragment", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "431.added.md")
		result := runCheck(t, CheckOptions{
			Root: dir,
			ChangedFile: changedStatusFile(t,
				"A\tchangelog.d/999.added.md",
				"A\tchangelog.d/431.added.md",
			),
			PullRequest: "432",
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "not the pull-request number")
	})
	t.Run("slug check continues past a malformed fragment name", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "note.md", "431.added.md")
		result := runCheck(t, CheckOptions{
			Root: dir,
			ChangedFile: changedStatusFile(t,
				"A\tchangelog.d/note.md",
				"A\tchangelog.d/431.added.md",
			),
			PullRequest: "432",
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "not the pull-request number")
	})
	t.Run("fragment directory does not satisfy presence", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t)
		if err := os.MkdirAll(filepath.Join(dir, "changelog.d", "432.added.md"), 0o750); err != nil {
			t.Fatalf("create fragment directory: %v", err)
		}
		result := runCheck(t, CheckOptions{
			Root: dir,
			ChangedFile: changedStatusFile(t,
				"A\tinternal/foo/foo.go",
				"A\tchangelog.d/432.added.md",
			),
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "no changelog.d")
	})
	t.Run("unreadable held fragment fails", func(t *testing.T) {
		t.Parallel()
		if os.Geteuid() == 0 {
			t.Skip("root can read mode-000 files")
		}
		dir := newCheckFixture(t, "held/432.added.md", "held/zzz.bad.md")
		if err := os.Chmod(filepath.Join(dir, "changelog.d", "held", "432.added.md"), 0o000); err != nil {
			t.Fatalf("chmod fragment: %v", err)
		}
		result := runCheck(t, CheckOptions{Root: dir})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "cannot read fragment")
		assertCheckContains(t, result, "changelog.d/held/zzz.bad.md: does not match")
	})
	t.Run("slug skips ignored fragments", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "README.md")
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tchangelog.d/README.md"),
			PullRequest: "999",
		})
		assertCheckStatus(t, result, 0)
	})
	t.Run("slug skips malformed fragment names", func(t *testing.T) {
		t.Parallel()
		dir := newCheckFixture(t, "note.md")
		result := runCheck(t, CheckOptions{
			Root:        dir,
			ChangedFile: changedStatusFile(t, "A\tchangelog.d/note.md"),
			PullRequest: "999",
		})
		assertCheckStatus(t, result, 1)
		assertCheckContains(t, result, "does not match")
		if strings.Contains(result.stdout+result.stderr, "pull-request number") {
			t.Fatalf("malformed name must not produce a slug violation: %q", result.stdout+result.stderr)
		}
	})
}

func TestParseChangedStatus(t *testing.T) {
	t.Parallel()
	run := &checkRun{}
	entries := run.parseChangedStatus([]byte("A\tinternal/foo/foo.go\nM\tREADME.md\n"))
	want := []changedEntry{
		{status: "A", path: "internal/foo/foo.go"},
		{status: "M", path: "README.md"},
	}
	if !slices.Equal(entries, want) {
		t.Fatalf("parseChangedStatus = %#v, want %#v", entries, want)
	}
	if len(run.violations) != 0 {
		t.Fatalf("violations = %v, want none", run.violations)
	}
}

func TestSortedDirectoryEntries(t *testing.T) {
	directory := t.TempDir()
	writeCheckFile(t, filepath.Join(directory, "fragment.md"), "x\n")
	partialEntries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("read fixture directory: %v", err)
	}
	previous := readDirectoryEntries
	readDirectoryEntries = func(string) ([]os.DirEntry, error) {
		return partialEntries, errors.New("partial read")
	}
	t.Cleanup(func() { readDirectoryEntries = previous })
	if got := sortedDirectoryEntries(directory); got != nil {
		t.Fatalf("sortedDirectoryEntries = %#v, want nil on read error", got)
	}
}

func TestPresenceExemptLine(t *testing.T) {
	t.Parallel()
	if !presenceExempt("README.md") || !presenceExempt("internal/foo/foo_test.go") {
		t.Fatal("presenceExempt must exempt inert paths and *_test.go")
	}
	if presenceExempt("internal/foo/foo.go") {
		t.Fatal("presenceExempt must not exempt production Go code")
	}
}

type checkResult struct {
	status int
	stdout string
	stderr string
}

func runCheck(t *testing.T, options CheckOptions, _ ...string) checkResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := Check(options, &stdout, &stderr)
	return checkResult{status: status, stdout: stdout.String(), stderr: stderr.String()}
}

func assertCheckStatus(t *testing.T, result checkResult, want int) {
	t.Helper()
	if result.status != want {
		t.Fatalf("status = %d, want %d; stdout=%q stderr=%q", result.status, want, result.stdout, result.stderr)
	}
}

func assertCheckContains(t *testing.T, result checkResult, substring string) {
	t.Helper()
	output := result.stdout + result.stderr
	if !strings.Contains(output, substring) {
		t.Fatalf("output %q does not contain %q", output, substring)
	}
}

func newCheckFixture(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "changelog.d"), 0o750); err != nil {
		t.Fatalf("create changelog.d: %v", err)
	}
	for _, name := range names {
		writeCheckFile(t, filepath.Join(dir, "changelog.d", name), "x\n")
	}
	return dir
}

func writeCheckFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("create %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func changedStatusFile(t *testing.T, entries ...string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "changed-status.txt")
	content := strings.Join(entries, "\n") + "\n"
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatalf("write changed list: %v", err)
	}
	return file
}

func addedStatusFile(t *testing.T, paths ...string) string {
	t.Helper()
	entries := make([]string, len(paths))
	for index, path := range paths {
		entries[index] = fmt.Sprintf("A\t%s", path)
	}
	return changedStatusFile(t, entries...)
}
