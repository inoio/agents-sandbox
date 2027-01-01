package enqueue

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/checks"
	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

type fakeResult struct {
	stdout string
	err    error
}

func okResult(stdout string) fakeResult {
	return fakeResult{stdout: stdout, err: nil}
}

func failResult(code int, stderr string) fakeResult {
	return fakeResult{stdout: "", err: &proc.Error{Stderr: stderr, ExitCode: code}}
}

type ghRoute struct {
	match   func([]string) bool
	results []fakeResult
	calls   int
}

func newRoute(match func([]string) bool, results ...fakeResult) *ghRoute {
	return &ghRoute{match: match, results: results, calls: 0}
}

func containsArgs(fragment string) func([]string) bool {
	return func(args []string) bool {
		return strings.Contains(strings.Join(args, " "), fragment)
	}
}

func exactArgs(expected ...string) func([]string) bool {
	cloned := slices.Clone(expected)
	return func(args []string) bool {
		return slices.Equal(args, cloned)
	}
}

type fakeGH struct {
	routes []*ghRoute
	calls  [][]string
	onCall func([]string)
}

func newFakeGH(routes ...*ghRoute) *fakeGH {
	return &fakeGH{routes: routes, calls: make([][]string, 0), onCall: nil}
}

func (f *fakeGH) Run(ctx context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, slices.Clone(args))
	if err := ctx.Err(); err != nil {
		return "", &proc.Error{Stderr: err.Error(), ExitCode: 1}
	}
	joined := strings.Join(args, " ")
	if f.onCall != nil {
		f.onCall(args)
	}
	for _, route := range f.routes {
		if !route.match(args) {
			continue
		}
		index := route.calls
		route.calls++
		if len(route.results) == 0 {
			return "", nil
		}
		if index >= len(route.results) {
			index = len(route.results) - 1
		}
		result := route.results[index]
		return result.stdout, result.err
	}
	return "", &proc.Error{Stderr: "unexpected gh call: " + joined + "\n", ExitCode: 1}
}

func (f *fakeGH) joinedCalls() []string {
	joined := make([]string, 0, len(f.calls))
	for _, call := range f.calls {
		joined = append(joined, strings.Join(call, " "))
	}
	return joined
}

func (f *fakeGH) hasCall(fragment string) bool {
	for _, call := range f.joinedCalls() {
		if strings.Contains(call, fragment) {
			return true
		}
	}
	return false
}

func (f *fakeGH) countCalls(fragment string) int {
	count := 0
	for _, call := range f.joinedCalls() {
		if strings.Contains(call, fragment) {
			count++
		}
	}
	return count
}

func (f *fakeGH) countExact(args ...string) int {
	count := 0
	for _, call := range f.calls {
		if slices.Equal(call, args) {
			count++
		}
	}
	return count
}

func (f *fakeGH) callIndex(fragment string) int {
	for index, call := range f.joinedCalls() {
		if strings.Contains(call, fragment) {
			return index
		}
	}
	return -1
}

func (f *fakeGH) callWith(fragment string) ([]string, bool) {
	for _, call := range f.calls {
		if strings.Contains(strings.Join(call, " "), fragment) {
			return call, true
		}
	}
	return nil, false
}

type fakeSleeper struct {
	delays []time.Duration
	err    error
}

func (s *fakeSleeper) Sleep(ctx context.Context, delay time.Duration) error {
	s.delays = append(s.delays, delay)
	if s.err != nil {
		return s.err
	}
	return ctx.Err()
}

type failingGit struct{}

func (failingGit) Run(context.Context, string, ...string) (string, error) {
	return "", fmt.Errorf("failing git runner")
}

func (failingGit) RunInput(context.Context, string, string, ...string) (string, error) {
	return "", fmt.Errorf("failing git runner")
}

type gateStub struct {
	calls   []prreview.GateOptions
	results func(call int, options prreview.GateOptions) (int, string)
}

func (g *gateStub) evaluate(
	_ context.Context,
	options prreview.GateOptions,
	_ prreview.Deps,
	stdout, _ io.Writer,
) int {
	g.calls = append(g.calls, options)
	status := 0
	output := ""
	if g.results != nil {
		status, output = g.results(len(g.calls), options)
	}
	if output != "" {
		_, _ = io.WriteString(stdout, output)
	}
	return status
}

func (g *gateStub) pullRequests() []int {
	pullRequests := make([]int, 0, len(g.calls))
	for _, call := range g.calls {
		pullRequests = append(pullRequests, call.PullRequest)
	}
	return pullRequests
}

type enqueueResult struct {
	status int
	stdout string
	stderr string
}

func testOptions(pullRequests ...int) Options {
	return Options{
		Mode:         ModeSingle,
		PullRequests: pullRequests,
		Force:        false,
		RetryDelay:   2 * time.Second,
		PollDelay:    3 * time.Second,
		SettleDelay:  4 * time.Second,
		AdmitPolls:   3,
		APIVersion:   DefaultAPIVersion,
	}
}

func stackOptions(pullRequests ...int) Options {
	options := testOptions(pullRequests...)
	options.Mode = ModeStack
	return options
}

func nativeOptions(handle int) Options {
	options := testOptions(handle)
	options.Mode = ModeNativeStack
	return options
}

func runEnqueue(
	ctx context.Context,
	options Options,
	fake *fakeGH,
	gate *gateStub,
	sleeper *fakeSleeper,
) enqueueResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if gate == nil {
		gate = &gateStub{calls: nil, results: nil}
	}
	if sleeper == nil {
		sleeper = &fakeSleeper{delays: nil, err: nil}
	}
	var stdout, stderr bytes.Buffer
	status := Run(
		ctx,
		options,
		Deps{GH: fake, Gate: gate.evaluate, GateDeps: prreview.Deps{}, Sleeper: sleeper},
		&stdout,
		&stderr,
	)
	return enqueueResult{status: status, stdout: stdout.String(), stderr: stderr.String()}
}

func runSingle(t *testing.T, fake *fakeGH, gate *gateStub) enqueueResult {
	t.Helper()
	return runEnqueue(context.Background(), testOptions(42), fake, gate, nil)
}

func stateRoute(pr int, states ...string) *ghRoute {
	results := make([]fakeResult, len(states))
	for index, state := range states {
		results[index] = okResult(fmt.Sprintf(`{"state":%q}`, state))
	}
	return newRoute(containsArgs(fmt.Sprintf("pr view %d --json state", pr)), results...)
}

func decisionRoute(pr int, decisions ...string) *ghRoute {
	results := make([]fakeResult, len(decisions))
	for index, decision := range decisions {
		results[index] = okResult(fmt.Sprintf(`{"reviewDecision":%q}`, decision))
	}
	return newRoute(containsArgs(fmt.Sprintf("pr view %d --json reviewDecision", pr)), results...)
}

func headRoute(pr int, heads ...string) *ghRoute {
	results := make([]fakeResult, len(heads))
	for index, head := range heads {
		results[index] = okResult(fmt.Sprintf(`{"headRefOid":%q}`, head))
	}
	return newRoute(containsArgs(fmt.Sprintf("pr view %d --json headRefOid", pr)), results...)
}

func baseRoute(pr int, base string) *ghRoute {
	return newRoute(
		containsArgs(fmt.Sprintf("pr view %d --json baseRefName", pr)),
		okResult(fmt.Sprintf(`{"baseRefName":%q}`, base)),
	)
}

func branchRoute(pr int, branch string) *ghRoute {
	return newRoute(
		containsArgs(fmt.Sprintf("pr view %d --json headRefName", pr)),
		okResult(fmt.Sprintf(`{"headRefName":%q}`, branch)),
	)
}

func conflictRoute(pr int, mergeable, mergeStateStatus string) *ghRoute {
	return newRoute(
		containsArgs(fmt.Sprintf("pr view %d --json mergeable,mergeStateStatus", pr)),
		okResult(fmt.Sprintf(
			`{"mergeable":%q,"mergeStateStatus":%q}`,
			mergeable,
			mergeStateStatus,
		)),
	)
}

func reviewsRoute(pr int, reviewsJSON string) *ghRoute {
	return newRoute(
		containsArgs(fmt.Sprintf("pr view %d --json reviews", pr)),
		okResult(`{"reviews":`+reviewsJSON+`}`),
	)
}

func closingIssuesRoute(pr int, numbers ...int) *ghRoute {
	parts := make([]string, len(numbers))
	for index, number := range numbers {
		parts[index] = fmt.Sprintf(`{"number":%d}`, number)
	}
	return newRoute(
		containsArgs(fmt.Sprintf("pr view %d --json closingIssuesReferences", pr)),
		okResult(`{"closingIssuesReferences":[`+strings.Join(parts, ",")+`]}`),
	)
}

func checksReadRoute(pr int, results ...fakeResult) *ghRoute {
	return newRoute(
		exactArgs("pr", "checks", strconv.Itoa(pr), "--json", "name,bucket,startedAt"),
		results...,
	)
}

func rulesBranchRoute() *ghRoute {
	return newRoute(
		containsArgs("/rules/branches/"),
		okResult(`[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"lint"}]}}]]`),
	)
}

func checksPass() fakeResult {
	return okResult(`[{"name":"lint","bucket":"pass"}]`)
}

func checksPending() fakeResult {
	return okResult(`[{"name":"lint","bucket":"pending"}]`)
}

func checksFail() fakeResult {
	return okResult(`[{"name":"lint","bucket":"fail"}]`)
}

func mergeAsyncRoute(pr int, status string) *ghRoute {
	return newRoute(
		containsArgs(fmt.Sprintf("repos/{owner}/{repo}/pulls/%d/merge-async", pr)),
		okResult(fmt.Sprintf(`{"status":%q}`, status)),
	)
}

func standardRoutes(pr int) []*ghRoute {
	return []*ghRoute{
		stateRoute(pr, "OPEN"),
		decisionRoute(pr, "APPROVED"),
		reviewsRoute(pr, "[]"),
		conflictRoute(pr, "MERGEABLE", "CLEAN"),
		headRoute(pr, fmt.Sprintf("head-%d", pr)),
		branchRoute(pr, fmt.Sprintf("feat-%d", pr)),
		baseRoute(pr, "main"),
		closingIssuesRoute(pr),
		rulesBranchRoute(),
		checksReadRoute(pr, checksPass()),
		mergeAsyncRoute(pr, "pending"),
		newRoute(
			containsArgs(fmt.Sprintf("pr edit %d --base main", pr)),
			okResult(""),
		),
		newRoute(
			containsArgs("repo view --json defaultBranchRef"),
			okResult(`{"defaultBranchRef":{"name":"main"}}`),
		),
	}
}

func newSingle(overrides ...*ghRoute) *fakeGH {
	routes := append([]*ghRoute{}, overrides...)
	routes = append(routes, standardRoutes(42)...)
	return newFakeGH(routes...)
}

func newMulti(pullRequests []int, overrides ...*ghRoute) *fakeGH {
	routes := append([]*ghRoute{}, overrides...)
	for _, pr := range pullRequests {
		routes = append(routes, standardRoutes(pr)...)
	}
	return newFakeGH(routes...)
}

func assertStatus(t *testing.T, result enqueueResult, want int) {
	t.Helper()
	if result.status != want {
		t.Fatalf("status = %d, want %d; stdout:\n%s\nstderr:\n%s", result.status, want, result.stdout, result.stderr)
	}
}

func assertContains(t *testing.T, label, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Errorf("%s = %q, want %q", label, got, want)
	}
}

func assertNotContains(t *testing.T, label, got, want string) {
	t.Helper()
	if strings.Contains(got, want) {
		t.Errorf("%s = %q, do not want %q", label, got, want)
	}
}

func assertCallOrder(t *testing.T, fake *fakeGH, before, after string) {
	t.Helper()
	beforeIndex := fake.callIndex(before)
	afterIndex := fake.callIndex(after)
	if beforeIndex < 0 || afterIndex < 0 || beforeIndex >= afterIndex {
		t.Errorf(
			"call order: %q at %d, %q at %d; calls: %v",
			before,
			beforeIndex,
			after,
			afterIndex,
			fake.joinedCalls(),
		)
	}
}

func TestRunPreflights(t *testing.T) {
	t.Run("conflict refuses before checks and enqueue", func(t *testing.T) {
		for name, values := range map[string][2]string{
			"CONFLICTING":      {"CONFLICTING", "DIRTY"},
			"CONFLICTING only": {"CONFLICTING", "CLEAN"},
			"DIRTY":            {"MERGEABLE", "DIRTY"},
		} {
			t.Run(name, func(t *testing.T) {
				fake := newSingle(conflictRoute(42, values[0], values[1]))
				gate := &gateStub{calls: nil, results: nil}

				result := runSingle(t, fake, gate)

				assertStatus(t, result, 1)
				assertContains(t, "stderr", result.stderr, "PR #42 has merge conflicts")
				if count := strings.Count(result.stderr, "has merge conflicts"); count != 1 {
					t.Errorf("conflict diagnostics = %d, want 1; stderr:\n%s", count, result.stderr)
				}
				if fake.hasCall("pr checks") {
					t.Errorf("checks were read for a conflicted PR: %v", fake.joinedCalls())
				}
				if fake.hasCall("merge-async") {
					t.Errorf("conflicted PR was enqueued: %v", fake.joinedCalls())
				}
			})
		}
	})

	t.Run("changes requested names latest effective requesters", func(t *testing.T) {
		reviews := `[
			{"author":{"login":"earlier-reviewer"},"state":"CHANGES_REQUESTED","submittedAt":"2026-12-01T09:00:00Z"},
			{"author":{"login":"earlier-reviewer"},"state":"APPROVED","submittedAt":"2026-12-04T12:00:00Z"},
			{"author":{"login":"coderabbitai[bot]"},"state":"CHANGES_REQUESTED","submittedAt":"2026-12-02T09:00:00Z"},
			{"author":{"login":"coderabbitai[bot]"},"state":"CHANGES_REQUESTED","submittedAt":"2026-12-02T10:00:00Z"},
			{"author":{"login":"greptile-apps[bot]"},"state":"CHANGES_REQUESTED","submittedAt":"2026-12-01T07:00:00Z"},
			{"author":{"login":"greptile-apps[bot]"},"state":"COMMENTED","submittedAt":"2026-12-03T11:00:00Z"},
			{"author":{"login":"commenter"},"state":"COMMENTED","submittedAt":"2026-12-05T11:00:00Z"}
		]`
		fake := newSingle(
			decisionRoute(42, "CHANGES_REQUESTED"),
			reviewsRoute(42, reviews),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 1)
		assertContains(
			t,
			"stderr",
			result.stderr,
			"coderabbitai[bot] at 2026-12-02T10:00:00Z, greptile-apps[bot] at 2026-12-01T07:00:00Z",
		)
		assertContains(t, "stderr", result.stderr, "request a re-review")
		assertNotContains(t, "stderr", result.stderr, "earlier-reviewer")
		assertNotContains(t, "stderr", result.stderr, "commenter")
		if len(gate.calls) != 0 {
			t.Errorf("gate calls = %v, want none after CHANGES_REQUESTED", gate.pullRequests())
		}
		if fake.hasCall("pr checks") || fake.hasCall("merge-async") {
			t.Errorf("calls = %v, want no checks or merge", fake.joinedCalls())
		}
	})

	t.Run("unnameable changes requested still refuses", func(t *testing.T) {
		fake := newSingle(
			decisionRoute(42, "CHANGES_REQUESTED"),
			reviewsRoute(42, "[]"),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "has a CHANGES_REQUESTED review;")
		assertNotContains(t, "stderr", result.stderr, "review from")
		if len(gate.calls) != 0 {
			t.Errorf("gate calls = %v, want none", gate.pullRequests())
		}
	})

	t.Run("unreadable review decision refuses", func(t *testing.T) {
		fake := newSingle(newRoute(
			containsArgs("pr view 42 --json reviewDecision"),
			failResult(1, "gh: HTTP 500\n"),
		))
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "could not read its review decision; not enqueueing")
		if fake.hasCall("pr checks") || fake.hasCall("merge-async") {
			t.Errorf("calls = %v, want no checks or merge", fake.joinedCalls())
		}
	})

	t.Run("gate failure replays the verdict and refuses", func(t *testing.T) {
		for _, status := range []int{1, 2} {
			t.Run(fmt.Sprintf("gate exit %d", status), func(t *testing.T) {
				fake := newSingle()
				gate := &gateStub{
					calls: nil,
					results: func(int, prreview.GateOptions) (int, string) {
						return status, "review-gate: PR #42: fail (no-review)\nreview-gate: PR #42: next: request a review\n"
					},
				}

				result := runSingle(t, fake, gate)

				assertStatus(t, result, 1)
				assertContains(t, "stderr", result.stderr, "review-gate: PR #42: fail (no-review)")
				assertContains(t, "stderr", result.stderr, "review-gate: PR #42: next: request a review")
				assertContains(t, "stderr", result.stderr, "the review gate names what is missing")
				if !slices.Equal(gate.pullRequests(), []int{42}) {
					t.Errorf("gate PRs = %v, want [42]", gate.pullRequests())
				}
				if fake.hasCall("pr checks") || fake.hasCall("merge-async") {
					t.Errorf("calls = %v, want no checks or merge", fake.joinedCalls())
				}
			})
		}
	})

	t.Run("gate pass enqueues and is called before checks", func(t *testing.T) {
		fake := newSingle()
		gate := &gateStub{
			calls: nil,
			results: func(int, prreview.GateOptions) (int, string) {
				return 0, "review-gate: PR #42: pass (review at head from delegated)\n"
			},
		}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "PR #42: resolving")
		assertContains(t, "stdout", result.stdout, "PR #42: waiting for checks")
		assertContains(t, "stdout", result.stdout, "PR #42: enqueueing")
		if len(gate.calls) != 2 {
			t.Errorf("gate calls = %d, want 2 (preflight and post-watch)", len(gate.calls))
		}
		if !fake.hasCall("merge-async") {
			t.Errorf("merge-async was not called: %v", fake.joinedCalls())
		}
	})

	t.Run("a passing gate's warning is surfaced on stderr", func(t *testing.T) {
		fake := newSingle()
		gate := &gateStub{
			calls: nil,
			results: func(int, prreview.GateOptions) (int, string) {
				return 0, "review-gate: PR #42: pass (review at head from coderabbit)\n" +
					"review-gate: PR #42: warning: codecov/patch fail at same-head; inspect the Codecov report\n"
			},
		}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.stderr, "warning: codecov/patch fail")
		assertNotContains(t, "stdout", result.stdout, "warning: codecov/patch")
		if !fake.hasCall("merge-async") {
			t.Errorf("merge-async was not called: %v", fake.joinedCalls())
		}
	})

	t.Run("decision preflight runs before the gate", func(t *testing.T) {
		fake := newSingle(decisionRoute(42, "CHANGES_REQUESTED"))
		gate := &gateStub{
			calls: nil,
			results: func(int, prreview.GateOptions) (int, string) {
				t.Error("gate ran for a CHANGES_REQUESTED PR")
				return 1, "review-gate: PR #42: fail (no-review)\n"
			},
		}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "has a CHANGES_REQUESTED review;")
		assertNotContains(t, "stderr", result.stderr, "review-gate:")
	})

	t.Run("decision changed during the watch refuses", func(t *testing.T) {
		fake := newSingle(decisionRoute(42, "APPROVED", "CHANGES_REQUESTED"))
		gate := &gateStub{
			calls: nil,
			results: func(call int, _ prreview.GateOptions) (int, string) {
				if call > 1 {
					t.Errorf("gate called %d times, want only the preflight", call)
				}
				return 0, ""
			},
		}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "CHANGES_REQUESTED")
		if !fake.hasCall("pr checks 42 --json name,bucket,startedAt") {
			t.Errorf("check watch did not run before the late decision re-read: %v", fake.joinedCalls())
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called despite the changed decision")
		}
	})

	t.Run("gate failure after the watch refuses", func(t *testing.T) {
		fake := newSingle()
		gate := &gateStub{
			calls: nil,
			results: func(call int, _ prreview.GateOptions) (int, string) {
				if call == 2 {
					return 1, "review-gate: PR #42: fail (no-review)\n"
				}
				return 0, ""
			},
		}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "review-gate: PR #42: fail (no-review)")
		assertContains(t, "stderr", result.stderr, "the review gate names what is missing")
		if len(gate.calls) != 2 {
			t.Errorf("gate calls = %d, want 2", len(gate.calls))
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after the post-watch gate failure")
		}
	})

	t.Run("force skips checks and enqueues the current head", func(t *testing.T) {
		options := testOptions(42)
		options.Force = true
		fake := newSingle(headRoute(42, "forced-head"))
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), options, fake, gate, nil)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "skipping check wait (--force)")
		if fake.hasCall("pr checks") {
			t.Errorf("check wait ran under --force: %v", fake.joinedCalls())
		}
		assertContains(t, "calls", strings.Join(fake.joinedCalls(), "\n"), "sha=forced-head")
	})

	t.Run("force still runs preflights", func(t *testing.T) {
		options := testOptions(42)
		options.Force = true
		fake := newSingle(conflictRoute(42, "CONFLICTING", "DIRTY"))
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), options, fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "has merge conflicts")
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called for a conflicted PR under --force")
		}
	})

	t.Run("force with an unreadable head refuses", func(t *testing.T) {
		options := testOptions(42)
		options.Force = true
		fake := newSingle(newRoute(
			containsArgs("pr view 42 --json headRefOid"),
			okResult(`{}`),
		))
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), options, fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "could not read its head commit")
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called without a head commit")
		}
	})
}

