package journeys

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

type setupInstructionFile struct {
	path          string
	content       string
	contentMarker string
	executable    bool
}

type setupInstructionFixture struct {
	marker        string
	acceptedSkill string
	declinedSkill string
	files         []setupInstructionFile
}

var claudeSetupInstructionFixture = newSetupInstructionFixture(rand.Text())

func newSetupInstructionFixture(token string) setupInstructionFixture {
	marker := "j5-setup-" + token
	acceptedSkill := "skills/j5-accepted-" + token
	declinedSkill := "skills/j5-declined-" + token
	fileMarker := func(name string) string {
		return marker + "-" + name
	}
	skillMarkdown := func(title, contentMarker string) string {
		return "# " + title + "\n\nUse this skill only in its test fixture: " + contentMarker + "\n"
	}
	skillScript := func(contentMarker string) string {
		return "#!/bin/sh\nprintf '%s\\n' " + shellQuote(contentMarker) + "\n"
	}
	claudeInstructionsMarker := fileMarker("claude-instructions")
	agentGuideMarker := fileMarker("agent-guide")
	acceptedSkillMarker := fileMarker("accepted-skill")
	acceptedScriptMarker := fileMarker("accepted-script")
	declinedSkillMarker := fileMarker("declined-skill")
	declinedScriptMarker := fileMarker("declined-script")
	return setupInstructionFixture{
		marker:        marker,
		acceptedSkill: acceptedSkill,
		declinedSkill: declinedSkill,
		files: []setupInstructionFile{
			{
				path:          "CLAUDE.md",
				content:       "# J5 host instructions\n\n" + claudeInstructionsMarker + "\n",
				contentMarker: claudeInstructionsMarker,
			},
			{
				path:          "agents/j5-guide.md",
				content:       "---\nname: j5-guide\ndescription: J5 host agent instructions " + agentGuideMarker + "\n---\n\n" + agentGuideMarker + "\n",
				contentMarker: agentGuideMarker,
			},
			{
				path:          filepath.ToSlash(filepath.Join(acceptedSkill, "SKILL.md")),
				content:       skillMarkdown("J5 accepted scripted skill", acceptedSkillMarker),
				contentMarker: acceptedSkillMarker,
			},
			{
				path:          filepath.ToSlash(filepath.Join(acceptedSkill, "scripts", "run.sh")),
				content:       skillScript(acceptedScriptMarker),
				contentMarker: acceptedScriptMarker,
				executable:    true,
			},
			{
				path:          filepath.ToSlash(filepath.Join(declinedSkill, "SKILL.md")),
				content:       skillMarkdown("J5 declined scripted skill", declinedSkillMarker),
				contentMarker: declinedSkillMarker,
			},
			{
				path:          filepath.ToSlash(filepath.Join(declinedSkill, "scripts", "run.sh")),
				content:       skillScript(declinedScriptMarker),
				contentMarker: declinedScriptMarker,
				executable:    true,
			},
		},
	}
}

func (fixture setupInstructionFixture) hostFiles() map[string]string {
	files := make(map[string]string)
	for _, file := range fixture.files {
		path := filepath.ToSlash(filepath.Join(".claude", filepath.FromSlash(file.path)))
		files[path] = file.content
	}
	return files
}

func (fixture setupInstructionFixture) acceptedScriptPath() string {
	return filepath.ToSlash(filepath.Join(fixture.acceptedSkill, "scripts", "run.sh"))
}

func (fixture setupInstructionFixture) guestPath(path string) string {
	return filepath.ToSlash(filepath.Join(guestHome, ".claude", filepath.FromSlash(path)))
}

func (fixture setupInstructionFixture) guestDeclinedSkillPath() string {
	return fixture.guestPath(fixture.declinedSkill)
}

func stepSeedClaudeStartupState() Step {
	return Step{
		Name: "Claude Code's startup state is provisioned through the home manifest",
		Run: func(c *Context) error {
			return driver.SeedLauncherConfig(c.Home, c.Spec.Seeds.HomeManifest)
		},
	}
}

// StepSeedClaudeSetupInstructions writes fresh host-only instruction files and
// two scripted skills. The skills get unique paths and content so a reused VM
// volume cannot satisfy the later guest assertion with an earlier import.
func StepSeedClaudeSetupInstructions() Step {
	return Step{Name: "the host holds instruction files and two scripted skills", Run: func(c *Context) error {
		return seedSetupInstructionFiles(c.Home, claudeSetupInstructionFixture, driver.SeedHomeFiles, os.Chmod)
	}}
}

