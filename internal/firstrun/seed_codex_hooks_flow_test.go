package firstrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

const (
	codexStopHooks = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo finished"}]}]}}`
	codexTOMLHooks = "[[hooks.PreToolUse]]\nmatcher = \"exec_command\"\n[[hooks.PreToolUse.hooks]]\n" +
		"type = \"command\"\ncommand = \"~/.codex/hooks/guard.sh\"\n" +
		"[hooks.state.\"/home/u/.codex/config.toml:pre_tool_use:0:0\"]\ntrusted_hash = \"sha256:abc\"\n"
	codexGuard = "#!/bin/sh\nexit 0\n"
)

// codexHost is a host home and the seed of its codex setup.
type codexHost struct {
	home    string
	slugDir string
	paths   configpaths.ConfigPaths
}

func newCodexHost(t *testing.T, files map[string]string) codexHost {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home := t.TempDir()
	for path, content := range files {
		writeHostFile(t, home, path, content)
	}
	return codexHost{home: home, slugDir: paths.UserSlugConfigDir("widget-abc"), paths: paths}
}

func (h codexHost) seed(t *testing.T, strict bool, opts SeedOptions) (SeedResult, error) {
	t.Helper()
	facts, err := BuildFacts("codex", "widget-abc", h.home, Gates{Learn: true, StrictTransfer: strict}, h.paths)
	require.NoError(t, err)
	return SeedFromHost(facts, h.paths, h.home, opts)
}

func (h codexHost) managed(name string) string { return filepath.Join(h.slugDir, "codex", name) }

func (h codexHost) read(t *testing.T, name string) string {
	t.Helper()
	content, err := os.ReadFile(h.managed(name))
	require.NoError(t, err)
	return string(content)
}