func TestRunSkipReviewGate(t *testing.T) {
	t.Run("enqueues without calling the gate", func(t *testing.T) {
		options := testOptions(42)
		options.SkipReviewGate = true
		fake := newSingle()
		gate := &gateStub{
			calls: nil,
			results: func(int, prreview.GateOptions) (int, string) {
				t.Error("gate ran under --skip-review-gate")
				return 1, "review-gate: PR #42: fail (no-review)\n"
			},
		}

		result := runEnqueue(context.Background(), options, fake, gate, nil)

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.stderr, "skipping review gate (--skip-review-gate)")
		if len(gate.calls) != 0 {
			t.Errorf("gate calls = %v, want none", gate.pullRequests())
		}
		if !fake.hasCall("merge-async") {
			t.Errorf("merge-async was not called: %v", fake.joinedCalls())
		}
	})

	t.Run("still refuses conflicts", func(t *testing.T) {
		options := testOptions(42)
		options.SkipReviewGate = true
		fake := newSingle(conflictRoute(42, "CONFLICTING", "DIRTY"))
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), options, fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "has merge conflicts")
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called for a conflicted PR under --skip-review-gate")
		}
	})

	t.Run("still refuses changes requested", func(t *testing.T) {
		options := testOptions(42)
		options.SkipReviewGate = true
		fake := newSingle(decisionRoute(42, "CHANGES_REQUESTED"))
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), options, fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "has a CHANGES_REQUESTED review;")
		if len(gate.calls) != 0 {
			t.Errorf("gate calls = %v, want none", gate.pullRequests())
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called for a CHANGES_REQUESTED PR under --skip-review-gate")
		}
	})
}

func TestRunCheckWaitAndWatch(t *testing.T) {
	t.Run("no checks reported retries then enqueues", func(t *testing.T) {
		noReport := failResult(1, "no checks reported on the 'x' branch\n")
		fake := newSingle(checksReadRoute(42, noReport, noReport, checksPass()))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 0)
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 3 {
			t.Errorf("checks reads = %d, want 3", count)
		}
		if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second, 2 * time.Second}) {
			t.Errorf("sleeps = %v, want two 2s retry delays", sleeper.delays)
		}
		if !fake.hasCall("merge-async") {
			t.Errorf("PR was not enqueued after retrying")
		}
	})

	t.Run("no checks reported stops retrying after 30 attempts", func(t *testing.T) {
		noReport := failResult(1, "no checks reported on the 'x' branch\n")
		fake := newSingle(checksReadRoute(42, noReport))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "could not read its required checks")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 31 {
			t.Errorf("checks reads = %d, want 31", count)
		}
		if len(sleeper.delays) != 30 {
			t.Errorf("sleeps = %d, want 30", len(sleeper.delays))
		}
		if fake.hasCall("merge-async") {
			t.Errorf("PR was enqueued without checks")
		}
	})

	t.Run("required failure settles and confirms before refusing", func(t *testing.T) {
		fake := newSingle(checksReadRoute(42, checksFail(), checksFail()))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "required checks failed: lint")
		assertContains(t, "stderr", result.stderr, "checks did not pass")
		if !slices.Equal(sleeper.delays, []time.Duration{4 * time.Second}) {
			t.Errorf("sleeps = %v, want only the settle delay", sleeper.delays)
		}
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 2 {
			t.Errorf("checks reads = %d, want 2", count)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after a failed check")
		}
	})

	t.Run("pending required checks wait instead of refusing", func(t *testing.T) {
		fake := newSingle(checksReadRoute(42, checksPending(), checksPass()))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 0)
		if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
			t.Errorf("sleeps = %v, want one retry delay", sleeper.delays)
		}
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 2 {
			t.Errorf("checks reads = %d, want 2", count)
		}
		if !fake.hasCall("merge-async") {
			t.Errorf("PR was not enqueued after pending check passed")
		}
	})

	t.Run("head move during the wait re-watches the new commit", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "old-head", "new-head"),
			checksReadRoute(42, checksPass()),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "its head moved to new-head; watching the new commit")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 2 {
			t.Errorf("checks reads = %d, want 2", count)
		}
		if !fake.hasCall("sha=new-head") {
			t.Errorf("enqueue did not pin the new head: %v", fake.joinedCalls())
		}
	})

	t.Run("unconfirmed failure re-watches", func(t *testing.T) {
		fake := newSingle(checksReadRoute(42, checksFail(), checksPass()))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "its checks changed after the watch; watching again")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 3 {
			t.Errorf("checks reads = %d, want 3", count)
		}
		if !slices.Equal(sleeper.delays, []time.Duration{4 * time.Second}) {
			t.Errorf("sleeps = %v, want one settle delay", sleeper.delays)
		}
	})

	t.Run("failure on an unchanged head stands after one watch", func(t *testing.T) {
		fake := newSingle(checksReadRoute(42, checksFail()))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "checks did not pass")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 2 {
			t.Errorf("checks reads = %d, want 2", count)
		}
		assertNotContains(t, "stdout", result.stdout, "enqueueing")
		assertNotContains(t, "stderr", result.stderr, "could not read its head commit")
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after a confirmed failure")
		}
	})

	t.Run("gives up after three watches", func(t *testing.T) {
		fake := newSingle(checksReadRoute(
			42,
			checksFail(), checksPass(),
			checksFail(), checksPass(),
			checksFail(), checksPass(),
		))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "gave up after 3 watches")
		assertNotContains(t, "stdout", result.stdout, "enqueueing")
		assertNotContains(t, "stderr", result.stderr, "could not read its head commit")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 6 {
			t.Errorf("checks reads = %d, want 6", count)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after giving up")
		}
		if len(sleeper.delays) != 3 {
			t.Errorf("sleeps = %v, want three settle delays", sleeper.delays)
		}
	})

	t.Run("closed while waiting ends the watch", func(t *testing.T) {
		fake := newSingle(
			stateRoute(42, "OPEN", "CLOSED"),
			checksReadRoute(42, checksFail()),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "was closed while waiting for its checks")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
			t.Errorf("checks reads = %d, want 1", count)
		}
		assertNotContains(t, "stdout", result.stdout, "enqueueing")
		assertNotContains(t, "stderr", result.stderr, "could not read its head commit")
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called for a closed PR")
		}
	})

	t.Run("conflict appearing while checks register is fatal", func(t *testing.T) {
		noReport := failResult(1, "no checks reported\n")
		fake := newSingle(
			checksReadRoute(42, noReport),
			newRoute(
				containsArgs("pr view 42 --json mergeable,mergeStateStatus"),
				okResult(`{"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN"}`),
				okResult(`{"mergeable":"CONFLICTING","mergeStateStatus":"DIRTY"}`),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "has merge conflicts")
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called for conflicted PR")
		}
	})
}

func TestRunCheckWaitConfirmationPendingRewatch(t *testing.T) {
	fake := newSingle(checksReadRoute(
		42,
		checksFail(), checksPending(),
		checksFail(), checksPending(),
		checksFail(), checksPending(),
	))
	gate := &gateStub{calls: nil, results: nil}
	sleeper := &fakeSleeper{delays: nil, err: nil}

	result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

	assertStatus(t, result, 1)
	assertContains(t, "stdout", result.stdout, "its checks changed after the watch; watching again")
	if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 6 {
		t.Errorf("checks reads = %d, want 6", count)
	}
	assertContains(t, "stderr", result.stderr, "gave up after 3 watches")
	if fake.hasCall("merge-async") {
		t.Errorf("merge-async called while checks kept changing")
	}
}

func TestTemporarySnapshotReadError(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		err       error
		temporary bool
	}{
		{name: "502 gateway error", err: &proc.Error{Stderr: "gh: HTTP 502: Bad Gateway\n"}, temporary: true},
		{name: "500 server error", err: &proc.Error{Stderr: "gh: HTTP 500: server error\n"}, temporary: true},
		{name: "429 rate limit", err: &proc.Error{Stderr: "gh: HTTP 429: Too Many Requests\n"}, temporary: true},
		{name: "408 timeout", err: &proc.Error{Stderr: "gh: HTTP 408: Request Timeout\n"}, temporary: true},
		{name: "401 bad credentials", err: &proc.Error{Stderr: "gh: HTTP 401: Bad credentials\n"}, temporary: false},
		{name: "404 not found", err: &proc.Error{Stderr: "gh: HTTP 404: Not Found\n"}, temporary: false},
		{name: "parse error", err: fmt.Errorf("unrecognized checks payload"), temporary: false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := temporarySnapshotReadError(testCase.err); got != testCase.temporary {
				t.Fatalf(
					"temporarySnapshotReadError(%v) = %t, want %t",
					testCase.err,
					got,
					testCase.temporary,
				)
			}
		})
	}
}

func TestRunCheckWaitUnexpectedFailures(t *testing.T) {
	t.Run("watch read failure reports gh stderr", func(t *testing.T) {
		fake := newSingle(checksReadRoute(42, failResult(4, "gh: HTTP 401: Bad credentials\n")))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "gh: HTTP 401: Bad credentials")
		assertContains(t, "stderr", result.stderr, "could not read its required checks")
		assertNotContains(t, "stderr", result.stderr, "gave up after")
		assertNotContains(t, "stdout", result.stdout, "its checks changed after the watch")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
			t.Errorf("checks reads = %d, want 1", count)
		}
		if len(sleeper.delays) != 0 {
			t.Errorf("sleeps = %v, want none after an unexpected watch failure", sleeper.delays)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after an unexpected watch failure")
		}
		if len(gate.calls) != 1 {
			t.Errorf("gate calls = %d, want 1 without a recheck after an unexpected watch failure", len(gate.calls))
		}
	})

	t.Run("temporary read failure retries then enqueues", func(t *testing.T) {
		fake := newSingle(checksReadRoute(
			42,
			failResult(4, "gh: HTTP 502: Bad Gateway\n"),
			checksPass(),
		))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 0)
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 2 {
			t.Errorf("checks reads = %d, want 2", count)
		}
		if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
			t.Errorf("sleeps = %v, want one retry delay", sleeper.delays)
		}
		if !fake.hasCall("merge-async") {
			t.Errorf("PR was not enqueued after the temporary read failure cleared")
		}
	})

	t.Run("temporary read failure stops after bounded retries", func(t *testing.T) {
		fake := newSingle(checksReadRoute(42, failResult(4, "gh: HTTP 500: server error\n")))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "gh: HTTP 500: server error")
		assertContains(t, "stderr", result.stderr, "could not read its required checks")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 31 {
			t.Errorf("checks reads = %d, want 31", count)
		}
		if len(sleeper.delays) != 30 {
			t.Errorf("sleeps = %d, want 30", len(sleeper.delays))
		}
		if fake.hasCall("merge-async") {
			t.Errorf("PR was enqueued after a temporary read failure exhausted retries")
		}
	})

	t.Run("temporary read failure stops on cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		fake := newSingle(checksReadRoute(42, failResult(4, "gh: HTTP 502: Bad Gateway\n")))
		fake.onCall = func(args []string) {
			if strings.Join(args, " ") == "pr checks 42 --json name,bucket,startedAt" {
				cancel()
			}
		}
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(ctx, testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 1)
		if len(sleeper.delays) != 0 {
			t.Errorf("sleeps = %v, want none after cancellation", sleeper.delays)
		}
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
			t.Errorf("checks reads = %d, want 1 after cancellation", count)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after cancellation")
		}
	})

	t.Run("temporary read failure retry sleep cancellation stops", func(t *testing.T) {
		fake := newSingle(checksReadRoute(42, failResult(4, "gh: HTTP 502: Bad Gateway\n")))
		sleeper := &fakeSleeper{delays: nil, err: context.Canceled}

		result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

		assertStatus(t, result, 1)
		if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
			t.Errorf("sleeps = %v, want the single cancelled retry delay", sleeper.delays)
		}
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
			t.Errorf("checks reads = %d, want 1 after a cancelled retry sleep", count)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after a cancelled retry sleep")
		}
	})

	t.Run("malformed checks output fails immediately", func(t *testing.T) {
		fake := newSingle(checksReadRoute(42, okResult(`not json`)))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "could not read its required checks")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
			t.Errorf("checks reads = %d, want 1", count)
		}
		if len(sleeper.delays) != 0 {
			t.Errorf("sleeps = %v, want none for malformed output", sleeper.delays)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after malformed checks output")
		}
	})

	t.Run("failed watch with passing confirmation re-watches", func(t *testing.T) {
		fake := newSingle(checksReadRoute(42, checksFail(), checksPass(), checksPass()))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.stderr, "required checks failed: lint")
		assertNotContains(t, "stderr", result.stderr, "could not read its required checks")
		assertContains(t, "stdout", result.stdout, "its checks changed after the watch; watching again")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 3 {
			t.Errorf("checks reads = %d, want 3", count)
		}
		if !slices.Equal(sleeper.delays, []time.Duration{4 * time.Second}) {
			t.Errorf("sleeps = %v, want one settle delay", sleeper.delays)
		}
	})

	t.Run("confirmation read failure reports gh stderr", func(t *testing.T) {
		fake := newSingle(
			checksReadRoute(42, checksFail(), failResult(4, "gh: HTTP 500: server error\n")),
		)
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "gh: HTTP 500: server error")
		assertContains(t, "stderr", result.stderr, "could not read its required checks")
		assertNotContains(t, "stderr", result.stderr, "gave up after")
		assertNotContains(t, "stdout", result.stdout, "its checks changed after the watch")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 2 {
			t.Errorf("checks reads = %d, want 2", count)
		}
		if !slices.Equal(sleeper.delays, []time.Duration{4 * time.Second}) {
			t.Errorf("sleeps = %v, want one settle delay", sleeper.delays)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after an unexpected confirmation failure")
		}
		if len(gate.calls) != 1 {
			t.Errorf(
				"gate calls = %d, want 1 without a recheck after an unexpected confirmation failure",
				len(gate.calls),
			)
		}
	})
}

func TestRunCheckWaitTemporaryRefReadRetries(t *testing.T) {
	t.Run("correlated temporary outage retries without moved head or ref failure", func(t *testing.T) {
		outage := failResult(4, "gh: HTTP 502: Bad Gateway\n")
		fake := newSingle(
			newRoute(
				containsArgs("pr view 42 --json headRefOid"),
				outage,
				okResult(`{"headRefOid":"head-42"}`),
				outage,
				okResult(`{"headRefOid":"head-42"}`),
			),
			newRoute(
				containsArgs("pr view 42 --json baseRefName"),
				outage,
				okResult(`{"baseRefName":"main"}`),
				outage,
				okResult(`{"baseRefName":"main"}`),
			),
			checksReadRoute(42, outage, checksPass()),
		)
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 0)
		assertNotContains(t, "stdout", result.stdout, "its head moved")
		assertNotContains(t, "stderr", result.stderr, "could not read its head commit")
		assertNotContains(t, "stderr", result.stderr, "could not read its base branch")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 2 {
			t.Errorf("checks reads = %d, want 2", count)
		}
		headReads := fake.countExact("pr", "view", "42", "--json", "headRefOid")
		if headReads != 4 {
			t.Errorf("head reads = %d, want 4", headReads)
		}
		baseReads := fake.countExact("pr", "view", "42", "--json", "baseRefName")
		if baseReads != 4 {
			t.Errorf("base reads = %d, want 4", baseReads)
		}
		if len(sleeper.delays) != 5 {
			t.Errorf("sleeps = %v, want 5 retry delays", sleeper.delays)
		}
		for _, delay := range sleeper.delays {
			if delay != 2*time.Second {
				t.Errorf("sleeps = %v, want only retry delays", sleeper.delays)
				break
			}
		}
		if !fake.hasCall("merge-async") {
			t.Errorf("PR was not enqueued after the correlated outage cleared")
		}
	})

	t.Run("transient base read during ref verification retries then enqueues", func(t *testing.T) {
		outage := failResult(4, "gh: HTTP 502: Bad Gateway\n")
		fake := newSingle(
			newRoute(
				containsArgs("pr view 42 --json baseRefName"),
				okResult(`{"baseRefName":"main"}`),
				outage,
				okResult(`{"baseRefName":"main"}`),
			),
			checksReadRoute(42, checksPass()),
		)
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 0)
		assertNotContains(t, "stderr", result.stderr, "could not read its base branch")
		if calls := countBaseReads(fake); calls != 3 {
			t.Errorf("base reads = %d, want 3", calls)
		}
		if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
			t.Errorf("sleeps = %v, want one retry delay", sleeper.delays)
		}
		if !fake.hasCall("merge-async") {
			t.Errorf("PR was not enqueued after the transient base read cleared")
		}
	})
}

