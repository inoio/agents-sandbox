package scripts

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRequestCoderabbit drives scripts/request-coderabbit.sh through a fake gh
// and a fake allowance check: the file-count preflight, the allowance verdict,
// and the label-versus-comment request it posts.
func TestRequestCoderabbit(t *testing.T) {
	t.Parallel()

	t.Run("adds the review-ready label when the allowance is free", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, false)

		result := h.run("42")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "review-ready label")
		assertContains(t, "argv", h.argv(), "pr edit 42 --add-label review-ready")
		assertNotContains(t, "argv", h.argv(), "pr comment")
	})

	t.Run("allows exactly one hundred files", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(100, false)

		result := h.run("42")

		assertStatus(t, result, 0)
		assertContains(t, "argv", h.argv(), "pr edit 42 --add-label review-ready")
	})

	t.Run("refuses more than one hundred files before checking or posting", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(103, false)

		result := h.run("42")

		assertStatus(t, result, 4)
		assertContains(t, "stderr", result.Stderr, "103")
		assertContains(t, "stderr", result.Stderr, "100")
		assertContains(t, "stderr", result.Stderr, "Greptile")
		assertNotContains(t, "argv", h.argv(), "pr edit")
		assertNotContains(t, "argv", h.argv(), "pr comment")
		if called := readText(t, h.allowanceCalled); called != "" {
			t.Errorf("the allowance check ran for an oversized PR: %q", called)
		}
	})

	t.Run("requests by comment when the label is already present", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, true)

		result := h.run("42")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "comment")
		assertContains(t, "argv", h.argv(), "pr comment 42 --body @coderabbitai review")
		assertNotContains(t, "argv", h.argv(), "pr edit")
	})

	t.Run("requests by comment when asked explicitly", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, false)

		result := h.run("42", "--comment")

		assertStatus(t, result, 0)
		assertContains(t, "argv", h.argv(), "pr comment 42 --body @coderabbitai review")
		assertNotContains(t, "argv", h.argv(), "pr edit")
	})

	t.Run("refuses when the hourly allowance is spent", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, false)
		h.extraEnv = map[string]string{
			"FAKE_ALLOWANCE_STATUS": "3\n",
			"FAKE_ALLOWANCE_OUTPUT": "coderabbit-allowance: spent until 2026-12-20T13:00:00Z (https://example.test/pull/1)\n",
		}

		result := h.run("42")

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout, "spent until 2026-12-20T13:00:00Z")
		assertNotContains(t, "argv", h.argv(), "pr edit")
		assertNotContains(t, "argv", h.argv(), "pr comment")
	})

	t.Run("fails when the allowance check cannot read", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, false)
		h.extraEnv = map[string]string{
			"FAKE_ALLOWANCE_STATUS": "1\n",
			"FAKE_ALLOWANCE_OUTPUT": "coderabbit-allowance: cannot read the issue events\n",
		}

		result := h.run("42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "allowance check failed")
		assertContains(t, "stderr", result.Stderr, "cannot read the issue events")
		assertNotContains(t, "argv", h.argv(), "pr edit")
		assertNotContains(t, "argv", h.argv(), "pr comment")
	})

	t.Run("fails when the pull request cannot be read", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		_ = os.Remove(filepath.Join(h.dataDir, "pr.json"))

		result := h.run("42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not read PR #42")
		assertNotContains(t, "argv", h.argv(), "pr edit")
	})

	t.Run("fails when posting the request fails", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, false)
		h.writePostError("HTTP 422: Validation Failed\n")

		result := h.run("42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "request-coderabbit:")
		assertContains(t, "stderr", result.Stderr, "could not add the review-ready label")
		assertContains(t, "stderr", result.Stderr, "Validation Failed")
	})

	t.Run("fails when posting the comment fails", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, true)
		h.writePostError("HTTP 500: Internal Server Error\n")

		result := h.run("42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "request-coderabbit:")
		assertContains(t, "stderr", result.Stderr, "could not comment on PR #42")
		assertContains(t, "stderr", result.Stderr, "Internal Server Error")
	})

	t.Run("usage errors", func(t *testing.T) {
		t.Parallel()
		cases := map[string][]string{
			"no arguments":   {},
			"non-numeric PR": {"zero"},
			"unknown option": {"42", "--label"},
			"extra argument": {"42", "extra"},
		}
		for name, args := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newRequestCoderabbitHarness(t)

				result := h.run(args...)

				assertStatus(t, result, 2)
				assertContains(t, "stderr", result.Stderr, "request-coderabbit:")
				assertNotContains(t, "argv", h.argv(), "pr edit")
				assertNotContains(t, "argv", h.argv(), "pr comment")
			})
		}
	})

	t.Run("-h prints usage", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)

		result := h.run("-h")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Usage:")
		assertContains(t, "stdout", result.Stdout, "request-coderabbit.sh <PR_NUMBER> [--comment]")
	})
}

