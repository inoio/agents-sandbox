package firstrun

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// The seed copies at most this many instruction files and bytes, so a large
// skills tree is not snapshotted into the managed scope. Each file is also
// bounded by readback.MaxHashedBytes.
const (
	maxSeedInstructionFiles = 200
	maxSeedInstructionBytes = 2 << 20
)

// instructionFileExtension is the only file type the seed copies without asking:
// free text the secret scan can judge, never a script.
const instructionFileExtension = ".md"

// unreviewedFrontmatterKeys are the YAML frontmatter keys with which a skill,
// subagent, or command widens what claude-code may do.
var unreviewedFrontmatterKeys = []string{"hooks", "mcpServers", "permissionMode", "allowed-tools"}

var (
	frontmatterBlock = regexp.MustCompile(`(?s)\A\x{FEFF}?---[ \t]*\r?\n(.*?\n)---[ \t]*\r?(\n|\z)`)
	// topLevelKey reads the lines of a frontmatter that is no strict YAML, as
	// claude-code's often is not (an unquoted colon in a description).
	topLevelKey = regexp.MustCompile(`(?m)^["']?([A-Za-z-]+)["']?[ \t]*:`)
)

// UnreviewedInstruction is a copied instruction file, by its path below the
// managed config dir, and the frontmatter keys it declares that nothing
// reviewed. It holds no value of the file.
type UnreviewedInstruction struct {
	Path string
	Keys []string
}

