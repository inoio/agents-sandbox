package journeys

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
)

// TestHarnessGroupsPartitionRegisteredAgents keeps the shard groups
// exhaustive and disjoint over every registered agent: a newly registered
// harness that is placed in no group (or in both) fails the default suite
// instead of silently dropping out of the hosted journeys matrix.
func TestHarnessGroupsPartitionRegisteredAgents(t *testing.T) {
	t.Parallel()
	if len(HarnessGroups) != 2 {
		t.Fatalf("HarnessGroups = %d groups, want exactly 2", len(HarnessGroups))
	}
	seenNames := map[string]bool{}
	for _, group := range HarnessGroups {
		if group.Name == "" {
			t.Error("a harness group has an empty name")
		}
		if seenNames[group.Name] {
			t.Errorf("harness group %q is listed twice", group.Name)
		}
		seenNames[group.Name] = true
		seenHarnesses := map[string]bool{}
		for _, harness := range group.Harnesses {
			if seenHarnesses[harness] {
				t.Errorf("HarnessGroup %q lists %q twice", group.Name, harness)
			}
			seenHarnesses[harness] = true
			if _, ok := agent.Lookup(harness); !ok {
				t.Errorf("HarnessGroup %q names unknown agent %q", group.Name, harness)
			}
		}
	}
	for _, harness := range agent.Names() {
		groups := 0
		for _, group := range HarnessGroups {
			if slices.Contains(group.Harnesses, harness) {
				groups++
			}
		}
		switch {
		case groups == 0:
			t.Errorf("registered harness %q is in no harness group", harness)
		case groups > 1:
			t.Errorf("registered harness %q is in %d harness groups, want exactly one", harness, groups)
		}
	}
}

// TestJourneysForHarnessGroup filters only the requested group and leaves the
// table untouched.
func TestJourneysForHarnessGroup(t *testing.T) {
	t.Parallel()
	journeys := []Journey{
		{Name: "shared", Harnesses: []string{"opencode2", "codex", "pi"}},
		{Name: "other-group", Harnesses: []string{"codex"}},
	}
	filtered, ok := journeysForHarnessGroup(journeys, "group-a")
	if !ok {
		t.Fatal("journeysForHarnessGroup rejected group-a")
	}
	if len(filtered) != 1 || filtered[0].Name != "shared" ||
		!slices.Equal(filtered[0].Harnesses, []string{"opencode2"}) {
		t.Errorf("group-a journeys = %+v, want shared with only opencode2", filtered)
	}
	if !slices.Equal(journeys[0].Harnesses, []string{"opencode2", "codex", "pi"}) {
		t.Errorf("journeysForHarnessGroup mutated the source table: %v", journeys[0].Harnesses)
	}
	all, ok := journeysForHarnessGroup(journeys, "")
	if !ok || len(all) != len(journeys) {
		t.Errorf("empty group = %+v, %t; want all %d journeys", all, ok, len(journeys))
	}
	if unknown, ok := journeysForHarnessGroup(journeys, "no-such-group"); ok || unknown != nil {
		t.Errorf("unknown group = %+v, %t; want nil, false", unknown, ok)
	}
}

// TestHarnessGroupsAreHostedMatrixShards binds the group names to the hosted
// callers' matrices: every HarnessGroups name must appear as a shard entry in
// both msb.yml and msb-pr.yml. The callers hardcode the names, so renaming a
// group here alone would leave the hosted jobs forwarding a SHARD the suite
// rejects (journeySelection fails an unknown shard) — a failure only the
// msb-tagged suite would ever see.
func TestHarnessGroupsAreHostedMatrixShards(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		workflow string
		shards   func(content string) []string
	}{
		{workflow: ".github/workflows/msb.yml", shards: fromJSONTemplateShards},
		{workflow: ".github/workflows/msb-pr.yml", shards: matrixIncludeShards},
	} {
		t.Run(filepath.Base(testCase.workflow), func(t *testing.T) {
			t.Parallel()
			var missing []string
			shards := testCase.shards(readRepositoryFile(t, testCase.workflow))
			for _, group := range HarnessGroups {
				if !slices.Contains(shards, group.Name) {
					missing = append(missing, group.Name)
				}
			}
			if diff := cmp.Diff([]string(nil), missing); diff != "" {
				t.Errorf("%s does not fan out every harness group (-want +got):\n%s", testCase.workflow, diff)
			}
		})
	}
}

// fromJSONTemplateShard matches one shard value inside msb.yml's fromJSON
// matrix template: every `"shard":"..."` in the template's JSON strings.
var fromJSONTemplateShard = regexp.MustCompile(`"shard":"([^"]*)"`)

// matrixIncludeShard matches one block-form matrix entry's shard value in
// msb-pr.yml (`shard: group-a`, `shard: ""`); the `shard: ${{ matrix.shard }}`
// forwarding line does not match, so only literal entries are collected.
var matrixIncludeShard = regexp.MustCompile(`(?m)^[ \t]*shard:[ \t]*"?([A-Za-z0-9_-]*)"?[ \t]*$`)

func fromJSONTemplateShards(content string) []string {
	return shardValues(fromJSONTemplateShard, content)
}

func matrixIncludeShards(content string) []string {
	return shardValues(matrixIncludeShard, content)
}

// shardValues returns the first capture group of re for every match in content.
func shardValues(re *regexp.Regexp, content string) []string {
	matches := re.FindAllStringSubmatch(content, -1)
	values := make([]string, 0, len(matches))
	for _, match := range matches {
		values = append(values, match[1])
	}
	return values
}

// readRepositoryFile reads a repository file relative to the module root, found
// by walking up from the test's working directory.
func readRepositoryFile(t *testing.T, rel string) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			content, err := os.ReadFile(filepath.Join(dir, rel))
			if err != nil {
				t.Fatalf("read %s: %v", rel, err)
			}
			return string(content)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod found above the working directory")
		}
		dir = parent
	}
}
