package journeys

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The strict seed journey's fixtures. The host config declares the two reviewed
// remote MCP servers and a custom formatter and a plugin the policy does not admit; the GitHub one keeps its token out of the file as an
// {env:NAME} reference, which the seed offers to create from the host variable
// of that name.
const (
	strictSeedTokenEnvVar = "JOURNEYS_GITHUB_PAT"
	// strictSeedTokenValue is synthetic and recognisable, so a leak check can
	// search for it.
	strictSeedTokenValue = "ghp_journeysSyntheticTokenNeverReal0123"
	strictSeedGitHubHost = "api.githubcopilot.com"
	strictSeedManaged    = "opencode2/opencode.jsonc"
	// secretOfferQuestion starts the seed's confirmation prompt for the
	// secrets a host config references but nothing declares.
	secretOfferQuestion = "references secrets that nothing declares"
	// secretOfferText is the prompt's last sentence, so once it shows the whole
	// prompt has arrived.
	secretOfferText = "Declining stores nothing"
	// secretOfferTimeout bounds the wait for that prompt, which follows the
	// first-run choice and the seed's reading of the host config.
	// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT,ARITHMETIC_BASE reason="a ceiling on the seed's wait, not a contract; no unit test can wait it out"
	secretOfferTimeout = 2 * time.Minute
	// importSummaryClosing is the last choice of the import summary, so once it
	// shows the whole summary has arrived.
	importSummaryClosing = "leave the config on your host"
	// pluginQuestion starts the question about the host config's plugin,
	// pluginQuestionClosing ends it, and pluginLossNotice says what leaving
	// the plugin out loses.
	pluginQuestion        = "import the plugin `journeys-plugin@1.0.0`?"
	pluginQuestionClosing = "It stays in your host config. [y/N]"
	pluginLossNotice      = "such as before a tool call, is then missing there"
)

// strictSeedHostConfig is the host opencode config: Context7, the GitHub
// server with its token as an {env:NAME} reference, a custom formatter, and a
// plugin.
func strictSeedHostConfig(*Context) (map[string]string, error) {
	return map[string]string{opencodeHostConfigRelPath: `{
  "mcp": {
    "servers": {
      "context7": {"type": "remote", "url": "https://mcp.context7.com/mcp", "oauth": false},
      "github": {
        "type": "remote",
        "url": "https://api.githubcopilot.com/mcp/",
        "oauth": false,
        "headers": {"Authorization": "Bearer {env:` + strictSeedTokenEnvVar + `}"}
      }
    }
  },
  "plugins": ["journeys-plugin@1.0.0"],
  "formatter": {"journeys": {"command": ["journeys-fmt", "$FILE"], "extensions": [".go"]}}
}
`}, nil
}

// strictSeedJourney drives the strict config transfer's seed (#1224, #1335,
// #1351) in a real VM: with experimental.strict-config-transfer on, the
// first-run choice "Learn from my host setup" imports a host config that holds
// the reviewed Context7 and GitHub servers. The GitHub token is an {env:NAME}
// reference no scope declares, so the seed offers to create the secret from the
// host variable. It then asks about the plugin and shows the import summary,
// which leaves out the formatter table (#1406, #1458); after the user creates
// the secret, leaves the plugin out and accepts the summary, the managed config lacks them and keeps the
// reference, the secret is scoped to the GitHub host and the Authorization
// header, and neither the managed config nor the VM sees the token value.
var strictSeedJourney = Journey{
	Name:      "strict-config-seed",
	Harnesses: []string{opencode2AgentName},
	LearnMode: true,
	Steps: []Step{
		Given(StepOwnProject("strictseed")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedHostConfig(strictSeedHostConfig)),
		And(StepSetHostEnv(strictSeedTokenEnvVar, strictSeedTokenValue)),
		When(StepLaunch("run")),
		Then(StepAssertFirstRunOffered(firstrun.ChoiceLearnFromHost)),
		When(StepChooseFirstRun(firstrun.ChoiceLearnFromHost)),
		When(StepAcceptHostCopyGate()),
		Then(StepAssertSecretOfferNamesNoValue()),
		When(StepAcceptSecretOffer()),
		Then(StepAssertPluginQuestion()),
		When(StepLeaveOutThePlugin()),
		Then(
			StepAcceptImportSummary(
				"mcp.servers.context7",
				"mcp.servers.github",
				"Leave out:",
				"your formatters do not run in the sandbox",
			),
		),
		And(StepAnswerHomeVolumeOffer()),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		And(StepAssertStrictSeedScope()),
		And(StepAssertVMHoldsOnlyAPlaceholderFor(strictSeedTokenEnvVar, strictSeedTokenValue)),
		When(StepQuit()),
		And(StepChooseExit(exitSaveAllKey)),
	},
}

