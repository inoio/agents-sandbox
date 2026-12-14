package scripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckShellPortability drives ci/check-shell-portability.sh against a
// throwaway git checkout holding fixture scripts. Each case stages one script
// and asserts the checker's exit status and the findings it prints, so the rule
// table, the command-position scan, and the allow-marker convention are pinned
// without invoking a real toolchain.
func TestCheckShellPortability(t *testing.T) {
	t.Parallel()

	t.Run("clean fixture passes", func(t *testing.T) {
		t.Parallel()
		root := newShellPortabilityFixture(t, `#!/usr/bin/env bash
set -euo pipefail
count="$(wc -l <"$1" | tr -d '[:space:]')"
printf '%s\n' "$count"
grep -n 'timeout' "$1" || true
date -u +%s
stat -f %B "$1" 2>/dev/null || true
sed -n '1p' "$1"
`)
		shellPortabilityExpect(t, root, 0, "no findings")
	})

	// Every rule-table row has a fixture here or in the flag and command-position
	// loops below, so deleting a row fails this suite.
	t.Run("every rule-table row is reported", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			line string
			rule string
		}{
			{"gnu command", "timeout 5 sleep 1", "gnu-only-command"},
			{"gnu setsid", "setsid sleep 1", "gnu-only-command"},
			{"gnu checksum", "sha256sum file", "gnu-only-checksum"},
			{"gnu flag", "sed -i 's/a/b/' file", "gnu-only-flag"},
			{"bash mapfile", "mapfile -t lines <file", "bash-4-feature"},
			{"bash readarray", "readarray -t lines <file", "bash-4-feature"},
			{"bash local associative array", "local -A seen=()", "bash-4-feature"},
			{"bash declare associative array", "declare -A seen=()", "bash-4-feature"},
			{"bash wait next", "wait -n", "bash-4-feature"},
			{"bash lowercase expansion", `name="${user,,}"`, "bash-4-feature"},
			{"bash uppercase expansion", `name="${user^^}"`, "bash-4-feature"},
			{"bash epoch variable", "printf '%s' \"$EPOCHSECONDS\"", "bash-4-feature"},
			{"bash epoch realtime variable", "printf '%s' \"$EPOCHREALTIME\"", "bash-4-feature"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				root := newShellPortabilityFixture(t, tc.line+"\n")
				shellPortabilityExpect(t, root, 1, tc.rule+": "+tc.line)
			})
		}
	})

	t.Run("every gnu flag is reported", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			line string
		}{
			{"sed in place", "sed -i.bak 's/a/b/' file"},
			{"date string", "date -d '2020-01-01' +%s"},
			{"grep perl", "grep -P 'a+' file"},
			{"readlink canonical", "readlink -f link"},
			{"stat format", "stat -c %W file"},
			{"sort version", "sort -V file"},
			{"xargs no-run-if-empty", "xargs -r true"},
			{"find printf", "find . -printf '%p\\n'"},
			{"base64 wrap", "base64 -w 0 file"},
			{"mktemp tmpdir", "mktemp --tmpdir name.XXXXXX"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				root := newShellPortabilityFixture(t, tc.line+"\n")
				shellPortabilityExpect(t, root, 1, "gnu-only-flag: "+tc.line)
			})
		}
	})

	t.Run("arguments, prose, and comments are not command position", func(t *testing.T) {
		t.Parallel()
		root := newShellPortabilityFixture(t, `#!/usr/bin/env bash
# timeout 5 sleep 1
printf 'use timeout here\n'
echo sha256sum sed
grep -n timeout file
lookup=timeout
`)
		shellPortabilityExpect(t, root, 0, "no findings")
	})

	t.Run("command positions are scanned", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			line string
			rule string
		}{
			{"after semicolon", "printf '%s' x; timeout 5 true", "gnu-only-command"},
			{"after and", "true && sha1sum file", "gnu-only-checksum"},
			{"after keyword", "if true; then timeout 5 true; fi", "gnu-only-command"},
			{"after do", "while true; do md5sum file; done", "gnu-only-checksum"},
			{"command prefix", "command timeout 5 true", "gnu-only-command"},
			{"env prefix", "env LC_ALL=C timeout 5 true", "gnu-only-command"},
			{"assignment prefix", "LC_ALL=C grep -P 'a+' file", "gnu-only-flag"},
			{"command substitution", `now="$(date -d now +%s)"`, "gnu-only-flag"},
			{"subshell", "(flock 9)", "gnu-only-command"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				root := newShellPortabilityFixture(t, tc.line+"\n")
				shellPortabilityExpect(t, root, 1, tc.rule+": "+tc.line)
			})
		}
	})

	t.Run("a quoted hash does not truncate the line", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			line string
			rule string
		}{
			{
				"double-quoted hash before a checksum",
				`printf '%s\n' "see #1" && sha256sum "$1"`,
				"gnu-only-checksum",
			},
			{
				"double-quoted hash before a gnu flag",
				`echo "a # b" ; stat -c %W "$1"`,
				"gnu-only-flag",
			},
			{
				"single-quoted hash before mapfile",
				`printf '%s # x' foo; mapfile -t arr < "$1"`,
				"bash-4-feature",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				root := newShellPortabilityFixture(t, tc.line+"\n")
				shellPortabilityExpect(t, root, 1, tc.rule+": "+tc.line)
			})
		}
	})

	t.Run("an allow marker after unquoted code still opts out", func(t *testing.T) {
		t.Parallel()
		root := newShellPortabilityFixture(
			t,
			`printf '%s\n' "see #1" && sha256sum "$1" # portability:allow gnu-only-checksum shasum is the macOS fallback below`+"\n",
		)
		shellPortabilityExpect(t, root, 0, "no findings")
	})

	t.Run("allow marker on the line above", func(t *testing.T) {
		t.Parallel()
		root := newShellPortabilityFixture(
			t,
			`# portability:allow gnu-only-command BSD fallback below keeps macOS working
timeout 5 true
`,
		)
		shellPortabilityExpect(t, root, 0, "no findings")
	})

	t.Run("allow marker on the same line", func(t *testing.T) {
		t.Parallel()
		root := newShellPortabilityFixture(
			t,
			"sed -i 's/a/b/' file # portability:allow gnu-only-flag BSD sed has no in-place edit\n",
		)
		shellPortabilityExpect(t, root, 0, "no findings")
	})

	t.Run("allow marker naming another rule does not cover", func(t *testing.T) {
		t.Parallel()
		root := newShellPortabilityFixture(t, `# portability:allow gnu-only-flag not the command rule
timeout 5 true
`)
		shellPortabilityExpect(t, root, 1, "gnu-only-command: timeout 5 true")
	})

	t.Run("allow marker without a reason is refused", func(t *testing.T) {
		t.Parallel()
		root := newShellPortabilityFixture(t, `# portability:allow gnu-only-command
timeout 5 true
`)
		shellPortabilityExpect(t, root, 1, "allow-marker: missing a reason")
	})

	t.Run("allow marker naming an unknown rule is refused", func(t *testing.T) {
		t.Parallel()
		root := newShellPortabilityFixture(t, `# portability:allow gnu-only-command-typo a reason
true
`)
		shellPortabilityExpect(t, root, 1, "allow-marker: unknown rule gnu-only-command-typo")
	})

	t.Run("a marker above a comment does not reach the code", func(t *testing.T) {
		t.Parallel()
		root := newShellPortabilityFixture(t, `# portability:allow gnu-only-command reason
# another comment
timeout 5 true
`)
		shellPortabilityExpect(t, root, 1, "gnu-only-command: timeout 5 true")
	})

	t.Run("help prints usage", func(t *testing.T) {
		t.Parallel()
		result := shellPortabilityRun(t, "--help")
		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Usage: ci/check-shell-portability.sh")
	})

	t.Run("unknown option is a usage error", func(t *testing.T) {
		t.Parallel()
		result := shellPortabilityRun(t, "--bogus")
		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "unknown option")
	})

	t.Run("two arguments are a usage error", func(t *testing.T) {
		t.Parallel()
		result := shellPortabilityRun(t, "one", "two")
		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "unexpected argument")
	})

	t.Run("a non-git root is a setup error", func(t *testing.T) {
		t.Parallel()
		result := shellPortabilityRun(t, t.TempDir())
		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "not a git checkout")
	})
}

