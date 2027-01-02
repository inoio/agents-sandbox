package main

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

const summaryClaudeSettings = `{
  "model": "opus",
  "theme": "dark",
  "verbose": true,
  "cleanupPeriodDays": 30,
  "permissions": {
    "deny": ["Read(./.env)", "Bash(rm -rf *)"],
    "allow": ["Bash(npm test:*)", "Bash(git diff:*)"],
    "defaultMode": "bypassPermissions"
  },
  "env": {"ANTHROPIC_API_KEY": "sk-ant-api03-summarytestsecretvalue"},
  "apiKeyHelper": "~/bin/key.sh",
  "statusLine": {"type": "command", "command": "jq -r .model.display_name"},
  "spinnerTips": true,
  "fooPolicy": {"a": 1}
}`

// summaryOffer is the offer the seed would make for one host file.
func summaryOffer(t *testing.T, agentName, path, content string) firstrun.SummaryOffer {
	t.Helper()
	policy, ok := transfer.PolicyFor(agentName)
	require.True(t, ok)
	request := transfer.UnitWalkRequest{
		Policy: policy, Direction: transfer.TransferSeed,
		Files:  []transfer.UnitFile{{Path: path, Content: []byte(content)}},
		Shared: transfer.TransferRequest{Direction: transfer.TransferSeed},
	}
	return firstrun.SummaryOffer{
		Agent: agentName, HostPaths: []string{path}, Hidden: nil,
		Review: func(leftOut []int, approvals []transfer.PlainTextOccurrence) transfer.ImportReview {
			withApprovals := request
			withApprovals.PlainTextApprovals = approvals
			return transfer.ReviewImport(withApprovals, leftOut)
		},
	}
}

func claudeOffer(t *testing.T, content string) firstrun.SummaryOffer {
	t.Helper()
	return summaryOffer(t, "claude-code", "/home/u/.claude/settings.json", content)
}

// dialog scripts the answers of one summary and records its questions.
type dialog struct {
	termiotest.Mock

	answers, inputs []string
	questions       []string
}

func scripted(answers ...string) *dialog {
	d := &dialog{IsInteractiveResult: true, answers: answers}
	d.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
		d.questions = append(d.questions, renderedChoices(prompt, choices, defaultKey))
		if len(d.answers) == 0 {
			return "", errors.New("no answer left")
		}
		answer := d.answers[0]
		d.answers = d.answers[1:]
		return answer, nil
	}
	d.InputFn = func(string, string) (string, error) {
		if len(d.inputs) == 0 {
			return "", errors.New("no input left")
		}
		input := d.inputs[0]
		d.inputs = d.inputs[1:]
		return input, nil
	}
	return d
}

func withConfirms(ui *dialog, answers ...bool) {
	ui.ConfirmFn = func(string) bool {
		if len(answers) == 0 {
			return false
		}
		answer := answers[0]
		answers = answers[1:]
		return answer
	}
}

// takeEveryAdvice treats every listed setting as recommended, so a dialog test
// reaches the collision questions without asking about each undecided setting.
func takeEveryAdvice(offer *firstrun.SummaryOffer) {
	review := offer.Review
	offer.Review = func(leftOut []int, approvals []transfer.PlainTextOccurrence) transfer.ImportReview {
		result := review(leftOut, approvals)
		for index := range result.Settings {
			result.Settings[index].Advice = transfer.AdviseTakeOver
		}
		return result
	}
}

func renderedChoices(prompt string, choices []termio.Choice, defaultKey string) string {
	var lines strings.Builder
	lines.WriteString(prompt)
	for _, choice := range choices {
		marker := ""
		if choice.Key == defaultKey {
			marker = " (default)"
		}
		lines.WriteString("\n  " + choice.Key + ") " + choice.Label + marker + " - " + choice.Description)
	}
	return lines.String()
}

func namesOf(offer firstrun.SummaryOffer, indexes []int) []string {
	review := offer.Review(nil, nil)
	names := make([]string, 0, len(indexes))
	for _, index := range indexes {
		names = append(names, review.Settings[index].Name)
	}
	return names
}

func TestImportSummaryGroupsNumbersAndExplainsEverySetting(t *testing.T) {
	t.Parallel()
	ui := scripted("a", "l", "t")
	offer := claudeOffer(t, summaryClaudeSettings)

	answer := chooseImportSettings(ui, offer)

	require.Equal(t, `Import `+"`/home/u/.claude/settings.json`"+` into the sandbox?

Take over:
    1  permissions.deny         Read(./.env), Bash(rm -rf *)              restricts the agent
    2  permissions.allow        Bash(npm test:*), Bash(git diff:*)        the agent does this without asking
    3  env.ANTHROPIC_API_KEY    stored as a secret for api.anthropic.com (x-api-key header only)
       harmless: 4 model, 5 theme, 6 verbose, 7 cleanupPeriodDays

Leave out:
    8  permissions.defaultMode  bypassPermissions                         the agent hardly ever asks; without `+
		`it: auto mode, or asking where auto mode is not available
    9  statusLine               jq -r .model.display_name, line 13        runs a program, not reviewed
       apiKeyHelper             line 12                                   cannot be taken over: it holds a credential

You decide:
   10  spinnerTips              true or false, line 14                    not reviewed
   11  fooPolicy                a table with 1 entry: `+"`a`"+`, line 15        not reviewed

Taking over a setting that is `+"`not reviewed`"+` also saves its name to learn.safe-key-patterns for this repository.

A setting that runs a program runs in the sandbox without asking you, with access to /workspace and to the secrets the sandbox can use.

  a) Accept (default) - as listed; 10, 11 asked next
  c) Change - enter the numbers to switch
  v) Show values - unreviewed ones may contain a password or token
  n) Import nothing - leave the config on your host`, ui.questions[0])
	require.Contains(t, ui.questions[1], "`spinnerTips` (/home/u/.claude/settings.json, line 14): "+
		"agents-sandbox has not reviewed this setting.")
	require.NotContains(t, ui.questions[1], "if it restricts the agent",
		"the undecided caution is not repeated in the question")
	require.Equal(t, []string{"permissions.defaultMode", "apiKeyHelper", "statusLine", "spinnerTips"},
		namesOf(offer, answer.LeftOut))
	require.False(t, answer.ImportNothing)
	require.Equal(t, []string{
		"first-run setup: taking over permissions.allow: the agent does this without asking",
		"first-run setup: leaving out spinnerTips: if it restricts the agent, that restriction is then missing in the sandbox",
		"first-run setup: taking over fooPolicy",
	}, ui.WarnCalls)
}

// TestImportSummaryDropsOnlyTheUndecidedCautionFromTheQuestion pins that the
// question keeps a specific left-out warning: only the generic undecided
// caution is dropped from the per-setting question.
func TestImportSummaryDropsOnlyTheUndecidedCautionFromTheQuestion(t *testing.T) {
	t.Parallel()
	ui := scripted("a", "t")
	offer := claudeOffer(t, `{"model":"opus","fooPolicy":{"a":1}}`)
	review := offer.Review
	offer.Review = func(leftOut []int, approvals []transfer.PlainTextOccurrence) transfer.ImportReview {
		result := review(leftOut, approvals)
		result.Settings[1].LeftOutWarning = "the restriction is then missing in the sandbox"
		return result
	}

	chooseImportSettings(ui, offer)

	// questions[0] shows the summary; questions[1] is the per-setting question.
	require.Contains(t, ui.questions[1],
		"\nLeft out: the restriction is then missing in the sandbox.")
}

func TestImportSummaryAsksNothingMoreWhenEverythingIsRecommended(t *testing.T) {
	t.Parallel()
	ui := scripted("a")

	answer := chooseImportSettings(ui, claudeOffer(t, `{"model":"opus"}`))

	require.Equal(t, firstrun.SummaryAnswer{LeftOut: nil}, answer)
	require.Len(t, ui.questions, 1)
	require.Contains(t, ui.questions[0], "a) Accept (default) - as listed\n")
	for _, absent := range []string{"Leave out:", "You decide:", "not reviewed"} {
		require.NotContains(t, ui.questions[0], absent)
	}
	require.Empty(t, ui.WarnCalls)
}

func TestImportSummarySwitchesTheNumbersEntered(t *testing.T) {
	t.Parallel()
	ui := scripted("c", "c", "c", "a")
	ui.inputs = []string{"nine", "1-2, 2", "2"}
	offer := claudeOffer(t, `{"model":"opus","theme":"dark","permissions":{"deny":["a"]},"fooPolicy":true}`)

	answer := chooseImportSettings(ui, offer)

	require.Contains(t, ui.questions[1], "Nothing was switched: enter numbers from 1 to 4, such as `1 5-7`.")
	require.Contains(t, ui.questions[2], "Leave out:\n    1  permissions.deny")
	require.Contains(t, ui.questions[2], "the restriction is then missing in the sandbox")
	require.Contains(t, ui.questions[2], "harmless: 3 theme")
	require.Contains(t, ui.questions[3], "harmless: 2 model, 3 theme")
	// fooPolicy stays undecided and is asked, which the script cannot answer.
	require.True(t, answer.ImportNothing)
}

