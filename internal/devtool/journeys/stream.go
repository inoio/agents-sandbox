package journeys

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
)

const suiteRoot = "TestHarnessJourneys"

const (
	actionPass    = "pass"
	actionFail    = "fail"
	actionSkip    = "skip"
	actionPending = "pending"
	actionOutput  = "output"
)

// Report is the parsed view of a harness-journeys test2json stream.
type Report struct {
	Incomplete  bool
	BuildOutput []string
	Suite       Suite
	Wall        *float64
	WallText    string
	Builds      []Build
	FirstCell   string
	Cells       []Cell
}

// Build is one runner image prebuild the suite logged.
type Build struct {
	Agent    string
	Project  string
	Duration string
}

// Suite is the package or suite-root verdict and its outside-cell output.
type Suite struct {
	Action string
	Body   string
}

// Cell is one TestHarnessJourneys/<journey>/<harness> subtest.
type Cell struct {
	Journey  string
	Harness  string
	Action   string
	Duration string
	Detail   string
	Step     string
	Body     string
}

type event struct {
	Action     string   `json:"Action"`
	Package    string   `json:"Package"`
	Test       *string  `json:"Test"`
	Output     string   `json:"Output"`
	OutputType *string  `json:"OutputType"`
	Elapsed    *float64 `json:"Elapsed"`
}

func (e event) outputType() string {
	if e.OutputType == nil {
		return "log"
	}
	return *e.OutputType
}

var (
	journeyLine      = regexp.MustCompile(`journey "([^"]*)": (.*)`)
	goFilePrefix     = regexp.MustCompile(`^    (?:[A-Za-z0-9_./-]+\.go:[0-9]+: )?`)
	cellDurationLine = regexp.MustCompile(`journey cell duration: (\S+)`)
	prebuiltLine     = regexp.MustCompile(`prebuilt (\S+) image for project (\S+) in (\S+)`)
	firstCellLine    = regexp.MustCompile(`first journey cell started (\S+) after suite start`)
)

type cellGroup struct {
	test   string
	events []event
}

// Parse decodes a line-delimited test2json stream into a Report.
func Parse(reader io.Reader) (Report, error) {
	buffered := bufio.NewReader(reader)
	var events []event
	lineNumber := 0
	for {
		line, err := buffered.ReadString('\n')
		if err != nil && err != io.EOF {
			return Report{}, fmt.Errorf("read stream: %w", err)
		}
		if line != "" {
			lineNumber++
			decoded, ok, parseErr := decodeLine(line, lineNumber)
			if parseErr != nil {
				return Report{}, parseErr
			}
			if ok {
				events = append(events, decoded)
			}
		}
		if err == io.EOF {
			break
		}
	}
	return aggregate(events), nil
}

func decodeLine(line string, lineNumber int) (event, bool, error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return event{
			Action: "", Package: "", Test: nil, Output: "", OutputType: nil, Elapsed: nil,
		}, false, nil
	}
	var decoded event
	if err := json.Unmarshal([]byte(trimmed), &decoded); err != nil {
		context := trimmed
		if len(context) > 200 {
			context = context[:200] + "..."
		}
		// gomutants:disable-next-line RETURN_ZERO reason="event{} and *new(event) are the same zero event; the error return discards it"
		return event{
			Action: "", Package: "", Test: nil, Output: "", OutputType: nil, Elapsed: nil,
		}, false, fmt.Errorf("line %d: invalid JSON: %w: %s", lineNumber, err, context)
	}
	return decoded, true, nil
}

func isCell(test *string) bool {
	if test == nil || !strings.HasPrefix(*test, suiteRoot+"/") {
		return false
	}
	return strings.Count(*test, "/") == 2
}

type aggregatedEvents struct {
	buildOutput           []string
	outsideEvents         []event
	cellOrder             []string
	groups                map[string]*cellGroup
	builds                []Build
	firstCell             string
	lastPackageIndex      int
	lastSuiteIndex        int
	lastRootPassFailIndex int
}

