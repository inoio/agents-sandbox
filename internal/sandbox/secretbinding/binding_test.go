package secretbinding

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

const testSlug = "widget-abc"

// proposedSpec is the binding a transfer proposes for KEY.
func proposedSpec() envsecret.SecretSpec {
	return envsecret.SecretSpec{Value: "v", Hosts: []string{"api.example"}, Placeholder: "${KEY}"}
}

func request(paths configpaths.ConfigPaths) Request {
	return Request{Paths: paths, Slug: testSlug, EnvVar: "KEY", Spec: proposedSpec()}
}

// failToOpen makes the scan's read of path fail, whatever the user the test
// runs as.
func failToOpen(t *testing.T, path string) {
	t.Helper()
	restore := openFile
	openFile = func(name string) (io.ReadCloser, error) {
		if name == path {
			return nil, os.ErrPermission
		}
		return restore(name)
	}
	t.Cleanup(func() { openFile = restore })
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

// TestDecideReusesAKeyHeaderLimitForAProposalNamingNoHeader pins that the
// declaration an import limited to the key headers still serves a proposal that
// names none for a provider whose key is limited to them, and neither a narrower
// limit nor another provider does.
func TestDecideReusesAKeyHeaderLimitForAProposalNamingNoHeader(t *testing.T) {
	for name, testCase := range map[string]struct {
		provider string
		declared []string
		want     Outcome
	}{
		"the key headers":           {"openai", modelsdev.KeyHeaders(), Reuse},
		"one of them":               {"openai", []string{"authorization"}, Conflict},
		"another header":            {"openai", []string{"private-token"}, Conflict},
		"an unreviewed provider":    {"perplexity", modelsdev.KeyHeaders(), Conflict},
		"an unreviewed, normalized": {"cloudflareaigateway", modelsdev.KeyHeaders(), Conflict},
		"no provider":               {"", modelsdev.KeyHeaders(), Conflict},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			declared := proposedSpec()
			declared.HeaderFields = testCase.declared
			require.NoError(t, envsecret.WriteSecretSpec(paths.UserSlugConfigDir(testSlug), "KEY", declared))
			proposal := request(paths)
			proposal.Provider = testCase.provider

			decision, err := Decide(proposal)

			require.NoError(t, err)
			require.Equal(t, testCase.want, decision.Outcome)
		})
	}
}

// TestDecideJudgesAProposalNamingHeadersByThoseHeaders pins that a proposal
// naming headers is served by a declaration reaching all of them, and not by the
// key headers when it names another one.
func TestDecideJudgesAProposalNamingHeadersByThoseHeaders(t *testing.T) {
	for name, testCase := range map[string]struct {
		declared, proposed []string
		want               Outcome
	}{
		"a wider declaration":        {[]string{"authorization", "cookie"}, []string{"cookie"}, Reuse},
		"a narrower declaration":     {[]string{"authorization"}, []string{"authorization", "x-api-key"}, Conflict},
		"the key headers, not named": {modelsdev.KeyHeaders(), []string{"cookie"}, Conflict},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			declared := proposedSpec()
			declared.HeaderFields = testCase.declared
			require.NoError(t, envsecret.WriteSecretSpec(paths.UserSlugConfigDir(testSlug), "KEY", declared))
			proposal := request(paths)
			proposal.Spec.HeaderFields = testCase.proposed
			proposal.Provider = "openai"

			decision, err := Decide(proposal)

			require.NoError(t, err)
			require.Equal(t, testCase.want, decision.Outcome)
		})
	}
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

// TestDecideIgnoresTheProjectScope pins that this decision consults only user
// scopes; callers check project declarations separately.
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

// TestDecideSkipsUnrelatedFiles pins that a file outside the agent config
// dirs, a file that names a longer variable, Markdown prose, and a home/ file
// no home: entry provisions are not older references.
func TestDecideSkipsUnrelatedFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir(testSlug)
	writeFile(t, filepath.Join(slugDir, "notes", "readme.txt"), "${KEY}")
	writeFile(t, filepath.Join(slugDir, "opencode", "other.json"), `{"apiKey":"${KEY_TWO}","name":"KEYS","x":"$KEYS"}`)
	writeFile(t, filepath.Join(slugDir, "opencode", "skills", "x", "SKILL.md"), "Set ${KEY} first.")
	writeFile(t, filepath.Join(slugDir, "opencode", "skills", "x", "NOTES.markdown"), "Set ${KEY} first.")
	writeFile(t, filepath.Join(slugDir, "home", "unprovisioned.json"), `{"apiKey":"${KEY}"}`)

	decision, err := Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Write, decision.Outcome)
}

