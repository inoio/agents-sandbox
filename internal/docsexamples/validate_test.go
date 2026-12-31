package docsexamples

import (
	"path/filepath"
	"strings"
	"testing"
)

func checkFixture(t *testing.T, files map[string]string) []Violation {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		writeFixture(t, root, rel, content)
	}
	violations, err := Check(root)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	return violations
}

func requireSingleViolation(t *testing.T, violations []Violation) Violation {
	t.Helper()
	if len(violations) != 1 {
		t.Fatalf("Check() violations = %v, want one", violations)
	}
	return violations[0]
}

func TestCheckValidatesEachSchema(t *testing.T) {
	violations := checkFixture(t, map[string]string{
		"docs/configuration/networking.md": "<!-- doc-example: config -->\n```yaml\n" +
			"ports:\n  - \"3000\"\n```\n\n" +
			"<!-- doc-example: secret -->\n```yaml\n" +
			"GITHUB_TOKEN:\n  value: secret-value\n```\n\n" +
			"<!-- doc-example: yaml -->\n```yaml\nanything: [1, 2]\n```\n",
	})
	if len(violations) != 0 {
		t.Fatalf("Check() violations = %v, want none", violations)
	}
}

func TestCheckRejectsUnquotedPublishedPortsExample(t *testing.T) {
	violations := checkFixture(t, map[string]string{
		"docs/configuration/networking.md": "<!-- doc-example: config -->\n```yaml\nports:\n  - 3000\n```\n",
	})
	violation := requireSingleViolation(t, violations)
	if violation.Path != "docs/configuration/networking.md" || violation.Line != 2 {
		t.Errorf("violation location = %s:%d, want docs/configuration/networking.md:2", violation.Path, violation.Line)
	}
	if !strings.Contains(violation.Message, "config example:") {
		t.Errorf("violation Message = %q, want config example prefix", violation.Message)
	}
	if !strings.Contains(violation.Message, "launcher config ports") {
		t.Errorf("violation Message = %q, want launcher config ports error", violation.Message)
	}
}

func TestCheckRejectsInvalidConfigAfterIndentedShellFence(t *testing.T) {
	violations := checkFixture(t, map[string]string{
		"docs/configuration/networking.md": "  ```sh\n  echo hi\n```\n" +
			"<!-- doc-example: config -->\n```yaml\nports: [3000]\n```\n",
	})
	violation := requireSingleViolation(t, violations)
	if violation.Path != "docs/configuration/networking.md" || violation.Line != 5 {
		t.Errorf("violation location = %s:%d, want docs/configuration/networking.md:5", violation.Path, violation.Line)
	}
	if !strings.Contains(violation.Message, "config example:") {
		t.Errorf("violation Message = %q, want config example prefix", violation.Message)
	}
}

func TestCheckRejectsInvalidLauncherConfigValue(t *testing.T) {
	violations := checkFixture(t, map[string]string{
		"docs/file.md": "<!-- doc-example: config -->\n```yaml\nnetwork:\n  intercept-tls: sometimes\n```\n",
	})
	violation := requireSingleViolation(t, violations)
	if !strings.Contains(violation.Message, "launcher config network.intercept-tls") {
		t.Errorf("violation Message = %q, want launcher config network.intercept-tls error", violation.Message)
	}
}

func TestCheckSecretSchemaMatchesProductionLoading(t *testing.T) {
	t.Run("hostless secret accepted", func(t *testing.T) {
		violations := checkFixture(t, map[string]string{
			"docs/secrets.md": "<!-- doc-example: secret -->\n```yaml\nAPI_TOKEN:\n  value: token-value\n```\n",
		})
		if len(violations) != 0 {
			t.Fatalf("Check() violations = %v, want none", violations)
		}
	})

	t.Run("malformed secret rejected without echoing values", func(t *testing.T) {
		violations := checkFixture(t, map[string]string{
			"docs/secrets.md": "<!-- doc-example: secret -->\n```yaml\n" +
				"API_TOKEN:\n  value: [secret-value\n```\n",
		})
		violation := requireSingleViolation(t, violations)
		if !strings.Contains(violation.Message, "secret example:") {
			t.Errorf("violation Message = %q, want secret example prefix", violation.Message)
		}
		if strings.Contains(violation.Message, "secret-value") {
			t.Errorf("violation Message = %q, must not echo secret values", violation.Message)
		}
	})

	t.Run("duplicate secret key rejected without echoing values", func(t *testing.T) {
		violations := checkFixture(t, map[string]string{
			"docs/secrets.md": "<!-- doc-example: secret -->\n```yaml\n" +
				"API_TOKEN:\n  value: secret-value\nAPI_TOKEN:\n  value: other-secret-value\n```\n",
		})
		violation := requireSingleViolation(t, violations)
		if !strings.Contains(violation.Message, "secret example:") {
			t.Errorf("violation Message = %q, want secret example prefix", violation.Message)
		}
		if strings.Contains(violation.Message, "secret-value") ||
			strings.Contains(violation.Message, "other-secret-value") {
			t.Errorf("violation Message = %q, must not echo secret values", violation.Message)
		}
	})
}

