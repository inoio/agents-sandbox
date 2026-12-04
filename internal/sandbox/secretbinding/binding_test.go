package secretbinding

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

const testSlug = "widget-abc"

// proposedSpec is the binding a transfer proposes for KEY.
func proposedSpec() envsecret.SecretSpec {
	return envsecret.SecretSpec{Value: "v", Hosts: []string{"api.example"}, Placeholder: "${KEY}"}
}

func request(paths configpaths.ConfigPaths, replaced ...string) Request {
	return Request{Paths: paths, Slug: testSlug, EnvVar: "KEY", Spec: proposedSpec(), Replaced: replaced}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// TestDecideWritesANewBinding pins that a name no user scope declares or
// references is written.
func TestDecideWritesANewBinding(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	decision, err := Decide(request(configpaths.Get()))

	require.NoError(t, err)
	require.Equal(t, Decision{Outcome: Write, Reason: ""}, decision)
}

// TestDecideReusesTheSameBinding pins that a declaration that already is the
// proposed binding, in either user scope, is reused rather than rewritten.
func TestDecideReusesTheSameBinding(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	for _, dir := range []string{paths.UserConfigDir(), paths.UserSlugConfigDir(testSlug)} {
		require.NoError(t, envsecret.WriteSecretSpec(dir, "KEY", proposedSpec()))
	}
	writeFile(t, filepath.Join(paths.UserSlugConfigDir(testSlug), "opencode", "opencode.json"), `{"key":"${KEY}"}`)

	decision, err := Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Reuse, decision.Outcome, "a declared binding's references are already active")
}

// TestDecideRefusesADifferentDeclaration pins that a declaration in either user
// scope that differs from the proposed binding is a conflict, with a reason
// that names the binding but not a value.
func TestDecideRefusesADifferentDeclaration(t *testing.T) {
	for _, scope := range []string{"generic", "per-slug"} {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		dir := paths.UserConfigDir()
		if scope == "per-slug" {
			dir = paths.UserSlugConfigDir(testSlug)
			require.NoError(t, envsecret.WriteSecretSpec(paths.UserConfigDir(), "KEY", proposedSpec()))
		}
		other := proposedSpec()
		other.Value = "the-users-own-value"
		require.NoError(t, envsecret.WriteSecretSpec(dir, "KEY", other))

		decision, err := Decide(request(paths))

		require.NoError(t, err)
		require.Equal(t, Conflict, decision.Outcome, scope)
		require.Contains(t, decision.Reason, "KEY", scope)
		require.Contains(t, decision.Reason, dir, scope)
		require.NotContains(t, decision.Reason, "the-users-own-value", scope)
		require.NotContains(t, decision.Reason, `"v"`, scope)
	}
}

// TestDecideRefusesALegacyDeclaration pins that a legacy env.secret line is a
// declaration too: it has no placeholder, so it is never the proposed binding.
func TestDecideRefusesALegacyDeclaration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeFile(t, filepath.Join(paths.UserSlugConfigDir(testSlug), "env.secret"), "KEY=v@api.example\n")

	decision, err := Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Conflict, decision.Outcome)
}

// TestDecideIgnoresTheProjectScope pins that only the user scopes are
// consulted: a project declaration is the applier's own rule.
func TestDecideIgnoresTheProjectScope(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	for _, scope := range configpaths.ConfigScopes(paths, testSlug) {
		if scope.Kind == configpaths.ScopeProject {
			other := proposedSpec()
			other.Value = "w"
			require.NoError(t, envsecret.WriteSecretSpec(scope.Dir, "KEY", other))
		}
	}

	decision, err := Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Write, decision.Outcome)
}

