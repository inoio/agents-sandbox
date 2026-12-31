package journeys

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The claude-code strict seed journey's fixtures: the host settings.json holds a
// model and a literal Anthropic key.
const (
	claudeSeedKeyEnvVar = "ANTHROPIC_API_KEY"
	claudeSeedKeyHost   = "api.anthropic.com"
)

// The hooks of the strict-seed journey's host settings: two that can run in the
// sandbox, one leaving a file in the project and one notifying the user through
// notify-send, and one that needs the host desktop.
const (
	claudeSeedHookFile    = "journeys-hook.txt"
	claudeSeedHookContent = "imported-hook-ran"
	claudeSeedHookCommand = "printf " + claudeSeedHookContent + " > " + guestWorkspace + "/" + claudeSeedHookFile
	claudeSeedHostCommand = "osascript -e beep"
	// The title notify-send gets in the VM, and the one the host then shows.
	claudeSeedNotifySubject = "journeys-hook"
	claudeSeedNotifyCommand = "notify-send " + claudeSeedNotifySubject + " done"
	claudeSeedNotifyTitle   = "agents-sandbox: " + claudeSeedNotifySubject
	// A formatter on PostToolUse, calling a script of the host, which travels
	// with it and rewrites the file the tool wrote.
	claudeSeedFormatterRelPath = ".claude/hooks/journeys-format.sh"
	claudeSeedFormatterCommand = "~/" + claudeSeedFormatterRelPath
	claudeSeedFormatter        = "#!/bin/sh\nsed -i 's/written/formatted/' \"$(jq -r .tool_input.file_path)\"\n"
	// A command guard on PreToolUse: exit code 2 blocks the tool call and hands
	// its stderr to the model.
	claudeSeedGuardRelPath = ".claude/hooks/journeys-guard.sh"
	claudeSeedGuardCommand = "~/" + claudeSeedGuardRelPath
	claudeSeedGuardReason  = "journeys-guard refused this command"
	claudeSeedGuard        = "#!/bin/sh\nif grep -q " + claudeSeedForbiddenFile + "; then\n" +
		"  echo '" + claudeSeedGuardReason + "' >&2\n  exit 2\nfi\n"
	// A context hook on SessionStart: its output goes to the model.
	claudeSeedContextRelPath = ".claude/hooks/journeys-context.sh"
	claudeSeedContextCommand = "~/" + claudeSeedContextRelPath
	claudeSeedContextText    = "journeys-session-context: deployments happen on tuesdays"
	claudeSeedContext        = "#!/bin/sh\necho '" + claudeSeedContextText + "'\n"
	// A check on PreToolUse that uses what the sandbox lacks: a host variable
	// and a program, so the seed warns about it and imports it all the same. Its
	// matcher names a tool the journey's turns do not call.
	claudeSeedToolingRelPath = ".claude/hooks/journeys-tooling.sh"
	claudeSeedToolingCommand = "~/" + claudeSeedToolingRelPath
	claudeSeedTooling        = "#!/bin/sh\nprettier --check \"$HOOK_TOKEN\"\n"
	// The warnings the offer shows under that hook.
	claudeSeedToolingWarnings = claudeSeedToolingCommand + "\n" +
		"    reads HOOK_TOKEN, which the sandbox will not have\n" +
		"    calls prettier, which the default sandbox image lacks\n"
	// A status line calling a script of the host, which the user switches on in
	// the import summary.
	claudeSeedStatusRelPath = ".claude/hooks/journeys-status.sh"
	claudeSeedStatusCommand = "~/" + claudeSeedStatusRelPath
	claudeSeedStatusFile    = "journeys-status.txt"
	claudeSeedStatusContent = "imported-status-line-ran"
	claudeSeedStatusScript  = "#!/bin/sh\nprintf " + claudeSeedStatusContent + " > " + guestWorkspace + "/" +
		claudeSeedStatusFile + "\necho journeys-status\n"
	// A hook that needs node, for which the seed offers to create the project
	// Dockerfile.
	claudeSeedNodeRelPath = ".claude/hooks/journeys-node.js"
	claudeSeedNodeCommand = "node ~/" + claudeSeedNodeRelPath
	claudeSeedNodeFile    = "journeys-node.txt"
	claudeSeedNodeContent = "imported-node-hook-ran"
	claudeSeedNodeScript  = "require('fs').writeFileSync('" + guestWorkspace + "/" + claudeSeedNodeFile +
		"', '" + claudeSeedNodeContent + "')\n"
	// The questions, each complete once its last words show.
	claudeSeedNodeQuestion = "your team gets node in the image too."
	hookQuestion           = "Import these hooks?"
)

