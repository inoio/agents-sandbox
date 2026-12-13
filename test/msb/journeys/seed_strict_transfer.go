package journeys

import (
	"encoding/json"
	"fmt"
	"maps"

	"github.com/inoio/agents-sandbox/internal/firstrun"
)

// seedHostDocument builds a host config for a strict-transfer seed journey: the
// journey's stubbed provider document with additions merged into its root. The
// provider is what the agent talks to and what exercises the reviewed policy; an
// addition is the case under test, such as an unreviewed path or a local MCP
// server.
func seedHostDocument(c *Context, additions map[string]any) (map[string]string, error) {
	if c.Stub == nil {
		return nil, fmt.Errorf("no stub provider: StepSeedStub must run before the host config")
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(opencodeProviderDocument(c.Stub.Addr())), &document); err != nil {
		return nil, fmt.Errorf("decode the provider document: %w", err)
	}
	maps.Copy(document, additions)
	return map[string]string{opencodeHostConfigRelPath: mustJSON(document)}, nil
}

// seedProviderDocument transfers only the reviewed provider document. It is the
// positive control for the strict seed: every path it holds is policy-reviewed,
// so the run offers no declare prompt and installs the managed config directly.
func seedProviderDocument(c *Context) (map[string]string, error) {
	return seedHostDocument(c, nil)
}

// seedLocalMCPDocument adds a local MCP server. Every mcp path is unreviewed
// until the URL list lands, so the seed refuses the file, offers to declare the
// local entry, and installs only after the user accepts.
func seedLocalMCPDocument(c *Context) (map[string]string, error) {
	return seedHostDocument(c, map[string]any{
		"mcp": map[string]any{
			"localserver": map[string]any{
				"type":    "local",
				"command": []string{"echo", "journeys"},
			},
		},
	})
}

// seedUserApprovedDocument adds a setting the reviewed policy leaves unreviewed.
// Accepting the declare offer records the decoded path and the seed reports the
// admitted location as user-approved.
func seedUserApprovedDocument(c *Context) (map[string]string, error) {
	return seedHostDocument(c, map[string]any{
		"custom": map[string]any{"setting": "keep"},
	})
}

// Seed journeys run the first-run host seed against opencode2, the harness with a
// reviewed transfer policy. Each ends after the seed, before the learning
// after-run writes anything, so the per-slug scope shows only the seed's work.
var (
	seedProviderJourney = Journey{
		Name:      "seed-transfers-provider-document",
		Harnesses: []string{opencode2AgentName},
		LearnMode: true,
		Steps: seedJourneySteps(seedJourney{
			build: seedProviderDocument,
			want: ScopeWant{
				ManagedConfig: true,
				Provider:      true,
				Placeholder:   true,
				HeaderFields:  nil,
			},
		}),
	}
	seedLocalMCPJourney = Journey{
		Name:      "seed-declares-local-mcp",
		Harnesses: []string{opencode2AgentName},
		LearnMode: true,
		Steps: seedJourneySteps(seedJourney{
			build:   seedLocalMCPDocument,
			pattern: "mcp.localserver",
			want: ScopeWant{
				ManagedConfig: true,
				Provider:      true,
				Placeholder:   true,
				HeaderFields:  nil,
			},
		}),
	}
	seedUserApprovedJourney = Journey{
		Name:      "seed-reports-user-approved-path",
		Harnesses: []string{opencode2AgentName},
		LearnMode: true,
		Steps: seedJourneySteps(seedJourney{
			build:           seedUserApprovedDocument,
			pattern:         "custom.setting",
			reportsApproved: true,
			want: ScopeWant{
				ManagedConfig: true,
				Provider:      true,
				Placeholder:   true,
				HeaderFields:  nil,
			},
		}),
	}
)

// seedJourney is one seed journey's case: its host document, the pattern an
// accepted declare offer records (empty when the document needs none), whether
// the run reports a user-approved path, and the scope it must produce.
type seedJourney struct {
	build           func(*Context) (map[string]string, error)
	pattern         string
	reportsApproved bool
	want            ScopeWant
}

// seedJourneySteps renders a seed journey's steps. A case with a pattern expects
// the point-of-refusal offer and accepts it; a provider-only case has no
// unreviewed path, so it is not offered.
func seedJourneySteps(c seedJourney) []Step {
	steps := []Step{
		Given(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepSeedHostConfig(c.build)),
		When(StepLaunch("run")),
		Then(StepAssertFirstRunOffered(firstrun.ChoiceLearnFromHost)),
		When(StepChooseFirstRun(firstrun.ChoiceLearnFromHost)),
	}
	if c.pattern != "" {
		steps = append(steps, And(StepAcceptDeclareOffer()))
	}
	steps = append(steps,
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		Then(StepAssertScopeWritten(c.want)),
		And(StepAssertScopeExcludesHostLoginStore()),
	)
	if c.pattern != "" {
		steps = append(steps, And(StepAssertDeclaredPattern(c.pattern)))
	}
	if c.reportsApproved {
		steps = append(steps, And(StepAssertOutputContains("user-approved path")))
	}
	return append(steps,
		When(StepQuit()),
		And(StepChooseExit(exitNotNowKey)),
	)
}
