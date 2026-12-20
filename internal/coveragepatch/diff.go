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
	oldRemaining, newRemaining := 0, 0
	var newLine int
	text := strings.ReplaceAll(string(diff), "\r\n", "\n")

	for line := range strings.SplitSeq(text, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			currentFile = ""
			inHunk = false
		case !inHunk && strings.HasPrefix(line, "+++ "):
			currentFile = diffPath(strings.TrimPrefix(line, "+++ "))
		case strings.HasPrefix(line, "@@ "):
			start, oldCount, newCount, ok := hunkNewRange(line)
			inHunk = ok
			newLine = start
			oldRemaining = oldCount
			newRemaining = newCount
		case inHunk:
			switch {
			case strings.HasPrefix(line, "+"):
				if strings.HasSuffix(currentFile, ".go") {
					added[currentFile] = append(added[currentFile], newLine)
				}
				newLine++
				newRemaining--
			case strings.HasPrefix(line, "-"):
				oldRemaining--
			case strings.HasPrefix(line, " "):
				newLine++
				oldRemaining--
				newRemaining--
			}
			if oldRemaining <= 0 && newRemaining <= 0 {
				inHunk = false
			}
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
	if index := strings.IndexByte(path, '\t'); index >= 0 {
		path = path[:index]
	}
	if strings.HasPrefix(path, "\"") {
		if unquoted, err := strconv.Unquote(path); err == nil {
			path = unquoted
		} else {
			return ""
		}
	}
	if path == "/dev/null" {
		return ""
	}
	return strings.TrimPrefix(path, "b/")
}

// hunkNewRange extracts the new-side start line and the old and new line counts
// from an @@ hunk header.
func hunkNewRange(line string) (int, int, int, bool) {
	fields := strings.Fields(line)
	if len(fields) < 3 || fields[0] != "@@" ||
		!strings.HasPrefix(fields[1], "-") || !strings.HasPrefix(fields[2], "+") {
		return 0, 0, 0, false
	}
	_, oldCount, ok := hunkRange(strings.TrimPrefix(fields[1], "-"))
	if !ok {
		return 0, 0, 0, false
	}
	newStart, newCount, ok := hunkRange(strings.TrimPrefix(fields[2], "+"))
	if !ok {
		return 0, 0, 0, false
	}
	return newStart, oldCount, newCount, true
}

// hunkRange parses one side of a hunk header, defaulting the count to one when
// the comma is omitted.
func hunkRange(token string) (int, int, bool) {
	rangePart, countPart, hasCount := strings.Cut(token, ",")
	start, err := strconv.Atoi(rangePart)
	if err != nil {
		return 0, 0, false
	}
	if !hasCount {
		return start, 1, true
	}
	count, err := strconv.Atoi(countPart)
	if err != nil {
		return 0, 0, false
	}
	return start, count, true
}
