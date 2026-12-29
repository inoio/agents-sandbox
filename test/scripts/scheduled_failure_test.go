package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"go.yaml.in/yaml/v4"
)

func TestScheduledFailureReport(t *testing.T) {
	t.Parallel()
	const jobs = `{"jobs":[
		{"name":"lint","conclusion":"success","html_url":"https://x/1"},
		{"name":"integration (podman build)","conclusion":"failure","html_url":"https://x/2"},
		{"name":"msb","conclusion":"timed_out","html_url":"https://x/3"},
		{"name":"skipped","conclusion":"cancelled","html_url":"https://x/4"}]}`
	const bot = `"author":{"login":"app/github-actions"}`

	t.Run("opens an issue when none is open", func(t *testing.T) {
		t.Parallel()
		run := runScheduledFailure(t, `[
			{"number":3,"title":"[Scheduled failure] fuzz",`+bot+`},
			{"number":4,"title":"[Scheduled failure] ci","author":{"login":"someone"}}]`, jobs)

		assertStatus(t, run.result, 0)
		assertContains(t, "argv", run.argv, "issue create --title [Scheduled failure] ci")
		assertNotContains(t, "argv", run.argv, "issue comment")
		assertContains(t, "body", run.body, "https://github.com/o/r/actions/runs/42/attempts/2")
		assertContains(t, "body", run.body, "Commit: abc123")
		assertContains(t, "body", run.body, "- [integration (podman build)](https://x/2)")
		assertContains(t, "body", run.body, "- [msb](https://x/3)")
		assertNotContains(t, "body", run.body, "lint")
		assertNotContains(t, "body", run.body, "skipped")
		assertContains(t, "argv", run.argv, "repos/o/r/actions/runs/42/attempts/2/jobs")
	})

	t.Run("comments on the open issue", func(t *testing.T) {
		t.Parallel()
		run := runScheduledFailure(t, `[{"number":7,"title":"[Scheduled failure] ci",`+bot+`}]`, jobs)

		assertStatus(t, run.result, 0)
		assertContains(t, "argv", run.argv, "issue comment 7 --body-file")
		assertNotContains(t, "argv", run.argv, "issue create")
		assertContains(t, "body", run.body, "Commit: abc123")
	})

	t.Run("reports even when the jobs cannot be read", func(t *testing.T) {
		t.Parallel()
		run := runScheduledFailure(t, `[]`, "")

		assertStatus(t, run.result, 0)
		assertContains(t, "body", run.body, "job list could not be read")
	})

	t.Run("a failed issue lookup creates nothing", func(t *testing.T) {
		t.Parallel()
		run := runScheduledFailure(t, "", jobs)

		if run.result.Status == 0 {
			t.Error("exit status = 0, want failure")
		}
		assertNotContains(t, "argv", run.argv, "issue create")
	})
}

// A workflow that gains a schedule but is not listed would fail silently.
func TestScheduledFailureCoversEveryScheduledWorkflow(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(repositoryRoot(t), ".github", "workflows")
	listener := readText(t, filepath.Join(dir, "scheduled-failure.yml"))
	match := regexp.MustCompile(`(?m)^    workflows: \[(.*)\]$`).FindStringSubmatch(listener)
	if match == nil {
		t.Fatal("scheduled-failure.yml has no workflow_run.workflows list")
	}
	listed := strings.Split(match[1], ", ")

	var paths []string
	for _, pattern := range []string{"*.yml", "*.yaml"} {
		matched, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			t.Fatalf("list workflows: %v", err)
		}
		paths = append(paths, matched...)
	}
	var scheduled []string
	for _, path := range paths {
		var workflow struct {
			Name string    `yaml:"name"`
			On   yaml.Node `yaml:"on"`
		}
		if err := yaml.Unmarshal([]byte(readText(t, path)), &workflow); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		// Only the mapping form of "on" can carry a schedule.
		var triggers map[string]any
		if workflow.On.Kind == yaml.MappingNode {
			if err := workflow.On.Decode(&triggers); err != nil {
				t.Fatalf("parse the triggers of %s: %v", path, err)
			}
		}
		if _, ok := triggers["schedule"]; !ok {
			continue
		}
		if workflow.Name == "" {
			t.Fatalf("%s has a schedule but no name", path)
		}
		scheduled = append(scheduled, workflow.Name)
	}

	slices.Sort(listed)
	slices.Sort(scheduled)
	if diff := cmp.Diff(scheduled, listed); diff != "" {
		t.Errorf("listed workflows = %q, scheduled workflows = %q (-want +got):\n%s", listed, scheduled, diff)
	}
}

type scheduledFailureRun struct {
	result     ScriptResult
	argv, body string
}

// runScheduledFailure runs the reporter against a fake gh serving the two
// documents; an empty document makes that gh call fail.
func runScheduledFailure(t *testing.T, issues, jobs string) scheduledFailureRun {
	t.Helper()
	root := t.TempDir()
	argvPath := filepath.Join(root, "argv.txt")
	bodyPath := filepath.Join(root, "body.md")
	env := map[string]string{
		"SCHEDULED_FAILURE_FAKE_GH": "1",
		"GH_ARGV":                   argvPath,
		"GH_BODY_COPY":              bodyPath,
		"GH_ISSUES_DOCUMENT":        issues,
		"GH_JOBS_DOCUMENT":          jobs,
		"WORKFLOW_NAME":             "ci",
		"RUN_ID":                    "42",
		"RUN_ATTEMPT":               "2",
		"RUN_URL":                   "https://github.com/o/r/actions/runs/42",
		"HEAD_SHA":                  "abc123",
		"GH_REPO":                   "o/r",
		"PATH":                      BinDir(t, "gh") + string(os.PathListSeparator) + envOption("PATH"),
	}
	script := filepath.Join(repositoryRoot(t), "ci", "report-scheduled-failure.sh")
	run := scheduledFailureRun{result: RunScript(t, root, env, script)}
	run.argv = readText(t, argvPath)
	if body, err := os.ReadFile(bodyPath); err == nil {
		run.body = string(body)
	}
	return run
}

// scheduledFailureFakeGh serves the reporter's gh calls, applying its --jq
// program with the real jq so the filters themselves are under test.
func scheduledFailureFakeGh(args []string) (bool, string, string, int) {
	if envOption("SCHEDULED_FAILURE_FAKE_GH") == "" {
		return false, "", "", 0
	}
	var document string
	switch {
	case args[0] == "api":
		document = envOption("GH_JOBS_DOCUMENT")
	case args[0] == "issue" && args[1] == "list":
		document = envOption("GH_ISSUES_DOCUMENT")
	default:
		body, err := os.ReadFile(args[slices.Index(args, "--body-file")+1])
		if err == nil {
			err = os.WriteFile(envOption("GH_BODY_COPY"), body, 0o600)
		}
		if err != nil {
			return true, "", "fake gh: " + err.Error() + "\n", 1
		}
		return true, "", "", 0
	}
	if document == "" {
		return true, "", "fake gh: HTTP 500\n", 1
	}
	jq := exec.Command("jq", "-r", args[slices.Index(args, "--jq")+1])
	jq.Stdin = strings.NewReader(document)
	output, err := jq.Output()
	if err != nil {
		return true, "", "fake gh: jq: " + err.Error() + "\n", 1
	}
	return true, string(output), "", 0
}