type requestCoderabbitHarness struct {
	t               *testing.T
	workDir         string
	dataDir         string
	binDir          string
	argvPath        string
	allowancePath   string
	allowanceCalled string
	allowanceScript string
	extraEnv        map[string]string
}

func newRequestCoderabbitHarness(t *testing.T) *requestCoderabbitHarness {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	allowanceScript := filepath.Join(root, "fake-allowance.sh")
	writeExecutable(t, allowanceScript, `#!/usr/bin/env bash
if [[ -n "${FAKE_ALLOWANCE_CALLED:-}" ]]; then
  printf 'called\n' >> "$FAKE_ALLOWANCE_CALLED"
fi
printf '%s' "${FAKE_ALLOWANCE_OUTPUT:-coderabbit-allowance: free - request CodeRabbit
}"
exit "${FAKE_ALLOWANCE_STATUS:-0}"
`)
	return &requestCoderabbitHarness{
		t:               t,
		workDir:         root,
		dataDir:         dataDir,
		binDir:          BinDir(t, "gh"),
		argvPath:        filepath.Join(root, "argv.txt"),
		allowancePath:   allowanceScript,
		allowanceCalled: filepath.Join(root, "allowance-called"),
		allowanceScript: allowanceScript,
	}
}

func writeExecutable(tb testing.TB, path, content string) {
	tb.Helper()
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		tb.Fatalf("write %s: %v", path, err)
	}
}

func (h *requestCoderabbitHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	_ = os.Remove(h.allowanceCalled)
	env := map[string]string{
		"REQUEST_CODERABBIT_FAKE_GH":   "1",
		"REQUEST_CODERABBIT_DIR":       h.dataDir,
		"REQUEST_CODERABBIT_ALLOWANCE": h.allowanceScript,
		"FAKE_ALLOWANCE_CALLED":        h.allowanceCalled,
		"GH_ARGV":                      h.argvPath,
		"PATH":                         h.binDir + string(os.PathListSeparator) + envOption("PATH"),
	}
	maps.Copy(env, h.extraEnv)
	return RunScript(h.t, h.workDir, env, repositoryScript(h.t, "request-coderabbit.sh"), args...)
}

func (h *requestCoderabbitHarness) writePR(changedFiles int, labeled bool) {
	h.t.Helper()
	labels := []map[string]any{}
	if labeled {
		labels = append(labels, map[string]any{"name": "review-ready"})
	}
	writeJSON(h.t, filepath.Join(h.dataDir, "pr.json"), map[string]any{
		"changedFiles": changedFiles,
		"labels":       labels,
	})
}

func (h *requestCoderabbitHarness) writePostError(message string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "post-error.txt"), message)
}

func (h *requestCoderabbitHarness) argv() string {
	return readText(h.t, h.argvPath)
}

// requestCoderabbitFakeGh serves the PR metadata read and the label/comment
// post for request-coderabbit.sh. It activates only under its own env marker.
func requestCoderabbitFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	if envOption("REQUEST_CODERABBIT_FAKE_GH") == "" || len(args) < 2 {
		return false, "", "", 0
	}
	dir := envOption("REQUEST_CODERABBIT_DIR")
	joined := strings.Join(args, " ")
	switch {
	case args[0] == "pr" && args[1] == "view":
		return prReviewRecordServe(args, filepath.Join(dir, "pr.json"))
	case (args[0] == "pr" && args[1] == "edit") || (args[0] == "pr" && args[1] == "comment"):
		if message, err := os.ReadFile(filepath.Join(dir, "post-error.txt")); err == nil {
			return true, "", string(message), 1
		}
		return true, "", "", 0
	default:
		return true, "", "fake gh: unexpected call: " + joined + "\n", 1
	}
}
