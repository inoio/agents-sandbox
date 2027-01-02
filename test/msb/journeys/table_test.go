package journeys

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
)

// TestEveryJourneyHarnessPairIsCoveredOrExempted mirrors the startup-smoke
// completeness contract per journey: every registered harness is driven by the
// journey or carries an exemption for it with a recorded reason, so a newly
// registered agent fails the default suite until it is placed.
func TestEveryJourneyHarnessPairIsCoveredOrExempted(t *testing.T) {
	t.Parallel()
	names := agent.Names()
	if len(names) == 0 {
		t.Fatal("no agents registered")
	}
	for _, problem := range journeyCoverageProblems(Journeys, Exemptions, names) {
		t.Error(problem)
	}
}

// TestPlacedHarnessesAreRegistered pins that placedHarnesses names only
// registered agents, so a typo there cannot hide an unplaced agent.
func TestPlacedHarnessesAreRegistered(t *testing.T) {
	t.Parallel()
	registered := agent.Names()
	for _, name := range placedHarnesses {
		if !slices.Contains(registered, name) {
			t.Errorf("placedHarnesses names %q, which is not a registered agent", name)
		}
	}
}

func TestJourneyCoverageProblems(t *testing.T) {
	t.Parallel()
	journeys := []Journey{{Name: "core", Harnesses: []string{"opencode2"}}}
	cases := []struct {
		name       string
		journeys   []Journey
		exemptions map[string]map[string]string
		want       []string
	}{
		{
			name:       "covered and exempted pairs",
			journeys:   journeys,
			exemptions: map[string]map[string]string{"core": {"codex": "later"}},
			want:       nil,
		},
		{
			name:     "a pair neither covered nor exempted",
			journeys: journeys,
			want:     []string{`journey "core" neither drives nor exempts registered agent "codex"`},
		},
		{
			name:       "a blank reason",
			journeys:   journeys,
			exemptions: map[string]map[string]string{"core": {"codex": " "}},
			want:       []string{`journey "core" exempts agent "codex" with no recorded reason`},
		},
		{
			name:       "an exemption for a covered pair",
			journeys:   journeys,
			exemptions: map[string]map[string]string{"core": {"codex": "later", "opencode2": "stale"}},
			want:       []string{`journey "core" drives agent "opencode2" but still exempts it`},
		},
		{
			name:       "an unknown harness",
			journeys:   []Journey{{Name: "core", Harnesses: []string{"opencode2", "nope"}}},
			exemptions: map[string]map[string]string{"core": {"codex": "later"}},
			want:       []string{`journey "core" names unknown agent "nope"`},
		},
		{
			name:     "an exemption for an unknown journey or agent",
			journeys: journeys,
			exemptions: map[string]map[string]string{
				"core":  {"codex": "later", "nope": "x"},
				"other": {"codex": "x"},
			},
			want: []string{
				`exemption for journey "core" names unknown agent "nope"`,
				`exemptions name unknown journey "other"`,
			},
		},
		{
			name:       "a harness listed twice",
			journeys:   []Journey{{Name: "core", Harnesses: []string{"opencode2", "opencode2"}}},
			exemptions: map[string]map[string]string{"core": {"codex": "later"}},
			want:       []string{`journey "core" lists agent "opencode2" twice`},
		},
		{
			name:       "a journey with no harness",
			journeys:   []Journey{{Name: "core"}},
			exemptions: map[string]map[string]string{"core": {"codex": "later", "opencode2": "later"}},
			want:       []string{`journey "core" lists no harness`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := journeyCoverageProblems(tc.journeys, tc.exemptions, []string{"codex", "opencode2"})
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("problems = %q, want %q (-want +got):\n%s", got, tc.want, diff)
			}
		})
	}
}

// journeyCoverageProblems returns the completeness problems of journeys against
// exemptions over the registered agent names, sorted.
func journeyCoverageProblems(
	journeys []Journey,
	exemptions map[string]map[string]string,
	registered []string,
) []string {
	var problems []string
	known := make(map[string]bool, len(journeys))
	for _, journey := range journeys {
		known[journey.Name] = true
		problems = append(problems, journeyPairProblems(journey, exemptions[journey.Name], registered)...)
	}
	for journeyName, reasons := range exemptions {
		if !known[journeyName] {
			problems = append(problems, fmt.Sprintf("exemptions name unknown journey %q", journeyName))
			continue
		}
		for name := range reasons {
			if !slices.Contains(registered, name) {
				problems = append(problems,
					fmt.Sprintf("exemption for journey %q names unknown agent %q", journeyName, name))
			}
		}
	}
	slices.Sort(problems)
	return problems
}

// journeyPairProblems returns the problems of one journey's (journey, agent)
// pairs: an unknown, duplicated, or missing harness, an uncovered and unexempted agent, a
// blank reason, and an exemption for a pair the journey drives.
func journeyPairProblems(journey Journey, reasons map[string]string, registered []string) []string {
	var problems []string
	if len(journey.Harnesses) == 0 {
		problems = append(problems, fmt.Sprintf("journey %q lists no harness", journey.Name))
	}
	for index, name := range journey.Harnesses {
		if !slices.Contains(registered, name) {
			problems = append(problems, fmt.Sprintf("journey %q names unknown agent %q", journey.Name, name))
		}
		if slices.Contains(journey.Harnesses[:index], name) {
			problems = append(problems, fmt.Sprintf("journey %q lists agent %q twice", journey.Name, name))
		}
	}
	for _, name := range registered {
		reason, exempted := reasons[name]
		driven := slices.Contains(journey.Harnesses, name)
		switch {
		case driven && exempted:
			problems = append(problems,
				fmt.Sprintf("journey %q drives agent %q but still exempts it", journey.Name, name))
		case driven:
		case !exempted:
			problems = append(problems,
				fmt.Sprintf("journey %q neither drives nor exempts registered agent %q", journey.Name, name))
		case strings.TrimSpace(reason) == "":
			problems = append(problems,
				fmt.Sprintf("journey %q exempts agent %q with no recorded reason", journey.Name, name))
		}
	}
	return problems
}

