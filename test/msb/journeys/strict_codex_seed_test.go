package journeys

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The journey means something only when the review sees the seeded hooks as it
// expects: three to ask about and one to leave out.
func TestCodexSeedHostConfigDefinesTheHooksInBothFiles(t *testing.T) {
	t.Parallel()
	files, err := codexSeedHostConfig(&Context{Stub: fakeStubProvider{}, Home: "/runs/codex"})
	if err != nil {
		t.Fatal(err)
	}
	first, known := transfer.ParseCodexHooksFile([]byte(files[codexSeedHooksRelPath]))
	if !known {
		t.Fatalf("codex refuses %s", files[codexSeedHooksRelPath])
	}
	hooks, err := transfer.CodexConfigHooks([]byte(files[codexSeedConfigRelPath]))
	if err != nil {
		t.Fatal(err)
	}
	second, known := transfer.ParseCodexHooksTable(hooks)
	if !known || !transfer.DefinesHooks(second) {
		t.Fatalf("no hooks in %s", files[codexSeedConfigRelPath])
	}
	review, _ := transfer.ReviewCodexHooks(
		transfer.MergeCodexHooks([]*configdecode.TransferDocument{first, second}, driver.HomeDir("/runs/codex")),
		func(call hookcheck.ScriptCall) string {
			if _, ok := files[".codex/hooks/"+call.Path]; !ok {
				return "no such script"
			}
			return ""
		})
	if len(review.Runnable) != codexSeedRunnableHooks {
		t.Errorf("runnable = %+v, want %d", review.Runnable, codexSeedRunnableHooks)
	}
	if len(review.Blocked) != 1 || review.Blocked[0].Shown != codexSeedHostCommand {
		t.Errorf("blocked = %+v, want only %q", review.Blocked, codexSeedHostCommand)
	}
	if _, err := codexSeedHostConfig(&Context{}); err == nil {
		t.Error("without a stub: want an error")
	}
}

// The seed must have nothing to refuse or ask about beside the MCP server.
func TestCodexSeedHostConfigImportsWithoutItsServer(t *testing.T) {
	t.Parallel()
	stub := &recordingStubProvider{}
	files, err := codexSeedHostConfig(&Context{Stub: stub, Home: "/runs/codex"})
	if err != nil {
		t.Fatal(err)
	}
	policy, _ := transfer.PolicyFor(codexAgentName)
	result := transfer.Transfer(transfer.TransferRequest{
		Path: codexSeedConfigRelPath, Policy: policy,
		Content: []byte(strings.ReplaceAll(files[codexSeedConfigRelPath], stub.Addr(), "http://127.0.0.1:1")),
		LeftOut: [][]string{{"mcp_servers", codexSeedServer}},
		// The journey creates it from the offer.
		DeclaredEnvVars: map[string][]string{codexSeedKeyVariable: {codexSeedGatewayHost}},
	})
	if len(result.Refusals) > 0 || len(result.DroppedState) != 1 {
		t.Errorf("refusals = %+v, dropped = %v",
			result.Refusals, result.DroppedState)
	}
}

func TestCodexHookOfferProblemRequiresEachHookUnderItsHeading(t *testing.T) {
	t.Parallel()
	const (
		sources  = "`/h/" + codexSeedHooksRelPath + "` and `/h/" + codexSeedConfigRelPath + "` define hooks for codex.\n"
		runnable = "These can run there:\n  Stop: \"$HOME/.codex/hooks/" + codexSeedNoteScript + "\"\n  Stop: " +
			codexSeedDeclinedCommand + "\n  PreToolUse [Bash]: " + codexSeedGuardCommand
		complete = sources + "  Stop: " + codexSeedHostCommand + "\n" + runnable
	)
	if err := codexHookOfferProblem(complete); err != nil {
		t.Errorf("complete offer: %v", err)
	}
	for _, missing := range []string{
		codexSeedHooksRelPath, codexSeedConfigRelPath, codexSeedHostCommand, codexSeedNoteScript,
		codexSeedDeclinedCommand, codexSeedGuardCommand, "These can run there:",
	} {
		if err := codexHookOfferProblem(strings.ReplaceAll(complete, missing, "")); err == nil {
			t.Errorf("without %q: want an error", missing)
		}
	}
}

