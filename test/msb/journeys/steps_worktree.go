package journeys

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// worktreeSeedFile is the file the journey's checkout commits, so the daemon
// has a commit to base the worktree on.
const worktreeSeedFile = "README.md"

// StepProjectIsGitCheckout makes the journey's project a git checkout with one
// commit: `--worktree` creates the worktree from the checkout bound at
// /workspace. A project a previous run already made a checkout is kept.
func StepProjectIsGitCheckout() Step {
	return Step{Name: "the project is a git checkout with a commit", Run: func(c *Context) error {
		return ensureGitCheckout(c.ProjectDir())
	}}
}

// ensureGitCheckout initializes dir as a git checkout with one commit, unless
// it already has a HEAD commit.
func ensureGitCheckout(dir string) error {
	return ensureGitCheckoutWithLstat(dir, (*os.Root).Lstat)
}

type rootedLstatFunc func(*os.Root, string) (os.FileInfo, error)

func ensureGitCheckoutWithLstat(dir string, lstat rootedLstatFunc) error {
	return ensureGitCheckoutWithWorktreeOpener(dir, lstat, openCheckoutWorktree)
}

func ensureGitCheckoutWithWorktreeOpener(
	dir string,
	lstat rootedLstatFunc,
	openWorktree func(*git.Repository) (*git.Worktree, error),
) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open the project as a git checkout: %w", err)
	}
	defer func() { _ = root.Close() }()

	repository, err := openOrInitializeCheckoutWithLstat(dir, root, lstat)
	if err != nil {
		return fmt.Errorf("open the project as a git checkout: %w", err)
	}
	_, headErr := repository.Head()
	if headErr != nil && !errors.Is(headErr, plumbing.ErrReferenceNotFound) {
		return fmt.Errorf("read the checkout's HEAD: %w", headErr)
	}
	if headErr == nil {
		return nil
	}
	if err = writeCheckoutSeedFile(dir); err != nil {
		return fmt.Errorf("write the checkout's first file: %w", err)
	}
	tree, err := openWorktree(repository)
	if err != nil {
		return err
	}
	if err = stageInitialCheckout(tree.Add); err != nil {
		return err
	}
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="any fixed commit time serves; the journey never reads it"
	signature := &object.Signature{Name: "journeys", Email: "journeys@example.invalid", When: time.Unix(0, 0)}
	return commitInitialCheckout(
		tree.Commit,
		&git.CommitOptions{Author: signature, Committer: signature},
	)
}

func openOrInitializeCheckoutWithLstat(
	dir string,
	root *os.Root,
	lstat rootedLstatFunc,
) (*git.Repository, error) {
	gitDirInfo, err := lstat(root, ".git")
	if errors.Is(err, os.ErrNotExist) {
		return initializeGitCheckoutWithLstat(dir, root, lstat)
	}
	if err != nil {
		return nil, err
	}
	if !gitDirInfo.IsDir() {
		return nil, errors.New(".git path is not a directory")
	}
	if err := inspectGitDirectory(root, gitDirInfo, defaultWorktreeRegistrationOperations()); err != nil {
		return nil, fmt.Errorf("inspect the project git directory: %w", err)
	}
	// A host-worktree journey interrupted before its cleanup leaves the
	// extension go-git refuses to open.
	if err := dropRelativeWorktreesExtension(root); err != nil {
		return nil, err
	}
	return git.PlainOpenWithOptions(dir, &git.PlainOpenOptions{DetectDotGit: false})
}

func initializeGitCheckoutWithLstat(
	dir string,
	root *os.Root,
	lstat rootedLstatFunc,
) (*git.Repository, error) {
	bareRepository, err := isBareRepositoryRootWithLstat(root, lstat)
	if err != nil {
		return nil, fmt.Errorf("inspect the project root for a bare repository: %w", err)
	}
	if bareRepository {
		return nil, git.ErrIsBareRepository
	}
	return git.PlainInit(dir, false)
}

// isBareRepositoryRoot recognizes a bare layout without opening it through go-git.
func isBareRepositoryRoot(root *os.Root) (bool, error) {
	return isBareRepositoryRootWithLstat(root, (*os.Root).Lstat)
}

func isBareRepositoryRootWithLstat(root *os.Root, lstat rootedLstatFunc) (bool, error) {
	headInfo, err := lstat(root, "HEAD")
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !headInfo.Mode().IsRegular() {
		return false, nil
	}
	for _, directory := range []string{"objects", "refs"} {
		info, err := lstat(root, directory)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !info.IsDir() {
			return false, nil
		}
	}
	return true, nil
}

func openCheckoutWorktree(repository *git.Repository) (*git.Worktree, error) {
	worktree, err := repository.Worktree()
	if err != nil {
		return nil, fmt.Errorf("open the checkout's working tree: %w", err)
	}
	return worktree, nil
}

