package journeys

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// guestWorkspace is where the project is bound inside the VM.
const guestWorkspace = "/workspace"

const projectFixtureReadLimit = 1 << 20

// experimentalNoticeMarker is the part of the launcher's experimental-harness
// notice a journey looks for.
const experimentalNoticeMarker = "is experimental"

// reconfigPromptMarker is the part every launcher reconfig prompt prints
// ("Applying requires rebuilding the VM…" / "…restarting the server…").
const reconfigPromptMarker = "Applying requires"

// journeyEnvMarker is the variable StepConfigureLauncherEnv always writes, so
// the env file exists (and the launcher counts the home as configured) for a
// harness whose adapter needs no variables.
const journeyEnvMarker = "AGENTS_SANDBOX_JOURNEY"

// StepConfigureLauncherEnv configures the launcher with the adapter's stub
// settings: the env file with Stub.Env (always written, with a marker), and the
// agent-config snippets: the startup smoke's (driver.Spec.Seeds) with the
// adapter's Stub.Snippets on top. The home then counts as configured,
// so the launcher skips the first-run menu, and a harness configured through
// its environment or merged config reaches the stub.
func StepConfigureLauncherEnv() Step {
	return Step{Name: "the launcher is configured with the harness's stub settings", Run: func(c *Context) error {
		if c.Stub == nil {
			return errors.New("no stub provider on the context; seed it first")
		}
		vars := map[string]string{journeyEnvMarker: "1"}
		if c.Harness.Stub.Env != nil {
			maps.Copy(vars, c.Harness.Stub.Env(c.Stub.Addr()))
		}
		if stubCA(c) != nil {
			vars[stubCAEnv] = stubCAGuestPath
		}
		if len(c.Stub.CAPEM()) != 0 {
			vars[stubCAEnv] = secretCombinedCAGuestPath
		}
		if err := driver.SeedLauncherEnv(c.Home, vars); err != nil {
			return err
		}
		snippets := driver.Seeds{AgentSnippets: c.Spec.Seeds.AgentSnippets}
		if c.Harness.Stub.Snippets != nil {
			snippets = snippets.Merge(driver.Seeds{AgentSnippets: c.Harness.Stub.Snippets(c.Stub.Addr())})
		}
		if len(snippets.AgentSnippets) == 0 {
			return nil
		}
		profile, ok := agent.Lookup(c.Agent)
		if !ok {
			return fmt.Errorf("unknown agent %q", c.Agent)
		}
		return driver.SeedAgentSnippets(c.Home, profile.ConfigDirName(), snippets.AgentSnippets)
	}}
}

// StepConfigureLauncher writes the launcher env file with only the journey
// marker, so the home counts as configured and the launcher skips the
// first-run menu, for a journey that needs no stub.
func StepConfigureLauncher() Step {
	return Step{Name: "the launcher is configured", Run: func(c *Context) error {
		return driver.SeedLauncherEnv(c.Home, map[string]string{journeyEnvMarker: "1"})
	}}
}

// StepScriptWriteFile makes the stub answer the next turn with the harness's
// tool call that writes content to name in the project, through the adapter's
// WriteFileCall. It removes any previous fixture first, so a reused project
// cannot satisfy the file assertion without a new tool write.
func StepScriptWriteFile(name, content string) Step {
	return Step{Name: "the stub answers the next turn by writing " + strconv.Quote(name), Run: func(c *Context) error {
		if c.Stub == nil {
			return errors.New("no stub provider on the context; seed it first")
		}
		if c.Harness.Drive.WriteFileCall == nil {
			return fmt.Errorf("the %s adapter declares no WriteFileCall", c.Agent)
		}
		if err := clearProjectFixture(c.Root, c.ProjectDir(), name); err != nil {
			return err
		}
		c.Stub.ScriptToolCall(c.Harness.Drive.WriteFileCall(path.Join(guestWorkspace, name), content))
		return nil
	}}
}

// StepScriptShellCommand makes the stub answer the next turn with the
// harness's tool call that runs command, through the adapter's ShellCall.
func StepScriptShellCommand(command string) Step {
	name := "the stub answers the next turn by running " + strconv.Quote(command)
	return Step{Name: name, Run: func(c *Context) error {
		if c.Stub == nil {
			return errors.New("no stub provider on the context; seed it first")
		}
		if c.Harness.Drive.ShellCall == nil {
			return fmt.Errorf("the %s adapter declares no ShellCall", c.Agent)
		}
		c.Stub.ScriptToolCall(c.Harness.Drive.ShellCall(command))
		return nil
	}}
}

