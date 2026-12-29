package scripts

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestEnqueuePr ports every case of the bash harness scripts/test-enqueue-pr.sh,
// asserting the same exit codes, output substrings, recorded gh argv, and call
// ordering. The script itself creates no git fixtures, so the cases differ only
// in the canned gh responses.
func TestEnqueuePr(t *testing.T) {
	t.Parallel()
	t.Run("a failure on a head that moved is watched again", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(`{"state":"OPEN","id":"PR_15"}`, nil, map[string]string{
			"GH_HEAD_MOVES_AFTER":    "1",
			"GH_HEAD_READS_FILE":     filepath.Join(h.workDir, "head_reads"),
			"GH_CHECKS_FAIL_WATCHES": "1",
			"GH_CHECKS_WATCHES_FILE": filepath.Join(h.workDir, "watches"),
		}, "42")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "its head moved to new-head; watching the new commit")
		assertContains(t, "argv", h.argv(), "sha=new-head")
	})

	t.Run("a pass on a head that moved is watched again before the enqueue", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		// The watch passes on the old head; by the time it ends, the head moved.
		result := h.run(`{"state":"OPEN","id":"PR_17"}`, nil, map[string]string{
			"GH_HEAD_MOVES_AFTER":    "1",
			"GH_HEAD_READS_FILE":     filepath.Join(h.workDir, "head_reads"),
			"GH_CHECKS_FAIL_WATCHES": "0",
		}, "42")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "its head moved to new-head")
		assertContains(t, "argv", h.argv(), "sha=new-head")
		if watches := strings.Count(h.argv(), "pr checks 42 --required --watch"); watches != 2 {
			t.Errorf("watched %d times, want 2 (the old head, then the new one)", watches)
		}
	})

	t.Run("a failure on an unchanged head stands after one watch", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(`{"state":"OPEN","id":"PR_16","headRefOid":"same-head"}`, nil,
			map[string]string{"GH_CHECKS_EXIT": "1"}, "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "checks did not pass")
		assertNotContains(t, "argv", h.argv(), "merge-async")
		if watches := strings.Count(h.argv(), "pr checks 42 --required --watch"); watches != 1 {
			t.Errorf("watched %d times, want 1", watches)
		}
	})

	t.Run("a watch failure the plain check does not confirm is watched again", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(`{"state":"OPEN","id":"PR_18","headRefOid":"same-head"}`, nil, map[string]string{
			"GH_CHECKS_FAIL_WATCHES": "1",
			"GH_CHECKS_WATCHES_FILE": filepath.Join(h.workDir, "watches"),
		}, "42")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "its checks changed after the watch; watching again")
		assertContains(t, "argv", h.argv(), "sha=same-head")
	})

	t.Run("gives up after three watches", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(`{"state":"OPEN","id":"PR_19","headRefOid":"same-head"}`, nil, map[string]string{
			"GH_CHECKS_FAIL_WATCHES": "9",
			"GH_CHECKS_WATCHES_FILE": filepath.Join(h.workDir, "watches"),
		}, "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "gave up after 3 watches")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("force skips the check watch and enqueues the current head", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(`{"state":"OPEN","id":"PR_20","headRefOid":"forced-head"}`, nil, nil, "--force", "42")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "skipping check wait (--force)")
		assertContains(t, "argv", h.argv(), "pulls/42/merge-async")
		assertContains(t, "argv", h.argv(), "sha=forced-head")
		assertNotContains(t, "argv", h.argv(), "pr checks")
	})

	t.Run("usage errors", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)
		for name, args := range map[string][]string{
			"no PR":                     {},
			"two PRs without stack":     {"41", "42"},
			"stack without PRs":         {"--stack"},
			"native stack without PRs":  {"--native-stack"},
			"native stack with two PRs": {"--native-stack", "41", "42"},
			"force without PR":          {"--force"},
			"not a number":              {"--stack", "41", "x"},
		} {
			if result := h.run(`{}`, nil, nil, args...); result.Status != 2 {
				t.Errorf("%s: exit %d, want 2", name, result.Status)
			}
		}
	})

	t.Run("stack lands bottom-up, retargeting the upper PR", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runStack(map[string]string{
			"41": `{"state":"OPEN","id":"PR_41","baseRefName":"main","headRefName":"feat-a","headRefOid":"a41"}`,
			"42": `{"state":"OPEN","id":"PR_42","baseRefName":"feat-a","headRefName":"feat-b","headRefOid":"b42"}`,
		}, map[string]string{"GH_STACK_MERGE": "1"}, "41", "42")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "stack landed: 41 42")
		assertContains(t, "argv", h.argv(), "pr edit 42 --base main")
		assertNotContains(t, "argv", h.argv(), "pr edit 41 --base")
		assertEnqueuePrCallOrder(t, h.argv(), "pulls/41/merge-async", "pr edit 42 --base main")
		assertEnqueuePrCallOrder(t, h.argv(), "pr edit 42 --base main", "pulls/42/merge-async")
		assertContains(t, "argv", h.argv(), "sha=b42")
		assertEnqueuePrCallOrder(t, h.argv(), "pr edit 42 --base main", "pr checks 42 --required --watch")
	})

	t.Run("native stack derives its members and lands through the derived top", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNative(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
			"42": nativeView(42, "feat-b", "b42"),
			"43": nativeView(43, "feat-c", "c43"),
		}, nativeStack(
			nativeMember(41, "open", ""),
			nativeMember(42, "open", ""),
			nativeMember(43, "open", ""),
		), nil, "42")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "stack 900: landing 41 42 43")
		assertContains(t, "stdout", result.Stdout, "stack landed: 41 42 43")
		assertContains(t, "argv", h.argv(), "pulls/43/merge-async")
		assertContains(t, "argv", h.argv(), "sha=c43")
		assertNotContains(t, "argv", h.argv(), "pulls/41/merge-async")
		assertNotContains(t, "argv", h.argv(), "pulls/42/merge-async")
	})

	t.Run("native stack derives the pending members after a partial landing", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNative(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
			"42": nativeView(42, "feat-b", "b42"),
			"43": nativeView(43, "feat-c", "c43"),
		}, nativeStack(
			nativeMember(41, "closed", "2026-12-13T00:00:00Z"),
			nativeMember(42, "open", ""),
			nativeMember(43, "open", ""),
		), nil, "41")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "stack 900: landing 42 43")
		assertContains(t, "argv", h.argv(), "pulls/43/merge-async")
		assertNotContains(t, "argv", h.argv(), "pr checks 41")
	})

	t.Run("native stack reports an already-landed stack as landed", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNative(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
		}, nativeStack(
			nativeMember(41, "closed", "2026-12-13T00:00:00Z"),
			nativeMember(42, "closed", "2026-12-13T00:00:00Z"),
		), nil, "41")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "already landed")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("native stack refuses a pull request outside a stack", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNative(map[string]string{
			"41": `{"state":"OPEN","id":"PR_41","baseRefName":"main","headRefName":"feat-a","headRefOid":"a41"}`,
		}, "", nil, "41")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "not part of a native stack")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("native stack refuses a member closed without merging", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNative(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
			"42": nativeView(42, "feat-b", "b42"),
		}, nativeStack(
			nativeMember(41, "open", ""),
			nativeMember(42, "closed", ""),
		), nil, "41")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "closed without merging")
		assertNotContains(t, "argv", h.argv(), "pr checks")
	})

	t.Run("native stack of one member lands through it", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNative(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
		}, nativeStack(nativeMember(41, "open", "")), nil, "41")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "stack landed: 41")
		assertContains(t, "argv", h.argv(), "sha=a41")
	})

	t.Run("native stack force skips the check watches", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNativeForced(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
		}, nativeStack(nativeMember(41, "open", "")), nil, "41")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "stack landed: 41")
		assertContains(t, "stdout", result.Stdout, "skipping check wait (--force)")
		assertContains(t, "argv", h.argv(), "sha=a41")
		assertNotContains(t, "argv", h.argv(), "pr checks")
	})

	t.Run("native stack waits while only the top holds the queue entry", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNative(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
			"42": nativeView(42, "feat-b", "b42"),
		}, nativeStack(
			nativeMember(41, "open", ""),
			nativeMember(42, "open", ""),
		), map[string]string{"GH_NATIVE_STACK_MERGE_AFTER": "4"}, "41")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "stack landed: 41 42")
	})

	t.Run("native stack waits out a submission the queue has not admitted", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNative(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
			"42": nativeView(42, "feat-b", "b42"),
		}, nativeStack(
			nativeMember(41, "open", ""),
			nativeMember(42, "open", ""),
		), map[string]string{
			"GH_NATIVE_STACK_ADMIT_AFTER": "4",
			"GH_NATIVE_STACK_MERGE_AFTER": "4",
			"ENQUEUE_PR_ADMIT_POLLS":      "6",
		}, "41")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "stack landed: 41 42")
	})

	t.Run("native stack fails when the queue drops it after admission", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNative(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
			"42": nativeView(42, "feat-b", "b42"),
		}, nativeStack(
			nativeMember(41, "open", ""),
			nativeMember(42, "open", ""),
		), map[string]string{"GH_NATIVE_STACK_EJECT_AFTER": "2", "GH_NATIVE_STACK_MERGE_AFTER": "99"}, "41")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "dropped from the merge queue")
	})

	t.Run("native stack reports an admission timeout as a timeout", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNative(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
		}, nativeStack(nativeMember(41, "open", "")), map[string]string{
			"GH_NATIVE_STACK_ADMIT_AFTER": "99",
			"ENQUEUE_PR_ADMIT_POLLS":      "2",
		}, "41")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "did not admit")
		assertNotContains(t, "stderr", result.Stderr, "dropped from the merge queue")
	})

	t.Run("native stack stops when a member's checks fail", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNative(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
			"42": nativeView(42, "feat-b", "b42"),
		}, nativeStack(
			nativeMember(41, "open", ""),
			nativeMember(42, "open", ""),
		), map[string]string{"GH_CHECKS_EXIT": "1"}, "41")

		assertStatus(t, result, 1)
		assertNotContains(t, "argv", h.argv(), "merge-async")
		assertNotContains(t, "argv", h.argv(), "pr checks 42")
	})

	t.Run("native stack stops on a member's conflict", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNative(map[string]string{
			"41": `{"state":"OPEN","id":"PR_41","baseRefName":"main","headRefName":"feat-a","headRefOid":"a41",` +
				`"mergeable":"CONFLICTING","mergeStateStatus":"DIRTY","stack":{"number":900}}`,
		}, nativeStack(nativeMember(41, "open", "")), nil, "41")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "has merge conflicts")
		assertNotContains(t, "argv", h.argv(), "pr checks 41 --required --watch")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("native stack refuses a decision that changed during the watches", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNative(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
			"42": nativeView(42, "feat-b", "b42"),
		}, nativeStack(
			nativeMember(41, "open", ""),
			nativeMember(42, "open", ""),
		), map[string]string{"GH_REVIEW_DECISION_AFTER": "4"}, "41")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "CHANGES_REQUESTED")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("native stack stops when a member's head moves before the request", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runNative(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
			"42": nativeView(42, "feat-b", "b42"),
		}, nativeStack(
			nativeMember(41, "open", ""),
			nativeMember(42, "open", ""),
		), map[string]string{"GH_STACK_HEAD_AFTER": "4"}, "41")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "its head moved")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("stack stops when the retarget fails", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runStack(map[string]string{
			"41": `{"state":"OPEN","id":"PR_41","baseRefName":"main","headRefName":"feat-a","headRefOid":"a41"}`,
			"42": `{"state":"OPEN","id":"PR_42","baseRefName":"feat-a","headRefName":"feat-b","headRefOid":"b42"}`,
		}, map[string]string{"GH_STACK_MERGE": "1", "GH_PR_EDIT_EXIT": "1"}, "41", "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "retargeting to main failed")
		assertNotContains(t, "argv", h.argv(), "pulls/42/merge-async")
	})

	t.Run("stack refuses an upper PR whose review requests changes", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runStack(map[string]string{
			"41": `{"state":"OPEN","id":"PR_41","baseRefName":"main","headRefName":"feat-a","headRefOid":"a41"}`,
			"42": `{"state":"OPEN","id":"PR_42","baseRefName":"feat-a","headRefName":"feat-b","headRefOid":"b42",` +
				`"reviewDecision":"CHANGES_REQUESTED","reviews":[]}`,
		}, map[string]string{"GH_STACK_MERGE": "1"}, "41", "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "CHANGES_REQUESTED")
		assertContains(t, "argv", h.argv(), "pulls/41/merge-async")
		// The upper PR's guard refuses before it pays for its check watch.
		assertNotContains(t, "argv", h.argv(), "pr checks 42")
		assertNotContains(t, "argv", h.argv(), "pr edit 42 --base")
		assertNotContains(t, "argv", h.argv(), "pulls/42/merge-async")
	})

	t.Run("stack leaves the upper PR's base unchanged when its review gate fails", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runStack(map[string]string{
			"41": `{"state":"OPEN","id":"PR_41","baseRefName":"main","headRefName":"feat-a","headRefOid":"a41"}`,
			"42": `{"state":"OPEN","id":"PR_42","baseRefName":"feat-a","headRefName":"feat-b","headRefOid":"b42"}`,
		}, map[string]string{
			"GH_STACK_MERGE":                "1",
			"ENQUEUE_PR_FAKE_GATE_FAIL_FOR": "42",
			"ENQUEUE_PR_FAKE_GATE_ARGV":     filepath.Join(h.workDir, "gate_argv"),
		}, "41", "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "review-gate: PR #42: fail (no-review)")
		assertContains(t, "argv", h.argv(), "pulls/41/merge-async")
		assertContains(t, "gate argv", readText(t, filepath.Join(h.workDir, "gate_argv")), "42")
		assertNotContains(t, "argv", h.argv(), "pr edit 42 --base")
		assertNotContains(t, "argv", h.argv(), "pulls/42/merge-async")
	})

	t.Run("stack restores the upper PR's base when the gate fails after retargeting", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		// PR #41 and #42's early preflight pass (three gate calls); the gate
		// re-read after retargeting PR #42 fails and must restore its base.
		result := h.runStack(map[string]string{
			"41": `{"state":"OPEN","id":"PR_41","baseRefName":"main","headRefName":"feat-a","headRefOid":"a41"}`,
			"42": `{"state":"OPEN","id":"PR_42","baseRefName":"feat-a","headRefName":"feat-b","headRefOid":"b42"}`,
		}, map[string]string{
			"GH_STACK_MERGE":                  "1",
			"ENQUEUE_PR_FAKE_GATE_FAIL_AFTER": "3",
			"ENQUEUE_PR_FAKE_GATE_COUNT":      filepath.Join(h.workDir, "gate_calls"),
			"ENQUEUE_PR_FAKE_GATE_ARGV":       filepath.Join(h.workDir, "gate_argv"),
		}, "41", "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "review-gate: PR #42: fail (no-review)")
		assertContains(t, "gate argv", readText(t, filepath.Join(h.workDir, "gate_argv")), "42")
		assertContains(t, "argv", h.argv(), "pulls/41/merge-async")
		assertContains(t, "argv", h.argv(), "pr edit 42 --base main")
		assertContains(t, "argv", h.argv(), "pr edit 42 --base feat-a")
		assertContains(t, "stdout", result.Stdout, "restored its base to feat-a")
		assertEnqueuePrCallOrder(t, h.argv(), "pr edit 42 --base main", "pr edit 42 --base feat-a")
		assertNotContains(t, "argv", h.argv(), "pulls/42/merge-async")
	})

	t.Run("stack reports a failed base restore after retargeting", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runStack(map[string]string{
			"41": `{"state":"OPEN","id":"PR_41","baseRefName":"main","headRefName":"feat-a","headRefOid":"a41"}`,
			"42": `{"state":"OPEN","id":"PR_42","baseRefName":"feat-a","headRefName":"feat-b","headRefOid":"b42"}`,
		}, map[string]string{
			"GH_STACK_MERGE":                  "1",
			"ENQUEUE_PR_FAKE_GATE_FAIL_AFTER": "3",
			"ENQUEUE_PR_FAKE_GATE_COUNT":      filepath.Join(h.workDir, "gate_calls"),
			"GH_PR_EDIT_FAIL_BASE":            "feat-a",
		}, "41", "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not restore its base to feat-a; it remains on main")
		assertNotContains(t, "argv", h.argv(), "pulls/42/merge-async")
	})

	t.Run("stack restores the upper PR's base when its check watch fails after retargeting", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runStack(map[string]string{
			"41": `{"state":"OPEN","id":"PR_41","baseRefName":"main","headRefName":"feat-a","headRefOid":"a41"}`,
			"42": `{"state":"OPEN","id":"PR_42","baseRefName":"feat-a","headRefName":"feat-b","headRefOid":"b42"}`,
		}, map[string]string{
			"GH_STACK_MERGE":         "1",
			"GH_CHECKS_FAIL_FOR":     "42",
			"GH_CHECKS_FAIL_WATCHES": "1",
			"GH_CHECKS_WATCHES_FILE": filepath.Join(h.workDir, "watches"),
		}, "41", "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "checks did not pass")
		assertContains(t, "argv", h.argv(), "pr edit 42 --base main")
		assertContains(t, "argv", h.argv(), "pr edit 42 --base feat-a")
		assertEnqueuePrCallOrder(t, h.argv(), "pr edit 42 --base main", "pr checks 42 --required --watch")
		assertNotContains(t, "argv", h.argv(), "pulls/42/merge-async")
	})

	t.Run("stack stops on a conflict found while waiting for checks", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runStack(map[string]string{
			"41": `{"state":"OPEN","id":"PR_41","baseRefName":"main","headRefName":"feat-a","headRefOid":"a41",` +
				`"mergeable":"CONFLICTING","mergeStateStatus":"DIRTY"}`,
		}, map[string]string{"GH_STACK_MERGE": "1"}, "41")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "has merge conflicts")
		assertNotContains(t, "argv", h.argv(), "pr checks 41 --required --watch")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("a conflict that appears while checks register is fatal", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		// load_pr, the early review-decision read, and watch_checks' first
		// conflict probe see a clean PR; the probe inside wait_for_checks' loop
		// sees the conflict.
		result := h.run(`[`+
			`{"state":"OPEN","id":"PR_14"},`+
			`{"state":"OPEN","id":"PR_14"},`+
			`{"state":"OPEN","id":"PR_14"},`+
			`{"state":"OPEN","id":"PR_14","mergeable":"CONFLICTING","mergeStateStatus":"DIRTY"}]`,
			nil, map[string]string{"GH_CHECKS_NOREPORT": "5"}, "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "has merge conflicts")
		assertNotContains(t, "argv", h.argv(), "pr checks 42 --required --watch")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("an unreadable review decision refuses the enqueue", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(
			`{"state":"OPEN","id":"PR_19","headRefOid":"same-head"}`,
			nil,
			map[string]string{"GH_REVIEW_DECISION_EXIT": "1"},
			"42",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not read its review decision; not enqueueing")
		assertNotContains(t, "argv", h.argv(), "pr checks")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("a review still requesting changes names it and refuses the enqueue", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(
			`{"state":"OPEN","id":"PR_19","headRefOid":"same-head","reviewDecision":"CHANGES_REQUESTED",`+
				`"reviews":[`+
				`{"author":{"login":"earlier-reviewer"},"state":"CHANGES_REQUESTED","submittedAt":"2026-12-01T09:00:00Z"},`+
				`{"author":{"login":"earlier-reviewer"},"state":"APPROVED","submittedAt":"2026-12-04T12:00:00Z"},`+
				`{"author":{"login":"coderabbitai[bot]"},"state":"CHANGES_REQUESTED","submittedAt":"2026-12-02T09:00:00Z"},`+
				`{"author":{"login":"coderabbitai[bot]"},"state":"CHANGES_REQUESTED","submittedAt":"2026-12-02T10:00:00Z"},`+
				`{"author":{"login":"greptile-apps[bot]"},"state":"CHANGES_REQUESTED","submittedAt":"2026-12-01T07:00:00Z"},`+
				`{"author":{"login":"greptile-apps[bot]"},"state":"COMMENTED","submittedAt":"2026-12-03T11:00:00Z"},`+
				`{"author":{"login":"commenter"},"state":"COMMENTED","submittedAt":"2026-12-05T11:00:00Z"}]}`,
			nil,
			nil,
			"42",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "CHANGES_REQUESTED")
		assertContains(t, "stderr", result.Stderr, "request a re-review")
		// Each author's latest effective review decides: the author who approved
		// again is not named, an older CHANGES_REQUESTED is not named, and a
		// newer COMMENTED review does not clear a standing request.
		assertContains(t, "stderr", result.Stderr,
			"coderabbitai[bot] at 2026-12-02T10:00:00Z, greptile-apps[bot] at 2026-12-01T07:00:00Z")
		assertNotContains(t, "stderr", result.Stderr, "earlier-reviewer")
		assertNotContains(t, "stderr", result.Stderr, "commenter")
		assertContains(t, "argv", h.argv(), "pr view 42 --json reviews")
		assertNotContains(t, "argv", h.argv(), "pr checks")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("an unnameable requesting review still refuses the enqueue", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		// gh answers `reviews: []` when no review requests changes; the
		// secondary lookup yields nothing and the generic refusal still stands.
		result := h.run(
			`{"state":"OPEN","id":"PR_19","headRefOid":"same-head","reviewDecision":"CHANGES_REQUESTED","reviews":[]}`,
			nil,
			nil,
			"42",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "has a CHANGES_REQUESTED review;")
		assertNotContains(t, "stderr", result.Stderr, "review from")
		assertNotContains(t, "stderr", result.Stderr, "null at null")
		assertNotContains(t, "argv", h.argv(), "pr checks")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("a decision that changes during the check watch refuses the enqueue", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		// The early read approves, so the check watch runs; the late read sees
		// the request for changes and must refuse before the enqueue.
		result := h.run(
			`{"state":"OPEN","id":"PR_21","headRefOid":"same-head","reviews":[]}`,
			nil,
			map[string]string{
				"GH_REVIEW_DECISION_AFTER":      "1",
				"GH_REVIEW_DECISION_READS_FILE": filepath.Join(h.workDir, "review_decision_reads"),
			},
			"42",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "CHANGES_REQUESTED")
		assertContains(t, "argv", h.argv(), "pr checks 42 --required --watch")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("an approving review enqueues", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(
			`{"state":"OPEN","id":"PR_20","headRefOid":"same-head","reviewDecision":"APPROVED"}`,
			nil,
			nil,
			"42",
		)

		assertStatus(t, result, 0)
		assertContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("an unreviewed non-trivial PR is refused before the check watch", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(
			`{"state":"OPEN","id":"PR_25","headRefOid":"same-head"}`,
			nil,
			map[string]string{
				"ENQUEUE_PR_FAKE_GATE_EXIT":   "1",
				"ENQUEUE_PR_FAKE_GATE_OUTPUT": "review-gate: PR #42: fail (no-review)\nreview-gate: PR #42: next: request a review",
			},
			"42",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "review-gate: PR #42: fail (no-review)")
		assertContains(t, "stderr", result.Stderr, "the review gate names what is missing")
		assertNotContains(t, "argv", h.argv(), "pr checks")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("a PR the review gate passes is enqueued", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(
			`{"state":"OPEN","id":"PR_26","headRefOid":"same-head"}`,
			nil,
			map[string]string{
				"ENQUEUE_PR_FAKE_GATE_OUTPUT": "review-gate: PR #42: pass (review at head from coderabbit)",
				"ENQUEUE_PR_FAKE_GATE_ARGV":   filepath.Join(h.workDir, "gate_argv"),
			},
			"42",
		)

		assertStatus(t, result, 0)
		assertContains(t, "argv", h.argv(), "merge-async")
		assertContains(t, "gate argv", readText(t, filepath.Join(h.workDir, "gate_argv")), "42")
	})

	t.Run("a passing review gate's warning is surfaced", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(
			`{"state":"OPEN","id":"PR_27","headRefOid":"same-head"}`,
			nil,
			map[string]string{
				"ENQUEUE_PR_FAKE_GATE_OUTPUT": "review-gate: PR #42: pass (review at head from coderabbit)\n" +
					"review-gate: PR #42: warning: codecov/patch fail at same-head; inspect the Codecov report",
			},
			"42",
		)

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "warning: codecov/patch fail")
	})

	t.Run("the review gate runs after the review-decision preflight", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		// A standing CHANGES_REQUESTED must be reported even when the gate would
		// also refuse: the decision check runs first.
		result := h.run(
			`{"state":"OPEN","id":"PR_27","headRefOid":"same-head","reviewDecision":"CHANGES_REQUESTED","reviews":[]}`,
			nil,
			map[string]string{
				"ENQUEUE_PR_FAKE_GATE_EXIT":   "1",
				"ENQUEUE_PR_FAKE_GATE_OUTPUT": "review-gate: PR #42: fail (no-review)",
			},
			"42",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "has a CHANGES_REQUESTED review;")
		assertNotContains(t, "stderr", result.Stderr, "review-gate:")
	})

	t.Run("a review-gate read failure refuses the enqueue", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(
			`{"state":"OPEN","id":"PR_28","headRefOid":"same-head"}`,
			nil,
			map[string]string{
				"ENQUEUE_PR_FAKE_GATE_EXIT": "1",
				"ENQUEUE_PR_FAKE_GATE_OUTPUT": "review-gate: PR #42: fail (review-read-failed)\n" +
					"review-gate: PR #42: next: could not read the PR's reviews",
			},
			"42",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "review-read-failed")
		assertContains(t, "stderr", result.Stderr, "could not read the PR's reviews")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("a review that disappears during the check watch refuses the enqueue", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		// The early read passes, so the watch runs; the post-watch read must see
		// the gate fail and refuse before the request.
		result := h.run(
			`{"state":"OPEN","id":"PR_29","headRefOid":"same-head"}`,
			nil,
			map[string]string{
				"ENQUEUE_PR_FAKE_GATE_FAIL_AFTER": "1",
				"ENQUEUE_PR_FAKE_GATE_COUNT":      filepath.Join(h.workDir, "gate_calls"),
			},
			"42",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "review-gate: PR #42: fail (no-review)")
		assertContains(t, "argv", h.argv(), "pr checks 42 --required --watch")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("a native stack member without a review refuses the landing", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		// Only the bottom member fails: gating the top alone would land it.
		result := h.runNative(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
			"42": nativeView(42, "feat-b", "b42"),
		}, nativeStack(
			nativeMember(41, "open", ""),
			nativeMember(42, "open", ""),
		), map[string]string{"ENQUEUE_PR_FAKE_GATE_FAIL_FOR": "41"}, "41")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "review-gate: PR #41: fail (no-review)")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("a native stack member whose review disappears before the landing refuses", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		// Both members pass at watch time (two gate calls); the verify pass
		// re-reads the first member and must refuse before the landing request.
		result := h.runNative(map[string]string{
			"41": nativeView(41, "feat-a", "a41"),
			"42": nativeView(42, "feat-b", "b42"),
		}, nativeStack(
			nativeMember(41, "open", ""),
			nativeMember(42, "open", ""),
		), map[string]string{
			"ENQUEUE_PR_FAKE_GATE_FAIL_AFTER": "2",
			"ENQUEUE_PR_FAKE_GATE_COUNT":      filepath.Join(h.workDir, "gate_calls"),
		}, "41")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "review-gate: PR #41: fail (no-review)")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("stack refuses a base outside the stack", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runStack(map[string]string{
			"42": `{"state":"OPEN","id":"PR_42","baseRefName":"feat-a","headRefName":"feat-b","headRefOid":"b42"}`,
		}, map[string]string{"GH_STACK_MERGE": "1"}, "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "is based on feat-a, which is not the previous PR in the stack")
		assertNotContains(t, "argv", h.argv(), "merge-async")
		assertNotContains(t, "argv", h.argv(), "pr edit 42 --base")
	})

	t.Run("stack waits out a submission the queue has not admitted", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runStack(map[string]string{
			"41": `{"state":"OPEN","id":"PR_41","baseRefName":"main","headRefName":"feat-a","headRefOid":"a41"}`,
		}, map[string]string{
			"GH_STACK_MERGE":         "1",
			"GH_QUEUE_ADMIT_AFTER":   "3",
			"ENQUEUE_PR_ADMIT_POLLS": "5",
		}, "41")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "stack landed: 41")
	})

	t.Run("stack reports a PR that never enters the queue as an admission timeout", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.runStack(map[string]string{
			"41": `{"state":"OPEN","id":"PR_41","baseRefName":"main","headRefName":"feat-a","headRefOid":"a41","isInMergeQueue":false}`,
			"42": `{"state":"OPEN","id":"PR_42","baseRefName":"feat-a","headRefName":"feat-b","headRefOid":"b42"}`,
		}, nil, "41", "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "PR #41: the merge queue did not admit")
		assertNotContains(t, "argv", h.argv(), "pulls/42/merge-async")
	})

	t.Run("already merged", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(`{"state":"MERGED","id":"PR_1"}`, nil, nil, "42")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "already merged")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("checks pass", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(`{"state":"OPEN","id":"PR_2","headRefOid":"abc123"}`, nil, nil, "42")

		assertStatus(t, result, 0)
		assertContains(t, "argv", h.argv(), "pr view 42 --json state -q .state")
		// The watch is scoped to the ruleset's required checks, so an advisory
		// red check (codecov/patch) cannot block the enqueue.
		assertContains(t, "argv", h.argv(), "pr checks 42 --required --watch --fail-fast")
		assertContains(t, "argv", h.argv(), "api -X PUT repos/{owner}/{repo}/pulls/42/merge-async")
		assertContains(t, "argv", h.argv(), "merge_action=merge_queue")
		assertContains(t, "argv", h.argv(), "sha=abc123")
		assertContains(t, "stdout", result.Stdout, "enqueued (pending)")
		assertNotContains(t, "stdout", result.Stdout, "fake-tests")
	})

	t.Run("linked issue needs a backport", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(
			`{"state":"OPEN","id":"PR_10","closingIssuesReferences":[{"number":7}]}`,
			map[string][]string{"7": {"needs-backport"}},
			nil,
			"42",
		)

		assertStatus(t, result, 0)
		assertContains(
			t,
			"argv",
			h.argv(),
			"pr view 42 --json closingIssuesReferences -q .closingIssuesReferences[].number",
		)
		assertContains(t, "argv", h.argv(), "issue view 7 --json labels -q .labels[].name")
		assertContains(t, "argv", h.argv(), "pr edit 42 --add-label needs-backport")
		assertContains(
			t,
			"stdout",
			result.Stdout,
			"marked needs-backport (a backport PR will be opened by the backport audit)",
		)
		assertContains(t, "argv", h.argv(), "merge-async")
		assertEnqueuePrCallOrder(t, h.argv(), "merge-async", "pr edit 42 --add-label needs-backport")
	})

	t.Run("marker copy is refused", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(
			`{"state":"OPEN","id":"PR_13","closingIssuesReferences":[{"number":7}]}`,
			map[string][]string{"7": {"needs-backport"}},
			map[string]string{"GH_PR_EDIT_EXIT": "1"},
			"42",
		)

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "could not copy the marker; the issue label still governs the audit")
		assertContains(t, "argv", h.argv(), "merge-async")
		assertEnqueuePrCallOrder(t, h.argv(), "merge-async", "pr edit 42 --add-label needs-backport")
		assertNotContains(t, "stdout", result.Stdout, "marked needs-backport")
	})

	t.Run("linked issue does not need a backport", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(
			`{"state":"OPEN","id":"PR_11","closingIssuesReferences":[{"number":7}]}`,
			map[string][]string{"7": {}},
			nil,
			"42",
		)

		assertStatus(t, result, 0)
		assertNotContains(t, "argv", h.argv(), "pr edit")
		assertNotContains(t, "stdout", result.Stdout, "needs-backport")
	})

	t.Run("no closing issues", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(`{"state":"OPEN","id":"PR_12","closingIssuesReferences":[]}`, nil, nil, "42")

		assertStatus(t, result, 0)
		assertNotContains(t, "argv", h.argv(), "pr edit")
		assertNotContains(t, "argv", h.argv(), "issue view")
	})

	t.Run("checks not yet registered", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(`{"state":"OPEN","id":"PR_8"}`, nil, map[string]string{"GH_CHECKS_NOREPORT": "2"}, "42")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "enqueued (pending)")
	})

	t.Run("checks fail", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(`{"state":"OPEN","id":"PR_3"}`, nil, map[string]string{"GH_CHECKS_EXIT": "1"}, "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "checks did not pass")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("checks pending", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(`{"state":"OPEN","id":"PR_4"}`, nil, map[string]string{"GH_CHECKS_EXIT": "8"}, "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "checks are still pending")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("closed while waiting", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		// The first state read (resolving) sees the PR open, the next (after the
		// failed watch) closed.
		result := h.run(`{"state":"OPEN","id":"PR_5"}`, nil, map[string]string{
			"GH_CHECKS_EXIT":        "1",
			"GH_STATE_CLOSED_AFTER": "1",
			"GH_STATE_READS_FILE":   filepath.Join(h.workDir, "state_reads"),
		}, "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "closed while waiting")
		assertNotContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("closed", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(`{"state":"CLOSED","id":"PR_6"}`, nil, nil, "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "PR #42 is closed")
		assertNotContains(t, "argv", h.argv(), "pr checks")
	})

	t.Run("merge conflict", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(
			`{"state":"OPEN","id":"PR_9","mergeable":"CONFLICTING","mergeStateStatus":"DIRTY"}`,
			nil,
			nil,
			"42",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "merge conflicts")
		assertNotContains(t, "argv", h.argv(), "merge-async")
		assertNotContains(t, "argv", h.argv(), "pr checks")
	})

	t.Run("enqueue fails", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		result := h.run(`{"state":"OPEN","id":"PR_7"}`, nil, map[string]string{"GH_ENQUEUE_EXIT": "1"}, "42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "enqueue request failed")
		assertContains(t, "argv", h.argv(), "merge-async")
	})

	t.Run("usage", func(t *testing.T) {
		t.Parallel()
		h := newEnqueuePrHarness(t)

		if result := h.run(`{}`, nil, nil, "--help"); result.Status != 0 {
			t.Errorf("--help exit status = %d, want 0", result.Status)
		}
		if result := h.run(`{}`, nil, nil); result.Status != 2 {
			t.Errorf("no argument exit status = %d, want 2", result.Status)
		}
		if result := h.run(`{}`, nil, nil, "not-a-number"); result.Status != 2 {
			t.Errorf("non-numeric argument exit status = %d, want 2", result.Status)
		}
	})
}

// enqueuePrHarness drives scripts/enqueue-pr.sh with the specialized fake gh on
// PATH: a per-case view payload, an issue-label map, and knobs for the checks and
// mutation exits.
type enqueuePrHarness struct {
	t               *testing.T
	binDir          string
	workDir         string
	argvPath        string
	prViewPath      string
	prViewIndexPath string
	issueLabelsPath string
	noReportPath    string
	gatePath        string
}

func newEnqueuePrHarness(t *testing.T) *enqueuePrHarness {
	t.Helper()
	root := t.TempDir()
	gateDir := BinDir(t, "pr-review-gate")
	return &enqueuePrHarness{
		t:               t,
		binDir:          BinDir(t, "gh"),
		workDir:         root,
		argvPath:        filepath.Join(root, "argv.txt"),
		prViewPath:      filepath.Join(root, "pr_view.json"),
		prViewIndexPath: filepath.Join(root, "pr_view_index"),
		issueLabelsPath: filepath.Join(root, "issue_labels.json"),
		noReportPath:    filepath.Join(root, "noreport"),
		gatePath:        filepath.Join(gateDir, "pr-review-gate"),
	}
}

// run seeds the view payload and issue labels, clears the per-case recorders, and
// executes the script with args. extra overlays the harness's base environment.
// labels maps an issue number to its label names; nil means none.
func (h *enqueuePrHarness) run(
	view string,
	labels map[string][]string,
	extra map[string]string,
	args ...string,
) ScriptResult {
	h.t.Helper()
	writeDoc(h.t, h.prViewPath, view)
	if labels == nil {
		labels = map[string][]string{}
	}
	writeJSON(h.t, h.issueLabelsPath, labels)
	_ = os.Remove(h.argvPath)
	_ = os.Remove(h.prViewIndexPath)
	_ = os.Remove(h.noReportPath)
	env := map[string]string{
		"ENQUEUE_PR_FAKE_GH":        "1",
		"ENQUEUE_PR_RETRY_SECONDS":  "0",
		"ENQUEUE_PR_SETTLE_SECONDS": "0",
		"ENQUEUE_PR_REVIEW_GATE":    h.gatePath,
		"GH_ARGV":                   h.argvPath,
		"GH_PR_VIEW":                h.prViewPath,
		"GH_PR_VIEW_INDEX":          h.prViewIndexPath,
		"GH_ISSUE_LABELS":           h.issueLabelsPath,
		"GH_CHECKS_NOREPORT_FILE":   h.noReportPath,
		"PATH":                      h.binDir + string(os.PathListSeparator) + envOption("PATH"),
	}
	maps.Copy(env, extra)
	return RunScript(h.t, h.workDir, env, repositoryScript(h.t, "enqueue-pr.sh"), args...)
}

// runStack seeds one pr view payload per PR (number to JSON) and executes the
// script in stack mode with the PR numbers in order. extra overlays the base
// environment (GH_STACK_MERGE makes an enqueued PR merge).
func (h *enqueuePrHarness) runStack(docs map[string]string, extra map[string]string, prs ...string) ScriptResult {
	h.t.Helper()
	viewDir, enqueuedDir, pollDir := h.seedDirs(docs)
	stackEnv := map[string]string{
		"GH_PR_VIEW_DIR":                viewDir,
		"GH_ENQUEUED_DIR":               enqueuedDir,
		"GH_STACK_HEAD_READS_FILE":      filepath.Join(h.workDir, "stack_head_reads"),
		"GH_REVIEW_DECISION_READS_FILE": filepath.Join(h.workDir, "review_decision_reads"),
		"GH_STACK_POLL_DIR":             pollDir,
		"ENQUEUE_PR_POLL_SECONDS":       "0",
	}
	maps.Copy(stackEnv, extra)
	return h.run(`{}`, nil, stackEnv, append([]string{"--stack"}, prs...)...)
}

// runNative seeds the per-PR payloads and the stack payload and executes the
// script with --native-stack and one PR handle. An empty stack means the handle
// is not part of a stack.
func (h *enqueuePrHarness) runNative(
	docs map[string]string,
	stack string,
	extra map[string]string,
	handle string,
) ScriptResult {
	h.t.Helper()
	return h.runNativeArgs(docs, stack, extra, "--native-stack", handle)
}

// runNativeForced is runNative with --force before --native-stack.
func (h *enqueuePrHarness) runNativeForced(
	docs map[string]string,
	stack string,
	extra map[string]string,
	handle string,
) ScriptResult {
	h.t.Helper()
	return h.runNativeArgs(docs, stack, extra, "--force", "--native-stack", handle)
}

func (h *enqueuePrHarness) runNativeArgs(
	docs map[string]string,
	stack string,
	extra map[string]string,
	args ...string,
) ScriptResult {
	h.t.Helper()
	viewDir, enqueuedDir, pollDir := h.seedDirs(docs)
	stackPath := filepath.Join(h.workDir, "stack.json")
	if stack != "" {
		writeDoc(h.t, stackPath, stack)
	}
	env := map[string]string{
		"GH_PR_VIEW_DIR":                viewDir,
		"GH_ENQUEUED_DIR":               enqueuedDir,
		"GH_STACK_FILE":                 stackPath,
		"GH_NATIVE_STACK_TOP":           nativeStackTop(stack),
		"GH_STACK_HEAD_READS_FILE":      filepath.Join(h.workDir, "stack_head_reads"),
		"GH_REVIEW_DECISION_READS_FILE": filepath.Join(h.workDir, "review_decision_reads"),
		"GH_STACK_POLL_DIR":             pollDir,
		"ENQUEUE_PR_POLL_SECONDS":       "0",
	}
	maps.Copy(env, extra)
	return h.run(`{}`, nil, env, args...)
}

// seedDirs writes the per-PR view payloads and creates the directories a stack
// mode run records into.
func (h *enqueuePrHarness) seedDirs(docs map[string]string) (viewDir, enqueuedDir, pollDir string) {
	h.t.Helper()
	viewDir = filepath.Join(h.workDir, "views")
	enqueuedDir = filepath.Join(h.workDir, "enqueued")
	pollDir = filepath.Join(h.workDir, "polls")
	for _, dir := range []string{viewDir, enqueuedDir, pollDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			h.t.Fatal(err)
		}
	}
	for number, doc := range docs {
		writeDoc(h.t, filepath.Join(viewDir, number+".json"), doc)
	}
	return viewDir, enqueuedDir, pollDir
}