// TestAttributionJourneyRegistered pins that the attribution journey is in the
// table, so the suite drives a `run --learn` session against the stub and
// asserts the learned scope. Without this entry the journey file would compile
// but never run.
func TestAttributionJourneyRegistered(t *testing.T) {
	t.Parallel()
	for _, journey := range Journeys {
		if journey.Name == attributionJourney.Name {
			if !slices.Contains(journey.Harnesses, opencode2AgentName) {
				t.Errorf(
					"attribution journey harnesses = %v, want them to include %s",
					journey.Harnesses,
					opencode2AgentName,
				)
			}
			return
		}
	}
	t.Errorf("the attribution journey %q is not registered in Journeys", attributionJourney.Name)
}

// TestProxiedStubJourneysCanBeObserved pins that a journey seeding a proxied stub
// runs under the profile that admits the host's interface addresses, and on a
// project of its own, so it never attaches to a VM whose proxy is gone.
func TestProxiedStubJourneysCanBeObserved(t *testing.T) {
	t.Parallel()
	seeded := 0
	for _, journey := range Journeys {
		if stepIndex(journey, stepSeedProxiedStubName) < 0 {
			continue
		}
		seeded++
		if journey.Network != hostNetwork {
			t.Errorf("journey %q seeds a proxied stub under network %q", journey.Name, journey.Network)
		}
		if !slices.ContainsFunc(journey.Steps, func(step Step) bool {
			return strings.HasPrefix(step.Name, "the journey runs on a project of its own")
		}) {
			t.Errorf("journey %q seeds a proxied stub on the shared project", journey.Name)
		}
	}
	if seeded == 0 {
		t.Error("no journey seeds a proxied stub")
	}
}

func TestBrowserLoginJourneyCoversLoopbackHarnesses(t *testing.T) {
	t.Parallel()
	if !loginJourney.SerialHarnesses {
		t.Error("provider-login harnesses must run serially because they forward the same host callback port")
	}
	want := []string{codexAgentName, claudeCodeAgentName, opencode2AgentName, piAgentName, ohMyPiAgentName}
	for _, name := range want {
		if !slices.Contains(loginJourney.Harnesses, name) {
			t.Errorf("harness-login does not cover %s", name)
		}
		if _, exempted := Exemptions[loginJourney.Name][name]; exempted {
			t.Errorf("harness-login still exempts %s", name)
		}
	}
}

func TestMCPLoginJourneyCoversOAuthHarnesses(t *testing.T) {
	t.Parallel()
	want := []string{
		codexAgentName,
		claudeCodeAgentName,
		opencode2AgentName,
		piAgentName,
		ohMyPiAgentName,
		hermesAgentName,
	}
	for _, name := range want {
		if !slices.Contains(mcpLoginJourney.Harnesses, name) {
			t.Errorf("mcp-oauth-login does not cover %s", name)
		}
		if _, exempted := Exemptions[mcpLoginJourney.Name][name]; exempted {
			t.Errorf("mcp-oauth-login still exempts %s", name)
		}
	}
}

// TestEveryJourneyStepIsNamedAndRunnable pins the runner's contract: a step
// failure names the step, so every step carries a non-empty Name, a keyword, and
// a Run, and a journey is non-empty.
func TestEveryJourneyStepIsNamedAndRunnable(t *testing.T) {
	t.Parallel()
	for _, journey := range Journeys {
		if strings.TrimSpace(journey.Name) == "" {
			t.Errorf("a journey has no name")
		}
		if len(journey.Steps) == 0 {
			t.Errorf("journey %q has no steps", journey.Name)
		}
		for index, step := range journey.Steps {
			if strings.TrimSpace(step.Name) == "" {
				t.Errorf("journey %q step %d has no name", journey.Name, index)
			}
			if step.Run == nil {
				t.Errorf("journey %q step %q has no Run", journey.Name, step.Name)
			}
			if step.Keyword == "" {
				t.Errorf("journey %q step %q has no Given/When/Then keyword", journey.Name, step.Name)
			}
		}
	}
}

// TestJourneysExpectingTheFirstRunMenuConfigureNoLauncherLayer pins that no
// journey writes a managed layer before it awaits the first-run menu: the
// launcher env file and agent snippets the configure steps seed count as a
// configured home, so the menu is never offered and the wait only times out.
func TestJourneysExpectingTheFirstRunMenuConfigureNoLauncherLayer(t *testing.T) {
	t.Parallel()
	configuring := []string{StepConfigureLauncher().Name, StepConfigureLauncherEnv().Name}
	offered := StepAssertFirstRunOffered("").Name
	for _, journey := range Journeys {
		configured := ""
		for _, step := range journey.Steps {
			if slices.Contains(configuring, step.Name) {
				configured = step.Name
			}
			if configured != "" && strings.HasPrefix(step.Name, offered) {
				t.Errorf("journey %q awaits the first-run menu after %q", journey.Name, configured)
				break
			}
		}
	}
}
