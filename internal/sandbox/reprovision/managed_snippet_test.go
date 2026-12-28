package reprovision

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func TestPreviewManagedSnippetPlansTheProposedWriteInPrecedenceOrder(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	projectDir := filepath.Join(paths.ProjectConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	testutil.WriteFile(t, projectDir, "opencode.jsonc", `{"plugins":[]}`)
	// This config-family name is neither a snippet nor a mirror target.
	testutil.WriteFile(t, projectDir, "config.json", `{"plugins":["ignored@1"]}`)

	planned, err := previewOpencodeSnippet(t, t.TempDir())
	require.NoError(t, err)
	require.JSONEq(t, `{"plugins":[],"share":"manual"}`, string(planned.Merged))
	require.Empty(t, planned.Sibling)
	require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir("project"), "opencode2", "opencode.jsonc"))
}

func TestPreviewManagedSnippetIgnoresUnrelatedProvisioningSources(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	userDir := configpaths.Get().UserConfigDir()
	host := t.TempDir()
	testutil.WriteFile(t, userDir, "config.yaml", "home:\n  hook.sh:\n    source: hook-source.sh\n    hook: startup\n")
	hook := filepath.Join(userDir, "hook-source.sh")
	mirror := filepath.Join(userDir, "opencode2", "nested", "opencode.json")
	dropIn := filepath.Join(host, ".config", "opencode", "cache", "items.json")
	approvals := map[string]projectguard.Approval{}
	for _, source := range []string{hook, mirror, dropIn} {
		require.NoError(t, os.MkdirAll(filepath.Dir(source), 0o700))
		testutil.WriteFile(t, filepath.Dir(source), filepath.Base(source), "changed")
		// A guarded read fails regardless of filesystem permissions.
		approvals[source] = projectguard.ApprovalOf([]byte("approved"))
	}
	t.Cleanup(projectguard.Install(nil, approvals))
	original := evalProvisionRules
	t.Cleanup(func() { evalProvisionRules = original })
	evalProvisionRules = func([]agent.ProvisionRule, string, string, func(string, []byte, os.FileMode) error) (int, error) {
		return 0, errors.New("preview must not invoke the drop-in loader")
	}

	planned, err := previewOpencodeSnippet(t, host)
	require.NoError(t, err)
	require.Empty(t, planned.Sibling)
	require.NoError(t, projectguard.Violation())
}

func TestPreviewManagedSnippetChecksSiblingMetadata(t *testing.T) {
	for _, sourceKind := range []string{
		"host sibling", "home sibling", "overridden home source", "host symlink loop", "home symlink loop",
		"dangling host sibling", "dangling home sibling",
	} {
		t.Run(sourceKind, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			host := t.TempDir()
			const sibling = "opencode.json"
			const homeDefinition = "home:\n  .config/opencode/opencode.json:\n    source: sibling.json\n"
			source := filepath.Join(host, ".config", "opencode", sibling)
			switch sourceKind {
			case "home sibling", "overridden home source", "home symlink loop", "dangling home sibling":
				testutil.WriteFile(t, paths.UserConfigDir(), "config.yaml", homeDefinition)
				source = filepath.Join(paths.UserConfigDir(), "sibling.json")
			}
			require.NoError(t, os.MkdirAll(filepath.Dir(source), 0o700))
			switch sourceKind {
			case "host symlink loop", "home symlink loop":
				require.NoError(t, os.Symlink(filepath.Base(source), source))
			case "dangling host sibling", "dangling home sibling":
				require.NoError(
					t,
					os.Symlink(
						filepath.Join(paths.UserSlugConfigDir("project"), "opencode2", "opencode.jsonc"),
						source,
					),
				)
			default:
				testutil.WriteFile(t, filepath.Dir(source), filepath.Base(source), "changed")
				t.Cleanup(projectguard.Install(nil, map[string]projectguard.Approval{
					source: projectguard.ApprovalOf([]byte("approved")),
				}))
			}
			if sourceKind == "overridden home source" {
				projectDir := paths.ProjectConfigDir()
				require.NoError(t, os.MkdirAll(projectDir, 0o700))
				testutil.WriteFile(t, projectDir, "config.yaml", homeDefinition)
			}

			planned, err := previewOpencodeSnippet(t, host)
			require.NoError(t, err)
			require.Equal(t, sibling, planned.Sibling)
			require.NoError(t, projectguard.Violation())
		})
	}
}