// TestDecideRefusesActivatingAnOlderReference pins that a new binding is
// refused when a user-scope agent config, of any agent and in either form,
// already references the name without a declaration.
func TestDecideRefusesActivatingAnOlderReference(t *testing.T) {
	cases := map[string]struct{ file, content string }{
		"a placeholder in the per-slug scope": {"opencode/opencode.json", `{"apiKey":"${KEY}"}`},
		"a quoted name of another agent":      {"codex/config.toml", `env_key = "KEY"`},
		"a single-quoted name, nested":        {"hermes/skills/x/config.yaml", `key_env: 'KEY'`},
		"opencode's env reference":            {"opencode/opencode.json", `{"apiKey":"{env:KEY}"}`},
		"a shell reference in a header":       {"opencode/opencode.json", `{"auth":"Bearer $KEY"}`},
		"a reference with a default":          {"opencode/opencode.json", `{"auth":"${KEY:-none}"}`},
		"a bare name in a YAML list":          {"goose/config.yaml", "env_keys: [KEY]"},
	}
	for name, tc := range cases {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		path := filepath.Join(paths.UserSlugConfigDir(testSlug), tc.file)
		writeFile(t, path, tc.content)

		decision, err := Decide(request(paths))

		require.NoError(t, err, name)
		require.Equal(t, Conflict, decision.Outcome, name)
		require.Contains(t, decision.Reason, path, name)
	}
}

// TestDecideRefusesActivatingAGenericScopeReference pins that the generic user
// scope's agent configs count: they reach this repo's VM too.
func TestDecideRefusesActivatingAGenericScopeReference(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeFile(t, filepath.Join(paths.UserConfigDir(), "opencode", "opencode.json"), `{"apiKey":"${KEY}"}`)

	decision, err := Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Conflict, decision.Outcome)
}

// TestDecideSkipsAReplacedConfigAndUnrelatedFiles pins that a file the same
// transfer replaces, a file outside the agent config dirs, a symlink, and a
// file that names a longer variable, Markdown prose, and a home/ file no home:
// entry provisions are not older references.
func TestDecideSkipsAReplacedConfigAndUnrelatedFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir(testSlug)
	replaced := filepath.Join(slugDir, "opencode", "opencode.json")
	writeFile(t, replaced, `{"apiKey":"${KEY}"}`)
	writeFile(t, filepath.Join(slugDir, "notes", "readme.txt"), "${KEY}")
	writeFile(t, filepath.Join(slugDir, "opencode", "other.json"), `{"apiKey":"${KEY_TWO}","name":"KEYS","x":"$KEYS"}`)
	writeFile(t, filepath.Join(slugDir, "opencode", "skills", "x", "SKILL.md"), "Set ${KEY} first.")
	writeFile(t, filepath.Join(slugDir, "home", "unprovisioned.json"), `{"apiKey":"${KEY}"}`)

	decision, err := Decide(request(paths, replaced))

	require.NoError(t, err)
	require.Equal(t, Write, decision.Outcome)
}

// TestDecideReportsUnreadableState pins that state Decide cannot read is an
// error, so the caller refuses rather than assume no conflict.
func TestDecideReportsUnreadableState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeFile(t, filepath.Join(paths.UserConfigDir(), "env.secret.yaml"), "KEY: [unclosed\n")

	_, err := Decide(request(paths))

	require.Error(t, err)

	configpathstest.WithMockConfigPaths(t)
	paths = configpaths.Get()
	unreadable := filepath.Join(paths.UserSlugConfigDir(testSlug), "opencode", "opencode.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(unreadable), 0o700))
	require.NoError(t, os.WriteFile(unreadable, []byte("{}"), 0o000))

	_, err = Decide(request(paths))

	if os.Geteuid() != 0 {
		require.Error(t, err)
	}
}

// TestDecideFollowsSymlinks pins that a symlinked config file or agent config
// dir is read through the link, as the config merge and the mirror read it, and
// that a link cycle ends.
func TestDecideFollowsSymlinks(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir(testSlug)
	dotfiles := t.TempDir()
	writeFile(t, filepath.Join(dotfiles, "opencode.json"), `{"apiKey":"{env:KEY}"}`)
	require.NoError(t, os.MkdirAll(filepath.Join(slugDir, "opencode"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(dotfiles, "opencode.json"),
		filepath.Join(slugDir, "opencode", "opencode.json")))
	require.NoError(t, os.Symlink(filepath.Join(slugDir, "opencode"), filepath.Join(slugDir, "opencode", "loop")))

	decision, err := Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Conflict, decision.Outcome)

	configpathstest.WithMockConfigPaths(t)
	paths = configpaths.Get()
	require.NoError(t, os.MkdirAll(paths.UserSlugConfigDir(testSlug), 0o700))
	require.NoError(t, os.Symlink(dotfiles, filepath.Join(paths.UserSlugConfigDir(testSlug), "opencode2")))

	decision, err = Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Conflict, decision.Outcome, "a symlinked agent config dir is read too")
}

