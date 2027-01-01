package journeys

import "slices"

// HarnessGroup is one shard of the hosted journeys job: the harnesses whose
// cells one matrix entry runs.
type HarnessGroup struct {
	Name      string
	Harnesses []string
}

// HarnessGroups partitions every registered harness into the two shards the
// hosted journeys matrix runs. The split balances the recorded 2026-12-31
// per-harness cell work (18m 16s in group-a, 18m 17s in group-b); see
// TestHarnessGroupsPartitionRegisteredAgents for the exhaustive and disjoint
// contract that keeps a new harness from silently dropping out.
var HarnessGroups = []HarnessGroup{
	{
		Name:      "group-a",
		Harnesses: []string{"opencode2", "kimi-code", "mistral-vibe", "oh-my-pi"},
	},
	{
		Name:      "group-b",
		Harnesses: []string{"codex", "claude-code", "hermes", "qwen-code", "pi", "goose", "grok-build"},
	},
}

func knownHarnessGroup(name string) bool {
	for _, group := range HarnessGroups {
		if group.Name == name {
			return true
		}
	}
	return false
}

func harnessInGroup(groupName, harness string) bool {
	for _, group := range HarnessGroups {
		if group.Name == groupName {
			return slices.Contains(group.Harnesses, harness)
		}
	}
	return false
}

// journeysForHarnessGroup returns a copy of journeys limited to the harnesses
// in group. An empty group keeps every harness; an unknown group reports false
// so a caller cannot turn a shard typo into an empty green run.
func journeysForHarnessGroup(journeys []Journey, group string) ([]Journey, bool) {
	if group == "" {
		return journeys, true
	}
	if !knownHarnessGroup(group) {
		return nil, false
	}
	filtered := make([]Journey, 0, len(journeys))
	for _, journey := range journeys {
		limited := journey
		limited.Harnesses = nil
		for _, harness := range journey.Harnesses {
			if harnessInGroup(group, harness) {
				limited.Harnesses = append(limited.Harnesses, harness)
			}
		}
		if len(limited.Harnesses) > 0 {
			filtered = append(filtered, limited)
		}
	}
	return filtered, true
}
