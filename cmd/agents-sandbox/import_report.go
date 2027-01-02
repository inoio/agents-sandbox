package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/termio"
)

const (
	// maxReportedPerFile bounds the parts listed per file, and
	// maxReportedLineRunes the length of each, as both come from the host.
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the report's display bound, which the tests measure the list against the constant, so its exact value is not an asserted contract"
	maxReportedPerFile = 20
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the report's display bound, which the tests measure the line against the constant, so its exact value is not an asserted contract"
	maxReportedLineRunes = 200
	// maxReportedItemRunes leaves the rest of a line to the reason.
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the report's display bound, which the tests measure the item against the constant, so its exact value is not an asserted contract"
	maxReportedItemRunes = 80
	truncationMark       = "..."
)

// notImportedHeading introduces the list.
const notImportedHeading = "These parts of your host config were not imported:"

// notImportedAdvice follows the list with what the reader can do; a line that
// already says how to add its part stands for itself.
func notImportedAdvice(agentName string) []string {
	return []string{
		"To add one, edit the file it is listed under, unless its line already says how; " +
			"for a skill or local plugin, copy it into the listed directory.",
		"Keep keys in `env.secret.yaml`. To choose again, delete what this import wrote, " +
			"then run `agents-sandbox run --agent " + agentName + " --setup`.",
	}
}

// notImportedReport lists what stays on the host under the managed file each
// part can be added to, empty when nothing does.
func notImportedReport(agentName string, seeded firstrun.SeedResult) string {
	parts := slices.Clone(seeded.NotImported)
	for _, skill := range seeded.DeclinedSkills {
		parts = append(parts, firstrun.NotImported{
			Item: "skill `" + skill + "`", Reason: "you left it out",
			File: filepath.Join(seeded.InstructionDir, skill),
		})
	}
	if len(parts) == 0 {
		return ""
	}
	var files []string
	perFile := map[string][]string{}
	for _, part := range parts {
		if !slices.Contains(files, part.File) {
			files = append(files, part.File)
		}
		perFile[part.File] = append(
			perFile[part.File],
			reportLine(
				cutOff(termio.EscapeControl(part.Item), maxReportedItemRunes),
				termio.EscapeControl(part.Reason),
			),
		)
	}
	lines := []string{notImportedHeading}
	for _, file := range files {
		lines = append(lines, "  "+termio.EscapeControl(file))
		listed := perFile[file]
		if hidden := len(listed) - maxReportedPerFile; hidden > 0 {
			listed = append(listed[:maxReportedPerFile:maxReportedPerFile], fmt.Sprintf("    and %d more", hidden))
		}
		lines = append(lines, listed...)
	}
	return strings.Join(append(lines, notImportedAdvice(agentName)...), "\n")
}

// reportLine indents one part and cuts it off at maxReportedLineRunes. The
// reason is cut within the runes the indent and item leave, so the cut lands
// in the reason's words, never in the line's prefix.
func reportLine(item, reason string) string {
	prefix := "    " + item + ": "
	return prefix + cutOff(reason, max(maxReportedLineRunes-utf8.RuneCountInString(prefix), len(truncationMark)))
}

// cutOff is text within limit runes, marked where it was shortened. It cuts at
// the last space within the limit, so text with a space there does not end
// mid-word.
func cutOff(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	cut := limit - len(truncationMark)
	for cut > 1 && runes[cut-1] != ' ' {
		cut--
	}
	if cut > 1 {
		cut-- // the space itself does not belong to the kept text
	} else {
		cut = limit - len(truncationMark)
	}
	return string(runes[:cut]) + truncationMark
}
