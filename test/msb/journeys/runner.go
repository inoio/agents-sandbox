package journeys

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// journeyTB is the part of a *testing.T the runner reports through.
type journeyTB interface {
	Helper()
	Logf(format string, args ...any)
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
	Skipf(format string, args ...any)
	Cleanup(cleanup func())
}

// slotAcquirer is the part of the memory-gated pool the runner uses.
type slotAcquirer interface {
	Acquire() (release func(), err error)
}

// cellDurationLogPrefix labels the runner's per-cell duration line, which the
// journeys report reads instead of go test's elapsed time so the duration
// excludes the wait for a predecessor or a VM slot.
const cellDurationLogPrefix = "journey cell duration"

// runHarnessCell takes a slot from the memory-gated pool, so a cell only starts
// a VM when the host can hold it. The cell holds its slot for its whole life:
// the release is registered before the cell's body, so the body's own cleanups
// (a launcher close, image and worktree cleanup) run first under cleanups'
// last-in-first-out order, and only then does the slot free. The duration is
// measured once the slot is held and logged by the cell's last cleanup.
func runHarnessCell(slots slotAcquirer, tb journeyTB, now func() time.Time, run func()) {
	release, err := slots.Acquire()
	started := now()
	tb.Cleanup(func() {
		tb.Logf("%s: %s", cellDurationLogPrefix, now().Sub(started).Round(time.Millisecond))
	})
	if err != nil {
		tb.Fatalf("acquire a harness slot: %v", err)
		return
	}
	tb.Cleanup(release)
	run()
}

// journeyCell is one TestHarnessJourneys/<journey>/<harness> cell and the
// earlier cells it must follow: every earlier cell on the same project (the
// shared VM home volume) and every earlier login/OAuth callback cell (the fixed
// host callback ports).
type journeyCell struct {
	journey      Journey
	harness      string
	project      string
	hostCallback bool
	predecessors []int
}

// scheduleJourneyCells flattens the journey table into cells in table order and
// links each cell to its predecessors, so a cell waits for them before it runs
// or takes a VM slot.
func scheduleJourneyCells(journeys []Journey) []journeyCell {
	var cells []journeyCell
	for _, journey := range journeys {
		for _, harness := range journey.Harnesses {
			cells = append(cells, journeyCell{
				journey:      journey,
				harness:      harness,
				project:      journeyProjectKey(journey, harness),
				hostCallback: journeyUsesHostCallback(journey),
			})
		}
	}
	lastProject := map[string]int{}
	// gomutants:disable-next-line INTEGER_INCREMENT reason="-1 and -2 are both negative sentinels; the only read is the >= 0 check, and only a cell index is ever stored"
	lastCallback := -1
	for index := range cells {
		if previous, ok := lastProject[cells[index].project]; ok {
			cells[index].predecessors = append(cells[index].predecessors, previous)
		}
		if cells[index].hostCallback && lastCallback >= 0 &&
			!slices.Contains(cells[index].predecessors, lastCallback) {
			cells[index].predecessors = append(cells[index].predecessors, lastCallback)
		}
		lastProject[cells[index].project] = index
		if cells[index].hostCallback {
			lastCallback = index
		}
	}
	return cells
}

// journeyProjectKey is the project directory identity a cell runs in: the
// harness's shared project unless a project-selection step gives it its own.
func journeyProjectKey(journey Journey, harness string) string {
	for _, step := range journey.Steps {
		if step.projectLabel == "" {
			continue
		}
		if step.projectForProviderConfig && !providerConfigInVM(harness) {
			continue
		}
		return harness + "-" + step.projectLabel
	}
	return harness
}

func providerConfigInVM(harness string) bool {
	adapter := Harnesses[harness]
	return adapter.Learn != nil && adapter.Learn.ProviderConfigInVM
}

// journeyUsesHostCallback reports whether a journey's cells use fixed host
// callback ports, either through SerialHarnesses or a login/OAuth callback step.
func journeyUsesHostCallback(journey Journey) bool {
	if journey.SerialHarnesses {
		return true
	}
	return slices.ContainsFunc(journey.Steps, func(step Step) bool {
		return step.hostCallback
	})
}

// runScheduledCells starts ready cells in table order, at most concurrency at
// once, so a ready cell waits in the runner's queue rather than in its slot
// pool's Acquire timeout. A cell waiting for a predecessor takes no place in
// the queue, and an omitted cell (a -run filter makes its subtest return
// without running) frees its place through start returning, so its successors
// still run. Cells do not call t.Parallel, so -parallel does not bound them.
func runScheduledCells(cells []journeyCell, concurrency int, start func(journeyCell)) {
	concurrency = max(concurrency, 1)
	done := make([]bool, len(cells))
	started := make([]bool, len(cells))
	finished := make(chan int, len(cells))
	running, completed := 0, 0
	predecessorsFinished := func(cell journeyCell) bool {
		for _, predecessor := range cell.predecessors {
			if !done[predecessor] {
				return false
			}
		}
		return true
	}
	for completed < len(cells) {
		for index := range cells {
			if running >= concurrency {
				// gomutants:disable-next-line INVERT_LOOP_CTRL reason="the scan cannot start a cell while running >= concurrency, so continuing it changes no state; the break only ends a scan that would find nothing"
				break
			}
			if started[index] || !predecessorsFinished(cells[index]) {
				continue
			}
			started[index] = true
			running++
			go func(index int) {
				start(cells[index])
				finished <- index
			}(index)
		}
		index := <-finished
		running--
		done[index] = true
		completed++
	}
}

