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
	prStateOpen    = "OPEN"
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
	monitor  *Monitor
	sleeper  poll.Sleeper
	stdout   io.Writer
	stderr   io.Writer
	headSHA  string
	baseRef  string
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
		monitor:  NewMonitor(deps.GH),
		sleeper:  deps.Sleeper,
		stdout:   stdout,
		stderr:   stderr,
		headSHA:  strings.ToLower(options.HeadSHA),
		baseRef:  "",
		deadline: poll.NewDeadline(deps.Clock, options.Timeout),
		backoff:  poll.NewBackoff(options.Interval, options.MaxBackoff),
	}
	return current.run()
}

func (w *waiter) run() int {
	for {
		ref, ok := w.waitForHead()
		if !ok {
			return 1
		}
		result := checksVerdict(w.ctx, w.options, w.monitor, ref, w.deadline)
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

func (w *waiter) waitForHead() (gh.PullRequestRef, bool) {
	for {
		ref, err := readRef(w.ctx, w.runner, w.deadline, w.options.PullRequest)
		if err != nil {
			delay := w.backoff.Next()
			if !w.retry(
				delay,
				fmt.Sprintf(
					"wait-for-checks: could not read the head or base of PR #%d; retrying in %ds\n",
					w.options.PullRequest,
					wholeSeconds(delay),
				),
			) {
				return gh.PullRequestRef{}, false
			}
			continue
		}
		if !w.requireOpen(ref) {
			return gh.PullRequestRef{}, false
		}
		if ref.HeadSHA != w.headSHA {
			fmt.Fprintf(
				w.stderr,
				"wait-for-checks: PR #%d head is %s, not %s; wait for the push to be visible\n",
				w.options.PullRequest,
				ref.HeadSHA,
				w.headSHA,
			)
			return gh.PullRequestRef{}, false
		}
		if !w.checkBase(ref) {
			return gh.PullRequestRef{}, false
		}
		return ref, true
	}
}

func (w *waiter) requireOpen(ref gh.PullRequestRef) bool {
	if ref.State == prStateOpen {
		return true
	}
	fmt.Fprintf(
		w.stderr,
		"wait-for-checks: PR #%d is %s, not %s; stopping\n",
		w.options.PullRequest,
		ref.State,
		prStateOpen,
	)
	return false
}

func (w *waiter) settle(result verdict) (bool, bool) {
	refAfter, err := readRef(w.ctx, w.runner, w.deadline, w.options.PullRequest)
	if err != nil {
		delay := w.backoff.Next()
		return w.retry(
			delay,
			fmt.Sprintf(
				"wait-for-checks: could not read the head or base of PR #%d after reading checks; retrying in %ds\n",
				w.options.PullRequest,
				wholeSeconds(delay),
			),
		), false
	}
	if !w.requireOpen(refAfter) {
		return false, false
	}
	if refAfter.HeadSHA != w.headSHA {
		fmt.Fprintf(
			w.stderr,
			"wait-for-checks: PR #%d head moved from %s to %s during the wait; rerun for the new head\n",
			w.options.PullRequest,
			w.headSHA,
			refAfter.HeadSHA,
		)
		return false, false
	}
	if !w.checkBase(refAfter) {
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

func (w *waiter) checkBase(ref gh.PullRequestRef) bool {
	if w.baseRef == "" {
		w.baseRef = ref.BaseRef
		return true
	}
	if ref.BaseRef != w.baseRef {
		fmt.Fprintf(
			w.stderr,
			"wait-for-checks: PR #%d base moved from %s to %s during the wait; rerun for the new base\n",
			w.options.PullRequest,
			w.baseRef,
			ref.BaseRef,
		)
		return false
	}
	return true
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

func readRef(
	ctx context.Context,
	runner gh.Runner,
	deadline poll.Deadline,
	pr int,
) (gh.PullRequestRef, error) {
	childCtx, cancel := context.WithTimeout(ctx, deadline.ChildBudget())
	defer cancel()
	ref, err := gh.PullRequestHeadAndBase(childCtx, runner, pr)
	if err != nil {
		return gh.PullRequestRef{}, err
	}
	ref.HeadSHA = strings.ToLower(strings.NewReplacer("\r", "", "\n", "").Replace(ref.HeadSHA))
	ref.BaseRef = strings.NewReplacer("\r", "", "\n", "").Replace(ref.BaseRef)
	if ref.State == "" {
		return gh.PullRequestRef{}, errors.New("empty state")
	}
	if ref.HeadSHA == "" {
		return gh.PullRequestRef{}, errors.New("empty head")
	}
	if ref.BaseRef == "" {
		return gh.PullRequestRef{}, errors.New("empty base branch")
	}
	return ref, nil
}

func checksVerdict(
	ctx context.Context,
	options Options,
	monitor *Monitor,
	ref gh.PullRequestRef,
	deadline poll.Deadline,
) verdict {
	childCtx, cancel := context.WithTimeout(ctx, deadline.ChildBudget())
	defer cancel()
	snapshot, err := monitor.Snapshot(childCtx, options.PullRequest, ref.BaseRef)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="verdictError is the zero verdictKind, so *new(verdict) equals errorVerdict()"
		return errorVerdict()
	}
	if snapshot.Required == RequiredFail {
		return verdict{kind: verdictFail, advisory: nil, failed: snapshot.FailedRequired}
	}
	if snapshot.Required == RequiredPending {
		return pendingVerdict()
	}
	if !options.RequiredOnly && snapshot.AnyPending {
		return pendingVerdict()
	}
	if options.RequiredOnly {
		return verdict{kind: verdictPass, advisory: nil, failed: nil}
	}
	return verdict{kind: verdictPass, advisory: snapshot.AdvisoryFailed, failed: nil}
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