// nativeView is a `gh pr view` payload for a pull request in stack 900.
func nativeView(number int, branch, head string) string {
	return fmt.Sprintf(
		`{"state":"OPEN","id":"PR_%d","baseRefName":"main","headRefName":%q,"headRefOid":%q,"stack":{"number":900}}`,
		number, branch, head,
	)
}

// nativeMember is one entry of the stacks/<n> payload; a merged member carries
// its merge time, as GitHub reports it.
func nativeMember(number int, state, mergedAt string) string {
	mergeField := `"merged_at":null`
	if mergedAt != "" {
		mergeField = `"merged_at":"` + mergedAt + `"`
	}
	return fmt.Sprintf(
		`{"number":%d,"state":%q,"draft":false,%s,"head":{"ref":"feat-%d","sha":"sha%d"}}`,
		number, state, mergeField, number, number,
	)
}

// nativeStack is a stacks/<n> payload in GitHub's bottom-up order.
func nativeStack(members ...string) string {
	return fmt.Sprintf(
		`{"number":900,"open":true,"base":{"ref":"main"},"pull_requests":[%s]}`,
		strings.Join(members, ","),
	)
}

// nativeStackTop mirrors the script: the last member without a merge time.
func nativeStackTop(stack string) string {
	if stack == "" {
		return ""
	}
	var doc struct {
		PullRequests []struct {
			Number   int     `json:"number"`
			MergedAt *string `json:"merged_at"`
		} `json:"pull_requests"`
	}
	if err := json.Unmarshal([]byte(stack), &doc); err != nil {
		return ""
	}
	top := ""
	for _, member := range doc.PullRequests {
		if member.MergedAt == nil {
			top = strconv.Itoa(member.Number)
		}
	}
	return top
}