// newShellPortabilityFixture writes content as the only fixture script in a
// fresh git checkout, so `git ls-files '*.sh'` sees it.
func newShellPortabilityFixture(t *testing.T, content string) string {
	t.Helper()
	root := t.TempDir()
	gitRun(t, root, "init", "-q", "--template=")
	path := filepath.Join(root, "bin", "case.sh")
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("create dir for %s: %v", path, err)
	}
	writeDoc(t, path, content)
	// -f so a host core.excludesFile naming *.sh cannot leave the fixture
	// script untracked, and an empty attributes file so the host's is not read.
	gitRun(t, root, "-c", "core.attributesFile=/dev/null", "add", "-f", "-A")
	return root
}

// shellPortabilityRun runs the real checker with exactly args.
func shellPortabilityRun(t *testing.T, args ...string) ScriptResult {
	t.Helper()
	repository := repositoryRoot(t)
	script := filepath.Join(repository, "ci", "check-shell-portability.sh")
	return RunScript(t, repository, nil, script, args...)
}

// shellPortabilityExpect runs the checker against root and asserts its exit
// status and, when non-empty, a substring of its combined output.
func shellPortabilityExpect(t *testing.T, root string, wantStatus int, wantSubstring string) {
	t.Helper()
	result := shellPortabilityRun(t, root)
	assertStatus(t, result, wantStatus)
	if wantSubstring == "" {
		return
	}
	combined := result.Stdout + result.Stderr
	if !strings.Contains(combined, wantSubstring) {
		t.Errorf("output does not contain %q\nstdout:\n%s\nstderr:\n%s", wantSubstring, result.Stdout, result.Stderr)
	}
}