func TestImportSummaryDoesNotAskAgainAboutASwitchedSetting(t *testing.T) {
	t.Parallel()
	ui := scripted("c", "a")
	ui.inputs = []string{"1"}

	answer := chooseImportSettings(ui, claudeOffer(t, `{"fooPolicy":true}`))

	require.Empty(t, answer.LeftOut)
	require.False(t, answer.ImportNothing)
	require.Len(t, ui.questions, 2)
}

func TestImportSummaryShowsValuesOnRequest(t *testing.T) {
	t.Parallel()
	ui := scripted("v", "a", "v", "l")

	chooseImportSettings(ui, claudeOffer(t, `{"model":"opus","fooPolicy":{"a":1}}`))

	require.NotContains(t, ui.questions[0], `"opus"`)
	require.Contains(t, ui.questions[1], "Values:\n    1  model = \"opus\"\n    2  fooPolicy = {\"a\": 1}")
	require.NotContains(t, ui.questions[1], "Values:\nValues")
	require.NotContains(t, ui.questions[2], `{"a": 1}`)
	// After v the user is looking at the value: no repeated name, question
	// text, or warnings, and one empty line between the value and the choices.
	require.NotContains(t, ui.questions[3], "fooPolicy")
	require.NotContains(t, ui.questions[3], "agents-sandbox has not reviewed this setting")
	require.Contains(t, ui.questions[3], "\n{\"a\": 1}\n\n  t) Take over")
}

func TestImportSummaryOffersToLeaveOutManyUndecidedSettings(t *testing.T) {
	t.Parallel()
	const six = `{"a1":1,"a2":1,"a3":1,"a4":1,"a5":1,"a6":1}`
	for name, test := range map[string]struct {
		leaveAll bool
		answers  []string
		leftOut  int
		asked    int
	}{
		"leave all out": {true, []string{"a"}, 6, 1},
		"ask each":      {false, []string{"a", "t", "t", "t", "t", "t", "l"}, 1, 7},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ui := scripted(test.answers...)
			ui.ConfirmResult = test.leaveAll

			answer := chooseImportSettings(ui, claudeOffer(t, six))

			require.Len(t, ui.ConfirmCalls, 1)
			require.Contains(t, ui.ConfirmCalls[0], "6 settings have no recommendation:\n  a1\n  a2\n")
			require.Len(t, answer.LeftOut, test.leftOut)
			require.Len(t, ui.questions, test.asked)
		})
	}
}

func TestImportSummaryAsksFiveUndecidedSettingsOneByOne(t *testing.T) {
	t.Parallel()
	ui := scripted("a", "t", "t", "t", "t", "t")

	chooseImportSettings(ui, claudeOffer(t, `{"a1":1,"a2":1,"a3":1,"a4":1,"a5":1}`))

	require.Empty(t, ui.ConfirmCalls)
	require.Len(t, ui.questions, 6)
}

func TestImportSummaryImportsNothingWhenAQuestionFails(t *testing.T) {
	t.Parallel()
	const six = `{"a1":1,"a2":1,"a3":1,"a4":1,"a5":1,"a6":1}`
	for name, test := range map[string]struct {
		content    string
		answers    []string
		confirmErr error
	}{
		"nothing chosen":    {`{"model":"opus"}`, []string{"n"}, nil},
		"the summary":       {`{"model":"opus"}`, nil, nil},
		"the numbers":       {`{"model":"opus"}`, []string{"c"}, nil},
		"one setting":       {`{"fooPolicy":1}`, []string{"a"}, nil},
		"leave all of them": {six, []string{"a"}, errors.New("closed")},
		"the collision question": {
			`{"env":{"ANTHROPIC_API_KEY":"plainvalue42"},"model":"plainvalue42"}`,
			[]string{"a"},
			errors.New("closed"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ui := scripted(test.answers...)
			ui.ConfirmErr = test.confirmErr

			require.Equal(t, firstrun.SummaryAnswer{ImportNothing: true},
				chooseImportSettings(ui, claudeOffer(t, test.content)))
		})
	}
}

func TestImportSummaryAcceptReportsAFailedSettingQuestionWithoutShowingAgain(t *testing.T) {
	t.Parallel()
	ui := scripted()
	summary := newImportSummary(claudeOffer(t, `{"fooPolicy": true}`))

	answer, again, err := summary.accept(ui)

	require.Error(t, err)
	require.False(t, again)
	if diff := cmp.Diff(firstrun.SummaryAnswer{}, answer); diff != "" {
		t.Errorf("answer (-want +got):\n%s", diff)
	}
}

func TestImportSummaryAcceptReportsAFailedCollisionQuestionWithoutShowingAgain(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("closed")
	ui := scripted()
	ui.ConfirmErr = sentinel
	offer := opencode2Offer(t,
		"/home/u/.config/opencode/opencode.jsonc",
		`{"provider":{"lm-studio":{"name":"plainvalue42",`+
			`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"plainvalue42"}}}}`)
	takeEveryAdvice(&offer)
	summary := newImportSummary(offer)

	answer, again, err := summary.accept(ui)

	require.ErrorIs(t, err, sentinel)
	require.False(t, again)
	if diff := cmp.Diff(firstrun.SummaryAnswer{}, answer); diff != "" {
		t.Errorf("answer (-want +got):\n%s", diff)
	}
}

func TestImportSummaryCollisionQuestionErrorDoesNotReportAChange(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("closed")
	ui := scripted()
	ui.ConfirmErr = sentinel
	offer := opencode2Offer(t,
		"/home/u/.config/opencode/opencode.jsonc",
		`{"provider":{"lm-studio":{"name":"plainvalue42",`+
			`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"plainvalue42"}}}}`)
	takeEveryAdvice(&offer)
	summary := newImportSummary(offer)

	changed, refusal, err := summary.askPlainTextCollisions(ui)

	require.ErrorIs(t, err, sentinel)
	require.False(t, changed)
	require.Empty(t, refusal)
}

func TestImportSummaryCollisionRefusalDoesNotReportAChange(t *testing.T) {
	t.Parallel()
	offer := reviewedOffer(func([]int) []transfer.ImportSetting {
		return []transfer.ImportSetting{advised("a", transfer.AdviseTakeOver)}
	})
	base := offer.Review
	offer.Review = func(leftOut []int, approvals []transfer.PlainTextOccurrence) transfer.ImportReview {
		review := base(leftOut, approvals)
		review.PlainTextCollisions = []transfer.ImportPlainTextCollision{{
			Value: "plainvalue42",
			Occurrences: []transfer.ImportPlainTextOccurrence{{
				Occurrence: transfer.PlainTextOccurrence{
					File: "/h/settings.json", Path: []string{"a"}, Member: false, Value: "plainvalue42",
				},
				SourceFile: "/h/settings.json",
			}},
		}}
		return review
	}
	summary := newImportSummary(offer)
	ui := scripted()
	ui.ConfirmResult = false

	changed, refusal, err := summary.askPlainTextCollisions(ui)

	require.NoError(t, err)
	require.NotEmpty(t, refusal)
	require.False(t, changed)
}

func TestImportSummaryLabelsCollidingMemberNamesInTheQuestion(t *testing.T) {
	t.Parallel()
	summary := &importSummary{}

	question := summary.collisionQuestion(transfer.ImportPlainTextCollision{
		Value: "plainvalue42",
		Occurrences: []transfer.ImportPlainTextOccurrence{{
			Occurrence: transfer.PlainTextOccurrence{
				File: "settings.json", Path: []string{"plainvalue42"}, Member: true, Value: "plainvalue42",
			},
			QuestionLocation:   []string{"plainvalue42"},
			QuestionSourcePath: []string{"env", "ANTHROPIC_API_KEY"},
			SourceFile:         "settings.json",
		}},
	})

	require.Contains(t, question,
		"the member name at `plainvalue42` in `settings.json` has the same value as the credential at "+
			"`env.ANTHROPIC_API_KEY` in `settings.json`")
}

func TestImportSummaryLeavesOutWhatCannotStayAlone(t *testing.T) {
	t.Parallel()
	ui := scripted("c", "a", "a")
	// The provider is the second setting listed.
	ui.inputs = []string{"2"}
	offer := summaryOffer(
		t,
		"codex",
		"/home/u/.codex/config.toml",
		"model = \"m\"\nmodel_provider = \"openrouter\"\n[model_providers.openrouter]\nbase_url = \"https://openrouter.ai\"\n",
	)

	ui.inputs = []string{"3"}
	answer := chooseImportSettings(ui, offer)

	require.Contains(t, ui.questions[1],
		"`model_provider` cannot stay without `model_providers.openrouter`, so it is left out too.")
	require.ElementsMatch(t, []string{"model_provider", "model_providers.openrouter"}, namesOf(offer, answer.LeftOut))
}