// argv returns the recorded gh argv log, one call per line.
func (h *enqueuePrHarness) argv() string {
	return readText(h.t, h.argvPath)
}

// assertEnqueuePrCallOrder fails unless the recorded argv shows before on an
// earlier line than after.
func assertEnqueuePrCallOrder(t *testing.T, argv, before, after string) {
	t.Helper()
	beforeLine := enqueuePrLineOf(argv, before)
	afterLine := enqueuePrLineOf(argv, after)
	if beforeLine == 0 || afterLine == 0 || beforeLine >= afterLine {
		t.Errorf("call order: %q at line %d, %q at line %d", before, beforeLine, after, afterLine)
	}
}

// enqueuePrLineOf returns the 1-based line of the first occurrence of needle, or 0.
func enqueuePrLineOf(argv, needle string) int {
	for i, line := range strings.Split(argv, "\n") {
		if strings.Contains(line, needle) {
			return i + 1
		}
	}
	return 0
}

// enqueuePrFakeGh serves the `gh` calls scripts/enqueue-pr.sh makes, when the
// harness sets ENQUEUE_PR_FAKE_GH. It is a no-op (handled=false) otherwise, so
// the other migrated harnesses keep the shared fake's behaviour. It runs in the
// re-executed test process, so it reads its knobs from the environment.
func enqueuePrFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	if envOption("ENQUEUE_PR_FAKE_GH") == "" {
		return false, "", "", 0
	}
	if len(args) < 2 {
		return true, "", "fake gh: unexpected call: " + strings.Join(args, " ") + "\n", 1
	}
	switch {
	case args[0] == "pr" && args[1] == "view":
		stdout, stderr, status = enqueuePrView(args)
	case args[0] == "pr" && args[1] == "checks":
		stdout, stderr, status = enqueuePrChecks(args)
	case args[0] == "pr" && args[1] == "edit":
		status = enqueuePrEdit(args)
	case args[0] == "issue" && args[1] == "view":
		stdout, stderr, status = enqueuePrIssueView(args)
	case args[0] == "api" && strings.Contains(strings.Join(args, " "), "/merge-async"):
		stdout, stderr, status = enqueuePrMergeAsync(args)
	case args[0] == "api" && args[1] == "graphql":
		stdout, stderr, status = enqueuePrQueueState(args)
	case args[0] == "api" && strings.Contains(strings.Join(args, " "), "/stacks/"):
		stdout, stderr, status = enqueuePrStack(args)
	case args[0] == "api" && strings.Contains(strings.Join(args, " "), "/pulls/") &&
		!strings.Contains(strings.Join(args, " "), "/merge-async"):
		stdout, stderr, status = enqueuePrPull(args)
	case args[0] == "repo" && args[1] == "view":
		stdout, stderr, status = serveDocument(args, `{"defaultBranchRef":{"name":"main"}}`)
	default:
		stderr = "fake gh: unexpected call: " + strings.Join(args, " ") + "\n"
		status = 1
	}
	return true, stdout, stderr, status
}