// TestDecideEndsALinkCycle pins that a link cycle with no reference ends.
func TestDecideEndsALinkCycle(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	agentDir := filepath.Join(paths.UserSlugConfigDir(testSlug), "opencode")
	require.NoError(t, os.MkdirAll(agentDir, 0o700))
	require.NoError(t, os.Symlink(agentDir, filepath.Join(agentDir, "loop")))

	decision, err := Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Write, decision.Outcome)
}

// TestDecideReadsTheProvisionedHomeSources pins that the source of every home:
// entry a user scope provisions is read, wherever it lives, and that a home:
// manifest that does not parse is an error.
func TestDecideReadsTheProvisionedHomeSources(t *testing.T) {
	for name, relative := range map[string]bool{"relative": true, "absolute": false} {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		slugDir := paths.UserSlugConfigDir(testSlug)
		source := "home/npmrc"
		sourcePath := filepath.Join(slugDir, source)
		if !relative {
			sourcePath = filepath.Join(t.TempDir(), "npmrc")
			source = sourcePath
		}
		writeFile(t, sourcePath, "//registry.example/:_authToken=${KEY}\n")
		writeFile(t, filepath.Join(slugDir, "config.yaml"), "home:\n  .npmrc: "+source+"\n")

		decision, err := Decide(request(paths))

		require.NoError(t, err, name)
		require.Equal(t, Conflict, decision.Outcome, name)
	}

	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeFile(t, filepath.Join(paths.UserConfigDir(), "config.yaml"), "home: [not, a, map]\n")

	_, err := Decide(request(paths))

	require.Error(t, err)
}

// TestDecideReadsHomeSourcesAsProvisioningDoes pins that a home: source is
// searched only where provisioning copies it: a large file is searched rather
// than refused, and a directory or an unreadable file, which provisioning
// skips, neither refuses nor is searched.
func TestDecideReadsHomeSourcesAsProvisioningDoes(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir(testSlug)
	sources := t.TempDir()
	large := filepath.Join(sources, "large.bin")
	writeFile(t, large, strings.Repeat("x", 17<<20))
	writeFile(t, filepath.Join(sources, "dir", "nested.json"), `{"k":"${KEY}"}`)
	unreadable := filepath.Join(sources, "unreadable.json")
	writeFile(t, unreadable, `{"k":"${KEY}"}`)
	require.NoError(t, os.Chmod(unreadable, 0o000))
	writeFile(t, filepath.Join(slugDir, "config.yaml"), "home:\n"+
		"  .local/bin/tool: "+large+"\n"+
		"  .dir: "+filepath.Join(sources, "dir")+"\n"+
		"  .unreadable.json: "+unreadable+"\n"+
		"  .missing: "+filepath.Join(sources, "missing")+"\n")

	decision, err := Decide(request(paths))

	require.NoError(t, err)
	if os.Geteuid() != 0 {
		require.Equal(t, Write, decision.Outcome)
	}

	writeFile(t, large, strings.Repeat("x", 17<<20)+" ${KEY}")

	decision, err = Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Conflict, decision.Outcome, "a large provisioned file is searched to its end")
}

// TestDecideRecognizesAReplacedFileThroughASymlinkedDir pins that a file the
// transfer replaces is recognized when a symlinked alias dir reaches it first.
func TestDecideRecognizesAReplacedFileThroughASymlinkedDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir(testSlug)
	replaced := filepath.Join(slugDir, "opencode2", "opencode.json")
	writeFile(t, replaced, `{"apiKey":"${KEY}"}`)
	require.NoError(t, os.Symlink(filepath.Join(slugDir, "opencode2"), filepath.Join(slugDir, "opencode")))

	decision, err := Decide(request(paths, replaced))

	require.NoError(t, err)
	require.Equal(t, Write, decision.Outcome)
}
