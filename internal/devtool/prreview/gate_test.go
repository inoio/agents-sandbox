package prreview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

var (
	gateHeadSHA     = strings.Repeat("1", 40)
	gateBaseSHA     = strings.Repeat("2", 40)
	gateReviewedSHA = strings.Repeat("3", 40)
	gateOtherSHA    = strings.Repeat("4", 40)
)

type gateView struct {
	HeadRefOid   string `json:"headRefOid"`
	BaseRefName  string `json:"baseRefName"`
	BaseRefOid   string `json:"baseRefOid"`
	ChangedFiles int    `json:"changedFiles"`
}

type fakeGateGH struct {
	view                           gateView
	viewError                      error
	headAfter                      string
	headError                      error
	files                          []gh.ChangedFile
	filesError                     error
	reviews                        []gh.Review
	reviewsError                   error
	comments                       []gh.IssueComment
	commentsError                  error
	runner                         string
	runnerError                    error
	permissions                    map[string]string
	permissionErrors               map[string]error
	threadPages                    map[string]string
	threadsError                   error
	checksOutput                   string
	checksError                    error
	checksCalled                   bool
	checksWaitForDeadline          bool
	headAfterChecks                string
	headErrorAfterChecks           error
	headWaitForDeadlineAfterChecks bool
	calls                          []string
}

func newFakeGateGH() *fakeGateGH {
	fake := &fakeGateGH{}
	fake.view = gateView{
		HeadRefOid:   gateHeadSHA,
		BaseRefName:  "main",
		BaseRefOid:   gateBaseSHA,
		ChangedFiles: 0,
	}
	fake.files = []gh.ChangedFile{changedFile("internal/thing.go", "")}
	fake.runner = "inoio"
	fake.permissions = map[string]string{
		"inoio":         "admin",
		"magro":         "admin",
		"maintainer":    "write",
		"driveby":       "read",
		"reviewer[bot]": "write",
	}
	fake.permissionErrors = map[string]error{}
	fake.threadPages = map[string]string{}
	fake.checksOutput = `[{"name":"codecov/patch","bucket":"pass"}]`
	return fake
}