// TestDecideReadsOnlySubstitutionInAMovedHomeSource pins that the source of a
// home target the same transfer replaces does not refuse on its bare name: an
// exposed login store holds the key under its own field, not a reference to the
// binding. A substitution form there still refuses.
func TestDecideReadsOnlySubstitutionInAMovedHomeSource(t *testing.T) {
	const target = ".codex/auth.json"
	cases := map[string]struct {
		content string
		want    Outcome
	}{
		"the store's own field":      {`{"KEY":"sk-the-key"}`, Write},
		"a longer name":              {`{"KEYS":"${KEY_TWO}"}`, Write},
		"a placeholder":              {`{"KEY":"${KEY}"}`, Conflict},
		"a reference with a default": {`{"KEY":"${KEY:-none}"}`, Conflict},
		"a shell reference":          {`{"KEY":"$KEY"}`, Conflict},
		"opencode's reference":       {`{"KEY":"{env:KEY}"}`, Conflict},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			writeFile(t, filepath.Join(paths.UserConfigDir(), "config.yaml"), "home:\n  "+target+": home/store.json\n")
			writeFile(t, filepath.Join(paths.UserConfigDir(), "home", "store.json"), tc.content)

			decision, err := Decide(Request{
				Paths: paths, Slug: testSlug, EnvVar: "KEY", Spec: proposedSpec(),
				MovedHomeTargets: []string{target},
			})

			require.NoError(t, err, name)
			require.Equal(t, tc.want, decision.Outcome, name)
		})
	}
}

// TestDecideCountsABareNameInAnUnmovedHomeSource pins that only the moved
// target is read for substitution forms: another provisioned source that names
// the binding still refuses.
func TestDecideCountsABareNameInAnUnmovedHomeSource(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeFile(t, filepath.Join(paths.UserConfigDir(), "config.yaml"),
		"home:\n  .codex/auth.json: home/store.json\n  .codex/config.toml: home/config.toml\n")
	writeFile(t, filepath.Join(paths.UserConfigDir(), "home", "store.json"), `{"KEY":"sk-the-key"}`)
	writeFile(t, filepath.Join(paths.UserConfigDir(), "home", "config.toml"), `env_key = "KEY"`)

	decision, err := Decide(Request{
		Paths: paths, Slug: testSlug, EnvVar: "KEY", Spec: proposedSpec(),
		MovedHomeTargets: []string{".codex/auth.json"},
	})

	require.NoError(t, err)
	require.Equal(t, Conflict, decision.Outcome)
	require.Contains(t, decision.Reason, "config.toml")
}

// TestDecideDoesNotMoveADifferentlySpelledHomeTarget pins that a moved target
// is its exact manifest spelling: an entry that resolves to the same VM path
// but is spelled differently survives provisioning beside the replacement, so
// its source still refuses a bare name. Treating it as moved would let the
// secret in while the plaintext entry stays installed.
func TestDecideDoesNotMoveADifferentlySpelledHomeTarget(t *testing.T) {
	const target = ".codex/auth.json"
	for name, spelling := range map[string]string{
		"a trailing slash": target + "/",
		"a leading dot":    "./" + target,
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			writeFile(
				t,
				filepath.Join(paths.UserConfigDir(), "config.yaml"),
				"home:\n  "+spelling+": home/store.json\n",
			)
			writeFile(t, filepath.Join(paths.UserConfigDir(), "home", "store.json"), `{"KEY":"sk-the-key"}`)

			decision, err := Decide(Request{
				Paths: paths, Slug: testSlug, EnvVar: "KEY", Spec: proposedSpec(),
				MovedHomeTargets: []string{target},
			})

			require.NoError(t, err, name)
			require.Equal(t, Conflict, decision.Outcome, name)
			require.Contains(t, decision.Reason, "store.json", name)
		})
	}
}

