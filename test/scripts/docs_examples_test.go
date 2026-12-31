package scripts

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	docsExamplesRootReadme = "# Root\n\n" +
		"<!-- doc-example: yaml -->\n```yaml\nexample: true\n```\n"
	docsExamplesValidNetworking = "# Networking\n\n" +
		"<!-- doc-example: config -->\n```yaml\nports:\n  - \"3000\"\n```\n"
	docsExamplesValidSecret = "# Secrets\n\n" +
		"<!-- doc-example: secret -->\n```yaml\nGITHUB_TOKEN:\n  value: secret-value\n```\n"
	docsExamplesUnquotedNetworking = "# Networking\n\n" +
		"<!-- doc-example: config -->\n```yaml\nports:\n  - 3000\n```\n"
)

// TestDocsExamples drives `devtool docs-examples` through RunDevtool on
// throwaway documentation trees, pinning the exit status, diagnostics, and
// environment isolation.
func TestDocsExamples(t *testing.T) {
	t.Parallel()

	t.Run("valid tree", func(t *testing.T) {
		t.Parallel()
		root := newDocsExamplesFixture(t)
		result := runDocsExamples(t, root, nil)
		requireDocsExamplesClean(t, result)
	})

	t.Run("unquoted config port", func(t *testing.T) {
		t.Parallel()
		root := newDocsExamplesFixture(t)
		writeDocsExamplesFixture(t, root, "docs/configuration/networking.md", docsExamplesUnquotedNetworking)
		result := runDocsExamples(t, root, nil)
		requireDocsExamplesViolation(t, result,
			"docs/configuration/networking.md:4: config example:",
			"launcher config ports",
		)
	})

	t.Run("missing marker names the fence line", func(t *testing.T) {
		t.Parallel()
		root := newDocsExamplesFixture(t)
		writeDocsExamplesFixture(t, root, "docs/configuration/missing.md",
			"# Missing\n\n```yaml\nexample: true\n```\n")
		result := runDocsExamples(t, root, nil)
		requireDocsExamplesViolation(t, result,
			"docs/configuration/missing.md:3: YAML example needs a <!-- doc-example: config|secret|yaml --> marker",
		)
	})

	t.Run("unknown marker names the fence line", func(t *testing.T) {
		t.Parallel()
		root := newDocsExamplesFixture(t)
		writeDocsExamplesFixture(t, root, "docs/configuration/unknown.md",
			"# Unknown\n\n<!-- doc-example: xml -->\n```yaml\nexample: true\n```\n")
		result := runDocsExamples(t, root, nil)
		requireDocsExamplesViolation(t, result,
			`docs/configuration/unknown.md:4: unknown doc-example marker "xml"`,
		)
	})

	t.Run("malformed yaml names the fence line", func(t *testing.T) {
		t.Parallel()
		root := newDocsExamplesFixture(t)
		writeDocsExamplesFixture(t, root, "docs/configuration/malformed.md",
			"# Malformed\n\n<!-- doc-example: yaml -->\n```yaml\nanything: [1, 2\n```\n")
		result := runDocsExamples(t, root, nil)
		requireDocsExamplesViolation(t, result,
			"docs/configuration/malformed.md:4: yaml example:",
		)
	})

	t.Run("malformed secret does not echo values", func(t *testing.T) {
		t.Parallel()
		root := newDocsExamplesFixture(t)
		writeDocsExamplesFixture(t, root, "docs/configuration/secrets.md",
			"# Secrets\n\n<!-- doc-example: secret -->\n```yaml\n"+
				"API_TOKEN:\n  value: [secret-value\n```\n")
		result := runDocsExamples(t, root, nil)
		requireDocsExamplesViolation(t, result,
			"docs/configuration/secrets.md:4: secret example:",
		)
		assertNotContains(t, "stdout", result.Stdout, "secret-value")
		assertNotContains(t, "stderr", result.Stderr, "secret-value")
	})

	t.Run("yaml schema is syntax only", func(t *testing.T) {
		t.Parallel()
		root := newDocsExamplesFixture(t)
		writeDocsExamplesFixture(t, root, "docs/configuration/ports.md",
			"# Ports\n\n<!-- doc-example: yaml -->\n```yaml\n- ports: [3000]\n```\n")
		result := runDocsExamples(t, root, nil)
		requireDocsExamplesClean(t, result)
	})

	t.Run("launcher environment does not change the verdict", func(t *testing.T) {
		t.Parallel()
		env := map[string]string{"AGENTS_SANDBOX_PORTS": "bad"}

		t.Run("valid tree stays clean", func(t *testing.T) {
			t.Parallel()
			root := newDocsExamplesFixture(t)
			result := runDocsExamples(t, root, env)
			requireDocsExamplesClean(t, result)
		})

		t.Run("unquoted config port still fails", func(t *testing.T) {
			t.Parallel()
			root := newDocsExamplesFixture(t)
			writeDocsExamplesFixture(t, root, "docs/configuration/networking.md", docsExamplesUnquotedNetworking)
			result := runDocsExamples(t, root, env)
			requireDocsExamplesViolation(t, result,
				"docs/configuration/networking.md:4: config example:",
				"launcher config ports",
			)
		})
	})

	t.Run("ignored docs trees are not checked", func(t *testing.T) {
		t.Parallel()
		root := newDocsExamplesFixture(t)
		ignored := "# Ignored\n\n```yaml\nanything: [1, 2\n```\n"
		for _, rel := range []string{
			"docs/superpowers/plans/plan.md",
			"docs/_site/generated/page.md",
			"docs/vendor/bundle/README.md",
		} {
			writeDocsExamplesFixture(t, root, rel, ignored)
		}
		result := runDocsExamples(t, root, nil)
		requireDocsExamplesClean(t, result)
	})
}

