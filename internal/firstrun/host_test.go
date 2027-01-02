package firstrun

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// piModelsRelPath is pi's models file, home-relative.
const piModelsRelPath = ".pi/agent/models.json"

// provisionProfile is a test agent with a host provision rule set.
type provisionProfile struct {
	rules []agent.ProvisionRule
}

func (provisionProfile) Name() string          { return "provision-stub" }
func (provisionProfile) ConfigDirName() string { return "provision-stub" }
func (provisionProfile) Experimental() bool    { return false }

func (provisionProfile) ImageSpec() agent.ImageSpec { return agent.ImageSpec{} }

func (p provisionProfile) ProvisionRules() []agent.ProvisionRule { return p.rules }

// plainProfile is a test agent that declares no host provision rules.
type plainProfile struct{}

func (plainProfile) Name() string               { return "plain-stub" }
func (plainProfile) ConfigDirName() string      { return "plain-stub" }
func (plainProfile) Experimental() bool         { return false }
func (plainProfile) ImageSpec() agent.ImageSpec { return agent.ImageSpec{} }

// mergingProvisionProfile is a registered provisioner that also declares a
// ConfigMerger, so the seedable predicate's snippet-name check is exercised for
// a known agent instead of short-circuiting on an unknown name.
type mergingProvisionProfile struct {
	rules []agent.ProvisionRule
}

func (mergingProvisionProfile) Name() string               { return "merging-provision-stub" }
func (mergingProvisionProfile) ConfigDirName() string      { return "merging-provision-stub" }
func (mergingProvisionProfile) Experimental() bool         { return false }
func (mergingProvisionProfile) ImageSpec() agent.ImageSpec { return agent.ImageSpec{} }
func (m mergingProvisionProfile) ProvisionRules() []agent.ProvisionRule {
	return m.rules
}
func (mergingProvisionProfile) SnippetPattern() string { return "config*.toml" }
func (mergingProvisionProfile) VMConfigPath(home string) string {
	return filepath.Join(home, "config.toml")
}
func (mergingProvisionProfile) ConfigFileNames() []string { return []string{"config.toml"} }

// TestHostFilesExcludesANonMergeableKnownFormatFile pins that the probe's
// snippet-name check is load-bearing for a known agent: a known-format file the
// agent's merge never reads is left out, so the offer names only files the seed
// would actually copy.
func TestHostFilesExcludesANonMergeableKnownFormatFile(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/widget/config.toml", "model = \"x\"\n")
	writeHostFile(t, hostHome, ".config/widget/settings.json", `{"a":1}`)
	agent.Register(mergingProvisionProfile{})
	a := mergingProvisionProfile{rules: []agent.ProvisionRule{
		{Dir: ".config/widget", Patterns: []string{"**"}},
	}}

	files, _ := HostFiles(a, hostHome, true)

	want := []string{filepath.Join(hostHome, ".config/widget/config.toml")}
	if diff := cmp.Diff(want, files); diff != "" {
		t.Errorf("HostFiles = %v, want only the mergeable config %v (-want +got):\n%s", files, want, diff)
	}
}

// TestHostFilesPrunesUnselectedDirectoriesAndFiles pins the walk's rule
// mirroring: an empty-Dir rule is skipped, a directory the pattern does not
// select is pruned rather than descended, and a non-selected file is skipped, so
// the probe matches what agent.EvalProvisionRules would copy.
func TestHostFilesPrunesUnselectedDirectoriesAndFiles(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/widget/a.json", `{"a":1}`)
	writeHostFile(t, hostHome, ".config/widget/sub/b.json", `{"b":2}`)
	writeHostFile(t, hostHome, ".config/widget/notes.txt", "notes")
	a := provisionProfile{rules: []agent.ProvisionRule{
		{Dir: "", Patterns: []string{"**"}},
		{Dir: ".config/widget", Patterns: []string{"*.json"}},
	}}

	files, _ := HostFiles(a, hostHome, true)

	want := []string{filepath.Join(hostHome, ".config/widget/a.json")}
	if diff := cmp.Diff(want, files); diff != "" {
		t.Errorf("HostFiles = %v, want only the selected top-level JSON %v (-want +got):\n%s", files, want, diff)
	}
}

