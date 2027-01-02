package scripts

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// Configuration names the gate's matrix derives from its tag sets (a space
// becomes '+'). The command owns the sets; these mirror its full-matrix
// payloads.
const (
	configBaseline       = "microsandbox_ffi_path"
	configIntegration    = "integration+microsandbox_ffi_path"
	configMSB            = "msb+microsandbox_ffi_path"
	configIntegrationMSB = "integration+msb+microsandbox_ffi_path"
)

// TestDeadcode exercises the dead-code gate through the real devtool CLI in a
// temp repository, with a fake go that emits per-configuration deadcode -json
// payloads and a real git ls-files source listing.
func TestDeadcode(t *testing.T) {
	t.Parallel()

	t.Run("marked finding in every configuration", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, `//deadcode:ignore reason="test seam"`)
		h.writeAllConfigurations(h.deadLine)

		result := h.run(nil)

		assertStatus(t, result, 0)
		if result.Stdout != "" || result.Stderr != "" {
			t.Errorf("marked finding output = stdout %q stderr %q, want silent", result.Stdout, result.Stderr)
		}
		wantCalls := strings.Join([]string{
			configBaseline + "|./...",
			configIntegration + "|./...",
			configMSB + "|./...",
			configIntegrationMSB + "|./...",
		}, "\n") + "\n"
		if got := readText(t, h.goLog); got != wantCalls {
			t.Errorf("go calls = %q, want %q", got, wantCalls)
		}
	})

	t.Run("unmarked finding reported by one configuration", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, "")
		h.writeEmptyReport(configBaseline)
		h.writeEmptyReport(configMSB)
		h.writeEmptyReport(configIntegrationMSB)
		h.writeReport(configIntegration, h.deadLine)

		h.expect("unmarked finding reported by one configuration", 1, "unreachable func: Dead", nil)
		h.expect("the report names the configuration", 1, configIntegration, nil)
	})

	t.Run("stale marker", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, `//deadcode:ignore reason="test seam"`)
		h.writeAllConfigurations(99)

		h.expect("stale marker", 1, "stale", nil)
		h.expect("the stale marker names its line", 1, h.source+":3", nil)
	})

	t.Run("malformed report payload", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, "")
		h.writeAllConfigurations(h.deadLine)
		writeDoc(t, filepath.Join(h.reports, configBaseline+".json"), "not a report\n")

		h.expect("malformed report payload", 2, "report "+configBaseline+".json", nil)
	})

	t.Run("missing source file", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, "")
		h.writeAllConfigurations(h.deadLine)
		h.repo.Remove(h.source)

		h.expect("missing source file", 2, h.source, nil)
	})

	t.Run("analysis failure", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, "")
		h.writeAllConfigurations(h.deadLine)

		h.expect(
			"analysis failure",
			2,
			"the analysis failed for tags="+configBaseline,
			map[string]string{"FAKE_GO_FAIL_TAGS": configBaseline},
		)
	})

	t.Run("subdirectory invocation checks the repository root", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarnessAt(
			t,
			"src/a.go",
			"package main\n\n//deadcode:ignore\nfunc Dead() {}\n",
			4,
		)
		h.writeEmptyReport(configBaseline)
		h.writeEmptyReport(configIntegration)
		h.writeEmptyReport(configMSB)
		h.writeEmptyReport(configIntegrationMSB)
		invocation := filepath.Join(h.repo.Dir(), "sub")
		if err := os.MkdirAll(invocation, 0o750); err != nil {
			t.Fatalf("mkdir invocation subdirectory: %v", err)
		}

		result := h.runFrom(invocation, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, h.source+":3: malformed //deadcode:ignore")
	})

	t.Run("single configuration run", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, `//deadcode:ignore reason="test seam"`)
		// TAGS set to empty overrides the matrix with one untagged
		// configuration, named no-tags by the command.
		h.writeReport("no-tags", h.deadLine)

		result := h.run(map[string]string{"TAGS": ""})

		assertStatus(t, result, 0)
		if got := readText(t, h.goLog); got != "no-tags|./...\n" {
			t.Errorf("go calls = %q, want one no-tags analysis", got)
		}
	})

	t.Run("package-scoped run skips staleness", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, `//deadcode:ignore reason="test seam"`)
		h.writeEmptyReport(configBaseline)
		h.writeEmptyReport(configIntegration)
		h.writeEmptyReport(configMSB)
		h.writeEmptyReport(configIntegrationMSB)

		result := h.run(map[string]string{"PKG": "./cmd/..."})

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "skipping the stale-marker pass")
		if got := readText(t, h.goLog); !strings.Contains(got, "|./cmd/...") {
			t.Errorf("go calls = %q, want the scoped package passed", got)
		}
	})

	t.Run("finding under test/ is ignored", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarnessAt(
			t,
			"test/msb/driver/spec.go",
			"package driver\n\nfunc Dead() {}\n",
			3,
		)
		h.writeAllConfigurations(3)

		h.expect("finding under test/ is ignored", 0, "", nil)
	})

	t.Run("marker under test/ is not scanned", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarnessAt(
			t,
			"test/msb/driver/spec.go",
			"package driver\n\n//deadcode:ignore reason=\"test seam\"\nfunc Dead() {}\n",
			4,
		)
		h.writeAllConfigurations(4)

		h.expect("marker under test/ is not scanned", 0, "", nil)
	})

	t.Run("absent test/ source is not read", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarnessAt(
			t,
			"test/msb/driver/spec.go",
			"package driver\n\nfunc Dead() {}\n",
			3,
		)
		h.repo.Remove(h.source)
		h.writeAllConfigurations(3)

		h.expect("absent test/ source is not read", 0, "", nil)
	})

	t.Run("missing DEADCODE_VERSION exits two", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, "")

		h.expect(
			"missing DEADCODE_VERSION exits two",
			2,
			"DEADCODE_VERSION must be set",
			map[string]string{"DEADCODE_VERSION": ""},
		)
	})
}

