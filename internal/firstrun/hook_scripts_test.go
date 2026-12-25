package firstrun

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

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
	scripts := newHookScripts(home, t.TempDir())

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
		{"tool.js", true, "needs node"},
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
	require.Contains(t, newHookScripts(t.TempDir(), t.TempDir()).check(hookcheck.ScriptCall{Path: "ok.sh"}), "missing")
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
	scripts := newHookScripts(home, target)
	require.Empty(t, scripts.check(hookcheck.ScriptCall{Path: "new.sh"}))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".claude", "hooks", "new.sh"), []byte("changed\n"), 0o600))

	failed := scripts.install([]string{"new.sh", "same.sh", "other.sh", "dangling.sh"}, atomicwrite.WriteFileMode)

	require.Equal(t, []string{
		filepath.Join(target, "hooks", "other.sh"), filepath.Join(target, "hooks", "dangling.sh"),
	}, failed)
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
	require.Len(t, scripts.install([]string{"sub/x.sh"},
		func(string, []byte, os.FileMode) error { return errors.New("full") }), 1)
}

func TestHookScriptsInstallAnEmptyScript(t *testing.T) {
	target := t.TempDir()
	scripts := newHookScripts(scriptsHome(t, map[string]string{"empty.sh": ""}), target)

	failed := scripts.install([]string{"empty.sh"}, atomicwrite.WriteFileMode)

	require.Empty(t, failed)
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

	for name, target := range map[string]string{"a link to the same content": linked, "no directory": blocked} {
		require.Contains(
			t,
			newHookScripts(home, target).check(hookcheck.ScriptCall{Path: "x.sh"}),
			"already holds",
			name,
		)
	}
}

func TestHookScriptCheckAdmitsNodeOnceTheImageHasIt(t *testing.T) {
	home := scriptsHome(t, map[string]string{"tool.js": "#!/usr/bin/env node\n", "lib.js": "x\n"})
	scripts := newHookScripts(home, t.TempDir())
	byName := hookcheck.ScriptCall{Path: "lib.js", Interpreter: "node"}
	require.Contains(t, scripts.check(byName), "needs node")

	withNode := scripts.withNode(true)

	require.Empty(t, withNode.check(byName))
	require.Empty(t, withNode.check(hookcheck.ScriptCall{Path: "tool.js", Direct: true}))
	require.Contains(t, scripts.check(byName), "needs node", "the original still judges the image without it")
}

func TestHookScriptCheckReadsSecretsInTheScriptsLanguage(t *testing.T) {
	home := scriptsHome(t, map[string]string{
		"reads.py": "token=os.environ['X']\n", "holds.py": "password = \"hunter2\"\n", "reads.sh": "token=abc\n",
	})
	scripts := newHookScripts(home, t.TempDir())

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
