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
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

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

func TestAdmitTransferredRefusesACredentialAProjectGroupOwns(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	run := seedRun{agentName: "opencode2", paths: configpaths.Get(), slug: "widget-abc"}
	var file transferredFile
	file.hostPath, file.path, file.copied = "/h/opencode.json", "opencode.json", true
	file.result.Credentials = []readback.Credential{{
		Kind: readback.CredentialStatic, EnvVar: "SHARED", Value: "v", Hosts: []string{"generic.example"},
	}}

	admitted, refused := run.admitTransferred(
		[]transferredFile{file},
		envsecret.TransferDeclarations{GroupOwned: map[string]bool{"SHARED": true}},
	)

	require.Nil(t, admitted)
	require.Equal(t,
		"/h/opencode.json (SHARED is declared by a project group, which overrides the seed's secret)", refused)
}

func TestAdmitTransferredRefusesAnImportedLiteralWhoseGenericDeclarationAGroupShadows(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	configpathstest.WithRealConfigPaths(t)
	home, err := configpaths.Get().UserHomeDir()
	require.NoError(t, err)
	home, err = filepath.EvalSymlinks(home)
	require.NoError(t, err)
	groupRoot := filepath.Join(home, "group")
	groupConfig := filepath.Join(groupRoot, configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(groupRoot, "proj")
	require.NoError(t, os.MkdirAll(groupConfig, 0o750))
	require.NoError(t, os.MkdirAll(projectRoot, 0o750))
	t.Chdir(projectRoot)
	configpathstest.WithWorkspaceRootLocator(t, func(string) (string, bool) { return projectRoot, true })

	paths := configpaths.Get()
	require.NoError(t, envsecret.WriteSecretSpec(paths.UserConfigDir(), "SHARED",
		envsecret.SecretSpec{
			Value: "v", Hosts: []string{"generic.example"}, Placeholder: envsecret.PlaceholderFor("SHARED"),
		}))
	require.NoError(t, envsecret.WriteSecretSpec(groupConfig, "SHARED",
		envsecret.SecretSpec{Value: "v", AllowAnyHostDangerous: true}))
	declared := envsecret.DeclaredForTransfer(paths, "widget-abc")
	require.Equal(t, map[string]bool{"SHARED": true}, declared.AnyHost)

	run := seedRun{agentName: "opencode2", paths: paths, slug: "widget-abc"}
	var file transferredFile
	file.hostPath, file.path, file.copied = "/h/opencode.json", "opencode.json", true
	file.result.Credentials = []readback.Credential{{
		Kind: readback.CredentialStatic, EnvVar: "SHARED", Value: "v", Hosts: []string{"generic.example"},
	}}

	admitted, refused := run.admitTransferred([]transferredFile{file}, declared)

	require.Nil(t, admitted)
	require.Equal(t,
		"/h/opencode.json (SHARED is declared by a project group, which overrides the seed's secret)", refused)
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
		wrote:   true,
	}

	require.Error(t, snapshot.restore())
}

