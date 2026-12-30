package journeys

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"
)

const suiteRoot = "TestHarnessJourneys"

// Report is the parsed view of a harness-journeys test2json stream.
type Report struct {
	Incomplete  bool
	BuildOutput []string
	Suite       Suite
	Wall        *float64
	WallText    string
	Cells       []Cell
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

var journeyLine = regexp.MustCompile(`journey "([^"]*)": (.*)`)
var goFilePrefix = regexp.MustCompile(`^    (?:[A-Za-z0-9_./-]+\.go:[0-9]+: )?`)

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
			trimmed := strings.TrimSpace(line)
			if trimmed != "" {
				var decoded event
				if unmarshalErr := json.Unmarshal([]byte(trimmed), &decoded); unmarshalErr != nil {
					context := trimmed
					if len(context) > 200 {
						context = context[:200] + "..."
					}
					return Report{}, fmt.Errorf("line %d: invalid JSON (%v): %s", lineNumber, unmarshalErr, context)
				}
				events = append(events, decoded)
			}
		}
		if err == io.EOF {
			break
		}
	}
	return aggregate(events), nil
}

func isCell(test *string) bool {
	if test == nil || !strings.HasPrefix(*test, suiteRoot+"/") {
		return false
	}
	return strings.Count(*test, "/") == 2
}

func aggregate(events []event) Report {
	var buildOutput []string
	var outsideEvents []event
	var cellOrder []string
	groups := map[string]*cellGroup{}
	lastPackageIndex := -1
	lastSuiteIndex := -1
	lastRootPassFailIndex := -1

	for index := range events {
		current := events[index]
		if current.Action == "build-output" {
			buildOutput = append(buildOutput, current.Output)
		}
		if isCell(current.Test) {
			name := *current.Test
			group, exists := groups[name]
			if !exists {
				group = &cellGroup{test: name}
				groups[name] = group
				cellOrder = append(cellOrder, name)
			}
			group.events = append(group.events, current)
		} else {
			outsideEvents = append(outsideEvents, current)
		}
		if current.Test == nil && (current.Action == "pass" || current.Action == "fail") {
			lastPackageIndex = index
		}
		if current.Test != nil && *current.Test == suiteRoot {
			if current.Action == "pass" || current.Action == "fail" || current.Action == "skip" {
				lastSuiteIndex = index
			}
			if current.Action == "pass" || current.Action == "fail" {
				lastRootPassFailIndex = index
			}
		}
	}

	cells := make([]Cell, 0, len(cellOrder))
	pendingCell := false
	for _, name := range cellOrder {
		group := groups[name]
		segments := strings.Split(name, "/")
		verdict := event{}
		hasVerdict := false
		for _, current := range group.events {
			if current.Action == "pass" || current.Action == "fail" || current.Action == "skip" {
				verdict = current
				hasVerdict = true
			}
		}
		action := "pending"
		var elapsed *float64
		if hasVerdict {
			action = verdict.Action
			elapsed = verdict.Elapsed
		}
		if action == "pending" {
			pendingCell = true
		}
		detail := ""
		for _, current := range group.events {
			if current.Action != "output" {
				continue
			}
			if match := journeyLine.FindStringSubmatch(current.Output); match != nil {
				detail = match[2]
			}
		}
		step := detail
		if action == "fail" {
			step = strings.Split(detail, ": ")[0]
		}
		cells = append(cells, Cell{
			Journey:  segments[1],
			Harness:  segments[2],
			Action:   action,
			Duration: formatDuration(elapsed),
			Detail:   detail,
			Step:     step,
			Body:     body(group.events),
		})
	}

	suiteAction := "none"
	if lastPackageIndex >= 0 {
		suiteAction = events[lastPackageIndex].Action
	} else if lastSuiteIndex >= 0 {
		suiteAction = events[lastSuiteIndex].Action
	}

	var wall *float64
	switch {
	case lastRootPassFailIndex >= 0 && events[lastRootPassFailIndex].Elapsed != nil:
		value := *events[lastRootPassFailIndex].Elapsed
		wall = &value
	case lastPackageIndex >= 0 && events[lastPackageIndex].Elapsed != nil:
		value := *events[lastPackageIndex].Elapsed
		wall = &value
	}

	incomplete := lastPackageIndex < 0 ||
		pendingCell ||
		(len(buildOutput) == 0 &&
			lastPackageIndex >= 0 &&
			events[lastPackageIndex].Action == "fail" &&
			lastSuiteIndex < 0)

	return Report{
		Incomplete:  incomplete,
		BuildOutput: buildOutput,
		Suite: Suite{
			Action: suiteAction,
			Body:   body(outsideEvents),
		},
		Wall:     wall,
		WallText: formatDuration(wall),
		Cells:    cells,
	}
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
			if current.Action == "output" && current.outputType() == "log" {
				outputs = append(outputs, current.Output)
			}
		}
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