func collectEvents(events []event) aggregatedEvents {
	collected := aggregatedEvents{
		buildOutput:   nil,
		outsideEvents: nil,
		cellOrder:     nil,
		groups:        map[string]*cellGroup{},
		builds:        nil,
		firstCell:     "",
		// gomutants:disable-next-line INTEGER_INCREMENT reason="-1 and -2 are both negative sentinels; every check is >= 0 or < 0"
		lastPackageIndex: -1,
		// gomutants:disable-next-line INTEGER_INCREMENT reason="-1 and -2 are both negative sentinels; every check is >= 0 or < 0"
		lastSuiteIndex: -1,
		// gomutants:disable-next-line INTEGER_INCREMENT reason="-1 and -2 are both negative sentinels; every check is >= 0 or < 0"
		lastRootPassFailIndex: -1,
	}
	for index := range events {
		current := events[index]
		if current.Action == "build-output" {
			collected.buildOutput = append(collected.buildOutput, current.Output)
		}
		collectBuildTiming(&collected, current)
		collectCellEvent(&collected, current)
		collected.recordVerdict(index, current)
	}
	return collected
}

// collectBuildTiming reads the suite root's prebuild and first-cell timings,
// which t.Logf records for passing runs too.
func collectBuildTiming(collected *aggregatedEvents, current event) {
	if current.Action != actionOutput || current.Test == nil || *current.Test != suiteRoot {
		return
	}
	if match := prebuiltLine.FindStringSubmatch(current.Output); match != nil {
		collected.builds = append(collected.builds, Build{
			Agent: match[1], Project: match[2], Duration: match[3],
		})
	}
	if match := firstCellLine.FindStringSubmatch(current.Output); match != nil {
		collected.firstCell = match[1]
	}
}

func collectCellEvent(collected *aggregatedEvents, current event) {
	if !isCell(current.Test) {
		collected.outsideEvents = append(collected.outsideEvents, current)
		return
	}
	name := *current.Test
	group, exists := collected.groups[name]
	if !exists {
		group = &cellGroup{test: name, events: nil}
		collected.groups[name] = group
		collected.cellOrder = append(collected.cellOrder, name)
	}
	group.events = append(group.events, current)
}

func (collected *aggregatedEvents) recordVerdict(index int, current event) {
	if current.Test == nil && (current.Action == actionPass || current.Action == actionFail) {
		collected.lastPackageIndex = index
	}
	if current.Test == nil || *current.Test != suiteRoot {
		return
	}
	if current.Action == actionPass || current.Action == actionFail || current.Action == actionSkip {
		collected.lastSuiteIndex = index
	}
	if current.Action == actionPass || current.Action == actionFail {
		collected.lastRootPassFailIndex = index
	}
}

func aggregate(events []event) Report {
	collected := collectEvents(events)
	cells, pendingCell := buildCells(collected.cellOrder, collected.groups)
	action := suiteAction(events, collected.lastPackageIndex, collected.lastSuiteIndex)
	wall := wallTime(events, collected.lastRootPassFailIndex, collected.lastPackageIndex)
	incomplete := collected.lastPackageIndex < 0 ||
		pendingCell ||
		(len(collected.buildOutput) == 0 &&
			events[collected.lastPackageIndex].Action == actionFail &&
			collected.lastSuiteIndex < 0)

	slices.SortFunc(collected.builds, func(left, right Build) int {
		if order := strings.Compare(left.Agent, right.Agent); order != 0 {
			return order
		}
		return strings.Compare(left.Project, right.Project)
	})
	return Report{
		Incomplete:  incomplete,
		BuildOutput: collected.buildOutput,
		Suite: Suite{
			Action: action,
			Body:   body(collected.outsideEvents),
		},
		Wall:      wall,
		WallText:  formatDuration(wall),
		Builds:    collected.builds,
		FirstCell: collected.firstCell,
		Cells:     cells,
	}
}

func buildCells(cellOrder []string, groups map[string]*cellGroup) ([]Cell, bool) {
	slices.Sort(cellOrder)
	cells := make([]Cell, 0, len(cellOrder))
	pendingCell := false
	for _, name := range cellOrder {
		cell := buildCell(name, groups[name])
		if cell.Action == actionPending {
			pendingCell = true
		}
		cells = append(cells, cell)
	}
	return cells, pendingCell
}