func seedSetupInstructionFiles(
	homeBase string,
	fixture setupInstructionFixture,
	seedFiles func(string, map[string]string) error,
	chmod func(string, os.FileMode) error,
) error {
	if err := seedFiles(homeBase, fixture.hostFiles()); err != nil {
		return fmt.Errorf("seed the Claude Code instruction files: %w", err)
	}
	for _, file := range fixture.files {
		if !file.executable {
			continue
		}
		path := filepath.Join(homeBase, "home", ".claude", filepath.FromSlash(file.path))
		if err := chmod(path, 0o750); err != nil {
			return fmt.Errorf("make the host skill script executable at %s: %w", path, err)
		}
	}
	return nil
}

type scriptedSkillOffer struct {
	name  string
	files []string
}

type scriptedSkillChoice struct {
	offer    scriptedSkillOffer
	accepted bool
}

// StepAnswerScriptedSkills answers each offer by its skill name, accepting the
// first supplied offer and declining the second. It waits for the full prompt
// before answering so a missing file list or consent warning cannot be hidden
// by the pty's output arriving in chunks.
func StepAnswerScriptedSkills(accepted, declined scriptedSkillOffer) Step {
	return Step{Name: "the user answers yes to one scripted skill and no to another", Run: func(c *Context) error {
		return answerScriptedSkills(c, []scriptedSkillChoice{
			{offer: accepted, accepted: true},
			{offer: declined, accepted: false},
		})
	}}
}

func answerScriptedSkills(c *Context, choices []scriptedSkillChoice) error {
	ses, err := session(c)
	if err != nil {
		return err
	}
	return answerScriptedSkillOffers(ses, choices, ses, c.scaled(secretOfferTimeout))
}

func answerScriptedSkillOffers(
	ses scriptedSkillTerminal,
	choices []scriptedSkillChoice,
	writer interface{ Write([]byte) error },
	budget time.Duration,
) error {
	pending := make(map[string]scriptedSkillChoice)
	outputOffset := 0
	for _, choice := range choices {
		pending[choice.offer.name] = choice
	}
	for len(pending) > 0 {
		choice, output, err := waitForScriptedSkillOffer(ses, pending, outputOffset, budget)
		if err != nil {
			return err
		}
		if err := scriptedSkillOfferProblem(output, choice.offer); err != nil {
			return err
		}
		if err := writeScriptedSkillAnswer(writer, choice); err != nil {
			return err
		}
		delete(pending, choice.offer.name)
		// The next offer may arrive before Write returns, so resume at the end of
		// what was read, not at the end of the transcript.
		outputOffset += len(output)
	}
	return nil
}

type scriptedSkillTerminal interface {
	Output() []byte
	OutputTail() string
	HasExited() bool
	ExitStatus() string
}

func waitForScriptedSkillOffer(
	ses scriptedSkillTerminal,
	pending map[string]scriptedSkillChoice,
	outputOffset int,
	timeout time.Duration,
) (scriptedSkillChoice, []byte, error) {
	var selected scriptedSkillChoice
	var prompt []byte
	exited := false
	err := pollUntil(timeout, stubPollInterval, func() (bool, error) {
		if ses.HasExited() {
			exited = true
			return true, nil
		}
		transcript := ses.Output()
		prompt = transcript[outputOffset:]
		visible := driver.MarkerText(string(prompt))
		for name, choice := range pending {
			if strings.Contains(visible, driver.MarkerText(scriptedSkillPromptMarker(name))) &&
				strings.Contains(visible, driver.MarkerText("[y/N]:")) {
				selected = choice
				return true, nil
			}
		}
		return false, nil
	}, func() error {
		return fmt.Errorf("no scripted skill offer appeared within %s; output: %s", timeout, ses.OutputTail())
	})
	if exited {
		err = fmt.Errorf("the session exited before a scripted skill offer: %s", ses.ExitStatus())
	}
	return selected, prompt, err
}

func writeScriptedSkillAnswer(writer interface{ Write([]byte) error }, choice scriptedSkillChoice) error {
	answer := "n"
	if choice.accepted {
		answer = "y"
	}
	if err := writer.Write([]byte(answer + "\n")); err != nil {
		return fmt.Errorf("answer the offer for %q: %w", choice.offer.name, err)
	}
	return nil
}

func scriptedSkillPromptMarker(name string) string {
	return "Copy the skill " + strconv.Quote(name) + " from your host? It holds more than Markdown:"
}

