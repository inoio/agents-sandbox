package backport

import (
	"fmt"
	"strings"
)

// Debt is one missing-backport finding formatted for the audit output.
type Debt struct {
	Number  int
	Title   string
	URL     string
	Missing int
	OpenURL string
}

// Line returns the tab-separated audit output line for this finding.
func (d Debt) Line() string {
	return fmt.Sprintf(
		"#%d\t%s\t%s\tmissing:%d\topen:%s",
		d.Number, d.Title, d.URL, d.Missing, d.OpenURL,
	)
}

// BodyReferences reports whether body references the pull request number as
// #<number> or by its full URL on a word boundary, matching grep -wF.
func BodyReferences(body string, number int, url string) bool {
	if containsWord(body, fmt.Sprintf("#%d", number)) {
		return true
	}
	return url != "" && containsWord(body, url)
}

func containsWord(haystack, needle string) bool {
	if needle == "" {
		return false
	}
	for offset := 0; offset <= len(haystack)-len(needle); {
		index := strings.Index(haystack[offset:], needle)
		if index < 0 {
			return false
		}
		start := offset + index
		end := start + len(needle)
		if (start == 0 || !isWordByte(haystack[start-1])) &&
			(end == len(haystack) || !isWordByte(haystack[end])) {
			return true
		}
		offset = start + 1
	}
	return false
}

func isWordByte(value byte) bool {
	return value == '_' ||
		(value >= 'a' && value <= 'z') ||
		(value >= 'A' && value <= 'Z') ||
		(value >= '0' && value <= '9')
}

// BranchName returns the backport branch name for a source pull request.
func BranchName(prefix string, number int, line string) string {
	return fmt.Sprintf("%s%d-%s", prefix, number, line)
}

// PullRequestTitle returns the backport pull request title.
func PullRequestTitle(number int, line string) string {
	return fmt.Sprintf("Backport #%d to %s", number, line)
}

// PullRequestBody returns the backport pull request body from the ported
// commit subjects and optional tracker issue number.
func PullRequestBody(subjects []string, number int, trackerIssue string) string {
	body := strings.Join(subjects, "\n") + fmt.Sprintf("\nBackport of #%d.", number)
	if trackerIssue != "" {
		body += fmt.Sprintf("\nPart of #%s.", trackerIssue)
	}
	return body
}

// BackportNote returns the changelog fragment line noting the source PR.
func BackportNote(number int, line string) string {
	return fmt.Sprintf("Backport of #%d to the %s line.", number, line)
}

// BackportNumber returns the trailing decimal digits of url, or empty when
// there are none.
func BackportNumber(url string) string {
	end := len(url)
	for end > 0 && (url[end-1] < '0' || url[end-1] > '9') {
		end--
	}
	if end == 0 {
		return ""
	}
	start := end
	for start > 0 && url[start-1] >= '0' && url[start-1] <= '9' {
		start--
	}
	return url[start:end]
}
