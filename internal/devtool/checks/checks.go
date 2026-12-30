// Package checks implements the wait-for-checks command.
package checks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
)

const (
	bucketPass     = "pass"
	bucketFail     = "fail"
	bucketPending  = "pending"
	bucketSkipping = "skipping"
	bucketCancel   = "cancel"
)

// Options controls one wait-for-checks run.
type Options struct {
	PullRequest  int
	HeadSHA      string
	RequiredOnly bool
	Timeout      time.Duration
	Interval     time.Duration
	MaxBackoff   time.Duration
}

// Deps bundles the external seams the wait command uses.
type Deps struct {
	GH      gh.Runner
	Clock   poll.Clock
	Sleeper poll.Sleeper
}

// DefaultDeps returns production seams.
func DefaultDeps() Deps {
	return Deps{
		GH:      gh.Default(),
		Clock:   poll.Real{},
		Sleeper: poll.Real{},
	}
}

func (deps Deps) withDefaults() Deps {
	if deps.GH == nil {
		deps.GH = gh.Default()
	}
	if deps.Clock == nil {
		deps.Clock = poll.Real{}
	}
	if deps.Sleeper == nil {
		deps.Sleeper = poll.Real{}
	}
	return deps
}

type check struct {
	Name      string
	Bucket    string
	StartedAt string
}

type verdictKind int

const (
	verdictError verdictKind = iota
	verdictPending
	verdictPass
	verdictFail
)

type verdict struct {
	kind     verdictKind
	advisory []string
	failed   []string
}

type waiter struct {
	ctx      context.Context
	options  Options
	runner   gh.Runner
	sleeper  poll.Sleeper
	stdout   io.Writer
	stderr   io.Writer
	headSHA  string
	deadline poll.Deadline
	backoff  *poll.Backoff
}

// Wait polls a pull request's checks until the required checks settle or the
// timeout expires, returning the command's documented exit status.
func Wait(
	ctx context.Context,
	options Options,
	deps Deps,
	stdout, stderr io.Writer,
) int {
	if ctx == nil {
		ctx = context.Background()
	}
	deps = deps.withDefaults()
	current := &waiter{
		ctx:      ctx,
		options:  options,
		runner:   deps.GH,
		sleeper:  deps.Sleeper,
		stdout:   stdout,
		stderr:   stderr,
		headSHA:  strings.ToLower(options.HeadSHA),
		deadline: poll.NewDeadline(deps.Clock, options.Timeout),
		backoff:  poll.NewBackoff(options.Interval, options.MaxBackoff),
	}
	return current.run()
}

func (w *waiter) run() int {
	for {
		if !w.waitForHead() {
			return 1
		}
		result := checksVerdict(w.ctx, w.options, w.runner, w.deadline)
		if result.kind == verdictPending {
			w.backoff.Reset()
			if w.retry(
				w.options.Interval,
				fmt.Sprintf(
					"wait-for-checks: checks pending; retrying in %ds\n",
					wholeSeconds(w.options.Interval),
				),
			) {
				continue
			}
			return 1
		}
		if result.kind == verdictError {
			delay := w.backoff.Next()
			if w.retry(
				delay,
				fmt.Sprintf(
					"wait-for-checks: checks read failed (checks error); retrying in %ds\n",
					wholeSeconds(delay),
				),
			) {
				continue
			}
			return 1
		}
		retry, passed := w.settle(result)
		if retry {
			continue
		}
		if passed {
			return 0
		}
		return 1
	}
}

func (w *waiter) waitForHead() bool {
	for {
		head, err := readHead(w.ctx, w.runner, w.deadline, w.options.PullRequest)
		if err != nil {
			delay := w.backoff.Next()
			if !w.retry(
				delay,
				fmt.Sprintf(
					"wait-for-checks: could not read the head of PR #%d; retrying in %ds\n",
					w.options.PullRequest,
					wholeSeconds(delay),
				),
			) {
				return false
			}
			continue
		}
		if head != w.headSHA {
			fmt.Fprintf(
				w.stderr,
				"wait-for-checks: PR #%d head is %s, not %s; wait for the push to be visible\n",
				w.options.PullRequest,
				head,
				w.headSHA,
			)
			return false
		}
		return true
	}
}

