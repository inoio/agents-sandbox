// Package reviewed reports whether an agent's latest release is ahead of the
// release its strict transfer policy was reviewed against.
package reviewed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer/versions"
)

// Report resolves agentName's latest release through the agent's own resolver
// and reports whether it is strictly newer than reviewedVersion.
type Report func(ctx context.Context, agentName, reviewedVersion string) (string, bool, error)

// Row is one agent's reviewed-versus-latest comparison.
type Row struct {
	Agent    string
	Reviewed string
	Latest   string
	Ahead    bool
}

// Options configures a report; the zero Options resolve and compare every
// agent through its own profile.
type Options struct {
	// Report resolves one agent's latest release and whether it is ahead of
	// the reviewed version; nil reports through the agent profile's own
	// resolver and comparison.
	//exhaustruct:optional
	Report Report
	// StepSummary is the GitHub Actions step summary file to append the table
	// to; empty disables the Actions emissions (the per-agent warnings and the
	// summary append).
	//exhaustruct:optional
	StepSummary string
	// TrackerBody is the file to write the tracking issue body to: the table
	// and re-review notes when at least one agent is ahead, empty otherwise.
	// Empty disables the write. A write failure is reported on stderr and
	// makes Run return 1.
	//exhaustruct:optional
	TrackerBody string
}

// Run prints the reviewed-versus-latest table for every agent whose transfer
// policy carries a reviewed version, and returns the process exit status: 0
// when the report ran, an agent ahead or not, and 1 when an agent's latest
// release or its comparison could not be resolved. In GitHub Actions (a
// non-empty options.StepSummary) it also emits a ::warning:: per agent ahead
// and appends the table to the step summary. With a non-empty
// options.TrackerBody it writes the tracking issue body when the report
// succeeded, leaving the file unwritten on an unresolved release.
func Run(ctx context.Context, options Options, stdout, stderr io.Writer) int {
	report := options.Report
	if report == nil {
		report = reportReviewedAgent
	}
	rows, failed := collectRows(ctx, report, stderr)
	if options.StepSummary != "" {
		emitActions(rows, options.StepSummary, stdout)
	}
	fmt.Fprint(stdout, formatTable(rows))
	if failed {
		return 1
	}
	if options.TrackerBody != "" {
		if err := os.WriteFile(options.TrackerBody, []byte(trackerBody(rows)), 0o600); err != nil {
			fmt.Fprintf(stderr, "reviewed-releases: cannot write the tracker body: %v\n", err)
			return 1
		}
	}
	return 0
}

// trackerBody renders the tracking issue body: empty when no agent is ahead,
// otherwise the report table plus the manual re-review steps and a note that
// the workflow rewrites the issue body on every run.
func trackerBody(rows []Row) string {
	ahead := false
	for _, row := range rows {
		if row.Ahead {
			ahead = true
			// gomutants:disable-next-line INVERT_LOOP_CTRL reason="the result depends only on whether any row is Ahead, so continuing the scan after the first hit assigns the same value"
			break
		}
	}
	if !ahead {
		return ""
	}
	return formatTable(rows) +
		"\nThe strict transfer re-review is manual: follow the `release` skill and the policy maintenance steps in `.operator-shared/specs/onboarding/learn-mode/config-transfer.md`.\n\n" +
		"_This issue is rewritten on every run by the `reviewed-releases` job in `.github/workflows/ci.yml`._\n"
}

// reviewedAgent is an agent and the release its transfer policy was reviewed
// against.
type reviewedAgent struct {
	name    string
	version string
}

// reviewedAgents returns, in the registry's sorted order, every registered
// agent whose transfer policy carries a reviewed version. The versions come
// from the single source the policies' HarnessVersion reads, never a second
// list.
func reviewedAgents() []reviewedAgent {
	var agents []reviewedAgent
	for _, name := range agent.Names() {
		version := versions.Reviewed[name]
		if version == "" {
			continue
		}
		agents = append(agents, reviewedAgent{name: name, version: version})
	}
	return agents
}

// collectRows resolves and compares every reviewed agent, printing one stderr
// line per agent it cannot resolve or compare, and reports whether any failed.
func collectRows(ctx context.Context, report Report, stderr io.Writer) ([]Row, bool) {
	//exhaustruct:ignore // a row appears only when the report resolved both sides
	var rows []Row
	failed := false
	for _, agentEntry := range reviewedAgents() {
		latest, ahead, err := report(ctx, agentEntry.name, agentEntry.version)
		if err != nil {
			fmt.Fprintf(stderr, "reviewed-releases: %s: %v\n", agentEntry.name, err)
			failed = true
			continue
		}
		rows = append(rows, Row{
			Agent:    agentEntry.name,
			Reviewed: agentEntry.version,
			Latest:   latest,
			Ahead:    ahead,
		})
	}
	return rows, failed
}

// emitActions emits the per-agent ::warning:: lines for the agents ahead on
// stdout and appends the table to the step summary file.
func emitActions(rows []Row, stepSummary string, stdout io.Writer) {
	for _, row := range rows {
		if !row.Ahead {
			continue
		}
		fmt.Fprintf(
			stdout,
			"::warning::%s latest %s is ahead of the reviewed %s; re-review the strict transfer policy\n",
			row.Agent, row.Latest, row.Reviewed,
		)
	}
	if err := appendSummary(stepSummary, "## Reviewed vs latest releases\n\n"+formatTable(rows)); err != nil {
		fmt.Fprintf(stdout, "::warning::cannot append the step summary: %v\n", err)
	}
}

func appendSummary(path, text string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(text)
	return errors.Join(err, file.Close())
}

// formatTable renders the rows as the Markdown table the report prints and the
// step summary carries.
func formatTable(rows []Row) string {
	var table strings.Builder
	table.WriteString("| Agent | Reviewed | Latest | Ahead |\n")
	table.WriteString("| --- | --- | --- | --- |\n")
	for _, row := range rows {
		aheadCell := "no"
		if row.Ahead {
			aheadCell = "yes"
		}
		fmt.Fprintf(&table, "| %s | %s | %s | %s |\n", row.Agent, row.Reviewed, row.Latest, aheadCell)
	}
	return table.String()
}

// reportReviewedAgent resolves and compares one agent through its own profile:
// the single registry lookup serves both halves, so an agent the registry does
// not know has no profile and no version comparison, and is refused here
// instead of being tolerated by one half.
func reportReviewedAgent(ctx context.Context, agentName, reviewed string) (string, bool, error) {
	profile, _ := agent.Lookup(agentName)
	checker, ok := agent.AsUpgradeChecker(profile)
	if !ok {
		return "", false, fmt.Errorf("agent %q has no version comparison", agentName)
	}
	latest, err := checker.LatestVersion(ctx)
	if err != nil {
		return "", false, err
	}
	ahead, err := checker.NewerThan(latest, reviewed)
	if err != nil {
		return "", false, err
	}
	return latest, ahead, nil
}
