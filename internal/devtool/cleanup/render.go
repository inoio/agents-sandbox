package cleanup

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	colorGreen  = "\033[32m"
	colorYellow = "\033[33m"
	colorDim    = "\033[2m"
	colorReset  = "\033[0m"
)

type removalResult struct {
	Worktrees []Entry
	Local     []Entry
	Remote    []Entry
	Failures  int
}

// RenderText returns the script's text report for plan: the destructive plan,
// the remaining inventory unless quiet, and the summary line.
func RenderText(plan Plan, options Options) string {
	return renderPlan(plan) + renderTextReport(plan, options, allRemovedResult(plan))
}

// RenderJSON returns the script's JSON report for plan, assuming every planned
// removal succeeds.
func RenderJSON(plan Plan, options Options) ([]byte, error) {
	return renderJSONReport(plan, options, allRemovedResult(plan))
}

func allRemovedResult(plan Plan) removalResult {
	return removalResult{
		Worktrees: removedEntries(plan.Worktrees),
		Local:     removedEntries(plan.Local),
		Remote:    removedEntries(plan.Remote),
		Failures:  0,
	}
}

func removedEntries(entries []Entry) []Entry {
	var removed []Entry
	for _, entry := range entries {
		if entry.Remove {
			removed = append(removed, entry)
		}
	}
	return removed
}

func remainingEntries(entries []Entry) []Entry {
	remaining := make([]Entry, 0, len(entries))
	for _, entry := range entries {
		if !entry.Remove {
			remaining = append(remaining, entry)
		}
	}
	slices.SortStableFunc(remaining, func(left, right Entry) int {
		switch {
		case left.Age > right.Age:
			return -1
		case left.Age < right.Age:
			return 1
		default:
			return 0
		}
	})
	return remaining
}

func useColor(options Options) bool {
	if options.Format == "json" {
		return false
	}
	return options.Color == "always"
}

func renderPlan(plan Plan) string {
	var builder strings.Builder
	if worktrees := removedEntries(plan.Worktrees); len(worktrees) > 0 {
		builder.WriteString("Worktrees to remove:\n")
		for _, entry := range worktrees {
			builder.WriteString("  " + entry.Path + "\n")
		}
	}
	if local := removedEntries(plan.Local); len(local) > 0 {
		builder.WriteString("Local branches to delete:\n")
		for _, entry := range local {
			builder.WriteString("  " + entry.Branch + " (was " + entry.ShortSHA + ")\n")
		}
	}
	if remote := removedEntries(plan.Remote); len(remote) > 0 {
		builder.WriteString("Origin branches to delete:\n")
		for _, entry := range remote {
			builder.WriteString("  " + entry.Path + "\n")
		}
	}
	if len(removedEntries(plan.Worktrees))+
		len(removedEntries(plan.Local))+
		len(removedEntries(plan.Remote)) > 0 {
		builder.WriteString("\n")
	}
	return builder.String()
}

func renderTextReport(plan Plan, options Options, result removalResult) string {
	color := useColor(options)
	var builder strings.Builder
	if !options.Quiet {
		renderRemainingGroup(
			&builder,
			"Remaining worktrees:\n",
			remainingEntries(plan.Worktrees),
			color,
			func(entry Entry) string {
				name := entry.Path
				if entry.Branch != "" {
					name += " [" + entry.Branch + "]"
				}
				return name
			},
		)
		renderRemainingGroup(
			&builder,
			"Remaining local branches:\n",
			remainingEntries(plan.Local),
			color,
			func(entry Entry) string { return entry.Branch },
		)
		renderRemainingGroup(
			&builder,
			"Remaining origin branches:\n",
			remainingEntries(plan.Remote),
			color,
			func(entry Entry) string { return entry.Path },
		)
	}
	if options.DryRun {
		builder.WriteString(
			"dry run: would remove " +
				strconv.Itoa(len(result.Worktrees)) + " worktree(s), delete " +
				strconv.Itoa(len(result.Local)) + " local branch(es), delete " +
				strconv.Itoa(len(result.Remote)) + " origin branch(es)\n",
		)
	} else {
		builder.WriteString(
			"done: removed " +
				strconv.Itoa(len(result.Worktrees)) + " worktree(s), deleted " +
				strconv.Itoa(len(result.Local)) + " local branch(es), deleted " +
				strconv.Itoa(len(result.Remote)) + " origin branch(es)\n",
		)
	}
	return builder.String()
}

func renderRemainingGroup(
	builder *strings.Builder,
	header string,
	entries []Entry,
	color bool,
	displayName func(Entry) string,
) {
	if len(entries) == 0 {
		return
	}
	builder.WriteString(header)
	for _, entry := range entries {
		builder.WriteString(renderEntry(color, entry, displayName(entry)))
	}
	builder.WriteString("\n")
}

func renderEntry(color bool, entry Entry, name string) string {
	entryColor := colorGreen
	if entry.Stale {
		entryColor = colorYellow
	}
	var builder strings.Builder
	builder.WriteString("  ")
	if color {
		builder.WriteString(entryColor)
	}
	builder.WriteString(name)
	if color {
		builder.WriteString(colorReset)
		builder.WriteString(" ")
		builder.WriteString(colorDim)
	} else {
		builder.WriteString(" ")
	}
	builder.WriteString("(" + formatAge(entry.Age) + ")")
	if color {
		builder.WriteString(colorReset)
	}
	if entry.Reason != "" {
		if color {
			builder.WriteString(" " + colorDim + "[" + entry.Reason + "]" + colorReset)
		} else {
			builder.WriteString(" [" + entry.Reason + "]")
		}
	}
	builder.WriteString("\n")
	return builder.String()
}

