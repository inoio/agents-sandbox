package release

import (
	"cmp"
	"sort"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/git"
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
	output, err := git.Run(
		repo, "for-each-ref", "--format=%(refname)",
		"refs/heads/release/*", "refs/remotes/origin/release/*",
	)
	if err != nil {
		return Branch{}, false, err
	}

	var branches []Branch
	for _, ref := range splitLines(output) {
		var name string
		switch {
		case strings.HasPrefix(ref, "refs/heads/release/"):
			name = strings.TrimPrefix(ref, "refs/heads/")
		case strings.HasPrefix(ref, "refs/remotes/origin/release/"):
			name = strings.TrimPrefix(ref, "refs/remotes/origin/")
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
		if order := compareNumericPrefix(branches[i].Major, branches[j].Major); order != 0 {
			return order < 0
		}
		if order := compareNumericPrefix(branches[i].Minor, branches[j].Minor); order != 0 {
			return order < 0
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

// compareNumericPrefix orders the leading decimal digits of a and b like
// `sort -n`: arbitrary precision, with non-numeric and empty prefixes as zero.
func compareNumericPrefix(a, b string) int {
	normalizedA, normalizedB := normalizeNumericPrefix(a), normalizeNumericPrefix(b)
	if len(normalizedA) != len(normalizedB) {
		return cmp.Compare(len(normalizedA), len(normalizedB))
	}
	return strings.Compare(normalizedA, normalizedB)
}

func normalizeNumericPrefix(value string) string {
	index := 0
	for index < len(value) && (value[index] >= '0' && value[index] <= '9') {
		index++
	}
	digits := strings.TrimLeft(value[:index], "0")
	if digits == "" {
		return "0"
	}
	return digits
}