func writeCheckoutSeedFile(dir string) error {
	return writeCheckoutSeedFileWithOperations(
		dir,
		writeCheckoutSeedContents,
		(*os.File).Close,
	)
}

func writeCheckoutSeedContents(file *os.File) error {
	_, err := file.WriteString("journey checkout\n")
	return err
}

func writeCheckoutSeedFileWithOperations(
	dir string,
	write func(*os.File) error,
	closeFile func(*os.File) error,
) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	seedFile, err := root.OpenFile(
		worktreeSeedFile,
		os.O_CREATE|os.O_EXCL|os.O_WRONLY,
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the seed file mode is not part of what the journey checks"
		0o600,
	)
	if err != nil {
		info, lstatErr := root.Lstat(worktreeSeedFile)
		if lstatErr == nil {
			if !info.Mode().IsRegular() {
				return errors.New("the checkout's first file is not a regular file")
			}
			return nil
		}
		if !errors.Is(lstatErr, os.ErrNotExist) {
			return lstatErr
		}
		return err
	}

	writeErr := write(seedFile)
	closeErr := closeFile(seedFile)
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func commitInitialCheckout(
	commit func(string, *git.CommitOptions) (plumbing.Hash, error),
	options *git.CommitOptions,
) error {
	if _, commitErr := commit("journey checkout", options); commitErr != nil {
		return fmt.Errorf("commit the checkout's first file: %w", commitErr)
	}
	return nil
}

func stageInitialCheckout(add func(string) (plumbing.Hash, error)) error {
	if _, err := add(worktreeSeedFile); err != nil {
		return fmt.Errorf("stage the checkout's first file: %w", err)
	}
	return nil
}

// StepScriptWriteRelativeFile makes the stub answer the next turn with the
// harness's tool call writing content to the relative path name, which the
// harness resolves against its working directory: where the file lands shows
// where the agent works. A previous run's fixture in the host project is
// removed, so the host-side absence cannot be stale.
func StepScriptWriteRelativeFile(name, content string) Step {
	return Step{
		Name: "the stub answers the next turn by writing " + strconv.Quote(name) + " relative to the agent's directory",
		Run: func(c *Context) error {
			if c.Stub == nil {
				return errors.New("no stub provider on the context; seed it first")
			}
			if c.Harness.Drive.WriteFileCall == nil {
				return fmt.Errorf("the %s adapter declares no WriteFileCall", c.Agent)
			}
			if err := clearProjectFixture(c.Root, c.ProjectDir(), name); err != nil {
				return err
			}
			c.Stub.ScriptToolCall(c.Harness.Drive.WriteFileCall(name, content))
			return nil
		},
	}
}

