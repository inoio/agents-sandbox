// Package projecttrust decides whether the launcher may act on a checkout's
// project config layer (.agents-sandbox): it computes the layer's projection,
// compares it with the one the user approved, and asks for approval of a
// change (see specs/configuration/project-config-trust.md).
package projecttrust

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// InputKind names how an input's effect is represented.
type InputKind string

// The input kinds of a projection.
const (
	// KindLauncherConfig entries are the keys the launcher config file sets.
	KindLauncherConfig InputKind = "launcher config"
	// KindHomeManifest entries are the launcher config file's home: entries as
	// home provisioning parses them, keys case-sensitive.
	KindHomeManifest InputKind = "home"
	// KindEnv entries are the variables the env file sets.
	KindEnv InputKind = "env"
	// KindSecrets entries are each secret's substitution scope, never its value.
	KindSecrets InputKind = "secrets"
	// KindFile entries are the file's content lines.
	KindFile InputKind = "file"
)

// maxContentBytes bounds a file input shown line by line and the memory read
// for it; a larger file is represented by its digest alone.
const maxContentBytes = 64 * 1024

// errNotRegularFile rejects a project input that is no regular file (a device
// or FIFO a symlink points at), which could not be read to its end.
var errNotRegularFile = errors.New("not a regular file")

