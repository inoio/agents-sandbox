// Package hookcheck decides statically whether a hook command can run in the
// sandbox. It is conservative: what it cannot follow does not run. It never
// executes anything, and its verdict says nothing about what a command does.
package hookcheck

import (
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const unanalysable = "the command cannot be analysed"

// shellBuiltins are the builtins of the shell that have no program of their
// own, so only a shell can run them.
var shellBuiltins = strings.Fields(`
	: break cd continue exit export local read return set shift unset
`)

// available are the programs of the managed base image that do not run code
// named by their arguments. awk, sed, find, tar, and rsync do, so they are not
// listed.
var available = strings.Fields(`
	[ echo false printf pwd test true
	basename cat column cp curl cut date dig dirname file git grep head jq ls mkdir mv nc notify-send
	openssl pgrep
	pkill ps realpath rg rm sleep sort sponge tail tee touch tr tree uniq uuidgen wc wget yq
`)

// hostDesktop are programs that act on the host's desktop.
var hostDesktop = strings.Fields(`
	afplay open osascript paplay pbcopy pbpaste powershell powershell.exe say terminal-notifier xdg-open
`)

// runsOtherCode are programs whose behaviour lives in a file or an argument the
// check does not read.
var runsOtherCode = strings.Fields(`. awk bash command env eval exec find parallel python python3 rsync sed sh source
	sudo tar xargs zsh`)

// gitReadOnly are the git subcommands that run no alias or configured command.
var gitReadOnly = strings.Fields(`branch diff log ls-files rev-parse show status`)

// branchListing are the arguments with which git branch only lists.
var branchListing = strings.Fields(`--show-current --list --all --remotes -a -r -v -vv`)

const gitProgram = "git"

// codeOptions are the options that make an otherwise listed program run code or
// read its arguments from a file.
var codeOptions = map[string][]string{
	"curl":     {"-K", "--config"},
	gitProgram: {"--ext-diff", "--textconv"},
	"nc":       {"-c", "-e", "--exec", "--sh-exec", "--lua-exec"},
	"rg":       {"--pre", "--hostname-bin"},
	"sort":     {"--compress-program"},
	"wget":     {"-e", "--execute", "--config", "--use-askpass"},
	"yq":       {"--security-enable-system-operator"},
}

// quotableName is a program name a reason may repeat: it reaches a terminal.
var quotableName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,39}$`)

// attachedPath is a short option with its path value written onto it.
var attachedPath = regexp.MustCompile(`^-[A-Za-z0-9]+?([~/]|\.\.?/)`)

// changesLookup matches variables that change which program a name runs.
var changesLookup = regexp.MustCompile(`^(PATH|BASH_ENV|ENV|IFS|LD_.*|GIT_.*)$`)

// hostPath matches an absolute or home path, also behind "=" or "@", or a
// relative one that leaves the directory.
var hostPath = regexp.MustCompile(`(^|[=@:])(~|/)|(^|[=@:/])\.\.?/`)

// sandboxPath matches the absolute paths the sandbox has too.
var sandboxPath = regexp.MustCompile(`^(/dev/(null|stderr|stdout)|(/tmp|/workspace)(/[^.]*(\.[^./][^/]*)*)?)$`)

const (
	outsideReason = "names a file outside the sandbox"
	// OutsideReason is the reason a word that names a file outside the sandbox refuses.
	OutsideReason = outsideReason
)

// Command returns why command cannot run in the sandbox, or "" when every
// program it calls is there or of the node family the offered node block
// provides, none runs further code, and no word names a path of the host. It is
// a filter over the text, not a proof of what runs.
func Command(command string) string {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return unanalysable
	}
	reason := ""
	// Writing below the sandbox home works, so an output redirect may name it.
	written := map[*syntax.Word]bool{}
	syntax.Walk(file, func(node syntax.Node) bool {
		if reason != "" {
			return false // gomutants:disable RETURN_TRUE reason="the next visit returns here before it judges anything"
		}
		switch node := node.(type) {
		case *syntax.FuncDecl, *syntax.CoprocClause:
			reason = unanalysable
		case *syntax.CallExpr:
			reason = call(node.Args)
		case *syntax.Assign:
			if node.Name != nil && changesLookup.MatchString(node.Name.Value) {
				reason = "changes which programs run"
			}
		case *syntax.Redirect:
			if text, _ := literalText(node.Word); node.Op != syntax.RdrIn && strings.HasPrefix(text, "~/") {
				written[node.Word] = true
			}
		case *syntax.Word:
			if !written[node] && outside(node) {
				reason = outsideReason
			}
		}
		return true
	})
	return reason
}

// NamesHostPath reports whether a word of command names a file outside the
// sandbox. A command that does not parse names none.
func NamesHostPath(command string) bool {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return false
	}
	found := false
	syntax.Walk(file, func(node syntax.Node) bool {
		if word, ok := node.(*syntax.Word); ok {
			found = found || outside(word)
		}
		return true
	})
	return found
}

// Exec is Command for the exec form of a handler, where no shell reads the
// program or its arguments.
func Exec(program string, arguments []string) string {
	quoted, ok := ExecText(program, arguments)
	if !ok {
		return unanalysable
	}
	return Command(quoted)
}

// ExecText renders an argv command as a shell command line whose words a shell
// reads literally, for the text checks. ok is false when a word cannot be quoted.
func ExecText(program string, arguments []string) (string, bool) {
	var quoted []string
	for _, word := range append([]string{program}, arguments...) {
		quotedWord, err := syntax.Quote(word, syntax.LangBash)
		if err != nil {
			return "", false
		}
		quoted = append(quoted, quotedWord)
	}
	return strings.Join(quoted, " "), true
}

// nodeBlockCommands are the programs a shell finds once the offered node block
// is in the image. It installs no nodejs.
var nodeBlockCommands = []string{Node, "npm", "npx"}

// CallsNodeProgram reports whether command calls a program of the node family,
// which the managed base image lacks and the offered node block provides. A
// command that does not parse calls none.
func CallsNodeProgram(command string) bool {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return false
	}
	found := false
	syntax.Walk(file, func(node syntax.Node) bool {
		// An assignment alone is a call with no words.
		if call, ok := node.(*syntax.CallExpr); ok && len(call.Args) > 0 {
			name, literal := literalText(call.Args[0])
			found = found || literal && slices.Contains(nodeBlockCommands, name)
		}
		return true
	})
	return found
}

func call(words []*syntax.Word) string {
	// An assignment alone calls nothing.
	if len(words) == 0 {
		return ""
	}
	name, literal := literalText(words[0])
	called := name
	if !quotableName.MatchString(name) {
		called = "a program"
	}
	switch {
	case !literal:
		return "the command name is computed"
	case strings.Contains(name, "/"):
		return "runs a file the sandbox does not have"
	case slices.Contains(hostDesktop, name):
		return called + " drives the host desktop"
	case slices.Contains(runsOtherCode, name):
		return called + " runs other code"
	case !slices.Contains(available, name) && !slices.Contains(shellBuiltins, name) &&
		!slices.Contains(nodeBlockCommands, name):
		return called + " is not in the sandbox image"
	}
	return arguments(name, words[1:])
}

func arguments(name string, words []*syntax.Word) string {
	if name == gitProgram {
		if len(words) == 0 {
			return ""
		}
		subcommand, _ := literalText(words[0])
		if !slices.Contains(gitReadOnly, subcommand) || subcommand == "branch" && !onlyListing(words[1:]) {
			return "git may run other code or change the repository with these arguments"
		}
	}
	for _, word := range words {
		text, _ := literalText(word)
		given, _, _ := strings.Cut(text, "=")
		for _, option := range codeOptions[name] {
			if spells(given, option) {
				return name + " " + option + " runs other code"
			}
		}
	}
	return ""
}

// spells reports whether given may be read as option: a long option by any
// abbreviation of it, a short one anywhere in a bundle.
func spells(given, option string) bool {
	if strings.HasPrefix(option, "--") {
		return len(given) > len("--") && strings.HasPrefix(option, given)
	}
	return strings.HasPrefix(given, "-") && !strings.HasPrefix(given, "--") && strings.Contains(given, option[1:])
}

func onlyListing(words []*syntax.Word) bool {
	return !slices.ContainsFunc(words, func(word *syntax.Word) bool {
		text, literal := literalText(word)
		return !literal || !slices.Contains(branchListing, text)
	})
}

// literalText is the text of a word made of literals and quotes only.
func literalText(word *syntax.Word) (string, bool) {
	var text strings.Builder
	literal := true
	syntax.Walk(word, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.Lit:
			text.WriteString(node.Value)
		case *syntax.SglQuoted:
			text.WriteString(node.Value)
		case *syntax.ParamExp, *syntax.CmdSubst, *syntax.ArithmExp, *syntax.ProcSubst, *syntax.ExtGlob:
			literal = false
			return false
		}
		return true
	})
	return text.String(), literal
}

// outside reports whether a word names a path of the host: the home or project
// directory, or a path outside the workspace and /tmp.
func outside(word *syntax.Word) bool {
	found := false
	syntax.Walk(word, func(node syntax.Node) bool {
		if parameter, ok := node.(*syntax.ParamExp); ok {
			found = found || parameter.Param.Value == "HOME" || parameter.Param.Value == "CLAUDE_PROJECT_DIR"
		}
		return true
	})
	// Backslashes only quote here, so they cannot hide a path.
	text, _ := literalText(word)
	text = strings.ReplaceAll(text, `\`, "")
	if option := attachedPath.FindStringSubmatchIndex(text); option != nil {
		text = text[option[2]:]
	}
	if sandboxPath.MatchString(text) {
		return found
	}
	return found || strings.Contains(text, ".claude/") || hostPath.MatchString(text) && !strings.Contains(text, "://")
}
