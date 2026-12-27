package firstrun

import (
	"slices"

	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// ProgramCheck is what a setting that runs a program needs in the sandbox.
type ProgramCheck struct {
	// Notes say what is copied and what is missing; each is safe to print.
	Notes []string
	// Scripts are copied if the setting is taken over, each relative to the
	// agent's scripts directory.
	Scripts []string
	// NeedsNode is true when the setting needs node, which the image lacks.
	NeedsNode bool
}

const (
	nodeNeededNote    = "needs node, which the sandbox image lacks"
	fileNotCopiedNote = "names a file that is not copied; it fails in the sandbox if the file is not there"
	uncheckedNote     = "the command is not shown and was not checked; see Show values"
	runsPresentNote   = "; the command then runs the file already there"
)

// nodePrograms are the programs that adding node to the image provides.
var nodePrograms = []string{hookcheck.Node, "nodejs", "npm", "npx"}

// checkPrograms checks the commands of the listed settings that run a program.
func (run seedRun) checkPrograms(review transfer.ImportReview, hidden map[int]bool) map[int]ProgramCheck {
	checks := map[int]ProgramCheck{}
	for index, setting := range review.Settings {
		if hidden[index] || len(setting.Commands) == 0 && !setting.CommandHidden {
			continue
		}
		var check ProgramCheck
		for _, command := range setting.Commands {
			run.checkCommand(&check, command, setting.CopiesScript)
		}
		if setting.CommandHidden {
			check.Notes = append(check.Notes, uncheckedNote)
		}
		if check.NeedsNode {
			check.Notes = append(check.Notes, nodeNeededNote)
		}
		checks[index] = check
	}
	return checks
}

// checkCommand adds to check what command needs. A script is copied only where
// copies is true, which takes a command a shell reads, since no other expands
// the home directory it is named with.
func (run seedRun) checkCommand(check *ProgramCheck, command string, copies bool) {
	nodeInImage := run.profile.ImageSpec().RequiresNode
	agent := run.hookScripts.agent
	var programs []string
	if call, isScript := agent.Script(command); copies && isScript {
		programs = run.checkScript(check, command, call)
	} else {
		if hookcheck.NamesHostPath(command) {
			check.Notes = append(check.Notes, fileNotCopiedNote)
		}
		programs = agent.Programs(command)
	}
	for _, program := range programs {
		if !slices.Contains(nodePrograms, program) {
			check.Notes = append(check.Notes, "`"+program+"` is not in the sandbox image")
		} else if !nodeInImage {
			check.NeedsNode = true
		}
	}
}

// checkScript adds to check what copying the script command calls comes to, and
// returns the programs the copied script needs that the image lacks.
func (run seedRun) checkScript(check *ProgramCheck, command string, call hookcheck.ScriptCall) []string {
	nodeInImage := run.profile.ImageSpec().RequiresNode
	if problem := run.scriptProblem(call); problem != "" {
		// What the script needs is unknown: it is not the one that runs.
		runsWithNode := call.Interpreter == hookcheck.Node ||
			call.Direct && run.hookScripts.nodeRunsFileThere(call.Path)
		check.NeedsNode = check.NeedsNode || !nodeInImage && runsWithNode
		if run.hookScripts.occupied(call.Path) {
			problem += runsPresentNote
		}
		check.Notes = append(check.Notes, "its script is not copied: "+problem)
		return nil
	}
	check.NeedsNode = check.NeedsNode || !nodeInImage &&
		len(run.hookScripts.needingNode([]transfer.Hook{scriptHook(command, call)})) > 0
	agent := run.hookScripts.agent
	check.Scripts = append(check.Scripts, call.Path)
	check.Notes = append(check.Notes, "copies its script ~/"+agent.ScriptsDir+"/"+call.Path)
	return agent.ScriptNeeds(command, run.hookScripts.load(call.Path).content).Programs
}

// scriptHook is the script call of command as a hook, which needingNode reads.
func scriptHook(command string, call hookcheck.ScriptCall) transfer.Hook {
	//exhaustruct:ignore // needingNode reads the command and its script only
	return transfer.Hook{Command: command, Script: call.Path}
}

// scriptProblem is why the script of call cannot be copied, or "".
func (run seedRun) scriptProblem(call hookcheck.ScriptCall) string {
	if len(run.hookScripts.unreadableConfigs) > 0 {
		return "a config file cannot be read, so it cannot be checked for your secrets"
	}
	return run.hookScripts.check(call)
}

// nodeSettings are the settings of review that are taken over and need node,
// by their index and as a prompt names them.
func nodeSettings(offer SummaryOffer, review transfer.ImportReview) ([]int, []string) {
	var indexes []int
	var named []string
	for index, setting := range review.Settings {
		if offer.Programs[index].NeedsNode && !leftOutOf(review, setting) {
			indexes = append(indexes, index)
			named = append(named, "`"+setting.Name+"`: "+setting.Shown)
		}
	}
	return indexes, named
}