// A hook the user declines when asked hook by hook, so it is neither imported
// nor run.
const (
	claudeSeedDeclinedFile    = "journeys-declined.txt"
	claudeSeedDeclinedCommand = "printf declined-hook-ran > " + guestWorkspace + "/" + claudeSeedDeclinedFile
)

// claudeSeedRunnableHooks counts the host settings' hooks that can run, each of
// which the user is asked about.
const claudeSeedRunnableHooks = 8

// The project's own claude-code settings, which the import never sees: a
// PreToolUse check whose program is missing from the sandbox.
const (
	claudeSeedProjectSettings = ".claude/settings.json"
	claudeSeedMissingProgram  = "journeys-missing-check"
	// What claude-code shows when a PreToolUse hook fails without blocking.
	claudeSeedHookErrorShown = claudeSeedMissingProgram + ": not found"
)

// The files the later session's shell commands create: the guard refuses the
// one naming the first and lets the other through.
const (
	claudeSeedForbiddenFile = "journeys-forbidden.txt"
	claudeSeedAllowedFile   = "journeys-allowed.txt"
)

// The file the later session's turn writes, which triggers the imported hook.
const (
	claudeSeedTurnFile    = "journeys-hook-turn.txt"
	claudeSeedTurnContent = "written by the turn that runs the hook"
	claudeSeedTurnPrompt  = "journeys strict seed turn"
	// The turn file as the formatter leaves it.
	claudeSeedFormattedContent = "formatted by the turn that runs the hook"
	claudeSeedForbiddenPrompt  = "journeys forbidden command turn"
	claudeSeedAllowedPrompt    = "journeys allowed command turn"
)

// claudeSeedNotifyClient labels the fake notifier of the later session.
const claudeSeedNotifyClient = "hook"

// claudeSeedHostConfig is the host settings the claude-code adapter declares,
// with the journey's hooks added.
func claudeSeedHostConfig(c *Context) (map[string]string, error) {
	files := c.Harness.Learn.HostConfig("")
	var settings map[string]any
	if err := json.Unmarshal([]byte(files[claudeSeedSettingsRelPath]), &settings); err != nil {
		return nil, fmt.Errorf("decode the adapter's %s: %w", claudeSeedSettingsRelPath, err)
	}
	hook := func(matcher, command string) []any {
		return []any{map[string]any{
			"matcher": matcher,
			"hooks":   []any{map[string]any{"type": "command", "command": command}},
		}}
	}
	settings["hooks"] = map[string]any{
		"PostToolUse": []any{map[string]any{
			"matcher": "Write",
			"hooks": []any{
				map[string]any{"type": "command", "command": claudeSeedHookCommand},
				map[string]any{"type": "command", "command": claudeSeedDeclinedCommand},
				map[string]any{"type": "command", "command": claudeSeedFormatterCommand},
				map[string]any{"type": "command", "command": claudeSeedNodeCommand},
			},
		}},
		"PreToolUse": slices.Concat(
			hook("Bash", claudeSeedGuardCommand), hook("NotebookEdit", claudeSeedToolingCommand)),
		"SessionStart": hook("", claudeSeedContextCommand),
		"Notification": hook("", claudeSeedHostCommand),
		"Stop":         hook("", claudeSeedNotifyCommand),
	}
	settings["statusLine"] = map[string]any{"type": "command", "command": claudeSeedStatusCommand}
	files[claudeSeedSettingsRelPath] = mustJSON(settings)
	files[claudeSeedFormatterRelPath] = claudeSeedFormatter
	files[claudeSeedGuardRelPath] = claudeSeedGuard
	files[claudeSeedContextRelPath] = claudeSeedContext
	files[claudeSeedNodeRelPath] = claudeSeedNodeScript
	files[claudeSeedToolingRelPath] = claudeSeedTooling
	files[claudeSeedStatusRelPath] = claudeSeedStatusScript
	return files, nil
}

