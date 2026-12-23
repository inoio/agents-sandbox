package backport

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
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
		d.Number, escapeTSVField(d.Title), d.URL, d.Missing, d.OpenURL,
	)
}

func escapeTSVField(value string) string {
	return strings.NewReplacer(
		"\\", "\\\\",
		"\t", "\\t",
		"\n", "\\n",
		"\r", "\\r",
	).Replace(value)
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
	// gomutants:disable-next-line ARITHMETIC_BASE,INVERT_NEGATIVES reason="a wider bound only reaches offsets where strings.Index returns -1, which returns false just like the loop end"
	limit := len(haystack) - len(needle)
	for offset := 0; offset <= limit; {
		index := strings.Index(haystack[offset:], needle)
		if index < 0 {
			return false
		}
		start := offset + index
		end := start + len(needle)
		if isWordBoundary(haystack, start, end) {
			return true
		}
		offset = start + 1
	}
	return false
}

func isWordBoundary(value string, start, end int) bool {
	previous, _ := utf8.DecodeLastRuneInString(value[:start])
	if isWordRune(previous) {
		return false
	}
	next, _ := utf8.DecodeRuneInString(value[end:])
	return !isWordRune(next)
}

func isWordRune(value rune) bool {
	return value == '_' ||
		unicode.IsLetter(value) ||
		unicode.IsDigit(value) ||
		unicode.Is(unicode.Nl, value) ||
		unicode.Is(unicode.Other_Alphabetic, value)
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
// url does not end in digits.
func BackportNumber(url string) string {
	end := len(url)
	start := end
	for start > 0 && url[start-1] >= '0' && url[start-1] <= '9' {
		start--
	}
	return url[start:end]
}
