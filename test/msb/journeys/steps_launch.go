package journeys

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/runoptions"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// StepOwnProject moves the journey onto a project of its own, named
// <agent>-<label>, and builds the agent's runner image there: the journey then
// gets its own project slug, VM, and home volume instead of the agent's shared
// project, so a VM another journey left running cannot leak into it.
func StepOwnProject(label string) Step {
	return stepOwnProject(label, false)
}

// StepOwnProjectForProviderConfig is StepOwnProject for a harness whose
// journey writes its provider config into the home volume
// (LearnFacts.ProviderConfigInVM), and does nothing for any other. A later
// journey on the shared volume would otherwise inherit it: the launcher removes
// only the keys it wrote itself, and codex refuses the provider that is left.
func StepOwnProjectForProviderConfig(label string) Step {
	return Step{
		Name:                     "a harness that writes its provider config gets a project of its own (" + label + ")",
		projectLabel:             label,
		projectForProviderConfig: true,
		Run: func(c *Context) error {
			learn, err := learnFacts(c)
			// gomutants:disable-next-line EXPRESSION_REMOVE reason="without facts learn is the zero value, which takes this branch and returns err either way"
			if err != nil || !learn.ProviderConfigInVM {
				return err
			}
			return StepOwnProject(label).Run(c)
		},
	}
}

// StepOwnDockerProject moves the journey onto its own project and builds its
// runner image with the in-VM Docker engine enabled.
func StepOwnDockerProject(label string) Step {
	return stepOwnProject(label, true)
}

func stepOwnProject(label string, docker bool) Step {
	name := "the journey runs on a project of its own (" + label + ")"
	if docker {
		name = "the journey runs on a Docker-enabled project of its own (" + label + ")"
	}
	return Step{Name: name, projectLabel: label, Run: func(c *Context) error {
		project := driver.ProjectDir(c.Root, c.Agent+"-"+label)
		tag, err := c.buildProjectImage(project, docker)
		if !c.RootReused && tag != "" {
			c.TB.Cleanup(func() { driver.CleanupRunnerImageTags(c.TB, c.Root, []string{tag}) })
		}
		if err != nil {
			return err
		}
		c.Project = project
		return nil
	}}
}

// buildProjectImage builds the runner image for project, applying the journey's
// custom project Dockerfile fixture when one is set.
func (c *Context) buildProjectImage(project string, docker bool) (string, error) {
	if len(c.ProjectDockerfile) > 0 {
		return driver.BuildProjectImageWithDockerfile(
			c.Root, c.Binary, project, c.Agent, docker, c.ProjectDockerfile,
		)
	}
	return driver.BuildProjectImage(c.Root, c.Binary, project, c.Agent, docker)
}

// StepSelectOwnProject selects an isolated project without building its image.
func StepSelectOwnProject(label string) Step {
	return Step{
		Name:         "the journey selects its own project (" + label + ")",
		projectLabel: label,
		Run: func(c *Context) error {
			project := driver.ProjectDir(c.Root, c.Agent+"-"+label)
			// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the exact project-directory mode is not a journey contract; it only needs to be writable by the test process"
			if err := os.MkdirAll(project, 0o750); err != nil {
				return fmt.Errorf("create project dir %s: %w", project, err)
			}
			c.Project = project
			return nil
		},
	}
}

// StepPrebuildOwnProjectImage builds the runner image for the selected project.
func StepPrebuildOwnProjectImage() Step {
	return Step{Name: "the selected project's runner image is prebuilt", Run: func(c *Context) error {
		projectDir := c.ProjectDir()
		if !c.RootReused {
			runnerImageTag, err := driver.RunnerImageTagForProject(projectDir, c.Agent)
			if err != nil {
				return fmt.Errorf("resolve runner image cleanup tag for %s: %w", projectDir, err)
			}
			c.TB.Cleanup(func() { driver.CleanupRunnerImageTags(c.TB, c.Root, []string{runnerImageTag}) })
		}
		_, err := c.buildProjectImage(projectDir, false)
		return err
	}}
}

// StepFreshHome prepares a journey's isolated HOME, so it starts with no host
// config and no managed layer: no first-run decision exists and the menu is
// offered.
func StepFreshHome() Step {
	return Step{Name: "a fresh isolated home", Run: func(c *Context) error {
		return driver.PrepareHome(c.Home)
	}}
}

