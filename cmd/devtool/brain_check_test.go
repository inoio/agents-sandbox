package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func newBrainCheckCLIFixture(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "brain")
	for _, directory := range []string{
		filepath.Join(root, ".operator-shared", "index"),
		filepath.Join(root, ".operator-shared", "specs", "demo"),
		filepath.Join(root, ".operator-shared", "guides"),
		filepath.Join(root, ".operator-shared", "plans"),
	} {
		if err := os.MkdirAll(directory, 0o750); err != nil {
			t.Fatalf("create %s: %v", directory, err)
		}
	}
	writeBrainCheckCLIFile(t, filepath.Join(root, ".operator-shared", "operator.md"), "# Operator\n")
	writeBrainCheckCLIFile(t, filepath.Join(root, ".operator-shared", "catalog.md"),
		"# Catalog\n"+
			"- `specs/demo/`\n  - Description: Demo contracts.\n  - Read If: Working on the demo.\n"+
			"- `guides/demo.md`\n  - Description: Demo guide.\n  - Read If: Following the demo.\n"+
			"- `plans/demo-plan.md`\n  - Description: Demo plan.\n  - Read If: Executing the demo plan.\n")
	writeBrainCheckCLIFile(t, filepath.Join(root, ".operator-shared", "index", "index.md"),
		"---\ndescription: 'Demo index.'\nread_if: 'Navigating the demo.'\n---\n")
	writeBrainCheckCLIFile(t, filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
		"---\ndescription: 'Demo contract.'\nread_if: 'Working on the demo.'\n---\n")
	writeBrainCheckCLIFile(t, filepath.Join(root, ".operator-shared", "guides", "demo.md"), "# Demo guide\n")
	writeBrainCheckCLIFile(t, filepath.Join(root, ".operator-shared", "plans", "demo-plan.md"), "# Demo plan\n")
	return root
}

func writeBrainCheckCLIFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func brainCheckCLICatalogSize(t *testing.T, root string) int {
	t.Helper()
	info, err := os.Stat(filepath.Join(root, ".operator-shared", "catalog.md"))
	if err != nil {
		t.Fatalf("stat catalog: %v", err)
	}
	return int(info.Size())
}

func brainCheckCLICatalogSizeLine(t *testing.T, root string) string {
	t.Helper()
	return "brain-check: catalog.md is " + strconv.Itoa(brainCheckCLICatalogSize(t, root)) +
		" bytes (reported, not gated)\n"
}

