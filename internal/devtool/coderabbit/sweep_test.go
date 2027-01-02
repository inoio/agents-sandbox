package coderabbit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

var sweepNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

const sweepNothingTimestamped = "12:00:00 " + sweepNothingNoCandidate + "\n"

var sweepTimestampPattern = regexp.MustCompile(`^[0-9]{2}:[0-9]{2}:[0-9]{2} `)

func assertSweepTimestampedLines(t *testing.T, label, output string) {
	t.Helper()
	if output == "" {
		t.Fatalf("%s: expected timestamped output, got empty", label)
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(output, "\n"), "\n") {
		if line != "" && !sweepTimestampPattern.MatchString(line) {
			t.Errorf("%s: line %q lacks a HH:MM:SS timestamp", label, line)
		}
	}
}

type sweepFakeClock struct {
	now time.Time
}

func (c *sweepFakeClock) Now() time.Time { return c.now }

func (c *sweepFakeClock) advance(delay time.Duration) { c.now = c.now.Add(delay) }

type sweepFakeSleeper struct {
	clock      *sweepFakeClock
	delays     []time.Duration
	block      bool
	entered    chan struct{}
	stopOnCall int
	calls      int
}

func (s *sweepFakeSleeper) Sleep(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.block {
		if s.entered != nil {
			select {
			case s.entered <- struct{}{}:
			default:
			}
		}
		<-ctx.Done()
		return ctx.Err()
	}
	s.delays = append(s.delays, delay)
	s.calls++
	if s.stopOnCall > 0 && s.calls >= s.stopOnCall {
		return errors.New("stopping continuous sleep")
	}
	s.clock.advance(delay)
	return nil
}

type sweepFakePR struct {
	number       int
	head         string
	headRef      string
	draft        bool
	author       string
	base         string
	labels       []string
	changedFiles int
	headDate     time.Time
}

type sweepFakeError struct {
	pattern string
	err     error
}

type sweepFake struct {
	mu                sync.Mutex
	login             string
	prs               []sweepFakePR
	commits           map[string]time.Time
	reviews           map[int][]gh.Review
	comments          map[int][]gh.IssueComment
	events            map[int][]gh.IssueEvent
	timeline          map[int][]gh.IssueEvent
	checks            map[int][]map[string]any
	files             map[int][]gh.ChangedFile
	headReads         map[int]string
	headRaw           map[int]string
	checksRaw         map[int]string
	commitRaw         map[string]string
	queued            map[int]bool
	autoMerge         map[int]bool
	states            map[int]string
	compareRaw        map[string]string
	allowanceComments []gh.IssueComment
	allowanceEvents   []gh.IssueEvent
	readErrors        []sweepFakeError
	postError         error
	graphQLRaw        string
	listOverride      string
	onCall            func([]string)
	calls             []string
}

func newSweepFake() *sweepFake {
	return &sweepFake{
		mu:                sync.Mutex{},
		login:             "me",
		prs:               nil,
		commits:           map[string]time.Time{},
		reviews:           map[int][]gh.Review{},
		comments:          map[int][]gh.IssueComment{},
		events:            map[int][]gh.IssueEvent{},
		timeline:          map[int][]gh.IssueEvent{},
		checks:            map[int][]map[string]any{},
		files:             map[int][]gh.ChangedFile{},
		headReads:         map[int]string{},
		headRaw:           map[int]string{},
		checksRaw:         map[int]string{},
		commitRaw:         map[string]string{},
		queued:            map[int]bool{},
		autoMerge:         map[int]bool{},
		states:            map[int]string{},
		compareRaw:        map[string]string{},
		allowanceComments: nil,
		allowanceEvents:   nil,
		readErrors:        nil,
		postError:         nil,
		listOverride:      "",
		onCall:            nil,
		calls:             nil,
	}
}

func marshalSweepSlice[T any](items []T) (string, error) {
	if items == nil {
		items = []T{}
	}
	data, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (f *sweepFake) Run(ctx context.Context, args ...string) (string, error) {
	joined := strings.Join(args, " ")
	f.mu.Lock()
	f.calls = append(f.calls, joined)
	f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if f.onCall != nil {
		f.onCall(args)
	}
	for _, candidate := range f.readErrors {
		if strings.Contains(joined, candidate.pattern) {
			return "", candidate.err
		}
	}
	if len(args) < 2 {
		return "", fmt.Errorf("unexpected gh call: %s", joined)
	}
	switch args[0] {
	case "pr":
		return f.handlePR(args)
	case "api":
		if len(args) > 2 && args[1] == "graphql" {
			return f.handleGraphQL(args)
		}
		return f.handleAPI(args[1])
	default:
		return "", fmt.Errorf("unexpected gh call: %s", joined)
	}
}

func (f *sweepFake) recordedCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *sweepFake) handlePR(args []string) (string, error) {
	switch args[1] {
	case "list":
		if f.listOverride != "" {
			return f.listOverride, nil
		}
		type listItem struct {
			Number       int        `json:"number"`
			IsDraft      bool       `json:"isDraft"`
			HeadRefOid   string     `json:"headRefOid"`
			HeadRefName  string     `json:"headRefName"`
			BaseRefName  string     `json:"baseRefName"`
			Author       gh.User    `json:"author"`
			Labels       []gh.Label `json:"labels"`
			ChangedFiles int        `json:"changedFiles"`
		}
		items := make([]listItem, 0, len(f.prs))
		for _, pullRequest := range f.prs {
			labels := make([]gh.Label, 0, len(pullRequest.labels))
			for _, label := range pullRequest.labels {
				labels = append(labels, gh.Label{Name: label})
			}
			items = append(items, listItem{
				Number:       pullRequest.number,
				IsDraft:      pullRequest.draft,
				HeadRefOid:   pullRequest.head,
				HeadRefName:  pullRequest.headRef,
				BaseRefName:  pullRequest.base,
				Author:       gh.User{Login: pullRequest.author},
				Labels:       labels,
				ChangedFiles: pullRequest.changedFiles,
			})
		}
		return marshalSweepSlice(items)
	case "view":
		if len(args) < 3 {
			return "", fmt.Errorf("unexpected gh call: %s", strings.Join(args, " "))
		}
		var number int
		if _, err := fmt.Sscanf(args[2], "%d", &number); err != nil {
			return "", err
		}
		if strings.Contains(strings.Join(args, " "), "--json statusCheckRollup") {
			if raw, ok := f.checksRaw[number]; ok {
				return raw, nil
			}
			checks := f.checks[number]
			if checks == nil {
				checks = []map[string]any{}
			}
			data, err := json.Marshal(map[string]any{"statusCheckRollup": checks})
			return string(data), err
		}
		if raw, ok := f.headRaw[number]; ok {
			return raw, nil
		}
		return fmt.Sprintf("{\"headRefOid\":%q}", f.headReads[number]), nil
	case "edit", "comment":
		if f.postError != nil {
			return "", f.postError
		}
		return "", nil
	default:
		return "", fmt.Errorf("unexpected gh call: %s", strings.Join(args, " "))
	}
}

func (f *sweepFake) handleGraphQL(args []string) (string, error) {
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "{state ") ||
		!strings.Contains(joined, "isInMergeQueue") ||
		!strings.Contains(joined, "autoMergeRequest{enabledAt}") ||
		!strings.Contains(joined, "n=") {
		return "", fmt.Errorf("unexpected graphql query: %s", joined)
	}
	number := 0
	for _, arg := range args {
		if value, found := strings.CutPrefix(arg, "n="); found {
			if _, err := fmt.Sscanf(value, "%d", &number); err != nil {
				return "", err
			}
		}
	}
	if number == 0 {
		return "", fmt.Errorf("unexpected graphql call: %s", joined)
	}
	if f.graphQLRaw != "" {
		return f.graphQLRaw, nil
	}
	state := f.states[number]
	if state == "" {
		state = "OPEN"
	}
	pull := map[string]any{
		"state":            state,
		"isInMergeQueue":   f.queued[number],
		"autoMergeRequest": nil,
	}
	if f.autoMerge[number] {
		pull["autoMergeRequest"] = map[string]any{"enabledAt": "2026-12-20T11:00:00Z"}
	}
	data, err := json.Marshal(map[string]any{
		"data": map[string]any{
			"repository": map[string]any{
				"pullRequest": pull,
			},
		},
	})
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (f *sweepFake) handleAPI(path string) (string, error) {
	if path == "user" {
		return fmt.Sprintf("{\"login\":%q}", f.login), nil
	}
	if spec, ok := strings.CutPrefix(path, "repos/{owner}/{repo}/compare/"); ok {
		if raw, found := f.compareRaw[spec]; found {
			return raw, nil
		}
		return "{}", nil
	}
	switch {
	case strings.HasPrefix(path, "repos/{owner}/{repo}/issues/comments?"):
		return marshalSweepSlice(f.allowanceComments)
	case strings.HasPrefix(path, "repos/{owner}/{repo}/issues/events?"):
		return marshalSweepSlice(f.allowanceEvents)
	}
	parts := strings.Split(strings.TrimSuffix(path, "/"), "/")
	if len(parts) == 5 && parts[3] == "commits" {
		if raw, ok := f.commitRaw[parts[4]]; ok {
			return raw, nil
		}
		at, ok := f.commits[parts[4]]
		if !ok {
			return "{}", nil
		}
		return fmt.Sprintf(
			"{\"commit\":{\"committer\":{\"date\":%q}}}",
			at.UTC().Format(time.RFC3339),
		), nil
	}
	if len(parts) == 6 && parts[3] == "commits" && strings.HasPrefix(parts[5], "check-runs") {
		return `{"total_count":0,"check_runs":[]}`, nil
	}
	if len(parts) == 5 && parts[3] == "pulls" {
		return `{"user":{"login":"me"}}`, nil
	}
	if len(parts) != 6 || parts[0] != "repos" {
		return "", fmt.Errorf("unexpected api path: %s", path)
	}
	var number int
	if _, err := fmt.Sscanf(parts[4], "%d", &number); err != nil {
		return "", err
	}
	switch {
	case parts[3] == "pulls" && parts[5] == "reviews":
		return marshalSweepSlice(f.reviews[number])
	case parts[3] == "pulls" && parts[5] == "files":
		filesJSON, err := marshalSweepSlice(f.files[number])
		if err != nil {
			return "", err
		}
		return "[" + filesJSON + "]", nil
	case parts[3] == "issues" && parts[5] == "comments":
		return marshalSweepSlice(f.comments[number])
	case parts[3] == "issues" && parts[5] == "events":
		return marshalSweepSlice(f.events[number])
	case parts[3] == "issues" && parts[5] == "timeline":
		return marshalSweepSlice(f.timeline[number])
	default:
		return "", fmt.Errorf("unexpected api path: %s", path)
	}
}

type sweepHarness struct {
	t               *testing.T
	clock           *sweepFakeClock
	sleeper         *sweepFakeSleeper
	fake            *sweepFake
	stdout          bytes.Buffer
	stderr          bytes.Buffer
	classifier      func(ctx context.Context, paths []string) (bool, error)
	classifierMu    sync.Mutex
	classifierPaths [][]string
}

func newSweepHarness(t *testing.T) *sweepHarness {
	t.Helper()
	clock := &sweepFakeClock{now: sweepNow}
	return &sweepHarness{
		t:               t,
		clock:           clock,
		sleeper:         &sweepFakeSleeper{clock: clock},
		fake:            newSweepFake(),
		stdout:          bytes.Buffer{},
		stderr:          bytes.Buffer{},
		classifier:      nil,
		classifierPaths: nil,
	}
}

func (h *sweepHarness) run(options RequestReviewOptions) int {
	h.t.Helper()
	classifier := func(ctx context.Context, paths []string) (bool, error) {
		h.classifierMu.Lock()
		h.classifierPaths = append(h.classifierPaths, append([]string(nil), paths...))
		h.classifierMu.Unlock()
		if h.classifier != nil {
			return h.classifier(ctx, paths)
		}
		return true, nil
	}
	status := RequestReview(
		context.Background(),
		options,
		Deps{
			GH:         h.fake,
			Clock:      h.clock,
			Sleeper:    h.sleeper,
			Classifier: classifier,
		},
		&h.stdout,
		&h.stderr,
	)
	for _, stream := range []struct {
		label  string
		output string
	}{
		{label: "stdout", output: h.stdout.String()},
		{label: "stderr", output: h.stderr.String()},
	} {
		if stream.output != "" {
			assertSweepTimestampedLines(h.t, stream.label, stream.output)
		}
	}
	return status
}

func (h *sweepHarness) directRun() *sweepRun {
	classifier := func(ctx context.Context, paths []string) (bool, error) {
		if h.classifier != nil {
			return h.classifier(ctx, paths)
		}
		return true, nil
	}
	return &sweepRun{
		ctx:     context.Background(),
		options: RequestReviewOptions{},
		deps: Deps{
			GH:         h.fake,
			Clock:      h.clock,
			Sleeper:    h.sleeper,
			Classifier: classifier,
		},
		stdout:        &h.stdout,
		stderr:        &h.stderr,
		login:         "me",
		now:           sweepNow.Unix(),
		settleSeconds: 900,
	}
}

type sweepPRFixture struct {
	number       int
	head         string
	branch       string
	draft        bool
	author       string
	base         string
	labels       []string
	files        []string
	changedFiles *int
	headDate     time.Time
}

func (h *sweepHarness) addPR(fixture sweepPRFixture) {
	h.t.Helper()
	if fixture.author == "" {
		fixture.author = "me"
	}
	if fixture.base == "" {
		fixture.base = "main"
	}
	if fixture.branch == "" {
		fixture.branch = fixture.head
	}
	if fixture.files == nil {
		fixture.files = []string{"internal/sweep.go"}
	}
	if fixture.headDate.IsZero() {
		fixture.headDate = sweepNow.Add(-30 * time.Minute)
	}
	changedFiles := len(fixture.files)
	if fixture.changedFiles != nil {
		changedFiles = *fixture.changedFiles
	}
	h.fake.prs = append(h.fake.prs, sweepFakePR{
		number:       fixture.number,
		head:         fixture.head,
		headRef:      fixture.branch,
		draft:        fixture.draft,
		author:       fixture.author,
		base:         fixture.base,
		labels:       fixture.labels,
		changedFiles: changedFiles,
		headDate:     fixture.headDate,
	})
	h.fake.commits[fixture.head] = fixture.headDate
	h.fake.headReads[fixture.number] = fixture.head
	files := make([]gh.ChangedFile, 0, len(fixture.files))
	for _, path := range fixture.files {
		files = append(files, gh.ChangedFile{Filename: path})
	}
	h.fake.files[fixture.number] = files
}

func (h *sweepHarness) setReviews(number int, reviews ...gh.Review) {
	h.t.Helper()
	h.fake.reviews[number] = reviews
}

func (h *sweepHarness) setComments(comments ...gh.IssueComment) {
	h.t.Helper()
	h.fake.comments[42] = comments
}

func (h *sweepHarness) setEvents(events ...gh.IssueEvent) {
	h.t.Helper()
	h.fake.events[42] = events
}

func (h *sweepHarness) setTimeline(events ...gh.IssueEvent) {
	h.t.Helper()
	h.fake.timeline[42] = events
}

func (h *sweepHarness) setChecks(number int, checks ...map[string]any) {
	h.t.Helper()
	h.fake.checks[number] = checks
}

func (h *sweepHarness) setCompare(base, head string, payload any) {
	h.t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		h.t.Fatalf("marshal compare payload: %v", err)
	}
	h.fake.compareRaw[base+"..."+head] = string(data)
}

func (h *sweepHarness) setQueued(number int) {
	h.t.Helper()
	h.fake.queued[number] = true
}

func (h *sweepHarness) setAutoMerge(number int) {
	h.t.Helper()
	h.fake.autoMerge[number] = true
}

func (h *sweepHarness) setAllowanceSpent(older, newer time.Time) {
	h.t.Helper()
	h.fake.headReads[1] = "head1"
	h.fake.headReads[2] = "head2"
	h.fake.allowanceComments = []gh.IssueComment{
		coderabbitComment("me", "@coderabbitai review", older, "https://example.test/pull/1#older"),
		coderabbitComment("me", "@coderabbitai full review", newer, "https://example.test/pull/2#newer"),
	}
	h.fake.allowanceEvents = []gh.IssueEvent{}
}

func (h *sweepHarness) writes() []string {
	var writes []string
	for _, call := range h.fake.recordedCalls() {
		if strings.HasPrefix(call, "pr edit ") || strings.HasPrefix(call, "pr comment ") {
			writes = append(writes, call)
		}
	}
	return writes
}

func (h *sweepHarness) assertNoWrites() {
	h.t.Helper()
	if writes := h.writes(); len(writes) != 0 {
		h.t.Fatalf("expected no gh writes, got %q", writes)
	}
}

func (h *sweepHarness) assertWrites(want ...string) {
	h.t.Helper()
	writes := h.writes()
	if len(writes) != len(want) {
		h.t.Fatalf("expected gh writes %q, got %q", want, writes)
	}
	for index := range want {
		if writes[index] != want[index] {
			h.t.Fatalf("expected gh writes %q, got %q", want, writes)
		}
	}
}

func sweepReview(login, body, state, commit string) gh.Review {
	return gh.Review{
		User:     gh.User{Login: login},
		Body:     body,
		State:    state,
		CommitID: commit,
	}
}

func sweepSummaryComment(login, body string, at time.Time) gh.IssueComment {
	return gh.IssueComment{
		User:      gh.User{Login: login},
		Body:      body,
		CreatedAt: at.UTC().Format(time.RFC3339),
	}
}

func sweepLabelEvent(login string, at time.Time) gh.IssueEvent {
	return gh.IssueEvent{
		Event:     "labeled",
		Label:     gh.Label{Name: "review-ready"},
		Actor:     gh.User{Login: login},
		CreatedAt: at.UTC().Format(time.RFC3339),
	}
}

