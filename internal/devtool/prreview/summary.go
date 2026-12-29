package prreview

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
)

const (
	CodeRabbitCheckRunName    = "CodeRabbit"
	CodeRabbitCheckRunAppSlug = "coderabbitai"
)

const (
	checkBucketPass        = "pass"
	checkBucketFail        = "fail"
	checkBucketPending     = "pending"
	checkBucketSkipping    = "skipping"
	checkBucketUnknown     = "unknown"
	reviewStatePending     = "PENDING"
	gateVerdictError       = "error"
	mergeStateConflicting  = "CONFLICTING"
	mergeStateUnknown      = "UNKNOWN"
	reviewDecisionNone     = "NONE"
	reviewDecisionApproved = "APPROVED"
)

var (
	coderabbitAuthorPattern = regexp.MustCompile(`^coderabbitai(\[bot\])?$`)
	summaryMarkerPattern    = regexp.MustCompile(
		`^<!--\s*This is an auto-generated comment: summarize by coderabbit\.ai\s*-->$`,
	)
	rateLimitMarkerPattern = regexp.MustCompile(
		`^<!--\s*This is an auto-generated comment: rate limited by coderabbit\.ai\s*-->$`,
	)
	rateLimitHeadingPattern     = regexp.MustCompile(`^>\s*##\s+Review limit reached\s*$`)
	riskStartPattern            = regexp.MustCompile(`^<!--\s*final_review_risk_start\s*-->$`)
	riskEndPattern              = regexp.MustCompile(`^<!--\s*final_review_risk_end\s*-->$`)
	coverageCapturePattern      = regexp.MustCompile(`^<!--\s*final_review_risk_coverage:\s*(\{[^}]*\})\s*-->$`)
	tooManyFilesPattern         = regexp.MustCompile(`^>\s*(?:#{1,6}\s*)?(?:\*\*)?Too many files!(?:\*\*)?(?:\s|$)`)
	fenceOpenPattern            = regexp.MustCompile("^ {0,3}(```|~~~)")
	indentedCodePattern         = regexp.MustCompile(`^(    |\t)`)
	inlineCodePattern           = regexp.MustCompile("`[^`]*`")
	htmlTagPattern              = regexp.MustCompile(`<[^>]*>`)
	coderabbitTriggerPattern    = regexp.MustCompile(`@coderabbitai (full )?review`)
	sectionHeadingPattern       = regexp.MustCompile(`^\s*#+\s|^---|^[A-Za-z][^:]*:\s*$`)
	promptFindingsStartPattern  = regexp.MustCompile(`(?i)^[A-Za-z][^:]* (findings|comments):\s*$`)
	reviewCommentsAtPattern     = regexp.MustCompile(`(?i)^Review comments at `)
	summaryFindingsStartPattern = regexp.MustCompile(`^\*\*(Architecture findings|Retained concerns)\*\*\s*$`)
	summaryBulletPattern        = regexp.MustCompile(`^\s*- `)
	failedPreMergeStartPattern  = regexp.MustCompile(`(?i)^Failed pre-merge checks:\s*$`)
	failedCheckCapturePattern   = regexp.MustCompile(`^-\s*([^:\n]+):`)
	renderedFailedCheckPattern  = regexp.MustCompile(`pre-merge-checks-(warning|failed)`)
	renderedTableWarningPattern = regexp.MustCompile(`pre-merge-checks-(?:warning|failed)[^)]*\)&nbsp;(.+?)\s*\|`)
	renderedTableRowPattern     = regexp.MustCompile(`^\s*\|([^|]+)\|`)
	renderedStrongPattern       = regexp.MustCompile(`<strong>([^<]+)</strong>`)
	threadTitleHeadingPattern   = regexp.MustCompile(`^#+\s`)
	threadTitleStripPattern     = regexp.MustCompile(`^#+\s*`)
	greptileMarkerPattern       = regexp.MustCompile(`^\s*<!--\s*greptile_summary\s*-->`)
	greptileMarkerStripPattern  = regexp.MustCompile(`^\s*<!--\s*greptile_summary\s*-->\s*`)
	greptileScorePattern        = regexp.MustCompile(`Confidence Score: ([0-9]+(?:\.[0-9]+)?/[0-9]+)`)
	greptileConfidencePattern   = regexp.MustCompile(`greptile_confidence_score:([0-9]+(?:\.[0-9]+)?)`)
	hexCommitPattern            = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// OutsideCode removes fenced, indented, and inline code from a markdown body,
// matching the trigger scan used for CodeRabbit requests.
func OutsideCode(body string) string {
	fence := ""
	var kept []string
	for line := range strings.SplitSeq(body, "\n") {
		switch {
		case fence != "":
			if closesCodeFence(line, fence) {
				fence = ""
			}
		case fenceOpenPattern.MatchString(line):
			fence = fenceOpenPattern.FindStringSubmatch(line)[1]
		case indentedCodePattern.MatchString(line):
		default:
			kept = append(kept, line)
		}
	}
	return inlineCodePattern.ReplaceAllString(strings.Join(kept, "\n"), "")
}

// closesCodeFence reports whether line closes a fence, allowing up to three
// leading spaces as markdown does.
func closesCodeFence(line, fence string) bool {
	for range 3 {
		line = strings.TrimPrefix(line, " ")
	}
	return strings.HasPrefix(line, fence)
}

// IsCodeRabbitTrigger reports whether body requests a CodeRabbit review outside
// code.
func IsCodeRabbitTrigger(body string) bool {
	return coderabbitTriggerPattern.MatchString(OutsideCode(body))
}

// IsCodeRabbitAuthor reports whether login is CodeRabbit's account.
func IsCodeRabbitAuthor(login string) bool {
	return coderabbitAuthorPattern.MatchString(login)
}

// IsCodeRabbitReviewCheckRun reports whether a check run represents a started
// CodeRabbit review rather than a skipped or rate-limited notice.
func IsCodeRabbitReviewCheckRun(name, appSlug, title string) bool {
	if name != CodeRabbitCheckRunName || appSlug != CodeRabbitCheckRunAppSlug {
		return false
	}
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return false
	}
	for _, prefix := range []string{
		"Review skipped",
		"Review paused",
		"No files to review",
		"Too many files to review",
		"Incremental review skipped",
		"Review rate limited",
	} {
		if strings.HasPrefix(trimmed, prefix) {
			return false
		}
	}
	return true
}