// strictClaudeSeedJourney drives the strict config transfer's claude-code seed
// (#821, #1370) in a real VM: with experimental.strict-config-transfer on, the
// first-run choice "Learn from my host setup" imports a host settings.json that
// holds a model and a literal key. The managed settings.json keeps the model and
// holds the key only as the ${ANTHROPIC_API_KEY} placeholder, env.secret.yaml
// scopes the key to the Anthropic host and the x-api-key header, and the VM
// holds a value other than the key. The settings also define hooks
// (#1374): the seed offers those that can run in the sandbox, with their
// scripts, warns about the host variable and program one of them will miss,
// and leaves out the one that needs the host desktop. The user chooses hook by
// hook and declines one, which is not imported. The status line, a program the
// summary leaves out, is switched on there and comes with its script. A later session
// against the stub shows that claude-code runs the imported hooks without
// asking: a formatter on PostToolUse, a command guard on PreToolUse, a context
// hook on SessionStart, a hook run by node, for which a project Dockerfile is
// created on request, and notify-send on Stop, which reaches the host's notifier. The
// project's own settings add a PreToolUse check whose program is missing, which
// must not block.
var strictClaudeSeedJourney = Journey{
	Name:      "strict-claude-seed",
	Harnesses: []string{claudeCodeAgentName},
	LearnMode: true,
	// Only the host is reachable, so the key the session holds never goes to
	// the real Anthropic API.
	Network: hostNetwork,
	Steps: []Step{
		Given(stepClearNodeDockerfile("strictclaudeseed")),
		And(StepOwnProject("strictclaudeseed")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedHostConfig(claudeSeedHostConfig)),
		When(StepLaunch("run")),
		Then(StepAssertFirstRunOffered(firstrun.ChoiceLearnFromHost)),
		When(StepChooseFirstRun(firstrun.ChoiceLearnFromHost)),
		When(StepAcceptHostCopyGate()),
		Then(StepAssertHookOffer()),
		When(StepChooseHooksOneByOne(claudeSeedRunnableHooks, claudeSeedDeclinedCommand)),
		Then(StepAssertNodeOffer()),
		When(StepAcceptNodeOffer()),
		When(StepSwitchOnInImportSummary("statusLine")),
		Then(StepAcceptImportSummary("model", claudeSeedKeyEnvVar, "stored as a secret for "+claudeSeedKeyHost,
			"copies its script "+claudeSeedStatusCommand)),
		And(StepAnswerHomeVolumeOffer()),
		And(StepExitHarnessSetup()),
		Then(StepAssertClaudeAsksToApproveTheKey()),
		When(StepApproveClaudeKey()),
		Then(StepWaitReady()),
		And(StepAssertClaudeSeedScope()),
		And(StepAssertVMKeyIsThePlaceholder()),
		When(StepQuit()),
		And(StepChooseExit(exitSaveAllKey)),
		And(StepStopVM()),
		And(StepConfigureLauncherEnv()),
		And(StepClearProjectFixture(claudeSeedHookFile)),
		And(StepClearProjectFixture(claudeSeedDeclinedFile)),
		And(StepClearProjectFixture(claudeSeedAllowedFile)),
		And(StepClearProjectFixture(claudeSeedForbiddenFile)),
		And(StepClearProjectFixture(claudeSeedStatusFile)),
		And(stepWriteProjectHookSettings()),
		And(StepClearProjectFixture(claudeSeedNodeFile)),
		// The journey launches with --no-rebuild, which would keep the image
		// without node.
		And(stepBuildProjectImage()),
		And(StepScriptWriteFile(claudeSeedTurnFile, claudeSeedTurnContent)),
		And(StepFakeDesktopNotifier(claudeSeedNotifyClient)),
		When(StepLaunch("run", "--notify", "desktop")),
		// The adapter's home seed rewrites claude-code's state on each run, so
		// it asks about the key again.
		Then(StepAssertClaudeAsksToApproveTheKey()),
		When(StepApproveClaudeKey()),
		Then(StepWaitReady()),
		When(StepSendPrompt(claudeSeedTurnPrompt)),
		Then(StepAssertStubServed()),
		And(StepAssertSentToModel("the session-start hook's context", claudeSeedContextText)),
		And(StepAssertProjectFile(claudeSeedTurnFile, claudeSeedFormattedContent)),
		And(StepAssertProjectFile(claudeSeedHookFile, claudeSeedHookContent)),
		And(StepAssertProjectFile(claudeSeedNodeFile, claudeSeedNodeContent)),
		And(StepAssertNoProjectFile(claudeSeedDeclinedFile)),
		And(StepAssertProjectFile(claudeSeedStatusFile, claudeSeedStatusContent)),
		And(StepAssertNotified(claudeSeedNotifyClient, claudeSeedNotifyTitle)),
		And(StepAssertReplyShown()),
		When(StepScriptShellCommand("touch " + claudeSeedForbiddenFile)),
		And(StepSendPrompt(claudeSeedForbiddenPrompt)),
		Then(StepAssertReplyShown()),
		And(StepAssertSentToModel("the guard's refusal", claudeSeedGuardReason)),
		And(StepAssertNoProjectFile(claudeSeedForbiddenFile)),
		When(StepScriptShellCommand("touch " + claudeSeedAllowedFile)),
		And(StepSendPrompt(claudeSeedAllowedPrompt)),
		Then(StepAssertReplyShown()),
		And(StepAssertProjectFile(claudeSeedAllowedFile, "")),
		And(StepAssertShown("the missing program is reported", claudeSeedHookErrorShown)),
		When(StepQuitToExit()),
	},
}