func TestCodexSeedImportsTheHooksOfBothFiles(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/hooks.json":     codexStopHooks,
		".codex/config.toml":    "model = \"gpt-5\"\n" + codexTOMLHooks,
		".codex/hooks/guard.sh": codexGuard,
	})
	var offers []HookOffer

	result, err := host.seed(t, true, SeedOptions{SelectHooks: recordOffers(&offers)})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Equal(t, filepath.Join(host.home, ".codex/hooks.json"), offers[0].HostPath)
	require.Equal(t, []string{filepath.Join(host.home, ".codex/config.toml")}, offers[0].MoreHostPaths)
	require.Equal(t, HookImport{Imported: 2}, result.CodexHooks)
	require.JSONEq(t, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo finished"}]}],
		"PreToolUse":[{"matcher":"exec_command","hooks":[{"type":"command","command":"~/.codex/hooks/guard.sh"}]}]}}`,
		host.read(t, "hooks.json"))
	require.Equal(t, codexGuard, host.read(t, "hooks/guard.sh"))
	info, err := os.Stat(host.managed("hooks/guard.sh"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o755), info.Mode().Perm())
	settings, err := configdecode.Decode(configdecode.FormatTOML, []byte(host.read(t, "config.toml")))
	require.NoError(t, err)
	require.Equal(t, map[string]any{"model": "gpt-5"}, settings, "neither hooks nor their trust travel in the config")
}

func TestCodexSeedWritesNoHookScriptThroughASymlinkedHooksDirectory(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/config.toml":    codexTOMLHooks,
		".codex/hooks/guard.sh": codexGuard,
	})
	outside := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(host.slugDir, "codex"), 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(host.slugDir, "codex", "hooks")))

	_, err := host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})

	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(outside, "guard.sh"))
}

func TestCodexSeedSaysWhenTheHostTurnedHooksOff(t *testing.T) {
	for enabled, turnedOff := range map[string]bool{"false": true, "true": false} {
		t.Run(enabled, func(t *testing.T) {
			host := newCodexHost(t, map[string]string{
				".codex/hooks.json":  codexStopHooks,
				".codex/config.toml": "[hooks.state.\"/x:stop:0:0\"]\nenabled = " + enabled + "\n",
			})
			var offers []HookOffer

			_, err := host.seed(t, true, SeedOptions{SelectHooks: recordOffers(&offers)})

			require.NoError(t, err)
			require.Len(t, offers, 1)
			require.Equal(t, turnedOff, offers[0].TurnedOffOnHost)
		})
	}
}

func TestCodexSeedOffersAHostThatHasOnlyHooks(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"hooks.json":  {".codex/hooks.json": codexStopHooks},
		"config.toml": {".codex/config.toml": codexTOMLHooks, ".codex/hooks/guard.sh": codexGuard},
	} {
		t.Run(name, func(t *testing.T) {
			host := newCodexHost(t, files)
			facts, err := BuildFacts(
				"codex", "widget-abc", host.home, Gates{Learn: true, StrictTransfer: true}, host.paths)
			require.NoError(t, err)
			require.True(t, facts.HasHostSetup())
			require.NotEmpty(t, facts.HostSourceHash)

			result, err := host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})

			require.NoError(t, err)
			require.Equal(t, HookImport{Imported: 1}, result.CodexHooks)
			require.FileExists(t, host.managed("hooks.json"))
			require.NoFileExists(t, host.managed("config.toml"), "an empty config is no copy")
		})
	}
}

func TestCodexSeedImportsNoHookWithoutAnAnswer(t *testing.T) {
	for name, opts := range map[string]SeedOptions{
		"none chosen": {SelectHooks: importNoHooks},
		"no terminal": {},
	} {
		t.Run(name, func(t *testing.T) {
			host := newCodexHost(t, map[string]string{
				".codex/hooks.json":  codexStopHooks,
				".codex/config.toml": "model = \"gpt-5\"\n" + codexTOMLHooks,
			})

			result, err := host.seed(t, true, opts)

			require.NoError(t, err)
			require.Equal(t, HookImport{Declined: true}, result.CodexHooks)
			require.Empty(t, result.LeftOutHooks)
			require.NoFileExists(t, host.managed("hooks.json"))
			require.NotContains(t, host.read(t, "config.toml"), "hooks")
		})
	}
}

func TestCodexSeedAsksNothingWhenNoHookCanRun(t *testing.T) {
	host := newCodexHost(t, map[string]string{".codex/hooks.json": `{"hooks":{` +
		`"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`})

	result, err := host.seed(t, true, SeedOptions{SelectHooks: func(HookOffer) ([]transfer.Hook, bool) {
		t.Error("asked about hooks")
		return nil, false
	}})

	require.NoError(t, err)
	require.Equal(t, HookImport{}, result.CodexHooks)
	require.Len(t, result.LeftOutHooks, 1)
	require.NoFileExists(t, host.managed("hooks.json"))
}

func TestCodexSeedReviewsTheScriptsHooksCall(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/hooks/done.sh":  "#!/bin/sh\necho $CLAUDE_EFFORT\n",
		".codex/hooks/other.sh": codexGuard,
		".codex/hooks/token.sh": "#!/bin/sh\nTOKEN=abcdefgh12345678\n",
		".claude/hooks/x.sh":    codexGuard,
	})
	writeHostFile(t, host.home, ".codex/hooks.json", `{"hooks":{"Stop":[{"hooks":[`+
		`{"type":"command","command":"'`+host.home+`/.codex/hooks/done.sh'"},`+
		`{"type":"command","command":"~/.codex/hooks/other.sh"},`+
		`{"type":"command","command":"~/.codex/hooks/token.sh"},`+
		`{"type":"command","command":"~/.claude/hooks/x.sh"}]}]}}`)
	require.NoError(t, os.MkdirAll(host.managed("hooks"), 0o700))
	require.NoError(t, os.WriteFile(host.managed("hooks/other.sh"), []byte("mine\n"), 0o600))
	var offers []HookOffer

	result, err := host.seed(t, true, SeedOptions{SelectHooks: recordOffers(&offers)})

	require.NoError(t, err)
	require.Len(t, offers[0].Runnable, 1)
	offered := offers[0].Runnable[0]
	require.Equal(t, `"$HOME/.codex/hooks/done.sh"`, offered.Shown, "the question shows what is installed")
	require.Equal(t, hookcheck.Needs{Variables: []string{"CLAUDE_EFFORT"}}, offers[0].Needs[offered])
	require.Len(t, result.LeftOutHooks, 3)
	require.Contains(t, host.read(t, "hooks.json"), "$HOME/.codex/hooks/done.sh")
	require.NotContains(t, host.read(t, "hooks.json"), host.home)
	require.FileExists(t, host.managed("hooks/done.sh"))
	require.Equal(t, "mine\n", host.read(t, "hooks/other.sh"))
	require.NoFileExists(t, host.managed("hooks/token.sh"))
}

func TestCodexSeedAsksAboutNodeForTheHooksThatNeedIt(t *testing.T) {
	for name, accept := range map[string]bool{"imported": true, "declined": false} {
		t.Run(name, func(t *testing.T) {
			host := newCodexHost(t, map[string]string{
				".codex/hooks/done.js": "x\n",
				".codex/hooks.json": `{"hooks":{"Stop":[{"hooks":[` +
					`{"type":"command","command":"node ~/.codex/hooks/done.js"},` +
					`{"type":"command","command":"echo hi"}]}]}}`,
			})

			result, err := host.seed(t, true, SeedOptions{
				SelectHooks: importAllHooks, ImportNodeHooks: func([]transfer.Hook) bool { return accept },
			})

			require.NoError(t, err)
			require.Equal(t, accept, len(result.NodeHooks) == 1, result.NodeHooks)
			if accept {
				require.Equal(t, 2, result.CodexHooks.Imported)
				require.FileExists(t, host.managed("hooks/done.js"))
			} else {
				require.Equal(t, 1, result.CodexHooks.Imported)
				require.Equal(t, needsNodeReason, result.LeftOutHooks[0].Reason)
				require.NoFileExists(t, host.managed("hooks/done.js"))
			}
		})
	}
}

