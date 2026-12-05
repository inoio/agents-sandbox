package journeys

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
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
	// gomutants:disable-next-line ERRORF_WRAP reason="no caller inspects go-git's open or init error; it is reported as text"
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
	// gomutants:disable-next-line BRANCH_IF reason="committing the staged file of a fresh go-git checkout has no failing input"
	if _, err = tree.Commit(
		"journey checkout",
		&git.CommitOptions{Author: signature, Committer: signature},
	); err != nil {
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
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="any base up to 36 renders a lowercase slug"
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

// worktreeLineTimeout bounds the wait for the rest of a worktree report line
// whose start already appeared.
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="a ceiling for one line's flush, not a contract"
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
		ses, err := session(c)
		if err != nil {
			return err
		}
		if c.WorktreeName == "" {
			return errors.New("no worktree name on the context; launch the worktree first")
		}
		marker := report.verb + " worktree " + strconv.Quote(c.WorktreeName)
		if err = ses.WaitForMarker(marker, scaled(stubTurnTimeout)); err != nil {
			return fmt.Errorf("the launcher did not report it %s: %w", report.words, err)
		}
		var dir string
		err = pollUntil(scaled(worktreeLineTimeout), stubPollInterval, func() (bool, error) {
			found, lineErr := worktreeDirIn(string(ses.Output()), report.verb, c.WorktreeName)
			dir = found
			return lineErr == nil, nil
		}, func() error {
			_, lineErr := worktreeDirIn(string(ses.Output()), report.verb, c.WorktreeName)
			return lineErr
		})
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

// worktreeDirIn returns the guest directory the launcher reported for the
// worktree name with verb, read from the ANSI-stripped output.
func worktreeDirIn(output, verb, name string) (string, error) {
	for _, match := range worktreeLinePattern.FindAllStringSubmatch(driver.StripANSI([]byte(output)), -1) {
		if match[1] == verb && match[2] == name {
			return match[3], nil
		}
	}
	return "", fmt.Errorf("no %s worktree %q line in the launcher output", verb, name)
}

// StepAssertWorktreeRegisteredOnHost checks the documented side effect: the
// host checkout's git dir registers the guest worktree, its gitdir pointing at
// the worktree's guest directory.
func StepAssertWorktreeRegisteredOnHost() Step {
	return AsCheck(Step{Name: "the host checkout's git dir registers the guest worktree", Run: func(c *Context) error {
		registered, err := hostRegistersWorktree(filepath.Join(c.ProjectDir(), ".git"), c.WorktreeDir)
		if err != nil {
			return err
		}
		if !registered {
			return fmt.Errorf("no host worktree registration points at %s", path.Join(c.WorktreeDir, ".git"))
		}
		return nil
	}})
}

// hostRegistersWorktree reports whether gitDir/worktrees holds a registration
// whose gitdir names guestDir's .git. A missing worktrees dir or gitdir file is
// no registration; any other read failure is an error, so an unreadable
// registration never passes for an absent one.
func hostRegistersWorktree(gitDir, guestDir string) (bool, error) {
	if guestDir == "" {
		return false, errors.New("no worktree directory on the context; wait for the worktree first")
	}
	registrations, err := os.ReadDir(filepath.Join(gitDir, "worktrees"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the host checkout's worktree registrations: %w", err)
	}
	want := path.Join(guestDir, ".git")
	for _, registration := range registrations {
		gitdirFile := filepath.Join(gitDir, "worktrees", registration.Name(), "gitdir")
		data, err := os.ReadFile(gitdirFile)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("read the host worktree registration %s: %w", gitdirFile, err)
		}
		if strings.TrimSpace(string(data)) == want {
			return true, nil
		}
	}
	return false, nil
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
			ses.DrainOutput(scaled(worktreeLineTimeout))
			if code != 0 || !strings.Contains(string(ses.Output()), content) {
				return fmt.Errorf("%s in the worktree does not hold %q (exit %d): %s",
					name, content, code, ses.OutputTail())
			}
			return nil
		},
	})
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
			registered, err := hostRegistersWorktree(filepath.Join(c.ProjectDir(), ".git"), c.WorktreeDir)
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