// TestHostFilesExcludesConfigNamedFilesInsideContentTrees pins that the probe no
// longer walks the provisioned content trees: a config-shaped file inside one (a
// codex skill bundling config.toml, a qwen skill or command shipping
// settings.json) is not reported as seedable setup, so the seed, which writes
// under the config dir by base name, cannot overwrite the agent's real config
// with it. opencode2 declares a broad "**" rule rather than named trees, so its
// nested config-named files must be excluded by the broad-glob narrowing. The
// top-level config file is still reported.
func TestHostFilesExcludesConfigNamedFilesInsideContentTrees(t *testing.T) {
	cases := []struct {
		agentName string
		topLevel  string
		nested    []string
	}{
		{
			agentName: "codex",
			topLevel:  ".codex/config.toml",
			nested:    []string{".codex/skills/foo/config.toml"},
		},
		{
			agentName: "pi",
			topLevel:  ".pi/agent/settings.json",
			nested:    []string{".pi/agent/skills/foo/settings.json", ".pi/agent/extensions/foo/settings.json"},
		},
		{
			agentName: "opencode2",
			topLevel:  ".config/opencode/opencode.json",
			nested: []string{
				".config/opencode/skills/foo/opencode.json",
				".config/opencode/themes/mytheme.json",
				".config/opencode/plugins/plugin.json",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.agentName, func(t *testing.T) {
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, tc.topLevel, "top")
			for _, rel := range tc.nested {
				writeHostFile(t, hostHome, rel, "nested")
			}
			a, ok := agent.Lookup(tc.agentName)
			if !ok {
				t.Fatalf("%s is not registered", tc.agentName)
			}

			files, _ := HostFiles(a, hostHome, true)

			want := []string{filepath.Join(hostHome, filepath.FromSlash(tc.topLevel))}
			if diff := cmp.Diff(want, files); diff != "" {
				t.Errorf("HostFiles = %v, want only the top-level config %v (-want +got):\n%s", files, want, diff)
			}
		})
	}
}

// TestHostFilesFindsProvisionedConfig pins that the probe returns the host-side
// paths of the single launcher-managed files the agent's provision rule selects,
// sorted, with a non-empty source hash. A broad "**" rule is narrowed to the
// rule dir's top level, so a nested file it also selects is not reported.
func TestHostFilesFindsProvisionedConfig(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/widget/a.json", `{"a":1}`)
	writeHostFile(t, hostHome, ".config/widget/nested/b.json", `{"b":2}`)

	a := provisionProfile{rules: []agent.ProvisionRule{
		{Dir: ".config/widget", Patterns: []string{"**"}},
	}}

	files, sourceHash := HostFiles(a, hostHome, true)

	want := []string{
		filepath.Join(hostHome, ".config/widget/a.json"),
	}
	if diff := cmp.Diff(want, files); diff != "" {
		t.Errorf("HostFiles = %v, want the top-level config only %v (-want +got):\n%s", files, want, diff)
	}
	if sourceHash == "" {
		t.Error("HostFiles returned an empty source hash for non-empty host config")
	}
}

