package journeys

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The hooks of the codex strict-seed journey's host: hooks.json has one that
// calls a script by its absolute host path and leaves a file in the project,
// one the user declines and one that needs the host desktop; config.toml has a
// command guard.
const (
	codexSeedHooksRelPath  = ".codex/hooks.json"
	codexSeedConfigRelPath = ".codex/config.toml"

	codexSeedNoteScript  = "journeys-note.sh"
	codexSeedNoteFile    = "journeys-codex-hook.txt"
	codexSeedNoteContent = "imported-codex-hook-ran"
	codexSeedNote        = "#!/bin/sh\nprintf " + codexSeedNoteContent + " > " + guestWorkspace + "/" +
		codexSeedNoteFile + "\n"

	codexSeedGuardScript  = "journeys-guard.sh"
	codexSeedGuardCommand = "~/.codex/hooks/" + codexSeedGuardScript
	codexSeedGuardReason  = "journeys-codex-guard refused this command"
	codexSeedGuard        = "#!/bin/sh\nif grep -q " + codexSeedForbiddenFile + "; then\n" +
		"  echo '" + codexSeedGuardReason + "' >&2\n  exit 2\nfi\n"

	codexSeedDeclinedFile    = "journeys-codex-declined.txt"
	codexSeedDeclinedCommand = "printf declined-hook-ran > " + guestWorkspace + "/" + codexSeedDeclinedFile
	codexSeedHostCommand     = "osascript -e beep"

	// codexSeedServer is an MCP server the user leaves out, and codexSeedProject
	// a project codex trusts on the host.
	codexSeedServer  = "journeys-docs"
	codexSeedProject = "/home/journeys/trusted"

	// codexSeedGateway is a second provider of the host, not the selected one,
	// whose env_key names a host variable no scope declares.
	codexSeedGateway     = "journeys-gateway"
	codexSeedGatewayHost = "llm.journeys.example"
	codexSeedKeyVariable = "JOURNEYS_GATEWAY_KEY"
	codexSeedKeyValue    = "journeys-gateway-key-0123456789"

	// codexSeedRunnableHooks counts the hooks the user is asked about.
	codexSeedRunnableHooks = 3

	codexSeedSessionValue = "low"
)

// The files the turns' shell commands create: the guard refuses the one naming
// the first and lets the others through.
const (
	codexSeedForbiddenFile = "journeys-codex-forbidden.txt"
	codexSeedAllowedFile   = "journeys-codex-allowed.txt"
	codexSeedRestartedFile = "journeys-codex-restarted.txt"

	codexSeedAllowedPrompt   = "journeys codex allowed command turn"
	codexSeedForbiddenPrompt = "journeys codex forbidden command turn"
	codexSeedRestartedPrompt = "journeys codex turn after the restart"
)

// codexHooksReview is the dialog codex shows at startup for hooks nobody
// trusted yet. A number key only highlights "Trust all and continue"
// (tui/src/startup_hooks_review.rs, rust-v0.180.0). The marker is the dialog's
// explanation: codex repaints by cell, so its title does not reach the output
// whole.
var codexHooksReview = keyApproval{
	Marker: "Hooks can run outside the sandbox", SelectKeys: []byte("2"), ConfirmKeys: []byte("\r"),
}

// codexComposerHint is text under codex's prompt field, which it paints again
// once the dialog closes.
const codexComposerHint = "for shortcuts"

