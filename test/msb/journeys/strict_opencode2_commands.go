package journeys

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The strict opencode2 commands journey's host entries: two the user accepts,
// one declined entry by entry, and one blocked for a program the sandbox lacks.
const (
	opencode2CommandsSleepSlot    = "mcp.servers.sleep"
	opencode2CommandsSleepCommand = "sleep 60"
	opencode2CommandsSleepDetail  = "cwd: .; environment: LOG_LEVEL=info, MCP_API_KEY from {env:MCP_API_KEY}"
	opencode2CommandsKeepSlot     = "mcp.servers.keep"
	opencode2CommandsKeepCommand  = "echo keep"
	opencode2CommandsDeclinedSlot = "mcp.servers.declined"
	opencode2CommandsBlockedLine  = "mcp.servers.fixall: deno fmt (deno is not in the sandbox image)"
	opencode2CommandsRunnable     = 3
	opencode2CommandQuestion      = "Import these commands?"
)

// opencode2CommandsHostConfig is the host opencode config the journey seeds:
// local MCP server commands, two runnable and accepted, one declined, one
// blocked on a program the sandbox lacks.
func opencode2CommandsHostConfig(*Context) (map[string]string, error) {
	return map[string]string{opencodeHostConfigRelPath: `{
  "mcp": {
    "servers": {
      "sleep": {"type": "local", "command": ["sleep", "60"], "cwd": ".", "environment": {"LOG_LEVEL": "info", "MCP_API_KEY": "{env:MCP_API_KEY}"}},
      "keep": {"type": "local", "command": ["echo", "keep"]},
      "declined": {"type": "local", "command": ["echo", "declined"]},
      "fixall": {"type": "local", "command": ["deno", "fmt"]}
    }
  }
}
`}, nil
}

// strictOpencode2CommandsJourney drives the strict config transfer's opencode2
// local MCP command offer (#1407) in a real VM: the seed offers the host's
// local MCP server commands, the user accepts two entry by entry and declines
// one, the blocked entry is named with its reason, and the per-slug managed
// config holds only the accepted entries. opencode2 connects the local servers
// at attach: /api/mcp lists them and the VM runs the accepted sleep command's
// process. A later run with the unchanged host file imports nothing.
var strictOpencode2CommandsJourney = Journey{
	Name:      "strict-opencode2-commands",
	Harnesses: []string{opencode2AgentName},
	LearnMode: true,
	Network:   hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("strictcommands")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedHostConfig(opencode2CommandsHostConfig)),
		When(StepLaunch("run")),
		Then(StepAssertFirstRunOffered(firstrun.ChoiceLearnFromHost)),
		When(StepChooseFirstRun(firstrun.ChoiceLearnFromHost)),
		When(StepAcceptHostCopyGate()),
		Then(StepAssertCommandOffer()),
		When(StepChooseCommandsOneByOne(opencode2CommandsRunnable, opencode2CommandsDeclinedSlot)),
		And(StepAnswerHomeVolumeOffer()),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		And(StepAssertStrictCommandsScope()),
		And(StepAssertCommandServerListed()),
		And(StepAssertCommandProcessSpawned()),
		When(StepQuit()),
		And(StepChooseExit(exitSaveAllKey)),
		And(StepCaptureScopeBaseline()),
		When(StepLaunch("run")),
		Then(StepWaitReady()),
		And(StepAssertNoCommandOfferInRun()),
		And(StepAssertScopeUnchanged()),
		When(StepQuitToExit()),
	},
}

// StepAssertCommandOffer waits for the seed's command question and checks that
// it names the blocked entry with its reason and asks about the runnable ones.
func StepAssertCommandOffer() Step {
	return AsCheck(Step{Name: "the seed offers the local MCP server commands", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err := ses.WaitForMarker(opencode2CommandQuestion, c.scaled(secretOfferTimeout)); err != nil {
			return fmt.Errorf("the command offer was not asked: %w", err)
		}
		if err := commandOfferProblem(driver.StripANSI(ses.Output())); err != nil {
			return fmt.Errorf("%w:\n%s", err, ses.OutputTail())
		}
		return nil
	}})
}

// commandOfferProblem reports what the command question gets wrong: the
// blocked entry and its reason before the heading of the runnable ones, and
// each runnable entry after it.
func commandOfferProblem(prompt string) error {
	left, runnable, _ := strings.Cut(prompt, "These can run there:")
	if !strings.Contains(left, "These cannot run in the sandbox") ||
		!strings.Contains(left, opencode2CommandsBlockedLine) {
		return fmt.Errorf("the command offer does not list %q as left out", opencode2CommandsBlockedLine)
	}
	for _, want := range []string{
		opencode2CommandsSleepSlot + ": " + opencode2CommandsSleepCommand,
		"    " + opencode2CommandsSleepDetail,
		opencode2CommandsKeepSlot + ": " + opencode2CommandsKeepCommand,
		opencode2CommandsDeclinedSlot + ": echo declined",
		opencode2CommandQuestion,
	} {
		if !strings.Contains(runnable, want) {
			return fmt.Errorf("the command offer does not ask about %q", want)
		}
	}
	return nil
}