// TestHostFilesEnumeratesAUnitMemberTheRulesLeaveOut pins that the strict probe
// reads pi's models.json and mcp.json even though pi's drop-in rules name them
// nowhere: they are unit members the seed reviews whole, so a host with only
// one of them gets the offer. Without the strict switch, and with the files
// absent, nothing is enumerated.
func TestHostFilesEnumeratesAUnitMemberTheRulesLeaveOut(t *testing.T) {
	pi, ok := agent.Lookup("pi")
	require.True(t, ok, "pi is registered")

	hostHome := t.TempDir()
	writeHostFile(t, hostHome, piModelsRelPath, `{"providers":{}}`)
	writeHostFile(t, hostHome, ".pi/agent/mcp.json", `{"mcpServers":{}}`)
	writeHostFile(t, hostHome, ".pi/agent/settings.json", `{"theme":"dark"}`)

	files, hash := HostFiles(pi, hostHome, true)
	want := []string{
		filepath.Join(hostHome, ".pi/agent/mcp.json"),
		filepath.Join(hostHome, ".pi/agent/models.json"),
		filepath.Join(hostHome, ".pi/agent/settings.json"),
	}
	if diff := cmp.Diff(want, files); diff != "" {
		t.Errorf("HostFiles (-want +got):\n%s", diff)
	}
	require.NotEmpty(t, hash)

	// Without the strict switch, and with the files absent, the unit members
	// are not enumerated: the heuristic seed has no review for them.
	_, nonStrict := HostFiles(pi, t.TempDir(), false)
	require.Empty(t, nonStrict)
	_, noFile := HostFiles(pi, t.TempDir(), true)
	require.Empty(t, noFile)
}

// TestHostFilesSealsAnOverCapUnitMember pins that a unit member over the read
// cap is enumerated like a rule-selected one: the seed refuses a unit with an
// unreadable member, so the probe must not hide it behind a size skip.
func TestHostFilesSealsAnOverCapUnitMember(t *testing.T) {
	pi, ok := agent.Lookup("pi")
	require.True(t, ok, "pi is registered")

	hostHome := t.TempDir()
	writeHostFile(t, hostHome, piModelsRelPath, strings.Repeat("x", int(readback.MaxHashedBytes)+1))

	files, _ := HostFiles(pi, hostHome, true)
	require.Equal(t, []string{filepath.Join(hostHome, piModelsRelPath)}, files)
}

// TestHostFilesEnumeratesASymlinkedUnitMember pins that a unit member reached
// through a symlink to a regular file is enumerated like a rule-selected one,
// which follows the link: the same read path reaches both, so a host whose
// models.json links into a dotfiles tree still gets the offer.
func TestHostFilesEnumeratesASymlinkedUnitMember(t *testing.T) {
	pi, ok := agent.Lookup("pi")
	require.True(t, ok, "pi is registered")

	hostHome := t.TempDir()
	writeHostFile(t, hostHome, "dotfiles/pi/models.json", `{"providers":{}}`)
	require.NoError(t, os.MkdirAll(filepath.Join(hostHome, ".pi/agent"), 0o750))
	// The link is the relative spelling a dotfiles setup would write, so its
	// resolution stays inside the home.
	require.NoError(t, os.Symlink("../../dotfiles/pi/models.json", filepath.Join(hostHome, piModelsRelPath)))

	files, hash := HostFiles(pi, hostHome, true)

	require.Equal(t, []string{filepath.Join(hostHome, piModelsRelPath)}, files)
	require.NotEmpty(t, hash)
}

// TestHostFilesWithholdsClaudeCodeSettings pins that a host
// ~/.claude/settings.json is not seedable: it can hold credentials in shapes
// the seed cannot classify (custom auth headers, a proxy URL with userinfo,
// hook commands), so the heuristic seed withholds it; the strict transfer reviews it.
func TestHostFilesWithholdsClaudeCodeSettings(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/settings.json", `{"env":{"ANTHROPIC_CUSTOM_HEADERS":"x-api-key: sk-x"}}`)
	claude, ok := agent.Lookup("claude-code")
	if !ok {
		t.Fatal("claude-code is not registered")
	}

	files, sourceHash := HostFiles(claude, hostHome, false)

	if len(files) != 0 || sourceHash != "" {
		t.Errorf("HostFiles = %v (%q), want the host settings.json withheld", files, sourceHash)
	}
}

// TestHostFilesEmptyForAnAgentWithoutHostSetup pins that an agent declaring no
// provision rules (or none at all) yields no files and no hash, so the caller
// omits "learn from my host setup".
func TestHostFilesEmptyForAnAgentWithoutHostSetup(t *testing.T) {
	files, sourceHash := HostFiles(plainProfile{}, t.TempDir(), true)
	if len(files) != 0 {
		t.Errorf("HostFiles = %v, want no files for an agent without host setup", files)
	}
	if sourceHash != "" {
		t.Errorf("sourceHash = %q, want empty for an agent without host setup", sourceHash)
	}
}