func TestBrainCheckCommandClean(t *testing.T) {
	t.Parallel()
	root := newBrainCheckCLIFixture(t)
	var stdout, stderr bytes.Buffer
	status := runBrainCheck([]string{root}, &stdout, &stderr, envMap(), func() (string, error) {
		t.Fatal("working directory must not be consulted with a positional root")
		return "", nil
	})
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	wantStdout := brainCheckCLICatalogSizeLine(t, root) + "brain-check: ok\n"
	if stdout.String() != wantStdout {
		t.Fatalf("stdout = %q, want %q", stdout.String(), wantStdout)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestBrainCheckCommandOversizedCatalogIsReportedNotGated(t *testing.T) {
	t.Parallel()
	root := newBrainCheckCLIFixture(t)
	catalog := filepath.Join(root, ".operator-shared", "catalog.md")
	content := brainCheckCLIDoc(t, catalog) + strings.Repeat("padding beyond the old ceiling\n", 800)
	writeBrainCheckCLIFile(t, catalog, content)
	if size := brainCheckCLICatalogSize(t, root); size <= 22000 {
		t.Fatalf("fixture catalog size = %d, want over the old 22000-byte ceiling", size)
	}
	var stdout, stderr bytes.Buffer
	status := runBrainCheck([]string{root}, &stdout, &stderr, envMap(), nil)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	wantStdout := brainCheckCLICatalogSizeLine(t, root) + "brain-check: ok\n"
	if stdout.String() != wantStdout {
		t.Fatalf("stdout = %q, want %q", stdout.String(), wantStdout)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func brainCheckCLIDoc(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(content)
}

func TestBrainCheckCommandViolations(t *testing.T) {
	t.Parallel()
	root := newBrainCheckCLIFixture(t)
	for _, relative := range []string{
		filepath.Join(".operator-shared", "operator.md"),
		filepath.Join(".operator-shared", "index", "index.md"),
	} {
		if err := os.Remove(filepath.Join(root, relative)); err != nil {
			t.Fatal(err)
		}
	}
	var stdout, stderr bytes.Buffer
	status := runBrainCheck([]string{root}, &stdout, &stderr, envMap(), nil)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	wantStdout := "brain-check: index/index.md: missing injected file\n" +
		"brain-check: operator.md: missing injected file\n" +
		brainCheckCLICatalogSizeLine(t, root)
	if stdout.String() != wantStdout {
		t.Fatalf("stdout = %q, want %q", stdout.String(), wantStdout)
	}
	if stderr.String() != "brain-check: 2 violation(s)\n" {
		t.Fatalf("stderr = %q, want violation summary", stderr.String())
	}
}

func TestBrainCheckCommandMissingRootCatalog(t *testing.T) {
	t.Parallel()
	root := newBrainCheckCLIFixture(t)
	if err := os.Remove(filepath.Join(root, ".operator-shared", "catalog.md")); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	status := runBrainCheck([]string{root}, &stdout, &stderr, envMap(), nil)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if strings.Contains(stdout.String(), "catalog.md is ") {
		t.Fatalf("stdout = %q, must not report a missing catalog's size", stdout.String())
	}
	if !strings.Contains(stdout.String(), "catalog.md: missing root catalog\n") {
		t.Fatalf("stdout = %q, want missing root catalog violation", stdout.String())
	}
	if !strings.Contains(stdout.String(), "catalog.md: guides/demo.md: no catalog entry\n") {
		t.Fatalf("stdout = %q, want catalog coverage violations", stdout.String())
	}
	if stderr.String() != "brain-check: 4 violation(s)\n" {
		t.Fatalf("stderr = %q, want four violations", stderr.String())
	}
}

func TestBrainCheckCommandMissingBrain(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "absent")
	var stdout, stderr bytes.Buffer
	status := runBrainCheck([]string{root}, &stdout, &stderr, envMap(), nil)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	wantStdout := "brain-check: " + filepath.Join(root, ".operator-shared") + ": no such directory\n"
	if stdout.String() != wantStdout {
		t.Fatalf("stdout = %q, want %q", stdout.String(), wantStdout)
	}
	if stderr.String() != "brain-check: 1 violation(s)\n" {
		t.Fatalf("stderr = %q, want one violation", stderr.String())
	}
}

func TestBrainCheckCommandHelp(t *testing.T) {
	t.Parallel()
	for _, argument := range []string{"-h", "--help"} {
		var stdout, stderr bytes.Buffer
		status := runBrainCheck([]string{argument}, &stdout, &stderr, envMap(), func() (string, error) {
			t.Fatal("working directory must not be consulted for help")
			return "", nil
		})
		if status != 0 {
			t.Fatalf("%s status = %d, want 0", argument, status)
		}
		if !strings.Contains(stdout.String(), "devtool brain-check") ||
			!strings.Contains(stdout.String(), "Usage:") {
			t.Fatalf("%s stdout = %q", argument, stdout.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("%s stderr = %q, want empty", argument, stderr.String())
		}
	}
}

func TestBrainCheckCommandUsageErrors(t *testing.T) {
	t.Parallel()
	root := newBrainCheckCLIFixture(t)
	for _, testCase := range []struct {
		args []string
		want string
	}{
		{
			args: []string{root, root},
			want: "brain-check: unexpected argument: " + root + "\nusage: brain-check [ROOT]\n",
		},
		{
			args: []string{"-x"},
			want: "brain-check: unknown flag: -x\nusage: brain-check [ROOT]\n",
		},
		{
			args: []string{"--unknown"},
			want: "brain-check: unknown flag: --unknown\nusage: brain-check [ROOT]\n",
		},
		{
			args: []string{root, "-x"},
			want: "brain-check: unknown flag: -x\nusage: brain-check [ROOT]\n",
		},
		{
			args: []string{"--help", root},
			want: "brain-check: unknown flag: --help\nusage: brain-check [ROOT]\n",
		},
	} {
		var stdout, stderr bytes.Buffer
		status := runBrainCheck(testCase.args, &stdout, &stderr, envMap(), func() (string, error) {
			t.Fatal("working directory must not be consulted on usage errors")
			return "", nil
		})
		if status != 2 {
			t.Errorf("%v status = %d, want 2", testCase.args, status)
		}
		if stdout.Len() != 0 {
			t.Errorf("%v stdout = %q, want empty", testCase.args, stdout.String())
		}
		if stderr.String() != testCase.want {
			t.Errorf("%v stderr = %q, want %q", testCase.args, stderr.String(), testCase.want)
		}
	}
}

func TestBrainCheckCommandRunDispatch(t *testing.T) {
	t.Parallel()
	root := newBrainCheckCLIFixture(t)
	var stdout, stderr bytes.Buffer
	status := run([]string{"brain-check", root}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	wantStdout := brainCheckCLICatalogSizeLine(t, root) + "brain-check: ok\n"
	if stdout.String() != wantStdout {
		t.Fatalf("stdout = %q, want %q", stdout.String(), wantStdout)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestBrainCheckCommandRootResolution(t *testing.T) {
	t.Parallel()
	t.Run("environment root when no positional", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckCLIFixture(t)
		var stdout, stderr bytes.Buffer
		status := runBrainCheck(nil, &stdout, &stderr,
			envValues(map[string]string{"DEVTOOL_REPO_ROOT": root}),
			func() (string, error) {
				t.Fatal("working directory must not be consulted when DEVTOOL_REPO_ROOT is set")
				return "", nil
			})
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
	})

	t.Run("positional overrides environment", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckCLIFixture(t)
		var stdout, stderr bytes.Buffer
		status := runBrainCheck([]string{root}, &stdout, &stderr,
			envValues(map[string]string{"DEVTOOL_REPO_ROOT": filepath.Join(t.TempDir(), "absent")}),
			func() (string, error) {
				t.Fatal("working directory must not be consulted with a positional root")
				return "", nil
			})
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
	})

	t.Run("working directory fallback", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckCLIFixture(t)
		var stdout, stderr bytes.Buffer
		status := runBrainCheck(nil, &stdout, &stderr, envMap(), func() (string, error) {
			return root, nil
		})
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
	})

	t.Run("empty environment falls back to working directory", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckCLIFixture(t)
		var stdout, stderr bytes.Buffer
		status := runBrainCheck(nil, &stdout, &stderr,
			envValues(map[string]string{"DEVTOOL_REPO_ROOT": ""}),
			func() (string, error) { return root, nil })
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
	})

	t.Run("working directory error is a usage error", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		status := runBrainCheck(nil, &stdout, &stderr, envMap(), func() (string, error) {
			return "", errors.New("gone")
		})
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if !strings.Contains(stderr.String(), "cannot determine working directory") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})
}