func formatAge(age time.Duration) string {
	seconds := int64(age / time.Second)
	switch {
	case seconds < 60:
		return strconv.FormatInt(seconds, 10) + "s"
	case seconds < 3600:
		return strconv.FormatInt(seconds/60, 10) + "m"
	case seconds < 86400:
		return strconv.FormatInt(seconds/3600, 10) + "h"
	case seconds < 604800:
		return strconv.FormatInt(seconds/86400, 10) + "d"
	default:
		return strconv.FormatInt(seconds/604800, 10) + "w"
	}
}

type jsonReport struct {
	DryRun    bool          `json:"dryRun"`
	Targets   []string      `json:"targets"`
	Removed   jsonRemoved   `json:"removed"`
	Skipped   []string      `json:"skipped"`
	Remaining jsonRemaining `json:"remaining"`
	Failures  int           `json:"failures"`
}

type jsonRemoved struct {
	Worktrees      []jsonRemovedWorktree `json:"worktrees"`
	LocalBranches  []jsonRemovedLocal    `json:"localBranches"`
	OriginBranches []jsonRemovedOrigin   `json:"originBranches"`
}

type jsonRemovedWorktree struct {
	Path string `json:"path"`
}

type jsonRemovedLocal struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
}

type jsonRemovedOrigin struct {
	Name string `json:"name"`
}

type jsonRemaining struct {
	Worktrees      []jsonRemainingWorktree `json:"worktrees"`
	LocalBranches  []jsonRemainingLocal    `json:"localBranches"`
	OriginBranches []jsonRemainingOrigin   `json:"originBranches"`
}

type jsonRemainingWorktree struct {
	Path       string `json:"path"`
	Branch     string `json:"branch"`
	AgeSeconds int64  `json:"ageSeconds"`
	Stale      bool   `json:"stale"`
	Note       string `json:"note"`
}

type jsonRemainingLocal struct {
	Name       string `json:"name"`
	AgeSeconds int64  `json:"ageSeconds"`
	Stale      bool   `json:"stale"`
	Note       string `json:"note"`
}

type jsonRemainingOrigin struct {
	Name       string `json:"name"`
	AgeSeconds int64  `json:"ageSeconds"`
	Stale      bool   `json:"stale"`
	Note       string `json:"note"`
}

func renderJSONReport(plan Plan, options Options, result removalResult) ([]byte, error) {
	targets := make([]string, len(plan.Targets))
	copy(targets, plan.Targets)

	removedWorktrees := make([]jsonRemovedWorktree, 0, len(result.Worktrees))
	for _, entry := range result.Worktrees {
		removedWorktrees = append(removedWorktrees, jsonRemovedWorktree{Path: entry.Path})
	}
	removedLocal := make([]jsonRemovedLocal, 0, len(result.Local))
	for _, entry := range result.Local {
		name := entry.Branch
		if name == "" {
			name = entry.Path
		}
		removedLocal = append(removedLocal, jsonRemovedLocal{Name: name, SHA: entry.ShortSHA})
	}
	removedOrigin := make([]jsonRemovedOrigin, 0, len(result.Remote))
	for _, entry := range result.Remote {
		name := entry.Branch
		if name == "" {
			name = entry.Path
		}
		removedOrigin = append(removedOrigin, jsonRemovedOrigin{Name: name})
	}

	remainingWorktrees := make([]jsonRemainingWorktree, 0, len(plan.Worktrees))
	for _, entry := range remainingEntries(plan.Worktrees) {
		remainingWorktrees = append(remainingWorktrees, jsonRemainingWorktree{
			Path:       entry.Path,
			Branch:     entry.Branch,
			AgeSeconds: int64(entry.Age / time.Second),
			Stale:      entry.Stale,
			Note:       entry.Reason,
		})
	}
	remainingLocal := make([]jsonRemainingLocal, 0, len(plan.Local))
	for _, entry := range remainingEntries(plan.Local) {
		name := entry.Branch
		if name == "" {
			name = entry.Path
		}
		remainingLocal = append(remainingLocal, jsonRemainingLocal{
			Name:       name,
			AgeSeconds: int64(entry.Age / time.Second),
			Stale:      entry.Stale,
			Note:       entry.Reason,
		})
	}
	remainingOrigin := make([]jsonRemainingOrigin, 0, len(plan.Remote))
	for _, entry := range remainingEntries(plan.Remote) {
		name := entry.Path
		if name == "" {
			name = entry.Branch
		}
		remainingOrigin = append(remainingOrigin, jsonRemainingOrigin{
			Name:       name,
			AgeSeconds: int64(entry.Age / time.Second),
			Stale:      entry.Stale,
			Note:       entry.Reason,
		})
	}

	report := jsonReport{
		DryRun:  options.DryRun,
		Targets: targets,
		Removed: jsonRemoved{
			Worktrees:      removedWorktrees,
			LocalBranches:  removedLocal,
			OriginBranches: removedOrigin,
		},
		Skipped: []string{},
		Remaining: jsonRemaining{
			Worktrees:      remainingWorktrees,
			LocalBranches:  remainingLocal,
			OriginBranches: remainingOrigin,
		},
		Failures: result.Failures,
	}

	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}
