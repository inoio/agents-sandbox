package coderabbit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
)

type fakeCoderabbitGH struct {
	login           string
	loginErr        error
	comments        map[int][]gh.IssueComment
	events          map[int][]gh.IssueEvent
	commentsErr     error
	eventsErr       error
	pullAuthors     map[int]string
	pullDrafts      map[int]bool
	pullBases       map[int]string
	pullAuthorErr   error
	prComments      map[int][]gh.IssueComment
	prReviews       map[int][]gh.Review
	prTimeline      map[int][]timelineEvent
	prCommentsErr   error
	prReviewsErr    error
	prTimelineErr   error
	prViewResponse  string
	prViewErr       error
	prViewErrStdout string
	postErr         error
	checkRuns       map[string][]gh.CheckRun
	checkRunsErr    error
	prHeads         map[int]string
	prHeadErr       error
	defaultBranch   string
	repoViewErr     error
	onCall          func([]string)
	mu              sync.Mutex
	calls           []string
}

func newFakeCoderabbitGH() *fakeCoderabbitGH {
	return &fakeCoderabbitGH{
		login:         "me",
		pullAuthors:   map[int]string{},
		pullDrafts:    map[int]bool{},
		pullBases:     map[int]string{},
		prComments:    map[int][]gh.IssueComment{},
		prReviews:     map[int][]gh.Review{},
		prTimeline:    map[int][]timelineEvent{},
		comments:      map[int][]gh.IssueComment{},
		events:        map[int][]gh.IssueEvent{},
		checkRuns:     map[string][]gh.CheckRun{},
		prHeads:       map[int]string{},
		defaultBranch: "main",
	}
}

func (f *fakeCoderabbitGH) runner() gh.Runner {
	return gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		f.mu.Lock()
		f.calls = append(f.calls, strings.Join(args, " "))
		f.mu.Unlock()
		if f.onCall != nil {
			f.onCall(args)
		}
		if len(args) < 2 {
			return "", fmt.Errorf("unexpected gh call: %s", strings.Join(args, " "))
		}
		if args[0] == "pr" {
			return f.handlePR(args)
		}
		if args[0] == "repo" {
			return f.handleRepo(args)
		}
		if args[0] != "api" {
			return "", fmt.Errorf("unexpected gh call: %s", strings.Join(args, " "))
		}
		path := args[1]
		switch {
		case path == "user":
			if f.loginErr != nil {
				return "", f.loginErr
			}
			data, err := json.Marshal(map[string]string{"login": f.login})
			if err != nil {
				return "", err
			}
			return string(data), nil
		case strings.HasPrefix(path, "repos/{owner}/{repo}/issues/comments?"):
			return serveCoderabbitPage(path, "comments", f.comments, f.commentsErr)
		case strings.HasPrefix(path, "repos/{owner}/{repo}/issues/events?"):
			return serveCoderabbitPage(path, "events", f.events, f.eventsErr)
		case checkRunsPathPattern.MatchString(path):
			if f.checkRunsErr != nil {
				return "", f.checkRunsErr
			}
			match := checkRunsPathPattern.FindStringSubmatch(path)
			commit := match[1]
			page, _ := strconv.Atoi(match[2])
			runs := []gh.CheckRun{}
			if page == 1 {
				runs = f.checkRuns[commit]
				if runs == nil {
					runs = []gh.CheckRun{}
				}
			}
			data, err := json.Marshal(map[string]any{
				"total_count": len(f.checkRuns[commit]),
				"check_runs":  runs,
			})
			return string(data), err
		case pullAuthorPathPattern.MatchString(path):
			if f.pullAuthorErr != nil {
				return "", f.pullAuthorErr
			}
			number := pathPullNumber(pullAuthorPathPattern, path)
			login := f.login
			if author, ok := f.pullAuthors[number]; ok {
				login = author
			}
			base := "main"
			if configured, ok := f.pullBases[number]; ok {
				base = configured
			}
			data, err := json.Marshal(map[string]any{
				"user":  map[string]string{"login": login},
				"draft": f.pullDrafts[number],
				"base":  map[string]string{"ref": base},
			})
			if err != nil {
				return "", err
			}
			return string(data), nil
		case pullCommentsPathPattern.MatchString(path):
			if f.prCommentsErr != nil {
				return "", f.prCommentsErr
			}
			return serveCoderabbitSlurped(f.prComments[pathPullNumber(pullCommentsPathPattern, path)])
		case pullReviewsPathPattern.MatchString(path):
			if f.prReviewsErr != nil {
				return "", f.prReviewsErr
			}
			return serveCoderabbitSlurped(f.prReviews[pathPullNumber(pullReviewsPathPattern, path)])
		case timelinePathPattern.MatchString(path):
			if f.prTimelineErr != nil {
				return "", f.prTimelineErr
			}
			return serveCoderabbitSlurped(f.prTimeline[pathPullNumber(timelinePathPattern, path)])
		default:
			return "", fmt.Errorf("unexpected api path: %s", path)
		}
	})
}

var (
	pullAuthorPathPattern   = regexp.MustCompile(`^repos/\{owner\}/\{repo\}/pulls/([0-9]+)$`)
	pullCommentsPathPattern = regexp.MustCompile(`^repos/\{owner\}/\{repo\}/issues/([0-9]+)/comments$`)
	pullReviewsPathPattern  = regexp.MustCompile(`^repos/\{owner\}/\{repo\}/pulls/([0-9]+)/reviews$`)
	timelinePathPattern     = regexp.MustCompile(`^repos/\{owner\}/\{repo\}/issues/([0-9]+)/timeline$`)
)

func pathPullNumber(pattern *regexp.Regexp, path string) int {
	match := pattern.FindStringSubmatch(path)
	if match == nil {
		return 0
	}
	number, _ := strconv.Atoi(match[1])
	return number
}

func serveCoderabbitSlurped[T any](records []T) (string, error) {
	if records == nil {
		records = []T{}
	}
	data, err := json.Marshal([][]T{records})
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (f *fakeCoderabbitGH) handleRepo(args []string) (string, error) {
	if len(args) != 4 || args[1] != "view" || args[2] != "--json" || args[3] != "defaultBranchRef" {
		return "", fmt.Errorf("unexpected repo call: %s", strings.Join(args, " "))
	}
	if f.repoViewErr != nil {
		return "", f.repoViewErr
	}
	data, err := json.Marshal(map[string]any{
		"defaultBranchRef": map[string]string{"name": f.defaultBranch},
	})
	return string(data), err
}

func (f *fakeCoderabbitGH) handlePR(args []string) (string, error) {
	switch args[1] {
	case "view":
		if len(args) >= 5 && args[3] == "--json" && args[4] == "headRefOid" {
			if f.prHeadErr != nil {
				return "", f.prHeadErr
			}
			pr, _ := strconv.Atoi(args[2])
			head := f.prHeads[pr]
			if head == "" {
				head = fmt.Sprintf("%040x", pr)
			}
			data, err := json.Marshal(map[string]string{"headRefOid": head})
			return string(data), err
		}
		if f.prViewErr != nil {
			return f.prViewErrStdout, f.prViewErr
		}
		if f.prViewResponse != "" {
			return f.prViewResponse, nil
		}
		return `{"changedFiles":12,"labels":[],"author":{"login":"me"}}`, nil
	case "edit", "comment":
		if f.postErr != nil {
			return "", f.postErr
		}
		return "", nil
	default:
		return "", fmt.Errorf("unexpected pr call: %s", strings.Join(args, " "))
	}
}

func serveCoderabbitPage[T any](
	path, listing string,
	pages map[int][]T,
	listingErr error,
) (string, error) {
	if listingErr != nil {
		return "", listingErr
	}
	page := coderabbitPageNumber(path)
	if page == 0 {
		return "", fmt.Errorf("no page parameter: %s", path)
	}
	records, ok := pages[page]
	if !ok {
		if page == 1 {
			return "", fmt.Errorf("missing %s page 1", listing)
		}
		records = []T{}
	}
	data, err := json.Marshal(records)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

var coderabbitPagePattern = regexp.MustCompile(`[?&]page=([0-9]+)(?:&|$)`)

func coderabbitPageNumber(path string) int {
	match := coderabbitPagePattern.FindStringSubmatch(path)
	if match == nil {
		return 0
	}
	page, err := strconv.Atoi(match[1])
	if err != nil {
		return 0
	}
	return page
}

func fixedCoderabbitClock(now time.Time) poll.Clock {
	return poll.ClockFunc(func() time.Time { return now })
}

func coderabbitComment(login, body string, at time.Time, url string) gh.IssueComment {
	return gh.IssueComment{
		User:      gh.User{Login: login},
		Body:      body,
		CreatedAt: at.UTC().Format(time.RFC3339),
		HTMLURL:   url,
	}
}

func coderabbitLabelEvent(login, label string, at time.Time, url string, pullRequest bool) gh.IssueEvent {
	event := gh.IssueEvent{
		Event:     "labeled",
		Label:     gh.Label{Name: label},
		Actor:     gh.User{Login: login},
		CreatedAt: at.UTC().Format(time.RFC3339),
	}
	event.Issue.HTMLURL = url
	if pullRequest {
		event.Issue.PullRequest = &struct {
			URL string `json:"url"`
		}{URL: url}
	}
	return event
}

func coderabbitReview(state, body string, at time.Time, commit string) gh.Review {
	return gh.Review{
		User:        gh.User{Login: "coderabbitai[bot]", Type: "Bot"},
		State:       state,
		Body:        body,
		CommitID:    commit,
		SubmittedAt: at.UTC().Format(time.RFC3339),
	}
}

func coderabbitSummaryComment(commit string, at time.Time, url string) gh.IssueComment {
	body := "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
		"<!-- final_review_risk_start -->\n" +
		`<!-- final_review_risk_coverage:{"sourceCommitId":"` + commit +
		`","coveredCommitId":"` + commit + `","kind":"reviewed"} -->` + "\n" +
		"<!-- final_review_risk_end -->\n"
	return gh.IssueComment{
		User:      gh.User{Login: "coderabbitai[bot]", Type: "Bot"},
		Body:      body,
		CreatedAt: at.UTC().Format(time.RFC3339),
		UpdatedAt: at.UTC().Format(time.RFC3339),
		HTMLURL:   url,
	}
}

func coderabbitNoticeComment(body string, at time.Time, url string) gh.IssueComment {
	return gh.IssueComment{
		User:      gh.User{Login: "coderabbitai[bot]", Type: "Bot"},
		Body:      body,
		CreatedAt: at.UTC().Format(time.RFC3339),
		UpdatedAt: at.UTC().Format(time.RFC3339),
		HTMLURL:   url,
	}
}

func coderabbitMoveEvent(event string, at time.Time) timelineEvent {
	move := timelineEvent{Event: event}
	if event == "committed" {
		move.Committer.Date = at.UTC().Format(time.RFC3339)
	} else {
		move.CreatedAt = at.UTC().Format(time.RFC3339)
	}
	return move
}

func coderabbitHeadMoveEvent(event string, at time.Time, head string) timelineEvent {
	move := coderabbitMoveEvent(event, at)
	if event == "committed" {
		move.SHA = head
	} else {
		move.CommitID = head
	}
	return move
}

func coderabbitRateLimitedSummaryComment(
	commit string,
	created, updated time.Time,
) gh.IssueComment {
	comment := coderabbitSummaryComment(commit, created, "https://example.test/pull/6#summary")
	comment.UpdatedAt = updated.UTC().Format(time.RFC3339)
	comment.Body = "<!-- This is an auto-generated comment: rate limited by coderabbit.ai -->\n" +
		"> ## Review limit reached\n" + comment.Body
	return comment
}

func allowanceDeps(fake *fakeCoderabbitGH, now time.Time) Deps {
	return Deps{GH: fake.runner(), Clock: fixedCoderabbitClock(now), RepoRoot: "testdata"}
}

func allowanceDepsWithConfig(
	t *testing.T,
	fake *fakeCoderabbitGH,
	now time.Time,
	config string,
) Deps {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".coderabbit.yaml"), []byte(config), 0o600); err != nil {
		t.Fatalf("write .coderabbit.yaml: %v", err)
	}
	return Deps{GH: fake.runner(), Clock: fixedCoderabbitClock(now), RepoRoot: root}
}

func newAllowanceFake() *fakeCoderabbitGH {
	fake := newFakeCoderabbitGH()
	fake.comments = map[int][]gh.IssueComment{1: {}}
	fake.events = map[int][]gh.IssueEvent{1: {}}
	return fake
}

func runAllowance(t *testing.T, deps Deps) (AllowanceResult, int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	result, status := Allowance(context.Background(), deps, &stdout, &stderr)
	return result, status, stdout.String(), stderr.String()
}

func runAllowanceForPullRequest(
	t *testing.T,
	pullRequest int,
	deps Deps,
) (AllowanceResult, int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	result, status := AllowanceForPullRequest(context.Background(), pullRequest, deps, &stdout, &stderr)
	return result, status, stdout.String()
}

func assertFreeAllowance(t *testing.T, status int, stdout string) {
	t.Helper()
	if status != 0 || !strings.Contains(stdout, freeLine) {
		t.Fatalf("status = %d stdout = %q, want free", status, stdout)
	}
}

var (
	allowanceTestNow = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	diffA            = strings.Repeat("a", 40)
	diffB            = strings.Repeat("b", 40)
)

func addReviewedTrigger(
	fake *fakeCoderabbitGH,
	pr int,
	login, body string,
	at time.Time,
	commit string,
	url string,
) {
	fake.comments[1] = append(fake.comments[1], coderabbitComment(login, body, at, url))
	fake.prReviews[pr] = append(fake.prReviews[pr], coderabbitReview(
		"COMMENTED",
		"review body",
		at.Add(5*time.Minute),
		commit,
	))
}

func TestDefaultDeps(t *testing.T) {
	deps := DefaultDeps()

	if deps.GH == nil || deps.Clock == nil || deps.Sleeper == nil {
		t.Errorf("deps = %+v, want non-nil production seams", deps)
	}
	if deps.RepoRoot != "" {
		t.Errorf("RepoRoot = %q, want empty", deps.RepoRoot)
	}
	if deps.Classifier != nil {
		t.Errorf("Classifier = %v, want nil", deps.Classifier)
	}
}