// TestHostSourceHashChangesWithContent pins that editing a host config file
// changes the source hash, so a recorded decision re-arms.
func TestHostSourceHashChangesWithContent(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/widget/a.json", `{"a":1}`)
	a := provisionProfile{rules: []agent.ProvisionRule{
		{Dir: ".config/widget", Patterns: []string{"**"}},
	}}

	_, before := HostFiles(a, hostHome, true)
	writeHostFile(t, hostHome, ".config/widget/a.json", `{"a":2}`)
	_, after := HostFiles(a, hostHome, true)

	if before == after {
		t.Errorf("source hash %q did not change when a host file's content did", before)
	}
}

// TestHostSourceHashIndependentOfHostHome pins that the hash covers the
// home-relative path, not the absolute host path: the same config under two
// different homes hashes the same, so a decision survives a moved home.
func TestHostSourceHashIndependentOfHostHome(t *testing.T) {
	a := provisionProfile{rules: []agent.ProvisionRule{
		{Dir: ".config/widget", Patterns: []string{"**"}},
	}}
	firstHome := t.TempDir()
	secondHome := t.TempDir()
	writeHostFile(t, firstHome, ".config/widget/a.json", `{"a":1}`)
	writeHostFile(t, secondHome, ".config/widget/a.json", `{"a":1}`)

	_, firstHash := HostFiles(a, firstHome, true)
	_, secondHash := HostFiles(a, secondHome, true)

	if firstHash != secondHash {
		t.Errorf("source hash depends on the host home: %q != %q", firstHash, secondHash)
	}
}

// TestHostFilesExcludesCredentialStore pins the P2 fix: a login credential store
// the provision walk selects is not part of the set the seed would read, so the
// host probe does not report it as seedable setup. opencode's auth.json is the
// churny OAuth store the finding names.
func TestHostFilesExcludesCredentialStore(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".local/share/opencode/auth.json", `{"openai":{"type":"api","key":"sk-a"}}`)
	a := provisionProfile{rules: []agent.ProvisionRule{
		{Dir: ".local/share/opencode", Patterns: []string{"auth.json"}},
	}}

	files, sourceHash := HostFiles(a, hostHome, true)

	if len(files) != 0 || sourceHash != "" {
		t.Fatalf("HostFiles = %v, hash = %q; a credential store must not be seedable", files, sourceHash)
	}
}

// TestHostSourceHashIgnoresCredentialStoreChurn pins the consequence: a token
// refresh in the credential store does not change the source hash, so a user who
// chose "Configure it myself" is not re-offered the menu; a change to a
// mergeable config file still re-arms it.
func TestHostSourceHashIgnoresCredentialStoreChurn(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/widget/config.json", `{"a":1}`)
	writeHostFile(t, hostHome, ".local/share/opencode/auth.json", `{"token":"one"}`)
	a := provisionProfile{rules: []agent.ProvisionRule{
		{Dir: ".config/widget", Patterns: []string{"**"}},
		{Dir: ".local/share/opencode", Patterns: []string{"auth.json"}},
	}}

	files, before := HostFiles(a, hostHome, true)
	if len(files) != 1 {
		t.Fatalf("HostFiles = %v, want only the mergeable config", files)
	}
	writeHostFile(t, hostHome, ".local/share/opencode/auth.json", `{"token":"two"}`)
	if _, afterCredentialChange := HostFiles(a, hostHome, true); before != afterCredentialChange {
		t.Errorf("a credential-store change re-armed the decision: %q != %q", before, afterCredentialChange)
	}
	writeHostFile(t, hostHome, ".config/widget/config.json", `{"a":2}`)
	if _, afterConfigChange := HostFiles(a, hostHome, true); before == afterConfigChange {
		t.Errorf("a config-content change did not re-arm the decision: %q", before)
	}
}

