package coderabbit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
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
	prViewResponse  string
	prViewErr       error
	prViewErrStdout string
	postErr         error
	calls           []string
}

func newFakeCoderabbitGH() *fakeCoderabbitGH {
	return &fakeCoderabbitGH{login: "me"}
}

func (f *fakeCoderabbitGH) runner() gh.Runner {
	return gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		f.calls = append(f.calls, strings.Join(args, " "))
		if len(args) < 2 {
			return "", fmt.Errorf("unexpected gh call: %s", strings.Join(args, " "))
		}
		if args[0] == "pr" {
			return f.handlePR(args)
		}
		if args[0] != "api" {
			return "", fmt.Errorf("unexpected gh call: %s", strings.Join(args, " "))
		}
		switch {
		case args[1] == "user":
			if f.loginErr != nil {
				return "", f.loginErr
			}
			data, err := json.Marshal(map[string]string{"login": f.login})
			if err != nil {
				return "", err
			}
			return string(data), nil
		case strings.HasPrefix(args[1], "repos/{owner}/{repo}/issues/comments?"):
			return serveCoderabbitPage(args[1], "comments", f.comments, f.commentsErr)
		case strings.HasPrefix(args[1], "repos/{owner}/{repo}/issues/events?"):
			return serveCoderabbitPage(args[1], "events", f.events, f.eventsErr)
		default:
			return "", fmt.Errorf("unexpected api path: %s", args[1])
		}
	})
}

func (f *fakeCoderabbitGH) handlePR(args []string) (string, error) {
	switch args[1] {
	case "view":
		if f.prViewErr != nil {
			return f.prViewErrStdout, f.prViewErr
		}
		if f.prViewResponse != "" {
			return f.prViewResponse, nil
		}
		return `{"changedFiles":12,"labels":[]}`, nil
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

func allowanceDeps(fake *fakeCoderabbitGH, now time.Time) Deps {
	return Deps{GH: fake.runner(), Clock: fixedCoderabbitClock(now)}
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

func assertFreeAllowance(t *testing.T, status int, stdout string) {
	t.Helper()
	if status != 0 || !strings.Contains(stdout, freeLine) {
		t.Fatalf("status = %d stdout = %q, want free", status, stdout)
	}
}

var allowanceTestNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func TestDefaultDeps(t *testing.T) {
	t.Setenv("DEVTOOL_REPO_ROOT", "/trusted/checkout")

	deps := DefaultDeps()

	if deps.GH == nil || deps.Clock == nil || deps.Sleeper == nil {
		t.Errorf("deps = %+v, want non-nil production seams", deps)
	}
	if deps.RepoRoot != "/trusted/checkout" {
		t.Errorf("RepoRoot = %q, want /trusted/checkout", deps.RepoRoot)
	}
	if deps.Classifier != nil {
		t.Errorf("Classifier = %v, want nil", deps.Classifier)
	}
}

func TestWithDefaults(t *testing.T) {
	t.Setenv("DEVTOOL_REPO_ROOT", "/from/env")

	filled := Deps{}.withDefaults()

	if filled.GH == nil || filled.Clock == nil || filled.Sleeper == nil {
		t.Fatalf("withDefaults() = %+v, want non-nil production seams", filled)
	}
	if filled.RepoRoot != "/from/env" {
		t.Errorf("RepoRoot = %q, want /from/env", filled.RepoRoot)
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

	t.Run("ignores triggers from another account", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("someone", "@coderabbitai review", recent, "https://example.test/pull/51#a"),
			coderabbitComment("someone", "@coderabbitai review", recent, "https://example.test/pull/52#b"),
		}
		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))
		assertFreeAllowance(t, status, stdout)
	})

	t.Run("ignores non-pull-request comment urls", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/issues/53#a"),
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/issues/54#b"),
		}
		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))
		assertFreeAllowance(t, status, stdout)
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
	stale := now.Add(-90 * time.Minute)

	t.Run("pages past a full recent page", func(t *testing.T) {
		fake := newAllowanceFake()
		fullPage := make([]gh.IssueEvent, 100)
		for index := range fullPage {
			fullPage[index] = coderabbitLabelEvent(
				"someone", "review-ready", recent, fmt.Sprintf("https://example.test/pull/%d", index+100), true,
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

	t.Run("stops paging at a page reaching past the hour", func(t *testing.T) {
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
	for _, call := range calls {
		if strings.Contains(call, needle) {
			return true
		}
	}
	return false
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

	t.Run("account", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.loginErr = sentinel
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now))
		if !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want wrapped sentinel", err)
		}
	})

	t.Run("comments", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.commentsErr = sentinel
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now))
		if !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want wrapped sentinel", err)
		}
	})

	t.Run("events", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.eventsErr = sentinel
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now))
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
		_, err := evaluateAllowance(context.Background(), allowanceDeps(fake, now))
		if _, ok := errors.AsType[*time.ParseError](err); !ok {
			t.Fatalf("err = %v, want wrapped time parse error", err)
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