func TestPreviewManagedSnippetChecksHomeSiblingSourcedFromTheProposedWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	file := filepath.Join(paths.UserSlugConfigDir("project"), "opencode2", "opencode.jsonc")
	require.NoFileExists(t, file)
	testutil.WriteFile(t, paths.UserConfigDir(), "config.yaml",
		"home:\n  .config/opencode/opencode.json:\n    source: "+file+"\n")

	planned, err := previewOpencodeSnippet(t, t.TempDir())
	require.NoError(t, err)
	require.Equal(t, "opencode.json", planned.Sibling)
	require.NoFileExists(t, file)
}

func previewOpencodeSnippet(t *testing.T, host string) (ManagedSnippetPreview, error) {
	t.Helper()
	paths := configpaths.Get()
	const slug = "project"
	profile, ok := agent.Lookup("opencode2")
	require.True(t, ok)
	file := filepath.Join(paths.UserSlugConfigDir(slug), profile.ConfigDirName(), "opencode.jsonc")
	return PreviewManagedSnippet(agent.Resolve(profile), configpaths.ConfigScopes(paths, slug), host, file,
		[]byte(`{"plugins":["one@1"],"share":"manual"}`))
}

func TestPotentialDropInFollowsTheDropInWalk(t *testing.T) {
	const vmHome = "/home/dev"
	sibling := filepath.Join(vmHome, "tool", "nested", "tool.json")
	all := agent.ProvisionRule{Dir: "tool", Patterns: []string{"nested/", "tool.json"}}
	writeHostFile := func(t *testing.T, host, relative string) {
		t.Helper()
		path := filepath.Join(host, relative)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		testutil.WriteFile(t, filepath.Dir(path), filepath.Base(path), "{}")
	}
	present := func(t *testing.T, host string) { writeHostFile(t, host, "tool/nested/tool.json") }
	for name, testCase := range map[string]struct {
		rule    agent.ProvisionRule
		sibling string
		arrange func(t *testing.T, host string)
		want    bool
		fails   bool
	}{
		"selected file": {rule: all, sibling: sibling, arrange: present, want: true},
		"absent file":   {rule: all, sibling: sibling, arrange: func(*testing.T, string) {}},
		"rule without a directory": {
			rule:    agent.ProvisionRule{Patterns: []string{"tool/", "tool.json"}},
			sibling: sibling, arrange: present,
		},
		"sibling outside the rule directory": {
			rule:    agent.ProvisionRule{Dir: "other", Patterns: []string{"*"}},
			sibling: sibling,
			arrange: func(t *testing.T, host string) {
				present(t, host)
				require.NoError(t, os.MkdirAll(filepath.Join(host, "other"), 0o700))
			},
		},
		"file not selected": {
			rule:    agent.ProvisionRule{Dir: "tool", Patterns: []string{"nested/", "!tool.json"}},
			sibling: sibling, arrange: present,
		},
		"excluded parent directory": {
			rule:    agent.ProvisionRule{Dir: "tool", Patterns: []string{"tool.json"}},
			sibling: sibling, arrange: present,
		},
		"symlinked parent directory": {
			rule: all, sibling: sibling,
			arrange: func(t *testing.T, host string) {
				writeHostFile(t, host, "elsewhere/tool.json")
				require.NoError(t, os.MkdirAll(filepath.Join(host, "tool"), 0o700))
				require.NoError(t, os.Symlink(filepath.Join(host, "elsewhere"), filepath.Join(host, "tool", "nested")))
			},
		},
		"unreadable parent": {
			rule: all, sibling: sibling, fails: true,
			arrange: func(t *testing.T, host string) { writeHostFile(t, host, "tool") },
		},
		"directory at the sibling path": {
			rule: all, sibling: sibling,
			arrange: func(t *testing.T, host string) {
				writeHostFile(t, host, "tool/nested/tool.json/child")
			},
		},
		"approved file that is gone": {
			rule: all, sibling: sibling, fails: true,
			arrange: func(t *testing.T, host string) {
				require.NoError(t, os.MkdirAll(filepath.Join(host, "tool", "nested"), 0o700))
				approveGoneFile(t, filepath.Join(host, "tool", "nested", "tool.json"))
			},
		},
		"approved parent that is gone": {
			rule: all, sibling: sibling, fails: true,
			arrange: func(t *testing.T, host string) {
				approveGoneFile(t, filepath.Join(host, "tool", "nested", "tool.json"))
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			host := t.TempDir()
			testCase.arrange(t, host)

			got, err := configSubject{vmHome: vmHome}.potentialDropIn(testCase.rule, testCase.sibling, host)

			require.Equal(t, testCase.fails, err != nil, "error: %v", err)
			require.Equal(t, testCase.want, got)
		})
	}
}

