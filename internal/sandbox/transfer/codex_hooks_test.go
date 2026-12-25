package transfer

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
)

func reviewCodexHandler(t *testing.T, event, handler string) Hook {
	t.Helper()
	document, known := ParseCodexHooksFile([]byte(`{"hooks":{"` + event + `":[{"hooks":[` + handler + `]}]}}`))
	require.True(t, known, handler)
	review, ok := ReviewCodexHooks(document, nil)
	require.True(t, ok, handler)
	hooks := slices.Concat(review.Runnable, review.Blocked)
	require.Len(t, hooks, 1, handler)
	return hooks[0]
}

func TestReviewCodexHooksShowsWhatCodexRuns(t *testing.T) {
	t.Parallel()
	for handler, shown := range map[string]string{
		`{"type":"command","command":"echo","timeout":30,"statusMessage":"x"}`: "echo (times out after 30s)",
		`{"type":"command","command":"echo","onFailure":"continue"}`:           "echo",
		`{"type":"command","command":"echo","onFailure":"block"}`:              "echo (blocks when it fails)",
		`{"type":"command","command":"echo","async":true}`:                     "echo (in the background, cannot block)",
		`{"type":"command","command":"echo ${USER}"}`:                          "echo ${USER}",
	} {
		hook := reviewCodexHandler(t, "PreToolUse", handler)

		require.Empty(t, hook.Reason, handler)
		require.Equal(t, shown, hook.Shown, handler)
		require.Equal(t, shown == "echo (blocks when it fails)", hook.BlocksOnFailure, handler)
	}
	for _, event := range codexEvents {
		require.Empty(t, reviewCodexHandler(t, event, `{"type":"command","command":"echo"}`).Reason, event)
	}
}

func TestReviewCodexHooksLeavesOutWhatCodexDoesNotRunAsShown(t *testing.T) {
	t.Parallel()
	const unshowable = "has settings the prompt cannot show"
	for _, test := range []struct{ event, handler, reason string }{
		{"PreToolUse", `{"type":"command","command":"echo","if":"Bash(git *)"}`, unshowable},
		{"PreToolUse", `{"type":"command","command":"echo","args":["x"]}`, unshowable},
		{"PreToolUse", `{"type":"command","command":"echo","commandWindows":"x"}`, unshowable},
		{"PreToolUse", `{"type":"command","command":"echo","includeWorkspaceRoots":true}`, unshowable},
		{"PreToolUse", `{"type":"command","command":"echo","additionalContextLimit":0}`, unshowable},
		{"PreToolUse", `{"type":"command","command":"echo","onFailure":"stop"}`, unshowable},
		{"PreToolUse", `{"type":"command","command":"echo","onFailure":1}`, unshowable},
		{"PreToolUse", `{"type":"prompt","prompt":"ok"}`, "codex does not run hooks of this type"},
		{"PreToolUse", `{"type":"agent"}`, "codex does not run hooks of this type"},
		{"PreToolUse", `{"type":"mcp_tool","server":"s","tool":"t"}`, "needs a server the sandbox may not reach"},
		{"PreToolUse", `{"type":"http","url":"https://example.com"}`, "needs a server the sandbox may not reach"},
		{"Notification", `{"type":"command","command":"echo"}`, "codex has no event of this name"},
		{"Stop", `{"type":"command","command":"echo","timeout":1.5}`, "codex accepts only whole seconds as a timeout"},
		{"Stop", `{"type":"command","command":"echo","timeout":-1}`, "codex accepts only whole seconds as a timeout"},
		{
			"SessionEnd", `{"type":"command","command":"echo","onFailure":"block"}`,
			"codex does not run it: a failure of this hook cannot block",
		},
		{
			"PreToolUse", `{"type":"command","command":"echo","onFailure":"block","async":true}`,
			"codex does not run it: a failure of this hook cannot block",
		},
		{"Stop", `{"type":"command","command":"~/.claude/hooks/x.sh"}`, "runs a file the sandbox does not have"},
	} {
		require.Equal(t, test.reason, reviewCodexHandler(t, test.event, test.handler).Reason, test.handler)
	}
}

// Without a reference to refuse, the walk still refuses a credential.
func TestReviewCodexHooksKeepsTheImportsSecretRules(t *testing.T) {
	t.Parallel()
	hook := reviewCodexHandler(t, "Stop",
		`{"type":"command","command":"curl -u admin:hunter2pass example.com ${USER}"}`)

	require.Equal(t, "not shown", hook.Shown)
	require.NotEmpty(t, hook.Reason)
}

