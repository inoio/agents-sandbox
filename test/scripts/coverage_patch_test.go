package scripts

import (
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

func TestCoveragePatchScript(t *testing.T) {
	t.Parallel()

	helper := buildCoveragePatchHelper(t, repositoryRoot(t))
	runCoveragePatch := func(
		tb testing.TB,
		dir string,
		extraEnv map[string]string,
		script string,
		args ...string,
	) ScriptResult {
		tb.Helper()
		env := make(map[string]string, len(extraEnv)+1)
		maps.Copy(env, extraEnv)
		if _, ok := env["COVERAGE_PATCH_HELPER"]; !ok {
			env["COVERAGE_PATCH_HELPER"] = helper
		}
		return RunScript(tb, dir, env, script, args...)
	}

	t.Run("supplied helper skips go build", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		writeUncoveredPatchProfile(t, repo.Dir())
		fakeBin := t.TempDir()
		marker := filepath.Join(fakeBin, "go-invoked")
		testutil.WriteExecutable(t, filepath.Join(fakeBin, "go"), []byte(
			"#!/usr/bin/env bash\nset -eu\nprintf invoked > \"$GO_INVOKED_MARKER\"\nexit 99\n",
		))

		result := runCoveragePatch(
			t,
			repo.Dir(),
			map[string]string{
				"PATH": fakeBin + string(
					os.PathListSeparator,
				) + os.Getenv(
					"PATH",
				), //testenv:allow the fake go shim runs beside the caller's tools
				"GO_INVOKED_MARKER": marker,
			},
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"main",
		)

		assertStatus(t, result, 1)
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("coverage-patch invoked go with a supplied helper (stat err: %v)", err)
		}
	})

	t.Run("supplied helper without slash runs the checked relative file", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		writeUncoveredPatchProfile(t, repo.Dir())
		localMarker := filepath.Join(t.TempDir(), "local-ran")
		testutil.WriteExecutable(t, filepath.Join(repo.Dir(), "coveragepatch"), []byte(
			"#!/usr/bin/env bash\nset -eu\nprintf invoked > \"$LOCAL_HELPER_MARKER\"\nexit 7\n",
		))
		fakeBin := t.TempDir()
		decoyMarker := filepath.Join(t.TempDir(), "decoy-ran")
		testutil.WriteExecutable(t, filepath.Join(fakeBin, "coveragepatch"), []byte(
			"#!/usr/bin/env bash\nset -eu\nprintf invoked > \"$DECOY_HELPER_MARKER\"\nexit 9\n",
		))

		result := runCoveragePatch(
			t,
			repo.Dir(),
			map[string]string{
				"COVERAGE_PATCH_HELPER": "coveragepatch",
				"PATH": fakeBin + string(
					os.PathListSeparator,
				) + os.Getenv(
					"PATH",
				), //testenv:allow the decoy coveragepatch runs beside the caller's tools
				"LOCAL_HELPER_MARKER": localMarker,
				"DECOY_HELPER_MARKER": decoyMarker,
			},
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"main",
		)

		assertStatus(t, result, 7)
		if _, err := os.Stat(localMarker); err != nil {
			t.Fatalf("coverage-patch did not run the checked relative helper (stat err: %v)", err)
		}
		if _, err := os.Stat(decoyMarker); !os.IsNotExist(err) {
			t.Fatalf("coverage-patch ran a coveragepatch from PATH instead of the checked file (stat err: %v)", err)
		}
	})

	t.Run("supplied helper must be executable", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		writeUncoveredPatchProfile(t, repo.Dir())
		missing := filepath.Join(t.TempDir(), "missing-helper")

		result := runCoveragePatch(
			t,
			repo.Dir(),
			map[string]string{"COVERAGE_PATCH_HELPER": missing},
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"main",
		)

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr,
			"COVERAGE_PATCH_HELPER is not an executable file: "+missing)
	})

	t.Run("supplied helper must be a file", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		writeUncoveredPatchProfile(t, repo.Dir())
		directory := filepath.Join(t.TempDir(), "helper-dir")
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatalf("create helper directory: %v", err)
		}

		result := runCoveragePatch(
			t,
			repo.Dir(),
			map[string]string{"COVERAGE_PATCH_HELPER": directory},
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"main",
		)

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr,
			"COVERAGE_PATCH_HELPER is not an executable file: "+directory)
	})

	t.Run("reports uncovered lines and excludes ignored files", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		writeFixtureFile(t, filepath.Join(repo.Dir(), "coverage.out"),
			"mode: set\n"+
				"example.com/fixture/internal/foo/foo.go:5.1,5.10 1 0\n"+
				"example.com/fixture/internal/foo/foo.go:6.1,6.10 1 1\n"+
				"example.com/fixture/internal/foo/foo.go:7.1,7.2 1 0\n"+
				"example.com/fixture/test/scripts/helper.go:1.1,1.5 1 0\n")

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"main",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "internal/foo/foo.go:5: func Added() int {")
		assertContains(t, "stdout", result.Stdout, "internal/foo/foo.go:7: }")
		assertNotContains(t, "stdout", result.Stdout, "internal/foo/foo.go:4")
		assertNotContains(t, "stdout", result.Stdout, "test/scripts/helper.go")
		assertContains(t, "stdout", result.Stdout, "1/3 coverable added lines covered (33.33%); 2 uncovered")
	})

	t.Run("reports uncovered lines with forced diff color", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		writeFixtureFile(t, filepath.Join(repo.Dir(), "coverage.out"),
			"mode: set\n"+
				"example.com/fixture/internal/foo/foo.go:5.1,5.10 1 0\n"+
				"example.com/fixture/internal/foo/foo.go:6.1,6.10 1 1\n"+
				"example.com/fixture/internal/foo/foo.go:7.1,7.2 1 0\n")

		result := runCoveragePatch(
			t,
			repo.Dir(),
			map[string]string{
				"GIT_CONFIG_COUNT":   "2",
				"GIT_CONFIG_KEY_0":   "color.ui",
				"GIT_CONFIG_VALUE_0": "always",
				"GIT_CONFIG_KEY_1":   "color.diff",
				"GIT_CONFIG_VALUE_1": "always",
			},
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"main",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "internal/foo/foo.go:5: func Added() int {")
		assertContains(t, "stdout", result.Stdout, "internal/foo/foo.go:7: }")
		assertContains(t, "stdout", result.Stdout, "1/3 coverable added lines covered (33.33%); 2 uncovered")
	})

	t.Run("reports b-prefixed path with diff noprefix forced", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		writeFixtureFile(t, filepath.Join(repo.Dir(), "coverage.out"),
			"mode: set\n"+
				"example.com/fixture/b/pkg/bar.go:3.1,3.10 1 0\n")

		result := runCoveragePatch(
			t,
			repo.Dir(),
			map[string]string{
				"GIT_CONFIG_COUNT":   "1",
				"GIT_CONFIG_KEY_0":   "diff.noprefix",
				"GIT_CONFIG_VALUE_0": "true",
			},
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"main",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "b/pkg/bar.go:3: func Added() int {")
		assertContains(t, "stdout", result.Stdout, "0/1 coverable added lines covered (0.00%); 1 uncovered")
	})

	for _, dirtyPath := range []struct {
		name    string
		path    string
		content string
	}{
		{"Go source", "internal/foo/foo.go", "package foo\n\nfunc Base() {}\n\nfunc Edited() {}\n"},
		{"codecov config", ".codecov.yml", "ignore:\n  - \"**\"\n"},
		{"go.mod", "go.mod", "module example.com/other\n\ngo 1.27\n"},
	} {
		t.Run("rejects uncommitted "+dirtyPath.name, func(t *testing.T) {
			t.Parallel()
			repo := seedCoveragePatchRepo(t)
			repo.Write(dirtyPath.path, dirtyPath.content)

			result := runCoveragePatch(
				t,
				repo.Dir(),
				nil,
				repositoryScript(t, "coverage-patch.sh"),
				"--profile",
				writeCoverageProfile(t, repo.Dir()),
				"--base",
				"main",
			)

			assertStatus(t, result, 2)
			assertContains(t, "stderr", result.Stderr, "uncommitted changes to Go files, .codecov.yml, or go.mod")
		})
	}

	t.Run("check-clean inspects the whole repository from a subdirectory", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		subdir := filepath.Join(repo.Dir(), "cmd", "app")
		if err := os.MkdirAll(subdir, 0o750); err != nil {
			t.Fatalf("create subdirectory: %v", err)
		}
		repo.Write("internal/foo/foo.go", "package foo\n\nfunc Base() {}\n\nfunc Dirty() {}\n")

		fromSubdir := runCoveragePatch(
			t,
			subdir,
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--check-clean",
		)
		assertStatus(t, fromSubdir, 2)
		assertContains(t, "stderr", fromSubdir.Stderr, "uncommitted changes to Go files")

		viaRepoFlag := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--repo",
			subdir,
			"--check-clean",
		)
		assertStatus(t, viaRepoFlag, 2)
		assertContains(t, "stderr", viaRepoFlag.Stderr, "uncommitted changes to Go files")
	})

	t.Run("clears inherited git location variables", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		decoy := New(t)
		repo.Write("internal/foo/foo.go", "package foo\n\nfunc Base() {}\n\nfunc Dirty() {}\n")

		result := runCoveragePatch(
			t,
			repo.Dir(),
			map[string]string{
				"GIT_DIR":              filepath.Join(decoy.Dir(), ".git"),
				"GIT_WORK_TREE":        decoy.Dir(),
				"GIT_COMMON_DIR":       filepath.Join(decoy.Dir(), ".git"),
				"GIT_INDEX_FILE":       filepath.Join(decoy.Dir(), ".git", "index"),
				"GIT_OBJECT_DIRECTORY": filepath.Join(decoy.Dir(), ".git", "objects"),
			},
			repositoryScript(t, "coverage-patch.sh"),
			"--check-clean",
		)

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "uncommitted changes to Go files, .codecov.yml, or go.mod")
	})

	t.Run("check-clean detects untracked Go files when showUntrackedFiles is off", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		gitConfig(t, repo.Dir(), "status.showUntrackedFiles", "no")
		repo.Write("internal/foo/untracked.go", "package foo\n")

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--check-clean",
		)

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "uncommitted changes to Go files")
	})

	t.Run("check-clean detects ignored Go files", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		writeFixtureFile(t, filepath.Join(repo.Dir(), ".git", "info", "exclude"),
			"internal/foo/local_test.go\n")
		repo.Write("internal/foo/local_test.go", "package foo\n")

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--check-clean",
		)

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "uncommitted changes to Go files")
	})

	t.Run("check-clean does not run a configured fsmonitor hook", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		marker := filepath.Join(t.TempDir(), "fsmonitor-ran")
		hook := filepath.Join(t.TempDir(), "fsmonitor.sh")
		testutil.WriteExecutable(t, hook, []byte("#!/bin/sh\nprintf ran > "+shellQuote(marker)+"\nexit 1\n"))
		gitConfig(t, repo.Dir(), "core.fsmonitor", hook)

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--check-clean",
		)

		assertStatus(t, result, 0)
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Errorf("fsmonitor hook ran during clean --check-clean: stat err = %v", err)
		}
	})

	for _, variable := range []string{"GIT_LITERAL_PATHSPECS", "GIT_NOGLOB_PATHSPECS"} {
		t.Run("check-clean ignores inherited "+variable, func(t *testing.T) {
			t.Parallel()
			repo := seedCoveragePatchRepo(t)
			repo.Write("internal/foo/foo.go", "package foo\n\nfunc Base() {}\n\nfunc Dirty() {}\n")

			result := runCoveragePatch(
				t,
				repo.Dir(),
				map[string]string{variable: "1"},
				repositoryScript(t, "coverage-patch.sh"),
				"--check-clean",
			)

			assertStatus(t, result, 2)
			assertContains(t, "stderr", result.Stderr, "uncommitted changes to Go files")
		})
	}

	t.Run("git status failure exits two with empty stdout", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		writeFixtureFile(t, filepath.Join(repo.Dir(), ".git", "index"), "corrupt index\n")

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--check-clean",
		)

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "git status failed")
	})

	t.Run("textconv filter cannot hide a changed line", func(t *testing.T) {
		t.Parallel()
		repo := New(t)
		repo.Write("go.mod", "module example.com/fixture\n\ngo 1.27\n")
		repo.Write(".codecov.yml", "ignore:\n  - \"test/**\"\n")
		repo.Write(".gitattributes", "internal/foo/foo.go diff=hide\n")
		repo.Write("internal/foo/foo.go", "package foo\n\nfunc Base() int { return 1 }\n")
		base := repo.Commit("base")
		repo.SetBranch("feature", base)
		repo.Checkout("feature")
		repo.Write("internal/foo/foo.go", "package foo\n\nfunc Base() int { return 2 }\n")
		repo.Commit("feature")
		writeFixtureFile(t, filepath.Join(repo.Dir(), "coverage.out"),
			"mode: set\n"+
				"example.com/fixture/internal/foo/foo.go:3.1,3.20 1 0\n")

		result := runCoveragePatch(
			t,
			repo.Dir(),
			map[string]string{
				"GIT_CONFIG_COUNT":   "1",
				"GIT_CONFIG_KEY_0":   "diff.hide.textconv",
				"GIT_CONFIG_VALUE_0": "tr -d 0-9",
			},
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"main",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "internal/foo/foo.go:3:")
		assertContains(t, "stdout", result.Stdout, "0/1 coverable added lines covered (0.00%); 1 uncovered")
	})

	t.Run("binary diff driver cannot hide a changed line", func(t *testing.T) {
		t.Parallel()
		repo := New(t)
		repo.Write("go.mod", "module example.com/fixture\n\ngo 1.27\n")
		repo.Write(".codecov.yml", "ignore:\n  - \"test/**\"\n")
		repo.Write(".gitattributes", "internal/foo/foo.go diff=hide\n")
		repo.Write("internal/foo/foo.go", "package foo\n\nfunc Base() int { return 1 }\n")
		base := repo.Commit("base")
		repo.SetBranch("feature", base)
		repo.Checkout("feature")
		repo.Write("internal/foo/foo.go", "package foo\n\nfunc Base() int { return 2 }\n")
		repo.Commit("feature")
		writeFixtureFile(t, filepath.Join(repo.Dir(), "coverage.out"),
			"mode: set\n"+
				"example.com/fixture/internal/foo/foo.go:3.1,3.20 1 0\n")

		result := runCoveragePatch(
			t,
			repo.Dir(),
			map[string]string{
				"GIT_CONFIG_COUNT":   "2",
				"GIT_CONFIG_KEY_0":   "diff.hide.binary",
				"GIT_CONFIG_VALUE_0": "true",
				"GIT_CONFIG_KEY_1":   "diff.hide.textconv",
				"GIT_CONFIG_VALUE_1": "printf constant",
			},
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"main",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "internal/foo/foo.go:3:")
		assertContains(t, "stdout", result.Stdout, "0/1 coverable added lines covered (0.00%); 1 uncovered")
	})

	t.Run("external diff cannot run or hide a changed line", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		writeFixtureFile(t, filepath.Join(repo.Dir(), "coverage.out"),
			"mode: set\n"+
				"example.com/fixture/internal/foo/foo.go:5.1,5.10 1 0\n")
		marker := filepath.Join(t.TempDir(), "external-diff-ran")
		externalDiff := filepath.Join(t.TempDir(), "external-diff.sh")
		testutil.WriteExecutable(t, externalDiff, []byte("#!/bin/sh\nprintf ran > "+shellQuote(marker)+"\nexit 1\n"))

		result := runCoveragePatch(
			t,
			repo.Dir(),
			map[string]string{
				"GIT_CONFIG_COUNT":   "1",
				"GIT_CONFIG_KEY_0":   "diff.external",
				"GIT_CONFIG_VALUE_0": externalDiff,
			},
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"main",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "internal/foo/foo.go:5:")
		assertContains(t, "stdout", result.Stdout, "1 uncovered")
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Errorf("external diff program ran: stat err = %v", err)
		}
	})

	t.Run("unprefixed base normalizes under origin and fetches", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchStaleOriginRepo(t, "release/0.8")
		writeUncoveredPatchProfile(t, repo.Dir())

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"release/0.8",
		)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "no coverable added lines")
	})

	t.Run("skip-fetch uses the stale origin ref", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchStaleOriginRepo(t, "release/0.8")
		writeUncoveredPatchProfile(t, repo.Dir())

		result := runCoveragePatch(
			t,
			repo.Dir(),
			map[string]string{"COVERAGE_PATCH_SKIP_FETCH": "1"},
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"release/0.8",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "internal/foo/foo.go:5:")
	})

	t.Run("explicit origin base fetches the stale origin ref", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchStaleOriginRepo(t, "main")
		writeUncoveredPatchProfile(t, repo.Dir())

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"origin/main",
		)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "no coverable added lines")
	})

	t.Run("explicit other remote base is not normalized under origin", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		feature := repo.BranchHash("feature")
		origin := repo.AddBareOrigin()
		gitRun(t, repo.Dir(), "remote", "add", "upstream", origin)
		repo.SetRemoteRef("upstream", "main", feature)
		writeUncoveredPatchProfile(t, repo.Dir())

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"upstream/main",
		)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "no coverable added lines")
	})

	t.Run("explicit refs base is not normalized under origin", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		repo.AddBareOrigin()
		gitRun(t, repo.Dir(), "tag", "feature-tag", "feature")
		writeUncoveredPatchProfile(t, repo.Dir())

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"refs/tags/feature-tag",
		)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "no coverable added lines")
	})

	t.Run("resolve-base prints the normalized fetched commit", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchStaleOriginRepo(t, "release/0.8")

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--resolve-base",
			"--base",
			"release/0.8",
		)

		assertStatus(t, result, 0)
		if got, want := strings.TrimSpace(result.Stdout), repo.BranchHash("feature").String(); got != want {
			t.Errorf("--resolve-base = %q, want fetched commit %s", got, want)
		}
	})

	t.Run("resolve-base honors skip-fetch", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchStaleOriginRepo(t, "release/0.8")

		result := runCoveragePatch(
			t,
			repo.Dir(),
			map[string]string{"COVERAGE_PATCH_SKIP_FETCH": "1"},
			repositoryScript(t, "coverage-patch.sh"),
			"--resolve-base",
			"--base",
			"release/0.8",
		)

		assertStatus(t, result, 0)
		if got, want := strings.TrimSpace(result.Stdout), repo.BranchHash("main").String(); got != want {
			t.Errorf("--resolve-base skip-fetch = %q, want stale commit %s", got, want)
		}
	})

	t.Run("resolve-base rejects an unknown base", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--resolve-base",
			"--base",
			"no-such-base",
		)

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "cannot resolve base ref: no-such-base")
	})

	t.Run("explicit commit SHA base is not normalized under origin", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchStaleOriginRepo(t, "main")
		base := repo.BranchHash("main").String()
		writeUncoveredPatchProfile(t, repo.Dir())

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			base,
		)

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "internal/foo/foo.go:5:")
	})

	t.Run("fetch ignores a rejecting reference-transaction hook", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchStaleOriginRepo(t, "main")
		writeUncoveredPatchProfile(t, repo.Dir())
		hookMarker := filepath.Join(t.TempDir(), "hook-ran")
		hook := filepath.Join(repo.Dir(), ".git", "hooks", "reference-transaction")
		if err := os.MkdirAll(filepath.Dir(hook), 0o750); err != nil {
			t.Fatalf("create hooks dir: %v", err)
		}
		testutil.WriteExecutable(t, hook, []byte("#!/bin/sh\nprintf ran > "+shellQuote(hookMarker)+"\nexit 1\n"))

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"main",
		)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "no coverable added lines")
		if _, err := os.Stat(hookMarker); !os.IsNotExist(err) {
			t.Errorf("reference-transaction hook ran during fetch: stat err = %v", err)
		}
	})

	t.Run("fetch failure exits two with the branch named", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		repo.AddBareOrigin()
		writeUncoveredPatchProfile(t, repo.Dir())

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"no-such-base",
		)

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "git fetch origin no-such-base failed")
	})

	t.Run("symbolic origin/HEAD base resolves to the target branch before fetching", func(t *testing.T) {
		t.Parallel()
		for _, base := range []string{"origin/HEAD", "HEAD"} {
			repo := seedCoveragePatchStaleOriginRepo(t, "main")
			gitSymbolicOriginHead(t, repo.Dir())
			writeUncoveredPatchProfile(t, repo.Dir())

			result := runCoveragePatch(
				t,
				repo.Dir(),
				nil,
				repositoryScript(t, "coverage-patch.sh"),
				"--profile",
				"coverage.out",
				"--base",
				base,
			)

			assertStatus(t, result, 0)
			assertContains(t, "stdout", result.Stdout, "no coverable added lines")
		}
	})

	t.Run("symbolic origin/HEAD skip-fetch uses the stale local target", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchStaleOriginRepo(t, "main")
		gitSymbolicOriginHead(t, repo.Dir())
		writeUncoveredPatchProfile(t, repo.Dir())

		result := runCoveragePatch(
			t,
			repo.Dir(),
			map[string]string{"COVERAGE_PATCH_SKIP_FETCH": "1"},
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"origin/HEAD",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "internal/foo/foo.go:5:")
	})

	t.Run("fetch uses the fully qualified tracking ref when a ref collides with origin/base", func(t *testing.T) {
		t.Parallel()
		collisions := []struct {
			name   string
			create func(*testing.T, *Repo)
		}{
			{
				name: "tag",
				create: func(t *testing.T, repo *Repo) {
					gitRun(t, repo.Dir(), "tag", "origin/main", repo.BranchHash("main").String())
				},
			},
			{
				name: "local branch",
				create: func(t *testing.T, repo *Repo) {
					gitRun(t, repo.Dir(), "branch", "origin/main", repo.BranchHash("main").String())
				},
			},
		}
		for _, collision := range collisions {
			t.Run(collision.name, func(t *testing.T) {
				t.Parallel()
				repo := seedCoveragePatchStaleOriginRepo(t, "main")
				collision.create(t, repo)
				writeUncoveredPatchProfile(t, repo.Dir())

				result := runCoveragePatch(
					t,
					repo.Dir(),
					nil,
					repositoryScript(t, "coverage-patch.sh"),
					"--profile",
					"coverage.out",
					"--base",
					"origin/main",
				)

				assertStatus(t, result, 0)
				assertContains(t, "stdout", result.Stdout, "no coverable added lines")
			})
		}
	})

	t.Run("pure rename does not report existing uncovered statements", func(t *testing.T) {
		t.Parallel()
		repo := New(t)
		repo.Write("go.mod", "module example.com/fixture\n\ngo 1.27\n")
		repo.Write(".codecov.yml", "ignore:\n  - \"test/**\"\n")
		repo.Write("internal/foo/old.go", "package foo\n\nfunc Existing() int {\n\treturn 1\n}\n")
		base := repo.Commit("base")
		repo.SetBranch("feature", base)
		repo.Checkout("feature")
		repo.Rename("internal/foo/old.go", "internal/foo/new.go")
		repo.Commit("rename")
		writeFixtureFile(t, filepath.Join(repo.Dir(), "coverage.out"),
			"mode: set\n"+
				"example.com/fixture/internal/foo/new.go:3.1,3.20 1 0\n")

		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"main",
		)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "no coverable added lines")
	})

	t.Run("check-clean ignores post-index-change hooks and optional index writes", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		hookMarker := filepath.Join(t.TempDir(), "hook-ran")
		hook := filepath.Join(repo.Dir(), ".git", "hooks", "post-index-change")
		if err := os.MkdirAll(filepath.Dir(hook), 0o750); err != nil {
			t.Fatalf("create hooks dir: %v", err)
		}
		testutil.WriteExecutable(t, hook, []byte("#!/bin/sh\nprintf ran > "+shellQuote(hookMarker)+"\nexit 1\n"))
		stale := time.Unix(1, 0)
		staleFile := func(path string) {
			t.Helper()
			if err := os.Chtimes(path, stale, stale); err != nil {
				t.Fatalf("set stale mtime on %s: %v", path, err)
			}
		}
		trackedGo := filepath.Join(repo.Dir(), "internal/foo/foo.go")
		staleFile(trackedGo)
		_, _ = porcelainGit(
			t,
			repo.Dir(),
			"status",
			"--porcelain",
			"--untracked-files=all",
			"--",
			"*.go",
			".codecov.yml",
			"go.mod",
		)
		if _, err := os.Stat(hookMarker); err != nil {
			t.Fatalf("fixture did not trigger the post-index-change hook with optional locks: %v", err)
		}
		if err := os.Remove(hookMarker); err != nil {
			t.Fatalf("clear hook marker: %v", err)
		}
		staleFile(trackedGo)

		clean := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--check-clean",
		)
		assertStatus(t, clean, 0)
		if _, err := os.Stat(hookMarker); !os.IsNotExist(err) {
			t.Errorf("post-index-change hook ran during clean --check-clean: stat err = %v", err)
		}

		repo.Write(".codecov.yml", "ignore:\n  - \"**\"\n")
		staleFile(filepath.Join(repo.Dir(), ".codecov.yml"))
		dirty := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--check-clean",
		)
		assertStatus(t, dirty, 2)
		assertContains(t, "stderr", dirty.Stderr, "uncommitted changes to Go files, .codecov.yml, or go.mod")
		if _, err := os.Stat(hookMarker); !os.IsNotExist(err) {
			t.Errorf("post-index-change hook ran during dirty --check-clean: stat err = %v", err)
		}
	})

	t.Run("check-clean inspects the working tree without a profile", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)

		clean := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--check-clean",
		)
		assertStatus(t, clean, 0)

		repo.Write(".codecov.yml", "ignore:\n  - \"**\"\n")
		dirty := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--check-clean",
		)
		assertStatus(t, dirty, 2)
		assertContains(t, "stderr", dirty.Stderr, "uncommitted changes to Go files, .codecov.yml, or go.mod")
	})

	t.Run("clean profile exits zero", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)
		writeFixtureFile(t, filepath.Join(repo.Dir(), "coverage.out"),
			"mode: set\n"+
				"example.com/fixture/internal/foo/foo.go:5.1,5.10 1 1\n"+
				"example.com/fixture/internal/foo/foo.go:6.1,6.10 1 1\n"+
				"example.com/fixture/internal/foo/foo.go:7.1,7.2 1 1\n")
		fakeBin := t.TempDir()
		testutil.WriteExecutable(t, filepath.Join(fakeBin, "go"), []byte(`#!/usr/bin/env bash
set -euo pipefail
out=
pkg=
while [[ $# -gt 0 ]]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    *) pkg="$1"; shift ;;
  esac
done
[[ "$pkg" == "./internal/coveragepatch/cmd/coveragepatch" ]] || {
  echo "unexpected go package: $pkg" >&2
  exit 2
}
cp "$FAKE_COVERAGE_PATCH_HELPER_SOURCE" "$out"
`))

		result := runCoveragePatch(
			t,
			repo.Dir(),
			map[string]string{
				"COVERAGE_PATCH_HELPER": "",
				"PATH": fakeBin + string(
					os.PathListSeparator,
				) + os.Getenv(
					"PATH",
				), //testenv:allow the fake go shim runs beside the caller's tools
				"FAKE_COVERAGE_PATCH_HELPER_SOURCE": helper,
			},
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"coverage.out",
			"--base",
			"main",
		)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "3/3 coverable added lines covered (100.00%)")
	})

	t.Run("makefile target passes a metacharacter base as data", func(t *testing.T) {
		t.Parallel()
		assertMakeTargetPassesBaseAsData(t, "coverage-patch")
	})

	t.Run("usage and input errors exit two", func(t *testing.T) {
		t.Parallel()
		repo := seedCoveragePatchRepo(t)

		if result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--help",
		); result.Status != 0 {
			t.Errorf("--help status = %d, want 0", result.Status)
		} else if !strings.Contains(result.Stdout, "--resolve-base") {
			t.Errorf("--help does not document --resolve-base:\n%s", result.Stdout)
		}
		if result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--unknown",
		); result.Status != 2 {
			t.Errorf("--unknown status = %d, want 2", result.Status)
		}
		if result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			"missing.out",
		); result.Status != 2 {
			t.Errorf("missing profile status = %d, want 2", result.Status)
		}
		if result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--profile",
			writeCoverageProfile(t, repo.Dir()),
			"--base",
			"no-such-base",
		); result.Status != 2 {
			t.Errorf("unknown base status = %d, want 2", result.Status)
		}
		missingRepo := filepath.Join(t.TempDir(), "missing-repo")
		result := runCoveragePatch(
			t,
			repo.Dir(),
			nil,
			repositoryScript(t, "coverage-patch.sh"),
			"--repo",
			missingRepo,
		)
		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "directory not found: "+missingRepo)
	})
}

