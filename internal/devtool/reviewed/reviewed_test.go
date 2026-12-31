package reviewed

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer/versions"
)

// reviewedPairs derives the agents whose transfer policy carries a reviewed
// version straight from the policies, so the test never keeps a second list of
// them.
func reviewedPairs(t *testing.T) [][2]string {
	t.Helper()
	var pairs [][2]string
	for _, name := range agent.Names() {
		policy, ok := transfer.PolicyFor(name)
		if !ok {
			continue
		}
		if version := policy.HarnessVersion(); version != "" {
			pairs = append(pairs, [2]string{name, version})
		}
	}
	if len(pairs) == 0 {
		t.Fatal("no agent carries a reviewed transfer policy")
	}
	return pairs
}

const testLatest = "999.0.0"

func expectedTable(pairs [][2]string, ahead map[string]bool) string {
	var table strings.Builder
	table.WriteString("| Agent | Reviewed | Latest | Ahead |\n")
	table.WriteString("| --- | --- | --- | --- |\n")
	for _, pair := range pairs {
		aheadCell := "no"
		if ahead[pair[0]] {
			aheadCell = "yes"
		}
		fmt.Fprintf(&table, "| %s | %s | %s | %s |\n", pair[0], pair[1], testLatest, aheadCell)
	}
	return table.String()
}

