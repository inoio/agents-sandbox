// Package coveragepatch evaluates patch coverage for a branch's added Go lines
// from a unified diff and a per-package Go coverage profile.
package coveragepatch

import (
	"maps"
	"slices"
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
	patterns, err := ParseCodecovIgnore(codecovConfig)
	if err != nil {
		return Result{}, err
	}
	ignored := newIgnorer(patterns)
	blocks, err := ParseProfile(profile, modulePath)
	if err != nil {
		return Result{}, err
	}

	added := ParseAddedLines(diff)
	var result Result
	for _, path := range slices.Sorted(maps.Keys(added)) {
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
