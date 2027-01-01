package homemanifest

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// MergeRequest is the input to Merge. Base is the manifest of the image the
// volume was last synced with; nil means the volume predates manifests.
type MergeRequest struct {
	Base   *Manifest `json:"base,omitempty"`
	Theirs Manifest  `json:"theirs"`
}

// MergeResult reports what a merge did. Conflicts lists the user paths kept
// over an incompatible image change, sorted; Kept counts existing paths kept by
// a pre-manifest merge.
type MergeResult struct {
	Conflicts []string `json:"conflicts"`
	Kept      int      `json:"kept"`
}

// imageHomePath is where Merge reads image files from when copying entries.
// Inside the guest helper this is the new image's /home/dev next to the mounted
// volume. Tests substitute a fixture tree.
var imageHomePath = "/home/dev"

// Filesystem operations are variables so tests can exercise their error paths.
var (
	removePath     = os.Remove
	createTempFile = os.CreateTemp
	closeTempFile  = func(file *os.File) error { return file.Close() }
	chtimesPath    = os.Chtimes
	chmodPath      = os.Chmod
	renamePath     = os.Rename
	symlinkPath    = os.Symlink
	makeDirectory  = os.Mkdir
	removeTree     = os.RemoveAll
	syncJournal    = func(file *os.File) error { return file.Sync() }
)

const (
	replacementBackupPrefix   = ".home-merge-backup-"
	replacementJournalPrefix  = ".home-merge-journal-"
	replacementJournalVersion = 1
	replacementNameAttempts   = 8
)

// replacementRandomSuffix generates the random part of a replacement backup or
// journal name. It is a variable so tests can force a name collision.
var replacementRandomSuffix = func() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// Merge applies the three-way merge of Theirs against Base onto the home tree
// at root, reading image file contents from imageHomePath.
func Merge(root string, req MergeRequest) (MergeResult, error) {
	return mergeFrom(root, imageHomePath, req)
}

type mergePlan struct {
	manifestsPresent    bool
	writes              []Entry
	removals            []string
	dirRemovals         []string
	requiredDirRemovals map[string]struct{}
	replacementRemovals map[string]struct{}
	replacementBackups  map[string]string
	replacementJournals map[string]string
	directoryModes      map[string]fs.FileMode
	deletedPaths        map[string]struct{}
	conflicts           []string
	kept                int
}

// kindOpaque marks a volume entry whose filesystem type the manifest format
// cannot describe (a FIFO, socket, or device). It never matches a manifest
// kind, so the path remains a conflict without opening or hashing the entry.
const kindOpaque Kind = "opaque"

type volumeEntry struct {
	fullPath      string
	kind          Kind
	mode          fs.FileMode
	size          int64
	mtimeUnixNano int64
	target        string
	digest        string
	digestLoaded  bool
}

func newMergePlan() mergePlan {
	//exhaustruct:ignore // slices and scalars are zero-value defaults; only the maps are allocated
	return mergePlan{
		requiredDirRemovals: map[string]struct{}{},
		replacementRemovals: map[string]struct{}{},
		replacementBackups:  map[string]string{},
		replacementJournals: map[string]string{},
		directoryModes:      map[string]fs.FileMode{},
		deletedPaths:        map[string]struct{}{},
	}
}

func mergeFrom(root, source string, req MergeRequest) (MergeResult, error) {
	if err := validateMergeRoot(root); err != nil {
		return MergeResult{}, err
	}
	if err := req.Theirs.validate(); err != nil {
		return MergeResult{}, err
	}
	if req.Base != nil {
		if err := req.Base.validate(); err != nil {
			return MergeResult{}, err
		}
	}

	baseEntries, theirsEntries, paths := buildMergeIndex(req)
	if req.Base != nil {
		if err := recoverInterruptedReplacements(root); err != nil {
			return MergeResult{}, err
		}
	}
	plan := newMergePlan()
	plan.manifestsPresent = req.Base != nil
	for relative, entry := range theirsEntries {
		if entry.Kind == KindDir {
			plan.directoryModes[relative] = entry.Mode
		}
	}
	if err := planMerge(root, req.Base != nil, baseEntries, theirsEntries, paths, &plan); err != nil {
		return MergeResult{}, err
	}
	if err := applyPlan(root, source, &plan); err != nil {
		return MergeResult{}, err
	}
	return resultOfPlan(&plan), nil
}

