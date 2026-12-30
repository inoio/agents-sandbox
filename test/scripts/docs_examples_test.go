package scripts

import (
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
			"# Ports\n\n<!-- doc-example: yaml -->\n```yaml\nports: [3000]\n```\n")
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
// corpus marked and valid against its production loader.
func TestDocsExamplesRealDocs(t *testing.T) {
	result := RunDevtool(t, repositoryRoot(t), nil, "docs-examples")
	assertStatus(t, result, 0)
	if !strings.Contains(result.Stdout, "docs-examples: ok") {
		t.Fatalf("stdout = %q, want docs-examples: ok", result.Stdout)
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