// stepWriteProjectHookSettings puts the project's own settings, with the hook
// whose program is missing, into the workspace.
func stepWriteProjectHookSettings() Step {
	name := "the project's own settings check commands with a program the sandbox lacks"
	return Step{Name: name, Run: func(c *Context) error {
		if err := os.MkdirAll(
			filepath.Join(c.ProjectDir(), filepath.Dir(claudeSeedProjectSettings)),
			0o750,
		); err != nil {
			return fmt.Errorf("create the project's settings directory: %w", err)
		}
		settings := mustJSON(map[string]any{"hooks": map[string]any{"PreToolUse": []any{map[string]any{
			"matcher": "Bash",
			"hooks":   []any{map[string]any{"type": "command", "command": claudeSeedMissingProgram}},
		}}}})
		return writeProjectFixture(c.Root, c.ProjectDir(), claudeSeedProjectSettings, []byte(settings))
	}}
}

// stepClearNodeDockerfile removes the Dockerfile an earlier run's accepted node
// offer left in the journey's reused project.
func stepClearNodeDockerfile(label string) Step {
	name := "the project holds no Dockerfile left by a previous run"
	return Step{Name: name, Run: func(c *Context) error {
		project := driver.ProjectDir(c.Root, c.Agent+"-"+label)
		if _, err := os.Stat(project); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return clearProjectFixture(
			c.Root,
			project,
			filepath.Join(configpaths.ProjectConfigDir, configpaths.DockerFileName),
		)
	}}
}

// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="a time budget for a real image build"
const imageBuildTimeout = 10 * time.Minute

