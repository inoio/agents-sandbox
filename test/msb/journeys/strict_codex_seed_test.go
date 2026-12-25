package journeys

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The journey means something only when the review sees the seeded hooks as it
// expects: three to ask about and one to leave out.
func TestCodexSeedHostConfigDefinesTheHooksInBothFiles(t *testing.T) {
	files, err := codexSeedHostConfig(&Context{Stub: fakeStubProvider{}, Home: "/runs/codex"})
	if err != nil {
		t.Fatal(err)
	}
	first, known := transfer.ParseCodexHooksFile([]byte(files[codexSeedHooksRelPath]))
	if !known {
		t.Fatalf("codex refuses %s", files[codexSeedHooksRelPath])
	}
	rest, hooks, err := transfer.SplitCodexConfig([]byte(files[codexSeedConfigRelPath]))
	if err != nil || !strings.Contains(string(rest), stubProviderModel) {
		t.Fatalf("config = %q, %v; want the stub's model", rest, err)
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

func TestCodexHookOfferProblemRequiresEachHookUnderItsHeading(t *testing.T) {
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
	const (
		hooks  = codexSeedNoteScript + " " + codexSeedGuardScript
		config = "model = \"" + stubProviderModel + "\"\n"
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
		"no model": {hooks: hooks, scripts: []string{codexSeedNoteScript, codexSeedGuardScript}, fails: true},
		"broken config": {
			hooks: hooks, config: "model =", scripts: []string{codexSeedNoteScript, codexSeedGuardScript}, fails: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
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
