package coveragepatch

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var profileLinePattern = regexp.MustCompile(`^(.+):(\d+)\.(\d+),(\d+)\.(\d+) (\d+) (\d+)$`)

// block is one coverage profile range, in repository-relative coordinates.
type block struct {
	startLine  int
	startCol   int
	endLine    int
	endCol     int
	statements int
	count      int
}

// ParseProfile parses a Go coverage profile and normalizes module-qualified
// paths to repository-relative ones.
func ParseProfile(data []byte, modulePath string) (map[string][]block, error) {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "mode: ") ||
		strings.TrimSpace(strings.TrimPrefix(lines[0], "mode: ")) == "" {
		return nil, fmt.Errorf("coverage profile is missing a mode line")
	}

	blocks := map[string][]block{}
	for index, line := range lines[1:] {
		if line == "" {
			continue
		}
		parsed, err := parseProfileLine(line, modulePath)
		if err != nil {
			return nil, fmt.Errorf("coverage profile line %d: %w", index+2, err)
		}
		blocks[parsed.path] = append(blocks[parsed.path], parsed.block)
	}
	return blocks, nil
}

type parsedProfileLine struct {
	path  string
	block block
}

func parseProfileLine(line, modulePath string) (parsedProfileLine, error) {
	var parsed parsedProfileLine
	match := profileLinePattern.FindStringSubmatch(line)
	if match == nil {
		return parsed, fmt.Errorf("malformed block %q", line)
	}
	numbers := make([]int, 0, 6)
	for _, field := range match[2:] {
		value, err := strconv.Atoi(field)
		if err != nil {
			return parsed, fmt.Errorf("invalid number %q: %w", field, err)
		}
		numbers = append(numbers, value)
	}
	return parsedProfileLine{
		path: normalizeProfilePath(match[1], modulePath),
		block: block{
			startLine:  numbers[0],
			startCol:   numbers[1],
			endLine:    numbers[2],
			endCol:     numbers[3],
			statements: numbers[4],
			count:      numbers[5],
		},
	}, nil
}

// normalizeProfilePath strips the module import prefix from a profile path.
func normalizeProfilePath(path, modulePath string) string {
	if modulePath == "" {
		return path
	}
	if relative, found := strings.CutPrefix(path, modulePath+"/"); found {
		return relative
	}
	return path
}
