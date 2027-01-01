package firstrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// newHookScripts builds the claude-code hooks a seed screens and copies, with
// no question about an unsure secret find.
func newHookScripts(hostHome, targetDir string, scopes []configpaths.ConfigScope) *hookScripts {
	return newAgentHookScripts(hookcheck.ClaudeCode, hostHome, targetDir, scopes)
}

func scriptsHome(t *testing.T, files map[string]string) string {
	t.Helper()
	home := t.TempDir()
	for name, content := range files {
		path := filepath.Join(home, ".claude", "hooks", filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	return home
}

func TestHookScriptCheckNamesWhyAScriptStaysOut(t *testing.T) {
	home := scriptsHome(t, map[string]string{
		"ok.sh":     "#!/usr/bin/env bash\necho ok\n",
		"plain":     "echo ok\n",
		"py":        "#!/usr/bin/env python3\n",
		"pl":        "#!/usr/bin/env perl\n",
		"tool.js":   "#!/usr/bin/env node\n",
		"crlf.sh":   "#!/bin/sh\r\necho ok\r\n",
		"binary":    "#!/bin/sh\n\x00",
		"secret.sh": "#!/bin/sh\nexport TOKEN=ghp_0123456789abcdefghijklmnopqrstuvwxyz\n",
		"big.sh":    "#!/bin/sh\n" + strings.Repeat("#", readback.MaxHashedBytes),
		"sub/in.sh": "#!/bin/sh\n",
		"args.sh":   "#!/bin/bash -eu\n",
		"env.sh":    "#!/usr/bin/env bash -eu\n",
		"crargs.sh": "#!/bin/bash -eu\r\n",
		"slack.sh":  "curl https://hooks.slack" + ".com/services/T00000000/B00000000/abcdefghijklmnopqrstuvwx\n",
		"pass.sh":   "PASSWORD=hunter2hunter2\n",
		"latin1.sh": "#!/bin/sh\n# \xe9\n",
	})
	outside := filepath.Join(home, "outside.sh")
	require.NoError(t, os.WriteFile(outside, []byte("#!/bin/sh\n"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(home, ".claude", "hooks", "link.sh")))
	require.NoError(t, os.Symlink("ok.sh", filepath.Join(home, ".claude", "hooks", "inner.sh")))
	scripts := newHookScripts(home, t.TempDir(), nil)

	for _, test := range []struct {
		path   string
		direct bool
		want   string
	}{
		{"ok.sh", true, ""},
		{"args.sh", true, ""},
		{"env.sh", true, "shebang"},
		{"crargs.sh", true, "shebang"},
		{"slack.sh", false, "secret"},
		{"pass.sh", false, "secret"},
		{"sub/in.sh", true, ""},
		{"inner.sh", true, ""},
		{"plain", false, ""},
		{"plain", true, "shebang"},
		{"py", true, ""},
		{"pl", true, "shebang"},
		{"tool.js", true, ""},
		{"tool.js", false, ""},
		{"crlf.sh", true, "shebang"},
		{"binary", false, "not a text file"},
		{"secret.sh", false, "secret"},
		{"big.sh", false, "too large"},
		{"gone.sh", false, "missing"},
		{"gone.sh", true, "missing"},
		{"latin1.sh", false, "not a text file"},
		{"link.sh", false, "links out"},
	} {
		problem := scripts.check(hookcheck.ScriptCall{Path: test.path, Direct: test.direct})

		if test.want == "" {
			require.Empty(t, problem, test.path)
		} else {
			require.Contains(t, problem, test.want, test.path)
		}
	}
	require.Contains(
		t,
		newHookScripts(t.TempDir(), t.TempDir(), nil).check(hookcheck.ScriptCall{Path: "ok.sh"}),
		"missing",
	)
}

func TestHookScriptsInstallWhatWasReviewedAndKeepADifferentFile(t *testing.T) {
	home := scriptsHome(t, map[string]string{
		"new.sh": "new\n", "same.sh": "same\n", "other.sh": "host\n", "dangling.sh": "x\n", "sub/x.sh": "x\n",
	})
	target := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(target, "hooks"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(target, "hooks", "same.sh"), []byte("same\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(target, "hooks", "other.sh"), []byte("managed\n"), 0o600))
	require.NoError(t, os.Symlink("nowhere", filepath.Join(target, "hooks", "dangling.sh")))
	scripts := newHookScripts(home, target, nil)
	require.Empty(t, scripts.check(hookcheck.ScriptCall{Path: "new.sh"}))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".claude", "hooks", "new.sh"), []byte("changed\n"), 0o600))

	for path, wantCreated := range map[string]bool{"new.sh": true, "same.sh": false} {
		created, err := scripts.install(path)
		require.NoError(t, err)
		require.Equal(t, wantCreated, created, path)
	}
	for _, path := range []string{"other.sh", "dangling.sh"} {
		created, err := scripts.install(path)
		require.ErrorIs(t, err, errScriptOccupied, path)
		require.False(t, created, path)
	}
	same, err := os.Stat(filepath.Join(target, "hooks", "same.sh"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o755), same.Mode().Perm(), "an identical file becomes executable")
	require.Contains(t, scripts.check(hookcheck.ScriptCall{Path: "other.sh"}), "already holds a different")
	written, err := os.ReadFile(filepath.Join(target, "hooks", "new.sh"))
	require.NoError(t, err)
	require.Equal(t, "new\n", string(written), "the reviewed content, not a later one")
	info, err := os.Stat(filepath.Join(target, "hooks", "new.sh"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o755), info.Mode().Perm())
}

func TestHookScriptsRefuseASymlinkedHooksDirectory(t *testing.T) {
	home := scriptsHome(t, map[string]string{"x.sh": "#!/bin/sh\n"})
	target := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(target, "hooks")))
	scripts := newHookScripts(home, target, nil)

	require.Equal(t,
		"the managed destination path goes through a symlink",
		scripts.check(hookcheck.ScriptCall{Path: "x.sh"}),
	)
	created, err := scripts.install("x.sh")
	require.ErrorIs(t, err, errScriptOccupied)
	require.False(t, created)
	require.NoFileExists(t, filepath.Join(outside, "x.sh"))
}