func TestAdmitTransferredRefusesAProjectDeclaredKey(t *testing.T) {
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
	restoreSecret, restoreCopy := writeTransferSecret, writeManagedCopy
	t.Cleanup(func() { writeTransferSecret, writeManagedCopy = restoreSecret, restoreCopy })
	writeTransferSecret = func(string, readback.Credential) (envsecret.SecretEdit, error) {
		return envsecret.SecretEdit{}, nil
	}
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

func TestRollBackKeepsASecretFileEditedAfterTheSeedWroteIt(t *testing.T) {
	const operatorEdit = "OPERATOR: {value: mine, hosts: [mine.example]}\n"
	edit := func(t *testing.T, path string) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, []byte(operatorEdit), 0o600))
	}
	remove := func(t *testing.T, path string) {
		t.Helper()
		require.NoError(t, os.Remove(path))
	}
	empty := func(t *testing.T, path string) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, nil, 0o600))
	}
	both := []string{"A_API_KEY", "B_API_KEY"}
	tests := []struct {
		name     string
		existing string
		// atSecret runs before the seed's secret write of that number, atCopy
		// before the copy write that fails.
		atSecret    int
		change      func(t *testing.T, path string)
		want        string
		wantRemoved bool
		wantNames   []string
	}{
		{name: "created file edited", change: edit, want: operatorEdit, wantNames: both},
		{
			name:      "existing file edited",
			existing:  "OLD: {value: v, hosts: [h]}\n",
			change:    edit,
			want:      operatorEdit,
			wantNames: both,
		},
		{
			name:        "existing file removed",
			existing:    "OLD: {value: v, hosts: [h]}\n",
			change:      remove,
			wantRemoved: true,
			wantNames:   both,
		},
		{name: "edited before the first write", atSecret: 1, change: edit, want: "OPERATOR", wantNames: both},
		{
			name:      "empty file created before the first write",
			atSecret:  1,
			change:    empty,
			want:      "A_API_KEY",
			wantNames: both,
		},
		{name: "edited between two writes", atSecret: 2, change: edit, want: "OPERATOR", wantNames: both},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			restoreSecret, restoreCopy := writeTransferSecret, writeManagedCopy
			t.Cleanup(func() { writeTransferSecret, writeManagedCopy = restoreSecret, restoreCopy })
			scopeDir := t.TempDir()
			run := seedRun{agentName: "opencode2", scopeDir: scopeDir, targetDir: filepath.Join(scopeDir, "opencode2")}
			if test.existing != "" {
				require.NoError(t, os.WriteFile(run.secretFile(), []byte(test.existing), 0o600))
			}
			writes := 0
			writeTransferSecret = func(dir string, credential readback.Credential) (envsecret.SecretEdit, error) {
				writes++
				if writes == test.atSecret {
					test.change(t, run.secretFile())
				}
				return restoreSecret(dir, credential)
			}
			writeManagedCopy = func(string, []byte, os.FileMode) error {
				if test.atSecret == 0 {
					test.change(t, run.secretFile())
				}
				return errors.New("disk full")
			}

			outcome, err := run.installTransferred(
				[]admittedTransfer{fileBinding("A_API_KEY", "B_API_KEY")}, &transferUnit{}, nil)

			require.Error(t, err)
			require.Equal(t, test.wantNames, outcome.writtenSecrets)
			require.Empty(t, outcome.unrestoredSecretFile)
			if test.wantRemoved {
				require.Equal(t, run.secretFile(), outcome.removedSecretFile)
				require.Empty(t, outcome.changedSecretFile)
				require.NoFileExists(t, run.secretFile())
				return
			}
			require.Equal(t, run.secretFile(), outcome.changedSecretFile)
			require.Empty(t, outcome.removedSecretFile)
			content, readErr := os.ReadFile(run.secretFile())
			require.NoError(t, readErr)
			require.Contains(t, string(content), test.want)
		})
	}
}

func TestInstallTransferredReportsAConflictOnTheFirstSecretWrite(t *testing.T) {
	const competing = "OPERATOR:\n  value: user-secret-value\n  hosts: [mine.example]\n"
	for name, prepare := range map[string]func(t *testing.T, path string){
		"absent before the seed": func(*testing.T, string) {},
		"existing before the seed": func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, os.WriteFile(path, []byte("PRE_SEED: {value: old, hosts: [old.example]}\n"), 0o600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			restoreSecret := writeTransferSecret
			t.Cleanup(func() { writeTransferSecret = restoreSecret })
			scopeDir := t.TempDir()
			run := seedRun{agentName: "opencode2", scopeDir: scopeDir, targetDir: filepath.Join(scopeDir, "opencode2")}
			prepare(t, run.secretFile())
			writeTransferSecret = func(string, readback.Credential) (envsecret.SecretEdit, error) {
				require.NoError(t, os.WriteFile(run.secretFile(), []byte(competing), 0o600))
				return envsecret.SecretEdit{}, fmt.Errorf("firstrun: write secret X_API_KEY: secret %q in %s: %w",
					"X_API_KEY", run.secretFile(), envsecret.ErrSecretFileChanged)
			}

			outcome, err := run.installTransferred(
				[]admittedTransfer{fileBinding("X_API_KEY")}, &transferUnit{}, nil)

			require.ErrorIs(t, err, envsecret.ErrSecretFileChanged)
			require.Equal(t, run.secretFile(), outcome.changedSecretFile)
			require.Empty(t, outcome.writtenSecrets, "the conflict wrote no secret")
			content, readErr := os.ReadFile(run.secretFile())
			require.NoError(t, readErr)
			require.Equal(t, competing, string(content), "the competing edit survives rollback")
			require.NoDirExists(t, run.targetDir, "no managed copy is installed")
			var skips seedSkips
			skips.addInstall(outcome)
			warning := skips.err()
			require.ErrorContains(t, warning, run.secretFile())
			require.ErrorContains(t, warning, "conflict")
			require.NotContains(t, warning.Error(), "the install wrote")
			require.NotContains(t, warning.Error(), "user-secret-value")
		})
	}
}

