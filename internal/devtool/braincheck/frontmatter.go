package braincheck

import (
	"regexp"
	"strings"
)

const frontmatterDelimiter = "---"

var singleQuotedFrontmatterPattern = regexp.MustCompile(`^'([^']|'')*'$`)

func splitContentLines(content string) []string {
	if content == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(content, "\n"), "\n")
}

// frontmatterValue returns the raw text after the first column-zero key line
// inside frontmatter, with leading spaces and tabs trimmed.
func frontmatterValue(content, key string) string {
	lines := splitContentLines(content)
	if len(lines) == 0 || lines[0] != frontmatterDelimiter {
		return ""
	}
	prefix := key + ":"
	for _, line := range lines[1:] {
		if line == frontmatterDelimiter {
			return ""
		}
		if strings.HasPrefix(line, prefix) {
			return strings.TrimLeft(line[len(prefix):], " \t")
		}
	}
	return ""
}

// frontmatterKeyProblems reports every description/read_if frontmatter line
// that is not a non-empty single-quoted scalar on its key line.
func frontmatterKeyProblems(content string) []string {
	lines := splitContentLines(content)
	if len(lines) == 0 || lines[0] != frontmatterDelimiter {
		return nil
	}
	var problems []string
	activeKey := ""
	active := false
	for _, line := range lines[1:] {
		if line == frontmatterDelimiter {
			break
		}
		if key, matched := frontmatterKeyLine(line); matched {
			active = false
			rest := line[len(key)+1:]
			if rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
				problems = append(problems, key+": the value must follow the key on the same line")
				continue
			}
			finding := singleQuotedValueProblem(key, strings.TrimLeft(rest, " \t"))
			if finding != "" {
				problems = append(problems, finding)
				continue
			}
			active = true
			activeKey = key
			continue
		}
		if active && len(line) > 0 && (line[0] == ' ' || line[0] == '\t') {
			problems = append(problems, activeKey+": the value must be on the key line")
			active = false
			continue
		}
		active = false
	}
	return problems
}

func frontmatterKeyLine(line string) (string, bool) {
	for _, key := range []string{"description", "read_if"} {
		if strings.HasPrefix(line, key+":") {
			return key, true
		}
	}
	return "", false
}

func singleQuotedValueProblem(key, text string) string {
	if !singleQuotedFrontmatterPattern.MatchString(text) {
		return key + ": the value must be a single-quoted string on the key line"
	}
	inner := strings.ReplaceAll(text[1:len(text)-1], "''", "'")
	if inner == "" {
		return key + ": the value is empty"
	}
	return ""
}