// StepAssertSentToModel waits until a turn's request held text, described by
// what.
func StepAssertSentToModel(what, text string) Step {
	return AsCheck(Step{Name: "the model receives " + what, Run: func(c *Context) error {
		return assertSentToModel(c, text, c.scaled(stubTurnTimeout))
	}})
}

func stepAssertSentToModel(what, text string, budget time.Duration) Step {
	return AsCheck(Step{Name: "the model receives " + what, Run: func(c *Context) error {
		return assertSentToModel(c, text, budget)
	}})
}

func assertSentToModel(c *Context, text string, budget time.Duration) error {
	if c.Stub == nil {
		return errors.New("no stub provider on the context; seed it first")
	}
	return pollUntil(budget, stubPollInterval, func() (bool, error) {
		return c.Stub.SentToModel(text), nil
	}, func() error {
		return fmt.Errorf("no turn held %q within %s", text, budget)
	})
}

// StepAssertNoProjectFile asserts the project does not hold name.
func StepAssertNoProjectFile(name string) Step {
	return AsCheck(Step{Name: "the project holds no " + strconv.Quote(name), Run: func(c *Context) error {
		_, err := os.Stat(filepath.Join(c.ProjectDir(), name))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%s exists in the project (stat: %w)", name, err)
	}})
}

// StepAssertShown waits until the active client's screen held text, described by
// what.
func StepAssertShown(what, text string) Step {
	return AsCheck(Step{Name: what, Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err := ses.WaitForMarker(text, c.scaled(stubTurnTimeout)); err != nil {
			return fmt.Errorf("%q was not shown: %w\n%s", text, err, ses.OutputTail())
		}
		return nil
	}})
}

// StepClearProjectFixture removes a previous run's fixture from the journey's
// project, so a reused project cannot satisfy a later file assertion on its own.
func StepClearProjectFixture(name string) Step {
	return Step{Name: "the project holds no " + name + " left by a previous run", Run: func(c *Context) error {
		return clearProjectFixture(c.Root, c.ProjectDir(), name)
	}}
}

func openJourneyProjectRoot(suiteRoot, project string) (*os.Root, error) {
	root, err := os.OpenRoot(suiteRoot)
	if err != nil {
		return nil, fmt.Errorf("open suite root: %w", err)
	}
	projectPath, err := filepath.Rel(suiteRoot, project)
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("relate journey project %s to suite root: %w", project, err)
	}
	if !filepath.IsLocal(projectPath) {
		_ = root.Close()
		return nil, fmt.Errorf("journey project %s is outside suite root %s", project, suiteRoot)
	}
	if projectPath != "." {
		current := "."
		for component := range strings.SplitSeq(projectPath, string(filepath.Separator)) {
			current = filepath.Join(current, component)
			info, inspectErr := root.Lstat(current)
			if inspectErr != nil {
				_ = root.Close()
				return nil, fmt.Errorf("inspect journey project path %s: %w", current, inspectErr)
			}
			if !info.IsDir() {
				_ = root.Close()
				return nil, fmt.Errorf("journey project path %s is not a real directory", current)
			}
		}
	}
	projectRoot, err := root.OpenRoot(projectPath)
	_ = root.Close()
	if err != nil {
		return nil, fmt.Errorf("open journey project: %w", err)
	}
	return projectRoot, nil
}

func clearProjectFixture(suiteRoot, project, name string) error {
	root, err := openJourneyProjectRoot(suiteRoot, project)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err = root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clear the previous project fixture %q: %w", name, err)
	}
	return nil
}

func writeProjectFixture(suiteRoot, project, name string, content []byte) error {
	root, err := openJourneyProjectRoot(suiteRoot, project)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if removeErr := root.Remove(name); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return fmt.Errorf("remove previous project fixture %q: %w", name, removeErr)
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create project fixture %q: %w", name, err)
	}
	_, writeErr := file.Write(content)
	// gomutants:disable-next-line BRANCH_IF reason="writing and closing a freshly created regular file fails only on a failing disk"
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return fmt.Errorf("write project fixture %q: %w", name, err)
	}
	return nil
}

