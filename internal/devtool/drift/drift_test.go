package drift

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

type fakeGitCall struct {
	ctx  context.Context
	repo string
	args []string
}

type fakeGitRunner struct {
	calls   []fakeGitCall
	handler func(repo string, args []string) (string, error)
}

func (r *fakeGitRunner) Run(ctx context.Context, repo string, args ...string) (string, error) {
	r.calls = append(r.calls, fakeGitCall{ctx: ctx, repo: repo, args: append([]string(nil), args...)})
	if r.handler == nil {
		panic("unexpected Run call")
	}
	return r.handler(repo, args)
}

func (r *fakeGitRunner) RunInput(context.Context, string, string, ...string) (string, error) {
	panic("unexpected RunInput call")
}

type scriptedResponse struct {
	output string
	err    error
}

func key(args ...string) string {
	return strings.Join(args, " ")
}

func scriptedRunner(t *testing.T, responses map[string]scriptedResponse) *fakeGitRunner {
	t.Helper()
	runner := &fakeGitRunner{handler: func(_ string, args []string) (string, error) {
		response, ok := responses[key(args...)]
		if !ok {
			t.Fatalf("unexpected git command: %v", args)
		}
		return response.output, response.err
	}}
	t.Cleanup(func() {
		for _, call := range runner.calls {
			if call.repo != "repo" {
				t.Errorf("git repo = %q, want repo", call.repo)
			}
		}
	})
	return runner
}

const (
	testBase      = "main"
	testMergeBase = "0123456789abcdef0123"
)

func fullResponses() map[string]scriptedResponse {
	return map[string]scriptedResponse{
		key("rev-parse", "--git-dir"):                            {output: ".git"},
		key("fetch", "--quiet", "origin"):                        {},
		key("rev-parse", "--verify", "--quiet", "main^{commit}"): {output: "abcdef0123456789"},
		key("merge-base", "main", "HEAD"):                        {output: testMergeBase},
		key("log", "--oneline", testMergeBase+"..main"): {
			output: "aaa upstream one\nbbb upstream two",
		},
		key("log", "--oneline", testMergeBase+"..HEAD"):                   {output: "ccc branch one"},
		key("diff", "--name-only", testMergeBase+"..main"):                {output: "zeta.go\nalpha.go"},
		key("diff", "--name-only", testMergeBase+"..HEAD"):                {output: "beta.go\nalpha.go"},
		key("log", "--oneline", testMergeBase+"..main", "--", "alpha.go"): {output: "aaa upstream one"},
	}
}

func runDrift(
	t *testing.T,
	runner *fakeGitRunner,
	options Options,
) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := Run(context.Background(), runner, options, &stdout, &stderr)
	return status, stdout.String(), stderr.String()
}

func TestRunProbeFailure(t *testing.T) {
	runner := scriptedRunner(t, map[string]scriptedResponse{
		key("rev-parse", "--git-dir"): {err: &proc.Error{Stderr: "fatal: not a git repository\n", ExitCode: 128}},
	})
	status, stdout, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	want := "upstream-drift: not a git repository: repo\n"
	if stderr != want {
		t.Fatalf("stderr = %q, want %q", stderr, want)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("calls = %v, want only the probe", commandLines(runner))
	}
}

func TestRunFetchSuccessAndNoFetch(t *testing.T) {
	t.Run("fetches by default", func(t *testing.T) {
		responses := fullResponses()
		delete(responses, key("fetch", "--quiet", "origin"))
		responses[key("fetch", "--quiet", "origin")] = scriptedResponse{}
		runner := scriptedRunner(t, responses)
		status, _, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
		if status != 0 || stderr != "" {
			t.Fatalf("status = %d stderr = %q, want 0 and empty", status, stderr)
		}
		want := [][]string{
			{"rev-parse", "--git-dir"},
			{"fetch", "--quiet", "origin"},
			{"rev-parse", "--verify", "--quiet", "main^{commit}"},
			{"merge-base", "main", "HEAD"},
			{"log", "--oneline", testMergeBase + "..main"},
			{"log", "--oneline", testMergeBase + "..HEAD"},
			{"diff", "--name-only", testMergeBase + "..main"},
			{"diff", "--name-only", testMergeBase + "..HEAD"},
			{"log", "--oneline", testMergeBase + "..main", "--", "alpha.go"},
		}
		assertCommands(t, runner, want)
	})

	t.Run("no fetch skips fetch", func(t *testing.T) {
		runner := scriptedRunner(t, fullResponses())
		status, _, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo", NoFetch: true})
		if status != 0 || stderr != "" {
			t.Fatalf("status = %d stderr = %q, want 0 and empty", status, stderr)
		}
		for _, call := range runner.calls {
			if len(call.args) > 0 && call.args[0] == "fetch" {
				t.Fatalf("fetch was called with --no-fetch: %v", commandLines(runner))
			}
		}
		if len(runner.calls) == 0 || runner.calls[0].args[0] != "rev-parse" {
			t.Fatalf("first command = %v, want probe", commandLines(runner))
		}
	})
}

