// Package coveragepatch evaluates patch coverage for a branch's added Go lines
// from a unified diff and a per-package Go coverage profile.
package coveragepatch

import (
	"sort"
)

// Location is one added line in a repository-relative file.
type Location struct {
	Path string
	Line int
}

// Result is the patch-coverage outcome for coverable added lines.
type Result struct {
	Total     int
	Covered   int
	Uncovered []Location
}

// Evaluate intersects the added lines in diff with the statement blocks in
// profile, excluding files matching the .codecov.yml ignore patterns. Added
// lines outside every statement block are not counted, and a file absent from
// the profile has no blocks (keep the profile fresh relative to the diff).
func Evaluate(diff, profile, codecovConfig []byte, modulePath string) (Result, error) {
	var result Result
	patterns, err := ParseCodecovIgnore(codecovConfig)
	if err != nil {
		return result, err
	}
	ignored := newIgnorer(patterns)
	blocks, err := ParseProfile(profile, modulePath)
	if err != nil {
		return result, err
	}

	added := ParseAddedLines(diff)
	paths := make([]string, 0, len(added))
	for path := range added {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	for _, path := range paths {
		if ignored.Matches(path) {
			continue
		}
		for _, line := range added[path] {
			inBlock, covered := lineCoverage(blocks[path], line)
			if !inBlock {
				continue
			}
			result.Total++
			if covered {
				result.Covered++
				continue
			}
			result.Uncovered = append(result.Uncovered, Location{Path: path, Line: line})
		}
	}
	sort.Slice(result.Uncovered, func(left, right int) bool {
		if result.Uncovered[left].Path != result.Uncovered[right].Path {
			return result.Uncovered[left].Path < result.Uncovered[right].Path
		}
		return result.Uncovered[left].Line < result.Uncovered[right].Line
	})
	return result, nil
}

// lineCoverage reports whether line falls in at least one statement block and
// whether any covering block was executed.
func lineCoverage(blocks []block, line int) (bool, bool) {
	inBlock := false
	for _, candidate := range blocks {
		if candidate.statements <= 0 || line < candidate.startLine || line > candidate.endLine {
			continue
		}
		if candidate.count > 0 {
			return true, true
		}
		inBlock = true
	}
	return inBlock, false
}