func (f *fakeGateGH) Run(ctx context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	if len(args) < 2 {
		return "", errors.New("fake gh: unexpected call: " + strings.Join(args, " "))
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if args[0] == "pr" && args[1] == "view" {
		return f.viewPullRequest(ctx, args)
	}
	if args[0] == "pr" && args[1] == "checks" {
		f.checksCalled = true
		if f.checksWaitForDeadline {
			<-ctx.Done()
			return "", ctx.Err()
		}
		if f.checksError != nil {
			return "", f.checksError
		}
		return f.checksOutput, nil
	}
	if args[0] != "api" {
		return "", errors.New("fake gh: unexpected call: " + strings.Join(args, " "))
	}
	switch {
	case args[1] == "graphql":
		query, variables := unitGraphQLArgs(args)
		if !strings.Contains(query, "reviewThreads") {
			return "", errors.New("fake gh: unexpected query: " + query)
		}
		if f.threadsError != nil {
			return "", f.threadsError
		}
		if page, ok := f.threadPages[variables["cursor"]]; ok {
			return page, nil
		}
		return unitThreadsPageJSON(nil, false, ""), nil
	case args[1] == "user":
		if f.runnerError != nil {
			return "", f.runnerError
		}
		payload := struct {
			Login string `json:"login"`
		}{Login: f.runner}
		return gateJSON(payload), nil
	case strings.Contains(args[1], "/collaborators/") && strings.HasSuffix(args[1], "/permission"):
		parts := strings.Split(args[1], "/")
		login := parts[len(parts)-2]
		if err := f.permissionErrors[login]; err != nil {
			return "", err
		}
		if permission, ok := f.permissions[login]; ok {
			payload := struct {
				Permission string `json:"permission"`
			}{Permission: permission}
			return gateJSON(payload), nil
		}
		return "", &proc.Error{Stderr: "gh: Not Found (HTTP 404)\n", ExitCode: 1}
	case strings.HasSuffix(args[1], "/files"):
		if f.filesError != nil {
			return "", f.filesError
		}
		return gateSlurped(f.files), nil
	case strings.HasSuffix(args[1], "/reviews"):
		if f.reviewsError != nil {
			return "", f.reviewsError
		}
		return gateSlurped(f.reviews), nil
	case strings.Contains(args[1], "/issues/") && strings.HasSuffix(args[1], "/comments"):
		if f.commentsError != nil {
			return "", f.commentsError
		}
		return gateSlurped(f.comments), nil
	default:
		return "", errors.New("fake gh: unexpected call: " + strings.Join(args, " "))
	}
}

func (f *fakeGateGH) viewPullRequest(ctx context.Context, args []string) (string, error) {
	hasBase := strings.Contains(strings.Join(args, " "), "baseRefOid")
	if hasBase {
		if f.viewError != nil {
			return "", f.viewError
		}
		return gateJSON(f.view), nil
	}
	if f.checksCalled && f.headWaitForDeadlineAfterChecks {
		<-ctx.Done()
		return "", ctx.Err()
	}
	if f.checksCalled && f.headErrorAfterChecks != nil {
		return "", f.headErrorAfterChecks
	}
	if f.headError != nil {
		return "", f.headError
	}
	head := f.view.HeadRefOid
	if f.checksCalled && f.headAfterChecks != "" {
		head = f.headAfterChecks
	} else if f.headAfter != "" {
		head = f.headAfter
	}
	payload := struct {
		HeadRefOid string `json:"headRefOid"`
	}{HeadRefOid: head}
	return gateJSON(payload), nil
}

type fakeGateGit struct {
	insideWorkTree  bool
	commits         map[string]bool
	fetchErrors     map[string]error
	fetchMakes      map[string]bool
	toplevel        string
	toplevelError   error
	diffNames       map[string][]string
	diffErrors      map[string]error
	attrOutput      string
	attrError       error
	checkAttrInputs []string
	config          map[string]string
	configErrors    map[string]error
	mergeTrees      map[string]string
	mergeConflicts  map[string]bool
	mergeErrors     map[string]error
	calls           []string
}

func newFakeGateGit() *fakeGateGit {
	fake := &fakeGateGit{}
	fake.insideWorkTree = true
	fake.commits = map[string]bool{gateHeadSHA: true, gateBaseSHA: true}
	fake.fetchErrors = map[string]error{}
	fake.fetchMakes = map[string]bool{}
	fake.toplevel = "/repo"
	fake.diffNames = map[string][]string{
		gateBaseSHA + ".." + gateHeadSHA: {"internal/thing.go"},
	}
	fake.diffErrors = map[string]error{}
	fake.config = map[string]string{}
	fake.configErrors = map[string]error{}
	fake.mergeTrees = map[string]string{}
	fake.mergeConflicts = map[string]bool{}
	fake.mergeErrors = map[string]error{}
	return fake
}

//nolint:gocyclo,cyclop // the fake mirrors the gate's small git command surface
func (f *fakeGateGit) Run(_ context.Context, _ string, args ...string) (string, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	if len(args) == 0 {
		return "", errors.New("fake git: empty command")
	}
	switch args[0] {
	case "rev-parse":
		if len(args) > 1 && args[1] == "--is-inside-work-tree" {
			if !f.insideWorkTree {
				return "", &proc.Error{Stderr: "fatal: not a git repository\n", ExitCode: 128}
			}
			return "true", nil
		}
		if len(args) > 1 && args[1] == "--show-toplevel" {
			if f.toplevelError != nil {
				return "", f.toplevelError
			}
			return f.toplevel, nil
		}
	case "cat-file":
		if len(args) == 3 && args[1] == "-e" {
			object := strings.TrimSuffix(args[2], "^{commit}")
			if f.commits[object] {
				return "", nil
			}
			return "", &proc.Error{Stderr: "fatal: missing object\n", ExitCode: 128}
		}
	case "fetch":
		if len(args) == 4 && args[1] == "--quiet" && args[2] == "origin" {
			object := args[3]
			if f.fetchMakes[object] {
				f.commits[object] = true
			}
			if err := f.fetchErrors[object]; err != nil {
				return "", err
			}
			return "", nil
		}
	case "diff":
		from, to := args[len(args)-2], args[len(args)-1]
		key := from + ".." + to
		if err := f.diffErrors[key]; err != nil {
			return "", err
		}
		return strings.Join(f.diffNames[key], "\n"), nil
	case "config":
		if len(args) == 3 && args[1] == "--get" {
			setting := args[2]
			if err := f.configErrors[setting]; err != nil {
				return "", err
			}
			if value, ok := f.config[setting]; ok {
				return value, nil
			}
			return "", &proc.Error{ExitCode: 1}
		}
	case "-c":
		if len(args) == 6 && args[1] == "merge.renormalize=false" &&
			args[2] == "merge-tree" && args[3] == "--write-tree" {
			commit := args[5]
			if err := f.mergeErrors[commit]; err != nil {
				return "", err
			}
			if f.mergeConflicts[commit] {
				return "", &proc.Error{Stderr: "CONFLICT\n", ExitCode: 1}
			}
			return f.mergeTrees[commit], nil
		}
	}
	return "", errors.New("fake git: unexpected call: " + strings.Join(args, " "))
}

func (f *fakeGateGit) RunInput(_ context.Context, _ string, input string, args ...string) (string, error) {
	f.calls = append(f.calls, strings.Join(args, " ")+" <stdin>")
	if len(args) == 3 && args[0] == "check-attr" && args[1] == "merge" && args[2] == "--stdin" {
		if f.attrError != nil {
			return "", f.attrError
		}
		f.checkAttrInputs = append(f.checkAttrInputs, input)
		if f.attrOutput != "" {
			return f.attrOutput, nil
		}
		lines := []string{}
		for line := range strings.SplitSeq(input, "\n") {
			if line != "" {
				lines = append(lines, line+": merge: unspecified")
			}
		}
		return strings.Join(lines, "\n"), nil
	}
	return "", errors.New("fake git: unexpected input call: " + strings.Join(args, " "))
}

type gateFixture struct {
	gh             *fakeGateGH
	git            *fakeGateGit
	hasCode        bool
	classifyError  error
	classifiedPath [][]string
}

func newGateFixture() *gateFixture {
	return &gateFixture{
		gh:             newFakeGateGH(),
		git:            newFakeGateGit(),
		hasCode:        true,
		classifyError:  nil,
		classifiedPath: nil,
	}
}

func (f *gateFixture) deps() Deps {
	return Deps{
		GH:      f.gh,
		Git:     f.git,
		Clock:   fixedStateClock(),
		Sleeper: nil,
		Classifier: func(_ context.Context, paths []string) (bool, error) {
			f.classifiedPath = append(f.classifiedPath, slices.Clone(paths))
			if f.classifyError != nil {
				return false, f.classifyError
			}
			return f.hasCode, nil
		},
	}
}

func (f *gateFixture) run(options GateOptions) (int, string) {
	var stdout, stderr bytes.Buffer
	code := Gate(context.Background(), options, f.deps(), &stdout, &stderr)
	return code, stdout.String()
}

func (f *gateFixture) evaluate(options GateOptions) GateResult {
	return EvaluateGate(context.Background(), options, f.deps())
}

func (f *gateFixture) setDiff(from, to string, paths ...string) {
	f.git.diffNames[from+".."+to] = paths
}

func (f *gateFixture) setThreads(unresolved int) {
	nodes := make([]map[string]any, 0, unresolved)
	for index := range unresolved {
		nodes = append(
			nodes,
			unitThreadNode("PRRT_"+string(rune('a'+index)), "internal/thing.go", index+1, false, "Fix"),
		)
	}
	f.gh.threadPages[""] = unitThreadsPageJSON(nodes, false, "")
}

func (f *gateFixture) setCopiedReviewTrees() {
	f.git.commits[gateReviewedSHA] = true
	f.git.mergeTrees[gateReviewedSHA] = "tree-same"
	f.git.mergeTrees[gateHeadSHA] = "tree-same"
	f.setDiff(gateBaseSHA, gateReviewedSHA, "internal/thing.go")
}

func changedFile(filename, previous string) gh.ChangedFile {
	file := gh.ChangedFile{}
	file.Filename = filename
	file.PreviousFilename = previous
	return file
}

func gateReview(login, commit, body string) gh.Review {
	review := gh.Review{}
	userType := "User"
	if strings.HasSuffix(login, "[bot]") {
		userType = "Bot"
	}
	review.User = gh.User{Login: login, Type: userType}
	review.State = "COMMENTED"
	review.CommitID = commit
	review.Body = body
	return review
}

func gateApprovedReview(login, commit, body string) gh.Review {
	review := gateReview(login, commit, body)
	review.State = "APPROVED"
	return review
}

func delegatedGateReview(commit string) gh.Review {
	return gateReview(
		"inoio",
		commit,
		"<!-- review-record source=delegated sha="+commit+" -->\n\nNo defects found.",
	)
}

func gateComment(body string) gh.IssueComment {
	comment := gh.IssueComment{}
	comment.User = gh.User{Login: gateCoderabbitLogin, Type: "Bot"}
	comment.Body = body
	return comment
}

func gateRiskBlock(coverageLine string) string {
	return "<!-- final_review_risk_start -->\n" + coverageLine + "\n<!-- final_review_risk_end -->\n"
}

func gateCoverageMarker(commit, kind string) string {
	return "<!-- final_review_risk_coverage:{\"sourceCommitId\":\"" + commit +
		"\",\"coveredCommitId\":\"" + commit + "\",\"kind\":\"" + kind + "\"} -->"
}

func gateSummaryBody(commit string) string {
	return "<!-- coderabbit-ai-generated:v1 -->\n" +
		"<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
		gateRiskBlock(gateCoverageMarker(commit, "reviewed")) +
		"No actionable comments were generated in the recent review."
}

func gateActiveSkipBody(extra string) string {
	return "<!-- coderabbit-ai-generated:v1 -->\n\n" +
		"<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
		"<!-- This is an auto-generated comment: skip review by coderabbit.ai -->\n\n" +
		"> [!IMPORTANT]\n> ## Review skipped\n>\n" +
		"> Auto reviews are limited based on label configuration.\n\n" +
		"<!-- end of auto-generated comment: skip review by coderabbit.ai -->\n\n" +
		"<!-- autopilot:start -->\n- [ ] Autofix\n<!-- autopilot:end -->\n" +
		extra
}

func gateRetainedSkipSummaryBody(commit string) string {
	return "<!-- coderabbit-ai-generated:v1 -->\n\n" +
		"<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
		"<!-- review_stack_entry_start -->\n\n" +
		"<a href=\"https://app.coderabbit.ai/change-stack/inoio/agents-sandbox/pull/1322\">Explain Change</a>\n\n" +
		"<!-- review_stack_entry_end -->\n" +
		"<!-- This is an auto-generated comment: skip review by coderabbit.ai -->\n\n" +
		"> [!IMPORTANT]\n> ## Review skipped\n>\n" +
		"> Auto incremental reviews are disabled on this repository.\n\n" +
		"<!-- end of auto-generated comment: skip review by coderabbit.ai -->\n\n" +
		"<!-- recent_review_status_start -->\n\n" +
		"No actionable comments were generated in the recent review.\n\n" +
		"<!-- recent_review_status_end -->\n" +
		"<strong>Merge Risk:</strong> High · previous review\n\n" +
		gateRiskBlock(gateCoverageMarker(commit, "reviewed")) +
		"**Architecture findings**\n" +
		"- **Minor:** Retained skip summary finding.\n"
}

func gateJSON(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func gateSlurped[T any](items []T) string {
	if items == nil {
		items = []T{}
	}
	return gateJSON([][]T{items})
}

func assertGatePass(t *testing.T, code int, stdout, reason string) {
	t.Helper()
	if code != 0 {
		t.Errorf("exit = %d, want 0; stdout=%q", code, stdout)
	}
	want := "review-gate: PR #42: pass (" + reason + ")\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

func assertGateFail(t *testing.T, code int, stdout, clause, nextMentions string) {
	t.Helper()
	if code != 1 {
		t.Errorf("exit = %d, want 1; stdout=%q", code, stdout)
	}
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("stdout has %d lines, want 2:\n%s", len(lines), stdout)
	}
	if want := "review-gate: PR #42: fail (" + clause + ")"; lines[0] != want {
		t.Errorf("verdict = %q, want %q", lines[0], want)
	}
	const prefix = "review-gate: PR #42: next: "
	if !strings.HasPrefix(lines[1], prefix) {
		t.Errorf("next = %q, want prefix %q", lines[1], prefix)
	}
	if action := strings.TrimPrefix(lines[1], prefix); !strings.Contains(action, nextMentions) {
		t.Errorf("next = %q, want it to mention %q", action, nextMentions)
	}
}

func TestGateClauseTwoSources(t *testing.T) {
	t.Parallel()

	t.Run("trivial docs-only PR passes without reading reviews", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.hasCode = false
		f.gh.files = []gh.ChangedFile{changedFile("docs/configuration/networking.md", "")}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "trivial: no code change")
		if len(f.classifiedPath) != 1 ||
			!slices.Equal(f.classifiedPath[0], []string{"docs/configuration/networking.md"}) {
			t.Errorf("classified paths = %v", f.classifiedPath)
		}
		for _, call := range f.gh.calls {
			if strings.Contains(call, "pulls/42/reviews") || call == "api user" {
				t.Errorf("trivial pass read reviews or runner: %q", call)
			}
		}
	})

	t.Run("non-trivial PR without a review fails no-review", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "no-review", "request a review")
	})

	t.Run("CodeRabbit review at the head passes", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1")}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("empty-bodied APPROVED CodeRabbit review is a record", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{gateApprovedReview("coderabbitai[bot]", gateHeadSHA, "")}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("empty-bodied COMMENTED CodeRabbit review is no source", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateHeadSHA, "")}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "no-review", "request a review")
	})

	t.Run("CodeRabbit summary comment at the head is a hosted record", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.files = []gh.ChangedFile{changedFile("internal/sandbox/network/proxy.go", "")}
		f.gh.comments = []gh.IssueComment{
			gateComment(gateSummaryBody(gateHeadSHA)),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("stale CodeRabbit summary comment does not cover a high-risk path", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.files = []gh.ChangedFile{changedFile("internal/sandbox/network/proxy.go", "")}
		f.gh.reviews = []gh.Review{delegatedGateReview(gateHeadSHA)}
		f.gh.comments = []gh.IssueComment{
			gateComment(gateSummaryBody(gateBaseSHA)),
		}
		f.git.mergeTrees[gateHeadSHA] = "tree-head"
		f.git.mergeTrees[gateBaseSHA] = "tree-base"
		f.setDiff(gateBaseSHA, gateHeadSHA, "internal/sandbox/network/proxy.go")

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "hosted-review-required", "CodeRabbit")
	})

	t.Run("rate-limit summary notice with reviewed risk block is not a review", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		body := "<!-- coderabbit-ai-generated:v1 -->\n" +
			"<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
			"<!-- This is an auto-generated comment: rate limited by coderabbit.ai -->\n\n" +
			"> [!WARNING]\n> ## Review limit reached\n>\n" +
			"> **Next included review available in 41 minutes.**\n\n" +
			"<!-- end of auto-generated comment: rate limited by coderabbit.ai -->\n\n" +
			gateRiskBlock(gateCoverageMarker(gateHeadSHA, "reviewed"))
		f.gh.comments = []gh.IssueComment{gateComment(body)}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "no-review", "request a review")
	})

	t.Run("active skip notice with injected coverage marker outside risk block is not a review", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.comments = []gh.IssueComment{
			gateComment(
				gateActiveSkipBody(gateCoverageMarker(gateHeadSHA, "reviewed") + "\n"),
			),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "no-review", "request a review")
	})

	t.Run("reviewed summary retaining a closed skip section is a record", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.comments = []gh.IssueComment{
			gateComment(gateRetainedSkipSummaryBody(gateHeadSHA)),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("every active notice branch is not a review", func(t *testing.T) {
		t.Parallel()
		notices := []string{
			"<!-- This is an auto-generated comment: rate limited by coderabbit.ai -->\n",
			"<!-- This is an auto-generated comment: skip review by coderabbit.ai -->\n" +
				"<!-- end of auto-generated comment: skip review by coderabbit.ai -->\n",
			"> ## Review limit reached\n",
			"> ## Review skipped\n<!-- end of auto-generated comment: skip review by coderabbit.ai -->\n",
			"> ## Too many files!\n",
		}
		for _, notice := range notices {
			f := newGateFixture()
			body := "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
				notice + gateCoverageMarker(gateHeadSHA, "reviewed") + "\n"
			f.gh.comments = []gh.IssueComment{gateComment(body)}

			code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

			assertGateFail(t, code, stdout, "no-review", "request a review")
		}
	})

	t.Run("quoted or fenced summary marker is not a review", func(t *testing.T) {
		t.Parallel()
		bodies := map[string]string{
			"quoted": "> <!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n",
			"fenced": "```\n<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n```\n",
		}
		for name, body := range bodies {
			f := newGateFixture()
			f.gh.comments = []gh.IssueComment{
				gateComment(
					body + gateRiskBlock(gateCoverageMarker(gateHeadSHA, "reviewed")),
				),
			}

			code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

			if code != 1 || !strings.Contains(stdout, "fail (no-review)") {
				t.Errorf("%s: exit=%d stdout=%q, want no-review", name, code, stdout)
			}
		}
	})

	t.Run("summary quoting the notice wording is a review", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		body := gateSummaryBody(gateHeadSHA) + "\n" +
			"> [!NOTE]\n> The docs quote \"rate limited by coderabbit.ai\",\n" +
			"> \"skip review by coderabbit.ai\", and \"Review limit reached\" as notice wording.\n"
		f.gh.comments = []gh.IssueComment{gateComment(body)}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("quoted coverage marker is not a review", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		body := "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
			"<!-- final_review_risk_start -->\n" +
			"> " + gateCoverageMarker(gateHeadSHA, "reviewed") + "\n" +
			"<!-- final_review_risk_end -->\n"
		f.gh.comments = []gh.IssueComment{gateComment(body)}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "no-review", "request a review")
	})

	t.Run("quoted coverage marker before the real marker does not hide it", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		body := "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
			"<!-- final_review_risk_start -->\n" +
			"The marker shape is:\n\n```\n" +
			gateCoverageMarker(gateBaseSHA, "reviewed") + "\n" +
			"```\n\n" +
			gateCoverageMarker(gateHeadSHA, "reviewed") + "\n" +
			"<!-- final_review_risk_end -->\n"
		f.gh.comments = []gh.IssueComment{gateComment(body)}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("partial coverage summary is not a review", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		body := "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
			gateRiskBlock(gateCoverageMarker(gateHeadSHA, "partial"))
		f.gh.comments = []gh.IssueComment{gateComment(body)}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "no-review", "request a review")
	})

	t.Run("marker posted by a trusted recorder counts", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.files = []gh.ChangedFile{changedFile("internal/sandbox/network/proxy.go", "")}
		f.gh.reviews = []gh.Review{
			gateReview(
				"maintainer",
				gateHeadSHA,
				"<!-- review-record source=greptile sha="+gateHeadSHA+" -->\n\nConfidence 4/5.",
			),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from greptile")
	})

	t.Run("marker rules reject quoted, stale, bot, and read-only records", func(t *testing.T) {
		t.Parallel()
		cases := map[string]gh.Review{
			"owner reply quoting marker": gateReview(
				"inoio",
				gateHeadSHA,
				"Resolved in abc123. The record looks like <!-- review-record source=greptile sha="+
					gateHeadSHA+" --> .",
			),
			"marker sha is not the review commit": gateReview(
				"inoio",
				gateHeadSHA,
				"<!-- review-record source=greptile sha="+gateBaseSHA+" -->\n\nAdopted a stale report.",
			),
			"marker posted by a bot": gateReview(
				"reviewer[bot]",
				gateHeadSHA,
				"<!-- review-record source=greptile sha="+gateHeadSHA+" -->",
			),
			"marker from a read-only account": gateReview(
				"driveby",
				gateHeadSHA,
				"<!-- review-record source=greptile sha="+gateHeadSHA+" -->",
			),
			"human from a read-only account": gateReview("driveby", gateHeadSHA, "LGTM."),
			"unrelated bot":                  gateReview("dependabot[bot]", gateHeadSHA, "Bumps lodash."),
			"runner COMMENTED without marker": gateReview(
				"inoio",
				gateHeadSHA,
				"Fixed in "+gateHeadSHA+".",
			),
		}
		for name, review := range cases {
			f := newGateFixture()
			f.gh.reviews = []gh.Review{review}

			code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

			if code != 1 || !strings.Contains(stdout, "fail (no-review)") {
				t.Errorf("%s: exit=%d stdout=%q, want no-review", name, code, stdout)
			}
		}
	})

	t.Run("placeholder marker text does not hide a CodeRabbit review", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{
			gateReview(
				"coderabbitai[bot]",
				gateHeadSHA,
				"The record convention is `review-record source=<name> sha=<sha>`.",
			),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("human and greptile sources count", func(t *testing.T) {
		t.Parallel()
		human := newGateFixture()
		human.gh.files = []gh.ChangedFile{changedFile("internal/sandbox/network/proxy.go", "")}
		human.gh.reviews = []gh.Review{gateReview("magro", gateHeadSHA, "Reviewed the proxy path.")}
		code, stdout := human.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGatePass(t, code, stdout, "review at head from human")

		greptile := newGateFixture()
		greptile.gh.reviews = []gh.Review{gateReview("greptile-apps[bot]", gateHeadSHA, "")}
		code, stdout = greptile.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGatePass(t, code, stdout, "review at head from greptile")
	})

	t.Run("permission read failures fail closed only when no review counted", func(t *testing.T) {
		t.Parallel()
		failed := newGateFixture()
		failed.gh.reviews = []gh.Review{gateReview("driveby", gateHeadSHA, "LGTM.")}
		failed.gh.permissionErrors["driveby"] = &proc.Error{
			Stderr:   "HTTP 500: Internal Server Error (https://api.github.com)\n",
			ExitCode: 1,
		}

		code, stdout := failed.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "review-read-failed", "could not read the permission of driveby")

		hidden := newGateFixture()
		hidden.gh.reviews = []gh.Review{
			gateReview("driveby", gateHeadSHA, "LGTM."),
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
		}
		hidden.gh.permissionErrors["driveby"] = &proc.Error{
			Stderr:   "HTTP 500: Internal server error\n",
			ExitCode: 1,
		}

		code, stdout = hidden.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("permission is read once per login", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{
			gateReview("magro", gateHeadSHA, "Reviewed the change."),
			gateReview("magro", gateHeadSHA, "Also checked the tests."),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from human")
		permissionCalls := 0
		for _, call := range f.gh.calls {
			if strings.Contains(call, "/collaborators/magro/permission") {
				permissionCalls++
			}
		}
		if permissionCalls != 1 {
			t.Errorf("permission reads = %d, want 1; calls = %v", permissionCalls, f.gh.calls)
		}
	})

	t.Run("empty permission is treated as none", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.permissions["blank"] = ""
		f.gh.reviews = []gh.Review{gateReview("blank", gateHeadSHA, "LGTM.")}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "no-review", "request a review")
	})

	t.Run("non-CodeRabbit issue comments are ignored as review sources", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1")}
		f.gh.comments = []gh.IssueComment{{User: gh.User{Login: "someone"}, Body: "not a review"}}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("a denied review source does not stop later authorized sources", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{
			gateReview("driveby", gateHeadSHA, "LGTM."),
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("an ignored review source does not stop later sources", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{
			gateReview("inoio", gateHeadSHA, "Fixed in "+gateHeadSHA+"."),
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("a non-CodeRabbit summary comment is not a review source", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.comments = []gh.IssueComment{
			{User: gh.User{Login: "someone"}, Body: gateSummaryBody(gateHeadSHA)},
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "no-review", "request a review")
	})

	t.Run("a non-CodeRabbit comment does not stop a later summary comment", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.comments = []gh.IssueComment{
			{User: gh.User{Login: "someone"}, Body: "not a summary"},
			gateComment(gateSummaryBody(gateHeadSHA)),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("a non-summary CodeRabbit comment does not stop a later summary comment", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.comments = []gh.IssueComment{
			gateComment("Actionable comments posted: 1"),
			gateComment(gateSummaryBody(gateHeadSHA)),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("unreadable reviews, comments, runner, and classifier fail closed", func(t *testing.T) {
		t.Parallel()
		readFailure := &proc.Error{Stderr: "HTTP 401: Bad credentials\n", ExitCode: 1}
		cases := []struct {
			name string
			set  func(*gateFixture)
			want string
		}{
			{
				"reviews",
				func(f *gateFixture) { f.gh.reviewsError = readFailure },
				"could not read the PR's reviews",
			},
			{
				"issue comments",
				func(f *gateFixture) { f.gh.commentsError = readFailure },
				"could not read the PR's issue comments",
			},
			{
				"runner",
				func(f *gateFixture) { f.gh.runnerError = readFailure },
				"could not read the account running the gate",
			},
			{
				"empty runner",
				func(f *gateFixture) { f.gh.runner = "" },
				"the account running the gate is empty",
			},
			{
				"classifier",
				func(f *gateFixture) { f.classifyError = errors.New("classifier broke") },
				"could not classify the PR's changed files",
			},
		}
		for _, testCase := range cases {
			f := newGateFixture()
			f.gh.reviews = []gh.Review{
				gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
			}
			testCase.set(f)

			code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

			assertGateFail(t, code, stdout, "review-read-failed", testCase.want)
		}
	})
}

func TestGateClauseThreeThreads(t *testing.T) {
	t.Parallel()

	t.Run("unresolved threads fail with the exact count", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
		}
		f.setThreads(2)

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "unresolved-threads", "2 review thread(s) are unresolved")
		if !strings.Contains(stdout, "next: 2 review thread(s) are unresolved;") {
			t.Errorf("stdout = %q, want the exact unresolved-thread count", stdout)
		}
	})

	t.Run("resolved threads pass", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
		}
		f.gh.threadPages[""] = unitThreadsPageJSON(
			[]map[string]any{unitThreadNode("PRRT_1", "internal/thing.go", 1, true, "Fixed")},
			false,
			"",
		)

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("thread pages are paged to completion", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
		}
		f.gh.threadPages[""] = unitThreadsPageJSON(
			[]map[string]any{unitThreadNode("PRRT_1", "internal/thing.go", 1, false, "Fix 1")},
			true,
			"page-2",
		)
		f.gh.threadPages["page-2"] = unitThreadsPageJSON(
			[]map[string]any{
				unitThreadNode("PRRT_2", "internal/thing.go", 2, false, "Fix 2"),
				unitThreadNode("PRRT_3", "internal/thing.go", 3, true, "Fixed"),
			},
			false,
			"",
		)

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "unresolved-threads", "2 review thread(s) are unresolved")
		if !strings.Contains(stdout, "next: 2 review thread(s) are unresolved;") {
			t.Errorf("stdout = %q, want the exact unresolved-thread count", stdout)
		}
	})

	t.Run("thread read failures and incomplete pages fail closed", func(t *testing.T) {
		t.Parallel()
		failed := newGateFixture()
		failed.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
		}
		failed.gh.threadsError = &proc.Error{Stderr: "HTTP 401: Bad credentials\n", ExitCode: 1}

		code, stdout := failed.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGateFail(t, code, stdout, "review-read-failed", "could not read the PR's review threads")

		incomplete := newGateFixture()
		incomplete.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
		}
		incomplete.gh.threadPages[""] = unitThreadsPageJSON(nil, true, "")

		code, stdout = incomplete.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGateFail(t, code, stdout, "review-read-failed", "no endCursor")
	})
}

