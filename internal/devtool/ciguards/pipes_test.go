package ciguards

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEarlyExitReaderPipePattern(t *testing.T) {
	t.Parallel()
	matches := []string{
		"ls | head -1",
		"ls |head",
		"git diff | grep -q foo",
		"git diff | grep -m1 foo",
		"git diff | grep -E -q foo",
		"git diff | LC_ALL=C grep -vqE foo",
		"git diff | command grep -q foo",
	}
	for _, line := range matches {
		if !earlyExitReaderPipePattern.MatchString(line) {
			t.Errorf("line %q did not match the early-exit pipe pattern", line)
		}
	}
	nonMatches := []string{
		"ls | headless -1",
		"ls |myhead -1",
		"git diff | grep -c foo",
		"git diff || grep -q foo",
		"grep -q foo /tmp/list",
	}
	for _, line := range nonMatches {
		if earlyExitReaderPipePattern.MatchString(line) {
			t.Errorf("line %q unexpectedly matched the early-exit pipe pattern", line)
		}
	}
}

type fixedListRunner struct {
	root string
	list string
}

func (r fixedListRunner) Run(_ context.Context, _ string, args ...string) (string, error) {
	if len(args) > 0 && args[0] == "rev-parse" {
		return r.root, nil
	}
	if len(args) > 0 && args[0] == "ls-files" {
		return r.list, nil
	}
	return "", nil
}

func (fixedListRunner) RunInput(context.Context, string, string, ...string) (string, error) {
	return "", nil
}

func TestRefuseEarlyExitReaderPipesSkipsEmptyEntries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	script := filepath.Join(root, "scripts", "sample.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o750); err != nil {
		t.Fatalf("create scripts dir: %v", err)
	}
	if err := os.WriteFile(script, []byte("#!/usr/bin/env bash\nls | head -1\n"), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}
	c := &checker{root: root, violations: nil}
	c.refuseEarlyExitReaderPipes(context.Background(), fixedListRunner{
		root: root,
		list: "\x00scripts/sample.sh\x00",
	})
	if len(c.violations) != 1 || !strings.Contains(c.violations[0], "scripts/sample.sh:2 pipes a producer") {
		t.Fatalf("violations = %q, want the sample.sh pipe finding", c.violations)
	}
}

func TestRefuseEarlyExitReaderPipesContinuesAfterUnreadableScript(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	script := filepath.Join(root, "scripts", "sample.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o750); err != nil {
		t.Fatalf("create scripts dir: %v", err)
	}
	if err := os.WriteFile(script, []byte("#!/usr/bin/env bash\nls | head -1\n"), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}
	c := &checker{root: root, violations: nil}
	c.refuseEarlyExitReaderPipes(context.Background(), fixedListRunner{
		root: root,
		list: "scripts/gone.sh\x00scripts/sample.sh\x00",
	})
	if len(c.violations) != 2 ||
		!strings.Contains(c.violations[0], "cannot read scripts/gone.sh") ||
		!strings.Contains(c.violations[1], "scripts/sample.sh:2 pipes a producer") {
		t.Fatalf("violations = %q, want the unreadable script and the sample.sh finding", c.violations)
	}
}

func TestRefuseEarlyExitReaderPipesContinuesAfterMarkedLine(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	script := filepath.Join(root, "scripts", "sample.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o750); err != nil {
		t.Fatalf("create scripts dir: %v", err)
	}
	if err := os.WriteFile(
		script,
		[]byte("#!/usr/bin/env bash\nnote='a | head -1' # pipe-guard: ok: example\nls | head -1\n"),
		0o600,
	); err != nil {
		t.Fatalf("write script: %v", err)
	}
	c := &checker{root: root, violations: nil}
	c.refuseEarlyExitReaderPipes(context.Background(), fixedListRunner{
		root: root,
		list: "scripts/sample.sh\x00",
	})
	if len(c.violations) != 1 || !strings.Contains(c.violations[0], "scripts/sample.sh:3 pipes a producer") {
		t.Fatalf("violations = %q, want the sample.sh:3 finding", c.violations)
	}
}
