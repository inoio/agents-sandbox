package firstrun

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// installPreconditionsHold repeats the read-only refusals the install makes
// before its first write: a managed copy already in place, an invalid secret
// file, or a secret file the install would have to write through a link.
func (run seedRun) installPreconditionsHold(policy transfer.TransferPolicy, admitted []admittedTransfer) bool {
	return envsecret.ValidateSecretFiles(configpaths.ConfigScopesWithGroups(run.paths, run.slug)) == nil &&
		len(run.existingCopies(policy)) == 0 && (!writesSecrets(admitted) || !run.secretFileIsLink())
}

// saveAcceptedPatterns appends the unit's accepted patterns to the per-slug
// scope as the install's last write, and reports whether the install stands:
// an unconfirmed save is in place, an unsaved one authorizes nothing, so the
// install rolls back.
func (run seedRun) saveAcceptedPatterns(unit *transferUnit) bool {
	if len(unit.acceptedPatterns) == 0 {
		return true
	}
	err := appendPatterns(run.paths, run.slug, run.agentName, unit.acceptedPatterns)
	switch {
	case errors.Is(err, atomicwrite.ErrInstalled):
		unit.unconfirmed = true
	case err != nil:
		unit.unsaved = true
		return false
	}
	return true
}

// admitTransferred decides every installing member's bindings before the seed
// writes anything: a credential another member claims differently, one a user
// scope declares differently, or one whose name the project declares refuses the
// whole unit, and so does a dependency neither introduced nor declared.
func (run seedRun) admitTransferred(
	installs []transferredFile,
	declared envsecret.TransferDeclarations,
) ([]admittedTransfer, string) {
	var claimed []readback.Credential
	for _, file := range installs {
		claimed = append(claimed, file.result.Credentials...)
	}
	run.conflicted = conflictedSeedEnvVars(claimed)
	var admitted []admittedTransfer
	for _, file := range installs {
		introduced := map[string]bool{}
		for _, credential := range file.result.Credentials {
			if declared.GroupOwned[credential.EnvVar] {
				return nil, file.hostPath + " (" + credential.EnvVar + " is declared by a project group, which overrides the seed's secret)"
			}
			introduced[credential.EnvVar] = true
		}
		for _, name := range file.result.Dependencies {
			// The walk already held a header-limited secret to its header.
			_, bound := declared.HeaderBound[name]
			if _, ok := declared.Hosts[name]; !ok && !bound && !introduced[name] {
				return nil, file.hostPath + " (" + name + " is referenced but not declared)"
			}
		}
		newBindings, err := run.bindings(file.result.Credentials)
		if err != nil {
			return nil, file.hostPath + " (" + err.Error() + ")"
		}
		admitted = append(admitted, admittedTransfer{transferredFile: file, newBindings: newBindings})
	}
	return admitted, ""
}

// admittedTransfer is a transferred member whose bindings hold, with the
// secrets the seed writes for it.
type admittedTransfer struct {
	transferredFile

	newBindings []readback.Credential
}

// writeTransferSecret writes one new seed secret to the per-slug secret file.
// It is a seam so a test can fail it or make a competing edit land after the
// file was admitted.
var writeTransferSecret = writeSeedSecret

// writeManagedCopy writes one managed config copy. It is a seam so a test can
// fail a write after the rename.
var writeManagedCopy = atomicwrite.WriteFileMode

// removeManagedCopy removes a copy a failed install wrote. It is a seam so a
// test can fail the rollback.
var removeManagedCopy = os.Remove

// appendPatterns saves accepted patterns to the per-slug scope. It is a seam so
// a test can fail the save after the rename.
var appendPatterns = learnpatterns.Append

// existingCopies returns the managed unit members already in the per-slug
// agent config dir, whether or not the unit would write them: one that
// appeared while the offer was open is the user's, the seed never overwrites
// it, and the harness would merge it with what the seed writes. A dir it
// cannot list is returned itself, so the seed refuses rather than guess.
func (run seedRun) existingCopies(policy transfer.TransferPolicy) []string {
	entries, err := os.ReadDir(run.targetDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return []string{run.targetDir}
	}
	var existing []string
	for _, entry := range entries {
		if !policy.FileSupported(entry.Name()) {
			continue
		}
		if entry.Name() == claudeMCPFile && run.agentName == claudeCodeName && !run.claudeMCPProjectionPresent() {
			continue
		}
		existing = append(existing, filepath.Join(run.targetDir, entry.Name()))
	}
	return existing
}