func TestRunFetchFailure(t *testing.T) {
	t.Run("with captured stderr", func(t *testing.T) {
		runner := scriptedRunner(t, map[string]scriptedResponse{
			key("rev-parse", "--git-dir"): {output: ".git"},
			key("fetch", "--quiet", "origin"): {
				err: &proc.Error{Stderr: "fatal: no remote\n", ExitCode: 128},
			},
			key("rev-parse", "--verify", "--quiet", "main^{commit}"): {output: "unexpected"},
		})
		status, stdout, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
		want := "fatal: no remote\n" +
			"upstream-drift: git fetch origin failed (use --no-fetch to compare against local refs)\n"
		if stderr != want {
			t.Fatalf("stderr = %q, want %q", stderr, want)
		}
		if len(runner.calls) != 2 {
			t.Fatalf("calls = %v, want probe and fetch only", commandLines(runner))
		}
	})

	t.Run("without captured stderr", func(t *testing.T) {
		runner := scriptedRunner(t, map[string]scriptedResponse{
			key("rev-parse", "--git-dir"):     {output: ".git"},
			key("fetch", "--quiet", "origin"): {err: errors.New("plain failure")},
		})
		status, _, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "upstream-drift: git fetch origin failed (use --no-fetch to compare against local refs)\n"
		if stderr != want {
			t.Fatalf("stderr = %q, want %q", stderr, want)
		}
	})
}

func TestRunMissingBase(t *testing.T) {
	runner := scriptedRunner(t, map[string]scriptedResponse{
		key("rev-parse", "--git-dir"):     {output: ".git"},
		key("fetch", "--quiet", "origin"): {},
		key("rev-parse", "--verify", "--quiet", "main^{commit}"): {
			err: &proc.Error{Stderr: "fatal: Needed a single revision\n", ExitCode: 128},
		},
	})
	status, stdout, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	want := "upstream-drift: upstream ref not found: main\n"
	if stderr != want {
		t.Fatalf("stderr = %q, want %q, want stderr swallowed", stderr, want)
	}
	if len(runner.calls) != 3 {
		t.Fatalf("calls = %v, want probe, fetch, verify only", commandLines(runner))
	}
}

func TestRunMergeBaseFailures(t *testing.T) {
	baseResponses := func() map[string]scriptedResponse {
		return map[string]scriptedResponse{
			key("rev-parse", "--git-dir"):                            {output: ".git"},
			key("fetch", "--quiet", "origin"):                        {},
			key("rev-parse", "--verify", "--quiet", "main^{commit}"): {output: "abcdef0123456789"},
		}
	}

	t.Run("no merge-base exit one empty stderr", func(t *testing.T) {
		responses := baseResponses()
		responses[key("merge-base", "main", "HEAD")] = scriptedResponse{
			err: &proc.Error{ExitCode: 1},
		}
		runner := scriptedRunner(t, responses)
		status, stdout, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
		want := "upstream-drift: no merge-base between main and HEAD\n"
		if stderr != want {
			t.Fatalf("stderr = %q, want %q", stderr, want)
		}
	})

	t.Run("no merge-base empty output no error", func(t *testing.T) {
		responses := baseResponses()
		responses[key("merge-base", "main", "HEAD")] = scriptedResponse{}
		runner := scriptedRunner(t, responses)
		status, _, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "upstream-drift: no merge-base between main and HEAD\n"
		if stderr != want {
			t.Fatalf("stderr = %q, want %q", stderr, want)
		}
	})

	t.Run("exit one with stderr propagates", func(t *testing.T) {
		responses := baseResponses()
		responses[key("merge-base", "main", "HEAD")] = scriptedResponse{
			err: &proc.Error{Stderr: "fatal: ambiguous argument\n", ExitCode: 1},
		}
		runner := scriptedRunner(t, responses)
		status, _, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stderr != "fatal: ambiguous argument\n" {
			t.Fatalf("stderr = %q, want captured stderr", stderr)
		}
	})

	t.Run("other status propagates stderr and status", func(t *testing.T) {
		responses := baseResponses()
		responses[key("merge-base", "main", "HEAD")] = scriptedResponse{
			err: &proc.Error{Stderr: "fatal: bad object\n", ExitCode: 128},
		}
		runner := scriptedRunner(t, responses)
		status, _, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
		if status != 128 {
			t.Fatalf("status = %d, want 128", status)
		}
		if stderr != "fatal: bad object\n" {
			t.Fatalf("stderr = %q, want captured stderr", stderr)
		}
	})
	t.Run("plain runner error propagates", func(t *testing.T) {
		responses := baseResponses()
		responses[key("merge-base", "main", "HEAD")] = scriptedResponse{
			err: errors.New("exec: git: not found"),
		}
		runner := scriptedRunner(t, responses)
		status, stdout, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stdout != "" || stderr != "" {
			t.Fatalf("stdout = %q stderr = %q, want empty", stdout, stderr)
		}
	})
}

