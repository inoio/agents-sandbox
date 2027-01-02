package journeys

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// recordingTB records what the runner reports. Fatalf only records: the runner
// must return after it, as it would after a real t.Fatalf.
type recordingTB struct {
	logs     []string
	errors   []string
	fatals   []string
	skips    []string
	cleanups []func()
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *recordingTB) Fatalf(format string, args ...any) {
	r.fatals = append(r.fatals, fmt.Sprintf(format, args...))
}

func (r *recordingTB) Skipf(format string, args ...any) {
	r.skips = append(r.skips, fmt.Sprintf(format, args...))
}

func (r *recordingTB) Cleanup(cleanup func()) {
	r.cleanups = append(r.cleanups, cleanup)
}

// slotAcquireFunc stands in for the memory-gated pool in a runner test.
type slotAcquireFunc func() (func(), error)

func (f slotAcquireFunc) Acquire() (func(), error) { return f() }

// countingSlots is a deterministic slot source for the runner's own tests: it
// counts grants and reports them through Held, without the pool's read of the
// host's memory, so the tests pass on a host that could not admit a smoke VM.
type countingSlots struct {
	mu   sync.Mutex
	held int
}

func (s *countingSlots) Acquire() (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.held--
	}, nil
}

func (s *countingSlots) Held() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held
}

// fixedClock advances one second per call, so step durations are predictable.
func fixedClock() func() time.Time {
	current := time.Unix(0, 0)
	return func() time.Time {
		current = current.Add(time.Second)
		return current
	}
}

func recordStep(name string, ran *[]string, err error) Step {
	return Step{Name: name, Run: func(*Context) error {
		*ran = append(*ran, name)
		return err
	}}
}

func TestRunJourneyStopsAtAFailedAction(t *testing.T) {
	t.Parallel()
	var ran []string
	journey := Journey{Name: "j", Steps: []Step{
		Given(recordStep("a fresh home", &ran, nil)),
		When(recordStep("the harness starts", &ran, errors.New("no TUI"))),
		Then(AsCheck(recordStep("the reply is shown", &ran, nil))),
	}}
	tb := &recordingTB{}

	runJourney(tb, &Context{}, journey, fixedClock())

	if got := strings.Join(ran, ","); got != "a fresh home,the harness starts" {
		t.Errorf("ran %q, want the steps up to the failed action", got)
	}
	if len(tb.fatals) != 1 || !strings.Contains(tb.fatals[0], "When the harness starts") ||
		!strings.Contains(tb.fatals[0], "no TUI") {
		t.Errorf("fatals = %q, want one naming the step in Gherkin form and its error", tb.fatals)
	}
}

func TestRunHarnessCellAcquiresItsSlotAndReleasesItInCleanup(t *testing.T) {
	slots := &countingSlots{}
	ran := false
	t.Run("cell", func(t *testing.T) {
		runHarnessCell(slots, t, time.Now, func() {
			ran = true
			if held := slots.Held(); held != 1 {
				t.Errorf("held slots during the cell body = %d, want 1", held)
			}
		})
		if held := slots.Held(); held != 1 {
			t.Errorf("held slots after the cell body = %d, want 1 until its cleanup runs", held)
		}
	})
	if !ran || slots.Held() != 0 {
		t.Fatalf(
			"ran %t, held slots %d; want execution and a slot released by the cell's cleanup",
			ran,
			slots.Held(),
		)
	}
}

// TestRunHarnessCellExcludesTheAcquireWaitFromItsDuration pins that the logged
// cell duration starts after the slot is acquired, so a cell's wait for a VM
// slot is not reported as cell work.
func TestRunHarnessCellExcludesTheAcquireWaitFromItsDuration(t *testing.T) {
	current := time.Unix(0, 0)
	now := func() time.Time { return current }
	tb := &recordingTB{}
	slots := slotAcquireFunc(func() (func(), error) {
		current = current.Add(30 * time.Second)
		return func() {}, nil
	})

	runHarnessCell(slots, tb, now, func() { current = current.Add(2 * time.Second) })
	for _, cleanup := range slices.Backward(tb.cleanups) {
		cleanup()
	}

	if diff := cmp.Diff([]string{"journey cell duration: 2s"}, tb.logs); diff != "" {
		t.Errorf("logs mismatch (-want +got):\n%s", diff)
	}
}

