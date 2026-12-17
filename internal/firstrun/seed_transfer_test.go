package firstrun

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

func TestDeclareOfferPatternNeedsAnIdentityNormalization(t *testing.T) {
	t.Parallel()
	offer := DeclareOffer{Agent: "opencode2", HostPath: "h", Paths: nil, decoded: []readback.DeclarablePath{
		{Path: []string{"mcp", "srv"}, Container: true},
		{Path: []string{"theme"}, Container: false},
		{Path: []string{"mcp", "Srv"}, Container: true},
		{Path: []string{"mcp", "srvName"}, Container: false},
		{Path: []string{"mcp", "srv_name"}, Container: false},
		{Path: []string{"mcp", ""}, Container: false},
		{Path: []string{"mcp", "*"}, Container: false},
		{Path: []string{"srv2"}, Container: false},
	}}
	for index, want := range map[int]string{0: "mcp.srv.**", 1: "theme", 7: "srv2"} {
		got, ok := offer.Pattern(index)
		require.True(t, ok, index)
		require.Equal(t, want, got)
	}
	for _, index := range []int{2, 3, 4, 5, 6, -1, 8} {
		_, ok := offer.Pattern(index)
		require.False(t, ok, index)
	}
}

func TestDeclaredEnvVarHostsReadsTheUserScopes(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	require.NoError(t, envsecret.WriteSecretSpec(paths.UserConfigDir(), "GENERIC",
		envsecret.SecretSpec{Value: "v", Host: "a.example", Hosts: []string{"b.example"}}))
	require.NoError(t, envsecret.WriteSecretSpec(paths.UserSlugConfigDir("widget-abc"), "SLUG",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"c.example"}}))
	require.NoError(t, envsecret.WriteSecretSpec(paths.UserSlugConfigDir("widget-abc"), "ANY",
		envsecret.SecretSpec{Value: "v", AllowAnyHostDangerous: true}))

	declared := declaredEnvVarHosts(paths, "widget-abc")

	require.Equal(t, map[string][]string{
		"GENERIC": {"a.example", "b.example"},
		"SLUG":    {"c.example"},
	}, declared.hosts)
}

func TestDeclaredEnvVarHostsOffersNoHeaderRestrictedDeclaration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	require.NoError(t, envsecret.WriteSecretSpec(paths.UserConfigDir(), "RESTRICTED",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"api.openai.com"}, HeaderFields: []string{"x-api-key"}}))

	require.Empty(t, declaredEnvVarHosts(paths, "widget-abc").hosts,
		"the header a provider sends its key in is unknown, so a header-restricted declaration may never substitute")
}

func TestDeclaredEnvVarHostsIgnoresTheProjectScope(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	projectDir := paths.ProjectConfigDir()
	require.NotEmpty(t, projectDir)
	require.NoError(t, envsecret.WriteSecretSpec(projectDir, "PROJECT",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"p.example"}}))

	require.Empty(t, declaredEnvVarHosts(paths, "widget-abc").hosts)
}

func TestAdmitTransferredRefusesAnUndeclaredDependency(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	run := seedRun{agentName: "opencode2", paths: configpaths.Get(), slug: "widget-abc"}
	var file transferredFile
	file.hostPath, file.path, file.copied = "/h/opencode.json", "opencode.json", true
	file.result.Dependencies = []string{"MISSING"}

	admitted, refused := run.admitTransferred([]transferredFile{file}, declaredSecrets{})

	require.Nil(t, admitted)
	require.Equal(t, "/h/opencode.json (MISSING is referenced but not declared)", refused)
}

func TestDeclareOfferPatternRefusesAnEmptySegment(t *testing.T) {
	t.Parallel()
	offer := DeclareOffer{decoded: []readback.DeclarablePath{{Path: []string{""}, Container: false}}}

	_, ok := offer.Pattern(0)
	require.False(t, ok)
}

func TestDeclareOfferPatternRefusesAKeyNoPatternCanSpell(t *testing.T) {
	t.Parallel()
	offer := DeclareOffer{decoded: []readback.DeclarablePath{{Path: []string{"a/b"}, Container: false}}}

	_, ok := offer.Pattern(0)
	require.False(t, ok)
}