// newWorktreeName returns a `--worktree` name unique to this run, a slug as the
// flag requires: the guest worktree lives in the reused home volume, so an
// earlier run's worktree of the same name would be reused rather than created.
func newWorktreeName() string {
	// gomutants:disable-next-line INTEGER_DECREMENT reason="base 35 also renders a lowercase slug"
	return "journey-wt-" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

// StepLaunchWorktree runs the harness in the journey's worktree, naming it on
// the first launch. The name is unique to the run, so it stays out of the step
// name the catalogue records.
func StepLaunchWorktree() Step {
	return Step{Name: "the user runs `agents-sandbox run --worktree <name>`", Run: func(c *Context) error {
		if c.WorktreeName == "" {
			c.WorktreeName = newWorktreeName()
		}
		launchClient(c, []string{runCommand, "--worktree", c.WorktreeName}, nil)
		return nil
	}}
}

// worktreeLinePattern matches the launcher's complete created or reused
// worktree line: its verb, name, and guest directory. The line must have ended,
// so a directory still being written is not taken for the whole one.
var worktreeLinePattern = regexp.MustCompile(`(created|reusing existing) worktree "([^"]+)": (\S+)[^\n]*\n`)

// worktreeLineTimeout bounds the shell-output drain after a shell exits.
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="a ceiling for best-effort shell-output draining, not a timing contract"
const worktreeLineTimeout = 5 * time.Second

// worktreeReport is how the launcher reports the journey's worktree: its
// output verb and the step name's wording.
type worktreeReport struct {
	verb  string
	words string
}

var (
	// worktreeCreated is the first run's report.
	worktreeCreated = worktreeReport{verb: "created", words: "created the worktree"}
	// worktreeReused is a relaunch's report for the same name.
	worktreeReused = worktreeReport{verb: "reusing existing", words: "reuses the worktree"}
)

// StepWaitWorktree waits for the launcher's report of the journey's worktree
// and stores its guest directory. A reuse must name the directory the creation
// did.
func StepWaitWorktree(report worktreeReport) Step {
	return Step{Name: "the launcher reports it " + report.words, Run: func(c *Context) error {
		return waitWorktree(c, report, c.scaled(stubTurnTimeout))
	}}
}

func stepWaitWorktree(report worktreeReport, totalWaitBudget time.Duration) Step {
	return Step{Name: "the launcher reports it " + report.words, Run: func(c *Context) error {
		return waitWorktree(c, report, totalWaitBudget)
	}}
}

func waitWorktree(c *Context, report worktreeReport, totalWaitBudget time.Duration) error {
	ses, err := session(c)
	if err != nil {
		return err
	}
	if c.WorktreeName == "" {
		return errors.New("no worktree name on the context; launch the worktree first")
	}
	registerWorktreeCleanup(c)
	marker := report.verb + " worktree " + strconv.Quote(c.WorktreeName)
	deadline := time.Now().Add(totalWaitBudget)
	if err = ses.WaitForMarker(marker, totalWaitBudget); err != nil {
		return fmt.Errorf("the launcher did not report it %s: %w", report.words, err)
	}
	lineWaitBudget := remainingWorktreeWaitBudget(deadline, time.Now())
	dir, err := waitForWorktreeLineWithOutput(
		ses.Output,
		report.verb,
		c.WorktreeName,
		lineWaitBudget,
		stubPollInterval,
	)
	if err != nil {
		return err
	}
	if c.WorktreeDir != "" && dir != c.WorktreeDir {
		return fmt.Errorf("the launcher %s at %s, want the created %s", report.words, dir, c.WorktreeDir)
	}
	c.WorktreeDir = dir
	return nil
}

// registerWorktreeCleanup runs before report parsing so cleanup can recover a complete buffered line on failure.
func registerWorktreeCleanup(c *Context) {
	if c.cleanupRegistrar == nil || c.worktreeCleanupRegistered || c.worktreeCleanupComplete {
		return
	}
	c.worktreeCleanupRegistered = true
	c.cleanupRegistrar(func() { cleanupWorktreeAfterJourney(c) })
}

func remainingWorktreeWaitBudget(deadline, now time.Time) time.Duration {
	return max(deadline.Sub(now), 0)
}

// waitForWorktreeLineWithOutput waits for the complete worktree report line and
// rechecks the output at the timeout boundary before returning an error.
func waitForWorktreeLineWithOutput(
	output func() []byte,
	verb, name string,
	budget, interval time.Duration,
) (string, error) {
	var directory string
	readLine := func() bool {
		found, ok := worktreeDirMaybeIn(string(output()), verb, name)
		if !ok {
			return false
		}
		directory = found
		return true
	}
	timedOut := func() error {
		if readLine() {
			return nil
		}
		return fmt.Errorf("no %s worktree %q line in the launcher output", verb, name)
	}
	if err := pollUntil(budget, interval, func() (bool, error) { return readLine(), nil }, timedOut); err != nil {
		return "", err
	}
	return directory, nil
}

// worktreeDirIn returns the guest directory the launcher reported for the
// worktree name with verb, read from the ANSI-stripped output.
func worktreeDirIn(output, verb, name string) (string, error) {
	directory, ok := worktreeDirMaybeIn(output, verb, name)
	if ok {
		return directory, nil
	}
	return "", fmt.Errorf("no %s worktree %q line in the launcher output", verb, name)
}

func worktreeDirMaybeIn(output, verb, name string) (string, bool) {
	// gomutants:disable-next-line INTEGER_INCREMENT reason="regexp.FindAllStringSubmatch treats every negative limit as unlimited, so -1 and -2 match identically"
	for _, match := range worktreeLinePattern.FindAllStringSubmatch(driver.StripANSI([]byte(output)), -1) {
		if match[1] == verb && match[2] == name {
			return match[3], true
		}
	}
	return "", false
}

func worktreeDirectoryForCleanup(c *Context) string {
	if c.WorktreeDir != "" {
		return c.WorktreeDir
	}
	if directory := worktreeDirectoryInSession(c.Session, c.WorktreeName); directory != "" {
		return directory
	}
	for _, session := range c.Clients {
		if directory := worktreeDirectoryInSession(session, c.WorktreeName); directory != "" {
			return directory
		}
	}
	return ""
}

func worktreeDirectoryInSession(session *driver.Session, name string) string {
	if session == nil {
		return ""
	}
	output := string(session.Output())
	for _, report := range []worktreeReport{worktreeCreated, worktreeReused} {
		if directory, ok := worktreeDirMaybeIn(output, report.verb, name); ok {
			return directory
		}
	}
	return ""
}

func queryWorktreeDirectoryForCleanup(c *Context) (string, error) {
	if c.WorktreeName == "" {
		return "", errors.New("no worktree name is available for cleanup discovery")
	}
	code, session, outputComplete, err := runCleanupShell(c, worktreeListCommandForCleanup(), runShellCommand)
	if err != nil {
		return "", fmt.Errorf("list guest worktrees for cleanup: %w", err)
	}
	output := string(session.Output())
	if err := checkCleanupListingCaptured(output, outputComplete); err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("listing guest worktrees exited %d: %s", code, session.OutputTail())
	}
	directory, ok := worktreeDirectoryFromListPorcelain(output, c.WorktreeName)
	if !ok {
		return "", fmt.Errorf("no guest worktree with basename %q", c.WorktreeName)
	}
	return directory, nil
}