func TestRunReportsEveryPolicyAgent(t *testing.T) {
	pairs := reviewedPairs(t)
	var reported [][3]string
	report := func(_ context.Context, agentName, reviewedVersion string) (string, bool, error) {
		reported = append(reported, [3]string{agentName, reviewedVersion, testLatest})
		return testLatest, false, nil
	}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		Options{Report: report},
		&stdout, &stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	wantReported := make([][3]string, len(pairs))
	for index, pair := range pairs {
		wantReported[index] = [3]string{pair[0], pair[1], testLatest}
	}
	if diff := cmp.Diff(wantReported, reported); diff != "" {
		t.Errorf("reported agents (-want +got):\n%s", diff)
	}
	want := expectedTable(pairs, nil)
	if diff := cmp.Diff(want, stdout.String()); diff != "" {
		t.Errorf("stdout (-want +got):\n%s", diff)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func expectedTrackerBody(table string) string {
	return table +
		"\nThe strict transfer re-review is manual: follow the `release` skill and the policy maintenance steps in `.operator-shared/specs/onboarding/learn-mode/config-transfer.md`.\n\n" +
		"_This issue is rewritten on every run by the `reviewed-releases` job in `.github/workflows/ci.yml`._\n"
}

func TestRunWritesTrackerBodyWhenAnAgentIsAhead(t *testing.T) {
	pairs := reviewedPairs(t)
	first := pairs[0][0]
	tracker := filepath.Join(t.TempDir(), "tracker.md")
	report := func(_ context.Context, agentName, _ string) (string, bool, error) {
		return testLatest, agentName == first, nil
	}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		Options{Report: report, TrackerBody: tracker},
		&stdout, &stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	want := expectedTrackerBody(expectedTable(pairs, map[string]bool{first: true}))
	if diff := cmp.Diff(want, readText(t, tracker)); diff != "" {
		t.Errorf("tracker body (-want +got):\n%s", diff)
	}
	info, err := os.Stat(tracker)
	if err != nil {
		t.Fatalf("stat tracker: %v", err)
	}
	if diff := cmp.Diff(os.FileMode(0o600), info.Mode().Perm()); diff != "" {
		t.Errorf("tracker mode (-want +got):\n%s", diff)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunWritesAnEmptyTrackerBodyWhenNoAgentIsAhead(t *testing.T) {
	tracker := filepath.Join(t.TempDir(), "tracker.md")
	if err := os.WriteFile(tracker, []byte("stale body\n"), 0o644); err != nil {
		t.Fatalf("seed tracker: %v", err)
	}
	report := func(context.Context, string, string) (string, bool, error) {
		return testLatest, false, nil
	}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		Options{Report: report, TrackerBody: tracker},
		&stdout, &stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	if diff := cmp.Diff("", readText(t, tracker)); diff != "" {
		t.Errorf("tracker body (-want +got):\n%s", diff)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunTrackerBodyWriteFailure(t *testing.T) {
	report := func(context.Context, string, string) (string, bool, error) {
		return testLatest, true, nil
	}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		Options{
			Report:      report,
			TrackerBody: filepath.Join(t.TempDir(), "missing", "tracker.md"),
		},
		&stdout, &stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if !strings.Contains(stderr.String(), "cannot write the tracker body") {
		t.Errorf("stderr = %q, want a tracker-body write failure", stderr.String())
	}
}

func TestRunReportFailureLeavesTrackerBodyUnwritten(t *testing.T) {
	pairs := reviewedPairs(t)
	failing := pairs[0][0]
	tracker := filepath.Join(t.TempDir(), "tracker.md")
	report := func(_ context.Context, agentName, _ string) (string, bool, error) {
		if agentName == failing {
			return "", false, errors.New("endpoint down")
		}
		return testLatest, false, nil
	}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		Options{Report: report, TrackerBody: tracker},
		&stdout, &stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if _, err := os.Stat(tracker); !os.IsNotExist(err) {
		t.Fatalf("tracker body was written on a failed report (stat err = %v)", err)
	}
}

func TestRunWarnsAboutAheadAgentsInActions(t *testing.T) {
	pairs := reviewedPairs(t)
	// The ahead agent is last, so a warning loop that stops at the first
	// non-ahead row instead of skipping it loses the warning.
	last := pairs[len(pairs)-1]
	summary := filepath.Join(t.TempDir(), "summary.md")
	report := func(_ context.Context, agentName, _ string) (string, bool, error) {
		return testLatest, agentName == last[0], nil
	}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		Options{Report: report, StepSummary: summary},
		&stdout, &stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	wantWarning := fmt.Sprintf(
		"::warning::%s latest %s is ahead of the reviewed %s; re-review the strict transfer policy\n",
		last[0], testLatest, last[1],
	)
	want := wantWarning + expectedTable(pairs, map[string]bool{last[0]: true})
	if diff := cmp.Diff(want, stdout.String()); diff != "" {
		t.Errorf("stdout (-want +got):\n%s", diff)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
	wantSummary := "## Reviewed vs latest releases\n\n" + expectedTable(pairs, map[string]bool{last[0]: true})
	summaryContent := readText(t, summary)
	if diff := cmp.Diff(wantSummary, summaryContent); diff != "" {
		t.Errorf("step summary (-want +got):\n%s", diff)
	}
}

func TestRunAppendsToAnExistingSummary(t *testing.T) {
	pairs := reviewedPairs(t)
	summary := filepath.Join(t.TempDir(), "summary.md")
	if err := os.WriteFile(summary, []byte("existing\n"), 0o644); err != nil {
		t.Fatalf("seed summary: %v", err)
	}
	report := func(context.Context, string, string) (string, bool, error) {
		return testLatest, false, nil
	}
	var stdout, stderr bytes.Buffer
	if status := Run(
		context.Background(),
		Options{Report: report, StepSummary: summary},
		&stdout, &stderr,
	); status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	want := "existing\n## Reviewed vs latest releases\n\n" + expectedTable(pairs, nil)
	if diff := cmp.Diff(want, readText(t, summary)); diff != "" {
		t.Errorf("step summary (-want +got):\n%s", diff)
	}
}

func TestRunWithoutSummaryStaysQuiet(t *testing.T) {
	pairs := reviewedPairs(t)
	report := func(context.Context, string, string) (string, bool, error) {
		return testLatest, true, nil
	}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		Options{Report: report},
		&stdout, &stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	if strings.Contains(stdout.String(), "::warning::") {
		t.Errorf("stdout = %q, want no warning outside GitHub Actions", stdout.String())
	}
	want := expectedTable(pairs, allAhead(pairs))
	if diff := cmp.Diff(want, stdout.String()); diff != "" {
		t.Errorf("stdout (-want +got):\n%s", diff)
	}
}

func allAhead(pairs [][2]string) map[string]bool {
	ahead := make(map[string]bool, len(pairs))
	for _, pair := range pairs {
		ahead[pair[0]] = true
	}
	return ahead
}

func TestRunReportFailure(t *testing.T) {
	pairs := reviewedPairs(t)
	failing := pairs[0][0]
	report := func(_ context.Context, agentName, _ string) (string, bool, error) {
		if agentName == failing {
			return "", false, errors.New("endpoint down")
		}
		return testLatest, false, nil
	}
	var stdout, stderr bytes.Buffer
	status := Run(context.Background(), Options{Report: report}, &stdout, &stderr)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	wantStderr := "reviewed-releases: " + failing + ": endpoint down\n"
	if diff := cmp.Diff(wantStderr, stderr.String()); diff != "" {
		t.Errorf("stderr (-want +got):\n%s", diff)
	}
	want := expectedTable(pairs[1:], nil)
	if diff := cmp.Diff(want, stdout.String()); diff != "" {
		t.Errorf("stdout (-want +got):\n%s", diff)
	}
}

func TestRunSummaryWriteFailureWarns(t *testing.T) {
	report := func(context.Context, string, string) (string, bool, error) {
		return testLatest, false, nil
	}
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		Options{Report: report, StepSummary: filepath.Join(t.TempDir(), "missing", "summary.md")},
		&stdout, &stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	if !strings.Contains(stdout.String(), "::warning::") ||
		!strings.Contains(stdout.String(), "step summary") {
		t.Errorf("stdout = %q, want a step-summary warning", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

// stubProfile is a registered agent whose resolver and comparison are the
// test's closures. The registry holds no offline agent, so the default seam's
// success path needs one.
type stubProfile struct {
	resolveLatest func(context.Context) (string, error)
	compare       func(latest, reviewed string) (bool, error)
}

const stubProfileName = "reviewed-stub"

func TestAppendSummaryReportsAFailedWrite(t *testing.T) {
	const fullDevice = "/dev/full"
	if _, err := os.Stat(fullDevice); err != nil {
		t.Skipf("no %s on this platform", fullDevice)
	}

	if err := appendSummary(fullDevice, "table"); err == nil {
		t.Fatal("appendSummary on a full device reported no error")
	}
}

func TestAppendSummaryCreatesAnOwnerOnlyFile(t *testing.T) {
	summary := filepath.Join(t.TempDir(), "summary.md")
	if err := appendSummary(summary, "table"); err != nil {
		t.Fatalf("appendSummary: %v", err)
	}
	info, err := os.Stat(summary)
	if err != nil {
		t.Fatalf("stat summary: %v", err)
	}
	if diff := cmp.Diff(os.FileMode(0o600), info.Mode().Perm()); diff != "" {
		t.Errorf("summary mode (-want +got):\n%s", diff)
	}
}

func TestAppendSummaryReportsAFailedOpen(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing", "summary.md")
	err := appendSummary(missing, "table")
	if err == nil {
		t.Fatal("appendSummary reported no error for a missing directory")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want the open failure to report the missing path", err)
	}
}
func (*stubProfile) Name() string               { return stubProfileName }
func (*stubProfile) ConfigDirName() string      { return stubProfileName }
func (*stubProfile) ImageSpec() agent.ImageSpec { return agent.ImageSpec{} }
func (*stubProfile) Experimental() bool         { return false }

func (s *stubProfile) LatestVersion(ctx context.Context) (string, error) {
	return s.resolveLatest(ctx)
}

func (s *stubProfile) NewerThan(a, b string) (bool, error) { return s.compare(a, b) }

func registerStubProfile(
	t *testing.T,
	resolve func(context.Context) (string, error),
	compare func(string, string) (bool, error),
) {
	t.Helper()
	agent.Register(&stubProfile{resolveLatest: resolve, compare: compare})
}

// TestReportReviewedAgentDefault pins the default seam: one registry lookup
// serves resolve and compare, the comparison sees latest first, a resolver or
// comparison failure propagates, and an agent the registry does not know is
// refused instead of tolerated.
func TestReportReviewedAgentDefault(t *testing.T) {
	t.Run("resolves and compares through the profile", func(t *testing.T) {
		var compared [2]string
		registerStubProfile(t,
			func(context.Context) (string, error) { return "1.2.3", nil },
			func(latest, reviewed string) (bool, error) {
				compared = [2]string{latest, reviewed}
				return true, nil
			},
		)
		latest, ahead, err := reportReviewedAgent(context.Background(), stubProfileName, "1.0.0")
		if err != nil {
			t.Fatalf("reportReviewedAgent: %v", err)
		}
		if latest != "1.2.3" || !ahead {
			t.Errorf("reportReviewedAgent = (%q, %t), want (\"1.2.3\", true)", latest, ahead)
		}
		if diff := cmp.Diff([2]string{"1.2.3", "1.0.0"}, compared); diff != "" {
			t.Errorf("NewerThan arguments (-want +got):\n%s", diff)
		}
	})
	t.Run("a not-ahead comparison is reported as such", func(t *testing.T) {
		registerStubProfile(t,
			func(context.Context) (string, error) { return "1.2.3", nil },
			func(string, string) (bool, error) { return false, nil },
		)
		latest, ahead, err := reportReviewedAgent(context.Background(), stubProfileName, "1.0.0")
		if err != nil {
			t.Fatalf("reportReviewedAgent: %v", err)
		}
		if latest != "1.2.3" || ahead {
			t.Errorf("reportReviewedAgent = (%q, %t), want (\"1.2.3\", false)", latest, ahead)
		}
	})
	t.Run("resolver failure propagates", func(t *testing.T) {
		registerStubProfile(t,
			func(context.Context) (string, error) { return "", errors.New("endpoint down") },
			func(string, string) (bool, error) { return false, nil },
		)
		latest, ahead, err := reportReviewedAgent(context.Background(), stubProfileName, "1.0.0")
		if err == nil {
			t.Fatal("err = nil, want the resolver failure")
		}
		if latest != "" || ahead {
			t.Errorf("reportReviewedAgent = (%q, %t), want (\"\", false)", latest, ahead)
		}
	})
	t.Run("comparison failure propagates", func(t *testing.T) {
		registerStubProfile(t,
			func(context.Context) (string, error) { return "1.2.3", nil },
			func(string, string) (bool, error) { return false, errors.New("unparseable version") },
		)
		latest, ahead, err := reportReviewedAgent(context.Background(), stubProfileName, "1.0.0")
		if err == nil {
			t.Fatal("err = nil, want the comparison failure")
		}
		if latest != "" || ahead {
			t.Errorf("reportReviewedAgent = (%q, %t), want (\"\", false)", latest, ahead)
		}
	})
	t.Run("unknown agent is refused", func(t *testing.T) {
		latest, ahead, err := reportReviewedAgent(context.Background(), "no-such-agent", "1.0.0")
		if err == nil {
			t.Fatal("err = nil, want an error for an unknown agent")
		}
		if latest != "" || ahead {
			t.Errorf("reportReviewedAgent = (%q, %t), want (\"\", false)", latest, ahead)
		}
	})
}

// TestReviewedAgentsSkipsAnEmptyReviewedVersion pins that an agent whose
// registry entry carries an empty reviewed version is left out of the report:
// a miss and an empty entry are the same "no reviewed version".
func TestReviewedAgentsSkipsAnEmptyReviewedVersion(t *testing.T) {
	registerStubProfile(t,
		func(context.Context) (string, error) { return "", nil },
		func(string, string) (bool, error) { return false, nil },
	)
	versions.Reviewed[stubProfileName] = ""
	t.Cleanup(func() { delete(versions.Reviewed, stubProfileName) })
	for _, entry := range reviewedAgents() {
		if entry.name == stubProfileName {
			t.Fatalf("reviewedAgents reported %q with an empty reviewed version", stubProfileName)
		}
	}
}

// TestRunDefaultSeamsFailOnUnresolvableReleases drives Run with the zero
// Options on a cancelled context: the default seam takes over, and every
// resolver fails on the context before any request leaves, so the report is
// non-zero and names each agent.
func TestRunDefaultSeamsFailOnUnresolvableReleases(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pairs := reviewedPairs(t)
	var stdout, stderr bytes.Buffer
	status := Run(ctx, Options{}, &stdout, &stderr)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	for _, pair := range pairs {
		want := "reviewed-releases: " + pair[0] + ":"
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr = %q, want it to contain %q", stderr.String(), want)
		}
	}
	// Every agent failed, so the table holds only its header.
	want := "| Agent | Reviewed | Latest | Ahead |\n| --- | --- | --- | --- |\n"
	if diff := cmp.Diff(want, stdout.String()); diff != "" {
		t.Errorf("stdout (-want +got):\n%s", diff)
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(content)
}