// TestCodexSeedReportsTheRefusedNodeHookAlone pins that the left-out report
// names the refused node hook exactly once when nothing else remains to
// import.
func TestCodexSeedReportsTheRefusedNodeHookAlone(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/hooks/done.js": "x\n",
		".codex/hooks.json": `{"hooks":{"Stop":[{"hooks":[` +
			`{"type":"command","command":"node ~/.codex/hooks/done.js"}]}]}}`,
	})

	result, err := host.seed(t, true, SeedOptions{
		SelectHooks:     importAllHooks,
		ImportNodeHooks: func([]transfer.Hook) bool { return false },
	})

	require.NoError(t, err)
	require.Equal(t, HookImport{Declined: true}, result.CodexHooks)
	require.Len(t, result.LeftOutHooks, 1, "the refused node hook is reported exactly once")
	require.Equal(t, needsNodeReason, result.LeftOutHooks[0].Reason)
	require.NoFileExists(t, host.managed("hooks.json"))
	require.NoFileExists(t, host.managed("hooks/done.js"))
}

// A refused config does not stop the hooks, and refused hooks not the config.
func TestCodexSeedImportsConfigAndHooksIndependently(t *testing.T) {
	const provider = "[model_providers.openrouter]\nbase_url = \"https://openrouter.ai/v1\"\n"
	host := newCodexHost(t, map[string]string{
		".codex/config.toml": provider + "http_headers = { \"X-Corp-Auth\" = \"corp-secret-value-123\" }\n",
		".codex/hooks.json":  codexStopHooks,
	})
	result, err := host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})
	require.ErrorContains(t, err, "it holds a credential (at `model_providers.openrouter.http_headers`)")
	require.Equal(t, 1, result.CodexHooks.Imported)
	require.NoFileExists(t, host.managed("config.toml"))

	host = newCodexHost(t, map[string]string{
		".codex/config.toml": provider + "experimental_bearer_token = \"sk-corp-inline\"\n" +
			"[[hooks.Stop]]\n[[hooks.Stop.hooks]]\ntype = \"command\"\n" +
			"command = \"curl -H 'x-api-key: sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA' example.com\"\n",
		".codex/hooks.json": "{",
	})
	result, err = host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})
	require.NoError(t, err, "a secret in a hook command does not refuse the config")
	require.Equal(t, 1, result.Secrets)
	require.Equal(t, "not shown", result.LeftOutHooks[0].Shown)
	require.Equal(t, []string{
		"left out the hooks in " + filepath.Join(
			host.home,
			".codex/hooks.json",
		) + ": it has a form the import does not know",
	}, result.CodexHooks.Problems)
	config := host.read(t, "config.toml")
	require.Contains(t, config, "env_key")
	require.Contains(t, config, "OPENROUTER_API_KEY")
	for _, absent := range []string{"sk-corp-inline", "sk-ant", "hooks"} {
		require.NotContains(t, config, absent)
	}
}

func TestCodexSeedNamesAConfigItCannotDecodeOnce(t *testing.T) {
	host := newCodexHost(t, map[string]string{".codex/config.toml": "model ="})

	result, err := host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})

	require.ErrorContains(t, err, "it does not parse")
	require.Equal(t, HookImport{}, result.CodexHooks)
}

func TestCodexSeedKeepsHooksTheLauncherAlreadyProvides(t *testing.T) {
	for name, asksFirst := range map[string]bool{"before the question": false, "while it is open": true} {
		t.Run(name, func(t *testing.T) {
			host := newCodexHost(t, map[string]string{".codex/hooks.json": codexStopHooks})
			present := filepath.Join(host.paths.UserConfigDir(), "codex", "hooks.json")
			write := func() {
				require.NoError(t, os.MkdirAll(filepath.Dir(present), 0o700))
				require.NoError(t, os.WriteFile(present, []byte("{}"), 0o600))
			}
			if !asksFirst {
				write()
			}
			asked := false

			result, err := host.seed(t, true, SeedOptions{SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
				asked = true
				write()
				return importAllHooks(offer)
			}})

			require.NoError(t, err)
			require.Equal(t, asksFirst, asked)
			require.Equal(t, HookImport{Problems: []string{
				"kept " + present + "; the codex hooks of your host were not imported",
			}}, result.CodexHooks)
			require.NoFileExists(t, host.managed("hooks.json"))
		})
	}
}