// checkCleanupListingCaptured refuses a listing the cleanup cannot trust to
// hold every record: one whose capture stopped before the read loop finished,
// or one the bounded command cut at its byte limit.
func checkCleanupListingCaptured(output string, outputComplete bool) error {
	if !outputComplete {
		return errors.New("guest worktree list output did not finish draining")
	}
	if worktreeListOutputReachedLimit(output) {
		return fmt.Errorf("guest worktree list output reached the %d-byte limit", worktreeListOutputMaxBytes)
	}
	return nil
}

func worktreeListOutputReachedLimit(output string) bool {
	return len(output) >= worktreeListOutputMaxBytes
}

func worktreeListCommandForCleanup() string {
	return fmt.Sprintf(
		`tmp=$(mktemp) || exit $?; trap 'rm -f "$tmp"' EXIT; git -C /workspace worktree list --porcelain >"$tmp" 2>&1; git_status=$?; head -c %d "$tmp"; head_status=$?; rm -f "$tmp"; cleanup_status=$?; if [ "$head_status" -ne 0 ]; then exit "$head_status"; fi; if [ "$cleanup_status" -ne 0 ]; then exit "$cleanup_status"; fi; exit "$git_status"`,
		worktreeListOutputMaxBytes,
	)
}

func worktreeDirectoryFromListPorcelain(output, name string) (string, bool) {
	var matchedDirectory string
	strippedOutput := driver.StripANSI([]byte(output))
	completeOutput := strippedOutput[:strings.LastIndexByte(strippedOutput, '\n')+1]
	for line := range strings.SplitAfterSeq(completeOutput, "\n") {
		line = strings.TrimSuffix(line, "\n")
		worktreePath, ok := strings.CutPrefix(line, "worktree ")
		if !ok {
			continue
		}
		worktreePath = strings.TrimSuffix(worktreePath, "\r")
		if strings.HasPrefix(worktreePath, `"`) {
			unquotedPath, err := strconv.Unquote(worktreePath)
			// gomutants:disable-next-line BRANCH_IF reason="a failed Unquote yields an empty path, whose basename is a dot and never equals a worktree name, so skipping and falling through match identically"
			if err != nil {
				continue
			}
			worktreePath = unquotedPath
		}
		if path.Base(worktreePath) != name {
			continue
		}
		if matchedDirectory != "" && matchedDirectory != worktreePath {
			return "", false
		}
		matchedDirectory = worktreePath
	}
	return matchedDirectory, matchedDirectory != ""
}

// StepAssertWorktreeRegisteredOnHost checks the documented side effect: the
// host checkout's git dir registers the guest worktree, its gitdir pointing at
// the worktree's guest directory.
func StepAssertWorktreeRegisteredOnHost() Step {
	return AsCheck(Step{Name: "the host checkout's git dir registers the guest worktree", Run: func(c *Context) error {
		registered, err := hostRegistersWorktree(c.ProjectDir(), c.WorktreeDir)
		if err != nil {
			return err
		}
		if !registered {
			return fmt.Errorf("no host worktree registration points at %s", path.Join(c.WorktreeDir, ".git"))
		}
		return nil
	}})
}

const worktreeMetadataOpenFlags = os.O_RDONLY | syscall.O_NONBLOCK | syscall.O_NOFOLLOW

const worktreeDirectoryOpenFlags = os.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NONBLOCK | syscall.O_NOFOLLOW

const gitDirectoryMaxEntries = 4096

const gitDirectoryMaxBytes int64 = 16 << 20

// The host scans at most this many guest-writable worktree registrations.
const worktreeRegistrationMaxEntries = 1024

// Worktree gitdir metadata is guest-writable and contains one path line; cap
// reads at 16 KiB so a regular file cannot exhaust host memory.
const worktreeMetadataMaxBytes = 16 << 10

const worktreeListOutputMaxBytes = 16 << 10

type worktreeRegistrationOperations struct {
	lstat     func(*os.Root, string) (os.FileInfo, error)
	openRoot  func(*os.Root, string) (*os.Root, error)
	closeRoot func(*os.Root) error
	openFile  func(*os.Root, string, int, os.FileMode) (*os.File, error)
	stat      func(*os.File) (os.FileInfo, error)
	readDir   func(*os.File, int) ([]os.DirEntry, error)
	close     func(*os.File) error
}

