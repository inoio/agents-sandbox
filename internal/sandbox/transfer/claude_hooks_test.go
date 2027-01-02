package transfer

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
)

func hooksDocument(t *testing.T, content string) *configdecode.TransferDocument {
	t.Helper()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), 1<<20)
	require.NoError(t, err)
	return document
}

func TestReviewHooksSplitsHandlersByWhetherTheyCanRun(t *testing.T) {
	t.Parallel()
	document := hooksDocument(t, `{"hooks":{
		"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"~/bin/guard"}]}],
		"Stop":[{"hooks":[
			{"type":"command","command":"echo done"},
			{"type":"prompt","prompt":"Are the tests green?"},
			{"type":"http","url":"https://example.com"},
			{"type":"command","command":"printf","args":["%s","a b"]}]}]}}`)

	review, ok := ReviewHooks(document, nil)

	require.True(t, ok)
	require.Equal(t, []Hook{
		{Event: "Stop", Matcher: "", Shown: "echo done", Reason: "", Command: "echo done", Position: 1},
		{Event: "Stop", Matcher: "", Shown: "prompt: Are the tests green?", Reason: "", Position: 2},
		{Event: "Stop", Matcher: "", Shown: "printf %s a b", Reason: "", Command: "printf", Position: 4},
	}, review.Runnable)
	require.Equal(t, []Hook{
		{
			Event: "PreToolUse", Matcher: "Bash", Shown: "~/bin/guard", Reason: "runs a file the sandbox does not have",
			Command: "~/bin/guard",
		},
		{
			Event:    "Stop",
			Matcher:  "",
			Shown:    "http handler",
			Reason:   "needs a server the sandbox may not reach",
			Position: 3,
		},
	}, review.Blocked)
	require.NotEmpty(t, review.Fingerprint)
}

func TestReviewHooksNeverShowsWhatLooksLikeASecretOrCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		"curl -H 'x-api-key: sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA' example.com",
		"echo " + strings.Repeat("a ", 200),
		"echo \\u001b[2K",
		"curl -u admin:hunter2pass example.com",
		"curl https://hooks.slack.com/services/T0/B0/abc",
		"curl https://example.com/hook/a1b2c3d4e5f6a7b8c9d0",
		"PGPASSWORD=hunter2 echo x",
	} {
		review, ok := ReviewHooks(hooksDocument(t,
			`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"`+command+`"}]}]}}`), nil)

		require.True(t, ok, command)
		require.Empty(t, review.Runnable, command)
		require.Equal(t, "not shown", review.Blocked[0].Shown, command)
	}
}

func TestReviewHooksLeavesAnUnexpectedShapeAlone(t *testing.T) {
	t.Parallel()
	for _, content := range []string{
		`{}`, `{"hooks":{}}`, `{"hooks":[]}`, `{"hooks":{"Stop":{}}}`, `{"hooks":{"Stop":[1]}}`,
		`{"hooks":{"Stop":[{"hooks":[1]}]}}`, `{"hooks":{"Stop":[{"matcher":"x"}]}}`,
		`{"hooks":{"a b":[{"hooks":[{"type":"command","command":"echo"}]}]}}`,
	} {
		_, ok := ReviewHooks(hooksDocument(t, content), nil)

		require.False(t, ok, content)
	}
}

func TestPruneHooksKeepsOnlyWhatCanRun(t *testing.T) {
	t.Parallel()
	document := hooksDocument(t, `{"model":"sonnet","hooks":{
		"Notification":[{"hooks":[{"type":"command","command":"osascript -e 1"}]}],
		"Stop":[{"hooks":[{"type":"command","command":"echo done"},{"type":"command","command":"say done"}]}]}}`)

	require.True(t, pruneHooks(document, nil, []int{1}))

	encoded, err := configdecode.Encode(document)
	require.NoError(t, err)
	require.JSONEq(t,
		`{"model":"sonnet","hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo done"}]}]}}`,
		string(encoded))
}