// StepSeedHostConfig writes home-relative agent config under the journey's
// isolated HOME, the way an agent's own host config would be present: the
// first-run decision sees host setup and offers "Learn from my host setup".
//
// build derives the files from the journey context at run time, so a host config
// that depends on an earlier step can be rendered then: UC4's provider baseURL
// points at the stub's runtime address, which only StepSeedStub knows. A later
// journey needing the same shape (Task 17's attribution journey) reuses it.
func StepSeedHostConfig(build func(*Context) (map[string]string, error)) Step {
	return Step{Name: "the host holds the harness's own config", Run: func(c *Context) error {
		files, err := build(c)
		if err != nil {
			return err
		}
		return driver.SeedHomeFiles(c.Home, files)
	}}
}

// stepSeedStubName is StepSeedStub's step name, also the marker a guard test
// uses to check a learn journey enables the gate after this step writes the
// launcher config.
const stepSeedStubName = "the stub provider is provisioned into the VM"

// StepSeedStub starts the journey's host-side stub provider, storing it on the
// context, and seeds the VM home: the startup smoke's `home:` manifest for the
// harness (driver.Spec.Seeds.HomeManifest) with the adapter's stub files added.
// The smoke's host files are not seeded: the first-run menu reads host files as
// host setup, and a journey's host setup is its own (StepSeedHostConfig). The
// smoke's agent snippets wait for StepConfigureLauncherEnv: a snippet is a
// managed layer, and a fresh-home journey must still get the first-run menu.
// The listener is closed by StartStubProvider's tb.Cleanup.
func StepSeedStub() Step {
	return stepSeedStub(stepSeedStubName, StartStubProvider)
}

// stepSeedProxiedStubName is StepSeedProxiedStub's step name, which the learn-gate
// guard test reads like stepSeedStubName.
const stepSeedProxiedStubName = "the stub provider is provisioned into the VM on a route through the learn proxy"

// StepSeedProxiedStub is StepSeedStub with a stub the VM reaches through the learn
// observation proxy, for a journey about what the proxy observes. The journey's
// network must be hostNetwork.
func StepSeedProxiedStub() Step {
	return stepSeedStub(stepSeedProxiedStubName, StartProxiedStubProvider)
}

func stepSeedStub(name string, start func(driver.TB) (StubProvider, error)) Step {
	return Step{Name: name, Run: func(c *Context) error {
		provider, err := start(c.TB)
		if err != nil {
			return err
		}
		c.Stub = provider
		if err := stubSeeds(c).Apply(c.Home, ""); err != nil {
			return fmt.Errorf("seed the home: %w", err)
		}
		return nil
	}}
}

// stepEnableLearnModeName is StepEnableLearnMode's step name, the marker a guard
// test uses to check every learn journey enables the gate.
const stepEnableLearnModeName = "the experimental learn gate is on"

// StepEnableLearnMode turns the experimental.learn-mode gate on in the journey's
// isolated launcher config, so the journey's own learn surfaces — the first-run
// menu, a `run --learn`, a `config learn` replay — are not refused. The gate is
// off by default in production; a learn journey must enable it. It must follow
// StepSeedStub, which writes the launcher config it merges into.
func StepEnableLearnMode() Step {
	return Step{Name: stepEnableLearnModeName, Run: func(c *Context) error {
		return driver.EnableLearnMode(c.Home)
	}}
}

// stubSeeds are the home seeds StepSeedStub provisions for the started stub:
// the harness's startup seeds, its adapter's stub files, and the stub's test CA
// when it serves TLS. A later step overlays its own files on them.
func stubSeeds(c *Context) driver.Seeds {
	seeds := driver.Seeds{HomeManifest: c.Spec.Seeds.HomeManifest}
	if c.Harness.Stub.HomeFiles != nil {
		seeds = seeds.Merge(driver.Seeds{HomeManifest: c.Harness.Stub.HomeFiles(c.Stub.Addr())})
	}
	if c.OAuth != nil && c.Harness.MCP != nil && c.Harness.MCP.HomeFiles != nil {
		seeds = seeds.Merge(
			driver.Seeds{
				HomeManifest: c.Harness.MCP.HomeFiles(stubMCPServerName, c.OAuth.MCPURL(), c.OAuthCallbackPort),
			},
		)
	}
	if ca := stubCA(c); ca != nil {
		seeds = seeds.Merge(driver.Seeds{HomeManifest: map[string]string{stubCAHomePath: string(ca)}})
	}
	return seeds
}