// stepBuildProjectImage builds the project's runner image as a run without
// --no-rebuild would.
func stepBuildProjectImage() Step {
	return Step{Name: "the project's image is built with the added node", Run: func(c *Context) error {
		ctx, cancel := context.WithTimeout(context.Background(), c.scaled(imageBuildTimeout))
		defer cancel()
		argv := commandArgv(c.Binary, []string{"build"}, c.Agent)
		build := exec.CommandContext(ctx, argv[0], argv[1:]...)
		build.Dir = c.ProjectDir()
		//testenv:allow the journey launcher runs under the host environment it isolates from
		build.Env = commandEnv(c, os.Environ())
		if output, err := build.CombinedOutput(); err != nil {
			return fmt.Errorf("build the project image: %w\n%s", err, output)
		}
		return nil
	}}
}

// StepSwitchOnInImportSummary waits for the import summary and switches the
// setting named, which it leaves out, to be taken over.
func StepSwitchOnInImportSummary(name string) Step {
	return Step{Name: "the user switches on " + name + " in the import summary", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err := ses.WaitForMarker(importSummaryClosing, c.scaled(secretOfferTimeout)); err != nil {
			return fmt.Errorf("the import summary was not asked: %w", err)
		}
		number, numberErr := summaryNumber(driver.StripANSI(ses.Output()), name)
		if numberErr != nil {
			return fmt.Errorf("%w:\n%s", numberErr, ses.OutputTail())
		}
		if err := answerAndWait(c, ses, "c", "Numbers to switch"); err != nil {
			return fmt.Errorf("switching %s on: %w", name, err)
		}
		return answerAndWait(c, ses, number, importSummaryClosing)
	}}
}

// answerAndWait writes line and waits for marker to show in what follows.
func answerAndWait(c *Context, ses *driver.Session, line, marker string) error {
	asked := len(ses.Output())
	if err := writeLine(c, line); err != nil {
		return err
	}
	_, err := waitForFirstMarker(ses, []string{marker}, asked, c.scaled(secretOfferTimeout))
	return err
}

// summaryNumber is the number the import summary lists the setting under.
func summaryNumber(summary, name string) (string, error) {
	listed := regexp.MustCompile(`(?m)^\s*(\d+)\s+` + regexp.QuoteMeta(name) + `\s`).FindStringSubmatch(summary)
	if listed == nil {
		return "", fmt.Errorf("the import summary does not number %s", name)
	}
	return listed[1], nil
}

// StepAssertNodeOffer waits for the question to add node to the image and
// checks that it names the hook that needs it.
func StepAssertNodeOffer() Step {
	return AsCheck(Step{Name: "the seed offers to add node to the image", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err := ses.WaitForMarker(claudeSeedNodeQuestion, c.scaled(secretOfferTimeout)); err != nil {
			return fmt.Errorf("adding node was not offered: %w", err)
		}
		if !strings.Contains(driver.StripANSI(ses.Output()), claudeSeedNodeCommand) {
			return fmt.Errorf("the offer does not name %q:\n%s", claudeSeedNodeCommand, ses.OutputTail())
		}
		return nil
	}})
}

// StepAcceptNodeOffer answers that question with yes.
func StepAcceptNodeOffer() Step {
	return Step{Name: "the user adds node to the image", Run: func(c *Context) error {
		if _, err := session(c); err != nil {
			return err
		}
		return writeLine(c, "y")
	}}
}

// StepAssertHookOffer waits for the seed's hook question and checks that it
// names the hook that can run as importable and the other one as left out.
func StepAssertHookOffer() Step {
	return AsCheck(Step{Name: "the seed offers only the hook that can run in the sandbox", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err := ses.WaitForMarker(hookQuestion, c.scaled(secretOfferTimeout)); err != nil {
			return fmt.Errorf("the hook offer was not asked: %w", err)
		}
		if err := hookOfferProblem(driver.StripANSI(ses.Output())); err != nil {
			return fmt.Errorf("%w:\n%s", err, ses.OutputTail())
		}
		return nil
	}})
}