func TestPruneHooksDropsTheTableWhenNothingCanRun(t *testing.T) {
	t.Parallel()
	document := hooksDocument(t,
		`{"model":"sonnet","hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`)

	require.True(t, pruneHooks(document, nil, nil))

	encoded, err := configdecode.Encode(document)
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"sonnet"}`, string(encoded))
}

func TestReviewHooksImportsNothingThePromptCannotShow(t *testing.T) {
	t.Parallel()
	for _, handler := range []string{
		`{"type":"command","command":"echo","args":"rm -rf x"}`,
		`{"type":"command","command":"echo","args":[1]}`,
		`{"type":"command","command":"echo","shell":"powershell"}`,
		`{"type":"command","command":"echo","once":true}`,
		`{"type":"command","command":"echo","asyncRewake":true}`,
		`{"type":"command","command":"echo","onFailure":"block"}`,
		`{"type":"command","command":"echo","statusMessage":5}`,
		`{"type":"command","command":"echo","if":["Bash(rm *)"]}`,
		`{"type":"command","command":"echo","async":"true"}`,
		`{"type":"command","command":"echo","timeout":"9"}`,
		`{"type":"prompt","prompt":"ok","async":true}`,
		`{"type":"prompt","prompt":"ok","model":"x"}`,
	} {
		review, ok := ReviewHooks(hooksDocument(t, `{"hooks":{"Stop":[{"hooks":[`+handler+`]}]}}`), nil)

		require.True(t, ok, handler)
		require.Empty(t, review.Runnable, handler)
	}
	for _, group := range []string{`"evil":"x",`, `"matcher":["x"],`} {
		_, ok := ReviewHooks(hooksDocument(t,
			`{"hooks":{"Stop":[{`+group+`"hooks":[{"type":"command","command":"echo"}]}]}}`), nil)

		require.False(t, ok, group)
	}
}

func reviewStopHandler(t *testing.T, handler string) Hook {
	t.Helper()
	return reviewHandlerOn(t, "Stop", handler)
}

func reviewHandlerOn(t *testing.T, event, handler string) Hook {
	t.Helper()
	review, ok := ReviewHooks(hooksDocument(t, `{"hooks":{"`+event+`":[{"hooks":[`+handler+`]}]}}`), nil)
	require.True(t, ok, handler)
	hooks := slices.Concat(review.Runnable, review.Blocked)
	require.Len(t, hooks, 1, handler)
	return hooks[0]
}

// A condition or background run changes what the user consents to, so the
// prompt shows it; the status message is only the spinner's label.
func TestReviewHooksShowsWhatChangesWhenOrHowAHandlerRuns(t *testing.T) {
	t.Parallel()
	for handler, shown := range map[string]string{
		`{"type":"command","command":"echo","statusMessage":"Formatting"}`: "echo",
		`{"type":"command","command":"echo","async":false}`:                "echo",
		`{"type":"command","command":"echo","async":true}`:                 "echo (in the background, cannot block)",
		`{"type":"command","command":"echo","if":"Bash(git *)"}`:           "echo (only if Bash(git *))",
		`{"type":"command","command":"echo","if":"Edit(*.ts)","async":true}`: "echo (only if Edit(*.ts)) " +
			"(in the background, cannot block)",
		`{"type":"command","command":"echo","if":"Edit(*.go)","timeout":5}`: "echo (only if Edit(*.go)) " +
			"(times out after 5s)",
		`{"type":"prompt","prompt":"ok","if":"Bash(rm *)","statusMessage":"x"}`: "prompt: ok (only if Bash(rm *))",
		`{"type":"agent","prompt":"ok","statusMessage":"x"}`:                    "agent: ok",
	} {
		hook := reviewHandlerOn(t, "PreToolUse", handler)

		require.Empty(t, hook.Reason, handler)
		require.Equal(t, shown, hook.Shown, handler)
		require.Equal(t, strings.Contains(shown, "in the background"), hook.Background, handler)
	}
}

func TestReviewHooksBlocksAConditionOrStatusMessageItCannotShow(t *testing.T) {
	t.Parallel()
	for _, handler := range []string{
		`{"type":"command","command":"echo","statusMessage":"https://hooks.slack.com/services/T0/B0/x"}`,
		`{"type":"command","command":"echo","if":"Bash(PASSWORD=hunter2 *)"}`,
		`{"type":"command","command":"echo","if":"Bash(a\u0007)"}`,
	} {
		hook := reviewHandlerOn(t, "PreToolUse", handler)

		require.Equal(t, "cannot be shown for review (too long, or it may hold a secret)", hook.Reason, handler)
	}
}

// claude-code evaluates a condition on tool events only and never runs the
// handler elsewhere.
func TestReviewHooksLeavesOutAConditionOnAnotherEvent(t *testing.T) {
	t.Parallel()
	const conditional = `{"type":"command","command":"echo","if":"Bash(git *)"}`
	for event, runs := range map[string]bool{
		"PreToolUse": true, "PostToolUse": true, "PostToolUseFailure": true, "PermissionRequest": true,
		"PermissionDenied": true, "PreSkillShellCommand": true, "Stop": false, "SessionStart": false,
	} {
		hook := reviewHandlerOn(t, event, conditional)

		require.Equal(t, runs, hook.Reason == "", event)
		if !runs {
			require.Contains(t, hook.Reason, "never runs", event)
		}
	}
	require.Equal(t, "say drives the host desktop",
		reviewStopHandler(t, `{"type":"command","command":"say x","if":"Bash(git *)"}`).Reason)
}

func TestReviewHooksRejectsAHandlerWithoutATextToShow(t *testing.T) {
	t.Parallel()
	for _, handler := range []string{
		`{"type":"command"}`,
		`{"type":"command","command":5}`,
		`{"type":"command","command":["rm","-rf"]}`,
		`{"type":"prompt"}`,
		`{"type":"agent","prompt":{}}`,
	} {
		require.Equal(t, "has no text the prompt could show", reviewStopHandler(t, handler).Reason, handler)
	}
}

func TestReviewHooksShowsATextOnlyWhenItCanBeJudgedWhole(t *testing.T) {
	t.Parallel()
	const hidden = "not shown"
	for prompt, shown := range map[string]string{
		strings.Repeat("a", 192):                                          "prompt: " + strings.Repeat("a", 192),
		strings.Repeat("a", 193):                                          hidden,
		`one\ntwo`:                                                        `prompt: one\ntwo`,
		"FOO=abcdefghijklmnopqrst":                                        hidden,
		"https://example.com/abcdefghij12345":                             "prompt: https://example.com/abcdefghij12345",
		"https://example.com/abcdefghij123456":                            hidden,
		"https://example.com/abcdefghijklmnopqrst":                        "prompt: https://example.com/abcdefghijklmnopqrst",
		"https://example.com/abcdefghijklmnopqrst/v1":                     "prompt: https://example.com/abcdefghijklmnopqrst/v1",
		"https://a.example.com/x1 https://b.example.com/abcdefghij123456": hidden,
	} {
		hook := reviewStopHandler(t, `{"type":"prompt","prompt":"`+prompt+`"}`)

		require.Equal(t, shown, hook.Shown, prompt)
	}
}

func TestReviewHooksBlocksARunnableHandlerUnderAMatcherItCannotShow(t *testing.T) {
	t.Parallel()
	for command, reason := range map[string]string{
		"echo":  "cannot be shown for review (too long, or it may hold a secret)",
		"say x": "say drives the host desktop",
	} {
		review, ok := ReviewHooks(hooksDocument(t, `{"hooks":{"Stop":[{"matcher":"`+strings.Repeat("m", 201)+
			`","hooks":[{"type":"command","command":"`+command+`"}]}]}}`), nil)

		require.True(t, ok)
		require.Empty(t, review.Runnable)
		require.Equal(t, reason, review.Blocked[0].Reason)
		require.Equal(t, "not shown", review.Blocked[0].Matcher)
	}
}

