package coderabbit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
)

const (
	sweepStackDepthCap  = 3
	sweepStackPoints    = 2
	sweepFunctionalPts  = 4
	sweepSemanticPoints = 3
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
	visited := map[string]bool{}
	for {
		if sweepBaseAllowsLabel(base) {
			return depth
		}
		if depth >= sweepStackDepthCap || visited[base] {
			return sweepStackDepthCap
		}
		visited[base] = true
		parent, ok := openBases[base]
		if !ok {
			return sweepStackDepthCap
		}
		depth++
		base = parent
	}
}

func stackScore(depth int) int {
	clamped := depth
	if clamped < 0 {
		clamped = 0
	}
	if clamped > sweepStackDepthCap {
		clamped = sweepStackDepthCap
	}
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
	if index := strings.LastIndex(path, "/"); index >= 0 {
		base = path[index+1:]
	}
	if strings.HasSuffix(base, "_test.go") ||
		strings.Contains(base, ".test.") ||
		strings.Contains(base, ".spec.") {
		return true
	}
	if strings.HasPrefix(path, "test/") ||
		strings.HasPrefix(path, "tests/") ||
		strings.HasPrefix(path, "testdata/") {
		return true
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "testdata" {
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
	fingerprint string
	lines       int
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
			Filename  string `json:"filename"`
			Status    string `json:"status"`
			Additions int    `json:"additions"`
			Deletions int    `json:"deletions"`
			Patch     string `json:"patch"`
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
		contribution.files[file.Filename] = sweepFileContribution{
			fingerprint: file.Status + "\x00" + file.Patch,
			lines:       lines,
		}
		contribution.totalLines += lines
	}
	return contribution, nil
}

func (current sweepContribution) changedSince(previous sweepContribution) (int, bool) {
	semantic := len(current.files) != len(previous.files)
	for filename, file := range current.files {
		oldFile, ok := previous.files[filename]
		if !ok || oldFile.fingerprint != file.fingerprint {
			semantic = true
		}
	}
	if !semantic {
		return 0, false
	}
	lines := 0
	for filename, file := range current.files {
		oldFile, ok := previous.files[filename]
		if !ok || oldFile.fingerprint != file.fingerprint {
			lines += file.lines
		}
	}
	return lines, true
}
