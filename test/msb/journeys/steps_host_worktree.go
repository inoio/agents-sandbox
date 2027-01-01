package journeys

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	gitconfig "github.com/go-git/go-git/v5/plumbing/format/config"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The host worktree's location in the project, the subdirectory the user
// launches from, and the file the agent's turn writes there.
const (
	hostWorktreesDir        = ".worktrees"
	hostWorktreeSubdir      = "src"
	hostWorktreePrompt      = "journeys host worktree turn"
	hostWorktreeFile        = "journeys-host-worktree.txt"
	hostWorktreeFileContent = "written from the host worktree's subdirectory"
)

// StepAddHostWorktree adds a worktree of the project on the host, nested in
// the checkout under .worktrees with relative paths, as the bare-worktrees
// recipe has the user do with `git worktree add --relative-paths` so its
// `.git` pointer resolves at /workspace too. The name is unique to the run.
//
// The guest has written the checkout by now, and host git follows what the
// checkout's git dir and config say, so the step writes the layout that
// `git worktree add --no-checkout --relative-paths --detach` writes itself,
// through the project's root, and runs no git. The cleanup removes it the same
// way and fails the journey when it cannot, since a reused suite root opens
// this checkout again.
func StepAddHostWorktree() Step {
	return Step{
		Name: "the user adds a worktree of the project on the host under " + hostWorktreesDir,
		Run: func(c *Context) error {
			project := c.ProjectDir()
			// gomutants:disable-next-line INTEGER_DECREMENT reason="base 35 also renders a unique name"
			name := "journey-host-wt-" + strconv.FormatInt(time.Now().UnixNano(), 36)
			if err := addHostWorktree(c, project, name); err != nil {
				return err
			}
			c.HostWorktree = filepath.Join(project, hostWorktreesDir, name)
			return nil
		},
	}
}

// addHostWorktree writes the named worktree of the checkout's HEAD under the
// project's .worktrees, registered with relative paths, and registers its
// removal once the checkout proved readable.
func addHostWorktree(c *Context, project, name string) error {
	root, err := os.OpenRoot(project)
	if err != nil {
		return fmt.Errorf("open the project: %w", err)
	}
	defer func() { _ = root.Close() }()
	head, err := checkoutHead(project, root)
	if err != nil {
		return err
	}
	c.TB.Cleanup(func() {
		c.LaunchDir = ""
		if err := removeHostWorktree(project, name); err != nil {
			c.TB.Fatalf("cleanup: remove the host worktree: %v", err)
		}
	})
	worktree := path.Join(hostWorktreesDir, name)
	registration := path.Join(".git", "worktrees", name)
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the exact mode is not a journey contract"
	const directoryMode = 0o750
	for _, directory := range []string{hostWorktreesDir, path.Join(".git", "worktrees")} {
		if err := root.MkdirAll(directory, directoryMode); err != nil {
			return fmt.Errorf("create %s in the project: %w", directory, err)
		}
	}
	for _, directory := range []string{worktree, registration, path.Join(registration, "refs")} {
		if err := root.Mkdir(directory, directoryMode); err != nil {
			return fmt.Errorf("create %s in the project: %w", directory, err)
		}
	}
	files := []struct{ name, content string }{
		{path.Join(worktree, ".git"), "gitdir: ../../.git/worktrees/" + name + "\n"},
		{path.Join(registration, "commondir"), "../..\n"},
		{path.Join(registration, "gitdir"), "../../../" + worktree + "/.git\n"},
		{path.Join(registration, "HEAD"), head + "\n"},
	}
	for _, file := range files {
		// gomutants:disable-next-line BRANCH_IF reason="the directories above were just created empty, so a create in them fails only on a failing disk"
		if err := createProjectFile(root, file.name, file.content); err != nil {
			// gomutants:disable-next-line RETURN_ERROR_NIL reason="as above"
			return err
		}
	}
	return editCheckoutConfig(root, func(config *gitconfig.Config) bool {
		config.Section("core").SetOption("repositoryformatversion", "1")
		config.Section("extensions").SetOption(relativeWorktreesExtension, "true")
		return true
	})
}