// codexSeedHostConfig is the host of a codex user with hooks in both files; the
// config selects the stub, so the imported config is all codex needs.
func codexSeedHostConfig(c *Context) (map[string]string, error) {
	if c.Stub == nil {
		return nil, errors.New("no stub provider on the context; seed it first")
	}
	command := func(line string) map[string]any { return map[string]any{"type": "command", "command": line} }
	hooks := mustJSON(map[string]any{"hooks": map[string]any{"Stop": []any{map[string]any{"hooks": []any{
		command("'" + filepath.Join(driver.HomeDir(c.Home), ".codex/hooks", codexSeedNoteScript) + "'"),
		command(codexSeedDeclinedCommand),
		command(codexSeedHostCommand),
	}}}}})
	return map[string]string{
		codexSeedHooksRelPath: hooks,
		codexSeedConfigRelPath: codexStubConfig(c.Stub.Addr(), "") + fmt.Sprintf(`
[[hooks.PreToolUse]]
matcher = "Bash"

[[hooks.PreToolUse.hooks]]
type = "command"
command = %q

[projects.%q]
trust_level = "trusted"

[mcp_servers.%s]
command = "journeys-docs-server"

[model_providers.%s]
name = "Journeys gateway"
base_url = "https://%s/v1"
env_key = %q
`, codexSeedGuardCommand, codexSeedProject, codexSeedServer,
			codexSeedGateway, codexSeedGatewayHost, codexSeedKeyVariable),
		".codex/hooks/" + codexSeedNoteScript:  codexSeedNote,
		".codex/hooks/" + codexSeedGuardScript: codexSeedGuard,
	}, nil
}

// strictCodexSeedJourney drives the first-run import of codex's hooks (#1404)
// and config (#1405) in a real VM: with experimental.strict-config-transfer on, "Learn from my host
// setup" offers the hooks of the host's hooks.json and config.toml that can run
// in the sandbox, and the user declines one. The scope gets the chosen hooks
// with their scripts. The env_key of a second provider names a host variable
// nothing declares: the seed offers to create its secret for that provider's
// host and codex's header, and the VM holds only a placeholder. The config.toml
// the scope gets holds both providers and lacks the hooks, the host's trusted
// projects and the MCP server the user leaves out. codex asks to review the
// hooks at its first start; trusted there, one leaves its file and the guard
// refuses a command. A plain setting the session adds is saved beside the
// provider config. Saving keeps hook trust out of the managed file while the
// home volume keeps it, so codex runs the hooks after a restart without asking
// again.
var strictCodexSeedJourney = Journey{
	Name:      "strict-codex-seed",
	Harnesses: []string{codexAgentName},
	Network:   hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("strictcodexseed")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedHostConfig(codexSeedHostConfig)),
		And(StepSetHostEnv(codexSeedKeyVariable, codexSeedKeyValue)),
		And(StepClearProjectFixture(codexSeedNoteFile)),
		And(StepClearProjectFixture(codexSeedDeclinedFile)),
		And(StepClearProjectFixture(codexSeedAllowedFile)),
		And(StepClearProjectFixture(codexSeedForbiddenFile)),
		And(StepClearProjectFixture(codexSeedRestartedFile)),
		When(StepLaunch("run")),
		Then(StepAssertFirstRunOffered(firstrun.ChoiceLearnFromHost)),
		When(StepChooseFirstRun(firstrun.ChoiceLearnFromHost)),
		When(StepAcceptHostCopyGate()),
		Then(StepAssertCodexHookOffer()),
		When(StepChooseHooksOneByOne(codexSeedRunnableHooks, codexSeedDeclinedCommand)),
		Then(StepAssertCodexSecretOffer()),
		When(StepAcceptSecretOffer()),
		Then(StepAcceptImportSummary("Leave out:", "mcp_servers."+codexSeedServer, "runs a program")),
		// Neither provider is on a host reviewed for it, so each is asked about,
		// in the order of their ids.
		When(StepTakeOverEndpoint(func(*Context) (string, error) { return codexSeedGatewayHost, nil })),
		And(StepTakeOverEndpoint(stubProviderHost)),
		And(StepTrustCodexHooks()),
		And(StepAnswerHomeVolumeOffer()),
		Then(StepWaitReady()),
		And(StepAssertCodexSeedScope()),
		And(StepAssertCodexKeySecret()),
		And(StepAssertVMHoldsOnlyAPlaceholderFor(codexSeedKeyVariable, codexSeedKeyValue)),
		When(StepScriptShellCommand("touch " + codexSeedAllowedFile + " && sed -i '1i " +
			codexModelVerbositySetting + ` = "low"' ~/` + codexSeedConfigRelPath)),
		And(StepSendPrompt(codexSeedAllowedPrompt)),
		Then(StepAssertReplyShown()),
		And(StepAssertProjectFile(codexSeedAllowedFile, "")),
		And(StepAssertProjectFile(codexSeedNoteFile, codexSeedNoteContent)),
		When(StepScriptShellCommand("touch " + codexSeedForbiddenFile)),
		And(StepSendPrompt(codexSeedForbiddenPrompt)),
		Then(StepAssertReplyShown()),
		And(StepAssertSentToModel("the guard's refusal", codexSeedGuardReason)),
		And(StepAssertNoProjectFile(codexSeedForbiddenFile)),
		And(StepAssertNoProjectFile(codexSeedDeclinedFile)),
		When(StepQuit()),
		And(StepChooseExit(exitSaveAllKey)),
		Then(StepAssertCodexConfigSaved()),
		And(StepAssertCodexSeedScope()),
		When(StepStopVM()),
		And(StepClearProjectFixture(codexSeedNoteFile)),
		And(StepScriptShellCommand("touch " + codexSeedRestartedFile)),
		And(StepLaunch("run")),
		Then(StepWaitReady()),
		When(StepSendPrompt(codexSeedRestartedPrompt)),
		Then(StepAssertReplyShown()),
		And(StepAssertProjectFile(codexSeedRestartedFile, "")),
		And(StepAssertProjectFile(codexSeedNoteFile, codexSeedNoteContent)),
		And(StepAssertCodexAsksNoReview()),
		// Nothing but the stored trust can have changed: no prompt to save.
		And(StepQuitToExit()),
	},
}

