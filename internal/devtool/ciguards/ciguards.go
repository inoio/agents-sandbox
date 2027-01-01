// Package ciguards validates the CI gate's path classification and the
// workflow-condition invariants actionlint does not cover.
package ciguards

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

var (
	commentTailPattern         = regexp.MustCompile(`[[:space:]]+#.*$`)
	workflowSectionPattern     = regexp.MustCompile(`^jobs:[[:space:]]*$`)
	jobKeyPattern              = regexp.MustCompile(`^  ([A-Za-z0-9_-]+):[[:space:]]*$`)
	topLevelNonSpacePattern    = regexp.MustCompile(`^[^[:space:]]`)
	topLevelNonSpaceNonComment = regexp.MustCompile(`^[^[:space:]#]`)
	twoSpaceNonSpacePattern    = regexp.MustCompile(`^  [^[:space:]]`)
	timeoutUsesPattern         = regexp.MustCompile(`^    uses:`)
	timeoutValuePattern        = regexp.MustCompile(`^    timeout-minutes:[[:space:]]*[0-9]+`)
	eventComparisonPattern     = regexp.MustCompile(`github\.event_name[[:space:]]*[!=]=[[:space:]]*'([a-z_]+)'`)
	onEventPattern             = regexp.MustCompile(`^  ([a-z_]+):[[:space:]]*$`)
	pullRequestLinePattern     = regexp.MustCompile(`^  pull_request:[[:space:]]*$`)
	typesBlockItemPattern      = regexp.MustCompile(`^[[:space:]]*-`)
	pushLinePattern            = regexp.MustCompile(`^  push:[[:space:]]*$`)
	branchesLinePattern        = regexp.MustCompile(`^    branches:`)
	branchItemPattern          = regexp.MustCompile(`^      - `)
	blockScalarHeaderPattern   = regexp.MustCompile(
		`^[[:space:]]*[A-Za-z_-]+:[[:space:]]*\|[-+0-9]*[[:space:]]*$`,
	)
	commentOnlyLinePattern            = regexp.MustCompile(`^[[:space:]]*#`)
	onLinePattern                     = regexp.MustCompile(`^on:[[:space:]]*$`)
	workflowCallTriggerPattern        = regexp.MustCompile(`^[[:space:]]*["']?workflow_call["']?[[:space:]]*:`)
	workflowPullRequestTriggerPattern = regexp.MustCompile(`^[[:space:]]*["']?pull_request["']?[[:space:]]*:`)
	workflowMergeGroupTriggerPattern  = regexp.MustCompile(`^[[:space:]]*["']?merge_group["']?[[:space:]]*:`)
	workflowAcceptanceTriggerPattern  = regexp.MustCompile(
		`^[[:space:]]*["']?(schedule|workflow_dispatch)["']?[[:space:]]*:`,
	)
	msbSuiteUsePattern = regexp.MustCompile(
		`^[[:space:]]*uses:[[:space:]]*\./\.github/workflows/msb-suite\.yml[[:space:]]*$`,
	)
	msbPackagesWritePattern   = regexp.MustCompile(`^[[:space:]]*packages:[[:space:]]*write[[:space:]]*$`)
	msbCacheWriteFalsePattern = regexp.MustCompile(`^[[:space:]]*cache-write:[[:space:]]*false[[:space:]]*$`)
	workflowWriteScopePattern = regexp.MustCompile(`^[[:space:]]*[A-Za-z-]+:[[:space:]]*write[[:space:]]*$`)
	workflowWriteAllPattern   = regexp.MustCompile(
		`^[[:space:]]*permissions:[[:space:]]*write-all[[:space:]]*$`,
	)
	workflowPermissionsPattern     = regexp.MustCompile(`^[[:space:]]*permissions:`)
	releaseTargetPattern           = regexp.MustCompile(`^[[:space:]]*-[[:space:]]target:[[:space:]](.*)$`)
	attestTargetPattern            = regexp.MustCompile(`^[[:space:]]*target:[[:space:]]*\[(.*)\]$`)
	releaseNeedsTokenPattern       = regexp.MustCompile(`^    needs:`)
	jobNeedsPattern                = regexp.MustCompile(`^    needs:`)
	jobIfPattern                   = regexp.MustCompile(`^    if:`)
	changelogIfPattern             = regexp.MustCompile(`^    if:`)
	fragmentShapeStepPattern       = regexp.MustCompile(`^[[:space:]]*- name: Check fragment shape`)
	anyStepNamePattern             = regexp.MustCompile(`^[[:space:]]*- name:`)
	stepNamePattern                = regexp.MustCompile(`^[[:space:]]*- name:`)
	presenceStepPattern            = regexp.MustCompile(`github\.event_name == .pull_request.`)
	shapeHasChangedPattern         = regexp.MustCompile(`[[:space:]]--changed`)
	changelogBasePipePattern       = regexp.MustCompile(`ci/event-base\.sh.*\|\|`)
	changelogDiffPipePattern       = regexp.MustCompile(`git diff.*\|\|`)
	changelogDisableErrexitPattern = regexp.MustCompile(`set[[:space:]]+\+([A-Za-z]*e|o[[:space:]]+errexit)`)
	changesDiffFallbackPattern     = regexp.MustCompile(`git diff.*\|\|[[:space:]]*true`)
	noRenamesDiffPattern           = regexp.MustCompile(`git diff[^|]*--no-renames`)
	stepLevelGithubShaPattern      = regexp.MustCompile(`^[[:space:]]*GITHUB_SHA:`)
	changelogHeadDiffPattern       = regexp.MustCompile(`git diff[^|]*"\$PR_HEAD_SHA"`)
)