func TestGateClauseFourHighRisk(t *testing.T) {
	t.Parallel()

	t.Run("delegated review on a high-risk path fails hosted-review-required", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.files = []gh.ChangedFile{changedFile("internal/sandbox/network/proxy.go", "")}
		f.gh.reviews = []gh.Review{delegatedGateReview(gateHeadSHA)}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "hosted-review-required", "CodeRabbit")
	})

	t.Run("hosted review beside a delegated record covers a high-risk path", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.files = []gh.ChangedFile{changedFile("internal/sandbox/network/proxy.go", "")}
		f.gh.reviews = []gh.Review{
			delegatedGateReview(gateHeadSHA),
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("deleted and renamed high-risk paths still require a hosted review", func(t *testing.T) {
		t.Parallel()
		deleted := newGateFixture()
		deleted.gh.files = []gh.ChangedFile{
			changedFile("internal/thing.go", ""),
			changedFile("internal/sandbox/network/proxy.go", ""),
		}
		deleted.gh.reviews = []gh.Review{delegatedGateReview(gateHeadSHA)}
		code, stdout := deleted.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGateFail(t, code, stdout, "hosted-review-required", "CodeRabbit")

		renamed := newGateFixture()
		renamed.gh.files = []gh.ChangedFile{
			changedFile("internal/movedproxy.go", "internal/sandbox/network/proxy.go"),
		}
		renamed.gh.reviews = []gh.Review{delegatedGateReview(gateHeadSHA)}
		code, stdout = renamed.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGateFail(t, code, stdout, "hosted-review-required", "CodeRabbit")
	})

	t.Run("delegated review on an ordinary path passes", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{delegatedGateReview(gateHeadSHA)}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from delegated")
	})

	t.Run("high-risk path pattern lists the documented packages", func(t *testing.T) {
		t.Parallel()
		highRisk := []string{
			"internal/sandbox/envsecret/a.go",
			"internal/sandbox/secretbinding/a.go",
			"internal/sandbox/network/a.go",
			"internal/projectguard/a.go",
			"internal/projecttrust/a.go",
			"internal/sandbox/mounts/a.go",
			"internal/sandbox/image/a.go",
			"internal/upgrade/a.go",
			"internal/atomicwrite/a.go",
			"internal/sandbox/state/a.go",
		}
		for _, path := range highRisk {
			if !requiresHostedReview([]string{path}) {
				t.Errorf("requiresHostedReview(%q) = false, want true", path)
			}
		}
		for _, path := range []string{"internal/thing.go", "docs/configuration/networking.md", "internal/sandbox/networkish/a.go"} {
			if requiresHostedReview([]string{path}) {
				t.Errorf("requiresHostedReview(%q) = true, want false", path)
			}
		}
	})
}