// StepLaunch starts the built launcher under the journey's isolated environment
// and stores the session on the context. args are the launcher's subcommand and
// flags (`run`, `--learn`, …); the step appends the journey's agent, its network
// profile, the smoke memory cap, and --no-rebuild so the run reuses the image
// the suite prebuilt. It deliberately does not pass --yes: a journey drives the
// interactive first-run and exit prompts.
func StepLaunch(args ...string) Step {
	return Step{Name: "the user runs `agents-sandbox " + strings.Join(args, " ") + "`", Run: func(c *Context) error {
		launchClient(c, args, nil)
		return nil
	}}
}

// launchClient starts the launcher with launchArgv's arguments, makes the
// session the active client, and adds it to the journey's clients.
func launchClient(c *Context, launcherArgs, agentArgs []string) {
	directory, environment, arguments := launcherInvocation(c, launcherArgs, agentArgs)
	c.Session = driver.MustLaunch(c.TB, directory, environment, arguments...)
	c.Clients = append(c.Clients, c.Session)
}

func launcherInvocation(c *Context, launcherArgs, agentArgs []string) (string, []string, []string) {
	arguments := launchArgv(c, launcherArgs, agentArgs)
	//testenv:allow the journey launcher runs under the host environment it isolates from
	environment := driver.IsolatedEnv(c.Root, c.Home, os.Environ())
	environment = withHostEnv(c, environment)
	if c.Browser != nil {
		environment = c.Browser.FirstOnPath(environment)
	}
	if c.Notifier != nil {
		environment = c.Notifier.FirstOnPath(environment)
	}
	return c.LaunchDirectory(), environment, arguments
}

// runCommand is the launcher command that starts the agent.
const runCommand = "run"

// launchArgv is the launcher invocation: launcherArgs, the journey's agent,
// network, memory, and CPU flags, and after `--` the agent arguments. For a
// `run` these are the adapter's LaunchArgs followed by agentArgs; another
// command does not start the agent, so it gets only agentArgs.
func launchArgv(c *Context, launcherArgs, agentArgs []string) []string {
	argv := make([]string, 0, len(launcherArgs)+len(agentArgs)+10)
	argv = append(argv, c.Binary)
	argv = append(argv, launcherArgs...)
	argv = append(argv, "--agent", c.Agent)
	argv = append(argv, "--network", c.Spec.NetworkOrDefault())
	argv = append(argv, "--memory", driver.SmokeMemorySpec(), "--no-rebuild")
	argv = driver.WithVMCPUs(argv, driver.SmokeVMCPUs())
	if len(launcherArgs) > 0 && launcherArgs[0] == runCommand {
		agentArgs = append(append([]string(nil), c.Harness.Drive.LaunchArgs...), agentArgs...)
	}
	if len(agentArgs) > 0 {
		argv = append(append(argv, "--"), agentArgs...)
	}
	return argv
}

// StepWaitReady blocks until the harness reaches its TUI, using the harness
// table's readiness signal.
func StepWaitReady() Step {
	return Step{Name: "the harness TUI comes up", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		return driver.WaitReady(ses, c.Spec)
	}}
}

// setupScreenSettle is how long StepExitHarnessSetup lets the output settle
// after the readiness marker showed first, in case the setup screen is painted
// just after the editor behind it.
const setupScreenSettle = time.Second

// StepExitHarnessSetup leaves the harness's own first-start setup screen
// (Driving.Setup), as a user on a fresh install would. It waits for that screen
// or the harness's readiness marker; when the readiness marker shows first, it
// lets the output settle and leaves the setup only if the screen came up after
// all, so it does nothing for a harness that skips its setup (the seeded host
// config turns it off) or declares none. After the exit keys it waits for the
// readiness marker in the output written since, so a status line painted
// behind the setup screen does not count.
func StepExitHarnessSetup() Step {
	return Step{Name: "the user leaves the harness's own setup, if it shows one", Run: func(c *Context) error {
		setup := c.Harness.Drive.Setup
		if setup == nil {
			return nil
		}
		ses, err := session(c)
		if err != nil {
			return err
		}
		timeout := c.scaled(c.Spec.ReadyTimeout())
		first, err := waitForFirstMarker(ses, []string{setup.Marker, c.Spec.ReadyMarker}, 0, timeout)
		if err != nil {
			return err
		}
		if first != 0 {
			//testenv:allow letting a setup screen painted after the editor show up
			time.Sleep(setupScreenSettle)
			if firstShownMarker(string(ses.Output()), []string{setup.Marker}) < 0 {
				return nil
			}
		}
		sent := len(ses.Output())
		if err = ses.Write(setup.ExitKeys); err != nil {
			return err
		}
		_, err = waitForFirstMarker(ses, []string{c.Spec.ReadyMarker}, sent, timeout)
		return err
	}}
}