// StepSetHostEnv sets a variable in the environment every later launcher
// invocation runs under: the host environment the seed reads a secret's value
// from.
func StepSetHostEnv(name, value string) Step {
	return Step{Name: "the host environment sets " + name, Run: func(c *Context) error {
		c.setHostEnv(name, value)
		return nil
	}}
}

// setHostEnv sets a variable of the host environment the launcher runs under.
func (c *Context) setHostEnv(name, value string) {
	if c.HostEnv == nil {
		c.HostEnv = map[string]string{}
	}
	c.HostEnv[name] = value
}

// StepAssertSecretOfferNamesNoValue waits for the seed's secret prompt and
// checks it names the variable, the host, and the one header, and never the
// value.
func StepAssertSecretOfferNamesNoValue() Step {
	return stepAssertSecretOffer(
		strictSeedTokenEnvVar+" -> "+strictSeedGitHubHost+" (authorization header only)",
		strictSeedTokenValue,
	)
}

// stepAssertSecretOffer waits for the seed's secret prompt and checks it reads
// the full offer line want — variable, host, and every header limit it names —
// without ever showing value.
func stepAssertSecretOffer(want, value string) Step {
	return AsCheck(
		Step{
			Name: "the seed offers the secret by variable, host and header, never by value",
			Run: func(c *Context) error {
				ses, err := session(c)
				if err != nil {
					return err
				}
				// Earlier questions end like this prompt, so its text is awaited.
				if err := ses.WaitForMarker(secretOfferText, c.scaled(secretOfferTimeout)); err != nil {
					return fmt.Errorf("the secret offer was not asked: %w", err)
				}
				prompt := driver.StripANSI(ses.Output())
				if !strings.Contains(prompt, secretOfferQuestion) || !strings.Contains(prompt, want) {
					return fmt.Errorf("the secret offer does not read %q:\n%s", want, ses.OutputTail())
				}
				if strings.Contains(prompt, value) {
					return errors.New("the secret offer shows the value")
				}
				return nil
			},
		},
	)
}

// StepAcceptSecretOffer answers the secret prompt with yes.
func StepAcceptSecretOffer() Step {
	return Step{Name: "the user lets the seed create the secret", Run: func(c *Context) error {
		if _, err := session(c); err != nil {
			return err
		}
		return writeLine(c, "y")
	}}
}

// StepAssertPluginQuestion waits for the question about the plugin and checks
// that it says a check the plugin performs is then missing.
func StepAssertPluginQuestion() Step {
	return AsCheck(Step{
		Name: "the seed asks about the plugin and says what leaving it out loses",
		Run: func(c *Context) error {
			ses, err := session(c)
			if err != nil {
				return err
			}
			if err := ses.WaitForMarker(pluginQuestionClosing, c.scaled(secretOfferTimeout)); err != nil {
				return fmt.Errorf("the plugin question was not asked: %w", err)
			}
			prompt := driver.StripANSI(ses.Output())
			for _, want := range []string{pluginQuestion, pluginLossNotice} {
				if !strings.Contains(prompt, want) {
					return fmt.Errorf("the plugin question does not say %q:\n%s", want, ses.OutputTail())
				}
			}
			return nil
		},
	})
}

// StepLeaveOutThePlugin answers the plugin question with no.
func StepLeaveOutThePlugin() Step {
	return Step{Name: "the user leaves the plugin out", Run: func(c *Context) error {
		if _, err := session(c); err != nil {
			return err
		}
		return writeLine(c, "n")
	}}
}

// StepAcceptImportSummary waits for the seed's import summary, checks that it
// shows every want and none of the journey's secrets, and accepts it as listed.
func StepAcceptImportSummary(wants ...string) Step {
	name := "the user accepts the import summary, which names " + strings.Join(wants, ", ")
	return AsCheck(Step{Name: name, Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err := ses.WaitForMarker(importSummaryClosing, c.scaled(secretOfferTimeout)); err != nil {
			return fmt.Errorf("the import summary was not asked: %w", err)
		}
		if err := importSummaryProblem(driver.StripANSI(ses.Output()), wants); err != nil {
			return fmt.Errorf("%w:\n%s", err, ses.OutputTail())
		}
		return writeLine(c, "")
	}})
}

// endpointWarning starts the warning of the question about an endpoint on host.
func endpointWarning(host string) string {
	return "Warning: it sends requests and any key to " + host + ", a host nobody reviewed"
}

// stubProviderHost is the host, with its port, of the stub provider.
func stubProviderHost(c *Context) (string, error) {
	if c.Stub == nil {
		return "", errors.New("no stub provider on the context; seed it first")
	}
	address, err := url.Parse(c.Stub.Addr())
	if err != nil {
		return "", fmt.Errorf("read the stub's address: %w", err)
	}
	return address.Host, nil
}