func sweepTriggerComment(login, body string, at time.Time) gh.IssueComment {
	return gh.IssueComment{
		User:      gh.User{Login: login},
		Body:      body,
		CreatedAt: at.UTC().Format(time.RFC3339),
	}
}

func TestRequestCoderabbitReviewValidation(t *testing.T) {
	t.Run("negative settle window is a usage error", func(t *testing.T) {
		h := newSweepHarness(t)

		status := h.run(RequestReviewOptions{SettleWindow: -time.Second})

		if status != 2 {
			t.Fatalf("status = %d, want 2; stderr: %s", status, h.stderr.String())
		}
		if !strings.HasPrefix(h.stderr.String(), "12:00:00 settle window must not be negative") {
			t.Errorf("stderr = %q, want settle-window diagnostic with the injected clock timestamp", h.stderr.String())
		}
		if len(h.fake.recordedCalls()) != 0 {
			t.Errorf("calls = %v, want none", h.fake.recordedCalls())
		}
	})

	t.Run("negative nanosecond settle window is a usage error", func(t *testing.T) {
		h := newSweepHarness(t)

		status := h.run(RequestReviewOptions{SettleWindow: -time.Nanosecond})

		if status != 2 {
			t.Fatalf("status = %d, want 2; stderr: %s", status, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "settle window must not be negative") {
			t.Errorf("stderr = %q, want settle-window diagnostic", h.stderr.String())
		}
	})
}

func TestRequestCoderabbitReviewContinuous(t *testing.T) {
	t.Run("continuous repeats after a nothing pass every five minutes", func(t *testing.T) {
		h := newSweepHarness(t)
		h.sleeper.stopOnCall = 2
		h.addPR(sweepPRFixture{
			number:   42,
			head:     "head42",
			headDate: sweepNow.Add(-895 * time.Second),
		})

		status := h.run(RequestReviewOptions{Continuous: true, SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1; stderr: %s", status, h.stderr.String())
		}
		if !strings.Contains(h.stdout.String(), "12:00:00 "+sweepNothingNoCandidate) {
			t.Errorf("stdout = %q, want the first pass nothing line", h.stdout.String())
		}
		if !strings.Contains(h.stdout.String(), "12:05:00 PR #42: labelled review-ready") {
			t.Errorf("stdout = %q, want the second pass to label after the 5m sleep", h.stdout.String())
		}
		if len(h.sleeper.delays) != 2 || h.sleeper.delays[0] != 5*time.Minute ||
			h.sleeper.delays[1] != 5*time.Minute {
			t.Errorf("sleeps = %v, want [5m 5m]", h.sleeper.delays)
		}
		h.assertWrites("pr edit 42 --add-label review-ready")
	})

	t.Run("continuous waits out a spent allowance before the next pass", func(t *testing.T) {
		h := newSweepHarness(t)
		h.sleeper.stopOnCall = 2
		h.setAllowanceSpent(sweepNow.Add(-59*time.Minute-30*time.Second), sweepNow.Add(-59*time.Minute))

		status := h.run(RequestReviewOptions{Continuous: true, SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1; stderr: %s", status, h.stderr.String())
		}
		if !strings.Contains(
			h.stdout.String(),
			"12:00:00 waiting until 2026-12-20T12:00:30Z for CodeRabbit allowance",
		) {
			t.Errorf("stdout = %q, want the allowance wait line", h.stdout.String())
		}
		if !strings.Contains(h.stdout.String(), "12:00:30 "+sweepNothingNoCandidate) {
			t.Errorf("stdout = %q, want the nothing line after the allowance frees", h.stdout.String())
		}
		if strings.Contains(h.stdout.String(), "nothing: coderabbit-allowance") {
			t.Errorf("stdout = %q, must not print a spent-allowance nothing line", h.stdout.String())
		}
		if len(h.sleeper.delays) != 2 || h.sleeper.delays[0] != 30*time.Second ||
			h.sleeper.delays[1] != 5*time.Minute {
			t.Errorf("sleeps = %v, want [30s 5m]", h.sleeper.delays)
		}
		h.assertNoWrites()
	})

	t.Run("continuous does not retrigger after a review lands at head", func(t *testing.T) {
		h := newSweepHarness(t)
		h.sleeper.stopOnCall = 2
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.fake.onCall = func(args []string) {
			if len(args) > 1 && args[0] == "pr" && args[1] == "edit" {
				h.fake.reviews[42] = []gh.Review{
					sweepReview("coderabbitai[bot]", "findings", "COMMENTED", "head42"),
				}
			}
		}

		status := h.run(RequestReviewOptions{Continuous: true, SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1; stderr: %s", status, h.stderr.String())
		}
		if !strings.Contains(h.stdout.String(), "12:05:00 "+sweepNothingNoCandidate) {
			t.Errorf("stdout = %q, want the nothing line on the second pass", h.stdout.String())
		}
		h.assertWrites("pr edit 42 --add-label review-ready")
	})

	t.Run("continuous exits on a read failure without sleeping or retrying", func(t *testing.T) {
		h := newSweepHarness(t)
		h.sleeper.stopOnCall = 1
		h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
			pattern: "pr list --state open",
			err:     &proc.Error{Stderr: "HTTP 502: Bad Gateway\n", ExitCode: 1},
		})

		status := h.run(RequestReviewOptions{Continuous: true, SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1; stderr: %s", status, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "could not list open PRs") {
			t.Errorf("stderr = %q, want the list failure", h.stderr.String())
		}
		if len(h.sleeper.delays) != 0 {
			t.Errorf("sleeps = %v, want none", h.sleeper.delays)
		}
		h.assertNoWrites()
	})
}

func TestRequestCoderabbitReviewAllowance(t *testing.T) {
	t.Run("spent allowance is a no-op with --once", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.setAllowanceSpent(sweepNow.Add(-20*time.Minute), sweepNow.Add(-10*time.Minute))

		status := h.run(RequestReviewOptions{Once: true, SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		if !strings.Contains(
			h.stdout.String(),
			"nothing: coderabbit-allowance: spent until",
		) {
			t.Errorf("stdout = %q, want the nothing line", h.stdout.String())
		}
		h.assertNoWrites()
		calls := h.fake.recordedCalls()
		for _, call := range calls {
			if strings.HasPrefix(call, "pr list") {
				t.Errorf("calls = %v, --once must not list PRs after a spent allowance", calls)
			}
		}
	})

	t.Run("dry-run does not wait out a spent allowance", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.setAllowanceSpent(sweepNow.Add(-20*time.Minute), sweepNow.Add(-10*time.Minute))

		status := h.run(RequestReviewOptions{DryRun: true, SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		if !strings.Contains(
			h.stdout.String(),
			"nothing: coderabbit-allowance: spent until",
		) {
			t.Errorf("stdout = %q, want the nothing line", h.stdout.String())
		}
		if len(h.sleeper.delays) != 0 {
			t.Errorf("sleeps = %v, want none", h.sleeper.delays)
		}
		h.assertNoWrites()
	})

	t.Run("waits for a spent allowance to free by default", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		// Both triggers leave the hour after a 30-second sleep.
		h.setAllowanceSpent(sweepNow.Add(-59*time.Minute-30*time.Second), sweepNow.Add(-59*time.Minute))

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d, want 0; stdout: %s stderr: %s", status, h.stdout.String(), h.stderr.String())
		}
		if !strings.Contains(h.stdout.String(), "12:00:00 waiting until ") {
			t.Errorf("stdout = %q, want the waiting line", h.stdout.String())
		}
		if !strings.Contains(h.stdout.String(), "PR #42: labelled review-ready") {
			t.Errorf("stdout = %q, want the labelled line", h.stdout.String())
		}
		if len(h.sleeper.delays) != 1 || h.sleeper.delays[0] != 30*time.Second {
			t.Errorf("sleeps = %v, want [30s]", h.sleeper.delays)
		}
		h.assertWrites("pr edit 42 --add-label review-ready")
	})

	t.Run("allowance failure exits 1", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
			pattern: "issues/comments?",
			err:     &proc.Error{Stderr: "HTTP 502: Bad Gateway\n", ExitCode: 1},
		})

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		assertSweepTimestampedLines(t, "stderr", h.stderr.String())
		if !strings.Contains(h.stderr.String(), "cannot read the issue comments") ||
			strings.Contains(h.stderr.String(), "request-coderabbit-review:") {
			t.Errorf("stderr = %q, want the allowance read failure", h.stderr.String())
		}
		h.assertNoWrites()
	})

	t.Run("cancellation during the allowance wait exits 1", func(t *testing.T) {
		h := newSweepHarness(t)
		entered := make(chan struct{}, 1)
		h.sleeper.block = true
		h.sleeper.entered = entered
		h.setAllowanceSpent(sweepNow.Add(-20*time.Minute), sweepNow.Add(-10*time.Minute))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan int, 1)
		go func() {
			done <- RequestReview(
				ctx,
				RequestReviewOptions{SettleWindow: 900 * time.Second},
				Deps{
					GH:         h.fake,
					Clock:      h.clock,
					Sleeper:    h.sleeper,
					Classifier: func(context.Context, []string) (bool, error) { return true, nil },
				},
				&h.stdout,
				&h.stderr,
			)
		}()
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("RequestReview did not reach the blocking sleeper")
		}
		cancel()
		select {
		case status := <-done:
			if status != 1 {
				t.Fatalf("status = %d, want 1", status)
			}
		case <-time.After(time.Second):
			t.Fatal("RequestReview did not return after cancellation")
		}
		if h.stderr.Len() != 0 {
			t.Errorf("stderr = %q, want no failure diagnostic on cancellation", h.stderr.String())
		}
	})
}

func TestRequestCoderabbitReviewSelection(t *testing.T) {
	t.Run("keeps scanning after an excluded pull request", func(t *testing.T) {
		h := newSweepHarness(t)
		old := sweepNow.Add(-30 * time.Minute)
		h.addPR(sweepPRFixture{number: 1, head: "head1", draft: true, headDate: old})
		h.addPR(sweepPRFixture{number: 2, head: "head2", headDate: old})

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		h.assertWrites("pr edit 2 --add-label review-ready")
	})

	t.Run("excludes a bot author even when it is the current account", func(t *testing.T) {
		h := newSweepHarness(t)
		h.fake.login = "dependabot[bot]"
		h.addPR(sweepPRFixture{number: 42, head: "head42", author: "dependabot[bot]"})

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 || h.stdout.String() != sweepNothingTimestamped {
			t.Fatalf("status = %d stdout = %q, want 0 and the nothing line", status, h.stdout.String())
		}
		h.assertNoWrites()
	})

	t.Run("allows exactly the maximum changed files", func(t *testing.T) {
		h := newSweepHarness(t)
		files := make([]string, 100)
		for index := range files {
			files[index] = fmt.Sprintf("internal/file%d.go", index)
		}
		h.addPR(sweepPRFixture{number: 42, head: "head42", files: files})

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		h.assertWrites("pr edit 42 --add-label review-ready")
	})

	t.Run("nothing eligible prints a nothing line", func(t *testing.T) {
		h := newSweepHarness(t)

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 || h.stdout.String() != sweepNothingTimestamped {
			t.Fatalf("status = %d stdout = %q, want 0 and the nothing line", status, h.stdout.String())
		}
		h.assertNoWrites()
	})

	t.Run("skips excluded pull requests", func(t *testing.T) {
		h := newSweepHarness(t)
		old := sweepNow.Add(-30 * time.Minute)
		h.addPR(sweepPRFixture{number: 1, head: "head1", draft: true, headDate: old})
		h.addPR(sweepPRFixture{number: 2, head: "head2", author: "dependabot[bot]", headDate: old})
		h.addPR(sweepPRFixture{number: 3, head: "head3", author: "github-actions[bot]", headDate: old})
		h.addPR(sweepPRFixture{number: 8, head: "head8", author: "app/dependabot", headDate: old})
		h.addPR(sweepPRFixture{number: 9, head: "head9", author: "app/github-actions", headDate: old})
		manyFiles := make([]string, 101)
		for index := range manyFiles {
			manyFiles[index] = fmt.Sprintf("internal/file%d.go", index)
		}
		h.addPR(sweepPRFixture{number: 10, head: "head10", files: manyFiles, headDate: old})
		h.addPR(sweepPRFixture{number: 4, head: "head4", base: "feat/x", headDate: old})
		h.addPR(sweepPRFixture{number: 5, head: "head5", labels: []string{"review-churn"}, headDate: old})
		h.addPR(sweepPRFixture{number: 6, head: "head6", files: []string{"docs/guide.md"}, headDate: old})
		h.addPR(sweepPRFixture{number: 7, head: "head7", headDate: sweepNow.Add(-5 * time.Minute)})
		h.addPR(sweepPRFixture{
			number: 11, head: "head11", author: "another-maintainer",
			labels: []string{"review-ready"}, headDate: old,
		})
		h.classifier = func(_ context.Context, paths []string) (bool, error) {
			return len(paths) != 1 || !strings.HasSuffix(paths[0], ".md"), nil
		}

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 || h.stdout.String() != sweepNothingTimestamped {
			t.Fatalf("status = %d stdout = %q, want 0 and the nothing line", status, h.stdout.String())
		}
		h.assertNoWrites()
	})

	t.Run("skips a pull request in the merge queue", func(t *testing.T) {
		h := newSweepHarness(t)
		old := sweepNow.Add(-30 * time.Minute)
		h.addPR(sweepPRFixture{number: 1, head: "head1", headDate: old})
		h.addPR(sweepPRFixture{number: 2, head: "head2", headDate: old})
		h.setQueued(1)

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		h.assertWrites("pr edit 2 --add-label review-ready")
	})

	t.Run("skips a pull request with auto-merge set", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.setAutoMerge(42)

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 || h.stdout.String() != sweepNothingTimestamped {
			t.Fatalf("status = %d stdout = %q, want 0 and the nothing line", status, h.stdout.String())
		}
		h.assertNoWrites()
	})

	t.Run(
		"treats a pull request based on another open pull request as a stack member and labels",
		func(t *testing.T) {
			h := newSweepHarness(t)
			old := sweepNow.Add(-30 * time.Minute)
			h.addPR(sweepPRFixture{number: 1, head: "head1", branch: "lower", headDate: old})
			h.setReviews(1, sweepReview("coderabbitai[bot]", "findings", "COMMENTED", "head1"))
			h.addPR(sweepPRFixture{number: 2, head: "head2", branch: "upper", base: "lower", headDate: old})

			status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
			}
			if !strings.Contains(h.stdout.String(), "PR #2: labelled review-ready") {
				t.Errorf("stdout = %q, want the labelled line", h.stdout.String())
			}
			foundList := false
			for _, call := range h.fake.recordedCalls() {
				if !strings.HasPrefix(call, "pr list") {
					continue
				}
				foundList = true
				if !strings.Contains(call, "headRefName") {
					t.Errorf("pr list call = %q, want headRefName requested", call)
				}
			}
			if !foundList {
				t.Error("pr list was not called")
			}
			h.assertWrites("pr edit 2 --add-label review-ready")
		},
	)

	t.Run("allows a release branch and a zero settle window", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{
			number: 42, head: "head42", base: "release/1.2", headDate: sweepNow,
		})

		status := h.run(RequestReviewOptions{SettleWindow: 0})

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		h.assertWrites("pr edit 42 --add-label review-ready")
	})

	t.Run("a non-empty or approved CodeRabbit review at head suppresses the trigger", func(t *testing.T) {
		for _, review := range []gh.Review{
			sweepReview("coderabbitai[bot]", "findings", "COMMENTED", "head42"),
			sweepReview("coderabbitai[bot]", "", "APPROVED", "head42"),
		} {
			h := newSweepHarness(t)
			h.addPR(sweepPRFixture{number: 42, head: "head42"})
			h.setReviews(42, review)

			status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

			if status != 0 || h.stdout.String() != sweepNothingTimestamped {
				t.Fatalf("status = %d stdout = %q, want the nothing line", status, h.stdout.String())
			}
			h.assertNoWrites()
		}
	})

	t.Run("a later CodeRabbit review at head is found after an earlier non-matching review", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.setReviews(42,
			sweepReview("human", "looks good", "APPROVED", "head42"),
			sweepReview("coderabbitai[bot]", "findings", "COMMENTED", "head42"),
		)

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 || h.stdout.String() != sweepNothingTimestamped {
			t.Fatalf("status = %d stdout = %q, want the nothing line", status, h.stdout.String())
		}
		h.assertNoWrites()
	})

	t.Run("empty commented and older-commit reviews do not count at head", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.setReviews(42,
			sweepReview("coderabbitai[bot]", "", "COMMENTED", "head42"),
			sweepReview("coderabbitai[bot]", "old findings", "COMMENTED", "older"),
			sweepReview("human", "looks good", "APPROVED", "head42"),
		)

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		h.assertWrites("pr edit 42 --add-label review-ready")
	})
}