// hookOfferProblem reports what the hook question gets wrong: the left-out
// hook has to come before the list of the hooks that can run, and the runnable
// one after it.
func hookOfferProblem(prompt string) error {
	// Without the heading nothing follows it, so the last check reports it.
	left, runnable, _ := strings.Cut(prompt, "These can run there:")
	if !strings.Contains(left, "These cannot run in the sandbox") || !strings.Contains(left, claudeSeedHostCommand) {
		return fmt.Errorf("the hook offer does not list %q as left out", claudeSeedHostCommand)
	}
	for _, command := range []string{claudeSeedHookCommand, claudeSeedFormatterCommand} {
		if !strings.Contains(runnable, command) || !strings.Contains(runnable, "Import these hooks?") {
			return fmt.Errorf("the hook offer does not ask about %q", command)
		}
	}
	// The terminal ends its lines with a carriage return.
	if !strings.Contains(strings.ReplaceAll(runnable, "\r", ""), claudeSeedToolingWarnings) {
		return fmt.Errorf("the hook offer does not warn about what %q lacks", claudeSeedToolingCommand)
	}
	return nil
}

// StepChooseHooksOneByOne has the user decide on each of the runnable hooks, and
// decline the one that runs declinedCommand.
func StepChooseHooksOneByOne(runnable int, declinedCommand string) Step {
	return Step{Name: "the user imports all hooks but one, asked one by one", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		answer := "c"
		for range runnable {
			asked := len(ses.Output())
			if err := writeLine(c, answer); err != nil {
				return err
			}
			if _, err := waitForFirstMarker(ses, []string{"[y/N]"}, asked, c.scaled(secretOfferTimeout)); err != nil {
				return fmt.Errorf("a hook was not asked about: %w", err)
			}
			answer = hookAnswer(string(ses.Output()[asked:]), declinedCommand)
		}
		return writeLine(c, answer)
	}}
}

// hookAnswer is the user's answer to the question about one hook.
func hookAnswer(question, declinedCommand string) string {
	if strings.Contains(driver.StripANSI([]byte(question)), declinedCommand) {
		return "n"
	}
	return "y"
}

// StepAssertClaudeSeedScope asserts the per-slug scope the seed wrote: the
// managed settings.json carries the model and the key's placeholder but never
// its value, and env.secret.yaml scopes the key to the Anthropic host and the
// x-api-key header.
func StepAssertClaudeSeedScope() Step {
	return AsCheck(Step{
		Name: "the per-slug scope holds the model, the key's placeholder and the scoped secret",
		Run: func(c *Context) error {
			dir, err := journeyScopeDir(c)
			if err != nil {
				return err
			}
			want := scopeExpectation{
				envVar:       claudeSeedKeyEnvVar,
				value:        claudeSeedKeyValue,
				hosts:        []string{claudeSeedKeyHost},
				headerFields: []string{"x-api-key"},
				configKeys:   []string{claudeSeedModelName},
				placeholder:  true,
			}
			if err = assertManagedConfig(dir, claudeCodeAgentName, want); err != nil {
				return err
			}
			text, err := managedConfigText(dir, claudeCodeAgentName)
			if err != nil {
				return err
			}
			if strings.Contains(text, claudeSeedKeyValue) {
				return fmt.Errorf("the managed settings hold the key value:\n%s", text)
			}
			if !strings.Contains(text, claudeSeedToolingCommand) {
				return fmt.Errorf("the hook the offer warned about is not imported:\n%s", text)
			}
			if strings.Contains(text, claudeSeedDeclinedFile) {
				return fmt.Errorf("the declined hook is imported:\n%s", text)
			}
			if err = assertSecretScope(dir, want); err != nil {
				return err
			}
			return assertSecretDeclaration(dir)
		},
	})
}