// TestHostFilesExcludesNonConfigFormats pins that a file under a broad "**" rule
// that no config format's extension matches is not seedable setup and is left out
// of the file list and hash.
func TestHostFilesExcludesNonConfigFormats(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/widget/a.json", `{"a":1}`)
	writeHostFile(t, hostHome, ".config/widget/README.md", "notes")
	a := provisionProfile{rules: []agent.ProvisionRule{
		{Dir: ".config/widget", Patterns: []string{"**"}},
	}}

	files, _ := HostFiles(a, hostHome, true)

	want := []string{filepath.Join(hostHome, ".config/widget/a.json")}
	if diff := cmp.Diff(want, files); diff != "" {
		t.Errorf("HostFiles = %v, want only the JSON config %v (-want +got):\n%s", files, want, diff)
	}
}

// TestHostFilesSkipsOverCapFile pins the bounded read: a file larger than the
// read-back cap is not loaded and not reported, while a companion seedable file
// is. Before the fix the uncapped walk retained the large file's bytes.
func TestHostFilesSkipsOverCapFile(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/widget/a.json", `{"a":1}`)
	writeHostFile(t, hostHome, ".config/widget/big.json", strings.Repeat("x", readback.MaxHashedBytes+1))
	a := provisionProfile{rules: []agent.ProvisionRule{
		{Dir: ".config/widget", Patterns: []string{"**"}},
	}}

	files, sourceHash := HostFiles(a, hostHome, true)

	want := []string{filepath.Join(hostHome, ".config/widget/a.json")}
	if diff := cmp.Diff(want, files); diff != "" {
		t.Errorf("HostFiles = %v, want the small seedable config only %v (-want +got):\n%s", files, want, diff)
	}
	if sourceHash == "" {
		t.Error("the seedable small file must still produce a non-empty hash")
	}
}

// TestHostSourceHashIndependentOfRuleOrder pins that neither the file list nor
// the source hash depends on the order the agent's provision rules are declared
// in. The walk concatenates files rule by rule, so a multi-rule agent whose
// rules are declared in reverse lexical order must still hash the same as its
// forward declaration — the probe sorts before hashing. It fails if the sort is
// removed.
func TestHostSourceHashIndependentOfRuleOrder(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/a/a.json", `{"a":1}`)
	writeHostFile(t, hostHome, ".config/z/z.json", `{"z":1}`)

	zRule := agent.ProvisionRule{Dir: ".config/z", Patterns: []string{"**"}}
	aRule := agent.ProvisionRule{Dir: ".config/a", Patterns: []string{"**"}}

	forwardFiles, forwardHash := HostFiles(provisionProfile{rules: []agent.ProvisionRule{aRule, zRule}}, hostHome, true)
	reverseFiles, reverseHash := HostFiles(provisionProfile{rules: []agent.ProvisionRule{zRule, aRule}}, hostHome, true)

	if forwardHash != reverseHash {
		t.Errorf("source hash depends on provision-rule order: %q != %q", reverseHash, forwardHash)
	}
	if diff := cmp.Diff(forwardFiles, reverseFiles); diff != "" {
		t.Errorf(
			"host file order depends on provision-rule order: %v != %v (-want +got):\n%s",
			reverseFiles,
			forwardFiles,
			diff,
		)
	}
}

// TestHostFilesContinuesPastAnOverCapFile pins that an over-cap file is skipped
// rather than ending the walk: a companion file the walk reaches after it is
// still reported. The over-cap file sorts first so a `break` would drop the
// companion.
func TestHostFilesContinuesPastAnOverCapFile(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/widget/0big.json", strings.Repeat("x", readback.MaxHashedBytes+1))
	writeHostFile(t, hostHome, ".config/widget/a.json", `{"a":1}`)
	a := provisionProfile{rules: []agent.ProvisionRule{
		{Dir: ".config/widget", Patterns: []string{"**"}},
	}}

	files, _ := HostFiles(a, hostHome, true)

	want := []string{filepath.Join(hostHome, ".config/widget/a.json")}
	if diff := cmp.Diff(want, files); diff != "" {
		t.Errorf(
			"HostFiles = %v, want the seedable file after the skipped over-cap one %v (-want +got):\n%s",
			files,
			want,
			diff,
		)
	}
}

