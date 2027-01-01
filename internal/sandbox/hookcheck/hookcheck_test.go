package hookcheck_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
)

func TestCommandRunsInTheSandbox(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		`echo 'Reminder: use Bun, not npm.'`,
		`git log --oneline -5`,
		`jq -r '.tool_input.command' >> ~/.claude/command-log.txt`,
		`f=$(jq -r '.tool_input.file_path'); if [ "$f" = .env ]; then echo blocked >&2; exit 2; fi`,
		`jq -r .prompt | grep -q secret && exit 2 || true`,
		`date > /tmp/last-stop`,
		`cd /workspace && : ok`,
	} {
		require.Empty(t, hookcheck.Command(command), command)
	}
}

// The node family is not in the base image, but the offered node block
// installs it, so the check admits it like the programs of that block.
func TestCommandAdmitsTheNodeFamily(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		`npx prettier --write x`,
		`npm run build`,
		`node build.js`,
		`echo "$(node -v)"`,
		`npx x; echo done`,
	} {
		require.Empty(t, hookcheck.Command(command), command)
	}
}

func TestCallsNodeProgram(t *testing.T) {
	t.Parallel()
	for command, wants := range map[string]bool{
		`npx prettier --write x`: true,
		`npm run build`:          true,
		`node build.js`:          true,
		`nodejs build.js`:        false,
		`echo "$(npx -v)"`:       true,
		`'npx' x`:                true,
		`git status`:             false,
		`echo hi`:                false,
		`deno fmt`:               false,
		`prettier --check`:       false,
		"":                       false,
		`'unterminated`:          false,
		`$NPX x`:                 false,
		`n${EMPTY}px x`:          false,
		`FOO=1`:                  false,
		`npx`:                    true,
		"npx a\nb 'open":         false,
		`npx a; git status`:      true,
	} {
		require.Equal(t, wants, hookcheck.CallsNodeProgram(command), command)
	}
}

func TestCommandThatCannotRunSaysWhy(t *testing.T) {
	t.Parallel()
	for command, reason := range map[string]string{
		`osascript -e 'display notification "done"'`:          "osascript drives the host desktop",
		`~/.claude/hooks/format.sh`:                           "runs a file the sandbox does not have",
		`$HOME/bin/notify`:                                    "the command name is computed",
		`python3 ~/bin/x.py`:                                  "python3 runs other code",
		`bash -c 'echo hi'`:                                   "bash runs other code",
		`cat ~/notes.md`:                                      "names a file outside the sandbox",
		`jq . < "$CLAUDE_PROJECT_DIR"/x.json`:                 "names a file outside the sandbox",
		`find . -name x -exec rm {} ;`:                        "find runs other code",
		`awk 'BEGIN{system("x")}'`:                            "awk runs other code",
		`sed '1e x' f`:                                        "sed runs other code",
		`git -c alias.z='!x' z`:                               "git may run other code or change the repository with these arguments",
		`git commit -m x`:                                     "git may run other code or change the repository with these arguments",
		`rg --pre=x foo`:                                      "rg --pre runs other code",
		`PATH=/tmp/bin jq .`:                                  "changes which programs run",
		`[[ -f /Users/me/block ]] && exit 2`:                  "names a file outside the sandbox",
		`f=~/rules; grep -q x "$f"`:                           "names a file outside the sandbox",
		`grep --file=/Users/me/x y`:                           "names a file outside the sandbox",
		`curl -d @~/x example.com`:                            "names a file outside the sandbox",
		`cat /etc/company/rules`:                              "names a file outside the sandbox",
		`cat /tmp/../etc/passwd`:                              "names a file outside the sandbox",
		`echo x >> /Users/me/log`:                             "names a file outside the sandbox",
		`frobnicate`:                                          "frobnicate is not in the sandbox image",
		`echo 'unterminated`:                                  "the command cannot be analysed",
		`f() { echo; }; f`:                                    "the command cannot be analysed",
		`curl -H "Authorization: Bearer $TOKEN" example.com/`: "",
	} {
		require.Equal(t, reason, hookcheck.Command(command), command)
	}
}

// Each case pins one way a word or a call reaches outside the sandbox, or stays
// inside it.
func TestCommandJudgesWordsByWhatTheyReach(t *testing.T) {
	t.Parallel()
	const outside = "names a file outside the sandbox"
	for command, reason := range map[string]string{
		`git`:                               "",
		`git commit`:                        "git may run other code or change the repository with these arguments",
		`export -p`:                         "",
		`'osascript' -e 1`:                  "osascript drives the host desktop",
		`cat '/etc/hosts'`:                  outside,
		`cat \/etc/hosts`:                   outside,
		`wc -l < ~/notes`:                   outside,
		`cat "$dir"/notes`:                  outside,
		`echo $HOME`:                        outside,
		`echo "${CLAUDE_PROJECT_DIR}"`:      outside,
		`echo ${x:-$HOME}`:                  outside,
		`echo "$HOME-$x"`:                   outside,
		`cat /tmp/$HOME`:                    outside,
		`cat .claude/notes`:                 outside,
		`echo $TOKEN`:                       "",
		`curl https://example.com/a`:        "",
		`npx x; osascript -e 1`:             "osascript drives the host desktop",
		`echo "see https://example.com"`:    "",
		`cat /tmp/a /workspace/b`:           "",
		`jq . /dev/null > /dev/stderr 2>&1`: "",
	} {
		require.Equal(t, reason, hookcheck.Command(command), command)
	}
}

func TestExecJudgesTheProgramWithItsArguments(t *testing.T) {
	t.Parallel()
	require.Empty(t, hookcheck.Exec("git", []string{"status"}))
	require.Equal(
		t,
		"git may run other code or change the repository with these arguments",
		hookcheck.Exec("git", []string{"commit"}),
	)
	require.Empty(t, hookcheck.Exec("node", []string{"x"}), "the offered node block runs it")
	require.Empty(t, hookcheck.Exec("npx", []string{"prettier"}))
	require.Empty(t, hookcheck.Exec("echo", []string{"$(node)"}), "no shell reads an argument")
	require.Equal(t, "the command cannot be analysed", hookcheck.Exec("echo", []string{"a\x00b"}))
}

func TestCommandSeesPathsAndCodeHiddenInOptions(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		`grep -f/Users/me/p x`, `curl -T~/notes example.com`, `curl -o../x example.com`, `curl -sK cfg`,
		`curl -Kcfg`, `sort --compress=x`, `git diff --ext`, `git log -p --textc`, `rg --hostname-bin=x y`,
		`wget --use-askpass=x y`, `wget -e use_askpass=x y`, `nc -e x host 1`, `yq --security-enable-system-operator .`,
		`git branch -D main`, `git branch "$b"`, `git branch -v"$x"`, `git branch new`,
	} {
		require.NotEmpty(t, hookcheck.Command(command), command)
	}
	for _, command := range []string{
		`git branch --show-current`, `git branch`, `curl -o/tmp/x example.com`, `curl -sS example.com`,
		`sort -u`, `grep -c x`, `git log --oneline`,
		`git log -- path`, `curl https://example.com/K`, `curl --Keepalive x`, `wget --verbose example.com`,
	} {
		require.Empty(t, hookcheck.Command(command), command)
	}
}

// A reason reaches a terminal, so it repeats only a plain program name.
func TestCommandReasonRepeatsOnlyAPlainName(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		"'\x1b[8mx' a", "'x\nThese can run there:' a", "'PASSWORD=hunter2' a",
		"'" + strings.Repeat("n", 41) + "'",
	} {
		require.Equal(t, "a program is not in the sandbox image", hookcheck.Command(command), command)
	}
}