func TestCodexSeedScopeProblem(t *testing.T) {
	t.Parallel()
	const (
		hooks  = codexSeedNoteScript + " " + codexSeedGuardScript
		config = "model = \"" + stubProviderModel + "\"\nenv_key = \"" + codexSeedKeyVariable + "\"\n"
	)
	for name, test := range map[string]struct {
		hooks, config string
		scripts       []string
		fails         bool
	}{
		"complete":       {hooks: hooks, config: config, scripts: []string{codexSeedNoteScript, codexSeedGuardScript}},
		"a hook missing": {hooks: codexSeedNoteScript, config: config, scripts: []string{codexSeedNoteScript}, fails: true},
		"a script missing": {
			hooks: hooks, config: config, scripts: []string{codexSeedNoteScript}, fails: true,
		},
		"the declined hook": {
			hooks: hooks + codexSeedDeclinedFile, config: config,
			scripts: []string{codexSeedNoteScript, codexSeedGuardScript}, fails: true,
		},
		"trust": {
			hooks: hooks, config: config + "[hooks.state.x]\ntrusted_hash = \"h\"\n",
			scripts: []string{codexSeedNoteScript, codexSeedGuardScript}, fails: true,
		},
		"the server left out": {
			hooks: hooks, config: config + "[mcp_servers." + codexSeedServer + "]\ncommand = \"x\"\n",
			scripts: []string{codexSeedNoteScript, codexSeedGuardScript}, fails: true,
		},
		"a trusted project of the host": {
			hooks: hooks, config: config + "[projects.\"" + codexSeedProject + "\"]\ntrust_level = \"trusted\"\n",
			scripts: []string{codexSeedNoteScript, codexSeedGuardScript}, fails: true,
		},
		"a saved plain setting": {
			hooks: hooks, config: codexModelVerbositySetting + " = \"low\"\n" + config,
			scripts: []string{codexSeedNoteScript, codexSeedGuardScript},
		},
		"the key's variable missing": {
			hooks: hooks, config: "model = \"" + stubProviderModel + "\"\n",
			scripts: []string{codexSeedNoteScript, codexSeedGuardScript}, fails: true,
		},
		"the key's value": {
			hooks: hooks, config: config + "other = \"" + codexSeedKeyValue + "\"\n",
			scripts: []string{codexSeedNoteScript, codexSeedGuardScript}, fails: true,
		},
		"no model": {hooks: hooks, scripts: []string{codexSeedNoteScript, codexSeedGuardScript}, fails: true},
		"broken config": {
			hooks: hooks, config: "model =", scripts: []string{codexSeedNoteScript, codexSeedGuardScript}, fails: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			testutil.WriteFile(t, dir, "hooks.json", test.hooks)
			testutil.WriteFile(t, dir, "config.toml", test.config)
			if err := os.Mkdir(filepath.Join(dir, "hooks"), 0o750); err != nil {
				t.Fatal(err)
			}
			for _, script := range test.scripts {
				testutil.WriteFile(t, filepath.Join(dir, "hooks"), script, "")
			}
			if err := codexSeedScopeProblem(dir); (err != nil) != test.fails {
				t.Errorf("problem = %v, want one: %v", err, test.fails)
			}
		})
	}
}

// Each failure names what of the scope is wrong, and keeps its cause.
func TestCodexSeedScopeProblemNamesTheCause(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fails := func(prefix string, cause error) {
		t.Helper()
		err := codexSeedScopeProblem(dir)
		if err == nil || !strings.HasPrefix(err.Error(), prefix) || (cause != nil && !errors.Is(err, cause)) {
			t.Errorf("problem = %v, want %q caused by %v", err, prefix, cause)
		}
	}
	fails("read the managed hooks: ", fs.ErrNotExist)
	testutil.WriteFile(t, dir, "hooks.json", "")
	fails("the managed hooks do not call "+codexSeedNoteScript, nil)
	testutil.WriteFile(t, dir, "hooks.json", codexSeedNoteScript+" "+codexSeedGuardScript)
	fails("the script did not travel: ", fs.ErrNotExist)
	if err := os.Mkdir(filepath.Join(dir, "hooks"), 0o750); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, filepath.Join(dir, "hooks"), codexSeedNoteScript, "")
	testutil.WriteFile(t, filepath.Join(dir, "hooks"), codexSeedGuardScript, "")
	fails("read the managed config: ", fs.ErrNotExist)
	testutil.WriteFile(t, dir, "config.toml", "model =")
	_, cause := configdecode.Decode(configdecode.FormatTOML, []byte("model ="))
	fails("decode the managed config: "+cause.Error(), nil)
	if errors.Unwrap(codexSeedScopeProblem(dir)) == nil {
		t.Error("the decode error is not wrapped")
	}
}