// GreptileSummaryFor reports whether body is Greptile's summary for sha.
//
//deadcode:ignore reason="stacked follow-up #1508 wires this from the Greptile waiter; remove the marker when it lands"
func GreptileSummaryFor(body, sha string) bool {
	if !greptileMarkerPattern.MatchString(body) {
		return false
	}
	pattern := regexp.MustCompile(`(?i)last reviewed commit[^\n]*` + regexp.QuoteMeta(strings.ToLower(sha)))
	return pattern.MatchString(strings.ToLower(body))
}

//deadcode:ignore reason="stacked follow-up #1508 wires this from the Greptile waiter; remove the marker when it lands"
func greptileScore(body string) string {
	if match := greptileScorePattern.FindStringSubmatch(body); match != nil {
		return match[1]
	}
	if match := greptileConfidencePattern.FindStringSubmatch(body); match != nil {
		return match[1]
	}
	return checkBucketUnknown
}

//deadcode:ignore reason="stacked follow-up #1508 wires this from the Greptile waiter; remove the marker when it lands"
func greptileAdoptionBody(summary, sha string) (string, string) {
	score := greptileScore(summary)
	cleaned := greptileMarkerStripPattern.ReplaceAllString(summary, "")
	body := "## Greptile review\n\n- Confidence score: " + score +
		"\n- Reviewed commit: " + sha + "\n\n" + cleaned
	return score, body
}