func TestGateFreshness(t *testing.T) {
	t.Parallel()

	t.Run("merge equality keeps an older review at content", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at content from coderabbit")
	})

	t.Run("different merge trees invalidate the review", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		f.git.mergeTrees[gateHeadSHA] = "tree-head"
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "review-not-at-head", "request a review of the current head")
	})

	t.Run("a conflict on either merge is a content change", func(t *testing.T) {
		t.Parallel()
		for _, conflictCommit := range []string{gateReviewedSHA, gateHeadSHA} {
			f := newGateFixture()
			f.setCopiedReviewTrees()
			f.git.mergeConflicts[conflictCommit] = true
			f.gh.reviews = []gh.Review{
				gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
			}

			code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

			assertGateFail(t, code, stdout, "review-not-at-head", "request a review of the current head")
		}
	})

	t.Run("missing reviewed commit is fetched by SHA", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		delete(f.git.commits, gateReviewedSHA)
		f.git.fetchMakes[gateReviewedSHA] = true
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at content from coderabbit")
	})

	t.Run("unresolvable reviewed commit is review-not-at-head", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		delete(f.git.commits, gateReviewedSHA)
		f.git.fetchErrors[gateReviewedSHA] = &proc.Error{
			Stderr:   "fatal: couldn't find remote ref\n",
			ExitCode: 128,
		}
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "review-not-at-head", "cannot be resolved locally")
		if !strings.Contains(stdout, "fatal: couldn't find remote ref") {
			t.Errorf("stdout = %q, want the fetch error reason", stdout)
		}
	})

	t.Run("hosted review at content overrides the counting source and commit", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		f.gh.reviews = []gh.Review{
			delegatedGateReview(gateHeadSHA),
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at content from coderabbit")
	})

	t.Run("the first hosted review keeps reporting priority", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
			gateReview("greptile-apps[bot]", gateReviewedSHA, ""),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})

	t.Run("base commit is fetched by SHA and failure fails closed", func(t *testing.T) {
		t.Parallel()
		fetched := newGateFixture()
		fetched.setCopiedReviewTrees()
		delete(fetched.git.commits, gateBaseSHA)
		fetched.git.fetchMakes[gateBaseSHA] = true
		fetched.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}
		code, stdout := fetched.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGatePass(t, code, stdout, "review at content from coderabbit")

		failed := newGateFixture()
		failed.setCopiedReviewTrees()
		delete(failed.git.commits, gateBaseSHA)
		failed.git.fetchErrors[gateBaseSHA] = &proc.Error{
			Stderr:   "fatal: couldn't find remote ref\n",
			ExitCode: 128,
		}
		failed.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}
		code, stdout = failed.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGateFail(t, code, stdout, "review-read-failed", "base commit")
		if !strings.Contains(stdout, "fatal: couldn't find remote ref") {
			t.Errorf("stdout = %q, want the base fetch error reason", stdout)
		}
	})

	t.Run("base commit still missing after a successful fetch fails closed", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		delete(f.git.commits, gateBaseSHA)
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "review-read-failed", "base commit")
	})

	t.Run("base fetch error fails even when the commit is present", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		delete(f.git.commits, gateBaseSHA)
		f.git.fetchMakes[gateBaseSHA] = true
		f.git.fetchErrors[gateBaseSHA] = &proc.Error{
			Stderr:   "fatal: partial fetch failure\n",
			ExitCode: 128,
		}
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "review-read-failed", "base commit")
		if !strings.Contains(stdout, "fatal: partial fetch failure") {
			t.Errorf("stdout = %q, want the base fetch error reason", stdout)
		}
	})

	t.Run("exact-head review passes without comparison inputs", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		delete(f.git.commits, gateBaseSHA)
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
		}
		f.git.attrOutput = "internal/thing.go: merge: union"

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
		for _, call := range f.git.calls {
			if strings.Contains(call, "merge-tree") || strings.Contains(call, "check-attr") ||
				strings.Contains(call, "merge.default") || strings.Contains(call, "fetch") {
				t.Errorf("exact-head fast path ran unnecessary command %q", call)
			}
		}
	})

	t.Run("missing head fails closed during comparison", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		delete(f.git.commits, gateHeadSHA)
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "review-read-failed", "the PR's head")
		fetched := false
		for _, call := range f.git.calls {
			if call == "fetch --quiet origin "+gateHeadSHA {
				fetched = true
			}
		}
		if !fetched {
			t.Errorf("git calls = %v, want a fetch of the missing head", f.git.calls)
		}
	})

	t.Run("merge-tree errors fail closed", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		f.git.mergeErrors[gateHeadSHA] = &proc.Error{
			Stderr:   "simulated merge-tree failure\n",
			ExitCode: 128,
		}
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "review-read-failed", "simulated merge-tree failure")
	})

	t.Run("empty tree fails closed", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		f.git.mergeTrees[gateReviewedSHA] = ""
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "review-read-failed", "the comparison produced no tree")
	})

	t.Run("empty head tree fails closed", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		f.git.mergeTrees[gateHeadSHA] = ""
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "review-read-failed", "the comparison produced no tree")
	})

	t.Run("unresolvable older review does not hide a later review at the head", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.git.fetchErrors[gateReviewedSHA] = &proc.Error{
			Stderr:   "fatal: missing\n",
			ExitCode: 128,
		}
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
		}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at head from coderabbit")
	})
}