// claudeMCPProjectionPresent reports whether the host state file currently
// projects at least one MCP server for the strict claude-code import.
func (run seedRun) claudeMCPProjectionPresent() bool {
	if run.agentName != claudeCodeName || !run.strict || run.paths == nil || run.hostHome == "" {
		return false
	}
	_, ok := claudeMCPStateMember(run.hostHome, run.paths, run.lookupEnv)
	return ok
}

func (run seedRun) managedTarget(file admittedTransfer) string {
	return filepath.Join(run.targetDir, claudeManagedCopyName(file.hostPath))
}

// installOutcome is what installTransferred did: the secrets it migrated and
// what a failed install's rollback could not undo.
type installOutcome struct {
	migrated int
	// leftoverCopies are managed copies the install wrote and could not remove.
	leftoverCopies []string
	// preservedCopies are copies that changed after the install wrote them.
	preservedCopies []string
	// unrestoredSecretFile is the secret file the rollback could not restore,
	// empty when it was restored or never written.
	unrestoredSecretFile string
	// changedSecretFile is the secret file a failed install left as it is,
	// because someone else changed it.
	changedSecretFile string
	// secretWriteConflict is true when changedSecretFile was left because a
	// secret write conflicted with a competing edit, not only a later write's
	// rollback.
	secretWriteConflict bool
	// removedSecretFile is the secret file someone else removed, which the
	// rollback did not restore.
	removedSecretFile string
	// writtenSecrets names the secrets the failed install wrote and did not
	// undo.
	writtenSecrets []string
	// unconfirmed are the files an install wrote whose durability could not be
	// confirmed: each is in place, so it is reported, never rolled back.
	unconfirmed []string
}

// installed reports whether a write's content is in place, recording path as
// unconfirmed when only a durability step after the rename failed.
func (o *installOutcome) installed(path string, err error) bool {
	if err == nil {
		// A later write that is confirmed supersedes an earlier unconfirmed one.
		o.unconfirmed = slices.DeleteFunc(o.unconfirmed, func(unconfirmed string) bool { return unconfirmed == path })
		return true
	}
	if errors.Is(err, atomicwrite.ErrInstalled) {
		if !slices.Contains(o.unconfirmed, path) {
			o.unconfirmed = append(o.unconfirmed, path)
		}
		return true
	}
	return false
}

// errPatternsUnsaved fails an install whose accepted patterns could not be saved.
var errPatternsUnsaved = errors.New("the accepted patterns could not be saved")

// writesSecrets reports whether installing admitted writes a secret.
func writesSecrets(admitted []admittedTransfer) bool {
	return slices.ContainsFunc(admitted, func(file admittedTransfer) bool { return len(file.newBindings) > 0 })
}

// secretFile is the per-slug env.secret.yaml the install writes.
func (run seedRun) secretFile() string {
	return filepath.Join(run.scopeDir, configpaths.EnvSecretFileName+".yaml")
}