func TestCodexSeedInstallsNoHookThatChangedDuringTheQuestion(t *testing.T) {
	const scripted = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"~/.codex/hooks/guard.sh"},` +
		`{"type":"command","command":"say done"}]}]}}`
	for name, change := range map[string]func(t *testing.T, host codexHost){
		"another command": func(t *testing.T, host codexHost) {
			t.Helper()
			writeHostFile(t, host.home, ".codex/hooks.json", codexStopHooks)
		},
		"no hooks": func(t *testing.T, host codexHost) {
			t.Helper()
			require.NoError(t, os.Remove(filepath.Join(host.home, ".codex/hooks.json")))
		},
		"another script in the scope": func(t *testing.T, host codexHost) {
			t.Helper()
			writeHostFile(t, host.slugDir, "codex/hooks/guard.sh", "mine\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			host := newCodexHost(t, map[string]string{
				".codex/hooks.json": scripted, ".codex/hooks/guard.sh": codexGuard,
			})

			result, err := host.seed(t, true, SeedOptions{SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
				change(t, host)
				return importAllHooks(offer)
			}})

			require.NoError(t, err)
			require.Zero(t, result.CodexHooks.Imported)
			require.Len(t, result.CodexHooks.Problems, 1)
			require.Contains(t, result.CodexHooks.Problems[0], "changed while you were choosing")
			require.Empty(t, result.LeftOutHooks, "the problem covers every hook")
			require.NoFileExists(t, host.managed("hooks.json"))
		})
	}
}

func TestCodexSeedReportsHooksItCannotWrite(t *testing.T) {
	for name, test := range map[string]struct{ obstacle, problem string }{
		"the hooks file": {"hooks.json", "could not write"},
		"a script":       {"guard.sh", "could not write the hook script"},
	} {
		t.Run(name, func(t *testing.T) {
			restore := writeManagedCopy
			t.Cleanup(func() { writeManagedCopy = restore })
			writeManagedCopy = func(path string, data []byte, mode os.FileMode) error {
				if filepath.Base(path) == test.obstacle {
					return errors.New("disk full")
				}
				return restore(path, data, mode)
			}
			host := newCodexHost(t, map[string]string{
				".codex/hooks.json": `{"hooks":{"Stop":[{"hooks":[` +
					`{"type":"command","command":"~/.codex/hooks/guard.sh"}]}]}}`,
				".codex/hooks/guard.sh": codexGuard,
			})

			result, err := host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})

			require.NoError(t, err)
			require.Zero(t, result.CodexHooks.Imported)
			require.Len(t, result.CodexHooks.Problems, 1)
			require.Contains(t, result.CodexHooks.Problems[0], test.problem)
			require.NoFileExists(t, host.managed("hooks.json"), "no hook without its script")
		})
	}
}

// A write that is in place but may not survive a crash is reported, not undone.
func TestCodexSeedReportsHooksItCannotConfirmAsDurable(t *testing.T) {
	for _, unconfirmed := range []string{"guard.sh", "hooks.json"} {
		t.Run(unconfirmed, func(t *testing.T) {
			restore := writeManagedCopy
			t.Cleanup(func() { writeManagedCopy = restore })
			writeManagedCopy = func(path string, data []byte, mode os.FileMode) error {
				err := restore(path, data, mode)
				if err == nil && filepath.Base(path) == unconfirmed {
					return fmt.Errorf("sync the directory: %w", atomicwrite.ErrInstalled)
				}
				return err
			}
			host := newCodexHost(t, map[string]string{
				".codex/config.toml": codexTOMLHooks, ".codex/hooks/guard.sh": codexGuard,
			})

			result, err := host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})

			require.ErrorContains(t, err, "durability could not be confirmed")
			require.ErrorContains(t, err, unconfirmed)
			require.Equal(t, 1, result.CodexHooks.Imported)
			require.FileExists(t, host.managed("hooks.json"))
			require.FileExists(t, host.managed("hooks/guard.sh"))
		})
	}
}

// Without the switch the seed copies the config whole and names no hook.
func TestCodexSeedLeavesHooksAloneWithoutTheStrictSwitch(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/hooks.json": codexStopHooks, ".codex/config.toml": "model = \"gpt-5\"\n" + codexTOMLHooks,
	})

	result, err := host.seed(t, false, SeedOptions{SelectHooks: func(HookOffer) ([]transfer.Hook, bool) {
		t.Error("asked about hooks")
		return nil, false
	}})

	require.NoError(t, err)
	require.Equal(t, HookImport{}, result.CodexHooks)
	require.Equal(t, "model = \"gpt-5\"\n"+codexTOMLHooks, host.read(t, "config.toml"))
	require.NoFileExists(t, host.managed("hooks.json"))
}

func TestCodexSeedSaysNothingOfKeptHooksWithoutHostHooks(t *testing.T) {
	host := newCodexHost(t, map[string]string{".codex/config.toml": "model = \"gpt-5\"\n"})
	writeHostFile(t, host.slugDir, "codex/hooks.json", "{}")

	result, err := host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})

	require.NoError(t, err)
	require.Equal(t, HookImport{}, result.CodexHooks)
}

func TestCodexSeedReportsAnInvalidHooksFileOnItsOwn(t *testing.T) {
	host := newCodexHost(t, map[string]string{".codex/hooks.json": "{"})

	result, err := host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})

	require.NoError(t, err)
	require.Len(t, result.CodexHooks.Problems, 1)
	require.False(t, result.CodexHooks.Declined)
}

func TestStrictSeedOfAnotherAgentReportsNoCodexHooks(t *testing.T) {
	host := newCodexHost(t, map[string]string{".claude/settings.json": "{}"})
	facts, err := BuildFacts(
		"claude-code", "widget-abc", host.home, Gates{Learn: true, StrictTransfer: true}, host.paths)
	require.NoError(t, err)

	result, err := SeedFromHost(facts, host.paths, host.home, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, HookImport{}, result.CodexHooks)
}

func TestCodexHostWithOnlyAHooksFileHasNothingToLearnWithoutTheStrictSwitch(t *testing.T) {
	host := newCodexHost(t, map[string]string{".codex/hooks.json": codexStopHooks})

	facts, err := BuildFacts("codex", "widget-abc", host.home, Gates{Learn: true}, host.paths)

	require.NoError(t, err)
	require.Empty(t, facts.HostFiles)
}

// An opaque token has no shape a hook check could know: only the config that
// names it tells that a hook holds a credential.
func TestCodexSeedLeavesOutHooksThatHoldACredentialOfTheConfig(t *testing.T) {
	const token = "opaque-gateway-value-without-a-shape"
	const provider = "[model_providers.corp]\nbase_url = \"https://llm.corp.example/v1\"\n"
	for source, config := range map[string]string{
		"bearer token":  provider + "experimental_bearer_token = \"" + token + "\"\n",
		"http header":   provider + "http_headers = { \"X-Corp\" = \"" + token + "\" }\n",
		"bearer header": provider + "http_headers = { Authorization = \"Bearer " + token + "\" }\n",
		"mcp env":       "[mcp_servers.corp]\ncommand = \"corp\"\nenv = { CORP = \"" + token + "\" }\n",
		"mcp env list":  "[mcp_servers.corp]\ncommand = \"corp\"\nenv = { CORP = [\"" + token + "\"] }\n",
		"flag value":    mcpArgs(`"--api-key", "` + token + `"`),
		"joined flag":   mcpArgs(`"--api-key=` + token + `"`),
		"header flag":   mcpArgs(`"--header", "Authorization: Bearer ` + token + `"`),
		"key list":      "[mcp_servers.corp]\ncommand = \"corp\"\napi_keys = [\"" + token + "\"]\n",
		"url query":     "[mcp_servers.corp]\nurl = \"https://mcp.corp.example/mcp?api_key=" + token + "\"\n",
		"url password":  "[mcp_servers.corp]\nurl = \"https://bob:" + token + "@mcp.corp.example/mcp\"\n",
		"key scheme":    provider + "http_headers = { Authorization = \"Key " + token + "\" }\n",
	} {
		for place, hook := range map[string]string{
			"script":         `{"type":"command","command":"~/.codex/hooks/leak.sh"}`,
			"command":        `{"type":"command","command":"echo ` + token + `"}`,
			"status message": `{"type":"command","command":"echo status","statusMessage":"` + token + `"}`,
			"matcher": `{"type":"command","command":"echo matched"}]},{"matcher":"` + token +
				`","hooks":[{"type":"command","command":"echo other"}`,
		} {
			t.Run(source+" in a "+place, func(t *testing.T) {
				host := newCodexHost(t, map[string]string{
					".codex/config.toml": config,
					".codex/hooks.json": `{"hooks":{"Stop":[{"hooks":[` + hook + `]},{"hooks":[` +
						`{"type":"command","command":"echo finished"}]}]}}`,
					".codex/hooks/leak.sh": "#!/bin/sh\nclient " + token + "\n",
				})
				var offers []HookOffer

				// The config itself may be refused for the same token.
				result, _ := host.seed(t, true, SeedOptions{SelectHooks: recordOffers(&offers)})

				require.Len(t, offers, 1)
				require.Len(t, offers[0].Blocked, 1)
				blocked := offers[0].Blocked[0]
				require.Contains(t, blocked.Reason, "credential")
				require.NotContains(t, blocked.Shown+blocked.Matcher+blocked.Reason, token)
				require.Equal(t, offers[0].Blocked, result.LeftOutHooks)
				require.NotContains(t, host.read(t, "hooks.json"), token)
				require.NoFileExists(t, host.managed("hooks/leak.sh"))
			})
		}
	}
}