// openInput opens a project input file for reading without blocking on a FIFO;
// readFileInput rejects a non-regular descriptor after opening it.
var openInput = func(path string) (fs.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// The filesystem calls symlink resolution uses; tests replace them to exercise
// the resolution error paths.
var (
	evalSymlinks = filepath.EvalSymlinks
	lstatPath    = os.Lstat
	readlinkPath = os.Readlink
)

// noFinalNewline marks a file whose last line has no newline, so a content
// change in the final byte is not lost.
const noFinalNewline = `\ No newline at end of file`

// Input is one consumed project input: its source path, its kind, and its
// canonical effect as display entries.
//
//exhaustruct:ignore
type Input struct {
	Path    string    `json:"path"    yaml:"path"`
	Kind    InputKind `json:"kind"    yaml:"kind"`
	Entries []string  `json:"entries" yaml:"entries"`
	// Digest is a file input's digest of every byte, so content its display
	// entries do not tell apart (a final newline, a line equal to a marker)
	// still changes the projection. Empty for parsed inputs.
	Digest string `json:"digest,omitempty" yaml:"digest,omitempty"`
}

// key identifies an input: one path can be read in two ways (an env file that
// is also a home: source), and each way is its own input.
func (i Input) key() string {
	return i.Path + "\x00" + string(i.Kind)
}

// Projection is the project layer's own declared contribution: every input it
// contributes.
type Projection struct {
	Inputs []Input
	// reads holds the digest of every byte the projection was computed from,
	// keyed by path, so the run's own reads can be verified against exactly what
	// was approved (GuardLayers). It is never persisted.
	reads map[string]projectguard.Approval
	// groupDirIdentity is the identity of the group directory captured by
	// ComputeGroup while the projection was read, so the guard verifies later
	// reads against it instead of sampling the directory at installation.
	groupDirIdentity *projectguard.GroupDir
	// groupHomeSources are the guest-writable home: sources ComputeGroup
	// projected, guarded as exact files so unrelated files stay readable.
	groupHomeSources []string
	// groupWorkspaceSources are the group home sources that are guest-writable
	// only through the current workspace root, not the group config dir; their
	// approval is keyed by both the group dir and the workspace root.
	groupWorkspaceSources []string
	// groupHomeLocations record each group home source's identity captured when
	// ComputeGroup projected it, so the guard verifies later reads against it
	// instead of sampling the source location at installation.
	groupHomeLocations map[string]projectguard.ExactFileRoot
}

// Empty reports whether the project layer contributes nothing the launcher
// consumes.
func (p Projection) Empty() bool {
	return len(p.Inputs) == 0
}

// Digest is the projection's content digest, independent of input order.
func (p Projection) Digest() string {
	inputs := slices.Clone(p.Inputs)
	for i := range inputs {
		// A stored approval drops empty entries, so empty and absent must hash alike.
		if inputs[i].Entries == nil {
			inputs[i].Entries = []string{}
		}
	}
	slices.SortFunc(inputs, func(a, b Input) int { return strings.Compare(a.key(), b.key()) })
	// Marshalling strings, a string type, and string slices cannot fail.
	data, _ := json.Marshal(inputs)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Sources names where the project layer's inputs live.
type Sources struct {
	// ProjectConfigDir is the absolute project config dir (.agents-sandbox);
	// empty means there is no project layer.
	ProjectConfigDir string
	// CheckoutRoot is the checkout bound as /workspace: a home: source inside
	// it is guest-writable and gated by content.
	CheckoutRoot string
	// AgentConfigDirNames are the agent config dir names any registered agent
	// reads from the project config dir.
	AgentConfigDirNames []string
}

// Compute reads every input the launcher consumes from the project layer and
// returns its projection. A missing or empty project config dir yields an empty
// projection. An unparsable launcher config or a project file that cannot be
// read is an error, so an input the gate could not see is never approved.
func Compute(sources Sources) (Projection, error) {
	projectDir := sources.ProjectConfigDir
	if projectDir == "" {
		return Projection{}, nil
	}
	// Resolve the base so the same physical layer reached through a different
	// path spelling (a symlinked checkout, or a $PWD that keeps the symlink)
	// hashes alike. The approval is keyed by the symlink-resolved checkout slug,
	// so the content it gates must resolve the same way.
	projectDir = resolvedPath(projectDir)
	collector := inputCollector{byKey: map[string]Input{}, reads: map[string]projectguard.Approval{}}

	manifest, err := collector.addConfigFile(projectDir)
	if err != nil {
		return Projection{}, err
	}
	scope := configpaths.ConfigScope{Kind: configpaths.ScopeProject, Dir: projectDir}
	secretFiles := []string{scope.EnvSecretFile(), scope.EnvSecretYAMLFile()}
	for path, add := range map[string]func(string, []byte){
		scope.EnvFile():           collector.addEnv,
		scope.EnvSecretFile():     collector.addSecrets(legacySecretSpecs),
		scope.EnvSecretYAMLFile(): collector.addSecrets(yamlSecretSpecs),
	} {
		if err := collector.addParsedFile(path, add); err != nil {
			return Projection{}, err
		}
	}
	if err := collector.addFile(filepath.Join(projectDir, configpaths.DockerFileName)); err != nil {
		return Projection{}, err
	}
	for _, name := range sources.AgentConfigDirNames {
		if err := collector.addTree(scope.AgentConfigDir(name)); err != nil {
			return Projection{}, err
		}
	}
	for _, target := range slices.Sorted(maps.Keys(manifest)) {
		source := homeconfig.ResolveManifestSource(target, manifest[target].Source, projectDir)
		if !guestWritable(source, projectDir, sources.CheckoutRoot) {
			continue
		}
		if err := collector.addHomeSource(source, isSecretHomeSource(source, secretFiles...)); err != nil {
			return Projection{}, err
		}
	}
	return collector.projection(), nil
}

// quietLogger drops the warnings the env and secret parsers emit while the
// projection reads a file: the run's own load of the same file reports them.
func quietLogger() termio.Logger {
	return termio.New(nil, io.Discard, io.Discard, false, termio.LevelError, true, false)
}

// inputCollector gathers inputs by path and kind, so a file reached twice the
// same way (an agent config file that is also a home: source) is one input, and
// the digest of every file it read. An input whose entries are empty is no
// input: a role the file contributes nothing to (a config file without home:
// keys, an empty env file) must not show a blank change or duplicate the file's
// path in the flat warnings.
type inputCollector struct {
	byKey map[string]Input
	reads map[string]projectguard.Approval
}

func (c inputCollector) add(input Input) {
	if len(input.Entries) == 0 {
		return
	}
	c.byKey[input.key()] = input
}

func (c inputCollector) projection() Projection {
	var inputs []Input
	for _, key := range slices.Sorted(maps.Keys(c.byKey)) {
		inputs = append(inputs, c.byKey[key])
	}
	return Projection{
		Inputs: inputs, reads: c.reads, groupDirIdentity: nil, groupHomeSources: nil,
		groupWorkspaceSources: nil, groupHomeLocations: nil,
	}
}

// readParsedFile reads a file the projection parses, once, and records the
// digest of those bytes. A missing or non-regular path reads as absent; any
// other stat failure is an error, so an unreadable directory cannot project as
// empty.
func (c inputCollector) readParsedFile(path string) ([]byte, bool, error) {
	regular, err := isRegularFile(path)
	if err != nil {
		return nil, false, fmt.Errorf("read project input %s: %w", path, err)
	}
	if !regular {
		return nil, false, nil
	}
	data, err := configread.ReadFile(path)
	if err != nil {
		// gomutants:disable-next-line RETURN_TRUE reason="the caller adds nothing and returns the error whenever it is set, so the found flag beside an error is never read"
		return nil, false, fmt.Errorf("read project input %s: %w", path, err)
	}
	// The parsed files are the first reads of their paths.
	c.reads[filepath.Clean(path)] = projectguard.ApprovalOf(data)
	return data, true, nil
}

// errChangedWhileReading reports a file read twice by the projection with
// different bytes, so neither reading can be the one approved.
var errChangedWhileReading = errors.New("changed while the project config was read")

// recordRead records what the projection read from path. A path read twice
// must have read the same bytes.
func (c inputCollector) recordRead(path string, approval projectguard.Approval) error {
	key := path
	if previous, seen := c.reads[key]; seen && previous != approval {
		return fmt.Errorf("read project input %s: %w", path, errChangedWhileReading)
	}
	c.reads[key] = approval
	return nil
}

// addConfigFile adds the launcher config file's keys and its home: manifest,
// both parsed from one read, and returns the manifest.
func (c inputCollector) addConfigFile(projectDir string) (homeconfig.Manifest, error) {
	return c.addConfigFileWith(projectDir, viperconfig.ParseLayerSettings, settingEntries)
}

// addConfigFileWith adds the launcher config file's keys rendered by
// renderSettings and its home: manifest, both parsed from one read, and returns
// the manifest.
func (c inputCollector) addConfigFileWith(
	projectDir string,
	parseSettings func(path string, data []byte) (viperconfig.LayerSettings, error),
	renderSettings func(viperconfig.LayerSettings) []string,
) (homeconfig.Manifest, error) {
	path, _, found := configpaths.FindConfigFile(projectDir)
	if !found {
		return homeconfig.Manifest{}, nil
	}
	data, _, err := c.readParsedFile(path)
	if err != nil {
		return nil, err
	}
	settings, err := parseSettings(path, data)
	if err != nil {
		return nil, err
	}
	manifest, _, err := homeconfig.ParseHomeConfig(path, data)
	if err != nil {
		return nil, err
	}
	c.add(Input{Path: path, Kind: KindLauncherConfig, Entries: renderSettings(settings)})
	c.add(Input{Path: path, Kind: KindHomeManifest, Entries: manifestEntries(manifest)})
	return manifest, nil
}

// addParsedFile reads a file the projection parses and adds its parsed form;
// a missing file adds nothing.
func (c inputCollector) addParsedFile(path string, add func(string, []byte)) error {
	data, found, err := c.readParsedFile(path)
	if found {
		add(path, data)
	}
	return err
}

func (c inputCollector) addEnv(path string, data []byte) {
	vars := envsecret.ParseEnv(path, data, quietLogger())
	var entries []string
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		entries = append(entries, name+"="+vars[name])
	}
	c.add(Input{Path: path, Kind: KindEnv, Entries: entries})
}

func legacySecretSpecs(_ string, data []byte) map[string]envsecret.SecretSpec {
	return envsecret.ParseSecretSpecLegacyData(data, quietLogger())
}

func yamlSecretSpecs(path string, data []byte) map[string]envsecret.SecretSpec {
	return envsecret.ParseSecretSpecYAMLData(path, data, quietLogger())
}

// addSecrets returns an adder of a secret file parsed by parse: one structure
// entry per secret, never its value.
func (c inputCollector) addSecrets(parse func(string, []byte) map[string]envsecret.SecretSpec) func(string, []byte) {
	return func(path string, data []byte) {
		specs := parse(path, data)
		var entries []string
		for _, name := range slices.Sorted(maps.Keys(specs)) {
			entries = append(entries, describeSecretSpec(name, specs[name]))
		}
		c.add(Input{Path: path, Kind: KindSecrets, Entries: entries})
	}
}

// addFile adds a file's content. A missing file adds nothing; any other read
// failure, a file that is not regular included, is an error.
func (c inputCollector) addFile(path string) error {
	input, err := readFileInput(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return c.addRead(input)
}

// addRead adds a file input and records the digest of its bytes.
func (c inputCollector) addRead(input Input) error {
	c.add(input)
	return c.recordRead(
		input.Path,
		projectguard.Approval{Digest: strings.TrimPrefix(input.Digest, "sha256:"), Absent: false},
	)
}

// addTree adds every file under root. A missing root or an entry the walk
// cannot read adds nothing, as provisioning, which walks the same way, does not
// copy it either. A root that is a symlink to a directory is followed, like the
// readers follow it, while a nested directory symlink is skipped; a
// regular-file link stays projected by its target's content.
func (c inputCollector) addTree(root string) error {
	walkRoot := resolvedTreeRoot(root)
	return filepath.WalkDir(walkRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return nil //nolint:nilerr // an entry the walk cannot read is not provisioned, so it is skipped
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			info, err := os.Stat(path)
			if err == nil && info.IsDir() {
				return nil
			}
		}
		return c.addFile(spelledTreePath(root, walkRoot, path))
	})
}