// TestDecideCountsAFileTheTransferReplaces pins that a reference in a file the
// transfer is about to replace refuses too: if the replacement fails, the
// older content stays and the secret would activate it.
func TestDecideCountsAFileTheTransferReplaces(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeFile(t, filepath.Join(paths.UserSlugConfigDir(testSlug), "opencode2", "opencode.json"), `{"apiKey":"${KEY}"}`)

	decision, err := Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Conflict, decision.Outcome)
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
	writeFile(t, unreadable, "{}")
	failToOpen(t, unreadable)

	_, err = Decide(request(paths))

	require.ErrorIs(t, err, os.ErrPermission)
	require.ErrorContains(t, err, unreadable)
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
	failToOpen(t, unreadable)
	writeFile(t, filepath.Join(slugDir, "config.yaml"), "home:\n"+
		"  .local/bin/tool: "+large+"\n"+
		"  .dir: "+filepath.Join(sources, "dir")+"\n"+
		"  .unreadable.json: "+unreadable+"\n"+
		"  .missing: "+filepath.Join(sources, "missing")+"\n")

	decision, err := Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Write, decision.Outcome)

	writeFile(t, large, strings.Repeat("x", 17<<20)+" ${KEY}")

	decision, err = Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Conflict, decision.Outcome, "a large provisioned file is searched to its end")
	require.Contains(t, decision.Reason, large)
}

// TestOutcomeZeroValueIsNoOutcome pins that an unset Decision decides nothing.
func TestOutcomeZeroValueIsNoOutcome(t *testing.T) {
	require.NotContains(t, []Outcome{Write, Reuse, Conflict}, Outcome(0))
}

// redirectOpen makes the scan's read of path return content, so a non-regular
// path the scan must not read is told apart from one it reads.
func redirectOpen(t *testing.T, path, content string) {
	t.Helper()
	substitute := filepath.Join(t.TempDir(), "substitute")
	writeFile(t, substitute, content)
	restore := openFile
	openFile = func(name string) (io.ReadCloser, error) {
		if name == path {
			return restore(substitute)
		}
		return restore(name)
	}
	t.Cleanup(func() { openFile = restore })
}

// TestDecideReadsOnlyRegularFiles pins that a FIFO in an agent config dir or as
// a home: source is not read: opening one would block the scan.
func TestDecideReadsOnlyRegularFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir(testSlug)
	require.NoError(t, os.MkdirAll(filepath.Join(slugDir, "opencode"), 0o700))
	inConfig := filepath.Join(slugDir, "opencode", "pipe")
	require.NoError(t, syscall.Mkfifo(inConfig, 0o600))
	redirectOpen(t, inConfig, "${KEY}")
	asSource := filepath.Join(t.TempDir(), "source-pipe")
	require.NoError(t, syscall.Mkfifo(asSource, 0o600))
	writeFile(t, filepath.Join(slugDir, "config.yaml"), "home:\n  .pipe: "+asSource+"\n")

	decision, err := Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Write, decision.Outcome)

	require.NoError(t, os.Remove(inConfig))
	redirectOpen(t, asSource, "${KEY}")

	decision, err = Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Write, decision.Outcome)
}

// TestDecideReportsAConfigDirItCannotRead pins that a config dir path that
// cannot be inspected or listed refuses rather than reads as empty.
func TestDecideReportsAConfigDirItCannotRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir(testSlug)
	looping := filepath.Join(slugDir, "opencode")
	require.NoError(t, os.MkdirAll(slugDir, 0o700))
	require.NoError(t, os.Symlink(looping, looping))

	_, err := Decide(request(paths))

	require.ErrorIs(t, err, syscall.ELOOP)

	require.NoError(t, os.Remove(looping))
	require.NoError(t, os.MkdirAll(looping, 0o700))
	restore := readDir
	readDir = func(string) ([]os.DirEntry, error) { return nil, os.ErrPermission }
	t.Cleanup(func() { readDir = restore })

	_, err = Decide(request(paths))

	require.ErrorIs(t, err, os.ErrPermission)

	restoreResolve := resolveDir
	resolveDir = func(string) (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { resolveDir = restoreResolve })

	_, err = Decide(request(paths))

	require.ErrorIs(t, err, os.ErrNotExist)
}

// failingAfter reads content, then fails.
type failingAfter struct{ content *strings.Reader }

