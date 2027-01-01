package hookcheck

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// nodeCommands are the programs of the node family a harness starts without a
// shell. The managed base image lacks node, so the import offers node for them.
var nodeCommands = []string{Node, "nodejs", "npm", "npx"}

var (
	homePathMarker = regexp.MustCompile(`(^|[=@:])~`)
	absPathMarker  = regexp.MustCompile(`(^|[=@:])/`)
)

// ExecCommand is Exec for a command a harness starts without a shell, extended
// by the node family: an argv0 among node, nodejs, npm, or npx is runnable and
// needs node, after the host-path check refuses an argument naming a file
// outside the sandbox. An empty argv names no runnable command.
func ExecCommand(program string, arguments []string) (string, bool) {
	if program == "" {
		return unanalysable, false
	}
	if slices.ContainsFunc(append([]string{program}, arguments...), argvOutside) {
		return outsideReason, false
	}
	if slices.Contains(nodeCommands, program) {
		return "", true
	}
	return programCall(program, arguments), false
}

// argvOutside reports whether a word of an argv command names a file outside
// the sandbox: an absolute path outside /workspace and /tmp, home expansion, a
// .claude path, or any parent-directory segment. A relative word stays under
// the workspace after normalization. A URL word is subject to the same checks;
// its scheme's slash is not an absolute path.
func argvOutside(word string) bool {
	if word == "" {
		return false
	}
	if strings.Contains(word, "$HOME") || strings.Contains(word, "${HOME}") {
		return true
	}
	text := word
	if option := attachedPath.FindStringSubmatchIndex(text); option != nil {
		text = text[option[2]:]
	}
	if strings.Contains(text, ".claude/") {
		return true
	}
	if slices.Contains(strings.Split(text, "/"), "..") {
		return true
	}
	if strings.HasPrefix(text, "~") || homePathMarker.MatchString(text) {
		return true
	}
	urlWord := strings.Contains(text, "://")
	checked := text
	if urlWord {
		checked = strings.ReplaceAll(text, "://", ":")
	}
	if strings.HasPrefix(checked, "/") {
		return !sandboxAbsolute(checked)
	}
	if _, value, ok := strings.Cut(checked, "="); ok && strings.HasPrefix(value, "/") {
		return !sandboxAbsolute(value)
	}
	if absPathMarker.MatchString(checked) {
		return true
	}
	if urlWord {
		return false
	}
	cleaned := path.Clean("/workspace/" + text)
	return cleaned != "/workspace" && !strings.HasPrefix(cleaned, "/workspace/")
}

// sandboxAbsolute reports whether an absolute path names the sandbox's own
// workspace or temporary directory, or a null or standard stream device.
func sandboxAbsolute(text string) bool {
	if slices.Contains([]string{"/dev/null", "/dev/stderr", "/dev/stdout", "/tmp", "/workspace"}, text) {
		return true
	}
	return strings.HasPrefix(text, "/tmp/") || strings.HasPrefix(text, "/workspace/")
}

func programCall(program string, arguments []string) string {
	called := program
	if !quotableName.MatchString(program) {
		called = "a program"
	}
	switch {
	case strings.Contains(program, "/"):
		return "runs a file the sandbox does not have"
	case slices.Contains(hostDesktop, program):
		return called + " drives the host desktop"
	case slices.Contains(runsOtherCode, program):
		return called + " runs other code"
	case !slices.Contains(available, program):
		return called + " is not in the sandbox image"
	}
	return argumentsText(program, arguments)
}

func argumentsText(name string, arguments []string) string {
	if name == gitProgram {
		if len(arguments) == 0 {
			return ""
		}
		subcommand := arguments[0]
		if !slices.Contains(gitReadOnly, subcommand) ||
			subcommand == "branch" && !onlyListingText(arguments[1:]) {
			return "git may run other code or change the repository with these arguments"
		}
	}
	for _, argument := range arguments {
		given, _, _ := strings.Cut(argument, "=")
		for _, option := range codeOptions[name] {
			if spells(given, option) {
				return name + " " + option + " runs other code"
			}
		}
	}
	return ""
}

func onlyListingText(arguments []string) bool {
	return !slices.ContainsFunc(arguments, func(argument string) bool {
		return !slices.Contains(branchListing, argument)
	})
}