func TestDefaultDepsDoesNotReadEnv(t *testing.T) {
	t.Setenv("DEVTOOL_REPO_ROOT", "/from/env")

	if deps := DefaultDeps(); deps.RepoRoot != "" {
		t.Errorf("DefaultDeps().RepoRoot = %q, want empty", deps.RepoRoot)
	}
	if filled := (Deps{}).withDefaults(); filled.RepoRoot != "" {
		t.Errorf("withDefaults().RepoRoot = %q, want empty", filled.RepoRoot)
	}
}

func TestWithDefaults(t *testing.T) {
	t.Setenv("DEVTOOL_REPO_ROOT", "/from/env")

	filled := Deps{}.withDefaults()

	if filled.GH == nil || filled.Clock == nil || filled.Sleeper == nil {
		t.Fatalf("withDefaults() = %+v, want non-nil production seams", filled)
	}
	if filled.RepoRoot != "" {
		t.Errorf("RepoRoot = %q, want empty", filled.RepoRoot)
	}

	runner := gh.RunnerFunc(func(context.Context, ...string) (string, error) {
		t.Error("injected runner must be preserved")
		return "", nil
	})
	clock := poll.ClockFunc(func() time.Time { return allowanceTestNow })
	sleeper := poll.SleeperFunc(func(context.Context, time.Duration) error { return nil })
	kept := Deps{
		GH:       runner,
		Clock:    clock,
		Sleeper:  sleeper,
		RepoRoot: "/explicit",
	}.withDefaults()

	if kept.GH == nil || kept.Clock == nil || kept.Sleeper == nil {
		t.Fatalf("withDefaults() = %+v, want the injected seams preserved", kept)
	}
	if kept.RepoRoot != "/explicit" {
		t.Errorf("RepoRoot = %q, want /explicit", kept.RepoRoot)
	}
}

func TestAllowanceFree(t *testing.T) {
	now := allowanceTestNow
	recent := now.Add(-10 * time.Minute)
	stale := now.Add(-90 * time.Minute)
	fake := newAllowanceFake()
	fake.comments[1] = []gh.IssueComment{
		coderabbitComment("me", "@coderabbitai review", stale, "https://example.test/pull/1#old"),
		coderabbitComment("someone", "@coderabbitai full review", recent, "https://example.test/pull/2#theirs"),
		coderabbitComment("me", "looks good", recent, "https://example.test/pull/3#chat"),
	}
	fake.events[1] = []gh.IssueEvent{
		coderabbitLabelEvent("me", "review-ready", stale, "https://example.test/pull/4", true),
		coderabbitLabelEvent("me", "documentation", recent, "https://example.test/pull/5", true),
	}

	result, status, stdout, stderr := runAllowance(t, allowanceDeps(fake, now))

	if status != 0 {
		t.Fatalf("status = %d, want 0; stdout %q stderr %q", status, stdout, stderr)
	}
	if !result.Free {
		t.Error("result.Free = false, want true")
	}
	if result.Line != freeLine || stdout != freeLine+"\n" {
		t.Errorf("Line/stdout = %q/%q, want %q", result.Line, stdout, freeLine)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty", stderr)
	}
	if !callsContain(
		fake.calls,
		"api repos/{owner}/{repo}/issues/comments?sort=created&direction=desc&per_page=100&page=1",
	) {
		t.Errorf("calls = %v, want the comments listing with an ampersand separator", fake.calls)
	}
}

func TestAllowanceSpent(t *testing.T) {
	now := allowanceTestNow

	t.Run("names the older of the two most recent triggers", func(t *testing.T) {
		fake := newAllowanceFake()
		oldest := now.Add(-50 * time.Minute)
		middle := now.Add(-30 * time.Minute)
		newest := now.Add(-10 * time.Minute)
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", oldest, "https://example.test/pull/1#oldest"),
			coderabbitComment("me", "@coderabbitai full review", middle, "https://example.test/pull/2#middle"),
			coderabbitComment("me", "@coderabbitai review", newest, "https://example.test/pull/3#newest"),
		}

		result, status, stdout, stderr := runAllowance(t, allowanceDeps(fake, now))

		wantUntil := middle.Add(time.Hour).UTC()
		wantURL := "https://example.test/pull/2#middle"
		wantLine := fmt.Sprintf(spentLineFormat, wantUntil.Format(time.RFC3339), wantURL)
		if status != 3 {
			t.Fatalf("status = %d, want 3; stdout %q stderr %q", status, stdout, stderr)
		}
		if result.Free {
			t.Error("result.Free = true, want false")
		}
		if !result.Until.Equal(wantUntil) {
			t.Errorf("Until = %s, want %s", result.Until, wantUntil)
		}
		if result.URL != wantURL {
			t.Errorf("URL = %q, want %q", result.URL, wantURL)
		}
		if result.Line != wantLine || stdout != wantLine+"\n" {
			t.Errorf("Line/stdout = %q/%q, want %q", result.Line, stdout, wantLine)
		}
	})

	t.Run("counts a review-ready label beside a comment", func(t *testing.T) {
		fake := newAllowanceFake()
		earlier := now.Add(-20 * time.Minute)
		recent := now.Add(-10 * time.Minute)
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", earlier, "https://example.test/pull/7#c"),
		}
		fake.events[1] = []gh.IssueEvent{
			coderabbitLabelEvent("me", "review-ready", recent, "https://example.test/pull/8", true),
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		if status != 3 {
			t.Fatalf("status = %d, want 3", status)
		}
		if result.URL != "https://example.test/pull/7#c" {
			t.Errorf("URL = %q, want the older comment trigger", result.URL)
		}
		if !result.Until.Equal(earlier.Add(time.Hour)) {
			t.Errorf("Until = %s, want %s", result.Until, earlier.Add(time.Hour))
		}
	})

	t.Run("strictly excludes a trigger at the cutoff", func(t *testing.T) {
		fake := newAllowanceFake()
		cutoff := now.Add(-time.Hour)
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", cutoff, "https://example.test/pull/21#boundary"),
			coderabbitComment(
				"me",
				"@coderabbitai review",
				cutoff.Add(time.Second),
				"https://example.test/pull/22#just-inside",
			),
		}

		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

		assertFreeAllowance(t, status, stdout)
	})

	t.Run("counts triggers just inside the hour window", func(t *testing.T) {
		fake := newAllowanceFake()
		inside := now.Add(-time.Hour + time.Second)
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", inside, "https://example.test/pull/31#a"),
			coderabbitComment("me", "@coderabbitai review", inside, "https://example.test/pull/32#b"),
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		if status != 3 {
			t.Fatalf("status = %d, want 3", status)
		}
		if result.URL != "https://example.test/pull/31#a" {
			t.Errorf("URL = %q, want the trigger just inside the window", result.URL)
		}
	})

	t.Run("trims newlines from the account login", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.login = "me\r\n"
		older := now.Add(-20 * time.Minute)
		recent := now.Add(-10 * time.Minute)
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", older, "https://example.test/pull/41#a"),
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/pull/42#b"),
		}

		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

		if status != 3 {
			t.Fatalf("status = %d want 3; stdout = %q", status, stdout)
		}
	})

	t.Run("sorts triggers before picking the blocking pair", func(t *testing.T) {
		fake := newAllowanceFake()
		oldest := now.Add(-50 * time.Minute)
		middle := now.Add(-30 * time.Minute)
		newest := now.Add(-10 * time.Minute)
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", newest, "https://example.test/pull/3#newest"),
			coderabbitComment("me", "@coderabbitai review", oldest, "https://example.test/pull/1#oldest"),
			coderabbitComment("me", "@coderabbitai review", middle, "https://example.test/pull/2#middle"),
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		if status != 3 {
			t.Fatalf("status = %d, want 3", status)
		}
		if result.URL != "https://example.test/pull/2#middle" {
			t.Errorf("URL = %q, want the middle trigger", result.URL)
		}
		wantUntil := middle.Add(time.Hour).UTC()
		if !result.Until.Equal(wantUntil) {
			t.Errorf("Until = %s, want %s", result.Until, wantUntil)
		}
	})
}

func TestWindowSlots(t *testing.T) {
	now := allowanceTestNow
	cutoff := now.Add(-time.Hour)
	slots := []trigger{
		{anchor: cutoff.Add(-time.Second), url: "before"},
		{anchor: cutoff, url: "at-cutoff"},
		{anchor: cutoff.Add(time.Second), url: "inside"},
		{anchor: now, url: "now"},
		{anchor: now.Add(time.Second), url: "future"},
	}

	kept := windowSlots(slots, now)
	got := make([]string, 0, len(kept))
	for _, slot := range kept {
		got = append(got, slot.url)
	}
	if !slices.Equal(got, []string{"inside", "now"}) {
		t.Fatalf("windowSlots = %v, want [inside now]", got)
	}
}

func TestAllowanceFromTriggersOrdersByAnchor(t *testing.T) {
	now := allowanceTestNow
	earlier := trigger{anchor: now.Add(-20 * time.Minute), url: "earlier"}
	later := trigger{anchor: now.Add(-10 * time.Minute), url: "later"}

	result := allowanceFromTriggers([]trigger{later, earlier})
	wantUntil := earlier.anchor.Add(time.Hour).UTC()
	if result.Free || result.URL != earlier.url || !result.Until.Equal(wantUntil) {
		t.Fatalf("result = %+v, want spent until %s at earlier URL", result, wantUntil)
	}
	if single := allowanceFromTriggers([]trigger{later}); !single.Free {
		t.Fatalf("single = %+v, want free below the trigger limit", single)
	}
}

func TestAllowancePoolAndPairing(t *testing.T) {
	now := allowanceTestNow
	recent := now.Add(-10 * time.Minute)

	t.Run("another actor's trigger on the login's PR charges the login", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment(
				"someone",
				"@coderabbitai review",
				now.Add(-30*time.Minute),
				"https://example.test/pull/6#a",
			),
			coderabbitComment(
				"someone",
				"@coderabbitai review",
				now.Add(-20*time.Minute),
				"https://example.test/pull/6#b",
			),
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		if status != 3 || result.URL != "https://example.test/pull/6#a" {
			t.Fatalf("status = %d result = %+v, want spent on the older trigger", status, result)
		}
	})

	t.Run("the login's trigger on another author's PR does not charge the login", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.pullAuthors[10] = "other"
		fake.pullAuthors[11] = "other"
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-30*time.Minute), "https://example.test/pull/10#a"),
			coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/11#b"),
		}

		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

		assertFreeAllowance(t, status, stdout)
		if callsContain(fake.calls, "pulls/10/reviews") {
			t.Errorf("calls = %v, should not read reviews for another author's PR", fake.calls)
		}
	})

	t.Run("continues past another author's pull request", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.pullAuthors[10] = "other"
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment(
				"me",
				"@coderabbitai review",
				now.Add(-40*time.Minute),
				"https://example.test/pull/10#other",
			),
			coderabbitComment("me", "@coderabbitai review", now.Add(-30*time.Minute), "https://example.test/pull/11#a"),
			coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/11#b"),
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		if status != 3 || result.URL != "https://example.test/pull/11#a" {
			t.Fatalf("status = %d result = %+v, want spent on the login's PR", status, result)
		}
	})

	t.Run("a head move discards an invalidated trigger", func(t *testing.T) {
		triggers := []trigger{
			{at: now.Add(-40 * time.Minute), url: "https://example.test/pull/6#a"},
			{at: now.Add(-15 * time.Minute), url: "https://example.test/pull/6#b"},
		}

		charged, pending, err := pairChargedTriggers(
			triggers,
			nil,
			nil,
			[]timelineEvent{coderabbitMoveEvent("committed", now.Add(-25*time.Minute))},
			now.Add(-time.Hour).Unix(),
		)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 0 || len(pending) != 1 || pending[0].url != "https://example.test/pull/6#b" {
			t.Errorf("charged = %+v, pending = %+v, want only the post-move trigger pending", charged, pending)
		}
	})

	t.Run("a cherry-picked commit's old author date does not mask its committer date", func(t *testing.T) {
		body := `{"event":"committed","author":{"date":"` +
			now.Add(-2*time.Hour).Format(time.RFC3339) +
			`"},"committer":{"date":"` +
			now.Add(-15*time.Minute).Format(time.RFC3339) +
			`"}}`
		var move timelineEvent
		if err := json.Unmarshal([]byte(body), &move); err != nil {
			t.Fatalf("unmarshal committed event: %v", err)
		}
		triggers := []trigger{{at: now.Add(-20 * time.Minute), url: "https://example.test/pull/6#a"}}

		charged, pending, err := pairChargedTriggers(
			triggers,
			nil,
			nil,
			[]timelineEvent{move},
			now.Add(-time.Hour).Unix(),
		)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 0 || len(pending) != 0 {
			t.Errorf("charged = %+v, pending = %+v, want move to discard the trigger", charged, pending)
		}
	})

	t.Run("a force push uses its created_at time", func(t *testing.T) {
		triggers := []trigger{{at: now.Add(-20 * time.Minute), url: "https://example.test/pull/6#a"}}

		charged, pending, err := pairChargedTriggers(
			triggers,
			nil,
			nil,
			[]timelineEvent{coderabbitMoveEvent("head_ref_force_pushed", now.Add(-15*time.Minute))},
			now.Add(-time.Hour).Unix(),
		)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 0 || len(pending) != 0 {
			t.Errorf("charged = %+v, pending = %+v, want move to discard the trigger", charged, pending)
		}
	})

	t.Run("a base move discards a pending trigger", func(t *testing.T) {
		triggers := []trigger{{at: now.Add(-20 * time.Minute), url: "https://example.test/pull/6#a"}}

		charged, pending, err := pairChargedTriggers(
			triggers,
			nil,
			nil,
			[]timelineEvent{coderabbitMoveEvent("base_ref_changed", now.Add(-15*time.Minute))},
			now.Add(-time.Hour).Unix(),
		)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 0 || len(pending) != 0 {
			t.Errorf("charged = %+v, pending = %+v, want move to discard the trigger", charged, pending)
		}
	})

	t.Run("a head move before a trigger does not discard it", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/6#a"),
			coderabbitComment("me", "@coderabbitai review", now.Add(-15*time.Minute), "https://example.test/pull/7#b"),
		}
		fake.prTimeline[6] = []timelineEvent{
			coderabbitMoveEvent("head_ref_force_pushed", now.Add(-30*time.Minute)),
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		if status != 3 || result.URL != "https://example.test/pull/6#a" {
			t.Fatalf("status = %d result = %+v, want both pending triggers charged", status, result)
		}
	})

	t.Run("coalesced triggers on one head charge one slot", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-30*time.Minute), "https://example.test/pull/6#a"),
			coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/6#b"),
		}
		fake.prReviews[6] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", now.Add(-5*time.Minute), diffA),
		}

		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

		assertFreeAllowance(t, status, stdout)
	})

	t.Run("a review without a preceding trigger is ignored", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.prReviews[6] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", now.Add(-5*time.Minute), diffA),
			coderabbitReview("COMMENTED", "review body", now.Add(-4*time.Minute), diffB),
		}
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/7#a"),
		}

		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

		assertFreeAllowance(t, status, stdout)
	})

	t.Run("a notice clears a pending trigger", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-30*time.Minute), "https://example.test/pull/6#a"),
			coderabbitComment("me", "@coderabbitai review", now.Add(-10*time.Minute), "https://example.test/pull/7#b"),
		}
		fake.prComments[6] = []gh.IssueComment{
			coderabbitNoticeComment(
				"> ## Review limit reached\n> Next included review available in 18 minutes.",
				now.Add(-20*time.Minute),
				"https://example.test/pull/6#notice",
			),
		}

		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

		assertFreeAllowance(t, status, stdout)
	})

	t.Run("an already-reviewed notice clears a pending trigger", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-30*time.Minute), "https://example.test/pull/6#a"),
			coderabbitComment("me", "@coderabbitai review", now.Add(-10*time.Minute), "https://example.test/pull/7#b"),
		}
		fake.prComments[6] = []gh.IssueComment{
			coderabbitNoticeComment(
				"Already reviewed the last commit. Use `@coderabbitai full review`.",
				now.Add(-20*time.Minute),
				"https://example.test/pull/6#notice",
			),
		}

		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

		assertFreeAllowance(t, status, stdout)
	})

	t.Run("pending triggers still count", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/6#a"),
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/pull/7#b"),
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		if status != 3 || result.URL != "https://example.test/pull/6#a" {
			t.Fatalf("status = %d result = %+v, want pending triggers charged", status, result)
		}
	})
}

