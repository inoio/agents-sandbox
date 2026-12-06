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
	repository, err := git.PlainOpen(dir)
	if errors.Is(err, git.ErrRepositoryNotExists) {
		repository, err = git.PlainInit(dir, false)
	}
	if err != nil {
		return fmt.Errorf("open the project as a git checkout: %w", err)
	}
	if _, err = repository.Head(); err == nil {
		return nil
	}
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the file's mode is not part of what the journey checks"
	if err = os.WriteFile(filepath.Join(dir, worktreeSeedFile), []byte("journey checkout\n"), 0o600); err != nil {
		return fmt.Errorf("write the checkout's first file: %w", err)
	}
	tree, err := repository.Worktree()
	if err != nil {
		return fmt.Errorf("open the checkout's working tree: %w", err)
	}
	// gomutants:disable-next-line BRANCH_IF reason="staging a file just written into a fresh go-git checkout has no failing input"
	if _, err = tree.Add(worktreeSeedFile); err != nil {
		return fmt.Errorf("stage the checkout's first file: %w", err)
	}
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="any fixed commit time serves; the journey never reads it"
	signature := &object.Signature{Name: "journeys", Email: "journeys@example.invalid", When: time.Unix(0, 0)}
	return commitInitialCheckout(func() error {
		_, commitErr := tree.Commit("journey checkout", &git.CommitOptions{Author: signature, Committer: signature})
		return commitErr
	})
}

