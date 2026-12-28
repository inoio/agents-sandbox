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

// answeredSkill is an answer and the files it was given for.
type answeredSkill struct {
	files  []string
	answer skillAnswer
}

// askForSkills asks about each scripted skill the seed would copy now, and
// records the answers for the copy, which checks everything again.
func (run *seedRun) askForSkills(hostHome string, policy transfer.TransferPolicy, opts SeedOptions) {
	if opts.ImportSkill == nil {
		return
	}
	// The heuristic seed screens nothing.
	if policy != nil {
		run.rescreen(hostHome, policy)
	}
	run.answeredSkills = map[string]answeredSkill{}
	run.screenedInstructionSeed(run.profile, hostHome, func(skill instructionUnit) skillAnswer {
		files, answer := skill.files(), skillDeclined
		if opts.ImportSkill(SkillOffer{Name: skill.name, Files: files}) {
			answer = skillAccepted
		}
		run.answeredSkills[skill.name] = answeredSkill{files: files, answer: answer}
		return answer
	}, writeNothing)
}

// answerFor returns the recorded answer to skill. One given for other files
// does not count.
func (run seedRun) answerFor(skill instructionUnit) skillAnswer {
	answered := run.answeredSkills[skill.name]
	if !slices.Equal(answered.files, skill.files()) {
		// gomutants:disable-next-line RETURN_ZERO reason="skillNotAsked is the zero skillAnswer"
		return skillNotAsked
	}
	return answered.answer
}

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
