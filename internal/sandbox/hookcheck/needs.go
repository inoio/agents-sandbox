package hookcheck

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Needs is what a hook uses that the sandbox may not have, by name. Both lists
// are sorted. An empty one is not a promise: only literal, common forms are read.
type Needs struct {
	Variables []string
	Programs  []string
}

// absentPrograms are tools hooks commonly call that the managed base image
// lacks. A list of the absent ones, so an unknown name is never reported.
var absentPrograms = strings.Fields(`
	afplay aplay aws az bat bc biome black brew bun bundle cargo clang clang-format cmake code composer corepack
	dc deno doas dotnet dunstify elixir emacs entr envsubst eslint fd ffmpeg fish flake8 fzf g++ gcc gcloud gdate
	gem gh glab go gofmt goimports golangci-lint gradle greadlink gsed helm hub inotifywait isort java javac just
	kubectl make mix mvn mypy mysql nano node nodejs npm npx nvim osascript paplay pbcopy pbpaste php pipx pnpm
	podman poetry prettier psql pwsh pylint pyright pytest python redis-cli rubocop ruby ruff rustc rustfmt say
	scp screen shellcheck shfmt sox sqlite3 ssh sudo swift task terminal-notifier terraform tmux tsc uv uvx vim
	xdotool yarn zsh
`)

// sandboxVariables are those the sandbox or its shell sets for a hook.
var sandboxVariables = strings.Fields(`
	HOME PATH PWD OLDPWD USER LOGNAME SHELL TERM HOSTNAME LANG TZ
	GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL
	BASH BASHOPTS BASHPID BASH_COMMAND BASH_REMATCH BASH_SOURCE BASH_SUBSHELL BASH_VERSINFO BASH_VERSION COLUMNS COPROC
	DIRSTACK EPOCHREALTIME EPOCHSECONDS EUID FUNCNAME GROUPS HOSTTYPE IFS LINENO LINES MACHTYPE MAPFILE OPTARG OPTIND
	OSTYPE PIPESTATUS PPID RANDOM REPLY SECONDS SHELLOPTS SHLVL SRANDOM UID _
`)

// localePrefix begins the names of further variables of that kind.
const localePrefix = "LC_"

var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// CommandNeeds reads the variables of a hook's shell command. Its programs are
// left to Command, which refuses a command that calls a missing one.
func (agent Agent) CommandNeeds(command string) Needs {
	needs := agent.shellNeeds(command)
	needs.Programs = nil
	return needs
}

// Programs are the programs command calls that the managed base image lacks.
// Only literal, common forms are read, so an empty result is not a promise.
func (agent Agent) Programs(command string) []string {
	return agent.shellNeeds(command).Programs
}

// ScriptNeeds reads content, the script that command calls. It reads shell
// scripts only.
func (agent Agent) ScriptNeeds(command string, content []byte) Needs {
	if call, _ := agent.Script(command); !call.Shell(content) {
		// gomutants:disable-next-line RETURN_ZERO reason="no needs is the zero value; exhaustruct requires spelling it out"
		return Needs{Variables: nil, Programs: nil}
	}
	return agent.shellNeeds(string(content))
}

// missingVariables are those read that nothing is known to set.
func (agent Agent) missingVariables(read, assigned map[string]bool) []string {
	var missing []string
	for _, name := range slices.Sorted(maps.Keys(read)) {
		if !assigned[name] && !slices.Contains(sandboxVariables, name) && !strings.HasPrefix(name, localePrefix) &&
			!agent.sets(name) {
			missing = append(missing, name)
		}
	}
	return missing
}

// sets reports whether the agent sets the variable for its hooks.
func (agent Agent) sets(name string) bool {
	return slices.Contains(agent.variables, name) || slices.ContainsFunc(agent.prefixes,
		func(prefix string) bool { return strings.HasPrefix(name, prefix) })
}

// shellUse is what a shell program reads, sets, calls, and defines.
type shellUse struct {
	read, assigned, called, own map[string]bool
	// sources reports that a sourced file or evaluated text may set and define
	// anything.
	sources bool
}

func (agent Agent) shellNeeds(text string) Needs {
	none := Needs{Variables: nil, Programs: nil}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(text), "")
	// gomutants:disable-next-line BRANCH_IF reason="a failed parse yields nothing to read either way"
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="none is the zero value; exhaustruct requires spelling it out"
		return none
	}
	use := shellUse{
		read: map[string]bool{}, assigned: map[string]bool{}, called: map[string]bool{}, own: map[string]bool{},
		sources: false,
	}
	syntax.Walk(file, use.visit)
	if use.sources {
		// gomutants:disable-next-line RETURN_ZERO reason="none is the zero value; exhaustruct requires spelling it out"
		return none
	}
	needs := Needs{Variables: agent.missingVariables(use.read, use.assigned), Programs: nil}
	// A changed PATH may hold anything.
	if use.assigned["PATH"] {
		return needs
	}
	for _, name := range slices.Sorted(maps.Keys(use.called)) {
		if !use.own[name] && slices.Contains(absentPrograms, name) {
			needs.Programs = append(needs.Programs, name)
		}
	}
	return needs
}