// fakeGo is a fake `go` on PATH: it validates the deadcode invocation shape,
// records each configuration/package in an argv log, and emits the fixture
// report file named after the -tags configuration.
const fakeGo = `#!/usr/bin/env bash
set -euo pipefail
if [[ "${CGO_ENABLED:-}" != "1" ]]; then
  printf 'fake go: CGO_ENABLED=%s, want 1\n' "${CGO_ENABLED:-}" >&2
  exit 97
fi
if [[ "${1:-}" != "run" ]]; then
  printf 'fake go: unexpected argv: %s\n' "$*" >&2
  exit 97
fi
case "${2:-}" in
  golang.org/x/tools/cmd/deadcode@v0.54.0) ;;
  *) printf 'fake go: unexpected package %s\n' "${2:-}" >&2; exit 97 ;;
esac
shift 2
tags=""
pkg=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    -json) shift ;;
    -tags) tags="${2:-}"; shift 2 ;;
    *) pkg="$1"; shift ;;
  esac
done
name="${tags// /+}"
if [[ -z "$name" ]]; then name=no-tags; fi
if [[ -n "${FAKE_GO_DEADCODE_LOG:-}" ]]; then
  printf '%s|%s\n' "$name" "$pkg" >> "$FAKE_GO_DEADCODE_LOG"
fi
if [[ -n "${FAKE_GO_FAIL_TAGS:-}" && "$tags" == "$FAKE_GO_FAIL_TAGS" ]]; then
  printf 'fake go: analysis failed\n' >&2
  exit 1
fi
report="${FAKE_GO_DEADCODE_REPORTS:-}/$name.json"
if [[ ! -f "$report" ]]; then
  printf 'fake go: missing report %s\n' "$report" >&2
  exit 1
fi
cat "$report"
`

// deadcodeHarness is one fixture: a temp git repository holding a tracked Go
// source file, plus per-configuration report payloads for the fake go.
type deadcodeHarness struct {
	t        *testing.T
	repo     *Repo
	source   string
	deadLine int
	reports  string
	binDir   string
	goLog    string
}