func TestRequestCoderabbitReviewSummaryCoverage(t *testing.T) {
	t.Run("a CodeRabbit summary covering the head suppresses the trigger", func(t *testing.T) {
		at := sweepNow.Add(-20 * time.Minute)
		head := strings.Repeat("a", 40)
		older := strings.Repeat("b", 40)
		coverage := func(commit, kind string) string {
			return `<!-- final_review_risk_coverage:{"kind":"` + kind + `","coveredCommitId":"` + commit + `"} -->`
		}
		summary := "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
			"<!-- final_review_risk_start -->\n" + coverage(head, "reviewed") + "\n" +
			"<!-- final_review_risk_end -->\nNo actionable comments."
		cases := []struct {
			name   string
			login  string
			body   string
			expect bool // true: eligible (suppressed failed)
		}{
			{name: "matching head", body: summary},
			{name: "summary marker from another author", login: "human", body: summary, expect: true},
			{
				name: "older head",
				body: "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
					"<!-- final_review_risk_start -->\n" + coverage(older, "reviewed") + "\n" +
					"<!-- final_review_risk_end -->\n",
				expect: true,
			},
			{
				name: "quoted marker",
				body: "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
					"<!-- final_review_risk_start -->\n> " + coverage(head, "reviewed") + "\n" +
					"<!-- final_review_risk_end -->\n",
				expect: true,
			},
			{
				name: "rate-limit notice carrying coverage",
				body: "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
					"<!-- This is an auto-generated comment: rate limited by coderabbit.ai -->\n\n" +
					"> ## Review limit reached\n\n" +
					"<!-- final_review_risk_start -->\n" + coverage(head, "reviewed") + "\n" +
					"<!-- final_review_risk_end -->\n",
				expect: true,
			},
			{
				name: "fenced summary marker",
				body: "```\n<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n```\n" +
					"<!-- final_review_risk_start -->\n" + coverage(head, "reviewed") + "\n" +
					"<!-- final_review_risk_end -->\n",
				expect: true,
			},
		}
		for _, testCase := range cases {
			h := newSweepHarness(t)
			h.addPR(sweepPRFixture{number: 42, head: head})
			login := testCase.login
			if login == "" {
				login = "coderabbitai[bot]"
			}
			h.setComments(sweepSummaryComment(login, testCase.body, at))

			status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

			if status != 0 {
				t.Fatalf("%s: status = %d; stderr: %s", testCase.name, status, h.stderr.String())
			}
			if testCase.expect {
				if !strings.Contains(h.stdout.String(), "PR #42: labelled review-ready") {
					t.Errorf("%s: stdout = %q, want eligible", testCase.name, h.stdout.String())
				}
				h.assertWrites("pr edit 42 --add-label review-ready")
			} else {
				if h.stdout.String() != sweepNothingTimestamped {
					t.Errorf("%s: stdout = %q, want nothing", testCase.name, h.stdout.String())
				}
				h.assertNoWrites()
			}
		}
	})
}

func TestRequestCoderabbitReviewPendingChecks(t *testing.T) {
	t.Run("skips a pending CodeRabbit check", func(t *testing.T) {
		cases := []struct {
			name   string
			checks []map[string]any
			expect bool // true: eligible
		}{
			{
				name: "pending CheckRun",
				checks: []map[string]any{
					{"__typename": "CheckRun", "name": "CodeRabbit", "status": "IN_PROGRESS"},
				},
			},
			{
				name: "pending StatusContext",
				checks: []map[string]any{
					{"__typename": "StatusContext", "context": "CodeRabbit", "state": "PENDING"},
				},
			},
			{
				name: "expected StatusContext",
				checks: []map[string]any{
					{"__typename": "StatusContext", "context": "CodeRabbit", "state": "EXPECTED"},
				},
			},
			{
				name: "completed CheckRun",
				checks: []map[string]any{
					{"__typename": "CheckRun", "name": "CodeRabbit", "status": "COMPLETED"},
				},
				expect: true,
			},
			{
				name: "another check is ignored",
				checks: []map[string]any{
					{"__typename": "CheckRun", "name": "Other", "status": "IN_PROGRESS"},
				},
				expect: true,
			},
			{
				name: "unnamed check is ignored",
				checks: []map[string]any{
					{"__typename": "CheckRun", "status": "COMPLETED"},
				},
				expect: true,
			},
			{
				name: "other check before a pending CodeRabbit check does not hide it",
				checks: []map[string]any{
					{"__typename": "CheckRun", "name": "Other", "status": "COMPLETED"},
					{"__typename": "CheckRun", "name": "CodeRabbit", "status": "IN_PROGRESS"},
				},
			},
		}
		for _, testCase := range cases {
			h := newSweepHarness(t)
			h.addPR(sweepPRFixture{number: 42, head: "head42"})
			h.setChecks(42, testCase.checks...)

			status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

			if status != 0 {
				t.Fatalf("%s: status = %d; stderr: %s", testCase.name, status, h.stderr.String())
			}
			if testCase.expect {
				h.assertWrites("pr edit 42 --add-label review-ready")
			} else if h.stdout.String() != sweepNothingTimestamped {
				t.Errorf("%s: stdout = %q, want nothing", testCase.name, h.stdout.String())
			}
		}
	})
}

func TestRequestCoderabbitReviewRecentActivity(t *testing.T) {
	t.Run("recent requests and quoted triggers", func(t *testing.T) {
		headOld := sweepNow.Add(-3 * time.Hour)
		cases := []struct {
			name     string
			headDate time.Time
			events   []gh.IssueEvent
			comments []gh.IssueComment
			eligible bool
		}{
			{
				name:     "label event after head",
				headDate: sweepNow.Add(-30 * time.Minute),
				events: []gh.IssueEvent{
					sweepLabelEvent("me", sweepNow.Add(-10*time.Minute)),
				},
			},
			{
				name:     "review comment after head",
				headDate: sweepNow.Add(-30 * time.Minute),
				comments: []gh.IssueComment{
					sweepTriggerComment("me", "@coderabbitai review", sweepNow.Add(-10*time.Minute)),
				},
			},
			{
				name:     "request within the hour",
				headDate: headOld,
				events: []gh.IssueEvent{
					sweepLabelEvent("me", sweepNow.Add(-20*time.Minute)),
				},
			},
			{
				name:     "request from another account suppresses within the hour",
				headDate: headOld,
				events: []gh.IssueEvent{
					sweepLabelEvent("someone", sweepNow.Add(-20*time.Minute)),
				},
			},
			{
				name:     "quoted trigger in code",
				headDate: headOld,
				comments: []gh.IssueComment{
					sweepTriggerComment("me", "```\n@coderabbitai review\n```", sweepNow.Add(-10*time.Minute)),
				},
				eligible: true,
			},
			{
				name:     "request older than an hour",
				headDate: headOld,
				events: []gh.IssueEvent{
					sweepLabelEvent("me", sweepNow.Add(-90*time.Minute)),
				},
				eligible: true,
			},
			{
				name:     "trigger before the head",
				headDate: sweepNow.Add(-30 * time.Minute),
				events: []gh.IssueEvent{
					sweepLabelEvent("me", sweepNow.Add(-40*time.Minute)),
				},
				eligible: true,
			},
			{
				name:     "coderabbit comment quoting a trigger",
				headDate: headOld,
				comments: []gh.IssueComment{
					sweepTriggerComment(
						"coderabbitai[bot]",
						"Use `@coderabbitai full review` to rerun.",
						sweepNow.Add(-10*time.Minute),
					),
				},
				eligible: true,
			},
			{
				name:     "comment from another account with a real trigger suppresses within the hour",
				headDate: headOld,
				comments: []gh.IssueComment{
					sweepTriggerComment("someone", "@coderabbitai review", sweepNow.Add(-20*time.Minute)),
				},
			},
			{
				name:     "coderabbit label event is ignored",
				headDate: headOld,
				events: []gh.IssueEvent{
					sweepLabelEvent("coderabbitai[bot]", sweepNow.Add(-20*time.Minute)),
				},
				eligible: true,
			},
			{
				name:     "coderabbit comment trigger is ignored",
				headDate: headOld,
				comments: []gh.IssueComment{
					sweepTriggerComment("coderabbitai[bot]", "@coderabbitai review", sweepNow.Add(-20*time.Minute)),
				},
				eligible: true,
			},
			{
				name:     "non-trigger comment before a recent trigger",
				headDate: headOld,
				comments: []gh.IssueComment{
					sweepTriggerComment("me", "looks good", sweepNow.Add(-5*time.Minute)),
					sweepTriggerComment("me", "@coderabbitai review", sweepNow.Add(-20*time.Minute)),
				},
			},
			{
				name:     "comment exactly an hour old is eligible",
				headDate: headOld,
				comments: []gh.IssueComment{
					sweepTriggerComment("me", "@coderabbitai review", sweepNow.Add(-3600*time.Second)),
				},
				eligible: true,
			},
			{
				name:     "comment just inside the hour suppresses",
				headDate: headOld,
				comments: []gh.IssueComment{
					sweepTriggerComment("me", "@coderabbitai review", sweepNow.Add(-3599*time.Second)),
				},
			},
			{
				name:     "event exactly an hour old is eligible",
				headDate: headOld,
				events: []gh.IssueEvent{
					sweepLabelEvent("me", sweepNow.Add(-3600*time.Second)),
				},
				eligible: true,
			},
			{
				name:     "event just inside the hour suppresses",
				headDate: headOld,
				events: []gh.IssueEvent{
					sweepLabelEvent("me", sweepNow.Add(-3599*time.Second)),
				},
			},
			{
				name:     "non-labeled event is ignored",
				headDate: headOld,
				events: []gh.IssueEvent{
					{
						Event:     "unlabeled",
						Label:     gh.Label{Name: "review-ready"},
						Actor:     gh.User{Login: "me"},
						CreatedAt: sweepNow.Add(-20 * time.Minute).UTC().Format(time.RFC3339),
					},
				},
				eligible: true,
			},
			{
				name:     "label event for another label is ignored",
				headDate: headOld,
				events: []gh.IssueEvent{
					{
						Event:     "labeled",
						Label:     gh.Label{Name: "documentation"},
						Actor:     gh.User{Login: "me"},
						CreatedAt: sweepNow.Add(-20 * time.Minute).UTC().Format(time.RFC3339),
					},
				},
				eligible: true,
			},
			{
				name:     "non-matching event before a recent label event",
				headDate: headOld,
				events: []gh.IssueEvent{
					sweepLabelEvent("someone", sweepNow.Add(-20*time.Minute)),
					sweepLabelEvent("me", sweepNow.Add(-10*time.Minute)),
				},
			},
		}
		for _, testCase := range cases {
			h := newSweepHarness(t)
			h.addPR(sweepPRFixture{number: 42, head: "head42", headDate: testCase.headDate})
			h.setEvents(testCase.events...)
			h.setComments(testCase.comments...)

			status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

			if status != 0 {
				t.Fatalf("%s: status = %d; stderr: %s", testCase.name, status, h.stderr.String())
			}
			if testCase.eligible {
				if !strings.Contains(h.stdout.String(), "PR #42: labelled review-ready") {
					t.Errorf("%s: stdout = %q, want eligible", testCase.name, h.stdout.String())
				}
			} else if h.stdout.String() != sweepNothingTimestamped {
				t.Errorf("%s: stdout = %q, want nothing", testCase.name, h.stdout.String())
			}
		}
	})
}

func TestRequestCoderabbitReviewFileFilters(t *testing.T) {
	t.Run("classifies filenames and previous filenames", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.fake.files[42] = []gh.ChangedFile{
			{Filename: "docs/new.md", PreviousFilename: "docs/old.md"},
			{Filename: "internal/sweep.go"},
		}
		h.classifier = func(_ context.Context, paths []string) (bool, error) {
			want := []string{"docs/new.md", "docs/old.md", "internal/sweep.go"}
			if len(paths) != len(want) {
				t.Errorf("classifier paths = %v, want %v", paths, want)
			} else {
				for index := range want {
					if paths[index] != want[index] {
						t.Errorf("classifier paths = %v, want %v", paths, want)
					}
				}
			}
			return true, nil
		}

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		if len(h.classifierPaths) != 1 {
			t.Errorf("classifier calls = %d, want 1", len(h.classifierPaths))
		}
		h.assertWrites("pr edit 42 --add-label review-ready")
	})

	t.Run("refuses an incomplete changed-file list", func(t *testing.T) {
		h := newSweepHarness(t)
		claimed := 2
		h.addPR(sweepPRFixture{
			number: 42, head: "head42", files: []string{"internal/a.go"}, changedFiles: &claimed,
		})

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(h.stderr.String(), "GitHub listed 1 of 2 changed files for PR #42") {
			t.Errorf("stderr = %q, want the incomplete list refusal", h.stderr.String())
		}
		h.assertNoWrites()
	})

	t.Run("refuses a full open list", func(t *testing.T) {
		h := newSweepHarness(t)
		prs := make([]map[string]any, 1000)
		for index := range prs {
			prs[index] = map[string]any{
				"number": index + 1, "isDraft": false, "headRefOid": "head",
				"baseRefName": "main", "author": map[string]any{"login": "me"},
				"labels": []any{}, "changedFiles": 1,
			}
		}
		data, err := json.Marshal(prs)
		if err != nil {
			t.Fatalf("marshal PRs: %v", err)
		}
		h.fake.listOverride = string(data)

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(h.stderr.String(), "1000") {
			t.Errorf("stderr = %q, want the discovery limit", h.stderr.String())
		}
		h.assertNoWrites()
	})

	t.Run("accepts a list just under the discovery limit", func(t *testing.T) {
		h := newSweepHarness(t)
		prs := make([]map[string]any, 999)
		for index := range prs {
			prs[index] = map[string]any{
				"number": index + 1, "isDraft": true, "headRefOid": "head",
				"baseRefName": "main", "author": map[string]any{"login": "me"},
				"labels": []any{}, "changedFiles": 1,
			}
		}
		data, err := json.Marshal(prs)
		if err != nil {
			t.Fatalf("marshal PRs: %v", err)
		}
		h.fake.listOverride = string(data)

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 || h.stdout.String() != sweepNothingTimestamped {
			t.Fatalf("status = %d stdout = %q, want 0 and the nothing line", status, h.stdout.String())
		}
		h.assertNoWrites()
	})
}

func TestRequestCoderabbitReviewListStackMember(t *testing.T) {
	h := newSweepHarness(t)
	old := sweepNow.Add(-30 * time.Minute)
	h.addPR(sweepPRFixture{number: 1, head: "head1", branch: "lower", headDate: old})
	h.setReviews(1, sweepReview("coderabbitai[bot]", "findings", "COMMENTED", "head1"))
	h.addPR(sweepPRFixture{number: 2, head: "head2", branch: "upper", base: "lower", headDate: old})

	status := h.run(RequestReviewOptions{List: true, SettleWindow: 900 * time.Second})

	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
	}
	want := "12:00:00 PR #2: would label review-ready" +
		" (score 5: stack -2, functional +4, semantic +3, diff +0)\n"
	if h.stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", h.stdout.String(), want)
	}
	h.assertNoWrites()
}