// StepChooseCommandsOneByOne has the user choose the runnable commands entry by
// entry and decline the one in declinedSlot.
func StepChooseCommandsOneByOne(runnable int, declinedSlot string) Step {
	return Step{Name: "the user imports the commands one by one, declining one", Run: func(c *Context) error {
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
				return fmt.Errorf("a command was not asked about: %w", err)
			}
			answer = commandAnswer(string(ses.Output()[asked:]), declinedSlot)
		}
		return writeLine(c, answer)
	}}
}

func commandAnswer(question, declinedSlot string) string {
	if strings.Contains(driver.StripANSI([]byte(question)), declinedSlot) {
		return "n"
	}
	return "y"
}

// StepAssertStrictCommandsScope asserts the per-slug managed config holds the
// accepted commands only.
func StepAssertStrictCommandsScope() Step {
	return AsCheck(Step{
		Name: "the per-slug managed config holds only the accepted commands",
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
			var config map[string]any
			if err := json.Unmarshal(data, &config); err != nil {
				return fmt.Errorf("parse %s: %w", path, err)
			}
			mcp, _ := config["mcp"].(map[string]any)
			servers, _ := mcp["servers"].(map[string]any)
			for _, accepted := range []string{"sleep", "keep"} {
				if _, ok := servers[accepted]; !ok {
					return fmt.Errorf("%s does not hold accepted server %q:\n%s", path, accepted, data)
				}
			}
			if !strictCommandsSleepFieldsHold(servers) {
				return fmt.Errorf("%s does not hold sleep's cwd and environment:\n%s", path, data)
			}
			for _, leftOut := range []string{"declined", "fixall"} {
				if _, ok := servers[leftOut]; ok {
					return fmt.Errorf("%s holds left-out server %q:\n%s", path, leftOut, data)
				}
			}
			if len(servers) != 2 {
				return fmt.Errorf("%s holds %d servers, want 2:\n%s", path, len(servers), data)
			}
			return nil
		},
	})
}

// strictCommandsSleepFieldsHold reports whether the sleep entry holds its
// imported cwd and environment entries.
func strictCommandsSleepFieldsHold(servers map[string]any) bool {
	sleep, _ := servers["sleep"].(map[string]any)
	environment, _ := sleep["environment"].(map[string]any)
	return sleep["cwd"] == "." && environment["LOG_LEVEL"] == "info" &&
		environment["MCP_API_KEY"] == "{env:MCP_API_KEY}"
}

// StepAssertCommandServerListed asserts, from a shell beside the running agent,
// that opencode2's /api/mcp lists exactly the accepted local servers: it
// connects them at attach, before any prompt.
func StepAssertCommandServerListed() Step {
	return AsCheck(Step{
		Name: "opencode2 lists the accepted local MCP servers in /api/mcp",
		Run: func(c *Context) error {
			command := `curl -sS -m 5 -u "opencode:${OPENCODE_SERVER_PASSWORD:-opencode}" ` +
				`http://127.0.0.1:4096/api/mcp | ` +
				`jq -e '.data | map(.name) | sort == ["keep","sleep"]' >/dev/null`
			deadline := c.scaled(stubTurnTimeout)
			return pollUntil(deadline, stubPollInterval, func() (bool, error) {
				code, _, err := runInShellAside(c, command)
				return code == 0, err
			}, func() error {
				return fmt.Errorf("opencode2 did not list the accepted servers within %s", deadline)
			})
		},
	})
}

// StepAssertCommandProcessSpawned asserts, from a shell beside the running
// agent, that the imported sleep command was spawned in the VM with the
// imported cwd and environment.
func StepAssertCommandProcessSpawned() Step {
	return AsCheck(Step{
		Name: "the imported sleep command runs in the VM with its cwd and environment",
		Run: func(c *Context) error {
			command := `pid=$(pgrep -f ` + shellQuote(opencode2CommandsSleepCommand) + ` | head -n 1); ` +
				`test -n "$pid" && test "$(readlink "/proc/$pid/cwd")" = ` + shellQuote(guestWorkspace) +
				` && tr '\0' '\n' < "/proc/$pid/environ" | grep -qx ` + shellQuote("LOG_LEVEL=info")
			deadline := c.scaled(stubTurnTimeout)
			return pollUntil(deadline, stubPollInterval, func() (bool, error) {
				code, _, err := runInShellAside(c, command)
				return code == 0, err
			}, func() error {
				return fmt.Errorf("the imported %q process did not start with cwd %s and LOG_LEVEL=info within %s",
					opencode2CommandsSleepCommand, guestWorkspace, deadline)
			})
		},
	})
}

// StepAssertNoCommandOfferInRun asserts the run showed no command question.
func StepAssertNoCommandOfferInRun() Step {
	return AsCheck(Step{Name: "the later run asks no command question", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		output := driver.StripANSI(ses.Output())
		if strings.Contains(output, opencode2CommandQuestion) {
			return errors.New("the later run asked the command question again")
		}
		return nil
	}})
}