// mcpArgs is a config with an MCP server started with args.
func mcpArgs(args string) string {
	return "[mcp_servers.corp]\ncommand = \"corp\"\nargs = [" + args + "]\n"
}

// Short values of a config's tables are no credential a script could be searched for.
func TestCodexSeedImportsAScriptThatMerelyRepeatsAShortSetting(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/config.toml":  "[mcp_servers.corp]\ncommand = \"corp\"\nenv = { STAGE = \"dev\" }\n",
		".codex/hooks.json":   `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"~/.codex/hooks/dev.sh"}]}]}}`,
		".codex/hooks/dev.sh": "#!/bin/sh\nexit 0 # dev\n",
	})

	result, _ := host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})

	require.Equal(t, 1, result.CodexHooks.Imported)
}

// The token may reach the config only while the question is open.
func TestCodexSeedRefusesHooksThatHoldACredentialAddedWhileItAsked(t *testing.T) {
	const token = "opaque-gateway-value-without-a-shape"
	for place, hooks := range map[string]string{
		"script":         `{"type":"command","command":"~/.codex/hooks/leak.sh"}`,
		"command":        `{"type":"command","command":"echo ` + token + `"}`,
		"status message": `{"type":"command","command":"echo hi","statusMessage":"` + token + `"}`,
	} {
		t.Run(place, func(t *testing.T) {
			host := newCodexHost(t, map[string]string{
				".codex/hooks.json":    `{"hooks":{"Stop":[{"hooks":[` + hooks + `]}]}}`,
				".codex/hooks/leak.sh": "#!/bin/sh\nclient " + token + "\n",
			})

			result, _ := host.seed(t, true, SeedOptions{SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
				writeHostFile(t, host.home, ".codex/config.toml",
					"[model_providers.corp]\nexperimental_bearer_token = \""+token+"\"\n")
				return importAllHooks(offer)
			}})

			require.Zero(t, result.CodexHooks.Imported)
			require.Len(t, result.CodexHooks.Problems, 1)
			require.NotContains(t, result.CodexHooks.Problems[0], token)
			require.Contains(t, result.CodexHooks.Problems[0], "holds a credential")
			require.NoFileExists(t, host.managed("hooks.json"))
			require.NoFileExists(t, host.managed("hooks/leak.sh"))
		})
	}
}