func unquotedLines(body string) []string {
	fence := ""
	var lines []string
	for line := range strings.SplitSeq(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) && strings.TrimSpace(strings.TrimPrefix(trimmed, fence)) == "" {
				fence = ""
			}
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, "```"):
			fence = "```"
		case strings.HasPrefix(trimmed, "~~~"):
			fence = "~~~"
		default:
			lines = append(lines, line)
		}
	}
	return lines
}

func summaryMarker(body string) bool {
	return slices.ContainsFunc(unquotedLines(body), summaryMarkerPattern.MatchString)
}

func rateLimitNotice(body string) bool {
	for _, line := range unquotedLines(body) {
		if rateLimitMarkerPattern.MatchString(line) || rateLimitHeadingPattern.MatchString(line) {
			return true
		}
	}
	return false
}

func riskLines(body string) []string {
	inside := false
	var lines []string
	for _, line := range unquotedLines(body) {
		switch {
		case riskStartPattern.MatchString(line):
			inside = true
		case riskEndPattern.MatchString(line):
			inside = false
		case inside:
			lines = append(lines, line)
		}
	}
	return lines
}

// CodeRabbitSummaryCommit returns the reviewed commit a CodeRabbit summary
// issue comment covers, or "" when the comment is not a reviewed summary.
func CodeRabbitSummaryCommit(body string) string {
	if rateLimitNotice(body) {
		return ""
	}
	return CodeRabbitReviewedCommit(body)
}

// CodeRabbitReviewedCommit returns the reviewed commit recorded in a CodeRabbit
// summary comment's risk block, even when the comment also carries a no-review
// notice.
func CodeRabbitReviewedCommit(body string) string {
	if !summaryMarker(body) {
		return ""
	}
	commit := ""
	for _, line := range riskLines(body) {
		match := coverageCapturePattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		var coverage struct {
			Kind            string `json:"kind"`
			CoveredCommitID string `json:"coveredCommitId"`
		}
		if err := json.Unmarshal([]byte(match[1]), &coverage); err != nil {
			continue
		}
		if coverage.Kind == "reviewed" && hexCommitPattern.MatchString(coverage.CoveredCommitID) {
			commit = coverage.CoveredCommitID
		}
	}
	return commit
}

// CodeRabbitNoticeKind reports whether body is a CodeRabbit rate-limit or
// too-many-files notice and names its kind.
func CodeRabbitNoticeKind(body string) string {
	tooMany := false
	rateLimited := false
	for _, line := range unquotedLines(body) {
		if tooManyFilesPattern.MatchString(line) {
			tooMany = true
		}
		if rateLimitMarkerPattern.MatchString(line) || rateLimitHeadingPattern.MatchString(line) {
			rateLimited = true
		}
	}
	switch {
	case tooMany:
		return "too-many-files"
	case rateLimited:
		return "rate-limit"
	default:
		return ""
	}
}

func sectionHeading(line string) bool {
	return sectionHeadingPattern.MatchString(line)
}