func TestRunEmptyChecksPayloadWaits(t *testing.T) {
	fake := newSingle(checksReadRoute(42, okResult(`[]`), checksPass()))
	gate := &gateStub{calls: nil, results: nil}
	sleeper := &fakeSleeper{delays: nil, err: nil}

	result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

	assertStatus(t, result, 0)
	if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
		t.Errorf("sleeps = %v, want one retry delay", sleeper.delays)
	}
	if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 2 {
		t.Errorf("checks reads = %d, want 2", count)
	}
}

func TestRunAsyncMergeAndMarker(t *testing.T) {
	t.Run("async merge request shape and status", func(t *testing.T) {
		fake := newSingle(mergeAsyncRoute(42, "pending"))
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 0)
		call, found := fake.callWith("/pulls/42/merge-async")
		if !found {
			t.Fatalf("merge-async call missing: %v", fake.joinedCalls())
		}
		want := []string{
			"api",
			"-X",
			"PUT",
			"repos/{owner}/{repo}/pulls/42/merge-async",
			"-H",
			"X-GitHub-Api-Version: 2026-03-10",
			"-f",
			"merge_action=merge_queue",
			"-f",
			"sha=head-42",
		}
		if !slices.Equal(call, want) {
			t.Errorf("merge-async args = %v, want %v", call, want)
		}
		assertContains(t, "stdout", result.stdout, "PR #42: enqueued (pending)")
	})

	t.Run("empty merge status reports queued", func(t *testing.T) {
		fake := newSingle(newRoute(
			containsArgs("/pulls/42/merge-async"),
			okResult(""),
		))
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "PR #42: enqueued (queued)")
	})

	t.Run("merge request failure refuses without carrying the marker", func(t *testing.T) {
		fake := newSingle(
			closingIssuesRoute(42, 7),
			newRoute(
				containsArgs("/pulls/42/merge-async"),
				failResult(1, "gh: Pull request is not mergeable (HTTP 422)\n"),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "gh: Pull request is not mergeable (HTTP 422)")
		assertContains(t, "stderr", result.stderr, "enqueue request failed")
		if fake.hasCall("closingIssuesReferences") || fake.hasCall("issue view") {
			t.Errorf("marker carry ran after a failed enqueue: %v", fake.joinedCalls())
		}
	})

	t.Run("backport marker is copied after the enqueue", func(t *testing.T) {
		fake := newSingle(
			closingIssuesRoute(42, 7),
			newRoute(
				containsArgs("issue view 7 --json labels"),
				okResult(`{"labels":[{"name":"needs-backport"}]}`),
			),
			newRoute(containsArgs("pr edit 42 --add-label needs-backport"), okResult("")),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 0)
		assertContains(
			t,
			"stdout",
			result.stdout,
			"marked needs-backport (a backport PR will be opened by the backport audit)",
		)
		assertCallOrder(t, fake, "merge-async", "pr edit 42 --add-label needs-backport")
	})

	t.Run("backport marker copy failure is non-fatal", func(t *testing.T) {
		fake := newSingle(
			closingIssuesRoute(42, 7),
			newRoute(
				containsArgs("issue view 7 --json labels"),
				okResult(`{"labels":[{"name":"needs-backport"}]}`),
			),
			newRoute(
				containsArgs("pr edit 42 --add-label needs-backport"),
				failResult(1, "gh: label refused\n"),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.stderr, "gh: label refused")
		assertContains(t, "stderr", result.stderr, "could not copy the marker; the issue label still governs the audit")
		assertNotContains(t, "stdout", result.stdout, "marked needs-backport")
	})

	t.Run("linked issue without the marker is untouched", func(t *testing.T) {
		fake := newSingle(
			closingIssuesRoute(42, 7),
			newRoute(
				containsArgs("issue view 7 --json labels"),
				okResult(`{"labels":[{"name":"bug"}]}`),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 0)
		if fake.hasCall("pr edit") {
			t.Errorf("PR was edited for an unlabeled issue: %v", fake.joinedCalls())
		}
	})

	t.Run("multiple linked issues stop at the first marker", func(t *testing.T) {
		fake := newSingle(
			closingIssuesRoute(42, 7, 8),
			newRoute(
				containsArgs("issue view 7 --json labels"),
				okResult(`{"labels":[]}`),
			),
			newRoute(
				containsArgs("issue view 8 --json labels"),
				okResult(`{"labels":[{"name":"needs-backport"}]}`),
			),
			newRoute(containsArgs("pr edit 42 --add-label needs-backport"), okResult("")),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 0)
		if !fake.hasCall("issue view 7") || !fake.hasCall("issue view 8") {
			t.Errorf("linked issues were not checked in order: %v", fake.joinedCalls())
		}
		if fake.hasCall("issue view 9") {
			t.Errorf("unexpected extra issue read")
		}
	})

	t.Run("unreadable linked issue is skipped for the next one", func(t *testing.T) {
		fake := newSingle(
			closingIssuesRoute(42, 7, 8),
			newRoute(
				containsArgs("issue view 7 --json labels"),
				failResult(1, "gh: labels down\n"),
			),
			newRoute(
				containsArgs("issue view 8 --json labels"),
				okResult(`{"labels":[{"name":"needs-backport"}]}`),
			),
			newRoute(containsArgs("pr edit 42 --add-label needs-backport"), okResult("")),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "marked needs-backport")
		if !fake.hasCall("issue view 8") {
			t.Errorf("next linked issue was not checked: %v", fake.joinedCalls())
		}
	})

	t.Run("closing issue read failure is ignored", func(t *testing.T) {
		fake := newSingle(newRoute(
			containsArgs("pr view 42 --json closingIssuesReferences"),
			failResult(1, "gh: HTTP 500\n"),
		))
		gate := &gateStub{calls: nil, results: nil}

		result := runSingle(t, fake, gate)

		assertStatus(t, result, 0)
		if fake.hasCall("issue view") || fake.hasCall("pr edit") {
			t.Errorf("marker carry used a failed closing-issue read")
		}
	})
}

type queueOutcome struct {
	state  string
	queued bool
}

func queueRoute(pr int, outcomes ...queueOutcome) *ghRoute {
	results := make([]fakeResult, len(outcomes))
	for index, outcome := range outcomes {
		results[index] = okResult(fmt.Sprintf(
			`{"data":{"repository":{"pullRequest":{"state":%q,"isInMergeQueue":%t}}}}`,
			outcome.state,
			outcome.queued,
		))
	}
	return newRoute(containsArgs(fmt.Sprintf("-F n=%d", pr)), results...)
}

var (
	queuedOpen   = queueOutcome{state: "OPEN", queued: true}
	unqueuedOpen = queueOutcome{state: "OPEN", queued: false}
	mergedQueue  = queueOutcome{state: "MERGED", queued: false}
	closedQueue  = queueOutcome{state: "CLOSED", queued: false}
)

func TestRunAdmissionPolling(t *testing.T) {
	t.Run("waits until the PR merges after admission", func(t *testing.T) {
		fake := newMulti([]int{41}, queueRoute(41, queuedOpen, mergedQueue))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), stackOptions(41), fake, gate, sleeper)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "waiting for the merge queue")
		assertContains(t, "stdout", result.stdout, "PR #41: merged")
		assertContains(t, "stdout", result.stdout, "stack landed: 41")
		if !slices.Equal(sleeper.delays, []time.Duration{3 * time.Second}) {
			t.Errorf("sleeps = %v, want one 3s poll delay", sleeper.delays)
		}
	})

	t.Run("admission timeout is not a drop", func(t *testing.T) {
		options := stackOptions(41)
		options.AdmitPolls = 2
		fake := newMulti([]int{41}, queueRoute(41, unqueuedOpen))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), options, fake, gate, sleeper)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "PR #41: the merge queue did not admit it within 2 polls")
		assertNotContains(t, "stderr", result.stderr, "dropped from the merge queue")
		if len(sleeper.delays) != 2 {
			t.Errorf("sleeps = %v, want two poll delays", sleeper.delays)
		}
	})

	t.Run("dropped after admission", func(t *testing.T) {
		fake := newMulti([]int{41}, queueRoute(41, queuedOpen, unqueuedOpen))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), stackOptions(41), fake, gate, sleeper)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "PR #41 was dropped from the merge queue")
		if !slices.Equal(sleeper.delays, []time.Duration{3 * time.Second, 3 * time.Second, 3 * time.Second}) {
			t.Errorf("sleeps = %v, want three poll delays", sleeper.delays)
		}
	})

	t.Run("closed while waiting", func(t *testing.T) {
		fake := newMulti([]int{41}, queueRoute(41, queuedOpen, closedQueue))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), stackOptions(41), fake, gate, sleeper)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "PR #41 was closed while it waited in the merge queue")
		if !slices.Equal(sleeper.delays, []time.Duration{3 * time.Second}) {
			t.Errorf("sleeps = %v, want only the first poll delay", sleeper.delays)
		}
		assertNotContains(t, "stderr", result.stderr, "dropped from the merge queue")
	})

	t.Run("queue read failure refuses", func(t *testing.T) {
		fake := newMulti([]int{41}, newRoute(
			containsArgs("-F n=41"),
			failResult(1, "gh: HTTP 502\n"),
		))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), stackOptions(41), fake, gate, sleeper)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "gh: HTTP 502")
		assertContains(t, "stderr", result.stderr, "could not read its state while it waits in the queue")
		assertNotContains(t, "stderr", result.stderr, "did not admit")
		if len(sleeper.delays) != 0 {
			t.Errorf("sleeps = %v, want none after a queue read failure", sleeper.delays)
		}
	})

	t.Run("cancelled poll sleep stops the wait", func(t *testing.T) {
		fake := newMulti([]int{41}, queueRoute(41, queuedOpen, mergedQueue))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: context.Canceled}

		result := runEnqueue(context.Background(), stackOptions(41), fake, gate, sleeper)

		assertStatus(t, result, 1)
		if !slices.Equal(sleeper.delays, []time.Duration{3 * time.Second}) {
			t.Errorf("sleeps = %v, want the single cancelled poll delay", sleeper.delays)
		}
	})
}

func TestRunValidation(t *testing.T) {
	cases := map[string]Options{
		"single without PR": {
			Mode: ModeSingle, PullRequests: nil, Force: false, RetryDelay: 0, PollDelay: 0,
			SettleDelay: 0, AdmitPolls: 0, APIVersion: "",
		},
		"single with two PRs": {
			Mode: ModeSingle, PullRequests: []int{1, 2}, Force: false, RetryDelay: 0, PollDelay: 0,
			SettleDelay: 0, AdmitPolls: 0, APIVersion: "",
		},
		"stack without PRs": {
			Mode: ModeStack, PullRequests: nil, Force: false, RetryDelay: 0, PollDelay: 0,
			SettleDelay: 0, AdmitPolls: 0, APIVersion: "",
		},
		"native with two PRs": {
			Mode: ModeNativeStack, PullRequests: []int{1, 2}, Force: false, RetryDelay: 0, PollDelay: 0,
			SettleDelay: 0, AdmitPolls: 0, APIVersion: "",
		},
		"zero PR number": {
			Mode: ModeSingle, PullRequests: []int{0}, Force: false, RetryDelay: 0, PollDelay: 0,
			SettleDelay: 0, AdmitPolls: 0, APIVersion: "",
		},
		"unknown mode": {
			Mode: Mode(99), PullRequests: []int{42}, Force: false, RetryDelay: 0, PollDelay: 0,
			SettleDelay: 0, AdmitPolls: 0, APIVersion: "",
		},
		"non-positive admit polls": func() Options {
			options := testOptions(42)
			options.AdmitPolls = 0
			return options
		}(),
		"negative retry delay": func() Options {
			options := testOptions(42)
			options.RetryDelay = -time.Second
			return options
		}(),
		"negative poll delay": func() Options {
			options := testOptions(42)
			options.PollDelay = -time.Second
			return options
		}(),
		"negative settle delay": func() Options {
			options := testOptions(42)
			options.SettleDelay = -time.Second
			return options
		}(),
		"skip review gate with stack": func() Options {
			options := stackOptions(42)
			options.SkipReviewGate = true
			return options
		}(),
		"skip review gate with native stack": func() Options {
			options := nativeOptions(42)
			options.SkipReviewGate = true
			return options
		}(),
	}
	for name, options := range cases {
		t.Run(name, func(t *testing.T) {
			fake := newFakeGH()
			gate := &gateStub{calls: nil, results: nil}

			result := runEnqueue(context.Background(), options, fake, gate, nil)

			assertStatus(t, result, 2)
			assertContains(t, "stderr", result.stderr, "enqueue-pr:")
			if len(fake.calls) != 0 || len(gate.calls) != 0 {
				t.Errorf("usage error called seams: gh=%v gate=%v", fake.joinedCalls(), gate.pullRequests())
			}
		})
	}

	t.Run("retry sleep cancellation stops the retry loop", func(t *testing.T) {
		noReport := failResult(1, "no checks reported\n")
		fake := newSingle(checksReadRoute(42, noReport))
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: context.Canceled}

		result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

		assertStatus(t, result, 1)
		assertNotContains(t, "stdout", result.stdout, "enqueueing")
		assertNotContains(t, "stderr", result.stderr, "could not read its head commit")
		if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
			t.Errorf("sleeps = %v, want the single cancelled retry delay", sleeper.delays)
		}
		if fake.hasCall("--watch") || fake.hasCall("merge-async") {
			t.Errorf("calls after cancelled sleep: %v", fake.joinedCalls())
		}
	})
}

func TestRunCancellationTearsDownBlockingGHChild(t *testing.T) {
	binDir := t.TempDir()
	ticksPath := filepath.Join(binDir, "ticks.txt")
	pidPath := filepath.Join(binDir, "pid.txt")
	script := "#!/bin/sh\n" +
		"echo $$ > \"$ENQUEUE_PR_TEST_PID\"\n" +
		"(while true; do echo child >> \"$ENQUEUE_PR_TEST_TICKS\"; sleep 0.05; done) &\n" +
		"while true; do echo parent >> \"$ENQUEUE_PR_TEST_TICKS\"; sleep 0.05; done\n"
	ghPath := filepath.Join(binDir, "gh")
	testutil.WriteExecutable(t, ghPath, []byte(script))
	t.Setenv(
		"PATH",
		binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
	) //testenv:allow preserves the caller PATH beside the fake gh directory
	t.Setenv("ENQUEUE_PR_TEST_TICKS", ticksPath)
	t.Setenv("ENQUEUE_PR_TEST_PID", pidPath)
	t.Cleanup(func() {
		data, err := os.ReadFile(pidPath)
		if err != nil {
			return
		}
		pid, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
		if convErr != nil || pid <= 0 {
			return
		}
		//testenv:allow cleanup ends a fake child the test started
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		//testenv:allow cleanup ends a fake child the test started
		_ = syscall.Kill(pid, syscall.SIGKILL)
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	options := testOptions(42)
	options.Force = true
	gate := &gateStub{calls: nil, results: nil}
	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- Run(
			ctx,
			options,
			Deps{
				GH:       gh.Default(),
				Gate:     gate.evaluate,
				GateDeps: prreview.Deps{},
				Sleeper:  &fakeSleeper{},
			},
			&stdout,
			&stderr,
		)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, _ := os.ReadFile(ticksPath)
		if bytes.Contains(data, []byte("parent")) && bytes.Contains(data, []byte("child")) {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("the fake gh child never started ticking")
		}
		time.Sleep(20 * time.Millisecond) //testenv:allow waits for the fake child to start ticking
	}
	cancel()
	select {
	case status := <-done:
		if status != 1 {
			t.Errorf("status = %d, want 1 after cancellation", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after context cancellation")
	}
	time.Sleep(300 * time.Millisecond) //testenv:allow negative observation needs a settle window
	before, _ := os.ReadFile(ticksPath)
	time.Sleep(300 * time.Millisecond) //testenv:allow negative observation needs a second window
	after, _ := os.ReadFile(ticksPath)
	if !bytes.Equal(before, after) {
		t.Errorf("fake gh process group kept ticking after cancellation")
	}
}

func TestRunManualStack(t *testing.T) {
	t.Run("lands bottom-up and retargets the upper PR", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			queueRoute(41, queuedOpen, mergedQueue),
			queueRoute(42, queuedOpen, mergedQueue),
		)
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, sleeper)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "stack landed: 41 42")
		assertContains(t, "stdout", result.stdout, "PR #42: retargeting from feat-a to main")
		if !fake.hasCall("pr edit 42 --base main") {
			t.Errorf("upper PR was not retargeted: %v", fake.joinedCalls())
		}
		if fake.hasCall("pr edit 41 --base") {
			t.Errorf("bottom PR was retargeted")
		}
		assertCallOrder(t, fake, "/pulls/41/merge-async", "pr edit 42 --base main")
		assertCallOrder(t, fake, "pr edit 42 --base main", "/pulls/42/merge-async")
		if !fake.hasCall("sha=b42") || !fake.hasCall("sha=a41") {
			t.Errorf("heads were not pinned: %v", fake.joinedCalls())
		}
		if !slices.Equal(sleeper.delays, []time.Duration{3 * time.Second, 3 * time.Second}) {
			t.Errorf("sleeps = %v, want two poll delays", sleeper.delays)
		}
	})

	t.Run("merged PR head branch read failure refuses", func(t *testing.T) {
		fake := newMulti([]int{41},
			stateRoute(41, "MERGED"),
			newRoute(
				containsArgs("pr view 41 --json headRefName"),
				failResult(7, "gh: branch failed after merge\n"),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "gh: branch failed after merge")
		assertNotContains(t, "stdout", result.stdout, "stack landed: 41")
	})

	t.Run("already merged PR is skipped without a queue wait", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			stateRoute(41, "MERGED"),
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(42, "b42"),
			queueRoute(42, queuedOpen, mergedQueue),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "PR #41 is already merged")
		assertContains(t, "stdout", result.stdout, "stack landed: 41 42")
		if fake.hasCall("-F n=41") {
			t.Errorf("already merged PR was polled in the queue")
		}
		// The gate ran only for PR 42 (once before the retarget and twice in the post-retarget recheck).
		if !slices.Equal(gate.pullRequests(), []int{42, 42, 42}) {
			t.Errorf("gate PRs = %v, want [42 42 42]", gate.pullRequests())
		}
	})

	t.Run("refuses a base outside the stack", func(t *testing.T) {
		fake := newMulti([]int{42}, baseRoute(42, "feat-a"))
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(42), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "is based on feat-a, which is not the previous PR in the stack")
		if fake.hasCall("merge-async") || fake.hasCall("pr edit 42 --base") {
			t.Errorf("PR outside stack was mutated: %v", fake.joinedCalls())
		}
	})

	t.Run("stops when retargeting fails", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			queueRoute(41, queuedOpen, mergedQueue),
			newRoute(
				containsArgs("pr edit 42 --base main"),
				failResult(1, "gh: edit refused\n"),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "gh: edit refused")
		assertContains(t, "stderr", result.stderr, "retargeting to main failed")
		if !fake.hasCall("/pulls/41/merge-async") {
			t.Errorf("bottom PR did not enqueue before the retarget: %v", fake.joinedCalls())
		}
		if fake.hasCall("/pulls/42/merge-async") {
			t.Errorf("upper PR enqueued after the failed retarget")
		}
	})

	t.Run("refused upper PR is not retargeted", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			decisionRoute(42, "CHANGES_REQUESTED"),
			queueRoute(41, queuedOpen, mergedQueue),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		if fake.hasCall("pr edit 42 --base") {
			t.Errorf("refused upper PR was retargeted: %v", fake.joinedCalls())
		}
	})

	t.Run("failed enqueue restores the retargeted base", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			queueRoute(41, queuedOpen, mergedQueue),
			queueRoute(42, mergedQueue),
			newRoute(
				containsArgs("/pulls/42/merge-async"),
				failResult(1, "gh: merge refused\n"),
			),
			newRoute(
				containsArgs("pr edit 42 --base feat-a"),
				okResult(""),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		if !fake.hasCall("pr edit 42 --base main") {
			t.Errorf("upper PR was not retargeted: %v", fake.joinedCalls())
		}
		if !fake.hasCall("pr edit 42 --base feat-a") {
			t.Errorf("retargeted base was not restored: %v", fake.joinedCalls())
		}
		if fake.hasCall("-F n=42") {
			t.Errorf("upper PR was polled after its failed enqueue: %v", fake.joinedCalls())
		}
	})

	t.Run("upper PR review requests changes stops the stack", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			decisionRoute(42, "CHANGES_REQUESTED"),
			queueRoute(41, queuedOpen, mergedQueue),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "CHANGES_REQUESTED")
		if !fake.hasCall("/pulls/41/merge-async") {
			t.Errorf("bottom PR did not enqueue: %v", fake.joinedCalls())
		}
		if fake.hasCall("pr checks 42") {
			t.Errorf("upper PR paid for checks after its decision refusal")
		}
		if fake.hasCall("/pulls/42/merge-async") {
			t.Errorf("upper PR enqueued after its decision refusal")
		}
		if fake.hasCall("-F n=42") {
			t.Errorf("upper PR was polled in the queue after its refusal: %v", fake.joinedCalls())
		}
	})

	t.Run("default branch read failure propagates stderr and status", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			containsArgs("repo view --json defaultBranchRef"),
			failResult(9, "gh: repo failed\n"),
		))
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41), fake, gate, nil)

		assertStatus(t, result, 9)
		assertContains(t, "stderr", result.stderr, "gh: repo failed")
		if fake.hasCall("pr view") || fake.hasCall("merge-async") {
			t.Errorf("calls after repo read failure: %v", fake.joinedCalls())
		}
	})

	t.Run("head branch read failure exits 1 with stderr", func(t *testing.T) {
		fake := newMulti([]int{41}, newRoute(
			containsArgs("pr view 41 --json headRefName"),
			failResult(7, "gh: branch failed\n"),
		))
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "gh: branch failed")
		if fake.hasCall("merge-async") {
			t.Errorf("PR enqueued without a head branch")
		}
	})

	t.Run("base branch read failure refuses", func(t *testing.T) {
		fake := newMulti([]int{41}, newRoute(
			containsArgs("pr view 41 --json baseRefName"),
			failResult(5, "gh: base failed\n"),
		))
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "gh: base failed")
		assertContains(t, "stderr", result.stderr, "could not read its base branch")
		if fake.hasCall("merge-async") {
			t.Errorf("PR enqueued without a base branch")
		}
	})
}