func validateMergeRoot(root string) error {
	info, err := lstatPath(root)
	if err != nil {
		return fmt.Errorf("stat home root: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("home root %s is not a directory", root)
	}
	return nil
}

func buildMergeIndex(req MergeRequest) (map[string]Entry, map[string]Entry, []string) {
	var baseEntries map[string]Entry
	if req.Base != nil {
		baseEntries = make(map[string]Entry, len(req.Base.Entries))
		for _, entry := range req.Base.Entries {
			baseEntries[entry.Path] = entry
		}
	}
	theirsEntries := make(map[string]Entry, len(req.Theirs.Entries))
	paths := make([]string, 0, len(req.Theirs.Entries)+len(baseEntries))
	for _, entry := range req.Theirs.Entries {
		theirsEntries[entry.Path] = entry
		paths = append(paths, entry.Path)
	}
	if req.Base != nil {
		for _, entry := range req.Base.Entries {
			if _, exists := theirsEntries[entry.Path]; !exists {
				paths = append(paths, entry.Path)
			}
		}
	}
	slices.Sort(paths)
	return baseEntries, theirsEntries, paths
}

func planMerge(
	root string,
	manifestsPresent bool,
	baseEntries map[string]Entry,
	theirsEntries map[string]Entry,
	paths []string,
	plan *mergePlan,
) error {
	for _, relative := range paths {
		baseEntry, hasBase := baseEntries[relative]
		theirEntry, hasTheirs := theirsEntries[relative]
		volume, exists, err := loadVolumeEntry(root, relative)
		if err != nil {
			return err
		}
		if !manifestsPresent {
			planPreManifestPath(plan, exists, theirEntry)
			continue
		}
		if !exists && hasBase {
			plan.deletedPaths[relative] = struct{}{}
		}
		if err := planManifestPath(
			plan, relative, baseEntry, hasBase, theirEntry, hasTheirs, volume, exists,
		); err != nil {
			return err
		}
	}
	if len(plan.deletedPaths) > 0 {
		writes := plan.writes[:0]
		for _, entry := range plan.writes {
			if !hasAncestorIn(entry.Path, plan.deletedPaths) {
				writes = append(writes, entry)
			}
		}
		plan.writes = writes
	}
	return nil
}

func planPreManifestPath(plan *mergePlan, exists bool, entry Entry) {
	if exists {
		plan.kept++
		return
	}
	plan.writes = append(plan.writes, entry)
}

func planManifestPath(
	plan *mergePlan,
	relative string,
	baseEntry Entry,
	hasBase bool,
	theirEntry Entry,
	hasTheirs bool,
	volume *volumeEntry,
	exists bool,
) error {
	if hasBase && !hasTheirs {
		return planImageRemovedPath(plan, relative, baseEntry, volume, exists)
	}
	if !hasBase && hasTheirs {
		return planImageAddedPath(plan, relative, theirEntry, volume, exists)
	}
	return planImageChangedPath(plan, relative, baseEntry, theirEntry, volume, exists)
}

func planImageRemovedPath(
	plan *mergePlan, relative string, baseEntry Entry, volume *volumeEntry, exists bool,
) error {
	if !exists {
		return nil
	}
	matchesBase, err := volumeMatchesBase(volume, baseEntry)
	if err != nil {
		return err
	}
	if !matchesBase {
		plan.conflicts = append(plan.conflicts, relative)
		return nil
	}
	if baseEntry.Kind == KindDir {
		plan.dirRemovals = append(plan.dirRemovals, relative)
	} else {
		plan.removals = append(plan.removals, relative)
	}
	return nil
}

func planImageAddedPath(
	plan *mergePlan, relative string, theirEntry Entry, volume *volumeEntry, exists bool,
) error {
	if !exists {
		plan.writes = append(plan.writes, theirEntry)
		return nil
	}
	matchesTheirs, err := volumeMatchesTheirs(volume, theirEntry)
	if err != nil {
		return err
	}
	if !matchesTheirs {
		plan.conflicts = append(plan.conflicts, relative)
	}
	return nil
}

func planImageChangedPath(
	plan *mergePlan,
	relative string,
	baseEntry Entry,
	theirEntry Entry,
	volume *volumeEntry,
	exists bool,
) error {
	if semanticEntryEqual(baseEntry, theirEntry) || !exists {
		return nil
	}
	matchesBase, err := volumeMatchesBase(volume, baseEntry)
	if err != nil {
		return err
	}
	if matchesBase {
		planWrite(plan, relative, baseEntry, theirEntry)
		return nil
	}
	matchesTheirs, err := volumeMatchesTheirs(volume, theirEntry)
	if err != nil {
		return err
	}
	if matchesTheirs {
		return nil
	}
	plan.conflicts = append(plan.conflicts, relative)
	return nil
}

func planWrite(plan *mergePlan, relative string, baseEntry, theirEntry Entry) {
	if baseEntry.Kind == KindDir && theirEntry.Kind != KindDir {
		plan.requiredDirRemovals[relative] = struct{}{}
		plan.dirRemovals = append(plan.dirRemovals, relative)
	} else if baseEntry.Kind != KindDir && theirEntry.Kind == KindDir {
		plan.removals = append(plan.removals, relative)
		plan.replacementRemovals[relative] = struct{}{}
	}
	plan.writes = append(plan.writes, theirEntry)
}

func applyPlan(root, source string, plan *mergePlan) error {
	skippedWrites := map[string]struct{}{}
	for _, relative := range plan.removals {
		fullPath := filepath.Join(root, filepath.FromSlash(relative))
		if _, replacement := plan.replacementRemovals[relative]; replacement {
			if err := renameAsideReplacement(root, plan, relative, fullPath); err != nil {
				return errors.Join(err, rollbackReplacements(root, plan))
			}
			continue
		}
		if err := removePath(fullPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", relative, err)
		}
	}
	if err := applyDirRemovals(root, plan, skippedWrites); err != nil {
		return errors.Join(err, rollbackReplacements(root, plan))
	}
	for _, entry := range plan.writes {
		if _, skipped := skippedWrites[entry.Path]; skipped {
			continue
		}
		blocked, err := applyWrite(root, source, entry, plan.directoryModes)
		if err != nil {
			return errors.Join(err, rollbackReplacements(root, plan))
		}
		if !blocked {
			continue
		}
		if plan.manifestsPresent {
			plan.conflicts = append(plan.conflicts, entry.Path)
		} else {
			plan.kept++
		}
	}
	return commitReplacements(plan)
}

// replacementJournalRecord records one replacement backup owned by an
// interrupted merge: the target path whose base entry was moved aside and the
// sibling backup path it was moved to.
type replacementJournalRecord struct {
	Version int    `json:"v"`
	Target  string `json:"target"`
	Backup  string `json:"backup"`
}

func allocateReplacementPath(root, relative, prefix string) (string, error) {
	directory := filepath.Join(root, filepath.Dir(filepath.FromSlash(relative)))
	for range replacementNameAttempts {
		suffix, err := replacementRandomSuffix()
		if err != nil {
			return "", fmt.Errorf("allocate %s path for %s: %w", prefix, relative, err)
		}
		candidate := filepath.Join(directory, prefix+suffix)
		if _, err := lstatPath(candidate); errors.Is(err, fs.ErrNotExist) {
			return candidate, nil
		} else if err != nil {
			return "", fmt.Errorf("stat %s path for %s: %w", prefix, relative, err)
		}
	}
	return "", fmt.Errorf("could not allocate a unique %s path for %s", prefix, relative)
}

func writeReplacementJournal(root, relative, backup string) (string, error) {
	backupRelative, err := filepath.Rel(root, backup)
	if err != nil {
		return "", fmt.Errorf("resolve replacement backup for %s: %w", relative, err)
	}
	record := replacementJournalRecord{
		Version: replacementJournalVersion,
		Target:  relative,
		Backup:  filepath.ToSlash(backupRelative),
	}
	data, err := json.Marshal(record)
	if err != nil {
		return "", fmt.Errorf("encode replacement journal for %s: %w", relative, err)
	}
	file, err := createTempFile(root, replacementJournalPrefix+"*")
	if err != nil {
		return "", fmt.Errorf("create replacement journal for %s: %w", relative, err)
	}
	journalPath := file.Name()
	if _, err := file.Write(data); err != nil {
		_ = closeTempFile(file)
		_ = removePath(journalPath)
		return "", fmt.Errorf("write replacement journal for %s: %w", relative, err)
	}
	if err := syncJournal(file); err != nil {
		_ = closeTempFile(file)
		_ = removePath(journalPath)
		return "", fmt.Errorf("sync replacement journal for %s: %w", relative, err)
	}
	if err := closeTempFile(file); err != nil {
		_ = removePath(journalPath)
		return "", fmt.Errorf("close replacement journal for %s: %w", relative, err)
	}
	return journalPath, nil
}

func removeReplacementJournal(journalPath string) error {
	if journalPath == "" {
		return nil
	}
	if err := removePath(journalPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove replacement journal: %w", err)
	}
	return nil
}

// recoverInterruptedReplacements rolls back replacements recorded in the merge
// journal. Only journaled backups are recovered: a user entry that merely looks
// like a backup sibling is never touched. The backup preserves the pre-merge
// base entry, so the next merge sees the path as unchanged and retries the
// replacement instead of treating its absence as a user deletion.
func recoverInterruptedReplacements(root string) error {
	entries, err := readDirectory(root)
	if err != nil {
		return fmt.Errorf("read home root for replacement journals: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, replacementJournalPrefix) || !entry.Type().IsRegular() {
			continue
		}
		journalPath := filepath.Join(root, name)
		record, ok, err := readReplacementJournal(journalPath)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if err := recoverReplacementJournal(root, journalPath, record); err != nil {
			return err
		}
	}
	return nil
}

func readReplacementJournal(journalPath string) (replacementJournalRecord, bool, error) {
	data, err := os.ReadFile(journalPath)
	if err != nil {
		return replacementJournalRecord{}, false, fmt.Errorf("read replacement journal: %w", err)
	}
	var record replacementJournalRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return replacementJournalRecord{}, false, nil //nolint:nilerr // a journal-like user file is ignored, not a recovery failure
	}
	if record.Version != replacementJournalVersion || validatePath(record.Target) != nil ||
		validatePath(record.Backup) != nil ||
		path.Dir(record.Target) != path.Dir(record.Backup) ||
		!strings.HasPrefix(path.Base(record.Backup), replacementBackupPrefix) {
		return replacementJournalRecord{}, false, nil //nolint:nilerr // a foreign entry that merely matches the journal prefix is ignored
	}
	return record, true, nil
}