func TestReviewHooksJudgesTheExecFormByProgramAndArguments(t *testing.T) {
	t.Parallel()
	require.Empty(t, reviewStopHandler(t, `{"type":"command","command":"git","args":["status"]}`).Reason)
	require.NotEmpty(t, reviewStopHandler(t, `{"type":"command","command":"git","args":["commit"]}`).Reason)
}

// The node family runs once the offered node block is accepted, so a hook that
// calls it is offered like a hook that runs a node script, in both forms. The
// exec form keeps its program in Command, which the node question reads.
func TestReviewHooksAdmitsTheNodeFamily(t *testing.T) {
	t.Parallel()
	for handler, wantCommand := range map[string]string{
		`{"type":"command","command":"npx prettier --check"}`:              "npx prettier --check",
		`{"type":"command","command":"npm run build"}`:                     "npm run build",
		`{"type":"command","command":"node build.js"}`:                     "node build.js",
		`{"type":"command","command":"npx","args":["prettier","--check"]}`: "npx",
		`{"type":"command","command":"node","args":["build.js"]}`:          "node",
	} {
		hook := reviewStopHandler(t, handler)

		require.Empty(t, hook.Reason, handler)
		require.Equal(t, wantCommand, hook.Command, handler)
	}
}

// One valid handler must not carry a table with an unknown part.
func TestReviewHooksRefusesTheWholeTableForOneUnknownPart(t *testing.T) {
	t.Parallel()
	const valid = `{"hooks":[{"type":"command","command":"echo"}]}`
	for _, table := range []string{
		`{"Stop":[` + valid + `,1]}`,
		`{"Stop":[` + valid + `],"PreToolUse":"x"}`,
		`{"Stop":[` + valid + `],"a b":[]}`,
		`{"Stop":[` + valid + `,{"matcher":"x"}]}`,
		`{"Stop":[` + valid + `,{"hooks":{}}]}`,
		`{"Stop":[` + valid + `,{"hooks":[1]}]}`,
	} {
		document := hooksDocument(t, `{"hooks":`+table+`}`)

		_, ok := ReviewHooks(document, nil)
		require.False(t, ok, table)

		require.False(t, pruneHooks(document, nil, nil), table)
		encoded, err := configdecode.Encode(document)
		require.NoError(t, err)
		require.JSONEq(t, `{"hooks":`+table+`}`, string(encoded), "an unknown shape is left as it is")
	}
	_, ok := ReviewHooks(nil, nil)
	require.False(t, ok)
}