type stackFixtureMember struct {
	Number   int     `json:"number"`
	State    string  `json:"state"`
	MergedAt *string `json:"merged_at"`
}

func stackMember(number int, state, mergedAt string) stackFixtureMember {
	var merged *string
	if mergedAt != "" {
		merged = &mergedAt
	}
	return stackFixtureMember{Number: number, State: state, MergedAt: merged}
}

const testStackNumber = 900

func stackRoute(members ...stackFixtureMember) *ghRoute {
	return stackRouteBases([]string{"main"}, members...)
}

func stackRouteBases(bases []string, members ...stackFixtureMember) *ghRoute {
	results := make([]fakeResult, len(bases))
	for index, base := range bases {
		encoded, err := json.Marshal(struct {
			Number int `json:"number"`
			Base   struct {
				Ref string `json:"ref"`
			} `json:"base"`
			PullRequests []stackFixtureMember `json:"pull_requests"`
		}{
			Number: testStackNumber,
			Base: struct {
				Ref string `json:"ref"`
			}{Ref: base},
			PullRequests: members,
		})
		if err != nil {
			panic(err)
		}
		results[index] = okResult(string(encoded))
	}
	return newRoute(
		exactArgs("api", "repos/{owner}/{repo}/stacks/900"),
		results...,
	)
}

func pullStackRoute(pr int) *ghRoute {
	return newRoute(
		exactArgs("api", fmt.Sprintf("repos/{owner}/{repo}/pulls/%d", pr)),
		okResult(fmt.Sprintf(`{"stack":{"number":%d}}`, testStackNumber)),
	)
}

func noStackRoute(pr int) *ghRoute {
	return newRoute(
		exactArgs("api", fmt.Sprintf("repos/{owner}/{repo}/pulls/%d", pr)),
		okResult(`{"state":"OPEN"}`),
	)
}

func TestRunManualStackRetargetRestore(t *testing.T) {
	t.Run("gate refusal after retarget restores the base", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			queueRoute(41, queuedOpen, mergedQueue),
			newRoute(
				containsArgs("pr edit 42 --base feat-a"),
				okResult(""),
			),
		)
		gate := &gateStub{
			calls: nil,
			results: func(call int, options prreview.GateOptions) (int, string) {
				if options.PullRequest == 42 && call >= 5 {
					return 1, "review-gate: PR #42: fail (no-review)\n"
				}
				return 0, ""
			},
		}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "review-gate: PR #42: fail (no-review)")
		if !fake.hasCall("pr edit 42 --base main") {
			t.Errorf("upper PR was not retargeted: %v", fake.joinedCalls())
		}
		if !fake.hasCall("pr edit 42 --base feat-a") {
			t.Errorf("base was not restored after post-retarget gate refusal: %v", fake.joinedCalls())
		}
		if fake.hasCall("/pulls/42/merge-async") {
			t.Errorf("upper PR enqueued after post-retarget gate refusal")
		}
	})

	t.Run("cancellation after retarget restores the base", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		restoreRoute := newRoute(
			containsArgs("pr edit 42 --base feat-a"),
			okResult(""),
		)
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			queueRoute(41, queuedOpen, mergedQueue),
			newRoute(
				containsArgs("pr edit 42 --base main"),
				okResult(""),
			),
			restoreRoute,
		)
		fake.onCall = func(args []string) {
			if strings.Contains(strings.Join(args, " "), "pr edit 42 --base main") {
				cancel()
			}
		}
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(ctx, stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		if restoreRoute.calls != 1 {
			t.Errorf(
				"restore route calls = %d, want 1 (reached after cancel): %v",
				restoreRoute.calls,
				fake.joinedCalls(),
			)
		}
		if fake.countCalls("pr edit 42 --base feat-a") != 1 {
			t.Errorf("base was not restored after cancellation: %v", fake.joinedCalls())
		}
		assertNotContains(t, "stderr", result.stderr, "could not restore base")
	})

	t.Run("enqueue uses the head verified after retarget", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			// Both head reads happen after retargeting: the watch sees the head
			// move between its before and after reads, rewatches, and returns the
			// post-retarget commit. The pre-retarget preflight reads no head.
			headRoute(42, "pre-retarget", "post-retarget", "post-retarget"),
			queueRoute(41, queuedOpen, mergedQueue),
			queueRoute(42, queuedOpen, mergedQueue),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 0)
		if fake.hasCall("sha=pre-retarget") {
			t.Errorf("enqueue submitted the pre-retarget head: %v", fake.joinedCalls())
		}
		if !fake.hasCall("sha=post-retarget") {
			t.Errorf("enqueue did not submit the post-retarget head: %v", fake.joinedCalls())
		}
	})

	t.Run("watch failure after retarget restores the base", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			queueRoute(41, queuedOpen, mergedQueue),
			checksReadRoute(42, checksFail()),
			newRoute(
				containsArgs("pr edit 42 --base feat-a"),
				okResult(""),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		if !fake.hasCall("pr edit 42 --base feat-a") {
			t.Errorf("base was not restored after the post-retarget watch failure: %v", fake.joinedCalls())
		}
		if fake.hasCall("pulls/42/merge-async") {
			t.Errorf("upper PR enqueued after its post-retarget watch failed")
		}
		assertNotContains(t, "stderr", result.stderr, "could not read its head commit")
	})

	t.Run("decision changed after the post-retarget wait restores the base", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			// The pre-retarget preflight reads once; the post-retarget recheck
			// reads once before its watch and once after it.
			decisionRoute(42, "APPROVED", "APPROVED", "CHANGES_REQUESTED"),
			queueRoute(41, queuedOpen, mergedQueue),
			newRoute(
				containsArgs("pr edit 42 --base feat-a"),
				okResult(""),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "CHANGES_REQUESTED")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
			t.Errorf("PR 42 checks reads = %d, want 1 before the post-watch decision refusal", count)
		}
		if !fake.hasCall("pr edit 42 --base feat-a") {
			t.Errorf("base was not restored after the post-watch decision refusal: %v", fake.joinedCalls())
		}
		if fake.hasCall("pulls/42/merge-async") {
			t.Errorf("upper PR enqueued after the post-watch decision refusal")
		}
	})

	t.Run("gate failure after the post-retarget wait restores the base", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			queueRoute(41, queuedOpen, mergedQueue),
			newRoute(
				containsArgs("pr edit 42 --base feat-a"),
				okResult(""),
			),
		)
		gate := &gateStub{
			calls: nil,
			results: func(call int, options prreview.GateOptions) (int, string) {
				// PR #41 makes two calls, and PR #42 reads once before the
				// retarget and once before its post-retarget watch, so its
				// post-watch read is call 5.
				if options.PullRequest == 42 && call >= 5 {
					return 1, "review-gate: PR #42: fail (no-review)\n"
				}
				return 0, ""
			},
		}
		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "review-gate: PR #42: fail (no-review)")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
			t.Errorf("PR 42 checks reads = %d, want 1 before the post-wait gate refusal", count)
		}
		if !fake.hasCall("pr edit 42 --base feat-a") {
			t.Errorf("base was not restored after the post-watch gate refusal: %v", fake.joinedCalls())
		}
		if fake.hasCall("pulls/42/merge-async") {
			t.Errorf("upper PR enqueued after the post-watch gate refusal")
		}
	})

	t.Run("failed retarget edit restores the base", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			queueRoute(41, queuedOpen, mergedQueue),
			newRoute(
				containsArgs("pr edit 42 --base main"),
				failResult(1, "gh: edit failed after applying\n"),
			),
			newRoute(
				containsArgs("pr edit 42 --base feat-a"),
				okResult(""),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		if !fake.hasCall("pr edit 42 --base feat-a") {
			t.Errorf("base was not restored after the failed retarget edit: %v", fake.joinedCalls())
		}
		if fake.countCalls("pulls/42/merge-async") != 0 {
			t.Errorf("upper PR enqueued after the failed retarget edit: %v", fake.joinedCalls())
		}
	})

	t.Run("head branch read failure after retarget restores the base", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			queueRoute(41, queuedOpen, mergedQueue),
			newRoute(
				containsArgs("pr edit 42 --base feat-a"),
				okResult(""),
			),
			newRoute(
				containsArgs("pr view 42 --json headRefName"),
				failResult(7, "gh: branch failed after retarget\n"),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "gh: branch failed after retarget")
		if !fake.hasCall("pr edit 42 --base feat-a") {
			t.Errorf("base was not restored after the post-retarget branch read failure: %v", fake.joinedCalls())
		}
		if fake.hasCall("pulls/42/merge-async") {
			t.Errorf("upper PR enqueued after the post-retarget branch read failure")
		}
	})

	t.Run("conflicting member is refused before retarget", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			conflictRoute(42, "CONFLICTING", "DIRTY"),
			queueRoute(41, queuedOpen, mergedQueue),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "has merge conflicts")
		if !fake.hasCall("/pulls/41/merge-async") {
			t.Errorf("bottom PR did not enqueue: %v", fake.joinedCalls())
		}
		if fake.hasCall("pr edit 42 --base") {
			t.Errorf("conflicting upper PR was retargeted: %v", fake.joinedCalls())
		}
	})
}

func TestRunManualStackRetargetLifecycle(t *testing.T) {
	t.Run("member conflicted after retarget restores the base", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			newRoute(
				containsArgs("pr view 42 --json mergeable,mergeStateStatus"),
				okResult(`{"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN"}`),
				okResult(`{"mergeable":"CONFLICTING","mergeStateStatus":"DIRTY"}`),
				okResult(`{"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN"}`),
			),
			queueRoute(41, queuedOpen, mergedQueue),
			newRoute(
				containsArgs("pr edit 42 --base feat-a"),
				okResult(""),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "has merge conflicts")
		if fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt") != 0 {
			t.Errorf("PR 42 watched checks on a conflicted base")
		}
		if !fake.hasCall("pr edit 42 --base feat-a") {
			t.Errorf("base was not restored after the post-retarget conflict: %v", fake.joinedCalls())
		}
		if fake.hasCall("pulls/42/merge-async") {
			t.Errorf("upper PR enqueued after the post-retarget conflict")
		}
	})

	t.Run("member merged before the post-retarget recheck restores the base", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			stateRoute(42, "OPEN", "MERGED"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			queueRoute(41, queuedOpen, mergedQueue),
			newRoute(
				containsArgs("pr edit 42 --base feat-a"),
				okResult(""),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		if !fake.hasCall("pr edit 42 --base feat-a") {
			t.Errorf("base was not restored after the member merged before the recheck: %v", fake.joinedCalls())
		}
		if fake.hasCall("pulls/42/merge-async") {
			t.Errorf("merged upper PR was enqueued again")
		}
	})

	t.Run("empty head after retarget restores the base", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, ""),
			queueRoute(41, queuedOpen, mergedQueue),
			newRoute(
				containsArgs("pr edit 42 --base feat-a"),
				okResult(""),
			),
		)
		gate := &gateStub{calls: nil, results: nil}
		options := stackOptions(41, 42)
		options.Force = true

		result := runEnqueue(context.Background(), options, fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "could not read its head commit")
		if !fake.hasCall("pr edit 42 --base feat-a") {
			t.Errorf("base was not restored after the empty post-retarget head: %v", fake.joinedCalls())
		}
		if fake.hasCall("pulls/42/merge-async") {
			t.Errorf("upper PR enqueued with an empty head")
		}
	})

	t.Run("force skips the post-retarget check wait", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			queueRoute(41, queuedOpen, mergedQueue),
			queueRoute(42, queuedOpen, mergedQueue),
		)
		gate := &gateStub{calls: nil, results: nil}
		options := stackOptions(41, 42)
		options.Force = true

		result := runEnqueue(context.Background(), options, fake, gate, nil)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "PR #42: skipping check wait (--force)")
		if fake.hasCall("pr checks 42") {
			t.Errorf("check wait ran under --force: %v", fake.joinedCalls())
		}
	})

	t.Run("wait failure after retarget restores the base", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			queueRoute(41, queuedOpen, mergedQueue),
			queueRoute(42, queuedOpen, unqueuedOpen, unqueuedOpen, unqueuedOpen),
			newRoute(
				containsArgs("pr edit 42 --base feat-a"),
				okResult(""),
			),
		)
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, sleeper)

		assertStatus(t, result, 1)
		if !fake.hasCall("pr edit 42 --base feat-a") {
			t.Errorf("base was not restored after queue wait failure: %v", fake.joinedCalls())
		}
	})

	t.Run("restore failure reports the base", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			baseRoute(42, "feat-a"),
			branchRoute(41, "feat-a"),
			branchRoute(42, "feat-b"),
			headRoute(41, "a41"),
			headRoute(42, "b42"),
			queueRoute(41, queuedOpen, mergedQueue),
			newRoute(
				containsArgs("pr edit 42 --base feat-a"),
				failResult(1, "gh: restore refused\n"),
			),
		)
		gate := &gateStub{
			calls: nil,
			results: func(call int, options prreview.GateOptions) (int, string) {
				if options.PullRequest == 42 && call >= 5 {
					return 1, "review-gate: PR #42: fail (no-review)\n"
				}
				return 0, ""
			},
		}

		result := runEnqueue(context.Background(), stackOptions(41, 42), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "could not restore base feat-a")
	})
}