func recoverReplacementJournal(root, journalPath string, record replacementJournalRecord) error {
	blocked, err := ancestorBlocks(root, record.Target)
	if err != nil {
		return err
	}
	if blocked {
		return nil
	}
	backup := filepath.Join(root, filepath.FromSlash(record.Backup))
	if _, err := lstatPath(backup); errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		if removeErr := removeReplacementJournal(journalPath); removeErr != nil {
			return fmt.Errorf("remove stale replacement journal for %s: %w", record.Target, removeErr)
		}
		return nil
	} else if err != nil {
		return fmt.Errorf("stat replacement backup for %s: %w", record.Target, err)
	}
	target := filepath.Join(root, filepath.FromSlash(record.Target))
	if _, targetErr := lstatPath(target); targetErr == nil {
		if removeErr := removeTree(target); removeErr != nil {
			return fmt.Errorf("remove unfinished replacement %s: %w", record.Target, removeErr)
		}
	} else if !errors.Is(targetErr, fs.ErrNotExist) {
		return fmt.Errorf("stat unfinished replacement %s: %w", record.Target, targetErr)
	}
	if err := renamePath(backup, target); err != nil {
		return fmt.Errorf("restore interrupted replacement %s: %w", record.Target, err)
	}
	if err := removeReplacementJournal(journalPath); err != nil {
		return fmt.Errorf("remove replacement journal for %s: %w", record.Target, err)
	}
	return nil
}