func (w *waiter) settle(result verdict) (bool, bool) {
	headAfter, err := readHead(w.ctx, w.runner, w.deadline, w.options.PullRequest)
	if err != nil {
		delay := w.backoff.Next()
		return w.retry(
			delay,
			fmt.Sprintf(
				"wait-for-checks: could not read the head of PR #%d after reading checks; retrying in %ds\n",
				w.options.PullRequest,
				wholeSeconds(delay),
			),
		), false
	}
	if headAfter != w.headSHA {
		fmt.Fprintf(
			w.stderr,
			"wait-for-checks: PR #%d head moved from %s to %s during the wait; rerun for the new head\n",
			w.options.PullRequest,
			w.headSHA,
			headAfter,
		)
		return false, false
	}
	if result.kind == verdictPass {
		writePass(w.stdout, w.options.RequiredOnly, w.headSHA, result.advisory)
		return false, true
	}
	fmt.Fprintf(
		w.stderr,
		"wait-for-checks: a check failed at %s: %s\n",
		w.headSHA,
		strings.Join(result.failed, ","),
	)
	return false, false
}

func (w *waiter) retry(delay time.Duration, message string) bool {
	fmt.Fprint(w.stderr, message)
	return sleepBounded(w.ctx, w.sleeper, w.deadline, delay, w.options.Timeout, w.stderr)
}

func writePass(stdout io.Writer, requiredOnly bool, headSHA string, advisory []string) {
	switch {
	case requiredOnly:
		fmt.Fprintf(stdout, "checks: required checks pass at %s\n", headSHA)
	case len(advisory) > 0:
		fmt.Fprintf(
			stdout,
			"checks: required checks pass at %s; advisory: %s\n",
			headSHA,
			strings.Join(advisory, ","),
		)
	default:
		fmt.Fprintf(stdout, "checks: all pass at %s\n", headSHA)
	}
}

func sleepBounded(
	ctx context.Context,
	sleeper poll.Sleeper,
	deadline poll.Deadline,
	delay, timeout time.Duration,
	stderr io.Writer,
) bool {
	remaining := deadline.Remaining()
	if remaining <= 0 {
		fmt.Fprintf(
			stderr,
			"wait-for-checks: timed out after %ds before every check settled\n",
			wholeSeconds(timeout),
		)
		return false
	}
	delay = min(delay, remaining)
	return sleeper.Sleep(ctx, delay) == nil
}

func wholeSeconds(duration time.Duration) int64 {
	return int64(duration / time.Second)
}

func readHead(
	ctx context.Context,
	runner gh.Runner,
	deadline poll.Deadline,
	pr int,
) (string, error) {
	childCtx, cancel := context.WithTimeout(ctx, deadline.ChildBudget())
	defer cancel()
	value, err := gh.PullRequestHead(childCtx, runner, pr)
	if err != nil {
		return "", err
	}
	head := strings.NewReplacer("\r", "", "\n", "").Replace(value)
	if head == "" {
		return "", errors.New("empty head")
	}
	return head, nil
}

func runChecksRead(
	ctx context.Context,
	options Options,
	runner gh.Runner,
	deadline poll.Deadline,
	required bool,
) (string, error) {
	args := []string{"pr", "checks", strconv.Itoa(options.PullRequest)}
	if required {
		args = append(args, "--required")
	}
	args = append(args, "--json", "name,bucket,startedAt")
	childCtx, cancel := context.WithTimeout(ctx, deadline.ChildBudget())
	defer cancel()
	return runner.Run(childCtx, args...)
}

func checksVerdict(
	ctx context.Context,
	options Options,
	runner gh.Runner,
	deadline poll.Deadline,
) verdict {
	var allOutput, requiredOutput string
	if options.RequiredOnly {
		output, err := runChecksRead(ctx, options, runner, deadline, true)
		if err != nil {
			// gomutants:disable-next-line RETURN_ZERO reason="verdictError is the zero verdictKind, so *new(verdict) equals errorVerdict()"
			return errorVerdict()
		}
		allOutput = output
		requiredOutput = output
	} else {
		output, err := runChecksRead(ctx, options, runner, deadline, false)
		if err != nil {
			// gomutants:disable-next-line RETURN_ZERO reason="verdictError is the zero verdictKind, so *new(verdict) equals errorVerdict()"
			return errorVerdict()
		}
		allOutput = output
		required, err := runChecksRead(ctx, options, runner, deadline, true)
		if err != nil {
			// gomutants:disable-next-line RETURN_ZERO reason="verdictError is the zero verdictKind, so *new(verdict) equals errorVerdict()"
			return errorVerdict()
		}
		requiredOutput = required
	}
	all, err := parseChecks(allOutput)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="verdictError is the zero verdictKind, so *new(verdict) equals errorVerdict()"
		return errorVerdict()
	}
	required, _ := parseChecks(requiredOutput)
	return evaluateVerdict(all, required, options.RequiredOnly)
}

