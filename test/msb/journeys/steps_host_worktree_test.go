package journeys

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// hostWorktreeContext is a Context on a fresh git checkout with one commit,
// in the suite root as a journey's project is.
func hostWorktreeContext(t *testing.T) *Context {
	t.Helper()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	if err := os.Mkdir(project, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := ensureGitCheckout(project); err != nil {
		t.Fatal(err)
	}
	return &Context{TB: t, Root: root, Home: t.TempDir(), Project: project, Agent: opencode2AgentName}
}

func TestStepLaunchFromHostWorktreeRunsInItsSubdirectory(t *testing.T) {
	t.Parallel()
	c := hostWorktreeContext(t)
	if err := StepLaunchFromHostWorktree().Run(c); err == nil {
		t.Error("no host worktree: got no error")
	}
	c.HostWorktree = filepath.Join(c.ProjectDir(), hostWorktreesDir, "wt")
	if err := os.MkdirAll(c.HostWorktree, 0o750); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(c.Root, "launcher")
	startedIn := filepath.Join(c.Root, "started-in")
	launcher := "#!/bin/sh\npwd > " + shellQuote(startedIn) + "\n[ \"$1\" = run ]\n"
	if err := os.WriteFile(binary, []byte(launcher), 0o700); err != nil {
		t.Fatal(err)
	}
	c.Binary = binary
	if err := StepLaunchFromHostWorktree().Run(c); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(c.HostWorktree, hostWorktreeSubdir)
	if c.LaunchDir != want {
		t.Errorf("launch dir = %s, want %s", c.LaunchDir, want)
	}
	if code, err := c.Session.WaitExit(5 * time.Second); err != nil || code != 0 {
		t.Errorf("launcher exit %d (%v), want `run` passed: %s", code, err, c.Session.OutputTail())
	}
	if directory, err := os.ReadFile(startedIn); err != nil || strings.TrimSpace(string(directory)) != want {
		t.Errorf("the launcher started in %q (%v), want %s", directory, err, want)
	}
	if directory, _, _ := launcherInvocation(c, []string{"shell"}, nil); directory != want {
		t.Errorf("a later client starts in %s, want the launch dir %s", directory, want)
	}
}

func TestStepAssertHostWorktreeFileReadsTheLaunchSubdirectory(t *testing.T) {
	t.Parallel()
	c := hostWorktreeContext(t)
	step := StepAssertHostWorktreeFile(hostWorktreeFile, hostWorktreeFileContent)
	if step.Kind != Check {
		t.Error("StepAssertHostWorktreeFile is not a check")
	}
	if err := step.Run(c); err == nil || !strings.Contains(err.Error(), "no launch directory") {
		t.Errorf("no launch dir: error = %v, want it named", err)
	}
	c.LaunchDir = filepath.Join(c.ProjectDir(), hostWorktreesDir, "wt", hostWorktreeSubdir)
	if err := os.MkdirAll(c.LaunchDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := step.Run(c); err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no file written: error = %v, want a missing file", err)
	}
	if err := os.WriteFile(filepath.Join(c.LaunchDir, hostWorktreeFile), []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := step.Run(c); err == nil || !strings.Contains(err.Error(), "other") {
		t.Errorf("another content: error = %v, want it named", err)
	}
	if err := os.WriteFile(
		filepath.Join(c.LaunchDir, hostWorktreeFile),
		[]byte(hostWorktreeFileContent),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	if err := step.Run(c); err != nil {
		t.Errorf("the file in the launch dir: %v", err)
	}
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte(hostWorktreeFileContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(c.LaunchDir, hostWorktreeFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(c.LaunchDir, hostWorktreeFile)); err != nil {
		t.Fatal(err)
	}
	if err := step.Run(c); err == nil {
		t.Error("a symlink out of the launch dir: got no error, want the read refused")
	}

	outside := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(outside, hostWorktreeFile),
		[]byte(hostWorktreeFileContent),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(c.LaunchDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, c.LaunchDir); err != nil {
		t.Fatal(err)
	}
	if err := step.Run(c); err == nil {
		t.Error("a launch dir linked out of the project: got no error, want the read refused")
	}
}

// hostWorktreeShellContext is a Context launched from the host worktree's
// subdirectory whose launcher is a fake `shell` expecting the guest-view
// command and printing output.
func hostWorktreeShellContext(t *testing.T, output string) *Context {
	t.Helper()
	c := shellLoginContext(t, opencode2AgentName, hostWorktreeViewCommand)
	script, err := os.ReadFile(c.Binary)
	if err != nil {
		t.Fatal(err)
	}
	script = append(script, []byte("printf '%s\\n' "+shellQuote(output)+"\n")...)
	if err := os.WriteFile(c.Binary, script, 0o700); err != nil {
		t.Fatal(err)
	}
	c.HostWorktree = filepath.Join(c.ProjectDir(), hostWorktreesDir, "wt")
	c.LaunchDir = filepath.Join(c.HostWorktree, hostWorktreeSubdir)
	if err := os.MkdirAll(c.LaunchDir, 0o750); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestStepAssertHostWorktreeSessionChecksTheGuestView(t *testing.T) {
	t.Parallel()
	guestWorktree := "/workspace/" + hostWorktreesDir + "/wt"
	view := func(cwd, top string) string { return "cwd=" + cwd + "\ntop=" + top }
	step := StepAssertHostWorktreeSession()
	if step.Kind != Check {
		t.Error("StepAssertHostWorktreeSession is not a check")
	}

	c := hostWorktreeShellContext(t, view(guestWorktree+"/"+hostWorktreeSubdir, guestWorktree))
	if err := step.Run(c); err != nil {
		t.Errorf("the guest starts in the launch subdirectory and git resolves the worktree: %v", err)
	}
	if len(c.Clients) != 0 || c.Session != nil {
		t.Errorf("the check left its shell client active: %+v", c.Clients)
	}
	for name, output := range map[string]string{
		"the worktree bound at /workspace":   view("/workspace/"+hostWorktreeSubdir, "/workspace"),
		"the launch dir bound at /workspace": view("/workspace", "/workspace"),
		"git not resolving the worktree":     view(guestWorktree+"/"+hostWorktreeSubdir, ""),
	} {
		err := step.Run(hostWorktreeShellContext(t, output))
		if err == nil || !strings.Contains(err.Error(), guestWorktree) {
			t.Errorf("%s: error = %v, want the expected guest worktree named", name, err)
		}
	}
	failing := hostWorktreeShellContext(t, view(guestWorktree+"/"+hostWorktreeSubdir, guestWorktree))
	script, err := os.ReadFile(failing.Binary)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(failing.Binary, append(script, []byte("exit 4\n")...), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := step.Run(failing); err == nil || !strings.Contains(err.Error(), "exit 4") {
		t.Errorf("the right view from a failing shell: error = %v, want the exit named", err)
	}
	if err := step.Run(&Context{TB: t}); err == nil || !strings.Contains(err.Error(), "no host worktree") {
		t.Errorf("no host worktree: error = %v, want it named", err)
	}
}

func TestStepLaunchFromHostWorktreeReportsAnUnusableWorktree(t *testing.T) {
	t.Parallel()
	c := hostWorktreeContext(t)
	c.HostWorktree = filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(c.HostWorktree, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := StepLaunchFromHostWorktree().Run(c)
	if !errors.Is(err, syscall.ENOTDIR) || !strings.Contains(err.Error(), "create the launch subdirectory") {
		t.Errorf("a host worktree that is a file: error = %v, want the subdirectory creation named", err)
	}
	if c.LaunchDir != "" || c.Session != nil {
		t.Errorf("a failed launch set the launch dir %q or started a client", c.LaunchDir)
	}
}

func TestStepAssertHostWorktreeChecksReportTheirPreconditions(t *testing.T) {
	t.Parallel()
	c := hostWorktreeContext(t)
	c.LaunchDir = "relative/launch"
	err := StepAssertHostWorktreeFile(hostWorktreeFile, hostWorktreeFileContent).Run(c)
	if errors.Unwrap(err) == nil || !strings.Contains(err.Error(), "locate the launch directory in the project") {
		t.Errorf("a launch dir not under the project: error = %v, want its location named", err)
	}
	c.HostWorktree = "relative/worktree"
	err = StepAssertHostWorktreeSession().Run(c)
	if errors.Unwrap(err) == nil || !strings.Contains(err.Error(), "locate the host worktree in the project") {
		t.Errorf("a host worktree not under the project: error = %v, want its location named", err)
	}
}

func TestStepAssertHostWorktreeSessionPropagatesARunnerError(t *testing.T) {
	t.Parallel()
	cause := errors.New("shell runner failed")
	c := hostWorktreeContext(t)
	c.HostWorktree = filepath.Join(c.ProjectDir(), hostWorktreesDir, "wt")
	runner := func(*Context, string) (int, *driver.Session, error) { return 0, nil, cause }
	if err := stepAssertHostWorktreeSessionWithRunner(runner).Run(c); !errors.Is(err, cause) {
		t.Errorf("error = %v, want the runner's", err)
	}
}

func TestRemoveHostWorktreeWrapsAMissingProject(t *testing.T) {
	t.Parallel()
	err := removeHostWorktree(filepath.Join(t.TempDir(), "missing"), "wt")
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "open the project") {
		t.Errorf("a missing project: error = %v, want its opening named, wrapping the cause", err)
	}
}

// writeCheckoutConfig replaces the checkout's git config under project.
func writeCheckoutConfig(t *testing.T, project, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(project, ".git", "config"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readCheckoutConfig(t *testing.T, project string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(project, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestDropRelativeWorktreesExtensionKeepsTheRestOfTheConfig(t *testing.T) {
	t.Parallel()
	project := hostWorktreeContext(t).ProjectDir()
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()

	unextended := "# kept as written\n[core]\n  repositoryformatversion = 0\n"
	writeCheckoutConfig(t, project, unextended)
	if err := dropRelativeWorktreesExtension(root); err != nil {
		t.Fatal(err)
	}
	if got := readCheckoutConfig(t, project); got != unextended {
		t.Errorf("a config without the extension was rewritten to %q", got)
	}

	writeCheckoutConfig(t, project,
		"[core]\n\trepositoryformatversion = 1\n[extensions]\n\trelativeworktrees = true\n\tworktreeConfig = true\n")
	if err := dropRelativeWorktreesExtension(root); err != nil {
		t.Fatal(err)
	}
	got := strings.ToLower(readCheckoutConfig(t, project))
	if strings.Contains(got, "relativeworktrees") ||
		!strings.Contains(got, "worktreeconfig = true") ||
		!strings.Contains(got, "repositoryformatversion = 1") {
		t.Errorf("config = %q, want only the relativeWorktrees extension dropped", got)
	}

	writeCheckoutConfig(t, project, "[not a valid config\n")
	if err := dropRelativeWorktreesExtension(
		root,
	); errors.Unwrap(err) == nil ||
		!strings.Contains(err.Error(), "parse") {
		t.Errorf("a malformed config: error = %v, want the parse named", err)
	}
	if err := os.Remove(filepath.Join(project, ".git", "config")); err != nil {
		t.Fatal(err)
	}
	if err := dropRelativeWorktreesExtension(root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing config: error = %v, want it wrapped", err)
	}
}

func TestDropRelativeWorktreesExtensionRefusesAConfigLinkedOutOfTheProject(t *testing.T) {
	t.Parallel()
	project := hostWorktreeContext(t).ProjectDir()
	outside := filepath.Join(t.TempDir(), "config")
	external := "[extensions]\n\trelativeWorktrees = true\n"
	if err := os.WriteFile(outside, []byte(external), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(project, ".git", "config")
	if err := os.Remove(configPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, configPath); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := dropRelativeWorktreesExtension(root); err == nil {
		t.Error("a config linked out of the project: got no error, want it refused")
	}
	if content, _ := os.ReadFile(outside); string(content) != external {
		t.Errorf("the file outside the project became %q", content)
	}
}

func TestDropRelativeWorktreesExtensionWrapsAFailedWrite(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("running as root: file modes do not restrict access")
	}
	project := hostWorktreeContext(t).ProjectDir()
	writeCheckoutConfig(t, project, "[extensions]\n\trelativeWorktrees = true\n")
	if err := os.Chmod(filepath.Join(project, ".git", "config"), 0o400); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	err = dropRelativeWorktreesExtension(root)
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "write the checkout's git config") {
		t.Errorf("a read-only config: error = %v, want the wrapped write failure", err)
	}
}

// runCleanups runs recorded cleanups last-registered first, as testing does.
func runCleanups(tb *recordingTB) {
	for _, cleanup := range slices.Backward(tb.cleanups) {
		cleanup()
	}
}

func readProjectText(t *testing.T, project, name string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(project, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestStepAddHostWorktreeWritesGitsRelativeLayout(t *testing.T) {
	t.Parallel()
	c := hostWorktreeContext(t)
	head := readCheckoutHead(t, c.ProjectDir())
	if err := StepAddHostWorktree().Run(c); err != nil {
		t.Fatal(err)
	}
	project := c.ProjectDir()
	relative, err := filepath.Rel(project, c.HostWorktree)
	name := filepath.Base(relative)
	if err != nil || filepath.Dir(relative) != hostWorktreesDir || !strings.HasPrefix(name, "journey-host-wt-") {
		t.Fatalf("host worktree = %s, want a unique worktree under the project's %s", c.HostWorktree, hostWorktreesDir)
	}
	registration := filepath.Join(".git", "worktrees", name)
	for file, want := range map[string]string{
		filepath.Join(relative, ".git"):          "gitdir: ../../.git/worktrees/" + name + "\n",
		filepath.Join(registration, "commondir"): "../..\n",
		filepath.Join(registration, "gitdir"):    "../../../" + hostWorktreesDir + "/" + name + "/.git\n",
		filepath.Join(registration, "HEAD"):      head + "\n",
	} {
		if got := readProjectText(t, project, file); got != want {
			t.Errorf("%s = %q, want %q", file, got, want)
		}
	}
	if info, err := os.Stat(filepath.Join(project, registration, "refs")); err != nil || !info.IsDir() {
		t.Errorf("the registration has no refs directory (%v)", err)
	}
	if entries, err := os.ReadDir(c.HostWorktree); err != nil || len(entries) != 1 {
		t.Errorf("the worktree holds %v (%v), want only its .git pointer: nothing checked out", entries, err)
	}
	config := strings.ToLower(readCheckoutConfig(t, project))
	if !strings.Contains(config, "relativeworktrees = true") ||
		!strings.Contains(config, "repositoryformatversion = 1") {
		t.Errorf("config = %q, want format 1 with the relativeWorktrees extension", config)
	}
}

func TestStepAddHostWorktreeIsRemovedOnCleanup(t *testing.T) {
	t.Parallel()
	project := hostWorktreeContext(t).ProjectDir()
	journey := &recordingTB{}
	c := &Context{TB: journey, Project: project, LaunchDir: "set by an earlier step"}
	if err := StepAddHostWorktree().Run(c); err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(c.HostWorktree)
	runCleanups(journey)
	if len(journey.fatals) != 0 {
		t.Errorf("the cleanup failed: %q", journey.fatals)
	}
	if c.LaunchDir != "" {
		t.Errorf("a later cleanup would launch from the removed %s", c.LaunchDir)
	}
	for _, leftover := range []string{c.HostWorktree, filepath.Join(project, ".git", "worktrees", name)} {
		if _, err := os.Lstat(leftover); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s outlived the journey (%v)", leftover, err)
		}
	}
	if strings.Contains(strings.ToLower(readCheckoutConfig(t, project)), "relativeworktrees") {
		t.Error("the relativeWorktrees extension outlived the journey")
	}
	if err := ensureGitCheckout(project); err != nil {
		t.Errorf("a later run cannot open the project the journey added a worktree to: %v", err)
	}
}

func TestStepAddHostWorktreeRefusesALinkedWorktreesDirectory(t *testing.T) {
	t.Parallel()
	c := hostWorktreeContext(t)
	c.TB = &recordingTB{}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(c.ProjectDir(), hostWorktreesDir)); err != nil {
		t.Fatal(err)
	}
	if err := StepAddHostWorktree().Run(c); errors.Unwrap(err) == nil ||
		!strings.Contains(err.Error(), "create "+hostWorktreesDir+" in the project") {
		t.Errorf("a %s linked out of the project: error = %v, want it refused", hostWorktreesDir, err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("the add wrote outside the project: %v", entries)
	}
	if c.HostWorktree != "" {
		t.Errorf("a failed add set the host worktree %q", c.HostWorktree)
	}
}

func TestCreateProjectFileNeverWritesThroughAPlantedLink(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	outside := filepath.Join(t.TempDir(), "target")
	if err := os.Symlink(outside, filepath.Join(directory, "link")); err != nil {
		t.Fatal(err)
	}
	err := createProjectFile(mustOpenRoot(t, directory), "link", "x")
	if !errors.Is(err, os.ErrExist) || !strings.Contains(err.Error(), "create link in the project") {
		t.Errorf("a planted link: error = %v, want the create refused", err)
	}
	if _, err := os.Lstat(outside); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the create wrote through the link (%v)", err)
	}
}

func mustOpenRoot(t *testing.T, directory string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func TestStepAddHostWorktreeCleanupStaysInTheProject(t *testing.T) {
	t.Parallel()
	project := hostWorktreeContext(t).ProjectDir()
	outside := t.TempDir()
	journey := &recordingTB{}
	c := &Context{TB: journey, Project: project}
	if err := StepAddHostWorktree().Run(c); err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(c.HostWorktree)
	if err := os.MkdirAll(filepath.Join(outside, name), 0o750); err != nil {
		t.Fatal(err)
	}
	worktrees := filepath.Join(project, hostWorktreesDir)
	if err := os.RemoveAll(worktrees); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, worktrees); err != nil {
		t.Fatal(err)
	}
	runCleanups(journey)
	if _, err := os.Stat(filepath.Join(outside, name)); err != nil {
		t.Errorf("the cleanup followed a symlinked %s out of the project: %v", hostWorktreesDir, err)
	}
	if len(journey.fatals) == 0 {
		t.Error("a cleanup refused by a symlink left the journey passing")
	}
}

func TestStepAddHostWorktreeReportsAnUnusableCheckout(t *testing.T) {
	t.Parallel()
	for name, unusable := range map[string]struct {
		prepare func(t *testing.T, project string)
		cause   error
		named   string
	}{
		"a missing project": {cause: os.ErrNotExist, named: "open the project", prepare: func(t *testing.T, project string) {
			if err := os.RemoveAll(project); err != nil {
				t.Fatal(err)
			}
		}},
		"a gitfile": {named: "open the project as a git checkout", prepare: func(t *testing.T, project string) {
			if err := os.RemoveAll(filepath.Join(project, ".git")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(project, ".git"), []byte("gitdir: /elsewhere\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		"a checkout without commits": {
			cause: plumbing.ErrReferenceNotFound, named: "resolve the checkout's HEAD",
			prepare: func(t *testing.T, project string) {
				if err := os.RemoveAll(filepath.Join(project, ".git")); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(project, "README"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			project := filepath.Join(t.TempDir(), "project")
			if err := os.Mkdir(project, 0o750); err != nil {
				t.Fatal(err)
			}
			unusable.prepare(t, project)
			journey := &recordingTB{}
			c := &Context{TB: journey, Project: project}
			err := StepAddHostWorktree().Run(c)
			if errors.Unwrap(err) == nil || !strings.Contains(err.Error(), unusable.named) ||
				(unusable.cause != nil && !errors.Is(err, unusable.cause)) {
				t.Errorf("error = %v, want %q naming the cause %v", err, unusable.named, unusable.cause)
			}
			if c.HostWorktree != "" || len(journey.cleanups) != 0 {
				t.Errorf("a failed add set the host worktree %q or registered a cleanup", c.HostWorktree)
			}
		})
	}
}

func TestStepAddHostWorktreeRemovesAPartialAdd(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("running as root: file modes do not restrict access")
	}
	c := hostWorktreeContext(t)
	journey := &recordingTB{}
	c.TB = journey
	configPath := filepath.Join(c.ProjectDir(), ".git", "config")
	if err := os.Chmod(configPath, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := StepAddHostWorktree().Run(c); !errors.Is(err, os.ErrPermission) ||
		!strings.Contains(err.Error(), "write the checkout's git config") {
		t.Errorf("a read-only config: error = %v, want the wrapped write failure", err)
	}
	if err := os.Chmod(configPath, 0o600); err != nil {
		t.Fatal(err)
	}
	runCleanups(journey)
	if entries, err := os.ReadDir(filepath.Join(c.ProjectDir(), hostWorktreesDir)); err != nil || len(entries) != 0 {
		t.Errorf("the partial add left %v (%v)", entries, err)
	}
}

func TestStepAddHostWorktreeCleanupFailsTheJourneyOnAMissingProject(t *testing.T) {
	t.Parallel()
	project := hostWorktreeContext(t).ProjectDir()
	journey := &recordingTB{}
	if err := StepAddHostWorktree().Run(&Context{TB: journey, Project: project}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(project); err != nil {
		t.Fatal(err)
	}
	runCleanups(journey)
	if fatals := strings.Join(
		journey.fatals,
		"\n",
	); !strings.Contains(
		fatals,
		"remove the host worktree: open the project",
	) {
		t.Errorf("cleanup fatals = %q, want the failed removal to fail the journey", fatals)
	}
}

// readCheckoutHead resolves the commit the checkout's HEAD names.
func readCheckoutHead(t *testing.T, project string) string {
	t.Helper()
	repository, err := git.PlainOpen(project)
	if err != nil {
		t.Fatal(err)
	}
	head, err := repository.Head()
	if err != nil {
		t.Fatal(err)
	}
	return head.Hash().String()
}

func TestAddHostWorktreeRefusesAnExistingRegistration(t *testing.T) {
	t.Parallel()
	c := hostWorktreeContext(t)
	c.TB = &recordingTB{}
	registration := filepath.Join(".git", "worktrees", "wt")
	if err := os.MkdirAll(filepath.Join(c.ProjectDir(), registration), 0o750); err != nil {
		t.Fatal(err)
	}
	err := addHostWorktree(c, c.ProjectDir(), "wt")
	if !errors.Is(err, os.ErrExist) || !strings.Contains(err.Error(), "create "+registration+" in the project") {
		t.Errorf("an existing registration: error = %v, want the create refused", err)
	}
}