// TestRunHarnessCellHoldsItsSlotThroughTheCellCleanup pins that the slot is
// released by a cleanup registered before the cell's body: the body's own
// teardown (a launcher close, image and worktree cleanup) still runs with the
// slot held, and only then does it free, so two cells never overlap one's
// teardown with the other's boot.
func TestRunHarnessCellHoldsItsSlotThroughTheCellCleanup(t *testing.T) {
	slots := &countingSlots{}
	heldDuringTeardown, heldDuringCleanup := -1, -1

	t.Run("cell", func(t *testing.T) {
		runHarnessCell(slots, t, time.Now, func() {
			defer func() { heldDuringTeardown = slots.Held() }()
			t.Cleanup(func() { heldDuringCleanup = slots.Held() })
		})
	})

	if heldDuringTeardown != 1 || heldDuringCleanup != 1 {
		t.Errorf(
			"held slots during the cell's teardown = %d and cleanup = %d, want 1 for both",
			heldDuringTeardown,
			heldDuringCleanup,
		)
	}
	if held := slots.Held(); held != 0 {
		t.Errorf("held slots after the cell's cleanups = %d, want 0", held)
	}
}

// TestRunHarnessCellFailsTheTestWhenItCannotAcquireASlot pins that a refused
// slot ends the cell: the runner reports the failure through Fatalf and runs
// neither the cell nor the release the failed acquire never granted.
func TestScheduleJourneyCellsLinksSharedProjectsAndCallbacks(t *testing.T) {
	journeys := []Journey{
		{Name: "shared-a", Harnesses: []string{"opencode2", "codex"}},
		{Name: "shared-b", Harnesses: []string{"opencode2", "pi"}},
		{Name: "own-a", Harnesses: []string{"opencode2"}, Steps: []Step{StepOwnProject("owna")}},
		{
			Name:      "provider-config",
			Harnesses: []string{"opencode2", "codex"},
			Steps:     []Step{StepOwnProjectForProviderConfig("prov")},
		},
		{
			Name:            "login",
			Harnesses:       []string{"codex"},
			SerialHarnesses: true,
			Steps:           []Step{StepOwnProject("login")},
		},
		{
			Name:      "mcp",
			Harnesses: []string{"codex", "pi"},
			Steps:     []Step{StepOwnProject("mcp"), StepStartStubOAuthServer()},
		},
	}
	type scheduledCell struct {
		Name         string
		Project      string
		HostCallback bool
		Predecessors []int
	}
	var got []scheduledCell
	for _, cell := range scheduleJourneyCells(journeys) {
		got = append(got, scheduledCell{
			Name:         cell.journey.Name + "/" + cell.harness,
			Project:      cell.project,
			HostCallback: cell.hostCallback,
			Predecessors: cell.predecessors,
		})
	}
	want := []scheduledCell{
		{Name: "shared-a/opencode2", Project: "opencode2"},
		{Name: "shared-a/codex", Project: "codex"},
		{Name: "shared-b/opencode2", Project: "opencode2", Predecessors: []int{0}},
		{Name: "shared-b/pi", Project: "pi"},
		{Name: "own-a/opencode2", Project: "opencode2-owna"},
		{Name: "provider-config/opencode2", Project: "opencode2", Predecessors: []int{2}},
		{Name: "provider-config/codex", Project: "codex-prov"},
		{Name: "login/codex", Project: "codex-login", HostCallback: true},
		{Name: "mcp/codex", Project: "codex-mcp", HostCallback: true, Predecessors: []int{7}},
		{Name: "mcp/pi", Project: "pi-mcp", HostCallback: true, Predecessors: []int{8}},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("schedule mismatch (-want +got):\n%s", diff)
	}
}