// waitForFirstMarker waits until the session's output from offset on shows one
// of markers and returns the index of the first one listed that it shows.
func waitForFirstMarker(ses *driver.Session, markers []string, offset int, timeout time.Duration) (int, error) {
	index := -1
	err := pollUntil(timeout, stubPollInterval, func() (bool, error) {
		if index = firstShownMarker(string(ses.Output()[offset:]), markers); index >= 0 {
			return true, nil
		}
		if ses.HasExited() {
			// The reap can land before the read loop has taken the output
			// written just before the exit; drain it first, so a marker the
			// launcher printed in its last output is still found.
			ses.DrainOutput(outputDrainGrace)
			if index = firstShownMarker(string(ses.Output()[offset:]), markers); index >= 0 {
				// gomutants:disable-next-line RETURN_FALSE reason="the next poll finds the drained output through the check above"
				return true, nil
			}
			return false, fmt.Errorf("the session exited before any of %q appeared (%s); output: %s",
				markers, ses.ExitStatus(), ses.OutputTail())
		}
		return false, nil
	}, func() error {
		return fmt.Errorf("none of %q appeared within %s; output: %s", markers, timeout, ses.OutputTail())
	})
	return index, err
}

// firstShownMarker returns the index of the first of markers that output shows
// (compared as driver.MarkerText), or -1. An empty marker never matches.
func firstShownMarker(output string, markers []string) int {
	text := driver.MarkerText(output)
	for index, marker := range markers {
		if needle := driver.MarkerText(marker); needle != "" && strings.Contains(text, needle) {
			return index
		}
	}
	return -1
}

// StepSendPrompt types prompt into the harness's editor, retyping it until the
// harness echoes it, pauses and presses Enter (see typeForSubmit).
func StepSendPrompt(prompt string) Step {
	return Step{Name: "the user sends the prompt " + strconv.Quote(prompt), Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		c.markPrompt(ses)
		echoWait := c.scaled(promptEchoWait)
		if err := typeForSubmit(ses, prompt, promptTypeAttempts, echoWait); err != nil {
			return err
		}
		if !stubReachable(c) || c.Harness.Drive.EnterInterrupts {
			return submitUnconfirmed(ses, c.Harness.Drive, c.timeoutFactor())
		}
		evidence := promptEvidence(c.Stub.Requests())
		turns := countTurns(c.Stub.Requests())
		submitted := len(ses.Output())
		enter := func() error { return ses.Write([]byte("\r")) }
		if err := enter(); err != nil {
			return err
		}
		if busy := c.Harness.Drive.StartupBusyMarker; busy != "" {
			err := resubmitWhileBusy(busySubmit{
				busy:     busy,
				offset:   submitted,
				output:   ses.Output,
				submit:   enter,
				accepted: func() bool { return countTurns(c.Stub.Requests()) > turns },
			}, c.scaled(startupBusyBudget), c.scaled(busyRecheck))
			if err != nil {
				return err
			}
		}
		return confirmSubmit(unconfirmedSubmit{
			seen:  func() bool { return promptEvidence(c.Stub.Requests()) > evidence },
			logf:  c.TB.Logf,
			enter: enter,
			retype: func() error {
				if err := typeForSubmit(ses, prompt, promptTypeAttempts, echoWait); err != nil {
					return err
				}
				return enter()
			},
		}, c.scaled(submitConfirmWait))
	}}
}

// submitUnconfirmed submits the typed prompt where no turn can confirm it. A
// harness with a busy notice gets Enter again while that notice rejects the
// prompt (see resubmitWhileBusy), unless its Enter interrupts a turn.
func submitUnconfirmed(ses *driver.Session, drive Driving, timeoutFactor float64) error {
	enter := func() error { return ses.Write([]byte("\r")) }
	submitted := len(ses.Output())
	if err := enter(); err != nil {
		return err
	}
	if drive.EnterInterrupts || drive.StartupBusyMarker == "" {
		return nil
	}
	return resubmitWhileBusy(busySubmit{
		busy:     drive.StartupBusyMarker,
		offset:   submitted,
		output:   ses.Output,
		submit:   enter,
		accepted: func() bool { return false },
	}, driver.ScaleTimeout(startupBusyBudget, timeoutFactor), driver.ScaleTimeout(busyRecheck, timeoutFactor))
}