func renameAsideReplacement(root string, plan *mergePlan, relative, fullPath string) error {
	if _, err := lstatPath(fullPath); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("stat %s: %w", relative, err)
	}
	backup, err := allocateReplacementPath(root, relative, replacementBackupPrefix)
	if err != nil {
		return err
	}
	journalPath, err := writeReplacementJournal(root, relative, backup)
	if err != nil {
		return err
	}
	if err := renamePath(fullPath, backup); err != nil {
		setAsideErr := fmt.Errorf("set aside %s for replacement: %w", relative, err)
		if journalErr := removeReplacementJournal(journalPath); journalErr != nil {
			return errors.Join(setAsideErr, journalErr)
		}
		return setAsideErr
	}
	plan.replacementBackups[relative] = backup
	plan.replacementJournals[relative] = journalPath
	return nil
}

func commitReplacements(plan *mergePlan) error {
	relativePaths := slices.Sorted(maps.Keys(plan.replacementBackups))
	for _, relative := range relativePaths {
		if err := removePath(plan.replacementBackups[relative]); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove replacement backup for %s: %w", relative, err)
		}
		if err := removeReplacementJournal(plan.replacementJournals[relative]); err != nil {
			return fmt.Errorf("remove replacement journal for %s: %w", relative, err)
		}
		delete(plan.replacementBackups, relative)
		delete(plan.replacementJournals, relative)
	}
	return nil
}