func TestParseCodexHooksFileRefusesWhatCodexDoes(t *testing.T) {
	t.Parallel()
	for _, content := range []string{
		``, `[]`, `{"hooks":{}} // note`, `{"Stop":[]}`, `{"hooks":{"Stop":[]},"x":1}`, `{"hooks":{"Stop":{}}}`,
		`{"hooks":{"Stop":[],"Stop":[]}}`, `{"hooks":{"Stop":[{"evil":1,"hooks":[]}]}}`,
	} {
		_, known := ParseCodexHooksFile([]byte(content))
		require.False(t, known, content)
	}
	for content, defines := range map[string]bool{
		`{}`: false, `{"description":"mine","hooks":{}}`: false, `{"hooks":{"Stop":[]}}`: true,
	} {
		document, known := ParseCodexHooksFile([]byte(content))
		require.True(t, known, content)
		require.Equal(t, defines, DefinesHooks(document), content)
	}
}

func TestParseCodexHooksTableRefusesAnUnknownShape(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"hooks = 1\n", "hooks.Stop = 1\n", "[[hooks.Stop]]\nmatcher = nan\n"} {
		_, hooks, err := SplitCodexConfig([]byte(table))
		require.NoError(t, err)

		_, known := ParseCodexHooksTable(hooks)
		require.False(t, known, table)
	}
}

func TestParseCodexHooksTableTakesAConfigWithoutHooks(t *testing.T) {
	t.Parallel()
	document, known := ParseCodexHooksTable(nil)

	require.True(t, known)
	require.False(t, DefinesHooks(document))
}

func TestSplitCodexConfig(t *testing.T) {
	t.Parallel()
	const plain = "# my model\nmodel = \"gpt-5\"\n"
	rest, hooks, err := SplitCodexConfig([]byte(plain))
	require.NoError(t, err)
	require.Equal(t, plain, string(rest), "a config without hooks keeps its bytes")
	require.Nil(t, hooks)

	rest, hooks, err = SplitCodexConfig([]byte(plain + "[hooks.state.\"/x:stop:0:0\"]\ntrusted_hash = \"h\"\n" +
		"[[hooks.Stop]]\n[[hooks.Stop.hooks]]\ntype = \"command\"\ncommand = \"echo\"\n[tui]\ntheme = \"x\"\n"))
	require.NoError(t, err)
	settings, err := configdecode.Decode(configdecode.FormatTOML, rest)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"model": "gpt-5", "tui": map[string]any{"theme": "x"}}, settings)
	require.Len(t, hooks, 2)
	document, known := ParseCodexHooksTable(hooks)
	require.True(t, known)
	encoded, err := configdecode.Encode(document)
	require.NoError(t, err)
	require.JSONEq(t, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo"}]}]}}`, string(encoded))

	rest, hooks, err = SplitCodexConfig([]byte("[[hooks.Stop]]\n"))
	require.NoError(t, err)
	require.Nil(t, rest, "nothing is left without the hooks")
	require.NotNil(t, hooks)

	_, _, err = SplitCodexConfig([]byte("model ="))
	require.Error(t, err)
}

func TestMergedCodexHooksInstallOnlyWhatIsKept(t *testing.T) {
	t.Parallel()
	first, known := ParseCodexHooksFile([]byte(`{"description":"mine","hooks":{
		"Stop":[{"hooks":[{"type":"command","command":"'/home/u/.codex/hooks/x.sh'"},{"type":"mcp_tool"}]}]}}`))
	require.True(t, known)
	second, known := ParseCodexHooksFile([]byte(`{"hooks":{
		"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo pre"}]}],
		"Stop":[{"hooks":[{"type":"command","command":"/home/u/.codex/hooks/y.sh"}]}]}}`))
	require.True(t, known)
	empty, _ := ParseCodexHooksFile([]byte(`{}`))

	merged := MergeCodexHooks([]*configdecode.TransferDocument{first, empty, second}, "/home/u")
	scripts := func(hookcheck.ScriptCall) string { return "" }
	review, ok := ReviewCodexHooks(merged, scripts)
	require.True(t, ok)
	var shown []string
	for _, hook := range review.Runnable {
		shown = append(shown, hook.Shown)
	}
	require.Equal(t, []string{`"$HOME/.codex/hooks/x.sh"`, `"$HOME/.codex/hooks/y.sh"`, "echo pre"}, shown)

	_, ok = CodexHooksFile(merged, scripts, []int{1})
	require.False(t, ok, "a kept handler that cannot run")
	content, ok := CodexHooksFile(merged, scripts, []int{0, 3})
	require.True(t, ok)
	require.JSONEq(t, `{"hooks":{
		"Stop":[{"hooks":[{"type":"command","command":"\"$HOME/.codex/hooks/x.sh\""}]}],
		"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo pre"}]}]}}`, string(content))
}