func TestGateMergeDrivers(t *testing.T) {
	t.Parallel()

	t.Run("blank attribute lines do not refuse the comparison", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}
		f.git.attrOutput = "\ninternal/thing.go: merge: unspecified\n"

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "review at content from coderabbit")
	})

	t.Run("an unspecified attribute does not hide a later merge driver", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}
		f.git.attrOutput = "internal/thing.go: merge: unspecified\ninternal/old.go: merge: union"

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "review-read-failed", "internal/old.go: merge: union")
	})

	t.Run("merge attributes refuse the comparison", func(t *testing.T) {
		t.Parallel()
		cases := map[string]string{
			"union":         "internal/thing.go: merge: union",
			"configured":    "internal/thing.go: merge: keepours",
			"disabled":      "internal/thing.go: merge: unset",
			"explicit text": "internal/thing.go: merge: text",
			"unspecified":   "internal/thing.go: merge: unspecified",
		}
		wants := map[string]string{
			"union":         "merge: union",
			"configured":    "merge: keepours",
			"disabled":      "merge: unset",
			"explicit text": "merge: text",
			"unspecified":   "",
		}
		for name, attribute := range cases {
			f := newGateFixture()
			f.setCopiedReviewTrees()
			f.gh.reviews = []gh.Review{
				gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
			}
			f.git.attrOutput = attribute

			code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

			if wants[name] == "" {
				assertGatePass(t, code, stdout, "review at content from coderabbit")
				continue
			}
			assertGateFail(t, code, stdout, "review-read-failed", wants[name])
		}
	})

	t.Run("configured merge.default and unspecified driver refuse", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name   string
			config map[string]string
			want   string
		}{
			{"merge.default driver", map[string]string{"merge.default": "keepours"}, "merge.default=keepours"},
			{"merge.default union", map[string]string{"merge.default": "union"}, "merge.default=union"},
			{"merge.default empty", map[string]string{"merge.default": ""}, "empty merge driver"},
			{
				"merge.unspecified.driver",
				map[string]string{"merge.unspecified.driver": "true"},
				"merge.unspecified.driver",
			},
		}
		for _, testCase := range cases {
			f := newGateFixture()
			f.setCopiedReviewTrees()
			f.gh.reviews = []gh.Review{
				gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
			}
			f.git.config = testCase.config

			code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

			assertGateFail(t, code, stdout, "review-read-failed", testCase.want)
		}
	})

	t.Run("attribute and config read errors fail closed", func(t *testing.T) {
		t.Parallel()
		attribute := newGateFixture()
		attribute.setCopiedReviewTrees()
		attribute.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}
		attribute.git.attrError = &proc.Error{Stderr: "simulated check-attr failure\n", ExitCode: 1}

		code, stdout := attribute.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGateFail(t, code, stdout, "review-read-failed", "could not read the merge attributes")

		config := newGateFixture()
		config.setCopiedReviewTrees()
		config.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}
		config.git.configErrors["merge.default"] = &proc.Error{
			Stderr:   "fatal: bad config\n",
			ExitCode: 128,
		}

		code, stdout = config.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGateFail(t, code, stdout, "review-read-failed", "could not read merge.default")
	})

	t.Run("paths compared are the union of both diffs from the root", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		f.setDiff(gateBaseSHA, gateReviewedSHA, "internal/reverted.go", "internal/thing.go")
		f.setDiff(gateBaseSHA, gateHeadSHA, "internal/thing.go", "internal/new.go")
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
		}
		f.git.attrOutput = "internal/reverted.go: merge: keepours"

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "review-read-failed", "merge: keepours")
		if len(f.git.checkAttrInputs) != 1 {
			t.Fatalf("check-attr calls = %d, want 1", len(f.git.checkAttrInputs))
		}
		want := "internal/new.go\ninternal/reverted.go\ninternal/thing.go\n"
		if f.git.checkAttrInputs[0] != want {
			t.Errorf("check-attr input = %q, want %q", f.git.checkAttrInputs[0], want)
		}
		diffCalls := 0
		for _, call := range f.git.calls {
			if strings.HasPrefix(call, "diff ") {
				diffCalls++
				for _, flag := range []string{"--no-relative", "--no-renames", "--no-ext-diff", "--name-only"} {
					if !strings.Contains(call, flag) {
						t.Errorf("diff call %q missing %s", call, flag)
					}
				}
			}
		}
		if diffCalls != 2 {
			t.Errorf("diff calls = %d, want 2", diffCalls)
		}
	})
}