func TestAllowanceLabelPathFilters(t *testing.T) {
	now := allowanceTestNow
	older := now.Add(-20 * time.Minute)
	recent := now.Add(-10 * time.Minute)
	config := labelPathFilterConfig

	labelFake := func() *fakeCoderabbitGH {
		fake := newAllowanceFake()
		fake.events[1] = []gh.IssueEvent{
			coderabbitLabelEvent("someone", "review-ready", older, "https://example.test/pull/8#a", true),
			coderabbitLabelEvent("someone", "review-ready", recent, "https://example.test/pull/8#b", true),
		}
		return fake
	}

	t.Run("a draft pull request ignores pending label triggers", func(t *testing.T) {
		fake := labelFake()
		fake.pullDrafts[8] = true

		_, status, stdout, _ := runAllowance(t, allowanceDepsWithConfig(t, fake, now, config))

		assertFreeAllowance(t, status, stdout)
	})

	t.Run("a non-matching base branch ignores pending label triggers", func(t *testing.T) {
		fake := labelFake()
		fake.pullBases[8] = "feature/topic"

		_, status, stdout, _ := runAllowance(t, allowanceDepsWithConfig(t, fake, now, config))

		assertFreeAllowance(t, status, stdout)
	})

	t.Run("a filtered label trigger that ran a review still counts", func(t *testing.T) {
		for _, testCase := range []struct {
			name  string
			setup func(*fakeCoderabbitGH)
		}{
			{
				name:  "after the pull request becomes a draft",
				setup: func(fake *fakeCoderabbitGH) { fake.pullDrafts[8] = true },
			},
			{
				name:  "after the base branch is retargeted away from the filter",
				setup: func(fake *fakeCoderabbitGH) { fake.pullBases[8] = "feature/topic" },
			},
		} {
			t.Run(testCase.name, func(t *testing.T) {
				fake := newAllowanceFake()
				testCase.setup(fake)
				fake.events[1] = []gh.IssueEvent{
					coderabbitLabelEvent(
						"someone",
						"review-ready",
						older,
						"https://example.test/pull/8#label",
						true,
					),
				}
				fake.prReviews[8] = []gh.Review{
					coderabbitReview(
						"COMMENTED",
						"review body",
						older.Add(5*time.Minute),
						diffA,
					),
				}
				fake.comments[1] = []gh.IssueComment{
					coderabbitComment(
						"me",
						"@coderabbitai review",
						recent,
						"https://example.test/pull/8#comment",
					),
				}

				result, status, _ := runAllowanceForPullRequest(
					t,
					8,
					allowanceDepsWithConfig(t, fake, now, config),
				)

				if status != 3 || result.URL != "https://example.test/pull/8#label" {
					t.Fatalf(
						"status = %d result = %+v, want spent on the reviewed label trigger",
						status,
						result,
					)
				}
			})
		}
	})

	t.Run("an ignored author's label triggers do not count", func(t *testing.T) {
		fake := labelFake()
		fake.pullAuthors[8] = "dependabot[bot]"

		_, status, stdout := runAllowanceForPullRequest(
			t,
			8,
			allowanceDepsWithConfig(t, fake, now, config),
		)

		assertFreeAllowance(t, status, stdout)
	})

	t.Run("ignore_usernames is case-sensitive", func(t *testing.T) {
		fake := labelFake()
		fake.pullAuthors[8] = "dependabot[bot]"
		caseConfig := `reviews:
  auto_review:
    ignore_usernames:
      - "Dependabot[bot]"
`

		result, status, _ := runAllowanceForPullRequest(
			t,
			8,
			allowanceDepsWithConfig(t, fake, now, caseConfig),
		)

		if status != 3 || result.URL != "https://example.test/pull/8#a" {
			t.Fatalf("status = %d result = %+v, want spent on the label trigger", status, result)
		}
	})

	t.Run("ignore_usernames is trimmed", func(t *testing.T) {
		fake := labelFake()
		fake.pullAuthors[8] = "dependabot[bot]"
		paddedConfig := `reviews:
  auto_review:
    ignore_usernames:
      - "  dependabot[bot]  "
`

		_, status, stdout := runAllowanceForPullRequest(
			t,
			8,
			allowanceDepsWithConfig(t, fake, now, paddedConfig),
		)

		assertFreeAllowance(t, status, stdout)
	})

	t.Run("empty base_branches allows only the default branch", func(t *testing.T) {
		emptyConfig := `reviews:
  auto_review:
    base_branches: []
`
		fake := labelFake()
		fake.pullBases[8] = "feature/topic"
		_, status, stdout, _ := runAllowance(
			t,
			allowanceDepsWithConfig(t, fake, now, emptyConfig),
		)
		assertFreeAllowance(t, status, stdout)

		fake = labelFake()
		fake.pullBases[8] = "main"
		result, status, _, _ := runAllowance(
			t,
			allowanceDepsWithConfig(t, fake, now, emptyConfig),
		)
		if status != 3 || result.URL != "https://example.test/pull/8#a" {
			t.Fatalf("status = %d result = %+v, want spent on the default branch", status, result)
		}
	})

	t.Run("base_branches adds to the default branch", func(t *testing.T) {
		releaseConfig := `reviews:
  auto_review:
    base_branches:
      - "^release/.*$"
`
		for _, testCase := range []struct {
			base   string
			spent  bool
			reason string
		}{
			{base: "main", spent: true, reason: "default branch"},
			{base: "release/0.8", spent: true, reason: "matching base_branches"},
			{base: "feature/topic", spent: false, reason: "non-matching branch"},
		} {
			t.Run(testCase.base, func(t *testing.T) {
				fake := labelFake()
				fake.pullBases[8] = testCase.base
				result, status, stdout, _ := runAllowance(
					t,
					allowanceDepsWithConfig(t, fake, now, releaseConfig),
				)
				if !testCase.spent {
					assertFreeAllowance(t, status, stdout)
					return
				}
				if status != 3 || result.URL != "https://example.test/pull/8#a" {
					t.Fatalf(
						"status = %d result = %+v, want spent on the %s",
						status,
						result,
						testCase.reason,
					)
				}
			})
		}
	})

	t.Run("a github-actions author's label triggers do not count", func(t *testing.T) {
		fake := labelFake()
		fake.pullAuthors[8] = "github-actions[bot]"

		_, status, stdout := runAllowanceForPullRequest(
			t,
			8,
			allowanceDepsWithConfig(t, fake, now, config),
		)

		assertFreeAllowance(t, status, stdout)
	})

	t.Run("explicit review comments bypass the label filters", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.pullDrafts[8] = true
		fake.pullBases[8] = "feature/topic"
		fake.pullAuthors[8] = "dependabot[bot]"
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", older, "https://example.test/pull/8#a"),
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/pull/8#b"),
		}

		result, status, _ := runAllowanceForPullRequest(
			t,
			8,
			allowanceDepsWithConfig(t, fake, now, config),
		)

		if status != 3 || result.URL != "https://example.test/pull/8#a" {
			t.Fatalf("status = %d result = %+v, want spent on the comments", status, result)
		}
	})

	t.Run("filtered label triggers keep explicit review comments", func(t *testing.T) {
		fake := labelFake()
		fake.pullDrafts[8] = true
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", older, "https://example.test/pull/8#a"),
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/pull/8#b"),
		}

		result, status, _ := runAllowanceForPullRequest(
			t,
			8,
			allowanceDepsWithConfig(t, fake, now, config),
		)

		if status != 3 || result.URL != "https://example.test/pull/8#a" {
			t.Fatalf("status = %d result = %+v, want spent on the comments", status, result)
		}
	})

	t.Run("a matching base branch still counts label triggers", func(t *testing.T) {
		fake := labelFake()
		fake.pullBases[8] = "release/0.8"

		result, status, _, _ := runAllowance(t, allowanceDepsWithConfig(t, fake, now, config))

		if status != 3 || result.URL != "https://example.test/pull/8#a" {
			t.Fatalf("status = %d result = %+v, want spent on the label trigger", status, result)
		}
	})

	t.Run("a configuration allowing drafts counts label triggers on them", func(t *testing.T) {
		fake := labelFake()
		fake.pullDrafts[8] = true
		draftConfig := `reviews:
  auto_review:
    drafts: true
`

		result, status, _, _ := runAllowance(t, allowanceDepsWithConfig(t, fake, now, draftConfig))

		if status != 3 || result.URL != "https://example.test/pull/8#a" {
			t.Fatalf("status = %d result = %+v, want spent on the label trigger", status, result)
		}
	})

	t.Run("a missing configuration fails when a label trigger needs it", func(t *testing.T) {
		fake := labelFake()
		deps := allowanceDepsWithConfig(t, fake, now, config)
		deps.RepoRoot = t.TempDir()
		var stdout, stderr bytes.Buffer

		_, status := Allowance(context.Background(), deps, &stdout, &stderr)

		if status != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "CodeRabbit configuration") {
			t.Fatalf(
				"status = %d stdout = %q stderr = %q, want configuration failure",
				status,
				stdout.String(),
				stderr.String(),
			)
		}
	})

	t.Run("a malformed configuration fails", func(t *testing.T) {
		fake := labelFake()
		malformedConfig := `reviews: [
`
		var stdout, stderr bytes.Buffer

		_, status := Allowance(
			context.Background(),
			allowanceDepsWithConfig(t, fake, now, malformedConfig),
			&stdout,
			&stderr,
		)

		if status != 1 || stdout.Len() != 0 ||
			!strings.Contains(stderr.String(), "cannot parse .coderabbit.yaml") {
			t.Fatalf(
				"status = %d stdout = %q stderr = %q, want configuration parse failure",
				status,
				stdout.String(),
				stderr.String(),
			)
		}
	})

	t.Run("an invalid base branch pattern fails", func(t *testing.T) {
		fake := labelFake()
		invalidConfig := `reviews:
  auto_review:
    base_branches:
      - "("
`
		var stdout, stderr bytes.Buffer

		_, status := Allowance(
			context.Background(),
			allowanceDepsWithConfig(t, fake, now, invalidConfig),
			&stdout,
			&stderr,
		)

		if status != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "base_branches") {
			t.Fatalf(
				"status = %d stdout = %q stderr = %q, want base branch pattern failure",
				status,
				stdout.String(),
				stderr.String(),
			)
		}
	})
}

const labelPathFilterConfig = `reviews:
  auto_review:
    drafts: false
    base_branches:
      - "^main$"
      - "^release/.*$"
    ignore_usernames:
      - "dependabot[bot]"
      - "github-actions[bot]"
`

func TestAllowanceLabelPathFilterInProgressReview(t *testing.T) {
	now := allowanceTestNow
	older := now.Add(-20 * time.Minute)
	recent := now.Add(-10 * time.Minute)

	t.Run("a filtered label trigger with an in-progress review still counts", func(t *testing.T) {
		for _, testCase := range []struct {
			name  string
			setup func(*fakeCoderabbitGH)
		}{
			{
				name:  "after the pull request becomes a draft",
				setup: func(fake *fakeCoderabbitGH) { fake.pullDrafts[8] = true },
			},
			{
				name:  "after the base branch is retargeted away from the filter",
				setup: func(fake *fakeCoderabbitGH) { fake.pullBases[8] = "feature/topic" },
			},
		} {
			t.Run(testCase.name, func(t *testing.T) {
				fake := newAllowanceFake()
				testCase.setup(fake)
				fake.events[1] = []gh.IssueEvent{
					coderabbitLabelEvent(
						"someone",
						"review-ready",
						older,
						"https://example.test/pull/8#label",
						true,
					),
				}
				started := older.Add(5 * time.Minute)
				fake.checkRuns[fmt.Sprintf("%040x", 8)] = []gh.CheckRun{
					testRun(1, "in_progress", "Reviewing", &started),
				}
				fake.comments[1] = []gh.IssueComment{
					coderabbitComment(
						"me",
						"@coderabbitai review",
						recent,
						"https://example.test/pull/8#comment",
					),
				}

				result, status, _ := runAllowanceForPullRequest(
					t,
					8,
					allowanceDepsWithConfig(t, fake, now, labelPathFilterConfig),
				)

				if status != 3 ||
					result.URL != "https://example.test/pull/8#label" ||
					!result.Until.Equal(started.Add(time.Hour).UTC()) {
					t.Fatalf(
						"status = %d result = %+v, want spent on the in-progress label trigger",
						status,
						result,
					)
				}
			})
		}
	})

	t.Run("an older filtered label does not claim the comment's in-progress review", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.pullDrafts[8] = true
		fake.events[1] = []gh.IssueEvent{
			coderabbitLabelEvent(
				"someone",
				"review-ready",
				older,
				"https://example.test/pull/8#label",
				true,
			),
		}
		started := recent.Add(2 * time.Minute)
		fake.checkRuns[fmt.Sprintf("%040x", 8)] = []gh.CheckRun{
			testRun(1, "in_progress", "Reviewing", &started),
		}
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment(
				"me",
				"@coderabbitai review",
				recent,
				"https://example.test/pull/8#comment",
			),
		}

		result, status, _ := runAllowanceForPullRequest(
			t,
			8,
			allowanceDepsWithConfig(t, fake, now, labelPathFilterConfig),
		)

		if status != 0 || !result.Free {
			t.Fatalf("status = %d result = %+v, want free with only the explicit comment", status, result)
		}
	})
}