// secretFileIsLink reports whether the secret file is a symbolic link, dangling
// or not: its target may be shared with another repository, whose seed the
// slug lock does not serialize, so a snapshot restore could undo that seed.
func (run seedRun) secretFileIsLink() bool {
	info, err := os.Lstat(run.secretFile())
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// errHookScript marks an install that failed on a script its hooks call.
var errHookScript = errors.New("could not write the hook script")

// installTransferred writes the scripts the unit's hooks call, so no hook is
// ever installed without its script, then every admitted member's new secrets,
// every managed copy, and the unit's accepted patterns. It snapshots the secret
// file, under the config read bound, only when it writes a secret. A failure removes the copies this call wrote
// and restores the secret file as it was, so the unit installs whole or not at
// all and a failed seed leaves no declaration behind; the outcome names what
// that rollback could not undo or left alone because someone else changed it.
func (run seedRun) installTransferred(
	admitted []admittedTransfer, unit *transferUnit, scripts []string,
) (installOutcome, error) {
	var outcome installOutcome
	var secrets *fileSnapshot
	if writesSecrets(admitted) {
		snapshot, err := snapshotFile(run.secretFile())
		if err != nil {
			return installOutcome{}, err
		}
		secrets = snapshot
	}
	var written []managedCopy
	rollBack := func(cause error) (installOutcome, error) {
		undone := run.rollBack(written, secrets)
		// A secret file the rollback left in place still holds the seed's write,
		// so that write stays unconfirmed.
		kept := cmp.Or(undone.changedSecretFile, undone.unrestoredSecretFile)
		if slices.Contains(outcome.unconfirmed, kept) {
			undone.unconfirmed = []string{kept}
		}
		return undone, cause
	}
	if len(admitted) == 0 {
		// A refused unit installs no hook that would call one.
		scripts = nil
	}
	written, err := run.installScripts(scripts, &outcome)
	if err != nil {
		return rollBack(err)
	}
	for _, file := range admitted {
		for _, credential := range file.newBindings {
			// One secret per write, so a write already in place never stops
			// the next one.
			edit, err := writeTransferSecret(run.scopeDir, credential)
			if errors.Is(err, envsecret.ErrSecretFileChanged) {
				secrets.conflict = true
				return rollBack(err)
			}
			if !outcome.installed(secrets.path, err) {
				return rollBack(err)
			}
			secrets.record(credential.EnvVar, edit)
		}
		outcome.migrated += len(file.result.Credentials)
	}
	for _, file := range admitted {
		target := run.managedTarget(file)
		err := writeManagedCopy(target, file.result.Content, managedConfigMode)
		if !outcome.installed(target, err) {
			// gomutants:disable-next-line ERRORF_WRAP reason="the caller reports a failed install by its files and never reads the cause"
			return rollBack(fmt.Errorf("write managed config %s: %w", file.path, err))
		}
		written = append(written, managedCopy{path: target, content: file.result.Content})
	}
	if !run.saveAcceptedPatterns(unit) {
		return rollBack(errPatternsUnsaved)
	}
	return outcome, nil
}

// installScripts copies the hook scripts at paths, stopping at the first that
// fails, and returns the copies it created.
func (run seedRun) installScripts(paths []string, outcome *installOutcome) ([]managedCopy, error) {
	var written []managedCopy
	for _, path := range paths {
		target := run.hookScripts.target(path)
		created, err := run.hookScripts.install(path)
		if !outcome.installed(target, err) {
			// gomutants:disable-next-line ERRORF_WRAP reason="the caller only prints the cause"
			return written, fmt.Errorf("%w `%s`: %w", errHookScript, target, err)
		}
		if created {
			written = append(written, managedCopy{path: target, content: run.hookScripts.load(path).content})
		}
	}
	return written, nil
}

// managedCopy is a copy this install wrote.
type managedCopy struct {
	path    string
	content []byte
}

// changed reports whether the path no longer holds the regular file the install
// wrote. A path that is gone has not changed: there is nothing left to keep.
func (c managedCopy) changed() bool {
	info, err := os.Lstat(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	// Only a regular file is read: a FIFO would block, and a link is not the copy.
	if err != nil || !info.Mode().IsRegular() {
		return true
	}
	current, err := configread.ReadFile(c.path)
	return err != nil || !bytes.Equal(current, c.content)
}

// rollBack removes the copies a failed install wrote and, when the install
// writes secrets, restores the secret file from its snapshot. A copy or secret
// file that someone else changed in between is kept. The outcome names what was
// kept, what could not be removed, and the secret file it could not restore,
// which may hold the user's own declarations and is never offered for removal.
func (run seedRun) rollBack(written []managedCopy, secrets *fileSnapshot) installOutcome {
	var outcome installOutcome
	for _, managed := range written {
		if managed.changed() {
			outcome.preservedCopies = append(outcome.preservedCopies, managed.path)
		} else if ignoreError(removeManagedCopy(managed.path), os.ErrNotExist) != nil {
			outcome.leftoverCopies = append(outcome.leftoverCopies, managed.path)
		}
	}
	// A file the seed never wrote needs no restore.
	switch {
	case secrets == nil:
	case secrets.conflict:
		// A competing edit won the write, so the snapshot must not replace it;
		// names is empty when the conflict hit the install's first write.
		outcome.changedSecretFile, outcome.secretWriteConflict = secrets.path, true
		outcome.writtenSecrets = secrets.names
	case !secrets.wrote:
	case secrets.removedByOthers():
		outcome.removedSecretFile, outcome.writtenSecrets = secrets.path, secrets.names
	case secrets.changedByOthers():
		outcome.changedSecretFile, outcome.writtenSecrets = secrets.path, secrets.names
	case secrets.restore() != nil:
		outcome.unrestoredSecretFile, outcome.writtenSecrets = secrets.path, secrets.names
	}
	return outcome
}

// removeDirectory is a seam so a test can fail a directory removal.
var removeDirectory = syscall.Rmdir

// removeEmptyDirectories removes root and the directories below it, deepest
// first, keeping every one that holds something.
func removeEmptyDirectories(root string) error {
	var directories []string
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			directories = append(directories, path)
		}
		return err
	})
	for _, directory := range slices.Backward(directories) {
		err := removeDirectory(directory)
		if err != nil && !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, os.ErrNotExist) {
			// Rmdir reports a bare errno, which names no directory.
			return fmt.Errorf("remove %s: %w", directory, err)
		}
	}
	return ignoreError(walkErr, os.ErrNotExist)
}