func scriptedSkillOfferProblem(output []byte, offer scriptedSkillOffer) error {
	visible := driver.MarkerText(string(output))
	if !strings.Contains(visible, driver.MarkerText(scriptedSkillPromptMarker(offer.name))) {
		return fmt.Errorf("the offer did not name skill %q", offer.name)
	}
	for _, file := range offer.files {
		if !strings.Contains(visible, driver.MarkerText(strconv.Quote(file))) {
			return fmt.Errorf("the offer for %q did not list %q", offer.name, file)
		}
	}
	for _, marker := range []string{
		"agents-sandbox has not reviewed them.",
		"No leaves the skill on your host.",
		"[y/N]:",
	} {
		if !strings.Contains(visible, driver.MarkerText(marker)) {
			return fmt.Errorf("the offer for %q omitted %q", offer.name, marker)
		}
	}
	return nil
}

// StepAssertSetupInstructionImport opens a shell client, which re-provisions the
// VM from the home volume before checking the imported files. It proves what
// run --setup saved reaches the VM on a later client, not that the setup session
// itself received those files.
func StepAssertSetupInstructionImport() Step {
	return stepAssertSetupInstructionImport(func(c *Context, command string) (int, string, error) {
		code, ses, err := runInShellAside(c, command)
		if err != nil {
			return code, "", err
		}
		return code, ses.OutputTail(), nil
	})
}

type setupGuestCommandRunner func(*Context, string) (int, string, error)

func stepAssertSetupInstructionImport(run setupGuestCommandRunner) Step {
	return AsCheck(Step{
		Name: "a shell verifies the setup import was provisioned to the VM, but the declined skill was not",
		Run: func(c *Context) error {
			command := setupInstructionAssertionCommand(claudeSetupInstructionFixture)
			code, output, err := run(c, command)
			if err != nil {
				return fmt.Errorf("check the setup import in the VM: %w", err)
			}
			if code != 0 {
				return fmt.Errorf("the VM does not hold the expected setup import (exit %d): %s", code, output)
			}
			return nil
		},
	})
}

func setupInstructionAssertionCommand(fixture setupInstructionFixture) string {
	var commands []string
	for _, file := range fixture.files {
		if !strings.HasPrefix(file.path, fixture.declinedSkill+"/") {
			commands = append(commands,
				"grep -Fq -- "+shellQuote(file.contentMarker)+" "+shellQuote(fixture.guestPath(file.path)))
		}
	}
	commands = append(commands,
		"test -x "+shellQuote(fixture.guestPath(fixture.acceptedScriptPath())),
		"test ! -e "+shellQuote(fixture.guestDeclinedSkillPath()),
	)
	return strings.Join(commands, " && ")
}

var setupInstructionsJourney = Journey{
	Name:      "run-setup-instructions",
	Harnesses: []string{claudeCodeAgentName},
	Network:   driver.PublicNetwork,
	LearnMode: true,
	Steps: []Step{
		Given(StepOwnProject("run-setup-instructions")),
		And(StepFreshHome()),
		And(stepSeedClaudeStartupState()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(stepSwitchHostCopyOff()),
		When(StepLaunch("run")),
		Then(StepAssertFirstRunOffered(firstrun.ChoiceLearnByUsing)),
		When(StepChooseFirstRun(firstrun.ChoiceLearnByUsing)),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		When(StepQuit()),
		And(StepChooseExit(exitSaveAllKey)),
		Then(StepAssertFirstRunRecorded(firstrun.ChoiceLearnByUsing)),
		And(StepSeedClaudeSetupInstructions()),
		When(StepLaunch("run")),
		Then(StepWaitReady()),
		When(StepQuitToExit()),
		When(StepLaunch("run", "--setup")),
		Then(StepAssertFirstRunOffered(firstrun.ChoiceLearnFromHost)),
		When(StepChooseFirstRun(firstrun.ChoiceLearnFromHost)),
		And(StepAnswerScriptedSkills(
			scriptedSkillOffer{
				name:  claudeSetupInstructionFixture.acceptedSkill,
				files: []string{"SKILL.md", "scripts/run.sh"},
			},
			scriptedSkillOffer{
				name:  claudeSetupInstructionFixture.declinedSkill,
				files: []string{"SKILL.md", "scripts/run.sh"},
			},
		)),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		And(StepAssertSetupInstructionImport()),
		When(StepQuit()),
		And(StepChooseExit(exitDiscardKey)),
	},
}
