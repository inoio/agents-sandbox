// Package projectguard holds, for one command, the project config files the
// user approved, and verifies that every read of a project file returns exactly
// the approved bytes (see specs/configuration/project-config-trust.md). It is
// a leaf: the readers in configread, filewalk, viperconfig, homeconfig,
// envsecret, configmerge, and image route their project reads through it.
package projectguard

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
)

// ErrNotApproved reports a project file read whose bytes differ from the
// approved ones, or a file under the project config dir the approval does not
// hold.
var ErrNotApproved = errors.New("project config changed since it was approved")

// Approval is what the user approved for one path: the digest of its bytes
// (hex SHA-256), or that the source was absent and must stay unread.
type Approval struct {
	Digest string
	Absent bool
}

type guard struct {
	roots []string
	// exactRoots guard only the named path itself, never a child, so a
	// symlinked or directory exact input does not cover other files under it.
	exactRoots []string
	reads      map[string]Approval
	// locations record where each guarded root resolved when the guard was
	// installed, so a relinked root is refused even when its new target is
	// approved for another scope.
	locations      []rootLocation
	exactLocations []exactRootLocation
	// groups record the identity of each approved group directory, including
	// directories with no input yet, so replacing an empty group with a link
	// to another approved group is refused before a later read can borrow the
	// outer approval at inner-group precedence.
	groups []GroupDir
	// fatal refuses every read when installation itself found a conflict, such
	// as two approvals normalizing to the same path.
	fatal     error
	violation error
}

// GroupDir is an approved group configuration directory paired with its
// identity captured when the group's projection was computed. The guard checks
// later reads against that recorded identity instead of sampling the directory
// again at installation, so a directory replaced between projection and
// installation is refused.
type GroupDir struct {
	dir      string
	location rootLocation
}

// CaptureGroupDir records dir's identity now, for InstallWithGroupDirs. Capture
// it while computing the group's projection, before approval can be followed by
// a replacement.
func CaptureGroupDir(dir string) GroupDir {
	return GroupDir{dir: lexical(dir), location: locationOf(dir)}
}

// ExactFileRoot is an approved exact-file root paired with its identity
// captured when the source's projection was computed, so a root whose parent
// is relinked between projection and installation is refused against the
// captured identity rather than trusting the relinked location.
type ExactFileRoot struct {
	path     string
	location rootLocation
	key      string
}

// CaptureExactFileRoot records path's identity now, for
// InstallWithGroupDirs. Capture it while computing the source's projection,
// before approval can be followed by a replacement.
func CaptureExactFileRoot(path string) ExactFileRoot {
	return ExactFileRoot{path: identitySpelling(path), location: locationOf(path), key: absolute(path)}
}

var (
	mutex sync.Mutex
	// current starts as an empty approval, under which every read passes.
	current = &guard{
		roots:          nil,
		exactRoots:     nil,
		reads:          nil,
		locations:      nil,
		exactLocations: nil,
		groups:         nil,
		fatal:          nil,
		violation:      nil,
	}
)

// Install makes reads the approval for this command: every file under roots
// must be in reads with the digest of the bytes read, and every other path in
// reads is verified too. Paths are compared absolute, cleaned, and
// symlink-resolved, however they are spelled. Before any Install every read
// passes. It returns a function restoring the previous approval.
func Install(roots []string, reads map[string]Approval) func() {
	return InstallWithGroups(roots, nil, nil, reads)
}

// InstallWithGroups is Install plus the approved group directories whose
// identity is checked on every read and absence, even when the directory
// holds no input yet, and the exact-file roots that stay scoped to the named
// file whatever their symlink target is. A group input names one file: a
// symlinked env file whose target is a directory must not guard the whole
// target directory as a read root.
func InstallWithGroups(
	roots, exactFileRoots, groupDirs []string, reads map[string]Approval,
) func() {
	groups := make([]GroupDir, 0, len(groupDirs))
	for _, dir := range groupDirs {
		if dir != "" {
			groups = append(groups, CaptureGroupDir(dir))
		}
	}
	return InstallWithGroupDirs(roots, exactFileRoots, groups, nil, reads)
}

