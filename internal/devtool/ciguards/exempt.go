package ciguards

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	canonicalGlobs = sortedUnique([]string{
		"docs/**",
		".operator-shared/**",
		"Formula/**",
		".github/ISSUE_TEMPLATE/**",
		".agents-sandbox/**",
		".agents/**",
		".idea/**",
		"opencode.jsonc",
		".coderabbit.yaml",
		"**.md",
		".gitignore",
	})
	pathsIgnoreLinePattern  = regexp.MustCompile(`^[[:space:]]*paths-ignore:[[:space:]]*$`)
	pathsIgnoreItemPattern  = regexp.MustCompile(`^[[:space:]]*-[[:space:]]*(.+)$`)
	groupAlternativePattern = regexp.MustCompile(`^\^\((.+)\)$`)
	changelogPresenceLine   = `return classify.IsInert(path) || strings.HasSuffix(path, "_test.go")`
)

func (c *checker) checkExemptSites() {
	classifyRules := c.path("internal/devtool/classify/rules.go")
	classifyGo := c.path("internal/devtool/classify/classify.go")
	mutationYML := c.path(".github/workflows/mutation.yml")
	codeqlYML := c.path(".github/workflows/codeql.yml")

	c.assertCanonical(
		"internal/devtool/classify/rules.go",
		sortedUnique(c.globsFromChangesRegex(classifyRules)),
	)
	c.assertPathsIgnoreBlocks("mutation.yml", mutationYML, 1)
	c.assertPathsIgnoreBlocks("codeql.yml", codeqlYML, 1)

	docsPattern, _ := rawConstant(classifyRules, "DocsPattern")
	if docsPattern != "^docs/" {
		c.reportf(
			"internal/devtool/classify/rules.go: DocsPattern must be '^docs/' (found '%s')",
			docsPattern,
		)
	}
	if !containsTrimmedLine(classifyGo, "if code || docsPattern.MatchString(path) {") {
		c.report(
			"internal/devtool/classify/classify.go: exec derivation line 'if code || docsPattern.MatchString(path) {' is missing",
		)
	}
	imagePattern, _ := rawConstant(classifyRules, "ImagePattern")
	const wantImagePattern = `^(internal/sandbox/image/|internal/agent/|internal/sandbox/guest/|internal/sandbox/mounts/)`
	if imagePattern != wantImagePattern {
		c.reportf(
			"internal/devtool/classify/rules.go: ImagePattern must be '%s' (found '%s')",
			wantImagePattern,
			imagePattern,
		)
	}
	if !containsTrimmedLine(classifyGo, "if imagePattern.MatchString(path) {") {
		c.report(
			"internal/devtool/classify/classify.go: image derivation line 'if imagePattern.MatchString(path) {' is missing",
		)
	}
}

func (c *checker) checkChangelogPresenceExemption() {
	if !containsTrimmedLine(c.path("internal/devtool/changelog/check.go"), changelogPresenceLine) {
		c.report(
			"internal/devtool/changelog/check.go: the presence rule must keep classify.IsInert(path) and the *_test.go exemption",
		)
	}
}

func alternationParts(body string) []string {
	var parts []string
	var part strings.Builder
	depth := 0
	for index := range len(body) {
		character := body[index]
		switch character {
		case '(':
			depth++
		case ')':
			depth--
		case '|':
			if depth == 0 {
				parts = append(parts, part.String())
				part.Reset()
				continue
			}
		}
		part.WriteByte(character)
	}
	if part.Len() > 0 {
		parts = append(parts, part.String())
	}
	return parts
}

func dirPrefixGlobs(body string) []string {
	var globs []string
	for _, part := range alternationParts(body) {
		globs = append(globs, strings.ReplaceAll(part, `\`, "")+"**")
	}
	return globs
}

func rawConstant(file, name string) (string, bool) {
	for _, line := range splitLines(readText(file)) {
		if !strings.Contains(line, name+" = ") {
			continue
		}
		_, rest, found := strings.Cut(line, "`")
		if !found {
			return "", false
		}
		literal, _, _ := strings.Cut(rest, "`")
		return literal, true
	}
	return "", false
}

func containsTrimmedLine(file, wanted string) bool {
	for _, line := range splitLines(readText(file)) {
		if strings.TrimSpace(line) == wanted {
			return true
		}
	}
	return false
}

func globsFromPathsIgnore(file string) []string {
	var output []string
	seen := false
	inBlock := false
	for _, line := range splitLines(readText(file)) {
		if pathsIgnoreLinePattern.MatchString(line) {
			if seen {
				output = append(output, "--block--")
			}
			seen = true
			inBlock = true
			continue
		}
		if inBlock {
			if match := pathsIgnoreItemPattern.FindStringSubmatch(line); match != nil {
				output = append(output, strings.ReplaceAll(match[1], "'", ""))
				continue
			}
		}
		inBlock = false
	}
	return output
}

func (c *checker) assertPathsIgnoreBlocks(site, file string, expected int) {
	raw := globsFromPathsIgnore(file)
	var globs []string
	count := 0
	for _, line := range raw {
		if line == "--block--" {
			count++
			c.assertCanonical(fmt.Sprintf("%s block %d", site, count), sortedUnique(globs))
			globs = nil
			continue
		}
		globs = append(globs, line)
	}
	if len(raw) > 0 {
		count++
		c.assertCanonical(fmt.Sprintf("%s block %d", site, count), sortedUnique(globs))
	}
	if count != expected {
		c.reportf("%s: expected %d paths-ignore block(s), found %d", site, expected, count)
	}
}

func (c *checker) assertCanonical(site string, globs []string) {
	wanted := strings.Join(canonicalGlobs, "\n")
	got := strings.Join(globs, "\n")
	if got == wanted {
		return
	}
	message := fmt.Sprintf("%s: the non-code path set differs from the canonical set", site)
	if difference := canonicalDifference(canonicalGlobs, globs); difference != "" {
		message += "\n" + difference
	}
	c.report(message)
}

func canonicalDifference(wanted, got []string) string {
	var lines []string
	for _, entry := range wanted {
		if !containsLine(got, entry) {
			lines = append(lines, "    - "+entry)
		}
	}
	for _, entry := range got {
		if !containsLine(wanted, entry) {
			lines = append(lines, "    + "+entry)
		}
	}
	return strings.Join(lines, "\n")
}

func (c *checker) globsFromChangesRegex(rulesFile string) []string {
	expression, ok := rawConstant(rulesFile, "InertPattern")
	if !ok {
		c.report("internal/devtool/classify/rules.go: InertPattern raw literal not found")
		return nil
	}
	var globs []string
	for _, alternative := range alternationParts(expression) {
		if match := groupAlternativePattern.FindStringSubmatch(alternative); match != nil {
			globs = append(globs, dirPrefixGlobs(match[1])...)
			continue
		}
		switch alternative {
		case `\.md$`:
			globs = append(globs, "**.md")
		case `^\.gitignore$`:
			globs = append(globs, ".gitignore")
		case `^\.coderabbit\.yaml$`:
			globs = append(globs, ".coderabbit.yaml")
		case `^opencode\.jsonc$`:
			globs = append(globs, "opencode.jsonc")
		default:
			c.reportf(
				"internal/devtool/classify/rules.go: changes gate regex has an unrecognized alternative '%s'",
				alternative,
			)
		}
	}
	return globs
}
