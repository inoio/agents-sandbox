package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRegistryCompleteness(t *testing.T) {
	if len(commands) == 0 {
		t.Fatal("commands registry is empty")
	}
	names := make([]string, 0, len(commands))
	seen := make(map[string]bool, len(commands))
	help := rootHelp()
	offset := 0
	for _, entry := range commands {
		if entry.name == "" {
			t.Error("registry entry has empty name")
		}
		if seen[entry.name] {
			t.Errorf("duplicate command name %q", entry.name)
		}
		seen[entry.name] = true
		names = append(names, entry.name)

		prefix := "  " + entry.name
		if !strings.HasPrefix(entry.helpLine, prefix) {
			t.Errorf("%s helpLine %q does not start with %q", entry.name, entry.helpLine, prefix)
		}
		if count := strings.Count(help, entry.helpLine); count != 1 {
			t.Errorf("%s helpLine appears %d times in rootHelp, want 1", entry.name, count)
		}
		index := strings.Index(help[offset:], entry.helpLine)
		if index < 0 {
			t.Errorf("%s helpLine is missing or out of order in rootHelp", entry.name)
		} else {
			offset += index + len(entry.helpLine)
		}
		if entry.run == nil {
			t.Errorf("%s run is nil", entry.name)
		}
		if got := commandHonorsCancellation([]string{entry.name}); got != entry.cancellationAware {
			t.Errorf(
				"%s cancellationAware = %v, commandHonorsCancellation = %v",
				entry.name,
				entry.cancellationAware,
				got,
			)
		}
		if got := commandCancelsChildrenOnSignal([]string{entry.name}); got != entry.cancelsChildrenOnSignal {
			t.Errorf(
				"%s cancelsChildrenOnSignal = %v, commandCancelsChildrenOnSignal = %v",
				entry.name,
				entry.cancelsChildrenOnSignal,
				got,
			)
		}
	}

	var stderr bytes.Buffer
	if status := writeMissingSubcommand(&stderr); status != 2 {
		t.Errorf("writeMissingSubcommand status = %d, want 2", status)
	}
	want := "devtool: expected a subcommand: " + strings.Join(names, ", ") + "\n"
	if stderr.String() != want {
		t.Errorf("missing subcommand stderr = %q, want %q", stderr.String(), want)
	}
}

func TestRootHelpPreservesText(t *testing.T) {
	want := `devtool - repository maintenance helpers.

Usage:
  devtool <subcommand> [options]

Subcommands:
  changed-files       Print the paths a diff touched, one per line.
  changed-packages    Print the Go package directories a diff touched.
  changed-targets     Map the changed files to the make check targets to run.
  release-branch      Print the highest release branch as "major minor ref name".
  backport-audit      Report merged needs-backport PRs missing from the newest release line.
  open-backport-pr    Port a merged PR onto the newest release line and open its backport PR.
  pr-review-state     Snapshot a pull request's review state to a table and JSON file.
  pr-review-record    Post a review record marker at the current head.
  pr-review-resolve   Reply to and resolve a pull request review thread.
  pr-review-gate      Decide whether a pull request may enter the merge queue.
  coderabbit-allowance  Report whether a pull request author's hourly CodeRabbit allowance is free or spent
                        (with no PR: the gh account's own pool).
  request-coderabbit    Request a CodeRabbit review after the file and allowance preflights.
  request-coderabbit-review Use a free CodeRabbit allowance slot for one head.
  wait-for-checks           Wait for a pull request's checks to settle at one head.
  wait-for-review           Wait, bounded, for a review at one head.
  wait-for-greptile         Wait for Greptile's summary at one head and print its adoption body.
  enqueue-pr                Enqueue a pull request or stack into the merge queue.
  journeys-summary          Render the harness-journey test2json stream as a report.
  docs-examples             Validate fenced YAML examples in the documentation.
  check-docs                Validate documentation links, fragments, and terminology.
  docs-linkcheck            Run the documentation link and YAML-example checks together.
  brain-check               Check the Operator brain's structural rules.
  rebase-status             Summarize a rebase in progress: step, unmerged paths, and conflict markers.
  upstream-drift            Report how far the upstream branch moved and which overlapping files changed.
  reviewed-releases         Report agents whose latest release is ahead of the release their transfer policy was reviewed against.
  new-changelog-fragment    Create a changelog fragment under changelog.d/.
  classify-changes          Classify a changed-file list into code, exec, and harness flags.
  cleanup-merged-branches   Prune merged branches and their worktrees, then report what is left.
  ci-guards                 Validate the CI path classification and workflow invariants.
  update-prs                Update open pull request branches from their bases, bottom-up through a stack.
  fetch-base                Fetch a base branch into its remote-tracking ref with hooks disabled.
  coverage-patch            Report uncovered added Go lines from a coverage profile.
  check-base-merge          Verify HEAD merges with the base branch and compiles.
  check-deadcode            Run the dead-code gate over the pinned analysis.
  check-changelog           Validate changelog fragment names, presence, and PR slugs.
  event-base                 Print the base commit SHA for the current GitHub event.

Exit status: 0 on success (each command documents its other clean or domain
exit codes); 2 on a usage error; git and gh failures propagate their stderr and
non-zero exit status.
`
	if got := rootHelp(); got != want {
		t.Fatalf("rootHelp() = %q, want %q", got, want)
	}
}