func TestScheduleJourneyCellsMarksTheLoginAndMCPCallbackJourneys(t *testing.T) {
	if !journeyUsesHostCallback(loginJourney) {
		t.Error("the provider-login journey is not classified as a host-callback journey")
	}
	if !journeyUsesHostCallback(mcpLoginJourney) {
		t.Error("the MCP OAuth journey is not classified as a host-callback journey")
	}
}

// TestScheduleJourneyCellsKeepsTheCallbackLinkOffPlainCells pins that only
// cells which themselves use the fixed host callback ports wait for the last
// callback cell: a later plain cell on another project runs independently.
func TestScheduleJourneyCellsKeepsTheCallbackLinkOffPlainCells(t *testing.T) {
	t.Parallel()
	cells := scheduleJourneyCells([]Journey{
		{Name: "login", Harnesses: []string{codexAgentName}, SerialHarnesses: true},
		{Name: "plain", Harnesses: []string{hermesAgentName}},
	})
	if len(cells) != 2 {
		t.Fatalf("cells = %d, want 2", len(cells))
	}
	if diff := cmp.Diff([]int(nil), cells[1].predecessors); diff != "" {
		t.Errorf("plain cell predecessors mismatch (-want +got):\n%s", diff)
	}
}

// TestScheduleJourneyCellsLinksACallbackCellToTheFirstCell pins that the
// callback link also reaches a cell whose predecessor is the very first cell:
// the comparison must not exclude index 0.
func TestScheduleJourneyCellsLinksACallbackCellToTheFirstCell(t *testing.T) {
	t.Parallel()
	cells := scheduleJourneyCells([]Journey{
		{Name: "login", Harnesses: []string{codexAgentName}, SerialHarnesses: true},
		{Name: "mcp", Harnesses: []string{hermesAgentName}, SerialHarnesses: true},
	})
	if len(cells) != 2 {
		t.Fatalf("cells = %d, want 2", len(cells))
	}
	if diff := cmp.Diff([]int{0}, cells[1].predecessors); diff != "" {
		t.Errorf("callback cell predecessors mismatch (-want +got):\n%s", diff)
	}
}

// TestScheduleJourneyCellsDoesNotRepeatACallbackPredecessor pins the dedup:
// when a cell's project predecessor is already the last callback cell, the
// callback link is not appended a second time.
func TestScheduleJourneyCellsDoesNotRepeatACallbackPredecessor(t *testing.T) {
	t.Parallel()
	cells := scheduleJourneyCells([]Journey{
		{Name: "login-a", Harnesses: []string{codexAgentName}, SerialHarnesses: true},
		{Name: "login-b", Harnesses: []string{codexAgentName}, SerialHarnesses: true},
	})
	if len(cells) != 2 {
		t.Fatalf("cells = %d, want 2", len(cells))
	}
	if diff := cmp.Diff([]int{0}, cells[1].predecessors); diff != "" {
		t.Errorf("predecessors mismatch (-want +got):\n%s", diff)
	}
}

// TestJourneyProjectKeySkipsStepsWithoutALabel pins that a step without a
// project label never selects a project: the key comes from the first labeled
// step, not the unlabeled step's empty label.
func TestJourneyProjectKeySkipsStepsWithoutALabel(t *testing.T) {
	t.Parallel()
	journey := Journey{Steps: []Step{{Name: "unlabeled"}, StepOwnProject("custom")}}
	if got := journeyProjectKey(journey, codexAgentName); got != "codex-custom" {
		t.Errorf("project key = %q, want %q", got, "codex-custom")
	}
}

// TestJourneyProjectKeySkipsAProviderConfigStepElsewhere pins that a
// provider-config project step selects nothing for a harness that does not
// keep its provider config in the VM: the search continues to the next step.
func TestJourneyProjectKeySkipsAProviderConfigStepElsewhere(t *testing.T) {
	t.Parallel()
	journey := Journey{Steps: []Step{StepOwnProjectForProviderConfig("prov"), StepOwnProject("later")}}
	if got := journeyProjectKey(journey, opencode2AgentName); got != "opencode2-later" {
		t.Errorf("project key = %q, want %q", got, "opencode2-later")
	}
}