// newDeadcodeHarness creates the source tree every case starts from: one
// function Dead, either bare or documented by the given //deadcode:ignore line.
func newDeadcodeHarness(t *testing.T, marker string) *deadcodeHarness {
	t.Helper()
	sourceContent := "package main\n\nfunc Dead() {}\n"
	deadLine := 3
	if marker != "" {
		sourceContent = fmt.Sprintf("package main\n\n%s\nfunc Dead() {}\n", marker)
		deadLine = 4
	}
	return newDeadcodeHarnessAt(t, "src/a.go", sourceContent, deadLine)
}

func newDeadcodeHarnessAt(t *testing.T, source, content string, deadLine int) *deadcodeHarness {
	t.Helper()
	repo := New(t)
	repo.Write(source, content)
	repo.Commit("fixture")
	reports := t.TempDir()
	binDir := t.TempDir()
	testutil.WriteExecutable(t, filepath.Join(binDir, "go"), []byte(fakeGo))
	goLog := filepath.Join(t.TempDir(), "go.log")
	return &deadcodeHarness{
		t:        t,
		repo:     repo,
		source:   source,
		deadLine: deadLine,
		reports:  reports,
		binDir:   binDir,
		goLog:    goLog,
	}
}

// deadcodeReportPackage mirrors one element of deadcode's -json array.
type deadcodeReportPackage struct {
	Name  string               `json:"Name"`
	Path  string               `json:"Path"`
	Funcs []deadcodeReportFunc `json:"Funcs"`
}

type deadcodeReportFunc struct {
	Name     string                 `json:"Name"`
	Position deadcodeReportPosition `json:"Position"`
}

type deadcodeReportPosition struct {
	File string `json:"File"`
	Line int    `json:"Line"`
	Col  int    `json:"Col"`
}

// writeReport writes the report payload for one build-tag configuration.
func (h *deadcodeHarness) writeReport(configuration string, line int) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.reports, configuration+".json"), []deadcodeReportPackage{{
		Name: "p",
		Path: "example.com/p",
		Funcs: []deadcodeReportFunc{{
			Name:     "Dead",
			Position: deadcodeReportPosition{File: h.source, Line: line, Col: 6},
		}},
	}})
}

// writeEmptyReport writes a clean report for one build-tag configuration.
func (h *deadcodeHarness) writeEmptyReport(configuration string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.reports, configuration+".json"), "[]\n")
}

// writeAllConfigurations writes a finding for every build-tag configuration.
func (h *deadcodeHarness) writeAllConfigurations(line int) {
	h.t.Helper()
	h.writeReport(configBaseline, line)
	h.writeReport(configIntegration, line)
	h.writeReport(configMSB, line)
	h.writeReport(configIntegrationMSB, line)
}

// run drives devtool check-deadcode from the fixture repository root with the
// harness environment plus overrides.
func (h *deadcodeHarness) run(overrides map[string]string) ScriptResult {
	h.t.Helper()
	return h.runFrom(h.repo.Dir(), overrides)
}

// runFrom drives devtool check-deadcode from dir with the harness environment
// plus overrides.
func (h *deadcodeHarness) runFrom(dir string, overrides map[string]string) ScriptResult {
	h.t.Helper()
	env := map[string]string{
		"DEADCODE_VERSION":         "v0.54.0",
		"PATH":                     h.binDir + string(os.PathListSeparator) + envOption("PATH"),
		"FAKE_GO_DEADCODE_REPORTS": h.reports,
		"FAKE_GO_DEADCODE_LOG":     h.goLog,
	}
	maps.Copy(env, overrides)
	return RunDevtool(h.t, dir, env, "check-deadcode")
}

// expect runs the gate and asserts its exit status and a combined
// stdout+stderr substring.
func (h *deadcodeHarness) expect(name string, wantStatus int, wantMsg string, overrides map[string]string) {
	h.t.Helper()
	result := h.run(overrides)
	combined := result.Stdout + result.Stderr
	if result.Status != wantStatus {
		h.t.Errorf("%s: exit %d, want %d\noutput:\n%s", name, result.Status, wantStatus, combined)
		return
	}
	if wantMsg != "" && !strings.Contains(combined, wantMsg) {
		h.t.Errorf("%s: output missing %q\noutput:\n%s", name, wantMsg, combined)
	}
}