func rollbackReplacements(root string, plan *mergePlan) error {
	relativePaths := slices.Sorted(maps.Keys(plan.replacementBackups))
	var errs []error
	for _, relative := range relativePaths {
		backup := plan.replacementBackups[relative]
		target := filepath.Join(root, filepath.FromSlash(relative))
		if _, targetErr := lstatPath(target); targetErr == nil {
			if removeErr := removeTree(target); removeErr != nil {
				errs = append(errs, fmt.Errorf("remove unfinished replacement %s: %w", relative, removeErr))
				continue
			}
		} else if !errors.Is(targetErr, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("stat unfinished replacement %s: %w", relative, targetErr))
			continue
		}
		if renameErr := renamePath(backup, target); renameErr != nil {
			errs = append(errs, fmt.Errorf("restore replacement %s: %w", relative, renameErr))
			continue
		}
		if journalErr := removeReplacementJournal(plan.replacementJournals[relative]); journalErr != nil {
			errs = append(errs, fmt.Errorf("remove replacement journal for %s: %w", relative, journalErr))
		}
		delete(plan.replacementBackups, relative)
		delete(plan.replacementJournals, relative)
	}
	return errors.Join(errs...)
}

func resultOfPlan(plan *mergePlan) MergeResult {
	conflicts := plan.conflicts
	slices.Sort(conflicts)
	conflicts = slices.Compact(conflicts)
	if conflicts == nil {
		conflicts = []string{}
	}
	return MergeResult{Conflicts: conflicts, Kept: plan.kept}
}

