package firstrun

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// notTextNote follows the path of a skill file no secret check can read.
const notTextNote = " (not a text file, so it cannot be checked for secrets)"

// codeExtensions are the files whose assignments transfer.CodeLeaksSecret reads.
var codeExtensions = []string{".py", ".js", ".mjs", ".cjs", ".ts"}

// SkillOffer asks the user to copy a skill that holds more than Markdown.
type SkillOffer struct {
	// Name is the skill's path below the agent's config dir.
	Name string
	// Files are all its files, by their path below the skill.
	Files []string
}

// skillAnswer is what the user said to a scripted skill.
type skillAnswer int

const (
	skillNotAsked skillAnswer = iota
	skillDeclined
	skillAccepted
)

// askForSkills records what the instruction units are now and asks about each
// scripted skill the seed would copy. The copy checks everything again and takes
// only units that are still the same.
func (run *seedRun) askForSkills(hostHome string, opts SeedOptions) {
	run.plannedSources = map[string][]instructionSource{}
	for _, unit := range planInstructions(run.profile, hostHome).units {
		run.plannedSources[unit.name] = unit.sources
	}
	if opts.ImportSkill == nil {
		return
	}
	run.skillAnswers = map[string]skillAnswer{}
	run.screenedInstructionSeed(hostHome, func(skill instructionUnit) skillAnswer {
		answer := skillDeclined
		if opts.ImportSkill(SkillOffer{Name: skill.name, Files: skill.files()}) {
			answer = skillAccepted
		}
		run.skillAnswers[skill.name] = answer
		return answer
	}, writeNothing)
}

// answerFor returns the recorded answer to skill.
func (run seedRun) answerFor(skill instructionUnit) skillAnswer { return run.skillAnswers[skill.name] }

// files are the paths of the unit's files below it.
func (unit instructionUnit) files() []string {
	files := make([]string, 0, len(unit.sources))
	for _, source := range unit.sources {
		files = append(files, strings.TrimPrefix(source.rel, unit.name+string(filepath.Separator)))
	}
	return files
}

// fileLeaksSecret reports whether the file called name looks like it holds a
// secret, by the rules for what it is. An unknown type has to pass those for
// shell scripts and for code.
func fileLeaksSecret(name string, content []byte) bool {
	switch {
	case isInstructionFileName(name):
		return secretshape.TextLeaksSecret(content)
	case slices.Contains(codeExtensions, strings.ToLower(filepath.Ext(name))):
		return transfer.CodeLeaksSecret(content)
	}
	return transfer.ScriptLeaksSecret(content) || transfer.CodeLeaksSecret(content)
}

// isText reports whether the secret checks can read content.
func isText(content []byte) bool {
	return utf8.Valid(content) && !bytes.ContainsRune(content, 0)
}
