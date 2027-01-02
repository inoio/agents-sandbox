package scripts

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// classifyChangesLargeCount is the number of paths the fixture writes into
// each large list. At this count the code-only list is ~123 KiB, well past the
// 64 KiB Linux pipe capacity the old inline pipeline died on, so the
// regression case is exercised.
const classifyChangesLargeCount = 4000

// classifyChangesFixture writes a changed-file list in the test's temp dir and
// returns its path.
func classifyChangesFixture(tb testing.TB, name, content string) string {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		tb.Fatalf("write fixture %s: %v", path, err)
	}
	return path
}

// classifyChangesNumbered builds the `seq 1 count | sed 's#^#prefix#'`-style
// list the bash harness used: classifyChangesLargeCount lines, each prefix
// followed by a 1-based index and the suffix.
func classifyChangesNumbered(prefix, suffix string) string {
	var builder strings.Builder
	for i := 1; i <= classifyChangesLargeCount; i++ {
		fmt.Fprintf(&builder, "%s%d%s\n", prefix, i, suffix)
	}
	return builder.String()
}

// runClassifyChanges runs `devtool classify-changes` over a changed-file list,
// returning its captured result.
func runClassifyChanges(tb testing.TB, listPath string) ScriptResult {
	tb.Helper()
	return RunDevtool(tb, tb.TempDir(), nil, "classify-changes", listPath)
}

// assertClassifyChanges asserts the classifier exited 0 and printed exactly the
// wanted `code=`/`exec=`/`harness=`/`image=` quadruple.
func assertClassifyChanges(t *testing.T, result ScriptResult, wantCode, wantExec, wantHarness, wantImage bool) {
	t.Helper()
	want := fmt.Sprintf("code=%t\nexec=%t\nharness=%t\nimage=%t\n", wantCode, wantExec, wantHarness, wantImage)
	assertStatus(t, result, 0)
	if result.Stdout != want {
		t.Errorf("stdout = %q, want %q\nstderr:\n%s", result.Stdout, want, result.Stderr)
	}
}