// Check runs every CI guard invariant against root and returns one message per
// violation.
func Check(ctx context.Context, runner git.Runner, root string) []string {
	c := &checker{root: root, violations: nil}
	ciPath := c.path(".github/workflows/ci.yml")
	ciContent := readText(ciPath)
	ci := parseWorkflowJobs(ciContent)

	c.checkExemptSites()
	c.checkChangelogTestExemption()
	c.checkEventConditions(ciContent)
	c.checkPullRequestTypes(ciContent)
	c.checkFastPath(ctx, runner, ci)
	c.checkWorkflowTimeouts()
	c.checkReleaseInvariants(ci, ciContent)
	c.checkHostedMSBWorkflows()
	c.checkIntegrationCacheWriter(ci)
	c.checkIntegrationReleaseClause(ci)
	return c.violations
}

type checker struct {
	root       string
	violations []string
}

func (c *checker) report(message string) {
	c.violations = append(c.violations, message)
}

func (c *checker) reportf(format string, arguments ...any) {
	c.report(fmt.Sprintf(format, arguments...))
}

func (c *checker) path(relative string) string {
	return filepath.Join(c.root, relative)
}

func (c *checker) hasToken(block, token, message string) {
	if !strings.Contains(block, token) {
		c.report(message)
	}
}

func splitLines(content string) []string {
	if content == "" {
		return nil
	}
	lines := strings.Split(content, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

var readTextFile = os.ReadFile

func readText(path string) string {
	data, err := readTextFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

func blockMatches(block string, pattern *regexp.Regexp) bool {
	return slices.ContainsFunc(splitLines(block), pattern.MatchString)
}

func blockMatchesFixed(block, fixed string) bool {
	return strings.Contains(block, fixed)
}

func matchingLines(block string, pattern *regexp.Regexp) []string {
	var matches []string
	for _, line := range splitLines(block) {
		if pattern.MatchString(line) {
			matches = append(matches, line)
		}
	}
	return matches
}

func linesContaining(block, substring string) []string {
	var matches []string
	for _, line := range splitLines(block) {
		if strings.Contains(line, substring) {
			matches = append(matches, line)
		}
	}
	return matches
}

func joinLines(lines []string) string {
	return strings.Join(lines, "\n")
}

func sortedUnique(values []string) []string {
	sorted := append([]string(nil), values...)
	slices.Sort(sorted)
	return slices.Compact(sorted)
}

func firstNonSpaceIndex(line string) int {
	for index, character := range line {
		if !unicode.IsSpace(character) {
			return index
		}
	}
	return -1
}

type workflowJobs struct {
	order  []string
	blocks map[string]string
}

func parseWorkflowJobs(content string) workflowJobs {
	parsed := workflowJobs{order: nil, blocks: map[string]string{}}
	inJobs := false
	current := ""
	var builder strings.Builder
	flush := func() {
		if current == "" {
			return
		}
		parsed.blocks[current] = builder.String()
		parsed.order = append(parsed.order, current)
		builder.Reset()
	}
	for _, line := range splitLines(content) {
		if workflowSectionPattern.MatchString(line) {
			inJobs = true
			continue
		}
		if topLevelNonSpaceNonComment.MatchString(line) {
			inJobs = false
		}
		if !inJobs {
			continue
		}
		if match := jobKeyPattern.FindStringSubmatch(line); match != nil {
			flush()
			current = match[1]
			continue
		}
		if current != "" {
			builder.WriteString(line)
			builder.WriteByte('\n')
		}
	}
	flush()
	return parsed
}

func (workflow workflowJobs) block(job string) string {
	return workflow.blocks[job]
}

func (workflow workflowJobs) names() []string {
	return workflow.order
}

func containsLine(lines []string, wanted string) bool {
	return slices.Contains(lines, wanted)
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