// InstallWithGroupDirs is InstallWithGroups with group directory identities and
// exact-file root identities captured earlier by CaptureGroupDir and
// CaptureExactFileRoot. A root replaced between its projection and this
// installation is refused against the captured identity rather than accepted
// with the replacement's identity. Installation also refuses every read when
// two approved reads normalize to the same path with different approvals, so
// map order cannot decide which bytes are trusted.
func InstallWithGroupDirs(
	roots, exactFileRoots []string,
	groupDirs []GroupDir,
	exactFileLocations []ExactFileRoot,
	reads map[string]Approval,
) func() {
	normalized := make(map[string]Approval, len(reads))
	var conflict error
	for _, path := range slices.Sorted(maps.Keys(reads)) {
		approval := reads[path]
		normalizedPath := absolute(path)
		if previous, seen := normalized[normalizedPath]; seen && previous != approval {
			conflict = fmt.Errorf("%w: conflicting approvals for %s", ErrNotApproved, path)
			break
		}
		normalized[normalizedPath] = approval
	}
	var expanded []string
	for _, root := range roots {
		expanded = append(expanded, rootForms(root)...)
	}
	capturedExact := make(map[string]ExactFileRoot, len(exactFileLocations))
	for _, root := range exactFileLocations {
		if root.path != "" {
			capturedExact[identitySpelling(root.path)] = root
		}
	}
	var expandedExact []string
	var exactLocations []exactRootLocation
	for _, root := range exactFileRoots {
		forms := exactFileRootForms(root)
		captured, hasCaptured := capturedExact[identitySpelling(root)]
		for _, form := range forms {
			expandedExact = append(expandedExact, form)
			if hasCaptured {
				exactLocations = append(exactLocations, exactRootLocation{
					location: captured.location,
					key:      captured.key,
				})
			} else {
				exactLocations = append(exactLocations, exactRootLocation{
					location: locationOf(form),
					key:      absolute(form),
				})
			}
		}
	}
	groups := make([]GroupDir, 0, len(groupDirs))
	for _, group := range groupDirs {
		if group.dir != "" {
			groups = append(groups, group)
		}
	}
	mutex.Lock()
	defer mutex.Unlock()
	previous := current
	locations := make([]rootLocation, len(expanded))
	for index, root := range expanded {
		// A file root records its parent; a directory root records itself, so
		// a relinked group directory is refused even when its new target is
		// approved for another group. A root that does not exist yet records
		// no identity and keeps the guard's existing behaviour.
		locations[index] = locationOf(root)
	}
	current = &guard{
		roots: expanded, exactRoots: expandedExact, reads: normalized,
		locations: locations, exactLocations: exactLocations, groups: groups,
		fatal: conflict, violation: conflict,
	}
	return func() {
		mutex.Lock()
		defer mutex.Unlock()
		current = previous
	}
}

// groupRelocated reports that an approved group directory covering path
// resolved to a different location than the one recorded when the guard was
// installed. It runs for every path, approved or not, so a group replaced by
// a link to another approved group cannot silently borrow that group's
// approval.
func (g *guard) groupRelocated(lexicalPath string) bool {
	for _, group := range g.groups {
		if !covers(group.dir, lexicalPath) {
			continue
		}
		if !group.location.known || locationOf(group.dir) != group.location {
			return true
		}
	}
	return false
}

// Violation returns the first read that did not match the approval, or nil.
func Violation() error {
	mutex.Lock()
	defer mutex.Unlock()
	return current.violation
}