// TestClassifyChanges ports every case of the bash harness
// ci/test-check-classify-changes.sh through the devtool command, asserting the
// same exit codes and stdout/stderr substrings.
//
// The large code-only case is the regression guard: the old inline
// `printf ... | grep -q` classification failed open on a list larger than the
// ~64 KiB pipe buffer, silently skipping every required job.
func TestClassifyChanges(t *testing.T) {
	t.Parallel()
	t.Run("large code-only list", func(t *testing.T) {
		t.Parallel()
		content := classifyChangesNumbered("internal/sandbox/pkg/file_", ".go")
		if len(content) <= 65536 {
			t.Fatalf(
				"large-code fixture is %d bytes, want > 65536 (the regression case is not exercised)",
				len(content),
			)
		}
		list := classifyChangesFixture(t, "code-large.txt", content)

		assertClassifyChanges(t, runClassifyChanges(t, list), true, true, false, false)
	})

	t.Run("large docs-only list", func(t *testing.T) {
		t.Parallel()
		content := classifyChangesNumbered("docs/page_", ".md")
		list := classifyChangesFixture(t, "docs-large.txt", content)

		assertClassifyChanges(t, runClassifyChanges(t, list), false, true, false, false)
	})

	t.Run("large inert-only list", func(t *testing.T) {
		t.Parallel()
		content := classifyChangesNumbered("notes_", ".md")
		list := classifyChangesFixture(t, "inert-large.txt", content)

		assertClassifyChanges(t, runClassifyChanges(t, list), false, false, false, false)
	})

	t.Run("mixed code+docs list", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "mixed.txt", "src/main.go\ndocs/guide.md\n")

		assertClassifyChanges(t, runClassifyChanges(t, list), true, true, false, false)
	})

	t.Run("image-sensitive agent path", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "harness-agent.txt", "internal/agent/opencode2.go\n")

		assertClassifyChanges(t, runClassifyChanges(t, list), true, true, true, true)
	})

	t.Run("image-inert sdk pin", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "harness-gomod.txt", "go.mod\ngo.sum\n")

		assertClassifyChanges(t, runClassifyChanges(t, list), true, true, true, false)
	})

	t.Run("image-inert Makefile", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "image-inert-makefile.txt", "Makefile\n")

		assertClassifyChanges(t, runClassifyChanges(t, list), true, true, true, false)
	})

	t.Run("image-sensitive guest path", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "image-guest.txt", "internal/sandbox/guest/main.go\n")

		assertClassifyChanges(t, runClassifyChanges(t, list), true, true, false, true)
	})

	t.Run("harness-sensitive suite workflow", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "harness-workflow.txt", ".github/workflows/msb-suite.yml\n")

		assertClassifyChanges(t, runClassifyChanges(t, list), true, true, true, false)
	})

	t.Run("harness-sensitive provisioning path", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "harness-reprovision.txt", "internal/sandbox/reprovision/config_files.go\n")

		assertClassifyChanges(t, runClassifyChanges(t, list), true, true, true, false)
	})

	t.Run("harness-sensitive learn path", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "harness-learn.txt", "internal/sandbox/analyser/observation.go\n")

		assertClassifyChanges(t, runClassifyChanges(t, list), true, true, true, false)
	})

	t.Run("image-inert state path", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "harness-inert.txt", "internal/sandbox/state/state.go\n")

		assertClassifyChanges(t, runClassifyChanges(t, list), true, true, false, false)
	})

	t.Run("all-.operator-shared list", func(t *testing.T) {
		t.Parallel()
		content := classifyChangesNumbered(".operator-shared/note_", "")
		list := classifyChangesFixture(t, "shared.txt", content)

		assertClassifyChanges(t, runClassifyChanges(t, list), false, false, false, false)
	})

	t.Run("coderabbit config only", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "coderabbit.txt", ".coderabbit.yaml\n")

		assertClassifyChanges(t, runClassifyChanges(t, list), false, false, false, false)
	})

	t.Run("agents tooling only", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "agents.txt", ".agents/skills/maintain/agents/openai.yaml\n")

		assertClassifyChanges(t, runClassifyChanges(t, list), false, false, false, false)
	})

	t.Run("opencode config only", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "opencode.txt", "opencode.jsonc\n")

		assertClassifyChanges(t, runClassifyChanges(t, list), false, false, false, false)
	})

	t.Run("testutil is code", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "testutil.txt", "internal/testutil/testgit.go\n")

		assertClassifyChanges(t, runClassifyChanges(t, list), true, true, false, false)
	})

	t.Run("empty list", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "empty.txt", "")

		assertClassifyChanges(t, runClassifyChanges(t, list), false, false, false, false)
	})

	t.Run("interior blank line is code", func(t *testing.T) {
		t.Parallel()
		list := classifyChangesFixture(t, "interior-blank.txt", "README.md\n\nREADME.md\n")

		assertClassifyChanges(t, runClassifyChanges(t, list), true, true, false, false)
	})

	t.Run("missing file", func(t *testing.T) {
		t.Parallel()
		missing := filepath.Join(t.TempDir(), "does-not-exist.txt")
		result := runClassifyChanges(t, missing)

		assertStatus(t, result, 1)
		want := "classify-changes: cannot read changed-files list: " + missing + "\n"
		if result.Stderr != want {
			t.Errorf("stderr = %q, want %q", result.Stderr, want)
		}
		assertNotContains(t, "stdout", result.Stdout, "code=")
	})

	t.Run("usage errors", func(t *testing.T) {
		t.Parallel()
		for name, args := range map[string][]string{
			"no path":   {"classify-changes"},
			"two paths": {"classify-changes", "a.txt", "b.txt"},
		} {
			result := RunDevtool(t, t.TempDir(), nil, args...)
			assertStatus(t, result, 2)
			want := "classify-changes: usage: devtool classify-changes <changed-files-list>\n"
			if result.Stderr != want {
				t.Errorf("%s: stderr = %q, want %q", name, result.Stderr, want)
			}
			if result.Stdout != "" {
				t.Errorf("%s: stdout = %q, want empty", name, result.Stdout)
			}
		}
	})

	t.Run("help", func(t *testing.T) {
		t.Parallel()
		result := RunDevtool(t, t.TempDir(), nil, "classify-changes", "--help")
		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "devtool classify-changes")
	})
}

// ciProcessInputs returns the files the KVM-only msb suite reads without
// compiling them: the host-side scripts its make targets execute, and the
// embedded image scripts the launcher copies into the VM at setup. A change to
// any of them can break a real harness start while touching no Go package.
func ciProcessInputs(tb testing.TB) []string {
	tb.Helper()
	root := repositoryRoot(tb)

	const embeddedImageData = "internal/sandbox/image/data"
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(embeddedImageData)))
	if err != nil {
		tb.Fatalf("list %s: %v", embeddedImageData, err)
	}
	inputs := []string{"Makefile", "scripts/with-run-lock.sh"}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		inputs = append(inputs, embeddedImageData+"/"+entry.Name())
	}
	return inputs
}

// TestClassifyChangesHarnessProcessInputs pins that the `harness` output covers
// everything the msb suite executes or links outside the launcher's own run
// path and the SDK adapter: the make targets that drive both suites, the run
// lock those targets take, and the image scripts the launcher embeds and copies
// into the VM.
func TestClassifyChangesHarnessProcessInputs(t *testing.T) {
	t.Parallel()
	for _, name := range ciProcessInputs(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			list := classifyChangesFixture(t, "harness-process-input.txt", name+"\n")

			wantImage := strings.HasPrefix(name, "internal/sandbox/image/data/")
			assertClassifyChanges(t, runClassifyChanges(t, list), true, true, true, wantImage)
		})
	}
}