func TestTransferPrunesTheReviewedHooksOnly(t *testing.T) {
	t.Parallel()
	const content = `{"model":"sonnet","hooks":{"Stop":[{"hooks":[` +
		`{"type":"command","command":"echo done"},{"type":"command","command":"say done"}]}]}}`
	reviewed := EntryFingerprint(hooksDocument(t, content), []string{"hooks"})
	allowHooks, err := keypattern.Compile("hooks.**")
	require.NoError(t, err)
	transfer := func(fingerprint string, kept []int) TransferResult {
		return Transfer(TransferRequest{
			Path: "settings.json", Content: []byte(content), Policy: claudeCodePolicy{},
			Direction: TransferSeed, UserPatterns: []keypattern.Pattern{allowHooks},
			PruneHooks: fingerprint, KeptHooks: kept,
		})
	}

	pruned := transfer(reviewed, []int{0})
	require.Empty(t, pruned.Refusals)
	require.Contains(t, string(pruned.Content), "echo done")
	require.NotContains(t, string(pruned.Content), "say done")

	for name, changed := range map[string]TransferResult{
		"another table":                transfer("another table", []int{0}),
		"a kept handler that runs not": transfer(reviewed, []int{0, 1}),
	} {
		require.Len(t, changed.Refusals, 1, name)
		require.Equal(t, ReasonOmittedEntryChanged, changed.Refusals[0].Reason, name)
	}
}

// What the prompt lists as left out must be what pruning removes, whatever the
// reason.
func TestPruneHooksRemovesEveryBlockedHandler(t *testing.T) {
	t.Parallel()
	for _, group := range []string{
		`{"matcher":"token=abc123def","hooks":[{"type":"command","command":"echo LEFTOUT"}]}`,
		`{"matcher":"` + strings.Repeat("m", 201) + `","hooks":[{"type":"command","command":"echo LEFTOUT"}]}`,
		`{"matcher":"${x}","hooks":[{"type":"command","command":"echo LEFTOUT"}]}`,
		`{"hooks":[{"type":"command","command":"echo ${LEFTOUT}"}]}`,
		`{"hooks":[{"type":"command","command":"echo","args":["${LEFTOUT}"]}]}`,
		`{"hooks":[{"type":"prompt","prompt":"{env:LEFTOUT}"}]}`,
		`{"hooks":[{"type":"command","command":"say LEFTOUT"}]}`,
		`{"hooks":[{"type":"command","command":"echo LEFTOUT","shell":"x"}]}`,
		`{"hooks":[{"type":"http","url":"https://LEFTOUT.example.com"}]}`,
	} {
		document := hooksDocument(t, `{"hooks":{"Stop":[`+group+`]}}`)
		review, ok := ReviewHooks(document, nil)
		require.True(t, ok, group)
		require.Empty(t, review.Runnable, group)

		require.False(t, pruneHooks(document, nil, []int{0}), group)
		require.True(t, pruneHooks(document, nil, nil), group)

		encoded, err := configdecode.Encode(document)
		require.NoError(t, err)
		require.JSONEq(t, `{}`, string(encoded), group)
	}
}