func (reader failingAfter) Read(buffer []byte) (int, error) {
	if reader.content.Len() == 0 {
		return 0, os.ErrPermission
	}
	return reader.content.Read(buffer)
}

// TestDecideReportsAConfigThatFailsPartway pins that a config whose read fails
// after content without a reference refuses, rather than reads as a clean
// no-match, while the same content read cleanly does not.
func TestDecideReportsAConfigThatFailsPartway(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	config := filepath.Join(paths.UserSlugConfigDir(testSlug), "opencode", "opencode.json")
	writeFile(t, config, "{}")

	decision, err := Decide(request(paths))

	require.NoError(t, err)
	require.Equal(t, Write, decision.Outcome)

	restore := openFile
	openFile = func(name string) (io.ReadCloser, error) {
		if name == config {
			return io.NopCloser(failingAfter{strings.NewReader("{}")}), nil
		}
		return restore(name)
	}
	t.Cleanup(func() { openFile = restore })

	_, err = Decide(request(paths))

	require.ErrorIs(t, err, os.ErrPermission)
	require.ErrorContains(t, err, config)
}

// TestDecideNamesTheFirstHomeSourceInOrder pins that the reported reference is
// stable across runs, though the home manifest is a map.
func TestDecideNamesTheFirstHomeSourceInOrder(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	sources := t.TempDir()
	var manifest strings.Builder
	manifest.WriteString("home:\n")
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		writeFile(t, filepath.Join(sources, name), "${KEY}")
		manifest.WriteString("  ." + name + ": " + filepath.Join(sources, name) + "\n")
	}
	writeFile(t, filepath.Join(paths.UserSlugConfigDir(testSlug), "config.yaml"), manifest.String())

	for range 20 {
		decision, err := Decide(request(paths))

		require.NoError(t, err)
		require.Contains(t, decision.Reason, filepath.Join(sources, "a"))
	}
}

// TestLockWaitNoticeNamesTheSlugConfig pins that the wait notice names the
// repository config the waiting writer saves to, without naming a holder it
// cannot know.
func TestLockWaitNoticeNamesTheSlugConfig(t *testing.T) {
	if got, want := LockWaitNotice("widget-abc"),
		"Waiting for another agents-sandbox run to finish saving to the widget-abc config…"; got != want {
		t.Errorf("LockWaitNotice = %q, want %q", got, want)
	}
}

// TestDecideStopsAtTheFirstReference pins that a reference refuses with its own
// reason, whatever a later part of the scope would fail on.
func TestDecideStopsAtTheFirstReference(t *testing.T) {
	brokenManifest := "home: ["
	for name, arrange := range map[string]func(t *testing.T, paths configpaths.ConfigPaths) string{
		"a later file in the directory": func(t *testing.T, paths configpaths.ConfigPaths) string {
			found := filepath.Join(paths.UserConfigDir(), "opencode", "a.json")
			writeFile(t, found, "$KEY")
			later := filepath.Join(paths.UserConfigDir(), "opencode", "b.json")
			require.NoError(t, os.Symlink(later, later))
			return found
		},
		"the manifest after an agent config": func(t *testing.T, paths configpaths.ConfigPaths) string {
			found := filepath.Join(paths.UserConfigDir(), "opencode", "a.json")
			writeFile(t, found, "$KEY")
			writeFile(t, filepath.Join(paths.UserConfigDir(), "config.yaml"), brokenManifest)
			return found
		},
		"a later scope after a home source": func(t *testing.T, paths configpaths.ConfigPaths) string {
			writeFile(t, filepath.Join(paths.UserConfigDir(), "config.yaml"), "home:\n  .tool.env: tool.env\n")
			found := filepath.Join(paths.UserConfigDir(), "tool.env")
			writeFile(t, found, "$KEY")
			later := agentConfigDirs(configpaths.ConfigScopes(paths, testSlug)[1])[0]
			require.NoError(t, os.MkdirAll(filepath.Dir(later), 0o700))
			require.NoError(t, os.Symlink(later, later))
			return found
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			found := arrange(t, paths)

			decision, err := Decide(Request{
				Paths: paths, Slug: testSlug, EnvVar: "KEY", Spec: proposedSpec(), MovedHomeTargets: nil,
			})

			require.NoError(t, err)
			require.Equal(t, Conflict, decision.Outcome)
			require.Contains(t, decision.Reason, found)
		})
	}
}