func applyDirRemovals(root string, plan *mergePlan, skippedWrites map[string]struct{}) error {
	directories := slices.Clone(plan.dirRemovals)
	slices.SortFunc(directories, func(a, b string) int {
		depthA := strings.Count(a, "/")
		depthB := strings.Count(b, "/")
		if depthA != depthB {
			return depthB - depthA
		}
		return strings.Compare(b, a)
	})
	for _, relative := range directories {
		if err := applyDirRemoval(root, plan, relative, skippedWrites); err != nil {
			return err
		}
	}
	return nil
}

func applyDirRemoval(
	root string, plan *mergePlan, relative string, skippedWrites map[string]struct{},
) error {
	fullPath := filepath.Join(root, filepath.FromSlash(relative))
	info, err := lstatPath(fullPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat %s: %w", relative, err)
	}
	if !info.IsDir() {
		return nil
	}
	children, err := readDirectory(fullPath)
	if err != nil {
		return fmt.Errorf("read directory %s: %w", relative, err)
	}
	if _, required := plan.requiredDirRemovals[relative]; required {
		if len(children) > 0 {
			plan.conflicts = append(plan.conflicts, relative)
			skippedWrites[relative] = struct{}{}
			return nil
		}
		return renameAsideReplacement(root, plan, relative, fullPath)
	}
	if len(children) > 0 {
		return nil
	}
	if err := removePath(fullPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove directory %s: %w", relative, err)
	}
	return nil
}

func applyWrite(root, source string, entry Entry, directoryModes map[string]fs.FileMode) (bool, error) {
	blocked, err := ancestorBlocks(root, entry.Path)
	if err != nil {
		return false, err
	}
	if blocked {
		return true, nil
	}

	fullPath := filepath.Join(root, filepath.FromSlash(entry.Path))
	switch entry.Kind {
	case KindDir:
		return false, writeDirectoryEntry(root, entry, fullPath, directoryModes)
	case KindFile:
		if err := ensureParentDirectories(root, entry.Path, directoryModes); err != nil {
			return false, err
		}
		return false, writeFileEntry(source, entry, fullPath)
	case KindSymlink:
		if err := ensureParentDirectories(root, entry.Path, directoryModes); err != nil {
			return false, err
		}
		return false, writeSymlinkEntry(entry, fullPath)
	case kindOpaque:
		return false, fmt.Errorf("write %s: unknown entry kind %q", entry.Path, entry.Kind)
	default:
		return false, fmt.Errorf("write %s: unknown entry kind %q", entry.Path, entry.Kind)
	}
}

func writeDirectoryEntry(root string, entry Entry, fullPath string, directoryModes map[string]fs.FileMode) error {
	if err := ensureParentDirectories(root, entry.Path, directoryModes); err != nil {
		return err
	}
	info, err := lstatPath(fullPath)
	switch {
	case err == nil:
		if !info.IsDir() {
			return fmt.Errorf("create directory %s: path exists as non-directory", entry.Path)
		}
	case errors.Is(err, fs.ErrNotExist):
		if mkdirErr := makeDirectory(fullPath, entry.Mode); mkdirErr != nil {
			return fmt.Errorf("create directory %s: %w", entry.Path, mkdirErr)
		}
	default:
		return fmt.Errorf("stat %s: %w", entry.Path, err)
	}
	if chmodErr := chmodPath(fullPath, entry.Mode); chmodErr != nil {
		return fmt.Errorf("chmod %s: %w", entry.Path, chmodErr)
	}
	return nil
}