func TestRequestCoderabbitReviewOrderingAndOutput(t *testing.T) {
	t.Run("labels an unlabelled eligible PR", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		if !strings.Contains(h.stdout.String(), "PR #42: labelled review-ready") {
			t.Errorf("stdout = %q, want the labelled line", h.stdout.String())
		}
		h.assertWrites("pr edit 42 --add-label review-ready")
	})

	t.Run("comments on a labelled eligible PR", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42", labels: []string{"review-ready"}})

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		if !strings.Contains(h.stdout.String(), "PR #42: commented @coderabbitai review") {
			t.Errorf("stdout = %q, want the commented line", h.stdout.String())
		}
		h.assertWrites("pr comment 42 --body @coderabbitai review")
	})

	t.Run("selection tie-breakers prefer labelled, then oldest head, then lowest number", func(t *testing.T) {
		cases := []struct {
			name  string
			prs   []sweepPRFixture
			want  string
			check string
		}{
			{
				name: "labelled beats older unlabelled",
				prs: []sweepPRFixture{
					{number: 3, head: "head3", headDate: sweepNow.Add(-40 * time.Minute)},
					{
						number: 5, head: "head5", labels: []string{"review-ready"},
						headDate: sweepNow.Add(-20 * time.Minute),
					},
				},
				want:  "pr comment 5 --body @coderabbitai review",
				check: "PR #5: commented",
			},
			{
				name: "oldest head wins among unlabelled",
				prs: []sweepPRFixture{
					{number: 8, head: "head8", headDate: sweepNow.Add(-20 * time.Minute)},
					{number: 4, head: "head4", headDate: sweepNow.Add(-40 * time.Minute)},
				},
				want:  "pr edit 4 --add-label review-ready",
				check: "PR #4: labelled",
			},
			{
				name: "lowest number breaks a head tie",
				prs: []sweepPRFixture{
					{number: 9, head: "head9", headDate: sweepNow.Add(-40 * time.Minute)},
					{number: 4, head: "head4", headDate: sweepNow.Add(-40 * time.Minute)},
				},
				want:  "pr edit 4 --add-label review-ready",
				check: "PR #4: labelled",
			},
			{
				name: "oldest head wins even with a higher number",
				prs: []sweepPRFixture{
					{number: 3, head: "head3", headDate: sweepNow.Add(-20 * time.Minute)},
					{number: 8, head: "head8", headDate: sweepNow.Add(-40 * time.Minute)},
				},
				want:  "pr edit 8 --add-label review-ready",
				check: "PR #8: labelled",
			},
			{
				name: "labelled listed first stays ahead of older unlabelled",
				prs: []sweepPRFixture{
					{
						number: 5, head: "head5", labels: []string{"review-ready"},
						headDate: sweepNow.Add(-20 * time.Minute),
					},
					{number: 3, head: "head3", headDate: sweepNow.Add(-40 * time.Minute)},
				},
				want:  "pr comment 5 --body @coderabbitai review",
				check: "PR #5: commented",
			},
		}
		for _, testCase := range cases {
			h := newSweepHarness(t)
			for _, pullRequest := range testCase.prs {
				h.addPR(pullRequest)
			}

			status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

			if status != 0 {
				t.Fatalf("%s: status = %d; stderr: %s", testCase.name, status, h.stderr.String())
			}
			if !strings.Contains(h.stdout.String(), testCase.check) {
				t.Errorf("%s: stdout = %q, want %q", testCase.name, h.stdout.String(), testCase.check)
			}
			h.assertWrites(testCase.want)
		}
	})

	t.Run("dry-run previews the action without writing", func(t *testing.T) {
		for _, testCase := range []struct {
			name   string
			labels []string
			want   string
		}{
			{name: "label", want: "PR #42: would label review-ready"},
			{
				name: "comment", labels: []string{"review-ready"},
				want: "PR #42: would comment @coderabbitai review",
			},
		} {
			h := newSweepHarness(t)
			h.addPR(sweepPRFixture{number: 42, head: "head42", labels: testCase.labels})

			status := h.run(RequestReviewOptions{DryRun: true, SettleWindow: 900 * time.Second})

			if status != 0 {
				t.Fatalf("%s: status = %d", testCase.name, status)
			}
			if !strings.Contains(h.stdout.String(), testCase.want) {
				t.Errorf("%s: stdout = %q, want %q", testCase.name, h.stdout.String(), testCase.want)
			}
			h.assertNoWrites()
		}
	})

	t.Run("list prints every eligible PR in order without allowance or writes", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 3, head: "head3", headDate: sweepNow.Add(-40 * time.Minute)})
		h.addPR(sweepPRFixture{number: 2, head: "head2", headDate: sweepNow.Add(-40 * time.Minute)})
		h.addPR(sweepPRFixture{
			number: 5, head: "head5", labels: []string{"review-ready"},
			headDate: sweepNow.Add(-20 * time.Minute),
		})
		h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
			pattern: "issues/comments?",
			err:     errors.New("allowance must not run for --list"),
		})

		status := h.run(RequestReviewOptions{List: true, SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		want := "12:00:00 PR #5: would comment @coderabbitai review" +
			" (score 7: stack 0, functional +4, semantic +3, diff +0)\n" +
			"12:00:00 PR #2: would label review-ready" +
			" (score 7: stack 0, functional +4, semantic +3, diff +0)\n" +
			"12:00:00 PR #3: would label review-ready" +
			" (score 7: stack 0, functional +4, semantic +3, diff +0)\n"
		if h.stdout.String() != want {
			t.Fatalf("stdout = %q, want %q", h.stdout.String(), want)
		}
		if len(h.sleeper.delays) != 0 {
			t.Errorf("sleeps = %v, want none", h.sleeper.delays)
		}
		h.assertNoWrites()
	})

	t.Run("head moved before trigger writes nothing", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.fake.headReads[42] = "newhead"

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if !strings.Contains(
			h.stdout.String(),
			"12:00:00 nothing: PR #42 head moved before trigger",
		) {
			t.Errorf("stdout = %q, want the head-moved line", h.stdout.String())
		}
		h.assertNoWrites()
	})

	t.Run("PR queued between evaluation and trigger writes nothing", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		landingReads := 0
		h.fake.onCall = func(args []string) {
			if len(args) > 2 && args[0] == "api" && args[1] == "graphql" {
				landingReads++
				if landingReads == 2 {
					h.fake.queued[42] = true
				}
			}
		}

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		if landingReads != 2 {
			t.Errorf("landing reads = %d, want 2", landingReads)
		}
		if !strings.Contains(
			h.stdout.String(),
			"12:00:00 nothing: PR #42 is already landing or not open",
		) {
			t.Errorf("stdout = %q, want the already-landing line", h.stdout.String())
		}
		h.assertNoWrites()
	})

	t.Run("landing-state read failure before trigger exits 1 without writes", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		landingReads := 0
		h.fake.onCall = func(args []string) {
			if len(args) > 2 && args[0] == "api" && args[1] == "graphql" {
				landingReads++
				if landingReads == 2 {
					h.fake.graphQLRaw = `{"errors":[{"message":"boom"}]}`
				}
			}
		}

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1; stdout: %s", status, h.stdout.String())
		}
		if !strings.Contains(h.stderr.String(), "could not read landing state of PR #42: boom") {
			t.Errorf("stderr = %q, want the landing-state failure", h.stderr.String())
		}
		h.assertNoWrites()
	})
}

func TestRequestCoderabbitReviewNotOpenBeforeTrigger(t *testing.T) {
	for _, state := range []string{"MERGED", "CLOSED"} {
		t.Run("PR becomes "+state+" between evaluation and trigger writes nothing", func(t *testing.T) {
			h := newSweepHarness(t)
			h.addPR(sweepPRFixture{number: 42, head: "head42"})
			landingReads := 0
			h.fake.onCall = func(args []string) {
				if len(args) > 2 && args[0] == "api" && args[1] == "graphql" {
					landingReads++
					if landingReads == 2 {
						h.fake.states[42] = state
					}
				}
			}

			status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
			}
			if landingReads != 2 {
				t.Errorf("landing reads = %d, want 2", landingReads)
			}
			if !strings.Contains(
				h.stdout.String(),
				"12:00:00 nothing: PR #42 is already landing or not open",
			) {
				t.Errorf("stdout = %q, want the not-open line", h.stdout.String())
			}
			h.assertNoWrites()
		})
	}
}

func TestRequestCoderabbitReviewReadAndWriteFailures(t *testing.T) {
	t.Run("read failures propagate their first stderr line", func(t *testing.T) {
		cases := []struct {
			name       string
			pattern    string
			want       string
			fixture    sweepPRFixture
			extraSetup func(*sweepHarness)
		}{
			{
				name:    "open PR list",
				pattern: "pr list --state open",
				want:    "could not list open PRs: HTTP 502",
				fixture: sweepPRFixture{number: 42, head: "head42"},
			},
			{
				name:    "head commit",
				pattern: "/commits/head42",
				want:    "could not read PR #42 head commit head42: HTTP 502",
				fixture: sweepPRFixture{number: 42, head: "head42"},
			},
			{
				name:    "reviews",
				pattern: "/pulls/42/reviews",
				want:    "could not read PR #42 reviews: HTTP 502",
				fixture: sweepPRFixture{number: 42, head: "head42"},
			},
			{
				name:    "comments",
				pattern: "/issues/42/comments",
				want:    "could not read PR #42 comments: HTTP 502",
				fixture: sweepPRFixture{number: 42, head: "head42"},
			},
			{
				name:    "checks",
				pattern: "--json statusCheckRollup",
				want:    "could not read PR #42 checks: HTTP 502",
				fixture: sweepPRFixture{number: 42, head: "head42"},
			},
			{
				name:    "events",
				pattern: "/issues/42/events",
				want:    "could not read PR #42 events: HTTP 502",
				fixture: sweepPRFixture{number: 42, head: "head42"},
			},
			{
				name:    "changed files",
				pattern: "/pulls/42/files",
				want:    "could not read PR #42 changed files: HTTP 502",
				fixture: sweepPRFixture{number: 42, head: "head42"},
			},
			{
				name:    "head re-read",
				pattern: "pr view 42 --json headRefOid",
				want:    "could not re-read PR #42 head: HTTP 502",
				fixture: sweepPRFixture{number: 42, head: "head42"},
			},
		}
		for _, testCase := range cases {
			h := newSweepHarness(t)
			h.addPR(testCase.fixture)
			if testCase.extraSetup != nil {
				testCase.extraSetup(h)
			}
			h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
				pattern: testCase.pattern,
				err:     &proc.Error{Stderr: "HTTP 502: Bad Gateway\nsecond line\n", ExitCode: 1},
			})

			status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

			if status != 1 {
				t.Fatalf("%s: status = %d, want 1", testCase.name, status)
			}
			if !strings.Contains(h.stderr.String(), testCase.want) {
				t.Errorf("%s: stderr = %q, want %q", testCase.name, h.stderr.String(), testCase.want)
			}
			h.assertNoWrites()
		}
	})

	t.Run("classifier failure exits 1", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.classifier = func(context.Context, []string) (bool, error) {
			return false, errors.New("boom")
		}

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(h.stderr.String(), "could not classify PR #42: boom") {
			t.Errorf("stderr = %q, want the classifier failure", h.stderr.String())
		}
		h.assertNoWrites()
	})

	t.Run("posting the label fails", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.fake.postError = &proc.Error{Stderr: "HTTP 422: Validation Failed\n", ExitCode: 1}

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(h.stderr.String(), "could not label PR #42 review-ready: HTTP 422: Validation Failed") {
			t.Errorf("stderr = %q, want the label failure", h.stderr.String())
		}
	})

	t.Run("posting the comment fails", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42", labels: []string{"review-ready"}})
		h.fake.postError = &proc.Error{Stderr: "HTTP 500: Internal Server Error\n", ExitCode: 1}

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(h.stderr.String(), "could not comment on PR #42: HTTP 500: Internal Server Error") {
			t.Errorf("stderr = %q, want the comment failure", h.stderr.String())
		}
	})
}

func TestRequestCoderabbitReviewAccountAndEmptyLogin(t *testing.T) {
	t.Run("login with trailing CRLF is trimmed", func(t *testing.T) {
		h := newSweepHarness(t)
		h.fake.login = "me\r\n"
		h.addPR(sweepPRFixture{number: 42, head: "head42"})

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		h.assertWrites("pr edit 42 --add-label review-ready")
	})

	t.Run("empty login fails", func(t *testing.T) {
		h := newSweepHarness(t)
		h.fake.login = ""

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(h.stderr.String(), "gh account login is empty") {
			t.Errorf("stderr = %q, want the empty login refusal", h.stderr.String())
		}
	})

	t.Run("account read failure fails", func(t *testing.T) {
		h := newSweepHarness(t)
		h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
			pattern: "api user",
			err:     &proc.Error{Stderr: "HTTP 401: Bad credentials\n", ExitCode: 1},
		})

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(h.stderr.String(), "could not read gh account: HTTP 401: Bad credentials") {
			t.Errorf("stderr = %q, want the account failure", h.stderr.String())
		}
	})
}

func TestRequestCoderabbitReviewDefaultClassifier(t *testing.T) {
	t.Run("classifies in-process with the default classifier", func(t *testing.T) {
		clock := &sweepFakeClock{now: sweepNow}
		sleeper := &sweepFakeSleeper{clock: clock}
		fake := newSweepFake()
		h := &sweepHarness{t: t, clock: clock, sleeper: sleeper, fake: fake}
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		var stdout, stderr bytes.Buffer
		status := RequestReview(
			context.Background(),
			RequestReviewOptions{SettleWindow: 900 * time.Second},
			Deps{GH: fake, Clock: clock, Sleeper: sleeper, Classifier: nil},
			&stdout,
			&stderr,
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stdout: %s; stderr: %s", status, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), "PR #42: labelled review-ready") {
			t.Errorf("stdout = %q, want the CodeRabbit label write", stdout.String())
		}
	})

	t.Run("docs-only pull requests are trivial via the default classifier", func(t *testing.T) {
		clock := &sweepFakeClock{now: sweepNow}
		sleeper := &sweepFakeSleeper{clock: clock}
		fake := newSweepFake()
		h := &sweepHarness{t: t, clock: clock, sleeper: sleeper, fake: fake}
		h.addPR(sweepPRFixture{number: 42, head: "head42", files: []string{"docs/guide.md"}})
		var stdout, stderr bytes.Buffer
		status := RequestReview(
			context.Background(),
			RequestReviewOptions{SettleWindow: 900 * time.Second},
			Deps{GH: fake, Clock: clock, Sleeper: sleeper, Classifier: nil},
			&stdout,
			&stderr,
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stdout: %s; stderr: %s", status, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), sweepNothingNoCandidate) {
			t.Errorf("stdout = %q, want the nothing line", stdout.String())
		}
	})
}

func TestRequestCoderabbitReviewNilContext(t *testing.T) {
	h := newSweepHarness(t)

	status := RequestReview(
		nil, //nolint:staticcheck // exercises the nil-context default
		RequestReviewOptions{SettleWindow: 900 * time.Second},
		Deps{
			GH:         h.fake,
			Clock:      h.clock,
			Sleeper:    h.sleeper,
			Classifier: func(context.Context, []string) (bool, error) { return true, nil },
		},
		&h.stdout,
		&h.stderr,
	)

	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
	}
	if h.stdout.String() != sweepNothingTimestamped {
		t.Errorf("stdout = %q, want the nothing line", h.stdout.String())
	}
}

func TestRequestCoderabbitReviewAllowanceCancellation(t *testing.T) {
	t.Run("cancelled before waiting for allowance exits 1", func(t *testing.T) {
		h := newSweepHarness(t)
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		h.fake.onCall = func(args []string) {
			if len(args) == 2 && args[0] == "api" && args[1] == "user" {
				calls++
				if calls == 1 {
					cancel()
				}
			}
		}

		status := RequestReview(
			ctx,
			RequestReviewOptions{SettleWindow: 900 * time.Second},
			Deps{
				GH:         h.fake,
				Clock:      h.clock,
				Sleeper:    h.sleeper,
				Classifier: func(context.Context, []string) (bool, error) { return true, nil },
			},
			&h.stdout,
			&h.stderr,
		)

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if recorded := h.fake.recordedCalls(); len(recorded) != 1 {
			t.Errorf("calls = %v, want only the account read", recorded)
		}
		if h.stderr.Len() != 0 {
			t.Errorf("stderr = %q, want no failure diagnostic on cancellation", h.stderr.String())
		}
	})

	t.Run("cancelled during allowance check exits 1", func(t *testing.T) {
		h := newSweepHarness(t)
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		h.fake.onCall = func(args []string) {
			if len(args) == 2 && args[0] == "api" && args[1] == "user" {
				calls++
				if calls == 2 {
					cancel()
				}
			}
		}

		status := RequestReview(
			ctx,
			RequestReviewOptions{SettleWindow: 900 * time.Second},
			Deps{
				GH:         h.fake,
				Clock:      h.clock,
				Sleeper:    h.sleeper,
				Classifier: func(context.Context, []string) (bool, error) { return true, nil },
			},
			&h.stdout,
			&h.stderr,
		)

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if h.stderr.Len() != 0 {
			t.Errorf("stderr = %q, want no failure diagnostic on cancellation", h.stderr.String())
		}
	})
}

func TestRequestCoderabbitReviewCancellationBetweenCandidates(t *testing.T) {
	h := newSweepHarness(t)
	h.addPR(sweepPRFixture{number: 42, head: "head42"})
	ctx, cancel := context.WithCancel(context.Background())
	h.fake.onCall = func(args []string) {
		if len(args) > 1 && args[0] == "pr" && args[1] == "list" {
			cancel()
		}
	}

	status := RequestReview(
		ctx,
		RequestReviewOptions{SettleWindow: 900 * time.Second},
		Deps{
			GH:         h.fake,
			Clock:      h.clock,
			Sleeper:    h.sleeper,
			Classifier: func(context.Context, []string) (bool, error) { return true, nil },
		},
		&h.stdout,
		&h.stderr,
	)

	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if h.stderr.Len() != 0 {
		t.Errorf("stderr = %q, want no failure diagnostic on cancellation", h.stderr.String())
	}
}

func TestEvaluateCandidatesCancelledBeforeStarting(t *testing.T) {
	h := newSweepHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	run := h.directRun()
	run.ctx = ctx

	if code := run.evaluateCandidates(); code != 1 {
		t.Fatalf("evaluateCandidates = %d, want 1", code)
	}
	if calls := h.fake.recordedCalls(); len(calls) != 0 {
		t.Fatalf("calls = %v, want none", calls)
	}
}

func TestRequestCoderabbitReviewCancellationStopsQueuedCandidates(t *testing.T) {
	h := newSweepHarness(t)
	for number := 1; number <= 5; number++ {
		h.addPR(sweepPRFixture{
			number: number,
			head:   fmt.Sprintf("head%d", number),
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan int, 4)
	release := make(chan struct{})
	h.fake.onCall = func(args []string) {
		if len(args) < 2 || args[0] != "api" || args[1] != "graphql" {
			return
		}
		number := 0
		for _, arg := range args {
			if value, found := strings.CutPrefix(arg, "n="); found {
				if _, err := fmt.Sscanf(value, "%d", &number); err != nil {
					return
				}
			}
		}
		if number < 1 || number > 4 {
			return
		}
		started <- number
		<-release
	}
	done := make(chan int, 1)
	go func() {
		done <- RequestReview(
			ctx,
			RequestReviewOptions{SettleWindow: 900 * time.Second},
			Deps{
				GH:         h.fake,
				Clock:      h.clock,
				Sleeper:    h.sleeper,
				Classifier: func(context.Context, []string) (bool, error) { return true, nil },
			},
			&h.stdout,
			&h.stderr,
		)
	}()
	for range 4 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("four candidate evaluations did not start")
		}
	}
	cancel()
	close(release)
	var status int
	select {
	case status = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RequestReview did not return after cancellation")
	}

	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	for _, call := range h.fake.recordedCalls() {
		if strings.Contains(call, "n=5") ||
			strings.Contains(call, "head5") ||
			strings.Contains(call, "/pulls/5") {
			t.Fatalf("fifth candidate was read after cancellation: %q", call)
		}
	}
}

func TestRequestCoderabbitReviewDecodeFailures(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*sweepHarness)
		want  string
	}{
		{
			name: "head commit payload",
			setup: func(h *sweepHarness) {
				h.fake.commitRaw["head42"] = "not-json"
			},
			want: "could not parse PR #42 head commit head42:",
		},
		{
			name: "head commit without timestamp",
			setup: func(h *sweepHarness) {
				h.fake.commitRaw["head42"] = "{}"
			},
			want: "PR #42 head commit head42 has no timestamp",
		},
		{
			name: "head commit invalid timestamp",
			setup: func(h *sweepHarness) {
				h.fake.commitRaw["head42"] = `{"commit":{"committer":{"date":"not-a-time"}}}`
			},
			want: "could not parse PR #42 head commit head42:",
		},
		{
			name: "open pull request list",
			setup: func(h *sweepHarness) {
				h.fake.listOverride = "not-json"
			},
			want: "could not parse open PR list:",
		},
		{
			name: "checks payload",
			setup: func(h *sweepHarness) {
				h.fake.checksRaw[42] = "not-json"
			},
			want: "could not parse PR #42 checks:",
		},
		{
			name: "selected head payload",
			setup: func(h *sweepHarness) {
				h.fake.headRaw[42] = "not-json"
			},
			want: "could not parse PR #42 head:",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			h := newSweepHarness(t)
			h.addPR(sweepPRFixture{number: 42, head: "head42"})
			testCase.setup(h)

			status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

			if status != 1 {
				t.Fatalf("status = %d, want 1", status)
			}
			if !strings.Contains(h.stderr.String(), testCase.want) {
				t.Errorf("stderr = %q, want %q", h.stderr.String(), testCase.want)
			}
			h.assertNoWrites()
		})
	}
}