func TestRunMergeBaseNotClassifiedWhenNotExitOneOrOutputNotEmpty(t *testing.T) {
	baseResponses := func() map[string]scriptedResponse {
		return map[string]scriptedResponse{
			key("rev-parse", "--git-dir"):                            {output: ".git"},
			key("fetch", "--quiet", "origin"):                        {},
			key("rev-parse", "--verify", "--quiet", "main^{commit}"): {output: "abcdef0123456789"},
		}
	}

	t.Run("exit status other than one with empty stderr propagates", func(t *testing.T) {
		responses := baseResponses()
		responses[key("merge-base", "main", "HEAD")] = scriptedResponse{
			err: &proc.Error{ExitCode: 128},
		}
		runner := scriptedRunner(t, responses)
		status, stdout, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
		if status != 128 {
			t.Fatalf("status = %d, want 128", status)
		}
		if stdout != "" || stderr != "" {
			t.Fatalf("stdout = %q stderr = %q, want empty", stdout, stderr)
		}
	})

	t.Run("exit one with non-empty output propagates", func(t *testing.T) {
		responses := baseResponses()
		responses[key("merge-base", "main", "HEAD")] = scriptedResponse{
			output: "partial",
			err:    &proc.Error{ExitCode: 1},
		}
		runner := scriptedRunner(t, responses)
		status, stdout, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stdout != "" || stderr != "" {
			t.Fatalf("stdout = %q stderr = %q, want empty", stdout, stderr)
		}
	})

	t.Run("signaled exit one with empty stderr propagates", func(t *testing.T) {
		responses := baseResponses()
		responses[key("merge-base", "main", "HEAD")] = scriptedResponse{
			err: &proc.Error{ExitCode: 1, Signaled: true},
		}
		runner := scriptedRunner(t, responses)
		status, stdout, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stdout != "" || stderr != "" {
			t.Fatalf("stdout = %q stderr = %q, want empty", stdout, stderr)
		}
	})
}

func TestResolveMergeBaseSuccessStatus(t *testing.T) {
	runner := scriptedRunner(t, fullResponses())
	var stderr bytes.Buffer
	mergeBase, status, ok := resolveMergeBase(
		context.Background(),
		runner,
		Options{Base: testBase, Repo: "repo"},
		&stderr,
	)
	if !ok || status != 0 || mergeBase != testMergeBase || stderr.Len() != 0 {
		t.Fatalf(
			"resolveMergeBase = (%q, %d, %t), stderr %q; want (%q, 0, true), empty",
			mergeBase, status, ok, stderr.String(), testMergeBase,
		)
	}
}

func TestCollectReportDataSuccessStatus(t *testing.T) {
	runner := scriptedRunner(t, fullResponses())
	var stderr bytes.Buffer
	data, status, ok := collectReportData(
		context.Background(),
		runner,
		Options{Base: testBase, Repo: "repo"},
		testMergeBase,
		&stderr,
	)
	if !ok || status != 0 || data.mergeBase != testMergeBase || stderr.Len() != 0 {
		t.Fatalf(
			"collectReportData = (%q, %d, %t), stderr %q; want merge-base %q, 0, true",
			data.mergeBase, status, ok, stderr.String(), testMergeBase,
		)
	}
}