func promptBlock(body string) string {
	lines := strings.Split(body, "\n")
	index := -1
	for i, line := range lines {
		if strings.Contains(line, "Prompt to fix all issues") {
			index = i
			break
		}
	}
	if index == -1 {
		return ""
	}
	rest := strings.Join(lines[index+1:], "\n")
	parts := strings.Split(rest, "```")
	if len(parts) < 2 {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

func promptFindings(prompt string) []string {
	inFindings := false
	current := ""
	hasCurrent := false
	var findings []string
	flush := func() {
		if hasCurrent {
			findings = append(findings, current)
			hasCurrent = false
		}
	}
	for line := range strings.SplitSeq(prompt, "\n") {
		switch {
		case promptFindingsStartPattern.MatchString(line):
			inFindings = true
		case reviewCommentsAtPattern.MatchString(line):
			flush()
		case sectionHeading(line):
			inFindings = false
			flush()
		case inFindings && strings.HasPrefix(line, "- "):
			flush()
			current = strings.TrimPrefix(line, "- ")
			hasCurrent = true
		default:
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				current += " " + trimmed
			}
		}
	}
	flush()
	return findings
}

func summaryFindings(body string) []string {
	inside := false
	current := ""
	hasCurrent := false
	var findings []string
	flush := func() {
		if hasCurrent {
			findings = append(findings, current)
			hasCurrent = false
		}
	}
	for line := range strings.SplitSeq(body, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case summaryFindingsStartPattern.MatchString(line):
			inside = true
		case trimmed == "" || strings.HasPrefix(line, "**") || strings.HasPrefix(line, "<"):
			flush()
			inside = false
		case inside && summaryBulletPattern.MatchString(line):
			flush()
			current = strings.TrimSpace(summaryBulletPattern.ReplaceAllString(line, ""))
			hasCurrent = true
		default:
			current += " " + trimmed
		}
	}
	flush()
	return findings
}

func failedPreMergeChecks(body, prompt string) []string {
	if checks := promptFailedPreMergeChecks(prompt); len(checks) > 0 {
		return checks
	}
	return renderedFailedPreMergeChecks(body)
}

func promptFailedPreMergeChecks(prompt string) []string {
	var checks []string
	inside := false
	for line := range strings.SplitSeq(prompt, "\n") {
		switch {
		case failedPreMergeStartPattern.MatchString(line):
			inside = true
		case sectionHeading(line):
			inside = false
		case inside:
			if match := failedCheckCapturePattern.FindStringSubmatch(line); match != nil {
				checks = append(checks, strings.TrimSpace(match[1]))
			}
		}
	}
	return checks
}

func renderedFailedPreMergeChecks(body string) []string {
	var rendered []string
	for line := range strings.SplitSeq(body, "\n") {
		if !renderedFailedCheckPattern.MatchString(line) {
			continue
		}
		name := renderedCheckName(line)
		name = strings.TrimSpace(htmlTagPattern.ReplaceAllString(name, ""))
		if name != "" {
			rendered = append(rendered, name)
		}
	}
	return rendered
}

func renderedCheckName(line string) string {
	if strings.HasPrefix(strings.TrimLeft(line, " \t"), "|") {
		if match := renderedTableWarningPattern.FindStringSubmatch(line); match != nil {
			return match[1]
		}
		if match := renderedTableRowPattern.FindStringSubmatch(line); match != nil {
			return match[1]
		}
		return ""
	}
	if match := renderedStrongPattern.FindStringSubmatch(line); match != nil {
		return match[1]
	}
	return ""
}

func checkBucket(typename, status, conclusion, state string) string {
	switch typename {
	case "CheckRun":
		switch {
		case status != "COMPLETED":
			return checkBucketPending
		case conclusion == "SUCCESS":
			return checkBucketPass
		case conclusion == "SKIPPED" || conclusion == "NEUTRAL":
			return checkBucketSkipping
		case conclusion == "FAILURE" || conclusion == "CANCELLED" || conclusion == "TIMED_OUT" ||
			conclusion == "ACTION_REQUIRED" || conclusion == "STARTUP_FAILURE" || conclusion == "STALE":
			return checkBucketFail
		default:
			return checkBucketUnknown
		}
	case "StatusContext":
		switch state {
		case "SUCCESS":
			return checkBucketPass
		case reviewStatePending, "EXPECTED":
			return checkBucketPending
		case "FAILURE", "ERROR":
			return checkBucketFail
		default:
			return checkBucketUnknown
		}
	default:
		return checkBucketUnknown
	}
}

type reviewCandidate struct {
	author      string
	state       string
	commitID    string
	submittedAt string
	body        string
	fromReview  bool
}