// TestProviderConfigInVMNeedsLearnFacts pins that only a harness whose learn
// facts keep the provider config in the VM reports true: a harness without
// learn facts, and one the adapter table does not know, report false instead
// of dereferencing the missing facts.
func TestProviderConfigInVMNeedsLearnFacts(t *testing.T) {
	t.Parallel()
	if !providerConfigInVM(codexAgentName) {
		t.Error("codex keeps its provider config in the VM but reports false")
	}
	for _, harness := range []string{hermesAgentName, "no-such-harness"} {
		if providerConfigInVM(harness) {
			t.Errorf("%s reports the provider config in the VM without learn facts", harness)
		}
	}
}

// TestRunScheduledCellsWaitsForPredecessorsWithoutHoldingASlot pins that a
// cell waiting for a predecessor has not acquired a VM slot: the predecessor
// can therefore always get its slot and finish.
func TestRunScheduledCellsWaitsForPredecessorsWithoutHoldingASlot(t *testing.T) {
	cells := scheduleJourneyCells([]Journey{
		{Name: "first", Harnesses: []string{"opencode2"}},
		{Name: "second", Harnesses: []string{"opencode2"}},
		{Name: "independent", Harnesses: []string{"codex"}},
	})
	slots := &countingSlots{}
	started := make(chan string, len(cells))
	hold := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		runScheduledCells(cells, 2, func(cell journeyCell) {
			release, err := slots.Acquire()
			if err != nil {
				t.Errorf("acquire: %v", err)
				return
			}
			defer release()
			name := cell.journey.Name
			started <- name
			if name != "second" {
				<-hold
			}
		})
	}()

	seen := map[string]bool{}
	for len(seen) < 2 {
		select {
		case name := <-started:
			if name == "second" {
				t.Fatalf("second started before its predecessor finished")
			}
			seen[name] = true
		case <-time.After(5 * time.Second):
			t.Fatal("the independent cells did not start")
		}
	}
	if !seen["first"] || !seen["independent"] {
		t.Fatalf("started cells = %v, want first and independent", seen)
	}
	if held := slots.Held(); held != 2 {
		t.Errorf("held slots while the waiting cell waits = %d, want 2 for the two running cells", held)
	}
	close(hold)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the scheduled cells did not finish")
	}
	if name := <-started; name != "second" {
		t.Errorf("last cell = %q, want second", name)
	}
	if held := slots.Held(); held != 0 {
		t.Errorf("held slots after the schedule = %d, want 0", held)
	}
}

// TestRunScheduledCellsQueuesReadyCellsOutsideTheSlotWait pins that the runner
// starts at most as many cells at once as the harness concurrency allows (at
// least one) and keeps the remaining ready cells queued in table order, so a
// healthy queued cell does not start its fixed Acquire timeout before a place
// frees.
func TestRunScheduledCellsQueuesReadyCellsOutsideTheSlotWait(t *testing.T) {
	for _, concurrency := range []int{0, 1} {
		t.Run(fmt.Sprintf("concurrency %d", concurrency), func(t *testing.T) {
			cells := scheduleJourneyCells([]Journey{
				{Name: "first", Harnesses: []string{"opencode2"}},
				{Name: "second", Harnesses: []string{"opencode2"}},
				{Name: "independent", Harnesses: []string{"codex"}},
			})
			started := make(chan string, len(cells))
			proceed := make(chan struct{})
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				runScheduledCells(cells, concurrency, func(cell journeyCell) {
					started <- cell.journey.Name
					<-proceed
				})
			}()

			for _, want := range []string{"first", "second", "independent"} {
				select {
				case got := <-started:
					if got != want {
						t.Fatalf("started cell = %q, want %q", got, want)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("cell %q did not start", want)
				}
				select {
				case got := <-started:
					close(proceed)
					t.Fatalf("cell %q started while %q held the only concurrency place", got, want)
				case <-time.After(20 * time.Millisecond):
				}
				proceed <- struct{}{}
			}
			select {
			case <-finished:
			case <-time.After(5 * time.Second):
				t.Fatal("the scheduled cells did not finish")
			}
		})
	}
}