func TestRequestCoderabbitReviewEvaluatesCandidatesConcurrently(t *testing.T) {
	h := newSweepHarness(t)
	h.addPR(sweepPRFixture{number: 1, head: "head1"})
	h.addPR(sweepPRFixture{number: 2, head: "head2"})
	var arrived atomic.Int32
	both := make(chan struct{})
	var timedOut atomic.Bool
	h.fake.onCall = func(args []string) {
		if len(args) < 2 || args[0] != "api" || args[1] != "graphql" {
			return
		}
		number := 0
		for _, arg := range args {
			if value, found := strings.CutPrefix(arg, "n="); found {
				if _, err := fmt.Sscanf(value, "%d", &number); err != nil {
					return
				}
			}
		}
		if number != 1 && number != 2 {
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

	status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
	}
	if timedOut.Load() {
		t.Fatal("candidate evaluations did not overlap")
	}
}

func TestRequestCoderabbitReviewBoundsConcurrentEvaluations(t *testing.T) {
	h := newSweepHarness(t)
	for number := 1; number <= 8; number++ {
		h.addPR(sweepPRFixture{
			number: number,
			head:   fmt.Sprintf("head%d", number),
		})
	}
	var active, peak atomic.Int32
	h.fake.onCall = func(args []string) {
		if len(args) < 2 || args[0] != "api" || args[1] != "graphql" {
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

	status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
	}
	if peak.Load() < 2 {
		t.Fatalf("peak concurrent evaluations = %d, want overlap", peak.Load())
	}
	if peak.Load() > 4 {
		t.Fatalf("peak concurrent evaluations = %d, want at most 4", peak.Load())
	}
}

func TestSpentAllowanceMalformedResetLine(t *testing.T) {
	cases := []struct {
		name string
		line string
		want string
	}{
		{
			name: "missing reset time",
			line: "coderabbit-allowance: no reset time\n",
			want: "could not parse CodeRabbit allowance reset time: coderabbit-allowance: no reset time",
		},
		{
			name: "unparseable reset time",
			line: "coderabbit-allowance: spent until not-a-time (https://example.test) - note\n",
			want: "could not parse CodeRabbit allowance reset time:",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			h := newSweepHarness(t)
			run := &sweepRun{
				ctx:     context.Background(),
				options: RequestReviewOptions{},
				deps:    Deps{Clock: h.clock, Sleeper: h.sleeper},
				stdout:  &h.stdout,
				stderr:  &h.stderr,
			}

			outcome, code := run.spentAllowance(testCase.line)

			if outcome != sweepAllowanceWait || code != 1 {
				t.Fatalf("outcome/code = %d/%d, want %d/1", outcome, code, sweepAllowanceWait)
			}
			if !strings.Contains(h.stderr.String(), testCase.want) {
				t.Errorf("stderr = %q, want %q", h.stderr.String(), testCase.want)
			}
		})
	}
}

func TestRequestCoderabbitReviewMalformedActivityTimestamps(t *testing.T) {
	t.Run("comment timestamp", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.setComments(gh.IssueComment{
			User:      gh.User{Login: "me"},
			Body:      "@coderabbitai review",
			CreatedAt: "not-a-time",
		})

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(h.stderr.String(), "could not inspect PR #42 activity") {
			t.Errorf("stderr = %q, want the activity failure", h.stderr.String())
		}
		h.assertNoWrites()
	})

	t.Run("event timestamp", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.setEvents(gh.IssueEvent{
			Event:     "labeled",
			Label:     gh.Label{Name: "review-ready"},
			Actor:     gh.User{Login: "me"},
			CreatedAt: "not-a-time",
		})

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(h.stderr.String(), "could not inspect PR #42 activity") {
			t.Errorf("stderr = %q, want the activity failure", h.stderr.String())
		}
		h.assertNoWrites()
	})
}

func TestRequestCoderabbitReviewPlainCommandError(t *testing.T) {
	h := newSweepHarness(t)
	h.addPR(sweepPRFixture{number: 42, head: "head42"})
	h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
		pattern: "/commits/head42",
		err:     errors.New("plain failure"),
	})

	status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if !strings.Contains(
		h.stderr.String(),
		"could not read PR #42 head commit head42: plain failure",
	) {
		t.Errorf("stderr = %q, want the plain error text", h.stderr.String())
	}
	h.assertNoWrites()
}

func TestParseSpentUntilText(t *testing.T) {
	cases := []struct {
		name string
		line string
		want string
		ok   bool
	}{
		{
			name: "valid reset time",
			line: "coderabbit-allowance: spent until 2026-12-20T13:00:00Z (https://example.test) - note",
			want: "2026-12-20T13:00:00Z",
			ok:   true,
		},
		{
			name: "empty reset time",
			line: "coderabbit-allowance: spent until  (https://example.test) - note",
		},
		{
			name: "missing marker",
			line: "coderabbit-allowance: no reset time",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, ok := parseSpentUntilText(testCase.line)
			if got != testCase.want || ok != testCase.ok {
				t.Fatalf(
					"parseSpentUntilText(%q) = %q/%v, want %q/%v",
					testCase.line,
					got,
					ok,
					testCase.want,
					testCase.ok,
				)
			}
		})
	}
}

func TestSpentAllowanceWaitBehavior(t *testing.T) {
	t.Run("waits until a future reset time", func(t *testing.T) {
		clock := &sweepFakeClock{now: sweepNow}
		sleeper := &sweepFakeSleeper{clock: clock}
		var stdout, stderr bytes.Buffer
		run := &sweepRun{
			ctx:     context.Background(),
			options: RequestReviewOptions{},
			deps:    Deps{Clock: clock, Sleeper: sleeper},
			stdout:  &stdout,
			stderr:  &stderr,
		}
		until := sweepNow.Add(5 * time.Minute).UTC().Format(time.RFC3339)
		line := fmt.Sprintf("coderabbit-allowance: spent until %s (https://example.test) - note", until)

		outcome, code := run.spentAllowance(line)

		if outcome != sweepAllowanceWait || code != 0 {
			t.Fatalf("outcome/code = %d/%d, want %d/0", outcome, code, sweepAllowanceWait)
		}
		if len(sleeper.delays) != 1 || sleeper.delays[0] != 5*time.Minute {
			t.Errorf("sleeps = %v, want [5m]", sleeper.delays)
		}
		if !strings.Contains(stdout.String(), "12:00:00 waiting until "+until) {
			t.Errorf("stdout = %q, want the waiting line", stdout.String())
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("does not wait when the reset time equals now", func(t *testing.T) {
		clock := &sweepFakeClock{now: sweepNow}
		sleeper := &sweepFakeSleeper{clock: clock}
		var stdout, stderr bytes.Buffer
		run := &sweepRun{
			ctx:     context.Background(),
			options: RequestReviewOptions{},
			deps:    Deps{Clock: clock, Sleeper: sleeper},
			stdout:  &stdout,
			stderr:  &stderr,
		}
		until := sweepNow.UTC().Format(time.RFC3339)
		line := fmt.Sprintf("coderabbit-allowance: spent until %s (https://example.test) - note", until)

		outcome, code := run.spentAllowance(line)

		if outcome != sweepAllowanceWait || code != 0 {
			t.Fatalf("outcome/code = %d/%d, want %d/0", outcome, code, sweepAllowanceWait)
		}
		if len(sleeper.delays) != 0 {
			t.Errorf("sleeps = %v, want none", sleeper.delays)
		}
		if stdout.Len() != 0 {
			t.Errorf("stdout = %q, want empty", stdout.String())
		}
	})

	t.Run("sleep failure returns a wait with exit status 1", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		clock := &sweepFakeClock{now: sweepNow}
		sleeper := &sweepFakeSleeper{clock: clock}
		var stdout, stderr bytes.Buffer
		run := &sweepRun{
			ctx:     ctx,
			options: RequestReviewOptions{},
			deps:    Deps{Clock: clock, Sleeper: sleeper},
			stdout:  &stdout,
			stderr:  &stderr,
		}
		until := sweepNow.Add(5 * time.Minute).UTC().Format(time.RFC3339)
		line := fmt.Sprintf("coderabbit-allowance: spent until %s (https://example.test) - note", until)

		outcome, code := run.spentAllowance(line)

		if outcome != sweepAllowanceWait || code != 1 {
			t.Fatalf("outcome/code = %d/%d, want %d/1", outcome, code, sweepAllowanceWait)
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want empty", stderr.String())
		}
	})
}

func TestCheckAllowanceOutcomes(t *testing.T) {
	t.Run("error status reports a wait outcome", func(t *testing.T) {
		runner := gh.RunnerFunc(func(context.Context, ...string) (string, error) {
			return "", errors.New("gh down")
		})
		var stdout, stderr bytes.Buffer
		run := &sweepRun{
			ctx:    context.Background(),
			deps:   Deps{GH: runner},
			stdout: &stdout,
			stderr: &stderr,
		}

		outcome, code := run.checkAllowance()

		if outcome != sweepAllowanceWait || code != 1 {
			t.Fatalf("outcome/code = %d/%d, want %d/1", outcome, code, sweepAllowanceWait)
		}
		if !strings.Contains(stderr.String(), "cannot read the gh account") {
			t.Errorf("stderr = %q, want the account failure", stderr.String())
		}
	})

	t.Run("cancelled during the allowance check returns a wait without diagnostics", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			if len(args) == 2 && args[0] == "api" && args[1] == "user" {
				cancel()
				return `{"login":"me"}`, nil
			}
			return "[]", nil
		})
		var stdout, stderr bytes.Buffer
		run := &sweepRun{
			ctx:    ctx,
			deps:   Deps{GH: runner},
			stdout: &stdout,
			stderr: &stderr,
		}

		outcome, code := run.checkAllowance()

		if outcome != sweepAllowanceWait || code != 1 {
			t.Fatalf("outcome/code = %d/%d, want %d/1", outcome, code, sweepAllowanceWait)
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want no failure diagnostic on cancellation", stderr.String())
		}
	})
}

func TestWaitForAllowanceOutcomes(t *testing.T) {
	freeRunner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		if len(args) == 2 && args[0] == "api" && args[1] == "user" {
			return `{"login":"me"}`, nil
		}
		return "[]", nil
	})

	t.Run("free allowance returns true and status 0", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		run := &sweepRun{
			ctx:    context.Background(),
			deps:   Deps{GH: freeRunner},
			stdout: &stdout,
			stderr: &stderr,
		}

		free, code := run.waitForAllowance()

		if !free || code != 0 {
			t.Fatalf("free/code = %v/%d, want true/0", free, code)
		}
	})

	t.Run("cancelled before the first check returns without calling gh", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		calls := 0
		runner := gh.RunnerFunc(func(context.Context, ...string) (string, error) {
			calls++
			return "", errors.New("should not run")
		})
		var stdout, stderr bytes.Buffer
		run := &sweepRun{
			ctx:    ctx,
			deps:   Deps{GH: runner},
			stdout: &stdout,
			stderr: &stderr,
		}

		free, code := run.waitForAllowance()

		if free || code != 1 {
			t.Fatalf("free/code = %v/%d, want false/1", free, code)
		}
		if calls != 0 {
			t.Errorf("gh calls = %d, want none", calls)
		}
	})
}

func evaluateCandidateScore(t *testing.T, h *sweepHarness) sweepScore {
	t.Helper()
	run := h.directRun()
	if code := run.discoverCandidates(); code != 0 {
		t.Fatalf("discoverCandidates code = %d; stderr: %s", code, h.stderr.String())
	}
	for index := range run.candidates {
		if run.candidates[index].number != 42 {
			continue
		}
		eligible, code := run.evaluateCandidate(&run.candidates[index])
		if !eligible || code != 0 {
			t.Fatalf("evaluateCandidate(42) = %v/%d; stderr: %s", eligible, code, h.stderr.String())
		}
		return run.candidates[index].score
	}
	t.Fatal("candidate 42 was not discovered")
	return sweepScore{}
}

func sweepComparePayload(lines int, patch string) map[string]any {
	return map[string]any{
		"files": []any{map[string]any{
			"filename":  "internal/foo.go",
			"status":    "modified",
			"additions": lines,
			"deletions": 0,
			"patch":     patch,
		}},
	}
}

func TestRequestCoderabbitReviewPreferenceDiscoveryDepth(t *testing.T) {
	h := newSweepHarness(t)
	h.addPR(sweepPRFixture{number: 1, head: "h1", branch: "lower", base: "main", draft: true})
	h.addPR(sweepPRFixture{number: 2, head: "h2", branch: "middle", base: "lower", draft: true})
	h.addPR(sweepPRFixture{number: 3, head: "h3", branch: "upper", base: "middle"})
	h.addPR(sweepPRFixture{number: 4, head: "h4", branch: "orphanHead", base: "missing", draft: true})
	h.addPR(sweepPRFixture{number: 5, head: "h5", branch: "onOrphan", base: "orphanHead"})
	h.addPR(sweepPRFixture{number: 6, head: "h6", branch: "loopA", base: "loopB", draft: true})
	h.addPR(sweepPRFixture{number: 7, head: "h7", branch: "loopB", base: "loopA", draft: true})
	h.addPR(sweepPRFixture{number: 8, head: "h8", branch: "onLoop", base: "loopA"})
	run := h.directRun()
	if code := run.discoverCandidates(); code != 0 {
		t.Fatalf("discoverCandidates code = %d; stderr: %s", code, h.stderr.String())
	}
	want := map[int]int{3: 2, 5: 3, 8: 3}
	for _, candidate := range run.candidates {
		if depth, found := want[candidate.number]; found {
			if candidate.depth != depth {
				t.Errorf("candidate #%d depth = %d, want %d", candidate.number, candidate.depth, depth)
			}
			delete(want, candidate.number)
		}
	}
	if len(want) != 0 {
		t.Fatalf("discovered candidates missing expected numbers: %v", want)
	}
}

func TestRequestCoderabbitReviewPreferenceFunctional(t *testing.T) {
	classifier := func(_ context.Context, paths []string) (bool, error) {
		for _, path := range paths {
			if strings.HasSuffix(path, ".go") {
				return true, nil
			}
		}
		return false, nil
	}
	t.Run("tests plus docs are not functional", func(t *testing.T) {
		h := newSweepHarness(t)
		h.classifier = classifier
		h.addPR(sweepPRFixture{
			number: 42, head: "head42",
			files: []string{"internal/foo_test.go", "docs/guide.md"},
		})
		score := evaluateCandidateScore(t, h)
		if score.functional != 0 {
			t.Fatalf("functional score = %d, want 0", score.functional)
		}
	})

	t.Run("secondary classifier failure neutralizes functional", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{
			number: 42, head: "head42",
			files: []string{"internal/foo_test.go", "internal/foo.go"},
		})
		calls := 0
		h.classifier = func(context.Context, []string) (bool, error) {
			calls++
			if calls == 1 {
				return true, nil
			}
			return false, errors.New("boom")
		}
		run := h.directRun()
		if code := run.discoverCandidates(); code != 0 {
			t.Fatalf("discoverCandidates code = %d; stderr: %s", code, h.stderr.String())
		}
		if len(run.candidates) != 1 {
			t.Fatalf("candidates = %d, want 1", len(run.candidates))
		}
		eligible, code := run.evaluateCandidate(&run.candidates[0])
		if !eligible || code != 0 {
			t.Fatalf("evaluateCandidate = %v/%d, want true/0; stderr: %s", eligible, code, h.stderr.String())
		}
		if run.candidates[0].score.functional != 0 {
			t.Fatalf("functional score = %d, want 0", run.candidates[0].score.functional)
		}
	})

	t.Run("production code is functional", func(t *testing.T) {
		h := newSweepHarness(t)
		h.classifier = classifier
		h.addPR(sweepPRFixture{
			number: 42, head: "head42", files: []string{"internal/foo.go"},
		})
		score := evaluateCandidateScore(t, h)
		if score.functional != 4 {
			t.Fatalf("functional score = %d, want 4", score.functional)
		}
	})
}