func TestAllowanceReviewEvidence(t *testing.T) {
	now := allowanceTestNow

	t.Run("a summary-only reviewed run charges the request", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-30*time.Minute), "https://example.test/pull/6#a"),
			coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/6#b"),
		}
		fake.prComments[6] = []gh.IssueComment{
			coderabbitSummaryComment(diffA, now.Add(-5*time.Minute), "https://example.test/pull/6#summary"),
		}

		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

		assertFreeAllowance(t, status, stdout)
	})

	t.Run("empty-bodied commented reviews do not count", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-30*time.Minute), "https://example.test/pull/6#a"),
			coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/6#b"),
		}
		fake.prReviews[6] = []gh.Review{
			coderabbitReview("COMMENTED", "", now.Add(-5*time.Minute), diffA),
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		if status != 3 || result.URL != "https://example.test/pull/6#a" {
			t.Fatalf("status = %d result = %+v, want both pending triggers charged", status, result)
		}
	})

	t.Run("an approved empty-bodied review counts", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-30*time.Minute), "https://example.test/pull/6#a"),
			coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/6#b"),
		}
		fake.prReviews[6] = []gh.Review{
			coderabbitReview("APPROVED", "", now.Add(-5*time.Minute), diffA),
		}

		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

		assertFreeAllowance(t, status, stdout)
	})

	t.Run("a reviewed summary charges the newest matching pending trigger", func(t *testing.T) {
		charged, pending, err := pairChargedTriggers(
			[]trigger{
				{at: now.Add(-30 * time.Minute), url: "older"},
				{at: now.Add(-20 * time.Minute), url: "newer"},
			},
			nil,
			[]gh.IssueComment{
				coderabbitSummaryComment(diffA, now.Add(-5*time.Minute), "https://example.test/pull/6#summary"),
			},
			nil,
			now.Add(-time.Hour).Unix(),
		)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 1 || charged[0].url != "newer" || len(pending) != 0 {
			t.Errorf("charged = %+v, pending = %+v, want only newer charged", charged, pending)
		}
	})

	t.Run("a review object and its summary count once", func(t *testing.T) {
		reviewAt := now.Add(-30 * time.Minute)
		summaryAt := now.Add(-10 * time.Minute)
		triggers := []trigger{
			{at: now.Add(-50 * time.Minute), url: "https://example.test/pull/6#a"},
			{at: now.Add(-40 * time.Minute), url: "https://example.test/pull/6#b"},
		}
		reviews := []gh.Review{
			coderabbitReview("COMMENTED", "review body", reviewAt, diffA),
		}
		comments := []gh.IssueComment{
			coderabbitSummaryComment(diffA, summaryAt, "https://example.test/pull/6#summary"),
			coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/6#c"),
		}
		// The trigger at -20m is not in triggers; add it as a pending trigger to prove
		// the summary of the earlier review does not consume it.
		triggers = append(triggers, trigger{at: now.Add(-20 * time.Minute), url: "https://example.test/pull/6#c"})

		charged, pending, err := pairChargedTriggers(
			triggers,
			reviews,
			comments,
			nil,
			now.Add(-time.Hour).Unix(),
		)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 1 || charged[0].url != "https://example.test/pull/6#b" {
			t.Errorf("charged = %+v, want only the trigger before the review", charged)
		}
		if len(pending) != 1 || pending[0].url != "https://example.test/pull/6#c" {
			t.Errorf("pending = %+v, want the later trigger pending", pending)
		}
	})

	t.Run("a reviewed summary later marked rate-limited charges the earlier trigger", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-30*time.Minute), "https://example.test/pull/6#a"),
			coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/6#b"),
			coderabbitComment("me", "@coderabbitai review", now.Add(-15*time.Minute), "https://example.test/pull/7#c"),
		}
		fake.prComments[6] = []gh.IssueComment{
			coderabbitRateLimitedSummaryComment(
				diffA,
				now.Add(-5*time.Minute),
				now.Add(-5*time.Minute),
			),
		}
		fake.prReviews[7] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", now.Add(-10*time.Minute), diffB),
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		if status != 3 || result.URL != "https://example.test/pull/6#a" {
			t.Fatalf("status = %d result = %+v, want spent naming the earlier trigger", status, result)
		}
	})

	t.Run("a reviewed summary replaced by a notice keeps the completed review", func(t *testing.T) {
		summary := coderabbitRateLimitedSummaryComment(
			diffA,
			now.Add(-5*time.Minute),
			now.Add(-5*time.Minute),
		)
		cases := []struct {
			name     string
			triggers []trigger
			charged  []string
		}{
			{
				name:     "single pending trigger",
				triggers: []trigger{{at: now.Add(-30 * time.Minute), url: "a"}},
				charged:  []string{"a"},
			},
			{
				name: "two pending triggers charge the earlier",
				triggers: []trigger{
					{at: now.Add(-30 * time.Minute), url: "a"},
					{at: now.Add(-20 * time.Minute), url: "b"},
				},
				charged: []string{"a"},
			},
			{
				name:     "no pending trigger charges nothing",
				triggers: nil,
				charged:  nil,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				charged, pending, err := pairChargedTriggers(
					tc.triggers,
					nil,
					[]gh.IssueComment{summary},
					nil,
					now.Add(-time.Hour).Unix(),
				)
				if err != nil {
					t.Fatalf("pairChargedTriggers: %v", err)
				}
				got := make([]string, 0, len(charged))
				for _, item := range charged {
					got = append(got, item.url)
				}
				if !slices.Equal(got, tc.charged) {
					t.Errorf("charged = %v, want %v", got, tc.charged)
				}
				if len(pending) != 0 {
					t.Errorf("pending = %+v, want empty", pending)
				}
			})
		}
	})

	t.Run("a notice phrase inside code does not clear pending triggers", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-30*time.Minute), "https://example.test/pull/6#a"),
			coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/6#b"),
		}
		fake.prComments[6] = []gh.IssueComment{
			coderabbitNoticeComment(
				"CodeRabbit replies with:\n\n```\n> ## Review limit reached\nAlready reviewed the last commit.\n```",
				now.Add(-10*time.Minute),
				"https://example.test/pull/6#notice",
			),
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		if status != 3 || result.URL != "https://example.test/pull/6#a" {
			t.Fatalf("status = %d result = %+v, want pending triggers charged", status, result)
		}
	})

	t.Run("rate-limit and skip summaries are notices not reviews", func(t *testing.T) {
		rateLimited := `<!-- This is an auto-generated comment: summarize by coderabbit.ai -->
<!-- This is an auto-generated comment: rate limited by coderabbit.ai -->
> ## Review limit reached`
		skipped := `<!-- This is an auto-generated comment: summarize by coderabbit.ai -->
<!-- This is an auto-generated comment: skip review by coderabbit.ai -->
> ## Review skipped`
		for name, body := range map[string]string{
			"rate limit": rateLimited,
			"skip":       skipped,
		} {
			t.Run(name, func(t *testing.T) {
				fake := newAllowanceFake()
				fake.comments[1] = []gh.IssueComment{
					coderabbitComment(
						"me",
						"@coderabbitai review",
						now.Add(-20*time.Minute),
						"https://example.test/pull/6#a",
					),
				}
				fake.prComments[6] = []gh.IssueComment{
					coderabbitNoticeComment(body, now.Add(-10*time.Minute), "https://example.test/pull/6#notice"),
				}

				_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

				assertFreeAllowance(t, status, stdout)
			})
		}
	})
}

func TestAllowanceHeadAwarePairing(t *testing.T) {
	now := allowanceTestNow
	cutoff := now.Add(-time.Hour).Unix()
	unmatched := strings.Repeat("c", 40)

	t.Run("a move before the cutoff still establishes the current head", func(t *testing.T) {
		triggers := []trigger{{at: now.Add(-20 * time.Minute), url: "a"}}
		timeline := []timelineEvent{
			coderabbitHeadMoveEvent("committed", now.Add(-2*time.Hour), diffA),
		}
		reviews := []gh.Review{
			coderabbitReview("COMMENTED", "review body", now.Add(-10*time.Minute), diffB),
		}

		charged, pending, err := pairChargedTriggers(triggers, reviews, nil, timeline, cutoff)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 0 {
			t.Errorf("charged = %+v, want none for an unmatched old commit", charged)
		}
		if len(pending) != 1 || pending[0].url != "a" {
			t.Errorf("pending = %+v, want a pending", pending)
		}
	})

	t.Run("a sha-less head move clears the tracked head", func(t *testing.T) {
		triggers := []trigger{{at: now.Add(-20 * time.Minute), url: "a"}}
		timeline := []timelineEvent{
			coderabbitHeadMoveEvent("committed", now.Add(-50*time.Minute), diffA),
			coderabbitMoveEvent("committed", now.Add(-30*time.Minute)),
		}
		reviews := []gh.Review{
			coderabbitReview("COMMENTED", "review body", now.Add(-10*time.Minute), diffA),
		}

		charged, pending, err := pairChargedTriggers(triggers, reviews, nil, timeline, cutoff)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 0 {
			t.Errorf("charged = %+v, want none after an unidentifiable head move", charged)
		}
		if len(pending) != 1 || pending[0].url != "a" {
			t.Errorf("pending = %+v, want a pending", pending)
		}
	})

	t.Run("a rate-limited summary charges the trigger on the reviewed head", func(t *testing.T) {
		triggers := []trigger{
			{at: now.Add(-40 * time.Minute), url: "a"},
			{at: now.Add(-20 * time.Minute), url: "b"},
		}
		timeline := []timelineEvent{
			coderabbitHeadMoveEvent("committed", now.Add(-50*time.Minute), diffA),
			coderabbitHeadMoveEvent("head_ref_force_pushed", now.Add(-30*time.Minute), diffB),
		}
		comments := []gh.IssueComment{
			coderabbitRateLimitedSummaryComment(
				diffA,
				now.Add(-55*time.Minute),
				now.Add(-5*time.Minute),
			),
		}

		charged, pending, err := pairChargedTriggers(triggers, nil, comments, timeline, cutoff)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 1 || charged[0].url != "a" || len(pending) != 0 {
			t.Errorf("charged = %+v, pending = %+v, want only a charged", charged, pending)
		}
	})

	t.Run("a review for an earlier head charges its cleared trigger and keeps newer pending", func(t *testing.T) {
		triggers := []trigger{
			{at: now.Add(-40 * time.Minute), url: "a"},
			{at: now.Add(-20 * time.Minute), url: "b"},
		}
		timeline := []timelineEvent{
			coderabbitHeadMoveEvent("committed", now.Add(-50*time.Minute), diffA),
			coderabbitHeadMoveEvent("head_ref_force_pushed", now.Add(-30*time.Minute), diffB),
		}
		reviews := []gh.Review{
			coderabbitReview("COMMENTED", "review body", now.Add(-10*time.Minute), diffA),
		}

		charged, pending, err := pairChargedTriggers(triggers, reviews, nil, timeline, cutoff)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 1 || charged[0].url != "a" {
			t.Errorf("charged = %+v, want only a charged", charged)
		}
		if len(pending) != 1 || pending[0].url != "b" {
			t.Errorf("pending = %+v, want b pending", pending)
		}
	})

	t.Run("same-head triggers charge the earlier one with a combined summary", func(t *testing.T) {
		triggers := []trigger{
			{at: now.Add(-40 * time.Minute), url: "a"},
			{at: now.Add(-20 * time.Minute), url: "b"},
		}
		timeline := []timelineEvent{
			coderabbitHeadMoveEvent("committed", now.Add(-50*time.Minute), diffA),
		}
		comments := []gh.IssueComment{
			coderabbitRateLimitedSummaryComment(
				diffA,
				now.Add(-55*time.Minute),
				now.Add(-5*time.Minute),
			),
		}

		charged, pending, err := pairChargedTriggers(triggers, nil, comments, timeline, cutoff)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 1 || charged[0].url != "a" || len(pending) != 0 {
			t.Errorf("charged = %+v, pending = %+v, want only a charged", charged, pending)
		}
	})

	t.Run("cleared same-head triggers coalesce to the latest before the notice", func(t *testing.T) {
		triggers := []trigger{
			{at: now.Add(-40 * time.Minute), url: "a"},
			{at: now.Add(-30 * time.Minute), url: "b"},
		}
		timeline := []timelineEvent{
			coderabbitHeadMoveEvent("committed", now.Add(-50*time.Minute), diffA),
			coderabbitHeadMoveEvent("head_ref_force_pushed", now.Add(-20*time.Minute), diffB),
		}
		comments := []gh.IssueComment{
			coderabbitRateLimitedSummaryComment(
				diffA,
				now.Add(-55*time.Minute),
				now.Add(-5*time.Minute),
			),
		}

		charged, pending, err := pairChargedTriggers(triggers, nil, comments, timeline, cutoff)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 1 || charged[0].url != "b" || len(pending) != 0 {
			t.Errorf("charged = %+v, pending = %+v, want only b charged", charged, pending)
		}
	})

	t.Run("a review of an unmatched commit leaves newer pending alone", func(t *testing.T) {
		triggers := []trigger{
			{at: now.Add(-40 * time.Minute), url: "a"},
			{at: now.Add(-20 * time.Minute), url: "b"},
		}
		timeline := []timelineEvent{
			coderabbitHeadMoveEvent("committed", now.Add(-50*time.Minute), diffA),
			coderabbitHeadMoveEvent("head_ref_force_pushed", now.Add(-30*time.Minute), diffB),
		}
		reviews := []gh.Review{
			coderabbitReview("COMMENTED", "review body", now.Add(-10*time.Minute), unmatched),
		}

		charged, pending, err := pairChargedTriggers(triggers, reviews, nil, timeline, cutoff)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 0 {
			t.Errorf("charged = %+v, want none", charged)
		}
		if len(pending) != 1 || pending[0].url != "b" {
			t.Errorf("pending = %+v, want b pending", pending)
		}
	})
}