// checkoutHead resolves the checkout's HEAD commit, after inspecting its git
// dir as the checkout seed does.
func checkoutHead(project string, root *os.Root) (string, error) {
	repository, err := openOrInitializeCheckoutWithLstat(project, root, (*os.Root).Lstat)
	if err != nil {
		return "", fmt.Errorf("open the project as a git checkout: %w", err)
	}
	head, err := repository.Head()
	if err != nil {
		return "", fmt.Errorf("resolve the checkout's HEAD: %w", err)
	}
	return head.Hash().String(), nil
}

// createProjectFile creates name under root with content; it refuses an
// existing entry, so a planted link is never written through.
func createProjectFile(root *os.Root, name, content string) error {
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the exact mode is not a journey contract"
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create %s in the project: %w", name, err)
	}
	_, writeErr := file.WriteString(content)
	// gomutants:disable-next-line BRANCH_IF reason="writing and closing a freshly created regular file fails only on a failing disk"
	if err := errors.Join(writeErr, file.Close()); err != nil {
		// gomutants:disable-next-line RETURN_ERROR_NIL,ERRORF_WRAP reason="as above"
		return fmt.Errorf("write %s in the project: %w", name, err)
	}
	return nil
}

// removeHostWorktree removes the named host worktree and its registration and
// drops the relativeWorktrees extension, confined to the project so a
// guest-planted symlink cannot redirect it.
func removeHostWorktree(project, name string) error {
	root, err := os.OpenRoot(project)
	if err != nil {
		return fmt.Errorf("open the project: %w", err)
	}
	defer func() { _ = root.Close() }()
	return errors.Join(
		root.RemoveAll(path.Join(hostWorktreesDir, name)),
		root.RemoveAll(path.Join(".git", "worktrees", name)),
		dropRelativeWorktreesExtension(root),
	)
}

// relativeWorktreesExtension is the extension host git (2.48 or later) records
// for a worktree added with relative paths.
const relativeWorktreesExtension = "relativeWorktrees"

// dropRelativeWorktreesExtension removes the relativeWorktrees extension from
// the checkout's config under root, which go-git refuses to open a repository
// with, and leaves a config without the extension untouched.
func dropRelativeWorktreesExtension(root *os.Root) error {
	return editCheckoutConfig(root, func(config *gitconfig.Config) bool {
		if !config.Section("extensions").HasOption(relativeWorktreesExtension) {
			return false
		}
		config.Section("extensions").RemoveOption(relativeWorktreesExtension)
		return true
	})
}

// editCheckoutConfig applies edit to the checkout's git config under root and
// writes it back when edit reports a change. It edits the file without git, so
// no guest-written git metadata redirects the write.
func editCheckoutConfig(root *os.Root, edit func(*gitconfig.Config) bool) error {
	configPath := path.Join(".git", "config")
	content, err := root.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("read the checkout's git config: %w", err)
	}
	config := gitconfig.New()
	if err := gitconfig.NewDecoder(bytes.NewReader(content)).Decode(config); err != nil {
		return fmt.Errorf("parse the checkout's git config: %w", err)
	}
	if !edit(config) {
		return nil
	}
	var edited bytes.Buffer
	// gomutants:disable-next-line BRANCH_IF reason="encoding into a bytes.Buffer does not fail"
	if err := gitconfig.NewEncoder(&edited).Encode(config); err != nil {
		// gomutants:disable-next-line RETURN_ERROR_NIL,ERRORF_WRAP reason="encoding into a bytes.Buffer does not fail"
		return fmt.Errorf("encode the checkout's git config: %w", err)
	}
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the file exists, so the mode is unused"
	if err := root.WriteFile(configPath, edited.Bytes(), 0o600); err != nil {
		return fmt.Errorf("write the checkout's git config: %w", err)
	}
	return nil
}

