package hookcheck

import (
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// interpreters are those a hook may name before its script. The managed base
// image has all but Node.
var interpreters = []string{"bash", Node, python, "sh"}

// Node is the interpreter the managed base image lacks.
const Node = "node"

const python = "python3"

// scriptName is a path below an agent's ScriptsDir that needs no quoting.
var scriptName = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// ScriptCall is a command that runs one script below an agent's ScriptsDir: Path is
// relative to it, Direct is whether the command executes the file itself, and
// Interpreter the program it names to run it otherwise.
type ScriptCall struct {
	Path        string
	Direct      bool
	Interpreter string
}

// Shell reports whether the script with content is a shell script, rather than
// one that python3 or node runs, by name or by shebang.
func (call ScriptCall) Shell(content []byte) bool {
	runner := call.Interpreter
	if call.Direct {
		runner, _, _ = strings.Cut(string(content), "\n")
	}
	return !strings.Contains(runner, python) && !strings.Contains(runner, Node)
}

// Script reads command as the plain call of a script below the agent's
// ScriptsDir in the home, optionally through an interpreter, with arguments that name nothing of the
// host. It says nothing about what the script does.
func (agent Agent) Script(command string) (ScriptCall, bool) {
	none := ScriptCall{Path: "", Direct: false, Interpreter: ""}
	words, plain := plainCall(command)
	if !plain {
		// gomutants:disable-next-line RETURN_ZERO reason="the refused call is the zero value; exhaustruct requires spelling it out"
		return none, false
	}
	direct, interpreter := true, ""
	if name, literal := literalText(words[0]); literal && slices.Contains(interpreters, name) {
		words, direct, interpreter = words[1:], false, name
	}
	if len(words) == 0 {
		// gomutants:disable-next-line RETURN_ZERO reason="the refused call is the zero value; exhaustruct requires spelling it out"
		return none, false
	}
	script, ok := agent.homeScript(words[0])
	if !ok || slices.ContainsFunc(words[1:], func(word *syntax.Word) bool {
		_, literal := literalText(word)
		return !literal || outside(word)
	}) {
		// gomutants:disable-next-line RETURN_ZERO reason="the refused call is the zero value; exhaustruct requires spelling it out"
		return none, false
	}
	return ScriptCall{Path: script, Direct: direct, Interpreter: interpreter}, true
}

// FromHome returns command with the script it calls spelled from $HOME, when it
// names one below the agent's ScriptsDir by its absolute path in hostHome.
func (agent Agent) FromHome(command, hostHome string) string {
	words, _ := plainCall(command)
	if len(words) == 0 {
		return command
	}
	name, literal := literalText(words[0])
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY,INTEGER_DECREMENT reason="an interpreter alone names no script, so skipping it or not returns the command"
	if slices.Contains(interpreters, name) && len(words) > 1 {
		words = words[1:]
		name, literal = literalText(words[0])
	}
	script, below := strings.CutPrefix(name, path.Join(hostHome, agent.ScriptsDir)+"/")
	if !literal || !below || !isScriptName(script) {
		return command
	}
	return command[:words[0].Pos().Offset()] + `"$HOME/` + agent.ScriptsDir + "/" + script + `"` +
		command[words[0].End().Offset():]
}

// plainCall returns the words of a command that is one call and nothing else.
func plainCall(command string) ([]*syntax.Word, bool) {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) != 1 {
		return nil, false
	}
	statement := file.Stmts[0]
	call, isCall := statement.Cmd.(*syntax.CallExpr)
	if !isCall || statement.Negated || statement.Background || len(statement.Redirs) > 0 || len(call.Assigns) > 0 {
		return nil, false
	}
	return call.Args, true
}

// homeScript reads word as a path below ScriptsDir, spelled from "~" or $HOME.
func (agent Agent) homeScript(word *syntax.Word) (string, bool) {
	parts := word.Parts
	quoted := false
	var text strings.Builder
	for index := 0; index < len(parts); index++ {
		switch part := parts[index].(type) {
		case *syntax.DblQuoted:
			parts = slices.Concat(parts[:index], part.Parts, parts[index+1:])
			quoted = true
			index--
		case *syntax.ParamExp:
			if !isHome(part) {
				return "", false
			}
			text.WriteString("$HOME")
		case *syntax.Lit:
			// A quoted "~" is not expanded.
			if quoted && strings.HasPrefix(part.Value, "~") {
				return "", false
			}
			text.WriteString(part.Value)
		default:
			return "", false
		}
	}
	spelled := text.String()
	for _, home := range []string{"~/", "$HOME/"} {
		if rest, found := strings.CutPrefix(spelled, home+agent.ScriptsDir+"/"); found {
			return rest, isScriptName(rest)
		}
	}
	return "", false
}

func isScriptName(name string) bool {
	return scriptName.MatchString(name) && filepath.IsLocal(name) && path.Clean(name) == name && name != "."
}

// isHome reports whether expansion is $HOME or ${HOME} without any operator.
func isHome(expansion *syntax.ParamExp) bool {
	return expansion.Param.Value == "HOME" && !expansion.Excl && !expansion.Length &&
		expansion.Index == nil && expansion.Slice == nil && expansion.Repl == nil && expansion.Exp == nil
}