// TestDocsExamplesRealDocs keeps every fenced YAML example in the checked docs
// corpus marked and valid against its production loader. The corpus is read in
// this process so edits to an example invalidate the cached test result: the
// check itself runs devtool in a child process whose file opens are invisible.
func TestDocsExamplesRealDocs(t *testing.T) {
	root := repositoryRoot(t)
	readDocsExamplesCorpus(t, root)
	result := RunDevtool(t, root, nil, "docs-examples", root)
	assertStatus(t, result, 0)
	if !strings.Contains(result.Stdout, "docs-examples: ok") {
		t.Fatalf("stdout = %q, want docs-examples: ok", result.Stdout)
	}
}

// readDocsExamplesCorpus reads the Markdown files docsexamples checks:
// root-level *.md plus docs/**/*.md excluding docs/superpowers, docs/_site,
// and docs/vendor.
func readDocsExamplesCorpus(tb testing.TB, root string) []string {
	tb.Helper()
	var files []string
	entries, err := os.ReadDir(root)
	if err != nil {
		tb.Fatalf("read docs corpus root %s: %v", root, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() && entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".md") {
			files = append(files, filepath.Join(root, entry.Name()))
		}
	}
	docsDir := filepath.Join(root, "docs")
	if _, err := os.Stat(docsDir); err == nil {
		files = append(files, walkDocsExamplesMarkdown(tb, docsDir)...)
	} else if !errors.Is(err, fs.ErrNotExist) {
		tb.Fatalf("stat docs corpus %s: %v", docsDir, err)
	}
	for _, path := range files {
		if _, err := os.ReadFile(path); err != nil {
			tb.Fatalf("read docs corpus %s: %v", path, err)
		}
	}
	return files
}

func walkDocsExamplesMarkdown(tb testing.TB, docsDir string) []string {
	tb.Helper()
	var files []string
	walkErr := filepath.WalkDir(docsDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, relErr := filepath.Rel(docsDir, path)
		if relErr != nil {
			return relErr
		}
		if entry.IsDir() {
			switch filepath.ToSlash(relative) {
			case "superpowers", "_site", "vendor":
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".md") {
			files = append(files, path)
		}
		return nil
	})
	if walkErr != nil {
		tb.Fatalf("walk docs corpus %s: %v", docsDir, walkErr)
	}
	return files
}

func TestReadDocsExamplesCorpusMatchesCheckedFiles(t *testing.T) {
	t.Parallel()
	root := newDocsExamplesFixture(t)
	for _, rel := range []string{
		"docs/superpowers/plans/plan.md",
		"docs/_site/generated/page.md",
		"docs/vendor/bundle/README.md",
		"docs/configuration/diagram.svg",
	} {
		writeDocsExamplesFixture(t, root, rel, "ignored\n")
	}
	var got []string
	for _, path := range readDocsExamplesCorpus(t, root) {
		relative, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatalf("relative path for %s: %v", path, err)
		}
		got = append(got, filepath.ToSlash(relative))
	}
	want := []string{
		"README.md",
		"docs/configuration/networking.md",
		"docs/configuration/secrets.md",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("corpus = %v, want %v", got, want)
	}
}

// newDocsExamplesFixture builds a valid documentation tree with a root README
// and one good example per schema.
func newDocsExamplesFixture(tb testing.TB) string {
	tb.Helper()
	root := tb.TempDir()
	writeDocsExamplesFixture(tb, root, "README.md", docsExamplesRootReadme)
	writeDocsExamplesFixture(tb, root, "docs/configuration/networking.md", docsExamplesValidNetworking)
	writeDocsExamplesFixture(tb, root, "docs/configuration/secrets.md", docsExamplesValidSecret)
	return root
}

func writeDocsExamplesFixture(tb testing.TB, root, rel, content string) {
	tb.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		tb.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		tb.Fatalf("write %s: %v", path, err)
	}
}

func runDocsExamples(t *testing.T, root string, extraEnv map[string]string) ScriptResult {
	t.Helper()
	return RunDevtool(t, root, extraEnv, "docs-examples", root)
}

func requireDocsExamplesClean(t *testing.T, result ScriptResult) {
	t.Helper()
	assertStatus(t, result, 0)
	const wantStdout = "docs-examples: ok\n"
	if result.Stdout != wantStdout {
		t.Errorf("stdout = %q, want %q", result.Stdout, wantStdout)
	}
	if result.Stderr != "" {
		t.Errorf("stderr = %q, want empty", result.Stderr)
	}
}

func requireDocsExamplesViolation(t *testing.T, result ScriptResult, wants ...string) {
	t.Helper()
	assertStatus(t, result, 1)
	for _, want := range wants {
		assertContains(t, "stdout", result.Stdout, want)
	}
	const wantStderr = "docs-examples: 1 violation(s)\n"
	if result.Stderr != wantStderr {
		t.Errorf("stderr = %q, want %q", result.Stderr, wantStderr)
	}
}