func TestClassificationFunctionalEdgeCases(t *testing.T) {
	runClassification := func(
		t *testing.T,
		files []string,
		classifier func(context.Context, []string) (bool, error),
	) (bool, bool, int) {
		t.Helper()
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42", files: files})
		h.classifier = classifier
		run := h.directRun()
		return run.classification(&sweepCandidate{
			number:       42,
			head:         "head42",
			changedFiles: len(files),
		})
	}

	t.Run("all test paths stay non-functional even when the classifier accepts everything", func(t *testing.T) {
		hasCode, functional, code := runClassification(
			t,
			[]string{"internal/a_test.go"},
			func(context.Context, []string) (bool, error) { return true, nil },
		)
		if !hasCode || functional || code != 0 {
			t.Fatalf("classification = %v/%v/%d, want true/false/0", hasCode, functional, code)
		}
	})

	t.Run("mixed paths classify non-test paths as functional", func(t *testing.T) {
		hasCode, functional, code := runClassification(
			t,
			[]string{"internal/a_test.go", "internal/a.go"},
			func(_ context.Context, paths []string) (bool, error) {
				return strings.Contains(strings.Join(paths, ","), ".go"), nil
			},
		)
		if !hasCode || !functional || code != 0 {
			t.Fatalf("classification = %v/%v/%d, want true/true/0", hasCode, functional, code)
		}
	})

	t.Run("secondary classification error neutralizes functional", func(t *testing.T) {
		calls := 0
		hasCode, functional, code := runClassification(
			t,
			[]string{"internal/a_test.go", "internal/a.go"},
			func(context.Context, []string) (bool, error) {
				calls++
				if calls == 1 {
					return true, nil
				}
				return true, errors.New("boom")
			},
		)
		if !hasCode || functional || code != 0 {
			t.Fatalf("classification = %v/%v/%d, want true/false/0", hasCode, functional, code)
		}
	})

	t.Run("missing code skips secondary classification", func(t *testing.T) {
		calls := 0
		hasCode, functional, code := runClassification(
			t,
			[]string{"internal/a_test.go", "internal/a.go"},
			func(context.Context, []string) (bool, error) {
				calls++
				return calls > 1, nil
			},
		)
		if hasCode || functional || code != 0 {
			t.Fatalf("classification = %v/%v/%d, want false/false/0", hasCode, functional, code)
		}
		if calls != 1 {
			t.Fatalf("classifier calls = %d, want 1", calls)
		}
	})
}

func TestRequestCoderabbitReviewPreferenceSemanticAndDiff(t *testing.T) {
	review := gh.Review{
		User:        gh.User{Login: "coderabbitai[bot]"},
		Body:        "findings",
		State:       "COMMENTED",
		CommitID:    "old",
		SubmittedAt: sweepNow.Add(-time.Hour).Format(time.RFC3339),
	}

	t.Run("identical contribution is rebase-only", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "new", files: []string{"internal/foo.go"}})
		h.setReviews(42, review)
		h.setCompare("main", "old", sweepComparePayload(10, "same"))
		h.setCompare("main", "new", sweepComparePayload(10, "same"))

		score := evaluateCandidateScore(t, h)

		if score.semantic != -3 || score.diff != 0 {
			t.Fatalf("semantic/diff = %d/%d, want -3/0", score.semantic, score.diff)
		}
	})

	t.Run("changed contribution adds semantic and delta diff bucket", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "new", files: []string{"internal/foo.go"}})
		h.setReviews(42, review)
		h.setCompare(
			"main",
			"old",
			sweepComparePayload(10, "@@ -0,0 +1,10 @@\n"+strings.Repeat("+same\n", 10)),
		)
		h.setCompare(
			"main",
			"new",
			sweepComparePayload(7, "@@ -0,0 +1,7 @@\n"+strings.Repeat("+same\n", 7)),
		)

		score := evaluateCandidateScore(t, h)

		if score.semantic != 3 || score.diff != 1 {
			t.Fatalf("semantic/diff = %d/%d, want 3/1", score.semantic, score.diff)
		}
	})

	t.Run("unstacked base advanced still scores changes", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "new", files: []string{"internal/foo.go"}})
		h.setReviews(42, review)
		h.setCompare(
			"main",
			"old",
			sweepComparePayload(
				10,
				"@@ -0,0 +1,10 @@\n"+strings.Repeat("+same\n", 10),
			),
		)
		h.setCompare(
			"main",
			"new",
			sweepComparePayload(
				7,
				"@@ -0,0 +1,7 @@\n"+strings.Repeat("+same\n", 7),
			),
		)

		score := evaluateCandidateScore(t, h)

		want := sweepScore{stack: 0, functional: 4, semantic: 3, diff: 1}
		if score != want {
			t.Fatalf("score = %+v, want %+v", score, want)
		}
	})

	t.Run("unstacked base changed since review leaves semantic and diff neutral", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "new", files: []string{"internal/child.go"}})
		h.setReviews(42, review)
		h.setEvents(gh.IssueEvent{
			Event:     "base_ref_changed",
			CreatedAt: sweepNow.Add(-30 * time.Minute).Format(time.RFC3339),
		})
		// The child was reviewed while stacked on its parent. After the parent
		// was merged and the child retargeted to main, the historical compare
		// still carries the parent-only file while the current compare holds
		// only the child's change.
		h.setCompare("main", "old", map[string]any{
			"files": []any{map[string]any{
				"filename":  "internal/parent.go",
				"status":    "modified",
				"additions": 120,
				"deletions": 0,
				"patch":     "@@ -0,0 +1,120 @@\n+parent",
			}},
		})
		h.setCompare("main", "new", map[string]any{
			"files": []any{map[string]any{
				"filename":  "internal/child.go",
				"status":    "modified",
				"additions": 7,
				"deletions": 0,
				"patch":     "@@ -0,0 +1,7 @@\n+child",
			}},
		})

		score := evaluateCandidateScore(t, h)

		want := sweepScore{stack: 0, functional: 4, semantic: 0, diff: 0}
		if score != want {
			t.Fatalf("score = %+v, want %+v", score, want)
		}
		for _, call := range h.fake.recordedCalls() {
			if strings.Contains(call, "/compare/") {
				t.Fatalf("unexpected compare call for base-changed candidate: %s", call)
			}
		}
	})

	t.Run("automatic retarget after review leaves semantic and diff neutral", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "new", files: []string{"internal/child.go"}})
		h.setReviews(42, review)
		h.setTimeline(gh.IssueEvent{
			Event:     "automatic_base_change_succeeded",
			CreatedAt: sweepNow.Add(-30 * time.Minute).Format(time.RFC3339),
		})
		h.setCompare("main", "old", map[string]any{
			"files": []any{map[string]any{
				"filename":  "internal/parent.go",
				"status":    "modified",
				"additions": 120,
				"deletions": 0,
				"patch":     "@@ -0,0 +1,120 @@\n+parent",
			}},
		})
		h.setCompare("main", "new", map[string]any{
			"files": []any{map[string]any{
				"filename":  "internal/child.go",
				"status":    "modified",
				"additions": 7,
				"deletions": 0,
				"patch":     "@@ -0,0 +1,7 @@\n+child",
			}},
		})

		score := evaluateCandidateScore(t, h)

		want := sweepScore{stack: 0, functional: 4, semantic: 0, diff: 0}
		if score != want {
			t.Fatalf("score = %+v, want %+v", score, want)
		}
		for _, call := range h.fake.recordedCalls() {
			if strings.Contains(call, "/compare/") {
				t.Fatalf("unexpected compare call for base-changed candidate: %s", call)
			}
		}
	})

	t.Run("review after base change still scores summary-covered changes", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "new", files: []string{"internal/child.go"}})
		oldCommit := strings.Repeat("b", 40)
		reviewAt := sweepNow.Add(-30 * time.Minute)
		h.setReviews(42, gh.Review{
			User:        gh.User{Login: "coderabbitai[bot]"},
			Body:        "findings",
			State:       "COMMENTED",
			CommitID:    oldCommit,
			SubmittedAt: reviewAt.Format(time.RFC3339),
		})
		summary := sweepSummaryComment(
			"coderabbitai[bot]",
			sweepSummaryForCommit(oldCommit),
			sweepNow.Add(-120*time.Minute),
		)
		summary.UpdatedAt = sweepNow.Add(-10 * time.Minute).Format(time.RFC3339)
		h.setComments(summary)
		h.setEvents(gh.IssueEvent{
			Event:     "base_ref_changed",
			CreatedAt: sweepNow.Add(-60 * time.Minute).Format(time.RFC3339),
		})
		h.setCompare(
			"main",
			oldCommit,
			sweepComparePayload(10, "@@ -0,0 +1,10 @@\n"+strings.Repeat("+same\n", 10)),
		)
		h.setCompare(
			"main",
			"new",
			sweepComparePayload(7, "@@ -0,0 +1,7 @@\n"+strings.Repeat("+same\n", 7)),
		)

		score := evaluateCandidateScore(t, h)

		want := sweepScore{stack: 0, functional: 4, semantic: 3, diff: 1}
		if score != want {
			t.Fatalf("score = %+v, want %+v", score, want)
		}
	})

	t.Run("summary edited after base change still neutralizes since-review scores", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "new", files: []string{"internal/child.go"}})
		oldCommit := strings.Repeat("a", 40)
		summary := sweepSummaryComment(
			"coderabbitai[bot]",
			sweepSummaryForCommit(oldCommit),
			sweepNow.Add(-90*time.Minute),
		)
		summary.UpdatedAt = sweepNow.Add(-10 * time.Minute).Format(time.RFC3339)
		h.setComments(summary)
		h.setEvents(gh.IssueEvent{
			Event:     "base_ref_changed",
			CreatedAt: sweepNow.Add(-45 * time.Minute).Format(time.RFC3339),
		})
		h.setCompare("main", oldCommit, map[string]any{
			"files": []any{map[string]any{
				"filename":  "internal/parent.go",
				"status":    "modified",
				"additions": 120,
				"deletions": 0,
				"patch":     "@@ -0,0 +1,120 @@\n+parent",
			}},
		})
		h.setCompare("main", "new", map[string]any{
			"files": []any{map[string]any{
				"filename":  "internal/child.go",
				"status":    "modified",
				"additions": 7,
				"deletions": 0,
				"patch":     "@@ -0,0 +1,7 @@\n+child",
			}},
		})

		score := evaluateCandidateScore(t, h)

		want := sweepScore{stack: 0, functional: 4, semantic: 0, diff: 0}
		if score != want {
			t.Fatalf("score = %+v, want %+v", score, want)
		}
		for _, call := range h.fake.recordedCalls() {
			if strings.Contains(call, "/compare/") {
				t.Fatalf("unexpected compare call for base-changed candidate: %s", call)
			}
		}
	})

	t.Run("base change before review still scores changes", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "new", files: []string{"internal/foo.go"}})
		h.setReviews(42, review)
		h.setEvents(gh.IssueEvent{
			Event:     "base_ref_changed",
			CreatedAt: sweepNow.Add(-2 * time.Hour).Format(time.RFC3339),
		})
		h.setCompare(
			"main",
			"old",
			sweepComparePayload(10, "@@ -0,0 +1,10 @@\n"+strings.Repeat("+same\n", 10)),
		)
		h.setCompare(
			"main",
			"new",
			sweepComparePayload(7, "@@ -0,0 +1,7 @@\n"+strings.Repeat("+same\n", 7)),
		)

		score := evaluateCandidateScore(t, h)

		want := sweepScore{stack: 0, functional: 4, semantic: 3, diff: 1}
		if score != want {
			t.Fatalf("score = %+v, want %+v", score, want)
		}
	})

	t.Run("never reviewed uses full contribution", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "new", files: []string{"internal/foo.go"}})
		h.setCompare("main", "new", sweepComparePayload(25, "full"))

		score := evaluateCandidateScore(t, h)

		if score.semantic != 3 || score.diff != 3 {
			t.Fatalf("semantic/diff = %d/%d, want 3/3", score.semantic, score.diff)
		}
	})

	t.Run("stacked rewritten parent leaves semantic and diff neutral", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 1, head: "parent", branch: "lower", draft: true})
		h.addPR(sweepPRFixture{
			number: 42, head: "new", branch: "upper", base: "lower",
			files: []string{"internal/child.go"},
		})
		h.setReviews(42, review)
		h.setCompare("lower", "old", map[string]any{
			"files": []any{map[string]any{
				"filename":  "internal/parent.go",
				"status":    "modified",
				"additions": 120,
				"deletions": 0,
				"patch":     "@@ -0,0 +1,120 @@\n+parent",
			}},
		})
		h.setCompare(
			"lower",
			"new",
			sweepComparePayload(7, "@@ -0,0 +1,7 @@\n+child"),
		)

		score := evaluateCandidateScore(t, h)

		want := sweepScore{stack: -2, functional: 4, semantic: 0, diff: 0}
		if score != want {
			t.Fatalf("score = %+v, want %+v", score, want)
		}
	})

	t.Run("stacked parent reset leaves semantic and diff neutral", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 1, head: "parent", branch: "lower", draft: true})
		h.addPR(sweepPRFixture{
			number: 42, head: "new", branch: "upper", base: "lower",
			files: []string{"internal/child.go"},
		})
		h.setReviews(42, review)
		// The parent reset from P to ancestor B and the child restacked onto B:
		// base and merge base are both B, the historical compare still carries
		// P's old parent-only change while the current compare holds only the
		// child's change.
		h.setCompare("lower", "old", map[string]any{
			"base_commit":       map[string]any{"sha": "ancestor-b"},
			"merge_base_commit": map[string]any{"sha": "ancestor-b"},
			"files": []any{map[string]any{
				"filename":  "internal/parent.go",
				"status":    "modified",
				"additions": 120,
				"deletions": 0,
				"patch":     "@@ -0,0 +1,120 @@\n+parent",
			}},
		})
		h.setCompare("lower", "new", map[string]any{
			"base_commit":       map[string]any{"sha": "ancestor-b"},
			"merge_base_commit": map[string]any{"sha": "ancestor-b"},
			"files": []any{map[string]any{
				"filename":  "internal/child.go",
				"status":    "modified",
				"additions": 7,
				"deletions": 0,
				"patch":     "@@ -0,0 +1,7 @@\n+child",
			}},
		})

		score := evaluateCandidateScore(t, h)

		want := sweepScore{stack: -2, functional: 4, semantic: 0, diff: 0}
		if score != want {
			t.Fatalf("score = %+v, want %+v", score, want)
		}
	})
}

func TestRequestCoderabbitReviewPreferenceNeutralFallback(t *testing.T) {
	review := gh.Review{
		User:        gh.User{Login: "coderabbitai[bot]"},
		Body:        "findings",
		State:       "COMMENTED",
		CommitID:    "old",
		SubmittedAt: sweepNow.Add(-time.Hour).Format(time.RFC3339),
	}

	t.Run("compare failure leaves semantic and diff neutral", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "new", files: []string{"internal/foo.go"}})
		h.setReviews(42, review)
		h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
			pattern: "repos/{owner}/{repo}/compare/",
			err:     errors.New("compare failed"),
		})

		score := evaluateCandidateScore(t, h)

		want := sweepScore{stack: 0, functional: 4, semantic: 0, diff: 0}
		if score != want {
			t.Fatalf("score = %+v, want %+v", score, want)
		}
	})

	t.Run("compare failure without review keeps the base score", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "new", files: []string{"internal/foo.go"}})
		h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
			pattern: "repos/{owner}/{repo}/compare/",
			err:     errors.New("compare failed"),
		})

		score := evaluateCandidateScore(t, h)

		want := sweepScore{stack: 0, functional: 4, semantic: 0, diff: 0}
		if score != want {
			t.Fatalf("score = %+v, want %+v", score, want)
		}
	})

	t.Run("historical compare failure leaves semantic and diff neutral", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "new", files: []string{"internal/foo.go"}})
		h.setReviews(42, review)
		h.setCompare("main", "new", sweepComparePayload(7, "changed"))
		h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
			pattern: "compare/main...old",
			err:     errors.New("compare failed"),
		})

		score := evaluateCandidateScore(t, h)

		want := sweepScore{stack: 0, functional: 4, semantic: 0, diff: 0}
		if score != want {
			t.Fatalf("score = %+v, want %+v", score, want)
		}
	})

	t.Run("timeline failure leaves reviewed candidate neutral and eligible", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "new", files: []string{"internal/foo.go"}})
		h.setReviews(42, review)
		h.setCompare("main", "new", sweepComparePayload(7, "changed"))
		h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
			pattern: "/issues/42/timeline",
			err:     errors.New("HTTP 502"),
		})

		score := evaluateCandidateScore(t, h)

		want := sweepScore{stack: 0, functional: 4, semantic: 0, diff: 0}
		if score != want {
			t.Fatalf("score = %+v, want %+v", score, want)
		}
		for _, call := range h.fake.recordedCalls() {
			if strings.Contains(call, "/compare/") {
				t.Fatalf("unexpected compare call on timeline failure: %s", call)
			}
		}
	})

	t.Run("timeline failure without review keeps full contribution", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "new", files: []string{"internal/foo.go"}})
		h.setCompare("main", "new", sweepComparePayload(7, "full"))
		h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
			pattern: "/issues/42/timeline",
			err:     errors.New("HTTP 502"),
		})

		score := evaluateCandidateScore(t, h)

		want := sweepScore{stack: 0, functional: 4, semantic: 3, diff: 2}
		if score != want {
			t.Fatalf("score = %+v, want %+v", score, want)
		}
	})
}

func TestRequestCoderabbitReviewPreferenceLatestReviewedHead(t *testing.T) {
	olderReview := gh.Review{
		User:        gh.User{Login: "coderabbitai[bot]"},
		Body:        "findings",
		State:       "COMMENTED",
		CommitID:    "reviewcommit",
		SubmittedAt: sweepNow.Add(-30 * time.Minute).Format(time.RFC3339),
	}
	humanReview := gh.Review{
		User:        gh.User{Login: "human"},
		Body:        "later human review",
		State:       "COMMENTED",
		CommitID:    "humancommit",
		SubmittedAt: sweepNow.Add(-time.Minute).Format(time.RFC3339),
	}
	reviewedCommit := strings.Repeat("a", 40)
	summary := "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
		"<!-- final_review_risk_start -->\n" +
		`<!-- final_review_risk_coverage:{"kind":"reviewed","coveredCommitId":"` + reviewedCommit + `"} -->` + "\n" +
		"<!-- final_review_risk_end -->\nNo actionable comments."
	summaryComment := gh.IssueComment{
		User:      gh.User{Login: "coderabbitai[bot]"},
		Body:      summary,
		CreatedAt: sweepNow.Add(-10 * time.Minute).Format(time.RFC3339),
	}
	got, epoch := latestReviewedHead(
		[]gh.Review{olderReview, humanReview},
		[]gh.IssueComment{summaryComment},
		nil,
	)
	if got != reviewedCommit {
		t.Fatalf("latestReviewedHead() = %q, want summary commit %q", got, reviewedCommit)
	}
	if epoch != -1 {
		t.Fatalf("latestReviewedHead() epoch = %d, want -1", epoch)
	}
	if got, _ := latestReviewedHead([]gh.Review{olderReview, humanReview}, nil, nil); got != "reviewcommit" {
		t.Fatalf("latestReviewedHead() without summary = %q, want reviewcommit", got)
	}
	if got, _ := latestReviewedHead([]gh.Review{humanReview}, nil, nil); got != "" {
		t.Fatalf("latestReviewedHead() with only human review = %q, want empty", got)
	}
	unparseableSummary := gh.IssueComment{
		User:      gh.User{Login: "coderabbitai[bot]"},
		Body:      strings.Replace(summary, reviewedCommit, strings.Repeat("b", 40), 1),
		CreatedAt: "not-a-timestamp",
	}
	if got, _ := latestReviewedHead(
		[]gh.Review{humanReview},
		[]gh.IssueComment{summaryComment, unparseableSummary},
		nil,
	); got != reviewedCommit {
		t.Fatalf("latestReviewedHead() with unparseable summary = %q, want %q", got, reviewedCommit)
	}
}

