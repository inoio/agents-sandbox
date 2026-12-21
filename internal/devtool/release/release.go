package release

import (
	"context"
	"os/exec"
	"sort"
	"strconv"
	"strings"
)

// Branch identifies the highest release/<major>.<minor> branch.
type Branch struct {
	Major string
	Minor string
	Ref   string
	Name  string
}

// Line returns the tab-free record format used by the shell helper.
func (b Branch) Line() string {
	return b.Major + " " + b.Minor + " " + b.Ref + " " + b.Name
}

// LatestBranch returns the highest release branch, or ok=false when none exists.
func LatestBranch(repo string) (Branch, bool, error) {
	output, err := exec.CommandContext(
		context.Background(),
		"git", "-C", repo, "for-each-ref", "--format=%(refname)",
		"refs/heads/release/*", "refs/remotes/origin/release/*",
	).Output()
	if err != nil {
		return Branch{}, false, err
	}

	var branches []Branch
	for _, ref := range splitLines(string(output)) {
		var name string
		switch {
		case strings.HasPrefix(ref, "refs/heads/release/"):
			name = strings.TrimPrefix(ref, "refs/heads/")
		case strings.HasPrefix(ref, "refs/remotes/origin/release/"):
			name = strings.TrimPrefix(ref, "refs/remotes/origin/")
		default:
			continue
		}
		version := strings.TrimPrefix(name, "release/")
		if !strings.Contains(version, ".") {
			continue
		}
		major, minor, _ := strings.Cut(version, ".")
		branches = append(branches, Branch{Major: major, Minor: minor, Ref: ref, Name: name})
	}
	if len(branches) == 0 {
		return Branch{}, false, nil
	}
	sort.Slice(branches, func(i, j int) bool {
		if majorI, majorJ := numericPrefix(branches[i].Major), numericPrefix(branches[j].Major); majorI != majorJ {
			return majorI < majorJ
		}
		if minorI, minorJ := numericPrefix(branches[i].Minor), numericPrefix(branches[j].Minor); minorI != minorJ {
			return minorI < minorJ
		}
		return branches[i].Line() < branches[j].Line()
	})
	return branches[len(branches)-1], true, nil
}

func splitLines(output string) []string {
	output = strings.TrimRight(output, "\n")
	if output == "" {
		return nil
	}
	return strings.Split(output, "\n")
}

func numericPrefix(value string) float64 {
	index := 0
	for index < len(value) && (value[index] >= '0' && value[index] <= '9') {
		index++
	}
	if index == 0 {
		return 0
	}
	parsed, err := strconv.ParseFloat(value[:index], 64)
	if err != nil {
		return 0
	}
	return parsed
}