// assertSecretDeclaration checks env.secret.yaml declares the key with its
// value and the exact placeholder settings.json references; with another
// placeholder the runtime would hand the VM a value the file does not name.
func assertSecretDeclaration(dir string) error {
	path := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: dir}.EnvSecretYAMLFile()
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	var declared map[string]envsecret.SecretSpec
	if err = yaml.Unmarshal(data, &declared); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	secret := declared[claudeSeedKeyEnvVar]
	if secret.Value != claudeSeedKeyValue {
		return fmt.Errorf("env.secret.yaml does not hold the host key as %s's value", claudeSeedKeyEnvVar)
	}
	if want := envsecret.PlaceholderFor(claudeSeedKeyEnvVar); secret.Placeholder != want {
		return fmt.Errorf(
			"env.secret.yaml gives %s the placeholder %q, want %q",
			claudeSeedKeyEnvVar,
			secret.Placeholder,
			want,
		)
	}
	return nil
}

// StepAssertVMKeyIsThePlaceholder asserts the VM's key variable holds exactly
// the placeholder the managed settings reference, from a shell beside the agent.
func StepAssertVMKeyIsThePlaceholder() Step {
	return AsCheck(Step{Name: "the VM's key variable is the placeholder, not the key", Run: func(c *Context) error {
		placeholder := envsecret.PlaceholderFor(claudeSeedKeyEnvVar)
		code, ses, err := runInShellAside(c, "test \"$"+claudeSeedKeyEnvVar+"\" = "+shellQuote(placeholder))
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf(
				"%s in the VM is not %s (exit %d): %s",
				claudeSeedKeyEnvVar,
				placeholder,
				code,
				ses.OutputTail(),
			)
		}
		return nil
	}})
}

// StepAssertClaudeAsksToApproveTheKey waits for claude-code's first-start
// question about the key in its environment and checks it shows the key only
// by its placeholder, never the seeded value.
func StepAssertClaudeAsksToApproveTheKey() Step {
	return AsCheck(Step{Name: "claude-code asks whether to use the seeded key", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		approval := claudeKeyApproval()
		if err := ses.WaitForMarker(approval.Marker, c.scaled(driver.TuiReadyTimeout)); err != nil {
			return fmt.Errorf("claude-code did not ask about the key: %w", err)
		}
		if strings.Contains(driver.StripANSI(ses.Output()), claudeSeedKeyValue) {
			return errors.New("claude-code's question shows the key value")
		}
		return nil
	}})
}

// StepApproveClaudeKey answers that question with Yes, as the env-route journey
// does: select and confirm are sent apart, each after the dialog settled.
func StepApproveClaudeKey() Step {
	return Step{Name: "the user lets claude-code use the key", Run: func(c *Context) error {
		return approveEnvLoginKey(c, claudeKeyApproval(), c.Spec.ReadyMarker, c.scaled(c.Spec.ReadyTimeout()))
	}}
}

// claudeKeyApproval is the dialog claude-code shows for a key in its
// environment, as the env-route journey drives it.
func claudeKeyApproval() keyApproval {
	return exposedLoginKeys[claudeCodeAgentName].envRoute.Approval
}

// claudeSubscriptionLoginStoreRelPath is the file claude-code keeps a
// subscription login's OAuth tokens in on the host.
const claudeSubscriptionLoginStoreRelPath = ".claude/.credentials.json"

// The synthetic OAuth tokens of the host's subscription login, recognisable so
// a leak check can search for them.
const (
	claudeSubscriptionAccessToken  = "sk-ant-oat01-journeysSyntheticAccessNeverReal0123"
	claudeSubscriptionRefreshToken = "sk-ant-ort01-journeysSyntheticRefreshNeverReal0123"
	claudeSubscriptionLoginStore   = `{"claudeAiOauth": {"accessToken": "` + claudeSubscriptionAccessToken +
		`", "refreshToken": "` + claudeSubscriptionRefreshToken + `", "subscriptionType": "max"}}` + "\n"
)

// claudeSubscriptionHostConfig is the host of a user on a claude subscription:
// settings that name only a model, and the login store beside them.
func claudeSubscriptionHostConfig(*Context) (map[string]string, error) {
	return map[string]string{
		claudeSeedSettingsRelPath:           `{"model": "` + claudeSeedModelName + "\"}\n",
		claudeSubscriptionLoginStoreRelPath: claudeSubscriptionLoginStore,
	}, nil
}