// unreviewedKeys returns which of unreviewedFrontmatterKeys content declares.
func unreviewedKeys(content []byte) []string {
	block := frontmatterBlock.FindSubmatch(content)
	if block == nil {
		return nil
	}
	var declared []string
	var root map[string]any
	// gomutants:disable-next-line INTEGER_DECREMENT reason="the delimiter lines only mark the YAML document"
	if yaml.Unmarshal(block[1], &root) == nil {
		declared = slices.Collect(maps.Keys(root))
	} else {
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the delimiter lines hold no key, and any negative limit means all matches"
		for _, match := range topLevelKey.FindAllSubmatch(block[1], -1) {
			declared = append(declared, string(match[1]))
		}
	}
	var keys []string
	for _, key := range unreviewedFrontmatterKeys {
		if slices.Contains(declared, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

// prunedInstructionEntries are passed over inside an instruction tree: a
// checkout's history, installed dependencies, and what tools leave behind.
var prunedInstructionEntries = []string{".git", "node_modules", "__pycache__", ".DS_Store"}

// HostInstructionFiles returns the host paths of a's instruction files the seed
// would copy or ask about, sorted (see planInstructions). They count for the first-run offer
// but stay out of the source hash, so editing one does not re-arm the decision.
func HostInstructionFiles(a agent.Agent, hostHome string) []string {
	var files []string
	for _, unit := range planInstructions(a, hostHome).units {
		for _, source := range unit.sources {
			files = append(files, source.hostPath)
		}
	}
	sort.Strings(files)
	return files
}

// instructionAllowlist returns the root a's instruction paths are relative to
// (the directory of its VM config file under home) and the paths themselves; an
// empty root and no paths when a declares none.
func instructionAllowlist(a agent.Agent, home string) (string, []string) {
	seeder, ok := agent.AsInstructionSeeder(a)
	if !ok {
		return "", nil
	}
	merger, ok := agent.AsConfigMerger(a)
	if !ok {
		return "", nil
	}
	return filepath.Dir(merger.VMConfigPath(home)), seeder.InstructionPaths()
}

// isInstructionFileName reports whether name is a Markdown file, in any case.
func isInstructionFileName(name string) bool {
	return strings.EqualFold(filepath.Ext(name), instructionFileExtension)
}

// instructionFileNames returns a's top-level instruction file names (the
// allowlist entries that are files, not trees). A managed config dir holding
// only these is not a managed config layer.
func instructionFileNames(a agent.Agent) []string {
	_, entries := instructionAllowlist(a, "")
	var names []string
	for _, entry := range entries {
		if !strings.HasSuffix(entry, "/") {
			names = append(names, entry)
		}
	}
	return names
}

// instructionSeedOutcome is what the seed copied and what it left uncopied, by
// reason.
type instructionSeedOutcome struct {
	copied       int
	unseedable   []string // unreadable, over the per-file cap, or failed to write
	secretShaped []string // a line looks like a literal credential
	screened     []string // host path and the variables whose value it holds
	// unscreened are the host files not copied beside unreadableConfigs.
	unscreened        []string
	unreadableConfigs []string
	scriptedSkills    []string // scripted skills the user was not asked about
	unofferedSkills   []string // scripted skills holding a symlink or dotfile
	changed           []string // units that are not what they were at the questions
	declinedSkills    []string // scripted skills the user said no to
	escapingLinks     []string // symlinks resolving outside the home, to it, or nowhere
	overCap           int      // files of the units past the seed's file-count or byte cap
	admitted          []string // host paths of the files that were copied
	kept              []string // existing managed copies left in place of a host unit
	symlinked         []string // destinations whose path passes through a symlink
	unreviewed        []UnreviewedInstruction
}

// seedInstructions copies the agent's planned instruction units
// (planInstructions) to the same root-relative paths under targetDir, the managed
// agent config dir. Each unit is admitted or
// refused whole, in sorted order: it is refused when it changed since the
// questions, a file is unreadable, a line or a name looks like a literal
// credential (secretshape.TextLeaksSecret) or holds a value of the screen, and
// skipped when it would take the copy past maxSeedInstructionFiles or
// maxSeedInstructionBytes, while a later smaller unit may still fit. A unit with
// a managed copy is kept, not copied. A scripted skill that passes all this is
// copied, with its file modes, only when answerFor says the user accepted it.
func (run seedRun) seedInstructions(
	hostHome string, answerFor func(instructionUnit) skillAnswer, write func(string, []byte, os.FileMode) error,
) instructionSeedOutcome {
	plan := planInstructions(run.profile, hostHome)
	screen := run.hookScripts.screen
	outcome := instructionSeedOutcome{
		copied:       0,
		unseedable:   nil,
		secretShaped: nil,
		screened:     nil,
		unscreened:   nil,
		// The caller refuses the copy before this where a config cannot be read.
		unreadableConfigs: nil,
		scriptedSkills:    nil,
		unofferedSkills:   plan.unofferedSkills,
		changed:           nil,
		declinedSkills:    nil,
		escapingLinks:     plan.escapingLinks,
		overCap:           0,
		admitted:          nil,
		kept:              nil,
		symlinked:         nil,
		unreviewed:        nil,
	}
	copiedBytes := 0
	units, kept, symlinked := plan.withoutManaged(run.managedCopyOf)
	outcome.kept = kept
	outcome.symlinked = symlinked
	for _, unit := range units {
		if outcome.refusesNames(unit, screen) {
			continue
		}
		if !slices.Equal(unit.sources, run.plannedSources[unit.name]) {
			outcome.changed = append(outcome.changed, unit.name)
			continue
		}
		if outcome.copied+len(unit.sources) > maxSeedInstructionFiles {
			outcome.overCap += len(unit.sources)
			continue
		}
		contents, unreadable, secretShaped := readInstructionUnit(unit)
		outcome.unseedable = append(outcome.unseedable, unreadable...)
		outcome.secretShaped = append(outcome.secretShaped, secretShaped...)
		screened := screenedSources(unit, contents, screen)
		outcome.screened = append(outcome.screened, screened...)
		if len(unreadable) > 0 || len(secretShaped) > 0 || len(screened) > 0 {
			continue
		}
		unitBytes := 0
		for _, content := range contents {
			unitBytes += len(content)
		}
		if copiedBytes+unitBytes > maxSeedInstructionBytes {
			outcome.overCap += len(contents)
			continue
		}
		if unit.scripted && !outcome.accepts(unit, answerFor(unit)) {
			continue
		}
		outcome.write(unit, contents, run.targetDir, write)
		copiedBytes += unitBytes
	}
	return outcome
}

// refusesNames refuses a unit when the name of a file or directory in it holds a
// secret, and reports only the tree it is in.
func (o *instructionSeedOutcome) refusesNames(unit instructionUnit, screen secretScreen) bool {
	tree, _, _ := strings.Cut(unit.name, string(filepath.Separator))
	const note = "in the name of a file or directory"
	for _, source := range unit.sources {
		// Each part is read on its own too, as a rule may expect a line to start.
		names := []byte(source.rel + "\n" + strings.ReplaceAll(source.rel, string(filepath.Separator), "\n"))
		if secretshape.TextLeaksSecret(names) {
			o.secretShaped = append(o.secretShaped, tree+" ("+note+")")
			return true
		}
		if variables := screen.variablesIn(names); len(variables) > 0 {
			o.screened = append(o.screened, tree+" ("+strings.Join(variables, ", ")+", "+note+")")
			return true
		}
	}
	return false
}

// write copies the unit's files below targetDir.
func (o *instructionSeedOutcome) write(
	unit instructionUnit, contents [][]byte, targetDir string, write func(string, []byte, os.FileMode) error,
) {
	for index, source := range unit.sources {
		mode := os.FileMode(managedConfigMode)
		if unit.scripted {
			mode = source.mode
		}
		if err := write(filepath.Join(targetDir, source.rel), contents[index], mode); err != nil {
			o.unseedable = append(o.unseedable, source.hostPath)
			continue
		}
		o.copied++
		o.admitted = append(o.admitted, source.hostPath)
		if keys := unreviewedKeys(contents[index]); len(keys) > 0 {
			o.unreviewed = append(o.unreviewed, UnreviewedInstruction{Path: source.rel, Keys: keys})
		}
	}
}

// accepts reports whether the user accepted the scripted skill, and records it
// as left out otherwise.
func (o *instructionSeedOutcome) accepts(skill instructionUnit, answer skillAnswer) bool {
	switch answer {
	case skillAccepted:
		return true
	case skillDeclined:
		o.declinedSkills = append(o.declinedSkills, skill.name)
	case skillNotAsked:
		o.scriptedSkills = append(o.scriptedSkills, skill.name)
	}
	return false
}

// withoutManaged splits the planned units into those to copy, existing managed
// copies, and destinations whose paths pass through a symlink.
func (p instructionPlan) withoutManaged(
	managedCopyOf func(string) instructionDestination,
) ([]instructionUnit, []string, []string) {
	var units []instructionUnit
	var kept []string
	var symlinked []string
	for _, unit := range p.units {
		if destination := managedCopyOf(unit.name); destination.path != "" {
			if destination.symlinked {
				symlinked = append(symlinked, destination.path)
			} else {
				kept = append(kept, destination.path)
			}
			continue
		}
		units = append(units, unit)
	}
	return units, kept, symlinked
}

// readInstructionUnit reads every file of unit from its resolved path under the
// read-back cap, and returns their contents with the host paths it could not
// read and those whose content looks like it holds a secret.
func readInstructionUnit(unit instructionUnit) ([][]byte, []string, []string) {
	var contents [][]byte
	var unreadable, secretShaped []string
	for _, source := range unit.sources {
		content, ok := readback.ReadCappedFile(source.readPath, readback.MaxHashedBytes)
		switch {
		case !ok:
			unreadable = append(unreadable, source.hostPath)
		case !isInstructionFileName(source.rel) && !isText(content):
			unreadable = append(unreadable, source.hostPath+notTextNote)
		case fileLeaksSecret(source.rel, content):
			secretShaped = append(secretShaped, source.hostPath)
		}
		contents = append(contents, content)
	}
	return contents, unreadable, secretShaped
}

// screenedSources names each file of unit that holds a value of screen, with
// the variables, never the values.
func screenedSources(unit instructionUnit, contents [][]byte, screen secretScreen) []string {
	var found []string
	for index, source := range unit.sources {
		if variables := screen.variablesIn(contents[index]); len(variables) > 0 {
			found = append(found, source.hostPath+" ("+strings.Join(variables, ", ")+")")
		}
	}
	return found
}
