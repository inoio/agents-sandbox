package hookcheck_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
)

func TestCommandNeedsTheHostVariablesItReads(t *testing.T) {
	t.Parallel()
	for command, variables := range map[string][]string{
		`curl -H "Authorization: Bearer $TOKEN" "${API_URL}/x"`: {"API_URL", "TOKEN"},
		`echo "$B $A $B"`:                  {"A", "B"},
		`echo "${REQUIRED:?missing}"`:      {"REQUIRED"},
		`echo "${PREFIXED#v}" "${#SIZED}"`: {"PREFIXED", "SIZED"},
		`cat <<EOF
$IN_HEREDOC
EOF`: {"IN_HEREDOC"},
		`export KEPT; echo $KEPT`:                {"KEPT"},
		`(( !flag )); echo $flag`:                {"flag"},
		`printf x VALUE; printf -v; echo $VALUE`: {"VALUE"},
		`export "$DYNAMIC"`:                      {"DYNAMIC"},
		`declare "$OPTIONS"`:                     {"OPTIONS"},
	} {
		needs := hookcheck.CommandNeeds(command)
		require.Equal(t, variables, needs.Variables, command)
		require.Empty(t, needs.Programs, command)
	}
}

func TestCommandNeedsNoVariableItProvidesItself(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		`f=$(jq -r .x); echo "$f"`,
		`export A=1; local B; declare C; readonly D=1; echo $A $B $C $D`,
		`for item in a b; do echo "$item"; done`,
		`select choice in a b; do echo "$choice"; done`,
		`jq . | while read -r first second; do echo $first $second; done`,
		`mapfile -t lines; readarray others; echo $lines $others`,
		`getopts ab option; echo $option`,
		`printf -v built %s x; echo $built`,
		`(( count = 1 )); (( total += 2 )); (( seen++ )); (( left-- )); echo $count $total $seen $left`,
		`printf -v bare; echo $bare`,
		`echo "${OPTIONAL:-x}" "${OTHER-y}" "${ALTERNATE:+z}" "${SET+z}"`,
		`: "${LATER:=x}"; echo "$LATER"`,
		`: "${SOON=x}"; echo "$SOON"`,
		`echo $1 $@ $# $? $$ $! $0 $- ${10} "${!INDIRECT}"`,
		`echo $HOME $PATH $PWD $OLDPWD $USER $LOGNAME $SHELL $TERM $HOSTNAME $LANG $LC_ALL $TZ "$_"`,
		`echo $RANDOM $SECONDS $LINENO $BASH_SOURCE $BASH_REMATCH $UID $EUID $PPID $REPLY $IFS $OSTYPE`,
		`echo $CLAUDE_PROJECT_DIR $CLAUDE_PLUGIN_ROOT $CLAUDE_PLUGIN_DATA $CLAUDE_PLUGIN_OPTION_URL`,
		`echo $CLAUDE_EFFORT $CLAUDE_CODE_REMOTE $CLAUDE_CODE_BRIDGE_SESSION_ID $CLAUDE_ENV_FILE $CLAUDECODE`,
		`echo $GIT_AUTHOR_NAME $GIT_AUTHOR_EMAIL $GIT_COMMITTER_NAME $GIT_COMMITTER_EMAIL`,
		`echo '$QUOTED'`,
		`source ./.env; echo "$FROM_FILE"`,
		`. ./.env; echo "$FROM_FILE"`,
		`eval "$(jq -r '@sh "CMD=\(.tool_input.command)"')"; echo "$CMD"`,
		`mapfile -t < f; echo ${MAPFILE[0]}`,
		`coproc cat; echo ${COPROC[0]}`,
		`coproc WORKER { cat; }; echo ${WORKER[0]}`,
		`echo 'unterminated $X`,
		`echo $BASHOPTS`,
		``,
	} {
		require.Empty(t, hookcheck.CommandNeeds(command).Variables, command)
	}
}