func defaultWorktreeRegistrationOperations() worktreeRegistrationOperations {
	return worktreeRegistrationOperations{
		lstat:     (*os.Root).Lstat,
		openRoot:  (*os.Root).OpenRoot,
		closeRoot: (*os.Root).Close,
		openFile:  (*os.Root).OpenFile,
		stat:      (*os.File).Stat,
		readDir:   (*os.File).ReadDir,
		close:     (*os.File).Close,
	}
}

func openDirectoryMatchingInfo(
	root *os.Root,
	name string,
	expectedInfo os.FileInfo,
	operations worktreeRegistrationOperations,
) (*os.File, error) {
	directory, err := operations.openFile(
		root,
		name,
		worktreeDirectoryOpenFlags,
		// gomutants:disable-next-line INTEGER_INCREMENT reason="OpenFile ignores perm when O_CREATE is not set"
		0,
	)
	if err != nil {
		return nil, err
	}
	openedInfo, err := operations.stat(directory)
	if err != nil {
		_ = operations.close(directory)
		return nil, err
	}
	if !os.SameFile(expectedInfo, openedInfo) {
		_ = operations.close(directory)
		return nil, fmt.Errorf("%s changed while opening", name)
	}
	return directory, nil
}

func openRootMatchingInfo(
	parent *os.Root,
	name string,
	expectedInfo os.FileInfo,
	operations worktreeRegistrationOperations,
) (*os.Root, error) {
	root, err := operations.openRoot(parent, name)
	if err != nil {
		return nil, err
	}
	currentInfo, err := operations.lstat(parent, name)
	if err != nil {
		_ = operations.closeRoot(root)
		return nil, err
	}
	if !samePinnedDirectory(expectedInfo, currentInfo) {
		_ = operations.closeRoot(root)
		return nil, fmt.Errorf("%s changed while opening", name)
	}
	openedInfo, err := operations.lstat(root, ".")
	if err != nil {
		_ = operations.closeRoot(root)
		return nil, err
	}
	if !os.SameFile(currentInfo, openedInfo) {
		_ = operations.closeRoot(root)
		return nil, fmt.Errorf("%s changed while opening", name)
	}
	return root, nil
}

func samePinnedDirectory(expectedInfo, currentInfo os.FileInfo) bool {
	return currentInfo.IsDir() && os.SameFile(expectedInfo, currentInfo)
}

func inspectGitDirectory(
	root *os.Root,
	gitDirInfo os.FileInfo,
	operations worktreeRegistrationOperations,
) error {
	directory, err := openDirectoryMatchingInfo(root, ".git", gitDirInfo, operations)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()

	totalEntries := 0
	var totalBytes int64
	return inspectGitDirectoryEntries(root, ".git", "", directory, &totalEntries, &totalBytes, operations)
}

func inspectGitDirectoryEntries(
	root *os.Root,
	rootRelativeDirectory, gitRelativeDirectory string,
	directory *os.File,
	totalEntries *int,
	totalBytes *int64,
	operations worktreeRegistrationOperations,
) error {
	entries, err := readGitDirectoryEntries(directory, totalEntries, operations)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := inspectGitDirectoryEntry(
			root,
			rootRelativeDirectory,
			gitRelativeDirectory,
			entry,
			totalEntries,
			totalBytes,
			operations,
		); err != nil {
			return err
		}
	}
	return nil
}

func readGitDirectoryEntries(
	directory *os.File,
	totalEntries *int,
	operations worktreeRegistrationOperations,
) ([]os.DirEntry, error) {
	remainingEntries := gitDirectoryMaxEntries - *totalEntries
	entries, overLimit, err := readDirectoryEntriesWithinLimit(directory, remainingEntries, operations.readDir)
	if err != nil {
		return nil, err
	}
	if overLimit {
		return nil, fmt.Errorf(".git exceeds the %d-entry inspection limit", gitDirectoryMaxEntries)
	}
	*totalEntries += len(entries)
	return entries, nil
}

func inspectGitDirectoryEntry(
	root *os.Root,
	rootRelativeDirectory, gitRelativeDirectory string,
	entry os.DirEntry,
	totalEntries *int,
	totalBytes *int64,
	operations worktreeRegistrationOperations,
) error {
	rootRelativePath := filepath.Join(rootRelativeDirectory, entry.Name())
	gitRelativePath := filepath.Join(gitRelativeDirectory, entry.Name())
	if strings.EqualFold(gitRelativePath, filepath.Join("objects", "info", "alternates")) {
		return fmt.Errorf(".git object alternates file %s is not allowed", rootRelativePath)
	}
	info, err := operations.lstat(root, rootRelativePath)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return inspectGitSubdirectory(
			root,
			rootRelativePath,
			gitRelativePath,
			info,
			totalEntries,
			totalBytes,
			operations,
		)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf(".git entry %s is not a regular file or directory", rootRelativePath)
	}
	fileSize := info.Size()
	if fileSize > gitDirectoryMaxBytes-*totalBytes {
		return fmt.Errorf(".git regular files exceed the %d-byte inspection limit", gitDirectoryMaxBytes)
	}
	*totalBytes += fileSize
	return nil
}