// isSecretHomeSource reports whether source names one of the scope's secret
// files or any project layer's env.secret / env.secret.yaml, comparing path
// identity rather than spelling so a symlink or cleaned alias to a secret file
// is still represented digest-only.
func isSecretHomeSource(source string, secretFiles ...string) bool {
	if isProjectSecretFile(source) || isProjectSecretFile(resolvedPath(source)) {
		return true
	}
	for _, secret := range secretFiles {
		if sameSourcePath(source, secret) {
			return true
		}
		if sourceInfo, err := os.Stat(source); err == nil {
			secretInfo, _ := os.Stat(secret)
			if os.SameFile(sourceInfo, secretInfo) {
				return true
			}
		}
	}
	return false
}

// isProjectSecretFile reports whether path is named like a project config
// layer's secret file, so sibling projects under a group root stay digest-only
// without enumerating every project directory.
func isProjectSecretFile(path string) bool {
	if path == "" {
		return false
	}
	cleaned := filepath.Clean(path)
	name := filepath.Base(cleaned)
	if name != configpaths.EnvSecretFileName && name != configpaths.EnvSecretFileName+".yaml" {
		return false
	}
	return filepath.Base(filepath.Dir(cleaned)) == configpaths.ProjectConfigDir
}

// resolvedTreeRoot resolves root when root itself is a symlink to a directory,
// so the walk traverses the same tree the readers list. A missing root or a
// non-directory link stays as spelled.
func resolvedTreeRoot(root string) string {
	info, err := os.Lstat(root)
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		return root
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return root
	}
	info, err = os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return root
	}
	return resolved
}

