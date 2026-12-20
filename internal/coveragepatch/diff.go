package coveragepatch

import (
	"slices"
	"sort"
	"strconv"
	"strings"
)

// ParseAddedLines returns the added new-side line numbers per repository-relative
// Go file from a unified diff.
func ParseAddedLines(diff []byte) map[string][]int {
	added := map[string][]int{}
	currentFile := ""
	inHunk := false
	newLine := 0
	text := strings.ReplaceAll(string(diff), "\r\n", "\n")

	for line := range strings.SplitSeq(text, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			currentFile = ""
			inHunk = false
		case !inHunk && strings.HasPrefix(line, "+++ "):
			currentFile = diffPath(strings.TrimPrefix(line, "+++ "))
		case strings.HasPrefix(line, "@@ "):
			start, ok := hunkNewStart(line)
			inHunk = ok
			newLine = start
		case inHunk && strings.HasPrefix(line, "+"):
			if currentFile != "" && strings.HasSuffix(currentFile, ".go") {
				added[currentFile] = append(added[currentFile], newLine)
			}
			newLine++
		case inHunk && strings.HasPrefix(line, " "):
			newLine++
		}
	}

	for path, lines := range added {
		sort.Ints(lines)
		added[path] = slices.Compact(lines)
	}
	return added
}

// diffPath returns the new-side path from a "+++ " header, or "" for /dev/null.
func diffPath(header string) string {
	path := strings.TrimSuffix(header, "\r")
	if strings.HasPrefix(path, "\"") {
		unquoted, err := strconv.Unquote(path)
		if err != nil {
			return ""
		}
		path = unquoted
	}
	if path == "/dev/null" {
		return ""
	}
	return strings.TrimPrefix(path, "b/")
}

// hunkNewStart extracts the new-side start line from an @@ hunk header.
func hunkNewStart(line string) (int, bool) {
	fields := strings.Fields(line)
	if len(fields) < 3 || fields[0] != "@@" || !strings.HasPrefix(fields[2], "+") {
		return 0, false
	}
	rangePart, _, _ := strings.Cut(strings.TrimPrefix(fields[2], "+"), ",")
	start, err := strconv.Atoi(rangePart)
	if err != nil {
		return 0, false
	}
	return start, true
}
