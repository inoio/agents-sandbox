package journeys

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestSetupInstructionFixtureUsesRunScopedSkillPathsAndPerFileMarkers(t *testing.T) {
	t.Parallel()
	first := newSetupInstructionFixture("first-run")
	second := newSetupInstructionFixture("second-run")

	if first.marker != "j5-setup-first-run" {
		t.Errorf("first marker = %q, want run-scoped marker", first.marker)
	}
	if first.acceptedSkill != "skills/j5-accepted-first-run" ||
		first.declinedSkill != "skills/j5-declined-first-run" {
		t.Errorf("first skills = %q / %q, want distinct run-scoped paths", first.acceptedSkill, first.declinedSkill)
	}
	if first.acceptedSkill == second.acceptedSkill || first.declinedSkill == second.declinedSkill {
		t.Errorf("skill paths are reusable across runs: first %+v, second %+v", first, second)
	}

	files := first.hostFiles()
	wantPaths := []string{
		".claude/CLAUDE.md",
		".claude/agents/j5-guide.md",
		".claude/" + first.acceptedSkill + "/SKILL.md",
		".claude/" + first.acceptedSkill + "/scripts/run.sh",
		".claude/" + first.declinedSkill + "/SKILL.md",
		".claude/" + first.declinedSkill + "/scripts/run.sh",
	}
	if len(files) != len(wantPaths) {
		t.Fatalf("host fixture has %d files, want %d: %v", len(files), len(wantPaths), files)
	}
	fixtureFiles := make(map[string]setupInstructionFile, len(first.files))
	for _, file := range first.files {
		fixtureFiles[".claude/"+file.path] = file
	}
	secondMarkers := make(map[string]string, len(second.files))
	for _, file := range second.files {
		secondMarkers[file.path] = file.contentMarker
	}
	seenMarkers := make(map[string]string, len(first.files))
	for _, path := range wantPaths {
		content, ok := files[path]
		if !ok {
			t.Errorf("host fixture is missing %s", path)
			continue
		}
		file, ok := fixtureFiles[path]
		if !ok {
			t.Errorf("host fixture has no file record for %s", path)
			continue
		}
		if !strings.Contains(content, file.contentMarker) {
			t.Errorf("%s does not hold its content marker %q: %q", path, file.contentMarker, content)
		}
		if !strings.HasPrefix(file.contentMarker, first.marker+"-") {
			t.Errorf("%s content marker %q is not run-scoped by %q", path, file.contentMarker, first.marker)
		}
		if secondMarkers[file.path] == file.contentMarker {
			t.Errorf("%s reuses content marker %q across runs", path, file.contentMarker)
		}
		if priorPath, ok := seenMarkers[file.contentMarker]; ok {
			t.Errorf("%s and %s share content marker %q", priorPath, path, file.contentMarker)
		} else {
			seenMarkers[file.contentMarker] = path
		}
	}
}

func TestStepSeedSetupInstructionFilesWritesTheFixtureAndExecutableScripts(t *testing.T) {
	t.Parallel()
	fixture := claudeSetupInstructionFixture
	home := t.TempDir()
	step := StepSeedClaudeSetupInstructions()
	if err := step.Run(&Context{TB: t, Home: home}); err != nil {
		t.Fatalf("seed setup instructions: %v", err)
	}

	for _, file := range fixture.files {
		path := filepath.Join(home, "home", ".claude", filepath.FromSlash(file.path))
		content, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("read seeded %s: %v", path, err)
			continue
		}
		if string(content) != file.content {
			t.Errorf("%s = %q, want %q", path, content, file.content)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Errorf("stat seeded %s: %v", path, err)
			continue
		}
		wantMode := os.FileMode(0o600)
		if file.executable {
			wantMode = 0o750
		}
		if got := info.Mode().Perm(); got != wantMode {
			t.Errorf("%s mode = %04o, want %04o", path, got, wantMode)
		}
	}
}