func TestInstallTransferredReportsAConflictAfterEarlierSecretWrites(t *testing.T) {
	restoreSecret := writeTransferSecret
	t.Cleanup(func() { writeTransferSecret = restoreSecret })
	scopeDir := t.TempDir()
	run := seedRun{agentName: "opencode2", scopeDir: scopeDir, targetDir: filepath.Join(scopeDir, "opencode2")}
	const existing = "PRE_SEED: {value: old, hosts: [old.example]}\n"
	require.NoError(t, os.WriteFile(run.secretFile(), []byte(existing), 0o600))
	writes := 0
	writeTransferSecret = func(dir string, credential readback.Credential) (envsecret.SecretEdit, error) {
		writes++
		if writes == 1 {
			return restoreSecret(dir, credential)
		}
		current, readErr := os.ReadFile(run.secretFile())
		require.NoError(t, readErr)
		competing := string(current) + "USER_EDIT: {value: user-secret-value, hosts: [mine.example]}\n"
		require.NoError(t, os.WriteFile(run.secretFile(), []byte(competing), 0o600))
		return envsecret.SecretEdit{}, fmt.Errorf("firstrun: write secret %s: secret %q in %s: %w",
			credential.EnvVar, credential.EnvVar, run.secretFile(), envsecret.ErrSecretFileChanged)
	}

	outcome, err := run.installTransferred(
		[]admittedTransfer{fileBinding("A_API_KEY", "B_API_KEY")}, &transferUnit{}, nil)

	require.ErrorIs(t, err, envsecret.ErrSecretFileChanged)
	require.Equal(t, run.secretFile(), outcome.changedSecretFile)
	require.Equal(t, []string{"A_API_KEY"}, outcome.writtenSecrets, "only the secret already installed is reported")
	content, readErr := os.ReadFile(run.secretFile())
	require.NoError(t, readErr)
	require.Contains(t, string(content), existing)
	require.Contains(t, string(content), "A_API_KEY")
	require.Contains(t, string(content), "USER_EDIT")
	require.NotContains(t, string(content), "B_API_KEY")
	require.NoDirExists(t, run.targetDir, "no managed copy is installed")
	var skips seedSkips
	skips.addInstall(outcome)
	warning := skips.err()
	require.ErrorContains(t, warning, run.secretFile())
	require.ErrorContains(t, warning, "conflict")
	require.ErrorContains(t, warning, "the install wrote A_API_KEY there")
	require.NotContains(t, warning.Error(), "B_API_KEY")
	require.NotContains(t, warning.Error(), "user-secret-value")
}