// LatestBucket reads the latest bucket for the named check at the pull
// request's current head. found is false when no check with that name reports.
func LatestBucket(ctx context.Context, runner gh.Runner, pullRequest int, name string) (string, bool, error) {
	output, err := runner.Run(
		ctx,
		"pr",
		"checks",
		strconv.Itoa(pullRequest),
		"--json",
		"name,bucket,startedAt",
	)
	if err != nil {
		return "", false, err
	}
	entries, err := parseChecks(output)
	if err != nil {
		return "", false, err
	}
	for _, entry := range latestChecks(entries) {
		if entry.Name == name {
			return entry.Bucket, true, nil
		}
	}
	return "", false, nil
}

func errorVerdict() verdict {
	// gomutants:disable-next-line RETURN_ZERO reason="verdictError is the zero verdictKind, so *new(verdict) equals errorVerdict()"
	return verdict{kind: verdictError, advisory: nil, failed: nil}
}

func pendingVerdict() verdict {
	return verdict{kind: verdictPending, advisory: nil, failed: nil}
}

func parseChecks(output string) ([]check, error) {
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(output), &raw); err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, errors.New("unrecognized checks payload")
	}
	parsed := make([]check, 0, len(raw))
	for _, entry := range raw {
		name, err := decodeRequiredString(entry, "name")
		if err != nil {
			return nil, err
		}
		bucket, err := decodeRequiredString(entry, "bucket")
		if err != nil {
			return nil, err
		}
		switch bucket {
		case bucketPass, bucketFail, bucketPending, bucketSkipping, bucketCancel:
		default:
			return nil, errors.New("unrecognized check bucket")
		}
		startedAt := ""
		if rawStarted, ok := entry["startedAt"]; ok {
			if err := json.Unmarshal(rawStarted, &startedAt); err != nil {
				return nil, err
			}
		}
		parsed = append(parsed, check{Name: name, Bucket: bucket, StartedAt: startedAt})
	}
	return parsed, nil
}

func decodeRequiredString(entry map[string]json.RawMessage, key string) (string, error) {
	raw, ok := entry[key]
	if !ok {
		return "", fmt.Errorf("missing %s", key)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", fmt.Errorf("%s is not a string", key)
	}
	var value string
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return "", err
	}
	return value, nil
}

func latestChecks(entries []check) []check {
	latestByName := make(map[string]check)
	for _, entry := range entries {
		existing, ok := latestByName[entry.Name]
		if !ok || candidateSupersedes(entry.StartedAt, existing.StartedAt) {
			latestByName[entry.Name] = entry
		}
	}
	names := slices.Sorted(maps.Keys(latestByName))
	latest := make([]check, 0, len(names))
	for _, name := range names {
		latest = append(latest, latestByName[name])
	}
	return latest
}

// candidateSupersedes reports whether a check with candidate startedAt replaces
// one with existing startedAt: the later start wins, an empty startedAt (a
// queued replacement) sorts newest, and a tie keeps the later entry.
func candidateSupersedes(candidate, existing string) bool {
	if candidate == "" {
		return true
	}
	if existing == "" {
		return false
	}
	return candidate >= existing
}

func evaluateVerdict(all, required []check, requiredOnly bool) verdict {
	allLatest := latestChecks(all)
	requiredLatest := latestChecks(required)
	if len(requiredLatest) == 0 {
		// gomutants:disable-next-line RETURN_ZERO reason="verdictError is the zero verdictKind, so *new(verdict) equals errorVerdict()"
		return errorVerdict()
	}
	requiredNames := make(map[string]struct{}, len(requiredLatest))
	failed := make([]string, 0)
	for _, entry := range requiredLatest {
		requiredNames[entry.Name] = struct{}{}
		if entry.Bucket == bucketFail || entry.Bucket == bucketCancel {
			failed = append(failed, entry.Name)
		}
	}
	if len(failed) > 0 {
		return verdict{kind: verdictFail, advisory: nil, failed: failed}
	}
	for _, entry := range allLatest {
		if entry.Bucket == bucketPending {
			return pendingVerdict()
		}
	}
	for _, entry := range requiredLatest {
		if entry.Bucket == bucketPending {
			return pendingVerdict()
		}
	}
	if requiredOnly {
		return verdict{kind: verdictPass, advisory: nil, failed: nil}
	}
	advisory := make([]string, 0)
	for _, entry := range allLatest {
		if entry.Bucket != bucketFail && entry.Bucket != bucketCancel {
			continue
		}
		if _, isRequired := requiredNames[entry.Name]; isRequired {
			continue
		}
		advisory = append(advisory, entry.Name+"="+entry.Bucket)
	}
	return verdict{kind: verdictPass, advisory: advisory, failed: nil}
}