func TestPairingChargesTriggerWithReviewedCommit(t *testing.T) {
	now := allowanceTestNow
	cutoff := now.Add(-time.Hour).Unix()

	t.Run("cleared trigger", func(t *testing.T) {
		reviewAt := now.Add(-10 * time.Minute)
		triggers := []trigger{
			{at: now.Add(-40 * time.Minute), url: "a"},
			{at: now.Add(-20 * time.Minute), url: "b"},
		}
		timeline := []timelineEvent{
			coderabbitHeadMoveEvent("committed", now.Add(-50*time.Minute), diffA),
			coderabbitHeadMoveEvent("head_ref_force_pushed", now.Add(-30*time.Minute), diffB),
		}
		reviews := []gh.Review{
			coderabbitReview("COMMENTED", "review body", reviewAt, diffA),
		}

		charged, _, err := pairChargedTriggers(triggers, reviews, nil, timeline, cutoff)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 1 || charged[0].commit != diffA || !charged[0].reviewedAt.Equal(reviewAt) {
			t.Fatalf("charged = %+v, want commit %s reviewed at %s", charged, diffA, reviewAt)
		}
	})

	t.Run("reviewed notice", func(t *testing.T) {
		reviewedAt := now.Add(-5 * time.Minute)
		triggers := []trigger{
			{at: now.Add(-40 * time.Minute), url: "a"},
			{at: now.Add(-20 * time.Minute), url: "b"},
		}
		timeline := []timelineEvent{
			coderabbitHeadMoveEvent("committed", now.Add(-50*time.Minute), diffA),
		}
		comments := []gh.IssueComment{
			coderabbitRateLimitedSummaryComment(
				diffA,
				now.Add(-55*time.Minute),
				reviewedAt,
			),
		}

		charged, _, err := pairChargedTriggers(triggers, nil, comments, timeline, cutoff)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 1 || charged[0].commit != diffA || !charged[0].reviewedAt.Equal(reviewedAt) {
			t.Fatalf("charged = %+v, want commit %s reviewed at %s", charged, diffA, reviewedAt)
		}
	})
}

func TestAllowancePairingClearedAndNotice(t *testing.T) {
	now := allowanceTestNow
	cutoff := now.Add(-time.Hour).Unix()

	t.Run("a sha-less force push clears the tracked head", func(t *testing.T) {
		triggers := []trigger{{at: now.Add(-20 * time.Minute), url: "a"}}
		timeline := []timelineEvent{
			coderabbitHeadMoveEvent("committed", now.Add(-50*time.Minute), diffA),
			coderabbitMoveEvent("head_ref_force_pushed", now.Add(-30*time.Minute)),
		}
		reviews := []gh.Review{
			coderabbitReview("COMMENTED", "review body", now.Add(-10*time.Minute), diffA),
		}

		charged, pending, err := pairChargedTriggers(triggers, reviews, nil, timeline, cutoff)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 0 {
			t.Errorf("charged = %+v, want none after a sha-less force push", charged)
		}
		if len(pending) != 1 || pending[0].url != "a" {
			t.Errorf("pending = %+v, want a pending", pending)
		}
	})

	t.Run("an unmatched review does not stop later matching reviews", func(t *testing.T) {
		triggers := []trigger{{at: now.Add(-30 * time.Minute), url: "a"}}
		timeline := []timelineEvent{
			coderabbitHeadMoveEvent("committed", now.Add(-50*time.Minute), diffA),
		}
		reviews := []gh.Review{
			coderabbitReview("COMMENTED", "review body", now.Add(-20*time.Minute), diffB),
			coderabbitReview("COMMENTED", "review body", now.Add(-10*time.Minute), diffA),
		}

		charged, pending, err := pairChargedTriggers(triggers, reviews, nil, timeline, cutoff)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 1 || charged[0].url != "a" || len(pending) != 0 {
			t.Errorf("charged = %+v, pending = %+v, want only a charged", charged, pending)
		}
	})

	t.Run("a cleared trigger is charged once and does not stop later reviews", func(t *testing.T) {
		triggers := []trigger{
			{at: now.Add(-40 * time.Minute), url: "a"},
			{at: now.Add(-20 * time.Minute), url: "b"},
		}
		timeline := []timelineEvent{
			coderabbitHeadMoveEvent("committed", now.Add(-50*time.Minute), diffA),
			coderabbitHeadMoveEvent("head_ref_force_pushed", now.Add(-30*time.Minute), diffB),
		}
		reviews := []gh.Review{
			coderabbitReview("COMMENTED", "review body", now.Add(-10*time.Minute), diffA),
			coderabbitReview("COMMENTED", "review body", now.Add(-8*time.Minute), diffA),
			coderabbitReview("COMMENTED", "review body", now.Add(-5*time.Minute), diffB),
		}

		charged, pending, err := pairChargedTriggers(triggers, reviews, nil, timeline, cutoff)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		got := make([]string, 0, len(charged))
		for _, item := range charged {
			got = append(got, item.url)
		}
		if !slices.Equal(got, []string{"a", "b"}) || len(pending) != 0 {
			t.Errorf("charged = %v, pending = %+v, want a and b charged", got, pending)
		}
	})

	t.Run("a reviewed notice charges a cleared trigger only once", func(t *testing.T) {
		triggers := []trigger{{at: now.Add(-40 * time.Minute), url: "a"}}
		timeline := []timelineEvent{
			coderabbitHeadMoveEvent("committed", now.Add(-50*time.Minute), diffA),
			coderabbitHeadMoveEvent("head_ref_force_pushed", now.Add(-30*time.Minute), diffB),
		}
		comments := []gh.IssueComment{
			coderabbitRateLimitedSummaryComment(diffA, now.Add(-20*time.Minute), now.Add(-20*time.Minute)),
			coderabbitRateLimitedSummaryComment(diffA, now.Add(-10*time.Minute), now.Add(-10*time.Minute)),
		}

		charged, pending, err := pairChargedTriggers(triggers, nil, comments, timeline, cutoff)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 1 || charged[0].url != "a" || len(pending) != 0 {
			t.Errorf("charged = %+v, pending = %+v, want only a charged once", charged, pending)
		}
	})

	t.Run("a reviewed notice drops the newest pending trigger when a cleared trigger also matches", func(t *testing.T) {
		triggers := []trigger{
			{at: now.Add(-50 * time.Minute), url: "cleared"},
			{at: now.Add(-30 * time.Minute), url: "pending"},
		}
		timeline := []timelineEvent{
			coderabbitHeadMoveEvent("committed", now.Add(-60*time.Minute), diffA),
			coderabbitHeadMoveEvent("committed", now.Add(-40*time.Minute), diffA),
		}
		comments := []gh.IssueComment{
			coderabbitRateLimitedSummaryComment(diffA, now.Add(-20*time.Minute), now.Add(-20*time.Minute)),
		}

		charged, pending, err := pairChargedTriggers(triggers, nil, comments, timeline, cutoff)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 1 || charged[0].url != "cleared" || len(pending) != 0 {
			t.Errorf("charged = %+v, pending = %+v, want only cleared charged", charged, pending)
		}
	})
}

func TestAllowanceForPullRequest(t *testing.T) {
	now := allowanceTestNow
	t.Run("evaluates the PR author's pool", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.pullAuthors[10] = "other"
		fake.pullAuthors[11] = "other"
		addReviewedTrigger(fake, 10, "me", "@coderabbitai review", now.Add(-30*time.Minute), diffA,
			"https://example.test/pull/10#a")
		addReviewedTrigger(fake, 11, "me", "@coderabbitai review", now.Add(-20*time.Minute), diffB,
			"https://example.test/pull/11#b")

		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))
		assertFreeAllowance(t, status, stdout)

		result, status, _ := runAllowanceForPullRequest(t, 10, allowanceDeps(fake, now))
		if status != 3 || result.URL != "https://example.test/pull/10#a" {
			t.Fatalf("status = %d result = %+v, want spent on the PR author's pool", status, result)
		}
	})

	t.Run("fails when the pull request author cannot be read", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.pullAuthorErr = errors.New("author down")
		var stdout, stderr bytes.Buffer
		_, status := AllowanceForPullRequest(
			context.Background(),
			42,
			allowanceDeps(fake, now),
			&stdout,
			&stderr,
		)
		if status != 1 || stdout.Len() != 0 {
			t.Fatalf("status = %d stdout = %q, want failure", status, stdout.String())
		}
		if !strings.Contains(stderr.String(), "coderabbit-allowance: cannot read pull request #42") ||
			!strings.Contains(stderr.String(), "author down") {
			t.Errorf("stderr = %q, want PR author failure", stderr.String())
		}
	})
}

func TestAllowanceIgnoresCodeAndNonPullRequests(t *testing.T) {
	now := allowanceTestNow
	recent := now.Add(-10 * time.Minute)
	fake := newAllowanceFake()
	fake.comments[1] = []gh.IssueComment{
		coderabbitComment(
			"me",
			"Request it with:\n\n```\n@coderabbitai review\n```\n",
			recent,
			"https://example.test/pull/12#fenced",
		),
		coderabbitComment(
			"me",
			"Comment `@coderabbitai full review` when ready.",
			recent,
			"https://example.test/pull/13#inline",
		),
		coderabbitComment("me", "~~~\n@coderabbitai review\n~~~", recent, "https://example.test/pull/15#tilde"),
		coderabbitComment(
			"me",
			"Request it with:\n\n    @coderabbitai review\n",
			recent,
			"https://example.test/pull/16#indented",
		),
		coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/issues/17#c"),
		coderabbitComment("coderabbitai[bot]", "@coderabbitai review", recent, "https://example.test/pull/17#c"),
	}
	fake.events[1] = []gh.IssueEvent{
		coderabbitLabelEvent("me", "review-ready", recent, "https://example.test/issues/18", false),
	}

	_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

	assertFreeAllowance(t, status, stdout)
}

func TestAllowanceTriggerFiltering(t *testing.T) {
	now := allowanceTestNow
	recent := now.Add(-10 * time.Minute)

	t.Run("ignores non-pull-request comment urls", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/issues/53#a"),
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/issues/54#b"),
		}
		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))
		assertFreeAllowance(t, status, stdout)
	})

	t.Run("ignores CodeRabbit-authored comments", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("coderabbitai[bot]", "@coderabbitai review", recent, "https://example.test/pull/70#a"),
			coderabbitComment("coderabbitai[bot]", "@coderabbitai review", recent, "https://example.test/pull/71#b"),
		}
		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))
		assertFreeAllowance(t, status, stdout)
	})

	t.Run("continues past a CodeRabbit-authored comment", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("coderabbitai[bot]", "@coderabbitai review", recent, "https://example.test/pull/70#c"),
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/pull/71#a"),
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/pull/72#b"),
		}
		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))
		if status != 3 {
			t.Fatalf("status = %d want 3; stdout = %q", status, stdout)
		}
	})

	t.Run("continues past a filtered comment", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "just chatting", recent, "https://example.test/pull/55#chat"),
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/pull/56#a"),
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/pull/57#b"),
		}
		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))
		if status != 3 {
			t.Fatalf("status = %d want 3; stdout = %q", status, stdout)
		}
	})

	t.Run("ignores events that are not labeled", func(t *testing.T) {
		fake := newAllowanceFake()
		first := coderabbitLabelEvent("me", "review-ready", recent, "https://example.test/pull/61", true)
		first.Event = "opened"
		second := coderabbitLabelEvent("me", "review-ready", recent, "https://example.test/pull/62", true)
		second.Event = "opened"
		fake.events[1] = []gh.IssueEvent{first, second}
		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))
		assertFreeAllowance(t, status, stdout)
	})

	t.Run("ignores labeled events with another label", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.events[1] = []gh.IssueEvent{
			coderabbitLabelEvent("me", "documentation", recent, "https://example.test/pull/63", true),
			coderabbitLabelEvent("me", "documentation", recent, "https://example.test/pull/64", true),
		}
		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))
		assertFreeAllowance(t, status, stdout)
	})

	t.Run("ignores review-ready labels on issues", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.events[1] = []gh.IssueEvent{
			coderabbitLabelEvent("me", "review-ready", recent, "https://example.test/issues/65", false),
			coderabbitLabelEvent("me", "review-ready", recent, "https://example.test/issues/66", false),
		}
		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))
		assertFreeAllowance(t, status, stdout)
	})

	t.Run("ignores review-ready labels whose pull request is nil", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.events[1] = []gh.IssueEvent{
			coderabbitLabelEvent("me", "review-ready", recent, "https://example.test/pull/73", false),
			coderabbitLabelEvent("me", "review-ready", recent, "https://example.test/pull/74", false),
		}
		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))
		assertFreeAllowance(t, status, stdout)
	})

	t.Run("ignores review-ready labels by CodeRabbit", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.events[1] = []gh.IssueEvent{
			coderabbitLabelEvent("coderabbitai[bot]", "review-ready", recent, "https://example.test/pull/75", true),
			coderabbitLabelEvent("coderabbitai[bot]", "review-ready", recent, "https://example.test/pull/76", true),
		}
		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))
		assertFreeAllowance(t, status, stdout)
	})

	t.Run("ignores labeled events with a non-pull-request url", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.events[1] = []gh.IssueEvent{
			coderabbitLabelEvent("me", "review-ready", recent, "https://example.test/issues/77", true),
			coderabbitLabelEvent("me", "review-ready", recent, "https://example.test/issues/78", true),
		}
		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))
		assertFreeAllowance(t, status, stdout)
	})

	t.Run("strictly excludes event triggers at the cutoff", func(t *testing.T) {
		fake := newAllowanceFake()
		cutoff := now.Add(-time.Hour)
		fake.events[1] = []gh.IssueEvent{
			coderabbitLabelEvent("me", "review-ready", cutoff, "https://example.test/pull/67", true),
			coderabbitLabelEvent("me", "review-ready", cutoff, "https://example.test/pull/68", true),
		}
		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))
		assertFreeAllowance(t, status, stdout)
	})
}

func TestAllowanceCountsTriggersOutsideCode(t *testing.T) {
	now := allowanceTestNow
	recent := now.Add(-10 * time.Minute)
	fake := newAllowanceFake()
	earlier := now.Add(-20 * time.Minute)
	fake.comments[1] = []gh.IssueComment{
		coderabbitComment(
			"me",
			"```\nmake check\n```\n@coderabbitai review",
			earlier,
			"https://example.test/pull/19#c",
		),
		coderabbitComment(
			"me",
			"Run `make check` first.\n\n@coderabbitai review",
			recent,
			"https://example.test/pull/20#c",
		),
	}

	result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

	if status != 3 {
		t.Fatalf("status = %d, want 3", status)
	}
	if result.URL != "https://example.test/pull/19#c" {
		t.Errorf("URL = %q, want the first trigger", result.URL)
	}
}

