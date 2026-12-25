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
	// A hook calling a script of the host, which travels with it.
	claudeSeedScriptRelPath = ".claude/hooks/journeys-script.sh"
	claudeSeedScriptCommand = "~/" + claudeSeedScriptRelPath
	claudeSeedScriptFile    = "journeys-script.txt"
	claudeSeedScriptContent = "imported-script-ran"
	claudeSeedScript        = "#!/bin/sh\nprintf " + claudeSeedScriptContent +
		" > " + guestWorkspace + "/" + claudeSeedScriptFile + "\n"
	// A hook that needs node, which the seed offers to add to the image.
	claudeSeedNodeRelPath = ".claude/hooks/journeys-node.js"
	claudeSeedNodeCommand = "node ~/" + claudeSeedNodeRelPath
	claudeSeedNodeFile    = "journeys-node.txt"
	claudeSeedNodeContent = "imported-node-hook-ran"
	claudeSeedNodeScript  = "require('fs').writeFileSync('" + guestWorkspace + "/" + claudeSeedNodeFile +
		"', '" + claudeSeedNodeContent + "')\n"
	// The questions, each complete once its last words show.
	claudeSeedNodeQuestion = "your team gets node in the image too."
	claudeSeedHookQuestion = "Import these hooks?"
)

// The file the later session's turn writes, which triggers the imported hook.
const (
	claudeSeedTurnFile    = "journeys-hook-turn.txt"
	claudeSeedTurnContent = "written by the turn that runs the hook"
	claudeSeedTurnPrompt  = "journeys strict seed turn"
)

// claudeSeedNotifyClient labels the fake notifier of the later session.
const claudeSeedNotifyClient = "hook"

// claudeSeedHostConfig is the host settings the claude-code adapter declares,
// with the journey's two hooks added.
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
				map[string]any{"type": "command", "command": claudeSeedScriptCommand},
				map[string]any{"type": "command", "command": claudeSeedNodeCommand},
			},
		}},
		"Notification": hook("", claudeSeedHostCommand),
		"Stop":         hook("", claudeSeedNotifyCommand),
	}
	files[claudeSeedSettingsRelPath] = mustJSON(settings)
	files[claudeSeedScriptRelPath] = claudeSeedScript
	files[claudeSeedNodeRelPath] = claudeSeedNodeScript
	return files, nil
}

// strictClaudeSeedJourney drives the strict config transfer's claude-code seed
// (#821, #1370) in a real VM: with experimental.strict-config-transfer on, the
// first-run choice "Learn from my host setup" imports a host settings.json that
// holds a model and a literal key. The managed settings.json keeps the model and
// holds the key only as the ${ANTHROPIC_API_KEY} placeholder, env.secret.yaml
// scopes the key to the Anthropic host and the x-api-key header, and the VM
// holds a value other than the key. The settings also define four hooks
// (#1374): the seed offers the three that can run in the sandbox, one of them
// with its script, and leaves out
// the one that needs the host desktop. A later session against the stub shows
// that claude-code runs the imported hooks without asking, that node, added to the
// project Dockerfile on request, runs one of them, and that notify-send
// in one of them reaches the host's notifier.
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
		Then(StepAssertNodeOffer()),
		When(StepAcceptNodeOffer()),
		Then(StepAssertHookOffer()),
		When(StepAcceptHookOffer()),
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
		And(StepClearProjectFixture(claudeSeedScriptFile)),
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
		And(StepAssertProjectFile(claudeSeedTurnFile, claudeSeedTurnContent)),
		And(StepAssertProjectFile(claudeSeedHookFile, claudeSeedHookContent)),
		And(StepAssertProjectFile(claudeSeedScriptFile, claudeSeedScriptContent)),
		And(StepAssertProjectFile(claudeSeedNodeFile, claudeSeedNodeContent)),
		And(StepAssertNotified(claudeSeedNotifyClient, claudeSeedNotifyTitle)),
		When(StepQuitToExit()),
	},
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

const imageBuildTimeout = 10 * time.Minute

// stepBuildProjectImage builds the project's runner image as a run without
// --no-rebuild would.
func stepBuildProjectImage() Step {
	return Step{Name: "the project's image is built with the added node", Run: func(c *Context) error {
		ctx, cancel := context.WithTimeout(context.Background(), scaled(imageBuildTimeout))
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

// StepAssertNodeOffer waits for the question to add node to the image and
// checks that it names the hook that needs it.
func StepAssertNodeOffer() Step {
	return AsCheck(Step{Name: "the seed offers to add node to the image", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err := ses.WaitForMarker(claudeSeedNodeQuestion, scaled(secretOfferTimeout)); err != nil {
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
		if err := ses.WaitForMarker(claudeSeedHookQuestion, scaled(secretOfferTimeout)); err != nil {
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
	for _, command := range []string{claudeSeedHookCommand, claudeSeedScriptCommand} {
		if !strings.Contains(runnable, command) || !strings.Contains(runnable, "Import these hooks?") {
			return fmt.Errorf("the hook offer does not ask about %q", command)
		}
	}
	return nil
}

// StepAcceptHookOffer answers the hook question with yes.
func StepAcceptHookOffer() Step {
	return Step{Name: "the user imports the hooks", Run: func(c *Context) error {
		if _, err := session(c); err != nil {
			return err
		}
		return writeLine(c, "y")
	}}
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
		if err := ses.WaitForMarker(approval.Marker, scaled(driver.TuiReadyTimeout)); err != nil {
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
		return approveEnvLoginKey(c, claudeKeyApproval(), c.Spec.ReadyMarker, scaled(c.Spec.ReadyTimeout()))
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