// stubReachable reports whether the journey's harness can reach the stub: a
// stub is seeded and either the run's network admits the host, where the stub
// listens, or an outbound proxy leads to it. Only then does a submit show at the
// stub.
func stubReachable(c *Context) bool {
	return c.Stub != nil && (slices.Contains(strings.Split(c.Spec.NetworkOrDefault(), ","), hostNetwork) ||
		c.HostEnv[upstreamProxyAddressEnv] != "")
}

// submitConfirmWait is how long a submit gets to show at the stub before the
// step presses Enter again; submitEnters is how many more Enters it presses
// before it types the prompt again, once.
const (
	submitConfirmWait = 10 * time.Second
	submitEnters      = 2
)

// unconfirmedSubmit is a prompt the harness may not have received: the
// evidence that it did (a new completion request — a turn or a side request,
// not a bare model probe, which a harness sends whether or not it took the
// prompt), and the two ways to send it again.
type unconfirmedSubmit struct {
	seen   func() bool
	enter  func() error
	retype func() error
	// logf records each resend, so a run shows when a submit was lost.
	logf func(format string, args ...any)
}

// confirmSubmit waits for evidence that the harness received the submit. With
// none after a generous wait, the harness most likely never got it, so: it presses Enter submitEnters times, for a
// prompt whose Enter was lost, then types the prompt again once, for one whose
// text was lost too. Without evidence after that, it leaves the failure to the
// turn check that follows the prompt.
func confirmSubmit(prompt unconfirmedSubmit, wait time.Duration) error {
	for attempt := 0; ; attempt++ {
		if pollUntil(wait, stubPollInterval, func() (bool, error) { return prompt.seen(), nil },
			func() error { return errSubmitUnseen }) == nil {
			return nil
		}
		switch {
		case attempt < submitEnters:
			prompt.logf("the submit did not show at the stub within %s; pressing Enter again", wait)
			if err := prompt.enter(); err != nil {
				return err
			}
		case attempt == submitEnters:
			prompt.logf("the submit still did not show at the stub; typing the prompt again")
			if err := prompt.retype(); err != nil {
				return err
			}
		default:
			return nil
		}
	}
}

// errSubmitUnseen marks a confirm wait that saw no evidence.
var errSubmitUnseen = errors.New("the submit did not show at the stub")

// startupBusyBudget bounds how long a harness may keep rejecting a prompt as
// submitted too early; busyRecheck is how often the step looks again, and a
// submit counts as accepted once quietRechecks rechecks in a row showed no
// busy notice.
const (
	startupBusyBudget = 30 * time.Second
	busyRecheck       = time.Second
	quietRechecks     = 3
)

// busySubmit is a prompt submitted to a harness that may reject it as too
// early (busy) while keeping the text: the session's output from offset on,
// how to submit again, and the positive evidence that a submit was accepted
// (a new turn at the stub).
type busySubmit struct {
	busy     string
	offset   int
	output   func() []byte
	submit   func() error
	accepted func() bool
}

// resubmitWhileBusy presses Enter again whenever the busy notice showed since
// the last submit and no turn arrived. It ends once a turn arrives, or once
// quietRechecks rechecks in a row showed no notice (a journey whose turn never
// reaches the stub); a harness still busy after budget is left to the turn
// check that follows the prompt.
func resubmitWhileBusy(prompt busySubmit, budget, recheck time.Duration) error {
	quiet := -1 // the first check runs at once, before the notice can show
	return pollUntil(budget, recheck, func() (bool, error) {
		if prompt.accepted() {
			return true, nil
		}
		if firstShownMarker(string(prompt.output()[prompt.offset:]), []string{prompt.busy}) < 0 {
			quiet++
			return quiet >= quietRechecks, nil
		}
		quiet = 0
		prompt.offset = len(prompt.output())
		return false, prompt.submit()
	}, func() error { return nil })
}

// stubPollInterval is how often StepAssertStubServed checks the stub's log.
const stubPollInterval = 100 * time.Millisecond