// fileSnapshot is a file's content and mode before the seed wrote it, or its
// absence, and what the seed's writes left.
type fileSnapshot struct {
	path    string
	existed bool
	data    []byte
	mode    os.FileMode

	wrote       bool
	lastWritten []byte
	// overwroteForeign is true once a write of the seed's read a file that was
	// not as the seed had left it.
	overwroteForeign bool
	// conflict is true when the install's secret write aborted because the file
	// changed after it was parsed, so rollback leaves the competing edit alone.
	conflict bool
	// names are the secrets the seed wrote.
	names []string
}

func snapshotFile(path string) (*fileSnapshot, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return &fileSnapshot{
			// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="restore removes a file that did not exist, so its mode is never read"
			path: path, existed: false, data: nil, mode: 0,
			wrote: false, lastWritten: nil, overwroteForeign: false, conflict: false, names: nil,
		}, nil
	}
	// gomutants:disable-next-line BRANCH_IF reason="a path stat cannot read, the read cannot open either, and it fails with the same error"
	if err != nil {
		return nil, fmt.Errorf("read %s before the seed writes it: %w", path, err)
	}
	data, err := configread.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s before the seed writes it: %w", path, err)
	}
	return &fileSnapshot{
		path: path, existed: true, data: data, mode: info.Mode().Perm(),
		wrote: false, lastWritten: nil, overwroteForeign: false, conflict: false, names: nil,
	}, nil
}

// record notes a write of the seed's.
func (s *fileSnapshot) record(name string, edit envsecret.SecretEdit) {
	if !slices.Contains(s.names, name) {
		s.names = append(s.names, name)
	}
	existed, content := s.existed, s.data
	if s.wrote {
		existed, content = true, s.lastWritten
	}
	if edit.Existed != existed || !bytes.Equal(edit.Before, content) {
		s.overwroteForeign = true
	}
	s.wrote, s.lastWritten = true, edit.After
}

// removedByOthers reports whether the file is gone although it held something
// the seed did not write.
func (s fileSnapshot) removedByOthers() bool {
	_, err := os.Lstat(s.path)
	return errors.Is(err, os.ErrNotExist) && (s.existed || s.overwroteForeign)
}

// changedByOthers reports whether the file holds something the seed did not
// write. A file that is gone holds nothing.
func (s fileSnapshot) changedByOthers() bool {
	return s.overwroteForeign || managedCopy{path: s.path, content: s.lastWritten}.changed()
}

// restore puts the file back as the snapshot found it.
func (s fileSnapshot) restore() error {
	if !s.existed {
		return ignoreError(removeManagedCopy(s.path), os.ErrNotExist)
	}
	return ignoreError(atomicwrite.WriteFileMode(s.path, s.data, s.mode), atomicwrite.ErrInstalled)
}

// ignoreError returns err unless it is ignored: a copy already gone needs no
// removal, and a write whose only failure followed the rename is in place.
func ignoreError(err, ignored error) error {
	if errors.Is(err, ignored) {
		return nil
	}
	return err
}