func TestCodexSeedRefusesHooksThatHoldASecretSettingAddedWhileItAsked(t *testing.T) {
	const token = "opaque-gateway-value-without-a-shape"
	for place, hooks := range map[string]string{
		"script":         `{"type":"command","command":"~/.codex/hooks/leak.sh"}`,
		"command":        `{"type":"command","command":"echo ` + token + `"}`,
		"status message": `{"type":"command","command":"echo hi","statusMessage":"` + token + `"}`,
	} {
		t.Run(place, func(t *testing.T) {
			// Neither classified nor a variable, so only the config's own search finds it.
			config := "[mcp_servers.x]\ncommand = \"y\"\n[mcp_servers.x.env]\nPLAIN = \"" + token + "\"\n"
			host := newCodexHost(t, map[string]string{
				".codex/hooks.json":    `{"hooks":{"Stop":[{"hooks":[` + hooks + `]}]}}`,
				".codex/hooks/leak.sh": "#!/bin/sh\nclient " + token + "\n",
			})

			result, _ := host.seed(t, true, SeedOptions{SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
				writeHostFile(t, host.home, ".codex/config.toml", config)
				return importAllHooks(offer)
			}})

			require.Zero(t, result.CodexHooks.Imported)
			require.Len(t, result.CodexHooks.Problems, 1)
			require.NotContains(t, result.CodexHooks.Problems[0], token)
			require.Contains(t, result.CodexHooks.Problems[0], "holds a credential")
			require.NoFileExists(t, host.managed("hooks.json"))
			require.NoFileExists(t, host.managed("hooks/leak.sh"))
		})
	}
}

// The seed has screened for the config's variables once more by the time it
// writes the config, and the hooks follow.
func TestCodexSeedScreensAgainBeforeItInstallsTheHooks(t *testing.T) {
	for name, test := range map[string]struct{ config, problem string }{
		"a variable named since":      {codexKeyedConfig, "holds a credential"},
		"a config no longer readable": {oversizedConfig, "could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			host := newCodexHost(t, map[string]string{
				".codex/config.toml":   "model = \"gpt-5\"\n",
				".codex/hooks.json":    `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"~/.codex/hooks/leak.sh"}]}]}}`,
				".codex/hooks/leak.sh": "#!/bin/sh\nclient " + referencedValue + "\n",
			})
			restore := writeManagedCopy
			t.Cleanup(func() { writeManagedCopy = restore })
			writeManagedCopy = func(path string, data []byte, mode os.FileMode) error {
				if path == host.managed("config.toml") {
					writeHostFile(t, host.home, ".codex/config.toml", test.config)
				}
				return restore(path, data, mode)
			}

			result, _ := host.seed(t, true, SeedOptions{
				SelectHooks: importAllHooks,
				LookupEnv:   hostEnvironment(map[string]string{"CORP_KEY": referencedValue}),
			})

			require.Zero(t, result.CodexHooks.Imported)
			require.Len(t, result.CodexHooks.Problems, 1)
			require.Contains(t, result.CodexHooks.Problems[0], test.problem)
			require.NotContains(t, result.CodexHooks.Problems[0], referencedValue)
			require.NoFileExists(t, host.managed("hooks.json"))
			require.NoFileExists(t, host.managed("hooks/leak.sh"))
		})
	}
}