func TestRunNativeStack(t *testing.T) {
	t.Run("lands derived pending members through the top member", func(t *testing.T) {
		fake := newMulti([]int{41, 42, 43},
			pullStackRoute(42),
			stackRoute(
				stackMember(41, "open", ""),
				stackMember(42, "open", ""),
				stackMember(43, "open", ""),
			),
			queueRoute(41, unqueuedOpen, mergedQueue),
			queueRoute(42, unqueuedOpen, mergedQueue),
			queueRoute(43, queuedOpen, mergedQueue),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), nativeOptions(42), fake, gate, nil)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "stack 900: landing 41 42 43")
		assertContains(t, "stdout", result.stdout, "PR #41: resolving")
		assertContains(t, "stdout", result.stdout, "PR #43: stack landing request")
		assertContains(t, "stdout", result.stdout, "PR #43: stack landing accepted (pending)")
		assertContains(t, "stdout", result.stdout, "stack: merged")
		assertContains(t, "stdout", result.stdout, "stack landed: 41 42 43")
		if !fake.hasCall("/pulls/43/merge-async") {
			t.Errorf("landing was not requested through the top PR: %v", fake.joinedCalls())
		}
		if fake.hasCall("/pulls/41/merge-async") || fake.hasCall("/pulls/42/merge-async") {
			t.Errorf("non-top member had a merge request: %v", fake.joinedCalls())
		}
		if !fake.hasCall("sha=head-43") {
			t.Errorf("landing was not pinned to the top head")
		}
		if !slices.Equal(gate.pullRequests(), []int{41, 42, 43, 41, 42, 43}) {
			t.Errorf("gate PRs = %v, want watch then verify order", gate.pullRequests())
		}
		for _, pr := range []int{41, 42, 43} {
			if fake.countExact("pr", "checks", strconv.Itoa(pr), "--json", "name,bucket,startedAt") != 1 {
				t.Errorf("PR %d was not watched exactly once", pr)
			}
		}
	})

	t.Run("skips merged members after a partial landing", func(t *testing.T) {
		fake := newMulti([]int{42, 43},
			pullStackRoute(41),
			stackRoute(
				stackMember(41, "closed", "2026-12-13T00:00:00Z"),
				stackMember(42, "open", ""),
				stackMember(43, "open", ""),
			),
			queueRoute(42, unqueuedOpen, mergedQueue),
			queueRoute(43, queuedOpen, mergedQueue),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "stack 900: landing 42 43")
		assertContains(t, "stdout", result.stdout, "stack landed: 42 43")
		if fake.hasCall("pr view 41") || fake.hasCall("pr checks 41") {
			t.Errorf("merged member was watched: %v", fake.joinedCalls())
		}
		if !fake.hasCall("/pulls/43/merge-async") {
			t.Errorf("landing was not requested through the top pending PR")
		}
	})

	t.Run("already landed stack exits 0", func(t *testing.T) {
		fake := newMulti(nil,
			pullStackRoute(41),
			stackRoute(
				stackMember(41, "closed", "2026-12-13T00:00:00Z"),
				stackMember(42, "closed", "2026-12-13T00:00:00Z"),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "stack 900 is already landed")
		if fake.hasCall("merge-async") {
			t.Errorf("already landed stack requested a merge")
		}
	})

	t.Run("refuses a PR outside a native stack", func(t *testing.T) {
		fake := newMulti(nil, noStackRoute(41))
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "not part of a native stack")
		if fake.hasCall("merge-async") || fake.hasCall("pr checks") {
			t.Errorf("non-stacked PR was processed: %v", fake.joinedCalls())
		}
	})

	t.Run("refuses a member closed without merging", func(t *testing.T) {
		fake := newMulti(nil,
			pullStackRoute(41),
			stackRoute(
				stackMember(41, "open", ""),
				stackMember(42, "closed", ""),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "closed without merging")
		if fake.hasCall("pr checks") || fake.hasCall("merge-async") {
			t.Errorf("stack with a closed member was processed: %v", fake.joinedCalls())
		}
	})

	t.Run("read failures refuse", func(t *testing.T) {
		t.Run("stack handle read failure", func(t *testing.T) {
			fake := newMulti(nil, newRoute(
				exactArgs("api", "repos/{owner}/{repo}/pulls/41"),
				failResult(1, "gh: pull failed\n"),
			))
			gate := &gateStub{calls: nil, results: nil}

			result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

			assertStatus(t, result, 1)
			assertContains(t, "stderr", result.stderr, "gh: pull failed")
			assertContains(t, "stderr", result.stderr, "could not read its stack")
		})

		t.Run("stack members read failure", func(t *testing.T) {
			fake := newMulti(nil,
				pullStackRoute(41),
				newRoute(
					exactArgs("api", "repos/{owner}/{repo}/stacks/900"),
					failResult(1, "gh: stack failed\n"),
				),
			)
			gate := &gateStub{calls: nil, results: nil}

			result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

			assertStatus(t, result, 1)
			assertContains(t, "stderr", result.stderr, "gh: stack failed")
			assertContains(t, "stderr", result.stderr, "stack 900: could not read its members")
		})
	})

	t.Run("incomplete member reads fail closed", func(t *testing.T) {
		for name, body := range map[string]string{
			"absent pull requests":  `{"number":900}`,
			"null pull requests":    `{"number":900,"pull_requests":null}`,
			"missing member state":  `{"number":900,"pull_requests":[{"number":41,"merged_at":null}]}`,
			"empty member state":    `{"number":900,"pull_requests":[{"number":41,"state":"","merged_at":null}]}`,
			"missing member number": `{"number":900,"pull_requests":[{"state":"open","merged_at":null}]}`,
			"zero member number":    `{"number":900,"pull_requests":[{"number":0,"state":"open","merged_at":null}]}`,
			"null member entry":     `{"number":900,"pull_requests":[null]}`,
		} {
			t.Run(name, func(t *testing.T) {
				fake := newMulti(nil,
					pullStackRoute(41),
					newRoute(
						exactArgs("api", "repos/{owner}/{repo}/stacks/900"),
						okResult(body),
					),
				)
				gate := &gateStub{calls: nil, results: nil}

				result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

				assertStatus(t, result, 1)
				assertContains(t, "stderr", result.stderr, "stack 900: could not read its members")
				assertNotContains(t, "stdout", result.stdout, "already landed")
				if fake.hasCall("pr checks") || fake.hasCall("merge-async") {
					t.Errorf("incomplete member read was processed: %v", fake.joinedCalls())
				}
			})
		}
	})

	t.Run("incomplete base reads fail closed", func(t *testing.T) {
		for name, body := range map[string]string{
			"absent base":      `{"number":900,"pull_requests":[{"number":41,"state":"open"}]}`,
			"null base":        `{"number":900,"base":null,"pull_requests":[{"number":41,"state":"open"}]}`,
			"missing base ref": `{"number":900,"base":{},"pull_requests":[{"number":41,"state":"open"}]}`,
			"empty base ref":   `{"number":900,"base":{"ref":""},"pull_requests":[{"number":41,"state":"open"}]}`,
		} {
			t.Run(name, func(t *testing.T) {
				fake := newMulti(nil,
					pullStackRoute(41),
					newRoute(
						exactArgs("api", "repos/{owner}/{repo}/stacks/900"),
						okResult(body),
					),
				)
				gate := &gateStub{calls: nil, results: nil}

				result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

				assertStatus(t, result, 1)
				assertContains(t, "stderr", result.stderr, "stack 900: could not read its members")
				assertNotContains(t, "stdout", result.stdout, "already landed")
				if fake.hasCall("pr checks") || fake.hasCall("merge-async") {
					t.Errorf("incomplete base read was processed: %v", fake.joinedCalls())
				}
			})
		}
	})

	t.Run("empty pull requests array is already landed", func(t *testing.T) {
		fake := newMulti(nil,
			pullStackRoute(41),
			newRoute(
				exactArgs("api", "repos/{owner}/{repo}/stacks/900"),
				okResult(`{"number":900,"pull_requests":[]}`),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "stack 900 is already landed")
		if fake.hasCall("pr checks") || fake.hasCall("merge-async") {
			t.Errorf("empty stack was processed: %v", fake.joinedCalls())
		}
	})

	t.Run("force skips checks but keeps preflights", func(t *testing.T) {
		options := nativeOptions(41)
		options.Force = true
		fake := newMulti([]int{41},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", "")),
			headRoute(41, "a41"),
			queueRoute(41, queuedOpen, mergedQueue),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), options, fake, gate, nil)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "skipping check wait (--force)")
		assertContains(t, "stdout", result.stdout, "stack landed: 41")
		if fake.hasCall("pr checks") {
			t.Errorf("checks ran under --force: %v", fake.joinedCalls())
		}
		if !fake.hasCall("sha=a41") {
			t.Errorf("force landing did not pin the head")
		}
	})

	t.Run("force still refuses a conflict", func(t *testing.T) {
		options := nativeOptions(41)
		options.Force = true
		fake := newMulti([]int{41},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", "")),
			conflictRoute(41, "CONFLICTING", "DIRTY"),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), options, fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "has merge conflicts")
		if fake.hasCall("merge-async") {
			t.Errorf("conflicted member enqueued under --force")
		}
	})
}

func TestRunNativeStackPreflights(t *testing.T) {
	t.Run("stops at the first member whose checks fail", func(t *testing.T) {
		fake := newMulti([]int{41, 42, 43},
			pullStackRoute(41),
			stackRoute(
				stackMember(41, "open", ""),
				stackMember(42, "open", ""),
				stackMember(43, "open", ""),
			),
			checksReadRoute(42, checksFail()),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "PR #42 checks did not pass")
		assertNotContains(t, "stderr", result.stderr, "could not read its head commit")
		if fake.hasCall("pr checks 43") {
			t.Errorf("member after the failed one was watched")
		}
		if fake.hasCall("merge-async") {
			t.Errorf("stack with a failed member was landed")
		}
	})

	t.Run("stops on a member conflict", func(t *testing.T) {
		fake := newMulti([]int{41},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", "")),
			conflictRoute(41, "CONFLICTING", "DIRTY"),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "has merge conflicts")
		if fake.hasCall("pr checks 41") || fake.hasCall("merge-async") {
			t.Errorf("conflicted member was watched or landed")
		}
	})

	t.Run("refuses a decision that changed during the watches", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", ""), stackMember(42, "open", "")),
			decisionRoute(41, "APPROVED", "APPROVED", "CHANGES_REQUESTED"),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "CHANGES_REQUESTED")
		if len(gate.calls) != 2 {
			t.Errorf("gate calls = %d, want the two watch preflights", len(gate.calls))
		}
		if fake.hasCall("merge-async") {
			t.Errorf("stack landed after a decision changed")
		}
	})

	t.Run("refuses a member whose head moved before the request", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", ""), stackMember(42, "open", "")),
			headRoute(41, "a41", "a41", "new-head"),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "PR #41: its head moved to new-head after its watch")
		if fake.hasCall("merge-async") {
			t.Errorf("stack landed with a moved member head")
		}
	})

	t.Run("member without a review refuses at the watch", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", ""), stackMember(42, "open", "")),
		)
		gate := &gateStub{
			calls: nil,
			results: func(_ int, options prreview.GateOptions) (int, string) {
				if options.PullRequest == 41 {
					return 1, "review-gate: PR #41: fail (no-review)\n"
				}
				return 0, ""
			},
		}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "review-gate: PR #41: fail (no-review)")
		if !slices.Equal(gate.pullRequests(), []int{41}) {
			t.Errorf("gate PRs = %v, want [41]", gate.pullRequests())
		}
		if fake.hasCall("pr checks") || fake.hasCall("merge-async") {
			t.Errorf("stack processed after a member failed the gate")
		}
	})

	t.Run("member review disappearing before landing refuses", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", ""), stackMember(42, "open", "")),
		)
		gate := &gateStub{
			calls: nil,
			results: func(call int, _ prreview.GateOptions) (int, string) {
				if call >= 3 {
					return 1, "review-gate: PR #41: fail (no-review)\n"
				}
				return 0, ""
			},
		}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "review-gate: PR #41: fail (no-review)")
		if fake.hasCall("merge-async") {
			t.Errorf("stack landed after a member review disappeared")
		}
	})

	t.Run("landing request failure refuses", func(t *testing.T) {
		fake := newMulti([]int{41},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", "")),
			newRoute(
				containsArgs("/pulls/41/merge-async"),
				failResult(1, "gh: HTTP 422\n"),
			),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "gh: HTTP 422")
		assertContains(t, "stderr", result.stderr, "stack landing request failed")
		if fake.hasCall("-F n=41") {
			t.Errorf("queue was polled after a failed landing request")
		}
	})
}

func TestRunNativeStackQueue(t *testing.T) {
	t.Run("waits while only the top holds the queue entry", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", ""), stackMember(42, "open", "")),
			queueRoute(41, unqueuedOpen, unqueuedOpen, mergedQueue),
			queueRoute(42, queuedOpen, queuedOpen, queuedOpen, mergedQueue),
		)
		gate := &gateStub{calls: nil, results: nil}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, sleeper)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "stack landed: 41 42")
		if len(sleeper.delays) != 3 {
			t.Errorf("sleeps = %v, want three poll delays", sleeper.delays)
		}
	})

	t.Run("waits out a submission the queue has not admitted", func(t *testing.T) {
		options := nativeOptions(41)
		options.AdmitPolls = 6
		fake := newMulti([]int{41, 42},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", ""), stackMember(42, "open", "")),
			queueRoute(41, unqueuedOpen, unqueuedOpen, unqueuedOpen, unqueuedOpen, unqueuedOpen, mergedQueue),
			queueRoute(42, unqueuedOpen, unqueuedOpen, unqueuedOpen, unqueuedOpen, queuedOpen, mergedQueue),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), options, fake, gate, nil)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "stack landed: 41 42")
	})

	t.Run("stack dropped after admission", func(t *testing.T) {
		fake := newMulti([]int{41, 42},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", ""), stackMember(42, "open", "")),
			queueRoute(41, unqueuedOpen),
			queueRoute(42, queuedOpen, unqueuedOpen),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "the stack was dropped from the merge queue")
	})

	t.Run("stack admission timeout is not a drop", func(t *testing.T) {
		options := nativeOptions(41)
		options.AdmitPolls = 1
		fake := newMulti([]int{41, 42},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", ""), stackMember(42, "open", "")),
			queueRoute(41, unqueuedOpen),
			queueRoute(42, unqueuedOpen),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), options, fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "the merge queue did not admit the stack within 1 polls")
		assertNotContains(t, "stderr", result.stderr, "dropped from the merge queue")
	})

	t.Run("single native member admission timeout is not a drop", func(t *testing.T) {
		options := nativeOptions(41)
		options.AdmitPolls = 2
		fake := newMulti([]int{41},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", "")),
			queueRoute(41, unqueuedOpen),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), options, fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "PR #41: the merge queue did not admit it within 2 polls")
		assertNotContains(t, "stderr", result.stderr, "dropped from the merge queue")
	})
}

func TestDefaultOptions(t *testing.T) {
	options := DefaultOptions()

	if options.Mode != ModeSingle || options.PullRequests != nil || options.Force || options.SkipReviewGate {
		t.Errorf("options = %+v, want default single mode", options)
	}
	if options.RetryDelay != 10*time.Second ||
		options.PollDelay != 30*time.Second ||
		options.SettleDelay != 20*time.Second ||
		options.AdmitPolls != 10 ||
		options.APIVersion != "2026-03-10" {
		t.Errorf("options = %+v, want production defaults", options)
	}
}

func TestDefaultDeps(t *testing.T) {
	deps := DefaultDeps()
	if deps.GH == nil || deps.Gate == nil || deps.Sleeper == nil {
		t.Fatalf("DefaultDeps() = %+v, want non-nil production seams", deps)
	}
	if deps.GateDeps.GH == nil || deps.GateDeps.Git == nil ||
		deps.GateDeps.Clock == nil || deps.GateDeps.Sleeper == nil {
		t.Errorf("DefaultDeps().GateDeps = %+v, want production defaults", deps.GateDeps)
	}
	filled := (Deps{}).withDefaults()
	if filled.GH == nil || filled.Gate == nil || filled.Sleeper == nil {
		t.Fatalf("withDefaults(Deps{}) = %+v, want non-nil production seams", filled)
	}
}

func TestRunNilSeams(t *testing.T) {
	var stdout, stderr bytes.Buffer

	status := Run(
		nil, //nolint:staticcheck // exercises the nil-context default
		Options{Mode: ModeSingle, PullRequests: nil},
		Deps{},
		&stdout,
		&stderr,
	)

	assertStatus(t, enqueueResult{status: status, stdout: stdout.String(), stderr: stderr.String()}, 2)
	assertContains(t, "stderr", stderr.String(), "enqueue-pr: expected one pull request number")
}

func TestRunClosedPR(t *testing.T) {
	fake := newSingle(stateRoute(42, "CLOSED"))
	gate := &gateStub{calls: nil, results: nil}

	result := runSingle(t, fake, gate)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "enqueue-pr: PR #42 is closed")
	if len(gate.calls) != 0 {
		t.Errorf("gate calls = %v, want none for a closed PR", gate.pullRequests())
	}
	if fake.hasCall("pr checks") || fake.hasCall("merge-async") {
		t.Errorf("calls = %v, want no checks or merge for a closed PR", fake.joinedCalls())
	}
}

func TestRunEmptyAPIVersionUsesDefault(t *testing.T) {
	options := testOptions(42)
	options.APIVersion = ""
	fake := newSingle()
	gate := &gateStub{calls: nil, results: nil}

	result := runEnqueue(context.Background(), options, fake, gate, nil)

	assertStatus(t, result, 0)
	call, found := fake.callWith("/pulls/42/merge-async")
	if !found {
		t.Fatalf("merge-async call missing: %v", fake.joinedCalls())
	}
	if !slices.Contains(call, "X-GitHub-Api-Version: "+DefaultAPIVersion) {
		t.Errorf("merge-async args = %v, want the default API version", call)
	}
}

func TestRunStateReadFailureDuringFailedWatch(t *testing.T) {
	fake := newSingle(
		newRoute(
			containsArgs("pr view 42 --json state"),
			okResult(`{"state":"OPEN"}`),
			failResult(1, "gh: state down\n"),
		),
		newRoute(
			containsArgs("pr view 42 --json state"),
			okResult(`{"state":"OPEN"}`),
			failResult(1, "gh: state down\n"),
		),
		checksReadRoute(42, checksFail()),
	)
	gate := &gateStub{calls: nil, results: nil}
	sleeper := &fakeSleeper{delays: nil, err: nil}

	result := runEnqueue(context.Background(), testOptions(42), fake, gate, sleeper)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "checks did not pass")
	if !slices.Equal(sleeper.delays, []time.Duration{4 * time.Second}) {
		t.Errorf("sleeps = %v, want one settle delay", sleeper.delays)
	}
}

func TestRunMovedHeadWithUnreadableNewHeadFailsFast(t *testing.T) {
	fake := newSingle(
		newRoute(
			containsArgs("pr view 42 --json headRefOid"),
			okResult(`{"headRefOid":"old-head"}`),
			failResult(1, "gh: head failed\n"),
		),
		checksReadRoute(42, checksPass()),
	)

	result := runSingle(t, fake, nil)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "gh: head failed")
	assertContains(t, "stderr", result.stderr, "could not read its head commit")
	assertNotContains(t, "stdout", result.stdout, "its head moved")
	assertNotContains(t, "stderr", result.stderr, "gave up after")
	if reads := fake.countExact("pr", "view", "42", "--json", "headRefOid"); reads != 2 {
		t.Errorf("head reads = %d, want 2", reads)
	}
	if fake.hasCall("merge-async") {
		t.Errorf("PR was enqueued after an unreadable new head: %v", fake.joinedCalls())
	}
}

func TestRunConflictReadFailureContinues(t *testing.T) {
	fake := newSingle(newRoute(
		containsArgs("pr view 42 --json mergeable,mergeStateStatus"),
		failResult(1, "gh: conflict read down\n"),
	))

	result := runSingle(t, fake, nil)

	assertStatus(t, result, 0)
	if !fake.hasCall("merge-async") {
		t.Errorf("PR was not enqueued after a conflict read failure: %v", fake.joinedCalls())
	}
}