// TestInstallAdmittedReportsRemainingHostFilesAfterASecretConflict pins that a
// secret-file conflict stops the installed files and reports every remaining
// admitted host file as unseedable without attempting its install.
func TestInstallAdmittedReportsRemainingHostFilesAfterASecretConflict(t *testing.T) {
	restoreSecret := writeTransferSecret
	t.Cleanup(func() { writeTransferSecret = restoreSecret })
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	run := testSeedRun(paths, scopeDir, filepath.Join(scopeDir, "hermes"))
	writes := 0
	writeTransferSecret = func(string, readback.Credential) (envsecret.SecretEdit, error) {
		writes++
		return envsecret.SecretEdit{}, fmt.Errorf(
			"firstrun: write secret X_API_KEY: %w",
			envsecret.ErrSecretFileChanged,
		)
	}
	admitted := []admittedFile{
		{
			hostPath:      "/host/first.yaml",
			path:          "first.yaml",
			placeholdered: "api_key: ${X_API_KEY}\n",
			newBindings:   []readback.Credential{{EnvVar: "X_API_KEY", Value: "sk-x", Hosts: []string{"a.example"}}},
		},
		{
			hostPath:      "/host/second.yaml",
			path:          "second.yaml",
			placeholdered: "api_key: ${X_API_KEY}\n",
			newBindings:   []readback.Credential{{EnvVar: "X_API_KEY", Value: "sk-x", Hosts: []string{"a.example"}}},
		},
		{
			hostPath:      "/host/third.yaml",
			path:          "third.yaml",
			placeholdered: "api_key: ${X_API_KEY}\n",
			newBindings:   []readback.Credential{{EnvVar: "X_API_KEY", Value: "sk-x", Hosts: []string{"a.example"}}},
		},
	}

	outcome, failed, existing := run.installAdmitted(admitted)

	require.Equal(t, 1, writes, "the conflict stops the remaining installs")
	require.True(t, outcome.secretWriteConflict)
	require.Equal(t, run.secretFile(), outcome.changedSecretFile)
	require.Equal(t, []string{"/host/first.yaml", "/host/second.yaml", "/host/third.yaml"}, failed)
	require.Empty(t, existing)
	require.NoDirExists(t, run.targetDir, "no managed copy is installed")
}

// TestInstallAdmittedSkipsExistingCopyAndAggregatesWrittenSecrets pins that an
// existing managed copy is kept without stopping later files, and that the
// written secret names from every installed file are aggregated.
func TestInstallAdmittedSkipsExistingCopyAndAggregatesWrittenSecrets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	run := testSeedRun(paths, scopeDir, filepath.Join(scopeDir, "hermes"))
	require.NoError(t, os.MkdirAll(run.targetDir, 0o700))
	first := seedCandidate{hostPath: "/host/first.yaml", path: "first.yaml"}
	existingCopy := run.managedCopy(first)
	require.NoError(t, os.WriteFile(existingCopy, []byte("user's copy\n"), 0o644))
	admitted := []admittedFile{
		{
			hostPath:      first.hostPath,
			path:          first.path,
			placeholdered: "api_key: ${FIRST_API_KEY}\n",
			credentials: []readback.Credential{
				{EnvVar: "FIRST_API_KEY", Value: "sk-first", Hosts: []string{"a.example"}},
			},
			newBindings: []readback.Credential{
				{EnvVar: "FIRST_API_KEY", Value: "sk-first", Hosts: []string{"a.example"}},
			},
		},
		{
			hostPath:      "/host/second.yaml",
			path:          "second.yaml",
			placeholdered: "api_key: ${SECOND_API_KEY}\n",
			credentials: []readback.Credential{
				{EnvVar: "SECOND_API_KEY", Value: "sk-second", Hosts: []string{"a.example"}},
			},
			newBindings: []readback.Credential{
				{EnvVar: "SECOND_API_KEY", Value: "sk-second", Hosts: []string{"a.example"}},
			},
		},
		{
			hostPath:      "/host/third.yaml",
			path:          "third.yaml",
			placeholdered: "api_key: ${THIRD_API_KEY}\n",
			credentials: []readback.Credential{
				{EnvVar: "THIRD_API_KEY", Value: "sk-third", Hosts: []string{"a.example"}},
			},
			newBindings: []readback.Credential{
				{EnvVar: "THIRD_API_KEY", Value: "sk-third", Hosts: []string{"a.example"}},
			},
		},
	}

	outcome, failed, existing := run.installAdmitted(admitted)

	require.Empty(t, failed)
	require.Equal(t, []string{existingCopy}, existing)
	require.Equal(t, 2, outcome.migrated)
	require.Equal(t, []string{"SECOND_API_KEY", "THIRD_API_KEY"}, outcome.writtenSecrets)
	require.Equal(t, "user's copy\n", readFileString(t, existingCopy))
	for _, name := range []string{"second.yaml", "third.yaml"} {
		content, err := os.ReadFile(filepath.Join(run.targetDir, name))
		require.NoError(t, err)
		require.Contains(t, string(content), "api_key:")
	}
	secrets := readSeedSecrets(t, scopeDir)
	require.Contains(t, secrets, "SECOND_API_KEY")
	require.Contains(t, secrets, "THIRD_API_KEY")
	require.NotContains(t, secrets, "FIRST_API_KEY")
}