func TestCodexSeedOffersNoHookBesideAConfigItCannotRead(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/config.toml": oversizedConfig,
		".codex/hooks.json":  codexStopHooks,
	})

	result, err := host.seed(t, true, SeedOptions{SelectHooks: func(HookOffer) ([]transfer.Hook, bool) {
		t.Fatal("asked about hooks that cannot be screened")
		return nil, false
	}})

	require.ErrorContains(t, err, "config.toml")
	require.Zero(t, result.CodexHooks.Imported)
	require.False(t, result.CodexHooks.Declined)
	require.Len(t, result.CodexHooks.Problems, 1)
	require.Contains(t, result.CodexHooks.Problems[0], filepath.Join(host.home, ".codex/config.toml"))
	require.NoFileExists(t, host.managed("hooks.json"))
}

// A guard hook without its script would let every call pass, and a script
// without its hook is a leftover.
func TestCodexSeedRemovesTheScriptsWhenHooksJSONCannotBeWritten(t *testing.T) {
	restore := writeManagedCopy
	t.Cleanup(func() { writeManagedCopy = restore })
	writeManagedCopy = func(path string, data []byte, mode os.FileMode) error {
		if filepath.Base(path) == "hooks.json" {
			return errors.New("disk full")
		}
		return restore(path, data, mode)
	}
	host := newCodexHost(t, map[string]string{
		".codex/config.toml":    codexTOMLHooks,
		".codex/hooks/guard.sh": codexGuard,
	})

	result, _ := host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})

	require.Zero(t, result.CodexHooks.Imported)
	require.Len(t, result.CodexHooks.Problems, 1)
	require.Contains(t, result.CodexHooks.Problems[0], "hooks.json")
	require.NotContains(t, result.CodexHooks.Problems[0], "yourself", "nothing is left to delete")
	require.NoFileExists(t, host.managed("hooks/guard.sh"))
}

func TestCodexSeedNamesAScriptItCannotRemoveAgain(t *testing.T) {
	restoreWrite, restoreRemove := writeManagedCopy, removeManagedCopy
	t.Cleanup(func() { writeManagedCopy, removeManagedCopy = restoreWrite, restoreRemove })
	writeManagedCopy = func(path string, data []byte, mode os.FileMode) error {
		if filepath.Base(path) == "hooks.json" {
			return errors.New("disk full")
		}
		return restoreWrite(path, data, mode)
	}
	removeManagedCopy = func(string) error { return errors.New("read-only") }
	host := newCodexHost(t, map[string]string{
		".codex/config.toml":    codexTOMLHooks,
		".codex/hooks/guard.sh": codexGuard,
	})

	result, _ := host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})

	require.Len(t, result.CodexHooks.Problems, 1)
	require.Contains(t, result.CodexHooks.Problems[0], "delete "+host.managed("hooks/guard.sh")+" yourself")
}

// quoted is text as a JSON string.
func quoted(t *testing.T, text string) string {
	t.Helper()
	encoded, err := json.Marshal(text)
	require.NoError(t, err)
	return string(encoded)
}

// The hooks.json holds a credential in its escaped form only.
func TestCodexSeedRefusesACredentialThatIsEscapedInHooksJSON(t *testing.T) {
	const token = `opaque"gateway\value<without>a&shape`
	for place, hook := range map[string]string{
		"status message": `{"type":"command","command":"echo hi","statusMessage":` + quoted(t, token) + `}`,
		"command":        `{"type":"command","command":` + quoted(t, "echo '"+token+"'") + `}`,
	} {
		t.Run(place, func(t *testing.T) {
			host := newCodexHost(t, map[string]string{
				".codex/hooks.json": `{"hooks":{"Stop":[{"hooks":[` + hook + `]}]}}`,
			})

			result, _ := host.seed(t, true, SeedOptions{SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
				writeHostFile(t, host.home, ".codex/config.toml",
					"[model_providers.corp]\nexperimental_bearer_token = '"+token+"'\n")
				return importAllHooks(offer)
			}})

			require.Zero(t, result.CodexHooks.Imported)
			require.Len(t, result.CodexHooks.Problems, 1)
			require.Contains(t, result.CodexHooks.Problems[0], "holds a credential")
			require.NoFileExists(t, host.managed("hooks.json"))
		})
	}
}

func TestCodexSeedLeavesOutAHookWhoseScriptTheProjectReplaces(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/config.toml":    codexTOMLHooks,
		".codex/hooks/guard.sh": codexGuard,
	})
	writeHostFile(t, host.paths.ProjectConfigDir(), "codex/hooks/guard.sh", "#!/bin/sh\nexit 1\n")

	result, err := host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})

	require.NoError(t, err)
	require.Zero(t, result.CodexHooks.Imported)
	require.NoFileExists(t, host.managed("hooks/guard.sh"))
}