// stubTurnTimeout bounds how long a turn may take to reach the stub provider
// after the prompt was sent; it is a ceiling, not the expected wait.
const stubTurnTimeout = 60 * time.Second

// StepAssertStubServed waits until the stub provider served a chat completion,
// proving the harness's turn reached the host-side stub.
func StepAssertStubServed() Step {
	return Step{Name: "the stub provider served the turn", Run: func(c *Context) error {
		return assertStubServed(c, c.scaled(stubTurnTimeout))
	}}
}

func stepAssertStubServed(budget time.Duration) Step {
	return Step{Name: "the stub provider served the turn", Run: func(c *Context) error {
		return assertStubServed(c, budget)
	}}
}

func assertStubServed(c *Context, budget time.Duration) error {
	if c.Stub == nil {
		return errors.New("no stub provider on the context; seed it first")
	}
	err := pollUntil(budget, stubPollInterval, func() (bool, error) {
		return servedTurn(c.Stub.Requests()), nil
	}, func() error {
		logHarnessDiagnostics(c)
		return fmt.Errorf("the stub provider served no turn within %s (requests: %v)", budget, c.Stub.Requests())
	})
	if err != nil {
		return err
	}
	c.TB.Logf("the stub served %v", c.Stub.Requests())
	return nil
}

// StepAssertReplyShown waits until the stub sent a new reply since the active
// client's last prompt and the client shows one after that prompt, so the turn
// completed rather than only reaching the stub, and a repainted earlier reply
// cannot pass for it. Every new reply is a candidate: the newest one can answer
// a background request, this client's or another's, which nothing shows.
func StepAssertReplyShown() Step {
	return AsCheck(Step{Name: "the harness shows the stub's reply", Run: func(c *Context) error {
		return assertReplyShown(c, c.scaled(stubTurnTimeout), logReplyDiagnostics)
	}})
}

func stepAssertReplyShown(budget time.Duration, logDiagnostics func(*Context)) Step {
	return AsCheck(Step{Name: "the harness shows the stub's reply", Run: func(c *Context) error {
		return assertReplyShown(c, budget, logDiagnostics)
	}})
}

func assertReplyShown(c *Context, budget time.Duration, logDiagnostics func(*Context)) error {
	ses, err := session(c)
	if err != nil {
		return err
	}
	if c.Stub == nil {
		return errors.New("no stub provider on the context; seed it first")
	}
	mark := c.lastPrompt(ses)
	if err := waitForReplySince(c.Stub, mark.replies, budget); err != nil {
		logDiagnostics(c)
		return err
	}
	newReplies := func() []string { return repliesSince(c.Stub, mark.replies) }
	if !waitForAnyReplyShown(ses, mark.offset, newReplies, budget) {
		logDiagnostics(c)
		return fmt.Errorf("the harness did not show any of the stub's replies %q within %s", newReplies(), budget)
	}
	return nil
}

// repliesSince returns the replies stub sent after its first seen ones.
func repliesSince(stub StubProvider, seen int) []string {
	return stub.Replies()[seen:]
}

// waitForReplySince waits until stub has sent more than seen replies.
func waitForReplySince(stub StubProvider, seen int, budget time.Duration) error {
	return pollUntil(budget, stubPollInterval, func() (bool, error) {
		return len(repliesSince(stub, seen)) > 0, nil
	}, func() error {
		return fmt.Errorf("the stub sent no reply for the prompt within %s (requests: %v)", budget, stub.Requests())
	})
}

// waitForAnyReplyShown reports whether any of replies, which may grow while it
// waits, appears in the output printed after offset within budget.
func waitForAnyReplyShown(terminal echoTerminal, offset int, replies func() []string, budget time.Duration) bool {
	shown := false
	_ = pollUntil(budget, echoPollInterval, func() (bool, error) {
		output := driver.MarkerText(string(terminal.Output()[offset:]))
		shown = slices.ContainsFunc(replies(), func(reply string) bool {
			return strings.Contains(output, driver.MarkerText(reply))
		})
		return shown || terminal.HasExited(), nil
	}, func() error { return nil })
	return shown
}

// stepQuitToExit leaves the active client's harness with its quit key and waits
// for the launcher to exit 0.
func stepQuitToExit(c *Context) error {
	ses, err := session(c)
	if err != nil {
		return err
	}
	code, err := driver.Quit(ses, c.Spec)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the launcher exited %d, want 0", code)
	}
	return nil
}

