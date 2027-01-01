// Package journeys holds the harness-journey acceptance suite: a second
// `msb`-tagged suite that drives the built launcher through full user journeys
// (v1: learn mode on opencode2) inside real microsandbox VMs. The journey model
// and the step vocabulary are untagged so the table-completeness test runs in
// the default `make test`; only the host runner carries the `msb` build tag. See
// specs/testing/msb/msb-journeys.md.
package journeys

import (
	"time"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// Context is the mutable state one journey's steps share. The runner builds it
// once per journey and passes the same pointer to every step in order.
type Context struct {
	TB         driver.TB   // the *testing.T the runner passed in
	Root       string      // the suite root from driver.Prepare
	RootReused bool        // the suite reused its root and retains runner-image tags
	Binary     string      // the built launcher
	Spec       driver.Spec // driver.Specs[agent]
	Agent      string      // the journey's registered agent name
	Home       string      // this journey's isolated HOME base (HOME and the XDG dirs)
	// TimeoutFactor scales every wait budget the step bounds; zero uses the
	// suite's smoke timeout factor (driver.SmokeTimeoutFactor).
	TimeoutFactor float64
	// QuitPollInterval is the cadence between polls that write a quit or apply
	// key; zero uses driver.QuitPressInterval.
	QuitPollInterval time.Duration
	// LauncherExitWait bounds the wait for a launcher to reap after its exit
	// prompt; zero uses launcherExitTimeout.
	LauncherExitWait time.Duration
	// AnimatedDialogSettle is how long a dialog that keeps repainting gets to
	// finish opening; zero uses animatedDialogSettleDefault.
	AnimatedDialogSettle time.Duration
	// Project is the journey's selected project directory; empty means the
	// agent's shared project (see ProjectDir).
	Project string
	// ProjectDockerfile, when set, replaces the suite's managed-base fixture
	// when a step builds the journey's own project image.
	ProjectDockerfile []byte
	// Harness is the agent's journey adapter (Harnesses[Agent]).
	Harness Harness
	// Session is the active client: set by a launch step and driven by the
	// later steps. Clients holds every client the journey started, in order.
	Session *driver.Session
	Clients []*driver.Session
	// prompts maps a client to where its last prompt started, so a reply check
	// only accepts what followed.
	prompts map[*driver.Session]promptMark
	// scopeBaseline records the per-slug scope before a run that must leave it
	// unchanged, for a later comparison.
	scopeBaseline map[string]string
	// dockerBuildRunID ties the host-visible Docker result to this journey run.
	dockerBuildRunID string
	// HostEnv holds the variables StepSetHostEnv added to the environment every
	// launcher invocation of the journey runs under.
	HostEnv map[string]string
	// Stub is set by the step that seeds the stub: the host-side destination the journey's
	// agent sends to, kept so a later step or a host accept can inspect it.
	Stub StubProvider
	// Browser is set by StepFakeHostBrowser: the host's link handler the
	// journey's launcher runs, standing in for the user's browser.
	Browser *HostBrowser
	// Notifier is set by StepFakeDesktopNotifier: the host's desktop notifier
	// every later launch runs, the most recent one. Notifiers holds every fake notifier by
	// its label, so a check can read one client's notifications.
	Notifier  *HostNotifier
	Notifiers map[string]*HostNotifier
	// Login is set by StepAssertLoginLinkOpened: the harness's authorization
	// link and the callback it names.
	Login *LoginLink
	// OAuth is set by StepStartStubOAuthServer: the authorization server and
	// MCP server the journey's harness signs in to.
	OAuth *StubOAuthServer
	// OAuthCallbackPort is the free host loopback port StepStartStubOAuthServer
	// pinned the harness's OAuth callback to when its MCP facts declare
	// PinsCallbackPort; zero when the harness uses its own default.
	OAuthCallbackPort int
	// SignInTokens are the access tokens the stub issued by the time the MCP
	// sign-in completed (StepAssertMCPLoginCompleted).
	SignInTokens []string
	// Callback is set by StepBrowserReturnsToCallback or StepBrowserSignsIn: the host forwarder's
	// answer to the browser's return to the callback.
	Callback *CallbackAnswer
	// ServeURL is set by StepWaitServeURL: the URL a serve-only run publishes.
	ServeURL string
	// WorktreeName is set by StepLaunchWorktree's first launch: the run's
	// unique `--worktree` name.
	WorktreeName string
	// WorktreeDir is set by StepWaitWorktree: the guest directory of the
	// worktree a `--worktree` run attached to.
	WorktreeDir string
	// HostWorktree is set by StepAddHostWorktree: the host path of the
	// worktree the user added in the project.
	HostWorktree string
	// LaunchDir is where the journey's launches start; empty means the
	// project dir (see LaunchDirectory).
	LaunchDir string
	// cleanupRegistrar is nil in unit tests that must not start guest launchers.
	cleanupRegistrar          func(func())
	worktreeCleanupRegistered bool
	worktreeCleanupComplete   bool
}

// ProjectDir is the project dir the journey runs in: its selected project when
// a project-selection step set one, else the agent's shared project.
func (c *Context) ProjectDir() string {
	if c.Project != "" {
		return c.Project
	}
	return driver.ProjectDir(c.Root, c.Agent)
}

// LaunchDirectory is the host directory the journey's launches start in: the
// launch dir a step set, else the project dir.
func (c *Context) LaunchDirectory() string {
	if c.LaunchDir != "" {
		return c.LaunchDir
	}
	return c.ProjectDir()
}

// promptMark is where a client's last prompt started: its output length and the
// number of replies the stub had sent by then.
type promptMark struct {
	offset  int
	replies int
}

// markPrompt records where client's output and the stub's replies stood before
// a prompt was typed.
func (c *Context) markPrompt(client *driver.Session) {
	if c.prompts == nil {
		c.prompts = map[*driver.Session]promptMark{}
	}
	replies := 0
	if c.Stub != nil {
		replies = len(c.Stub.Replies())
	}
	c.prompts[client] = promptMark{offset: len(client.Output()), replies: replies}
}

// lastPrompt is where client's last prompt started (zero before any prompt).
func (c *Context) lastPrompt(client *driver.Session) promptMark {
	return c.prompts[client]
}

// Keyword is a step's Gherkin keyword: it only shapes how the scenario reads.
type Keyword string

// The Gherkin keywords a journey's steps carry.
const (
	KeywordGiven Keyword = "Given"
	KeywordWhen  Keyword = "When"
	KeywordThen  Keyword = "Then"
	KeywordAnd   Keyword = "And"
)

// StepKind decides what a failing step does to the rest of its journey.
type StepKind int

const (
	// Action is a step later steps depend on: its failure ends the journey.
	Action StepKind = iota
	// Check is an assertion nothing later depends on: its failure is recorded
	// and the journey continues, so one run reports every broken check.
	Check
)

// Step is one named step in a journey. Name is the sentence after the keyword,
// so Text reads as a Gherkin line and a failure names the step in that form.
type Step struct {
	Keyword Keyword
	Kind    StepKind
	Name    string
	Run     func(*Context) error
	// projectLabel marks the project this step selects for the cell, as
	// <agent>-<label>. projectForProviderConfig limits it to harnesses whose
	// learn facts keep the provider config in the VM.
	projectLabel             string
	projectForProviderConfig bool
	// hostCallback marks a step that drives a login or OAuth flow through a
	// host callback port.
	hostCallback bool
}

// Text is the step's Gherkin line.
func (s Step) Text() string {
	return string(s.Keyword) + " " + s.Name
}

// Given sets the step's keyword to Given; When, Then, and And are its siblings
// for the other keywords. A journey literal wraps each step in one of them.
func Given(step Step) Step { return withKeyword(step, KeywordGiven) }

// When sets the step's keyword to When.
func When(step Step) Step { return withKeyword(step, KeywordWhen) }

// Then sets the step's keyword to Then.
func Then(step Step) Step { return withKeyword(step, KeywordThen) }

// And sets the step's keyword to And.
func And(step Step) Step { return withKeyword(step, KeywordAnd) }

func withKeyword(step Step, keyword Keyword) Step {
	step.Keyword = keyword
	return step
}

// AsCheck marks a step as a non-fatal check.
func AsCheck(step Step) Step {
	step.Kind = Check
	return step
}

// Journey is one named scenario, composed of steps drawn from the shared
// vocabulary in steps.go and run once per harness in Harnesses. No journey
// inlines a step.
//
// Network overrides the harness's spec network profile for this journey when set
// (driver.Spec.NetworkOrDefault otherwise). The attribution journey sets it to a
// profile that admits the stub, so the run's baseline is broad enough for the
// analyser to actually narrow it and the network-not-widened assertion to have a
// posture to check.
type Journey struct {
	Name      string
	Harnesses []string
	Network   string
	// ProjectDockerfile, when set, replaces the suite's managed-base fixture
	// for the journey's own project image (e.g. the curl-less custom base).
	ProjectDockerfile []byte
	// SerialHarnesses marks a journey whose harnesses use fixed host callback
	// ports (provider logins); its cells never overlap any other host-callback
	// cell.
	SerialHarnesses bool
	// LearnMode marks a learn-mode journey: every harness it lists must declare
	// learn facts (Harness.Learn).
	LearnMode bool
	Steps     []Step
}

// hostNetwork is the network profile that admits the host: its gateway, which the
// stub's default route names, and its interface addresses, which a proxied stub's
// route names.
const hostNetwork = "host"