func TestImportSummaryListsWhatCannotBeTakenOverWithoutANumber(t *testing.T) {
	t.Parallel()
	ui := scripted("a")
	offer := claudeOffer(t, `{"model":"opus","theme":"dark"}`)
	review := offer.Review
	offer.Hidden = map[int]bool{1: true}
	offer.Review = func(leftOut []int, approvals []transfer.PlainTextOccurrence) transfer.ImportReview {
		result := review(leftOut, approvals)
		result.Settings[0].Missing = []transfer.MissingSecret{{EnvVar: "ACME_KEY"}}
		return result
	}

	answer := chooseImportSettings(ui, offer)

	require.Contains(
		t,
		ui.questions[0],
		"Leave out:\n       model  opus  cannot be taken over: needs the secret ACME_KEY, "+
			"which is not declared",
	)
	require.NotContains(t, ui.questions[0], "theme")
	require.True(t, slices.Equal([]int{0}, answer.LeftOut))
}

func TestImportSummaryNamesTheFieldThatIsOutsideAndSaysWhatToDo(t *testing.T) {
	t.Parallel()
	ui := scripted("a")
	offer := summaryOffer(t, "codex", "/home/u/.codex/config.toml",
		"model = \"m\"\nmodel_provider = \"corp\"\n[model_providers.corp]\n"+
			"base_url = \"https://llm.corp.example/v1\"\nrequest_max_retries = \"wrong\"\n")

	answer := chooseImportSettings(ui, offer)

	require.Contains(
		t,
		ui.questions[0],
		"cannot be taken over: a value is outside what the transfer policy admits "+
			"(at `model_providers.corp.request_max_retries`); change or remove the value on your host",
	)
	require.NotContains(t, ui.questions[0], "wrong")
	require.Equal(t,
		map[string]string{
			"model_providers.corp": "cannot be taken over: a value is outside what the transfer policy admits " +
				"(at `model_providers.corp.request_max_retries`); change or remove the value on your host",
			"model_provider": "cannot stay without `model_providers.corp`",
		},
		reasonsByName(offer, answer))
}

func TestImportSummaryNamesAnOpencode2FormatterTableAndSaysWhatToDo(t *testing.T) {
	t.Parallel()
	ui := scripted("a")
	offer := summaryOffer(t, "opencode2", "/home/u/.config/opencode/opencode.jsonc",
		`{"formatter":{"x":{"command":["formatter-secret-value"]}}}`)

	answer := chooseImportSettings(ui, offer)

	const reason = "cannot be taken over: a value is outside what the transfer policy admits; " +
		"change or remove the value on your host; your formatters do not run in the sandbox"
	if diff := cmp.Diff(map[string]string{"formatter": reason}, reasonsByName(offer, answer)); diff != "" {
		t.Errorf("reasons (-want +got):\n%s", diff)
	}
	require.Contains(t, ui.questions[0], "formatter")
	require.NotContains(t, ui.questions[0], "formatter-secret-value")
}

func TestImportSummaryNamesACodexMCPServerEnvTableAndSaysWhatToDo(t *testing.T) {
	t.Parallel()
	ui := scripted("a")
	offer := summaryOffer(t, "codex", "/home/u/.codex/config.toml",
		"[mcp_servers.remote]\nurl = \"https://mcp.example.com/mcp\"\n"+
			"env = { PATH = \"/usr/local/bin/value-not-shown\" }\n")

	answer := chooseImportSettings(ui, offer)

	const reason = "cannot be taken over: a value is outside what the transfer policy admits " +
		"(at `mcp_servers.remote.env`); change or remove the value on your host"
	if diff := cmp.Diff(map[string]string{"mcp_servers.remote": reason}, reasonsByName(offer, answer)); diff != "" {
		t.Errorf("reasons (-want +got):\n%s", diff)
	}
	require.NotContains(t, ui.questions[0], "value-not-shown")
}

func TestImportSummaryNamesACodexWorkspaceWriteSandboxAndSaysWhy(t *testing.T) {
	t.Parallel()
	ui := scripted("a")
	offer := summaryOffer(t, "codex", "/home/u/.codex/config.toml",
		"model = \"m\"\nsandbox_mode = \"workspace-write\"\n")

	answer := chooseImportSettings(ui, offer)

	const reason = "cannot be taken over: codex's own sandbox is redundant: the VM is the boundary, and codex then searches the web live unless `web_search` is `disabled` or `indexed`; " +
		"without it: `danger-full-access`, set by agents-sandbox: the VM is the boundary"
	if diff := cmp.Diff(map[string]string{"sandbox_mode": reason}, reasonsByName(offer, answer)); diff != "" {
		t.Errorf("reasons (-want +got):\n%s", diff)
	}
	require.Contains(t, ui.questions[0], "Leave out:\n       sandbox_mode")
	require.Contains(t, ui.questions[0], reason)
	require.Equal(t, []string{"sandbox_mode"}, namesOf(offer, answer.LeftOut))
}

func TestImportSummarySaysWhatToDoAboutAValueItsRowAlreadyNames(t *testing.T) {
	t.Parallel()
	ui := scripted("a")
	offer := claudeOffer(t, `{"model":42}`)

	answer := chooseImportSettings(ui, offer)

	require.Contains(
		t,
		ui.questions[0],
		"cannot be taken over: a value is outside what the transfer policy admits; "+
			"change or remove the value on your host",
	)
	require.Contains(t, reasonsByName(offer, answer)["model"],
		"change or remove the value on your host")
	require.Contains(t, reasonsByName(offer, answer)["model"], "a value is outside what the transfer policy admits")
}

// A setting no saved pattern can spell shows no location: no consent could
// name it, so the refusal carries none.
func TestImportSummaryLeavesOutASettingNoPatternCanSpell(t *testing.T) {
	t.Parallel()
	offer := claudeOffer(t, `{"a b":1}`)

	answer := chooseImportSettings(scripted("a"), offer)

	require.Equal(t, []int{0}, answer.LeftOut)
	require.Equal(t, "cannot be taken over: it holds settings outside the reviewed transfer policy",
		answer.Reasons[0])
}

func TestImportSummarySaysWhatALeftOutFormatterTableLoses(t *testing.T) {
	t.Parallel()
	ui := scripted("a")

	chooseImportSettings(ui, summaryOffer(t, "opencode2", "/h/opencode.jsonc",
		`{"formatter":{"x":{"command":["x"],"environment":{"A":"b"}}}}`))

	require.Contains(t, ui.questions[0], "; your formatters do not run in the sandbox")
}

func TestImportSummaryShowsLongValuesWithoutRefusingTheImport(t *testing.T) {
	t.Parallel()
	var settings []string
	for _, name := range []string{"a1", "a2", "a3", "a4", "a5"} {
		settings = append(settings, `"`+name+`":"`+strings.Repeat("word ", 700)+`"`)
	}
	ui := scripted("v", "a", "l", "l", "l", "l", "l")

	answer := chooseImportSettings(ui, claudeOffer(t, "{"+strings.Join(settings, ",")+"}"))

	require.Empty(t, answer.Refusal)
	require.Len(t, answer.LeftOut, 5)
}

func TestImportSummaryRefusesWhatIsTooLongToRead(t *testing.T) {
	t.Parallel()
	var settings []string
	for index := range transfer.SelectionMaxLines {
		settings = append(settings, `"setting`+strings.Repeat("x", index%40)+string(rune('a'+index/40))+`":1`)
	}

	answer := chooseImportSettings(scripted("a"), claudeOffer(t, "{"+strings.Join(settings, ",")+"}"))

	require.Contains(t, answer.Refusal, "`/home/u/.claude/settings.json` are too many to show")
}

func TestImportSummaryDiscardsTypeAheadBeforeTheNumberQuestion(t *testing.T) {
	t.Parallel()
	ui := scripted("c", "a")
	ui.inputs = []string{"1"}
	discardsAtInput, discardsAtSelect := -1, -1
	choose := ui.SelectFn
	ui.SelectFn = func(prompt string, choices []termio.Choice, fallback string) (string, error) {
		if discardsAtSelect < 0 {
			discardsAtSelect = ui.DiscardTypeAheadCalls
		}
		return choose(prompt, choices, fallback)
	}
	input := ui.InputFn
	ui.InputFn = func(prompt, defaultValue string) (string, error) {
		discardsAtInput = ui.DiscardTypeAheadCalls
		return input(prompt, defaultValue)
	}

	answer := chooseImportSettings(ui, claudeOffer(t, `{"model":"opus"}`))

	// A discard must land between the selection answer and the number
	// question, so buffered keys cannot switch a line without a fresh answer.
	require.Greater(t, discardsAtInput, discardsAtSelect)
	require.Len(t, answer.LeftOut, 1)
}

// opencode2Offer is the offer for host files of one opencode2 unit, given as
// path and content pairs.
func opencode2Offer(t *testing.T, pathsAndContents ...string) firstrun.SummaryOffer {
	t.Helper()
	policy, ok := transfer.PolicyFor("opencode2")
	require.True(t, ok)
	request := transfer.UnitWalkRequest{
		Policy: policy, Direction: transfer.TransferSeed, Files: nil,
		Shared: transfer.TransferRequest{Direction: transfer.TransferSeed},
	}
	var paths []string
	for index := 0; index < len(pathsAndContents); index += 2 {
		paths = append(paths, pathsAndContents[index])
		request.Files = append(request.Files, transfer.UnitFile{
			Path: pathsAndContents[index], Content: []byte(pathsAndContents[index+1]),
		})
	}
	return firstrun.SummaryOffer{
		Agent: "opencode2", HostPaths: paths, Hidden: nil,
		Review: func(leftOut []int, approvals []transfer.PlainTextOccurrence) transfer.ImportReview {
			withApprovals := request
			withApprovals.PlainTextApprovals = approvals
			return transfer.ReviewImport(withApprovals, leftOut)
		},
	}
}