const (
	scheduleRunFilterHelperEnv   = "AGENTS_SANDBOX_JOURNEYS_TEST_SCHEDULE_HELPER"
	scheduleRunFilterExpectedEnv = "AGENTS_SANDBOX_JOURNEYS_TEST_SCHEDULE_EXPECTED"
)

// TestRunScheduledCellsHandlesARunSelectionThatOmitsPredecessors pins that a
// cell whose predecessor was filtered out by go test's -run still runs: an
// omitted subtest returns from t.Run without running its body, so the
// scheduler marks it done rather than waiting for a body that never runs.
func TestRunScheduledCellsHandlesARunSelectionThatOmitsPredecessors(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		selection string
		want      string
	}{
		{
			name:      "omit first",
			selection: `^TestScheduledCellsRunFilterHelper$/(second|third)/shared$`,
			want:      "second,third",
		},
		{
			name:      "omit middle",
			selection: `^TestScheduledCellsRunFilterHelper$/(first|third)/shared$`,
			want:      "first,third",
		},
		{
			name:      "omit first and second",
			selection: `^TestScheduledCellsRunFilterHelper$/third/shared$`,
			want:      "third",
		},
		{
			name:      "anchored segments select one cell",
			selection: `^TestScheduledCellsRunFilterHelper$/^second$/^shared$`,
			want:      "second",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			command := exec.Command(
				os.Args[0],
				"-test.run="+testCase.selection,
				"-test.timeout=30s",
			)
			command.Env = append(
				os.Environ(),
				scheduleRunFilterHelperEnv+"=1",
				scheduleRunFilterExpectedEnv+"="+testCase.want,
			) //testenv:allow the helper inherits the parent environment and its selection
			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("filtered scheduler helper failed: %v\n%s", err, output)
			}
		})
	}
}

// TestScheduledCellsRunFilterHelper is the re-executed body of
// TestRunScheduledCellsHandlesARunSelectionThatOmitsPredecessors.
func TestScheduledCellsRunFilterHelper(t *testing.T) {
	//testenv:allow the test binary re-execs this helper with its mode set
	if os.Getenv(scheduleRunFilterHelperEnv) == "" {
		t.Skip("re-exec helper for the scheduler -run test")
	}
	cells := scheduleJourneyCells([]Journey{
		{Name: "first", Harnesses: []string{"shared"}},
		{Name: "second", Harnesses: []string{"shared"}},
		{Name: "third", Harnesses: []string{"shared"}},
	})
	var ran []string
	runScheduledCells(cells, 1, func(cell journeyCell) {
		t.Run(cell.journey.Name+"/"+cell.harness, func(t *testing.T) {
			ran = append(ran, cell.journey.Name)
		})
	})
	//testenv:allow the parent passes the expected selected cells
	want := strings.Split(os.Getenv(scheduleRunFilterExpectedEnv), ",")
	if diff := cmp.Diff(want, ran); diff != "" {
		t.Errorf("ran mismatch (-want +got):\n%s", diff)
	}
}

func TestRunHarnessCellFailsTheTestWhenItCannotAcquireASlot(t *testing.T) {
	t.Parallel()
	tb := &recordingTB{}
	released, ran := false, false
	slots := slotAcquireFunc(func() (func(), error) {
		return func() { released = true }, driver.ErrMemoryGate
	})

	runHarnessCell(slots, tb, time.Now, func() { ran = true })

	if len(tb.fatals) != 1 || !strings.Contains(tb.fatals[0], "acquire a harness slot") ||
		!strings.Contains(tb.fatals[0], driver.ErrMemoryGate.Error()) {
		t.Errorf("fatals = %q, want one naming the failed slot acquire", tb.fatals)
	}
	if ran {
		t.Error("the cell ran without holding a slot")
	}
	if released {
		t.Error("the failed acquire's release was called")
	}
}