func writeFileEntry(source string, entry Entry, fullPath string) error {
	sourcePath := filepath.Join(source, filepath.FromSlash(entry.Path))
	sourceInfo, err := lstatPath(sourcePath)
	if err != nil {
		return fmt.Errorf("stat image file %s: %w", entry.Path, err)
	}
	if !sourceInfo.Mode().IsRegular() {
		return fmt.Errorf("image entry %s is not a regular file", entry.Path)
	}
	sourceFile, err := openPath(sourcePath)
	if err != nil {
		return fmt.Errorf("open image file %s: %w", entry.Path, err)
	}
	defer func() { _ = sourceFile.Close() }()

	tempFile, err := createTempFile(filepath.Dir(fullPath), ".home-merge-*")
	if err != nil {
		return fmt.Errorf("create temporary file for %s: %w", entry.Path, err)
	}
	tempName := tempFile.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = removePath(tempName)
		}
	}()

	hash := sha256.New()
	written, err := copyContents(io.MultiWriter(tempFile, hash), sourceFile)
	if err != nil {
		_ = closeTempFile(tempFile)
		return fmt.Errorf("copy image file %s: %w", entry.Path, err)
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	if written != entry.Size || digest != entry.Digest {
		_ = closeTempFile(tempFile)
		return fmt.Errorf("image file %s does not match its manifest entry", entry.Path)
	}
	if err := closeTempFile(tempFile); err != nil {
		return fmt.Errorf("close temporary file for %s: %w", entry.Path, err)
	}
	mtime := time.Unix(0, entry.MtimeUnixNano)
	if err := chtimesPath(tempName, mtime, mtime); err != nil {
		return fmt.Errorf("set mtime of %s: %w", entry.Path, err)
	}
	if err := chmodPath(tempName, entry.Mode); err != nil {
		return fmt.Errorf("chmod %s: %w", entry.Path, err)
	}
	if err := renamePath(tempName, fullPath); err != nil {
		return fmt.Errorf("install %s: %w", entry.Path, err)
	}
	renamed = true
	return nil
}

func writeSymlinkEntry(entry Entry, fullPath string) error {
	tempFile, err := createTempFile(filepath.Dir(fullPath), ".home-merge-*")
	if err != nil {
		return fmt.Errorf("reserve temporary path for %s: %w", entry.Path, err)
	}
	tempName := tempFile.Name()
	if err := closeTempFile(tempFile); err != nil {
		_ = removePath(tempName)
		return fmt.Errorf("reserve temporary path for %s: %w", entry.Path, err)
	}
	if err := removePath(tempName); err != nil {
		return fmt.Errorf("reserve temporary path for %s: %w", entry.Path, err)
	}
	if err := symlinkPath(entry.Target, tempName); err != nil {
		return fmt.Errorf("create symlink %s: %w", entry.Path, err)
	}
	if err := renamePath(tempName, fullPath); err != nil {
		_ = removePath(tempName)
		return fmt.Errorf("install symlink %s: %w", entry.Path, err)
	}
	return nil
}

func ensureParentDirectories(root, relative string, directoryModes map[string]fs.FileMode) error {
	parent := path.Dir(relative)
	if parent == "." {
		return nil
	}
	segments := strings.Split(parent, "/")
	for index := range segments {
		prefix := strings.Join(segments[:index+1], "/")
		fullPath := filepath.Join(root, filepath.FromSlash(prefix))
		info, err := lstatPath(fullPath)
		switch {
		case err == nil:
			if !info.IsDir() {
				return fmt.Errorf("create parent directory for %s: %s is not a directory", relative, prefix)
			}
			continue
		case errors.Is(err, fs.ErrNotExist):
			mode := fs.FileMode(0o750)
			if manifestMode, ok := directoryModes[prefix]; ok {
				mode = manifestMode
			}
			if mkdirErr := makeDirectory(fullPath, mode); mkdirErr != nil {
				return fmt.Errorf("create parent directory for %s: %w", relative, mkdirErr)
			}
			if chmodErr := chmodPath(fullPath, mode); chmodErr != nil {
				return fmt.Errorf("chmod parent directory %s: %w", prefix, chmodErr)
			}
		default:
			return fmt.Errorf("stat parent directory %s: %w", prefix, err)
		}
	}
	return nil
}

func hasAncestorIn(relative string, directories map[string]struct{}) bool {
	segments := strings.Split(relative, "/")
	for index := 1; index < len(segments); index++ {
		if _, ok := directories[strings.Join(segments[:index], "/")]; ok {
			return true
		}
	}
	return false
}