// enqueuePrView serves `gh pr view` from GH_PR_VIEW. The payload may be a single
// JSON document or an array indexed one document per call (via the
// GH_PR_VIEW_INDEX counter file), so a case can change the PR's state between
// probes. The --jq/-q query is applied through the real jq.
func enqueuePrView(args []string) (string, string, int) {
	if status := enqueuePrEnvInt("GH_REVIEW_DECISION_EXIT"); status != 0 && requestsJSONField(args, "reviewDecision") {
		return "", "gh: could not read the review decision\n", status
	}
	if after := enqueuePrEnvInt("GH_REVIEW_DECISION_AFTER"); after > 0 && requestsJSONField(args, "reviewDecision") {
		path := envOption("GH_REVIEW_DECISION_READS_FILE")
		reads := enqueuePrReadCount(path)
		_ = enqueuePrWriteCount(path, reads+1)
		decision := "APPROVED"
		if reads >= after {
			decision = "CHANGES_REQUESTED"
		}
		return serveDocument(args, `{"reviewDecision":"`+decision+`"}`)
	}
	if after := enqueuePrEnvInt("GH_STATE_CLOSED_AFTER"); after > 0 && requestsJSONField(args, "state") {
		path := envOption("GH_STATE_READS_FILE")
		reads := enqueuePrReadCount(path)
		_ = enqueuePrWriteCount(path, reads+1)
		state := "OPEN"
		if reads >= after {
			state = "CLOSED"
		}
		return serveDocument(args, `{"state":"`+state+`","id":"PR_5"}`)
	}
	if moves := enqueuePrEnvInt("GH_HEAD_MOVES_AFTER"); moves > 0 && requestsJSONField(args, "headRefOid") {
		return enqueuePrMovingHead(args, moves)
	}
	if requestsJSONField(args, "isInMergeQueue") {
		return "", "Unknown JSON field: \"isInMergeQueue\"\n", 1
	}
	if dir := envOption("GH_PR_VIEW_DIR"); dir != "" {
		return enqueuePrStackView(args, dir)
	}
	data, err := os.ReadFile(envOption("GH_PR_VIEW"))
	if err != nil {
		return "", "fake gh: read pr view payload: " + err.Error() + "\n", 1
	}
	doc := strings.TrimSpace(string(data))
	if strings.HasPrefix(doc, "[") {
		var entries []json.RawMessage
		if err := json.Unmarshal([]byte(doc), &entries); err != nil {
			return "", "fake gh: parse pr view payload: " + err.Error() + "\n", 1
		}
		indexPath := envOption("GH_PR_VIEW_INDEX")
		index := enqueuePrReadCount(indexPath)
		_ = enqueuePrWriteCount(indexPath, index+1)
		if index < len(entries) {
			doc = string(entries[index])
		} else {
			doc = "null"
		}
	}
	return serveDocument(args, doc)
}