func TestReviewHooksReasonNeverRepeatsAHiddenText(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"'PASSWORD=hunter2secret'", "ghp_0123456789abcdefghij0123 x"} {
		hook := reviewStopHandler(t, `{"type":"command","command":"`+command+`"}`)

		require.Equal(t, "not shown", hook.Shown, command)
		require.Equal(t, "cannot run in the sandbox", hook.Reason, command)
	}
}

func TestReviewHooksBlocksATypeItDoesNotKnow(t *testing.T) {
	t.Parallel()
	hook := reviewStopHandler(t, `{"type":"sorcery","command":"echo"}`)

	require.Equal(t, "not shown", hook.Shown)
	require.Equal(t, "has a type that is not known", hook.Reason)
}

func TestReviewHooksKeepsTheReasonThatNamesTheProblem(t *testing.T) {
	t.Parallel()
	require.Equal(t, "say drives the host desktop",
		reviewStopHandler(t, `{"type":"command","command":"say ${x}"}`).Reason)
	require.Equal(t, "cannot be shown for review (too long, or it may hold a secret)",
		reviewStopHandler(t, `{"type":"command","command":"echo `+strings.Repeat("a", 200)+`"}`).Reason)
}

// A handler the import walk would refuse is left out on its own.
func TestReviewHooksLeavesOutAHandlerTheImportRefuses(t *testing.T) {
	t.Parallel()
	for handler, reason := range map[string]string{
		`{"type":"command","command":"curl","args":["-d","text=Done","https://ntfy.sh/t"]}`: "holds a credential",
		`{"type":"command","command":"echo ${x}"}`:                                          "the import refuses it",
	} {
		hook := reviewStopHandler(t, handler)

		require.Contains(t, hook.Reason, "the import refuses it", handler)
		require.Contains(t, hook.Reason, reason, handler)
		require.Equal(t, reason == "holds a credential", hook.Shown == "not shown", handler)
	}
	require.Empty(t, reviewStopHandler(t, `{"type":"command","command":"echo","timeout":5}`).Reason)
}

func TestReviewHooksLetsTheLoaderDecideAScriptCall(t *testing.T) {
	document := hooksDocument(t, `{"hooks":{"Stop":[{"hooks":[`+
		`{"type":"command","command":"~/.claude/hooks/ok.sh"},`+
		`{"type":"command","command":"bash ~/.claude/hooks/gone.sh"}]}]}}`)
	asked := map[string]bool{}
	scripts := func(call hookcheck.ScriptCall) string {
		asked[call.Path] = call.Direct
		if call.Path == "gone.sh" {
			return "the script is missing"
		}
		return ""
	}

	review, ok := ReviewHooks(document, scripts)
	pruned := pruneHooks(document, scripts, []int{0})
	left, _ := ReviewHooks(document, scripts)

	if !ok || len(review.Runnable) != 1 || review.Runnable[0].Script != "ok.sh" ||
		len(review.Blocked) != 1 || review.Blocked[0].Reason != "the script is missing" {
		t.Errorf("review = %+v, %v", review, ok)
	}
	if !pruned || !asked["ok.sh"] || asked["gone.sh"] || len(left.Runnable) != 1 || len(left.Blocked) != 0 {
		t.Errorf("asked = %v, left = %+v", asked, left)
	}
}

func TestReviewHooksAsksTheLoaderOnlyAboutScriptCalls(t *testing.T) {
	script := hooksDocument(t, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"~/.claude/hooks/x.sh"}]}]}}`)
	plain := hooksDocument(t, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo hi"}]}]}}`)

	without, _ := ReviewHooks(script, nil)
	with, _ := ReviewHooks(plain, func(hookcheck.ScriptCall) string { return "asked" })

	require.Len(t, without.Blocked, 1, "without a loader no script travels")
	require.Len(t, with.Runnable, 1)
}