func inspectGitSubdirectory(
	root *os.Root,
	rootRelativePath, gitRelativePath string,
	directoryInfo os.FileInfo,
	totalEntries *int,
	totalBytes *int64,
	operations worktreeRegistrationOperations,
) error {
	directory, err := openDirectoryMatchingInfo(root, rootRelativePath, directoryInfo, operations)
	if err != nil {
		return err
	}
	inspectionErr := inspectGitDirectoryEntries(
		root,
		rootRelativePath,
		gitRelativePath,
		directory,
		totalEntries,
		totalBytes,
		operations,
	)
	closeErr := operations.close(directory)
	if inspectionErr != nil {
		return inspectionErr
	}
	return closeErr
}

// hostRegistersWorktree reports whether the project's .git/worktrees directory
// holds a regular gitdir file naming guestDir's .git. Reads stay inside the
// project root. Initially missing metadata can mean absence; a listed
// directory or observed file disappearing during inspection is an error.
func hostRegistersWorktree(projectDir, guestDir string) (bool, error) {
	return hostRegistersWorktreeWithOperations(projectDir, guestDir, defaultWorktreeRegistrationOperations())
}

func hostRegistersWorktreeWithOperations(
	projectDir, guestDir string,
	operations worktreeRegistrationOperations,
) (bool, error) {
	if guestDir == "" {
		return false, errors.New("no worktree directory on the context; wait for the worktree first")
	}
	root, err := os.OpenRoot(projectDir)
	if err != nil {
		return false, fmt.Errorf("open the host project for worktree registrations: %w", err)
	}
	defer func() { _ = root.Close() }()

	registrationsDirectory, present, err := openWorktreeRegistrationsDirectory(root, operations)
	if !present {
		return false, err
	}
	defer func() { _ = registrationsDirectory.Close() }()
	pinnedInfo, err := operations.stat(registrationsDirectory)
	if err != nil {
		return false, fmt.Errorf("stat the opened host worktree registrations directory: %w", err)
	}
	registrationsPath := filepath.Join(".git", "worktrees")
	registrationsRoot, err := openRootMatchingInfo(root, registrationsPath, pinnedInfo, operations)
	if err != nil {
		return false, fmt.Errorf("open the pinned host worktree registrations root: %w", err)
	}
	defer func() { _ = registrationsRoot.Close() }()
	registered, err := worktreeRegistrationExists(
		registrationsRoot,
		projectDir,
		registrationsDirectory,
		guestDir,
		operations,
	)
	if err != nil {
		return false, err
	}
	if err := verifyWorktreeRegistrationsDirectory(root, registrationsDirectory, operations); err != nil {
		return false, err
	}
	return registered, nil
}

func verifyWorktreeRegistrationsDirectory(
	root *os.Root,
	registrationsDirectory *os.File,
	operations worktreeRegistrationOperations,
) error {
	pinnedInfo, err := operations.stat(registrationsDirectory)
	if err != nil {
		return fmt.Errorf("stat the pinned host worktree registrations directory: %w", err)
	}
	registrationsPath := filepath.Join(".git", "worktrees")
	pathInfo, err := operations.lstat(root, registrationsPath)
	if err != nil {
		return fmt.Errorf("recheck the host worktree registrations directory: %w", err)
	}
	if !os.SameFile(pinnedInfo, pathInfo) {
		return errors.New("the host worktree registrations directory changed during inspection")
	}
	return nil
}