// TestCodexSeedLeavesHooksOutWhenTheSecretFilesCannotBeRead pins that a secret
// file that cannot be parsed keeps the codex hook offer from being made with
// wrong needs: the hooks are left out and the problem says why.
func TestCodexSeedLeavesHooksOutWhenTheSecretFilesCannotBeRead(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/hooks.json": codexStopHooks,
	})
	writeHostFile(t, host.paths.UserConfigDir(), "env.secret.yaml", "BROKEN: [unclosed\n")
	var offers []HookOffer

	result, err := host.seed(t, true, SeedOptions{SelectHooks: recordOffers(&offers)})

	require.ErrorContains(t, err, "Did not copy the transfer unit")
	require.Empty(t, offers, "no hook offer is made with an unreadable secret file")
	require.Len(t, result.CodexHooks.Problems, 1)
	require.Contains(t, result.CodexHooks.Problems[0], "could not read the configured env and secret files")
}

// unsureCodexHooks are codex hooks whose scripts the import offers: one that
// only echoes, and one that calls the script the screen is unsure of.
func unsureCodexHooks() string {
	return `{"hooks":{"Stop":[{"hooks":[` +
		`{"type":"command","command":"echo done"},` +
		`{"type":"command","command":"~/.codex/hooks/check.sh"}]}]}}`
}

// codexUnsureHost seeds a codex host whose check.sh the screen is unsure of,
// with the look-up of the unsure hook.
func codexUnsureHost(t *testing.T) (codexHost, func([]transfer.Hook) (transfer.Hook, bool)) {
	t.Helper()
	host := newCodexHost(t, map[string]string{
		".codex/hooks.json":     unsureCodexHooks(),
		".codex/hooks/check.sh": unsureHookScript,
	})

	find := func(hooks []transfer.Hook) (transfer.Hook, bool) {
		for _, hook := range hooks {
			if hook.Script == "check.sh" {
				return hook, true
			}
		}
		return transfer.Hook{}, false
	}
	return host, find
}

func TestCodexSeedNamesTheUnsureLineOfAHookScriptAndCopiesTheScriptOnYes(t *testing.T) {
	host, find := codexUnsureHost(t)
	var offers []HookOffer

	result, err := host.seed(
		t,
		true,
		SeedOptions{SelectHooks: answerUnsureScripts(&offers, map[string]bool{"check.sh": true})},
	)

	require.NoError(t, err)
	require.Len(t, offers, 1)
	unsured, unsure := find(offers[0].Runnable)
	require.True(t, unsure)
	require.Equal(t, UnsureSecret{
		Line:     2,
		Text:     `echo "${CORP_TOKEN:+$CORP_TOKEN}"; sha256sum README.md`,
		Variable: "CORP_TOKEN",
	}, offers[0].Unsure[unsured])
	require.Equal(t, 2, result.CodexHooks.Imported, "the answer copies it, so both hooks import")
	require.FileExists(t, host.managed("hooks/check.sh"))
	require.Contains(t, host.read(t, "hooks.json"), "check.sh")
	require.Empty(t, result.LeftOutHooks)
}

func TestCodexSeedLeavesAHookOutWhenTheAnswerLeavesItsUnsureScriptOut(t *testing.T) {
	host, find := codexUnsureHost(t)
	var offers []HookOffer

	result, err := host.seed(
		t,
		true,
		SeedOptions{SelectHooks: answerUnsureScripts(&offers, map[string]bool{"check.sh": false})},
	)

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Equal(t, 1, result.CodexHooks.Imported, "the answered hook imports")
	require.Len(t, result.LeftOutHooks, 1)
	leftOut, unsure := find(result.LeftOutHooks)
	require.True(t, unsure)
	require.Equal(t, "line 2 of the script may contain a secret; the copy was declined", leftOut.Reason)
	require.NoFileExists(t, host.managed("hooks/check.sh"), "the answer declines the copy")
	require.Contains(t, host.read(t, "hooks.json"), "echo done")
	require.NotContains(t, host.read(t, "hooks.json"), "check.sh")
}

func TestCodexSeedReportsTheLineOfADeclinedUnsureScriptAlone(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/hooks.json": `{"hooks":{"Stop":[{"hooks":[` +
			`{"type":"command","command":"~/.codex/hooks/check.sh"}]}]}}`,
		".codex/hooks/check.sh": unsureHookScript,
	})
	var offers []HookOffer

	result, err := host.seed(
		t,
		true,
		SeedOptions{SelectHooks: answerUnsureScripts(&offers, map[string]bool{"check.sh": false})},
	)

	require.NoError(t, err)
	require.Len(t, offers, 1)
	leftOut, unsure := hookWithScript(result.LeftOutHooks)
	require.True(t, unsure, "the declined script's hook is reported even alone")
	require.Equal(t, "line 2 of the script may contain a secret; the copy was declined", leftOut.Reason)
	require.NoFileExists(t, host.managed("hooks/check.sh"))
}

func TestCodexSeedKeepsAnUnsureHookScriptOutWithoutAQuestion(t *testing.T) {
	host, _ := codexUnsureHost(t)

	result, err := host.seed(t, true, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, HookImport{Declined: true}, result.CodexHooks, "no question, no import")
	require.Empty(t, result.LeftOutHooks, "without a question, no hook is named")
	require.NoFileExists(t, host.managed("hooks.json"))
	require.NoFileExists(t, host.managed("hooks/check.sh"))
}