// TestInstallHostFileKeepsWrittenSecretsWhenManagedCopyWriteFails pins that a
// failed managed-copy write still reports the secrets written before it.
func TestInstallHostFileKeepsWrittenSecretsWhenManagedCopyWriteFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	targetFile := filepath.Join(scopeDir, "hermes")
	require.NoError(t, os.MkdirAll(filepath.Dir(targetFile), 0o700))
	require.NoError(t, os.WriteFile(targetFile, []byte("not a directory"), 0o644))
	run := testSeedRun(paths, scopeDir, targetFile)
	credential := readback.Credential{EnvVar: "X_API_KEY", Value: "sk-x", Hosts: []string{"a.example"}}
	file := admittedFile{
		hostPath:      "/host/config.yaml",
		path:          "config.yaml",
		placeholdered: "api_key: ${X_API_KEY}\n",
		credentials:   []readback.Credential{credential},
		newBindings:   []readback.Credential{credential},
	}

	outcome, err := run.installHostFile(file)

	require.ErrorContains(t, err, "write managed config config.yaml")
	require.Zero(t, outcome.migrated)
	require.Equal(t, []string{"X_API_KEY"}, outcome.writtenSecrets)
	secrets := readSeedSecrets(t, scopeDir)
	require.Equal(t, "sk-x", secrets["X_API_KEY"].Value)
}

// TestInstallAdmittedReportsAnInstalledSecretOnErrInstalledBeforeAConflict pins
// that a secret whose bytes were installed before an ErrInstalled is reported
// with the later conflict's warning, while the conflicting secret is not.
func TestInstallAdmittedReportsAnInstalledSecretOnErrInstalledBeforeAConflict(t *testing.T) {
	restore := writeTransferSecret
	t.Cleanup(func() { writeTransferSecret = restore })
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	run := testSeedRun(paths, scopeDir, filepath.Join(scopeDir, "hermes"))
	errInstalled := fmt.Errorf("sync dir: %w", atomicwrite.ErrInstalled)
	writeTransferSecret = func(_ string, credential readback.Credential) (envsecret.SecretEdit, error) {
		if credential.EnvVar == "A_API_KEY" {
			return envsecret.SecretEdit{}, errInstalled
		}
		return envsecret.SecretEdit{}, fmt.Errorf(
			"firstrun: write secret %s: secret %q in %s: %w",
			credential.EnvVar, credential.EnvVar, run.secretFile(), envsecret.ErrSecretFileChanged,
		)
	}
	admitted := []admittedFile{
		{
			hostPath:      "/host/first.yaml",
			path:          "first.yaml",
			placeholdered: "api_key: ${A_API_KEY}\n",
			newBindings:   []readback.Credential{{EnvVar: "A_API_KEY", Value: "sk-a", Hosts: []string{"a.example"}}},
		},
		{
			hostPath:      "/host/second.yaml",
			path:          "second.yaml",
			placeholdered: "api_key: ${B_API_KEY}\n",
			newBindings:   []readback.Credential{{EnvVar: "B_API_KEY", Value: "sk-b", Hosts: []string{"b.example"}}},
		},
	}

	outcome, failed, existing := run.installAdmitted(admitted)

	require.Empty(t, existing)
	require.Equal(t, []string{"/host/first.yaml", "/host/second.yaml"}, failed)
	require.Equal(t, []string{"A_API_KEY"}, outcome.writtenSecrets)
	require.Equal(t, run.secretFile(), outcome.changedSecretFile)
	require.True(t, outcome.secretWriteConflict)
	var skips seedSkips
	skips.addInstall(outcome)
	warning := skips.err()
	require.ErrorContains(t, warning, run.secretFile())
	require.ErrorContains(t, warning, "conflict")
	require.ErrorContains(t, warning, "the install wrote A_API_KEY there")
	require.NotContains(t, warning.Error(), "B_API_KEY")
}