func TestRunFullReport(t *testing.T) {
	runner := scriptedRunner(t, fullResponses())
	status, stdout, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr = %q", status, stderr)
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want empty", stderr)
	}
	want := `upstream drift: base=main merge-base=0123456789ab
  upstream commits since merge-base: 2
  branch commits since merge-base:   1
  upstream files changed:            2
  branch files changed:              2
  files changed on both sides:       1

Likely conflict sites (changed on both sides):
  alpha.go

Upstream commits:
  aaa upstream one
  bbb upstream two

Upstream commits touching the overlap:
  aaa upstream one
`
	if stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
}

func TestRunSingleUpstreamCommitStillListsCommits(t *testing.T) {
	responses := fullResponses()
	responses[key("log", "--oneline", testMergeBase+"..main")] = scriptedResponse{output: "aaa upstream one"}
	runner := scriptedRunner(t, responses)
	status, stdout, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
	if status != 0 || stderr != "" {
		t.Fatalf("status = %d stderr = %q, want 0 and empty", status, stderr)
	}
	want := "\nUpstream commits:\n  aaa upstream one\n"
	if !strings.Contains(stdout, want) {
		t.Fatalf("stdout = %q, want upstream commit section %q", stdout, want)
	}
}

func TestRunOverlapPathsSortedAndPassedToOverlapLog(t *testing.T) {
	responses := fullResponses()
	responses[key("diff", "--name-only", testMergeBase+"..main")] = scriptedResponse{
		output: "zeta.go\nalpha.go\nmiddle.go",
	}
	responses[key("diff", "--name-only", testMergeBase+"..HEAD")] = scriptedResponse{
		output: "middle.go\nalpha.go\nother.go",
	}
	delete(responses, key("log", "--oneline", testMergeBase+"..main", "--", "alpha.go"))
	responses[key("log", "--oneline", testMergeBase+"..main", "--", "alpha.go", "middle.go")] = scriptedResponse{
		output: "aaa upstream one",
	}
	runner := scriptedRunner(t, responses)
	status, stdout, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
	if status != 0 || stderr != "" {
		t.Fatalf("status = %d stderr = %q, want 0 and empty", status, stderr)
	}
	wantPaths := "Likely conflict sites (changed on both sides):\n  alpha.go\n  middle.go\n"
	if !strings.Contains(stdout, wantPaths) {
		t.Fatalf("stdout = %q, want sorted overlap paths %q", stdout, wantPaths)
	}
	if !strings.Contains(stdout, "  files changed on both sides:       2\n") {
		t.Fatalf("stdout = %q, want overlap count 2", stdout)
	}
	last := runner.calls[len(runner.calls)-1]
	wantArgs := []string{"log", "--oneline", testMergeBase + "..main", "--", "alpha.go", "middle.go"}
	if diff := cmp.Diff(wantArgs, last.args); diff != "" {
		t.Fatalf("overlap log args mismatch (-want +got):\n%s", diff)
	}
}

func TestRunCleanRebase(t *testing.T) {
	responses := map[string]scriptedResponse{
		key("rev-parse", "--git-dir"):                            {output: ".git"},
		key("rev-parse", "--verify", "--quiet", "main^{commit}"): {output: "abcdef0123456789"},
		key("merge-base", "main", "HEAD"):                        {output: testMergeBase},
		key("log", "--oneline", testMergeBase+"..main"):          {},
		key("log", "--oneline", testMergeBase+"..HEAD"):          {},
		key("diff", "--name-only", testMergeBase+"..main"):       {},
		key("diff", "--name-only", testMergeBase+"..HEAD"):       {},
	}
	runner := scriptedRunner(t, responses)
	status, stdout, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo", NoFetch: true})
	if status != 0 || stderr != "" {
		t.Fatalf("status = %d stderr = %q, want 0 and empty", status, stderr)
	}
	want := `upstream drift: base=main merge-base=0123456789ab
  upstream commits since merge-base: 0
  branch commits since merge-base:   0
  upstream files changed:            0
  branch files changed:              0
  files changed on both sides:       0

No file changed on both sides in the final trees - likely a clean rebase.
`
	if stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
	for _, call := range runner.calls {
		if len(call.args) > 1 && call.args[0] == "log" && call.args[1] == "--oneline" {
			if len(call.args) > 3 && call.args[3] == "--" {
				t.Fatalf("overlap log ran with no overlap: %v", commandLines(runner))
			}
		}
	}
}