// strictClaudeSubscriptionSeedJourney is the strict claude-code seed for a user
// who signs in with a subscription instead of an API key: the seed imports the
// model, declares no secret and copies no login store, and claude-code starts
// without the API-key question, so the user signs in inside the VM.
var strictClaudeSubscriptionSeedJourney = Journey{
	Name:      "strict-claude-subscription-seed",
	Harnesses: []string{claudeCodeAgentName},
	LearnMode: true,
	Network:   hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("strictclaudesub")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedHostConfig(claudeSubscriptionHostConfig)),
		When(StepLaunch("run")),
		Then(StepAssertFirstRunOffered(firstrun.ChoiceLearnFromHost)),
		When(StepChooseFirstRun(firstrun.ChoiceLearnFromHost)),
		When(StepAcceptHostCopyGate()),
		Then(StepAcceptImportSummary("model")),
		And(StepAnswerHomeVolumeOffer()),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		And(StepAssertClaudeSubscriptionScope()),
		And(StepAssertVMHoldsNoSubscriptionLogin()),
		When(StepQuit()),
		And(StepChooseExit(exitSaveAllKey)),
	},
}

// StepAssertClaudeSubscriptionScope asserts the seed kept the model, wrote no
// key reference and no secret, and left the login store out of the scope.
func StepAssertClaudeSubscriptionScope() Step {
	return AsCheck(Step{
		Name: "the per-slug scope holds the model, no key and no login store",
		Run: func(c *Context) error {
			dir, err := journeyScopeDir(c)
			if err != nil {
				return err
			}
			text, err := managedConfigText(dir, claudeCodeAgentName)
			if err != nil {
				return err
			}
			if !strings.Contains(text, claudeSeedModelName) {
				return fmt.Errorf("the managed settings do not carry the model:\n%s", text)
			}
			if strings.Contains(text, claudeSeedKeyEnvVar) {
				return fmt.Errorf("the managed settings reference a key:\n%s", text)
			}
			if _, err = os.Stat(filepath.Join(dir, "env.secret.yaml")); !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("the seed declared a secret for a user with no key (stat: %w)", err)
			}
			if err = assertScopeHoldsNoSubscriptionToken(dir); err != nil {
				return err
			}
			return StepAssertScopeExcludesHostLoginStore().Run(c)
		},
	})
}

// assertScopeHoldsNoSubscriptionToken walks the per-slug scope: no file may
// hold either OAuth token of the host's login.
func assertScopeHoldsNoSubscriptionToken(dir string) error {
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return fmt.Errorf("read %s: %w", path, readErr)
		}
		for _, token := range []string{claudeSubscriptionAccessToken, claudeSubscriptionRefreshToken} {
			if strings.Contains(string(data), token) {
				return fmt.Errorf("%s holds a token of the host's login", path)
			}
		}
		return nil
	})
}

// StepAssertVMHoldsNoSubscriptionLogin asserts the host's login did not travel
// into the VM, from a shell beside the running agent: neither its file nor
// either token anywhere in the home's claude-code state.
func StepAssertVMHoldsNoSubscriptionLogin() Step {
	return AsCheck(Step{Name: "the VM holds no copy of the host's login", Run: func(c *Context) error {
		command := "test ! -e ~/" + claudeSubscriptionLoginStoreRelPath + " && ! grep -rqF" +
			" -e " + shellQuote(claudeSubscriptionAccessToken) + " -e " + shellQuote(claudeSubscriptionRefreshToken) +
			" ~/.claude ~/.claude.json ~/.config 2>/dev/null"
		code, ses, err := runInShellAside(c, command)
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf(
				"the VM holds %s (exit %d): %s",
				claudeSubscriptionLoginStoreRelPath,
				code,
				ses.OutputTail(),
			)
		}
		return nil
	}})
}