// StepLaunchFromHostWorktree runs the harness from a subdirectory of the host
// worktree, which every later client of the journey starts in too.
func StepLaunchFromHostWorktree() Step {
	return Step{
		Name: "the user runs `agents-sandbox run` from a subdirectory of the host worktree",
		Run: func(c *Context) error {
			if c.HostWorktree == "" {
				return errors.New("no host worktree on the context; add it first")
			}
			launchDir := filepath.Join(c.HostWorktree, hostWorktreeSubdir)
			// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the exact mode is not a journey contract; it only needs to be usable by the test process"
			if err := os.MkdirAll(launchDir, 0o750); err != nil {
				return fmt.Errorf("create the launch subdirectory: %w", err)
			}
			c.LaunchDir = launchDir
			launchClient(c, []string{runCommand}, nil)
			return nil
		},
	}
}

// StepAssertHostWorktreeFile checks the agent's relative write landed on the
// host in the subdirectory the user launched from: the agent works there. The
// read goes through the suite-rooted project reader, so a guest-planted symlink
// anywhere on the path cannot lead it out of the project.
func StepAssertHostWorktreeFile(name, content string) Step {
	return AsCheck(Step{
		Name: strconv.Quote(name) + " is in the host worktree's subdirectory the user launched from",
		Run: func(c *Context) error {
			if c.LaunchDir == "" {
				return errors.New("no launch directory on the context; launch from the host worktree first")
			}
			launchDir, err := filepath.Rel(c.ProjectDir(), c.LaunchDir)
			if err != nil {
				return fmt.Errorf("locate the launch directory in the project: %w", err)
			}
			written, _, err := readProjectFixture(
				c.Root,
				c.ProjectDir(),
				filepath.Join(launchDir, name),
				projectFixtureReadLimit,
			)
			if err != nil {
				return fmt.Errorf("read the agent's write in the launch directory: %w", err)
			}
			if string(written) != content {
				return fmt.Errorf("%s holds %q, want %q", name, written, content)
			}
			return nil
		},
	})
}

// hostWorktreeViewCommand prints the guest shell's working directory and the
// top level git resolves there.
const hostWorktreeViewCommand = `printf 'cwd=%s\ntop=%s\n' "$PWD" "$(git rev-parse --show-toplevel)"`

// StepAssertHostWorktreeSession checks the session's guest view from a shell
// client launched in the same directory: /workspace is the checkout, so the
// guest starts in the worktree's subdirectory below .worktrees rather than at
// /workspace, and git resolves the worktree through its relative pointer.
func StepAssertHostWorktreeSession() Step {
	return stepAssertHostWorktreeSessionWithRunner(runInShellAside)
}

func stepAssertHostWorktreeSessionWithRunner(runShell worktreeShellRunner) Step {
	return AsCheck(Step{
		Name: "the guest starts in the host worktree's subdirectory below /workspace, where git resolves the worktree",
		Run: func(c *Context) error {
			if c.HostWorktree == "" {
				return errors.New("no host worktree on the context; add it first")
			}
			relative, err := filepath.Rel(c.ProjectDir(), c.HostWorktree)
			if err != nil {
				return fmt.Errorf("locate the host worktree in the project: %w", err)
			}
			guestWorktree := path.Join("/workspace", filepath.ToSlash(relative))
			code, ses, err := runShell(c, hostWorktreeViewCommand)
			if err != nil {
				return err
			}
			output := strings.ReplaceAll(
				driver.StripANSI(drainAndReadOutput(ses, c.scaled(worktreeLineTimeout))),
				"\r",
				"",
			)
			want := "cwd=" + path.Join(guestWorktree, hostWorktreeSubdir) + "\ntop=" + guestWorktree + "\n"
			if code != 0 || !strings.Contains(output, want) {
				return fmt.Errorf("the guest view (exit %d) is not the worktree %s, its subdirectory %s: %s",
					code, guestWorktree, hostWorktreeSubdir, ses.OutputTail())
			}
			return nil
		},
	})
}