func TestHookScriptsRefuseASymlinkedFinalDestination(t *testing.T) {
	home := scriptsHome(t, map[string]string{"x.sh": "host script\n"})
	target := t.TempDir()
	managedHooks := filepath.Join(target, "hooks")
	require.NoError(t, os.MkdirAll(managedHooks, 0o700))
	outside := filepath.Join(t.TempDir(), "x.sh")
	require.NoError(t, os.WriteFile(outside, []byte("outside script\n"), 0o600))
	destination := filepath.Join(managedHooks, "x.sh")
	require.NoError(t, os.Symlink(outside, destination))
	scripts := newHookScripts(home, target, nil)

	require.Equal(t,
		"the managed destination path goes through a symlink",
		scripts.check(hookcheck.ScriptCall{Path: "x.sh"}),
	)
	created, err := scripts.install("x.sh")
	require.ErrorIs(t, err, errScriptOccupied)
	require.False(t, created)
	require.True(t, symlinkAt(destination))
	content, err := os.ReadFile(outside)
	require.NoError(t, err)
	require.Equal(t, "outside script\n", string(content))
}

func TestHookScriptsInstallAnEmptyScript(t *testing.T) {
	target := t.TempDir()
	scripts := newHookScripts(scriptsHome(t, map[string]string{"empty.sh": ""}), target, nil)

	_, err := scripts.install("empty.sh")

	require.NoError(t, err)
	require.FileExists(t, filepath.Join(target, "hooks", "empty.sh"))
}

func TestHookScriptsTreatAnythingButTheSameRegularFileAsOccupied(t *testing.T) {
	home := scriptsHome(t, map[string]string{"x.sh": "x\n"})
	linked := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(linked, "hooks"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(home, ".claude", "hooks", "x.sh"),
		filepath.Join(linked, "hooks", "x.sh")))
	blocked := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(blocked, "hooks"), []byte("a file"), 0o600))

	for name, test := range map[string]struct {
		target string
		note   string
	}{
		"a link to the same content": {target: linked, note: "symlink"},
		"no directory":               {target: blocked, note: "already holds"},
	} {
		require.Contains(
			t,
			newHookScripts(home, test.target, nil).check(hookcheck.ScriptCall{Path: "x.sh"}),
			test.note,
			name,
		)
	}
}