// enqueuePrQueueState serves the merge-queue poll (a GraphQL pullRequest query
// for state and isInMergeQueue) from the stack payload of the PR in its n
// variable, wrapped the way the API nests it.
func enqueuePrQueueState(args []string) (string, string, int) {
	number := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-F" && strings.HasPrefix(args[i+1], "n=") {
			number = strings.TrimPrefix(args[i+1], "n=")
		}
	}
	view, stderr, status := enqueuePrStackView([]string{"pr", "view", number}, envOption("GH_PR_VIEW_DIR"))
	if status != 0 {
		return "", stderr, status
	}
	if envOption("GH_NATIVE_STACK_TOP") != "" {
		view = enqueuePrNativeQueueView(number)
	} else if after := enqueuePrEnvInt("GH_QUEUE_ADMIT_AFTER"); after > 0 {
		view = enqueuePrPendingSubmissionView(number, after)
	}
	return serveDocument(args, `{"data":{"repository":{"pullRequest":`+strings.TrimSpace(view)+`}}}`)
}

// enqueuePrPendingSubmissionView models a single PR whose submission GitHub has
// not admitted yet: nothing is queued and nothing merges for `after` polls,
// then the queue takes it and merges it.
func enqueuePrPendingSubmissionView(number string, after int) string {
	polls := 0
	if dir := envOption("GH_STACK_POLL_DIR"); dir != "" {
		path := filepath.Join(dir, number)
		polls = enqueuePrReadCount(path)
		_ = enqueuePrWriteCount(path, polls+1)
	}
	if polls > after {
		return `{"state":"MERGED","isInMergeQueue":false}`
	}
	return `{"state":"OPEN","isInMergeQueue":false}`
}