func sweepSummaryForCommit(commit string) string {
	return "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
		"<!-- final_review_risk_start -->\n" +
		`<!-- final_review_risk_coverage:{"kind":"reviewed","coveredCommitId":"` + commit + `"} -->` + "\n" +
		"<!-- final_review_risk_end -->\nNo actionable comments."
}

func TestSummaryReviewEpoch(t *testing.T) {
	commitID := func(label string) string {
		if label == "" {
			return ""
		}
		encoded := fmt.Sprintf("%x", label)
		return strings.Repeat(encoded, 40/len(encoded)+1)[:40]
	}
	review := func(login, body, state, commit string, at time.Time) gh.Review {
		return gh.Review{
			User:        gh.User{Login: login},
			Body:        body,
			State:       state,
			CommitID:    commitID(commit),
			SubmittedAt: at.UTC().Format(time.RFC3339),
		}
	}
	validReview := func(commit string, at time.Time) gh.Review {
		return review("coderabbitai[bot]", "findings", "COMMENTED", commit, at)
	}
	t.Run("edited summary matching a review uses the review submission epoch", func(t *testing.T) {
		reviewAt := sweepNow.Add(-30 * time.Minute)
		edited := gh.IssueComment{
			User:      gh.User{Login: "coderabbitai[bot]"},
			Body:      sweepSummaryForCommit(commitID("summarycommit")),
			CreatedAt: sweepNow.Add(-2 * time.Hour).UTC().Format(time.RFC3339),
			UpdatedAt: sweepNow.Add(-5 * time.Minute).UTC().Format(time.RFC3339),
		}
		got, epoch := latestReviewedHead(
			[]gh.Review{validReview("summarycommit", reviewAt)},
			[]gh.IssueComment{edited},
			nil,
		)
		if got != commitID("summarycommit") {
			t.Fatalf("latestReviewedHead() = %q, want summarycommit", got)
		}
		if wantEpoch := reviewAt.Unix(); epoch != wantEpoch {
			t.Fatalf("latestReviewedHead() epoch = %d, want %d", epoch, wantEpoch)
		}
	})

	t.Run("summary-only uses the committed timeline event epoch", func(t *testing.T) {
		commit := commitID("summarycommit")
		commitAt := sweepNow.Add(-40 * time.Minute)
		committed := gh.IssueEvent{Event: "committed", SHA: commit}
		committed.Committer.Date = commitAt.UTC().Format(time.RFC3339)
		edited := gh.IssueComment{
			User:      gh.User{Login: "coderabbitai[bot]"},
			Body:      sweepSummaryForCommit(commit),
			CreatedAt: sweepNow.Add(-2 * time.Hour).UTC().Format(time.RFC3339),
			UpdatedAt: sweepNow.Add(-5 * time.Minute).UTC().Format(time.RFC3339),
		}
		got, epoch := latestReviewedHead(
			nil,
			[]gh.IssueComment{edited},
			[]gh.IssueEvent{committed},
		)
		if got != commit {
			t.Fatalf("latestReviewedHead() = %q, want summarycommit", got)
		}
		if wantEpoch := commitAt.Unix(); epoch != wantEpoch {
			t.Fatalf("latestReviewedHead() epoch = %d, want %d", epoch, wantEpoch)
		}
	})

	t.Run("summary-only without matching source returns conservative epoch", func(t *testing.T) {
		commit := commitID("summarycommit")
		otherCommit := gh.IssueEvent{Event: "committed", SHA: commitID("othercommit")}
		otherCommit.Committer.Date = sweepNow.Add(-40 * time.Minute).UTC().Format(time.RFC3339)
		edited := gh.IssueComment{
			User:      gh.User{Login: "coderabbitai[bot]"},
			Body:      sweepSummaryForCommit(commit),
			CreatedAt: sweepNow.Add(-2 * time.Hour).UTC().Format(time.RFC3339),
			UpdatedAt: sweepNow.Add(-5 * time.Minute).UTC().Format(time.RFC3339),
		}
		got, epoch := latestReviewedHead(
			nil,
			[]gh.IssueComment{edited},
			[]gh.IssueEvent{otherCommit},
		)
		if got != commit {
			t.Fatalf("latestReviewedHead() = %q, want summarycommit", got)
		}
		if epoch != -1 {
			t.Fatalf("latestReviewedHead() epoch = %d, want -1", epoch)
		}
	})

	t.Run("empty-bodied review does not date the summary", func(t *testing.T) {
		commit := commitID("summarycommit")
		emptyReview := review("coderabbitai[bot]", "", "COMMENTED", "summarycommit", sweepNow.Add(-30*time.Minute))
		edited := gh.IssueComment{
			User:      gh.User{Login: "coderabbitai[bot]"},
			Body:      sweepSummaryForCommit(commit),
			CreatedAt: sweepNow.Add(-2 * time.Hour).UTC().Format(time.RFC3339),
			UpdatedAt: sweepNow.Add(-5 * time.Minute).UTC().Format(time.RFC3339),
		}
		got, epoch := latestReviewedHead(
			[]gh.Review{emptyReview},
			[]gh.IssueComment{edited},
			nil,
		)
		if got != commit {
			t.Fatalf("latestReviewedHead() = %q, want summarycommit", got)
		}
		if epoch != -1 {
			t.Fatalf("latestReviewedHead() epoch = %d, want -1", epoch)
		}
	})

	t.Run("unparseable review time falls back to the committed event", func(t *testing.T) {
		commit := commitID("summarycommit")
		commitAt := sweepNow.Add(-40 * time.Minute)
		unparseableReview := gh.Review{
			User:        gh.User{Login: "coderabbitai[bot]"},
			Body:        "findings",
			State:       "COMMENTED",
			CommitID:    commit,
			SubmittedAt: "not-a-time",
		}
		committed := gh.IssueEvent{Event: "committed", SHA: commit}
		committed.Committer.Date = commitAt.UTC().Format(time.RFC3339)
		edited := gh.IssueComment{
			User:      gh.User{Login: "coderabbitai[bot]"},
			Body:      sweepSummaryForCommit(commit),
			CreatedAt: sweepNow.Add(-2 * time.Hour).UTC().Format(time.RFC3339),
			UpdatedAt: sweepNow.Add(-5 * time.Minute).UTC().Format(time.RFC3339),
		}
		got, epoch := latestReviewedHead(
			[]gh.Review{unparseableReview},
			[]gh.IssueComment{edited},
			[]gh.IssueEvent{committed},
		)
		if got != commit {
			t.Fatalf("latestReviewedHead() = %q, want summarycommit", got)
		}
		if wantEpoch := commitAt.Unix(); epoch != wantEpoch {
			t.Fatalf("latestReviewedHead() epoch = %d, want %d", epoch, wantEpoch)
		}
	})

	t.Run("unparseable committed event time returns conservative epoch", func(t *testing.T) {
		commit := commitID("summarycommit")
		committed := gh.IssueEvent{Event: "committed", SHA: commit}
		committed.Committer.Date = "not-a-time"
		edited := gh.IssueComment{
			User:      gh.User{Login: "coderabbitai[bot]"},
			Body:      sweepSummaryForCommit(commit),
			CreatedAt: sweepNow.Add(-2 * time.Hour).UTC().Format(time.RFC3339),
			UpdatedAt: sweepNow.Add(-5 * time.Minute).UTC().Format(time.RFC3339),
		}
		got, epoch := latestReviewedHead(
			nil,
			[]gh.IssueComment{edited},
			[]gh.IssueEvent{committed},
		)
		if got != commit {
			t.Fatalf("latestReviewedHead() = %q, want summarycommit", got)
		}
		if epoch != -1 {
			t.Fatalf("latestReviewedHead() epoch = %d, want -1", epoch)
		}
	})

	t.Run("summary with unparseable creation timestamp returns conservative epoch", func(t *testing.T) {
		edited := gh.IssueComment{
			User:      gh.User{Login: "coderabbitai[bot]"},
			Body:      sweepSummaryForCommit(commitID("summarycommit")),
			CreatedAt: "not-a-time",
			UpdatedAt: sweepNow.Add(-5 * time.Minute).UTC().Format(time.RFC3339),
		}
		got, epoch := latestReviewedHead(nil, []gh.IssueComment{edited}, nil)
		if got != commitID("summarycommit") {
			t.Fatalf("latestReviewedHead() = %q, want summarycommit", got)
		}
		if epoch != -1 {
			t.Fatalf("latestReviewedHead() epoch = %d, want -1", epoch)
		}
	})

	t.Run("summary with unparseable timestamps and no evidence is skipped", func(t *testing.T) {
		summary := gh.IssueComment{
			User:      gh.User{Login: "coderabbitai[bot]"},
			Body:      sweepSummaryForCommit(commitID("summarycommit")),
			CreatedAt: "not-a-time",
			UpdatedAt: "not-a-time",
		}
		got, epoch := latestReviewedHead(nil, []gh.IssueComment{summary}, nil)
		if got != "" || epoch != -1 {
			t.Fatalf("latestReviewedHead() = %q/%d, want empty/-1", got, epoch)
		}
	})
}

func TestSummaryReviewEpochSelection(t *testing.T) {
	commit := strings.Repeat("a", 40)
	otherCommit := strings.Repeat("b", 40)
	reviewAt := sweepNow.Add(-30 * time.Minute)
	review := func(login, body, state, commit, at string) gh.Review {
		return gh.Review{
			User:        gh.User{Login: login},
			Body:        body,
			State:       state,
			CommitID:    commit,
			SubmittedAt: at,
		}
	}
	valid := func(login, body, state, commit string, at time.Time) gh.Review {
		return review(login, body, state, commit, at.UTC().Format(time.RFC3339))
	}
	cases := []struct {
		name    string
		reviews []gh.Review
		want    int64
	}{
		{
			name: "no matching reviews",
			want: -1,
		},
		{
			name:    "ignores non-CodeRabbit review with matching commit",
			reviews: []gh.Review{valid("human", "findings", "COMMENTED", commit, reviewAt)},
			want:    -1,
		},
		{
			name: "skips non-matching first review and finds later matching",
			reviews: []gh.Review{
				valid("coderabbitai[bot]", "findings", "COMMENTED", otherCommit, reviewAt),
				valid("coderabbitai[bot]", "findings", "COMMENTED", commit, reviewAt.Add(time.Minute)),
			},
			want: reviewAt.Add(time.Minute).Unix(),
		},
		{
			name:    "empty-bodied COMMENTED review ignored",
			reviews: []gh.Review{valid("coderabbitai[bot]", "", "COMMENTED", commit, reviewAt)},
			want:    -1,
		},
		{
			name:    "empty-bodied APPROVED review accepted",
			reviews: []gh.Review{valid("coderabbitai[bot]", "", "APPROVED", commit, reviewAt)},
			want:    reviewAt.Unix(),
		},
		{
			name: "empty-bodied COMMENTED review skipped before later valid review",
			reviews: []gh.Review{
				valid("coderabbitai[bot]", "", "COMMENTED", commit, reviewAt.Add(-time.Minute)),
				valid("coderabbitai[bot]", "findings", "COMMENTED", commit, reviewAt),
			},
			want: reviewAt.Unix(),
		},
		{
			name: "unparseable first timestamp then valid matching review",
			reviews: []gh.Review{
				review("coderabbitai[bot]", "findings", "COMMENTED", commit, "not-a-time"),
				valid("coderabbitai[bot]", "findings", "COMMENTED", commit, reviewAt),
			},
			want: reviewAt.Unix(),
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := summaryReviewEpoch(testCase.reviews, commit); got != testCase.want {
				t.Fatalf("summaryReviewEpoch() = %d, want %d", got, testCase.want)
			}
		})
	}
}

func TestSummaryBaseChangeEpoch(t *testing.T) {
	commit := strings.Repeat("a", 40)
	commitAt := sweepNow.Add(-40 * time.Minute)
	committed := func(sha, date string) gh.IssueEvent {
		event := gh.IssueEvent{Event: committedEvent, SHA: sha}
		event.Committer.Date = date
		return event
	}
	other := func(event, sha, date string) gh.IssueEvent {
		result := gh.IssueEvent{Event: event, SHA: sha}
		result.Committer.Date = date
		return result
	}
	cases := []struct {
		name   string
		events []gh.IssueEvent
		want   int64
	}{
		{
			name: "no events",
			want: -1,
		},
		{
			name:   "matching committed event returns committer date",
			events: []gh.IssueEvent{committed(commit, commitAt.UTC().Format(time.RFC3339))},
			want:   commitAt.Unix(),
		},
		{
			name: "ignores non-committed event with matching SHA",
			events: []gh.IssueEvent{
				other("labeled", commit, commitAt.UTC().Format(time.RFC3339)),
			},
			want: -1,
		},
		{
			name: "non-committed first then committed second",
			events: []gh.IssueEvent{
				other("labeled", commit, commitAt.Add(time.Minute).UTC().Format(time.RFC3339)),
				committed(commit, commitAt.UTC().Format(time.RFC3339)),
			},
			want: commitAt.Unix(),
		},
		{
			name: "unparseable date ignored and later valid matching found",
			events: []gh.IssueEvent{
				committed(commit, "not-a-time"),
				committed(commit, commitAt.UTC().Format(time.RFC3339)),
			},
			want: commitAt.Unix(),
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := summaryBaseChangeEpoch(testCase.events, commit); got != testCase.want {
				t.Fatalf("summaryBaseChangeEpoch() = %d, want %d", got, testCase.want)
			}
		})
	}
}

func TestSummaryOrder(t *testing.T) {
	commentAt := sweepNow.Add(-15 * time.Minute)
	cases := []struct {
		name          string
		comment       gh.IssueComment
		evidenceEpoch int64
		wantOrder     int64
		wantOK        bool
	}{
		{
			name:          "zero evidence epoch",
			evidenceEpoch: 0,
			wantOrder:     0,
			wantOK:        true,
		},
		{
			name:          "positive evidence epoch",
			evidenceEpoch: 5,
			wantOrder:     5,
			wantOK:        true,
		},
		{
			name: "negative evidence uses comment timestamp",
			comment: gh.IssueComment{
				CreatedAt: commentAt.UTC().Format(time.RFC3339),
			},
			evidenceEpoch: -1,
			wantOrder:     commentAt.Unix(),
			wantOK:        true,
		},
		{
			name: "negative evidence with unparseable comment timestamp",
			comment: gh.IssueComment{
				CreatedAt: "not-a-time",
			},
			evidenceEpoch: -1,
			wantOrder:     0,
			wantOK:        false,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			gotOrder, gotOK := summaryOrder(testCase.comment, testCase.evidenceEpoch)
			if gotOrder != testCase.wantOrder || gotOK != testCase.wantOK {
				t.Fatalf("summaryOrder() = %d/%v, want %d/%v", gotOrder, gotOK, testCase.wantOrder, testCase.wantOK)
			}
		})
	}
}