func TestImportSummaryNotesAProviderWhoseKeyEqualsItsName(t *testing.T) {
	t.Parallel()
	ui := scripted("a")

	answer := chooseImportSettings(ui, opencode2Offer(t,
		"/home/u/.config/opencode/opencode.jsonc",
		`{"provider":{"lm-studio":{"options":{"baseURL":"http://localhost:1234/v1","apiKey":"lm-studio"}}}}`))

	require.Empty(t, answer.Refusal)
	require.NotEmpty(t, ui.questions)
	require.Contains(t, ui.questions[0], transfer.ProviderNameNote("lm-studio"))
	require.Contains(t, ui.questions[0], "lm-studio")
	require.Contains(t, ui.questions[0], "plain text")
	require.Equal(t, 1, strings.Count(ui.questions[0], "plain text"), "one note line per provider")
	require.Empty(t, ui.ConfirmCalls, "a provider-name key needs no collision question")
}

func TestImportSummaryDefaultsToNoOnACollidingValueAndShowsTheHint(t *testing.T) {
	t.Parallel()
	ui := scripted("a", "a")
	offer := opencode2Offer(t,
		"/home/u/.config/opencode/opencode.jsonc",
		`{"provider":{"lm-studio":{"name":"plainvalue42",`+
			`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"plainvalue42"}}}}`)
	takeEveryAdvice(&offer)
	offer.ConfigDir = "/home/u/.config/agents-sandbox/slugs/widget/opencode2"

	answer := chooseImportSettings(ui, offer)

	require.Len(t, ui.ConfirmCalls, 1)
	requireInPrompt(t, ui.ConfirmCalls[0],
		"plainvalue42", "provider.lm-studio.name", "provider.lm-studio.options.apiKey",
		"No leaves them out")
	require.Equal(t, []string{"provider.lm-studio"}, namesOf(offer, answer.LeftOut))
	require.Equal(t, collisionReason, reasonsByName(offer, answer)["provider.lm-studio"])
	require.True(t, answer.DeclinedPlainText)
	require.Empty(t, answer.PlainTextApprovals)
	require.NotContains(t, ui.questions[0], "plainvalue42", "the summary never shows the value")
	require.Len(t, ui.questions, 2)
	requireInPrompt(t, ui.questions[1],
		"Left out settings whose value collides with a secret", offer.ConfigDir,
		"env.secret.yaml", "${NAME}", "Leave out:")
	require.NotContains(t, ui.questions[1], "plainvalue42")
}

func TestImportSummaryLeavesOutAHiddenCollisionSetting(t *testing.T) {
	t.Parallel()
	ui := scripted("a", "a")
	offer := opencode2Offer(t,
		"/home/u/.config/opencode/opencode.jsonc",
		`{"provider":{"lm-studio":{"name":"plainvalue42",`+
			`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"plainvalue42"}}}}`)
	takeEveryAdvice(&offer)
	review := offer.Review(nil, nil)
	hidden := slices.IndexFunc(review.Settings, func(setting transfer.ImportSetting) bool {
		return setting.Name == "provider.lm-studio"
	})
	require.GreaterOrEqual(t, hidden, 0)
	offer.Hidden = map[int]bool{hidden: true}

	answer := chooseImportSettings(ui, offer)

	require.Len(t, ui.ConfirmCalls, 1)
	require.Equal(t, []int{hidden}, answer.LeftOut)
	require.Equal(t, collisionReason, answer.Reasons[hidden])
	require.True(t, answer.DeclinedPlainText)
}

func TestImportSummaryAsksOncePerCollidingValueAndListsEveryOccurrence(t *testing.T) {
	t.Parallel()
	ui := scripted("a")
	withConfirms(ui, true)
	offer := opencode2Offer(t,
		"/home/u/.config/opencode/opencode.jsonc",
		`{"provider":{"lm-studio":{"name":"plainvalue42",`+
			`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"plainvalue42"}}},"plainvalue42":"x"}`)
	takeEveryAdvice(&offer)

	answer := chooseImportSettings(ui, offer)

	require.Len(t, ui.ConfirmCalls, 1, "one question for the one colliding value")
	requireInPrompt(t, ui.ConfirmCalls[0],
		"plainvalue42", "provider.lm-studio.name", "provider.lm-studio.options.apiKey", "`plainvalue42`")
	require.Len(t, answer.PlainTextApprovals, 2)
	require.Empty(t, answer.LeftOut)
	require.False(t, answer.DeclinedPlainText)
}

func TestImportSummaryHidesAShortCollidingValueBeforeTheQuestion(t *testing.T) {
	t.Parallel()
	ui := scripted("v", "a", "a")
	offer := opencode2Offer(t,
		"/home/u/.config/opencode/opencode.jsonc",
		`{"provider":{"corp":{"options":{"apiKey":"zq7"}}},"note":"zq7","zq7":"x"}`)
	takeEveryAdvice(&offer)
	withConfirms(ui, false)

	answer := chooseImportSettings(ui, offer)

	require.Len(t, ui.ConfirmCalls, 1)
	require.Contains(t, ui.ConfirmCalls[0], "`zq7`")
	for _, question := range ui.questions[:2] {
		require.NotContains(t, question, "zq7", "the summary and Show values hide the short colliding value")
	}
	require.Len(t, answer.LeftOut, 3)
	require.Contains(t, namesOf(offer, answer.LeftOut), "note")
	require.Contains(t, namesOf(offer, answer.LeftOut), "entry 1")
	require.True(t, answer.DeclinedPlainText)
}

func TestImportSummaryRefusesWhenADeclinedCollisionCoversNoSetting(t *testing.T) {
	t.Parallel()
	ui := scripted("a")
	confirms := 0
	ui.ConfirmFn = func(string) bool {
		confirms++
		if confirms > 1 {
			panic("the collision question was asked again")
		}
		return false
	}
	offer := reviewedOffer(func([]int) []transfer.ImportSetting {
		return []transfer.ImportSetting{advised("a", transfer.AdviseTakeOver)}
	})
	base := offer.Review
	offer.Review = func(leftOut []int, approvals []transfer.PlainTextOccurrence) transfer.ImportReview {
		review := base(leftOut, approvals)
		review.PlainTextCollisions = []transfer.ImportPlainTextCollision{{
			Value: "plainvalue42",
			Occurrences: []transfer.ImportPlainTextOccurrence{{
				Occurrence: transfer.PlainTextOccurrence{
					File: "/h/settings.json", Path: []string{"a"}, Member: false, Value: "plainvalue42",
				},
				SourceFile: "/h/settings.json",
			}},
		}}
		return review
	}

	answer := chooseImportSettings(ui, offer)

	require.Equal(t, 1, confirms)
	require.NotEmpty(t, answer.Refusal)
	require.NotContains(t, answer.Refusal, "plainvalue42")
}

func TestImportSummaryKeepsWhyASettingWasForcedOutAfterAnotherChange(t *testing.T) {
	t.Parallel()
	ui := scripted("c", "c", "a")
	offer := summaryOffer(t, "codex", "/home/u/.codex/config.toml",
		"model = \"m\"\nmodel_provider = \"openrouter\"\n"+
			"[model_providers.openrouter]\nbase_url = \"https://openrouter.ai\"\n")
	ui.inputs = []string{"3", "1"}

	answer := chooseImportSettings(ui, offer)

	require.Equal(t, "cannot stay without `model_providers.openrouter`", reasonsByName(offer, answer)["model_provider"])
}

func reasonsByName(offer firstrun.SummaryOffer, answer firstrun.SummaryAnswer) map[string]string {
	settings := offer.Review(nil, nil).Settings
	reasons := map[string]string{}
	for index, reason := range answer.Reasons {
		reasons[settings[index].Name] = reason
	}
	return reasons
}

// dependantsOffer reviews a unit whose first setting is "a" and whose next
// `count` settings are each invalid while "a" is left out, naming "a" as what
// they cannot stay without.
func dependantsOffer(count int) firstrun.SummaryOffer {
	return reviewedOffer(func(leftOut []int) []transfer.ImportSetting {
		settings := []transfer.ImportSetting{advised("a", transfer.AdviseTakeOver)}
		for range count {
			setting := advised("b", transfer.AdviseTakeOver)
			if slices.Contains(leftOut, 0) {
				setting.Invalid = &transfer.TransferRefusal{Reason: transfer.ReasonAmbiguousDocument}
				setting.Needs = []int{0}
			}
			settings = append(settings, setting)
		}
		return settings
	})
}

