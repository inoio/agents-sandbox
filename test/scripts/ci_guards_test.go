package scripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestCIGuards ports every case of the bash harness ci/test-check-ci-guards.sh.
// It drives the real ci/check-ci-guards.sh against throwaway fixture roots whose
// four exempt-path sites agree, then mutates one site at a time (or a
// workflow-condition / release invariant) and asserts the checker's exit status
// and diagnostics. It creates no git fixtures, so the template's poison run is
// skipped (the harness never runs git).
func TestCIGuards(t *testing.T) {
	t.Parallel()
	t.Run("canonical fixture passes", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("fixture replaceNth rewrites only the selected occurrence", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		for _, tc := range []struct {
			nth  int
			want string
		}{
			{nth: 1, want: "a new b old c old d\n"},
			{nth: 2, want: "a old b new c old d\n"},
		} {
			f.write("nth.txt", "a old b old c old d\n")
			f.replaceNth("nth.txt", "old", "new", tc.nth)
			if got := f.contents("nth.txt"); got != tc.want {
				t.Fatalf("replaceNth(%d) = %q, want %q", tc.nth, got, tc.want)
			}
		}
	})

	t.Run("mutation.yml dropping an entry", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/mutation.yml", "Formula/**", false)
		ciGuardsExpect(t, f.root, 1, "mutation.yml")
	})

	t.Run("mutation.yml dropping .agents-sandbox", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/mutation.yml", ".agents-sandbox/**", false)
		ciGuardsExpect(t, f.root, 1, "mutation.yml")
	})

	t.Run("ci.yml reintroducing a schedule", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			"  workflow_dispatch:\n",
			"  workflow_dispatch:\n  schedule:\n    - cron: \"43 2 * * *\"\n",
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: declares a schedule trigger (scheduled work lives in nightly.yml)")
	})

	t.Run("nightly.yml missing a job", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		content := f.contents(".github/workflows/nightly.yml")
		before, _, found := strings.Cut(content, "\n  vulncheck:\n")
		if !found {
			t.Fatal("nightly fixture has no vulncheck job")
		}
		f.write(".github/workflows/nightly.yml", before+"\n")
		ciGuardsExpect(t, f.root, 1, "nightly.yml: 'vulncheck' job is missing")
	})

	t.Run("nightly.yml missing the coverage job", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		content := f.contents(".github/workflows/nightly.yml")
		before, _, found := strings.Cut(content, "\n  coverage:\n")
		if !found {
			t.Fatal("nightly fixture has no coverage job")
		}
		after := content[len(before):]
		_, tail, tailFound := strings.Cut(after, "\n  vulncheck:\n")
		if !tailFound {
			t.Fatal("nightly fixture has no vulncheck job after coverage")
		}
		f.write(".github/workflows/nightly.yml", before+"\n  vulncheck:\n"+tail)
		ciGuardsExpect(t, f.root, 1, "nightly.yml: 'coverage' job is missing")
	})

	t.Run("nightly.yml setting continue-on-error", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/nightly.yml",
			"    timeout-minutes: 40\n",
			"    timeout-minutes: 40\n    continue-on-error: true\n",
		)
		ciGuardsExpect(t, f.root, 1, "nightly.yml: sets continue-on-error (a failed job must fail the run)")
	})

	t.Run("nightly.yml setting continue-on-error via expression", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/nightly.yml",
			"    timeout-minutes: 40\n",
			"    timeout-minutes: 40\n    continue-on-error: ${{ true }} # keep going\n",
		)
		ciGuardsExpect(t, f.root, 1, "nightly.yml: sets continue-on-error (a failed job must fail the run)")
	})

	t.Run("nightly.yml setting quoted continue-on-error", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/nightly.yml",
			"    timeout-minutes: 40\n",
			"    timeout-minutes: 40\n    \"continue-on-error\": true\n",
		)
		ciGuardsExpect(t, f.root, 1, "nightly.yml: sets continue-on-error (a failed job must fail the run)")
	})

	t.Run("nightly.yml setting single-quoted continue-on-error", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/nightly.yml",
			"    timeout-minutes: 40\n",
			"    timeout-minutes: 40\n    'continue-on-error': true\n",
		)
		ciGuardsExpect(t, f.root, 1, "nightly.yml: sets continue-on-error (a failed job must fail the run)")
	})

	t.Run("nightly job missing a timeout", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/nightly.yml",
			"  vulncheck:\n    name: vulncheck\n    runs-on: ubuntu-latest\n    timeout-minutes: 15\n",
			"  vulncheck:\n    name: vulncheck\n    runs-on: ubuntu-latest\n",
		)
		ciGuardsExpect(t, f.root, 1, "nightly.yml: 'vulncheck' is missing a job-level timeout-minutes")
	})

	t.Run("fuzz.yml reintroducing a push trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/fuzz.yml",
			"on:\n  schedule:\n",
			"on:\n  push:\n    branches: [main]\n  schedule:\n",
		)
		ciGuardsExpect(t, f.root, 1, "fuzz.yml: has a push trigger (fuzzing is nightly and dispatch only)")
	})

	t.Run("fuzz.yml flow-style on mapping carrying push", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/fuzz.yml",
			"on:\n  schedule:\n    - cron: \"17 3 * * *\"\n  workflow_dispatch:\n",
			"on: {push: null,\n  schedule:\n    - cron: \"17 3 * * *\"\n  workflow_dispatch: null}\n",
		)
		ciGuardsExpect(
			t,
			f.root,
			1,
			"fuzz.yml: has a flow-style on: mapping (declare triggers as a block mapping)",
		)
	})

	t.Run("fuzz.yml flow-style on mapping with schedule and dispatch only", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/fuzz.yml",
			"on:\n  schedule:\n    - cron: \"17 3 * * *\"\n  workflow_dispatch:\n",
			"on: {schedule: null,\n  workflow_dispatch: null}\n",
		)
		ciGuardsExpect(
			t,
			f.root,
			1,
			"fuzz.yml: has a flow-style on: mapping (declare triggers as a block mapping)",
		)
	})

	t.Run("fuzz.yml dispatch input named push is not a push trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/fuzz.yml",
			"  workflow_dispatch:\n",
			"  workflow_dispatch:\n    inputs:\n      push:\n        type: boolean\n",
		)
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("fuzz.yml nested schedule input is not a schedule trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/fuzz.yml",
			"on:\n  schedule:\n    - cron: \"17 3 * * *\"\n  workflow_dispatch:\n",
			"on:\n  workflow_dispatch:\n    inputs:\n      schedule:\n        type: boolean\n",
		)
		ciGuardsExpect(t, f.root, 1, "fuzz.yml: missing a schedule trigger")
	})

	t.Run("fuzz.yml missing", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		if err := os.Remove(f.path(".github/workflows/fuzz.yml")); err != nil {
			t.Fatal(err)
		}
		ciGuardsExpect(t, f.root, 1, "fuzz.yml: missing")
	})

	t.Run("ci.yml workflow_dispatch input named schedule is not a schedule trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			"  workflow_dispatch:\n",
			"  workflow_dispatch:\n    inputs:\n      schedule:\n        type: boolean\n",
		)
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("nightly.yml nested schedule input is not a schedule trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/nightly.yml",
			"on:\n  schedule:\n    - cron: \"43 2 * * *\"\n",
			"on:\n  workflow_dispatch:\n    inputs:\n      schedule:\n        type: boolean\n",
		)
		ciGuardsExpect(t, f.root, 1, "nightly.yml: missing a schedule trigger")
	})

	t.Run("codeql.yml reintroducing a push trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/codeql.yml",
			"on:\n  pull_request:\n",
			"on:\n  push:\n    branches: [main]\n  pull_request:\n",
		)
		ciGuardsExpect(
			t,
			f.root,
			1,
			"codeql.yml: has a push trigger (scanning is PR, weekly schedule, and dispatch only)",
		)
	})

	t.Run("codeql.yml flow-style on mapping carrying push", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/codeql.yml",
			"on:\n  pull_request:\n",
			"on: {push: null,\n  pull_request:\n",
		)
		ciGuardsExpect(
			t,
			f.root,
			1,
			"codeql.yml: has a flow-style on: mapping (declare triggers as a block mapping)",
		)
	})

	t.Run("codeql.yml dispatch input named push is not a push trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/codeql.yml",
			"  workflow_dispatch:\n",
			"  workflow_dispatch:\n    inputs:\n      push:\n        type: boolean\n",
		)
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("codeql.yml nested schedule input is not a schedule trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/codeql.yml",
			"  schedule:\n    - cron: \"27 4 * * 1\"\n  workflow_dispatch:\n",
			"  workflow_dispatch:\n    inputs:\n      schedule:\n        type: boolean\n",
		)
		ciGuardsExpect(t, f.root, 1, "codeql.yml: missing a schedule trigger")
	})

	t.Run("codeql.yml running ruby on pull_request", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/codeql.yml",
			"github.event_name == 'pull_request' &&",
			"github.event_name != 'pull_request' &&",
		)
		ciGuardsExpect(t, f.root, 1, "codeql.yml: the matrix does not keep ruby off pull_request")
	})

	t.Run("codeql.yml adding a language matrix axis beside include", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/codeql.yml",
			"      matrix:\n        include:",
			"      matrix:\n        language: [ruby]\n        include:",
		)
		ciGuardsExpect(t, f.root, 1, "extra axis 'language' beside include")
	})

	t.Run("codeql.yml adding a build-mode matrix axis beside include", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/codeql.yml",
			"      matrix:\n        include:",
			"      matrix:\n        build-mode: [none]\n        include:",
		)
		ciGuardsExpect(t, f.root, 1, "extra axis 'build-mode' beside include")
	})

	t.Run("codeql.yml adding an entry", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll(
			".github/workflows/codeql.yml",
			"      - '.gitignore'",
			"      - '.gitignore'\n      - 'src/**'",
		)
		ciGuardsExpect(t, f.root, 1, "codeql.yml")
	})

	t.Run("codeql.yml drifting one paths-ignore block", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/codeql.yml", ".gitignore", true)
		ciGuardsExpect(t, f.root, 1, "codeql.yml")
	})

	t.Run("codeql.yml losing a whole paths-ignore block", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/codeql.yml", ciGuardsCodeQLPathsIgnoreBlock, "")
		ciGuardsExpect(t, f.root, 1, "expected 1 paths-ignore block")
	})

	t.Run("classifier regex renaming an entry", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll("internal/devtool/classify/rules.go", "Formula/", "Formulae/")
		ciGuardsExpect(t, f.root, 1, "rules.go")
	})

	t.Run("check-changelog.sh dropping the *_test.go exemption", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines("ci/check-changelog.sh", "_test", false)
		ciGuardsExpect(t, f.root, 1, "check-changelog.sh")
	})

	t.Run("classifier regex gaining an unmodeled alternative", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace("internal/devtool/classify/rules.go", `^\.gitignore$`, `^Makefile$|^\.gitignore$`)
		ciGuardsExpect(t, f.root, 1, "unrecognized alternative")
	})

	t.Run("derivation diagnostics are counted and kept out of the glob set", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace("internal/devtool/classify/rules.go", `^\.gitignore$`, `^\.gitignore$|^Foo$|^Bar$`)
		ciGuardsExpect(t, f.root, 1, "2 violation(s) found")
	})

	t.Run("rules.go missing the InertPattern raw literal", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.write("internal/devtool/classify/rules.go", "package classify\n")
		ciGuardsExpect(t, f.root, 1, "InertPattern raw literal not found")
	})

	t.Run("rules.go DocsPattern drifting", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace("internal/devtool/classify/rules.go", "DocsPattern = `^docs/`", "DocsPattern = `^doc/`")
		ciGuardsExpect(t, f.root, 1, "DocsPattern")
	})

	t.Run("rules.go ImagePattern drifting", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			"internal/devtool/classify/rules.go",
			"internal/sandbox/mounts/",
			"internal/sandbox/mount/",
		)
		ciGuardsExpect(t, f.root, 1, "ImagePattern")
	})

	t.Run("classify.go exec derivation mutated", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			"internal/devtool/classify/classify.go",
			"if code || docsPattern.MatchString(path) {",
			`if code || strings.HasPrefix(path, "docs/") {`,
		)
		ciGuardsExpect(t, f.root, 1, "exec derivation line")
	})

	t.Run("check-changelog.sh dropping the .gitignore clause", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace("ci/check-changelog.sh", ` && [[ "$line" != ".gitignore" ]]`, "")
		ciGuardsExpect(t, f.root, 1, "check-changelog.sh")
	})

	t.Run("check-changelog.sh dropping the .coderabbit.yaml clause", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace("ci/check-changelog.sh", ` && [[ "$line" != ".coderabbit.yaml" ]]`, "")
		ciGuardsExpect(t, f.root, 1, "check-changelog.sh")
	})

	t.Run("check-changelog.sh reversing the .md exemption", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace("ci/check-changelog.sh", `[[ ! "$line" =~ \.md$ ]]`, `[[ "$line" =~ \.md$ ]]`)
		ciGuardsExpect(t, f.root, 1, "un-negated exempt test")
	})

	t.Run("check-changelog.sh dropping the opencode.jsonc clause", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace("ci/check-changelog.sh", " && [[ \"$line\" != \"opencode.jsonc\" ]]", "")
		ciGuardsExpect(t, f.root, 1, "check-changelog.sh")
	})

	t.Run("check-changelog.sh reversing the *_test.go exemption", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace("ci/check-changelog.sh", `[[ ! "$line" =~ _test\.go$ ]]`, `[[ "$line" =~ _test\.go$ ]]`)
		ciGuardsExpect(t, f.root, 1, "un-negated exempt test")
	})

	t.Run("undeclared github.event_name literal", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll(
			".github/workflows/ci.yml",
			"github.event_name != 'merge_group'",
			"github.event_name != 'scheduled'",
		)
		ciGuardsExpect(t, f.root, 1, "not declared in on")
	})

	t.Run("event comparisons repeated on one long line", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.write(".github/workflows/ci.yml", f.contents(".github/workflows/ci.yml")+
			"# "+strings.Repeat("x", 300)+" github.event_name == 'push' && github.event_name == 'scheduled'\n")
		ciGuardsExpect(t, f.root, 1, "compared to 'scheduled', which is not declared in on")
	})

	t.Run("declared event with a trailing comment", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/ci.yml", "  merge_group:\n", "  merge_group:  # queue ref\n")
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("pull_request.types dropping a default", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll(
			".github/workflows/ci.yml",
			"types: [opened, synchronize, reopened, ready_for_review, labeled]",
			"types: [opened, labeled]",
		)
		ciGuardsExpect(t, f.root, 1, "default type 'synchronize'")
	})

	t.Run("pull_request.types dropping labeled", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll(
			".github/workflows/ci.yml",
			"types: [opened, synchronize, reopened, ready_for_review, labeled]",
			"types: [opened, synchronize, reopened, ready_for_review]",
		)
		ciGuardsExpect(t, f.root, 1, "labeled")
	})

	t.Run("pull_request.types block-sequence spelling", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			"    types: [opened, synchronize, reopened, ready_for_review, labeled]",
			"    types:\n      - opened\n      - synchronize\n      - reopened\n      - ready_for_review\n      - labeled",
		)
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("pull_request.types block-sequence dropping a default", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			"    types: [opened, synchronize, reopened, ready_for_review, labeled]",
			"    types:\n      - opened\n      - labeled",
		)
		ciGuardsExpect(t, f.root, 1, "default type 'synchronize'")
	})

	t.Run("pull_request with no types declared", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/ci.yml", "    types: [opened", true)
		ciGuardsExpect(t, f.root, 1, "declares no types")
	})

	t.Run("ci.yml types dropping ready_for_review", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			"types: [opened, synchronize, reopened, ready_for_review, labeled]",
			"types: [opened, synchronize, reopened, labeled]",
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: on.pull_request.types omits 'ready_for_review'")
	})

	t.Run("mutation.yml types missing ready_for_review", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/mutation.yml",
			"types: [opened, synchronize, reopened, ready_for_review]",
			"types: [opened, synchronize, reopened]",
		)
		ciGuardsExpect(t, f.root, 1, "mutation.yml: on.pull_request.types omits 'ready_for_review'")
	})

	t.Run("codeql.yml declaring no types", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/codeql.yml", "    types:", true)
		ciGuardsExpect(t, f.root, 1, "codeql.yml: on.pull_request declares no types")
	})

	t.Run("msb-pr.yml types dropping labeled", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			"types: [opened, synchronize, reopened, ready_for_review, labeled]",
			"types: [opened, synchronize, reopened, ready_for_review]",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: on.pull_request.types omits 'labeled'")
	})

	t.Run("msb-pr.yml types dropping a default", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			"types: [opened, synchronize, reopened, ready_for_review, labeled]",
			"types: [opened, reopened, ready_for_review, labeled]",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: on.pull_request.types omits the default type 'synchronize'")
	})

	t.Run("changes dropping the classifier invocation", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			"./scripts/devtool.sh classify-changes /tmp/changed.txt",
			`grep -vqE "x" /tmp/changed.txt`,
		)
		ciGuardsExpect(t, f.root, 1, "does not call ./scripts/devtool.sh classify-changes")
	})

	t.Run("changes dropping setup-go", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/ci.yml", "actions/setup-go@", true)
		ciGuardsExpect(t, f.root, 1, "missing actions/setup-go")
	})

	t.Run("changes passing an unpinned go-version-file", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/ci.yml", "go-version-file: .go-version", "go-version-file: go.mod")
		ciGuardsExpect(t, f.root, 1, "go-version-file: .go-version")
	})

	t.Run("changes step piping a git diff into grep -q", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			`output="$(./scripts/devtool.sh classify-changes /tmp/changed.txt)"`,
			`output="$(git diff --no-renames --name-only "$base" "$GITHUB_SHA" | grep -q foo)"`,
		)
		ciGuardsExpect(t, f.root, 1, "'changes' run body carries a pipe")
	})

	t.Run("changes dropping the forced-full-set tag rule", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/ci.yml", "== refs/tags/", false)
		ciGuardsExpect(t, f.root, 1, "refs/tags/")
	})

	t.Run("changes dropping the harness output", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/ci.yml", "harness: ${{ steps.filter.outputs.harness }}", false)
		ciGuardsExpect(t, f.root, 1, "does not expose the harness output")
	})

	t.Run("changes dropping the harness parse", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/ci.yml", "s/^harness=//p", false)
		ciGuardsExpect(t, f.root, 1, "does not parse the classifier's harness output")
	})

	t.Run("changes dropping the image output", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/ci.yml", "image: ${{ steps.filter.outputs.image }}", false)
		ciGuardsExpect(t, f.root, 1, "does not expose the image output")
	})

	t.Run("changes dropping the image parse", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/ci.yml", "s/^image=//p", false)
		ciGuardsExpect(t, f.root, 1, "does not parse the classifier's image output")
	})

	t.Run("changes fail-closed not forcing image", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/ci.yml", "image=true", true)
		ciGuardsExpect(t, f.root, 1, "fail-closed branch is missing image=true")
	})

	t.Run("changes hiding a failed diff behind || true", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			`git diff --no-renames --name-only "$base" "$GITHUB_SHA" > /tmp/changed.txt`,
			`git diff --no-renames --name-only "$base" "$GITHUB_SHA" > /tmp/changed.txt || true`,
		)
		ciGuardsExpect(t, f.root, 1, "hides a failed diff")
	})

	t.Run("changes dropping --no-renames", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll(".github/workflows/ci.yml", "git diff --no-renames --name-only", "git diff --name-only")
		ciGuardsExpect(t, f.root, 1, "--no-renames")
	})

	t.Run("a code consumer gating on code == 'true'", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"vulncheck",
			"needs.changes.outputs.code != 'false'",
			"needs.changes.outputs.code == 'true'",
			true,
		)
		ciGuardsExpect(t, f.root, 1, "outputs.code != 'false'")
	})

	t.Run("ci integration dropping the merge_group arm", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob("integration", "github.event_name == 'merge_group' ||", "", false)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' if: is missing github.event_name == 'merge_group'")
	})

	t.Run("ci integration excluding merge_group with an outer conjunct", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"      !cancelled() &&\n      (github.event_name == 'merge_group' ||",
			"      !cancelled() &&\n      github.event_name != 'merge_group' &&\n      (github.event_name == 'merge_group' ||",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' if: excludes merge_group")
	})

	t.Run("ci integration dropping the run-integration label gate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"contains(github.event.pull_request.labels.*.name, 'run-integration')",
			"true",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' if: is missing the persistent run-integration label gate")
	})

	t.Run("ci integration using an event-only label gate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"contains(github.event.pull_request.labels.*.name, 'run-integration')",
			"github.event.action == 'labeled'",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' if: is missing the persistent run-integration label gate")
	})

	t.Run("ci integration restricting the label gate to labeled events", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"contains(github.event.pull_request.labels.*.name, 'run-integration')))",
			"contains(github.event.pull_request.labels.*.name, 'run-integration') && github.event.action == 'labeled'))",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' if: restricts on github.event.action")
	})

	t.Run("ci integration negating the label predicate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"contains(github.event.pull_request.labels.*.name, 'run-integration')",
			"!contains(github.event.pull_request.labels.*.name, 'run-integration')",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' if: is missing the persistent run-integration label gate")
	})

	t.Run("ci integration negating the PR and label arm", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"(github.event_name == 'pull_request' &&\n      contains(github.event.pull_request.labels.*.name, 'run-integration')))",
			"!(github.event_name == 'pull_request' &&\n      contains(github.event.pull_request.labels.*.name, 'run-integration')))",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' if: is missing the persistent run-integration label gate")
	})

	t.Run("ci integration blocking a labeled draft", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"contains(github.event.pull_request.labels.*.name, 'run-integration')))",
			"contains(github.event.pull_request.labels.*.name, 'run-integration'))) && (github.event_name != 'pull_request' || github.event.pull_request.draft != true)",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' must let a label-triggered job run on a draft")
	})

	t.Run("ci integration blocking a labeled draft with an equivalent predicate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"contains(github.event.pull_request.labels.*.name, 'run-integration')))",
			"contains(github.event.pull_request.labels.*.name, 'run-integration'))) && github.event.pull_request.draft == false",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' must let a label-triggered job run on a draft")
	})

	t.Run("ci integration still gating PR runs on the changeset", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"contains(github.event.pull_request.labels.*.name, 'run-integration')))",
			"contains(github.event.pull_request.labels.*.name, 'run-integration') && needs.changes.outputs.code != 'false'))",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' if: still gates PR runs on the changeset")
	})

	t.Run("ci integration podman dropping the label gate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration-podman",
			"contains(github.event.pull_request.labels.*.name, 'run-integration-podman')",
			"true",
			false,
		)
		ciGuardsExpect(
			t,
			f.root,
			1,
			"ci.yml: 'integration-podman' if: is missing the persistent run-integration-podman label gate",
		)
	})

	t.Run("ci integration podman blocking a labeled draft", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration-podman",
			"contains(github.event.pull_request.labels.*.name, 'run-integration-podman')))",
			"contains(github.event.pull_request.labels.*.name, 'run-integration-podman'))) && (github.event_name != 'pull_request' || github.event.pull_request.draft != true)",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration-podman' must let a label-triggered job run on a draft")
	})

	t.Run("a gated job dropping needs: changes", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/ci.yml", "    needs: [changes]", true)
		ciGuardsExpect(t, f.root, 1, "does not include 'changes'")
	})

	t.Run("a Go job job-level if: dropping !cancelled()", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			"    if: ${{ !cancelled() && (github.event_name != 'push' || github.ref != 'refs/heads/main') }}\n",
			"    if: ${{ success() }}\n",
		)
		ciGuardsExpect(t, f.root, 1, "'lint' job-level if: is missing !cancelled()")
	})

	t.Run("ci.yml validation job running on main push", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"lint",
			"    if: ${{ !cancelled() && (github.event_name != 'push' || github.ref != 'refs/heads/main') }}\n",
			"    if: ${{ !cancelled() }}\n",
			false,
		)
		ciGuardsExpect(
			t,
			f.root,
			1,
			"ci.yml: 'lint' is missing the main-push exclusion (post-merge validation is the queue's)",
		)
	})

	t.Run("ci.yml main-push exclusion inverted", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"test",
			"github.event_name != 'push' || github.ref != 'refs/heads/main'",
			"github.event_name == 'push' || github.ref == 'refs/heads/main'",
			false,
		)
		ciGuardsExpect(
			t,
			f.root,
			1,
			"ci.yml: 'test' is missing the main-push exclusion (post-merge validation is the queue's)",
		)
	})

	t.Run("ci.yml main-push exclusion joined with ||", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"lint",
			"!cancelled() && (github.event_name != 'push' || github.ref != 'refs/heads/main')",
			"!cancelled() || (github.event_name != 'push' || github.ref != 'refs/heads/main')",
			false,
		)
		ciGuardsExpect(
			t,
			f.root,
			1,
			"ci.yml: 'lint' is missing the main-push exclusion (post-merge validation is the queue's)",
		)
	})

	t.Run("ci.yml main-push exclusion negated", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"test",
			"!cancelled() && (github.event_name != 'push' || github.ref != 'refs/heads/main')",
			"!cancelled() && !(github.event_name != 'push' || github.ref != 'refs/heads/main')",
			false,
		)
		ciGuardsExpect(
			t,
			f.root,
			1,
			"ci.yml: 'test' is missing the main-push exclusion (post-merge validation is the queue's)",
		)
	})

	t.Run("ci.yml folded main-push exclusion joined with ||", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"vulncheck",
			"github.event_name != 'merge_group' &&",
			"github.event_name != 'merge_group' ||",
			false,
		)
		ciGuardsExpect(
			t,
			f.root,
			1,
			"ci.yml: 'vulncheck' is missing the main-push exclusion (post-merge validation is the queue's)",
		)
	})

	t.Run("ci.yml main-push exclusion only in a comment", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"lint",
			"    if: ${{ !cancelled() && (github.event_name != 'push' || github.ref != 'refs/heads/main') }}\n",
			"    # github.event_name != 'push' || github.ref != 'refs/heads/main'\n"+
				"    if: ${{ !cancelled() }}\n",
			false,
		)
		ciGuardsExpect(
			t,
			f.root,
			1,
			"ci.yml: 'lint' is missing the main-push exclusion (post-merge validation is the queue's)",
		)
	})

	t.Run("ci test losing the draft gate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"test",
			" && (github.event_name != 'pull_request' || github.event.pull_request.draft != true)",
			"",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'test' if: is missing the draft gate")
	})

	t.Run("ci test negating the draft gate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"test",
			" && (github.event_name != 'pull_request' || github.event.pull_request.draft != true)",
			" && !(github.event_name != 'pull_request' || github.event.pull_request.draft != true)",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'test' if: is missing the draft gate")
	})

	t.Run("mutation job negating the draft gate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/mutation.yml",
			"    if: ${{ github.event_name != 'pull_request' || github.event.pull_request.draft != true }}\n",
			"    if: ${{ !(github.event_name != 'pull_request' || github.event.pull_request.draft != true) }}\n",
		)
		ciGuardsExpect(t, f.root, 1, "mutation.yml: 'mutation' if: is missing the draft gate")
	})

	t.Run("codeql job negating the draft gate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/codeql.yml",
			"    if: ${{ github.event_name != 'pull_request' || github.event.pull_request.draft != true }}\n",
			"    if: ${{ !(github.event_name != 'pull_request' || github.event.pull_request.draft != true) }}\n",
		)
		ciGuardsExpect(t, f.root, 1, "codeql.yml: 'analyze' if: is missing the draft gate")
	})

	t.Run("msb harness negating the draft gate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			" && (github.event_name != 'pull_request' || github.event.pull_request.draft != true || contains(github.event.pull_request.labels.*.name, 'run-msb-journeys'))",
			" && !(github.event_name != 'pull_request' || github.event.pull_request.draft != true || contains(github.event.pull_request.labels.*.name, 'run-msb-journeys'))",
		)
		ciGuardsExpect(
			t,
			f.root,
			1,
			"msb-pr.yml: 'harness' if: is missing the draft gate with the run-msb-journeys exception",
		)
	})

	t.Run("lint accidentally skipping drafts", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"lint",
			"    if: ${{ !cancelled() && (github.event_name != 'push' || github.ref != 'refs/heads/main') }}",
			"    if: ${{ !cancelled() && (github.event_name != 'push' || github.ref != 'refs/heads/main') && (github.event_name != 'pull_request' || github.event.pull_request.draft != true) }}",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'lint' must keep running on drafts")
	})

	t.Run("mutation job running on a draft", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/mutation.yml",
			"    if: ${{ github.event_name != 'pull_request' || github.event.pull_request.draft != true }}\n",
			"    if: true\n",
		)
		ciGuardsExpect(t, f.root, 1, "mutation.yml: 'mutation' if: is missing the draft gate")
	})

	t.Run("codeql job running on a draft", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/codeql.yml",
			"    if: ${{ github.event_name != 'pull_request' || github.event.pull_request.draft != true }}\n",
			"    if: true\n",
		)
		ciGuardsExpect(t, f.root, 1, "codeql.yml: 'analyze' if: is missing the draft gate")
	})

	t.Run("msb harness dropping the labeled-draft exception", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			" || contains(github.event.pull_request.labels.*.name, 'run-msb-journeys')",
			"",
		)
		ciGuardsExpect(
			t,
			f.root,
			1,
			"msb-pr.yml: 'harness' if: is missing the draft gate with the run-msb-journeys exception",
		)
	})

	t.Run("msb smoke running on a draft", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			" && (github.event_name != 'pull_request' || github.event.pull_request.draft != true)",
			"",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: 'smoke' if: is missing the draft gate")
	})

	t.Run("body-step gate dropping merge_group", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll(".github/workflows/ci.yml", "github.event_name == 'merge_group' || ", "")
		ciGuardsExpect(t, f.root, 1, "missing merge_group")
	})

	t.Run("one gate in a multi-gate job dropping merge_group", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			"      - run: make coverage-junit\n"+
				"        if: ${{ github.event_name == 'merge_group' || needs.changes.outputs.code != 'false' }}\n",
			"      - run: make coverage-junit\n"+
				"        if: ${{ needs.changes.outputs.code != 'false' }}\n",
		)
		ciGuardsExpect(t, f.root, 1, "missing merge_group")
	})

	t.Run("job missing timeout-minutes", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/ci.yml", "    timeout-minutes:", true)
		ciGuardsExpect(t, f.root, 1, "missing a job-level timeout-minutes")
	})

	t.Run("a sibling workflow job missing timeout-minutes", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.write(".github/workflows/pages.yml", ciGuardsUntimedWorkflowContent)
		ciGuardsExpect(t, f.root, 1, "pages.yml: 'build' is missing a job-level timeout-minutes")
	})

	t.Run("a column-zero comment inside a job does not end the jobs section", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			"  lint:\n    name: lint\n",
			"  lint:\n# column-zero comments are not top-level keys\n    name: lint\n",
		)
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("an unterminated final workflow line is scanned for event references", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		content := f.contents(".github/workflows/ci.yml")
		f.write(".github/workflows/ci.yml", content+"# github.event_name == 'scheduled'")
		ciGuardsExpect(t, f.root, 1, "compared to 'scheduled', which is not declared")
	})

	t.Run("changes re-inlining the merge-base", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/ci.yml", "ci/event-base.sh", `git merge-base origin/main "$GITHUB_SHA"`)
		ciGuardsExpect(t, f.root, 1, "'changes' does not call ci/event-base.sh")
	})

	t.Run("changelog not calling ci/event-base.sh", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceNth(".github/workflows/ci.yml", "ci/event-base.sh", `git merge-base origin/main "$GITHUB_SHA"`, 2)
		ciGuardsExpect(t, f.root, 1, "'changelog' does not call ci/event-base.sh")
	})

	t.Run("changelog dropping the pull request's own base", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			"          GH_PR_BASE_REF: ${{ github.event.pull_request.base.ref }}\n",
			"",
		)
		ciGuardsExpect(t, f.root, 1, "does not pass the pull request's own base")
	})

	t.Run("changelog setting a step-level GITHUB_SHA override", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			"          PR_HEAD_SHA: ${{ github.event.pull_request.head.sha }}\n",
			"          PR_HEAD_SHA: ${{ github.event.pull_request.head.sha }}\n          GITHUB_SHA: ${{ github.event.pull_request.head.sha }}\n",
		)
		ciGuardsExpect(t, f.root, 1, "sets a step-level GITHUB_SHA")
	})

	t.Run("changelog dropping PR_HEAD_SHA", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			"          PR_HEAD_SHA: ${{ github.event.pull_request.head.sha }}\n",
			"",
		)
		ciGuardsExpect(t, f.root, 1, "does not pass the pull request head as PR_HEAD_SHA")
	})

	t.Run("changelog not forwarding PR_HEAD_SHA as GITHUB_SHA to the resolver", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			`base=$(GITHUB_SHA="$PR_HEAD_SHA" ci/event-base.sh)`,
			`base=$(ci/event-base.sh)`,
			false,
		)
		ciGuardsExpect(t, f.root, 1, "does not forward PR_HEAD_SHA as GITHUB_SHA")
	})

	t.Run("changelog diffing the merge ref instead of the pull request head", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			`git diff --no-renames --name-status "$base" "$PR_HEAD_SHA" > /tmp/changed.txt`,
			`git diff --no-renames --name-status "$base" "$GITHUB_SHA" > /tmp/changed.txt`,
			false,
		)
		ciGuardsExpect(t, f.root, 1, "diff does not target PR_HEAD_SHA")
	})

	t.Run("changelog dropping the changed list", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			`args=(--changed-status /tmp/changed.txt --author "$PR_AUTHOR")`,
			`args=(--author "$PR_AUTHOR")`,
			false,
		)
		ciGuardsExpect(t, f.root, 1, "does not pass the pull request's changed list")
	})

	t.Run("changelog dropping the bot author", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			`--author "$PR_AUTHOR"`,
			`--author ""`,
			false,
		)
		ciGuardsExpect(t, f.root, 1, "does not pass the pull request's author")
	})

	t.Run("changelog pull-request step hiding a failed base", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			"base=$(GITHUB_SHA=\"$PR_HEAD_SHA\" ci/event-base.sh)\n",
			"base=$(ci/event-base.sh || true)\n",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "hides a failed base behind '||'")
	})

	t.Run("changelog pull-request step hiding a failed diff", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			`git diff --no-renames --name-status "$base" "$PR_HEAD_SHA" > /tmp/changed.txt`,
			`git diff --no-renames --name-status "$base" "$PR_HEAD_SHA" > /tmp/changed.txt || true`,
			false,
		)
		ciGuardsExpect(t, f.root, 1, "hides a failed diff behind '||'")
	})

	t.Run("changelog pull-request step hiding a failed base behind '|| :'", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			"base=$(GITHUB_SHA=\"$PR_HEAD_SHA\" ci/event-base.sh)\n",
			"base=$(ci/event-base.sh || :)\n",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "hides a failed base behind '||'")
	})

	t.Run("changelog pull-request step hiding a failed diff behind a continuation", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			`git diff --no-renames --name-status "$base" "$PR_HEAD_SHA" > /tmp/changed.txt`,
			"git diff --no-renames --name-status \"$base\" \"$PR_HEAD_SHA\" > /tmp/changed.txt \\\n          || true",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "hides a failed diff behind '||'")
	})

	t.Run("changelog pull-request step hiding a failed base behind a pipe", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			"base=$(GITHUB_SHA=\"$PR_HEAD_SHA\" ci/event-base.sh)\n",
			"base=$(ci/event-base.sh | cat) || true\n",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "hides a failed base behind '||'")
	})

	t.Run("changelog pull-request step hiding a failed diff behind a pipe", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			`git diff --no-renames --name-status "$base" "$PR_HEAD_SHA" > /tmp/changed.txt`,
			`git diff --no-renames --name-status "$base" "$PR_HEAD_SHA" > /tmp/changed.txt | tee /tmp/x || true`,
			false,
		)
		ciGuardsExpect(t, f.root, 1, "hides a failed diff behind '||'")
	})

	t.Run("changelog pull-request step dropping errexit", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob("changelog", "set -euo pipefail\n", "", false)
		ciGuardsExpect(t, f.root, 1, "does not enable errexit")
	})

	t.Run("changelog errexit moved into the shape step", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob("changelog", "set -euo pipefail\n", "", false)
		f.replaceInJob(
			"changelog",
			"        run: ci/check-changelog.sh .\n",
			"        run: |\n          set -euo pipefail\n          ci/check-changelog.sh .\n",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "does not enable errexit")
	})

	t.Run("changelog pull-request step disabling errexit with a flag group", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			"base=$(GITHUB_SHA=\"$PR_HEAD_SHA\" ci/event-base.sh)\n",
			"set +Ee\n          base=$(GITHUB_SHA=\"$PR_HEAD_SHA\" ci/event-base.sh)\n",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "disables errexit")
	})

	t.Run("changelog pull-request step disabling errexit", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			"set -euo pipefail\n",
			"set +e\n",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "disables errexit")
	})

	t.Run("changelog pull-request step disabling errexit with set +o", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			"base=$(GITHUB_SHA=\"$PR_HEAD_SHA\" ci/event-base.sh)\n",
			"set +o errexit\n          base=$(GITHUB_SHA=\"$PR_HEAD_SHA\" ci/event-base.sh)\n",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "disables errexit")
	})

	t.Run("changelog comment mentioning '|| true' does not trip the guard", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			"base=$(GITHUB_SHA=\"$PR_HEAD_SHA\" ci/event-base.sh)\n",
			"# Never wrap this in `git diff ... || true`: presence is the gate.\n          base=$(GITHUB_SHA=\"$PR_HEAD_SHA\" ci/event-base.sh)\n",
			false,
		)
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("changelog trailing comment mentioning '|| true' does not trip the guard", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			`git diff --no-renames --name-status "$base" "$PR_HEAD_SHA" > /tmp/changed.txt`,
			`git diff --no-renames --name-status "$base" "$PR_HEAD_SHA" > /tmp/changed.txt  # never || true`,
			false,
		)
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("changelog not gated to a pull request", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			"    if: github.event_name == 'pull_request' || github.event_name == 'merge_group'\n",
			"",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "does not run for a pull_request")
	})

	t.Run("changelog merge-group step running presence", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			"        run: ci/check-changelog.sh .\n",
			"        run: ci/check-changelog.sh . --changed-status /tmp/changed.txt\n",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "must check shape only")
	})

	t.Run("changelog merge-group step not checking shape", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changelog",
			"        run: ci/check-changelog.sh .\n",
			"        run: true\n",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "does not run shape-only")
	})

	t.Run("on.push.branches reintroducing release/*", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/ci.yml", "branches: [main]", "branches: [main, 'release/*']")
		ciGuardsExpect(t, f.root, 1, "ci.yml: on.push.branches still includes 'release/*'")
	})

	t.Run("integration reintroducing a release-push clause", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"github.event_name == 'merge_group' ||",
			"github.event_name == 'merge_group' ||\n      (github.event_name == 'push' && startsWith(github.ref, 'refs/heads/release/')) ||",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' must not run on a release-branch push")
	})

	t.Run("tag-guard refusing release branches", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll(
			".github/workflows/ci.yml",
			"refs/remotes/origin/release/",
			"refs/remotes/origin/other/",
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'tag-guard' must accept release/* branches")
	})

	t.Run("deleting the tag-guard job", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeJob("tag-guard")
		ciGuardsExpect(t, f.root, 1, "the 'tag-guard' job is missing")
	})

	t.Run("tag-guard if: dropping the tag gate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob("tag-guard", "if: startsWith(github.ref, 'refs/tags/')", "if: true", false)
		ciGuardsExpect(t, f.root, 1, "startsWith(github.ref, 'refs/tags/')")
	})

	t.Run("tag-guard leaving its gate token only in a comment", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"tag-guard",
			"    if: startsWith(github.ref, 'refs/tags/')",
			"    # startsWith(github.ref, 'refs/tags/')\n    if: true",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "startsWith(github.ref, 'refs/tags/')")
	})

	t.Run("release.needs dropping tag-guard", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll(".github/workflows/ci.yml", "needs: [tag-guard, ", "needs: [")
		ciGuardsExpect(t, f.root, 1, "'release' needs: does not include 'tag-guard'")
	})

	t.Run("release.needs dropping integration", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll(
			".github/workflows/ci.yml",
			"needs: [tag-guard, lint, test, race, deadcode, integration, integration-podman, hermetic]",
			"needs: [tag-guard, lint, test, race, deadcode, integration-podman, hermetic]",
		)
		ciGuardsExpect(t, f.root, 1, "'release' needs: does not include 'integration'")
	})

	t.Run("release.needs dropping hermetic", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll(
			".github/workflows/ci.yml",
			"needs: [tag-guard, lint, test, race, deadcode, integration, integration-podman, hermetic]",
			"needs: [tag-guard, lint, test, race, deadcode, integration, integration-podman]",
		)
		ciGuardsExpect(t, f.root, 1, "'release' needs: does not include 'hermetic'")
	})

	t.Run("release.needs dropping race", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll(
			".github/workflows/ci.yml",
			"needs: [tag-guard, lint, test, race, deadcode, integration, integration-podman, hermetic]",
			"needs: [tag-guard, lint, test, deadcode, integration, integration-podman, hermetic]",
		)
		ciGuardsExpect(t, f.root, 1, "'release' needs: does not include 'race'")
	})

	t.Run("release.needs dropping deadcode", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll(
			".github/workflows/ci.yml",
			"needs: [tag-guard, lint, test, race, deadcode, integration, integration-podman, hermetic]",
			"needs: [tag-guard, lint, test, race, integration, integration-podman, hermetic]",
		)
		ciGuardsExpect(t, f.root, 1, "'release' needs: does not include 'deadcode'")
	})

	t.Run("attest matrix dropping a release target", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob("attest", "target: [linux-amd64, linux-arm64]", "target: [linux-amd64]", false)
		ciGuardsExpect(t, f.root, 1, "'attest' matrix targets do not match 'release' matrix targets")
	})

	t.Run("release matrix adding an unattested target", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"release",
			"          - target: linux-arm64",
			"          - target: linux-arm64\n          - target: darwin-arm64",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "'attest' matrix targets do not match 'release' matrix targets")
	})

	t.Run("cache writer losing the main-only guard", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll(
			".github/workflows/ci.yml",
			"github.ref == 'refs/heads/main'",
			"startsWith(github.ref, 'refs/heads/')",
		)
		ciGuardsExpect(t, f.root, 1, "refs/heads/main")
	})

	t.Run("cache writer dropping the image gate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration-cache-writer",
			" && needs.changes.outputs.image == 'true'",
			"",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "'integration-cache-writer' if: is missing needs.changes.outputs.image == 'true'")
	})

	t.Run("integration dropping the label-only PR gate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"(github.event_name == 'pull_request' &&\n      contains(github.event.pull_request.labels.*.name, 'run-integration')))",
			"github.event_name == 'pull_request')",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' if: is missing the persistent run-integration label gate")
	})

	t.Run("ci integration excluding forks from cache-from", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"startsWith(github.ref, 'refs/tags/'))) && 'type=registry",
			"startsWith(github.ref, 'refs/tags/'))) && (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository) && 'type=registry",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' cache-from line")
	})

	t.Run("ci integration dropping the same-repo login guard", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"\n        if: ${{ github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository }}",
			"",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' cache login")
	})

	t.Run("ci integration commenting out the same-repo login guard", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"        if: ${{ github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository }}\n",
			"        # if: ${{ github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository }}\n",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' cache login")
	})

	t.Run("ci integration moving the same-repo login guard to another step", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"integration",
			"        if: ${{ github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository }}\n"+
				"        run: echo \"${{ github.token }}\" | docker login ghcr.io -u \"${{ github.actor }}\" --password-stdin\n"+
				"      - run: make test-integration\n",
			"        run: echo \"${{ github.token }}\" | docker login ghcr.io -u \"${{ github.actor }}\" --password-stdin\n"+
				"      - run: make test-integration\n"+
				"        if: ${{ github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository }}\n",
			false,
		)
		ciGuardsExpect(t, f.root, 1, "ci.yml: 'integration' cache login")
	})

	t.Run("msb workflow running on a pull request", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb.yml", "  workflow_dispatch:\n", "  workflow_dispatch:\n  pull_request:\n")
		ciGuardsExpect(t, f.root, 1, "msb.yml: declares pull_request")
	})

	t.Run("msb workflow off the merge path", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb.yml",
			"on:\n  schedule:\n    - cron: \"53 3 * * *\"\n  workflow_dispatch:\n",
			"on:\n  push:\n",
		)
		ciGuardsExpect(t, f.root, 1, "msb.yml: has neither")
	})

	t.Run("msb workflow with a quoted pull_request key", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb.yml", "  workflow_dispatch:\n", "  workflow_dispatch:\n  \"pull_request\":\n")
		ciGuardsExpect(t, f.root, 1, "msb.yml: declares pull_request")
	})

	t.Run("msb workflow with a space before the pull_request colon", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb.yml", "  workflow_dispatch:\n", "  workflow_dispatch:\n  pull_request :\n")
		ciGuardsExpect(t, f.root, 1, "msb.yml: declares pull_request")
	})

	t.Run("msb workflow dispatch input named pull_request is not a trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb.yml",
			"  workflow_dispatch:\n",
			"  workflow_dispatch:\n    inputs:\n      pull_request:\n        type: boolean\n",
		)
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("msb workflow nested schedule and dispatch inputs are not triggers", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb.yml",
			"on:\n  schedule:\n    - cron: \"53 3 * * *\"\n  workflow_dispatch:\n",
			"on:\n  workflow_call:\n    inputs:\n      schedule:\n        type: boolean\n      workflow_dispatch:\n        type: boolean\n",
		)
		ciGuardsExpect(t, f.root, 1, "msb.yml: has neither")
	})

	t.Run("msb job named schedule is not a trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		// The `on:` block keeps only `push:` (no schedule/dispatch), and a job
		// named `schedule` sits under `jobs:`: the required-trigger check must
		// inspect the trigger block, not the whole file.
		f.replace(
			".github/workflows/msb.yml",
			"on:\n  schedule:\n    - cron: \"53 3 * * *\"\n  workflow_dispatch:\n",
			"on:\n  push:\n",
		)
		f.replace(
			".github/workflows/msb.yml",
			"jobs:\n",
			"jobs:\n  schedule:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n",
		)
		ciGuardsExpect(t, f.root, 1, "msb.yml: has neither")
	})

	t.Run("msb job named pull_request is not a trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		// A job named `pull_request` must not satisfy the forbidden-trigger
		// check; the `on:` block still has its schedule and dispatch, so the
		// workflow stays valid.
		f.replace(
			".github/workflows/msb.yml",
			"jobs:\n",
			"jobs:\n  pull_request:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n",
		)
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("msb on: with a trailing comment", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		// A comment on the `on:` line must not stop the block extraction and
		// emit a spurious "has neither".
		f.replace(".github/workflows/msb.yml", "on:\n", "on:  # triggers\n")
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("msb nightly dropping its cache writer scope", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb.yml", "      packages: write\n", "")
		ciGuardsExpect(t, f.root, 1, "msb.yml: no longer holds packages: write")
	})

	t.Run("msb nightly no longer exporting the cache", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb.yml", "cache-write: ${{ matrix.suite == 'smoke' }}", "cache-write: false")
		ciGuardsExpect(t, f.root, 1, "msb.yml: does not export the msb build cache from exactly one suite")
	})

	t.Run("msb nightly exporting the cache from both suites", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb.yml", "cache-write: ${{ matrix.suite == 'smoke' }}", "cache-write: true")
		ciGuardsExpect(t, f.root, 1, "msb.yml: does not export the msb build cache from exactly one suite")
	})

	t.Run("msb nightly matrix allowing fail-fast", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb.yml", "      fail-fast: false\n", "      fail-fast: true\n")
		ciGuardsExpect(t, f.root, 1, "msb.yml: the suite matrix is missing fail-fast: false")
	})

	t.Run("msb nightly matrix dropping the both-suites default", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb.yml",
			`{"include":[{"suite":"smoke","shard":""},{"suite":"journeys","shard":"group-a"},{"suite":"journeys","shard":"group-b"}]}`,
			`{"include":[{"suite":"smoke","shard":""}]}`,
		)
		ciGuardsExpect(t, f.root, 1, "msb.yml: the suite matrix does not pin the fromJSON fan-out")
	})

	t.Run("msb nightly dropping the matrix suite forwarding", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb.yml", "suite: ${{ matrix.suite }}", "suite: both")
		ciGuardsExpect(t, f.root, 1, "msb.yml: does not forward the matrix suite")
	})

	t.Run("msb nightly dropping the matrix shard forwarding", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb.yml", "shard: ${{ matrix.shard }}", "shard: ''")
		ciGuardsExpect(t, f.root, 1, "msb.yml: does not forward the matrix shard")
	})

	t.Run("msb nightly dropping the shared suite call", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb.yml", "    uses: ./.github/workflows/msb-suite.yml\n", "")
		ciGuardsExpect(t, f.root, 1, "msb.yml: does not call the shared msb-suite.yml")
	})

	t.Run("msb PR workflow dropping its pull_request trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb-pr.yml", "  pull_request:\n", "  workflow_dispatch:\n")
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: has no pull_request trigger")
	})

	t.Run("msb PR workflow dropping the merge queue trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb-pr.yml", "  merge_group:\n", "")
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: does not declare merge_group")
	})

	t.Run("msb PR workflow nested pull_request input is not a trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			"on:\n  pull_request:\n    types: [opened, synchronize, reopened, ready_for_review, labeled]\n  merge_group:\n",
			"on:\n  workflow_call:\n    inputs:\n      pull_request:\n        type: boolean\n  merge_group:\n",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: has no pull_request trigger")
	})

	t.Run("msb PR workflow nested merge_group input is not a trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			"on:\n  pull_request:\n    types: [opened, synchronize, reopened, ready_for_review, labeled]\n  merge_group:\n",
			"on:\n  pull_request:\n    types: [opened, synchronize, reopened, ready_for_review, labeled]\n    inputs:\n      merge_group:\n        type: boolean\n",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: does not declare merge_group")
	})

	t.Run("msb PR workflow dropping the harness gate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/msb-pr.yml", "./scripts/devtool.sh classify-changes", false)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: no harness gate")
	})

	t.Run("msb PR workflow drifting the harness call path", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceAll(
			".github/workflows/msb-pr.yml",
			"./scripts/devtool.sh classify-changes",
			"ci/classify-changes.sh",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: no harness gate")
	})

	t.Run("msb PR harness dropping setup-go", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/msb-pr.yml", "actions/setup-go@", true)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: 'harness' is missing actions/setup-go")
	})

	t.Run("msb PR workflow dropping the gate's base resolver", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/msb-pr.yml", "ci/event-base.sh", false)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: the harness gate does not call ci/event-base.sh")
	})

	t.Run("msb PR workflow ungating the smoke suite", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			"needs.harness.outputs.required == 'true'",
			"true",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: the smoke job is not gated on needs.harness.outputs.required")
	})

	t.Run("msb PR workflows dropping the journeys label gate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			"contains(github.event.pull_request.labels.*.name, 'run-msb-journeys') && needs.harness.outputs.required == 'true'",
			"needs.harness.outputs.required == 'true'",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: 'journeys' if: is missing the persistent run-msb-journeys label gate")
	})

	t.Run("msb PR journeys using an event-only label gate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			"contains(github.event.pull_request.labels.*.name, 'run-msb-journeys') && needs.harness.outputs.required == 'true'",
			"github.event.action == 'labeled' && needs.harness.outputs.required == 'true'",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: 'journeys' if: is missing the persistent run-msb-journeys label gate")
	})

	t.Run("msb PR journeys restricting the label gate to labeled events", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			"contains(github.event.pull_request.labels.*.name, 'run-msb-journeys') && needs.harness.outputs.required == 'true'",
			"contains(github.event.pull_request.labels.*.name, 'run-msb-journeys') && github.event.action == 'labeled' && needs.harness.outputs.required == 'true'",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: 'journeys' if: restricts on github.event.action")
	})

	t.Run("msb PR journeys negating the label predicate", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceNth(
			".github/workflows/msb-pr.yml",
			"contains(github.event.pull_request.labels.*.name, 'run-msb-journeys')",
			"!contains(github.event.pull_request.labels.*.name, 'run-msb-journeys')",
			2,
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: 'journeys' if: is missing the persistent run-msb-journeys label gate")
	})

	t.Run("msb PR journeys blocking a labeled draft", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			"if: ${{ github.event_name != 'merge_group' && contains(github.event.pull_request.labels.*.name, 'run-msb-journeys') && needs.harness.outputs.required == 'true' }}",
			"if: ${{ github.event_name != 'merge_group' && contains(github.event.pull_request.labels.*.name, 'run-msb-journeys') && needs.harness.outputs.required == 'true' && (github.event_name != 'pull_request' || github.event.pull_request.draft != true) }}",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: 'journeys' must let a label-triggered job run on a draft")
	})

	t.Run("msb-pr restricting cache-ref to same-repo", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			"cache-ref: ghcr.io/inoio/agents-sandbox:msb-buildcache",
			"cache-ref: ${{ github.event.pull_request.head.repo.full_name == github.repository && 'ghcr.io/inoio/agents-sandbox:msb-buildcache' || '' }}",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: cache-ref")
	})

	t.Run("msb PR workflow running the smoke suite on a merge group", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			"if: ${{ github.event_name != 'merge_group' && needs.harness.outputs.required == 'true' && (github.event_name != 'pull_request' || github.event.pull_request.draft != true) }}",
			"if: ${{ needs.harness.outputs.required == 'true' && (github.event_name != 'pull_request' || github.event.pull_request.draft != true) }}",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: the smoke job does not skip a merge_group")
	})

	t.Run("msb PR workflow running journeys on a merge group", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			"if: ${{ github.event_name != 'merge_group' && contains(github.event.pull_request.labels.*.name, 'run-msb-journeys') && needs.harness.outputs.required == 'true' }}",
			"if: ${{ contains(github.event.pull_request.labels.*.name, 'run-msb-journeys') && needs.harness.outputs.required == 'true' }}",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: the journeys job does not skip a merge_group")
	})

	t.Run("msb-suite logging in on a fork", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-suite.yml",
			"if: ${{ inputs.cache-ref != '' && (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository) }}",
			"if: ${{ inputs.cache-ref != '' }}",
		)
		ciGuardsExpect(t, f.root, 1, "msb-suite.yml: GHCR cache login")
	})

	t.Run("msb-suite commenting out the GHCR login guard", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-suite.yml",
			"        if: ${{ inputs.cache-ref != '' && (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository) }}\n",
			"        # if: ${{ inputs.cache-ref != '' && (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository) }}\n",
		)
		ciGuardsExpect(t, f.root, 1, "msb-suite.yml: GHCR cache login")
	})

	t.Run("msb-suite moving the GHCR login guard to another step", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-suite.yml",
			"      - name: Log in to GHCR for the BuildKit cache\n"+
				"        if: ${{ inputs.cache-ref != '' && (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository) }}\n"+
				"        run: echo \"${{ github.token }}\" | docker login ghcr.io -u \"${{ github.actor }}\" --password-stdin\n"+
				"      - name: Harness journeys\n",
			"      - name: Log in to GHCR for the BuildKit cache\n"+
				"        run: echo \"${{ github.token }}\" | docker login ghcr.io -u \"${{ github.actor }}\" --password-stdin\n"+
				"      - name: Harness journeys\n"+
				"        if: ${{ inputs.cache-ref != '' && (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository) }}\n",
		)
		ciGuardsExpect(t, f.root, 1, "msb-suite.yml: GHCR cache login")
	})

	t.Run("msb PR workflow granting packages: write", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb-pr.yml", "      packages: read\n", "      packages: write\n")
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: grants a write scope")
	})

	t.Run("msb PR workflow granting contents: write", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			"      packages: read\n",
			"      packages: read\n      contents: write\n",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: grants a write scope")
	})

	t.Run("msb PR workflow granting write-all", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-pr.yml",
			"    permissions:\n      contents: read\n      packages: read\n",
			"    permissions: write-all\n",
		)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: grants a write scope")
	})

	t.Run("msb PR workflow exporting the cache", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb-pr.yml", "cache-write: false", "cache-write: true")
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: does not pass cache-write: false")
	})

	t.Run("msb PR journeys job exporting the cache", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceNth(".github/workflows/msb-pr.yml", "cache-write: false", "cache-write: true", 2)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: does not pass cache-write: false")
	})

	t.Run("msb PR workflow matrix allowing fail-fast", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb-pr.yml", "      fail-fast: false\n", "      fail-fast: true\n")
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: the journeys matrix is missing fail-fast: false")
	})

	t.Run("msb PR workflow matrix dropping a journeys shard", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb-pr.yml", "shard: group-b", "shard: group-c")
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: the journeys matrix is missing the group-b shard")
	})

	t.Run("msb PR workflow matrix dropping the first journeys shard", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb-pr.yml", "shard: group-a", "shard: group-c")
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: the journeys matrix is missing the group-a shard")
	})

	t.Run("msb PR workflow smoke job running journeys", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb-pr.yml", "      suite: smoke\n", "      suite: journeys\n")
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: the smoke job must pass suite: smoke")
	})

	t.Run("msb PR workflow smoke job carrying a shard", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb-pr.yml", "      shard: \"\"\n", "      shard: group-a\n")
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: the smoke job must carry an empty shard")
	})

	t.Run("msb PR workflow journeys job running smoke", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceNth(".github/workflows/msb-pr.yml", "      suite: journeys\n", "      suite: smoke\n", 1)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: the journeys job must pass suite: journeys")
	})

	t.Run("msb PR workflow dropping the matrix shard forwarding", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb-pr.yml", "shard: ${{ matrix.shard }}", "shard: ''")
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: the journeys job does not forward the matrix shard")
	})

	t.Run("msb PR workflow dropping the shared suite call", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb-pr.yml", "    uses: ./.github/workflows/msb-suite.yml\n", "")
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: 'smoke' does not call the shared msb-suite.yml")
	})

	t.Run("msb PR journeys job dropping the shared suite call", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceNth(".github/workflows/msb-pr.yml", "    uses: ./.github/workflows/msb-suite.yml\n", "", 2)
		ciGuardsExpect(t, f.root, 1, "msb-pr.yml: 'journeys' does not call the shared msb-suite.yml")
	})

	t.Run("msb shared suite no longer reusable", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/msb-suite.yml", "  workflow_call:\n", "  workflow_dispatch:\n")
		ciGuardsExpect(t, f.root, 1, "msb-suite.yml: has no workflow_call trigger")
	})

	t.Run("msb shared suite nested workflow_call input is not a trigger", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-suite.yml",
			"on:\n  workflow_call:\n",
			"on:\n  workflow_dispatch:\n    inputs:\n      workflow_call:\n        type: boolean\n",
		)
		ciGuardsExpect(t, f.root, 1, "msb-suite.yml: has no workflow_call trigger")
	})

	t.Run("msb shared suite declaring permissions", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-suite.yml",
			"jobs:\n",
			"permissions:\n  contents: read\n\njobs:\n",
		)
		ciGuardsExpect(t, f.root, 1, "msb-suite.yml: declares a permissions block")
	})

	t.Run("msb shared suite losing its job timeout", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/msb-suite.yml", "timeout-minutes", false)
		ciGuardsExpect(t, f.root, 1, "msb-suite.yml: 'msb' is missing a job-level timeout-minutes")
	})

	t.Run("msb shared suite colliding logs artifact names", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-suite.yml",
			"name: msb-logs-${{ inputs.suite }}${{ inputs.shard && format('-{0}', inputs.shard) || '' }}",
			"name: msb-logs-${{ inputs.suite }}",
		)
		ciGuardsExpect(t, f.root, 1, "msb-suite.yml: the suite logs artifact name does not include the suite and shard")
	})

	t.Run("msb shared suite colliding journeys report artifact names", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/msb-suite.yml",
			"name: msb-journeys-report-${{ inputs.shard || 'all' }}",
			"name: msb-journeys-report",
		)
		ciGuardsExpect(t, f.root, 1, "msb-suite.yml: the journeys report artifact name does not include the shard")
	})

	t.Run("msb shared suite dropping the shard input", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.removeLines(".github/workflows/msb-suite.yml", "SHARD: ${{ inputs.shard }}", false)
		ciGuardsExpect(t, f.root, 1, "msb-suite.yml: the journeys step does not receive the shard input")
	})

	t.Run("this repository", func(t *testing.T) {
		t.Parallel()
		root := repositoryRoot(t)
		if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
			// The hermetic envelope runs the suite in a copy made without .git
			// (specs/testing/test-isolation.md). There the guard cannot enumerate
			// the tracked scripts and reports that instead of passing vacuously.
			ciGuardsExpect(t, root, 1, "cannot list the tracked shell scripts")
			return
		}
		ciGuardsExpect(t, root, 0, "")
	})

	// A reader that stops at a marker turns a `printf` producer into a SIGPIPE
	// victim once the block outgrows the ~64 KiB pipe buffer, and `pipefail`
	// reports 141 instead of the finding. The changelog job block is the one block
	// the guard splits on a marker (the merge-group step), so padding it past the
	// buffer pins that the splitter is fed without a producer to kill.
	t.Run("a changelog block past the pipe buffer", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(
			".github/workflows/ci.yml",
			"      - name: Check fragments\n",
			"      - name: Check fragments\n      # "+strings.Repeat("p", 300<<10)+"\n",
		)
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("the checker reads whole inputs, not a first match or a first line", func(t *testing.T) {
		t.Parallel()
		var code []string
		for line := range strings.SplitSeq(readText(t, copyCIGuardsScript(t, "")), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "#") {
				code = append(code, line)
			}
		}
		source := strings.Join(code, "\n")
		for _, forbidden := range []string{"grep -m1", "grep -q -m", "| head", "| grep -q", "executable_shell"} {
			if strings.Contains(source, forbidden) {
				t.Errorf(
					"checker code contains %q; a reader that stops at its last match can die of SIGPIPE under pipefail",
					forbidden,
				)
			}
		}
	})

	t.Run("a tracked script piping into head is reported with its file and line", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.write("scripts/sample.sh", "#!/usr/bin/env bash\nls | head -1\nls |head -1\nls |head\n")
		f.stageGit()
		result := runCIGuards(t, f.root)
		assertStatus(t, result, 1)
		for _, line := range []string{"sample.sh:2 ", "sample.sh:3 ", "sample.sh:4 "} {
			assertContains(t, "stderr", result.Stderr, line)
		}
	})

	t.Run("a tracked script piping into a quiet or max-count grep is reported", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.write("scripts/sample.sh", "#!/usr/bin/env bash\ngit diff | grep -q foo\ngit diff | grep -m1 foo\n")
		f.stageGit()
		result := runCIGuards(t, f.root)
		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "scripts/sample.sh:2 pipes a producer")
		assertContains(t, "stderr", result.Stderr, "scripts/sample.sh:3 pipes a producer")
	})

	t.Run("a quiet grep with a split flag or a prefix is reported", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.write("scripts/sample.sh", "#!/usr/bin/env bash\n"+
			"git diff | grep -E -q foo\n"+
			"git diff | LC_ALL=C grep -vqE foo\n"+
			"git diff | command grep -q foo\n")
		f.stageGit()
		result := runCIGuards(t, f.root)
		assertStatus(t, result, 1)
		for _, line := range []string{"sample.sh:2 ", "sample.sh:3 ", "sample.sh:4 "} {
			assertContains(t, "stderr", result.Stderr, line)
		}
	})

	t.Run("a word containing head is not a reader", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.write(
			"scripts/sample.sh",
			"#!/usr/bin/env bash\nls | headless -1\nls |myhead -1\ngit diff | grep -c foo\n",
		)
		f.stageGit()
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("a non-ASCII filename is read, not skipped", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.write("scripts/café.sh", "#!/usr/bin/env bash\nls | head -1\n")
		f.stageGit()
		ciGuardsExpect(t, f.root, 1, "scripts/café.sh:2 pipes a producer")
	})

	t.Run("a tracked script missing from the worktree is reported", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.write("scripts/gone.sh", "#!/usr/bin/env bash\ntrue\n")
		f.stageGit()
		if err := os.Remove(f.path("scripts/gone.sh")); err != nil {
			t.Fatalf("remove fixture script: %v", err)
		}
		ciGuardsExpect(t, f.root, 1, "cannot read scripts/gone.sh")
	})

	t.Run("a read from a tracked file is not a pipeline", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.write("scripts/sample.sh", "#!/usr/bin/env bash\ngit diff || grep -q foo\ngrep -q foo /tmp/list\n")
		f.stageGit()
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("a comment line and a marked line are skipped", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.write("scripts/sample.sh",
			"#!/usr/bin/env bash\n# never write git diff | head -1\n"+
				"note='x | head -1' # pipe-guard: ok: names the pattern it forbids\n")
		f.stageGit()
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("an untracked script is not scanned", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.write("scripts/untracked.sh", "#!/usr/bin/env bash\nls | head -1\n")
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("a pipe in the changes step is reported", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob("changes",
			`output="$(./scripts/devtool.sh classify-changes /tmp/changed.txt)"`,
			`output="$(./scripts/devtool.sh classify-changes /tmp/changed.txt | head -1)"`, false)
		ciGuardsExpect(t, f.root, 1, "'changes' run body carries a pipe")
	})

	t.Run("a root without a checkout is reported, not passed", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		if err := os.RemoveAll(filepath.Join(f.root, ".git")); err != nil {
			t.Fatalf("remove .git: %v", err)
		}
		ciGuardsExpect(t, f.root, 1, "cannot list the tracked shell scripts")
	})

	t.Run("a comment line in the changes step is not a pipe", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changes",
			`output="$(./scripts/devtool.sh classify-changes /tmp/changed.txt)"`,
			"# the classifier's list | the exempt set\n            output=\"$(./scripts/devtool.sh classify-changes /tmp/changed.txt)\"",
			false,
		)
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("a block scalar header with a chomping indicator is not a pipe", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replace(".github/workflows/ci.yml",
			"        run: |\n          set -euo pipefail\n          code=false",
			"        run: |-\n          set -euo pipefail\n          code=false")
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("a marked line in the changes step is not a pipe", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob(
			"changes",
			`output="$(./scripts/devtool.sh classify-changes /tmp/changed.txt)"`,
			"output=\"$(./scripts/devtool.sh classify-changes /tmp/changed.txt)\" # pipe-guard: ok: names the pipe it forbids | here",
			false,
		)
		ciGuardsExpect(t, f.root, 0, "")
	})

	t.Run("a logical OR in the changes step is not a pipe", func(t *testing.T) {
		t.Parallel()
		f := newCIGuardsFixture(t)
		f.replaceInJob("changes",
			`output="$(./scripts/devtool.sh classify-changes /tmp/changed.txt)"`,
			`output="$(./scripts/devtool.sh classify-changes /tmp/changed.txt)" || true`, false)
		ciGuardsExpect(t, f.root, 0, "")
	})
}

// ciGuardsExpect runs the checker against root and asserts its exit status and,
// when non-empty, a substring of its combined output.
func ciGuardsExpect(t *testing.T, root string, wantStatus int, wantSubstring string) {
	t.Helper()
	result := runCIGuards(t, root)
	if result.Status != wantStatus {
		t.Errorf(
			"exit status = %d, want %d\nstdout:\n%s\nstderr:\n%s",
			result.Status, wantStatus, result.Stdout, result.Stderr,
		)
		return
	}
	if wantSubstring == "" {
		return
	}
	if combined := result.Stdout + result.Stderr; !strings.Contains(combined, wantSubstring) {
		t.Errorf("output does not contain %q\nstdout:\n%s\nstderr:\n%s", wantSubstring, result.Stdout, result.Stderr)
	}
}

// runCIGuards runs the real ci/check-ci-guards.sh against root.
func runCIGuards(t *testing.T, root string) ScriptResult {
	t.Helper()
	repository := repositoryRoot(t)
	return RunScript(t, repository, nil, filepath.Join(repository, "ci", "check-ci-guards.sh"), root)
}

// copyCIGuardsScript copies the real checker into a temp file and appends text,
// returning the copy's path.
func copyCIGuardsScript(t *testing.T, appended string) string {
	t.Helper()
	source := filepath.Join(repositoryRoot(t), "ci", "check-ci-guards.sh")
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("read %s: %v", source, err)
	}
	path := filepath.Join(t.TempDir(), "check-ci-guards.sh")
	testutil.WriteExecutable(t, path, append(data, []byte(appended)...))
	return path
}

// ciGuardsFixture is a throwaway root whose four exempt-path sites agree.
type ciGuardsFixture struct {
	t    *testing.T
	root string
}

// newCIGuardsFixture writes the canonical fixture files into a fresh temp root.
func newCIGuardsFixture(t *testing.T) *ciGuardsFixture {
	t.Helper()
	f := &ciGuardsFixture{t: t, root: t.TempDir()}
	f.write(".github/workflows/ci.yml", ciGuardsCIContent)
	f.write("internal/devtool/classify/rules.go", ciGuardsRulesContent)
	f.write("internal/devtool/classify/classify.go", ciGuardsClassifyGoContent)
	f.write(".github/workflows/mutation.yml", ciGuardsMutationContent)
	f.write(".github/workflows/nightly.yml", ciGuardsNightlyContent)
	f.write(".github/workflows/fuzz.yml", ciGuardsFuzzContent)
	f.write(".github/workflows/codeql.yml", ciGuardsCodeQLContent)
	f.write(".github/workflows/msb.yml", ciGuardsMSBContent)
	f.write(".github/workflows/msb-pr.yml", ciGuardsMSBPRContent)
	f.write(".github/workflows/msb-suite.yml", ciGuardsMSBSuiteContent)
	f.write("ci/check-changelog.sh", ciGuardsChangelogContent)
	f.stageGit()
	return f
}

// stageGit makes the fixture a checkout with everything so far staged, so the
// scan over `git ls-files` sees the fixture's shell scripts. A file written
// after this call stays untracked.
func (f *ciGuardsFixture) stageGit() {
	f.t.Helper()
	// An explicit empty template keeps a host GIT_TEMPLATE_DIR out of the fixture.
	gitRun(f.t, f.root, "init", "-q", "--template=")
	// -f, not -A alone: a host core.excludesFile naming `*.sh` would otherwise
	// leave a fixture script untracked, and the scan would not see it. The
	// attributes file is read from the host too, and -f does not cover it.
	gitRun(f.t, f.root, "-c", "core.attributesFile=/dev/null", "add", "-f", "-A")
}

// path resolves a fixture-relative path.
func (f *ciGuardsFixture) path(rel string) string {
	return filepath.Join(f.root, rel)
}

// write stores content at a fixture-relative path, creating its parent dirs.
func (f *ciGuardsFixture) write(rel, content string) {
	f.t.Helper()
	path := f.path(rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		f.t.Fatalf("create dir for %s: %v", rel, err)
	}
	writeDoc(f.t, path, content)
}

// contents reads a fixture-relative path.
func (f *ciGuardsFixture) contents(rel string) string {
	f.t.Helper()
	return readText(f.t, f.path(rel))
}

// replace rewrites the first occurrence of old with replacement.
func (f *ciGuardsFixture) replace(rel, old, replacement string) {
	f.t.Helper()
	content := f.contents(rel)
	updated := strings.Replace(content, old, replacement, 1)
	f.requireChange(rel, old, content, updated)
	f.write(rel, updated)
}

// replaceAll rewrites every occurrence of old with replacement.
func (f *ciGuardsFixture) replaceAll(rel, old, replacement string) {
	f.t.Helper()
	content := f.contents(rel)
	updated := strings.ReplaceAll(content, old, replacement)
	f.requireChange(rel, old, content, updated)
	f.write(rel, updated)
}

// replaceNth rewrites the nth (1-based) occurrence of old with replacement.
func (f *ciGuardsFixture) replaceNth(rel, old, replacement string, nth int) {
	f.t.Helper()
	content := f.contents(rel)
	parts := strings.Split(content, old)
	if len(parts) <= nth {
		f.t.Fatalf("%s has fewer than %d occurrences of %q", rel, nth, old)
	}
	updated := strings.Join(parts[:nth], old) + replacement + strings.Join(parts[nth:], old)
	f.requireChange(rel, old, content, updated)
	f.write(rel, updated)
}

// removeLines drops every line containing substring, or only the first when
// firstOnly is set.
func (f *ciGuardsFixture) removeLines(rel, substring string, firstOnly bool) {
	f.t.Helper()
	content := f.contents(rel)
	var builder strings.Builder
	removed := false
	for line := range strings.SplitSeq(content, "\n") {
		if strings.Contains(line, substring) && (!firstOnly || !removed) {
			removed = true
			continue
		}
		builder.WriteString(line)
		builder.WriteByte('\n')
	}
	if !removed {
		f.t.Fatalf("%s has no line containing %q", rel, substring)
	}
	// SplitSeq drops the final empty segment, so the rebuild always ends with a
	// newline; the originals do too.
	f.write(rel, builder.String())
}

// replaceInJob rewrites old with new inside the ci.yml job named job, every
// occurrence when all is set.
func (f *ciGuardsFixture) replaceInJob(job, old, replacement string, all bool) {
	f.t.Helper()
	rel := ".github/workflows/ci.yml"
	content := f.contents(rel)
	start, end, ok := ciGuardsJobBounds(content, job)
	if !ok {
		f.t.Fatalf("job %q not found", job)
	}
	block := content[start:end]
	updated := strings.Replace(block, old, replacement, 1)
	if all {
		updated = strings.ReplaceAll(block, old, replacement)
	}
	f.requireChange(job, old, block, updated)
	f.write(rel, content[:start]+updated+content[end:])
}

// removeJob deletes the ci.yml job named job.
func (f *ciGuardsFixture) removeJob(job string) {
	f.t.Helper()
	rel := ".github/workflows/ci.yml"
	content := f.contents(rel)
	start, end, ok := ciGuardsJobBounds(content, job)
	if !ok {
		f.t.Fatalf("job %q not found", job)
	}
	f.write(rel, content[:start]+content[end:])
}

// requireChange fails when a mutation left the target text unchanged.
func (f *ciGuardsFixture) requireChange(label, old, before, after string) {
	f.t.Helper()
	if before == after {
		f.t.Fatalf("mutation of %s made no change for %q", label, old)
	}
}

// ciGuardsJobBounds returns the byte offsets of the ci.yml job named job: from
// its `  <job>:` line to the next top-level job key line (or end of file).
func ciGuardsJobBounds(content, job string) (int, int, bool) {
	offset := 0
	start := -1
	for _, line := range strings.SplitAfter(content, "\n") {
		text := strings.TrimSuffix(line, "\n")
		if start < 0 {
			if text == "  "+job+":" {
				start = offset
			}
		} else if ciGuardsIsJobKey(text) {
			return start, offset, true
		}
		offset += len(line)
	}
	if start < 0 {
		return 0, 0, false
	}
	return start, len(content), true
}

// ciGuardsIsJobKey reports whether line is a two-space-indented top-level job
// key such as `  tag-guard:`.
func ciGuardsIsJobKey(line string) bool {
	if len(line) < 3 || line[0] != ' ' || line[1] != ' ' || line[2] == ' ' {
		return false
	}
	rest := line[2:]
	if !strings.HasSuffix(rest, ":") {
		return false
	}
	name := rest[:len(rest)-1]
	if name == "" {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// ciGuardsFuzzContent is the fixture fuzz.yml with schedule and dispatch only.
const ciGuardsFuzzContent = `name: fuzz

on:
  schedule:
    - cron: "17 3 * * *"
  workflow_dispatch:

permissions:
  contents: read

jobs:
  discover:
    runs-on: ubuntu-latest
    timeout-minutes: 5
  fuzz:
    needs: discover
    runs-on: ubuntu-latest
    timeout-minutes: 45
`

// ciGuardsCodeQLPathsIgnoreBlock is codeql.yml's only paths-ignore block (the
// pull_request trigger), removed whole by one case.
const ciGuardsCodeQLPathsIgnoreBlock = `  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]
    paths-ignore:
      - '**.md'
      - 'docs/**'
      - '.operator-shared/**'
      - 'Formula/**'
      - '.github/ISSUE_TEMPLATE/**'
      - '.agents-sandbox/**'
      - '.agents/**'
      - '.idea/**'
      - 'opencode.jsonc'
      - '.gitignore'
      - '.coderabbit.yaml'
`

// ciGuardsUntimedWorkflowContent is a sibling workflow whose second job has no
// timeout-minutes, so the workflow-wide timeout scan must name pages.yml and
// the job rather than only ci.yml.
const ciGuardsUntimedWorkflowContent = `on:
  workflow_dispatch:

jobs:
  classify:
    runs-on: ubuntu-latest
    timeout-minutes: 5
  build:
    needs: [classify]
    runs-on: ubuntu-latest
`

// ciGuardsMSBContent is the nightly caller of the shared msb suite: a schedule
// plus a manual dispatch, off the merge path, holding `packages: write` for the
// cache export. Mutations add a pull_request trigger or drop the triggers,
// which the msb guard must reject.
const ciGuardsMSBContent = `on:
  schedule:
    - cron: "53 3 * * *"
  workflow_dispatch:

jobs:
  msb:
    permissions:
      contents: read
      packages: write
    strategy:
      fail-fast: false
      matrix: ${{ fromJSON(inputs.suite == 'smoke' && '{"include":[{"suite":"smoke","shard":""}]}' || inputs.suite == 'journeys' && '{"include":[{"suite":"journeys","shard":"group-a"},{"suite":"journeys","shard":"group-b"}]}' || '{"include":[{"suite":"smoke","shard":""},{"suite":"journeys","shard":"group-a"},{"suite":"journeys","shard":"group-b"}]}') }}
    uses: ./.github/workflows/msb-suite.yml
    with:
      suite: ${{ matrix.suite }}
      shard: ${{ matrix.shard }}
      cache-ref: ghcr.io/inoio/agents-sandbox:msb-buildcache
      cache-write: ${{ matrix.suite == 'smoke' }}
`

// ciGuardsMSBPRContent is the path-scoped pull-request caller: read-only,
// calling the shared suite without cache export only when the classifier's
// `harness` output says the change can affect a harness start. It declares
// merge_group so the required check reports (and stays skipped) on the queue.
const ciGuardsMSBPRContent = `on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review, labeled]
  merge_group:

permissions:
  contents: read

jobs:
  harness:
    name: harness
    if: ${{ github.event_name != 'merge_group' && (github.event_name != 'pull_request' || github.event.pull_request.draft != true || contains(github.event.pull_request.labels.*.name, 'run-msb-journeys')) }}
    runs-on: ubuntu-latest
    timeout-minutes: 5
    outputs:
      required: ${{ steps.classify.outputs.required }}
    steps:
      - uses: actions/checkout@v7
      - uses: actions/setup-go@v7
        with:
          go-version-file: .go-version
          cache: true
      - name: Classify
        run: |
          if base=$(ci/event-base.sh); then
            ./scripts/devtool.sh classify-changes /tmp/changed.txt
          fi

  smoke:
    name: msb (smoke)
    needs: [harness]
    if: ${{ github.event_name != 'merge_group' && needs.harness.outputs.required == 'true' && (github.event_name != 'pull_request' || github.event.pull_request.draft != true) }}
    permissions:
      contents: read
      packages: read
    uses: ./.github/workflows/msb-suite.yml
    with:
      suite: smoke
      shard: ""
      cache-ref: ghcr.io/inoio/agents-sandbox:msb-buildcache
      cache-write: false

  journeys:
    name: msb (journeys, ${{ matrix.shard }})
    needs: [harness]
    if: ${{ github.event_name != 'merge_group' && contains(github.event.pull_request.labels.*.name, 'run-msb-journeys') && needs.harness.outputs.required == 'true' }}
    strategy:
      fail-fast: false
      matrix:
        include:
          - suite: journeys
            shard: group-a
          - suite: journeys
            shard: group-b
    permissions:
      contents: read
      packages: read
    uses: ./.github/workflows/msb-suite.yml
    with:
      suite: journeys
      shard: ${{ matrix.shard }}
      cache-ref: ghcr.io/inoio/agents-sandbox:msb-buildcache
      cache-write: false
`

// ciGuardsMSBSuiteContent is the shared suite body. It declares no permissions
// (a called workflow can only reduce the caller's) and carries the timeout the
// reusable-workflow callers cannot.
const ciGuardsMSBSuiteContent = `on:
  workflow_call:

jobs:
  msb:
    runs-on: ubuntu-latest
    timeout-minutes: 360
    steps:
      - name: Enable the containerd image store for the cache exporter
        if: ${{ inputs.cache-ref != '' }}
        run: echo enable-store
      - name: Log in to GHCR for the BuildKit cache
        if: ${{ inputs.cache-ref != '' && (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository) }}
        run: echo "${{ github.token }}" | docker login ghcr.io -u "${{ github.actor }}" --password-stdin
      - name: Harness journeys
        env:
          SHARD: ${{ inputs.shard }}
        run: |
          make test-msb-journeys SHARD="$SHARD"
      - uses: actions/upload-artifact@v7
        with:
          name: msb-logs-${{ inputs.suite }}${{ inputs.shard && format('-{0}', inputs.shard) || '' }}
      - uses: actions/upload-artifact@v7
        with:
          name: msb-journeys-report-${{ inputs.shard || 'all' }}
`

// ciGuardsCIContent mirrors the real ci.yml's structure: job keys at two-space
// indent, their keys at four, so the checker's job-scoped extraction works and
// the one-line mutations land where intended.
const ciGuardsCIContent = `on:
  push:
    branches: [main]
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review, labeled]
  merge_group:
  workflow_dispatch:

jobs:
  changes:
    name: changes
    if: github.event_name != 'merge_group'
    runs-on: ubuntu-latest
    timeout-minutes: 5
    outputs:
      code: ${{ steps.filter.outputs.code }}
      harness: ${{ steps.filter.outputs.harness }}
      image: ${{ steps.filter.outputs.image }}
    steps:
      - uses: actions/checkout@v7
        with:
          fetch-depth: 0
      - uses: actions/setup-go@v7
        with:
          go-version-file: .go-version
          cache: true
      - name: Classify the changeset
        id: filter
        env:
          GITHUB_EVENT_NAME: ${{ github.event_name }}
          GITHUB_REF: ${{ github.ref }}
        run: |
          set -euo pipefail
          code=false
          harness=false
          image=false
          if base=$(ci/event-base.sh) && git diff --no-renames --name-only "$base" "$GITHUB_SHA" > /tmp/changed.txt; then
            output="$(./scripts/devtool.sh classify-changes /tmp/changed.txt)"
            code="$(sed -n 's/^code=//p' <<<"$output")"
            harness="$(sed -n 's/^harness=//p' <<<"$output")"
            image="$(sed -n 's/^image=//p' <<<"$output")"
          else
            code=true
            harness=true
            image=true
          fi
          if [[ "${GITHUB_REF:-}" == refs/tags/* ]]; then
            code=true
            harness=true
            image=true
          fi
          echo "code=$code" >> "$GITHUB_OUTPUT"
          echo "harness=$harness" >> "$GITHUB_OUTPUT"
          echo "image=$image" >> "$GITHUB_OUTPUT"

  changelog:
    name: changelog
    if: github.event_name == 'pull_request' || github.event_name == 'merge_group'
    runs-on: ubuntu-latest
    timeout-minutes: 5
    steps:
      - uses: actions/checkout@v7
      - name: Check fragment shape
        if: github.event_name == 'merge_group'
        run: ci/check-changelog.sh .
      - name: Check fragments
        if: github.event_name == 'pull_request'
        env:
          GITHUB_EVENT_NAME: ${{ github.event_name }}
          PR_HEAD_SHA: ${{ github.event.pull_request.head.sha }}
          GITHUB_BASE_REF: ${{ github.base_ref }}
          GH_PR_BASE_REF: ${{ github.event.pull_request.base.ref }}
          PR_NUMBER: ${{ github.event.pull_request.number }}
          PR_AUTHOR: ${{ github.event.pull_request.user.login }}
        run: |
          set -euo pipefail
          base=$(GITHUB_SHA="$PR_HEAD_SHA" ci/event-base.sh)
          git diff --no-renames --name-status "$base" "$PR_HEAD_SHA" > /tmp/changed.txt
          args=(--changed-status /tmp/changed.txt --author "$PR_AUTHOR")
          if [ -n "${PR_NUMBER:-}" ]; then
            args+=(--pr "$PR_NUMBER")
          fi
          ci/check-changelog.sh . "${args[@]}"

  lint:
    name: lint
    needs: [changes]
    if: ${{ !cancelled() && (github.event_name != 'push' || github.ref != 'refs/heads/main') }}
    runs-on: ubuntu-latest
    timeout-minutes: 15
    steps:
      - uses: actions/checkout@v7
      - uses: golangci/golangci-lint-action@v9
        if: ${{ github.event_name == 'merge_group' || needs.changes.outputs.code != 'false' }}
        with:
          version: v2.15
      - run: make docs-linkcheck

  test:
    name: test
    needs: [changes]
    if: ${{ !cancelled() && (github.event_name != 'push' || github.ref != 'refs/heads/main') && (github.event_name != 'pull_request' || github.event.pull_request.draft != true) }}
    runs-on: ubuntu-latest
    timeout-minutes: 15
    steps:
      - uses: actions/checkout@v7
      - run: make coverage-junit
        if: ${{ github.event_name == 'merge_group' || needs.changes.outputs.code != 'false' }}
      - uses: codecov/codecov-action@v7
        if: ${{ github.event_name == 'merge_group' || needs.changes.outputs.code != 'false' }}
      - name: Upload test results to Codecov
        if: ${{ !cancelled() && (github.event_name == 'merge_group' || needs.changes.outputs.code != 'false') }}
        uses: codecov/codecov-action@v7

  race:
    name: race
    needs: [changes]
    if: ${{ !cancelled() && (github.event_name != 'push' || github.ref != 'refs/heads/main') && (github.event_name != 'pull_request' || github.event.pull_request.draft != true) }}
    runs-on: ubuntu-latest
    timeout-minutes: 15
    steps:
      - uses: actions/checkout@v7
      - run: make test-race
        if: ${{ github.event_name == 'merge_group' || needs.changes.outputs.code != 'false' }}

  deadcode:
    name: deadcode
    needs: [changes]
    if: ${{ !cancelled() && (github.event_name != 'push' || github.ref != 'refs/heads/main') && (github.event_name != 'pull_request' || github.event.pull_request.draft != true) }}
    runs-on: ubuntu-latest
    timeout-minutes: 15
    steps:
      - uses: actions/checkout@v7
      - run: make deadcode
        if: ${{ github.event_name == 'merge_group' || needs.changes.outputs.code != 'false' }}

  vulncheck:
    name: vulncheck
    needs: [changes]
    if: >-
      !cancelled() &&
      github.event_name != 'merge_group' &&
      (github.event_name != 'push' || github.ref != 'refs/heads/main') &&
      (github.event_name == 'workflow_dispatch' ||
      startsWith(github.ref, 'refs/tags/') ||
      needs.changes.outputs.code != 'false') &&
      (github.event_name != 'pull_request' || github.event.pull_request.draft != true)
    runs-on: ubuntu-latest
    timeout-minutes: 15
    steps:
      - uses: actions/checkout@v7
      - run: make vulncheck

  integration:
    name: integration (docker build)
    if: >-
      !cancelled() &&
      (github.event_name == 'merge_group' ||
      github.event_name == 'workflow_dispatch' ||
      startsWith(github.ref, 'refs/tags/') ||
      (github.event_name == 'pull_request' &&
      contains(github.event.pull_request.labels.*.name, 'run-integration')))
    runs-on: ubuntu-latest
    timeout-minutes: 30
    env:
      AGENTS_SANDBOX_IMAGE_CACHE_FROM: ${{ !(github.event_name == 'push' && (github.ref == 'refs/heads/main' || startsWith(github.ref, 'refs/tags/'))) && 'type=registry,ref=ghcr.io/inoio/agents-sandbox:buildcache' || '' }}
      AGENTS_SANDBOX_IMAGE_CACHE_TO: ''
    steps:
      - uses: actions/checkout@v7
      - name: Log in to GHCR for the registry build cache
        if: ${{ github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository }}
        run: echo "${{ github.token }}" | docker login ghcr.io -u "${{ github.actor }}" --password-stdin
      - run: make test-integration

  integration-cache-writer:
    name: integration (docker build, cache writer)
    needs: [changes]
    if: >-
      !cancelled() &&
      github.event_name == 'push' &&
      github.ref == 'refs/heads/main' &&
      needs.changes.outputs.code != 'false' && needs.changes.outputs.image == 'true'
    runs-on: ubuntu-latest
    timeout-minutes: 30
    steps:
      - uses: actions/checkout@v7
      - run: make test-integration

  integration-podman:
    name: integration (podman build)
    needs: [changes]
    if: >-
      !cancelled() &&
      (github.event_name == 'workflow_dispatch' ||
      startsWith(github.ref, 'refs/tags/') ||
      (github.event_name == 'pull_request' &&
      contains(github.event.pull_request.labels.*.name, 'run-integration-podman')))
    runs-on: ubuntu-latest
    timeout-minutes: 60
    steps:
      - uses: actions/checkout@v7
      - run: make test-integration

  hermetic:
    name: hermetic
    needs: [changes]
    if: ${{ !cancelled() && github.event_name != 'merge_group' && (github.event_name != 'push' || github.ref != 'refs/heads/main') && (github.event_name != 'pull_request' || github.event.pull_request.draft != true) }}
    runs-on: ubuntu-latest
    timeout-minutes: 20
    steps:
      - uses: actions/checkout@v7
      - uses: actions/setup-go@v7
        with:
          go-version-file: .go-version
          cache: true
      - name: Enable rootless user namespaces for the envelope's network namespace
        if: ${{ startsWith(github.ref, 'refs/tags/') || needs.changes.outputs.code != 'false' }}
        run: |
          if [ -e /proc/sys/kernel/apparmor_restrict_unprivileged_userns ]; then
            sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0
          else
            echo "no unprivileged-userns restriction on this runner"
          fi
      - name: Warm the module cache for the offline envelope
        if: ${{ startsWith(github.ref, 'refs/tags/') || needs.changes.outputs.code != 'false' }}
        run: go mod download
      - name: Run the hermetic envelope
        if: ${{ startsWith(github.ref, 'refs/tags/') || needs.changes.outputs.code != 'false' }}
        run: make test-hermetic

  tag-guard:
    name: tag-guard
    if: startsWith(github.ref, 'refs/tags/')
    runs-on: ubuntu-latest
    timeout-minutes: 10
    steps:
      - uses: actions/checkout@v7
      - run: |
          git fetch --no-tags origin main
          git fetch --no-tags origin '+refs/heads/release/*:refs/remotes/origin/release/*'
          git for-each-ref --format='%(refname)' 'refs/remotes/origin/release/'

  release:
    name: release
    if: startsWith(github.ref, 'refs/tags/')
    needs: [tag-guard, lint, test, race, deadcode, integration, integration-podman, hermetic]
    runs-on: ubuntu-latest
    timeout-minutes: 30
    strategy:
      matrix:
        include:
          - target: linux-amd64
          - target: linux-arm64
    steps:
      - uses: actions/checkout@v7
      - run: make build-release

  attest:
    name: attest
    if: startsWith(github.ref, 'refs/tags/')
    needs: [release]
    runs-on: ubuntu-latest
    timeout-minutes: 10
    strategy:
      matrix:
        target: [linux-amd64, linux-arm64]
    steps:
      - run: echo attest
`

// ciGuardsRulesContent is the fixture internal/devtool/classify/rules.go the
// changes exempt set and docs pattern are derived from.
const ciGuardsRulesContent = `package classify

const (
	InertPattern = ` + "`" + `^(docs/|\.operator-shared/|Formula/|\.github/ISSUE_TEMPLATE/|\.agents-sandbox/|\.agents/|\.idea/)|\.md$|^\.gitignore$|^opencode\.jsonc$|^\.coderabbit\.yaml$` + "`" + `
	DocsPattern = ` + "`" + `^docs/` + "`" + `
	HarnessPattern = ` + "`" + `^(cmd/agents-sandbox/)|^go\.(mod|sum)$` + "`" + `
	ImagePattern = ` + "`" + `^(internal/sandbox/image/|internal/agent/|internal/sandbox/guest/|internal/sandbox/mounts/)` + "`" + `
)
`

// ciGuardsClassifyGoContent is the fixture internal/devtool/classify/classify.go
// carrying the pinned exec derivation line.
const ciGuardsClassifyGoContent = `package classify

func Paths(paths []string) Result {
	code := false
	exec := false
	for _, path := range paths {
		if !inertPattern.MatchString(path) {
			code = true
		}
		if code || docsPattern.MatchString(path) {
			exec = true
		}
		if imagePattern.MatchString(path) {
			image = true
		}
	}
	return Result{Code: code, Exec: exec, Image: image}
}
`

// ciGuardsMutationContent is the fixture mutation.yml with one paths-ignore block.
const ciGuardsMutationContent = `on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]
    paths-ignore:
      - '**.md'
      - 'docs/**'
      - '.operator-shared/**'
      - 'Formula/**'
      - '.github/ISSUE_TEMPLATE/**'
      - '.agents-sandbox/**'
      - '.agents/**'
      - '.idea/**'
      - 'opencode.jsonc'
      - '.gitignore'
      - '.coderabbit.yaml'
  workflow_dispatch:

jobs:
  mutation:
    name: mutation (changed lines)
    if: ${{ github.event_name != 'pull_request' || github.event.pull_request.draft != true }}
    runs-on: ubuntu-latest
    timeout-minutes: 90
    steps:
      - run: make mutation
`

// ciGuardsNightlyContent is the fixture nightly.yml with the five scheduled jobs.
const ciGuardsNightlyContent = `name: nightly

on:
  schedule:
    - cron: "43 2 * * *"

permissions:
  contents: read

jobs:
  integration-fresh:
    name: integration (docker build, fresh)
    runs-on: ubuntu-latest
    timeout-minutes: 40
    steps:
      - run: make test-integration

  integration-podman:
    name: integration (podman build)
    runs-on: ubuntu-latest
    timeout-minutes: 60
    steps:
      - run: make test-integration

  reviewed-releases:
    name: reviewed releases
    runs-on: ubuntu-latest
    timeout-minutes: 10
    steps:
      - run: make reviewed-releases

  coverage:
    name: coverage
    runs-on: ubuntu-latest
    timeout-minutes: 15
    steps:
      - run: make coverage-junit

  vulncheck:
    name: vulncheck
    runs-on: ubuntu-latest
    timeout-minutes: 15
    steps:
      - run: make vulncheck
`

// ciGuardsCodeQLContent is the fixture codeql.yml, carrying the list only under
// pull_request and the schedule/dispatch-only ruby matrix line.
const ciGuardsCodeQLContent = `on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]
    paths-ignore:
      - '**.md'
      - 'docs/**'
      - '.operator-shared/**'
      - 'Formula/**'
      - '.github/ISSUE_TEMPLATE/**'
      - '.agents-sandbox/**'
      - '.agents/**'
      - '.idea/**'
      - 'opencode.jsonc'
      - '.gitignore'
      - '.coderabbit.yaml'
  schedule:
    - cron: "27 4 * * 1"
  workflow_dispatch:

jobs:
  analyze:
    if: ${{ github.event_name != 'pull_request' || github.event.pull_request.draft != true }}
    runs-on: ubuntu-latest
    timeout-minutes: 30
    strategy:
      matrix:
        include: ${{ fromJSON(github.event_name == 'pull_request' && '[{"language":"actions","build-mode":"none"},{"language":"go","build-mode":"autobuild"}]' || '[{"language":"actions","build-mode":"none"},{"language":"go","build-mode":"autobuild"},{"language":"ruby","build-mode":"none"}]') }}
`

// ciGuardsChangelogContent is the fixture ci/check-changelog.sh. It mirrors the
// real file's decoys: an IGNORE list naming `.gitignore` and `.md`, and a
// comment doing the same, so an unanchored whole-file grep would still see them.
const ciGuardsChangelogContent = `#!/usr/bin/env bash
set -euo pipefail
# The *.md and .gitignore mentions in this comment, and in the IGNORE list, are
# decoys: only the presence condition below grants an exemption.
IGNORE='README.md README.rst README .gitignore .gitkeep .keep'
check_presence() {
  while IFS= read -r line; do
    if [[ ! "$line" =~ ^(docs/|\.operator-shared/|Formula/|\.github/ISSUE_TEMPLATE/|\.agents-sandbox/|\.agents/|\.idea/) ]] \
      && [[ ! "$line" =~ \.md$ ]] \
      && [[ ! "$line" =~ _test\.go$ ]] \
      && [[ "$line" != ".gitignore" ]] \
      && [[ "$line" != "opencode.jsonc" ]] \
      && [[ "$line" != ".coderabbit.yaml" ]]; then
      code=1
    fi
  done
}
`