func TestRollBackRestoresASecretFileOnlyTheSeedWrote(t *testing.T) {
	const existing = "# mine\nOLD: {value: v, hosts: [h]}\n"
	restoreCopy := writeManagedCopy
	t.Cleanup(func() { writeManagedCopy = restoreCopy })
	writeManagedCopy = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
	scopeDir := t.TempDir()
	run := seedRun{agentName: "opencode2", scopeDir: scopeDir, targetDir: filepath.Join(scopeDir, "opencode2")}
	require.NoError(t, os.WriteFile(run.secretFile(), []byte(existing), 0o600))

	outcome, err := run.installTransferred(
		[]admittedTransfer{fileBinding("A_API_KEY", "B_API_KEY")}, &transferUnit{}, nil)

	require.Error(t, err)
	require.Empty(t, outcome.changedSecretFile)
	content, readErr := os.ReadFile(run.secretFile())
	require.NoError(t, readErr)
	require.Equal(t, existing, string(content))
}

func TestRollBackLeavesASecretFileTheSeedNeverWrote(t *testing.T) {
	restoreSecret := writeTransferSecret
	t.Cleanup(func() { writeTransferSecret = restoreSecret })
	scopeDir := t.TempDir()
	run := seedRun{agentName: "opencode2", scopeDir: scopeDir, targetDir: filepath.Join(scopeDir, "opencode2")}
	writeTransferSecret = func(string, readback.Credential) (envsecret.SecretEdit, error) {
		require.NoError(t, os.WriteFile(run.secretFile(), []byte("mine"), 0o600))
		return envsecret.SecretEdit{}, errors.New("disk full")
	}

	outcome, err := run.installTransferred(
		[]admittedTransfer{fileBinding("A_API_KEY")}, &transferUnit{}, nil)

	require.Error(t, err)
	require.Empty(t, outcome.changedSecretFile)
	require.Empty(t, outcome.unrestoredSecretFile)
	require.FileExists(t, run.secretFile())
}

func TestRollBackSaysNothingAboutACreatedSecretFileThatIsGone(t *testing.T) {
	restoreCopy := writeManagedCopy
	t.Cleanup(func() { writeManagedCopy = restoreCopy })
	scopeDir := t.TempDir()
	run := seedRun{agentName: "opencode2", scopeDir: scopeDir, targetDir: filepath.Join(scopeDir, "opencode2")}
	writeManagedCopy = func(string, []byte, os.FileMode) error {
		require.NoError(t, os.Remove(run.secretFile()))
		return errors.New("disk full")
	}

	outcome, err := run.installTransferred(
		[]admittedTransfer{fileBinding("A_API_KEY")}, &transferUnit{}, nil)

	require.Error(t, err)
	require.Empty(t, outcome.changedSecretFile)
	require.Empty(t, outcome.removedSecretFile)
	require.Empty(t, outcome.unrestoredSecretFile)
	require.NoFileExists(t, run.secretFile())
}

// fileBinding is an admitted member that binds a secret per name.
func fileBinding(names ...string) admittedTransfer {
	var file admittedTransfer
	file.hostPath, file.path = "/h/opencode.json", "opencode.json"
	for _, name := range names {
		file.newBindings = append(file.newBindings,
			readback.Credential{EnvVar: name, Value: "sk-" + name, Hosts: []string{"api.x.example"}})
	}
	return file
}

func TestRemovedByOthersCountsAForeignFileThatIsGone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret.yaml")

	require.True(t, fileSnapshot{path: path, overwroteForeign: true}.removedByOthers())
	require.False(t, fileSnapshot{path: path}.removedByOthers())
}