// enqueuePrNativeQueueView models a native stack's queue: the whole stack lands
// under one entry, which GitHub reports on the top PR only, so a member without
// the entry still reports isInMergeQueue false. Members merge after
// GH_NATIVE_STACK_MERGE_AFTER polls of their own state (0 when
// GH_NATIVE_STACK_MERGE requests an immediate merge), and GH_NATIVE_STACK_DROP
// reports no entry and no progress, as a dropped landing does.
func enqueuePrNativeQueueView(number string) string {
	polls := 0
	if dir := envOption("GH_STACK_POLL_DIR"); dir != "" {
		path := filepath.Join(dir, number)
		polls = enqueuePrReadCount(path)
		_ = enqueuePrWriteCount(path, polls+1)
	}
	mergeAfter := 0
	if envOption("GH_NATIVE_STACK_MERGE") == "" {
		mergeAfter = enqueuePrEnvInt("GH_NATIVE_STACK_MERGE_AFTER")
	}
	state := "OPEN"
	queued := number == envOption("GH_NATIVE_STACK_TOP")
	switch {
	case polls < enqueuePrEnvInt("GH_NATIVE_STACK_ADMIT_AFTER"):
		queued = false
	case enqueuePrEnvInt("GH_NATIVE_STACK_EJECT_AFTER") > 0 &&
		polls > enqueuePrEnvInt("GH_NATIVE_STACK_EJECT_AFTER"):
		queued = false
	case polls >= mergeAfter:
		state = "MERGED"
		queued = false
	}
	doc, err := json.Marshal(map[string]any{"state": state, "isInMergeQueue": queued})
	if err != nil {
		return `{"state":"OPEN","isInMergeQueue":false}`
	}
	return string(doc)
}