func buildCoveragePatchHelper(t *testing.T, root string) string {
	t.Helper()
	trackCoveragePatchInputs(t, root)
	path := filepath.Join(t.TempDir(), "coveragepatch")
	build := exec.Command("go", "build", "-o", path, "./internal/coveragepatch/cmd/coveragepatch")
	build.Dir = root
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build coveragepatch helper: %v\n%s", err, output)
	}
	return path
}

// trackCoveragePatchInputs records the helper's Go sources as test-cache
// inputs: the build runs in a subprocess, so cmd/go cannot observe them here.
func trackCoveragePatchInputs(tb testing.TB, root string) {
	tb.Helper()
	directory := filepath.Join(root, "internal", "coveragepatch")
	if err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			return nil
		}
		_, err := os.ReadFile(path)
		return err
	}); err != nil {
		tb.Fatalf("track coveragepatch inputs: %v", err)
	}
}

func seedCoveragePatchRepo(tb testing.TB) *Repo {
	tb.Helper()
	repo := New(tb)
	repo.Write("go.mod", "module example.com/fixture\n\ngo 1.27\n")
	repo.Write(".codecov.yml", "ignore:\n  - \"test/**\"\n")
	repo.Write("internal/foo/foo.go", "package foo\n\nfunc Base() {}\n")
	base := repo.Commit("base")
	repo.SetBranch("feature", base)
	repo.Checkout("feature")
	repo.Write("internal/foo/foo.go", "package foo\n\nfunc Base() {}\n\nfunc Added() int {\n\treturn 42\n}\n")
	repo.Write("test/scripts/helper.go", "package scripts\n\nvar helper = true\n")
	repo.Write("b/pkg/bar.go", "package pkg\n\nfunc Added() int {\n\treturn 1\n}\n")
	repo.Commit("feature")
	return repo
}

func seedCoveragePatchStaleOriginRepo(tb testing.TB, branch string) *Repo {
	tb.Helper()
	repo := seedCoveragePatchRepo(tb)
	base := repo.BranchHash("main")
	feature := repo.BranchHash("feature")
	repo.AddBareOrigin()
	repo.SetBranch(branch, base)
	repo.Push(tb)
	repo.SetBranch(branch, feature)
	repo.Push(tb)
	repo.SetBranch(branch, base)
	repo.SetRemoteRef("origin", branch, base)
	return repo
}

func writeUncoveredPatchProfile(tb testing.TB, dir string) {
	tb.Helper()
	writeFixtureFile(tb, filepath.Join(dir, "coverage.out"),
		"mode: set\n"+
			"example.com/fixture/internal/foo/foo.go:5.1,5.10 1 0\n")
}

func writeCoverageProfile(tb testing.TB, dir string) string {
	tb.Helper()
	path := filepath.Join(dir, "coverage.out")
	writeFixtureFile(tb, path, "mode: set\n")
	return path
}