func TestAllowancePagination(t *testing.T) {
	now := allowanceTestNow
	recent := now.Add(-10 * time.Minute)
	stale := now.Add(-25 * time.Hour)

	t.Run("pages past a full recent page", func(t *testing.T) {
		fake := newAllowanceFake()
		fullPage := make([]gh.IssueEvent, 100)
		for index := range fullPage {
			fullPage[index] = coderabbitLabelEvent(
				"someone", "documentation", recent, fmt.Sprintf("https://example.test/pull/%d", index+100), true,
			)
		}
		older := now.Add(-20 * time.Minute)
		fake.events = map[int][]gh.IssueEvent{
			1: fullPage,
			2: {
				coderabbitLabelEvent("me", "review-ready", older, "https://example.test/pull/10", true),
				coderabbitLabelEvent("me", "review-ready", recent, "https://example.test/pull/10b", true),
			},
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		if status != 3 {
			t.Fatalf("status = %d, want 3", status)
		}
		if result.URL != "https://example.test/pull/10" {
			t.Errorf("URL = %q, want the page-2 trigger", result.URL)
		}
		if !callsContain(fake.calls, "issues/events?per_page=100&page=2") {
			t.Errorf("calls = %v, want events page 2", fake.calls)
		}
	})

	t.Run("stops paging at a page reaching past the lookback", func(t *testing.T) {
		fake := newAllowanceFake()
		oldPage := make([]gh.IssueEvent, 100)
		for index := range oldPage {
			oldPage[index] = coderabbitLabelEvent(
				"someone", "documentation", stale, "https://example.test/pull/11", true,
			)
		}
		fake.events = map[int][]gh.IssueEvent{
			1: oldPage,
			2: {
				coderabbitLabelEvent("me", "review-ready", recent, "https://example.test/pull/12", true),
				coderabbitLabelEvent("me", "review-ready", recent, "https://example.test/pull/13", true),
			},
		}

		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

		assertFreeAllowance(t, status, stdout)
		if callsContain(fake.calls, "issues/events?per_page=100&page=2") {
			t.Errorf("calls = %v, should stop before events page 2", fake.calls)
		}
	})

	t.Run("pages past a full recent comments page", func(t *testing.T) {
		fake := newAllowanceFake()
		fullPage := make([]gh.IssueComment, 100)
		for index := range fullPage {
			fullPage[index] = coderabbitComment(
				"someone",
				"chat",
				recent,
				fmt.Sprintf("https://example.test/pull/%d", index+200),
			)
		}
		older := now.Add(-20 * time.Minute)
		fake.comments = map[int][]gh.IssueComment{
			1: fullPage,
			2: {
				coderabbitComment("me", "@coderabbitai review", older, "https://example.test/pull/30#older"),
				coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/pull/31#newer"),
			},
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		if status != 3 {
			t.Fatalf("status = %d, want 3", status)
		}
		if result.URL != "https://example.test/pull/30#older" {
			t.Errorf("URL = %q, want the page-2 trigger", result.URL)
		}
		if !callsContain(fake.calls, "issues/comments?sort=created&direction=desc&per_page=100&page=2") {
			t.Errorf("calls = %v, want comments page 2", fake.calls)
		}
		if callsContain(fake.calls, "issues/comments?sort=created&direction=desc&per_page=100&page=3") {
			t.Errorf("calls = %v, want no comments page 3", fake.calls)
		}
	})

	t.Run("stops after a short recent comments page", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/41#a"),
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/pull/42#b"),
		}
		fake.comments[2] = []gh.IssueComment{
			coderabbitComment(
				"me",
				"@coderabbitai review",
				now.Add(-30*time.Minute),
				"https://example.test/pull/43#trap",
			),
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		if status != 3 {
			t.Fatalf("status = %d, want 3", status)
		}
		if result.URL != "https://example.test/pull/41#a" {
			t.Errorf("URL = %q, want the page-1 trigger", result.URL)
		}
		if callsContain(fake.calls, "issues/comments?sort=created&direction=desc&per_page=100&page=2") {
			t.Errorf("calls = %v, should stop after a short page", fake.calls)
		}
	})
}

func TestAllowanceReadsPullRequestsConcurrently(t *testing.T) {
	now := allowanceTestNow
	fake := newAllowanceFake()
	fake.comments = map[int][]gh.IssueComment{1: {
		coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/1#c"),
		coderabbitComment("me", "@coderabbitai review", now.Add(-10*time.Minute), "https://example.test/pull/2#c"),
	}}
	fake.events = map[int][]gh.IssueEvent{1: {}}
	var arrived atomic.Int32
	both := make(chan struct{})
	var timedOut atomic.Bool
	fake.onCall = func(args []string) {
		if len(args) < 2 || args[0] != "api" {
			return
		}
		if args[1] != "repos/{owner}/{repo}/pulls/1" &&
			args[1] != "repos/{owner}/{repo}/pulls/2" {
			return
		}
		if arrived.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(3 * time.Second):
			timedOut.Store(true)
		}
	}

	result, status, stdout, stderr := runAllowance(t, allowanceDeps(fake, now))

	if status != 3 || result.Free {
		t.Fatalf("status = %d free = %v stdout = %q stderr = %q, want spent", status, result.Free, stdout, stderr)
	}
	if timedOut.Load() {
		t.Fatal("pull request metadata reads did not overlap")
	}
}

func TestAllowanceBoundsConcurrentPullRequestReads(t *testing.T) {
	now := allowanceTestNow
	fake := newAllowanceFake()
	comments := make([]gh.IssueComment, 0, 8)
	for number := 1; number <= 8; number++ {
		comments = append(comments, coderabbitComment(
			"me",
			"@coderabbitai review",
			now.Add(-time.Duration(number)*time.Minute),
			"https://example.test/pull/"+strconv.Itoa(number)+"#c",
		))
	}
	fake.comments = map[int][]gh.IssueComment{1: comments}
	fake.events = map[int][]gh.IssueEvent{1: {}}
	var active, peak atomic.Int32
	fake.onCall = func(args []string) {
		if len(args) < 2 || args[0] != "api" || !pullAuthorPathPattern.MatchString(args[1]) {
			return
		}
		current := active.Add(1)
		for {
			observed := peak.Load()
			if current <= observed || peak.CompareAndSwap(observed, current) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond) //testenv:allow dwell for overlap measurement
		active.Add(-1)
	}

	_, status, stdout, stderr := runAllowance(t, allowanceDeps(fake, now))

	if status != 3 {
		t.Fatalf("status = %d stdout = %q stderr = %q, want spent", status, stdout, stderr)
	}
	if peak.Load() < 2 {
		t.Fatalf("peak concurrent pull request reads = %d, want overlap", peak.Load())
	}
	if peak.Load() > 4 {
		t.Fatalf("peak concurrent pull request reads = %d, want at most 4", peak.Load())
	}
}

func TestAllowanceReadsCheckRunsConcurrently(t *testing.T) {
	now := allowanceTestNow
	fake := newAllowanceFake()
	fake.comments = map[int][]gh.IssueComment{1: {
		coderabbitComment("me", "@coderabbitai review", now.Add(-20*time.Minute), "https://example.test/pull/1#c"),
		coderabbitComment("me", "@coderabbitai review", now.Add(-10*time.Minute), "https://example.test/pull/2#c"),
	}}
	fake.events = map[int][]gh.IssueEvent{1: {}}
	var arrived atomic.Int32
	both := make(chan struct{})
	var timedOut atomic.Bool
	fake.onCall = func(args []string) {
		if len(args) < 2 || args[0] != "api" || !strings.Contains(args[1], "/check-runs") {
			return
		}
		if arrived.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(3 * time.Second):
			timedOut.Store(true)
		}
	}

	_, status, stdout, stderr := runAllowance(t, allowanceDeps(fake, now))

	if status != 3 {
		t.Fatalf("status = %d stdout = %q stderr = %q, want spent", status, stdout, stderr)
	}
	if timedOut.Load() {
		t.Fatal("check-run reads did not overlap")
	}
}

func TestAllowanceErrors(t *testing.T) {
	now := allowanceTestNow
	cases := []struct {
		name   string
		setup  func(*fakeCoderabbitGH)
		stderr string
	}{
		{
			name:   "account read failure",
			setup:  func(f *fakeCoderabbitGH) { f.loginErr = errors.New("gh down") },
			stderr: "cannot read the gh account",
		},
		{
			name:   "comment read failure",
			setup:  func(f *fakeCoderabbitGH) { f.commentsErr = errors.New("comments down") },
			stderr: "cannot read the issue comments",
		},
		{
			name:   "event read failure",
			setup:  func(f *fakeCoderabbitGH) { f.eventsErr = errors.New("events down") },
			stderr: "cannot read the issue events",
		},
		{
			name: "timestamp parse failure",
			setup: func(f *fakeCoderabbitGH) {
				f.comments[1] = []gh.IssueComment{{
					User:      gh.User{Login: "me"},
					Body:      "@coderabbitai review",
					CreatedAt: "not-a-time",
					HTMLURL:   "https://example.test/pull/1#c",
				}}
			},
			stderr: "cannot parse the comments and events",
		},
		{
			name: "repository default branch read failure",
			setup: func(f *fakeCoderabbitGH) {
				f.events[1] = []gh.IssueEvent{
					coderabbitLabelEvent(
						"someone",
						"review-ready",
						now.Add(-10*time.Minute),
						"https://example.test/pull/8#a",
						true,
					),
				}
				f.repoViewErr = errors.New("repo down")
			},
			stderr: "cannot read the repository default branch",
		},
		{
			name: "empty repository default branch",
			setup: func(f *fakeCoderabbitGH) {
				f.events[1] = []gh.IssueEvent{
					coderabbitLabelEvent(
						"someone",
						"review-ready",
						now.Add(-10*time.Minute),
						"https://example.test/pull/8#a",
						true,
					),
				}
				f.defaultBranch = ""
			},
			stderr: "cannot read the repository default branch",
		},
		{
			name: "pull request author read failure",
			setup: func(f *fakeCoderabbitGH) {
				f.comments[1] = []gh.IssueComment{
					coderabbitComment(
						"me",
						"@coderabbitai review",
						now.Add(-10*time.Minute),
						"https://example.test/pull/1#c",
					),
				}
				f.pullAuthorErr = errors.New("author down")
			},
			stderr: "cannot read the pull request #1",
		},
		{
			name: "reviews read failure",
			setup: func(f *fakeCoderabbitGH) {
				f.comments[1] = []gh.IssueComment{
					coderabbitComment(
						"me",
						"@coderabbitai review",
						now.Add(-10*time.Minute),
						"https://example.test/pull/1#c",
					),
				}
				f.prReviewsErr = errors.New("reviews down")
			},
			stderr: "cannot read the pull request #1 reviews",
		},
		{
			name: "comments read failure",
			setup: func(f *fakeCoderabbitGH) {
				f.comments[1] = []gh.IssueComment{
					coderabbitComment(
						"me",
						"@coderabbitai review",
						now.Add(-10*time.Minute),
						"https://example.test/pull/1#c",
					),
				}
				f.prCommentsErr = errors.New("pr comments down")
			},
			stderr: "cannot read the pull request #1 comments",
		},
		{
			name: "timeline read failure",
			setup: func(f *fakeCoderabbitGH) {
				f.comments[1] = []gh.IssueComment{
					coderabbitComment(
						"me",
						"@coderabbitai review",
						now.Add(-10*time.Minute),
						"https://example.test/pull/1#c",
					),
				}
				f.prTimelineErr = errors.New("timeline down")
			},
			stderr: "cannot read the pull request #1 timeline",
		},
		{
			name: "review timestamp parse failure",
			setup: func(f *fakeCoderabbitGH) {
				f.comments[1] = []gh.IssueComment{
					coderabbitComment(
						"me",
						"@coderabbitai review",
						now.Add(-10*time.Minute),
						"https://example.test/pull/1#c",
					),
				}
				f.prReviews[1] = []gh.Review{{
					User:        gh.User{Login: "coderabbitai[bot]", Type: "Bot"},
					State:       "COMMENTED",
					Body:        "body",
					SubmittedAt: "not-a-time",
				}}
			},
			stderr: "cannot parse the pull request #1: reviews timestamp",
		},
		{
			name: "timeline timestamp parse failure",
			setup: func(f *fakeCoderabbitGH) {
				f.comments[1] = []gh.IssueComment{
					coderabbitComment(
						"me",
						"@coderabbitai review",
						now.Add(-10*time.Minute),
						"https://example.test/pull/1#c",
					),
				}
				f.prTimeline[1] = []timelineEvent{{
					Event:     "base_ref_changed",
					CreatedAt: "not-a-time",
				}}
			},
			stderr: "cannot parse the pull request #1: timeline timestamp",
		},
		{
			name: "summary timestamp parse failure",
			setup: func(f *fakeCoderabbitGH) {
				f.comments[1] = []gh.IssueComment{
					coderabbitComment(
						"me",
						"@coderabbitai review",
						now.Add(-10*time.Minute),
						"https://example.test/pull/1#c",
					),
				}
				summary := coderabbitSummaryComment(
					diffA,
					now.Add(-5*time.Minute),
					"https://example.test/pull/1#summary",
				)
				summary.CreatedAt = "not-a-time"
				summary.UpdatedAt = "not-a-time"
				f.prComments[1] = []gh.IssueComment{summary}
			},
			stderr: "cannot parse the pull request #1: comments timestamp",
		},
		{
			name: "check-run timestamp parse failure",
			setup: func(f *fakeCoderabbitGH) {
				f.comments[1] = []gh.IssueComment{
					coderabbitComment(
						"me",
						"@coderabbitai review",
						now.Add(-10*time.Minute),
						"https://example.test/pull/1#c",
					),
				}
				f.prReviews[1] = []gh.Review{
					coderabbitReview("COMMENTED", "review body", now.Add(-5*time.Minute), diffA),
				}
				bad := "not-a-time"
				run := testRun(42, "completed", "Finished", nil)
				run.StartedAt = &bad
				f.checkRuns[diffA] = []gh.CheckRun{run}
			},
			stderr: "cannot resolve check runs",
		},
		{
			name: "check-run read failure",
			setup: func(f *fakeCoderabbitGH) {
				f.comments[1] = []gh.IssueComment{
					coderabbitComment(
						"me",
						"@coderabbitai review",
						now.Add(-10*time.Minute),
						"https://example.test/pull/1#c",
					),
				}
				f.prReviews[1] = []gh.Review{
					coderabbitReview("COMMENTED", "review body", now.Add(-5*time.Minute), diffA),
				}
				f.checkRunsErr = errors.New("check runs down")
			},
			stderr: "cannot resolve check runs",
		},
		{
			name: "pending head read failure",
			setup: func(f *fakeCoderabbitGH) {
				f.comments[1] = []gh.IssueComment{
					coderabbitComment(
						"me",
						"@coderabbitai review",
						now.Add(-10*time.Minute),
						"https://example.test/pull/1#c",
					),
				}
				f.prHeadErr = errors.New("head down")
			},
			stderr: "cannot resolve check runs",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newAllowanceFake()
			tc.setup(fake)
			var stdout, stderr bytes.Buffer
			_, status := Allowance(
				context.Background(),
				allowanceDeps(fake, now),
				&stdout,
				&stderr,
			)
			if status != 1 {
				t.Fatalf("status = %d, want 1", status)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			if !strings.Contains(stderr.String(), "coderabbit-allowance: "+tc.stderr) {
				t.Errorf("stderr = %q, want %q", stderr.String(), tc.stderr)
			}
		})
	}
}