// enqueuePrStackView serves `gh pr view <n>` for a stack case from
// GH_PR_VIEW_DIR/<n>.json. Once the PR was enqueued and GH_STACK_MERGE is set,
// it reports the PR merged, as the queue would; without GH_STACK_MERGE an
// enqueued PR stays open and outside the queue, as if the queue dropped it.
func enqueuePrStackView(args []string, dir string) (string, string, int) {
	number := ""
	for _, arg := range args[2:] {
		if _, err := strconv.Atoi(arg); err == nil {
			number = arg
			break
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, number+".json"))
	if err != nil {
		return "", "fake gh: no stack payload for PR " + number + ": " + err.Error() + "\n", 1
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", "fake gh: parse stack payload: " + err.Error() + "\n", 1
	}
	if after := enqueuePrEnvInt("GH_STACK_HEAD_AFTER"); after > 0 && requestsJSONField(args, "headRefOid") {
		path := envOption("GH_STACK_HEAD_READS_FILE")
		reads := enqueuePrReadCount(path)
		_ = enqueuePrWriteCount(path, reads+1)
		if reads >= after {
			doc["headRefOid"] = "new-head"
		}
	}
	if enqueuePrEnqueued(number) {
		// A native stack has one queue entry, on its top PR, and the queue merges
		// every member from it.
		if envOption("GH_NATIVE_STACK_MERGE") != "" || envOption("GH_STACK_MERGE") != "" {
			doc["state"] = "MERGED"
		}
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return "", "fake gh: marshal stack payload: " + err.Error() + "\n", 1
	}
	return serveDocument(args, string(encoded))
}

// enqueuePrStack serves `gh api repos/{owner}/{repo}/stacks/<n>` from
// GH_STACK_FILE.
func enqueuePrStack(args []string) (string, string, int) {
	data, err := os.ReadFile(envOption("GH_STACK_FILE"))
	if err != nil {
		return "", "fake gh: read stack payload: " + err.Error() + "\n", 1
	}
	return serveDocument(args, strings.TrimSpace(string(data)))
}

// enqueuePrPull serves `gh api repos/{owner}/{repo}/pulls/<n>` from the same
// per-PR payload directory `gh pr view` reads, so a fixture declares its stack
// membership once.
func enqueuePrPull(args []string) (string, string, int) {
	call := strings.Join(args, " ")
	_, rest, ok := strings.Cut(call, "/pulls/")
	if !ok {
		return "", "fake gh: no pull request path in " + call + "\n", 1
	}
	end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
	if end < 0 {
		end = len(rest)
	}
	number := rest[:end]
	if number == "" {
		return "", "fake gh: no pull request number in " + call + "\n", 1
	}
	data, err := os.ReadFile(filepath.Join(envOption("GH_PR_VIEW_DIR"), number+".json"))
	if err != nil {
		return "", "fake gh: no payload for PR " + number + ": " + err.Error() + "\n", 1
	}
	return serveDocument(args, strings.TrimSpace(string(data)))
}

