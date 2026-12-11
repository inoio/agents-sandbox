package scripts

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Configuration names the gate's matrix derives from its tag sets (a space
// becomes '+'). ci/check-deadcode.sh owns the sets; these mirror its full-matrix
// payloads.
const (
	configBaseline       = "microsandbox_ffi_path"
	configIntegration    = "integration+microsandbox_ffi_path"
	configMSB            = "msb+microsandbox_ffi_path"
	configIntegrationMSB = "integration+msb+microsandbox_ffi_path"
)

// TestDeadcode ports every case of the bash harness ci/test-check-deadcode.sh,
// asserting the same exit codes and output substrings for the dead-code gate
// (ci/check-deadcode.sh) driven by throwaway fixture reports.
func TestDeadcode(t *testing.T) {
	t.Parallel()
	// Build ci/deadcodecheck once for this invocation and hand it to every case
	// through DEADCODE_CHECKER: the script's default rebuild per case would
	// dominate this harness. The binary lives in this invocation's temp dir, so
	// a `-count>1` run rebuilds it rather than handing the script a path the
	// previous iteration's TempDir removed. The first case below leaves
	// DEADCODE_CHECKER empty so the script's own `go build` path stays
	// exercised too.
	checker := buildDeadcodeChecker(t, repositoryRoot(t))

	t.Run("marked finding in every configuration", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, checker, `//deadcode:ignore reason="test seam"`)
		h.writeAllConfigurations(h.deadLine, "Dead")

		h.expect("marked finding in every configuration", 0, "", map[string]string{"DEADCODE_CHECKER": ""})
	})

	t.Run("unmarked finding reported by one configuration", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, checker, "")
		h.writeEmptyReport(configBaseline)
		h.writeEmptyReport(configMSB)
		h.writeEmptyReport(configIntegrationMSB)
		h.writeReport(configIntegration, h.deadLine, "Dead")

		h.expect("unmarked finding reported by one configuration", 1, "unreachable func: Dead", nil)
		h.expect("the report names the configuration", 1, configIntegration, nil)
	})

	t.Run("stale marker", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, checker, `//deadcode:ignore reason="test seam"`)
		h.writeAllConfigurations(99, "Elsewhere")

		h.expect("stale marker", 1, "stale", nil)
		h.expect("the stale marker names its line", 1, h.source+":3", nil)
	})

	t.Run("malformed report payload", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, checker, "")
		h.writeAllConfigurations(h.deadLine, "Dead")
		writeDoc(t, filepath.Join(h.reports, configBaseline+".json"), "not a report\n")

		h.expect("malformed report payload", 2, "", nil)
	})

	t.Run("missing source file", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, checker, "")
		h.writeAllConfigurations(h.deadLine, "Dead")
		writeDoc(t, h.files, filepath.Join(h.work, "src", "absent.go")+"\n")

		h.expect("missing source file", 2, "", nil)
	})

	t.Run("single configuration run", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, checker, `//deadcode:ignore reason="test seam"`)
		// TAGS="" overrides the matrix with one untagged configuration, named
		// no-tags by the script's configuration_name.
		h.writeReport("no-tags", h.deadLine, "Dead")

		h.expect("single configuration run", 0, "", map[string]string{"TAGS": ""})
	})

	t.Run("missing configuration payload", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, checker, `//deadcode:ignore reason="test seam"`)
		h.writeReport(configBaseline, h.deadLine, "Dead")

		h.expect("missing configuration payload", 2, "missing fixture", nil)
	})

	t.Run("package-scoped run skips staleness", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, checker, `//deadcode:ignore reason="test seam"`)
		h.writeEmptyReport(configBaseline)
		h.writeEmptyReport(configIntegration)
		h.writeEmptyReport(configMSB)
		h.writeEmptyReport(configIntegrationMSB)

		h.expect(
			"package-scoped run skips staleness",
			0,
			"skipping the stale-marker pass",
			map[string]string{"PKG": "./cmd/..."},
		)
	})

	t.Run("finding under test/ is ignored", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, checker, "")
		h.writeAllConfigurationsUnder("test/msb/driver/spec.go", h.deadLine, "Dead")

		h.expect("finding under test/ is ignored", 0, "", nil)
	})

	t.Run("marker under test/ is not scanned", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, checker, "")
		h.writeAllConfigurationsUnder("test/msb/driver/spec.go", h.deadLine, "Dead")
		writeDoc(t, h.files, "test/msb/driver/absent.go\n")

		h.expect("marker under test/ is not scanned", 0, "", nil)
	})

	t.Run("supplied checker is executed", func(t *testing.T) {
		t.Parallel()
		h := newDeadcodeHarness(t, checker, "")
		h.writeAllConfigurations(h.deadLine, "Dead")
		stub := filepath.Join(t.TempDir(), "stub-checker")
		if err := os.WriteFile(stub, []byte("#!/usr/bin/env bash\nexit 3\n"), 0o755); err != nil {
			t.Fatalf("write stub checker: %v", err)
		}

		h.expect("supplied checker is executed", 3, "", map[string]string{"DEADCODE_CHECKER": stub})
	})
}

