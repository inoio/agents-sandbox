package release

import (
	"cmp"
	"context"
	"slices"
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
func LatestBranch(ctx context.Context, runner git.Runner, repo string) (Branch, bool, error) {
	output, err := runner.Run(
		ctx,
		repo,
		"for-each-ref",
		"--format=%(refname)",
		"refs/heads/release/*",
		"refs/remotes/origin/release/*",
	)
	if err != nil {
		return Branch{}, false, err
	}
	branch, found := LatestBranchFromOutput(output)
	return branch, found, nil
}

// LatestBranchFromOutput selects the highest release branch from
// `for-each-ref --format=%(refname)` output.
func LatestBranchFromOutput(output string) (Branch, bool) {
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
		return Branch{}, false
	}
	slices.SortFunc(branches, func(left, right Branch) int {
		if order := compareNumericPrefix(left.Major, right.Major); order != 0 {
			return order
		}
		if order := compareNumericPrefix(left.Minor, right.Minor); order != 0 {
			return order
		}
		return strings.Compare(left.Line(), right.Line())
	})
	return branches[len(branches)-1], true
}

func splitLines(output string) []string {
	output = strings.TrimRight(output, "\n")
	if output == "" {
		return nil
	}
	return strings.Split(output, "\n")
}

type decimalPrefix struct {
	negative bool
	integer  string
	fraction string
}

// compareNumericPrefix orders the leading decimal prefixes of a and b like
// `sort -n`: arbitrary precision, optional sign, an optional fractional part,
// and trailing non-numeric text ignored.
func compareNumericPrefix(a, b string) int {
	parsedA, parsedB := parseDecimalPrefix(a), parseDecimalPrefix(b)
	switch {
	case parsedA.negative && !parsedB.negative:
		return -1
	case !parsedA.negative && parsedB.negative:
		return 1
	case parsedA.negative:
		return -compareDecimalMagnitude(parsedA, parsedB)
	default:
		return compareDecimalMagnitude(parsedA, parsedB)
	}
}

func compareDecimalMagnitude(a, b decimalPrefix) int {
	if len(a.integer) != len(b.integer) {
		return cmp.Compare(len(a.integer), len(b.integer))
	}
	if order := strings.Compare(a.integer, b.integer); order != 0 {
		return order
	}
	return strings.Compare(a.fraction, b.fraction)
}

func parseDecimalPrefix(value string) decimalPrefix {
	index := 0
	negative := false
	if index < len(value) && value[index] == '-' {
		negative = true
		index++
	}
	integerStart := index
	for index < len(value) && value[index] >= '0' && value[index] <= '9' {
		index++
	}
	integer := strings.TrimLeft(value[integerStart:index], "0")
	if integer == "" {
		integer = "0"
	}
	var fraction string
	if index < len(value) && value[index] == '.' {
		index++
		fractionStart := index
		for index < len(value) && value[index] >= '0' && value[index] <= '9' {
			index++
		}
		fraction = strings.TrimRight(value[fractionStart:index], "0")
	}
	if integer == "0" && fraction == "" {
		negative = false
	}
	return decimalPrefix{negative: negative, integer: integer, fraction: fraction}
}