func buildCell(name string, group *cellGroup) Cell {
	segments := strings.Split(name, "/")
	verdict := event{
		Action: "", Package: "", Test: nil, Output: "", OutputType: nil, Elapsed: nil,
	}
	hasVerdict := false
	for _, current := range group.events {
		if current.Action == actionPass || current.Action == actionFail || current.Action == actionSkip {
			verdict = current
			hasVerdict = true
		}
	}
	action := actionPending
	var elapsed *float64
	if hasVerdict {
		action = verdict.Action
		elapsed = cellElapsed(group.events, verdict)
	}
	detail := cellDetail(group.events)
	step := detail
	if action == actionFail {
		step = strings.Split(detail, ": ")[0]
	}
	return Cell{
		Journey:  segments[1],
		Harness:  segments[2],
		Action:   action,
		Duration: formatDuration(elapsed),
		Detail:   detail,
		Step:     step,
		Body:     body(group.events),
	}
}

// cellElapsed prefers the runner's logged cell duration, which excludes the
// wait for a predecessor or a VM slot, and falls back to go test's elapsed time
// for streams recorded before the runner logged it.
func cellElapsed(events []event, verdict event) *float64 {
	for _, current := range slices.Backward(events) {
		if current.Action != actionOutput {
			continue
		}
		match := cellDurationLine.FindStringSubmatch(current.Output)
		if match == nil {
			continue
		}
		parsed, err := time.ParseDuration(strings.TrimSpace(match[1]))
		if err != nil {
			continue
		}
		seconds := parsed.Seconds()
		return &seconds
	}
	return verdict.Elapsed
}

func cellDetail(events []event) string {
	detail := ""
	for _, current := range events {
		if current.Action != actionOutput {
			continue
		}
		if match := journeyLine.FindStringSubmatch(current.Output); match != nil {
			detail = match[2]
		}
	}
	return detail
}

func suiteAction(events []event, lastPackageIndex, lastSuiteIndex int) string {
	if lastPackageIndex >= 0 {
		return events[lastPackageIndex].Action
	}
	if lastSuiteIndex >= 0 {
		return events[lastSuiteIndex].Action
	}
	return "none"
}

func wallTime(events []event, lastRootPassFailIndex, lastPackageIndex int) *float64 {
	if lastRootPassFailIndex >= 0 && events[lastRootPassFailIndex].Elapsed != nil {
		value := *events[lastRootPassFailIndex].Elapsed
		return &value
	}
	if lastPackageIndex >= 0 && events[lastPackageIndex].Elapsed != nil {
		value := *events[lastPackageIndex].Elapsed
		return &value
	}
	return nil
}

func body(events []event) string {
	var outputs []string
	for _, current := range events {
		outputType := current.outputType()
		if outputType == "error" || outputType == "error-continue" {
			outputs = append(outputs, current.Output)
		}
	}
	if len(outputs) == 0 {
		for _, current := range events {
			if current.Action == actionOutput && current.outputType() == "log" {
				outputs = append(outputs, current.Output)
			}
		}
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY,INTEGER_DECREMENT reason="at 12 outputs both branches leave the same 12; only a 13-output input distinguishes 12 from 13"
		if len(outputs) > 12 {
			outputs = outputs[len(outputs)-12:]
		}
	}
	var builder strings.Builder
	for _, output := range outputs {
		builder.WriteString(goFilePrefix.ReplaceAllString(output, ""))
	}
	return builder.String()
}

func formatDuration(elapsed *float64) string {
	if elapsed == nil {
		return "-"
	}
	value := *elapsed
	switch {
	case value < 1:
		return fmt.Sprintf("%.0fms", math.Round(value*1000))
	case value < 60:
		return fmt.Sprintf("%.0fs", math.Round(value))
	case value < 3600:
		minutes := math.Floor(value / 60)
		return fmt.Sprintf("%.0fm %.0fs", minutes, math.Round(value-minutes*60))
	default:
		hours := math.Floor(value / 3600)
		minutes := math.Floor((value - hours*3600) / 60)
		return fmt.Sprintf("%.0fh %.0fm", hours, minutes)
	}
}