func TestRunChangesRequestedReviewsReadFailure(t *testing.T) {
	fake := newSingle(
		decisionRoute(42, "CHANGES_REQUESTED"),
		newRoute(containsArgs("pr view 42 --json reviews"), failResult(1, "gh: reviews down\n")),
	)

	result := runSingle(t, fake, nil)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "has a CHANGES_REQUESTED review;")
	assertNotContains(t, "stderr", result.stderr, "review from")
	if fake.hasCall("pr checks") || fake.hasCall("merge-async") {
		t.Errorf("calls after a changes-requested refusal: %v", fake.joinedCalls())
	}
}

func TestRunUnreviewedGateCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fake := newSingle()
	var stdout, stderr bytes.Buffer
	gate := func(
		context.Context,
		prreview.GateOptions,
		prreview.Deps,
		io.Writer,
		io.Writer,
	) int {
		cancel()
		return 1
	}

	status := Run(
		ctx,
		testOptions(42),
		Deps{GH: fake, Gate: gate, GateDeps: prreview.Deps{}, Sleeper: &fakeSleeper{}},
		&stdout,
		&stderr,
	)

	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want no diagnostic on cancellation", stderr.String())
	}
	if strings.Contains(stdout.String(), "waiting for checks") {
		t.Errorf("stdout = %q, check wait started after cancellation", stdout.String())
	}
}

func TestRunWaitForChecksCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fake := newSingle(checksReadRoute(42, failResult(1, "no checks reported\n")))
	fake.onCall = func(args []string) {
		if strings.Join(args, " ") == "pr checks 42 --json name,bucket,startedAt" {
			cancel()
		}
	}

	sleeper := &fakeSleeper{delays: nil, err: nil}

	result := runEnqueue(ctx, testOptions(42), fake, nil, sleeper)

	assertStatus(t, result, 1)
	if len(sleeper.delays) != 0 {
		t.Errorf("sleeps = %v, want none after cancelled check wait", sleeper.delays)
	}
	if fake.hasCall("--watch") || fake.hasCall("merge-async") {
		t.Errorf("calls after cancelled check wait: %v", fake.joinedCalls())
	}
}

func TestRunWatchAttemptCancellationAndFollowUpFailures(t *testing.T) {
	const cleanConflict = `{"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN"}`
	const conflicting = `{"mergeable":"CONFLICTING","mergeStateStatus":"DIRTY"}`

	t.Run("watch cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		fake := newSingle(checksReadRoute(42, checksFail()))
		fake.onCall = func(args []string) {
			if strings.Join(args, " ") == "pr checks 42 --json name,bucket,startedAt" {
				cancel()
			}
		}
		sleeper := &fakeSleeper{delays: nil, err: nil}

		result := runEnqueue(ctx, testOptions(42), fake, nil, sleeper)

		assertStatus(t, result, 1)
		if len(sleeper.delays) != 0 {
			t.Errorf("sleeps = %v, want none after watch cancellation", sleeper.delays)
		}
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
			t.Errorf("checks reads = %d, want 1 after cancellation", count)
		}
		assertNotContains(t, "stderr", result.stderr, "could not read its head commit")
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after cancellation: %v", fake.joinedCalls())
		}
	})

	t.Run("settle sleep failure", func(t *testing.T) {
		fake := newSingle(checksReadRoute(42, checksFail()))
		sleeper := &fakeSleeper{delays: nil, err: context.Canceled}

		result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

		assertStatus(t, result, 1)
		if !slices.Equal(sleeper.delays, []time.Duration{4 * time.Second}) {
			t.Errorf("sleeps = %v, want the single settle delay", sleeper.delays)
		}
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
			t.Errorf("checks reads = %d, want 1 after the failed settle sleep", count)
		}
		assertNotContains(t, "stderr", result.stderr, "could not read its head commit")
	})

	t.Run("moved head follow-up wait fails", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "old-head", "new-head"),
			newRoute(
				containsArgs("pr view 42 --json mergeable,mergeStateStatus"),
				okResult(cleanConflict),
				okResult(cleanConflict),
				okResult(conflicting),
			),
			checksReadRoute(42, checksPass()),
		)

		result := runSingle(t, fake, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "has merge conflicts")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
			t.Errorf("checks reads = %d, want 1", count)
		}
		assertNotContains(t, "stderr", result.stderr, "could not read its head commit")
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after the follow-up conflict")
		}
	})

	t.Run("confirmation cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		fake := newSingle(checksReadRoute(42, checksFail(), checksPass()))
		checkCalls := 0
		fake.onCall = func(args []string) {
			if strings.Join(args, " ") == "pr checks 42 --json name,bucket,startedAt" {
				checkCalls++
				if checkCalls == 2 {
					cancel()
				}
			}
		}

		result := runEnqueue(ctx, testOptions(42), fake, nil, nil)

		assertStatus(t, result, 1)
		assertNotContains(t, "stdout", result.stdout, "its checks changed after the watch")
		assertNotContains(t, "stderr", result.stderr, "could not read its head commit")
		if checkCalls != 2 {
			t.Errorf("checks reads = %d, want 2 after confirmation cancellation", checkCalls)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after confirmation cancellation")
		}
	})

	t.Run("changed checks follow-up wait fails", func(t *testing.T) {
		fake := newSingle(
			newRoute(
				containsArgs("pr view 42 --json mergeable,mergeStateStatus"),
				okResult(cleanConflict),
				okResult(cleanConflict),
				okResult(conflicting),
			),
			checksReadRoute(42, checksFail(), checksPass()),
		)

		result := runSingle(t, fake, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.stdout, "its checks changed after the watch; watching again")
		assertContains(t, "stderr", result.stderr, "has merge conflicts")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 2 {
			t.Errorf("checks reads = %d, want 2", count)
		}
		assertNotContains(t, "stderr", result.stderr, "could not read its head commit")
		assertNotContains(t, "stderr", result.stderr, "gave up after")
	})
}

func TestRunMergeResponseDecodeFailure(t *testing.T) {
	fake := newSingle(newRoute(
		containsArgs("/pulls/42/merge-async"),
		okResult("not-json"),
	))

	result := runSingle(t, fake, nil)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "enqueue request failed")
	assertNotContains(t, "stdout", result.stdout, "enqueued (")
}

func TestRunCarryBackportMarkerSkipsAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fake := newSingle(closingIssuesRoute(42, 7))
	fake.onCall = func(args []string) {
		if strings.Contains(strings.Join(args, " "), "/pulls/42/merge-async") {
			cancel()
		}
	}

	result := runEnqueue(ctx, testOptions(42), fake, nil, nil)

	assertStatus(t, result, 0)
	if fake.hasCall("closingIssuesReferences") {
		t.Errorf("marker carry ran after cancellation: %v", fake.joinedCalls())
	}
}

func TestRunCarryBackportMarkerSkipsUnreadableIssueLabels(t *testing.T) {
	fake := newSingle(
		closingIssuesRoute(42, 7),
		newRoute(
			containsArgs("issue view 7 --json labels"),
			failResult(1, "gh: labels down\n"),
		),
	)

	result := runSingle(t, fake, nil)

	assertStatus(t, result, 0)
	if fake.hasCall("pr edit") {
		t.Errorf("marker copied after an unreadable label list: %v", fake.joinedCalls())
	}
}

func TestRunManualStackEmptyBaseRefuses(t *testing.T) {
	fake := newMulti([]int{41}, baseRoute(41, ""))

	result := runEnqueue(context.Background(), stackOptions(41), fake, nil, nil)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "PR #41: could not read its base branch")
	if fake.hasCall("merge-async") {
		t.Errorf("PR enqueued without a base branch: %v", fake.joinedCalls())
	}
}

func TestRunNativeStackWatchFailuresAndQueuedFallback(t *testing.T) {
	t.Run("closed member fails at the watch", func(t *testing.T) {
		fake := newMulti([]int{41},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", "")),
			stateRoute(41, "CLOSED"),
		)

		result := runEnqueue(context.Background(), nativeOptions(41), fake, nil, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "PR #41 is closed")
		if fake.hasCall("pr checks") || fake.hasCall("merge-async") {
			t.Errorf("closed member was watched or landed: %v", fake.joinedCalls())
		}
	})

	t.Run("member changes requested at the watch", func(t *testing.T) {
		fake := newMulti([]int{41},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", "")),
			decisionRoute(41, "CHANGES_REQUESTED"),
			reviewsRoute(41, "[]"),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "CHANGES_REQUESTED")
		if len(gate.calls) != 0 {
			t.Errorf("gate calls = %v, want none", gate.pullRequests())
		}
		if fake.hasCall("pr checks") || fake.hasCall("merge-async") {
			t.Errorf("member was watched or landed: %v", fake.joinedCalls())
		}
	})

	t.Run("member changes requested after prepare head", func(t *testing.T) {
		fake := newMulti([]int{41},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", "")),
			decisionRoute(41, "APPROVED", "CHANGES_REQUESTED"),
			reviewsRoute(41, "[]"),
			checksReadRoute(41, checksPass()),
		)
		gate := &gateStub{calls: nil, results: nil}

		result := runEnqueue(context.Background(), nativeOptions(41), fake, gate, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "CHANGES_REQUESTED")
		if count := strings.Count(result.stderr, "CHANGES_REQUESTED"); count != 1 {
			t.Errorf("CHANGES_REQUESTED diagnostics = %d, want 1; stderr:\n%s", count, result.stderr)
		}
		if len(gate.pullRequests()) != 1 {
			t.Errorf("gate PRs = %v, want one watch preflight", gate.pullRequests())
		}
		if fake.hasCall("merge-async") {
			t.Errorf("member landed after a changed decision: %v", fake.joinedCalls())
		}
	})

	t.Run("force member with unreadable head refuses at the watch", func(t *testing.T) {
		options := nativeOptions(41)
		options.Force = true
		fake := newMulti([]int{41},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", "")),
			newRoute(
				containsArgs("pr view 41 --json headRefOid"),
				failResult(1, "gh: head failed\n"),
			),
		)

		result := runEnqueue(context.Background(), options, fake, nil, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "PR #41: could not read its head commit")
		if count := fake.countCalls("pr view 41 --json headRefOid"); count != 1 {
			t.Errorf("head reads = %d, want 1", count)
		}
		if fake.hasCall("--watch") || fake.hasCall("merge-async") {
			t.Errorf("member processed without a head: %v", fake.joinedCalls())
		}
	})

	t.Run("head read failure before landing refuses", func(t *testing.T) {
		options := nativeOptions(41)
		options.Force = true
		fake := newMulti([]int{41},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", "")),
			newRoute(
				containsArgs("pr view 41 --json headRefOid"),
				okResult(`{"headRefOid":"a41"}`),
				failResult(1, "gh: head failed again\n"),
			),
		)

		result := runEnqueue(context.Background(), options, fake, nil, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "PR #41: could not read its head commit")
		if fake.hasCall("merge-async") {
			t.Errorf("stack landed without a verified head: %v", fake.joinedCalls())
		}
	})

	t.Run("empty landing status reports queued", func(t *testing.T) {
		fake := newMulti([]int{41},
			pullStackRoute(41),
			stackRoute(stackMember(41, "open", "")),
			checksReadRoute(41, checksPass()),
			newRoute(containsArgs("/pulls/41/merge-async"), okResult("")),
			queueRoute(41, queuedOpen, mergedQueue),
		)

		result := runEnqueue(context.Background(), nativeOptions(41), fake, nil, nil)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.stdout, "stack landing accepted (queued)")
	})
}

func TestRunNilContextUsesBackground(t *testing.T) {
	fake := newSingle()
	gate := &gateStub{calls: nil, results: nil}
	var stdout, stderr bytes.Buffer

	status := Run(
		nil, //nolint:staticcheck // exercises the nil-context default
		testOptions(42),
		Deps{GH: fake, Gate: gate.evaluate, GateDeps: prreview.Deps{}, Sleeper: &fakeSleeper{}},
		&stdout,
		&stderr,
	)

	if status != 0 {
		t.Fatalf("status = %d, want 0; stdout:\n%s\nstderr:\n%s", status, stdout.String(), stderr.String())
	}
	if !fake.hasCall("merge-async") {
		t.Errorf("PR was not enqueued with a nil context: %v", fake.joinedCalls())
	}
}

func TestRunNilGHRunnerUsesDefault(t *testing.T) {
	binDir := t.TempDir()
	ghPath := filepath.Join(binDir, "gh")
	testutil.WriteExecutable(t, ghPath, []byte("#!/bin/sh\nprintf '{\"state\":\"MERGED\"}'\n"))
	t.Setenv(
		"PATH",
		binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
	) //testenv:allow preserves the caller PATH beside the fake gh directory
	gate := &gateStub{calls: nil, results: nil}
	var stdout, stderr bytes.Buffer

	status := Run(
		context.Background(),
		testOptions(42),
		Deps{GH: nil, Gate: gate.evaluate, GateDeps: prreview.Deps{}, Sleeper: &fakeSleeper{}},
		&stdout,
		&stderr,
	)

	if status != 0 {
		t.Fatalf("status = %d, want 0; stdout:\n%s\nstderr:\n%s", status, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "PR #42 is already merged") {
		t.Errorf("stdout = %q, want the already-merged message", stdout.String())
	}
	if strings.Contains(stdout.String(), "enqueueing") {
		t.Errorf("stdout = %q, already-merged PR must not be enqueued", stdout.String())
	}
}

func TestRunNilGateUsesDefaultGate(t *testing.T) {
	options := testOptions(42)
	fake := newSingle()
	var stdout, stderr bytes.Buffer

	status := Run(
		context.Background(),
		options,
		Deps{
			GH:       fake,
			Gate:     nil,
			GateDeps: prreview.Deps{Git: failingGit{}},
			Sleeper:  &fakeSleeper{},
		},
		&stdout,
		&stderr,
	)

	if status != 1 {
		t.Fatalf("status = %d, want 1; stdout:\n%s\nstderr:\n%s", status, stdout.String(), stderr.String())
	}
	assertContains(t, "stderr", stderr.String(), "the review gate names what is missing")
	if fake.hasCall("merge-async") {
		t.Errorf("PR was enqueued without a passing gate: %v", fake.joinedCalls())
	}
}

func TestRunNilSleeperUsesRealSleeper(t *testing.T) {
	options := testOptions(42)
	options.RetryDelay = 0
	fake := newSingle(checksReadRoute(
		42,
		failResult(1, "no checks reported\n"),
		checksPass(),
	))
	gate := &gateStub{calls: nil, results: nil}
	var stdout, stderr bytes.Buffer

	status := Run(
		context.Background(),
		options,
		Deps{GH: fake, Gate: gate.evaluate, GateDeps: prreview.Deps{}, Sleeper: nil},
		&stdout,
		&stderr,
	)

	if status != 0 {
		t.Fatalf("status = %d, want 0; stdout:\n%s\nstderr:\n%s", status, stdout.String(), stderr.String())
	}
	if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count < 2 {
		t.Errorf("checks reads = %d, want at least 2 (failed read and retry)", count)
	}
	if !fake.hasCall("merge-async") {
		t.Errorf("PR was not enqueued with a nil sleeper: %v", fake.joinedCalls())
	}
}

func TestRunnerSleepReturnsFalseWhenContextCanceledDuringSleep(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	sleeper := poll.SleeperFunc(func(context.Context, time.Duration) error {
		cancel()
		return nil
	})
	r := &runner{ctx: ctx, sleeper: sleeper}

	if r.sleep(time.Second) {
		t.Fatal("sleep = true, want false when the context ended during the wait")
	}
}

func TestValidateOptionsEdges(t *testing.T) {
	t.Run("empty stack", func(t *testing.T) {
		err := validateOptions(stackOptions())
		if err == nil || !strings.Contains(err.Error(), "expected at least one pull request number") {
			t.Fatalf("err = %v, want the empty-stack validation error", err)
		}
	})

	t.Run("unknown mode", func(t *testing.T) {
		options := testOptions(42)
		options.Mode = Mode(99)
		err := validateOptions(options)
		if err == nil || !strings.Contains(err.Error(), "unknown mode") {
			t.Fatalf("err = %v, want the unknown-mode validation error", err)
		}
	})

	t.Run("zero pull request", func(t *testing.T) {
		err := validateOptions(testOptions(0))
		if err == nil || !strings.Contains(err.Error(), "expected a pull request number: 0") {
			t.Fatalf("err = %v, want the zero pull request validation error", err)
		}
	})

	t.Run("second pull request must be positive", func(t *testing.T) {
		err := validateOptions(stackOptions(41, 0))
		if err == nil || !strings.Contains(err.Error(), "expected a pull request number: 0") {
			t.Fatalf("err = %v, want the second pull request validation error", err)
		}
	})

	t.Run("pull request one accepted", func(t *testing.T) {
		if err := validateOptions(testOptions(1)); err != nil {
			t.Fatalf("err = %v, want pull request 1 accepted", err)
		}
	})

	t.Run("zero delays accepted", func(t *testing.T) {
		options := testOptions(42)
		options.RetryDelay = 0
		options.PollDelay = 0
		options.SettleDelay = 0
		if err := validateOptions(options); err != nil {
			t.Fatalf("err = %v, want zero delays accepted", err)
		}
	})

	for name, setNegative := range map[string]func(*Options){
		"negative retry delay": func(options *Options) {
			options.RetryDelay = -time.Nanosecond
		},
		"negative poll delay": func(options *Options) {
			options.PollDelay = -time.Nanosecond
		},
		"negative settle delay": func(options *Options) {
			options.SettleDelay = -time.Nanosecond
		},
	} {
		t.Run(name, func(t *testing.T) {
			options := testOptions(42)
			setNegative(&options)
			err := validateOptions(options)
			if err == nil || !strings.Contains(err.Error(), "must not be negative") {
				t.Fatalf("err = %v, want a negative-delay validation error", err)
			}
		})
	}
}

func TestRunCustomAPIVersionIsSent(t *testing.T) {
	options := testOptions(42)
	options.APIVersion = "2099-01-01"
	fake := newSingle()
	gate := &gateStub{calls: nil, results: nil}

	result := runEnqueue(context.Background(), options, fake, gate, nil)

	assertStatus(t, result, 0)
	call, found := fake.callWith("/pulls/42/merge-async")
	if !found {
		t.Fatalf("merge-async call missing: %v", fake.joinedCalls())
	}
	if !slices.Contains(call, "X-GitHub-Api-Version: 2099-01-01") {
		t.Errorf("merge-async args = %v, want the custom API version", call)
	}
}

func TestRunLoadPRReadFailureReportsCommandError(t *testing.T) {
	fake := newSingle(newRoute(
		containsArgs("pr view 42 --json state"),
		failResult(1, "gh: state down\n"),
	))
	gate := &gateStub{calls: nil, results: nil}

	result := runSingle(t, fake, gate)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "gh: state down")
	assertContains(t, "stderr", result.stderr, "unexpected state")
	if len(gate.calls) != 0 {
		t.Errorf("gate calls = %v, want none", gate.pullRequests())
	}
	if fake.hasCall("pr checks") || fake.hasCall("merge-async") {
		t.Errorf("calls after a state read failure: %v", fake.joinedCalls())
	}
}