// TestHostSourceHashCoversTheRelativePath pins that the hash feeds each file's
// home-relative path, not only its content: two homes whose only config has the
// same content but a different relative path hash differently.
func TestHostSourceHashCoversTheRelativePath(t *testing.T) {
	a := provisionProfile{rules: []agent.ProvisionRule{
		{Dir: ".config/widget", Patterns: []string{"**"}},
	}}
	firstHome := t.TempDir()
	secondHome := t.TempDir()
	writeHostFile(t, firstHome, ".config/widget/a.json", `{"a":1}`)
	writeHostFile(t, secondHome, ".config/widget/b.json", `{"a":1}`)

	_, firstHash := HostFiles(a, firstHome, true)
	_, secondHash := HostFiles(a, secondHome, true)

	if firstHash == secondHash {
		t.Errorf("source hash %q ignored the relative path", firstHash)
	}
}

// TestHostSourceHashIsStableForAKnownSet pins the digest scheme: a fixed file
// set hashes to a fixed value. The digest covers the length-prefixed relative
// path and content, so this fails if the length prefix or its width changes.
func TestHostSourceHashIsStableForAKnownSet(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/widget/a.json", `{"a":1}`)
	a := provisionProfile{rules: []agent.ProvisionRule{
		{Dir: ".config/widget", Patterns: []string{"**"}},
	}}

	_, hash := HostFiles(a, hostHome, true)

	const want = "dc62cd6a2573f2dff3cb628889f54d92a91afd8c7e859f0d71b658bd6e1cf118"
	if hash != want {
		t.Errorf("source hash = %q, want the pinned digest %q", hash, want)
	}
}

// TestSelectHostPathsNarrowsBroadGlobToTopLevel pins the walk's broad-glob
// narrowing: a "**" rule selects every nested file, but only the rule dir's
// top-level files are managed, so the walk reports the top-level file and prunes
// the nested directory rather than descending it.
func TestSelectHostPathsNarrowsBroadGlobToTopLevel(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/widget/a.json", `{"a":1}`)
	writeHostFile(t, hostHome, ".config/widget/sub/b.json", `{"b":2}`)
	rule := agent.ProvisionRule{Dir: ".config/widget", Patterns: []string{"**"}}

	paths := selectHostPaths(rule, hostHome)

	want := []string{
		filepath.Join(hostHome, ".config/widget/a.json"),
	}
	if diff := cmp.Diff(want, paths); diff != "" {
		t.Errorf("selectHostPaths = %v, want only the top-level managed file %v (-want +got):\n%s", paths, want, diff)
	}
}

func TestHostFilesKeepsEveryTransferUnitMember(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.json",
		`{"permission":{"edit":"deny"}}`)
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc",
		`{"x":"`+strings.Repeat("a", readback.MaxHashedBytes)+`"}`)
	// A host config.json shares the agent's config directory but is no longer a
	// unit member: opencode2 (v2.6.6) does not read it.
	writeHostFile(t, hostHome, ".config/opencode/config.json", `{"permission":{"edit":"deny"}}`)
	a, ok := agent.Lookup("opencode2")
	require.True(t, ok)

	files, digest := HostFiles(a, hostHome, true)

	require.Equal(t, []string{
		filepath.Join(hostHome, ".config/opencode/opencode.json"),
		filepath.Join(hostHome, ".config/opencode/opencode.jsonc"),
	}, files, "an over-cap member stays in the unit")
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc",
		`{"y":"`+strings.Repeat("a", readback.MaxHashedBytes)+`"}`)
	_, again := HostFiles(a, hostHome, true)
	require.Equal(t, digest, again, "an over-cap member hashes as unreadable, not by its content")
}