func TestImportSummaryNamesTheRefusalOfAForcedSettingThatNeedsNothing(t *testing.T) {
	t.Parallel()
	invalid := &transfer.TransferRefusal{Reason: transfer.ReasonAmbiguousDocument}
	offer := reviewedOffer(func([]int) []transfer.ImportSetting {
		setting := advised("b", transfer.AdviseTakeOver)
		setting.Invalid = invalid
		return []transfer.ImportSetting{advised("a", transfer.AdviseTakeOver), setting}
	})
	summary := newImportSummary(offer)

	require.True(t, summary.settle())

	if diff := cmp.Diff(map[int]string{1: invalid.Explanation()}, summary.leftOutReasons()); diff != "" {
		t.Errorf("reasons (-want +got):\n%s", diff)
	}
}

func TestImportSummaryForgetsTheForcedReasonOnceWhatItNeededIsBack(t *testing.T) {
	t.Parallel()
	summary := newImportSummary(dependantsOffer(1))
	summary.selection.Choose(0, stateLeave)

	require.True(t, summary.settle())
	require.Equal(t, "cannot stay without `a`", summary.leftOutReasons()[1])

	summary.selection.Choose(0, stateTake)
	summary.settle()

	require.Equal(t, "you left it out", summary.leftOutReasons()[1])
}

// TestImportSummaryForgetsTheForcedReasonOfEverySettingTheUserSwitches pins
// that switching a forced setting makes its reason the user's own: the dialog
// drops what it forced, so switching the settings back leaves them out with
// "you left it out", not the reason the dialog gave while a was out.
func TestImportSummaryForgetsTheForcedReasonOfEverySettingTheUserSwitches(t *testing.T) {
	t.Parallel()
	summary := newImportSummary(dependantsOffer(2))
	summary.selection.Choose(0, stateLeave)

	require.True(t, summary.settle())
	require.Equal(t, "cannot stay without `a`", summary.leftOutReasons()[1])
	require.Equal(t, "cannot stay without `a`", summary.leftOutReasons()[2])

	summary.switchSettings("2 3")
	summary.switchSettings("2 3")

	if diff := cmp.Diff(map[int]string{
		0: "you left it out", 1: "you left it out", 2: "you left it out",
	}, summary.leftOutReasons()); diff != "" {
		t.Errorf("reasons (-want +got):\n%s", diff)
	}
}

func TestNotSelectedNamesAnUnreviewedSettingOnlyWhenItsReasonDoesNot(t *testing.T) {
	t.Parallel()
	consent := []transfer.DeclarablePath{{Path: []string{"a"}}}
	for name, test := range map[string]struct {
		reason string
		want   string
	}{
		"reason does not say so": {
			"runs a program",
			"you left it out (runs a program; agents-sandbox has not reviewed it)",
		},
		"reason says so": {
			"a model the catalogue does not list, not reviewed",
			"you left it out (a model the catalogue does not list, not reviewed)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			setting := transfer.ImportSetting{Reason: test.reason, Consent: consent}
			require.Equal(t, test.want, notSelected(setting))
		})
	}
}

func TestImportSummarySaysWhereAMissingSecretGoesAndWhatToDo(t *testing.T) {
	t.Parallel()
	offer := claudeOffer(t, `{"model":"opus"}`)
	review := offer.Review
	offer.Review = func(leftOut []int, approvals []transfer.PlainTextOccurrence) transfer.ImportReview {
		result := review(leftOut, approvals)
		result.Settings[0].Missing = []transfer.MissingSecret{{EnvVar: "ACME_KEY", Host: "api.acme.example"}}
		return result
	}

	answer := chooseImportSettings(scripted("a"), offer)

	require.Equal(t, "cannot be taken over: needs the secret ACME_KEY for api.acme.example, which is not declared; "+
		"declare it in `env.secret.yaml`", reasonsByName(offer, answer)["model"])
}

func TestImportSummaryLeavesOutDependantsAfterACollisionNo(t *testing.T) {
	t.Parallel()
	ui := scripted("a", "a")
	offer := summaryOffer(t, "codex", "/home/u/.codex/config.toml",
		"model = \"m\"\nmodel_provider = \"corp\"\n[model_providers.corp]\nname = \"plainvalue42\"\n"+
			"base_url = \"https://llm.corp.example/v1\"\nexperimental_bearer_token = \"plainvalue42\"\n")
	takeEveryAdvice(&offer)
	offer.ConfigDir = "/home/u/.config/agents-sandbox/slugs/widget/codex"

	answer := chooseImportSettings(ui, offer)

	require.Len(t, ui.ConfirmCalls, 1)
	require.Contains(t, ui.questions[1],
		"`model_provider` cannot stay without `model_providers.corp`, so it is left out too.")
	require.Contains(t, ui.questions[1], offer.ConfigDir)
	require.ElementsMatch(t, []string{"model_provider", "model_providers.corp"}, namesOf(offer, answer.LeftOut))
}

func TestImportSummaryEscapesACollidingValueInTheQuestion(t *testing.T) {
	t.Parallel()
	ui := scripted("a", "a")
	offer := claudeOffer(t, `{"env":{"ANTHROPIC_API_KEY":"plain\u001bvalue42"},"fooPolicy":{"x":"plain\u001bvalue42"}}`)
	takeEveryAdvice(&offer)

	answer := chooseImportSettings(ui, offer)

	require.Len(t, ui.ConfirmCalls, 1)
	require.NotContains(t, ui.ConfirmCalls[0], "\x1b")
	require.Contains(t, ui.ConfirmCalls[0], `plain\x1bvalue42`)
	require.True(t, answer.DeclinedPlainText)
	require.NotContains(t, strings.Join(ui.questions, "\n"), "\x1b")
}

func TestReportLeftOutSettingsNotesAProviderNameValue(t *testing.T) {
	t.Parallel()
	ui := &termiotest.Mock{}

	reportLeftOutSettings(ui, "opencode2", false, firstrun.SeedResult{PlainTextProviders: []string{"lm-studio"}})

	require.Contains(t, ui.InfoCalls, "first-run setup: "+transfer.ProviderNameNote("lm-studio"))
}

func TestReportLeftOutSettingsShowsTheCollisionHint(t *testing.T) {
	t.Parallel()
	ui := &termiotest.Mock{}
	hint := firstrun.PlainTextLeftOutHint("/home/u/.config/agents-sandbox/slugs/widget/opencode2")

	reportLeftOutSettings(ui, "opencode2", false, firstrun.SeedResult{PlainTextLeftOutHint: hint})

	require.Contains(t, ui.InfoCalls, "first-run setup: "+hint)
}

func TestImportSummaryShowsAReviewedCodexMCPServerAndItsURL(t *testing.T) {
	t.Parallel()
	const address = "https://mcp.example.com/gw/0123456789abcdef0123456789abcdef/mcp"
	ui := scripted("a")
	policy, ok := transfer.PolicyFor("codex")
	require.True(t, ok)
	request := transfer.UnitWalkRequest{
		Policy: policy, Direction: transfer.TransferSeed,
		Files: []transfer.UnitFile{{
			Path: "/home/u/.codex/config.toml",
			Content: []byte("[mcp_servers.remote]\nurl = \"" + address +
				"\"\nbearer_token_env_var = \"MCP_TOKEN\"\n"),
		}},
		Shared: transfer.TransferRequest{
			Direction: transfer.TransferSeed, DeclaredEnvVars: map[string][]string{"MCP_TOKEN": {"mcp.example.com"}},
		},
	}
	offer := firstrun.SummaryOffer{
		Agent: "codex", HostPaths: []string{"/home/u/.codex/config.toml"}, Hidden: nil,
		Review: func(leftOut []int, approvals []transfer.PlainTextOccurrence) transfer.ImportReview {
			withApprovals := request
			withApprovals.PlainTextApprovals = approvals
			return transfer.ReviewImport(withApprovals, leftOut)
		},
	}

	chooseImportSettings(ui, offer)

	require.Contains(t, ui.questions[0], "Take over:")
	require.Contains(t, ui.questions[0], address)
	require.NotContains(t, ui.questions[0], "harmless:")
}

func TestImportSummaryNamesTheFileOfEachSettingOfTwoFiles(t *testing.T) {
	t.Parallel()
	ui := scripted("n")

	chooseImportSettings(ui, opencode2Offer(t,
		"/home/u/.config/opencode/opencode.json", `{"model":"anthropic/claude-sonnet-4-5"}`,
		"/home/u/.config/opencode/opencode.jsonc", `{"username":"u"}`))

	require.Contains(t, ui.questions[0], "in opencode.json")
	require.Contains(t, ui.questions[0], "in opencode.jsonc")
}

func TestImportSummaryNamesWhatStillMentionsALeftOutServer(t *testing.T) {
	t.Parallel()
	ui := scripted("n")

	chooseImportSettings(ui, opencode2Offer(t, "/home/u/.config/opencode/opencode.json",
		`{"mcp":{"jira":{"type":"local","command":["jira-mcp"]}},"username":"jira"}`))

	require.Contains(t, ui.questions[0], "mentions it and keeps the mention")
}