func TestRunUnexpectedPRStateRefuses(t *testing.T) {
	fake := newSingle(stateRoute(42, "DRAFT"))
	gate := &gateStub{calls: nil, results: nil}

	result := runSingle(t, fake, gate)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "unexpected state: DRAFT")
	if len(gate.calls) != 0 {
		t.Errorf("gate calls = %v, want none", gate.pullRequests())
	}
	if fake.hasCall("pr checks") || fake.hasCall("merge-async") {
		t.Errorf("calls for an unexpected state: %v", fake.joinedCalls())
	}
}

func TestRunConflictReadCancellationRefuses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fake := newSingle(newRoute(
		containsArgs("pr view 42 --json mergeable,mergeStateStatus"),
		failResult(1, "gh: conflict read down\n"),
	))
	fake.onCall = func(args []string) {
		if strings.Contains(strings.Join(args, " "), "mergeable,mergeStateStatus") {
			cancel()
		}
	}
	options := testOptions(42)
	options.Force = true
	gate := &gateStub{calls: nil, results: nil}

	result := runEnqueue(ctx, options, fake, gate, nil)

	assertStatus(t, result, 1)
	assertNotContains(t, "stderr", result.stderr, "could not read its review decision")
	if fake.hasCall("merge-async") {
		t.Errorf("PR was enqueued after cancellation: %v", fake.joinedCalls())
	}
}

func TestRunChangesRequestedPartialReviewsDecodeIsUnnameable(t *testing.T) {
	reviews := `[
		{"author":{"login":"reviewer"},"state":"CHANGES_REQUESTED","submittedAt":"2026-12-01T00:00:00Z"},
		{"submittedAt":123}
	]`
	fake := newSingle(
		decisionRoute(42, "CHANGES_REQUESTED"),
		reviewsRoute(42, reviews),
	)
	gate := &gateStub{calls: nil, results: nil}

	result := runSingle(t, fake, gate)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "has a CHANGES_REQUESTED review;")
	assertNotContains(t, "stderr", result.stderr, "review from")
}

func TestRunChangesRequestedScansPastCommentedReview(t *testing.T) {
	reviews := `[
		{"author":{"login":"commenter"},"state":"COMMENTED","submittedAt":"2026-12-01T00:00:00Z"},
		{"author":{"login":"reviewer"},"state":"CHANGES_REQUESTED","submittedAt":"2026-12-02T00:00:00Z"}
	]`
	fake := newSingle(
		decisionRoute(42, "CHANGES_REQUESTED"),
		reviewsRoute(42, reviews),
	)

	result := runSingle(t, fake, nil)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "review from reviewer at 2026-12-02T00:00:00Z")
}

func TestRunChangesRequestedEqualTimestampsUseLaterReview(t *testing.T) {
	reviews := `[
		{"author":{"login":"reviewer"},"state":"APPROVED","submittedAt":"2026-12-01T00:00:00Z"},
		{"author":{"login":"reviewer"},"state":"CHANGES_REQUESTED","submittedAt":"2026-12-01T00:00:00Z"}
	]`
	fake := newSingle(
		decisionRoute(42, "CHANGES_REQUESTED"),
		reviewsRoute(42, reviews),
	)

	result := runSingle(t, fake, nil)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "review from reviewer at 2026-12-01T00:00:00Z")
}

func TestRunUnreviewedGatePassCancellationRefuses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fake := newSingle()
	var stdout, stderr bytes.Buffer
	gate := func(
		context.Context,
		prreview.GateOptions,
		prreview.Deps,
		io.Writer,
		io.Writer,
	) int {
		cancel()
		return 0
	}

	status := Run(
		ctx,
		testOptions(42),
		Deps{GH: fake, Gate: gate, GateDeps: prreview.Deps{}, Sleeper: &fakeSleeper{}},
		&stdout,
		&stderr,
	)

	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if strings.Contains(stdout.String(), "waiting for checks") {
		t.Errorf("stdout = %q, want no check wait after cancellation", stdout.String())
	}
	if fake.hasCall("merge-async") {
		t.Errorf("PR was enqueued after cancellation: %v", fake.joinedCalls())
	}
}

func TestRunHeadReadFailureDuringWatchFailsImmediately(t *testing.T) {
	t.Run("permanent error", func(t *testing.T) {
		fake := newSingle(
			newRoute(
				containsArgs("pr view 42 --json headRefOid"),
				failResult(1, "gh: head failed\n"),
			),
			checksReadRoute(42, checksPass()),
		)

		result := runSingle(t, fake, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "gh: head failed")
		assertContains(t, "stderr", result.stderr, "could not read its head commit")
		assertNotContains(t, "stdout", result.stdout, "its head moved")
		assertNotContains(t, "stderr", result.stderr, "gave up after")
		if reads := fake.countExact("pr", "view", "42", "--json", "headRefOid"); reads != 1 {
			t.Errorf("head reads = %d, want 1", reads)
		}
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 0 {
			t.Errorf("checks reads = %d, want 0", count)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("PR was enqueued after an unreadable head: %v", fake.joinedCalls())
		}
	})

	t.Run("empty head response", func(t *testing.T) {
		fake := newSingle(
			newRoute(
				containsArgs("pr view 42 --json headRefOid"),
				okResult(`{"headRefOid":""}`),
			),
			checksReadRoute(42, checksPass()),
		)

		result := runSingle(t, fake, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "could not read its head commit")
		assertNotContains(t, "stdout", result.stdout, "its head moved")
		assertNotContains(t, "stderr", result.stderr, "gave up after")
		if reads := fake.countExact("pr", "view", "42", "--json", "headRefOid"); reads != 1 {
			t.Errorf("head reads = %d, want 1", reads)
		}
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 0 {
			t.Errorf("checks reads = %d, want 0", count)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("PR was enqueued with an empty head: %v", fake.joinedCalls())
		}
	})
}

func TestRunCarryBackportMarkerSkipsPartialClosingIssuesDecode(t *testing.T) {
	fake := newSingle(newRoute(
		containsArgs("pr view 42 --json closingIssuesReferences"),
		okResult(`{"closingIssuesReferences":[{"number":7},{"number":"bad"}]}`),
	))

	result := runSingle(t, fake, nil)

	assertStatus(t, result, 0)
	if fake.hasCall("issue view") {
		t.Errorf("linked issues were read after a partial decode: %v", fake.joinedCalls())
	}
}

func TestRunCarryBackportMarkerSkipsPartialLabelsDecode(t *testing.T) {
	fake := newSingle(
		closingIssuesRoute(42, 7),
		newRoute(
			containsArgs("issue view 7 --json labels"),
			okResult(`{"labels":[{"name":"needs-backport"},{"name":123}]}`),
		),
	)

	result := runSingle(t, fake, nil)

	assertStatus(t, result, 0)
	if fake.hasCall("pr edit") {
		t.Errorf("marker was copied from a partially decoded label list: %v", fake.joinedCalls())
	}
}

func TestNativeStackNumberZeroOnFailureOrMissingStack(t *testing.T) {
	ctx := context.Background()

	t.Run("read failure", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			exactArgs("api", "repos/{owner}/{repo}/pulls/41"),
			failResult(1, "gh: pull failed\n"),
		))
		r := &runner{ctx: ctx, ghRunner: fake}

		number, found, err := r.nativeStackNumber(41)

		if err == nil || found || number != 0 {
			t.Fatalf("nativeStackNumber = (%d, %t, %v), want (0, false, error)", number, found, err)
		}
	})

	t.Run("missing stack number", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			exactArgs("api", "repos/{owner}/{repo}/pulls/41"),
			okResult(`{"stack":{}}`),
		))
		r := &runner{ctx: ctx, ghRunner: fake}

		number, found, err := r.nativeStackNumber(41)

		if err != nil || found || number != 0 {
			t.Fatalf("nativeStackNumber = (%d, %t, %v), want (0, false, nil)", number, found, err)
		}
	})
}

func TestNativeStackPendingMembersAcceptsNumberOne(t *testing.T) {
	fake := newFakeGH(stackRoute(stackMember(1, "open", "")))
	r := &runner{ctx: context.Background(), ghRunner: fake}

	members, base, ok := r.nativeStackPendingMembers(testStackNumber)

	if !ok || base != "main" || !slices.Equal(members, []int{1}) {
		t.Fatalf("nativeStackPendingMembers = (%v, %q, %t), want ([1], main, true)", members, base, ok)
	}
}

func TestCheckQueueProgressResetsAndDropsAtThreshold(t *testing.T) {
	t.Run("queued poll resets stall", func(t *testing.T) {
		r := &runner{stderr: io.Discard}
		state := &queueWaitState{admitted: true, stalled: 2}

		done := r.checkQueueProgress([]int{41}, queuePoll{queuedAny: true}, 3, state)

		if done {
			t.Fatal("checkQueueProgress dropped a queued poll")
		}
		if state.stalled != 0 {
			t.Fatalf("stalled = %d, want 0", state.stalled)
		}
	})

	t.Run("moved poll resets stall", func(t *testing.T) {
		r := &runner{stderr: io.Discard}
		state := &queueWaitState{admitted: true, stalled: 2}

		done := r.checkQueueProgress([]int{41}, queuePoll{moved: true}, 3, state)

		if done {
			t.Fatal("checkQueueProgress dropped a moved poll")
		}
		if state.stalled != 0 {
			t.Fatalf("stalled = %d, want 0", state.stalled)
		}
	})

	t.Run("no progress drops at threshold", func(t *testing.T) {
		var stderr bytes.Buffer
		r := &runner{stderr: &stderr}
		state := &queueWaitState{admitted: true, stalled: 2}

		if !r.checkQueueProgress([]int{41}, queuePoll{}, 3, state) {
			t.Fatal("checkQueueProgress = false, want a drop at the stalled threshold")
		}
		if state.stalled != 3 {
			t.Fatalf("stalled = %d, want 3", state.stalled)
		}
		assertContains(t, "stderr", stderr.String(), "dropped from the merge queue")
	})
}

func TestPollQueueMembersTracksStateChange(t *testing.T) {
	fake := newFakeGH(queueRoute(41, unqueuedOpen))
	r := &runner{ctx: context.Background(), ghRunner: fake}
	lastStates := []string{"MERGED"}

	poll, ok := r.pollQueueMembers([]int{41}, lastStates)

	if !ok || !poll.moved {
		t.Fatalf("pollQueueMembers = (%+v, %t), want moved true", poll, ok)
	}
	if lastStates[0] != "OPEN" {
		t.Fatalf("lastStates = %v, want [OPEN]", lastStates)
	}
}

func newWatchRunner(
	ctx context.Context,
	fake *fakeGH,
	sleeper *fakeSleeper,
) (*runner, *bytes.Buffer, *bytes.Buffer) {
	if sleeper == nil {
		sleeper = &fakeSleeper{}
	}
	var stdout, stderr bytes.Buffer
	current := &runner{
		ctx:      ctx,
		options:  testOptions(42),
		ghRunner: fake,
		monitor:  checks.NewMonitor(fake),
		sleeper:  sleeper,
		stdout:   &stdout,
		stderr:   &stderr,
	}
	return current, &stdout, &stderr
}

func TestReadNativeStackBaseResults(t *testing.T) {
	t.Run("returns the trunk base", func(t *testing.T) {
		fake := newFakeGH(stackRoute(stackMember(41, "open", "")))
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		base, err := current.readNativeStackBase(testStackNumber)

		if base != "main" || err != nil || stderr.Len() != 0 {
			t.Fatalf("readNativeStackBase = (%q, %v), stderr %q", base, err, stderr.String())
		}
	})

	t.Run("read error returns the command error", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			exactArgs("api", "repos/{owner}/{repo}/stacks/900"),
			failResult(1, "gh: stack down\n"),
		))
		current, _, _ := newWatchRunner(context.Background(), fake, nil)

		base, err := current.readNativeStackBase(testStackNumber)

		if base != "" || err == nil {
			t.Fatalf("readNativeStackBase = (%q, %v), want empty and error", base, err)
		}
		if text := proc.Stderr(err); text != "gh: stack down\n" {
			t.Errorf("stderr = %q, want gh: stack down", text)
		}
	})

	t.Run("empty base returns empty without error", func(t *testing.T) {
		for name, body := range map[string]string{
			"absent base": `{}`,
			"empty ref":   `{"base":{"ref":""}}`,
		} {
			t.Run(name, func(t *testing.T) {
				fake := newFakeGH(newRoute(
					exactArgs("api", "repos/{owner}/{repo}/stacks/900"),
					okResult(body),
				))
				current, _, _ := newWatchRunner(context.Background(), fake, nil)

				base, err := current.readNativeStackBase(testStackNumber)

				if base != "" || err != nil {
					t.Fatalf("readNativeStackBase = (%q, %v), want empty and nil", base, err)
				}
			})
		}
	})
}

func TestVerifyNativeStackBaseActions(t *testing.T) {
	t.Run("same base is stable", func(t *testing.T) {
		fake := newFakeGH(stackRoute(stackMember(41, "open", "")))
		current, stdout, _ := newWatchRunner(context.Background(), fake, nil)

		if action := current.verifyNativeStackBase(testStackNumber, "main"); action != watchRefsStable {
			t.Fatalf("verifyNativeStackBase = %v, want watchRefsStable", action)
		}
		if stdout.Len() != 0 {
			t.Errorf("stdout = %q, want empty", stdout.String())
		}
	})

	t.Run("transient trunk base read retries", func(t *testing.T) {
		outage := failResult(4, "gh: HTTP 502: Bad Gateway\n")
		fake := newFakeGH(newRoute(
			exactArgs("api", "repos/{owner}/{repo}/stacks/900"),
			outage,
			okResult(`{"base":{"ref":"main"}}`),
		))
		sleeper := &fakeSleeper{}
		current, stdout, stderr := newWatchRunner(context.Background(), fake, sleeper)

		if action := current.verifyNativeStackBase(testStackNumber, "main"); action != watchRefsStable {
			t.Fatalf("verifyNativeStackBase = %v, want watchRefsStable", action)
		}
		if stdout.Len() != 0 || stderr.Len() != 0 {
			t.Errorf("stdout = %q, stderr = %q, want empty", stdout.String(), stderr.String())
		}
		if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
			t.Errorf("sleeps = %v, want one retry delay", sleeper.delays)
		}
	})

	t.Run("moved base fails with retry diagnostic", func(t *testing.T) {
		fake := newFakeGH(stackRouteBases([]string{"release/1.0"}, stackMember(41, "open", "")))
		current, stdout, _ := newWatchRunner(context.Background(), fake, nil)

		if action := current.verifyNativeStackBase(testStackNumber, "main"); action != watchRefsFail {
			t.Fatalf("verifyNativeStackBase = %v, want watchRefsFail", action)
		}
		assertContains(
			t,
			"stdout",
			stdout.String(),
			"its trunk base moved from main to release/1.0; run the landing again",
		)
	})

	t.Run("base read failure fails", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			exactArgs("api", "repos/{owner}/{repo}/stacks/900"),
			failResult(1, "gh: stack down\n"),
		))
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		if action := current.verifyNativeStackBase(testStackNumber, "main"); action != watchRefsFail {
			t.Fatalf("verifyNativeStackBase = %v, want watchRefsFail", action)
		}
		assertContains(t, "stderr", stderr.String(), "could not read its trunk base")
	})
}

func TestReadWatchBaseResults(t *testing.T) {
	t.Run("returns base on success", func(t *testing.T) {
		fake := newFakeGH(baseRoute(42, "main"))
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		base, ok := current.readWatchBase(42)

		if base != "main" || !ok || stderr.Len() != 0 {
			t.Fatalf("readWatchBase = (%q, %t), stderr %q", base, ok, stderr.String())
		}
	})

	t.Run("rejects empty base", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			okResult(`{"baseRefName":""}`),
		))
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		base, ok := current.readWatchBase(42)

		if base != "" || ok {
			t.Fatalf("readWatchBase = (%q, %t), want empty and false", base, ok)
		}
		assertContains(t, "stderr", stderr.String(), "could not read its base branch")
	})

	t.Run("reports command stderr on read error", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			failResult(1, "gh: base down\n"),
		))
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		base, ok := current.readWatchBase(42)

		if base != "" || ok {
			t.Fatalf("readWatchBase = (%q, %t), want empty and false", base, ok)
		}
		assertContains(t, "stderr", stderr.String(), "gh: base down")
		assertContains(t, "stderr", stderr.String(), "could not read its base branch")
	})

	t.Run("canceled context returns false without diagnostic", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		fake := newFakeGH()
		current, _, stderr := newWatchRunner(ctx, fake, nil)

		base, ok := current.readWatchBase(42)

		if base != "" || ok || stderr.Len() != 0 {
			t.Fatalf("readWatchBase = (%q, %t), stderr %q", base, ok, stderr.String())
		}
	})
}