// StepTakeOverEndpoint waits for the question about the endpoint on the host
// that hostOf names and takes the setting over.
func StepTakeOverEndpoint(hostOf func(*Context) (string, error)) Step {
	return Step{Name: "the user takes over an endpoint the question warns about", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		host, err := hostOf(c)
		if err != nil {
			return err
		}
		if err := ses.WaitForMarker(endpointWarning(host), c.scaled(secretOfferTimeout)); err != nil {
			return fmt.Errorf("the endpoint on %s was not asked about: %w", host, err)
		}
		return writeLine(c, "t")
	}}
}

// importSummaryProblem reports what the import summary gets wrong.
func importSummaryProblem(prompt string, wants []string) error {
	for _, want := range wants {
		if !strings.Contains(prompt, want) {
			return fmt.Errorf("the import summary does not say %q", want)
		}
	}
	for _, secret := range []string{strictSeedTokenValue, claudeSeedKeyValue} {
		if strings.Contains(prompt, secret) {
			return errors.New("the import summary shows a secret value")
		}
	}
	return nil
}

// StepAssertStrictSeedScope asserts the per-slug scope: the managed config
// holds both reviewed servers and the GitHub token only as the {env:NAME}
// reference, and env.secret.yaml scopes that name to the GitHub host and the
// Authorization header.
func StepAssertStrictSeedScope() Step {
	return AsCheck(
		Step{
			Name: "the per-slug scope holds the servers, the reference and the scoped secret",
			Run: func(c *Context) error {
				dir, err := journeyScopeDir(c)
				if err != nil {
					return err
				}
				path := filepath.Join(dir, strictSeedManaged)
				data, err := os.ReadFile(path)
				if err != nil {
					return fmt.Errorf("read the managed config: %w", err)
				}
				text := string(data)
				for _, want := range []string{
					"https://mcp.context7.com/mcp",
					"https://api.githubcopilot.com/mcp/",
					"{env:" + strictSeedTokenEnvVar + "}",
				} {
					if !strings.Contains(text, want) {
						return fmt.Errorf("%s does not hold %q:\n%s", path, want, text)
					}
				}
				if strings.Contains(text, "journeys-fmt") {
					return fmt.Errorf("%s holds the formatter that was left out:\n%s", path, text)
				}
				if strings.Contains(text, "journeys-plugin") {
					return fmt.Errorf("%s holds the plugin that was left out:\n%s", path, text)
				}
				if strings.Contains(text, strictSeedTokenValue) {
					return fmt.Errorf("%s holds the token value:\n%s", path, text)
				}
				if err := assertScopeHoldsNoTokenValue(dir); err != nil {
					return err
				}
				return assertSecretScope(dir, scopeExpectation{
					envVar:       strictSeedTokenEnvVar,
					value:        strictSeedTokenValue,
					hosts:        []string{strictSeedGitHubHost},
					headerFields: []string{"authorization"},
					configKeys:   nil,
					placeholder:  false,
				})
			},
		},
	)
}

// StepAssertVMHoldsOnlyAPlaceholderFor asserts that inside the VM the variable
// name holds a value other than value, from a shell beside the running agent.
func StepAssertVMHoldsOnlyAPlaceholderFor(name, value string) Step {
	return stepAssertVMHoldsOnlyAPlaceholderWithRunner(name, value, runInShellAsideWithoutHistory)
}

func stepAssertVMHoldsOnlyAPlaceholderWithRunner(name, value string, runShell worktreeShellRunner) Step {
	return AsCheck(
		Step{Name: "the VM's variable " + name + " holds a value other than the host's", Run: func(c *Context) error {
			command := "test -n \"$" + name + "\" && test \"$" + name + "\" != '" + value + "'"
			code, ses, err := runShell(c, command)
			if err != nil {
				return err
			}
			if code != 0 {
				return fmt.Errorf("%s in the VM is empty or holds the host's value (exit %d): %s",
					name, code, ses.OutputTail())
			}
			return nil
		}},
	)
}

// assertScopeHoldsNoTokenValue walks the per-slug scope: no file but the secret
// declaration, env.secret.yaml, may hold the token value. That file holds it
// by design, as the launcher's secret store, so it must hold the value read
// from the host variable and be private to the owner.
func assertScopeHoldsNoTokenValue(dir string) error {
	const secretFile = "env.secret.yaml"
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		holdsToken := strings.Contains(string(data), strictSeedTokenValue)
		if entry.Name() != secretFile {
			if holdsToken {
				return fmt.Errorf("%s holds the token value", path)
			}
			return nil
		}
		if !holdsToken {
			return fmt.Errorf("%s does not hold the value read from %s", path, strictSeedTokenEnvVar)
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("stat %s: %w", path, err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("%s is readable beyond its owner (%v)", path, info.Mode().Perm())
		}
		return nil
	})
}