// TestHostFilesWithoutTheStrictSwitchSelectsOnlySeedableFiles pins that the
// transfer unit exists only on the strict path: with the switch off,
// opencode2's config.json, a family name the unit excludes on every path, is
// not a host file.
func TestHostFilesWithoutTheStrictSwitchSelectsOnlySeedableFiles(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/config.json", `{"permission":{"edit":"deny"}}`)
	writeHostFile(t, hostHome, ".config/opencode/opencode.json", `{"share":"disabled"}`)
	a, ok := agent.Lookup("opencode2")
	require.True(t, ok)

	files, _ := HostFiles(a, hostHome, false)

	require.Equal(t, []string{filepath.Join(hostHome, ".config/opencode/opencode.json")}, files)
}

func TestHostFilesKeepsOnlyTheUnitBesideTheSeedableFiles(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/notes.txt", "not a config")
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", "")
	a, ok := agent.Lookup("opencode2")
	require.True(t, ok)

	files, emptyDigest := HostFiles(a, hostHome, true)
	require.Equal(t, []string{filepath.Join(hostHome, ".config/opencode/opencode.jsonc")}, files)

	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", strings.Repeat("a", readback.MaxHashedBytes+1))
	_, overCapDigest := HostFiles(a, hostHome, true)
	require.NotEqual(t, emptyDigest, overCapDigest, "an over-cap member does not hash like an empty one")
}

// TestHostFilesFindsPiSettingsModelsAndMCP pins that the strict seed reads pi's
// settings, provider and MCP files: the login store and keybindings stay
// outside the unit on every path, and models.json and mcp.json are enumerated
// beside the rules although the drop-in never selects them.
func TestHostFilesFindsPiSettingsModelsAndMCP(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".pi/agent/settings.json", `{"theme":"dark"}`)
	writeHostFile(t, hostHome, ".pi/agent/auth.json", `{"openai":{"type":"api_key"}}`)
	writeHostFile(t, hostHome, ".pi/agent/models.json", `{"providers":{"stub":{"apiKey":"sk-kept"}}}`)
	writeHostFile(t, hostHome, ".pi/agent/mcp.json", `{"mcpServers":{}}`)
	writeHostFile(t, hostHome, ".pi/agent/keybindings.json", `{"bind":1}`)
	a, ok := agent.Lookup("pi")
	require.True(t, ok)

	files, _ := HostFiles(a, hostHome, true)

	require.Equal(t, []string{
		filepath.Join(hostHome, ".pi/agent/mcp.json"),
		filepath.Join(hostHome, ".pi/agent/models.json"),
		filepath.Join(hostHome, ".pi/agent/settings.json"),
	}, files)
}

// TestHostFilesOffersPiSeedForAMcpOnlyHost pins that a host holding only pi's
// MCP file gets the offer under the strict switch, because mcp.json is a unit
// member, and no offer without it.
func TestHostFilesOffersPiSeedForAMcpOnlyHost(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".pi/agent/mcp.json", `{"mcpServers":{}}`)
	a, ok := agent.Lookup("pi")
	require.True(t, ok)

	files, digest := HostFiles(a, hostHome, true)

	require.Equal(t, []string{filepath.Join(hostHome, ".pi/agent/mcp.json")}, files)
	require.NotEmpty(t, digest)
	nonStrictFiles, nonStrictDigest := HostFiles(a, hostHome, false)
	require.Nil(t, nonStrictFiles)
	require.Empty(t, nonStrictDigest)
}

// TestHostFilesSkipsADirectoryAtAStrictUnitMemberPath pins that a strict-only
// unit member which is no regular file is not offered.
func TestHostFilesSkipsADirectoryAtAStrictUnitMemberPath(t *testing.T) {
	hostHome := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(hostHome, piModelsRelPath), 0o750))
	pi, ok := agent.Lookup("pi")
	require.True(t, ok)

	files, digest := HostFiles(pi, hostHome, true)

	require.Nil(t, files)
	require.Empty(t, digest)
}

