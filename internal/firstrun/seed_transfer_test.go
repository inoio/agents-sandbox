package firstrun

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestRemovedRefusalsAreTheOnesTheOmissionCleared(t *testing.T) {
	headerAt10 := transfer.TransferRefusal{Reason: transfer.ReasonMCPHeaderUnsupported, Location: nil, Offset: 10}
	credentialAt10 := transfer.TransferRefusal{Reason: transfer.ReasonExcludedPath, Location: nil, Offset: 10}
	headerAt20 := transfer.TransferRefusal{Reason: transfer.ReasonMCPHeaderUnsupported, Location: nil, Offset: 20}
	reference := transfer.TransferRefusal{Reason: transfer.ReasonOmittedEntryReferenced, Location: nil, Offset: -1}
	before := []transfer.TransferRefusal{headerAt10, credentialAt10, headerAt20}

	require.Equal(
		t,
		[]transfer.TransferRefusal{headerAt10, credentialAt10},
		removedRefusals(before, []transfer.TransferRefusal{headerAt20}),
	)
	require.Equal(
		t,
		[]transfer.TransferRefusal{credentialAt10},
		removedRefusals(before, []transfer.TransferRefusal{headerAt10, headerAt20}),
		"same offset and another reason is another refusal",
	)
	require.Equal(
		t,
		[]transfer.TransferRefusal{headerAt20},
		removedRefusals(before, []transfer.TransferRefusal{headerAt10, credentialAt10}),
		"same reason and another offset is another refusal",
	)
	require.Equal(t, before, removedRefusals(before, nil))
	require.Empty(
		t,
		removedRefusals(before, []transfer.TransferRefusal{reference}),
		"a reference left behind clears nothing",
	)
	require.Empty(t, removedRefusals(before, before))
}

func TestDeclareOfferPatternSpellsTheExactKeys(t *testing.T) {
	t.Parallel()
	offer := DeclareOffer{Agent: "opencode2", HostPath: "h", Paths: nil, decoded: []transfer.DeclarablePath{
		{Path: []string{"mcp", "srv"}, Container: true},
		{Path: []string{"theme"}, Container: false},
		{Path: []string{"mcp", "Srv"}, Container: true},
		{Path: []string{"mcp", "srvName"}, Container: false},
		{Path: []string{"mcp", "srv_name"}, Container: false},
		{Path: []string{"mcp", ""}, Container: false},
		{Path: []string{"mcp", "*"}, Container: false},
		{Path: []string{"srv2"}, Container: false},
	}}
	for index, want := range map[int]string{
		0: "mcp.srv.**", 1: "theme", 2: "mcp.Srv.**", 3: "mcp.srvName", 4: "mcp.srv_name", 7: "srv2",
	} {
		got, ok := offer.Pattern(index)
		require.True(t, ok, index)
		require.Equal(t, want, got)
	}
	for _, index := range []int{5, 6, -1, 8} {
		_, ok := offer.Pattern(index)
		require.False(t, ok, index)
	}
}

func TestAdmitTransferredRefusesAnUndeclaredDependency(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	run := seedRun{agentName: "opencode2", paths: configpaths.Get(), slug: "widget-abc"}
	var file transferredFile
	file.hostPath, file.path, file.copied = "/h/opencode.json", "opencode.json", true
	file.result.Dependencies = []string{"MISSING"}

	admitted, refused := run.admitTransferred([]transferredFile{file}, envsecret.TransferDeclarations{})

	require.Nil(t, admitted)
	require.Equal(t, "/h/opencode.json (MISSING is referenced but not declared)", refused)
}

func TestDeclareOfferPatternRefusesAnEmptySegment(t *testing.T) {
	t.Parallel()
	offer := DeclareOffer{decoded: []transfer.DeclarablePath{{Path: []string{""}, Container: false}}}

	_, ok := offer.Pattern(0)
	require.False(t, ok)
}

func TestDeclareOfferPatternRefusesAKeyNoPatternCanSpell(t *testing.T) {
	t.Parallel()
	offer := DeclareOffer{decoded: []transfer.DeclarablePath{{Path: []string{"a/b"}, Container: false}}}

	_, ok := offer.Pattern(0)
	require.False(t, ok)
}

func TestDeclareOfferPatternRefusesADoubleWildcardSegment(t *testing.T) {
	t.Parallel()
	offer := DeclareOffer{decoded: []transfer.DeclarablePath{{Path: []string{"a", "**"}, Container: false}}}

	_, ok := offer.Pattern(0)
	require.False(t, ok)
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
	policy, ok := transfer.PolicyFor("opencode2")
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

	outcome, err := run.installTransferred(admitted, &transferUnit{}, nil)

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

	admitted, refused := run.admitTransferred(
		[]transferredFile{file},
		envsecret.DeclaredForTransfer(paths, "widget-abc"),
	)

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

	outcome, err := run.installTransferred([]admittedTransfer{file}, &transferUnit{}, nil)

	require.ErrorContains(t, err, "disk full")
	require.Zero(t, outcome.migrated, "a rolled-back secret is no longer migrated")
	require.Empty(t, outcome.unrestoredSecretFile)
}