// ReadFile reads path with read and verifies the bytes against the approval.
// Without an approval it reads through. An approved absence is not read. A path
// under a guarded root that the approval does not hold may only be missing. An
// approved file must still read, with the approved bytes. A refusal is returned
// and recorded as the command's violation.
func ReadFile(path string, read func(string) ([]byte, error)) ([]byte, error) {
	mutex.Lock()
	defer mutex.Unlock()
	if current.fatal != nil {
		return nil, current.record(current.fatal)
	}
	lexicalPath := lexical(path)
	if current.groupRelocated(lexicalPath) || current.relocated(lexicalPath, path) {
		return nil, current.record(
			fmt.Errorf("%w: %s changed location since it was approved", ErrNotApproved, path),
		)
	}
	absolutePath := absolute(path)
	approval, approved := current.approvalFor(absolutePath)
	if !approved {
		if current.escaped(lexicalPath, absolutePath) {
			return nil, current.record(
				fmt.Errorf("%w: %s changed location since it was approved", ErrNotApproved, path),
			)
		}
		// A guarded spelled path that resolved outside (escaped above) was
		// refused; a path whose resolved location is unguarded reads through.
		if !current.guarded(absolutePath) {
			return read(path)
		}
		if _, statErr := os.Lstat(absolutePath); statErr != nil {
			return nil, statErr
		}
		return nil, current.record(
			fmt.Errorf("%w: %s is not part of the approved project config", ErrNotApproved, path),
		)
	}
	if approval.Absent {
		return nil, fmt.Errorf("read %s: %w", path, fs.ErrNotExist)
	}
	data, err := read(path)
	if err != nil {
		return nil, current.record(fmt.Errorf("%w: %s can no longer be read: %w", ErrNotApproved, path, err))
	}
	if digestOf(data) != approval.Digest {
		return nil, current.record(fmt.Errorf("%w: %s", ErrNotApproved, path))
	}
	return data, nil
}

// Adopt makes data the approved bytes of path, also of a path the approval
// does not hold yet, for a file the user agreed the launcher writes.
func Adopt(path string, data []byte) {
	mutex.Lock()
	defer mutex.Unlock()
	// Without an approval every read passes already.
	if current.reads != nil {
		current.reads[absolute(path)] = ApprovalOf(data)
	}
}

// Accept makes data the approved bytes of path, for a write the launcher made
// itself. A path the approval does not hold stays unapproved.
func Accept(path string, data []byte) {
	mutex.Lock()
	defer mutex.Unlock()
	absolutePath := absolute(path)
	if _, approved := current.reads[absolutePath]; approved {
		current.reads[absolutePath] = Approval{Digest: digestOf(data), Absent: false}
	}
}

func (g *guard) record(err error) error {
	if g.violation == nil {
		g.violation = err
	}
	return err
}

func (g *guard) guarded(path string) bool {
	for _, root := range g.roots {
		if covers(root, path) {
			return true
		}
	}
	return slices.Contains(g.exactRoots, path)
}

// covers reports whether path lies at or below root. Both paths are absolute,
// so Rel only fails for an empty path, whose relative result lies under nothing.
func covers(root, path string) bool {
	if root == "" {
		return false
	}
	rel, _ := filepath.Rel(root, path)
	return inside(rel)
}

// escaped reports an unapproved path whose spelled location is guarded but
// whose symlink-resolved location leaves every guarded root: the directory
// holding it changed identity after the approval was installed. A path the
// approval holds is verified by its digest, so an approved home source under a
// symlinked subdirectory passes.
func (g *guard) escaped(lexicalPath, absolutePath string) bool {
	return g.guarded(lexicalPath) && !g.guarded(absolutePath)
}

// relocated reports that a guarded root covering path resolves to a different
// location than the one recorded when the guard was installed, so a relinked
// file or directory cannot borrow another approved group's approval. Every
// covering root is checked: an unchanged enclosing root cannot hide a changed
// inner one when the path was approved for another scope.
func (g *guard) relocated(lexicalPath, path string) bool {
	for index, root := range g.roots {
		if !covers(root, lexicalPath) {
			continue
		}
		want := g.locations[index]
		if !want.known {
			continue
		}
		got := locationOf(root)
		if got != want {
			return true
		}
	}
	if index := g.exactRootIndex(path); index >= 0 {
		want := g.exactLocations[index]
		if want.key != absolute(path) {
			return true
		}
		if want.location.known && locationOf(path) != want.location {
			return true
		}
	}
	return false
}

// exactRootIndex finds the exact-file root matching path under the
// component-preserving spelling it was captured under, then the resolved and
// cleaned spellings used for approval lookup.
func (g *guard) exactRootIndex(path string) int {
	for _, spelling := range []string{identitySpelling(path), absolute(path), lexical(path)} {
		if spelling == "" {
			continue
		}
		if index := slices.Index(g.exactRoots, spelling); index >= 0 {
			return index
		}
	}
	return -1
}

// rootLocation is what identifies a guarded root across relinks: the resolved
// directory holding it (itself for a directory, the parent for a file), with
// its device and inode where the host reports them.
type rootLocation struct {
	known    bool
	resolved string
	dev, ino uint64
}

