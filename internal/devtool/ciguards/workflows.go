package ciguards

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

var readWorkflowFile = os.ReadFile

func declaredEvents(ciContent string) []string {
	var events []string
	inOn := false
	for _, raw := range splitLines(ciContent) {
		line := commentTailPattern.ReplaceAllString(raw, "")
		if onLinePattern.MatchString(line) {
			inOn = true
			continue
		}
		if topLevelNonSpacePattern.MatchString(line) {
			inOn = false
		}
		if !inOn {
			continue
		}
		if match := onEventPattern.FindStringSubmatch(line); match != nil {
			events = append(events, match[1])
		}
	}
	return sortedUnique(events)
}

func usedEvents(ciContent string) []string {
	var events []string
	for _, line := range splitLines(ciContent) {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="regexp.FindAllStringSubmatch treats any negative n as all matches"
		for _, match := range eventComparisonPattern.FindAllStringSubmatch(line, -1) {
			events = append(events, match[1])
		}
	}
	return sortedUnique(events)
}

func (c *checker) checkEventConditions(ciContent string) {
	declared := declaredEvents(ciContent)
	for _, event := range usedEvents(ciContent) {
		if !containsLine(declared, event) {
			c.reportf(
				"ci.yml: github.event_name is compared to '%s', which is not declared in on:",
				event,
			)
		}
	}
}

func typesBlock(ciContent string) string {
	var output []string
	inPullRequest := false
	inTypes := false
	var typesIndent int
	for _, raw := range splitLines(ciContent) {
		line := commentTailPattern.ReplaceAllString(raw, "")
		if pullRequestLinePattern.MatchString(line) {
			inPullRequest = true
			continue
		}
		if twoSpaceNonSpacePattern.MatchString(line) {
			if inTypes {
				return joinLines(output)
			}
			inPullRequest = false
			continue
		}
		if inPullRequest && strings.Contains(line, "types:") {
			typesIndent = strings.Index(line, "types:")
			output = append(output, line)
			inTypes = true
			continue
		}
		if !inTypes {
			continue
		}
		first := firstNonSpaceIndex(line)
		if first <= typesIndent {
			return joinLines(output)
		}
		if typesBlockItemPattern.MatchString(line) {
			output = append(output, line)
		}
	}
	return joinLines(output)
}

func (c *checker) checkPullRequestTypes() {
	c.assertPullRequestTypes("ci.yml", ".github/workflows/ci.yml", true, true)
	c.assertPullRequestTypes("mutation.yml", ".github/workflows/mutation.yml", false, true)
	c.assertPullRequestTypes("codeql.yml", ".github/workflows/codeql.yml", false, true)
	c.assertPullRequestTypes("msb-pr.yml", ".github/workflows/msb-pr.yml", false, false)
}

func (c *checker) assertPullRequestTypes(label, relative string, requireLabeled, required bool) {
	path := c.path(relative)
	if !required && !isRegularFile(path) {
		return
	}
	block := typesBlock(readText(path))
	if block == "" {
		c.reportf(
			"%s: on.pull_request declares no types (the default types exclude ready_for_review)",
			label,
		)
		return
	}
	for _, defaultType := range []string{"opened", "synchronize", "reopened"} {
		pattern := regexp.MustCompile(`(^|[^a-z_])` + defaultType + `([^a-z_]|$)`)
		if !blockMatches(block, pattern) {
			c.reportf(
				"%s: on.pull_request.types omits the default type '%s' (declaring types: replaces the default set)",
				label,
				defaultType,
			)
		}
	}
	if !blockMatches(block, regexp.MustCompile(`(^|[^a-z_])ready_for_review([^a-z_]|$)`)) {
		c.reportf("%s: on.pull_request.types omits 'ready_for_review' (a draft marked ready would never run)", label)
	}
	if requireLabeled && !blockMatches(block, regexp.MustCompile(`(^|[^a-z_])labeled([^a-z_]|$)`)) {
		c.reportf(
			"%s: on.pull_request.types omits 'labeled', which opts a PR into the podman integration job",
			label,
		)
	}
}

const (
	jobLint                   = "lint"
	jobTest                   = "test"
	jobRace                   = "race"
	jobDeadcode               = "deadcode"
	jobVulncheck              = "vulncheck"
	jobHermetic               = "hermetic"
	jobIntegration            = "integration"
	jobIntegrationCacheWriter = "integration-cache-writer"
	jobIntegrationPodman      = "integration-podman"
)

var codeGatedJobs = []string{jobLint, jobTest, jobRace, jobDeadcode}

func (c *checker) checkFastPath(
	ctx context.Context,
	runner git.Runner,
	ci workflowJobs,
) {
	changesBlock := ci.block("changes")
	changelogBlock := ci.block("changelog")

	c.hasToken(changesBlock, "./scripts/devtool.sh event-base",
		"ci.yml: 'changes' does not call ./scripts/devtool.sh event-base (the merge-base must not be re-inlined)")
	c.hasToken(changelogBlock, "./scripts/devtool.sh event-base",
		"ci.yml: 'changelog' does not call ./scripts/devtool.sh event-base (the merge-base must not be re-inlined)")
	c.checkChangelogJob(changelogBlock)
	c.checkChangesStep(changesBlock)

	if pipes := changesPipes(changesBlock); len(pipes) > 0 {
		c.reportf(
			"ci.yml: 'changes' run body carries a pipe; keep the step pipe-free (a producer into an early exit fails under pipefail): %s",
			pipes[0],
		)
	}

	c.refuseEarlyExitReaderPipes(ctx, runner)
	c.checkDiffAndClassifierTokens(changesBlock, changelogBlock)
	c.checkJobNeeds(ci)
	c.checkMainPushExclusion(ci)
	c.checkJobLevelIf(ci)
	c.checkBodyStepGates(ci)
	c.checkIntegrationGates(ci)
}

