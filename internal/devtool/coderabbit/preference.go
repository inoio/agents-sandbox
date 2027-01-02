package coderabbit

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
)

const (
	sweepStackDepthCap     = 3
	sweepStackPoints       = 2
	sweepFunctionalPts     = 4
	sweepSemanticPoints    = 3
	maxLineDifferenceCells = 1_000_000
)

type sweepScore struct {
	stack      int
	functional int
	semantic   int
	diff       int
}

func (score sweepScore) total() int {
	return score.stack + score.functional + score.semantic + score.diff
}

func (score sweepScore) breakdown() string {
	return fmt.Sprintf(
		"stack %d, functional %+d, semantic %+d, diff %+d",
		score.stack,
		score.functional,
		score.semantic,
		score.diff,
	)
}

func stackDepth(base string, openBases map[string]string) int {
	depth := 0
	for !sweepBaseAllowsLabel(base) {
		if depth >= sweepStackDepthCap {
			return sweepStackDepthCap
		}
		base = openBases[base]
		depth++
	}
	return depth
}

func stackScore(depth int) int {
	clamped := min(max(depth, 0), sweepStackDepthCap)
	return -sweepStackPoints * clamped
}

func functionalScore(functional bool) int {
	if functional {
		return sweepFunctionalPts
	}
	return 0
}

func semanticScore(semantic bool) int {
	if semantic {
		return sweepSemanticPoints
	}
	return -sweepSemanticPoints
}

func diffSizeScore(lines int) int {
	switch {
	case lines >= 100:
		return 4
	case lines >= 20:
		return 3
	case lines >= 5:
		return 2
	case lines >= 1:
		return 1
	default:
		return 0
	}
}

func isTestPath(path string) bool {
	base := path
	if _, after, ok := strings.CutLast(path, "/"); ok {
		base = after
	}
	if strings.HasSuffix(base, "_test.go") ||
		strings.Contains(base, ".test.") ||
		strings.Contains(base, ".spec.") {
		return true
	}
	for component := range strings.SplitSeq(path, "/") {
		switch component {
		case "test", "tests", "testdata":
			return true
		}
	}
	return false
}

func functionalPaths(paths []string) []string {
	result := make([]string, 0, len(paths))
	for _, path := range paths {
		if !isTestPath(path) {
			result = append(result, path)
		}
	}
	return result
}

type sweepFileContribution struct {
	fingerprint      string
	lines            int
	changed          []string
	previousFilename string
}

type sweepContribution struct {
	totalLines int
	files      map[string]sweepFileContribution
}

func compareContribution(
	ctx context.Context,
	runner gh.Runner,
	base, head string,
) (sweepContribution, error) {
	path := fmt.Sprintf("repos/{owner}/{repo}/compare/%s...%s", base, head)
	output, err := runner.Run(ctx, "api", path)
	if err != nil {
		return sweepContribution{}, err
	}
	var payload struct {
		Files []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
			Status           string `json:"status"`
			Additions        int    `json:"additions"`
			Deletions        int    `json:"deletions"`
			Patch            string `json:"patch"`
			SHA              string `json:"sha"`
		} `json:"files"`
	}
	if decodeErr := json.Unmarshal([]byte(output), &payload); decodeErr != nil {
		return sweepContribution{}, decodeErr
	}
	contribution := sweepContribution{
		totalLines: 0,
		files:      make(map[string]sweepFileContribution, len(payload.Files)),
	}
	for _, file := range payload.Files {
		lines := file.Additions + file.Deletions
		fingerprint := file.Status + "\x00" + file.PreviousFilename + "\x00" + normalizedPatch(file.Patch)
		if file.Patch == "" {
			fingerprint += "\x00" + file.SHA
		}
		contribution.files[file.Filename] = sweepFileContribution{
			fingerprint:      fingerprint,
			lines:            lines,
			changed:          patchChangedLines(file.Patch),
			previousFilename: file.PreviousFilename,
		}
		contribution.totalLines += lines
	}
	return contribution, nil
}

