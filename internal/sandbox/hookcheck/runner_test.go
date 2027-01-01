package hookcheck_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
)

func TestExecCommandAdmitsTheNodeFamilyAndWorkspaceArguments(t *testing.T) {
	t.Parallel()
	for _, argv := range []struct {
		program string
		args    []string
	}{
		{"npx", []string{"-y", "@modelcontextprotocol/server-everything"}},
		{"npm", []string{"run", "serve"}},
		{"node", []string{"./tools/x.js"}},
		{"nodejs", []string{"a", "bare-word", "./y", "."}},
		{"echo", []string{"./tools/x.js", "journeys-formatted.txt", "/workspace/x", "/tmp/y"}},
		{"echo", []string{"", "https://example.com/x", "-I/tmp/x", "/tmp", "/dev/null"}},
		{"echo", []string{"--prefix=/workspace", "--out=/tmp/x", "--device=/dev/null"}},
		{"git", nil},
		{"git", []string{"branch"}},
		{"git", []string{"branch", "--show-current"}},
		{"git", []string{"status"}},
		{"git", []string{"status", "--short"}},
	} {
		reason, needsNode := hookcheck.ExecCommand(argv.program, argv.args)

		require.Empty(t, reason, argv)
		require.Equal(t, argv.program == "npx" || argv.program == "npm" || argv.program == "node" ||
			argv.program == "nodejs", needsNode, argv)
	}
}

func TestExecCommandBlocksProgramsAndHostPaths(t *testing.T) {
	t.Parallel()
	const outside = "names a file outside the sandbox"
	for _, test := range []struct {
		program string
		args    []string
		reason  string
	}{
		{"deno", []string{"fmt"}, "deno is not in the sandbox image"},
		{"cd", []string{"/workspace"}, "cd is not in the sandbox image"},
		{"export", []string{"X=1"}, "export is not in the sandbox image"},
		{":", nil, "a program is not in the sandbox image"},
		{"bash", []string{"-c", "echo hi"}, "bash runs other code"},
		{"node", []string{"~/tools/fix.js"}, outside},
		{"npx", []string{"-y", "$HOME/tools/x.js"}, outside},
		{"node", []string{".."}, outside},
		{"node", []string{"x/.."}, outside},
		{"node", []string{"a/../b"}, outside},
		{"node", []string{"/etc/passwd"}, outside},
		{"node", []string{"~"}, outside},
		{"node", []string{"${HOME}/x.js"}, outside},
		{"fill", nil, "fill is not in the sandbox image"},
		{"fill", []string{".."}, outside},
		{"bad program", nil, "a program is not in the sandbox image"},
		{"./tools/x", nil, "runs a file the sandbox does not have"},
		{"echo", []string{".claude/x"}, outside},
		{"echo", []string{"x/.claude/https://a"}, outside},
		{"echo", []string{"x/https://a/../../../../home/dev/.bashrc"}, outside},
		{"echo", []string{"https://a?next=~/x"}, outside},
		{"echo", []string{"https://a?path=/etc/passwd"}, outside},
		{"echo", []string{"--file=/etc/x"}, outside},
		{"echo", []string{"--prefix=/workspace/../etc"}, outside},
		{"node", []string{"-I/etc/x"}, outside},
		{"node", []string{"-I~/x"}, outside},
		{"node", []string{"@/etc/x"}, outside},
		{"node", []string{"foo:/etc/x"}, outside},
		{"git", []string{"commit"}, "git may run other code or change the repository with these arguments"},
		{"git", []string{"branch", "new"}, "git may run other code or change the repository with these arguments"},
		{"git", []string{"branch", "new", "--all"}, "git may run other code or change the repository with these arguments"},
		{"curl", []string{"-K", "cfg"}, "curl -K runs other code"},
		{"osascript", []string{"-e", "x"}, "osascript drives the host desktop"},
	} {
		reason, needsNode := hookcheck.ExecCommand(test.program, test.args)

		require.Equal(t, test.reason, reason, test)
		require.False(t, needsNode, test)
	}
}

func TestExecCommandTreatsAnEmptyArgvAsNotRunnable(t *testing.T) {
	t.Parallel()

	reason, needsNode := hookcheck.ExecCommand("", nil)

	require.Equal(t, "the command cannot be analysed", reason)
	require.False(t, needsNode)
}