// ciSuitePackages maps each package the msb suites need beyond the launcher's
// run path and the SDK adapter to the file whose `msb`-tagged test calls into
// it (empty when the package is reached through an intermediate package rather
// than called directly). The field is the package's justification, so a
// package that leaves the suite is caught instead of silently widening the KVM
// gate.
//
// The set is the module's own packages in the test binary's dependency closure,
// not of `internal/sandbox/`: state/, volume/, and pruning are reachable there
// but covered by the default suite.
func ciSuitePackages() map[string]string {
	return map[string]string{
		"internal/configpaths":      "internal/sandbox/msb/msb.go",
		"internal/git":              "test/msb/driver/images.go",
		"internal/hostlock":         "test/msb/driver/root.go",
		"internal/sandbox/docker":   "test/msb/driver/launcher.go",
		"internal/sandbox/naming":   "test/msb/driver/images.go",
		"internal/sandbox/options":  "test/msb/driver/slotpool.go",
		"internal/sandbox/pressure": "",
		"internal/sandbox/runtime":  "",
		"internal/sysinfo":          "test/msb/driver/root.go",
	}
}

// ciSuitePackageFiles returns a representative source path in each package of
// the suite's dependency set.
func ciSuitePackageFiles(tb testing.TB) []string {
	tb.Helper()
	root := repositoryRoot(tb)
	var files []string
	for pkg := range ciSuitePackages() {
		matches, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pkg), "*.go"))
		if err != nil {
			tb.Fatalf("list %s: %v", pkg, err)
		}
		if len(matches) == 0 {
			tb.Fatalf("package %s has no Go files", pkg)
		}
		files = append(files, pkg+"/"+filepath.Base(matches[0]))
	}
	return files
}

// TestClassifyChangesHarnessSuitePackages pins that a change to a package the
// msb suites link and execute starts those suites.
func TestClassifyChangesHarnessSuitePackages(t *testing.T) {
	t.Parallel()
	for _, name := range ciSuitePackageFiles(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			list := classifyChangesFixture(t, "harness-suite-package.txt", name+"\n")

			assertClassifyChanges(t, runClassifyChanges(t, list), true, true, true, false)
		})
	}
}

// TestClassifyChangesHarnessSuitePackagesAreLinked keeps the suite package set
// derived from what the msb targets actually build: every listed package must
// stay in the dependency closure of the `msb`-tagged test binaries, and the
// field that justifies an entry must still call into it. A package that leaves
// the closure is over-triggering the KVM gate; a field that no longer calls the
// package means the reason is stale.
func TestClassifyChangesHarnessSuitePackagesAreLinked(t *testing.T) {
	t.Parallel()
	root := repositoryRoot(t)
	const module = "github.com/inoio/agents-sandbox/"

	command := exec.CommandContext(t.Context(), "go", "list", "-deps", "-test", "-tags", "msb",
		"./test/msb/startup/...", "./internal/sandbox/msb/...")
	command.Dir = root
	command.Env = append(os.Environ(), "CGO_ENABLED=1") //testenv:allow the msb tests link the embedded FFI through cgo
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, output)
	}
	linked := make(map[string]bool)
	for line := range strings.SplitSeq(string(output), "\n") {
		// A test-only dependency is annotated `pkg [pkg.test]`.
		name, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		linked[strings.TrimPrefix(name, module)] = true
	}

	packages := ciSuitePackages()
	for pkg, field := range packages {
		if !linked[pkg] {
			t.Errorf(
				"%s is in the harness set but not linked by the msb test binaries; drop it or move its reason",
				pkg,
			)
		}
		if field == "" {
			continue
		}
		source, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(field)))
		if err != nil {
			t.Errorf("read %s: %v", field, err)
			continue
		}
		name := path.Base(pkg)
		if !strings.Contains(string(source), `"`+module+pkg+`"`) ||
			!strings.Contains(string(source), name+".") {
			t.Errorf("%s no longer imports and calls %s; the harness-set reason is stale", field, pkg)
		}
	}
}

// TestClassifyChangesHarnessExclusions pins the intended negative cases of the
// harness output. State and volume changes are covered by the default suite, so
// they run code checks but not the KVM-only suite; documentation and brain
// changes are inert for both.
func TestClassifyChangesHarnessExclusions(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		path     string
		wantCode bool
		wantExec bool
	}{
		{path: "internal/sandbox/state/state.go", wantCode: true, wantExec: true},
		{path: "internal/sandbox/volume/commit.go", wantCode: true, wantExec: true},
		{path: "docs/configuration/networking.md", wantCode: false, wantExec: true},
		{path: "README.md", wantCode: false, wantExec: false},
		{path: ".operator-shared/specs/ci/ci-pipeline.md", wantCode: false, wantExec: false},
	}
	for _, testCase := range testCases {
		t.Run(testCase.path, func(t *testing.T) {
			t.Parallel()
			list := classifyChangesFixture(t, "harness-exclusion.txt", testCase.path+"\n")

			assertClassifyChanges(t, runClassifyChanges(t, list), testCase.wantCode, testCase.wantExec, false, false)
		})
	}
}