func TestReadWatchHeadResults(t *testing.T) {
	t.Run("returns head on success", func(t *testing.T) {
		fake := newFakeGH(headRoute(42, "head"))
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		head, ok := current.readWatchHead(42)

		if head != "head" || !ok || stderr.Len() != 0 {
			t.Fatalf("readWatchHead = (%q, %t), stderr %q", head, ok, stderr.String())
		}
	})

	t.Run("transient read failure exhausts retries and reports stderr", func(t *testing.T) {
		outage := failResult(4, "gh: HTTP 502: Bad Gateway\n")
		fake := newFakeGH(newRoute(
			containsArgs("pr view 42 --json headRefOid"),
			outage,
		))
		sleeper := &fakeSleeper{}
		current, _, stderr := newWatchRunner(context.Background(), fake, sleeper)

		head, ok := current.readWatchHead(42)

		if head != "" || ok {
			t.Fatalf("readWatchHead = (%q, %t), want empty and false", head, ok)
		}
		assertContains(t, "stderr", stderr.String(), "gh: HTTP 502")
		assertContains(t, "stderr", stderr.String(), "could not read its head commit")
		if reads := fake.countExact("pr", "view", "42", "--json", "headRefOid"); reads != waitForChecksAttempts+1 {
			t.Errorf("head reads = %d, want %d", reads, waitForChecksAttempts+1)
		}
		if len(sleeper.delays) != waitForChecksAttempts {
			t.Errorf("sleeps = %d, want %d", len(sleeper.delays), waitForChecksAttempts)
		}
	})

	t.Run("permanent read error fails immediately with command stderr", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			containsArgs("pr view 42 --json headRefOid"),
			failResult(1, "gh: head forbidden\n"),
		))
		sleeper := &fakeSleeper{}
		current, _, stderr := newWatchRunner(context.Background(), fake, sleeper)

		head, ok := current.readWatchHead(42)

		if head != "" || ok {
			t.Fatalf("readWatchHead = (%q, %t), want empty and false", head, ok)
		}
		assertContains(t, "stderr", stderr.String(), "gh: head forbidden")
		assertContains(t, "stderr", stderr.String(), "could not read its head commit")
		assertNotContains(t, "stderr", stderr.String(), "its head moved")
		if reads := fake.countExact("pr", "view", "42", "--json", "headRefOid"); reads != 1 {
			t.Errorf("head reads = %d, want 1", reads)
		}
		if len(sleeper.delays) != 0 {
			t.Errorf("sleeps = %v, want none", sleeper.delays)
		}
	})

	t.Run("empty head response fails immediately", func(t *testing.T) {
		for name, body := range map[string]string{
			"empty head":   `{"headRefOid":""}`,
			"missing head": `{}`,
		} {
			t.Run(name, func(t *testing.T) {
				fake := newFakeGH(newRoute(
					containsArgs("pr view 42 --json headRefOid"),
					okResult(body),
				))
				sleeper := &fakeSleeper{}
				current, _, stderr := newWatchRunner(context.Background(), fake, sleeper)

				head, ok := current.readWatchHead(42)

				if head != "" || ok {
					t.Fatalf("readWatchHead = (%q, %t), want empty and false", head, ok)
				}
				assertContains(t, "stderr", stderr.String(), "could not read its head commit")
				assertNotContains(t, "stderr", stderr.String(), "its head moved")
				if reads := fake.countExact("pr", "view", "42", "--json", "headRefOid"); reads != 1 {
					t.Errorf("head reads = %d, want 1", reads)
				}
				if len(sleeper.delays) != 0 {
					t.Errorf("sleeps = %v, want none", sleeper.delays)
				}
			})
		}
	})

	t.Run("interrupted retry sleep stops without diagnostic", func(t *testing.T) {
		outage := failResult(4, "gh: HTTP 502: Bad Gateway\n")
		fake := newFakeGH(newRoute(
			containsArgs("pr view 42 --json headRefOid"),
			outage,
		))
		sleeper := &fakeSleeper{err: context.Canceled}
		current, _, stderr := newWatchRunner(context.Background(), fake, sleeper)

		head, ok := current.readWatchHead(42)

		if head != "" || ok || stderr.Len() != 0 {
			t.Fatalf("readWatchHead = (%q, %t), stderr %q", head, ok, stderr.String())
		}
		if len(sleeper.delays) != 1 || len(fake.calls) != 1 {
			t.Errorf("sleeps = %v, reads = %d, want one of each", sleeper.delays, len(fake.calls))
		}
	})

	t.Run("canceled context returns false without diagnostic", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		fake := newFakeGH()
		current, _, stderr := newWatchRunner(ctx, fake, nil)

		head, ok := current.readWatchHead(42)

		if head != "" || ok || stderr.Len() != 0 {
			t.Fatalf("readWatchHead = (%q, %t), stderr %q", head, ok, stderr.String())
		}
	})
}

func TestWatchAttemptBaseFailureReturnsFinished(t *testing.T) {
	fake := newSingle(newRoute(
		containsArgs("pr view 42 --json baseRefName"),
		failResult(1, "gh: base down\n"),
		okResult(`{"baseRefName":"main"}`),
	))
	current, _, _ := newWatchRunner(context.Background(), fake, nil)

	head, finished, ok := current.watchAttempt(42)

	if head != "" || !finished || ok {
		t.Fatalf("watchAttempt = (%q, %t, %t), want empty, true, false", head, finished, ok)
	}
}

func TestWatchAttemptOnBaseActions(t *testing.T) {
	t.Run("ref verification failure is fatal", func(t *testing.T) {
		fake := newSingle(newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			failResult(1, "gh: base down\n"),
		))
		current, _, _ := newWatchRunner(context.Background(), fake, nil)

		head, finished, ok := current.watchAttemptOnBase(42, "main", true, 0)

		if head != "" || !finished || ok {
			t.Fatalf("watchAttemptOnBase = (%q, %t, %t), want empty, true, false", head, finished, ok)
		}
	})

	t.Run("canceled pending sleep is fatal", func(t *testing.T) {
		fake := newSingle(checksReadRoute(42, checksPending()))
		current, _, _ := newWatchRunner(context.Background(), fake, &fakeSleeper{err: context.Canceled})

		head, finished, ok := current.watchAttemptOnBase(42, "main", true, 0)

		if head != "" || !finished || ok {
			t.Fatalf("watchAttemptOnBase = (%q, %t, %t), want empty, true, false", head, finished, ok)
		}
	})
}

func TestAcquireSnapshotActions(t *testing.T) {
	t.Run("cancelled context fails", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		fake := newSingle()
		current, _, _ := newWatchRunner(ctx, fake, nil)
		attempts := 0

		snapshot, action := current.acquireSnapshot(42, "main", &attempts)

		if action != snapshotFail || snapshot.Required != checks.RequiredPending ||
			len(snapshot.MissingRequired) != 0 || len(snapshot.FailedRequired) != 0 {
			t.Fatalf("acquireSnapshot = (%+v, %v), want zero snapshot and snapshotFail", snapshot, action)
		}
	})

	t.Run("success resets retry attempts", func(t *testing.T) {
		fake := newSingle()
		current, _, _ := newWatchRunner(context.Background(), fake, nil)
		attempts := 5

		snapshot, action := current.acquireSnapshot(42, "main", &attempts)

		if action != snapshotReady || attempts != 0 || snapshot.Required != checks.RequiredPass {
			t.Fatalf(
				"acquireSnapshot = (%+v, %v), attempts %d; want ready pass and reset attempts",
				snapshot,
				action,
				attempts,
			)
		}
	})
}

func TestVerifyWatchRefsActions(t *testing.T) {
	t.Run("moved head with conflict fails", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "new-head"),
			conflictRoute(42, "CONFLICTING", "DIRTY"),
		)
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		head, action := current.verifyWatchRefs(42, "old-head", "main", true, 0)

		if head != "" || action != watchRefsFail {
			t.Fatalf("verifyWatchRefs = (%q, %v), want empty and watchRefsFail", head, action)
		}
		assertContains(t, "stderr", stderr.String(), "has merge conflicts")
	})

	t.Run("moved head without conflict retries attempt", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "new-head"),
			conflictRoute(42, "MERGEABLE", "CLEAN"),
		)
		current, stdout, _ := newWatchRunner(context.Background(), fake, nil)

		head, action := current.verifyWatchRefs(42, "old-head", "main", true, 0)

		if head != "" || action != watchRefsRetryAttempt {
			t.Fatalf("verifyWatchRefs = (%q, %v), want empty and watchRefsRetryAttempt", head, action)
		}
		assertContains(t, "stdout", stdout.String(), "its head moved to new-head")
	})

	t.Run("untracked base returns stable head", func(t *testing.T) {
		fake := newSingle(headRoute(42, "head"))
		current, _, _ := newWatchRunner(context.Background(), fake, nil)

		head, action := current.verifyWatchRefs(42, "head", "main", false, 0)

		if head != "head" || action != watchRefsStable {
			t.Fatalf("verifyWatchRefs = (%q, %v), want head and watchRefsStable", head, action)
		}
	})

	t.Run("transient head read error retries without reporting a move", func(t *testing.T) {
		outage := failResult(4, "gh: HTTP 502: Bad Gateway\n")
		fake := newSingle(newRoute(
			containsArgs("pr view 42 --json headRefOid"),
			outage,
			okResult(`{"headRefOid":"head"}`),
		))
		sleeper := &fakeSleeper{}
		current, stdout, stderr := newWatchRunner(context.Background(), fake, sleeper)

		head, action := current.verifyWatchRefs(42, "head", "main", false, 0)

		if head != "head" || action != watchRefsStable {
			t.Fatalf("verifyWatchRefs = (%q, %v), want head and watchRefsStable", head, action)
		}
		assertNotContains(t, "stdout", stdout.String(), "its head moved")
		assertNotContains(t, "stderr", stderr.String(), "could not read its head commit")
		if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
			t.Errorf("sleeps = %v, want one retry delay", sleeper.delays)
		}
	})

	t.Run("transient base read error retries", func(t *testing.T) {
		outage := failResult(4, "gh: HTTP 502: Bad Gateway\n")
		fake := newSingle(
			headRoute(42, "head"),
			newRoute(
				containsArgs("pr view 42 --json baseRefName"),
				outage,
				okResult(`{"baseRefName":"main"}`),
			),
		)
		sleeper := &fakeSleeper{}
		current, _, stderr := newWatchRunner(context.Background(), fake, sleeper)

		head, action := current.verifyWatchRefs(42, "head", "main", true, 0)

		if head != "head" || action != watchRefsStable {
			t.Fatalf("verifyWatchRefs = (%q, %v), want head and watchRefsStable", head, action)
		}
		assertNotContains(t, "stderr", stderr.String(), "could not read its base branch")
		if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
			t.Errorf("sleeps = %v, want one retry delay", sleeper.delays)
		}
	})

	t.Run("base read error fails with command stderr", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "head"),
			newRoute(
				containsArgs("pr view 42 --json baseRefName"),
				failResult(1, "gh: base down\n"),
			),
		)
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		head, action := current.verifyWatchRefs(42, "head", "main", true, 0)

		if head != "" || action != watchRefsFail {
			t.Fatalf("verifyWatchRefs = (%q, %v), want empty and watchRefsFail", head, action)
		}
		assertContains(t, "stderr", stderr.String(), "gh: base down")
		assertContains(t, "stderr", stderr.String(), "could not read its base branch")
	})

	t.Run("empty base fails", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "head"),
			newRoute(
				containsArgs("pr view 42 --json baseRefName"),
				okResult(`{"baseRefName":""}`),
			),
		)
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		head, action := current.verifyWatchRefs(42, "head", "main", true, 0)

		if head != "" || action != watchRefsFail {
			t.Fatalf("verifyWatchRefs = (%q, %v), want empty and watchRefsFail", head, action)
		}
		assertContains(t, "stderr", stderr.String(), "could not read its base branch")
	})

	t.Run("canceled base read fails", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fake := newSingle(headRoute(42, "head"))
		fake.onCall = cancelOnNthBaseRead(cancel, 1)
		current, _, stderr := newWatchRunner(ctx, fake, nil)

		head, action := current.verifyWatchRefs(42, "head", "main", true, 0)

		if head != "" || action != watchRefsFail {
			t.Fatalf("verifyWatchRefs = (%q, %v), want empty and watchRefsFail", head, action)
		}
		assertNotContains(t, "stderr", stderr.String(), "could not read its base branch")
	})

	t.Run("interrupted head retry fails", func(t *testing.T) {
		outage := failResult(4, "gh: HTTP 502: Bad Gateway\n")
		fake := newSingle(newRoute(
			containsArgs("pr view 42 --json headRefOid"),
			outage,
		))
		sleeper := &fakeSleeper{err: context.Canceled}
		current, _, stderr := newWatchRunner(context.Background(), fake, sleeper)

		head, action := current.verifyWatchRefs(42, "head", "main", false, 0)

		if head != "" || action != watchRefsFail || stderr.Len() != 0 {
			t.Fatalf("verifyWatchRefs = (%q, %v), stderr %q", head, action, stderr.String())
		}
	})
}

func TestSettleFailedAttemptOutcomes(t *testing.T) {
	t.Run("empty head confirms as moved", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, ""),
			conflictRoute(42, "MERGEABLE", "CLEAN"),
		)
		current, stdout, _ := newWatchRunner(context.Background(), fake, &fakeSleeper{})

		head, finished, ok := current.settleFailedAttempt(42, "", "main", []string{"lint"}, false)

		if head != "" || finished || ok {
			t.Fatalf("settleFailedAttempt = (%q, %t, %t), want empty, false, false", head, finished, ok)
		}
		assertContains(t, "stdout", stdout.String(), "its head moved to ?; watching the new commit")
	})

	t.Run("moved head with conflict is fatal", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "new-head"),
			conflictRoute(42, "CONFLICTING", "DIRTY"),
		)
		current, stdout, stderr := newWatchRunner(context.Background(), fake, &fakeSleeper{})

		head, finished, ok := current.settleFailedAttempt(42, "old-head", "main", []string{"lint"}, false)

		if head != "" || !finished || ok {
			t.Fatalf("settleFailedAttempt = (%q, %t, %t), want empty, true, false", head, finished, ok)
		}
		assertContains(t, "stdout", stdout.String(), "its head moved to new-head")
		assertContains(t, "stderr", stderr.String(), "has merge conflicts")
	})

	t.Run("base move retries without confirmation read", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "head"),
			newRoute(
				containsArgs("pr view 42 --json baseRefName"),
				okResult(`{"baseRefName":"release/1.0"}`),
			),
			checksReadRoute(42, checksPass()),
		)
		current, stdout, _ := newWatchRunner(context.Background(), fake, &fakeSleeper{})

		head, finished, ok := current.settleFailedAttempt(42, "head", "main", []string{"lint"}, true)

		if head != "" || finished || ok {
			t.Fatalf("settleFailedAttempt = (%q, %t, %t), want empty, false, false", head, finished, ok)
		}
		assertContains(t, "stdout", stdout.String(), "its base moved to release/1.0")
		assertNotContains(t, "stdout", stdout.String(), "its checks changed after the watch")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 0 {
			t.Errorf("checks reads = %d, want 0 after a base move", count)
		}
	})

	t.Run("changed confirmation with conflict is fatal", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "head"),
			conflictRoute(42, "CONFLICTING", "DIRTY"),
			checksReadRoute(42, checksPass()),
		)
		current, stdout, stderr := newWatchRunner(context.Background(), fake, &fakeSleeper{})

		head, finished, ok := current.settleFailedAttempt(42, "head", "main", []string{"lint"}, false)

		if head != "" || !finished || ok {
			t.Fatalf("settleFailedAttempt = (%q, %t, %t), want empty, true, false", head, finished, ok)
		}
		assertContains(t, "stdout", stdout.String(), "its checks changed after the watch; watching again")
		assertContains(t, "stderr", stderr.String(), "has merge conflicts")
	})
}

func TestVerifySettleBaseActions(t *testing.T) {
	t.Run("read error fails with command stderr", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			failResult(1, "gh: base down\n"),
		))
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		action := current.verifySettleBase(42, "main")

		if action != watchRefsFail {
			t.Fatalf("verifySettleBase = %v, want watchRefsFail", action)
		}
		assertContains(t, "stderr", stderr.String(), "gh: base down")
		assertContains(t, "stderr", stderr.String(), "could not read its base branch")
	})

	t.Run("empty base fails", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			okResult(`{"baseRefName":""}`),
		))
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		action := current.verifySettleBase(42, "main")

		if action != watchRefsFail {
			t.Fatalf("verifySettleBase = %v, want watchRefsFail", action)
		}
		assertContains(t, "stderr", stderr.String(), "could not read its base branch")
	})

	t.Run("moved base retries", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			okResult(`{"baseRefName":"release/1.0"}`),
		))
		current, stdout, _ := newWatchRunner(context.Background(), fake, nil)

		action := current.verifySettleBase(42, "main")

		if action != watchRefsRetryAttempt {
			t.Fatalf("verifySettleBase = %v, want watchRefsRetryAttempt", action)
		}
		assertContains(t, "stdout", stdout.String(), "its base moved to release/1.0")
	})

	t.Run("same base is stable", func(t *testing.T) {
		fake := newFakeGH(baseRoute(42, "main"))
		current, _, _ := newWatchRunner(context.Background(), fake, nil)

		action := current.verifySettleBase(42, "main")

		if action != watchRefsStable {
			t.Fatalf("verifySettleBase = %v, want watchRefsStable", action)
		}
	})
}

func cancelOnNthBaseRead(cancel context.CancelFunc, target int) func([]string) {
	calls := 0
	return func(args []string) {
		if strings.Join(args, " ") != "pr view 42 --json baseRefName" {
			return
		}
		calls++
		if calls == target {
			cancel()
		}
	}
}

func countBaseReads(fake *fakeGH) int {
	calls := 0
	for _, call := range fake.joinedCalls() {
		if call == "pr view 42 --json baseRefName" {
			calls++
		}
	}
	return calls
}

func TestVerifyWatchRefsHeadReadFailures(t *testing.T) {
	t.Run("interrupted head retry sleep fails refs", func(t *testing.T) {
		outage := failResult(4, "gh: HTTP 502: Bad Gateway\n")
		fake := newFakeGH(newRoute(
			containsArgs("pr view 42 --json headRefOid"),
			outage,
		))
		sleeper := &fakeSleeper{err: context.Canceled}
		current, _, _ := newWatchRunner(context.Background(), fake, sleeper)

		head, action := current.verifyWatchRefs(42, "head", "main", false, 0)

		if head != "" || action != watchRefsFail {
			t.Fatalf("verifyWatchRefs = (%q, %v), want empty and watchRefsFail", head, action)
		}
	})

	t.Run("canceled context fails refs", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		current, _, _ := newWatchRunner(ctx, newFakeGH(), nil)

		head, action := current.verifyWatchRefs(42, "head", "main", false, 0)

		if head != "" || action != watchRefsFail {
			t.Fatalf("verifyWatchRefs = (%q, %v), want empty and watchRefsFail", head, action)
		}
	})
}

func TestVerifyNativeStackBaseReadFailures(t *testing.T) {
	t.Run("interrupted trunk retry sleep fails", func(t *testing.T) {
		outage := failResult(4, "gh: HTTP 502: Bad Gateway\n")
		fake := newFakeGH(newRoute(
			exactArgs("api", "repos/{owner}/{repo}/stacks/900"),
			outage,
		))
		sleeper := &fakeSleeper{err: context.Canceled}
		current, _, stderr := newWatchRunner(context.Background(), fake, sleeper)

		if action := current.verifyNativeStackBase(testStackNumber, "main"); action != watchRefsFail {
			t.Fatalf("verifyNativeStackBase = %v, want watchRefsFail", action)
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("empty trunk base fails with diagnostic", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			exactArgs("api", "repos/{owner}/{repo}/stacks/900"),
			okResult(`{"base":{}}`),
		))
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		if action := current.verifyNativeStackBase(testStackNumber, "main"); action != watchRefsFail {
			t.Fatalf("verifyNativeStackBase = %v, want watchRefsFail", action)
		}
		assertContains(t, "stderr", stderr.String(), "could not read its trunk base")
	})
}