func TestDeclareOfferPatternRefusesADoubleWildcardSegment(t *testing.T) {
	t.Parallel()
	offer := DeclareOffer{decoded: []readback.DeclarablePath{{Path: []string{"a", "**"}, Container: false}}}

	_, ok := offer.Pattern(0)
	require.False(t, ok)
}

func TestWithinRequiresTheExactPathForALeafOffer(t *testing.T) {
	t.Parallel()
	leaf := readback.DeclarablePath{Path: []string{"theme"}, Container: false}
	container := readback.DeclarablePath{Path: []string{"mcp", "srv"}, Container: true}

	require.True(t, within([]string{"theme"}, leaf))
	require.False(t, within([]string{"theme", "_"}, leaf), "a leaf's consent names no child it grew")
	require.True(t, within([]string{"mcp", "srv"}, container))
	require.True(t, within([]string{"mcp", "srv", "type"}, container))
	require.False(t, within([]string{"mcp"}, container))
}

func TestDeclaredEnvVarHostsUsesTheRuntimePrecedence(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, envsecret.WriteSecretSpec(slugDir, "SAME_SCOPE",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"yaml.example"}}))
	require.NoError(t, envsecret.WriteSecretSpec(paths.UserConfigDir(), "CROSS_SCOPE",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"generic-yaml.example"}}))
	require.NoError(t, envsecret.WriteSecretSpec(slugDir, "UNBOUNDED",
		envsecret.SecretSpec{Value: "v", AllowAnyHostDangerous: true}))
	require.NoError(t, envsecret.WriteSecretSpec(paths.ProjectConfigDir(), "PROJECT_WINS",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"project.example"}}))
	require.NoError(t, envsecret.WriteSecretSpec(slugDir, "PROJECT_WINS",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"slug.example"}}))
	writeLegacySecrets(t, slugDir, "SAME_SCOPE=v@legacy.example\nCROSS_SCOPE=v@slug-legacy.example\n"+
		"UNBOUNDED=v@bounded.example\nLEGACY_ONLY=v@legacy-only.example\n")

	declared := declaredEnvVarHosts(paths, "widget-abc")

	require.Equal(t, map[string][]string{
		"SAME_SCOPE":  {"yaml.example"},
		"CROSS_SCOPE": {"generic-yaml.example"},
		"LEGACY_ONLY": {"legacy-only.example"},
	}, declared.hosts, "every YAML file loads after every legacy file, and the project scope authorizes nothing")
}

func writeLegacySecrets(t *testing.T, dir, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, configpaths.EnvSecretFileName), []byte(content), 0o600))
}

func TestSnapshotFileRefusesAFileOverTheConfigReadBound(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "env.secret.yaml")
	require.NoError(t, os.WriteFile(path, make([]byte, configread.MaxBytes+1), 0o600))

	_, err := snapshotFile(path)

	require.ErrorIs(t, err, configread.ErrTooLarge)
}

func TestExistingCopiesRefusesATargetDirItCannotList(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "opencode2")
	require.NoError(t, os.WriteFile(notADir, []byte("x"), 0o600))
	run := seedRun{agentName: "opencode2", targetDir: notADir}
	policy, ok := readback.PolicyFor("opencode2")
	require.True(t, ok)

	require.Equal(t, []string{notADir}, run.existingCopies(policy))
}

func TestSnapshotFileReportsAPathItCannotStat(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))

	_, err := snapshotFile(filepath.Join(file, "env.secret.yaml"))

	require.ErrorContains(t, err, "before the seed writes it")
	require.ErrorIs(t, err, syscall.ENOTDIR)
}

func TestInstallTransferredStopsWhenTheSecretFileCannotBeSnapshotted(t *testing.T) {
	scopeDir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(scopeDir, "env.secret.yaml"), 0o700))
	run := seedRun{agentName: "opencode2", scopeDir: scopeDir, targetDir: filepath.Join(scopeDir, "opencode2")}
	admitted := []admittedTransfer{{newBindings: []readback.Credential{{}}}}

	outcome, err := run.installTransferred(admitted, &transferUnit{})

	require.Error(t, err)
	require.Zero(t, outcome.migrated)
	_, statErr := os.Stat(run.targetDir)
	require.ErrorIs(t, statErr, os.ErrNotExist, "nothing is written once the snapshot fails")
}