func TestRollBackTreatsAFileAlreadyGoneAsRemoved(t *testing.T) {
	dir := t.TempDir()
	written := filepath.Join(dir, "opencode.json")
	require.NoError(t, os.WriteFile(written, []byte("{}"), 0o600))
	absent := &fileSnapshot{path: filepath.Join(dir, "env.secret.yaml"), existed: false, data: nil, mode: 0}

	outcome := seedRun{}.rollBack([]managedCopy{
		{path: written, content: []byte("{}")},
		{path: filepath.Join(dir, "opencode.jsonc"), content: []byte("{}")},
	}, absent)

	require.Empty(t, outcome.leftoverCopies)
	require.Empty(t, outcome.preservedCopies)
	require.Empty(t, outcome.unrestoredSecretFile)
	require.NoFileExists(t, written)
}

// Reopening setup never copies instructions, so it withholds none either.
func TestWithheldInstructionsAreNoneWhenSetupIsReopened(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/CLAUDE.md", "# rules\n")
	run := seedRun{targetDir: t.TempDir()}
	require.Len(t, run.withheldInstructions(claudeCodeAgent(t), hostHome).admitted, 1)

	run.reopenSetup = true

	require.Empty(t, run.withheldInstructions(claudeCodeAgent(t), hostHome).admitted)
}

func TestManagedCopyCountsAsChangedWhenItIsNotTheRegularFileItWrote(t *testing.T) {
	dir := t.TempDir()
	content := []byte("{}")
	file := filepath.Join(dir, "opencode.json")
	require.NoError(t, os.WriteFile(file, content, 0o600))
	link := filepath.Join(dir, "link.json")
	require.NoError(t, os.Symlink(file, link))

	require.False(t, managedCopy{path: file, content: content}.changed())
	require.True(t, managedCopy{path: link, content: content}.changed(), "a link is not the copy")
	require.True(t, managedCopy{path: filepath.Join(file, "below"), content: content}.changed(),
		"a path that cannot be inspected is kept")
}

func TestRemoveEmptyDirectoriesReportsWhatItCannotInspectOrRemove(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))

	require.ErrorIs(t, removeEmptyDirectories(filepath.Join(file, "below")), syscall.ENOTDIR)
	require.NoError(t, removeEmptyDirectories(dir), "a directory that holds something stays")
	require.NoError(t, removeEmptyDirectories(filepath.Join(dir, "absent")))

	restore := removeDirectory
	t.Cleanup(func() { removeDirectory = restore })
	removeDirectory = func(string) error { return syscall.ENOENT }
	require.NoError(t, removeEmptyDirectories(dir), "a directory already gone needs no removal")
	removeDirectory = func(string) error { return syscall.EBUSY }
	require.ErrorIs(t, removeEmptyDirectories(dir), syscall.EBUSY)
}

func TestWithCreatedSecretsScopesEachSecretAsOfferedAndLeavesTheInputUntouched(t *testing.T) {
	declared := envsecret.TransferDeclarations{
		Hosts:               map[string][]string{"OLD": {"old.example.com"}},
		HeaderBound:         map[string]envsecret.HeaderScope{},
		LiteralPlaceholders: nil, ProjectOwned: nil, AnyHost: nil,
	}

	result := withCreatedSecrets(declared, []transfer.MissingSecret{
		{EnvVar: "TOKEN", Host: "b.example.com", HeaderField: "authorization", Path: nil},
		{EnvVar: "KEY", Host: "a.example.com", HeaderField: "", Path: nil},
	})

	require.Equal(t, map[string][]string{"OLD": {"old.example.com"}, "KEY": {"a.example.com"}}, result.Hosts)
	require.Equal(t, map[string]envsecret.HeaderScope{
		"TOKEN": {Hosts: []string{"b.example.com"}, Fields: []string{"authorization"}},
	}, result.HeaderBound)
	require.Equal(t, map[string][]string{"OLD": {"old.example.com"}}, declared.Hosts, "the input is not changed")
	require.Empty(t, declared.HeaderBound, "the input is not changed")
}

func TestUsableSecretValue(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		value  string
		usable bool
	}{
		"token":               {"sk-abcdef123456", true},
		"exactly eight":       {"abcdefgh", true},
		"seven bytes":         {"abcdefg", false},
		"empty":               {"", false},
		"one digit":           {"1", false},
		"padded":              {" abcdefghij", false},
		"trailing newline":    {"abcdefghij\n", false},
		"inner newline":       {"abcdef\nghij", false},
		"invalid utf-8":       {"abcdef\xffghij", false},
		"zero width space":    {"abcdef\u200bghij", false},
		"soft hyphen":         {"abcdef\u00adghij", false},
		"line separator":      {"abcdef\u2028ghij", false},
		"paragraph separator": {"abcdef\u2029ghij", false},
		"byte order mark":     {"abcdef\ufeffghij", false},
		"non-ascii letters":   {"schlüssel-äöü-123", true},
		"too long":            {strings.Repeat("a", 8193), false},
		"longest allowed":     {strings.Repeat("a", 8192), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.usable, usableSecretValue(tc.value))
		})
	}
}