func TestRunCleanOverlapStillListsUpstreamCommits(t *testing.T) {
	responses := fullResponses()
	responses[key("diff", "--name-only", testMergeBase+"..HEAD")] = scriptedResponse{output: "beta.go"}
	delete(responses, key("log", "--oneline", testMergeBase+"..main", "--", "alpha.go"))
	runner := scriptedRunner(t, responses)
	status, stdout, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
	if status != 0 || stderr != "" {
		t.Fatalf("status = %d stderr = %q, want 0 and empty", status, stderr)
	}
	want := `upstream drift: base=main merge-base=0123456789ab
  upstream commits since merge-base: 2
  branch commits since merge-base:   1
  upstream files changed:            2
  branch files changed:              1
  files changed on both sides:       0

No file changed on both sides in the final trees - likely a clean rebase.

Upstream commits:
  aaa upstream one
  bbb upstream two
`
	if stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
}

func TestRunQuietOmitsLongSections(t *testing.T) {
	runner := scriptedRunner(t, map[string]scriptedResponse{
		key("rev-parse", "--git-dir"):                            {output: ".git"},
		key("rev-parse", "--verify", "--quiet", "main^{commit}"): {output: "abcdef0123456789"},
		key("merge-base", "main", "HEAD"):                        {output: testMergeBase},
		key("log", "--oneline", testMergeBase+"..main"):          {output: "aaa upstream one"},
		key("log", "--oneline", testMergeBase+"..HEAD"):          {output: "ccc branch one"},
		key("diff", "--name-only", testMergeBase+"..main"):       {output: "alpha.go"},
		key("diff", "--name-only", testMergeBase+"..HEAD"):       {output: "alpha.go"},
	})
	runner.calls = nil
	status, stdout, stderr := runDrift(t, runner, Options{
		Base: testBase, Repo: "repo", NoFetch: true, Quiet: true,
	})
	if status != 0 || stderr != "" {
		t.Fatalf("status = %d stderr = %q, want 0 and empty", status, stderr)
	}
	want := `upstream drift: base=main merge-base=0123456789ab
  upstream commits since merge-base: 1
  branch commits since merge-base:   1
  upstream files changed:            1
  branch files changed:              1
  files changed on both sides:       1

Likely conflict sites (changed on both sides):
  alpha.go
`
	if stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
	if strings.Contains(stdout, "Upstream commits:") {
		t.Fatalf("stdout = %q, must omit upstream commit list", stdout)
	}
	if strings.Contains(stdout, "Upstream commits touching the overlap:") {
		t.Fatalf("stdout = %q, must omit overlap commit list", stdout)
	}
	wantCommands := [][]string{
		{"rev-parse", "--git-dir"},
		{"rev-parse", "--verify", "--quiet", "main^{commit}"},
		{"merge-base", "main", "HEAD"},
		{"log", "--oneline", testMergeBase + "..main"},
		{"log", "--oneline", testMergeBase + "..HEAD"},
		{"diff", "--name-only", testMergeBase + "..main"},
		{"diff", "--name-only", testMergeBase + "..HEAD"},
	}
	assertCommands(t, runner, wantCommands)
}

func TestRunOverlapCommitLogFailurePropagates(t *testing.T) {
	responses := fullResponses()
	delete(responses, key("log", "--oneline", testMergeBase+"..main", "--", "alpha.go"))
	responses[key("log", "--oneline", testMergeBase+"..main", "--", "alpha.go")] = scriptedResponse{
		err: &proc.Error{Stderr: "fatal: overlap log failed\n", ExitCode: 42},
	}
	runner := scriptedRunner(t, responses)
	status, _, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
	if status != 42 {
		t.Fatalf("status = %d, want 42", status)
	}
	if stderr != "fatal: overlap log failed\n" {
		t.Fatalf("stderr = %q, want captured stderr", stderr)
	}
}

func TestRunLaterGitFailuresPropagate(t *testing.T) {
	failure := &proc.Error{Stderr: "fatal: simulated failure\n", ExitCode: 42}
	for _, command := range []string{
		key("log", "--oneline", testMergeBase+"..main"),
		key("log", "--oneline", testMergeBase+"..HEAD"),
		key("diff", "--name-only", testMergeBase+"..main"),
		key("diff", "--name-only", testMergeBase+"..HEAD"),
	} {
		t.Run(command, func(t *testing.T) {
			responses := fullResponses()
			responses[command] = scriptedResponse{err: failure}
			runner := scriptedRunner(t, responses)
			status, _, stderr := runDrift(t, runner, Options{Base: testBase, Repo: "repo"})
			if status != 42 {
				t.Fatalf("status = %d, want 42", status)
			}
			if stderr != failure.Stderr {
				t.Fatalf("stderr = %q, want %q", stderr, failure.Stderr)
			}
		})
	}
}