func TestImportSummarySaysWhatAppliesWithoutASetting(t *testing.T) {
	t.Parallel()
	ui := scripted("n")

	chooseImportSettings(ui, claudeOffer(t, `{"permissions":{"defaultMode":"plan"}}`))

	require.Contains(t, ui.questions[0], "without it: ")
}

func TestImportSummarySaysWhenNothingCanBeImportedAsChosen(t *testing.T) {
	t.Parallel()
	ui := scripted("n")
	offer := claudeOffer(t, `{"model":"opus"}`)
	base := offer.Review
	offer.Review = func(leftOut []int, approvals []transfer.PlainTextOccurrence) transfer.ImportReview {
		result := base(leftOut, approvals)
		result.Refusals = []transfer.UnitRefusal{{
			File: "/home/u/.claude/settings.json", Refusal: transfer.FileRefusal(transfer.ReasonExcludedPath),
		}}
		return result
	}

	answer := chooseImportSettings(ui, offer)

	require.True(t, answer.ImportNothing)
	require.Contains(t, ui.questions[len(ui.questions)-1], "As chosen, nothing can be imported: ")
}

func TestImportSummaryNamesASettingThatFailsForNoSingleLeftOutOne(t *testing.T) {
	t.Parallel()
	summary := newImportSummary(claudeOffer(t, `{"model":"opus"}`))
	setting := summary.review.Settings[0]
	setting.Invalid = &transfer.TransferRefusal{Reason: transfer.ReasonAmbiguousDocument}

	require.Equal(t, "`model` is left out too: "+setting.Invalid.Explanation()+".", summary.dependsNote(setting))
}

func TestImportSummaryTakesOverWhatTheQuestionIsAnsweredWith(t *testing.T) {
	t.Parallel()
	ui := scripted("a", "t")

	answer := chooseImportSettings(ui, claudeOffer(t, `{"fooPolicy":true}`))

	require.Empty(t, answer.LeftOut)
	require.Equal(t, []string{"first-run setup: taking over fooPolicy"}, ui.WarnCalls)
}

func TestReportLeftOutSettingsHintsAtTheSetupOnlyOutsideIt(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		setup bool
		hint  bool
	}{"first run": {false, true}, "setup": {true, false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ui := &termiotest.Mock{}

			reportLeftOutSettings(ui, "codex", test.setup, firstrun.SeedResult{ImportDeclined: true})

			require.Contains(t, ui.InfoCalls[0], "imported nothing of your codex config")
			require.Equal(t, test.hint,
				slices.Contains(ui.InfoCalls,
					"first-run setup: to import it later, run: agents-sandbox run --agent codex --setup"))
		})
	}
}

func TestImportSummaryFollowsTheAdviceThatASwitchChanges(t *testing.T) {
	t.Parallel()
	ui := scripted("c", "a")
	ui.inputs = []string{"1"}
	offer := summaryOffer(t, "codex", "/home/u/.codex/config.toml",
		"sandbox_mode = \"read-only\"\nweb_search = \"indexed\"\n")

	answer := chooseImportSettings(ui, offer)

	require.Contains(t, ui.questions[0], "Take over:\n    1  sandbox_mode")
	require.Contains(t, ui.questions[0], "Leave out:\n    2  web_search")
	require.Contains(t, ui.questions[1], "Take over:\n    2  web_search")
	require.Equal(t, []string{"sandbox_mode"}, namesOf(offer, answer.LeftOut))
}

func TestImportSummaryKeepsASwitchedSettingWhenItsAdviceChanges(t *testing.T) {
	t.Parallel()
	ui := scripted("c", "c", "a")
	ui.inputs = []string{"2", "1 2"}
	offer := summaryOffer(t, "codex", "/home/u/.codex/config.toml",
		"sandbox_mode = \"read-only\"\nweb_search = \"indexed\"\n")

	answer := chooseImportSettings(ui, offer)

	require.Equal(t, []string{"sandbox_mode", "web_search"}, namesOf(offer, answer.LeftOut))
}

func TestImportSummaryWarnsAboutAnOffListWord(t *testing.T) {
	t.Parallel()
	ui := scripted("a", "t")
	offer := claudeOffer(t, `{"permissions":{"defaultMode":"hunter2"}}`)

	answer := chooseImportSettings(ui, offer)

	require.Empty(t, answer.LeftOut)
	require.Contains(t, ui.questions[0], "uses a value agents-sandbox has not reviewed")
	require.NotContains(t, ui.questions[0], "hunter2")
	require.Contains(t, ui.questions[1], "Warning: it uses a value agents-sandbox has not reviewed.")
	require.NotContains(t, ui.questions[1], "hunter2")
	require.Equal(t, []string{
		"first-run setup: taking over permissions.defaultMode: uses a value agents-sandbox has not reviewed",
	}, ui.WarnCalls)
}

func TestImportSummaryWarnsAboutAnUnreviewedEndpointPath(t *testing.T) {
	t.Parallel()
	ui := scripted("a", "t")
	offer := claudeOffer(t, `{"env":{"ANTHROPIC_AUTH_TOKEN":"sk-gateway-0123456789abcdefghij",`+
		`"ANTHROPIC_BASE_URL":"https://llm.example.com/gateway"}}`)

	answer := chooseImportSettings(ui, offer)

	require.Empty(t, answer.LeftOut)
	require.Contains(t, ui.questions[0], "a) Accept (default) - as listed; 1 asked next")
	require.Contains(
		t,
		ui.questions[1],
		"Warning: it sends requests and any key to llm.example.com, a host nobody reviewed for this provider, at an unreviewed URL path.",
	)
	require.Equal(t, []string{
		"first-run setup: taking over env.ANTHROPIC_AUTH_TOKEN, env.ANTHROPIC_BASE_URL: " +
			"sends requests and any key to llm.example.com, a host nobody reviewed for this provider, at an unreviewed URL path, not reviewed",
	}, ui.WarnCalls)
}

func TestImportSummaryRepeatsAnEndpointWarningOfASavedPattern(t *testing.T) {
	t.Parallel()
	ui := scripted("a", "t")
	policy, ok := transfer.PolicyFor("claude-code")
	require.True(t, ok)
	pattern, err := keypattern.Compile("env.ANTHROPIC_BASE_URL")
	require.NoError(t, err)
	request := transfer.UnitWalkRequest{
		Policy: policy, Direction: transfer.TransferSeed,
		Files: []transfer.UnitFile{{
			Path:    "/home/u/.claude/settings.json",
			Content: []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://llm.example.com/gateway"}}`),
		}},
		Shared: transfer.TransferRequest{
			Direction: transfer.TransferSeed, UserPatterns: []keypattern.Pattern{pattern},
		},
	}

	chooseImportSettings(ui, firstrun.SummaryOffer{
		Agent: "claude-code", HostPaths: []string{"/home/u/.claude/settings.json"}, Hidden: nil,
		Review: func(leftOut []int, approvals []transfer.PlainTextOccurrence) transfer.ImportReview {
			withApprovals := request
			withApprovals.PlainTextApprovals = approvals
			return transfer.ReviewImport(withApprovals, leftOut)
		},
	})

	require.Equal(t, []string{
		"first-run setup: taking over env.ANTHROPIC_BASE_URL: " +
			"sends requests and any key to llm.example.com, a host nobody reviewed for this provider, at an unreviewed URL path",
	}, ui.WarnCalls)
}

func TestOnlyASettingWithNothingToSayShowsAsItsNameAlone(t *testing.T) {
	t.Parallel()
	require.True(t, collapses(transfer.ImportSetting{Effect: transfer.EffectHarmless}))

	for name, setting := range map[string]transfer.ImportSetting{
		"undecided":    {Effect: transfer.EffectUndecided},
		"with reason":  {Effect: transfer.EffectHarmless, Reason: "a model the catalogue does not list"},
		"with secret":  {Effect: transfer.EffectHarmless, Secrets: []transfer.HeaderSecret{{}}},
		"with consent": {Effect: transfer.EffectHarmless, Consent: []transfer.DeclarablePath{{}}},
	} {
		require.False(t, collapses(setting), name)
	}
}

// TestImportSummaryNamesTheHeaderScopeInTheValueColumn pins the scope a
// stored secret shows beside its host: the one header's name, authentication
// headers when several share it, and none when no limit binds it or the line's
// secrets scope differently.
func TestImportSummaryNamesTheHeaderScopeInTheValueColumn(t *testing.T) {
	t.Parallel()
	setting := func(secrets ...transfer.HeaderSecret) firstrun.SummaryOffer {
		return reviewedOffer(func([]int) []transfer.ImportSetting {
			return []transfer.ImportSetting{{
				Name: "providers.corp.headers", Effect: transfer.EffectHarmless,
				Paths: [][]string{{"providers", "corp", "headers"}}, Secrets: secrets,
			}}
		})
	}
	for name, test := range map[string]struct {
		secrets []transfer.HeaderSecret
		scope   string
		noScope bool
	}{
		"one header":      {[]transfer.HeaderSecret{{Host: "a.example.net", HeaderFields: []string{"x-token"}}}, "(x-token header only)", false},
		"several headers": {[]transfer.HeaderSecret{{Host: "a.example.net", HeaderFields: []string{"authorization", "x-api-key"}}}, "(authentication headers only)", false},
		"no header limit": {[]transfer.HeaderSecret{{Host: "a.example.net"}}, "stored as a secret for a.example.net", true},
		"scopes that differ": {
			[]transfer.HeaderSecret{
				{Host: "a.example.net", HeaderFields: []string{"x-one"}},
				{Host: "a.example.net", HeaderFields: []string{"x-two"}},
			},
			"stored as a secret for a.example.net", true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ui := scripted("a")

			chooseImportSettings(ui, setting(test.secrets...))

			require.Contains(t, ui.questions[0], test.scope)
			if test.noScope {
				require.NotContains(t, ui.questions[0], "header only")
				require.NotContains(t, ui.questions[0], "authentication headers")
			}
		})
	}
}