// enqueuePrEnqueued reports whether the merge queue holds the PR: its own
// marker exists, or a native stack's top-PR marker does (the whole stack is one
// queue entry).
func enqueuePrEnqueued(number string) bool {
	dir := envOption("GH_ENQUEUED_DIR")
	if dir == "" {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, number)); err == nil {
		return true
	}
	if envOption("GH_NATIVE_STACK_MERGE") == "" {
		return false
	}
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
}

// enqueuePrMovingHead serves a head-commit read for a PR whose head moves: the
// first moves reads see the old commit, later ones the new (counted in
// GH_HEAD_READS_FILE), as GitHub reports right after a push.
func enqueuePrMovingHead(args []string, moves int) (string, string, int) {
	path := envOption("GH_HEAD_READS_FILE")
	reads := enqueuePrReadCount(path)
	_ = enqueuePrWriteCount(path, reads+1)
	head := "new-head"
	if reads < moves {
		head = "old-head"
	}
	return serveDocument(args, `{"headRefOid":"`+head+`"}`)
}

// enqueuePrChecks serves `gh pr checks`: while GH_CHECKS_NOREPORT is greater than
// the calls already served (counted in GH_CHECKS_NOREPORT_FILE), it reports "no
// checks reported" and exits 1; otherwise it prints a passing check line and
// exits GH_CHECKS_EXIT.
// enqueuePrEdit serves `gh pr edit`: GH_PR_EDIT_EXIT fails every edit, while
// GH_PR_EDIT_FAIL_BASE fails only the edit whose --base value matches.
func enqueuePrEdit(args []string) int {
	if status := enqueuePrEnvInt("GH_PR_EDIT_EXIT"); status != 0 {
		return status
	}
	failBase := envOption("GH_PR_EDIT_FAIL_BASE")
	if failBase == "" {
		return 0
	}
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--base" && args[i+1] == failBase {
			return 1
		}
	}
	return 0
}

func enqueuePrChecks(args []string) (string, string, int) {
	if target := envOption("GH_CHECKS_FAIL_FOR"); target != "" && slices.Contains(args[2:], target) {
		return "fake-tests\tfail\tfail\t1m\thttps://example.test/checks\n", "", 1
	}
	if threshold := enqueuePrEnvInt("GH_CHECKS_NOREPORT"); threshold > 0 {
		path := envOption("GH_CHECKS_NOREPORT_FILE")
		count := enqueuePrReadCount(path)
		if count < threshold {
			_ = enqueuePrWriteCount(path, count+1)
			return "", "no checks reported on the 'x' branch\n", 1
		}
	}
	if slices.Contains(args, "--watch") {
		path := envOption("GH_CHECKS_WATCHES_FILE")
		watches := enqueuePrReadCount(path)
		_ = enqueuePrWriteCount(path, watches+1)
		if threshold := enqueuePrEnvInt("GH_CHECKS_FAIL_WATCHES"); threshold > 0 {
			if watches < threshold {
				return "fake-tests\tfail\tfail\t1m\thttps://example.test/checks\n", "", 1
			}
			return "fake-tests\tpass\tpass\t1m\thttps://example.test/checks\n", "", 0
		}
	}
	return "fake-tests\tpass\tpass\t1m\thttps://example.test/checks\n", "", enqueuePrEnvInt("GH_CHECKS_EXIT")
}

// enqueuePrIssueView serves `gh issue view <n> --json labels` from GH_ISSUE_LABELS,
// a JSON map of issue number to label names.
func enqueuePrIssueView(args []string) (string, string, int) {
	number := ""
	for _, arg := range args {
		if _, err := strconv.Atoi(arg); err == nil {
			number = arg
			break
		}
	}
	data, err := os.ReadFile(envOption("GH_ISSUE_LABELS"))
	if err != nil {
		return "", "fake gh: read issue labels: " + err.Error() + "\n", 1
	}
	var labelsByNumber map[string][]string
	if err := json.Unmarshal(data, &labelsByNumber); err != nil {
		return "", "fake gh: parse issue labels: " + err.Error() + "\n", 1
	}
	type issueLabel struct {
		Name string `json:"name"`
	}
	labels := []issueLabel{}
	for _, name := range labelsByNumber[number] {
		labels = append(labels, issueLabel{Name: name})
	}
	doc, err := json.Marshal(map[string]any{"labels": labels})
	if err != nil {
		return "", "fake gh: marshal issue labels: " + err.Error() + "\n", 1
	}
	return serveDocument(args, string(doc))
}

// enqueuePrMergeAsync serves the REST async merge: a failure prints gh's
// diagnostic when GH_ENQUEUE_EXIT is set; otherwise it records the PR as
// enqueued (a marker file under GH_ENQUEUED_DIR, which a stack case's pr view
// reads) and answers the queue status.
func enqueuePrMergeAsync(args []string) (string, string, int) {
	if enqueuePrEnvInt("GH_ENQUEUE_EXIT") != 0 {
		return "", "gh: Pull request is not mergeable (HTTP 422)\n", 1
	}
	if dir := envOption("GH_ENQUEUED_DIR"); dir != "" {
		if number := enqueuePrNumberIn(strings.Join(args, " ")); number != "" {
			_ = os.WriteFile(filepath.Join(dir, number), nil, 0o600)
		}
	}
	return serveDocument(args, `{"status":"pending"}`)
}

// enqueuePrNumberIn extracts the PR number from a pulls/<n>/merge-async path.
func enqueuePrNumberIn(call string) string {
	_, rest, ok := strings.Cut(call, "/pulls/")
	if !ok {
		return ""
	}
	number, _, _ := strings.Cut(rest, "/")
	return number
}

// enqueuePrEnvInt reads an integer environment knob, treating an unset or
// unparsable value as 0.
func enqueuePrEnvInt(name string) int {
	value := envOption(name)
	if value == "" {
		return 0
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0
	}
	return n
}

// enqueuePrReadCount returns the integer stored at path, or 0 when it is absent.
func enqueuePrReadCount(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}
	return n
}

// enqueuePrWriteCount stores value at path.
func enqueuePrWriteCount(path string, value int) error {
	return os.WriteFile(path, []byte(strconv.Itoa(value)), 0o600)
}

// fakeReviewGateHandler stands in for scripts/pr-review-gate.sh: the preflight
// only reacts to its exit status and lines, and the gate's own verdicts are
// tested in pr_review_gate_test.go. The harness sets ENQUEUE_PR_REVIEW_GATE to
// this fake's path; a case varies the verdict through the two knobs below.
func fakeReviewGateHandler(args []string) (string, string, int) {
	if argvPath := envOption("ENQUEUE_PR_FAKE_GATE_ARGV"); argvPath != "" {
		if err := appendLine(argvPath, strings.Join(args, " ")); err != nil {
			return "", "fake gate: record argv: " + err.Error() + "\n", 1
		}
	}
	calls := 0
	if path := envOption("ENQUEUE_PR_FAKE_GATE_COUNT"); path != "" {
		calls = enqueuePrReadCount(path)
		_ = enqueuePrWriteCount(path, calls+1)
	}
	status := enqueuePrEnvInt("ENQUEUE_PR_FAKE_GATE_EXIT")
	if after := enqueuePrEnvInt("ENQUEUE_PR_FAKE_GATE_FAIL_AFTER"); after > 0 && calls >= after {
		status = 1
	}
	if target := envOption("ENQUEUE_PR_FAKE_GATE_FAIL_FOR"); target != "" && len(args) > 0 && args[0] == target {
		status = 1
	}
	stdout := envOption("ENQUEUE_PR_FAKE_GATE_OUTPUT")
	if status != 0 && stdout == "" {
		pr := "?"
		if len(args) > 0 {
			pr = args[0]
		}
		stdout = "review-gate: PR #" + pr + ": fail (no-review)"
	}
	if stdout != "" {
		stdout += "\n"
	}
	return stdout, "", status
}