func TestGateReadsAndHeadBinding(t *testing.T) {
	t.Parallel()

	t.Run("outside a git checkout fails closed", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.git.insideWorkTree = false

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "review-read-failed", "not a git checkout")
	})

	t.Run("unreadable view and empty fields fail closed", func(t *testing.T) {
		t.Parallel()
		failed := newGateFixture()
		failed.gh.viewError = &proc.Error{Stderr: "HTTP 500: boom\n", ExitCode: 1}
		code, stdout := failed.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGateFail(t, code, stdout, "review-read-failed", "could not read the PR's head and base")

		for name, clearField := range map[string]func(*gateView){
			"head":     func(view *gateView) { view.HeadRefOid = "" },
			"base":     func(view *gateView) { view.BaseRefName = "" },
			"base OID": func(view *gateView) { view.BaseRefOid = "" },
		} {
			empty := newGateFixture()
			clearField(&empty.gh.view)
			code, stdout = empty.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
			if code != 1 || !strings.Contains(stdout, "fail (review-read-failed)") ||
				!strings.Contains(stdout, "head, base, or base commit is empty") {
				t.Errorf("%s empty: exit=%d stdout=%q, want empty-field refusal", name, code, stdout)
			}
		}
	})

	t.Run("expected head mismatch refuses the run", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.hasCode = false

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: gateOtherSHA})

		assertGateFail(t, code, stdout, "review-read-failed", "expected "+gateOtherSHA)
		if !strings.Contains(stdout, gateHeadSHA) {
			t.Errorf("stdout = %q, want the actual head named", stdout)
		}
	})

	t.Run("changed-file read error and short list fail closed", func(t *testing.T) {
		t.Parallel()
		failed := newGateFixture()
		failed.gh.filesError = &proc.Error{Stderr: "HTTP 404: Not Found\n", ExitCode: 1}
		code, stdout := failed.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGateFail(t, code, stdout, "review-read-failed", "could not read the PR's changed files")

		short := newGateFixture()
		short.gh.view.ChangedFiles = 3
		short.gh.files = []gh.ChangedFile{changedFile("internal/thing.go", ""), changedFile("README.md", "")}
		code, stdout = short.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGateFail(t, code, stdout, "review-read-failed", "changed files")
	})

	t.Run("renames pass both sides to the classifier", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.hasCode = true
		f.gh.files = []gh.ChangedFile{changedFile("notes.md", "internal/thing.go")}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "no-review", "request a review")
		if len(f.classifiedPath) != 1 ||
			!slices.Equal(f.classifiedPath[0], []string{"notes.md", "internal/thing.go"}) {
			t.Errorf("classified paths = %v, want both sides of the rename", f.classifiedPath)
		}
	})

	t.Run("a head that moves before a pass fails closed", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
		}
		f.gh.headAfter = gateOtherSHA

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "review-read-failed", "moved")
	})

	t.Run("a head re-read failure before a pass fails closed", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
		}
		f.gh.headError = &proc.Error{Stderr: "HTTP 502: bad gateway\n", ExitCode: 1}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGateFail(t, code, stdout, "review-read-failed", "could not re-read the PR's head before passing")
	})

	t.Run("EvaluateGate returns the structured verdict", func(t *testing.T) {
		t.Parallel()
		pass := newGateFixture()
		pass.gh.reviews = []gh.Review{
			gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1"),
		}
		result := pass.evaluate(GateOptions{PullRequest: 42, ExpectedHead: ""})
		if result.Exit != 0 || result.Detail != "review at head from coderabbit" || result.Clause != "" {
			t.Errorf("pass result = %+v", result)
		}

		fail := newGateFixture()
		result = fail.evaluate(GateOptions{PullRequest: 42, ExpectedHead: ""})
		if result.Exit != 1 || result.Detail != "" || result.Clause != "no-review" {
			t.Errorf("fail result = %+v", result)
		}
	})
}