func ancestorBlocks(root, relative string) (bool, error) {
	segments := strings.Split(relative, "/")
	for index := 1; index < len(segments); index++ {
		prefix := strings.Join(segments[:index], "/")
		fullPath := filepath.Join(root, filepath.FromSlash(prefix))
		info, err := lstatPath(fullPath)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("stat %s: %w", prefix, err)
		}
		if !info.IsDir() {
			return true, nil
		}
	}
	return false, nil
}

func loadVolumeEntry(root, relative string) (*volumeEntry, bool, error) {
	blocked, err := ancestorBlocks(root, relative)
	if err != nil {
		return nil, false, err
	}
	if blocked {
		return nil, false, nil
	}
	fullPath := filepath.Join(root, filepath.FromSlash(relative))
	info, err := lstatPath(fullPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("stat %s: %w", relative, err)
	}
	entry := &volumeEntry{
		fullPath:      fullPath,
		kind:          "",
		mode:          info.Mode().Perm(),
		size:          info.Size(),
		mtimeUnixNano: info.ModTime().UnixNano(),
		target:        "",
		digest:        "",
		digestLoaded:  false,
	}
	switch mode := info.Mode(); {
	case mode.IsRegular():
		entry.kind = KindFile
	case mode.IsDir():
		entry.kind = KindDir
	case mode&os.ModeSymlink != 0:
		target, err := readlinkPath(fullPath)
		if err != nil {
			return nil, false, fmt.Errorf("read symlink %s: %w", relative, err)
		}
		entry.kind = KindSymlink
		entry.target = target
	default:
		entry.kind = kindOpaque
	}
	return entry, true, nil
}

func volumeMatchesBase(volume *volumeEntry, base Entry) (bool, error) {
	if volume.kind != base.Kind {
		return false, nil
	}
	switch base.Kind {
	case KindFile:
		if volume.mode != base.Mode {
			return false, nil
		}
		if volume.size == base.Size && volume.mtimeUnixNano == base.MtimeUnixNano {
			return true, nil
		}
		digest, err := volumeDigest(volume)
		if err != nil {
			return false, err
		}
		return digest == base.Digest, nil
	case KindDir:
		return volume.mode == base.Mode, nil
	case KindSymlink:
		return volume.mode == base.Mode && volume.target == base.Target, nil
	case kindOpaque:
		return false, nil
	default:
		return false, nil
	}
}

func volumeMatchesTheirs(volume *volumeEntry, theirs Entry) (bool, error) {
	if volume.kind != theirs.Kind {
		return false, nil
	}
	switch theirs.Kind {
	case KindFile:
		if volume.mode != theirs.Mode {
			return false, nil
		}
		if volume.size == theirs.Size && volume.mtimeUnixNano == theirs.MtimeUnixNano {
			return true, nil
		}
		digest, err := volumeDigest(volume)
		if err != nil {
			return false, err
		}
		return digest == theirs.Digest, nil
	case KindDir:
		return volume.mode == theirs.Mode, nil
	case KindSymlink:
		return volume.mode == theirs.Mode && volume.target == theirs.Target, nil
	case kindOpaque:
		return false, nil
	default:
		return false, nil
	}
}

// volumeDigestHook hashes a volume file whose stat differs from the manifest
// base; tests replace it to prove a stat-matching file is never hashed.
var volumeDigestHook = fileDigest

func volumeDigest(volume *volumeEntry) (string, error) {
	if volume.digestLoaded {
		return volume.digest, nil
	}
	digest, err := volumeDigestHook(volume.fullPath)
	if err != nil {
		return "", err
	}
	volume.digest = digest
	volume.digestLoaded = true
	return digest, nil
}

func semanticEntryEqual(older, newer Entry) bool {
	return older.Kind == newer.Kind &&
		older.Mode == newer.Mode &&
		older.Digest == newer.Digest &&
		older.Target == newer.Target
}