func TestScriptLeaksSecretCoversWhatACommandMayNotShow(t *testing.T) {
	for content, want := range map[string]bool{
		"#!/bin/sh\necho done\n":                                  false,
		"curl https://hooks.slack" + ".com/services/T0/B0/abc\n":  true,
		"export TOKEN=ghp_0123456789abcdefghijklmnopqrstuvwxyz\n": true,
		"echo ghp_0123456789abcdefghijklmnopqrstuvwxyz\n":         true,
		"PASSWORD=hunter2\n":                                      true,
	} {
		require.Equal(t, want, ScriptLeaksSecret([]byte(content)), content)
	}
}

// A literal inside an expansion is as much in the text as an assigned one.
func TestScriptLeaksSecretReadsTheOperandsOfParameterExpansions(t *testing.T) {
	const literal = "abcdefgh12345678"
	for content, want := range map[string]bool{
		`export TOKEN="${TOKEN:-` + literal + `}"`:                  true,
		`API_TOKEN=$'abcdefgh'`:                                     true,
		`API_TOKEN=$''`:                                             false,
		`: "${CLIENT_SECRET:=` + literal + `}"`:                     true,
		`echo ${API_KEY-` + literal + `}`:                           true,
		`echo ${MY_PASSWORD=` + literal + `}`:                       true,
		`echo "${PASSWORD:+` + literal + `}"`:                       true,
		`echo "${TOKEN:-"` + literal + `"}"`:                        true,
		`TOKEN="${OTHER:-` + literal + `}"`:                         true,
		`echo "$TOKEN ${TOKEN} ${#TOKEN}"`:                          false,
		`[ -z "${GITHUB_TOKEN+x}" ] && exit 0`:                      false,
		`${GITHUB_TOKEN:+-H "Authorization: Bearer $GITHUB_TOKEN"}`: false,
		`curl ${API_KEY:+-H "Authorization: Bearer ${API_KEY}"}`:    false,
		`curl ${API_KEY:+-H "x-api-key: ` + literal + `"}`:          true,
		`echo "${TOKEN+` + literal + `}"`:                           true,
		`echo "${TOKEN:+enabled}"`:                                  false,
		`echo "${TOKEN:+--title deployment --id ` + literal + `}"`:  true,
		"echo ${TOKEN:+on}\necho ${TOKEN:+" + literal + "}":         true,
		`echo "${TOKEN:+12345678}"`:                                 false,
		`echo "${TOKEN:+$OTHER_V2_VALUE}"`:                          false,
		`echo "${TOKEN_V2_VALUE:+on}"`:                              false,
		`TOKEN_SHA256=${OTHER:+on}`:                                 false,
		`TOKEN=${OTHER:+` + literal + `}`:                           true,
		`TOKEN="${TOKEN:-}" SECRET="${SECRET:-""}"`:                 false,
		`TOKEN="${TOKEN:-$OTHER}"`:                                  false,
		`TOKEN="${TOKEN:-${OTHER}}"`:                                false,
		`TOKEN="${TOKEN:-$(cat ~/.token)}"`:                         false,
		`echo "${TOKEN:?set it first}" "${TOKEN:0:4}"`:              false,
		`DIR="${CACHE_DIR:-/tmp/cache}" n="${N:-none}"`:             false,
		`n="${MAX_TOKENS:-4096}"`:                                   false,
		`MAX_TOKENS="${MAX_TOKENS:-4096}"`:                          false,
		`MAX_TOKENS="${LIMIT:-4096}" t=${TOKEN_COUNT-8}`:            false,
		`n="${MAX_TOKENS:-` + literal + `}"`:                        true,
		`n="${MAX_TOKENS:-4096hunter}"`:                             true,
		`n="${MAX_TOKENS:-4096}${API_TOKEN:-hunter}"`:               true,
		`t="${API_TOKEN:-123456}"`:                                  true,
		`API_TOKEN="${LIMIT:-4096}"`:                                true,
		`API_TOKEN="${MAX:-4096}"`:                                  true,
	} {
		require.Equal(t, want, ScriptLeaksSecret([]byte("#!/bin/sh\n"+content+"\n")), content)
		require.Equal(t, want, shownText(content) == hiddenHook, content)
	}
}