func callsContain(calls []string, needle string) bool {
	return slices.ContainsFunc(calls, func(call string) bool {
		return strings.Contains(call, needle)
	})
}

func TestDefaultDepsAndCutoffHelpers(t *testing.T) {
	defaults := DefaultDeps()
	if defaults.GH == nil || defaults.Clock == nil {
		t.Fatalf("DefaultDeps = %+v", defaults)
	}
	zero := (Deps{}).withDefaults()
	if zero.GH == nil || zero.Clock == nil {
		t.Fatalf("withDefaults(Deps{}) = %+v", zero)
	}
	partial := (Deps{GH: defaults.GH}).withDefaults()
	if partial.Clock == nil {
		t.Fatalf("withDefaults(partial).Clock = nil")
	}
	partialClock := (Deps{Clock: defaults.Clock}).withDefaults()
	if partialClock.GH == nil {
		t.Fatalf("withDefaults(partial).GH = nil")
	}
	if pageReachesPastCutoff(
		[]gh.IssueComment{{CreatedAt: "not-a-time"}},
		func(c gh.IssueComment) string { return c.CreatedAt },
		0,
	) {
		t.Fatal("pageReachesPastCutoff accepted an invalid timestamp")
	}
}

func TestAllowanceEventTimestampParseFailure(t *testing.T) {
	fake := newAllowanceFake()
	event := coderabbitLabelEvent("me", "review-ready", allowanceTestNow, "https://example.test/pull/1", true)
	event.CreatedAt = "not-a-time"
	fake.events[1] = []gh.IssueEvent{event}
	var stdout, stderr bytes.Buffer
	_, status := Allowance(context.Background(), allowanceDeps(fake, allowanceTestNow), &stdout, &stderr)
	if status != 1 || !strings.Contains(stderr.String(), "cannot parse the comments and events") {
		t.Fatalf("status = %d stderr = %q", status, stderr.String())
	}
}

func TestEvaluateAllowanceWrapsErrors(t *testing.T) {
	now := allowanceTestNow
	sentinel := errors.New("source failed")

	t.Run("comments", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.commentsErr = sentinel
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now), "me")
		if !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want wrapped sentinel", err)
		}
	})

	t.Run("events", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.eventsErr = sentinel
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now), "me")
		if !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want wrapped sentinel", err)
		}
	})

	t.Run("pull request author", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-10*time.Minute), "https://example.test/pull/1#c"),
		}
		fake.pullAuthorErr = sentinel
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now), "me")
		if !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want wrapped sentinel", err)
		}
	})

	t.Run("timestamp parse", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{{
			User:      gh.User{Login: "me"},
			Body:      "@coderabbitai review",
			CreatedAt: "not-a-time",
			HTMLURL:   "https://example.test/pull/1#c",
		}}
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now), "me")
		if _, ok := errors.AsType[*time.ParseError](err); !ok {
			t.Fatalf("err = %v, want wrapped time parse error", err)
		}
	})

	t.Run("reviews", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-10*time.Minute), "https://example.test/pull/1#c"),
		}
		fake.prReviewsErr = sentinel
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now), "me")
		if !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want wrapped sentinel", err)
		}
	})

	t.Run("pull request comments", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-10*time.Minute), "https://example.test/pull/1#c"),
		}
		fake.prCommentsErr = sentinel
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now), "me")
		if !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want wrapped sentinel", err)
		}
	})

	t.Run("timeline", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-10*time.Minute), "https://example.test/pull/1#c"),
		}
		fake.prTimelineErr = sentinel
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now), "me")
		if !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want wrapped sentinel", err)
		}
	})

	t.Run("timeline timestamp", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-10*time.Minute), "https://example.test/pull/1#c"),
		}
		fake.prTimeline[1] = []timelineEvent{{
			Event:     "base_ref_changed",
			CreatedAt: "not-a-time",
		}}
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now), "me")
		if _, ok := errors.AsType[*time.ParseError](err); !ok {
			t.Fatalf("err = %v, want wrapped time parse error", err)
		}
	})

	t.Run("review timestamp", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-10*time.Minute), "https://example.test/pull/1#c"),
		}
		review := coderabbitReview("COMMENTED", "body", now.Add(-5*time.Minute), diffA)
		review.SubmittedAt = "not-a-time"
		fake.prReviews[1] = []gh.Review{review}
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now), "me")
		if _, ok := errors.AsType[*time.ParseError](err); !ok {
			t.Fatalf("err = %v, want wrapped time parse error", err)
		}
	})

	t.Run("comment timestamp", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-10*time.Minute), "https://example.test/pull/1#c"),
		}
		summary := coderabbitSummaryComment(
			diffA,
			now.Add(-5*time.Minute),
			"https://example.test/pull/1#summary",
		)
		summary.CreatedAt = "not-a-time"
		summary.UpdatedAt = "not-a-time"
		fake.prComments[1] = []gh.IssueComment{summary}
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now), "me")
		if _, ok := errors.AsType[*time.ParseError](err); !ok {
			t.Fatalf("err = %v, want wrapped time parse error", err)
		}
	})

	t.Run("check runs", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", now.Add(-10*time.Minute), "https://example.test/pull/1#c"),
		}
		fake.prReviews[1] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", now.Add(-5*time.Minute), diffA),
		}
		fake.checkRunsErr = sentinel
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now), "me")
		if !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want wrapped sentinel", err)
		}
	})
}

func TestAllowanceUsesDefaultClock(t *testing.T) {
	fake := newAllowanceFake()
	var stdout, stderr bytes.Buffer
	result, status := Allowance(context.Background(), Deps{GH: fake.runner()}, &stdout, &stderr)
	if status != 0 || !result.Free {
		t.Fatalf("status = %d result = %+v stderr = %q, want free", status, result, stderr.String())
	}

	var pullRequestStdout, pullRequestStderr bytes.Buffer
	pullRequestResult, pullRequestStatus := AllowanceForPullRequest(
		context.Background(),
		1,
		Deps{GH: fake.runner()},
		&pullRequestStdout,
		&pullRequestStderr,
	)
	if pullRequestStatus != 0 || !pullRequestResult.Free {
		t.Fatalf(
			"pull request status = %d result = %+v stderr = %q, want free",
			pullRequestStatus,
			pullRequestResult,
			pullRequestStderr.String(),
		)
	}
}

func TestPageReachesPastCutoff(t *testing.T) {
	createdAt := func(comment gh.IssueComment) string { return comment.CreatedAt }
	commentAt := func(at time.Time) gh.IssueComment {
		return coderabbitComment("me", "@coderabbitai review", at, "https://example.test/pull/1#c")
	}
	cutoff := allowanceTestNow.Add(-time.Hour).Unix()
	atCutoff := allowanceTestNow.Add(-time.Hour)
	recent := allowanceTestNow.Add(-10 * time.Minute)
	stale := allowanceTestNow.Add(-90 * time.Minute)

	if pageReachesPastCutoff([]gh.IssueComment{}, createdAt, cutoff) {
		t.Fatal("empty batch reached past cutoff")
	}
	if !pageReachesPastCutoff(
		[]gh.IssueComment{commentAt(atCutoff)},
		createdAt,
		cutoff,
	) {
		t.Fatal("record exactly at cutoff was not treated as recent")
	}
	if !pageReachesPastCutoff(
		[]gh.IssueComment{commentAt(recent), commentAt(allowanceTestNow)},
		createdAt,
		cutoff,
	) {
		t.Fatal("all-recent batch did not reach past cutoff")
	}

	belowAnyRealTime := int64(-1) << 62
	if pageReachesPastCutoff(
		[]gh.IssueComment{{CreatedAt: "not-a-time"}},
		createdAt,
		belowAnyRealTime,
	) {
		t.Fatal("invalid first timestamp returned true")
	}
	if pageReachesPastCutoff(
		[]gh.IssueComment{commentAt(recent), {CreatedAt: "not-a-time"}},
		createdAt,
		belowAnyRealTime,
	) {
		t.Fatal("invalid later timestamp returned true")
	}
	if pageReachesPastCutoff(
		[]gh.IssueComment{commentAt(stale), commentAt(recent)},
		createdAt,
		cutoff,
	) {
		t.Fatal("stale-first batch returned true")
	}
	if pageReachesPastCutoff(
		[]gh.IssueComment{commentAt(recent), commentAt(stale)},
		createdAt,
		cutoff,
	) {
		t.Fatal("recent-first batch with a stale record returned true")
	}
}

func TestAllowanceEventHelpers(t *testing.T) {
	now := allowanceTestNow
	for _, event := range []string{
		"committed",
		"head_ref_force_pushed",
		"base_ref_changed",
		"base_ref_force_pushed",
	} {
		if !moveEvent(event) {
			t.Errorf("moveEvent(%q) = false, want true", event)
		}
	}
	if moveEvent("labeled") {
		t.Error("moveEvent(labeled) = true, want false")
	}
	created := timelineEvent{CreatedAt: now.Format(time.RFC3339)}
	got, err := timelineEventTime(created)
	if err != nil || !got.Equal(now) {
		t.Fatalf("timelineEventTime(created) = %s, %v", got, err)
	}
	committed := timelineEvent{Committer: struct {
		Date string `json:"date"`
	}{Date: now.Add(-time.Minute).Format(time.RFC3339)}}
	got, err = timelineEventTime(committed)
	if err != nil || !got.Equal(now.Add(-time.Minute)) {
		t.Fatalf("timelineEventTime(committed) = %s, %v", got, err)
	}
	createdOverCommitter := timelineEvent{
		CreatedAt: now.Format(time.RFC3339),
		Committer: struct {
			Date string `json:"date"`
		}{Date: now.Add(-time.Minute).Format(time.RFC3339)},
	}
	got, err = timelineEventTime(createdOverCommitter)
	if err != nil || !got.Equal(now) {
		t.Fatalf("timelineEventTime(created over committer) = %s, %v", got, err)
	}
	updated, err := commentTimestamp(gh.IssueComment{
		CreatedAt: now.Add(-2 * time.Minute).Format(time.RFC3339),
		UpdatedAt: now.Format(time.RFC3339),
	})
	if err != nil || !updated.Equal(now) {
		t.Fatalf("commentTimestamp(updated) = %s, %v", updated, err)
	}
	createdOnly, err := commentTimestamp(gh.IssueComment{CreatedAt: now.Format(time.RFC3339)})
	if err != nil || !createdOnly.Equal(now) {
		t.Fatalf("commentTimestamp(created) = %s, %v", createdOnly, err)
	}
	for name, body := range map[string]string{
		"rate limit":   "> ## Review limit reached",
		"skip":         "<!-- This is an auto-generated comment: skip review by coderabbit.ai -->",
		"already":      "Already reviewed the last commit. Use `@coderabbitai full review`.",
		"head changed": "Pull request base or head changed.",
	} {
		if !codeRabbitNoReviewNotice(body) {
			t.Errorf("codeRabbitNoReviewNotice(%s) = false, want true", name)
		}
	}
	if codeRabbitNoReviewNotice("ordinary comment") {
		t.Error("codeRabbitNoReviewNotice(ordinary) = true, want false")
	}
}

func TestPullRequestAuthorRequiresLogin(t *testing.T) {
	runner := gh.RunnerFunc(func(context.Context, ...string) (string, error) {
		return `{"user":{}}`, nil
	})
	_, err := pullRequestAuthor(context.Background(), runner, 42)
	if err == nil || !strings.Contains(err.Error(), "no author login") {
		t.Fatalf("pullRequestAuthor error = %v, want missing author login", err)
	}
}

func TestLoadLabelReviewFiltersErrorsPreserveCauses(t *testing.T) {
	t.Run("read failure", func(t *testing.T) {
		_, err := loadLabelReviewFilters(t.TempDir())
		if !errors.Is(err, os.ErrNotExist) ||
			!strings.Contains(err.Error(), "cannot read .coderabbit.yaml") {
			t.Fatalf("loadLabelReviewFilters error = %v, want wrapped read failure", err)
		}
	})

	for _, testCase := range []struct {
		name   string
		config string
		want   string
	}{
		{
			name:   "parse failure",
			config: "reviews: [\n",
			want:   "cannot parse .coderabbit.yaml",
		},
		{
			name: "base branch pattern failure",
			config: `reviews:
  auto_review:
    base_branches:
      - "("
`,
			want: "cannot parse base_branches pattern",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(
				filepath.Join(root, codeRabbitConfigFileName),
				[]byte(testCase.config),
				0o600,
			); err != nil {
				t.Fatalf("write config: %v", err)
			}
			_, err := loadLabelReviewFilters(root)
			if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("loadLabelReviewFilters error = %v, want %q", err, testCase.want)
			}
			if errors.Unwrap(err) == nil {
				t.Fatalf("loadLabelReviewFilters error = %v, want preserved cause", err)
			}
		})
	}
}

func TestReadDefaultBranchPropagatesReadError(t *testing.T) {
	sentinel := errors.New("repo read failed")
	runner := gh.RunnerFunc(func(context.Context, ...string) (string, error) {
		return "", sentinel
	})
	branch, err := readDefaultBranch(context.Background(), runner)
	if branch != "" || !errors.Is(err, sentinel) ||
		strings.Contains(err.Error(), "no default branch") {
		t.Fatalf("readDefaultBranch = %q, %v, want propagated read error", branch, err)
	}
}