func TestRunPropagatesContext(t *testing.T) {
	type contextKey struct{}
	ctx := context.WithValue(context.Background(), contextKey{}, "marker")
	runner := scriptedRunner(t, fullResponses())
	var stdout, stderr bytes.Buffer
	status := Run(ctx, runner, Options{Base: testBase, Repo: "repo"}, &stdout, &stderr)
	if status != 0 || stderr.Len() != 0 {
		t.Fatalf("status = %d stderr = %q, want 0 and empty", status, stderr.String())
	}
	for _, call := range runner.calls {
		if got := call.ctx.Value(contextKey{}); got != "marker" {
			t.Errorf("git call %v context marker = %v, want marker", call.args, got)
		}
	}
}

func TestHelpers(t *testing.T) {
	t.Run("split non-empty lines", func(t *testing.T) {
		if diff := cmp.Diff([]string{"a", "b"}, splitNonEmptyLines("a\n\nb\n")); diff != "" {
			t.Fatalf("splitNonEmptyLines mismatch (-want +got):\n%s", diff)
		}
		if got := splitNonEmptyLines(""); len(got) != 0 {
			t.Fatalf("splitNonEmptyLines(empty) = %v, want empty", got)
		}
		if got := splitNonEmptyLines("\n\n"); len(got) != 0 {
			t.Fatalf("splitNonEmptyLines(blank lines) = %v, want empty", got)
		}
	})

	t.Run("sorted lines", func(t *testing.T) {
		want := []string{"a.go", "b.go", "z.go"}
		if diff := cmp.Diff(want, sortedLines("z.go\n\nb.go\na.go\n")); diff != "" {
			t.Fatalf("sortedLines mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("sorted intersection", func(t *testing.T) {
		cases := []struct {
			name   string
			first  []string
			second []string
			want   []string
		}{
			{name: "both empty", want: nil},
			{name: "disjoint", first: []string{"a"}, second: []string{"b"}, want: nil},
			{
				name:   "overlap",
				first:  []string{"a", "b", "d"},
				second: []string{"b", "c", "d"},
				want:   []string{"b", "d"},
			},
			{name: "first longer", first: []string{"a", "b", "c"}, second: []string{"b"}, want: []string{"b"}},
			{name: "second longer", first: []string{"b"}, second: []string{"a", "b", "c"}, want: []string{"b"}},
			{name: "identical", first: []string{"a"}, second: []string{"a"}, want: []string{"a"}},
			{name: "first exhausted earlier", first: []string{"a"}, second: []string{"b", "c"}, want: nil},
			{name: "second exhausted earlier", first: []string{"b", "c"}, second: []string{"a"}, want: nil},
			{
				name:   "duplicate in second keeps one match",
				first:  []string{"a"},
				second: []string{"a", "a"},
				want:   []string{"a"},
			},
			{
				name:   "duplicate in first keeps one match",
				first:  []string{"a", "a"},
				second: []string{"a"},
				want:   []string{"a"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if diff := cmp.Diff(tc.want, sortedIntersection(tc.first, tc.second)); diff != "" {
					t.Fatalf("sortedIntersection mismatch (-want +got):\n%s", diff)
				}
			})
		}
	})

	t.Run("short hash truncates to twelve characters", func(t *testing.T) {
		if got := shortHash("0123456789abcdef0123"); got != "0123456789ab" {
			t.Fatalf("shortHash = %q, want 0123456789ab", got)
		}
		if got := shortHash("abc"); got != "abc" {
			t.Fatalf("shortHash short = %q, want abc", got)
		}
		if got := shortHash("0123456789ab"); got != "0123456789ab" {
			t.Fatalf("shortHash exact = %q, want 0123456789ab", got)
		}
		if got := shortHash("0123456789abc"); got != "0123456789ab" {
			t.Fatalf("shortHash thirteen = %q, want 0123456789ab", got)
		}
	})
}

func assertCommands(t *testing.T, runner *fakeGitRunner, want [][]string) {
	t.Helper()
	got := make([][]string, 0, len(runner.calls))
	for _, call := range runner.calls {
		got = append(got, call.args)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("git commands mismatch (-want +got):\n%s", diff)
	}
}

func commandLines(runner *fakeGitRunner) []string {
	lines := make([]string, 0, len(runner.calls))
	for _, call := range runner.calls {
		lines = append(lines, strings.Join(call.args, " "))
	}
	return lines
}