func TestParseReviewRecordMarker(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	valid := "<!-- review-record source=greptile sha=" + sha + " -->"
	cases := []struct {
		name   string
		body   string
		ok     bool
		source string
		sha    string
	}{
		{"complete at start", valid + "\n\nbody", true, "greptile", sha},
		{"leading whitespace", "\n  " + valid, true, "greptile", sha},
		{"delegated source", "<!-- review-record source=delegated sha=" + sha + " -->", true, "delegated", sha},
		{"quoted at start", "> " + valid, false, "", ""},
		{"quoted later", "A reply\n" + valid, false, "", ""},
		{"quoted in prose", "Resolved. The record looks like " + valid, false, "", ""},
		{"bad source", "<!-- review-record source=human sha=" + sha + " -->", false, "", ""},
		{"short sha", "<!-- review-record source=greptile sha=abc123 -->", false, "", ""},
		{"uppercase sha", "<!-- review-record source=greptile sha=" + strings.ToUpper(sha) + " -->", false, "", ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			marker, ok := parseReviewRecordMarker(testCase.body)
			if ok != testCase.ok || marker.source != testCase.source || marker.sha != testCase.sha {
				t.Errorf(
					"parseReviewRecordMarker = %+v, %t; want source=%q sha=%q ok=%t",
					marker,
					ok,
					testCase.source,
					testCase.sha,
					testCase.ok,
				)
			}
		})
	}
}

func TestGateEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("classify uses the in-process classifier when no seam is injected", func(t *testing.T) {
		t.Parallel()
		run := &gateRun{
			ctx:  context.Background(),
			deps: Deps{Classifier: nil},
		}
		hasCode, err := run.classify([]string{"internal/thing.go"})
		if err != nil || !hasCode {
			t.Fatalf("classify code = %t, %v; want true, nil", hasCode, err)
		}
		hasCode, err = run.classify([]string{"docs/guide.md"})
		if err != nil || hasCode {
			t.Fatalf("classify docs = %t, %v; want false, nil", hasCode, err)
		}
	})

	t.Run("missing collaborator permission is treated as none", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeGateGH()
		delete(ghFake.permissions, "stranger")
		run := &gateRun{
			ctx:         context.Background(),
			deps:        Deps{GH: ghFake},
			permissions: map[string]string{},
		}
		permission, err := run.permissionOf("stranger")
		if err != nil || permission != sourceNone {
			t.Fatalf("permissionOf = %q, %v; want none", permission, err)
		}
	})

	t.Run("resolveBase reuses a cached base", func(t *testing.T) {
		t.Parallel()
		run := &gateRun{baseCommit: "abc123"}
		if err := run.resolveBase(); err != nil {
			t.Fatalf("resolveBase cached err = %v", err)
		}
	})

	t.Run("firstLineGitError falls back to err.Error", func(t *testing.T) {
		t.Parallel()
		if got := firstLineGitError(errors.New("plain failure\nsecond line")); got != "plain failure" {
			t.Fatalf("firstLineGitError = %q, want plain failure", got)
		}
		if got := firstLineGitError(&proc.Error{Name: "git", ExitCode: 5}); got != "git exited with status 5" {
			t.Fatalf("firstLineGitError = %q, want git fallback", got)
		}
	})

	t.Run("reviewed commit stays absent after a successful fetch", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		delete(f.git.commits, gateReviewedSHA)
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1")}
		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGateFail(t, code, stdout, "review-not-at-head", "cannot be resolved locally")
	})

	t.Run("comparison paths toplevel failure fails closed", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		f.git.toplevelError = errors.New("no checkout")
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1")}
		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGateFail(t, code, stdout, "review-read-failed", "comparison paths do not resolve to a checkout")
	})

	t.Run("diff failures for reviewed or head paths fail closed", func(t *testing.T) {
		for name, key := range map[string]string{
			"reviewed": gateBaseSHA + ".." + gateReviewedSHA,
			"head":     gateBaseSHA + ".." + gateHeadSHA,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f := newGateFixture()
				f.setCopiedReviewTrees()
				f.git.diffErrors[key] = &proc.Error{Stderr: "fatal: diff failed\n", ExitCode: 128}
				f.gh.reviews = []gh.Review{
					gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1"),
				}
				code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
				assertGateFail(t, code, stdout, "review-read-failed", "fatal: diff failed")
			})
		}
	})

	t.Run("merge-tree failure on the reviewed commit fails closed", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		f.git.mergeErrors[gateReviewedSHA] = &proc.Error{Stderr: "reviewed merge failed\n", ExitCode: 128}
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateReviewedSHA, "Actionable comments posted: 1")}
		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})
		assertGateFail(t, code, stdout, "review-read-failed", "reviewed merge failed")
	})

	t.Run("permissionOf returns the cached permission", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeGateGH()
		run := &gateRun{
			ctx:         context.Background(),
			deps:        Deps{GH: ghFake},
			permissions: map[string]string{},
		}
		first, err := run.permissionOf("magro")
		if err != nil || first != "admin" {
			t.Fatalf("first permissionOf = %q, %v; want admin", first, err)
		}
		second, err := run.permissionOf("magro")
		if err != nil || second != "admin" {
			t.Fatalf("cached permissionOf = %q, %v; want admin", second, err)
		}
	})

	t.Run("comparisonPaths returns the checkout root", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.setCopiedReviewTrees()
		run := &gateRun{
			ctx:        context.Background(),
			deps:       f.deps(),
			baseCommit: gateBaseSHA,
			head:       gateHeadSHA,
		}
		root, paths, err := run.comparisonPaths(gateReviewedSHA)
		if err != nil {
			t.Fatalf("comparisonPaths err = %v", err)
		}
		if root != "/repo" {
			t.Errorf("root = %q, want /repo", root)
		}
		if !slices.Contains(paths, "internal/thing.go") {
			t.Errorf("paths = %v, want internal/thing.go", paths)
		}
	})

	t.Run("mergeTree returns no conflict alongside a git error", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.git.mergeErrors[gateReviewedSHA] = &proc.Error{
			Stderr:   "reviewed merge failed\n",
			ExitCode: 128,
		}
		run := &gateRun{
			ctx:        context.Background(),
			deps:       f.deps(),
			baseCommit: gateBaseSHA,
		}
		tree, conflict, reason := run.mergeTree(gateReviewedSHA)
		if tree != "" || conflict || reason != "reviewed merge failed" {
			t.Fatalf("mergeTree = %q, %t, %q; want empty, false, error", tree, conflict, reason)
		}
	})
}

func TestReviewSourceValue(t *testing.T) {
	t.Parallel()
	t.Run("bot user type without suffix is still a bot", func(t *testing.T) {
		t.Parallel()
		review := gateReview(
			"someapp",
			gateHeadSHA,
			"<!-- review-record source=greptile sha="+gateHeadSHA+" -->",
		)
		review.User.Type = "Bot"
		if got := reviewSourceValue(review, "someapp", "inoio"); got != sourceNone {
			t.Fatalf("reviewSourceValue = %q, want %q", got, sourceNone)
		}
	})

	t.Run("bot suffix without bot user type is still a bot", func(t *testing.T) {
		t.Parallel()
		review := gateReview(
			"reviewer[bot]",
			gateHeadSHA,
			"<!-- review-record source=greptile sha="+gateHeadSHA+" -->",
		)
		review.User.Type = "User"
		if got := reviewSourceValue(review, "reviewer[bot]", "inoio"); got != sourceNone {
			t.Fatalf("reviewSourceValue = %q, want %q", got, sourceNone)
		}
	})

	t.Run("failed marker parse does not synthesize a source", func(t *testing.T) {
		t.Parallel()
		review := gateReview("magro", "", "Fixed the issue.")
		if got := reviewSourceValue(review, "magro", "inoio"); got != sourceHuman {
			t.Fatalf("reviewSourceValue = %q, want %q", got, sourceHuman)
		}
	})

	t.Run("empty login is not a human source", func(t *testing.T) {
		t.Parallel()
		review := gateReview("", gateHeadSHA, "LGTM.")
		if got := reviewSourceValue(review, "", "inoio"); got != sourceNone {
			t.Fatalf("reviewSourceValue = %q, want %q", got, sourceNone)
		}
	})
}

