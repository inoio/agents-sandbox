package journeys

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

const (
	newProviderSecret  = "sk-ant-journeysNewProviderNeverReal012345"
	newProviderModel   = "claude-opus-5-5"
	newProviderBaseURL = "https://api.anthropic.com"
	// newProviderBaseURLPattern is newProviderBaseURL escaped for grep -E.
	newProviderBaseURLPattern = `https://api\.anthropic\.com`
	claudeEnvVar              = "ANTHROPIC_AUTH_TOKEN"
	codexEnvVar               = "ANTHROPIC_API_KEY"
	claudeGuestConfig         = guestHome + "/.claude/settings.json"
	codexGuestConfig          = guestHome + "/.codex/config.toml"
)

// strictNewProviderJourney saves a new provider with its key and model as one
// asked choice, then checks the saved config and secret in a fresh home.
var strictNewProviderJourney = Journey{
	Name:      "strict-new-provider",
	Harnesses: []string{claudeCodeAgentName, codexAgentName},
	LearnMode: true,
	Network:   hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("strictnewprovider")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepConfigureLauncherEnv()),
		When(StepLaunch("run", "--learn")),
		When(StepAcceptHostCopyGate()),
		And(StepAnswerHomeVolumeOffer()),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		When(StepWriteNewProviderInGuest()),
		And(StepQuit()),
		And(StepChooseExitAndSaveNewProvider()),
		Then(StepAssertNewProviderSaved()),
		And(StepPlantOldHomeSentinel()),
		When(StepStopVM()),
		And(StepResetHomeVolume()),
		And(StepLaunch("run")),
		Then(StepWaitReady()),
		And(StepAssertNewProviderInNewHome()),
		When(StepQuitToExit()),
	},
}

// StepWriteNewProviderInGuest writes a new provider, key and model into the
// running agent's guest config.
func StepWriteNewProviderInGuest() Step {
	return Step{Name: "the session configures a new provider with its key and model", Run: func(c *Context) error {
		switch c.Agent {
		case claudeCodeAgentName:
			content := `{"env":{"` + claudeEnvVar + `":"` + newProviderSecret + `","ANTHROPIC_BASE_URL":"` +
				newProviderBaseURL + `"},"model":"` + newProviderModel + `"}`
			return changeGuestConfig(c, runInShellAside,
				"mkdir -p ~/.claude && "+shellWriteLine(content, ".claude/settings.json"))
		case codexAgentName:
			command := "sed -i -E " +
				shellQuote(`s/^model = .*/model = "`+newProviderModel+`"/`) + " " + shellQuote(codexGuestConfig) +
				" && sed -i -E " +
				shellQuote(
					`s/^model_provider = .*/model_provider = "anthropic"/`,
				) + " " + shellQuote(codexGuestConfig) +
				" && printf '%s\n' " + shellQuote("\n[model_providers.anthropic]\nname = \"Anthropic\"\nbase_url = \""+
				newProviderBaseURL+"/v1\"\nexperimental_bearer_token = \""+newProviderSecret+"\"\n") +
				" >> " + shellQuote(codexGuestConfig)
			return changeGuestConfig(c, runInShellAside, command)
		default:
			return fmt.Errorf("strict-new-provider has no guest config step for %s", c.Agent)
		}
	}}
}

