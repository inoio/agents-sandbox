package docscheck

import "regexp"

var (
	urlPattern             = regexp.MustCompile(`https?://\S+`)
	harnessPattern         = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_])harness([^A-Za-z0-9_]|$)`)
	legacyPrefixPattern    = regexp.MustCompile(`OPENCODE_SANDBOX_`)
	fillerWordsPattern     = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_])(simply|easy|quickly)([^A-Za-z0-9_]|$)|let's`)
	positionalWordsPattern = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_])(above|below)([^A-Za-z0-9_]|$)`)
)

func checkTerminology(rel string, lines []lineText) []Violation {
	var violations []Violation
	for _, line := range lines {
		scrubbed := urlPattern.ReplaceAllString(line.Text, "")
		switch {
		case harnessPattern.MatchString(scrubbed):
			violations = append(violations, Violation{
				Path:    rel,
				Line:    line.Line,
				Message: `terminology: "harness" is internal vocabulary; use "agent"`,
			})
		}
		if legacyPrefixPattern.MatchString(scrubbed) {
			violations = append(violations, Violation{
				Path:    rel,
				Line:    line.Line,
				Message: "terminology: the OPENCODE_SANDBOX_ prefix was removed; use AGENTS_SANDBOX_",
			})
		}
		if fillerWordsPattern.MatchString(scrubbed) {
			violations = append(violations, Violation{
				Path:    rel,
				Line:    line.Line,
				Message: `terminology: avoid the filler words "simply", "easy", "quickly", and "let's"`,
			})
		}
		if positionalWordsPattern.MatchString(scrubbed) {
			violations = append(violations, Violation{
				Path:    rel,
				Line:    line.Line,
				Message: `terminology: do not use positional "above"/"below"; name the section`,
			})
		}
	}
	return violations
}