func TestLatestReviewedHeadSelection(t *testing.T) {
	commitID := func(label string) string {
		if label == "" {
			return ""
		}
		encoded := fmt.Sprintf("%x", label)
		return strings.Repeat(encoded, 40/len(encoded)+1)[:40]
	}
	review := func(login, body, state, commit string, at time.Time) gh.Review {
		return gh.Review{
			User:        gh.User{Login: login},
			Body:        body,
			State:       state,
			CommitID:    commitID(commit),
			SubmittedAt: at.UTC().Format(time.RFC3339),
		}
	}
	comment := func(login, commit string, created, updated time.Time) gh.IssueComment {
		result := sweepSummaryComment(login, sweepSummaryForCommit(commitID(commit)), created)
		if !updated.IsZero() {
			result.UpdatedAt = updated.UTC().Format(time.RFC3339)
		}
		return result
	}
	validReview := func(commit string, at time.Time) gh.Review {
		return review("coderabbitai[bot]", "findings", "COMMENTED", commit, at)
	}

	t.Run("edited older summary does not shadow a later reviewed commit", func(t *testing.T) {
		reviewATime := sweepNow.Add(-40 * time.Minute)
		reviewBTime := sweepNow.Add(-20 * time.Minute)
		editedSummary := comment(
			"coderabbitai[bot]",
			"reviewa",
			sweepNow.Add(-2*time.Hour),
			sweepNow.Add(-5*time.Minute),
		)
		got, epoch := latestReviewedHead(
			[]gh.Review{
				validReview("reviewa", reviewATime),
				validReview("reviewb", reviewBTime),
			},
			[]gh.IssueComment{editedSummary},
			nil,
		)
		if got != commitID("reviewb") {
			t.Fatalf("latestReviewedHead() = %q, want reviewb", got)
		}
		if epoch != reviewBTime.Unix() {
			t.Fatalf("latestReviewedHead() epoch = %d, want %d", epoch, reviewBTime.Unix())
		}
	})

	t.Run("summary-only orders by comment time and keeps conservative base-change epoch", func(t *testing.T) {
		commitAt := sweepNow.Add(-40 * time.Minute)
		committed := gh.IssueEvent{Event: "committed", SHA: commitID("summarycommit")}
		committed.Committer.Date = commitAt.UTC().Format(time.RFC3339)
		got, epoch := latestReviewedHead(
			[]gh.Review{validReview("reviewa", sweepNow.Add(-30*time.Minute))},
			[]gh.IssueComment{comment(
				"coderabbitai[bot]",
				"summarycommit",
				sweepNow.Add(-10*time.Minute),
				time.Time{},
			)},
			[]gh.IssueEvent{committed},
		)
		if got != commitID("summarycommit") {
			t.Fatalf("latestReviewedHead() = %q, want summarycommit", got)
		}
		if epoch != commitAt.Unix() {
			t.Fatalf("latestReviewedHead() epoch = %d, want %d", epoch, commitAt.Unix())
		}
	})

	t.Run("rate-limited summary retains its reviewed commit", func(t *testing.T) {
		body := strings.Replace(
			sweepSummaryForCommit(commitID("noticecommit")),
			"<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n",
			"<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n"+
				"<!-- This is an auto-generated comment: rate limited by coderabbit.ai -->\n"+
				"> ## Review limit reached\n",
			1,
		)
		notice := sweepSummaryComment(
			"coderabbitai[bot]",
			body,
			sweepNow.Add(-10*time.Minute),
		)
		got, _ := latestReviewedHead(
			[]gh.Review{validReview("older", sweepNow.Add(-30*time.Minute))},
			[]gh.IssueComment{notice},
			nil,
		)
		if got != commitID("noticecommit") {
			t.Fatalf("latestReviewedHead() = %q, want noticecommit", got)
		}
	})

	t.Run("epoch zero review is selected", func(t *testing.T) {
		got, epoch := latestReviewedHead(
			[]gh.Review{validReview("epochhead", time.Unix(0, 0))},
			nil,
			nil,
		)
		if got != commitID("epochhead") || epoch != 0 {
			t.Fatalf("latestReviewedHead() = %q/%d, want epochhead/0", got, epoch)
		}
	})

	t.Run("timestamp just before epoch is not selected", func(t *testing.T) {
		got, epoch := latestReviewedHead(
			[]gh.Review{validReview("beforeepoch", time.Unix(-1, 0))},
			nil,
			nil,
		)
		if got != "" || epoch != -1 {
			t.Fatalf("latestReviewedHead() = %q/%d, want empty/-1", got, epoch)
		}
	})

	t.Run("equal review timestamps keep the first", func(t *testing.T) {
		at := sweepNow.Add(-10 * time.Minute)
		got, _ := latestReviewedHead(
			[]gh.Review{
				validReview("first", at),
				validReview("second", at),
			},
			nil,
			nil,
		)
		if got != commitID("first") {
			t.Fatalf("latestReviewedHead() = %q, want first", got)
		}
	})

	t.Run("equal comment timestamps keep the first", func(t *testing.T) {
		at := sweepNow.Add(-10 * time.Minute)
		got, _ := latestReviewedHead(
			nil,
			[]gh.IssueComment{
				comment("coderabbitai[bot]", "firstcomment", at, time.Time{}),
				comment("coderabbitai[bot]", "secondcomment", at, time.Time{}),
			},
			nil,
		)
		if got != commitID("firstcomment") {
			t.Fatalf("latestReviewedHead() = %q, want firstcomment", got)
		}
	})

	t.Run("descending review timestamps keep the latest", func(t *testing.T) {
		got, _ := latestReviewedHead(
			[]gh.Review{
				validReview("new", sweepNow.Add(-10*time.Minute)),
				validReview("old", sweepNow.Add(-30*time.Minute)),
			},
			nil,
			nil,
		)
		if got != commitID("new") {
			t.Fatalf("latestReviewedHead() = %q, want new", got)
		}
	})

	t.Run("descending comment timestamps keep the latest", func(t *testing.T) {
		got, _ := latestReviewedHead(
			nil,
			[]gh.IssueComment{
				comment("coderabbitai[bot]", "newcomment", sweepNow.Add(-10*time.Minute), time.Time{}),
				comment("coderabbitai[bot]", "oldcomment", sweepNow.Add(-30*time.Minute), time.Time{}),
			},
			nil,
		)
		if got != commitID("newcomment") {
			t.Fatalf("latestReviewedHead() = %q, want newcomment", got)
		}
	})

	t.Run("skipped reviews before a valid one do not stop the scan", func(t *testing.T) {
		kept := validReview("kept", sweepNow.Add(-30*time.Minute))
		cases := []struct {
			name  string
			first gh.Review
		}{
			{
				name:  "human review",
				first: review("human", "findings", "COMMENTED", "human", sweepNow.Add(-5*time.Minute)),
			},
			{
				name:  "empty commit",
				first: review("coderabbitai[bot]", "findings", "COMMENTED", "", sweepNow.Add(-5*time.Minute)),
			},
			{
				name:  "empty body unapproved",
				first: review("coderabbitai[bot]", "", "COMMENTED", "skipped", sweepNow.Add(-5*time.Minute)),
			},
			{
				name: "unparseable timestamp",
				first: gh.Review{
					User:        gh.User{Login: "coderabbitai[bot]"},
					Body:        "findings",
					State:       "COMMENTED",
					CommitID:    "skipped",
					SubmittedAt: "not-a-time",
				},
			},
		}
		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				got, _ := latestReviewedHead([]gh.Review{testCase.first, kept}, nil, nil)
				if got != commitID("kept") {
					t.Fatalf("latestReviewedHead() = %q, want kept", got)
				}
			})
		}
	})

	t.Run("approved empty-body review is accepted", func(t *testing.T) {
		got, _ := latestReviewedHead(
			[]gh.Review{
				review("coderabbitai[bot]", "", "APPROVED", "approved", sweepNow.Add(-10*time.Minute)),
			},
			nil,
			nil,
		)
		if got != commitID("approved") {
			t.Fatalf("latestReviewedHead() = %q, want approved", got)
		}
	})

	t.Run("empty commit review does not clear an earlier head", func(t *testing.T) {
		got, _ := latestReviewedHead(
			[]gh.Review{
				validReview("kept", sweepNow.Add(-30*time.Minute)),
				review("coderabbitai[bot]", "findings", "COMMENTED", "", sweepNow.Add(-5*time.Minute)),
			},
			nil,
			nil,
		)
		if got != commitID("kept") {
			t.Fatalf("latestReviewedHead() = %q, want kept", got)
		}
	})

	t.Run("skipped comments before a valid summary do not stop the scan", func(t *testing.T) {
		kept := comment("coderabbitai[bot]", "kept", sweepNow.Add(-30*time.Minute), time.Time{})
		cases := []struct {
			name  string
			first gh.IssueComment
		}{
			{
				name:  "human comment",
				first: comment("human", "human", sweepNow.Add(-5*time.Minute), time.Time{}),
			},
			{
				name:  "non-summary comment",
				first: sweepSummaryComment("coderabbitai[bot]", "no marker", sweepNow.Add(-5*time.Minute)),
			},
			{
				name: "unparseable timestamp",
				first: gh.IssueComment{
					User:      gh.User{Login: "coderabbitai[bot]"},
					Body:      sweepSummaryForCommit(commitID("skipped")),
					CreatedAt: "not-a-time",
				},
			},
		}
		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				got, _ := latestReviewedHead(nil, []gh.IssueComment{testCase.first, kept}, nil)
				if got != commitID("kept") {
					t.Fatalf("latestReviewedHead() = %q, want kept", got)
				}
			})
		}
	})
}

func TestBaseChangedSince(t *testing.T) {
	reviewEpoch := sweepNow.Add(-time.Hour).Unix()

	cases := []struct {
		name   string
		events []gh.IssueEvent
		want   bool
	}{
		{
			name: "event after review",
			events: []gh.IssueEvent{{
				Event:     "base_ref_changed",
				CreatedAt: sweepNow.Add(-time.Minute).Format(time.RFC3339),
			}},
			want: true,
		},
		{
			name: "event before review",
			events: []gh.IssueEvent{{
				Event:     "base_ref_changed",
				CreatedAt: sweepNow.Add(-2 * time.Hour).Format(time.RFC3339),
			}},
			want: false,
		},
		{
			name: "automatic base change succeeded after review",
			events: []gh.IssueEvent{{
				Event:     "automatic_base_change_succeeded",
				CreatedAt: sweepNow.Add(-time.Minute).Format(time.RFC3339),
			}},
			want: true,
		},
		{
			name: "automatic base change failed after review",
			events: []gh.IssueEvent{{
				Event:     "automatic_base_change_failed",
				CreatedAt: sweepNow.Add(-time.Minute).Format(time.RFC3339),
			}},
			want: true,
		},
		{
			name: "base force pushed after review",
			events: []gh.IssueEvent{{
				Event:     "base_ref_force_pushed",
				CreatedAt: sweepNow.Add(-time.Minute).Format(time.RFC3339),
			}},
			want: true,
		},
		{
			name: "unparseable timestamp",
			events: []gh.IssueEvent{{
				Event:     "base_ref_changed",
				CreatedAt: "not-a-time",
			}},
			want: true,
		},
		{
			name: "unrelated event",
			events: []gh.IssueEvent{{
				Event:     "labeled",
				CreatedAt: sweepNow.Add(-time.Minute).Format(time.RFC3339),
			}},
			want: false,
		},
		{
			name: "unrelated event before base change after review",
			events: []gh.IssueEvent{
				{
					Event:     "labeled",
					CreatedAt: sweepNow.Add(-time.Minute).Format(time.RFC3339),
				},
				{
					Event:     "base_ref_changed",
					CreatedAt: sweepNow.Add(-time.Minute).Format(time.RFC3339),
				},
			},
			want: true,
		},
		{
			name: "event at review epoch counts as changed",
			events: []gh.IssueEvent{{
				Event:     "base_ref_changed",
				CreatedAt: sweepNow.Add(-time.Hour).Format(time.RFC3339),
			}},
			want: true,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := baseChangedSince(testCase.events, reviewEpoch); got != testCase.want {
				t.Fatalf("baseChangedSince() = %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestDiscoverCandidatesResetsCandidates(t *testing.T) {
	fake := newSweepFake()
	fake.prs = []sweepFakePR{{
		number: 7, head: "head7", author: "me", base: "main", changedFiles: 1,
	}}
	var stdout, stderr bytes.Buffer
	run := &sweepRun{
		ctx:        context.Background(),
		deps:       Deps{GH: fake},
		stdout:     &stdout,
		stderr:     &stderr,
		login:      "me",
		candidates: []sweepCandidate{{number: 99}},
	}

	code := run.discoverCandidates()

	if code != 0 {
		t.Fatalf("code = %d, want 0; stderr: %s", code, stderr.String())
	}
	if len(run.candidates) != 1 || run.candidates[0].number != 7 {
		t.Fatalf("candidates = %+v, want only PR #7", run.candidates)
	}
	if run.candidates[0].headEpoch != 0 {
		t.Fatalf("headEpoch = %d, want 0", run.candidates[0].headEpoch)
	}
}

func TestEvaluateCandidateErrorReturns(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
	}{
		{name: "head commit", pattern: "/commits/head42"},
		{name: "landing state", pattern: "isInMergeQueue"},
		{name: "reviews", pattern: "/pulls/42/reviews"},
		{name: "comments", pattern: "/issues/42/comments"},
		{name: "checks", pattern: "--json statusCheckRollup"},
		{name: "events", pattern: "/issues/42/events"},
		{name: "changed files", pattern: "/pulls/42/files"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			h := newSweepHarness(t)
			h.addPR(sweepPRFixture{number: 42, head: "head42"})
			h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
				pattern: testCase.pattern,
				err:     errors.New("boom"),
			})
			run := h.directRun()
			candidate := sweepCandidate{number: 42, head: "head42", changedFiles: 1}

			eligible, code := run.evaluateCandidate(&candidate)

			if eligible || code != 1 {
				t.Fatalf("evaluateCandidate = %v/%d, want false/1", eligible, code)
			}
		})
	}
}

func TestSweepHelpersErrorReturns(t *testing.T) {
	t.Run("readLandingState fails on GraphQL errors", func(t *testing.T) {
		h := newSweepHarness(t)
		h.fake.graphQLRaw = `{"errors":[{"message":"Could not resolve to a PullRequest"}]}`
		run := h.directRun()

		landing, code := run.readLandingState(sweepCandidate{number: 42, head: "head42"})

		if landing || code != 1 {
			t.Fatalf("readLandingState = %v/%d, want false/1", landing, code)
		}
		if want := "could not read landing state of PR #42: Could not resolve to a PullRequest"; !strings.Contains(
			h.stderr.String(),
			want,
		) {
			t.Errorf("stderr = %q, want %q", h.stderr.String(), want)
		}
	})

	t.Run("readLandingState fails on null pullRequest", func(t *testing.T) {
		h := newSweepHarness(t)
		h.fake.graphQLRaw = `{"data":{"repository":{"pullRequest":null}}}`
		run := h.directRun()

		landing, code := run.readLandingState(sweepCandidate{number: 42, head: "head42"})

		if landing || code != 1 {
			t.Fatalf("readLandingState = %v/%d, want false/1", landing, code)
		}
	})

	t.Run("readLandingState reports false on failure", func(t *testing.T) {
		h := newSweepHarness(t)
		h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
			pattern: "isInMergeQueue",
			err:     errors.New("boom"),
		})
		run := h.directRun()

		landing, code := run.readLandingState(sweepCandidate{number: 42, head: "head42"})

		if landing || code != 1 {
			t.Fatalf("readLandingState = %v/%d, want false/1", landing, code)
		}
		if want := "could not read landing state of PR #42: boom"; !strings.Contains(h.stderr.String(), want) {
			t.Errorf("stderr = %q, want %q", h.stderr.String(), want)
		}
	})

	t.Run("readHeadCommitTime returns zero epoch on failure", func(t *testing.T) {
		h := newSweepHarness(t)
		h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
			pattern: "/commits/head42",
			err:     errors.New("boom"),
		})
		run := h.directRun()

		epoch, code := run.readHeadCommitTime(sweepCandidate{number: 42, head: "head42"})

		if epoch != 0 || code != 1 {
			t.Fatalf("readHeadCommitTime = %d/%d, want 0/1", epoch, code)
		}
	})

	t.Run("readPendingCheck reports false on failure", func(t *testing.T) {
		h := newSweepHarness(t)
		h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
			pattern: "--json statusCheckRollup",
			err:     errors.New("boom"),
		})
		run := h.directRun()

		pending, code := run.readPendingCheck(sweepCandidate{number: 42, head: "head42"})

		if pending || code != 1 {
			t.Fatalf("readPendingCheck = %v/%d, want false/1", pending, code)
		}
	})

	t.Run("classification reports false on read failure", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
			pattern: "/pulls/42/files",
			err:     errors.New("boom"),
		})
		run := h.directRun()

		hasCode, functional, code := run.classification(
			&sweepCandidate{number: 42, head: "head42", changedFiles: 1},
		)

		if hasCode || functional || code != 1 {
			t.Fatalf("classification = %v/%v/%d, want false/false/1", hasCode, functional, code)
		}
	})

	t.Run("classification reports false on incomplete list", func(t *testing.T) {
		h := newSweepHarness(t)
		claimed := 2
		h.addPR(sweepPRFixture{
			number: 42, head: "head42", files: []string{"internal/a.go"}, changedFiles: &claimed,
		})
		run := h.directRun()

		hasCode, functional, code := run.classification(
			&sweepCandidate{number: 42, head: "head42", changedFiles: 2},
		)

		if hasCode || functional || code != 1 {
			t.Fatalf("classification = %v/%v/%d, want false/false/1", hasCode, functional, code)
		}
	})

	t.Run("classification reports false on classifier failure", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{number: 42, head: "head42"})
		h.classifier = func(context.Context, []string) (bool, error) {
			return false, errors.New("boom")
		}
		run := h.directRun()

		hasCode, functional, code := run.classification(
			&sweepCandidate{number: 42, head: "head42", changedFiles: 1},
		)

		if hasCode || functional || code != 1 {
			t.Fatalf("classification = %v/%v/%d, want false/false/1", hasCode, functional, code)
		}
	})
}

func TestCommandErrorTextPreservesStderr(t *testing.T) {
	commandErr := &proc.Error{Stderr: "  first line\nsecond line\n", ExitCode: 1}
	if got := commandErrorText(commandErr); got != "  first line\nsecond line\n" {
		t.Fatalf("commandErrorText = %q, want the raw stderr detail", got)
	}
	if got := commandErrorText(errors.New("plain failure")); got != "plain failure" {
		t.Fatalf("commandErrorText = %q, want plain failure", got)
	}
	if got := commandErrorText(&proc.Error{Name: "gh", ExitCode: 3}); got != "gh exited with status 3" {
		t.Fatalf("commandErrorText = %q, want gh fallback", got)
	}
}

func TestRequestCoderabbitReviewDefaultsMissingSeams(t *testing.T) {
	fake := newSweepFake()
	var stdout, stderr bytes.Buffer

	status := RequestReview(
		context.Background(),
		RequestReviewOptions{SettleWindow: 900 * time.Second},
		Deps{GH: fake},
		&stdout,
		&stderr,
	)

	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	assertSweepTimestampedLines(t, "stdout", stdout.String())
	if !strings.HasSuffix(stdout.String(), sweepNothingNoCandidate+"\n") {
		t.Errorf("stdout = %q, want the nothing line", stdout.String())
	}
}