// reviewedOffer offers settings whose review depends on what is left out.
func reviewedOffer(review func(leftOut []int) []transfer.ImportSetting) firstrun.SummaryOffer {
	return firstrun.SummaryOffer{
		Agent: "claude-code", HostPaths: []string{"/h/settings.json"}, Hidden: nil,
		Review: func(leftOut []int, approvals []transfer.PlainTextOccurrence) transfer.ImportReview {
			return transfer.ImportReview{
				Settings: review(leftOut), LeftOutPaths: nil, Refusals: nil,
				PlainTextProviders: nil, PlainTextCollisions: nil,
			}
		},
	}
}

func advised(name string, advice transfer.ImportAdvice) transfer.ImportSetting {
	return transfer.ImportSetting{Name: name, Paths: [][]string{{name}}, Advice: advice}
}

func TestTooLongToRead(t *testing.T) {
	t.Parallel()
	require.False(t, tooLongToRead(strings.Repeat("\n", 199)))
	require.True(t, tooLongToRead(strings.Repeat("\n", 200)))
	require.False(t, tooLongToRead(strings.Repeat("x", 16384)))
	require.True(t, tooLongToRead(strings.Repeat("x", 16385)))
}

func TestImportSummaryImportsNothingWhenAFailedQuestionStillAnswers(t *testing.T) {
	t.Parallel()
	ui := scripted()
	asked := 0
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		asked++
		if asked == 1 {
			return summaryAccept, errors.New("closed")
		}
		return "", errors.New("closed")
	}

	answer := chooseImportSettings(ui, claudeOffer(t, `{"model":"opus"}`))

	require.Equal(t, firstrun.SummaryAnswer{ImportNothing: true}, answer)
	require.Equal(t, 1, asked)
}

func TestImportSummaryStopsAtTheFirstFailedQuestion(t *testing.T) {
	t.Parallel()
	const six = `{"a1":1,"a2":1,"a3":1,"a4":1,"a5":1,"a6":1}`
	for name, test := range map[string]struct {
		content    string
		answers    []string
		leaveAll   bool
		confirmErr error
		asked      int
	}{
		"the numbers":            {`{"model":"opus"}`, []string{"c", "a"}, false, nil, 1},
		"one setting":            {`{"fooPolicy":1}`, []string{"a"}, false, nil, 2},
		"declining to leave out": {six, []string{"a"}, false, errors.New("closed"), 1},
		"agreeing to leave out":  {six, []string{"a"}, true, errors.New("closed"), 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ui := scripted(test.answers...)
			ui.ConfirmResult, ui.ConfirmErr = test.leaveAll, test.confirmErr

			answer := chooseImportSettings(ui, claudeOffer(t, test.content))

			require.Equal(t, firstrun.SummaryAnswer{ImportNothing: true}, answer)
			require.Len(t, ui.questions, test.asked)
		})
	}
}

func TestImportSummaryFollowsAnAdviceThatOnlyAChoiceChanges(t *testing.T) {
	t.Parallel()
	calls := 0
	offer := reviewedOffer(func([]int) []transfer.ImportSetting {
		calls++
		if calls == 1 {
			return []transfer.ImportSetting{advised("a", transfer.AdviseTakeOver)}
		}
		return []transfer.ImportSetting{advised("a", transfer.AdviseNothing)}
	})
	summary := newImportSummary(offer)

	require.True(t, summary.settle())
	require.Equal(t, stateUndecided, summary.selection.State(0))
}

func TestImportSummaryShowsAgainWhatAnAnswerChanged(t *testing.T) {
	t.Parallel()
	refusal := &transfer.TransferRefusal{Reason: transfer.ReasonAmbiguousDocument}
	for name, changed := range map[string]func() transfer.ImportSetting{
		"advice": func() transfer.ImportSetting { return advised("b", transfer.AdviseLeaveOut) },
		"invalid": func() transfer.ImportSetting {
			setting := advised("b", transfer.AdviseTakeOver)
			setting.Invalid = refusal
			return setting
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ui := scripted("a", "l", "a")
			offer := reviewedOffer(func(leftOut []int) []transfer.ImportSetting {
				second := advised("b", transfer.AdviseTakeOver)
				if slices.Contains(leftOut, 0) {
					second = changed()
				}
				return []transfer.ImportSetting{advised("a", transfer.AdviseNothing), second}
			})

			answer := chooseImportSettings(ui, offer)

			require.Len(t, ui.questions, 3)
			require.ElementsMatch(t, []int{0, 1}, answer.LeftOut)
		})
	}
}

func TestImportSummaryKeepsAnAnsweredSettingWhenItsAdviceChanges(t *testing.T) {
	t.Parallel()
	ui := scripted("a", "t", "l")
	offer := reviewedOffer(func(leftOut []int) []transfer.ImportSetting {
		first := advised("a", transfer.AdviseNothing)
		if slices.Contains(leftOut, 1) {
			first.Advice = transfer.AdviseLeaveOut
		}
		return []transfer.ImportSetting{first, advised("b", transfer.AdviseNothing)}
	})

	answer := chooseImportSettings(ui, offer)

	require.Equal(t, firstrun.SummaryAnswer{LeftOut: []int{1}, Reasons: map[int]string{1: "you left it out"}}, answer)
}

func TestImportSummaryAddsNoNoteForASettingItsAdviceLeavesOut(t *testing.T) {
	t.Parallel()
	calls := 0
	offer := reviewedOffer(func([]int) []transfer.ImportSetting {
		calls++
		setting := advised("a", transfer.AdviseTakeOver)
		if calls == 2 {
			setting.Advice = transfer.AdviseLeaveOut
			setting.Invalid = &transfer.TransferRefusal{Reason: transfer.ReasonAmbiguousDocument}
		}
		return []transfer.ImportSetting{setting}
	})
	summary := newImportSummary(offer)

	summary.settle()

	require.Empty(t, summary.notes)
}

func TestImportSummaryNumbersASettingByNameOnlyWhileItIsTakenOver(t *testing.T) {
	t.Parallel()
	harmless := advised("b", transfer.AdviseLeaveOut)
	harmless.Effect = transfer.EffectHarmless

	summary := newImportSummary(reviewedOffer(func([]int) []transfer.ImportSetting {
		return []transfer.ImportSetting{advised("a", transfer.AdviseLeaveOut), harmless}
	}))

	require.Equal(t, []int{0, 1}, summary.selection.Numbered())
}

func TestCollapsesOnlyWhatNeedsNoAttention(t *testing.T) {
	t.Parallel()
	require.True(t, collapses(transfer.ImportSetting{Effect: transfer.EffectHarmless}))
	require.False(t, collapses(transfer.ImportSetting{
		Effect: transfer.EffectHarmless, Consent: []transfer.DeclarablePath{{Path: []string{"a"}}},
	}))
	require.False(t, collapses(transfer.ImportSetting{
		Effect: transfer.EffectHarmless, Secrets: []transfer.HeaderSecret{{}},
	}))
}

func TestImportSummaryExplainsUnreviewedSettingsWhereverTheyStand(t *testing.T) {
	t.Parallel()
	unreviewed := advised("a", transfer.AdviseTakeOver)
	unreviewed.Consent = []transfer.DeclarablePath{{Path: []string{"a"}}}
	summary := newImportSummary(reviewedOffer(func([]int) []transfer.ImportSetting {
		return []transfer.ImportSetting{unreviewed, advised("b", transfer.AdviseLeaveOut)}
	}))

	rendered := summary.render(nil)

	require.Contains(t, rendered, "saves its name")
	require.NotContains(t, rendered, "harmless:")
}

func TestColumnWidthsAreBounded(t *testing.T) {
	t.Parallel()
	names, values := columnWidths(nil)
	require.Zero(t, names)
	require.Zero(t, values)

	names, values = columnWidths([]summaryRow{{name: strings.Repeat("n", 45), value: strings.Repeat("v", 45)}})

	require.Equal(t, 30, names)
	require.Equal(t, 40, values)
}

func TestImportSummaryValueNamesTheLineWhereThereIsOne(t *testing.T) {
	t.Parallel()
	summary := newImportSummary(claudeOffer(t, `{"model":"opus"}`))

	require.Empty(t, summary.value(transfer.ImportSetting{Line: 0}))
	require.Equal(t, "line 1", summary.value(transfer.ImportSetting{Line: 1}))
}