func TestWithHooksOfKeepsTheManagedHooks(t *testing.T) {
	t.Parallel()
	const trust = "[hooks.state.x]\ntrusted_hash = \"h\"\n"
	const managedHook = "[[hooks.Stop]]\nmatcher = \"mine\"\n"
	for name, test := range map[string]struct {
		session, managed string
		want             map[string]any
	}{
		"only trust":                  {session: "model = \"a\"\n" + trust, managed: "model = \"a\"\n"},
		"only trust, nothing managed": {session: trust},
		"the last setting removed":    {session: trust, managed: "model = \"a\"\n", want: map[string]any{}},
		"trust and a change":          {session: "model = \"b\"\n" + trust, managed: "model = \"a\"\n", want: map[string]any{"model": "b"}},
		"no managed config":           {session: "model = \"b\"\n" + trust, want: map[string]any{"model": "b"}},
		"managed hooks": {
			session: "model = \"b\"\n" + trust, managed: managedHook,
			want: map[string]any{
				"model": "b", "hooks": map[string]any{"Stop": []any{map[string]any{"matcher": "mine"}}},
			},
		},
		"managed hooks the changed session lost": {
			session: "model = \"b\"\n", managed: managedHook,
			want: map[string]any{
				"model": "b", "hooks": map[string]any{"Stop": []any{map[string]any{"matcher": "mine"}}},
			},
		},
		"managed hooks the session lost": {session: "model = \"a\"\n", managed: "model = \"a\"\n" + managedHook},
	} {
		content, changed, err := WithHooksOf([]byte(test.session), []byte(test.managed))
		require.NoError(t, err, name)
		require.Equal(t, test.want != nil, changed, name)
		if changed {
			settings, err := configdecode.Decode(configdecode.FormatTOML, content)
			require.NoError(t, err, name)
			require.Equal(t, test.want, settings, name)
		}
	}

	const plain = "# mine\nmodel = \"b\"\n"
	content, changed, err := WithHooksOf([]byte(plain), nil)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, plain, string(content), "a config without hooks keeps its bytes")

	for _, broken := range [][2]string{{"model =", ""}, {plain, "model ="}} {
		_, changed, err = WithHooksOf([]byte(broken[0]), []byte(broken[1]))
		require.Error(t, err)
		require.False(t, changed)
	}
}

func TestSeparatesHooksOnlyForStrictCodex(t *testing.T) {
	t.Parallel()
	require.True(t, SeparatesHooks("codex", true))
	require.False(t, SeparatesHooks("codex", false))
	require.False(t, SeparatesHooks("claude-code", true))
}

func TestTurnsOffCodexHooks(t *testing.T) {
	for config, want := range map[string]bool{
		"model = \"gpt-5\"\n":                     false,
		"hooks = 1\n":                             false,
		"[hooks]\nstate = 1\n":                    false,
		"[hooks.state]\na = 1\n":                  false,
		"[hooks.state.a]\ntrusted_hash = \"h\"\n": false,
		"[hooks.state.a]\nenabled = true\n":       false,
		"[hooks.state.a]\nenabled = true\n[hooks.state.b]\nenabled = false\n": true,
	} {
		_, hooks, err := SplitCodexConfig([]byte(config))
		require.NoError(t, err)
		require.Equal(t, want, TurnsOffCodexHooks(hooks), config)
	}
}