func TestRunJourneyRecordsAFailedCheckAndContinues(t *testing.T) {
	t.Parallel()
	var ran []string
	journey := Journey{Name: "j", Steps: []Step{
		Then(AsCheck(recordStep("the scope was written", &ran, errors.New("missing")))),
		And(AsCheck(recordStep("no scaffolding appeared", &ran, nil))),
	}}
	tb := &recordingTB{}

	runJourney(tb, &Context{}, journey, fixedClock())

	if len(ran) != 2 {
		t.Errorf("ran %q, want both checks", ran)
	}
	if len(tb.fatals) != 0 || len(tb.errors) != 1 || !strings.Contains(tb.errors[0], "Then the scope was written") {
		t.Errorf("errors = %q, fatals = %q; want one recorded check failure", tb.errors, tb.fatals)
	}
}

func TestRunJourneyLogsTheScenarioAndEachStepsDuration(t *testing.T) {
	t.Parallel()
	var ran []string
	journey := Journey{Name: "core-session", Steps: []Step{
		Given(recordStep("a fresh home", &ran, nil)),
		When(recordStep("the harness starts", &ran, nil)),
	}}
	tb := &recordingTB{}

	runJourney(tb, &Context{Agent: "opencode2"}, journey, fixedClock())

	logs := strings.Join(tb.logs, "\n")
	scenario := "Scenario: core-session (opencode2)\n  Given a fresh home\n  When the harness starts"
	if !strings.Contains(logs, scenario) {
		t.Errorf("logs = %q, want the scenario %q before the run", logs, scenario)
	}
	if !strings.Contains(logs, "Given a fresh home (1s)") || !strings.Contains(logs, "When the harness starts (1s)") {
		t.Errorf("logs = %q, want each step with its duration", logs)
	}
}

func TestRunJourneyReportsNoSessionOutputBeforeAHarnessStarted(t *testing.T) {
	t.Parallel()
	var ran []string
	tb := &recordingTB{}

	runJourney(tb, &Context{}, Journey{Name: "j", Steps: []Step{Given(recordStep("x", &ran, errors.New("boom")))}},
		fixedClock())

	if len(tb.fatals) != 1 || strings.Contains(tb.fatals[0], "session") {
		t.Errorf("fatals = %q, want the failure without a harness output section", tb.fatals)
	}
}

func TestJourneySpecAppliesTheJourneysAndTheAdaptersOverrides(t *testing.T) {
	t.Parallel()
	smoke := driver.Spec{Network: "none", ReadyMarker: "smoke marker"}

	unchanged := journeySpec(smoke, Journey{}, Harness{})
	if unchanged.Network != "none" || unchanged.ReadyMarker != "smoke marker" {
		t.Errorf("spec without overrides = %+v, want the smoke's", unchanged)
	}
	overridden := journeySpec(smoke, Journey{Network: "host"}, Harness{Drive: Driving{ReadyMarker: "status line"}})
	if overridden.Network != "host" || overridden.ReadyMarker != "status line" {
		t.Errorf("spec with overrides = %+v, want the journey's network and the adapter's marker", overridden)
	}
	if overridden.ReadyTimeout() != driver.TuiReadyTimeout {
		t.Errorf("a marker-ready harness waits %s, want the TUI wait %s",
			overridden.ReadyTimeout(), driver.TuiReadyTimeout)
	}
}

func TestSelectedProjectAgentsFollowTheSelection(t *testing.T) {
	t.Parallel()
	journeys := []Journey{
		{Name: "a", Harnesses: []string{"opencode2", "codex"}},
		{Name: "b", Harnesses: []string{"opencode2", "pi"}},
	}
	names := func(pairs []driver.ProjectAgent) []string {
		var agents []string
		for _, pair := range pairs {
			if pair.Project != pair.Agent || pair.Docker {
				t.Errorf("pair = %+v, want the harness's own project without docker", pair)
			}
			agents = append(agents, pair.Agent)
		}
		return agents
	}
	for _, tc := range []struct {
		journey, harness string
		want             []string
	}{
		{"", "", []string{"opencode2", "codex", "pi"}},
		{"b", "", []string{"opencode2", "pi"}},
		{"", "pi", []string{"pi"}},
		{"a", "pi", nil},
	} {
		if got := names(selectedProjectAgents(journeys, tc.journey, tc.harness)); !slices.Equal(got, tc.want) {
			t.Errorf("selection (%q, %q) = %v, want %v", tc.journey, tc.harness, got, tc.want)
		}
	}
}