// StepChooseExitAndSaveNewProvider answers the learn exit prompt, applies any
// other findings, then switches the new provider's one selection line on and
// accepts.
func StepChooseExitAndSaveNewProvider() Step {
	return Step{
		Name: "the user answers the exit prompt and saves the new provider selection",
		Run: func(c *Context) error {
			ses, err := session(c)
			if err != nil {
				return err
			}
			// gomutants:disable-next-line STATEMENT_REMOVE,BRANCH_IF reason="a write to a live child pty does not fail; a failing write cannot be staged"
			if err = writeLine(c, exitReviewKey); err != nil {
				return err
			}
			budget := scaled(driver.ExitSaveTimeout)
			offset := 0
			if err := pollUntil(budget, driver.QuitPressInterval, func() (bool, error) {
				visible := driver.MarkerText(string(ses.Output()))
				if strings.Contains(visible, driver.MarkerText(saveSelectionPromptMarker)) {
					return true, nil
				}
				return answerPromptTick(ses, &offset, "", []learnPrompt{applyChangePrompt})
			}, func() error {
				return fmt.Errorf("no managed-config selection appeared; output: %s", ses.OutputTail())
			}); err != nil {
				return err
			}
			if ses.HasExited() {
				return errors.New("the launcher exited before the managed-config selection")
			}
			if err := switchManagedConfigSelection(c, ses, "1", nil, budget); err != nil {
				return err
			}
			// gomutants:disable-next-line STATEMENT_REMOVE,BRANCH_IF reason="a write to a live child pty does not fail; a failing write cannot be staged"
			if err := writeLine(c, saveSelectionAcceptKey); err != nil {
				return err
			}
			return waitForLauncherExit(ses, budget)
		},
	}
}

// StepAssertNewProviderSaved asserts the per-slug managed config and secret
// hold the new provider's key, endpoint and model.
func StepAssertNewProviderSaved() Step {
	return AsCheck(
		Step{Name: "the per-slug config holds the new provider, its key and its model", Run: func(c *Context) error {
			dir, err := journeyScopeDir(c)
			if err != nil {
				return err
			}
			specs := envsecret.ParseSecretSpecYAML(
				filepath.Join(dir, configpaths.EnvSecretFileName+".yaml"), termio.DiscardLogger())
			agentDir := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: dir}.
				AgentConfigDir(agentConfigDirName(c.Agent))
			switch c.Agent {
			case claudeCodeAgentName:
				spec, ok := specs[claudeEnvVar]
				if !ok {
					return fmt.Errorf("the per-slug secret file holds no %s: %v", claudeEnvVar, specs)
				}
				return assertClaudeNewProviderSaved(agentDir, spec)
			case codexAgentName:
				spec, ok := specs[codexEnvVar]
				if !ok {
					return fmt.Errorf("the per-slug secret file holds no %s: %v", codexEnvVar, specs)
				}
				return assertCodexNewProviderSaved(agentDir, spec)
			default:
				return fmt.Errorf("strict-new-provider has no saved-config assertion for %s", c.Agent)
			}
		}},
	)
}

func newProviderSecretProblem(spec envsecret.SecretSpec) string {
	if spec.Value != newProviderSecret {
		return "the stored secret holds another value"
	}
	if len(spec.Hosts) != 1 || spec.Hosts[0] != "api.anthropic.com" {
		return fmt.Sprintf("the stored secret hosts are %v, want api.anthropic.com", spec.Hosts)
	}
	return ""
}

func assertClaudeNewProviderSaved(agentDir string, spec envsecret.SecretSpec) error {
	if problem := newProviderSecretProblem(spec); problem != "" {
		return fmt.Errorf("%s", problem)
	}
	content, err := os.ReadFile(filepath.Join(agentDir, "settings.json"))
	if err != nil {
		return fmt.Errorf("read the managed settings: %w", err)
	}
	saved, err := configdecode.Decode(configdecode.FormatJSON, content)
	if err != nil {
		return fmt.Errorf("parse the managed settings: %w", err)
	}
	if saved["model"] != newProviderModel {
		return fmt.Errorf("the managed settings hold model %v", saved["model"])
	}
	env, _ := saved["env"].(map[string]any)
	if env[claudeEnvVar] != "${"+claudeEnvVar+"}" || env["ANTHROPIC_BASE_URL"] != newProviderBaseURL {
		return fmt.Errorf("the managed settings hold env %v", env)
	}
	if len(spec.HeaderFields) != 1 || spec.HeaderFields[0] != "authorization" {
		return fmt.Errorf("the stored secret header fields are %v, want authorization", spec.HeaderFields)
	}
	return nil
}

