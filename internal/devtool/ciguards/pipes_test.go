package ciguards

import "testing"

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