func (c *checker) checkChangelogJob(changelogBlock string) {
	c.hasToken(changelogBlock, "actions/setup-go@",
		"ci.yml: 'changelog' is missing actions/setup-go before invoking devtool")
	c.hasToken(changelogBlock, "go-version-file: .go-version",
		"ci.yml: 'changelog' setup-go does not pin go-version-file: .go-version")
	c.hasToken(
		changelogBlock,
		"GH_PR_BASE_REF",
		"ci.yml: 'changelog' does not pass the pull request's own base (GH_PR_BASE_REF); a stacked PR would diff against the stack trunk",
	)
	if blockMatches(changelogBlock, stepLevelGithubShaPattern) {
		c.report(
			"ci.yml: 'changelog' sets a step-level GITHUB_SHA, which GitHub Actions ignores (pass PR_HEAD_SHA instead)",
		)
	}
	c.hasToken(
		changelogBlock,
		"PR_HEAD_SHA: ${{ github.event.pull_request.head.sha }}",
		"ci.yml: 'changelog' does not pass the pull request head as PR_HEAD_SHA; a stacked PR would diff the merge ref and pick up the trunk's changes",
	)
	c.hasToken(
		changelogBlock,
		`base=$(GITHUB_SHA="$PR_HEAD_SHA" ./scripts/devtool.sh event-base)`,
		"ci.yml: 'changelog' does not forward PR_HEAD_SHA as GITHUB_SHA to ./scripts/devtool.sh event-base; the resolver would read the merge ref",
	)
	if !blockMatches(changelogBlock, changelogHeadDiffPattern) {
		c.report("ci.yml: 'changelog' diff does not target PR_HEAD_SHA; a stacked PR would diff the merge ref")
	}
	c.hasToken(changelogBlock, "--changed-status /tmp/changed.txt",
		"ci.yml: 'changelog' does not pass the pull request's changed list with statuses")
	c.hasToken(changelogBlock, `--author "$PR_AUTHOR"`,
		"ci.yml: 'changelog' does not pass the pull request's author for the dependency-bot exemption")

	changelogIf := joinLines(matchingLines(changelogBlock, changelogIfPattern))
	if !blockMatches(changelogIf, regexp.MustCompile(`github.event_name == 'pull_request'`)) {
		c.report("ci.yml: 'changelog' does not run for a pull_request")
	}
	if !blockMatches(changelogIf, regexp.MustCompile(`github.event_name == 'merge_group'`)) {
		c.report("ci.yml: 'changelog' does not run for a merge_group")
	}

	shapeStep := fragmentShapeStep(changelogBlock)
	if !blockMatchesFixed(shapeStep, "./scripts/devtool.sh check-changelog .") {
		c.report(
			"ci.yml: 'changelog' merge-group step does not run shape-only ./scripts/devtool.sh check-changelog .",
		)
	}
	if blockMatches(shapeStep, shapeHasChangedPattern) {
		c.report("ci.yml: 'changelog' merge-group step runs the presence rule; the queue must check shape only")
	}
	c.checkChangelogPresenceStep(changelogBlock)
}

func (c *checker) checkChangesStep(changesBlock string) {
	c.hasToken(changesBlock, "./scripts/devtool.sh classify-changes",
		"ci.yml: 'changes' does not call ./scripts/devtool.sh classify-changes (classification must not be inline)")
	c.hasToken(changesBlock, "actions/setup-go@",
		"ci.yml: 'changes' is missing actions/setup-go before invoking devtool")
	c.hasToken(changesBlock, "go-version-file: .go-version",
		"ci.yml: 'changes' setup-go does not pin go-version-file: .go-version")
	if blockMatches(changesBlock, changesDiffFallbackPattern) {
		c.report("ci.yml: 'changes' keeps a 'git diff ... || true' that hides a failed diff")
	}
	c.checkChangesImageOutput(changesBlock)
}

func (c *checker) checkChangesImageOutput(changesBlock string) {
	c.hasToken(changesBlock, "image: ${{ steps.filter.outputs.image }}",
		"ci.yml: 'changes' does not expose the image output")
	c.hasToken(changesBlock, "s/^image=//p",
		"ci.yml: 'changes' does not parse the classifier's image output")
	c.hasToken(changesBlock, "image=false",
		"ci.yml: 'changes' does not initialize image=false")
	c.hasToken(changesBlock, `echo "image=$image"`,
		"ci.yml: 'changes' does not write the image output")
	if !blockMatches(changesFailClosedBlock(changesBlock), changesImageTruePattern) {
		c.report("ci.yml: 'changes' fail-closed branch is missing image=true")
	}
	if !blockMatches(changesTagBlock(changesBlock), changesImageTruePattern) {
		c.report("ci.yml: 'changes' refs/tags/ branch is missing image=true")
	}
}

func changesFailClosedBlock(changesBlock string) string {
	var output []string
	inClassify := false
	inElse := false
	for _, line := range splitLines(changesBlock) {
		if !inClassify && changesClassifyIfPattern.MatchString(line) {
			inClassify = true
			continue
		}
		if inClassify && strings.TrimSpace(line) == "else" {
			inElse = true
			continue
		}
		if inElse {
			if strings.TrimSpace(line) == "fi" {
				break
			}
			output = append(output, line)
		}
	}
	return joinLines(output)
}

func changesTagBlock(changesBlock string) string {
	var output []string
	inTag := false
	for _, line := range splitLines(changesBlock) {
		if !inTag && strings.Contains(line, "refs/tags/*") && strings.Contains(line, "if [[") {
			inTag = true
			continue
		}
		if inTag {
			if strings.TrimSpace(line) == "fi" {
				break
			}
			output = append(output, line)
		}
	}
	return joinLines(output)
}

func (c *checker) checkDiffAndClassifierTokens(changesBlock, changelogBlock string) {
	if !blockMatches(changesBlock, noRenamesDiffPattern) {
		c.report(
			"ci.yml: 'changes' git diff is missing --no-renames (a detected rename collapses to its destination and classifies as non-code)",
		)
	}
	if !blockMatches(changelogBlock, noRenamesDiffPattern) {
		c.report(
			"ci.yml: 'changelog' git diff is missing --no-renames (a detected rename hides the source path from the presence rule)",
		)
	}
	c.hasToken(
		changesBlock,
		"refs/tags/",
		"ci.yml: 'changes' is missing the forced-full-set rule refs/tags/ (a release tag must force code=true, harness=true, and image=true)",
	)
	c.hasToken(changesBlock, "harness: ${{ steps.filter.outputs.harness }}",
		"ci.yml: 'changes' does not expose the harness output")
	c.hasToken(changesBlock, "s/^harness=//p",
		"ci.yml: 'changes' does not parse the classifier's harness output")
}

func (c *checker) checkJobNeeds(ci workflowJobs) {
	for _, job := range codeGatedJobs {
		needs := joinLines(matchingLines(ci.block(job), jobNeedsPattern))
		if !strings.Contains(needs, "changes") {
			c.reportf("ci.yml: '%s' needs: does not include 'changes'", job)
		}
	}
}