// exactRootLocation pairs an exact-file root's captured location with its
// parent-resolved path key, which stays defined when the file or its parent
// was missing at capture.
type exactRootLocation struct {
	location rootLocation
	key      string
}

func locationOf(root string) rootLocation {
	info, err := os.Stat(root)
	if err != nil {
		return rootLocation{}
	}
	dir := root
	if !info.IsDir() {
		parent, _ := splitTrailingComponent(root)
		dir = parent
	}
	identity, ok := identityOf(dir)
	return rootLocation{known: ok, resolved: identity.resolved, dev: identity.dev, ino: identity.ino}
}

// approvalFor returns the approval recorded for path. Approvals are keyed and
// looked up by the parent-resolved absolute path, so both sides normalize the
// same way.
func (g *guard) approvalFor(absolutePath string) (Approval, bool) {
	approval, ok := g.reads[absolutePath]
	return approval, ok
}

// absolute returns path made absolute and its parent directory symlink-free,
// when that directory resolves, so the same file reached through different path
// spellings is verified alike (the checkout slug that keys the approval resolves
// symlinks). The final element is left as spelled, so a symlinked file still
// names its link and a file missing under an existing directory still maps to
// that directory's physical path. Without a readable working directory it is
// empty, which matches no approved path and lies under no root.
func absolute(path string) string {
	absolutePath, ok := absoluteSpelled(path)
	if !ok {
		return ""
	}
	parent, name := splitTrailingComponent(absolutePath)
	if parent == "" {
		return filepath.Clean(absolutePath)
	}
	resolvedParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return filepath.Clean(absolutePath)
	}
	return filepath.Join(resolvedParent, name)
}

// absoluteSpelled makes path absolute without cleaning its components, so a
// parent component after a symlink keeps following that symlink when resolved.
func absoluteSpelled(path string) (string, bool) {
	if filepath.IsAbs(path) {
		return path, true
	}
	workingDir, err := os.Getwd()
	if err != nil {
		return "", false
	}
	if path == "" {
		return workingDir, true
	}
	return strings.TrimSuffix(workingDir, string(filepath.Separator)) + string(filepath.Separator) + path, true
}

// splitTrailingComponent splits path into its parent and final component
// without lexically collapsing a parent component that follows a symlink.
func splitTrailingComponent(path string) (string, string) {
	trimmed := strings.TrimRight(path, string(filepath.Separator))
	if trimmed == "" {
		return "", ""
	}
	parent, name, found := strings.CutLast(trimmed, string(filepath.Separator))
	if !found {
		return ".", trimmed
	}
	if parent == "" {
		parent = string(filepath.Separator)
	}
	return parent, name
}

// lexical returns path made absolute and cleaned without resolving symlinks,
// so a later symlink change is still visible under the path the approval named.
func lexical(path string) string {
	absolutePath, _ := filepath.Abs(path)
	if absolutePath == "" {
		return ""
	}
	return filepath.Clean(absolutePath)
}

// identitySpelling returns path made absolute without cleaning its components,
// so spellings the kernel resolves differently (a parent component after a
// symlink) keep distinct identity keys.
func identitySpelling(path string) string {
	spelled, ok := absoluteSpelled(path)
	if !ok {
		return ""
	}
	return spelled
}

// rootForms returns a guarded root as spelled and, when the root is a
// directory or does not exist yet, symlink-resolved, so a root that does not
// exist yet still covers the directory created later. A root that is an
// existing file (an exact group input) keeps only the parent-resolved form:
// guarding its symlink target would refuse an unrelated file that target names.
func rootForms(root string) []string {
	spelled := lexical(root)
	if spelled == "" {
		return nil
	}
	forms := []string{spelled}
	info, statErr := os.Stat(spelled)
	if statErr == nil && !info.IsDir() {
		if parentResolved := absolute(spelled); parentResolved != spelled {
			forms = append(forms, parentResolved)
		}
		return forms
	}
	resolved, err := filepath.EvalSymlinks(spelled)
	if errors.Is(err, fs.ErrNotExist) {
		parent, parentErr := filepath.EvalSymlinks(filepath.Dir(spelled))
		if parentErr != nil {
			return forms
		}
		resolved = filepath.Join(parent, filepath.Base(spelled))
	} else if err != nil {
		return forms
	}
	if resolved != spelled {
		forms = append(forms, resolved)
	}
	return forms
}