func TestRollBackStillReportsAnUnconfirmedSecretFileItLeavesInPlace(t *testing.T) {
	tests := []struct {
		name         string
		edited       bool
		removeFails  bool
		wantReported bool
	}{
		{name: "kept because it changed", edited: true, wantReported: true},
		{name: "could not be restored", removeFails: true, wantReported: true},
		{name: "restored"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			restoreSecret, restoreCopy, restoreRemove := writeTransferSecret, writeManagedCopy, removeManagedCopy
			t.Cleanup(func() {
				writeTransferSecret, writeManagedCopy, removeManagedCopy = restoreSecret, restoreCopy, restoreRemove
			})
			scopeDir := t.TempDir()
			run := seedRun{agentName: "opencode2", scopeDir: scopeDir, targetDir: filepath.Join(scopeDir, "opencode2")}
			writeTransferSecret = func(dir string, credential readback.Credential) (envsecret.SecretEdit, error) {
				edit, err := restoreSecret(dir, credential)
				require.NoError(t, err)
				return edit, atomicwrite.ErrInstalled
			}
			writeManagedCopy = func(string, []byte, os.FileMode) error {
				if test.edited {
					require.NoError(t, os.WriteFile(run.secretFile(), []byte("mine"), 0o600))
				}
				return errors.New("disk full")
			}
			if test.removeFails {
				removeManagedCopy = func(string) error { return syscall.EBUSY }
			}

			outcome, err := run.installTransferred(
				[]admittedTransfer{fileBinding("A_API_KEY")}, &transferUnit{}, nil)

			require.Error(t, err)
			if test.wantReported {
				require.Equal(t, []string{run.secretFile()}, outcome.unconfirmed)
			} else {
				require.Empty(t, outcome.unconfirmed)
			}
		})
	}
}

func TestInstallPreconditionsRefuseWhatTheInstallWouldRefuse(t *testing.T) {
	policy, ok := transfer.PolicyFor("opencode2")
	require.True(t, ok)
	for name, test := range map[string]struct {
		admitted   []admittedTransfer
		secretFile string
		link       bool
		holds      bool
	}{
		"nothing in the way":               {holds: true},
		"an invalid secret file":           {secretFile: "secrets: [", holds: false},
		"a linked file and secrets":        {admitted: []admittedTransfer{fileBinding("KEY")}, link: true},
		"a linked file and no secret":      {admitted: []admittedTransfer{fileBinding()}, link: true, holds: true},
		"a plain secret file and a secret": {admitted: []admittedTransfer{fileBinding("KEY")}, holds: true},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			scopeDir := paths.UserSlugConfigDir("widget-abc")
			require.NoError(t, os.MkdirAll(scopeDir, 0o700))
			run := seedRun{
				agentName: "opencode2", paths: paths, slug: "widget-abc", scopeDir: scopeDir,
				targetDir: filepath.Join(scopeDir, "opencode2"),
			}
			if test.secretFile != "" {
				require.NoError(t, os.WriteFile(run.secretFile(), []byte(test.secretFile), 0o600))
			}
			if test.link {
				require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "shared.yaml"), run.secretFile()))
			}

			require.Equal(t, test.holds, run.installPreconditionsHold(policy, test.admitted))
		})
	}
}

// groupHookPaths overrides the workspace root so hook-need checks discover an
// ancestor project-group config while every other path stays mocked.
type groupHookPaths struct {
	configpaths.ConfigPaths

	root string
}

func (p groupHookPaths) WorkspaceRoot() string { return p.root }

// groupWorkspaceFixture returns mock paths wrapped with a workspace root in a
// home-directory group whose config dir holds a malformed secret file.
func groupWorkspaceFixture(t *testing.T) configpaths.ConfigPaths {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	require.NoError(t, err)
	groupConfig := filepath.Join(home, "group", configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(home, "group", "proj")
	require.NoError(t, os.MkdirAll(groupConfig, 0o750))
	require.NoError(t, os.MkdirAll(projectRoot, 0o750))
	writeHostFile(t, groupConfig, "env.secret.yaml", "a: [\n")
	return groupHookPaths{ConfigPaths: paths, root: projectRoot}
}

func TestInstallPreconditionsRefuseAnInvalidGroupSecretFile(t *testing.T) {
	paths := groupWorkspaceFixture(t)
	policy, ok := transfer.PolicyFor("opencode2")
	require.True(t, ok)
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, os.MkdirAll(scopeDir, 0o700))
	run := seedRun{
		agentName: "opencode2", paths: paths, slug: "widget-abc", scopeDir: scopeDir,
		targetDir: filepath.Join(scopeDir, "opencode2"),
	}

	require.False(t, run.installPreconditionsHold(policy, nil))
}