func TestHookScriptsNameTheHooksThatNeedNode(t *testing.T) {
	home := scriptsHome(t, map[string]string{
		"tool.js": "#!/usr/bin/env node\n", "lib.js": "x\n", "done.sh": "#!/bin/sh\n",
	})
	scripts := newHookScripts(home, t.TempDir(), nil)
	byName := transfer.Hook{Command: "node ~/.claude/hooks/lib.js", Script: "lib.js"}
	byShebang := transfer.Hook{Command: "~/.claude/hooks/tool.js", Script: "tool.js"}
	byCommand := transfer.Hook{Command: "npx prettier --check"}

	needing := scripts.needingNode([]transfer.Hook{
		{Command: "echo hi"},
		byName,
		{Command: "~/.claude/hooks/done.sh", Script: "done.sh"},
		byShebang,
		// The named shell runs it, whatever its first line says.
		{Command: "sh ~/.claude/hooks/tool.js", Script: "tool.js"},
		// A command that calls the node family needs node like a node script.
		byCommand,
		{Command: "npm run build"},
		{Command: "deno fmt"},
	})

	require.Empty(t, cmp.Diff([]transfer.Hook{byName, byShebang, byCommand, {Command: "npm run build"}}, needing),
		"only the hooks that need node stay in")
}

func TestHookScriptsRefuseAnUnsureScriptOnlyUntilAnsweredOrApproved(t *testing.T) {
	home := scriptsHome(t, map[string]string{"check.sh": unsureHookScript})
	scripts := newRunHookScripts(hookcheck.ClaudeCode, home, t.TempDir(), nil, SeedOptions{
		SelectHooks: func(HookOffer) ([]transfer.Hook, bool) { return nil, false },
	})
	call := hookcheck.ScriptCall{Path: "check.sh", Interpreter: "sh"}

	require.Empty(t, scripts.check(call), "the question is not answered yet, so the script is offered")

	scripts.answered = true
	require.Equal(t, scriptSecretRefusal(2), scripts.check(call), "an answered script without a yes stays out")

	scripts.approveUnsure("check.sh")
	require.Empty(t, scripts.check(call), "an approved script copies")
}

func TestHookScriptsNameTheLineOfACertainFindWithoutItsText(t *testing.T) {
	const token = "ghp_0123456789abcdefghijklmnopqrstuvwxyz"
	home := scriptsHome(t, map[string]string{
		"check.sh": "#!/bin/sh\necho ok\nexport API_TOKEN=" + token + "\n",
	})
	scripts := newHookScripts(home, t.TempDir(), nil)
	call := hookcheck.ScriptCall{Path: "check.sh", Interpreter: "sh"}

	reason := scripts.check(call)

	require.Equal(t, "the script looks like it holds a secret from line 3", reason)
	require.NotContains(t, reason, token)
}

func TestHookScriptsNameNoLineOfACertainFindThatMatchesOnlyAcrossLines(t *testing.T) {
	home := scriptsHome(t, map[string]string{
		"check.sh": "#!/bin/sh\ncurl --access-token \\\nabc123def\n",
	})
	scripts := newHookScripts(home, t.TempDir(), nil)
	call := hookcheck.ScriptCall{Path: "check.sh", Interpreter: "sh"}

	require.Equal(t, ScriptSecretRefusal, scripts.check(call))
}

func TestHookScriptCheckReadsSecretsInTheScriptsLanguage(t *testing.T) {
	home := scriptsHome(t, map[string]string{
		"reads.py": "token=os.environ['X']\n", "holds.py": "password = \"hunter2\"\n", "reads.sh": "token=abc\n",
	})
	scripts := newHookScripts(home, t.TempDir(), nil)

	for _, test := range []struct {
		path, interpreter string
		refused           bool
	}{
		{"reads.py", "python3", false},
		{"holds.py", "python3", true},
		{"reads.sh", "sh", true},
	} {
		problem := scripts.check(hookcheck.ScriptCall{Path: test.path, Interpreter: test.interpreter})

		require.Equal(t, test.refused, strings.Contains(problem, "holds a secret"), "%s: %s", test.path, problem)
	}
}

