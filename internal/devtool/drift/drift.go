package drift

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

// Options configures an upstream drift report.
type Options struct {
	Base    string
	Repo    string
	NoFetch bool
	Quiet   bool
}

type reportData struct {
	mergeBase       string
	upstreamCommits []string
	branchCommits   []string
	upstreamFiles   []string
	branchFiles     []string
	overlap         []string
}

// Run prints how far options.Base has moved past options.Repo's HEAD and
// whether both sides changed the same files, returning the process exit status.
// Any successful report exits 0, drift or not.
func Run(
	ctx context.Context,
	runner git.Runner,
	options Options,
	stdout, stderr io.Writer,
) int {
	repo := options.Repo
	if _, err := runner.Run(ctx, repo, "rev-parse", "--git-dir"); err != nil {
		fmt.Fprintf(stderr, "upstream-drift: not a git repository: %s\n", repo)
		return 2
	}

	if !options.NoFetch {
		if _, err := runner.Run(ctx, repo, "fetch", "--quiet", "origin"); err != nil {
			writeGitFailure(stderr, err)
			fmt.Fprintln(
				stderr,
				"upstream-drift: git fetch origin failed (use --no-fetch to compare against local refs)",
			)
			return 2
		}
	}

	if _, err := runner.Run(ctx, repo, "rev-parse", "--verify", "--quiet", options.Base+"^{commit}"); err != nil {
		fmt.Fprintf(stderr, "upstream-drift: upstream ref not found: %s\n", options.Base)
		return 2
	}

	mergeBaseOutput, err := runner.Run(ctx, repo, "merge-base", options.Base, "HEAD")
	mergeBase := strings.TrimSpace(mergeBaseOutput)
	if err != nil {
		if isNoMergeBase(err, mergeBase) {
			fmt.Fprintf(stderr, "upstream-drift: no merge-base between %s and HEAD\n", options.Base)
			return 2
		}
		return writeGitFailure(stderr, err)
	}
	if mergeBase == "" {
		fmt.Fprintf(stderr, "upstream-drift: no merge-base between %s and HEAD\n", options.Base)
		return 2
	}

	upstreamRange := mergeBase + ".." + options.Base
	branchRange := mergeBase + "..HEAD"

	upstreamCommits, err := runner.Run(ctx, repo, "log", "--oneline", upstreamRange)
	if err != nil {
		return writeGitFailure(stderr, err)
	}
	branchCommits, err := runner.Run(ctx, repo, "log", "--oneline", branchRange)
	if err != nil {
		return writeGitFailure(stderr, err)
	}
	upstreamDiff, err := runner.Run(ctx, repo, "diff", "--name-only", upstreamRange)
	if err != nil {
		return writeGitFailure(stderr, err)
	}
	branchDiff, err := runner.Run(ctx, repo, "diff", "--name-only", branchRange)
	if err != nil {
		return writeGitFailure(stderr, err)
	}

	upstreamFiles := sortedLines(upstreamDiff)
	branchFiles := sortedLines(branchDiff)
	data := reportData{
		mergeBase:       mergeBase,
		upstreamCommits: splitNonEmptyLines(upstreamCommits),
		branchCommits:   splitNonEmptyLines(branchCommits),
		upstreamFiles:   upstreamFiles,
		branchFiles:     branchFiles,
		overlap:         sortedIntersection(upstreamFiles, branchFiles),
	}

	fmt.Fprint(stdout, formatSummary(options.Base, data))

	if options.Quiet {
		return 0
	}

	if len(data.upstreamCommits) > 0 {
		fmt.Fprintln(stdout, "\nUpstream commits:")
		for _, line := range data.upstreamCommits {
			fmt.Fprintf(stdout, "  %s\n", line)
		}
	}
	if len(data.overlap) > 0 {
		fmt.Fprintln(stdout, "\nUpstream commits touching the overlap:")
		args := append([]string{"log", "--oneline", upstreamRange, "--"}, data.overlap...)
		overlapLog, err := runner.Run(ctx, repo, args...)
		if err != nil {
			return writeGitFailure(stderr, err)
		}
		for _, line := range splitNonEmptyLines(overlapLog) {
			fmt.Fprintf(stdout, "  %s\n", line)
		}
	}
	return 0
}

func isNoMergeBase(err error, output string) bool {
	return git.ExitStatus(err) == 1 &&
		strings.TrimSpace(git.Stderr(err)) == "" &&
		output == ""
}

func writeGitFailure(stderr io.Writer, err error) int {
	if text := git.Stderr(err); text != "" {
		fmt.Fprint(stderr, text)
	}
	return git.ExitStatus(err)
}

func splitNonEmptyLines(output string) []string {
	var lines []string
	for line := range strings.SplitSeq(output, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func sortedLines(output string) []string {
	lines := splitNonEmptyLines(output)
	slices.Sort(lines)
	return lines
}

func sortedIntersection(first, second []string) []string {
	var overlap []string
	firstIndex, secondIndex := 0, 0
	for firstIndex < len(first) && secondIndex < len(second) {
		switch {
		case first[firstIndex] < second[secondIndex]:
			firstIndex++
		case first[firstIndex] > second[secondIndex]:
			secondIndex++
		default:
			overlap = append(overlap, first[firstIndex])
			firstIndex++
			secondIndex++
		}
	}
	return overlap
}

func shortHash(hash string) string {
	if len(hash) <= 12 {
		return hash
	}
	return hash[:12]
}

func formatSummary(base string, data reportData) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "upstream drift: base=%s merge-base=%s\n", base, shortHash(data.mergeBase))
	fmt.Fprintf(&builder, "  upstream commits since merge-base: %d\n", len(data.upstreamCommits))
	fmt.Fprintf(&builder, "  branch commits since merge-base:   %d\n", len(data.branchCommits))
	fmt.Fprintf(&builder, "  upstream files changed:            %d\n", len(data.upstreamFiles))
	fmt.Fprintf(&builder, "  branch files changed:              %d\n", len(data.branchFiles))
	fmt.Fprintf(&builder, "  files changed on both sides:       %d\n", len(data.overlap))
	if len(data.overlap) > 0 {
		builder.WriteString("\nLikely conflict sites (changed on both sides):\n")
		for _, path := range data.overlap {
			fmt.Fprintf(&builder, "  %s\n", path)
		}
	} else {
		builder.WriteString("\nNo file changed on both sides in the final trees - likely a clean rebase.\n")
	}
	return builder.String()
}