func approveGoneFile(t *testing.T, path string) {
	t.Helper()
	t.Cleanup(projectguard.Install(nil, map[string]projectguard.Approval{
		path: projectguard.ApprovalOf([]byte("approved")),
	}))
}

func TestPreviewManagedSnippetReportsAHomeDefinitionItCannotUse(t *testing.T) {
	for name, definition := range map[string]string{
		"unreadable manifest":           "home: [broken",
		"target over the merged config": "home:\n  .config/opencode/opencode.jsonc:\n    source: sibling.json\n",
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", definition)

			planned, err := previewOpencodeSnippet(t, t.TempDir())

			require.Error(t, err)
			require.Empty(t, planned.Merged)
		})
	}
}

// configPathMerger is a merger whose merged config lives at path.
type configPathMerger struct{ path string }

func (configPathMerger) SnippetPattern() string       { return "opencode*.json*" }
func (m configPathMerger) VMConfigPath(string) string { return m.path }
func (configPathMerger) ConfigFileNames() []string    { return []string{"opencode.json"} }

func TestPreviewManagedSnippetReportsWhatItCannotPlan(t *testing.T) {
	for name, testCase := range map[string]struct {
		agent   agent.Resolved
		content string
		want    string
	}{
		"invalid config dir": {
			agent: agent.Resolved{Profile: invalidConfigDirAgent{}}, content: `{}`, want: "invalid config dir name",
		},
		"merge that cannot be encoded": {
			agent: agent.Resolved{
				Profile: plainAgent{}, ConfigMerger: configPathMerger{path: "/home/dev/config.toml"},
			},
			content: `{"values":[null]}`, want: "merge agent config",
		},
		"merged config outside the home": {
			agent: agent.Resolved{
				Profile: plainAgent{}, ConfigMerger: configPathMerger{path: "relative/opencode.jsonc"},
			},
			content: `{}`, want: "derive reserved home target",
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			file := filepath.Join(paths.UserSlugConfigDir("project"), "plain", "opencode.jsonc")

			planned, err := PreviewManagedSnippet(testCase.agent, configpaths.ConfigScopes(paths, "project"),
				t.TempDir(), file, []byte(testCase.content))

			require.ErrorContains(t, err, testCase.want)
			require.Empty(t, planned.Sources)
		})
	}
}

func TestPreviewManagedSnippetReportsADropInItCannotCheck(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	host := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(host, ".config", "opencode"), 0o700))
	approveGoneFile(t, filepath.Join(host, ".config", "opencode", "opencode.json"))

	_, err := previewOpencodeSnippet(t, host)

	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

func TestPotentialDropInReportsPathsItCannotInspect(t *testing.T) {
	rule := agent.ProvisionRule{Dir: "tool", Patterns: []string{"*"}}
	t.Run("relative home", func(t *testing.T) {
		present, err := configSubject{vmHome: "relative"}.potentialDropIn(rule, "/home/dev/tool/a.json", t.TempDir())

		require.Error(t, err)
		require.False(t, present)
	})
	t.Run("name the host cannot stat", func(t *testing.T) {
		host := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(host, "tool"), 0o700))
		sibling := "/home/dev/tool/" + strings.Repeat("a", 300)

		present, err := configSubject{vmHome: "/home/dev"}.potentialDropIn(rule, sibling, host)

		require.ErrorIs(t, err, syscall.ENAMETOOLONG)
		require.False(t, present)
	})
}

func TestDeclaresHomeFile(t *testing.T) {
	for name, test := range map[string]struct {
		config string
		want   bool
		fails  bool
	}{
		"no home entry":            {config: ""},
		"a listed file, no source": {config: "home:\n  .config/opencode/opencode.json:\n    source: absent.json\n", want: true},
		"another file":             {config: "home:\n  .config/opencode/tui.json:\n    source: absent.json\n"},
		"a config that fails":      {config: "home: [broken", fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			dir := configpathstest.CreateDir(configpaths.Get().UserConfigDir())
			testutil.WriteFile(t, dir, "config.yaml", test.config)
			profile, _ := agent.Lookup("opencode2")

			got, err := DeclaresHomeFile(agent.Resolve(profile), configpaths.ConfigScopes(configpaths.Get(), ""),
				[]string{".config/opencode/opencode.json"})

			if got != test.want || (err != nil) != test.fails {
				t.Errorf("DeclaresHomeFile = %v, %v; want %v, error %v", got, err, test.want, test.fails)
			}
		})
	}
}