func TestCodexManagedSettingProblemRequiresTheExpectedRootSetting(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		config        string
		value         string
		wantError     string
		wantCause     error
		wantWrapped   bool
		missingConfig bool
	}{
		"seed setting":           {config: `model_verbosity = "low"`, value: "low"},
		"write-back setting":     {config: `model_verbosity = "high"`, value: "high"},
		"missing setting":        {config: `model = "stub"`, value: "low", wantError: "model_verbosity"},
		"wrong value":            {config: `model_verbosity = "high"`, value: "low", wantError: "model_verbosity"},
		"setting inside a table": {config: "[tui]\nmodel_verbosity = \"low\"", value: "low", wantError: "model_verbosity"},
		"invalid TOML":           {config: "model =", value: "low", wantWrapped: true},
		"missing config":         {value: "low", wantCause: fs.ErrNotExist, missingConfig: true},
	} {
		dir := t.TempDir()
		if !tc.missingConfig {
			testutil.WriteFile(t, dir, "config.toml", tc.config)
		}

		err := codexManagedSettingProblem(dir, codexModelVerbositySetting, tc.value)

		if tc.wantError == "" && tc.wantCause == nil && !tc.wantWrapped {
			require.NoError(t, err, name)
		} else {
			require.Error(t, err, name)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError, name)
			}
			if tc.wantCause != nil {
				require.ErrorIs(t, err, tc.wantCause, name)
			}
			if tc.wantWrapped {
				require.Error(t, errors.Unwrap(err), name)
			}
		}
	}
}

func TestStepAssertCodexSecretOfferReadsThePrompt(t *testing.T) {
	t.Parallel()
	const (
		offer = "codex's host config " + secretOfferQuestion + ":\n  " + codexSeedKeyVariable + " -> " +
			codexSeedGatewayHost + " (authorization header only)\n"
		end = secretOfferText
	)
	for name, test := range map[string]struct {
		output, problem string
	}{
		"complete":    {output: offer + end},
		"never asked": {output: "nothing", problem: "was not asked"},
		"another host": {
			output: strings.ReplaceAll(offer, codexSeedGatewayHost, "x.example") + end, problem: "does not read",
		},
		"no question": {output: strings.ReplaceAll(offer, secretOfferQuestion, "") + end, problem: "does not read"},
		"the value":   {output: offer + codexSeedKeyValue + "\n" + end, problem: "shows the value"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			script := "printf '%s\\n' " + shellQuote(test.output)
			// The step reads the prompt while the launcher still waits for an answer.
			if test.problem != "was not asked" {
				script += "; sleep 30"
			}
			c := &Context{TB: t, Session: worktreeLauncherScript(t, script)}

			err := StepAssertCodexSecretOffer().Run(c)

			if test.problem == "" && err != nil || test.problem != "" &&
				(err == nil || !strings.Contains(err.Error(), test.problem)) {
				t.Errorf("err = %v, want %q", err, test.problem)
			}
		})
	}
	if err := StepAssertCodexSecretOffer().Run(&Context{TB: t}); err == nil {
		t.Error("no session: want an error")
	}
}

func TestStepAssertCodexKeySecretReadsTheScope(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(driver.ProjectDir(root, codexAgentName), 0o750); err != nil {
		t.Fatal(err)
	}
	c := &Context{TB: t, Root: root, Agent: codexAgentName, Home: t.TempDir()}
	step := StepAssertCodexKeySecret()
	dir, err := journeyScopeDir(c)
	if err != nil {
		t.Fatal(err)
	}
	if err = step.Run(c); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no secret file: %v", err)
	}
	if err = os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, dir, "env.secret.yaml", codexSeedKeyVariable+":\n  value: "+
		codexSeedKeyValue+"\n  host: "+codexSeedGatewayHost+"\n  header_fields: [authorization]\n")
	if err = step.Run(c); err != nil {
		t.Errorf("scoped secret: %v", err)
	}
	absent := &Context{TB: t, Root: filepath.Join(root, "absent"), Agent: codexAgentName}
	_, cause := journeyScopeDir(absent)
	if err = step.Run(absent); cause == nil || err == nil || err.Error() != cause.Error() {
		t.Errorf("no project: err = %v, want %v", err, cause)
	}
}

func TestStepAssertVMHoldsOnlyAPlaceholder(t *testing.T) {
	t.Parallel()
	launcher := worktreeLauncher(t, "tail")
	cause := errors.New("no shell")
	for name, test := range map[string]struct {
		code int
		err  error
	}{"a placeholder": {}, "the value": {code: 1}, "no shell": {err: cause}} {
		var command string
		step := stepAssertVMHoldsOnlyAPlaceholderWithRunner("A_KEY", "host-value",
			func(_ *Context, typed string) (int, *driver.Session, error) {
				command = typed
				return test.code, launcher, test.err
			})

		err := step.Run(&Context{TB: t})

		if want := `test -n "$A_KEY" && test "$A_KEY" != 'host-value'`; command != want {
			t.Errorf("%s: command = %q, want %q", name, command, want)
		}
		if (err != nil) != (test.code != 0 || test.err != nil) || test.err != nil && !errors.Is(err, test.err) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