// skipJourneyError is the error a step returns to skip the rest of its journey,
// for an opt-in journey that was not opted into.
type skipJourneyError struct {
	reason string
}

func (s skipJourneyError) Error() string { return "skipped: " + s.reason }

// runJourney logs the journey's scenario, then runs its steps in order on ctx,
// logging each step with its duration. A failed Action ends the journey through
// tb.Fatalf; a failed Check is recorded through tb.Errorf and the journey goes
// on; a step returning skipJourneyError skips the rest through tb.Skipf. now is
// the clock the durations are taken from.
func runJourney(tb journeyTB, ctx *Context, journey Journey, now func() time.Time) {
	tb.Helper()
	tb.Logf("%s", scenarioText(journey, ctx.Agent))
	for _, step := range journey.Steps {
		started := now()
		err := step.Run(ctx)
		duration := now().Sub(started).Round(time.Millisecond)
		tb.Logf("%s (%s)", step.Text(), duration)
		if err == nil {
			continue
		}
		if skip, ok := errors.AsType[skipJourneyError](err); ok {
			tb.Skipf("journey %q: %s", journey.Name, skip.reason)
			return
		}
		if step.Kind == Check {
			tb.Errorf("journey %q: %s: %v%s", journey.Name, step.Text(), err, sessionTail(ctx))
			continue
		}
		tb.Fatalf("journey %q: %s: %v%s", journey.Name, step.Text(), err, sessionTail(ctx))
		return
	}
}

// scenarioText renders the journey as a Gherkin scenario for agentName.
func scenarioText(journey Journey, agentName string) string {
	var text strings.Builder
	text.WriteString("Scenario: " + journey.Name + " (" + agentName + ")")
	for _, step := range journey.Steps {
		text.WriteString("\n  " + step.Text())
	}
	return text.String()
}

// sessionTail is the recent output of every launcher session the journey
// started, for a failure report, or "" before a step started one. A check often
// fails on what an earlier session did (a preliminary run's after-run warning),
// so each client is reported, the active one marked.
func sessionTail(ctx *Context) string {
	sessions := ctx.Clients
	if ctx.Session != nil && !slices.Contains(sessions, ctx.Session) {
		sessions = append(slices.Clone(sessions), ctx.Session)
	}
	var report strings.Builder
	for index, session := range sessions {
		label := fmt.Sprintf("launcher session %d of %d", index+1, len(sessions))
		if session == ctx.Session {
			label += " (active)"
		}
		report.WriteString("\n" + label + " output:\n" + session.OutputTail())
	}
	return report.String()
}

// journeySpec is the startup smoke's spec for a harness as a journey runs it:
// the journey's network profile and the adapter's readiness marker override
// the smoke's when set.
func journeySpec(spec driver.Spec, journey Journey, adapter Harness) driver.Spec {
	if journey.Network != "" {
		spec.Network = journey.Network
	}
	if adapter.Drive.ReadyMarker != "" {
		spec.ReadyMarker = adapter.Drive.ReadyMarker
		// A harness that had the full TUI wait keeps it while it waits for a marker.
		spec.ReadyTimeoutOverride = max(spec.ReadyTimeout(), driver.TuiReadyTimeout)
	}
	return spec
}

// selectedProjectAgents are the runner images the selected journeys drive: each
// harness of each journey named journey (all when empty), narrowed to harness
// when set, in table order and without duplicates. The suite prebuilds only
// these, never the startup smoke's whole set.
func selectedProjectAgents(journeys []Journey, journey, harness string) []driver.ProjectAgent {
	var pairs []driver.ProjectAgent
	seen := map[string]bool{}
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			pairs = append(pairs, driver.ProjectAgent{Project: name, Agent: name, Docker: false})
		}
	}
	for _, candidate := range journeys {
		if journey != "" && candidate.Name != journey {
			continue
		}
		for _, name := range candidate.Harnesses {
			if harness == "" || name == harness {
				add(name)
			}
		}
	}
	return pairs
}

// StepRequireOptIn skips the journey unless env is set: an opt-in journey,
// such as the secret spike, runs only when asked for.
func StepRequireOptIn(env, reason string) Step {
	return Step{Name: "the run opts in with " + env, Run: func(*Context) error {
		//testenv:allow an opt-in journey reads its own switch
		if os.Getenv(env) == "" {
			return skipJourneyError{reason: "set " + env + "=1 to run it: " + reason}
		}
		return nil
	}}
}
