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
	runner gh.Runner,
	clock poll.Clock,
	sleeper poll.Sleeper,
	stdout, stderr io.Writer,
) int {
	if ctx == nil {
		ctx = context.Background()
	}
	if runner == nil {
		runner = gh.Default()
	}
	if clock == nil {
		clock = poll.Real{}
	}
	if sleeper == nil {
		sleeper = poll.Real{}
	}
	current := &waiter{
		ctx:      ctx,
		options:  options,
		runner:   runner,
		sleeper:  sleeper,
		stdout:   stdout,
		stderr:   stderr,
		headSHA:  strings.ToLower(options.HeadSHA),
		deadline: poll.NewDeadline(clock, options.Timeout),
		backoff:  poll.NewBackoff(options.Interval, options.MaxBackoff),
	}
	for {
		status, retry := current.attempt()
		if !retry {
			return status
		}
	}
}

func (w *waiter) attempt() (int, bool) {
	head, err := readHead(w.ctx, w.runner, w.deadline, w.options.PullRequest)
	if err != nil {
		delay := w.backoff.Next()
		return w.retry(
			delay,
			fmt.Sprintf(
				"wait-for-checks: could not read the head of PR #%d; retrying in %ds\n",
				w.options.PullRequest,
				wholeSeconds(delay),
			),
		)
	}
	if head != w.headSHA {
		fmt.Fprintf(
			w.stderr,
			"wait-for-checks: PR #%d head is %s, not %s; wait for the push to be visible\n",
			w.options.PullRequest,
			head,
			w.headSHA,
		)
		return 1, false
	}
	result := checksVerdict(w.ctx, w.options, w.runner, w.deadline)
	if result.kind == verdictPending {
		w.backoff.Reset()
		return w.retry(
			w.options.Interval,
			fmt.Sprintf(
				"wait-for-checks: checks pending; retrying in %ds\n",
				wholeSeconds(w.options.Interval),
			),
		)
	}
	if result.kind == verdictError {
		delay := w.backoff.Next()
		return w.retry(
			delay,
			fmt.Sprintf(
				"wait-for-checks: checks read failed (checks error); retrying in %ds\n",
				wholeSeconds(delay),
			),
		)
	}
	return w.finish(result)
}

func (w *waiter) retry(delay time.Duration, message string) (int, bool) {
	fmt.Fprint(w.stderr, message)
	if !sleepBounded(w.ctx, w.sleeper, w.deadline, delay, w.options.Timeout, w.stderr) {
		return 1, false
	}
	return 0, true
}

func (w *waiter) finish(result verdict) (int, bool) {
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
		)
	}
	if headAfter != w.headSHA {
		fmt.Fprintf(
			w.stderr,
			"wait-for-checks: PR #%d head moved from %s to %s during the wait; rerun for the new head\n",
			w.options.PullRequest,
			w.headSHA,
			headAfter,
		)
		return 1, false
	}
	if result.kind == verdictPass {
		writePass(w.stdout, w.options.RequiredOnly, w.headSHA, result.advisory)
		return 0, false
	}
	fmt.Fprintf(
		w.stderr,
		"wait-for-checks: a check failed at %s: %s\n",
		w.headSHA,
		strings.Join(result.failed, ","),
	)
	return 1, false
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
	if delay > remaining {
		delay = remaining
	}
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
			return errorVerdict()
		}
		allOutput = output
		requiredOutput = output
	} else {
		output, err := runChecksRead(ctx, options, runner, deadline, false)
		if err != nil {
			return errorVerdict()
		}
		allOutput = output
		required, err := runChecksRead(ctx, options, runner, deadline, true)
		if err != nil {
			return errorVerdict()
		}
		requiredOutput = required
	}
	all, err := parseChecks(allOutput)
	if err != nil {
		return errorVerdict()
	}
	required, err := parseChecks(requiredOutput)
	if err != nil {
		return errorVerdict()
	}
	return evaluateVerdict(all, required, options.RequiredOnly)
}

func errorVerdict() verdict {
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
			trimmed := bytes.TrimSpace(rawStarted)
			if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
				if err := json.Unmarshal(trimmed, &startedAt); err != nil {
					return nil, err
				}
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
	if candidate == existing {
		return true
	}
	if candidate == "" {
		return true
	}
	if existing == "" {
		return false
	}
	return candidate > existing
}

func evaluateVerdict(all, required []check, requiredOnly bool) verdict {
	allLatest := latestChecks(all)
	requiredLatest := latestChecks(required)
	if len(requiredLatest) == 0 {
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