// exactFileRootForms returns an exact-file root as spelled and, when its
// parent resolves, parent-resolved. It never adds the symlink target, so a
// group input symlinked to a directory does not guard that directory and
// unrelated files under it stay readable.
func exactFileRootForms(root string) []string {
	spelled := identitySpelling(root)
	if spelled == "" {
		return nil
	}
	forms := []string{spelled}
	if parentResolved := absolute(root); parentResolved != spelled {
		forms = append(forms, parentResolved)
	}
	return forms
}

func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ApprovalOf approves exactly data.
func ApprovalOf(data []byte) Approval {
	return Approval{Digest: digestOf(data), Absent: false}
}

// Missing reports that a reader found paths absent. An approved file among
// them that is indeed unusable now — gone, or a link to nothing — is recorded
// and returned as a refusal, so removing an approved file cannot make a reader
// silently fall back; one that still resolves was looked for elsewhere and is
// not refused. Existence follows links, as the readers' discovery does.
func Missing(paths ...string) error {
	mutex.Lock()
	defer mutex.Unlock()
	if current.fatal != nil {
		return current.record(current.fatal)
	}
	for _, path := range paths {
		lexicalPath := lexical(path)
		if current.groupRelocated(lexicalPath) || current.relocated(lexicalPath, path) {
			return current.record(fmt.Errorf("%w: %s changed location since it was approved", ErrNotApproved, path))
		}
		absolutePath := absolute(path)
		approval, approved := current.approvalFor(absolutePath)
		if !approved {
			if current.escaped(lexicalPath, absolutePath) {
				return current.record(fmt.Errorf("%w: %s changed location since it was approved", ErrNotApproved, path))
			}
			continue
		}
		if approval.Absent {
			continue
		}
		if _, err := os.Stat(absolutePath); err != nil {
			return current.record(fmt.Errorf("%w: %s is gone", ErrNotApproved, path))
		}
	}
	return nil
}

// CheckListing reports what a reader found under root, as paths, and refuses
// an approved file under root it did not find although relevant, given the
// file's path relative to root, says the reader would have taken it.
func CheckListing(root string, listed []string, relevant func(rel string) bool) error {
	found := map[string]bool{}
	for _, path := range listed {
		found[absolute(path)] = true
	}
	absoluteRoot := absolute(root)
	mutex.Lock()
	defer mutex.Unlock()
	if current.fatal != nil {
		return current.record(current.fatal)
	}
	for _, path := range slices.Sorted(maps.Keys(current.reads)) {
		rel, _ := filepath.Rel(absoluteRoot, path)
		if current.reads[path].Absent || found[path] || !inside(rel) || !relevant(rel) {
			continue
		}
		return current.record(fmt.Errorf("%w: %s is gone", ErrNotApproved, path))
	}
	return nil
}

// directoryIdentity is what identifies a resolved directory across relinks:
// its resolved path and, on a host that reports inodes, its device and inode.
type directoryIdentity struct {
	resolved string
	dev, ino uint64
}

func identityOf(dir string) (directoryIdentity, bool) {
	info, statErr := os.Stat(dir)
	resolved, resolveErr := filepath.EvalSymlinks(dir)
	// gomutants:disable-next-line EXPRESSION_REMOVE,INVERT_LOGICAL reason="Stat and EvalSymlinks fail for the same missing, looping or unreadable path, so either check alone rejects it"
	if statErr != nil || resolveErr != nil {
		return directoryIdentity{}, false
	}
	return identityFromInfo(resolved, info), true
}

func identityFromInfo(resolved string, info fs.FileInfo) directoryIdentity {
	sys, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return directoryIdentity{resolved: resolved, dev: 0, ino: 0}
	}
	return directoryIdentity{
		resolved: resolved,
		dev:      uint64(sys.Dev), //nolint:unconvert // sys.Dev is int32 on darwin
		ino:      sys.Ino,
	}
}

// inside reports whether a path relative to a root lies at or below it.
func inside(rel string) bool {
	return rel != "" && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