func TestShellScriptNeedsProgramsTheImageLacks(t *testing.T) {
	t.Parallel()
	const command = `~/.claude/hooks/x.sh`
	for script, programs := range map[string][]string{
		"prettier --write x\nterraform fmt\nprettier -c": {"prettier", "terraform"},
		`out=$(go list ./...) && ssh host true | zsh`:    {"go", "ssh", "zsh"},
		`exec prettier x`:                  {"prettier"},
		`nohup -- ffmpeg -i a b &`:         {"ffmpeg"},
		`command; exec nohup ffmpeg -i x`:  {"ffmpeg"},
		`export PATH=x; echo $Y; prettier`: nil,
		`exec -c; prettier x`:              {"prettier"},
		`command cargo fmt`:                {"cargo"},
		`jq -r .x | xargs -r rustfmt`:      {"rustfmt"},
		`sudo apt-get update`:              {"sudo"},
		`echo x; awk 1 f; sed s/a/b/ f; find .; bash -c true; python3 -V; pip -V; perl -v; notify-send a`: nil,
		`/usr/local/bin/prettier; ./prettier; "$TOOL" x; docker ps; my-own-tool; "go" version`:            {"go"},
		`prettier() { :; }; prettier x`:                       nil,
		`command -v prettier && prettier x`:                   {"prettier"},
		`command -V gh >/dev/null; gh pr list`:                {"gh"},
		`command -v gh >/dev/null || exit 0`:                  nil,
		`command -V gh >/dev/null || exit 0`:                  nil,
		`cargo -v build; gh -V`:                               {"cargo", "gh"},
		`if which ruff >/dev/null; then ruff check; fi`:       {"ruff"},
		`type -p black && black .; hash mypy && mypy`:         {"black", "mypy"},
		`source ~/.nvm/nvm.sh; npx x`:                         nil,
		`export PATH="$HOME/go/bin:$PATH"; goimports -w x.go`: nil,
		`echo 'unterminated`:                                  nil,
		`npm$SUFFIX x; "$DIR"npm; exec go$V; sudo$(x)`:        nil,
	} {
		require.Equal(t, programs, hookcheck.ScriptNeeds(command, []byte(script)).Programs, script)
	}
}

func TestOnlyShellScriptsAreReadForNeeds(t *testing.T) {
	t.Parallel()
	const script = "prettier \"$TOKEN\"\n"
	shell := hookcheck.Needs{Variables: []string{"TOKEN"}, Programs: []string{"prettier"}}
	for command, test := range map[string]struct {
		content string
		needs   hookcheck.Needs
	}{
		`sh ~/.claude/hooks/x`:      {script, shell},
		`~/.claude/hooks/x a`:       {"#!/bin/bash\n" + script, shell},
		`python3 ~/.claude/hooks/x`: {script, hookcheck.Needs{}},
		`node ~/.claude/hooks/x`:    {script, hookcheck.Needs{}},
		`"$HOME"/.claude/hooks/x`:   {"#!/usr/bin/env python3\n" + script, hookcheck.Needs{}},
	} {
		require.Equal(t, test.needs, hookcheck.ScriptNeeds(command, []byte(test.content)), command)
	}
}

func TestScriptThatChangesThePathStillNeedsItsVariables(t *testing.T) {
	t.Parallel()
	needs := hookcheck.ScriptNeeds(`~/.claude/hooks/x.sh`, []byte(`PATH=$PATH:x; prettier "$TOKEN"`))

	require.Equal(t, hookcheck.Needs{Variables: []string{"TOKEN"}}, needs)
}

func TestCodexSetsNoVariableOfClaudeCode(t *testing.T) {
	t.Parallel()
	const command = `echo $CLAUDE_EFFORT $CLAUDE_PLUGIN_OPTION_URL $HOME $LC_ALL`

	require.Equal(
		t,
		[]string{"CLAUDE_EFFORT", "CLAUDE_PLUGIN_OPTION_URL"},
		hookcheck.Codex.CommandNeeds(command).Variables,
	)
	require.Equal(t, []string{"CLAUDE_PROJECT_DIR"},
		hookcheck.Codex.ScriptNeeds("~/.codex/hooks/x.sh", []byte("cd $CLAUDE_PROJECT_DIR\n")).Variables)
}

func TestProgramsAreThoseTheImageLacks(t *testing.T) {
	require.Equal(t, []string{"node", "npx"},
		hookcheck.ClaudeCode.Programs(`jq . && node x.js; npx -y server`))
	require.Empty(t, hookcheck.ClaudeCode.Programs("jq -r .model | head -1"))
	require.Empty(t, hookcheck.ClaudeCode.Programs("node 'unterminated"))
}

func TestNamesHostPathFindsFilesOutsideTheSandbox(t *testing.T) {
	for command, want := range map[string]bool{
		"~/bin/status.sh":                 true,
		"sh /home/u/status.sh":            true,
		"cat $HOME/.gitconfig":            true,
		"jq -r .model":                    false,
		"scripts/status.sh":               false,
		"./scripts/status.sh":             true,
		"/workspace/status.sh >/dev/null": false,
		"echo 'unterminated":              false,
		"cat /etc/x; echo 'unterminated":  false,
		"cat /etc/x y":                    true,
	} {
		require.Equal(t, want, hookcheck.NamesHostPath(command), command)
	}
}