// StepAssertCodexHookOffer waits for the seed's hook question and checks that
// it names both sources and each hook under its heading.
func StepAssertCodexHookOffer() Step {
	return AsCheck(Step{Name: "the seed offers the hooks of both codex files", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err := ses.WaitForMarker(hookQuestion, c.scaled(secretOfferTimeout)); err != nil {
			return fmt.Errorf("the hook offer was not asked: %w", err)
		}
		if err := codexHookOfferProblem(driver.StripANSI(ses.Output())); err != nil {
			return fmt.Errorf("%w:\n%s", err, ses.OutputTail())
		}
		return nil
	}})
}

// codexHookOfferProblem reports what the hook question gets wrong.
func codexHookOfferProblem(prompt string) error {
	leftOut, runnable, _ := strings.Cut(prompt, "These can run there:")
	for _, want := range []string{codexSeedHooksRelPath, codexSeedConfigRelPath, codexSeedHostCommand} {
		if !strings.Contains(leftOut, want) {
			return fmt.Errorf("the hook offer does not name %q before the hooks that can run", want)
		}
	}
	for _, want := range []string{
		`"$HOME/.codex/hooks/` + codexSeedNoteScript + `"`, codexSeedGuardCommand, codexSeedDeclinedCommand,
	} {
		if !strings.Contains(runnable, want) {
			return fmt.Errorf("the hook offer does not ask about %q", want)
		}
	}
	return nil
}

// StepAssertCodexSecretOffer waits for the seed's offer to create the secret
// the gateway's env_key names.
func StepAssertCodexSecretOffer() Step {
	return stepAssertSecretOffer(codexSeedKeyVariable+" -> "+codexSeedGatewayHost+" (authorization header only)",
		codexSeedKeyValue)
}

// StepAssertCodexKeySecret asserts the secret of the gateway's env_key: the
// host variable's value, sent only to the gateway in codex's header.
func StepAssertCodexKeySecret() Step {
	return AsCheck(Step{Name: "env.secret.yaml scopes the gateway's key to its host", Run: func(c *Context) error {
		dir, err := journeyScopeDir(c)
		if err != nil {
			return err
		}
		return assertSecretScope(dir, scopeExpectation{
			envVar:       codexSeedKeyVariable,
			value:        codexSeedKeyValue,
			hosts:        []string{codexSeedGatewayHost},
			headerFields: []string{"authorization"},
			configKeys:   nil,
			placeholder:  false,
		})
	}})
}

// StepAssertCodexConfigSaved asserts that the strict write-back saved the
// session's reviewed plain setting into the per-slug config.
func StepAssertCodexConfigSaved() Step {
	return AsCheck(Step{
		Name: "the per-slug config saves the session's plain setting",
		Run: func(c *Context) error {
			dir, err := journeyScopeDir(c)
			if err != nil {
				return err
			}
			scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: dir}
			return codexManagedSettingProblem(
				scope.AgentConfigDir(codexAgentName), codexModelVerbositySetting, codexSeedSessionValue,
			)
		},
	})
}