type reviewBody struct {
	Author               string   `json:"author"`
	State                string   `json:"state"`
	CommitID             string   `json:"commit_id"`
	SubmittedAt          string   `json:"submitted_at"`
	AtHead               bool     `json:"at_head"`
	Body                 string   `json:"body"`
	Findings             []string `json:"findings"`
	FailedPreMergeChecks []string `json:"failed_pre_merge_checks"`
}

func selectReviewBody(reviews []stateReview, comments []gh.IssueComment, head string) *reviewBody {
	candidates := collectReviewCandidates(reviews, comments)
	if len(candidates) == 0 {
		return nil
	}
	target := head
	selected, found := latestReviewCandidate(candidates, func(candidate reviewCandidate) bool {
		return candidate.commitID == target && candidate.fromReview
	})
	if !found {
		selected, found = latestReviewCandidate(candidates, func(candidate reviewCandidate) bool {
			return candidate.commitID == target
		})
	}
	if !found {
		selected, found = latestReviewCandidate(candidates, func(candidate reviewCandidate) bool {
			return candidate.fromReview
		})
	}
	if !found {
		selected, _ = latestReviewCandidate(candidates, func(reviewCandidate) bool { return true })
	}
	return buildReviewBody(selected, head)
}

func collectReviewCandidates(reviews []stateReview, comments []gh.IssueComment) []reviewCandidate {
	candidates := make([]reviewCandidate, 0, len(reviews)+len(comments))
	for _, review := range reviews {
		login := review.Author.Login
		if !IsCodeRabbitAuthor(login) || strings.TrimSpace(review.Body) == "" {
			continue
		}
		candidates = append(candidates, reviewCandidate{
			author:      login,
			state:       review.State,
			commitID:    review.Commit.OID,
			submittedAt: review.SubmittedAt,
			body:        review.Body,
			fromReview:  true,
		})
	}
	for _, comment := range comments {
		login := comment.User.Login
		if !IsCodeRabbitAuthor(login) {
			continue
		}
		commit := CodeRabbitSummaryCommit(comment.Body)
		if commit == "" {
			continue
		}
		submitted := comment.UpdatedAt
		if submitted == "" {
			submitted = comment.CreatedAt
		}
		candidates = append(candidates, reviewCandidate{
			author:      login,
			state:       "COMMENTED",
			commitID:    commit,
			submittedAt: submitted,
			body:        comment.Body,
			fromReview:  false,
		})
	}
	return candidates
}

func latestReviewCandidate(
	candidates []reviewCandidate,
	matches func(reviewCandidate) bool,
) (reviewCandidate, bool) {
	found := false
	var selected reviewCandidate
	for _, candidate := range candidates {
		if !matches(candidate) {
			continue
		}
		if candidate.submittedAt >= selected.submittedAt {
			selected = candidate
			found = true
		}
	}
	return selected, found
}

func buildReviewBody(candidate reviewCandidate, head string) *reviewBody {
	prompt := promptBlock(candidate.body)
	findings := promptFindings(prompt)
	if len(findings) == 0 && !candidate.fromReview {
		findings = summaryFindings(candidate.body)
	}
	if findings == nil {
		findings = []string{}
	}
	checks := failedPreMergeChecks(candidate.body, prompt)
	if checks == nil {
		checks = []string{}
	}
	return &reviewBody{
		Author:               candidate.author,
		State:                candidate.state,
		CommitID:             candidate.commitID,
		SubmittedAt:          candidate.submittedAt,
		AtHead:               candidate.commitID == head,
		Body:                 candidate.body,
		Findings:             findings,
		FailedPreMergeChecks: checks,
	}
}

func threadTitle(body string) string {
	for line := range strings.SplitSeq(body, "\n") {
		if threadTitleHeadingPattern.MatchString(line) {
			return htmlTagPattern.ReplaceAllString(threadTitleStripPattern.ReplaceAllString(line, ""), "")
		}
	}
	return ""
}
