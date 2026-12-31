package backport

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
	"github.com/inoio/agents-sandbox/internal/devtool/release"
)

// AuditOptions are the resolved inputs for one backport audit run.
type AuditOptions struct {
	Repo          string
	DefaultBranch string
	Label         string
	GraceSeconds  int64
	NowEpoch      int64
	PageLimit     int
}

type auditPull struct {
	Number      int    `json:"number"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	MergedAt    string `json:"mergedAt"`
	Body        string `json:"body"`
	State       string `json:"state"`
	MergeCommit struct {
		OID string `json:"oid"`
	} `json:"mergeCommit"`
}

type pullReference int

func (r *pullReference) UnmarshalJSON(data []byte) error {
	var number int
	if err := json.Unmarshal(data, &number); err == nil {
		*r = pullReference(number)
		return nil
	}
	var object struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(data, &object); err != nil {
		return err
	}
	*r = pullReference(object.Number)
	return nil
}

type auditIssue struct {
	Number                         int             `json:"number"`
	ClosedByPullRequestsReferences []pullReference `json:"closedByPullRequestsReferences"`
}

// RunAuditContext reports merged needs-backport PRs missing from the newest
// release line, threads cancellation through its gh calls, and returns the
// script-compatible exit status.
func RunAuditContext(ctx context.Context, options AuditOptions, stdout, stderr io.Writer) int {
	if !git.IsRepositoryContext(ctx, gitRunner, options.Repo) {
		fmt.Fprintf(stderr, "backport-audit: not a git repository: %s\n", options.Repo)
		return 2
	}
	releaseOutput, err := gitRunner.Run(
		ctx,
		options.Repo,
		"for-each-ref",
		"--format=%(refname)",
		"refs/heads/release/*",
		"refs/remotes/origin/release/*",
	)
	if err != nil {
		writeGitFailure(stderr, err)
		return proc.ExitStatus(err)
	}
	branch, found := release.LatestBranchFromOutput(releaseOutput)
	if !found {
		fmt.Fprintln(stdout, "backport-audit: no release branch; nothing to audit")
		return 0
	}

	merged, status := expectedPulls(ctx, options, stderr)
	if status != 0 {
		return status
	}
	if len(merged) == 0 {
		return 0
	}
	branchIDs, err := git.PatchIDsContext(ctx, gitRunner, options.Repo, branch.Ref)
	if err != nil {
		writeGitFailure(stderr, err)
		return proc.ExitStatus(err)
	}
	openBackports, status := backportList(ctx, options, branch.Name, "open", "gh pr list (open backports)", stderr)
	if status != 0 {
		return status
	}
	mergedBackports, status := backportList(
		ctx,
		options,
		branch.Name,
		"merged",
		"gh pr list (merged backports)",
		stderr,
	)
	if status != 0 {
		return status
	}

	var debts []Debt
	for _, pull := range merged {
		if withinGrace(options, pull.MergedAt) || isClearedByMerged(pull, mergedBackports) {
			continue
		}
		missing, status := missingCommitCount(ctx, options.Repo, pull, branchIDs, stderr)
		if status != 0 {
			return status
		}
		if missing > 0 {
			debts = append(debts, Debt{
				Number:  pull.Number,
				Title:   pull.Title,
				URL:     pull.URL,
				Missing: missing,
				OpenURL: openAnnotation(pull, openBackports),
			})
		}
	}
	if len(debts) == 0 {
		return 0
	}
	for _, debt := range debts {
		fmt.Fprintln(stdout, debt.Line())
	}
	return 1
}

func expectedPulls(ctx context.Context, options AuditOptions, stderr io.Writer) ([]auditPull, int) {
	limit := strconv.Itoa(options.PageLimit)
	prLabeled, status := pullList(
		ctx,
		stderr,
		"gh pr list (merged, labeled)",
		options.PageLimit,
		"pr", "list", "--state", "merged", "--base", options.DefaultBranch, "--label", options.Label,
		"--json", "number,title,url,mergedAt,mergeCommit", "--limit", limit,
	)
	if status != 0 {
		return nil, status
	}
	issueLabeled, status := issueLabeledPulls(ctx, options, stderr)
	if status != 0 {
		return nil, status
	}
	var merged []auditPull
	seen := make(map[int]struct{})
	for _, pull := range append(prLabeled, issueLabeled...) {
		if _, duplicate := seen[pull.Number]; duplicate {
			continue
		}
		seen[pull.Number] = struct{}{}
		merged = append(merged, pull)
	}
	return merged, 0
}

func issueLabeledPulls(ctx context.Context, options AuditOptions, stderr io.Writer) ([]auditPull, int) {
	limit := strconv.Itoa(options.PageLimit)
	issuesOutput, err := ghRunner.Run(ctx,
		"issue", "list", "--state", "all", "--label", options.Label,
		"--json", "number,closedByPullRequestsReferences", "--limit", limit,
	)
	if err != nil {
		return nil, writeGHFailure(stderr, err)
	}
	var issues []auditIssue
	if err = json.Unmarshal([]byte(issuesOutput), &issues); err != nil {
		return nil, writeDecodeFailure(stderr, err)
	}
	if status := requireCompletePage(stderr, "gh issue list (labeled)", len(issues), options.PageLimit); status != 0 {
		return nil, status
	}
	issueNumbers := make(map[int]struct{})
	for _, issue := range issues {
		for _, reference := range issue.ClosedByPullRequestsReferences {
			issueNumbers[int(reference)] = struct{}{}
		}
	}
	referenced := slices.Sorted(maps.Keys(issueNumbers))
	var issueLabeled []auditPull
	for _, number := range referenced {
		output, viewErr := ghRunner.Run(ctx,
			"pr", "view", strconv.Itoa(number),
			"--json", "number,title,url,mergedAt,mergeCommit,state",
		)
		if viewErr != nil {
			return nil, writeGHFailure(stderr, viewErr)
		}
		var pull auditPull
		if viewErr = json.Unmarshal([]byte(output), &pull); viewErr != nil {
			return nil, writeDecodeFailure(stderr, viewErr)
		}
		if pull.State == "MERGED" {
			issueLabeled = append(issueLabeled, pull)
		}
	}
	return issueLabeled, 0
}

func pullList(ctx context.Context, stderr io.Writer, source string, pageLimit int, args ...string) ([]auditPull, int) {
	output, err := ghRunner.Run(ctx, args...)
	if err != nil {
		return nil, writeGHFailure(stderr, err)
	}
	var pulls []auditPull
	if err = json.Unmarshal([]byte(output), &pulls); err != nil {
		return nil, writeDecodeFailure(stderr, err)
	}
	if status := requireCompletePage(stderr, source, len(pulls), pageLimit); status != 0 {
		return nil, status
	}
	return pulls, 0
}

func backportList(
	ctx context.Context,
	options AuditOptions,
	branchName, state, source string,
	stderr io.Writer,
) ([]auditPull, int) {
	return pullList(
		ctx,
		stderr,
		source,
		options.PageLimit,
		"pr", "list", "--state", state, "--base", branchName,
		"--json", "number,url,body", "--limit", strconv.Itoa(options.PageLimit),
	)
}

func withinGrace(options AuditOptions, mergedAt string) bool {
	parsed, err := time.Parse(time.RFC3339, mergedAt)
	if err != nil {
		return false
	}
	return options.NowEpoch-parsed.Unix() < options.GraceSeconds
}

func missingCommitCount(
	ctx context.Context,
	repo string,
	pull auditPull,
	branchIDs map[string]struct{},
	stderr io.Writer,
) (int, int) {
	mergeOID := pull.MergeCommit.OID
	if mergeOID == "" {
		return 0, 0
	}
	if !git.CommitExistsContext(ctx, gitRunner, repo, mergeOID) {
		fmt.Fprintf(
			stderr,
			"backport-audit: merge commit %s for PR #%d is not in the local clone; fetch origin and the release branches, then rerun\n",
			mergeOID,
			pull.Number,
		)
		return 0, 2
	}
	commits, err := git.LogHashesContext(ctx, gitRunner, repo, mergeOID+"^1.."+mergeOID)
	if err != nil {
		writeGitFailure(stderr, err)
		fmt.Fprintf(
			stderr,
			"backport-audit: could not read the commits of PR #%d (merge commit %s); fetch and rerun\n",
			pull.Number, mergeOID,
		)
		return 0, 2
	}
	missing := 0
	for _, sha := range commits {
		patchID, err := git.PatchIDContext(ctx, gitRunner, repo, sha)
		if err != nil {
			writeGitFailure(stderr, err)
			fmt.Fprintf(
				stderr,
				"backport-audit: could not read the patch-id of %s (PR #%d); fetch and rerun\n",
				sha, pull.Number,
			)
			return 0, 2
		}
		if patchID == "" {
			continue
		}
		if _, present := branchIDs[patchID]; !present {
			missing++
		}
	}
	return missing, 0
}

func requireCompletePage(stderr io.Writer, source string, count, limit int) int {
	if count < limit {
		return 0
	}
	fmt.Fprintf(
		stderr,
		"backport-audit: %s returned %d rows, at the --limit %d cap; the set is truncated, so this run cannot be trusted as clean\n",
		source,
		count,
		limit,
	)
	return 2
}

func isClearedByMerged(pull auditPull, backports []auditPull) bool {
	for _, backport := range backports {
		if BodyReferences(backport.Body, pull.Number, pull.URL) {
			return true
		}
	}
	return false
}

func openAnnotation(pull auditPull, backports []auditPull) string {
	for _, backport := range backports {
		if BodyReferences(backport.Body, pull.Number, pull.URL) {
			return backport.URL
		}
	}
	return ""
}

func writeGHFailure(stderr io.Writer, err error) int {
	if text := proc.Stderr(err); text != "" {
		_, _ = io.WriteString(stderr, text)
	}
	return proc.ExitStatus(err)
}

func writeGitFailure(stderr io.Writer, err error) {
	if text := proc.Stderr(err); text != "" {
		_, _ = io.WriteString(stderr, text)
	}
}

func writeDecodeFailure(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "backport-audit: could not decode gh output: %v\n", err)
	return 2
}