func TestHookScriptCheckRefusesAScriptSomethingElseSuppliesAtItsPath(t *testing.T) {
	const reviewed = "#!/bin/sh\necho reviewed\n"
	const other = "#!/bin/sh\necho other\n"
	for name, test := range map[string]struct {
		user, project map[string]string
		direct        bool
		// modes are those of the user and project files that are not 0600.
		modes map[string]os.FileMode
		want  string
	}{
		"nothing":               {},
		"the same project file": {project: map[string]string{"claude/hooks/sub/f.sh": reviewed}},
		"other files in the project's agent dir": {
			project: map[string]string{"claude/hooks/g.sh": other},
		},
		"the same project file, not executable, called directly": {
			project: map[string]string{"claude/hooks/sub/f.sh": reviewed},
			direct:  true, want: "non-executable",
		},
		"the same executable project file, called directly": {
			project: map[string]string{"claude/hooks/sub/f.sh": reviewed},
			direct:  true, modes: map[string]os.FileMode{"claude/hooks/sub/f.sh": 0o700},
		},
		"the same home: entry, not executable, called directly": {
			user: map[string]string{
				"config.yaml": "home:\n  .claude/hooks/sub/f.sh: same\n", "same": reviewed,
			},
			direct: true, want: "non-executable",
		},
		"the same executable home: entry, called directly": {
			user: map[string]string{
				"config.yaml": "home:\n  .claude/hooks/sub/f.sh: same\n", "same": reviewed,
			},
			direct: true, modes: map[string]os.FileMode{"same": 0o700},
		},
		"a project file only others may execute, called directly": {
			project: map[string]string{"claude/hooks/sub/f.sh": reviewed},
			direct:  true, modes: map[string]os.FileMode{"claude/hooks/sub/f.sh": 0o601}, want: "non-executable",
		},
		"another project file": {
			project: map[string]string{"claude/hooks/sub/f.sh": other}, want: "different or non-executable",
		},
		"another file of the user scope's agent dir, which the copy overrides": {
			user: map[string]string{"claude/hooks/sub/f.sh": other},
		},
		"the same home: entry": {user: map[string]string{
			"config.yaml": "home:\n  .claude/hooks/sub/f.sh: same\n", "same": reviewed,
		}},
		"another home: entry of a user scope": {user: map[string]string{
			"config.yaml": "home:\n  ./.claude/hooks/sub/f.sh: other\n", "other": other,
		}, want: "different or non-executable"},
		"another home: entry of the project": {project: map[string]string{
			"config.yaml": "home:\n  .claude/hooks/sub/f.sh: other\n", "other": other,
		}, want: "different or non-executable"},
		"unreadable home: entries": {
			user: map[string]string{"config.yaml": "home: nonsense\n"}, want: "cannot be read",
		},
	} {
		t.Run(name, func(t *testing.T) {
			user, project := t.TempDir(), t.TempDir()
			for path, content := range test.user {
				writeHostFile(t, user, path, content)
			}
			for path, content := range test.project {
				writeHostFile(t, project, path, content)
			}
			for path, mode := range test.modes {
				root := project
				if _, inUser := test.user[path]; inUser {
					root = user
				}
				require.NoError(t, os.Chmod(filepath.Join(root, path), mode))
			}
			scripts := newHookScripts(
				scriptsHome(t, map[string]string{"sub/f.sh": reviewed}),
				filepath.Join(t.TempDir(), "claude"),
				[]configpaths.ConfigScope{
					{Kind: configpaths.ScopeGenericUser, Dir: user},
					{Kind: configpaths.ScopeProject, Dir: project},
				},
			)

			problem := scripts.check(hookcheck.ScriptCall{Path: "sub/f.sh", Direct: test.direct})

			if test.want == "" {
				require.Empty(t, problem)
			} else {
				require.Contains(t, problem, test.want)
			}
		})
	}
}
