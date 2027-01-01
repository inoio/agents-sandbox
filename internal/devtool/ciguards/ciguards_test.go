package ciguards

import (
	"slices"
	"testing"
)

func TestWorkflowJobs(t *testing.T) {
	t.Parallel()
	content := "on:\n  push:\n\njobs:\n  lint:\n    needs: [changes]\n# comment\n    timeout-minutes: 5\n  test:\n    runs-on: ubuntu-latest\npermissions:\n  contents: read\n"
	jobs := parseWorkflowJobs(content)
	if !slices.Equal(jobs.names(), []string{"lint", "test"}) {
		t.Fatalf("job names = %q", jobs.names())
	}
	if got := jobs.block("lint"); got != "    needs: [changes]\n# comment\n    timeout-minutes: 5\n" {
		t.Fatalf("lint block = %q", got)
	}
	if got := jobs.block("missing"); got != "" {
		t.Fatalf("missing block = %q, want empty", got)
	}
}