func normalizedPatch(patch string) string {
	return strings.Join(patchChangedLines(patch), "\n")
}

func patchChangedLines(patch string) []string {
	var changed []string
	inHunk := false
	for line := range strings.SplitSeq(patch, "\n") {
		if strings.HasPrefix(line, "@@") {
			inHunk = true
			continue
		}
		if !inHunk {
			continue
		}
		if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") {
			changed = append(changed, line)
		}
	}
	return changed
}

func orderedLineDifference(previous, current []string) int {
	if len(previous)*len(current) > maxLineDifferenceCells {
		return 0
	}
	// gomutants:disable-next-line INTEGER_INCREMENT reason="the extra trailing slot is never read; DP indices cover 0..len(current)"
	previousLCS := make([]int, len(current)+1)
	// gomutants:disable-next-line INTEGER_INCREMENT reason="the extra trailing slot is never read; DP indices cover 0..len(current)"
	currentLCS := make([]int, len(current)+1)
	for _, previousLine := range previous {
		clear(currentLCS)
		for index, currentLine := range current {
			if previousLine == currentLine {
				currentLCS[index+1] = previousLCS[index] + 1
			} else {
				currentLCS[index+1] = max(previousLCS[index+1], currentLCS[index])
			}
		}
		previousLCS, currentLCS = currentLCS, previousLCS
	}
	return len(previous) + len(current) - 2*previousLCS[len(current)]
}

func changedFileLines(oldFile, file sweepFileContribution) int {
	if len(oldFile.changed) == 0 || len(file.changed) == 0 {
		return max(file.lines, oldFile.lines)
	}
	return orderedLineDifference(oldFile.changed, file.changed)
}

func matchStoredRenameSource(
	previous sweepContribution,
	previousFilename string,
	consumed map[string]bool,
) (string, sweepFileContribution, bool) {
	for _, oldFilename := range slices.Sorted(maps.Keys(previous.files)) {
		if consumed[oldFilename] {
			continue
		}
		oldFile := previous.files[oldFilename]
		if oldFile.previousFilename == previousFilename {
			return oldFilename, oldFile, true
		}
	}
	// gomutants:disable-next-line RETURN_TRUE reason="a zero-value contribution with ok=true yields the same semantic flag and reported lines as the !ok new-file branch"
	return "", sweepFileContribution{}, false
}

func consumedPresentFiles(current, previous sweepContribution) map[string]bool {
	consumed := make(map[string]bool, len(previous.files))
	for _, filename := range slices.Sorted(maps.Keys(current.files)) {
		if _, ok := previous.files[filename]; ok {
			consumed[filename] = true
		}
	}
	return consumed
}

func (current sweepContribution) changedSince(previous sweepContribution) (int, bool) {
	semantic := false
	lines := 0
	consumed := consumedPresentFiles(current, previous)
	for _, filename := range slices.Sorted(maps.Keys(current.files)) {
		file := current.files[filename]
		oldFilename := filename
		oldFile, ok := previous.files[filename]
		if !ok && file.previousFilename != "" {
			if !consumed[file.previousFilename] {
				oldFilename = file.previousFilename
				oldFile, ok = previous.files[oldFilename]
			}
			if !ok {
				oldFilename, oldFile, ok = matchStoredRenameSource(previous, file.previousFilename, consumed)
			}
		}
		if !ok {
			semantic = true
			lines += file.lines
			continue
		}
		consumed[oldFilename] = true
		if oldFilename != filename {
			semantic = true
		}
		if oldFile.fingerprint != file.fingerprint {
			semantic = true
			lines += changedFileLines(oldFile, file)
		}
	}
	for filename, oldFile := range previous.files {
		if !consumed[filename] {
			semantic = true
			lines += oldFile.lines
		}
	}
	return lines, semantic
}