// buildDeadcodeChecker builds ci/deadcodecheck into t's temp dir and returns the
// binary path so every case in this TestDeadcode invocation can pass it through
// DEADCODE_CHECKER. It is called once per invocation, so the build is amortised
// across the invocation's subtests while still being rebuilt under -count>1.
func buildDeadcodeChecker(t *testing.T, root string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "deadcodecheck")
	build := exec.Command("go", "build", "-o", path, "./ci/deadcodecheck")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build deadcodecheck: %v\n%s", err, out)
	}
	return path
}

// deadcodeHarness is one fixture: a work dir holding a source file, its report
// directory, and the file list ci/check-deadcode.sh reads, mirroring the bash
// harness's new_fixture.
type deadcodeHarness struct {
	t        *testing.T
	checker  string
	work     string
	source   string
	reports  string
	files    string
	deadLine int
}

// newDeadcodeHarness creates the source tree every case starts from: one
// function Dead, either bare or documented by the given //deadcode:ignore line.
func newDeadcodeHarness(t *testing.T, checker, marker string) *deadcodeHarness {
	t.Helper()
	work := t.TempDir()
	source := filepath.Join(work, "src", "a.go")
	reports := filepath.Join(work, "reports")
	files := filepath.Join(work, "files.txt")
	if err := os.MkdirAll(filepath.Dir(source), 0o750); err != nil {
		t.Fatalf("create source dir: %v", err)
	}
	if err := os.MkdirAll(reports, 0o750); err != nil {
		t.Fatalf("create reports dir: %v", err)
	}

	h := &deadcodeHarness{t: t, checker: checker, work: work, source: source, reports: reports, files: files}
	sourceContent := "package main\n\nfunc Dead() {}\n"
	h.deadLine = 3
	if marker != "" {
		sourceContent = fmt.Sprintf("package main\n\n%s\nfunc Dead() {}\n", marker)
		h.deadLine = 4
	}
	writeDoc(t, source, sourceContent)
	writeDoc(t, files, source+"\n")
	return h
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
func (h *deadcodeHarness) writeReport(configuration string, line int, function string) {
	h.t.Helper()
	h.writeReportFor(configuration, h.source, line, function)
}

// writeReportFor writes the report payload for one build-tag configuration,
// naming an explicit source file so a case can report a path that is
// module-relative rather than the harness's own temp file.
func (h *deadcodeHarness) writeReportFor(configuration, file string, line int, function string) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.reports, configuration+".json"), []deadcodeReportPackage{{
		Name: "p",
		Path: "example.com/p",
		Funcs: []deadcodeReportFunc{{
			Name:     function,
			Position: deadcodeReportPosition{File: file, Line: line, Col: 6},
		}},
	}})
}

// writeEmptyReport writes a clean report for one build-tag configuration.
func (h *deadcodeHarness) writeEmptyReport(configuration string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.reports, configuration+".json"), "[]\n")
}

// writeAllConfigurations writes a finding for every build-tag configuration.
func (h *deadcodeHarness) writeAllConfigurations(line int, function string) {
	h.t.Helper()
	h.writeReport(configBaseline, line, function)
	h.writeReport(configIntegration, line, function)
	h.writeReport(configMSB, line, function)
	h.writeReport(configIntegrationMSB, line, function)
}

// writeAllConfigurationsUnder writes a finding for every build-tag
// configuration, naming file as the finding's module-relative source path.
func (h *deadcodeHarness) writeAllConfigurationsUnder(file string, line int, function string) {
	h.t.Helper()
	h.writeReportFor(configBaseline, file, line, function)
	h.writeReportFor(configIntegration, file, line, function)
	h.writeReportFor(configMSB, file, line, function)
	h.writeReportFor(configIntegrationMSB, file, line, function)
}

// run drives ci/check-deadcode.sh with the fixture environment plus overrides.
func (h *deadcodeHarness) run(overrides map[string]string) ScriptResult {
	h.t.Helper()
	env := map[string]string{
		"DEADCODE_VERSION":     "fixture",
		"DEADCODE_FIXTURE_DIR": h.reports,
		"DEADCODE_FILES":       h.files,
		"DEADCODE_CHECKER":     h.checker,
	}
	maps.Copy(env, overrides)
	root := repositoryRoot(h.t)
	return RunScript(h.t, root, env, filepath.Join(root, "ci", "check-deadcode.sh"))
}

// expect runs the gate and asserts its exit status and a combined
// stdout+stderr substring, the bash harness's expect.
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