func TestStepSeedClaudeStartupStateUsesTheHarnessHomeManifest(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	context := &Context{TB: t, Home: home, Spec: driver.Specs[claudeCodeAgentName]}
	if err := stepSeedClaudeStartupState().Run(context); err != nil {
		t.Fatalf("seed Claude Code startup state: %v", err)
	}

	configPath := filepath.Join(home, isolatedConfigDir, launcherConfigDirName, "config.json")
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read launcher config %s: %v", configPath, err)
	}
	var config struct {
		ProvisionHostConfig bool              `json:"provision-host-config"`
		Home                map[string]string `json:"home"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatalf("decode launcher config: %v", err)
	}
	if !config.ProvisionHostConfig {
		t.Error("the home seed did not opt into the startup manifest's provisioning")
	}
	for target, want := range context.Spec.Seeds.HomeManifest {
		source, ok := config.Home[target]
		if !ok {
			t.Errorf("home manifest is missing %s: %v", target, config.Home)
			continue
		}
		got, err := os.ReadFile(source)
		if err != nil {
			t.Errorf("read home source %s: %v", source, err)
			continue
		}
		if string(got) != want {
			t.Errorf("home source for %s = %q, want %q", target, got, want)
		}
	}
}

func TestSeedSetupInstructionFilesReportsSeedAndModeErrors(t *testing.T) {
	t.Parallel()
	fixture := newSetupInstructionFixture("error-test")

	t.Run("seed error", func(t *testing.T) {
		t.Parallel()
		sentinel := errors.New("seed failed")
		err := seedSetupInstructionFiles(t.TempDir(), fixture, func(string, map[string]string) error {
			return sentinel
		}, os.Chmod)
		if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), "seed the Claude Code instruction files") {
			t.Fatalf("seed error = %v, want the wrapped seed failure", err)
		}
	})

	t.Run("mode error", func(t *testing.T) {
		t.Parallel()
		sentinel := errors.New("chmod failed")
		home := t.TempDir()
		var gotPath string
		err := seedSetupInstructionFiles(
			home,
			fixture,
			driver.SeedHomeFiles,
			func(path string, mode os.FileMode) error {
				gotPath = path
				if mode != 0o750 {
					t.Errorf("chmod mode = %04o, want 0750", mode)
				}
				return sentinel
			},
		)
		if !errors.Is(err, sentinel) {
			t.Fatalf("seed error = %v, want wrapped chmod error", err)
		}
		wantPath := filepath.Join(home, "home", ".claude", filepath.FromSlash(fixture.acceptedScriptPath()))
		if gotPath != wantPath {
			t.Errorf("chmod path = %q, want %q", gotPath, wantPath)
		}
	})
}

func TestScriptedSkillOfferProblemRequiresTheNamedSkillFilesAndConsentWarning(t *testing.T) {
	t.Parallel()
	offer := scriptedSkillOffer{name: "skills/j5-accepted", files: []string{"SKILL.md", "scripts/run.sh"}}
	validPrompt := `Copy the skill "skills/j5-accepted" from your host? It holds more than Markdown:
  "SKILL.md"
  "scripts/run.sh"
The agent can run its scripts in the sandbox; agents-sandbox has not reviewed them. No leaves the skill on your host. [y/N]:`
	if err := scriptedSkillOfferProblem([]byte(validPrompt), offer); err != nil {
		t.Fatalf("complete offer: %v", err)
	}

	for name, prompt := range map[string]string{
		"wrong skill":            strings.Replace(validPrompt, "j5-accepted", "j5-other", 1),
		"missing skill file":     strings.Replace(validPrompt, "  \"scripts/run.sh\"\n", "", 1),
		"missing review warning": strings.Replace(validPrompt, "agents-sandbox has not reviewed them. ", "", 1),
		"missing no outcome":     strings.Replace(validPrompt, "No leaves the skill on your host. ", "", 1),
		"missing default answer": strings.Replace(validPrompt, "[y/N]:", "", 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := scriptedSkillOfferProblem([]byte(prompt), offer); err == nil {
				t.Errorf("prompt %q: got nil error", prompt)
			}
		})
	}
}

func TestStepAnswerScriptedSkillsAnswersByTheOfferedName(t *testing.T) {
	t.Parallel()
	const acceptedName = "skills/j5-accepted"
	const declinedName = "skills/j5-declined"
	accepted := scriptedSkillOffer{name: acceptedName, files: []string{"SKILL.md", "scripts/run.sh"}}
	declined := scriptedSkillOffer{name: declinedName, files: []string{"SKILL.md", "scripts/run.sh"}}
	declinedPrompt := `Copy the skill "skills/j5-declined" from your host? It holds more than Markdown:
  "SKILL.md"
  "scripts/run.sh"
The agent can run its scripts in the sandbox; agents-sandbox has not reviewed them. No leaves the skill on your host. [y/N]:`
	acceptedPrompt := `Copy the skill "skills/j5-accepted" from your host? It holds more than Markdown:
  "SKILL.md"
  "scripts/run.sh"
The agent can run its scripts in the sandbox; agents-sandbox has not reviewed them. No leaves the skill on your host. [y/N]:`
	script := "printf '%s\\n' " + shellQuote(declinedPrompt) +
		`; IFS= read -r declined; test "$declined" = n || exit 11; ` +
		"printf '%s\\n' " + shellQuote(acceptedPrompt) +
		`; IFS= read -r accepted; test "$accepted" = y`
	session := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	context := &Context{TB: t, Session: session}

	if err := StepAnswerScriptedSkills(accepted, declined).Run(context); err != nil {
		t.Fatalf("answer scripted skill offers: %v\n%s", err, session.OutputTail())
	}
	if code, err := session.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("prompt recorder exited %d (%v): %s", code, err, session.OutputTail())
	}
}

func TestStepAnswerScriptedSkillsRejectsAnIncompleteOfferBeforeAnswering(t *testing.T) {
	t.Parallel()
	accepted := scriptedSkillOffer{name: "skills/j5-accepted", files: []string{"SKILL.md", "scripts/run.sh"}}
	declined := scriptedSkillOffer{name: "skills/j5-declined", files: []string{"SKILL.md", "scripts/run.sh"}}
	invalidPrompt := `Copy the skill "skills/j5-accepted" from your host? It holds more than Markdown:
  "SKILL.md"
The agent can run its scripts in the sandbox; agents-sandbox has not reviewed them. No leaves the skill on your host. [y/N]:`
	script := "printf '%s\\n' " + shellQuote(invalidPrompt) + "; IFS= read -r answer; exit 0"
	session := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	err := StepAnswerScriptedSkills(accepted, declined).Run(&Context{TB: t, Session: session})
	if err == nil || !strings.Contains(err.Error(), `did not list "scripts/run.sh"`) {
		t.Errorf("incomplete scripted-skill offer error = %v, want the missing script", err)
	}
}

func TestAnswerScriptedSkillOffersSeesAnOfferPrintedBeforeTheAnswerReturns(t *testing.T) {
	t.Parallel()
	accepted := scriptedSkillOffer{name: "skills/j5-accepted", files: []string{"SKILL.md", "scripts/run.sh"}}
	declined := scriptedSkillOffer{name: "skills/j5-declined", files: []string{"SKILL.md", "scripts/run.sh"}}
	completePrompt := func(name string) []byte {
		return []byte(`Copy the skill "` + name + `" from your host? It holds more than Markdown:
  "SKILL.md"
  "scripts/run.sh"
The agent can run its scripts in the sandbox; agents-sandbox has not reviewed them. No leaves the skill on your host. [y/N]:`)
	}
	session := &scriptedSkillSequenceTerminal{
		output: completePrompt(accepted.name),
		later:  [][]byte{completePrompt(declined.name)},
	}

	err := answerScriptedSkillOffers(session, []scriptedSkillChoice{
		{offer: accepted, accepted: true},
		{offer: declined, accepted: false},
	}, session, time.Second)
	if err != nil {
		t.Fatalf("answer sequential offers: %v", err)
	}
	if got, want := strings.Join(session.answers, ""), "y\nn\n"; got != want {
		t.Errorf("answers = %q, want %q", got, want)
	}
}

func TestAnswerScriptedSkillOffersChecksEachOfferOnItsOwnOutput(t *testing.T) {
	t.Parallel()
	offer := func(name string) scriptedSkillOffer {
		return scriptedSkillOffer{name: name, files: []string{"SKILL.md"}}
	}
	prompt := func(name, listed string) []byte {
		return []byte(`Copy the skill "` + name + `" from your host? It holds more than Markdown:
  "` + listed + `"
agents-sandbox has not reviewed them. No leaves the skill on your host. [y/N]:`)
	}
	session := &scriptedSkillSequenceTerminal{
		output: prompt("skills/a", "SKILL.md"),
		later:  [][]byte{prompt("skills/b", "SKILL.md"), prompt("skills/c", "other.md")},
	}

	err := answerScriptedSkillOffers(session, []scriptedSkillChoice{
		{offer: offer("skills/a")}, {offer: offer("skills/b")}, {offer: offer("skills/c")},
	}, session, time.Second)

	if err == nil || !strings.Contains(err.Error(), `did not list "SKILL.md"`) {
		t.Errorf("error = %v, want the third offer's missing file", err)
	}
}

func TestStepAnswerScriptedSkillsRequiresALaunchedSession(t *testing.T) {
	t.Parallel()
	accepted := scriptedSkillOffer{name: "skills/accepted", files: []string{"SKILL.md", "scripts/run.sh"}}
	declined := scriptedSkillOffer{name: "skills/declined", files: []string{"SKILL.md", "scripts/run.sh"}}
	err := StepAnswerScriptedSkills(accepted, declined).Run(&Context{TB: t})
	if err == nil || !strings.Contains(err.Error(), "no session") {
		t.Errorf("error = %v, want missing-session error", err)
	}
}

func TestStepAnswerScriptedSkillsReportsAnExitedSession(t *testing.T) {
	t.Parallel()
	accepted := scriptedSkillOffer{name: "skills/accepted", files: []string{"SKILL.md", "scripts/run.sh"}}
	declined := scriptedSkillOffer{name: "skills/declined", files: []string{"SKILL.md", "scripts/run.sh"}}
	session := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "exit 1")
	if _, err := session.WaitExit(time.Second); err != nil {
		t.Fatalf("wait for prompt recorder exit: %v", err)
	}
	err := StepAnswerScriptedSkills(accepted, declined).Run(&Context{TB: t, Session: session})
	if err == nil || !strings.Contains(err.Error(), "session exited before a scripted skill offer") {
		t.Errorf("answer error = %v, want exited-session error", err)
	}
}

func TestWaitForScriptedSkillOfferWaitsForTheCompletePrompt(t *testing.T) {
	t.Parallel()
	offer := scriptedSkillOffer{name: "skills/j5-accepted", files: []string{"SKILL.md", "scripts/run.sh"}}
	partial := []byte(`Copy the skill "skills/j5-accepted" from your host? It holds more than Markdown:`)
	complete := []byte(`Copy the skill "skills/j5-accepted" from your host? It holds more than Markdown:
  "SKILL.md"
  "scripts/run.sh"
The agent can run its scripts in the sandbox; agents-sandbox has not reviewed them. No leaves the skill on your host. [y/N]:`)
	session := &scriptedSkillTerminalStub{outputs: [][]byte{partial, complete}}
	choice, prompt, err := waitForScriptedSkillOffer(session, map[string]scriptedSkillChoice{
		offer.name: {offer: offer, accepted: true},
	}, 0, time.Second)
	if err != nil {
		t.Fatalf("wait for complete offer: %v", err)
	}
	if choice.offer.name != offer.name || string(prompt) != string(complete) {
		t.Errorf("choice = %+v, prompt = %q; want %q and complete offer", choice, prompt, complete)
	}
}

func TestWaitForScriptedSkillOfferFailsWhenTheSessionExited(t *testing.T) {
	t.Parallel()
	offer := scriptedSkillOffer{name: "skills/j5-accepted", files: []string{"SKILL.md", "scripts/run.sh"}}
	_, _, err := waitForScriptedSkillOffer(&scriptedSkillTerminalStub{exited: true, exitStatus: "exit status 1"},
		map[string]scriptedSkillChoice{offer.name: {offer: offer, accepted: true}}, 0, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "session exited before a scripted skill offer") {
		t.Errorf("error = %v, want the exited-session error", err)
	}
}

func TestWaitForScriptedSkillOfferReportsTimeout(t *testing.T) {
	t.Parallel()
	offer := scriptedSkillOffer{name: "skills/j5-accepted", files: []string{"SKILL.md", "scripts/run.sh"}}
	_, _, err := waitForScriptedSkillOffer(&scriptedSkillTerminalStub{},
		map[string]scriptedSkillChoice{offer.name: {offer: offer, accepted: true}}, 0, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "no scripted skill offer appeared") {
		t.Errorf("error = %v, want the timeout diagnostic", err)
	}
}

func TestWriteScriptedSkillAnswerWritesTheDecisionAndWrapsWriteErrors(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		accepted bool
		want     string
	}{
		{name: "accept", accepted: true, want: "y\n"},
		{name: "decline", accepted: false, want: "n\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			writer := &scriptedSkillWriterStub{}
			if err := writeScriptedSkillAnswer(writer, scriptedSkillChoice{
				offer: scriptedSkillOffer{name: "skills/j5-" + test.name}, accepted: test.accepted,
			}); err != nil {
				t.Fatalf("write answer: %v", err)
			}
			if writer.input != test.want {
				t.Errorf("answer = %q, want %q", writer.input, test.want)
			}
		})
	}

	sentinel := errors.New("pty write failed")
	writer := &scriptedSkillWriterStub{err: sentinel}
	err := writeScriptedSkillAnswer(writer, scriptedSkillChoice{
		offer: scriptedSkillOffer{name: "skills/j5-failed"}, accepted: true,
	})
	if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), "skills/j5-failed") {
		t.Errorf("write error = %v, want wrapped error with skill name", err)
	}
}

func TestAnswerScriptedSkillOffersReportsWriteErrors(t *testing.T) {
	t.Parallel()
	offer := scriptedSkillOffer{name: "skills/j5-accepted", files: []string{"SKILL.md", "scripts/run.sh"}}
	prompt := []byte(`Copy the skill "skills/j5-accepted" from your host? It holds more than Markdown:
  "SKILL.md"
  "scripts/run.sh"
The agent can run its scripts in the sandbox; agents-sandbox has not reviewed them. No leaves the skill on your host. [y/N]:`)
	sentinel := errors.New("pty write failed")
	err := answerScriptedSkillOffers(
		&scriptedSkillTerminalStub{outputs: [][]byte{prompt}},
		[]scriptedSkillChoice{{offer: offer, accepted: true}},
		&scriptedSkillWriterStub{err: sentinel},
		time.Second,
	)
	if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), offer.name) {
		t.Errorf("answer error = %v, want the wrapped write error", err)
	}
}

type scriptedSkillTerminalStub struct {
	outputs    [][]byte
	exited     bool
	exitStatus string
}

func (session *scriptedSkillTerminalStub) Output() []byte {
	if len(session.outputs) > 1 {
		output := session.outputs[0]
		session.outputs = session.outputs[1:]
		return output
	}
	if len(session.outputs) == 0 {
		return nil
	}
	return session.outputs[0]
}

func (session *scriptedSkillTerminalStub) OutputTail() string {
	if len(session.outputs) == 0 {
		return ""
	}
	return string(session.outputs[len(session.outputs)-1])
}

func (session *scriptedSkillTerminalStub) HasExited() bool    { return session.exited }
func (session *scriptedSkillTerminalStub) ExitStatus() string { return session.exitStatus }

type scriptedSkillWriterStub struct {
	input string
	err   error
}

func (writer *scriptedSkillWriterStub) Write(input []byte) error {
	writer.input = string(input)
	return writer.err
}

// scriptedSkillSequenceTerminal prints the next offer as soon as an answer is
// written, as a fast child does.
type scriptedSkillSequenceTerminal struct {
	output  []byte
	later   [][]byte
	answers []string
}

func (session *scriptedSkillSequenceTerminal) Output() []byte {
	return append([]byte(nil), session.output...)
}

func (session *scriptedSkillSequenceTerminal) OutputTail() string { return string(session.output) }
func (*scriptedSkillSequenceTerminal) HasExited() bool            { return false }
func (*scriptedSkillSequenceTerminal) ExitStatus() string         { return "" }

func (session *scriptedSkillSequenceTerminal) Write(input []byte) error {
	session.answers = append(session.answers, string(input))
	if len(session.later) > 0 {
		session.output = append(session.output, session.later[0]...)
		session.later = session.later[1:]
	}
	return nil
}

func TestSetupInstructionAssertionCommandChecksImportedFilesModeAndDecline(t *testing.T) {
	t.Parallel()
	fixture := newSetupInstructionFixture("command-test")
	got := setupInstructionAssertionCommand(fixture)
	wantCommands := make([]string, 0, len(fixture.files)+2)
	for _, file := range fixture.files {
		if strings.HasPrefix(file.path, fixture.declinedSkill+"/") {
			continue
		}
		wantCommands = append(wantCommands,
			"grep -Fq -- "+shellQuote(file.contentMarker)+" "+shellQuote(fixture.guestPath(file.path)))
	}
	wantCommands = append(wantCommands,
		"test -x "+shellQuote("/home/dev/.claude/"+fixture.acceptedSkill+"/scripts/run.sh"),
		"test ! -e "+shellQuote("/home/dev/.claude/"+fixture.declinedSkill),
	)
	want := strings.Join(wantCommands, " && ")
	if got != want {
		t.Errorf("assertion command = %q, want %q", got, want)
	}
}

func TestStepAssertSetupInstructionImportUsesGuestShellResult(t *testing.T) {
	t.Parallel()
	var gotCommand string
	runner := func(_ *Context, command string) (int, string, error) {
		gotCommand = command
		return 0, "", nil
	}
	step := stepAssertSetupInstructionImport(runner)
	if step.Kind != Check {
		t.Errorf("step kind = %v, want Check", step.Kind)
	}
	if err := step.Run(&Context{TB: t}); err != nil {
		t.Fatalf("successful guest assertion: %v", err)
	}
	if gotCommand != setupInstructionAssertionCommand(claudeSetupInstructionFixture) {
		t.Errorf("guest command = %q, want the fixture assertion", gotCommand)
	}

	step = stepAssertSetupInstructionImport(func(_ *Context, _ string) (int, string, error) {
		return 1, "declined skill was present", nil
	})
	if err := step.Run(&Context{TB: t}); err == nil || !strings.Contains(err.Error(), "declined skill was present") {
		t.Errorf("failed guest assertion error = %v, want the shell diagnostic", err)
	}

	sentinel := errors.New("shell failed")
	step = stepAssertSetupInstructionImport(func(_ *Context, _ string) (int, string, error) {
		return 0, "", sentinel
	})
	if err := step.Run(&Context{TB: t}); !errors.Is(err, sentinel) {
		t.Errorf("shell error = %v, want wrapped error", err)
	}
}

func TestRunSetupInstructionJourneyUsesSetupAfterARecordedDecision(t *testing.T) {
	t.Parallel()
	if setupInstructionsJourney.Name != "run-setup-instructions" {
		t.Fatalf("journey name = %q", setupInstructionsJourney.Name)
	}
	if len(setupInstructionsJourney.Harnesses) != 1 || setupInstructionsJourney.Harnesses[0] != claudeCodeAgentName {
		t.Fatalf("harnesses = %v, want only %s", setupInstructionsJourney.Harnesses, claudeCodeAgentName)
	}
	if !setupInstructionsJourney.LearnMode {
		t.Fatal("the setup-instructions journey is not marked as a learn-mode journey")
	}

	steps := setupInstructionsJourney.Steps
	startupState := stepIndex(setupInstructionsJourney, stepSeedClaudeStartupState().Name)
	var ordinaryRunIndices []int
	var readyIndices []int
	for index, step := range steps {
		if step.Name == "the user runs `agents-sandbox run`" {
			ordinaryRunIndices = append(ordinaryRunIndices, index)
		}
		if step.Name == StepWaitReady().Name {
			readyIndices = append(readyIndices, index)
		}
	}
	seedInstructions := stepIndex(setupInstructionsJourney, StepSeedClaudeSetupInstructions().Name)
	recordedDecision := stepIndex(setupInstructionsJourney, "the first-run decision is recorded")
	setupRun := stepIndex(setupInstructionsJourney, "the user runs `agents-sandbox run --setup`")
	ordinaryExit := stepIndex(setupInstructionsJourney, StepQuitToExit().Name)
	answerSkills := stepIndex(setupInstructionsJourney, StepAnswerScriptedSkills(
		scriptedSkillOffer{name: claudeSetupInstructionFixture.acceptedSkill},
		scriptedSkillOffer{name: claudeSetupInstructionFixture.declinedSkill},
	).Name)
	assertImport := stepIndex(setupInstructionsJourney, StepAssertSetupInstructionImport().Name)
	provisionOff := stepIndex(setupInstructionsJourney, stepSwitchHostCopyOff().Name)
	if len(ordinaryRunIndices) != 2 || len(readyIndices) != 3 {
		t.Fatalf(
			"ordinary run indices = %v, ready indices = %v; want two ordinary runs and three TUI checks",
			ordinaryRunIndices,
			readyIndices,
		)
	}
	firstRun, ordinaryRerun := ordinaryRunIndices[0], ordinaryRunIndices[1]
	ordered := []int{
		startupState,
		provisionOff,
		firstRun,
		readyIndices[0],
		recordedDecision,
		seedInstructions,
		ordinaryRerun,
		readyIndices[1],
		ordinaryExit,
		setupRun,
		answerSkills,
		readyIndices[2],
		assertImport,
	}
	for index, step := range ordered {
		if step < 0 {
			t.Fatalf("journey is missing an ordered step: %v", steps)
		}
		if index > 0 && step <= ordered[index-1] {
			t.Fatalf("journey step indices are not ordered: %v", ordered)
		}
	}
}