func TestGateCoveragePatchWarning(t *testing.T) {
	t.Parallel()

	t.Run("passes with a warning when codecov/patch failed", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1")}
		f.gh.checksOutput = `[{"name":"codecov/patch","bucket":"fail"}]`

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		if code != 0 {
			t.Fatalf("exit = %d, want 0; stdout=%q", code, stdout)
		}
		want := "review-gate: PR #42: pass (review at head from coderabbit)\n" +
			"review-gate: PR #42: warning: codecov/patch fail at " + gateHeadSHA + "; inspect the Codecov report\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	})

	t.Run("warns when codecov/patch is missing", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1")}
		f.gh.checksOutput = `[{"name":"lint","bucket":"pass"}]`

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		if code != 0 {
			t.Fatalf("exit = %d, want 0; stdout=%q", code, stdout)
		}
		want := "review-gate: PR #42: pass (review at head from coderabbit)\n" +
			"review-gate: PR #42: warning: codecov/patch missing at " + gateHeadSHA + "; inspect the Codecov report\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	})

	t.Run("warns when codecov/patch is pending", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1")}
		f.gh.checksOutput = `[{"name":"codecov/patch","bucket":"pending"}]`

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		if code != 0 {
			t.Fatalf("exit = %d, want 0; stdout=%q", code, stdout)
		}
		want := "review-gate: PR #42: pass (review at head from coderabbit)\n" +
			"review-gate: PR #42: warning: codecov/patch pending at " + gateHeadSHA + "; inspect the Codecov report\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	})

	t.Run("fails open when checks cannot be read", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1")}
		f.gh.checksError = errors.New("HTTP 500: Internal Server Error")

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		if code != 0 {
			t.Fatalf("exit = %d, want 0; stdout=%q", code, stdout)
		}
		want := "review-gate: PR #42: pass (review at head from coderabbit)\n" +
			"review-gate: PR #42: warning: codecov/patch unreadable at " + gateHeadSHA +
			": HTTP 500: Internal Server Error\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	})

	t.Run("checks exhausting the deadline leave the mandatory verdict unchanged", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1")}
		f.gh.checksWaitForDeadline = true

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		var stdout bytes.Buffer
		code := Gate(ctx, GateOptions{PullRequest: 42, ExpectedHead: ""}, f.deps(), &stdout, &bytes.Buffer{})

		if code != 0 {
			t.Fatalf("exit = %d, want 0; stdout=%q", code, stdout.String())
		}
		want := "review-gate: PR #42: pass (review at head from coderabbit)\n"
		if stdout.String() != want {
			t.Errorf("stdout = %q, want %q", stdout.String(), want)
		}
	})

	t.Run("discards warning when the head moves after evaluation", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1")}
		f.gh.checksOutput = `[{"name":"codecov/patch","bucket":"fail"}]`
		f.gh.headAfterChecks = gateOtherSHA

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		if code != 0 {
			t.Fatalf("exit = %d, want 0; stdout=%q", code, stdout)
		}
		want := "review-gate: PR #42: pass (review at head from coderabbit)\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	})

	t.Run("discards warning when the head cannot be verified after evaluation", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1")}
		f.gh.checksOutput = `[{"name":"codecov/patch","bucket":"fail"}]`
		f.gh.headErrorAfterChecks = errors.New("HTTP 500: Internal Server Error")

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		if code != 0 {
			t.Fatalf("exit = %d, want 0; stdout=%q", code, stdout)
		}
		want := "review-gate: PR #42: pass (review at head from coderabbit)\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	})

	t.Run("passing or skipped codecov/patch adds no warning", func(t *testing.T) {
		t.Parallel()
		for _, bucket := range []string{"pass", "skipping"} {
			f := newGateFixture()
			f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1")}
			f.gh.checksOutput = `[{"name":"codecov/patch","bucket":"` + bucket + `"}]`

			code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

			assertGatePass(t, code, stdout, "review at head from coderabbit")
		}
	})

	t.Run("warns beside a failing verdict without changing it", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.checksOutput = `[{"name":"codecov/patch","bucket":"fail"}]`

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		if code != 1 {
			t.Fatalf("exit = %d, want 1; stdout=%q", code, stdout)
		}
		lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
		if len(lines) != 3 {
			t.Fatalf("stdout has %d lines, want 3:\n%s", len(lines), stdout)
		}
		if !strings.Contains(lines[0], "fail (no-review)") {
			t.Errorf("verdict = %q, want no-review", lines[0])
		}
		if lines[2] != "review-gate: PR #42: warning: codecov/patch fail at "+gateHeadSHA+"; inspect the Codecov report" {
			t.Errorf("warning = %q", lines[2])
		}
	})

	t.Run("trivial PRs do not read checks", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.hasCode = false
		f.gh.files = []gh.ChangedFile{changedFile("docs/configuration/networking.md", "")}

		code, stdout := f.run(GateOptions{PullRequest: 42, ExpectedHead: ""})

		assertGatePass(t, code, stdout, "trivial: no code change")
		for _, call := range f.gh.calls {
			if strings.HasPrefix(call, "pr checks") {
				t.Errorf("trivial pass read checks: %q", call)
			}
		}
	})

	t.Run("EvaluateGate does not read checks", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture()
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1")}

		result := f.evaluate(GateOptions{PullRequest: 42, ExpectedHead: ""})

		if result.Exit != 0 {
			t.Fatalf("result = %+v, want pass", result)
		}
		for _, call := range f.gh.calls {
			if strings.HasPrefix(call, "pr checks") {
				t.Errorf("EvaluateGate read checks: %q", call)
			}
		}
	})
}

func TestGateCoveragePatchAdvisoryReadBounds(t *testing.T) {
	previousTimeout := codecovPatchReadTimeout
	codecovPatchReadTimeout = 20 * time.Millisecond
	t.Cleanup(func() { codecovPatchReadTimeout = previousTimeout })

	runBounded := func(t *testing.T, fixture *gateFixture) (string, time.Duration) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var stdout bytes.Buffer
		start := time.Now()
		code := Gate(ctx, GateOptions{PullRequest: 42, ExpectedHead: ""}, fixture.deps(), &stdout, &bytes.Buffer{})
		elapsed := time.Since(start)
		if code != 0 {
			t.Fatalf("exit = %d, want 0; stdout=%q", code, stdout.String())
		}
		return stdout.String(), elapsed
	}

	t.Run("bounds a stalled checks read", func(t *testing.T) {
		f := newGateFixture()
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1")}
		f.gh.checksWaitForDeadline = true

		stdout, elapsed := runBounded(t, f)

		if elapsed >= time.Second {
			t.Fatalf("Gate took %s with a %s advisory read bound", elapsed, codecovPatchReadTimeout)
		}
		want := "review-gate: PR #42: pass (review at head from coderabbit)\n" +
			"review-gate: PR #42: warning: codecov/patch unreadable at " + gateHeadSHA +
			": context deadline exceeded\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	})

	t.Run("bounds a stalled head read", func(t *testing.T) {
		f := newGateFixture()
		f.gh.reviews = []gh.Review{gateReview("coderabbitai[bot]", gateHeadSHA, "Actionable comments posted: 1")}
		f.gh.checksOutput = `[{"name":"codecov/patch","bucket":"fail"}]`
		f.gh.headWaitForDeadlineAfterChecks = true

		stdout, elapsed := runBounded(t, f)

		if elapsed >= time.Second {
			t.Fatalf("Gate took %s with a %s advisory read bound", elapsed, codecovPatchReadTimeout)
		}
		want := "review-gate: PR #42: pass (review at head from coderabbit)\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	})
}