func assertCodexNewProviderSaved(agentDir string, spec envsecret.SecretSpec) error {
	if problem := newProviderSecretProblem(spec); problem != "" {
		return fmt.Errorf("%s", problem)
	}
	content, err := os.ReadFile(filepath.Join(agentDir, "config.toml"))
	if err != nil {
		return fmt.Errorf("read the managed config: %w", err)
	}
	saved, err := configdecode.Decode(configdecode.FormatTOML, content)
	if err != nil {
		return fmt.Errorf("parse the managed config: %w", err)
	}
	if saved["model"] != newProviderModel || saved["model_provider"] != "anthropic" {
		return fmt.Errorf("the managed config holds %v and %v", saved["model"], saved["model_provider"])
	}
	providers, _ := saved["model_providers"].(map[string]any)
	provider, _ := providers["anthropic"].(map[string]any)
	if provider["base_url"] != newProviderBaseURL+"/v1" || provider["env_key"] != codexEnvVar {
		return fmt.Errorf("the managed config holds provider %v", provider)
	}
	if len(spec.HeaderFields) != 1 || spec.HeaderFields[0] != "authorization" {
		return fmt.Errorf("the stored secret header fields are %v, want authorization", spec.HeaderFields)
	}
	return nil
}

func agentConfigDirName(agent string) string {
	if agent == claudeCodeAgentName {
		return "claude"
	}
	return agent
}

// StepAssertNewProviderInNewHome checks the restarted VM has no old-home
// sentinel and holds the saved new provider config.
func StepAssertNewProviderInNewHome() Step {
	return stepAssertNewProviderInNewHomeWithRunner(runInShellAside)
}

func stepAssertNewProviderInNewHomeWithRunner(runShell worktreeShellRunner) Step {
	return AsCheck(Step{
		Name: "the VM's new home has no old-home sentinel and holds the saved new provider config",
		Run: func(c *Context) error {
			var command string
			switch c.Agent {
			case claudeCodeAgentName:
				path := shellQuote(claudeGuestConfig)
				command = "test ! -e " + shellQuote(oldHomeSentinelPath) + " && test -f " + path +
					" && grep -qF " + shellQuote(`"model": "`+newProviderModel+`"`) + " " + path +
					" && grep -qF " + shellQuote(`"`+claudeEnvVar+`": "${`+claudeEnvVar+`}"`) + " " + path +
					" && grep -qF " + shellQuote(`"ANTHROPIC_BASE_URL": "`+newProviderBaseURL+`"`) + " " + path +
					" && ! grep -Fq " + shellQuote(newProviderSecret) + " " + path
			case codexAgentName:
				path := shellQuote(codexGuestConfig)
				section := "sed -n " +
					shellQuote(`/^[[:space:]]*\[model_providers\.anthropic\][[:space:]]*$/,/^[[:space:]]*\[/p`) +
					" " + path
				command = "test ! -e " + shellQuote(oldHomeSentinelPath) + " && test -f " + path +
					" && grep -Eq " + shellQuote(`^model = ["']`+newProviderModel+`["']`) + " " + path +
					" && grep -Eq " + shellQuote(`^model_provider = ["']anthropic["']`) + " " + path +
					" && " + section + " | grep -Eq " +
					shellQuote(`^base_url = ["']`+newProviderBaseURLPattern+`/v1["']`) +
					" && " + section + " | grep -Eq " +
					shellQuote(`^env_key = ["']`+codexEnvVar+`["']`) +
					" && ! grep -Fq " + shellQuote(newProviderSecret) + " " + path
			default:
				return fmt.Errorf("strict-new-provider has no new-home check for %s", c.Agent)
			}
			return requireShellSuccess(c, runShell, command,
				"checking the new home for no old-home sentinel and the saved new provider config")
		},
	})
}