func TestInstalledClearsAnUnconfirmedWriteThatALaterWriteConfirms(t *testing.T) {
	var outcome installOutcome

	require.True(t, outcome.installed("f", fmt.Errorf("sync dir: %w", atomicwrite.ErrInstalled)))
	require.Equal(t, []string{"f"}, outcome.unconfirmed)
	require.True(t, outcome.installed("f", nil))
	require.Empty(t, outcome.unconfirmed)
	require.False(t, outcome.installed("f", errors.New("disk full")))
}

func TestRestoreReportsAFileItCannotWriteBack(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	snapshot := fileSnapshot{
		path:    filepath.Join(file, "env.secret.yaml"),
		existed: true,
		data:    []byte("x"),
		mode:    0o600,
	}

	require.Error(t, snapshot.restore())
}

func TestAdmitTransferredRefusesAKeyTheProjectScopeShadows(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	require.NoError(t, envsecret.WriteSecretSpec(paths.ProjectConfigDir(), "X_API_KEY",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"other.example"}}))
	run := seedRun{
		agentName: "opencode2",
		paths:     paths,
		slug:      "widget-abc",
		scopeDir:  paths.UserSlugConfigDir("widget-abc"),
	}
	var file transferredFile
	file.hostPath, file.path, file.copied = "/h/opencode.json", "opencode.json", true
	file.result.Credentials = []readback.Credential{{EnvVar: "X_API_KEY", Hosts: []string{"api.x.example"}}}

	admitted, refused := run.admitTransferred([]transferredFile{file}, declaredEnvVarHosts(paths, "widget-abc"))

	require.Nil(t, admitted)
	require.Contains(t, refused, "X_API_KEY")
	require.Contains(t, refused, "project")
}

func TestInstallTransferredReportsNoMigratedSecretAfterARollBack(t *testing.T) {
	restoreSecrets, restoreCopy := writeTransferSecrets, writeManagedCopy
	t.Cleanup(func() { writeTransferSecrets, writeManagedCopy = restoreSecrets, restoreCopy })
	writeTransferSecrets = func(string, []readback.Credential) error { return nil }
	writeManagedCopy = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
	scopeDir := t.TempDir()
	run := seedRun{agentName: "opencode2", scopeDir: scopeDir, targetDir: filepath.Join(scopeDir, "opencode2")}
	var file admittedTransfer
	file.hostPath, file.path = "/h/opencode.json", "opencode.json"
	file.result.Credentials = []readback.Credential{{EnvVar: "X_API_KEY"}}
	file.newBindings = file.result.Credentials

	outcome, err := run.installTransferred([]admittedTransfer{file}, &transferUnit{})

	require.ErrorContains(t, err, "disk full")
	require.Zero(t, outcome.migrated, "a rolled-back secret is no longer migrated")
	require.Empty(t, outcome.unrestoredSecretFile)
}

func TestRollBackTreatsAFileAlreadyGoneAsRemoved(t *testing.T) {
	dir := t.TempDir()
	written := filepath.Join(dir, "opencode.json")
	require.NoError(t, os.WriteFile(written, []byte("{}"), 0o600))
	absent := &fileSnapshot{path: filepath.Join(dir, "env.secret.yaml"), existed: false, data: nil, mode: 0}

	leftoverCopies, unrestoredSecretFile := seedRun{}.rollBack(
		[]string{written, filepath.Join(dir, "opencode.jsonc")}, absent)

	require.Empty(t, leftoverCopies)
	require.Empty(t, unrestoredSecretFile)
	require.NoFileExists(t, written)
}

func TestDeclaredEnvVarHostsLeavesAProjectLegacyDeclarationToTheSeed(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	require.NoError(t, os.MkdirAll(paths.ProjectConfigDir(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(paths.ProjectConfigDir(), "env.secret"),
		[]byte("X_API_KEY=v@other.example\n"), 0o600))

	declared := declaredEnvVarHosts(paths, "widget-abc")

	require.False(t, declared.projectOwned["X_API_KEY"],
		"every env.secret.yaml loads after every env.secret, so the seed's per-slug YAML wins over it")
	require.NotContains(t, declared.hosts, "X_API_KEY", "a project declaration authorizes no reference")
}