func readProjectFixture(suiteRoot, project, name string, sizeLimit int64) ([]byte, fs.FileInfo, error) {
	if !filepath.IsLocal(name) {
		return nil, nil, fmt.Errorf("project fixture path %q is not local", name)
	}
	root, err := openJourneyProjectRoot(suiteRoot, project)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("project fixture %q is not a regular file: %w", name, fs.ErrInvalid)
	}
	// O_NONBLOCK keeps a FIFO swapped in after the Lstat from blocking the open.
	// gomutants:disable-next-line INVERT_BITWISE,INTEGER_INCREMENT reason="the Lstat above already refuses a FIFO, and the mode is unused without O_CREATE"
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open project fixture %q: %w", name, err)
	}
	defer func() { _ = file.Close() }()
	info, err = file.Stat()
	// gomutants:disable-next-line BRANCH_IF reason="fstat of an open descriptor does not fail"
	if err != nil {
		return nil, nil, fmt.Errorf("stat project fixture %q: %w", name, err)
	}
	// gomutants:disable-next-line BRANCH_IF reason="only an entry swapped after the Lstat above reaches this check"
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("project fixture %q is not a regular file: %w", name, fs.ErrInvalid)
	}
	// gomutants:disable-next-line INTEGER_INCREMENT reason="reading any byte past the limit refuses the fixture alike"
	content, err := io.ReadAll(io.LimitReader(file, sizeLimit+1))
	// gomutants:disable-next-line BRANCH_IF reason="reading an open regular file fails only on a failing disk"
	if err != nil {
		return nil, nil, fmt.Errorf("read project fixture %q: %w", name, err)
	}
	if int64(len(content)) > sizeLimit {
		return nil, nil, fmt.Errorf(
			"project fixture %q exceeds the %d-byte read limit: %w",
			name,
			sizeLimit,
			fs.ErrInvalid,
		)
	}
	return content, info, nil
}

// StepAssertProjectFile waits until the harness wrote name in the project on
// the host with content (trailing whitespace ignored), owned by the host user.
func StepAssertProjectFile(name, content string) Step {
	return AsCheck(Step{
		Name: strconv.Quote(name) + " is in the project on the host, owned by the host user",
		Run: func(c *Context) error {
			return assertProjectFile(c, name, content, c.scaled(stubTurnTimeout))
		},
	})
}

func stepAssertProjectFile(name, content string, budget time.Duration) Step {
	return AsCheck(Step{
		Name: strconv.Quote(name) + " is in the project on the host, owned by the host user",
		Run: func(c *Context) error {
			return assertProjectFile(c, name, content, budget)
		},
	})
}

func assertProjectFile(c *Context, name, content string, budget time.Duration) error {
	return pollUntil(budget, stubPollInterval, func() (bool, error) {
		return projectFileProblem(c.Root, c.ProjectDir(), name, content) == nil, nil
	}, func() error {
		return fmt.Errorf("within %s: %w", budget, projectFileProblem(c.Root, c.ProjectDir(), name, content))
	})
}

// projectFileProblem reports why name does not hold content (trailing
// whitespace ignored) in the project and owned by the current user.
func projectFileProblem(suiteRoot, project, name, content string) error {
	filePath := filepath.Join(project, name)
	data, info, err := readProjectFixture(suiteRoot, project, name, projectFixtureReadLimit)
	if err != nil {
		return fmt.Errorf("%s is not readable on the host: %w", filePath, err)
	}
	if got := strings.TrimRight(string(data), " \t\r\n"); got != content {
		return fmt.Errorf("%s holds %q, want %q", filePath, got, content)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s has no owner information", filePath)
	}
	//testenv:allow the host user owning the file is the assertion
	if uid := os.Getuid(); int(stat.Uid) != uid {
		return fmt.Errorf("%s is owned by uid %d, want the host user %d", filePath, stat.Uid, uid)
	}
	return nil
}

// StepAssertExperimentalNotice checks the launcher printed the experimental
// notice exactly when the harness's profile is experimental.
func StepAssertExperimentalNotice() Step {
	return AsCheck(Step{Name: "the experimental notice matches the harness's profile", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		return experimentalNoticeProblem(c.Agent, driver.StripANSI(ses.Output()))
	}})
}

// experimentalNoticeProblem reports a notice that output shows for a stable
// agent or lacks for an experimental one, or nil.
func experimentalNoticeProblem(agentName, output string) error {
	profile, ok := agent.Lookup(agentName)
	if !ok {
		return fmt.Errorf("unknown agent %q", agentName)
	}
	shown := strings.Contains(output, agentName+" "+experimentalNoticeMarker)
	switch {
	case profile.Experimental() && !shown:
		return fmt.Errorf("%s is experimental but the launcher printed no notice", agentName)
	case !profile.Experimental() && shown:
		return fmt.Errorf("%s is not experimental but the launcher printed the notice", agentName)
	}
	return nil
}