func TestLabelPathFilterStateAllows(t *testing.T) {
	ctx := context.Background()
	metadata := pullRequestMetadata{author: "alice", draft: false, baseRef: "main"}
	directRunner := func(t *testing.T) gh.Runner {
		t.Helper()
		return gh.RunnerFunc(func(context.Context, ...string) (string, error) {
			t.Fatal("unexpected gh call")
			return "", nil
		})
	}

	t.Run("no label trigger is allowed", func(t *testing.T) {
		state := &labelPathFilterState{}
		allowed, err := state.allows(
			ctx,
			directRunner(t),
			[]trigger{{at: allowanceTestNow, url: "https://example.test/pull/1#a"}},
			metadata,
			t.TempDir(),
		)
		if err != nil || !allowed {
			t.Fatalf("allows = %v, %v, want allowed without label triggers", allowed, err)
		}
	})

	t.Run("configuration error returns false and preserves cause", func(t *testing.T) {
		state := &labelPathFilterState{}
		allowed, err := state.allows(
			ctx,
			directRunner(t),
			[]trigger{{at: allowanceTestNow, label: true}},
			metadata,
			t.TempDir(),
		)
		if allowed || !errors.Is(err, os.ErrNotExist) ||
			!strings.Contains(err.Error(), "cannot read the CodeRabbit configuration") {
			t.Fatalf("allows = %v, %v, want configuration error", allowed, err)
		}
	})

	t.Run("default branch error returns false and preserves cause", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(
			filepath.Join(root, codeRabbitConfigFileName),
			[]byte(labelPathFilterConfig),
			0o600,
		); err != nil {
			t.Fatalf("write config: %v", err)
		}
		sentinel := errors.New("repo view failed")
		fake := newFakeCoderabbitGH()
		fake.repoViewErr = sentinel
		state := &labelPathFilterState{}
		allowed, err := state.allows(
			ctx,
			fake.runner(),
			[]trigger{{at: allowanceTestNow, label: true}},
			metadata,
			root,
		)
		if allowed || !errors.Is(err, sentinel) ||
			!strings.Contains(err.Error(), "cannot read the repository default branch") {
			t.Fatalf("allows = %v, %v, want default branch error", allowed, err)
		}
	})

	t.Run("loaded filters are reused", func(t *testing.T) {
		root := t.TempDir()
		configPath := filepath.Join(root, codeRabbitConfigFileName)
		if err := os.WriteFile(configPath, []byte(labelPathFilterConfig), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		fake := newFakeCoderabbitGH()
		state := &labelPathFilterState{}
		triggers := []trigger{{at: allowanceTestNow, label: true}}

		allowed, err := state.allows(ctx, fake.runner(), triggers, metadata, root)
		if err != nil || !allowed {
			t.Fatalf("first allows = %v, %v, want allowed", allowed, err)
		}
		if err := os.Remove(configPath); err != nil {
			t.Fatalf("remove config: %v", err)
		}
		calls := len(fake.calls)

		allowed, err = state.allows(ctx, fake.runner(), triggers, metadata, root)
		if err != nil || !allowed {
			t.Fatalf("cached allows = %v, %v, want allowed", allowed, err)
		}
		if len(fake.calls) != calls {
			t.Fatalf("cached allows made %d extra gh calls", len(fake.calls)-calls)
		}
	})
}

func TestPullRequestNumber(t *testing.T) {
	if got, ok := pullRequestNumber("https://example.test/pull/42#c"); !ok || got != 42 {
		t.Fatalf("pullRequestNumber(valid) = %d, %v", got, ok)
	}
	for _, url := range []string{
		"https://example.test/issues/42",
		"https://example.test/pull/0",
		"https://example.test/pull/99999999999999999999999999",
	} {
		if got, ok := pullRequestNumber(url); ok || got != 0 {
			t.Errorf("pullRequestNumber(%q) = %d, %v, want false", url, got, ok)
		}
	}
}

func TestPairingOrdersEqualTimestampEventsByKind(t *testing.T) {
	now := allowanceTestNow
	cutoff := now.Add(-time.Hour).Unix()
	at := now.Add(-10 * time.Minute)

	t.Run("review at the trigger's timestamp charges it", func(t *testing.T) {
		charged, pending, err := pairChargedTriggers(
			[]trigger{{at: at, url: "a"}},
			[]gh.Review{coderabbitReview("COMMENTED", "body", at, diffA)},
			nil,
			nil,
			cutoff,
		)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 1 || charged[0].url != "a" || len(pending) != 0 {
			t.Errorf("charged = %+v, pending = %+v, want trigger a charged", charged, pending)
		}
	})

	t.Run("head move at the trigger's timestamp records the new head", func(t *testing.T) {
		charged, pending, err := pairChargedTriggers(
			[]trigger{{at: at, url: "a"}},
			[]gh.Review{coderabbitReview("COMMENTED", "body", at, diffB)},
			nil,
			[]timelineEvent{
				coderabbitHeadMoveEvent("committed", at.Add(-10*time.Minute), diffA),
				coderabbitHeadMoveEvent("committed", at, diffB),
			},
			cutoff,
		)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 1 || charged[0].url != "a" || len(pending) != 0 {
			t.Errorf("charged = %+v, pending = %+v, want trigger a charged", charged, pending)
		}
	})

	t.Run("notice at the trigger's timestamp clears it", func(t *testing.T) {
		charged, pending, err := pairChargedTriggers(
			[]trigger{{at: at, url: "a"}},
			nil,
			[]gh.IssueComment{coderabbitNoticeComment("> ## Review limit reached", at, "notice")},
			nil,
			cutoff,
		)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 0 || len(pending) != 0 {
			t.Errorf("charged = %+v, pending = %+v, want cleared", charged, pending)
		}
	})
}

func TestPairingEventFilters(t *testing.T) {
	now := allowanceTestNow
	cutoff := now.Add(-time.Hour).Unix()
	at := now.Add(-10 * time.Minute)

	t.Run("non-move timeline events are ignored", func(t *testing.T) {
		events, err := pullRequestMoveEvents(
			[]timelineEvent{{Event: "labeled", CreatedAt: at.Format(time.RFC3339)}},
		)
		if err != nil || len(events) != 0 {
			t.Fatalf("pullRequestMoveEvents = %+v, %v, want none", events, err)
		}
	})

	t.Run("comment at the cutoff is ignored", func(t *testing.T) {
		summary := coderabbitSummaryComment(diffA, now.Add(-time.Hour), "summary")
		charged, pending, err := pairChargedTriggers(
			[]trigger{{at: at, url: "a"}},
			nil,
			[]gh.IssueComment{summary},
			nil,
			cutoff,
		)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 0 || len(pending) != 1 {
			t.Errorf("charged = %+v, pending = %+v, want trigger pending", charged, pending)
		}
	})

	t.Run("review with no pending trigger is ignored", func(t *testing.T) {
		charged, pending, err := pairChargedTriggers(
			nil,
			[]gh.Review{coderabbitReview("COMMENTED", "body", at, diffA)},
			nil,
			nil,
			cutoff,
		)
		if err != nil {
			t.Fatalf("pairChargedTriggers: %v", err)
		}
		if len(charged) != 0 || len(pending) != 0 {
			t.Errorf("charged = %+v, pending = %+v, want none", charged, pending)
		}
	})
}

func TestPairingReviewAndMoveFilters(t *testing.T) {
	now := allowanceTestNow
	cutoff := now.Add(-time.Hour).Unix()
	at := now.Add(-10 * time.Minute)

	t.Run("non-move timeline events do not stop later moves", func(t *testing.T) {
		events, err := pullRequestMoveEvents([]timelineEvent{
			{Event: "labeled", CreatedAt: at.Add(-time.Minute).Format(time.RFC3339)},
			coderabbitHeadMoveEvent("committed", at, diffA),
		})
		if err != nil {
			t.Fatalf("pullRequestMoveEvents: %v", err)
		}
		if len(events) != 1 || events[0].head != diffA {
			t.Fatalf("pullRequestMoveEvents = %+v, want one move with head %s", events, diffA)
		}
	})

	t.Run("non-CodeRabbit reviews are ignored", func(t *testing.T) {
		events, commits, err := pullRequestReviewEvents(
			[]gh.Review{
				{
					User:        gh.User{Login: "reviewer"},
					State:       "COMMENTED",
					Body:        "body",
					CommitID:    diffA,
					SubmittedAt: at.Format(time.RFC3339),
				},
				coderabbitReview("COMMENTED", "body", at, diffB),
			},
			cutoff,
		)
		if err != nil || len(events) != 1 || events[0].commit != diffB || len(commits) != 1 || !commits[diffB] {
			t.Fatalf("pullRequestReviewEvents = %+v, %v, %v, want the CodeRabbit review", events, commits, err)
		}
	})

	t.Run("empty-bodied commented review does not stop later reviews", func(t *testing.T) {
		events, _, err := pullRequestReviewEvents(
			[]gh.Review{
				coderabbitReview("COMMENTED", "", at, diffA),
				coderabbitReview("COMMENTED", "body", at, diffB),
			},
			cutoff,
		)
		if err != nil || len(events) != 1 || events[0].commit != diffB {
			t.Fatalf("pullRequestReviewEvents = %+v, %v, want the later review", events, err)
		}
	})

	t.Run("review at the cutoff is ignored", func(t *testing.T) {
		events, _, err := pullRequestReviewEvents(
			[]gh.Review{coderabbitReview("COMMENTED", "body", now.Add(-time.Hour), diffA)},
			cutoff,
		)
		if err != nil || len(events) != 0 {
			t.Fatalf("pullRequestReviewEvents = %+v, %v, want none", events, err)
		}
	})
}

func TestPairingCommentEventFilters(t *testing.T) {
	now := allowanceTestNow
	cutoff := now.Add(-time.Hour).Unix()
	at := now.Add(-10 * time.Minute)

	t.Run("comments at or before the cutoff are ignored", func(t *testing.T) {
		events, err := pullRequestCommentEvents(
			[]gh.IssueComment{
				coderabbitSummaryComment(diffA, now.Add(-time.Hour), "at-cutoff"),
				coderabbitSummaryComment(diffA, now.Add(-time.Hour-time.Second), "before-cutoff"),
			},
			map[string]bool{},
			cutoff,
		)
		if err != nil || len(events) != 0 {
			t.Fatalf("pullRequestCommentEvents = %+v, %v, want none", events, err)
		}
	})

	t.Run("non-CodeRabbit comments are ignored", func(t *testing.T) {
		summary := coderabbitSummaryComment(diffA, at, "summary")
		summary.User.Login = "someone"
		events, err := pullRequestCommentEvents(
			[]gh.IssueComment{
				coderabbitComment("someone", "just chatting", at, "ordinary"),
				summary,
			},
			map[string]bool{},
			cutoff,
		)
		if err != nil || len(events) != 0 {
			t.Fatalf("pullRequestCommentEvents = %+v, %v, want none", events, err)
		}
	})

	t.Run("reviewed summary records its reviewed commit", func(t *testing.T) {
		events, err := pullRequestCommentEvents(
			[]gh.IssueComment{coderabbitSummaryComment(diffA, at, "summary")},
			map[string]bool{},
			cutoff,
		)
		if err != nil {
			t.Fatalf("pullRequestCommentEvents: %v", err)
		}
		if len(events) != 1 || events[0].commit != diffA || events[0].kind != pullRequestEventReview {
			t.Fatalf("pullRequestCommentEvents = %+v, want a review for %s", events, diffA)
		}
	})
}

func TestPairingTimelineOnlyEvents(t *testing.T) {
	now := allowanceTestNow
	cutoff := now.Add(-time.Hour).Unix()
	at := now.Add(-10 * time.Minute)

	charged, pending, err := pairChargedTriggers(
		nil,
		nil,
		nil,
		[]timelineEvent{coderabbitMoveEvent("base_ref_changed", at)},
		cutoff,
	)
	if err != nil {
		t.Fatalf("pairChargedTriggers: %v", err)
	}
	if len(charged) != 0 || len(pending) != 0 {
		t.Errorf("charged = %+v, pending = %+v, want none", charged, pending)
	}
}

func TestPairingCandidateHelpers(t *testing.T) {
	if got := latestMatchingTrigger(nil, diffA); got != -1 {
		t.Errorf("latestMatchingTrigger(nil) = %d, want -1", got)
	}
	if got := latestMatchingTrigger([]trigger{{head: diffA}}, diffB); got != -1 {
		t.Errorf("latestMatchingTrigger(mismatch) = %d, want -1", got)
	}
	if !headMatches(diffA, "") {
		t.Error("headMatches(diffA, empty commit) = false, want true")
	}
	if headMatches(diffA, diffB) {
		t.Error("headMatches(diffA, diffB) = true, want false")
	}
	candidates := matchingReviewCandidates(
		[]trigger{{url: "pending", head: diffA}},
		[]trigger{{url: "cleared", head: diffA}},
		diffA,
	)
	if len(candidates) != 2 {
		t.Fatalf("matchingReviewCandidates = %+v, want 2 candidates", candidates)
	}
	if candidates[0].item.url != "pending" ||
		candidates[0].pendingIndex != 0 ||
		candidates[0].clearedIndex != -1 {
		t.Errorf("pending candidate = %+v, want pendingIndex 0 and clearedIndex -1", candidates[0])
	}
	if candidates[1].item.url != "cleared" ||
		candidates[1].pendingIndex != -1 ||
		candidates[1].clearedIndex != 0 {
		t.Errorf("cleared candidate = %+v, want pendingIndex -1 and clearedIndex 0", candidates[1])
	}
}

func TestPairingRequiresSummaryCommitAndDeduplicatesNotice(t *testing.T) {
	now := allowanceTestNow
	cutoff := now.Add(-time.Hour).Unix()
	triggers := []trigger{{at: now.Add(-10 * time.Minute), url: "https://example.test/pull/1#a"}}
	notReviewed := coderabbitSummaryComment(diffA, now.Add(-5*time.Minute), "https://example.test/pull/1#s")
	notReviewed.Body = "not a summary"
	charged, pending, err := pairChargedTriggers(triggers, nil, []gh.IssueComment{notReviewed}, nil, cutoff)
	if err != nil {
		t.Fatalf("pairChargedTriggers: %v", err)
	}
	if len(charged) != 0 || len(pending) != 1 {
		t.Fatalf("charged=%+v pending=%+v, want ignored comment and pending trigger", charged, pending)
	}
}