// assignments are the arithmetic operators that set their left side.
var assignments = []syntax.BinAritOperator{
	syntax.Assgn, syntax.AddAssgn, syntax.SubAssgn, syntax.MulAssgn, syntax.QuoAssgn, syntax.RemAssgn,
	syntax.AndAssgn, syntax.OrAssgn, syntax.XorAssgn, syntax.ShlAssgn, syntax.ShrAssgn,
}

func (use *shellUse) visit(node syntax.Node) bool {
	switch node := node.(type) {
	case *syntax.ParamExp:
		use.expansion(node)
	case *syntax.DeclClause:
		for _, assignment := range node.Args {
			// "export NAME" sets nothing.
			if assignment.Name != nil && (!assignment.Naked || node.Variant.Value != "export") {
				use.assigned[assignment.Name.Value] = true
			}
		}
	case *syntax.CallExpr:
		for _, assignment := range node.Assigns {
			use.assigned[assignment.Name.Value] = true
		}
		use.call(node.Args)
	case *syntax.CoprocClause:
		if node.Name != nil {
			use.assigned[node.Name.Lit()] = true
		}
	case *syntax.WordIter:
		use.assigned[node.Name.Value] = true
	case *syntax.BinaryArithm:
		if slices.Contains(assignments, node.Op) {
			use.arithmetic(node.X)
		}
	case *syntax.UnaryArithm:
		if node.Op == syntax.Inc || node.Op == syntax.Dec {
			use.arithmetic(node.X)
		}
	case *syntax.FuncDecl:
		use.own[node.Name.Value] = true
	}
	return true
}

// The operators that cover an unset variable, without and with setting it.
var (
	defaults = []syntax.ParExpOperator{
		syntax.DefaultUnset, syntax.DefaultUnsetOrNull, syntax.AlternateUnset, syntax.AlternateUnsetOrNull,
	}
	assigningDefaults = []syntax.ParExpOperator{syntax.AssignUnset, syntax.AssignUnsetOrNull}
)

// expansion records a read, unless the expansion itself covers an unset
// variable or does not name one.
func (use *shellUse) expansion(expansion *syntax.ParamExp) {
	name := expansion.Param.Value
	if expansion.Excl || !variableName.MatchString(name) {
		return
	}
	if operation := expansion.Exp; operation != nil {
		if slices.Contains(assigningDefaults, operation.Op) {
			use.assigned[name] = true
			return
		}
		if slices.Contains(defaults, operation.Op) {
			return
		}
	}
	use.read[name] = true
}

func (use *shellUse) arithmetic(expression syntax.ArithmExpr) {
	if word, ok := expression.(*syntax.Word); ok {
		use.assigned[word.Lit()] = true
	}
}

// wrappers run the program named by their first argument that is no option.
var wrappers = []string{"command", "exec", "nohup", "xargs"}

// wordTexts are the texts of words, empty for one that is not wholly literal:
// part of a name is no name.
func wordTexts(words []*syntax.Word) []string {
	texts := make([]string, len(words))
	for index, word := range words {
		if text, literal := literalText(word); literal {
			texts[index] = text
		}
	}
	return texts
}

func (use *shellUse) call(words []*syntax.Word) {
	texts := wordTexts(words)
	if len(texts) == 0 {
		return
	}
	name, arguments := texts[0], texts[1:]
	switch name {
	case ".", "source", "eval":
		use.sources = true
	case "read", "mapfile", "readarray", "getopts":
		for _, argument := range arguments {
			use.assigned[argument] = true
		}
	case "printf":
		if len(arguments) > 1 && arguments[0] == "-v" {
			use.assigned[arguments[1]] = true
		}
	}
	// "command -v" only looks a program up. What the script calls after it
	// counts, since nothing tells that the lookup guards the call.
	// gomutants:disable-next-line INTEGER_INCREMENT reason="an option alone names no program either way"
	if name == "command" && len(arguments) > 0 && (arguments[0] == "-v" || arguments[0] == "-V") {
		return
	}
	for slices.Contains(wrappers, name) {
		next := slices.IndexFunc(arguments, func(argument string) bool { return !strings.HasPrefix(argument, "-") })
		if next < 0 {
			break
		}
		name, arguments = arguments[next], arguments[next+1:]
	}
	use.called[name] = true
}
