package hookcheck

import "testing"

func TestScriptRecognisesACallOfAUserHookScript(t *testing.T) {
	for command, want := range map[string]ScriptCall{
		"~/.claude/hooks/format.sh":            {Path: "format.sh", Direct: true},
		"$HOME/.claude/hooks/format.sh":        {Path: "format.sh", Direct: true},
		"${HOME}/.claude/hooks/sub/x.sh":       {Path: "sub/x.sh", Direct: true},
		`"$HOME"/.claude/hooks/format.sh`:      {Path: "format.sh", Direct: true},
		`"$HOME/.claude/hooks/format.sh"`:      {Path: "format.sh", Direct: true},
		"bash ~/.claude/hooks/format.sh":       {Path: "format.sh", Direct: false},
		"sh ~/.claude/hooks/format.sh --all x": {Path: "format.sh", Direct: false},
	} {
		got, ok := Script(command)

		if !ok || got != want {
			t.Errorf("Script(%q) = %+v, %v; want %+v", command, got, ok, want)
		}
	}
}

func TestScriptRefusesEveryOtherShape(t *testing.T) {
	for _, command := range []string{
		"", "echo hi", "bash", "python3 ~/.claude/hooks/x.py", "bash -c ~/.claude/hooks/x.sh",
		"~/.claude/x.sh", "~/bin/x.sh", "/home/u/.claude/hooks/x.sh", "~/.claude/hooks/", "~/.claude/hooks",
		"~/.claude/hooks/../settings.json", "~/.claude/hooks/./x.sh", `"$HOME/.claude/hooks/a b.sh"`,
		`"~/.claude/hooks/x.sh"`, `'$HOME/.claude/hooks/x.sh'`, "~/.claude/hooks/*.sh", "${HOME:-/x}/.claude/hooks/x.sh",
		"$OTHER/.claude/hooks/x.sh", "~/.claude/hooks/x.sh | cat", "~/.claude/hooks/x.sh; rm x",
		"~/.claude/hooks/x.sh > out", "A=1 ~/.claude/hooks/x.sh", "~/.claude/hooks/x.sh &", "! ~/.claude/hooks/x.sh",
		"~/.claude/hooks/x.sh $FILE", `~/.claude/hooks/x.sh "`, "~/.claude/hooks/x$(id).sh",
		"~/.claude/hooks/x'.sh'", "${!HOME}/.claude/hooks/x.sh", "${#HOME}/.claude/hooks/x.sh",
		"${HOME[0]}/.claude/hooks/x.sh", "${HOME:1}/.claude/hooks/x.sh", "${HOME/a/b}/.claude/hooks/x.sh",
		"bash$X ~/.claude/hooks/x.sh", `~/.claude/hooks/x.sh; "`, "~/.claude/hooks/.", "~/.claude/hooks/x.sh $(cat y)", "~/.claude/hooks/x.sh /etc/passwd", "(",
	} {
		if call, ok := Script(command); ok {
			t.Errorf("Script(%q) = %+v, want none", command, call)
		}
	}
}