func commitInitialCheckout(commit func() error) error {
	if err := commit(); err != nil {
		return fmt.Errorf("commit the checkout's first file: %w", err)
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
			if err := clearProjectFixture(c.ProjectDir(), name); err != nil {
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
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="a ceiling for best-effort shell-output draining, not a timing contract"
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
	return stepWaitWorktree(report, scaled(stubTurnTimeout))
}

func stepWaitWorktree(report worktreeReport, totalWaitBudget time.Duration) Step {
	return Step{Name: "the launcher reports it " + report.words, Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if c.WorktreeName == "" {
			return errors.New("no worktree name on the context; launch the worktree first")
		}
		marker := report.verb + " worktree " + strconv.Quote(c.WorktreeName)
		deadline := time.Now().Add(totalWaitBudget)
		if err = ses.WaitForMarker(marker, totalWaitBudget); err != nil {
			return fmt.Errorf("the launcher did not report it %s: %w", report.words, err)
		}
		lineWaitBudget := max(time.Until(deadline), 0)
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
	}}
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

// The host scans at most this many guest-writable worktree registrations.
const worktreeRegistrationMaxEntries = 1024

// Worktree gitdir metadata is guest-writable and contains one path line; cap
// reads at 16 KiB so a regular file cannot exhaust host memory.
const worktreeMetadataMaxBytes = 16 << 10

// hostRegistersWorktree reports whether the project's .git/worktrees directory
// holds a regular gitdir file naming guestDir's .git. Reads stay inside the
// project root; only a missing directory or metadata file means no registration.
func hostRegistersWorktree(projectDir, guestDir string) (bool, error) {
	return hostRegistersWorktreeWithReadDir(projectDir, guestDir, readWorktreeDirectoryEntries)
}

func hostRegistersWorktreeWithReadDir(
	projectDir, guestDir string,
	readDir func(*os.File) ([]os.DirEntry, error),
) (bool, error) {
	if guestDir == "" {
		return false, errors.New("no worktree directory on the context; wait for the worktree first")
	}
	root, err := os.OpenRoot(projectDir)
	if err != nil {
		return false, fmt.Errorf("open the host project for worktree registrations: %w", err)
	}
	defer func() { _ = root.Close() }()

	registrationsDirectory, present, err := openWorktreeRegistrationsDirectory(root)
	if err != nil || !present {
		return false, err
	}
	defer func() { _ = registrationsDirectory.Close() }()
	return worktreeRegistrationExists(root, projectDir, registrationsDirectory, guestDir, readDir)
}

func openWorktreeRegistrationsDirectory(root *os.Root) (*os.File, bool, error) {
	gitDirInfo, err := root.Lstat(".git")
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
	registrationsInfo, err := root.Lstat(registrationsPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !registrationsInfo.IsDir() {
		return nil, false, errors.New("the host checkout's worktree registrations are not a directory")
	}
	registrationsDirectory, err := root.OpenFile(registrationsPath, worktreeDirectoryOpenFlags, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	openedRegistrationsInfo, err := registrationsDirectory.Stat()
	if err != nil {
		_ = registrationsDirectory.Close()
		return nil, false, err
	}
	if !openedRegistrationsInfo.IsDir() || !os.SameFile(registrationsInfo, openedRegistrationsInfo) {
		_ = registrationsDirectory.Close()
		return nil, false, errors.New("the host checkout's worktree registrations changed while opening")
	}
	return registrationsDirectory, true, nil
}

func worktreeRegistrationExists(
	root *os.Root,
	projectDir string,
	registrationsDirectory *os.File,
	guestDir string,
	readDir func(*os.File) ([]os.DirEntry, error),
) (bool, error) {
	registrations, err := readDir(registrationsDirectory)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the host checkout's worktree registrations: %w", err)
	}
	want := path.Join(guestDir, ".git")
	registrationsPath := filepath.Join(".git", "worktrees")
	for _, registration := range registrations {
		if !registration.IsDir() {
			return false, fmt.Errorf(
				"host worktree registration %s is not a directory",
				filepath.Join(projectDir, registrationsPath, registration.Name()),
			)
		}
		gitdirFile := filepath.Join(registrationsPath, registration.Name(), "gitdir")
		data, err := readRegularWorktreeMetadata(root, gitdirFile)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf(
				"read the host worktree registration %s: %w",
				filepath.Join(projectDir, gitdirFile),
				err,
			)
		}
		if strings.TrimSpace(string(data)) == want {
			return true, nil
		}
	}
	return false, nil
}

func readWorktreeDirectoryEntries(directory *os.File) ([]os.DirEntry, error) {
	registrations, err := directory.ReadDir(worktreeRegistrationMaxEntries + 1)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	if len(registrations) > worktreeRegistrationMaxEntries {
		return nil, fmt.Errorf(
			"worktree registration directory exceeds the %d-entry limit",
			worktreeRegistrationMaxEntries,
		)
	}
	return registrations, nil
}

func readRegularWorktreeMetadata(root *os.Root, name string) ([]byte, error) {
	metadataInfo, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !metadataInfo.Mode().IsRegular() {
		return nil, errors.New("metadata is not a regular file")
	}

	file, err := root.OpenFile(name, worktreeMetadataOpenFlags, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(metadataInfo, info) {
		return nil, errors.New("metadata changed while opening or is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, worktreeMetadataMaxBytes+1))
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
			code, ses, err := runInShellAside(c, "cat "+shellQuote(path.Join(c.WorktreeDir, name)))
			// gomutants:disable-next-line BRANCH_IF reason="runInShell fails only when the shell never exits, after the minutes-long login exit budget"
			if err != nil {
				return err
			}
			output := drainAndReadOutput(ses, scaled(worktreeLineTimeout))
			if code != 0 || !strings.Contains(string(output), content) {
				return fmt.Errorf("%s in the worktree does not hold %q (exit %d): %s",
					name, content, code, ses.OutputTail())
			}
			return nil
		},
	})
}

type sessionOutputDrainer interface {
	DrainOutput(time.Duration)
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
	active, clients := c.Session, c.Clients
	defer func() { c.Session, c.Clients = active, clients }()
	return runInShell(c, command)
}

// StepRemoveWorktreeInGuest removes the journey's worktree from a shell inside
// the VM, the cleanup the docs direct before any host prune; the guest git
// also drops the host registration.
func StepRemoveWorktreeInGuest() Step {
	return Step{Name: "the user removes the worktree from a shell in the VM", Run: func(c *Context) error {
		if c.WorktreeDir == "" {
			return errors.New("no worktree directory on the context; wait for the worktree first")
		}
		code, ses, err := runInShellAside(c, "git -C /workspace worktree remove --force "+shellQuote(c.WorktreeDir))
		// gomutants:disable-next-line BRANCH_IF reason="runInShell fails only when the shell never exits, after the minutes-long login exit budget"
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("removing the worktree in the VM exited %d: %s", code, ses.OutputTail())
		}
		return nil
	}}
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
			return nil
		}},
	)
}