func openWorktreeRegistrationsDirectory(
	root *os.Root,
	operations worktreeRegistrationOperations,
) (*os.File, bool, error) {
	gitDirInfo, err := operations.lstat(root, ".git")
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !gitDirInfo.IsDir() {
		return nil, false, errors.New("the host checkout's .git path is not a directory")
	}

	registrationsPath := filepath.Join(".git", "worktrees")
	registrationsInfo, err := operations.lstat(root, registrationsPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	registrationsDirectory, err := openDirectoryMatchingInfo(root, registrationsPath, registrationsInfo, operations)
	if err != nil {
		return nil, false, err
	}
	return registrationsDirectory, true, nil
}

func worktreeRegistrationExists(
	registrationsRoot *os.Root,
	projectDir string,
	registrationsDirectory *os.File,
	guestDir string,
	operations worktreeRegistrationOperations,
) (bool, error) {
	registrations, err := readWorktreeDirectoryEntriesWith(registrationsDirectory, operations.readDir)
	if err != nil {
		return false, fmt.Errorf("read the host checkout's worktree registrations: %w", err)
	}
	want := path.Join(guestDir, ".git")
	registrationsPath := filepath.Join(".git", "worktrees")
	for _, registration := range registrations {
		registrationPath := filepath.Join(projectDir, registrationsPath, registration.Name())
		data, err := readWorktreeRegistrationGitdir(
			registrationsRoot,
			registration.Name(),
			registrationPath,
			operations,
		)
		if err != nil {
			return false, fmt.Errorf(
				"read the host worktree registration %s: %w",
				registrationPath,
				err,
			)
		}
		if strings.TrimSpace(string(data)) == want {
			return true, nil
		}
	}
	return false, nil
}

func readWorktreeRegistrationGitdir(
	registrationsRoot *os.Root,
	registrationName, registrationPath string,
	operations worktreeRegistrationOperations,
) ([]byte, error) {
	registrationInfo, err := operations.lstat(registrationsRoot, registrationName)
	if err != nil {
		return nil, err
	}
	if !registrationInfo.IsDir() {
		return nil, fmt.Errorf("host worktree registration %s is not a directory", registrationPath)
	}
	registrationRoot, err := openRootMatchingInfo(registrationsRoot, registrationName, registrationInfo, operations)
	if err != nil {
		return nil, fmt.Errorf("open host worktree registration %s: %w", registrationPath, err)
	}
	data, readErr := readRegularWorktreeMetadata(registrationRoot, "gitdir", operations)
	currentInfo, recheckErr := operations.lstat(registrationsRoot, registrationName)
	if closeErr := operations.closeRoot(registrationRoot); closeErr != nil {
		return nil, fmt.Errorf("close host worktree registration %s: %w", registrationPath, closeErr)
	}
	if recheckErr != nil {
		return nil, fmt.Errorf("recheck host worktree registration %s: %w", registrationPath, recheckErr)
	}
	if !samePinnedDirectory(registrationInfo, currentInfo) {
		return nil, fmt.Errorf("host worktree registration %s changed during inspection", registrationPath)
	}
	return data, readErr
}

func readDirectoryEntriesWithinLimit(
	directory *os.File,
	limit int,
	readDir func(*os.File, int) ([]os.DirEntry, error),
) ([]os.DirEntry, bool, error) {
	// gomutants:disable-next-line INTEGER_INCREMENT reason="one overflow sentinel is sufficient; another remains bounded and preserves the cap decision"
	registrations, err := readDir(directory, limit+1)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	if err != nil {
		return nil, false, err
	}
	return registrations, len(registrations) > limit, nil
}

func readWorktreeDirectoryEntriesWith(
	directory *os.File,
	readDir func(*os.File, int) ([]os.DirEntry, error),
) ([]os.DirEntry, error) {
	registrations, overLimit, err := readDirectoryEntriesWithinLimit(directory, worktreeRegistrationMaxEntries, readDir)
	if err != nil {
		return nil, err
	}
	if overLimit {
		return nil, fmt.Errorf(
			"worktree registration directory exceeds the %d-entry limit",
			worktreeRegistrationMaxEntries,
		)
	}
	return registrations, nil
}

func readRegularWorktreeMetadata(
	root *os.Root,
	name string,
	operations worktreeRegistrationOperations,
) ([]byte, error) {
	metadataInfo, err := operations.lstat(root, name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !metadataInfo.Mode().IsRegular() {
		return nil, errors.New("metadata is not a regular file")
	}

	file, err := operations.openFile(
		root,
		name,
		worktreeMetadataOpenFlags,
		// gomutants:disable-next-line INTEGER_INCREMENT reason="OpenFile ignores perm when O_CREATE is not set"
		0,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := operations.stat(file)
	if err != nil {
		return nil, err
	}
	// The lstat-verified regular file and opened descriptor must be the same inode.
	if !os.SameFile(metadataInfo, info) {
		return nil, errors.New("metadata changed while opening")
	}
	return readBoundedWorktreeMetadata(file)
}

func readBoundedWorktreeMetadata(reader io.Reader) ([]byte, error) {
	// Any byte beyond the cap is rejected, so a second sentinel byte cannot change the result.
	// gomutants:disable-next-line INTEGER_INCREMENT reason="the extra byte only detects overflow; another sentinel byte cannot change acceptance"
	data, err := io.ReadAll(io.LimitReader(reader, worktreeMetadataMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > worktreeMetadataMaxBytes {
		return nil, fmt.Errorf("metadata exceeds the %d-byte limit", worktreeMetadataMaxBytes)
	}
	return data, nil
}

// StepAssertWorktreeFile checks the agent's relative write landed in the guest
// worktree, read through a shell client, and not in the host project: the
// agent worked in the worktree, not in /workspace. The shell client does not
// become the journey's active client.
func StepAssertWorktreeFile(name, content string) Step {
	return stepAssertWorktreeFileWithRunner(name, content, runInShellAside)
}

type worktreeShellRunner func(*Context, string) (int, *driver.Session, error)

func stepAssertWorktreeFileWithRunner(name, content string, runShell worktreeShellRunner) Step {
	return AsCheck(Step{
		Name: strconv.Quote(name) + " is in the agent's worktree and not in the host project",
		Run: func(c *Context) error {
			if c.WorktreeDir == "" {
				return errors.New("no worktree directory on the context; wait for the worktree first")
			}
			hostCopy := filepath.Join(c.ProjectDir(), name)
			_, err := os.Stat(hostCopy)
			if err == nil {
				return fmt.Errorf("the agent's write reached the host project: %s", hostCopy)
			}
			if !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("check the host project for %s: %w", hostCopy, err)
			}
			code, ses, err := runShell(c, "cat "+shellQuote(path.Join(c.WorktreeDir, name)))
			if err != nil {
				return err
			}
			output := drainAndReadOutput(ses, c.scaled(worktreeLineTimeout))
			if code != 0 || !strings.Contains(string(output), content) {
				return fmt.Errorf("%s in the worktree does not hold %q (exit %d): %s",
					name, content, code, ses.OutputTail())
			}
			return nil
		},
	})
}

type sessionOutputDrainer interface {
	DrainOutput(time.Duration) bool
	Output() []byte
}

func drainAndReadOutput(ses sessionOutputDrainer, grace time.Duration) []byte {
	ses.DrainOutput(grace)
	return ses.Output()
}

// runInShellAside runs command in a shell client like runInShell, then restores
// the journey's active client and client list, so a check leaves no client
// behind for the scenario to switch away from.
func runInShellAside(c *Context, command string) (int, *driver.Session, error) {
	return runInShellAsideWithCommandRunner(c, command, runShellCommand)
}

// StepRemoveWorktreeInGuest removes the journey's worktree from a shell inside
// the VM, the cleanup the docs direct before any host prune; the guest git
// also drops the host registration.
func StepRemoveWorktreeInGuest() Step {
	return stepRemoveWorktreeInGuestWithRunner(runInShellAside)
}

func stepRemoveWorktreeInGuestWithRunner(runShell worktreeShellRunner) Step {
	return Step{Name: "the user removes the worktree from a shell in the VM", Run: func(c *Context) error {
		if c.WorktreeDir == "" {
			return errors.New("no worktree directory on the context; wait for the worktree first")
		}
		code, ses, err := runShell(c, "git -C /workspace worktree remove --force "+shellQuote(c.WorktreeDir))
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("removing the worktree in the VM exited %d: %s", code, ses.OutputTail())
		}
		return nil
	}}
}

func cleanupWorktreeAfterJourney(c *Context) {
	if c.worktreeCleanupComplete {
		return
	}
	worktreeDirectory := worktreeDirectoryForCleanup(c)
	if worktreeDirectory == "" {
		var err error
		worktreeDirectory, err = queryWorktreeDirectoryForCleanup(c)
		if err != nil {
			if c.TB != nil {
				c.TB.Logf("cleanup: discover worktree directory: %v", err)
			}
			return
		}
	}

	originalDirectory := c.WorktreeDir
	c.WorktreeDir = worktreeDirectory
	defer func() { c.WorktreeDir = originalDirectory }()
	if err := stepRemoveWorktreeInGuestWithRunner(runInShellAsideForCleanup).Run(c); err != nil && c.TB != nil {
		c.TB.Logf("cleanup: remove worktree %s in the VM: %v", worktreeDirectory, err)
	}
	if err := StepAssertWorktreeUnregisteredOnHost().Run(c); err != nil && c.TB != nil {
		c.TB.Logf("cleanup: verify worktree %s is unregistered on the host: %v", worktreeDirectory, err)
	}
}

// StepAssertWorktreeUnregisteredOnHost checks the guest-side removal dropped
// the host checkout's registration of the worktree; a registration that cannot
// be read fails the check rather than passing for a removed one.
func StepAssertWorktreeUnregisteredOnHost() Step {
	return AsCheck(
		Step{Name: "the host checkout's git dir no longer registers the worktree", Run: func(c *Context) error {
			registered, err := hostRegistersWorktree(c.ProjectDir(), c.WorktreeDir)
			if err != nil {
				return err
			}
			if registered {
				return fmt.Errorf("the host still registers the removed worktree %s", c.WorktreeDir)
			}
			c.worktreeCleanupComplete = true
			return nil
		}},
	)
}