// StepQuitToExit leaves the harness with its quit key and waits for the
// launcher to exit 0: the quit for a run with no learn exit prompt.
func StepQuitToExit() Step {
	return Step{Name: "the user quits the harness and the launcher exits 0", Run: stepQuitToExit}
}

// StepUseResumeHolder makes the resume-holder client active (the adapter's
// ResumeHolder, the first client by default), so the final prompt lands in the
// session a resume picks.
func StepUseResumeHolder() Step {
	return Step{Name: "the user switches to the client whose session the resume picks", Run: func(c *Context) error {
		holder := c.Harness.Drive.resumeHolder()
		if holder > len(c.Clients) {
			return fmt.Errorf("the %s adapter's ResumeHolder is %d, but the journey started %d clients",
				c.Agent, holder, len(c.Clients))
		}
		c.Session = c.Clients[holder-1]
		return nil
	}}
}

// StepQuitOtherClients quits every client but the resume holder, in client
// order, so the holder is the last to quit and its session is the one a resume
// picks.
func StepQuitOtherClients() Step {
	return Step{Name: "every other client quits first", Run: func(c *Context) error {
		holder := c.Harness.Drive.resumeHolder()
		if holder > len(c.Clients) {
			return fmt.Errorf("the %s adapter's ResumeHolder is %d, but the journey started %d clients",
				c.Agent, holder, len(c.Clients))
		}
		for index, client := range c.Clients {
			if index == holder-1 {
				continue
			}
			c.Session = client
			if err := stepQuitToExit(c); err != nil {
				return err
			}
		}
		return nil
	}}
}

// StepLaunchCommand starts the built launcher under the journey's isolated
// environment with the project directory as its CWD and stores the session, like
// StepLaunch but appending only the journey's agent instead of the run flags
// StepLaunch adds (--network, --memory, --no-rebuild, the CPU cap). It drives
// `config learn`, which takes --agent: naming the journey's agent explicitly
// targets that session regardless of the pending sessions discovery would
// otherwise select. The environment names the agent too (commandEnv), covering
// the zero-pending fallback.
func StepLaunchCommand(args ...string) Step {
	return Step{Name: "the user runs `agents-sandbox " + strings.Join(args, " ") + "`", Run: func(c *Context) error {
		//testenv:allow the journey launcher runs under the host environment it isolates from
		env := commandEnv(c, os.Environ())
		c.Session = driver.MustLaunch(c.TB, c.ProjectDir(), env, commandArgv(c.Binary, args, c.Agent)...)
		return nil
	}}
}

// agentEnv is the launcher's environment variable for the `agent` config key.
const agentEnv = "AGENTS_SANDBOX_AGENT"

// commandEnv is the isolated environment for a launcher command, naming the
// journey's agent through the launcher's agent variable, which covers the
// zero-pending fallback `config learn` uses.
func commandEnv(c *Context, inherited []string) []string {
	return withHostEnv(c, append(driver.IsolatedEnv(c.Root, c.Home, inherited), agentEnv+"="+c.Agent))
}

// withHostEnv appends the variables StepSetHostEnv set, in name order.
func withHostEnv(c *Context, environment []string) []string {
	for _, name := range slices.Sorted(maps.Keys(c.HostEnv)) {
		environment = append(environment, name+"="+c.HostEnv[name])
	}
	return environment
}

// commandArgv is the argv StepLaunchCommand builds: the built binary, the command
// and its arguments, and the journey's agent named explicitly with --agent. It is
// pure so the step's arg handling is testable without starting a process.
func commandArgv(binary string, args []string, agent string) []string {
	argv := append([]string{binary}, args...)
	return append(argv, "--"+runoptions.FlagAgent, agent)
}

// session returns the context's launched session, or an error when no
// StepLaunch ran first. A session-dependent step before the launch is a
// malformed journey, and the runner names the failing step, so returning an
// error keeps it a reported failure rather than a nil dereference.
func session(c *Context) (*driver.Session, error) {
	if c.Session == nil {
		return nil, errors.New("no session: StepLaunch must run before this step")
	}
	return c.Session, nil
}

// writeLine sends line followed by a newline to the session, the form the
// launcher's termio prompts read.
func writeLine(c *Context, line string) error {
	return c.Session.Write([]byte(line + "\n"))
}