func TestFixedReasonAddsWhatFormattersLose(t *testing.T) {
	t.Parallel()
	reason := fixedReason(transfer.ImportSetting{
		Paths: [][]string{{"formatter"}}, Missing: []transfer.MissingSecret{{EnvVar: "K"}},
	})

	require.Equal(t, "cannot be taken over: needs the secret K, which is not declared; "+
		"your formatters do not run in the sandbox", reason)
}

func TestFixedReasonLeavesOutTheAdviceWhenItsOwnMeaningExplainsTheValue(t *testing.T) {
	t.Parallel()
	reason := fixedReason(transfer.ImportSetting{
		Paths: [][]string{{"approval_policy"}},
		Refusal: &transfer.TransferRefusal{
			Reason:  transfer.ReasonValueOutsideDomain,
			Meaning: "codex no longer accepts `untrusted` and does not start with it",
		},
	})

	require.Equal(t, "cannot be taken over: codex no longer accepts `untrusted` and does not start with it", reason)
}

func TestRefusalFieldClauseNamesAFieldNoPathOfTheRowCovers(t *testing.T) {
	t.Parallel()
	clause := refusalFieldClause(transfer.ImportSetting{
		Paths: [][]string{{"model_providers", "corp", "request_max_retries_other"}},
		Refusal: &transfer.TransferRefusal{
			Reason:   transfer.ReasonValueOutsideDomain,
			Location: []string{"model_providers", "corp", "request_max_retries"},
		},
	})

	require.Equal(t, " (at `model_providers.corp.request_max_retries`)", clause)
}

func TestImportSummaryAnnouncesASingleUndecidedSetting(t *testing.T) {
	t.Parallel()
	summary := newImportSummary(claudeOffer(t, `{"fooPolicy":true}`))

	require.Equal(t, "as listed; 1 asked next", summary.choices()[0].Description)
}

func TestImportSummaryQuestionNamesTheLineWhereThereIsOne(t *testing.T) {
	t.Parallel()
	for line, where := range map[int]string{0: "(/h/f)", 1: "(/h/f, line 1)"} {
		summary := newImportSummary(reviewedOffer(func([]int) []transfer.ImportSetting {
			setting := advised("a", transfer.AdviseNothing)
			setting.File, setting.Line = "/h/f", line
			return []transfer.ImportSetting{setting}
		}))
		ui := scripted(settingTake)

		require.NoError(t, summary.askSetting(ui, 0))

		require.Contains(t, ui.questions[0], where)
		require.Equal(t, stateTake, summary.selection.State(0))
	}
}

func TestImportSummaryQuestionOmitsTheLeftOutLineWithoutAWarning(t *testing.T) {
	t.Parallel()
	summary := newImportSummary(reviewedOffer(func([]int) []transfer.ImportSetting {
		return []transfer.ImportSetting{advised("a", transfer.AdviseNothing)}
	}))
	ui := scripted(settingTake)

	require.NoError(t, summary.askSetting(ui, 0))

	require.NotContains(t, ui.questions[0], "Left out:")
}

func TestImportSummaryRepeatsTakingOverWhatRunsAProgram(t *testing.T) {
	t.Parallel()
	setting := advised("a", transfer.AdviseTakeOver)
	setting.Effect = transfer.EffectRunsProgram
	setting.Reason = "runs a program"
	summary := newImportSummary(reviewedOffer(func([]int) []transfer.ImportSetting {
		return []transfer.ImportSetting{setting}
	}))
	ui := &termiotest.Mock{}

	summary.repeatChoices(ui)

	require.Equal(t, []string{"first-run setup: taking over a: runs a program"}, ui.WarnCalls)
}

func TestImportSummaryRepeatsAfterANotReviewedSetting(t *testing.T) {
	t.Parallel()
	unreviewed := advised("unreviewed", transfer.AdviseTakeOver)
	unreviewed.Effect = transfer.EffectLoosens
	unreviewed.Reason = notReviewedReason
	runner := advised("runner", transfer.AdviseTakeOver)
	runner.Effect = transfer.EffectRunsProgram
	runner.Reason = "runs a program"
	summary := newImportSummary(reviewedOffer(func([]int) []transfer.ImportSetting {
		return []transfer.ImportSetting{unreviewed, runner}
	}))
	ui := &termiotest.Mock{}

	summary.repeatChoices(ui)

	if diff := cmp.Diff([]string{
		"first-run setup: taking over unreviewed",
		"first-run setup: taking over runner: runs a program",
	}, ui.WarnCalls); diff != "" {
		t.Error(diff)
	}
}

func TestImportSummarySaysWhereNodeComesFrom(t *testing.T) {
	t.Parallel()
	const base = "needs node, which the default sandbox image lacks – "
	for name, test := range map[string]struct {
		nodeAddState firstrun.NodeAddState
		want         string
	}{
		"asks next": {
			nodeAddState: firstrun.NodeAddAsksNext,
			want:         base + "you are asked next whether to add it to .agents-sandbox/Dockerfile",
		},
		"agreed": {
			nodeAddState: firstrun.NodeAddAgreed,
			want:         base + "agents-sandbox adds it to .agents-sandbox/Dockerfile",
		},
		"declined": {
			nodeAddState: firstrun.NodeAddDeclined,
			want:         base + "left out, you declined adding it",
		},
		"user adds": {
			nodeAddState: firstrun.NodeAddUserAdds,
			want:         base + "make sure your .agents-sandbox/Dockerfile installs it",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ui := scripted()
			offer := claudeOffer(t, `{"statusLine":{"type":"command","command":"~/bin/status.sh"}}`)
			offer.NodeAddState = test.nodeAddState
			offer.Programs = map[int]firstrun.ProgramCheck{0: {NeedsNode: true}}

			chooseImportSettings(ui, offer)

			require.Contains(t, ui.questions[0], test.want)
		})
	}
}

func TestImportSummaryWarnsAboutProgramsAndSaysWhatTheyNeed(t *testing.T) {
	t.Parallel()
	ui := scripted("c", "a")
	ui.inputs = []string{"1"}
	offer := claudeOffer(t, `{"statusLine":{"type":"command","command":"~/bin/status.sh"}}`)
	offer.Programs = map[int]firstrun.ProgramCheck{0: {Notes: []string{"first note", "second note"}}}

	answer := chooseImportSettings(ui, offer)

	require.Empty(t, answer.LeftOut)
	require.Contains(t, ui.questions[0], "Leave out:\n    1  statusLine")
	require.Contains(t, ui.questions[0], "runs a program, not reviewed; first note; second note\n")
	require.Contains(t, ui.questions[0], programWarning)
	require.Equal(t, []string{
		"first-run setup: taking over statusLine: runs a program, not reviewed; first note; second note",
	}, ui.WarnCalls)
}

func TestImportSummaryShowsOneEnvironmentHintForImportedCommands(t *testing.T) {
	t.Parallel()
	ui := scripted("c", "a")
	ui.inputs = []string{"1 2"}
	settings := []transfer.ImportSetting{
		programSetting("mcp_servers.jira"),
		programSetting("notify"),
	}
	offer := reviewedOffer(func([]int) []transfer.ImportSetting { return settings })

	answer := chooseImportSettings(ui, offer)

	const hint = "Imported commands see only the sandbox's environment; variables from your host are not copied. " +
		"Define the ones they need in the launcher's env or secret files."
	require.Empty(t, answer.LeftOut)
	require.Len(t, ui.questions, 2)
	require.NotContains(t, ui.questions[0], hint)
	require.Equal(t, 1, strings.Count(ui.questions[1], hint))
}

func TestImportSummaryShowsEnvironmentHintForHiddenImportedCommand(t *testing.T) {
	t.Parallel()
	ui := scripted("a")
	offer := reviewedOffer(func([]int) []transfer.ImportSetting {
		return []transfer.ImportSetting{
			programSetting("hooks"),
			advised("model", transfer.AdviseTakeOver),
		}
	})
	offer.Hidden = map[int]bool{0: true}

	answer := chooseImportSettings(ui, offer)

	require.Empty(t, answer.LeftOut)
	require.Contains(t, ui.questions[0], importedCommandEnvironmentHint)
}

func TestImportSummaryOmitsEnvironmentHintWhenNoCommandIsImported(t *testing.T) {
	t.Parallel()
	commandOffer := reviewedOffer(func([]int) []transfer.ImportSetting {
		return []transfer.ImportSetting{programSetting("notify")}
	})
	for name, offer := range map[string]firstrun.SummaryOffer{
		"no command":       claudeOffer(t, `{"model":"opus"}`),
		"command left out": commandOffer,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ui := scripted("a")

			chooseImportSettings(ui, offer)

			for _, question := range ui.questions {
				require.NotContains(t, question, "Imported commands see only the sandbox's environment")
			}
		})
	}
}

func programSetting(name string) transfer.ImportSetting {
	setting := advised(name, transfer.AdviseLeaveOut)
	setting.Effect = transfer.EffectRunsProgram
	setting.Reason = "runs a program"
	return setting
}
