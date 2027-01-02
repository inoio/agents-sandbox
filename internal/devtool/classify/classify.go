package classify

import (
	"regexp"
	"strings"
)

var (
	inertPattern   = regexp.MustCompile(InertPattern)
	docsPattern    = regexp.MustCompile(DocsPattern)
	harnessPattern = regexp.MustCompile(HarnessPattern)
	imagePattern   = regexp.MustCompile(ImagePattern)
)

// Result is the classification of a changed-file list.
type Result struct {
	Code    bool
	Exec    bool
	Harness bool
	Image   bool
}

// Paths classifies a changed-file list.
func Paths(paths []string) Result {
	code := false
	exec := false
	harness := false
	image := false
	for _, path := range paths {
		if !inertPattern.MatchString(path) {
			code = true
		}
		if code || docsPattern.MatchString(path) {
			exec = true
		}
		if harnessPattern.MatchString(path) {
			harness = true
		}
		if imagePattern.MatchString(path) {
			image = true
		}
	}
	return Result{Code: code, Exec: exec, Harness: harness, Image: image}
}

// IsInert reports whether path cannot affect product code.
func IsInert(path string) bool {
	return inertPattern.MatchString(path)
}

// Lines splits file content with grep line semantics: empty content has no
// lines, one trailing newline terminates the last line without adding an empty
// path, and an interior blank line is a real path. Carriage returns are kept.
func Lines(content string) []string {
	if content == "" {
		return nil
	}
	lines := strings.Split(content, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
