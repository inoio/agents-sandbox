package hookcheck

import "testing"

func TestScriptRecognisesACallOfAUserHookScript(t *testing.T) {
	for command, want := range map[string]ScriptCall{
		"~/.claude/hooks/format.sh":            {Path: "format.sh", Direct: true},
		"$HOME/.claude/hooks/format.sh":        {Path: "format.sh", Direct: true},
		"${HOME}/.claude/hooks/sub/x.sh":       {Path: "sub/x.sh", Direct: true},
		`"$HOME"/.claude/hooks/format.sh`:      {Path: "format.sh", Direct: true},
		`"$HOME/.claude/hooks/format.sh"`:      {Path: "format.sh", Direct: true},
		"bash ~/.claude/hooks/format.sh":       {Path: "format.sh", Interpreter: "bash"},
		"python3 ~/.claude/hooks/format.py":    {Path: "format.py", Interpreter: "python3"},
		"node ~/.claude/hooks/format.js":       {Path: "format.js", Interpreter: "node"},
		"sh ~/.claude/hooks/format.sh --all x": {Path: "format.sh", Interpreter: "sh"},
	} {
		got, ok := Script(command)

		if !ok || got != want {
			t.Errorf("Script(%q) = %+v, %v; want %+v", command, got, ok, want)
		}
	}
}

func TestScriptRefusesEveryOtherShape(t *testing.T) {
	for _, command := range []string{
		"", "echo hi", "bash", "python ~/.claude/hooks/x.py", "npx ~/.claude/hooks/x.js", "node -e ~/.claude/hooks/x.js", "python3 -c ~/.claude/hooks/x.py", "bash -c ~/.claude/hooks/x.sh",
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

func TestScriptCallTellsShellScriptsApart(t *testing.T) {
	const python, node = "#!/usr/bin/env python3\n", "#!/usr/bin/node\n"
	for _, test := range []struct {
		call    ScriptCall
		content string
		want    bool
	}{
		{ScriptCall{Interpreter: "sh"}, python, true},
		{ScriptCall{Interpreter: "bash"}, node, true},
		{ScriptCall{Interpreter: "python3"}, "#!/bin/sh\n", false},
		{ScriptCall{Interpreter: "node"}, "#!/bin/sh\n", false},
		{ScriptCall{Direct: true}, "#!/bin/bash\n# python3 and node\n", true},
		{ScriptCall{Direct: true}, python, false},
		{ScriptCall{Direct: true}, node, false},
	} {
		if got := test.call.Shell([]byte(test.content)); got != test.want {
			t.Errorf("%+v.Shell(%q) = %v, want %v", test.call, test.content, got, test.want)
		}
	}
}

func TestCodexScriptsLieInItsOwnDirectory(t *testing.T) {
	t.Parallel()
	if call, ok := Codex.Script(
		"sh ~/.codex/hooks/x.sh",
	); !ok ||
		call != (ScriptCall{Path: "x.sh", Interpreter: "sh"}) {
		t.Errorf("Script = %+v, %v; want x.sh", call, ok)
	}
	if call, ok := Codex.Script("~/.claude/hooks/x.sh"); ok {
		t.Errorf("Script = %+v, want none of another agent's", call)
	}
}

func TestFromHomeSpellsOnlyTheScriptFromHome(t *testing.T) {
	t.Parallel()
	for command, want := range map[string]string{
		"/home/u/.codex/hooks/x.sh":                        `"$HOME/.codex/hooks/x.sh"`,
		"sh /home/u/.codex/hooks/x.sh":                     `sh "$HOME/.codex/hooks/x.sh"`,
		"'/home/u/.codex/hooks/sub/x.sh' --all":            `"$HOME/.codex/hooks/sub/x.sh" --all`,
		`"/home/u/.codex/hooks/x.sh"`:                      `"$HOME/.codex/hooks/x.sh"`,
		"python3 '/home/u/.codex/hooks/x.py' a":            `python3 "$HOME/.codex/hooks/x.py" a`,
		"sh /home/u/.codex/hooks/a /home/u/.codex/hooks/b": `sh "$HOME/.codex/hooks/a" /home/u/.codex/hooks/b`,
	} {
		if got := Codex.FromHome(command, "/home/u"); got != want {
			t.Errorf("FromHome(%q) = %q, want %q", command, got, want)
		}
	}
	for _, command := range []string{
		"", "(", "sh", "echo /home/u/.codex/hooks/x.sh", "~/.codex/hooks/x.sh", "/home/v/.codex/hooks/x.sh",
		"/home/u/.claude/hooks/x.sh", "/home/u/.codex/hooks/../x.sh", "'/home/u/.codex/hooks/a b.sh'",
		"/home/u/.codex/hooks/$X", "/home/u/.codex/hooks/x$X.sh", "/home/u/.codex/hooks/x.sh | cat", "/home/u/.codex/hooks/",
	} {
		if got := Codex.FromHome(command, "/home/u"); got != command {
			t.Errorf("FromHome(%q) = %q, want it unchanged", command, got)
		}
	}
}