func (c *checker) checkJobLevelIf(ci workflowJobs) {
	for _, job := range codeGatedJobs {
		jobIf := joinLines(matchingLines(ci.block(job), jobIfPattern))
		if !strings.Contains(jobIf, "!cancelled()") {
			c.reportf(
				"ci.yml: '%s' job-level if: is missing !cancelled() (a skipped required check reports Success)",
				job,
			)
		}
	}
}

func (c *checker) checkBodyStepGates(ci workflowJobs) {
	for _, job := range codeGatedJobs {
		gateCount := 0
		groupCount := 0
		for _, line := range splitLines(ci.block(job)) {
			if !strings.HasPrefix(line, "        if:") ||
				!strings.Contains(line, "needs.changes.outputs.code != 'false'") {
				continue
			}
			gateCount++
			if strings.Contains(line, "merge_group") {
				groupCount++
			}
		}
		if gateCount == 0 {
			c.reportf("ci.yml: '%s' body-step if: is missing needs.changes.outputs.code != 'false'", job)
			continue
		}
		if groupCount != gateCount {
			c.reportf(
				"ci.yml: '%s' body-step if: is missing merge_group on %d of %d gated step(s) (the gate must keep the merge queue running)",
				job,
				gateCount-groupCount,
				gateCount,
			)
		}
	}
}

func (c *checker) checkIntegrationGates(ci workflowJobs) {
	for _, job := range []string{jobIntegration, jobIntegrationCacheWriter, jobVulncheck} {
		c.hasToken(ci.block(job), "needs.changes.outputs.code != 'false'",
			"ci.yml: '"+job+"' if: is missing needs.changes.outputs.code != 'false'")
	}
}

func fragmentShapeStep(changelogBlock string) string {
	var output []string
	inStep := false
	for _, line := range splitLines(changelogBlock) {
		if fragmentShapeStepPattern.MatchString(line) {
			inStep = true
			continue
		}
		if inStep && anyStepNamePattern.MatchString(line) {
			break
		}
		if inStep {
			output = append(output, line)
		}
	}
	return joinLines(output)
}

func (c *checker) checkChangelogPresenceStep(changelogBlock string) {
	codeLines := make([]string, 0, len(splitLines(changelogBlock)))
	for _, line := range splitLines(changelogBlock) {
		codeLines = append(codeLines, commentTailPattern.ReplaceAllString(line, ""))
	}
	code := joinContinuations(joinLines(codeLines))
	presence := presenceCode(code)

	if !blockMatchesFixed(presence, "set -euo pipefail") {
		c.report("ci.yml: 'changelog' pull-request step does not enable errexit (set -euo pipefail)")
	}
	if blockMatches(presence, changelogBasePipePattern) {
		c.report("ci.yml: 'changelog' hides a failed base behind '||'")
	}
	if blockMatches(presence, changelogDiffPipePattern) {
		c.report("ci.yml: 'changelog' hides a failed diff behind '||'")
	}
	if blockMatches(presence, changelogDisableErrexitPattern) {
		c.report("ci.yml: 'changelog' disables errexit (set +e / set +o errexit)")
	}
}