// TestHostFilesHashesAnUnreadableUnitMemberAsMarker pins the strict member's
// content hash: a readable member hashes by its content, and an unreadable one
// hashes as the marker, distinct from an empty file.
func TestHostFilesHashesAnUnreadableUnitMemberAsMarker(t *testing.T) {
	pi, ok := agent.Lookup("pi")
	require.True(t, ok)
	emptyHome := t.TempDir()
	writeHostFile(t, emptyHome, piModelsRelPath, "")
	_, emptyHash := HostFiles(pi, emptyHome, true)
	readableHome := t.TempDir()
	writeHostFile(t, readableHome, piModelsRelPath, `{"providers":{}}`)
	_, readableHash := HostFiles(pi, readableHome, true)
	overCapHome := t.TempDir()
	writeHostFile(t, overCapHome, piModelsRelPath, strings.Repeat("x", int(readback.MaxHashedBytes)+1))
	_, overCapHash := HostFiles(pi, overCapHome, true)

	require.NotEqual(t, emptyHash, overCapHash, "an unreadable member hashes as its marker, not as empty")
	require.NotEqual(t, readableHash, overCapHash, "a readable member hashes by its content, not as unreadable")
	require.NotEqual(t, emptyHash, readableHash, "an empty file hashes as empty, not as the marker")
}

func TestHostFilesKeepsANonRegularUnitMemberWithoutOpeningIt(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"share":"disabled"}`)
	fifo := filepath.Join(hostHome, ".config/opencode/opencode.json")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	a, ok := agent.Lookup("opencode2")
	require.True(t, ok)

	done := make(chan []string, 1)
	go func() {
		files, _ := HostFiles(a, hostHome, true)
		done <- files
	}()

	select {
	case files := <-done:
		require.Contains(t, files, fifo, "the member stays, so the seed refuses the unit for it")
	case <-time.After(5 * time.Second):
		t.Fatal("HostFiles blocked on a FIFO unit member")
	}
}

// TestHostFilesOffersClaudeCodeStateServersAndHashesOnlyTheProjection pins
// that a host whose only setup is MCP servers in ~/.claude.json gets the
// "Learn from my host setup" offer, and that the source hash covers only the
// canonical projection: writes to the state file's other keys do not change it.
func TestHostFilesOffersClaudeCodeStateServersAndHashesOnlyTheProjection(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	claude, ok := agent.Lookup("claude-code")
	require.True(t, ok)
	hostHome := t.TempDir()
	writeClaudeState(t, hostHome,
		`{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp"}},"primaryApiKey":"sk-untold-value"}`)

	files, digest := HostFiles(claude, hostHome, true)

	require.Equal(t, []string{filepath.Join(hostHome, claudeStateFile)}, files)
	require.NotEmpty(t, digest)

	writeClaudeState(t, hostHome,
		`{"mcpServers":{"docs":{"url":"https://docs.example/mcp","type":"http"}},"numStartups":12345678901234567}`)
	_, rewritten := HostFiles(claude, hostHome, true)
	require.Equal(t, digest, rewritten, "an unrelated state write or member reorder keeps the hash")

	writeClaudeState(t, hostHome,
		`{"mcpServers":{"docs":{"type":"http","url":"https://other.example/mcp"}},"numStartups":12345678901234567}`)
	_, changed := HostFiles(claude, hostHome, true)
	require.NotEqual(t, digest, changed, "a changed server re-arms the offer")

	writeClaudeState(t, hostHome, `{"projects":{},"primaryApiKey":"sk-untold-value"}`)
	offeredFiles, offeredHash := HostFiles(claude, hostHome, true)
	require.Empty(t, offeredFiles, "no servers means no state-file host setup")
	require.Empty(t, offeredHash)
	require.Empty(t, HostFilesNonStrict(t, claude, t.TempDir()))
}

func HostFilesNonStrict(t *testing.T, a agent.Agent, home string) []string {
	t.Helper()
	writeClaudeState(t, home, `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp"}}}`)
	files, _ := HostFiles(a, home, false)
	return files
}
