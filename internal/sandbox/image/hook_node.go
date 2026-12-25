package image

import (
	"bytes"
	"path"
	"regexp"
	"strings"

	"github.com/distribution/reference"
)

// NodeBlock is what adds node to a project Dockerfile for hooks that need it. It
// does nothing where node is there already, so it is safe when ProvidesNode
// missed it.
const NodeBlock = "# node for imported hooks (added by agents-sandbox)\n" +
	"RUN command -v node >/dev/null || { apt-get update && " +
	"apt-get install -y --no-install-recommends nodejs npm && rm -rf /var/lib/apt/lists/*; }\n"

// nodeInstall matches a package install of node, with the package manager in
// command position: as an argument, as in `echo apt-get install`, it runs nothing.
var nodeInstall = regexp.MustCompile(
	`(?m)(?:^[ \t]*(?:(?i:run)\s+(?:--\S+\s+)*)?|[;&|({]|\b(?:then|do|else)\s)\s*(?:(?:\w+=\S*|sudo|env)\s+)*` +
		`(?:apt|apt-get|apk)\s(?:[^;&|\n"'#]*\s)?(?:install|add)\s(?:[^;&|\n"'#]*\s)?(?:nodejs|npm)(?:[\s=;&|]|$)`)

// ProvidesNode reports whether the final stage of the project Dockerfile, or a
// stage whose content the runner keeps under it, visibly brings node. It reads the text only and prefers to
// miss an install: that costs a needless question, while a wrong yes imports
// hooks that fail.
func ProvidesNode(dockerfile []byte) bool {
	project := parseProjectDockerfile(dockerfile)
	lines := project.lines
	escape := escapeToken(lines)
	stages := map[string]bool{}
	stage, provided := "", false
	for _, start := range instructionLineIndices(lines) {
		line := string(lines[start])
		switch keyword, _ := instruction(line); keyword {
		case fromInstruction:
			var base string
			base, stage = parseFrom(strings.ToLower(line))
			// The runner puts the managed base in place of a managed final stage's
			// FROM, so nothing an earlier stage installed arrives through it.
			provided = isNodeImage(base) || !project.managed && stages[base]
		case runInstruction:
			provided = provided || nodeInstall.MatchString(runText(lines, start, escape))
		}
		stages[stage] = provided
	}
	return provided
}

func isNodeImage(image string) bool {
	named, err := reference.ParseNormalizedNamed(image)
	return err == nil && path.Base(reference.Path(named)) == "node"
}

// runText is what the RUN instruction at start executes, its heredocs included,
// without comments and with continued lines joined.
func runText(lines [][]byte, start int, escape byte) string {
	var code strings.Builder
	for _, raw := range lines[start:instructionEnd(lines, start, escape)] {
		line := lineText(raw)
		if isBlankOrComment(line) {
			continue
		}
		joined := stripContinuation(line, escape)
		code.WriteString(joined)
		if joined == strings.TrimRight(line, " \t") {
			code.WriteString("\n")
		}
	}
	return code.String()
}

// WithNode returns the project Dockerfile with NodeBlock, or the Dockerfile to
// create when there is none. ok is false where appending the block is not known
// to work: on a base of the user's own, which may have no apt, and after a USER
// instruction, which may leave the build without root.
func WithNode(dockerfile []byte) ([]byte, bool) {
	if len(bytes.TrimSpace(dockerfile)) == 0 {
		return []byte("FROM " + managedBaseRef + ":latest\n" + NodeBlock), true
	}
	// A trailing continuation would swallow the block.
	if strings.HasSuffix(lastCodeLine(dockerfile), `\`) {
		return nil, false
	}
	parsed := parseProjectDockerfile(dockerfile)
	if !parsed.referencesImage(managedBaseRef) && !parsed.referencesImage(managedBaseDockerRef) {
		return nil, false
	}
	for line := range strings.Lines(string(dockerfile)) {
		fields := strings.Fields(line)
		// gomutants:disable-next-line INTEGER_INCREMENT reason="a USER instruction without an argument is no valid Dockerfile"
		if len(fields) > 0 && strings.EqualFold(fields[0], "USER") {
			return nil, false
		}
	}
	separator := "\n"
	if !bytes.HasSuffix(dockerfile, []byte("\n")) {
		separator = "\n\n"
	}
	return []byte(string(dockerfile) + separator + NodeBlock), true
}

// lastCodeLine is the last line that is neither blank nor a comment: the builder
// drops those from a continued instruction.
func lastCodeLine(dockerfile []byte) string {
	last := ""
	for line := range strings.Lines(string(dockerfile)) {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			last = trimmed
		}
	}
	return last
}