func joinContinuations(content string) string {
	var output []string
	var builder strings.Builder
	for _, line := range splitLines(content) {
		if joined, ok := strings.CutSuffix(line, `\`); ok {
			builder.WriteString(joined)
			builder.WriteByte(' ')
			continue
		}
		builder.WriteString(line)
		output = append(output, builder.String())
		builder.Reset()
	}
	if builder.Len() > 0 {
		output = append(output, builder.String())
	}
	return joinLines(output)
}

func presenceCode(code string) string {
	var chunks []string
	var current strings.Builder
	started := false
	flush := func() {
		chunk := current.String()
		if presenceStepPattern.MatchString(chunk) {
			chunks = append(chunks, chunk)
		}
		current.Reset()
	}
	for _, line := range splitLines(code) {
		if stepNamePattern.MatchString(line) {
			if started {
				flush()
			}
			started = true
		}
		if started {
			current.WriteString(line)
			current.WriteByte('\n')
		}
	}
	if started {
		flush()
	}
	return strings.Join(chunks, "")
}

func changesPipes(changesBlock string) []string {
	var offending []string
	for _, line := range splitLines(changesBlock) {
		if strings.Contains(line, "pipe-guard: ok") {
			continue
		}
		if commentOnlyLinePattern.MatchString(line) {
			continue
		}
		if blockScalarHeaderPattern.MatchString(line) {
			continue
		}
		cleaned := strings.ReplaceAll(line, "||", "")
		if strings.Contains(cleaned, "|") {
			offending = append(offending, line)
		}
	}
	return offending
}

func (c *checker) checkWorkflowTimeouts() {
	workflowsDir := c.path(".github/workflows")
	entries, err := os.ReadDir(workflowsDir)
	if err != nil {
		c.reportf("cannot list .github/workflows: %v", err)
		return
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".yml") {
			continue
		}
		file := filepath.Join(workflowsDir, entry.Name())
		if !isRegularFile(file) {
			continue
		}
		data, readErr := readWorkflowFile(file)
		if readErr != nil {
			c.reportf("%s: cannot read workflow file: %v", entry.Name(), readErr)
			continue
		}
		for _, job := range workflowMissingTimeouts(string(data)) {
			c.reportf("%s: '%s' is missing a job-level timeout-minutes", entry.Name(), job)
		}
	}
}

func workflowMissingTimeouts(content string) []string {
	jobs := parseWorkflowJobs(content)
	var missing []string
	for _, name := range jobs.names() {
		block := jobs.block(name)
		if !blockMatches(block, timeoutUsesPattern) && !blockMatches(block, timeoutValuePattern) {
			missing = append(missing, name)
		}
	}
	return missing
}

func topLevelOnBlock(content string) string {
	var output []string
	inOn := false
	for _, line := range splitLines(content) {
		if strings.HasPrefix(line, "on:") {
			inOn = true
			output = append(output, line)
			continue
		}
		if topLevelNonSpaceNonComment.MatchString(line) {
			inOn = false
		}
		if inOn {
			output = append(output, line)
		}
	}
	return joinLines(output)
}

func (c *checker) assertBlockOn(fileName, content string) bool {
	for _, line := range splitLines(content) {
		match := topLevelOnLinePattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		value := match[1]
		if hash := strings.IndexByte(value, '#'); hash >= 0 {
			value = value[:hash]
		}
		value = strings.Join(strings.Fields(value), "")
		if value != "" {
			c.reportf("%s: has a flow-style on: mapping (declare triggers as a block mapping)", fileName)
			return false
		}
		return true
	}
	return true
}

func mappingChildKeys(block string) []string {
	lines := splitLines(block)
	if len(lines) == 0 {
		return nil
	}
	childIndent := -1
	var keys []string
	for _, raw := range lines[1:] {
		line := commentTailPattern.ReplaceAllString(raw, "")
		if strings.TrimSpace(line) == "" {
			continue
		}
		indent := leadingWhitespaceLength(line)
		if childIndent < 0 {
			childIndent = indent
		}
		if indent != childIndent {
			continue
		}
		rest := line[indent:]
		if !mappingChildKeyPattern.MatchString(rest) {
			continue
		}
		if colon := strings.IndexByte(rest, ':'); colon >= 0 {
			rest = strings.TrimRightFunc(rest[:colon], unicode.IsSpace)
		}
		rest = strings.TrimLeft(rest, "\"'")
		rest = strings.TrimRight(rest, "\"'")
		keys = append(keys, rest)
	}
	return keys
}

func onHasTrigger(onBlock string, triggers ...string) bool {
	keys := mappingChildKeys(onBlock)
	for _, trigger := range triggers {
		if slices.Contains(keys, trigger) {
			return true
		}
	}
	return false
}

func leadingWhitespaceLength(line string) int {
	for index, character := range line {
		if !unicode.IsSpace(character) {
			return index
		}
	}
	return len(line)
}

func containsTrimmedBlockLine(block, wanted string) bool {
	for _, line := range splitLines(block) {
		if strings.TrimSpace(line) == wanted {
			return true
		}
	}
	return false
}

func jobIfExpression(block string) string {
	var output []string
	inIf := false
	for _, line := range splitLines(block) {
		if jobIfPattern.MatchString(line) {
			inIf = true
		} else if inIf && jobLevelKeyPattern.MatchString(line) {
			break
		}
		if inIf {
			output = append(output, commentTailPattern.ReplaceAllString(line, ""))
		}
	}
	return joinLines(output)
}

var (
	ifPrefixPattern          = regexp.MustCompile(`^if:[[:space:]]*`)
	blockScalarMarkerPattern = regexp.MustCompile(`^[>|][-+0-9]*[[:space:]]*`)
	expressionOpenPattern    = regexp.MustCompile(`^\$\{\{[[:space:]]*`)
	expressionCloseCheck     = regexp.MustCompile(`\}\}[[:space:]]*$`)
	expressionCloseTrim      = regexp.MustCompile(`[[:space:]]*\}\}$`)
	whitespaceRunPattern     = regexp.MustCompile(`[[:space:]]+`)
)

func normalizeIfExpression(ifBlock string) string {
	joined := ""
	for _, line := range splitLines(ifBlock) {
		line = strings.TrimSpace(line)
		if joined == "" {
			joined = line
		} else {
			joined += " " + line
		}
	}
	joined = ifPrefixPattern.ReplaceAllString(joined, "")
	joined = blockScalarMarkerPattern.ReplaceAllString(joined, "")
	if strings.HasPrefix(joined, "${{") {
		joined = expressionOpenPattern.ReplaceAllString(joined, "")
		if expressionCloseCheck.MatchString(joined) {
			joined = expressionCloseTrim.ReplaceAllString(joined, "")
		}
	}
	joined = whitespaceRunPattern.ReplaceAllString(joined, " ")
	return strings.TrimSpace(joined)
}

func parensWrapWhole(expression string) bool {
	depth := 0
	for index := range len(expression) {
		switch expression[index] {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return false
			}
			if depth == 0 && index < len(expression)-1 {
				return false
			}
		}
	}
	return depth == 0
}

func ifHasClauseConjunct(expression, clause string) bool {
	sections, ok := splitIfConjuncts(expression)
	if !ok {
		return false
	}
	for _, candidate := range sections {
		if stripClauseParens(strings.TrimSpace(candidate)) == clause {
			return true
		}
	}
	return false
}

func splitIfConjuncts(expression string) ([]string, bool) {
	var sections []string
	var section strings.Builder
	depth := 0
	var quote byte
	for index := 0; index < len(expression); index++ {
		character := expression[index]
		if quote != 0 {
			section.WriteByte(character)
			if character == quote {
				quote = 0
			}
			continue
		}
		if character == '\'' || character == '"' {
			quote = character
			section.WriteByte(character)
			continue
		}
		switch character {
		case '(':
			depth++
			section.WriteByte(character)
		case ')':
			depth--
			section.WriteByte(character)
		case '|':
			if depth == 0 && index+1 < len(expression) && expression[index+1] == '|' {
				return nil, false
			}
			section.WriteByte(character)
		case '&':
			if depth == 0 && index+1 < len(expression) && expression[index+1] == '&' {
				sections = append(sections, section.String())
				section.Reset()
				index++
				continue
			}
			section.WriteByte(character)
		default:
			section.WriteByte(character)
		}
	}
	sections = append(sections, section.String())
	return sections, true
}

func stripClauseParens(candidate string) string {
	for strings.HasPrefix(candidate, "(") && strings.HasSuffix(candidate, ")") && parensWrapWhole(candidate) {
		candidate = strings.TrimSpace(candidate[1 : len(candidate)-1])
	}
	return candidate
}

func ifHasPositiveClause(expression, clause string) bool {
	return expression == clause || ifHasClauseConjunct(expression, clause)
}

const draftGateClause = "github.event_name != 'pull_request' || github.event.pull_request.draft != true"

type draftGateSpec struct {
	job     string
	relPath string
	label   string
}

func (c *checker) checkDraftGates(ci workflowJobs) {
	for _, job := range []string{
		jobTest,
		jobRace,
		jobDeadcode,
		jobHermetic,
		jobVulncheck,
		jobIntegration,
		jobIntegrationPodman,
	} {
		normalized := normalizeIfExpression(jobIfExpression(ci.block(job)))
		if !ifHasPositiveClause(normalized, draftGateClause) {
			c.reportf(
				"ci.yml: '%s' if: is missing the draft gate (drafts must skip expensive PR jobs; ready_for_review runs them)",
				job,
			)
		}
	}
	for _, job := range []string{"changes", "changelog", jobLint} {
		normalized := normalizeIfExpression(jobIfExpression(ci.block(job)))
		if strings.Contains(normalized, draftGateClause) {
			c.reportf("ci.yml: '%s' must keep running on drafts (must not carry the draft gate)", job)
		}
	}
	for _, spec := range []draftGateSpec{
		{job: "mutation", relPath: ".github/workflows/mutation.yml", label: "mutation.yml"},
		{job: "analyze", relPath: ".github/workflows/codeql.yml", label: "codeql.yml"},
		{job: "harness", relPath: ".github/workflows/msb-pr.yml", label: "msb-pr.yml"},
	} {
		c.assertWorkflowDraftGate(spec)
	}
}

func (c *checker) assertWorkflowDraftGate(spec draftGateSpec) {
	path := c.path(spec.relPath)
	if spec.label == "msb-pr.yml" && !isRegularFile(path) {
		return
	}
	block := parseWorkflowJobs(readText(path)).block(spec.job)
	normalized := normalizeIfExpression(jobIfExpression(block))
	if !ifHasPositiveClause(normalized, draftGateClause) {
		c.reportf(
			"%s: '%s' if: is missing the draft gate (drafts must skip the job; ready_for_review runs it)",
			spec.label,
			spec.job,
		)
	}
}

// loginStepScanner collects the active step-level `if:` conditions of every
// step whose non-comment content runs `docker login ghcr.io`.
type loginStepScanner struct {
	conditions   []string
	inSteps      bool
	inStep       bool
	isLogin      bool
	stepIf       string
	collectingIf bool
}

func (s *loginStepScanner) emit() {
	if s.inStep && s.isLogin {
		s.conditions = append(s.conditions, s.stepIf)
	}
}

func (s *loginStepScanner) resetStep(line string) {
	s.inStep = true
	s.isLogin = false
	s.stepIf = ""
	s.collectingIf = false
	rest := strings.TrimPrefix(line, "      - ")
	stripped := strings.TrimLeft(rest, " \t")
	if !strings.HasPrefix(stripped, "#") && loginLinePattern.MatchString(rest) {
		s.isLogin = true
	}
}

func (s *loginStepScanner) endStep() {
	s.emit()
	s.inSteps = false
	s.inStep = false
	s.isLogin = false
	s.stepIf = ""
	s.collectingIf = false
}

func (s *loginStepScanner) consumeIfLine(value string) {
	value = strings.TrimLeft(value, " \t")
	value = commentTailPattern.ReplaceAllString(value, "")
	if blockScalarMarkerPattern.MatchString(value) {
		s.stepIf = ""
		s.collectingIf = true
		return
	}
	s.stepIf = value
	s.collectingIf = false
}

func (s *loginStepScanner) stepLine(line string) {
	stripped := strings.TrimLeft(line, " \t")
	if strings.HasPrefix(stripped, "#") {
		return
	}
	if s.collectingIf {
		if strings.HasPrefix(line, "          ") {
			s.stepIf += " " + commentTailPattern.ReplaceAllString(stripped, "")
			return
		}
		s.collectingIf = false
	}
	if value, ok := strings.CutPrefix(line, "        if:"); ok {
		s.consumeIfLine(value)
	}
	if loginLinePattern.MatchString(line) {
		s.isLogin = true
	}
}

// activeLoginStepIfs returns one condition per active step whose non-comment
// content runs `docker login ghcr.io`. A step without an active step-level
// `if:` yields an empty condition.
func activeLoginStepIfs(block string) []string {
	scanner := &loginStepScanner{
		conditions:   nil,
		inSteps:      false,
		inStep:       false,
		isLogin:      false,
		stepIf:       "",
		collectingIf: false,
	}
	for _, line := range splitLines(block) {
		if leadingWhitespaceLength(line) == 4 && strings.TrimSpace(line) == "steps:" {
			scanner.inSteps = true
			continue
		}
		if scanner.inSteps && leadingWhitespaceLength(line) == 4 &&
			strings.TrimSpace(line) != "" && !strings.HasPrefix(strings.TrimSpace(line), "#") {
			scanner.endStep()
			continue
		}
		if scanner.inSteps && strings.HasPrefix(line, "      - ") {
			scanner.emit()
			scanner.resetStep(line)
			continue
		}
		if scanner.inSteps && scanner.inStep {
			scanner.stepLine(line)
		}
	}
	scanner.emit()
	return scanner.conditions
}

func (c *checker) assertLoginStepIf(block, expected, message string) {
	conditions := activeLoginStepIfs(block)
	if len(conditions) == 0 {
		c.report(message)
		return
	}
	for _, condition := range conditions {
		normalized := normalizeIfExpression("if: " + condition)
		if normalized != expected {
			c.report(message)
			return
		}
	}
}

func (c *checker) checkIntegrationCacheGuards(ci workflowJobs) {
	integrationBlock := ci.block(jobIntegration)
	const cacheFrom = `AGENTS_SANDBOX_IMAGE_CACHE_FROM: ${{ !(github.event_name == 'push' && (github.ref == 'refs/heads/main' || startsWith(github.ref, 'refs/tags/'))) && 'type=registry,ref=ghcr.io/inoio/agents-sandbox:buildcache' || '' }}`
	if !containsTrimmedBlockLine(integrationBlock, cacheFrom) {
		c.report(
			"ci.yml: 'integration' cache-from line must pass the public cache for fork PRs with no same-repo exclusion",
		)
	}
	const integrationCacheLoginIf = "github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository"
	c.assertLoginStepIf(
		integrationBlock,
		integrationCacheLoginIf,
		"ci.yml: 'integration' cache login must keep the same-repo guard (a fork PR has no packages scope)",
	)
	c.checkMSBPRCacheRef()
	c.checkMSBSuiteCacheLogin()
}

func (c *checker) checkMSBPRCacheRef() {
	path := c.path(".github/workflows/msb-pr.yml")
	if !isRegularFile(path) {
		return
	}
	lines := joinLines(matchingLines(readText(path), cacheRefLinePattern))
	if !strings.Contains(lines, "cache-ref: ghcr.io/inoio/agents-sandbox:msb-buildcache") {
		c.report(
			"msb-pr.yml: cache-ref must pass ghcr.io/inoio/agents-sandbox:msb-buildcache unconditionally (forks import the public cache anonymously)",
		)
	}
	if strings.Contains(lines, "github.event.pull_request.head.repo") {
		c.report(
			"msb-pr.yml: cache-ref must not restrict forks to same-repo (a fork passes the ref and imports anonymously)",
		)
	}
}

func (c *checker) checkMSBSuiteCacheLogin() {
	path := c.path(".github/workflows/msb-suite.yml")
	if !isRegularFile(path) {
		return
	}
	content := readText(path)
	const msbSuiteCacheLoginIf = "inputs.cache-ref != '' && (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)"
	c.assertLoginStepIf(
		parseWorkflowJobs(content).block("msb"),
		msbSuiteCacheLoginIf,
		"msb-suite.yml: GHCR cache login must require inputs.cache-ref != '' and a same-repo PR (forks import anonymously)",
	)
	if !containsTrimmedLine(path, `if: ${{ inputs.cache-ref != '' }}`) {
		c.report(
			"msb-suite.yml: containerd image store must enable whenever inputs.cache-ref != '' (forks need it for registry import)",
		)
	}
}

func (c *checker) checkMainPushExclusion(ci workflowJobs) {
	for _, job := range []string{jobLint, jobTest, jobRace, jobDeadcode, jobHermetic, jobVulncheck} {
		normalized := normalizeIfExpression(jobIfExpression(ci.block(job)))
		if !ifHasClauseConjunct(normalized, mainPushExclusion) {
			c.reportf(
				"ci.yml: '%s' is missing the main-push exclusion (post-merge validation is the queue's)",
				job,
			)
		}
	}
}

var (
	changesClassifyIfPattern = regexp.MustCompile(`if base=.*&&.*git diff`)
	changesImageTruePattern  = regexp.MustCompile(`^[[:space:]]*image=true[[:space:]]*$`)
	loginLinePattern         = regexp.MustCompile(`docker login ghcr[.]io`)
	cacheRefLinePattern      = regexp.MustCompile(`^[[:space:]]*cache-ref:`)
	topLevelOnLinePattern    = regexp.MustCompile(`^on:(.*)$`)
	codeqlMatrixLine         = `include: ${{ fromJSON(github.event_name == 'pull_request' && '[{"language":"actions","build-mode":"none"},{"language":"go","build-mode":"autobuild"}]' || '[{"language":"actions","build-mode":"none"},{"language":"go","build-mode":"autobuild"},{"language":"ruby","build-mode":"none"}]') }}`
)

func codeqlMatrixBlock(analyzeBlock string) string {
	var output []string
	inStrategy := false
	inMatrix := false
	for _, line := range splitLines(analyzeBlock) {
		if workflowStrategyLinePattern.MatchString(line) {
			inStrategy = true
			continue
		}
		if inStrategy && jobLevelKeyPattern.MatchString(line) {
			break
		}
		if inStrategy && !inMatrix && workflowMatrixLinePattern.MatchString(line) {
			output = append(output, line)
			inMatrix = true
			continue
		}
		if inStrategy && inMatrix {
			if leadingWhitespaceLength(line) <= 6 {
				break
			}
			output = append(output, line)
		}
	}
	return joinLines(output)
}

var (
	workflowStrategyLinePattern = regexp.MustCompile(`^    strategy:[[:space:]]*$`)
	workflowMatrixLinePattern   = regexp.MustCompile(`^      matrix:[[:space:]]*$`)
)

func (c *checker) checkTriggersAndNightly() {
	c.checkCITriggers()
	c.checkFuzzWorkflow()
	c.checkCodeQLWorkflow()
	c.checkNightlyWorkflow()
}

func (c *checker) checkCITriggers() {
	ciContent := readText(c.path(".github/workflows/ci.yml"))
	if c.assertBlockOn("ci.yml", ciContent) && onHasTrigger(topLevelOnBlock(ciContent), "schedule") {
		c.report("ci.yml: declares a schedule trigger (scheduled work lives in nightly.yml)")
	}
}

func (c *checker) checkFuzzWorkflow() {
	fuzzPath := c.path(".github/workflows/fuzz.yml")
	if !isRegularFile(fuzzPath) {
		c.report("fuzz.yml: missing")
		return
	}
	fuzzContent := readText(fuzzPath)
	if !c.assertBlockOn("fuzz.yml", fuzzContent) {
		return
	}
	fuzzOn := topLevelOnBlock(fuzzContent)
	if onHasTrigger(fuzzOn, "push") {
		c.report("fuzz.yml: has a push trigger (fuzzing is nightly and dispatch only)")
	}
	if !onHasTrigger(fuzzOn, "schedule") {
		c.report("fuzz.yml: missing a schedule trigger")
	}
	if !onHasTrigger(fuzzOn, "workflow_dispatch") {
		c.report("fuzz.yml: missing a workflow_dispatch trigger")
	}
}

func (c *checker) checkCodeQLWorkflow() {
	codeqlPath := c.path(".github/workflows/codeql.yml")
	codeqlContent := readText(codeqlPath)
	if c.assertBlockOn("codeql.yml", codeqlContent) {
		codeqlOn := topLevelOnBlock(codeqlContent)
		if onHasTrigger(codeqlOn, "push") {
			c.report("codeql.yml: has a push trigger (scanning is PR, weekly schedule, and dispatch only)")
		}
		for _, trigger := range []string{"pull_request", "schedule", "workflow_dispatch"} {
			if !onHasTrigger(codeqlOn, trigger) {
				c.reportf("codeql.yml: missing a %s trigger", trigger)
			}
		}
	}
	analyze := parseWorkflowJobs(codeqlContent).block("analyze")
	matrix := codeqlMatrixBlock(analyze)
	for _, axis := range mappingChildKeys(matrix) {
		if axis != "" && axis != "include" {
			c.reportf(
				"codeql.yml: the matrix does not keep ruby off pull_request (analyze matrix declares an extra axis '%s' beside include)",
				axis,
			)
		}
	}
	if !containsTrimmedBlockLine(matrix, codeqlMatrixLine) {
		c.report("codeql.yml: the matrix does not keep ruby off pull_request")
	}
}

func (c *checker) checkNightlyWorkflow() {
	nightlyPath := c.path(".github/workflows/nightly.yml")
	if !isRegularFile(nightlyPath) {
		c.report("nightly.yml: missing (scheduled validations live there)")
		return
	}
	nightlyContent := readText(nightlyPath)
	if c.assertBlockOn("nightly.yml", nightlyContent) &&
		!onHasTrigger(topLevelOnBlock(nightlyContent), "schedule") {
		c.report("nightly.yml: missing a schedule trigger")
	}
	nightlyJobs := parseWorkflowJobs(nightlyContent)
	for _, job := range []string{"integration-fresh", jobIntegrationPodman, "reviewed-releases", "coverage", jobVulncheck} {
		if nightlyJobs.block(job) == "" {
			c.reportf("nightly.yml: '%s' job is missing", job)
		}
	}
	if blockMatches(nightlyContent, continueOnErrorPattern) {
		c.report("nightly.yml: sets continue-on-error (a failed job must fail the run)")
	}
}

func pushBranches(ciContent string) string {
	var output []string
	inPush := false
	inBranches := false
	for _, raw := range splitLines(ciContent) {
		line := commentTailPattern.ReplaceAllString(raw, "")
		if pushLinePattern.MatchString(line) {
			inPush = true
			continue
		}
		if twoSpaceNonSpacePattern.MatchString(line) {
			inPush = false
		}
		if inPush && branchesLinePattern.MatchString(line) {
			inBranches = true
			output = append(output, line)
			continue
		}
		if inBranches && branchItemPattern.MatchString(line) {
			output = append(output, line)
			continue
		}
		if inBranches {
			inBranches = false
		}
	}
	return joinLines(output)
}

func (c *checker) checkReleaseInvariants(ci workflowJobs, ciContent string) {
	if !strings.Contains(pushBranches(ciContent), "release/*") {
		c.report(
			"ci.yml: on.push.branches does not include 'release/*' (a release-branch push must run the required checks)",
		)
	}

	if containsLine(ci.names(), "tag-guard") {
		tagGuardIf := joinLines(matchingLines(ci.block("tag-guard"), jobIfPattern))
		if !strings.Contains(tagGuardIf, "startsWith(github.ref, 'refs/tags/')") {
			c.report(
				"ci.yml: 'tag-guard' if: is missing startsWith(github.ref, 'refs/tags/') (the guard must run on a release tag)",
			)
		}
	} else {
		c.report("ci.yml: the 'tag-guard' job is missing (a release tag must be gated on main or a release branch)")
	}

	releaseNeeds := joinLines(matchingLines(ci.block("release"), releaseNeedsTokenPattern))
	if releaseNeeds == "" {
		c.report("ci.yml: 'release' has no needs: list (the release must wait on the tag guard and the check set)")
	} else {
		for _, required := range []string{
			"tag-guard",
			jobLint,
			jobTest,
			jobRace,
			jobDeadcode,
			jobIntegration,
			jobIntegrationPodman,
			jobHermetic,
		} {
			pattern := regexp.MustCompile(
				`(^|[^A-Za-z0-9_-])` + regexp.QuoteMeta(required) + `([^A-Za-z0-9_-]|$)`,
			)
			if !pattern.MatchString(releaseNeeds) {
				c.reportf(
					"ci.yml: 'release' needs: does not include '%s' (the release must wait on %s)",
					required,
					required,
				)
			}
		}
	}

	releaseTargets := releaseMatrixTargets(ci.block("release"))
	attestTargets := attestMatrixTargets(ci.block("attest"))
	if !slices.Equal(releaseTargets, attestTargets) {
		c.report(
			"ci.yml: 'attest' matrix targets do not match 'release' matrix targets (a release target added alone would ship unattested)",
		)
	}
}

func releaseMatrixTargets(block string) []string {
	var targets []string
	for _, line := range splitLines(block) {
		if match := releaseTargetPattern.FindStringSubmatch(line); match != nil {
			targets = append(targets, match[1])
		}
	}
	slices.Sort(targets)
	return targets
}

func attestMatrixTargets(block string) []string {
	var targets []string
	for _, line := range splitLines(block) {
		match := attestTargetPattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		for target := range strings.FieldsSeq(strings.ReplaceAll(match[1], ",", " ")) {
			targets = append(targets, target)
		}
	}
	slices.Sort(targets)
	return targets
}

func (c *checker) checkHostedMSBWorkflows() {
	c.checkNightlyMSB()
	c.checkPullRequestMSB()
	c.checkSharedMSBSuite()
}

func (c *checker) checkNightlyMSB() {
	path := c.path(".github/workflows/msb.yml")
	if !isRegularFile(path) {
		return
	}
	content := readText(path)
	if c.assertBlockOn("msb.yml", content) {
		onBlock := topLevelOnBlock(content)
		if onHasTrigger(onBlock, "pull_request") {
			c.report(
				"msb.yml: declares pull_request but holds packages: write (the write token must not reach PR code)",
			)
		}
		if !onHasTrigger(onBlock, "schedule", "workflow_dispatch") {
			c.report(
				"msb.yml: has neither a schedule nor a workflow_dispatch trigger (a host-only acceptance tier must stay off the merge path)",
			)
		}
	}
	if !blockMatches(content, msbSuiteUsePattern) {
		c.report("msb.yml: does not call the shared msb-suite.yml (the nightly and PR tiers must run identical steps)")
	}
	if !blockMatches(content, msbPackagesWritePattern) {
		c.report("msb.yml: no longer holds packages: write (the nightly is the only writer of the msb build cache)")
	}
	if !containsTrimmedLine(path, "fail-fast: false") {
		c.report(
			"msb.yml: the suite matrix is missing fail-fast: false (one job's failure must not cancel the others)",
		)
	}
	if !containsTrimmedLine(
		path,
		`matrix: ${{ fromJSON(inputs.suite == 'smoke' && '{"include":[{"suite":"smoke","shard":""}]}' || inputs.suite == 'journeys' && '{"include":[{"suite":"journeys","shard":"group-a"},{"suite":"journeys","shard":"group-b"}]}' || '{"include":[{"suite":"smoke","shard":""},{"suite":"journeys","shard":"group-a"},{"suite":"journeys","shard":"group-b"}]}') }}`,
	) {
		c.report(
			"msb.yml: the suite matrix does not pin the fromJSON fan-out (the schedule has no inputs and must run smoke and both journeys harness-group shards)",
		)
	}
	if !containsTrimmedLine(path, "suite: ${{ matrix.suite }}") {
		c.report("msb.yml: does not forward the matrix suite (suite: ${{ matrix.suite }} is missing)")
	}
	if !containsTrimmedLine(path, "shard: ${{ matrix.shard }}") {
		c.report("msb.yml: does not forward the matrix shard (shard: ${{ matrix.shard }} is missing)")
	}
	if !containsTrimmedLine(path, "cache-write: ${{ matrix.suite == 'smoke' }}") {
		c.report(
			"msb.yml: does not export the msb build cache from exactly one suite (cache-write: ${{ matrix.suite == 'smoke' }} is missing)",
		)
	}
}

func (c *checker) checkPullRequestMSB() {
	path := c.path(".github/workflows/msb-pr.yml")
	if !isRegularFile(path) {
		return
	}
	content := readText(path)
	if c.assertBlockOn("msb-pr.yml", content) {
		onBlock := topLevelOnBlock(content)
		if !onHasTrigger(onBlock, "pull_request") {
			c.report("msb-pr.yml: has no pull_request trigger (the advisory PR signal is gone)")
		}
		if !onHasTrigger(onBlock, "merge_group") {
			c.report(
				"msb-pr.yml: does not declare merge_group (a required check must report on the merge queue; the suite stays skipped there)",
			)
		}
	}
	c.checkMSBPRGating(content)
	c.checkMSBPRScope(content)
	if !containsTrimmedLine(path, "fail-fast: false") {
		c.report(
			"msb-pr.yml: the suite matrix is missing fail-fast: false (one job's failure must not cancel the others)",
		)
	}
	if !containsTrimmedLine(path, "shard: group-a") {
		c.report("msb-pr.yml: the suite matrix is missing the group-a journeys shard")
	}
	if !containsTrimmedLine(path, "shard: group-b") {
		c.report("msb-pr.yml: the suite matrix is missing the group-b journeys shard")
	}
	if !containsTrimmedLine(path, "- suite: smoke") {
		c.report(
			"msb-pr.yml: the suite matrix is missing the smoke entry (the PR signal must run the smoke suite as well)",
		)
	}
	if !containsTrimmedLine(path, `shard: ""`) {
		c.report(`msb-pr.yml: the smoke entry must carry an empty shard (shard: "" is missing)`)
	}
	if !containsTrimmedLine(path, "suite: ${{ matrix.suite }}") {
		c.report("msb-pr.yml: does not forward the matrix suite (suite: ${{ matrix.suite }} is missing)")
	}
	if !containsTrimmedLine(path, "shard: ${{ matrix.shard }}") {
		c.report("msb-pr.yml: does not forward the matrix shard (shard: ${{ matrix.shard }} is missing)")
	}
}

func (c *checker) checkMSBPRGating(content string) {
	jobs := parseWorkflowJobs(content)
	harness := jobs.block("harness")
	if !blockMatchesFixed(harness, "./scripts/devtool.sh classify-changes") {
		c.report(
			"msb-pr.yml: no harness gate (the suite must be gated by ./scripts/devtool.sh classify-changes, not run on every pull request)",
		)
	}
	if !blockMatchesFixed(harness, "actions/setup-go@") {
		c.report("msb-pr.yml: 'harness' is missing actions/setup-go before invoking devtool")
	}
	if !blockMatchesFixed(harness, "./scripts/devtool.sh event-base") {
		c.report(
			"msb-pr.yml: the harness gate does not call ./scripts/devtool.sh event-base (the merge-base must not be re-inlined)",
		)
	}
	msbJobIf := joinLines(matchingLines(jobs.block("msb"), jobIfPattern))
	if !strings.Contains(msbJobIf, "needs.harness.outputs.required == 'true'") {
		c.report("msb-pr.yml: the msb job is not gated on needs.harness.outputs.required == 'true'")
	}
	if !strings.Contains(msbJobIf, "github.event_name != 'merge_group'") {
		c.report("msb-pr.yml: the msb job does not skip a merge_group (the queue must not run the suite)")
	}
}

func (c *checker) checkMSBPRScope(content string) {
	if blockMatches(content, workflowWriteScopePattern) || blockMatches(content, workflowWriteAllPattern) {
		c.report("msb-pr.yml: grants a write scope (the write token must not reach PR code)")
	}
	if !blockMatches(content, msbSuiteUsePattern) {
		c.report(
			"msb-pr.yml: does not call the shared msb-suite.yml (the nightly and PR tiers must run identical steps)",
		)
	}
	if !blockMatches(content, msbCacheWriteFalsePattern) {
		c.report("msb-pr.yml: does not pass cache-write: false (a pull request must not export the msb build cache)")
	}
}

func (c *checker) checkSharedMSBSuite() {
	path := c.path(".github/workflows/msb-suite.yml")
	if !isRegularFile(path) {
		return
	}
	content := readText(path)
	if c.assertBlockOn("msb-suite.yml", content) &&
		!onHasTrigger(topLevelOnBlock(content), "workflow_call") {
		c.report("msb-suite.yml: has no workflow_call trigger (the shared suite body must stay reusable)")
	}
	if blockMatches(content, workflowPermissionsPattern) {
		c.report("msb-suite.yml: declares a permissions block (a called workflow can only reduce the caller's grants)")
	}
	if !blockMatchesFixed(
		content,
		"name: msb-logs-${{ inputs.suite }}${{ inputs.shard && format('-{0}', inputs.shard) || '' }}",
	) {
		c.report(
			"msb-suite.yml: the suite logs artifact name does not include the suite and shard (parallel jobs would collide)",
		)
	}
	if !blockMatchesFixed(content, "name: msb-journeys-report-${{ inputs.shard || 'all' }}") {
		c.report(
			"msb-suite.yml: the journeys report artifact name does not include the shard (parallel jobs would collide)",
		)
	}
	if !blockMatchesFixed(content, "SHARD: ${{ inputs.shard }}") {
		c.report("msb-suite.yml: the journeys step does not receive the shard input")
	}
	if !blockMatchesFixed(content, `SHARD="$SHARD"`) {
		c.report("msb-suite.yml: the journeys step does not forward the shard to make")
	}
}

func (c *checker) checkIntegrationReleaseClause(ci workflowJobs) {
	releaseClause := joinLines(linesContaining(ci.block(jobIntegration), "refs/heads/release/"))
	if releaseClause == "" {
		c.report("ci.yml: 'integration' if: is missing refs/heads/release/ (a release-branch push must run the build)")
		return
	}
	if !strings.Contains(releaseClause, "needs.changes.outputs.code != 'false'") {
		c.report("ci.yml: 'integration' release-push clause is missing needs.changes.outputs.code != 'false'")
	}
}

func (c *checker) checkIntegrationCacheWriter(ci workflowJobs) {
	c.hasToken(
		ci.block(jobIntegrationCacheWriter),
		"github.ref == 'refs/heads/main'",
		"ci.yml: 'integration-cache-writer' if: is missing github.ref == 'refs/heads/main' (the build cache must keep exactly one writer, a main push)",
	)
	c.hasToken(
		ci.block(jobIntegrationCacheWriter),
		"needs.changes.outputs.image == 'true'",
		"ci.yml: 'integration-cache-writer' if: is missing needs.changes.outputs.image == 'true' (the build cache writes only image-affecting changes)",
	)
}