func TestRunJourneySkipsTheRestOnASkipStep(t *testing.T) {
	t.Parallel()
	var ran []string
	journey := Journey{Name: "opt-in", Steps: []Step{
		Given(Step{Name: "opted in", Run: func(*Context) error { return skipJourneyError{reason: "not opted in"} }}),
		When(recordStep("the harness starts", &ran, nil)),
	}}
	tb := &recordingTB{}

	runJourney(tb, &Context{}, journey, fixedClock())

	if len(ran) != 0 || len(tb.skips) != 1 || len(tb.fatals) != 0 || !strings.Contains(tb.skips[0], "not opted in") {
		t.Errorf(
			"ran %q, skips %q, fatals %q; want one skip naming the reason and nothing run",
			ran,
			tb.skips,
			tb.fatals,
		)
	}
}

func TestStepRequireOptInSkipsUnlessTheSwitchIsSet(t *testing.T) {
	const env = "AGENTS_SANDBOX_JOURNEYS_TEST_OPT_IN"
	t.Setenv(env, "")
	var skip skipJourneyError
	if err := StepRequireOptIn(
		env,
		"a spike",
	).Run(&Context{}); !errors.As(err, &skip) ||
		!strings.Contains(skip.reason, env) {
		t.Errorf("without the switch: err = %v, want a skip naming %s", err, env)
	}
	t.Setenv(env, "1")
	if err := StepRequireOptIn(env, "a spike").Run(&Context{}); err != nil {
		t.Errorf("with the switch: err = %v, want nil", err)
	}
}

func TestRunJourneyReportsEveryLauncherSessionsOutput(t *testing.T) {
	t.Parallel()
	earlier := sessionPrinting(t, "the after-run failed")
	active := sessionPrinting(t, "replay output")
	tb := &recordingTB{}
	check := AsCheck(Step{Name: "x", Run: func(*Context) error { return errors.New("boom") }})

	runJourney(tb, &Context{Session: active, Clients: []*driver.Session{earlier, active}},
		Journey{Name: "j", Steps: []Step{Then(check)}}, fixedClock())

	if len(tb.errors) != 1 {
		t.Fatalf("errors = %q, want one", tb.errors)
	}
	report := tb.errors[0]
	for _, want := range []string{
		"launcher session 1 of 2 output:", "the after-run failed",
		"launcher session 2 of 2 (active) output:", "replay output",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report = %q, want %q", report, want)
		}
	}
}

func TestSessionTailReportsAnActiveSessionOutsideTheClients(t *testing.T) {
	t.Parallel()
	shell := sessionPrinting(t, "shell output")

	report := sessionTail(&Context{Session: shell})

	if !strings.Contains(report, "launcher session 1 of 1 (active) output:") ||
		!strings.Contains(report, "shell output") {
		t.Errorf("report = %q, want the active session", report)
	}
}

// sessionPrinting starts a pty session that prints text and returns once its
// output holds it. The process exiting does not mean the pty reader has caught
// up, so the wait is on the output, not on the exit.
func sessionPrinting(t *testing.T, text string) *driver.Session {
	t.Helper()
	session := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "printf '"+text+"'")
	printed := func() (bool, error) { return strings.Contains(string(session.Output()), text), nil }
	if err := pollUntil(10*time.Second, 10*time.Millisecond, printed, func() error {
		return fmt.Errorf("the session never printed %q", text)
	}); err != nil {
		t.Fatal(err)
	}
	return session
}