// StepTrustCodexHooks answers codex's startup review with "Trust all and
// continue".
func StepTrustCodexHooks() Step {
	return Step{Name: "codex asks to review the hooks, and the user trusts them", Run: func(c *Context) error {
		return approveEnvLoginKey(c, codexHooksReview, codexComposerHint, c.scaled(driver.TuiReadyTimeout))
	}}
}

// StepAssertCodexSeedScope asserts what the scope holds of the host's codex
// setup: the chosen hooks and their scripts, and a config with the provider but
// without hooks, trust or the MCP server.
func StepAssertCodexSeedScope() Step {
	return AsCheck(Step{
		Name: "the per-slug scope holds the chosen hooks, and a config without hooks, trust or the MCP server",
		Run: func(c *Context) error {
			dir, err := journeyScopeDir(c)
			if err != nil {
				return err
			}
			scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: dir}
			return codexSeedScopeProblem(scope.AgentConfigDir(codexAgentName))
		},
	})
}

func codexSeedScopeProblem(dir string) error {
	hooks, err := os.ReadFile(filepath.Join(dir, "hooks.json"))
	if err != nil {
		return fmt.Errorf("read the managed hooks: %w", err)
	}
	for _, script := range []string{codexSeedNoteScript, codexSeedGuardScript} {
		if !strings.Contains(string(hooks), script) {
			return fmt.Errorf("the managed hooks do not call %s:\n%s", script, hooks)
		}
		if _, err = os.Stat(filepath.Join(dir, "hooks", script)); err != nil {
			return fmt.Errorf("the script did not travel: %w", err)
		}
	}
	for _, absent := range []string{codexSeedDeclinedFile, codexSeedHostCommand} {
		if strings.Contains(string(hooks), absent) {
			return fmt.Errorf("the managed hooks hold %q:\n%s", absent, hooks)
		}
	}
	config, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		return fmt.Errorf("read the managed config: %w", err)
	}
	settings, err := configdecode.Decode(configdecode.FormatTOML, config)
	if err != nil {
		return fmt.Errorf("decode the managed config: %w", err)
	}
	if _, found := settings["hooks"]; found || settings["model"] != stubProviderModel {
		return fmt.Errorf("want the managed config with the model and without hooks:\n%s", config)
	}
	if !strings.Contains(string(config), codexSeedKeyVariable) || strings.Contains(string(config), codexSeedKeyValue) {
		return fmt.Errorf("want the managed config naming %s without its value:\n%s", codexSeedKeyVariable, config)
	}
	for _, absent := range []string{codexSeedServer, codexSeedProject} {
		if strings.Contains(string(config), absent) {
			return fmt.Errorf("the managed config holds %q:\n%s", absent, config)
		}
	}
	return nil
}

func codexManagedSettingProblem(dir, setting, value string) error {
	content, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		return fmt.Errorf("read the managed config: %w", err)
	}
	settings, err := configdecode.Decode(configdecode.FormatTOML, content)
	if err != nil {
		return fmt.Errorf("decode the managed config: %w", err)
	}
	if settings[setting] != value {
		return fmt.Errorf("the managed config did not save %s", setting)
	}
	return nil
}

// codexReviewSettle is how long codex gets to show a review it should not show.
const codexReviewSettle = time.Second

// StepAssertCodexAsksNoReview asserts the active client never showed the hook
// review.
func StepAssertCodexAsksNoReview() Step {
	return AsCheck(Step{Name: "codex does not ask to review the hooks again", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err := waitOutputQuiet(ses, codexReviewSettle, c.scaled(driver.TuiReadyTimeout)); err != nil {
			return err
		}
		if strings.Contains(driver.MarkerText(string(ses.Output())), driver.MarkerText(codexHooksReview.Marker)) {
			return fmt.Errorf("codex asked to review the hooks again:\n%s", ses.OutputTail())
		}
		return nil
	}})
}