// Each handler is told apart by its position, so two that read the same are
// still selected on their own.
func TestPruneHooksKeepsOnlyTheSelectedHandlers(t *testing.T) {
	t.Parallel()
	document := hooksDocument(t, `{"hooks":{
		"PostToolUse":[{"matcher":"Write","hooks":[{"type":"command","command":"echo a","timeout":1},`+
		`{"type":"command","command":"say b"},{"type":"command","command":"echo a","timeout":2}]}],
		"Stop":[{"hooks":[{"type":"command","command":"echo c"}]}]}}`)
	review, ok := ReviewHooks(document, nil)
	require.True(t, ok)
	var positions []int
	for _, hook := range review.Runnable {
		positions = append(positions, hook.Position)
	}
	require.Equal(t, []int{0, 2, 3}, positions)
	require.Equal(t, 1, review.Blocked[0].Position)

	require.True(t, pruneHooks(document, nil, []int{2}))

	encoded, err := configdecode.Encode(document)
	require.NoError(t, err)
	require.JSONEq(t, `{"hooks":{"PostToolUse":[{"matcher":"Write","hooks":[`+
		`{"type":"command","command":"echo a","timeout":2}]}]}}`, string(encoded))
}

func TestCodeLeaksSecretReadsPythonAndNodeAssignments(t *testing.T) {
	t.Parallel()
	for content, want := range map[string]bool{
		`password = "hunter2"`:                                   true,
		`PASSWORD='letmein'`:                                     true,
		`os.environ['API_TOKEN'] = 'abc'`:                        true,
		`os.environ["API_TOKEN"]="abc"`:                          true,
		`const secretValue = ` + "`abc`":                         true,
		`connect(password=b"hunter2")`:                           true,
		`{token: 'abc'}`:                                         true,
		`{"api-key": 1, "apiKey" : "abc"}`:                       true,
		`post("https://hooks.slack` + `.com/services")`:          true,
		`x = "ghp_0123456789abcdefghijklmnopqrstuvwxyz"`:         true,
		`token = os.environ.get("X", "hunter2")`:                 true,
		`token = os.getenv("X", 'hunter2')`:                      true,
		`const token = process.env.TOKEN || "hunter2"`:           true,
		`const token = process.env.TOKEN ?? 'hunter2'`:           true,
		`token: str = "hunter2"`:                                 true,
		`def f(token: str | None = "hunter2"):`:                  true,
		`token: Optional[str] = "hunter2"`:                       true,
		`cmd = "curl -H 'Authorization: Bearer abcd1234efgh'"`:   true,
		`cmd = "psql password=letmein"`:                          true,
		`post("https://hooks.zapier` + `.com/hooks/catch/1/ab")`: true,
		`post("https://discordapp` + `.com/api/webhooks/1/ab")`:  true,
		`token = os.environ.get("X", "")`:                        false,
		`token = os.environ.get("X", default)`:                   false,
		`const token = process.env.TOKEN || ""`:                  false,
		`token: str = os.environ["X"]`:                           false,
		"if token:\n    name = 'abc'":                            false,
		`api_key=os.environ["API_KEY"]`:                          false,
		`client = Client(api_key=args.api_key)`:                  false,
		`connect(user, password=password, port=1)`:               false,
		`const password=process.env.PASSWORD2||''`:               false,
		"# Authorization: abcdefghijklmnop":                      true,
		"x = 1  # token=abcdefghijklmnopqrstuvwxyz":              true,
		"// api_key: abcdefghijklmnop":                           true,
		"/*\napi_key=abcdefghijklmnop\n*/":                       true,
		`header = "api_key=abcdefghijklmnop"`:                    true,
		`header = 'it\'s api_key=abcdefghijklmnop'`:              true,
		"\"\"\"\napi_key=abcdefghijklmnop\n\"\"\"":               true,
		"'''\napi_key=abcdefghijklmnop\n'''":                     true,
		"const header = `\napi_key=abcdefghijklmnop\n`":          true,
		`Client("it's", api_key=args.api_key)`:                   false,
		`api_key=load_api_key() # don't log`:                     false,
		"api_key=settings.api_key\r\nx = 1":                      false,
		`token=os.environ['X']`:                                  false,
		`token = os.environ["API_TOKEN"]`:                        false,
		`const token=process.env.TOKEN`:                          false,
		`num_tokens=0`:                                           false,
		`tokens=line.split()`:                                    false,
		`if token == "x" or token != 'y': pass`:                  false,
		`token = ""`:                                             false,
		"token = `${process.env.TOKEN}`":                         false,
		`name = "abc"`:                                           false,
	} {
		require.Equal(t, want, CodeLeaksSecret([]byte(content)), content)
	}
}
