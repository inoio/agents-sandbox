package journeys

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentConfigMergeJourneySeedsEachRouteAndReadsEachBack(t *testing.T) {
	t.Parallel()
	if agentConfigMergeJourney.Name != "agent-config-merge" {
		t.Fatalf("journey name = %q", agentConfigMergeJourney.Name)
	}
	var ownProject, homeProvision, dropIn, snippets, homeAssert, dropInAssert, configAssert bool
	for _, step := range agentConfigMergeJourney.Steps {
		switch {
		case strings.Contains(step.Name, "project of its own"):
			ownProject = true
		case strings.Contains(step.Name, "provisions home files"):
			homeProvision = true
		case strings.Contains(step.Name, "host holds the harness's own config"):
			dropIn = true
		case strings.Contains(step.Name, "merges the agent's config snippets"):
			snippets = true
		case strings.Contains(step.Name, mergeGuestHomeNote):
			homeAssert = true
		case strings.Contains(step.Name, mergeGuestDropInNote):
			dropInAssert = true
		case strings.Contains(step.Name, "merged config in the VM"):
			configAssert = true
		}
	}
	if !ownProject || !homeProvision || !dropIn || !snippets || !homeAssert || !dropInAssert || !configAssert {
		t.Fatalf(
			"steps: own project %v, home %v, drop-in %v, snippets %v, home assert %v, drop-in assert %v, config assert %v; want all",
			ownProject,
			homeProvision,
			dropIn,
			snippets,
			homeAssert,
			dropInAssert,
			configAssert,
		)
	}
	if mergeDropInModel == mergeSnippetModel {
		t.Fatal("the drop-in and the snippet set the same value, so the precedence check proves nothing")
	}
	if !strings.Contains(mergeDropInDocument, mergeDropInKeptKey) {
		t.Fatal("the drop-in does not carry a key no snippet touches")
	}
}

func TestStepSeedAgentSnippetsWritesForTheJourneysAgent(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	err := StepSeedAgentSnippets(map[string]string{mergeSnippetFile: mergeSnippetDocument}).
		Run(&Context{TB: t, Agent: opencode2AgentName, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	matches, err := filepath.Glob(filepath.Join(home, isolatedConfigDir, launcherConfigDirName, "*", mergeSnippetFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("the snippet was not seeded under the agent's launcher config dir: %v", matches)
	}
	content, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != mergeSnippetDocument {
		t.Errorf("snippet = %q, want %q", content, mergeSnippetDocument)
	}
	if err := StepSeedAgentSnippets(nil).Run(&Context{TB: t, Agent: "no-such-agent", Home: home}); err == nil {
		t.Error("an unknown agent: got nil error")
	}
}