// StepAttachClient starts another client of the same project while the active
// one keeps running, and makes it the active client.
func StepAttachClient() Step {
	return Step{Name: "another client runs `agents-sandbox run` on the same project", Run: func(c *Context) error {
		if len(c.Clients) == 0 {
			return errors.New("no first client to attach next to")
		}
		launchClient(c, []string{runCommand}, nil)
		return nil
	}}
}

// StepUseClient makes the journey's number-th client (1-based) the active one.
func StepUseClient(number int) Step {
	return Step{Name: "the user switches to client " + strconv.Itoa(number), Run: func(c *Context) error {
		if number < 1 || number > len(c.Clients) {
			return fmt.Errorf("client %d does not exist; the journey started %d", number, len(c.Clients))
		}
		c.Session = c.Clients[number-1]
		return nil
	}}
}

// StepAssertNoReconfigPrompt checks the active client was not asked to rebuild
// the VM or restart the server. A reconfig prompt blocks before the TUI, so in a
// journey the readiness step before this check fails first; its failure report
// carries the harness output with the prompt.
func StepAssertNoReconfigPrompt() Step {
	return AsCheck(Step{Name: "no reconfig prompt appears", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		return reconfigPromptProblem(driver.MarkerText(string(ses.Output())))
	}})
}

// reconfigPromptProblem reports a reconfig prompt in output, or nil.
func reconfigPromptProblem(output string) error {
	if strings.Contains(driver.MarkerText(output), driver.MarkerText(reconfigPromptMarker)) {
		return errors.New("the launcher asked to apply a reconfig")
	}
	return nil
}

// vmStartedMarker is what the launcher prints when it boots a stopped project
// VM again.
const vmStartedMarker = "started existing project VM"

// vmStopTimeout bounds `agents-sandbox stop`; it is a ceiling, not the
// expected wait.
const vmStopTimeout = 2 * time.Minute

// StepStopVM stops the journey's project VM with `agents-sandbox stop`, so the
// next run boots it again and only state the home volume kept survives.
func StepStopVM() Step {
	return Step{Name: "the user stops the project VM", Run: func(c *Context) error {
		ctx, cancel := context.WithTimeout(
			context.Background(),
			c.scaled(vmStopTimeout),
		)
		defer cancel()
		stop := exec.CommandContext(ctx, c.Binary, "stop", "--agent", c.Agent)
		stop.Dir = c.ProjectDir()
		//testenv:allow the journey launcher runs under the host environment it isolates from
		stop.Env = driver.IsolatedEnv(c.Root, c.Home, os.Environ())
		if out, err := stop.CombinedOutput(); err != nil {
			return fmt.Errorf("agents-sandbox stop: %w\n%s", err, out)
		}
		return nil
	}}
}

// StepAssertVMRestarted checks the active client's launcher booted the stopped
// project VM again rather than attaching to a running one.
func StepAssertVMRestarted() Step {
	return AsCheck(Step{Name: "the launcher boots the stopped VM again", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		return vmRestartProblem(driver.StripANSI(ses.Output()))
	}})
}

// vmRestartProblem reports output that does not show the VM booting again.
func vmRestartProblem(output string) error {
	if !strings.Contains(output, vmStartedMarker) {
		return errors.New("the launcher did not boot the stopped VM; it attached to a running one or created a new one")
	}
	return nil
}

// StepRelaunchWithResume starts the harness again with its resume arguments
// (the adapter's ResumeArgs) as the active client.
func StepRelaunchWithResume() Step {
	return Step{Name: "the user runs the harness again, resuming the last session", Run: func(c *Context) error {
		if len(c.Harness.Drive.ResumeArgs) == 0 {
			return fmt.Errorf("the %s adapter declares no ResumeArgs", c.Agent)
		}
		launchClient(c, []string{runCommand}, c.Harness.Drive.ResumeArgs)
		return nil
	}}
}

// StepAssertSessionRestored checks the active client shows prompt, a message of
// the resumed session. It matches the client's whole output, which holds only
// because the relaunched client's pty is fresh and a harness's start screen
// does not list earlier prompts.
func StepAssertSessionRestored(prompt string) Step {
	return AsCheck(Step{Name: "the resumed session shows " + strconv.Quote(prompt), Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		return ses.WaitForMarker(prompt, c.scaled(stubTurnTimeout))
	}})
}