func TestCodexReviewRefusesALiteralInAParameterExpansion(t *testing.T) {
	t.Parallel()
	for command, runs := range map[string]bool{
		"echo ${USER} ${CWD}":               true,
		"echo ${X:-abcd1234efgh5678ijkl}":   false,
		"echo ${X-abcd1234efgh5678ijkl}":    false,
		"echo ${X:=abcd1234efgh5678ijkl}":   false,
		"echo ${X:+abcd1234efgh5678ijkl}":   false,
		"echo ${1:?abcd1234efgh5678ijkl} x": false,
	} {
		document, known := ParseCodexHooksFile([]byte(
			`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"` + command + `"}]}]}}`))
		require.True(t, known, command)

		review, _ := ReviewCodexHooks(document, nil)

		require.Equal(t, runs, len(review.Runnable) == 1, "%s: %v", command, review.Blocked)
	}
}

func TestReviewShowsTheTimeoutOfAHook(t *testing.T) {
	t.Parallel()
	document, known := ParseCodexHooksFile([]byte(`{"hooks":{"PreToolUse":[{"hooks":[` +
		`{"type":"command","command":"echo hi","timeout":1},` +
		`{"type":"command","command":"echo hi","timeout":30},` +
		`{"type":"command","command":"echo hi"}]}]}}`))
	require.True(t, known)

	review, _ := ReviewCodexHooks(document, nil)

	shown := []string{}
	for _, hook := range review.Runnable {
		shown = append(shown, hook.Shown)
	}
	require.Equal(t, []string{"echo hi (times out after 1s)", "echo hi (times out after 30s)", "echo hi"}, shown)
}

func TestOrdinaryCodexSettingsNameNoCredential(t *testing.T) {
	config := `model = "gpt-5-codex"
notify = ["notify-send", "--app-name", "codex-notifications"]
[mcp_servers.files]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-filesystem", "/workspace/project", "--max-tokens", "100000000"]
env = { LOG_LEVEL = "debugging", CORP = "${CORP_TOKEN}" }
[mcp_servers.web]
url = "https://mcp.example.com/mcp?api-version=2025-01-01"
bearer_token_env_var = "CORP_API_TOKEN"
env_http_headers = { Authorization = "CORP_API_TOKEN" }
`

	require.Empty(t, CodexCredentials([]byte(config)))
}

func TestCodexCredentialsAreWhatNoHookMayHold(t *testing.T) {
	const config = `
model = "gpt-5"
[model_providers.unset]
experimental_bearer_token = ""
[model_providers.corp]
experimental_bearer_token = "short"
http_headers = { Authorization = "Bearer opaque-header-value" }
[mcp_servers.corp]
env = { LONG = "eight888", SHORT = "seven77" }
[[hooks.Stop]]
[[hooks.Stop.hooks]]
type = "command"
command = "API_KEY=in-a-hook-only run"
`

	require.ElementsMatch(t,
		[]string{"short", "opaque-header-value", "eight888"}, CodexCredentials([]byte(config)))
	require.Empty(t, CodexCredentials([]byte("not = = toml")))
}

func TestWithholdingBlocksHooksThatHoldACredentialInTheirOrder(t *testing.T) {
	const token = "opaque"
	review := HookReview{
		Runnable: []Hook{
			{Command: "echo opaque", Shown: "echo opaque", Position: 2},
			{Matcher: "opaque", Command: "echo a", Shown: "echo a", Position: 3},
			{Command: "echo b", Shown: "echo b", Position: 4},
			{Command: "echo c", Shown: "echo c", StatusMessage: "using opaque", Position: 5},
		},
		Blocked: []Hook{
			{Shown: "curl opaque", Reason: "no curl", Position: 0},
			{Shown: "osascript", Reason: "no osascript", Position: 1},
		},
		Fingerprint: "reviewed",
	}

	withheld := review.Withholding(func(text string) bool { return strings.Contains(text, token) })

	const reason = "holds a credential of your config"
	require.Equal(t, HookReview{
		Runnable: []Hook{{Command: "echo b", Shown: "echo b", Position: 4}},
		Blocked: []Hook{
			{Shown: hiddenHook, Reason: reason, Position: 0},
			{Shown: "osascript", Reason: "no osascript", Position: 1},
			{Command: "echo opaque", Shown: hiddenHook, Reason: reason, Position: 2},
			{Matcher: hiddenHook, Command: "echo a", Shown: hiddenHook, Reason: reason, Position: 3},
			{Command: "echo c", Shown: hiddenHook, Reason: reason, Position: 5},
		},
		Fingerprint: "reviewed",
	}, withheld)
}