func TestCheckYAMLSchemaIsSyntaxOnly(t *testing.T) {
	t.Run("mapping passes", func(t *testing.T) {
		violations := checkFixture(t, map[string]string{
			"docs/file.md": "<!-- doc-example: yaml -->\n```yaml\nanything: [1, 2]\nports: [3000]\n```\n",
		})
		if len(violations) != 0 {
			t.Fatalf("Check() violations = %v, want none", violations)
		}
	})

	t.Run("top-level sequence passes", func(t *testing.T) {
		violations := checkFixture(t, map[string]string{
			"docs/file.md": "<!-- doc-example: yaml -->\n```yaml\n- ports\n- 3000\n```\n",
		})
		if len(violations) != 0 {
			t.Fatalf("Check() violations = %v, want none", violations)
		}
	})

	t.Run("top-level scalar passes", func(t *testing.T) {
		violations := checkFixture(t, map[string]string{
			"docs/file.md": "<!-- doc-example: yaml -->\n```yaml\njust a string\n```\n",
		})
		if len(violations) != 0 {
			t.Fatalf("Check() violations = %v, want none", violations)
		}
	})

	t.Run("multi-document passes", func(t *testing.T) {
		violations := checkFixture(t, map[string]string{
			"docs/file.md": "<!-- doc-example: yaml -->\n```yaml\nfirst: 1\n---\nsecond: [2, 3]\n```\n",
		})
		if len(violations) != 0 {
			t.Fatalf("Check() violations = %v, want none", violations)
		}
	})

	t.Run("malformed later document fails", func(t *testing.T) {
		violations := checkFixture(t, map[string]string{
			"docs/file.md": "<!-- doc-example: yaml -->\n```yaml\nkey: value\n---\nbroken: [\n```\n",
		})
		violation := requireSingleViolation(t, violations)
		if !strings.Contains(violation.Message, "yaml example:") {
			t.Errorf("violation Message = %q, want yaml example prefix", violation.Message)
		}
	})

	t.Run("malformed yaml fails", func(t *testing.T) {
		violations := checkFixture(t, map[string]string{
			"docs/file.md": "<!-- doc-example: yaml -->\n```yaml\nanything: [1, 2\n```\n",
		})
		violation := requireSingleViolation(t, violations)
		if !strings.Contains(violation.Message, "yaml example:") {
			t.Errorf("violation Message = %q, want yaml example prefix", violation.Message)
		}
	})
}

func TestCheckRejectsInvalidExampleAfterIndentedBackticks(t *testing.T) {
	violations := checkFixture(t, map[string]string{
		"docs/page.md": "<!-- doc-example: yaml -->\n" +
			"```yaml\n" +
			"message: |\n" +
			"    ```\n" +
			"```\n\n" +
			"<!-- doc-example: yaml -->\n" +
			"```yaml\n" +
			"ports: [3000\n" +
			"```\n",
	})
	violation := requireSingleViolation(t, violations)
	if violation.Line != 8 {
		t.Errorf("violation Line = %d, want 8", violation.Line)
	}
	if !strings.Contains(violation.Message, "yaml example:") {
		t.Errorf("violation Message = %q, want yaml example prefix", violation.Message)
	}
}

func TestCheckIgnoresLauncherEnvironment(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_PORTS", "bad")
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROFILE", "not-a-profile")
	t.Setenv("AGENTS_SANDBOX_CPUS", "not-a-number")
	t.Setenv("AGENTS_SANDBOX_MEMORY", "bogus")

	t.Run("valid config passes", func(t *testing.T) {
		violations := checkFixture(t, map[string]string{
			"docs/file.md": "<!-- doc-example: config -->\n```yaml\nports:\n  - \"3000\"\n```\n",
		})
		if len(violations) != 0 {
			t.Fatalf("Check() violations = %v, want none", violations)
		}
	})

	t.Run("bare 3000 config fails", func(t *testing.T) {
		violations := checkFixture(t, map[string]string{
			"docs/file.md": "<!-- doc-example: config -->\n```yaml\nports:\n  - 3000\n```\n",
		})
		violation := requireSingleViolation(t, violations)
		if !strings.Contains(violation.Message, "launcher config ports") {
			t.Errorf("violation Message = %q, want launcher config ports error", violation.Message)
		}
	})
}

func TestCheckReportsExtractError(t *testing.T) {
	t.Run("missing root", func(t *testing.T) {
		if _, err := Check(filepath.Join(t.TempDir(), "missing")); err == nil {
			t.Fatal("Check() error = nil, want extract error")
		}
	})

	t.Run("root is a file", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "not-a-directory.md", "# Page\n")
		if _, err := Check(filepath.Join(root, "not-a-directory.md")); err == nil {
			t.Fatal("Check() error = nil, want extract error")
		}
	})
}

func TestCheckOrdersSamePathViolationsByLine(t *testing.T) {
	violations := checkFixture(t, map[string]string{
		"docs/page.md": "```yaml\nfirst: true\n```\n\n```yaml\nsecond: true\n```\n",
	})
	if len(violations) != 2 {
		t.Fatalf("Check() violations = %v, want two", violations)
	}
	if violations[0].Line != 1 || violations[1].Line != 5 {
		t.Errorf("violation lines = %d, %d, want 1 then 5", violations[0].Line, violations[1].Line)
	}
}

func TestCheckReportsAllViolationsInOrder(t *testing.T) {
	violations := checkFixture(t, map[string]string{
		"docs/zeta.md": "<!-- doc-example: config -->\n```yaml\nports:\n  - 3000\n```\n",
		"docs/alpha.md": "<!-- doc-example: secret -->\n```yaml\n" +
			"API_TOKEN:\n  value: [secret-value\n```\n",
	})
	if len(violations) != 2 {
		t.Fatalf("Check() violations = %v, want two", violations)
	}
	if violations[0].Path != "docs/alpha.md" || violations[1].Path != "docs/zeta.md" {
		t.Errorf("violation paths = %q, %q, want docs/alpha.md then docs/zeta.md",
			violations[0].Path, violations[1].Path)
	}
}