// spelledTreePath maps a path visited under walkRoot back under the spelled
// root, so inputs keep the path the readers name while following a root link.
func spelledTreePath(root, walkRoot, path string) string {
	if root == walkRoot {
		return path
	}
	rel, _ := filepath.Rel(walkRoot, path)
	return filepath.Join(root, rel)
}

// addHomeSource adds a guest-writable home: source by content, or by digest
// alone for a secret file, so its values stay out of the projection. Like home
// provisioning, which copies single files and skips a source it cannot read, it
// adds nothing for a source that is missing, a directory, or unreadable.
func (c inputCollector) addHomeSource(source string, secret bool) error {
	input, err := readFileInput(source)
	if err != nil {
		// Provisioning skips this source; it must stay skipped for this run.
		return c.recordRead(source, projectguard.Approval{Digest: "", Absent: true})
	}
	if secret {
		input.Entries = []string{input.Digest}
	}
	return c.addRead(input)
}

// readFileInput reads a regular file with bounded memory: the digest of every
// byte, and its lines when it is UTF-8 text no larger than maxContentBytes.
func readFileInput(path string) (Input, error) {
	file, err := openInput(path)
	if err != nil {
		return Input{}, fmt.Errorf("read project input %s: %w", path, err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return Input{}, fmt.Errorf("read project input %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return Input{}, fmt.Errorf("read project input %s: %w", path, errNotRegularFile)
	}
	hash := sha256.New()
	head := &boundedBuffer{data: nil, limit: maxContentBytes, overflowed: false}
	if _, err := io.Copy(io.MultiWriter(hash, head), file); err != nil {
		return Input{}, fmt.Errorf("read project input %s: %w", path, err)
	}
	digest := "sha256:" + hex.EncodeToString(hash.Sum(nil))
	entries := []string{digest}
	if !head.overflowed && utf8.Valid(head.data) {
		entries = contentLines(head.data)
	}
	return Input{Path: path, Kind: KindFile, Entries: entries, Digest: digest}, nil
}

// boundedBuffer keeps the first limit bytes written to it and notes whether
// more followed.
type boundedBuffer struct {
	data       []byte
	limit      int
	overflowed bool
}

// Write keeps what fits and reports every byte written, so the hash beside it
// in an io.MultiWriter sees the whole file.
func (b *boundedBuffer) Write(p []byte) (int, error) {
	kept := p
	if room := b.limit - len(b.data); len(p) > room {
		b.overflowed = true
		kept = p[:room]
	}
	b.data = append(b.data, kept...)
	return len(p), nil
}

// GuardLayer is one approved config layer whose reads must be verified. Roots
// are the dirs or exact file paths under which the layer may be read.
type GuardLayer struct {
	Projection Projection
	Roots      []string
	// ExactFileRoots are roots that guard the named file only, never its
	// symlink target: a group input symlinked to a directory must not guard
	// that whole directory.
	ExactFileRoots []string
	// GroupDirs are approved group configuration directories whose identity
	// must stay unchanged for the whole command, even when they hold no input
	// yet, so an empty group cannot be replaced by a link to another group.
	GroupDirs []string
	// GroupLocations are approved group directories paired with the identity
	// captured when their projections were computed. GuardLayers verifies later
	// reads against that identity instead of sampling it at installation.
	GroupLocations []projectguard.GroupDir
	// ExactFileLocations are approved exact-file roots paired with the identity
	// captured when their projections were computed, so relinking a home
	// source's parent between projection and installation is refused.
	ExactFileLocations []projectguard.ExactFileRoot
}

// GuardLayers makes the run verify every later read of the approved layers
// against the bytes their projections were computed from. The guard's lifetime
// is the whole process: it is installed from a command's PersistentPreRunE,
// before the command body performs the guarded reads, so a caller cannot
// restore it around its own work. The reset is owned by execute in
// cmd/agents-sandbox/cli.go.
func GuardLayers(layers ...GuardLayer) {
	var roots []string
	var exactFileRoots []string
	var groupLocations []projectguard.GroupDir
	var exactFileLocations []projectguard.ExactFileRoot
	reads := map[string]projectguard.Approval{}
	for _, layer := range layers {
		for _, root := range layer.Roots {
			if root != "" {
				roots = append(roots, root)
			}
		}
		for _, root := range layer.ExactFileRoots {
			if root != "" {
				exactFileRoots = append(exactFileRoots, root)
			}
		}
		for _, dir := range layer.GroupDirs {
			if dir != "" {
				groupLocations = append(groupLocations, projectguard.CaptureGroupDir(dir))
			}
		}
		groupLocations = append(groupLocations, layer.GroupLocations...)
		exactFileLocations = append(exactFileLocations, layer.ExactFileLocations...)
		maps.Copy(reads, layer.Projection.reads)
	}
	projectguard.InstallWithGroupDirs(roots, exactFileRoots, groupLocations, exactFileLocations, reads)
}

// guestWritable reports whether path lies inside one of the guest-writable
// roots, comparing each root as spelled and with symlinks resolved, and the
// source at every path visited while resolving it — including each intermediate
// symlink hop — so a source that passes through a workspace link into a host
// directory is still guest-writable. A symlink loop counts the paths visited
// before the loop was detected.
func guestWritable(path string, roots ...string) bool {
	pathForms := visitedResolutionPaths(path)
	for _, root := range roots {
		for _, rootForm := range withResolved(root) {
			for _, pathForm := range pathForms {
				if within(rootForm, pathForm) {
					return true
				}
			}
		}
	}
	return false
}

// visitedResolutionPaths returns every path visited while resolving path, one
// symlink hop at a time: the spelled path, its absolute spelling, each resolved
// prefix and intermediate symlink target, and the final resolved path. A
// resolution error or symlink loop keeps the paths visited up to that point.
func visitedResolutionPaths(path string) []string {
	visited := []string{path}
	walkPath := path
	if absolutePath, err := absoluteSpelledPath(path); err == nil {
		walkPath = absolutePath
		if absolutePath != path {
			visited = append(visited, absolutePath)
		}
	}
	budget := symlinkHopBudget{remaining: maxSymlinkDepth}
	_, _ = resolveVisitedPath(walkPath, &budget, &visited)
	return visited
}

// symlinkHopBudget bounds the total symlink hops followed across one path
// resolution, including every recursive branch, so repeated link targets
// cannot expand exponentially below the per-branch depth limit.
type symlinkHopBudget struct {
	remaining int
}

func (b *symlinkHopBudget) take() bool {
	if b.remaining <= 0 {
		return false
	}
	b.remaining--
	return true
}

// resolveVisitedPath resolves one path component at a time, appending every
// visited candidate to visited, and returns the resolution. Parent components
// apply to the resolved path walked so far, and symlink targets keep their own
// components unresolved until walked, matching how the kernel opens the file.
func resolveVisitedPath(
	path string, budget *symlinkHopBudget, visited *[]string,
) (string, bool) {
	volume := filepath.VolumeName(path)
	rest := strings.TrimPrefix(path, volume)
	current := volume
	if strings.HasPrefix(rest, string(filepath.Separator)) {
		current += string(filepath.Separator)
		rest = strings.TrimPrefix(rest, string(filepath.Separator))
	}
	components := strings.Split(rest, string(filepath.Separator))
	for index, component := range components {
		if component == "" || component == "." {
			continue
		}
		if component == ".." {
			current = filepath.Dir(current)
			continue
		}
		candidate := filepath.Join(current, component)
		*visited = append(*visited, candidate)
		info, err := lstatPath(candidate)
		if err != nil {
			final := applyRemainingComponents(candidate, components[index+1:])
			*visited = append(*visited, final)
			return final, true
		}
		if info.Mode()&os.ModeSymlink == 0 {
			current = candidate
			continue
		}
		if !budget.take() {
			return "", false
		}
		target, err := readlinkPath(candidate)
		if err != nil {
			return "", false
		}
		if !filepath.IsAbs(target) {
			target = joinSpelledPath(filepath.Dir(candidate), target)
		}
		resolvedTarget, ok := resolveVisitedPath(target, budget, visited)
		if !ok {
			return "", false
		}
		current = resolvedTarget
	}
	return current, true
}

// applyRemainingComponents applies the components after a missing one,
// walking parent components against the path so far instead of collapsing them
// lexically.
func applyRemainingComponents(path string, remaining []string) string {
	current := path
	for _, component := range remaining {
		switch component {
		case "", ".":
		case "..":
			current = filepath.Dir(current)
		default:
			current = filepath.Join(current, component)
		}
	}
	return current
}

// absoluteSpelledPath makes path absolute without cleaning its components, so
// a parent component following a symlink stays behind that symlink.
func absoluteSpelledPath(path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	workingDir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	if path == "" {
		return workingDir, nil
	}
	return joinSpelledPath(workingDir, path), nil
}

// joinSpelledPath appends rest to base without cleaning the result.
func joinSpelledPath(base, rest string) string {
	return strings.TrimSuffix(base, string(filepath.Separator)) + string(filepath.Separator) + rest
}

// withResolved returns path and, when it resolves, its symlink-free form. A
// path that does not exist yet resolves through its parent and follows any
// dangling symlink target, so a root still covers a directory created later
// and a dangling link into a root stays classified inside it.
func withResolved(path string) []string {
	resolved, err := resolveSymlinks(path, 0)
	if err != nil {
		return []string{path}
	}
	return []string{path, resolved}
}

// maxSymlinkDepth bounds symlink traversal, matching the kernel's loop limit.
const maxSymlinkDepth = 40

// resolveSymlinks resolves path like filepath.EvalSymlinks, but also follows
// symlinks whose target does not exist yet, returning the symlink-free path of
// the missing target instead of treating the link as a leaf.
func resolveSymlinks(path string, depth int) (string, error) {
	if depth > maxSymlinkDepth {
		return "", fmt.Errorf("resolve %s: too many levels of symbolic links", path)
	}
	resolved, err := evalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	dir, name := splitTrailingComponent(path)
	if dir == path || dir == "" {
		return "", err
	}
	resolvedDir, dirErr := resolveSymlinks(dir, depth)
	if dirErr != nil {
		return "", dirErr
	}
	candidate := filepath.Join(resolvedDir, name)
	info, lstatErr := lstatPath(candidate)
	if lstatErr != nil {
		if errors.Is(lstatErr, fs.ErrNotExist) {
			return candidate, nil
		}
		return "", lstatErr
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return followSymlink(candidate, depth)
	}
	return candidate, nil
}

// followSymlink resolves link's target relative to the link's directory; the
// caller bounds the chain with depth.
func followSymlink(link string, depth int) (string, error) {
	target, err := readlinkPath(link)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(target) {
		target = joinSpelledPath(filepath.Dir(link), target)
	}
	return resolveSymlinks(target, depth+1)
}

// splitTrailingComponent splits path into its parent and final component
// without lexically collapsing parent components before resolving symlinks.
func splitTrailingComponent(path string) (string, string) {
	trimmed := strings.TrimRight(path, string(filepath.Separator))
	if trimmed == "" {
		return path, ""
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

// resolvedPath returns path with symlinks resolved, or path as it is when it
// does not resolve (a missing project dir, a transient failure).
func resolvedPath(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path
	}
	return resolved
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// isRegularFile reports whether path is a regular file. A missing path and a
// non-regular path are not; any other stat failure is returned.
func isRegularFile(path string) (bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

// contentLines returns a file's lines, marking a missing final newline.
func contentLines(data []byte) []string {
	text := string(data)
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if !strings.HasSuffix(text, "\n") {
		lines = append(lines, noFinalNewline)
	}
	return lines
}

// settingEntries renders a launcher config layer as sorted "key.path: <JSON
// value>" entries for its resolved values, plus one "key.path: null" entry per
// explicit null path beside them.
func settingEntries(settings viperconfig.LayerSettings) []string {
	var entries []string
	appendSettingEntries("", settings.Values, &entries)
	for _, nullPath := range settings.NullPaths {
		entries = append(entries, nullPath+": null")
	}
	slices.Sort(entries)
	return entries
}

func appendSettingEntries(prefix string, value any, entries *[]string) {
	if nested, ok := value.(map[string]any); ok {
		for key, child := range nested {
			appendSettingEntries(joinKey(prefix, key), child, entries)
		}
		return
	}
	// Parsed config values are strings, numbers, booleans, lists, and maps, so
	// they always encode.
	encoded, _ := json.Marshal(value)
	*entries = append(*entries, prefix+": "+string(encoded))
}

func joinKey(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

// manifestEntries renders the parsed home: manifest, one sorted entry per
// target with the source, hook, root, and keep-login flags provisioning acts on,
// plus detached and order when set.
func manifestEntries(manifest homeconfig.Manifest) []string {
	var entries []string
	for _, target := range slices.Sorted(maps.Keys(manifest)) {
		entry := manifest[target]
		rendered := fmt.Sprintf("%s ← %q hook=%q root=%t", target, entry.Source, entry.Hook, entry.Root)
		// keep-login is appended only when set, so an existing approval of a
		// manifest without it stays valid.
		if entry.KeepLogin {
			rendered += " keep-login"
		}
		// detached and order are appended only when set, for the same reason.
		if entry.Detached {
			rendered += " detached"
		}
		if entry.Order != 0 {
			rendered += fmt.Sprintf(" order=%d", entry.Order)
		}
		entries = append(entries, rendered)
	}
	return entries
}

// describeSecretSpec renders a secret's substitution scope without its value.
func describeSecretSpec(name string, spec envsecret.SecretSpec) string {
	var parts []string
	if spec.AllowAnyHostDangerous {
		parts = append(parts, "any host (dangerous)")
	}
	hosts := slices.Clone(spec.Hosts)
	if spec.Host != "" {
		hosts = append(hosts, spec.Host)
	}
	if len(hosts) > 0 {
		slices.Sort(hosts)
		parts = append(parts, "hosts "+strings.Join(slices.Compact(hosts), ", "))
	}
	if len(spec.HeaderFields) > 0 {
		fields := slices.Clone(spec.HeaderFields)
		slices.Sort(fields)
		parts = append(parts, "header fields "+strings.Join(fields, ", "))
	}
	if len(parts) == 0 {
		return name
	}
	return name + ": " + strings.Join(parts, "; ")
}
