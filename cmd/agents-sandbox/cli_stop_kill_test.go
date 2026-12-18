package main

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	msb "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	sandboxmsb "github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// initTestProjectDir makes a fresh temp dir the working directory for the test.
// Commands derive their project slug from the working directory via go-git;
// outside a repo that falls back to the folder name, which is all these CLI
// tests need. A real repo would only add slow `git` subprocesses.
func initTestProjectDir(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
}

func notFoundErr() error {
	return &msb.Error{Kind: msb.ErrSandboxNotFound, Message: "not found"}
}

// setupStopKillConfig builds a stop/kill command fixture installed with the
// given mock configuration, so callers retain control over Execute's error.
func setupStopKillConfig(
	t *testing.T,
	args []string,
	mockSetup func(*msbtest.MockMsbClient),
) (*cobra.Command, *termiotest.Mock) {
	t.Helper()
	cmd, ui := setupCommandFixtures(t, args...)
	mock := &msbtest.MockMsbClient{}
	if mockSetup != nil {
		mockSetup(mock)
	}
	msbtest.WithMsbMock(t, mock)
	return cmd, ui
}

// runStopKill executes a stop/kill command and fails the test on any
// unexpected error, returning the UI for assertions.
func runStopKill(t *testing.T, args []string, mockSetup func(*msbtest.MockMsbClient)) *termiotest.Mock {
	t.Helper()
	cmd, ui := setupStopKillConfig(t, args, mockSetup)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return ui
}

// assertInfoHasPrefix checks that ui.InfoCalls contains at least one entry
// containing prefix. Calls t.Errorf and returns false on failure.
func assertInfoHasPrefix(t *testing.T, ui *termiotest.Mock, prefix string) {
	t.Helper()
	for _, call := range ui.InfoCalls {
		if strings.Contains(call, prefix) {
			return
		}
	}
	t.Errorf("expected InfoCall containing %q; got: %v", prefix, ui.InfoCalls)
}

// assertVerboseHasPrefix checks that ui.VerboseCalls contains at least
// one entry starting with prefix.
func assertVerboseHasPrefix(t *testing.T, ui *termiotest.Mock, prefix string) {
	t.Helper()
	for _, call := range ui.VerboseCalls {
		if strings.HasPrefix(call, prefix) {
			return
		}
	}
	t.Errorf("expected VerboseCall starting with %q; got: %v", prefix, ui.VerboseCalls)
}

// assertWarnContains checks that ui.WarnCalls contains at least one entry
// containing needle.
func assertWarnContains(t *testing.T, ui *termiotest.Mock, needle string) {
	t.Helper()
	for _, call := range ui.WarnCalls {
		if strings.Contains(call, needle) {
			return
		}
	}
	t.Errorf("expected WarnCall containing %q; got: %v", needle, ui.WarnCalls)
}

// assertNoWarn calls t.Errorf if ui.WarnCalls is non-empty.
func assertNoWarn(t *testing.T, ui *termiotest.Mock) {
	t.Helper()
	if len(ui.WarnCalls) > 0 {
		t.Errorf("expected no WarnCalls; got: %v", ui.WarnCalls)
	}
}

// assertSpinnerHas calls t.Errorf if ui.SpinnerCalls does not contain msg.
func assertSpinnerHas(t *testing.T, ui *termiotest.Mock, msg string) {
	t.Helper()
	if slices.Contains(ui.SpinnerCalls, msg) {
		return
	}
	t.Errorf("expected SpinnerCall %q; got: %v", msg, ui.SpinnerCalls)
}

// TestStopKillAllowRemovedLauncherEnv pins the containment exception at the CLI:
// stop and kill stay usable while a removed launcher environment variable is
// present, so an already-running VM can still be stopped or killed.
func TestStopKillAllowRemovedLauncherEnv(t *testing.T) {
	t.Setenv("OPENCODE_SANDBOX_CPUS", "4")
	t.Setenv("AGENTS_SANDBOX_DIND", "true")

	for _, tc := range []struct {
		cmd        string
		infoPrefix string
	}{
		{cmdStop, "stopped project VM: "},
		{cmdKill, "killed project VM: "},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			initTestProjectDir(t)
			cmd, ui := setupStopKillConfig(t, []string{tc.cmd}, func(m *msbtest.MockMsbClient) {
				m.SetGotSandbox(&msbtest.MockSandboxHandle{Status_: sandboxmsb.SandboxStatusRunning})
			})
			testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{"dind": true})

			if err := cmd.Execute(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			assertInfoHasPrefix(t, ui, tc.infoPrefix)
		})
	}
}

func TestStopKillAcceptRemovedOpencodeAgent(t *testing.T) {
	for _, cmdName := range []string{cmdStop, cmdKill} {
		t.Run(cmdName, func(t *testing.T) {
			initTestProjectDir(t)
			var looked string
			cmd, _ := setupStopKillConfig(t, []string{cmdName, "--agent", "opencode"}, func(m *msbtest.MockMsbClient) {
				m.GetSandboxFn = func(_ context.Context, name string) (sandboxmsb.SandboxHandle, error) {
					looked = name
					return &msbtest.MockSandboxHandle{Status_: sandboxmsb.SandboxStatusRunning}, nil
				}
			})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !strings.HasSuffix(looked, "-opencode") {
				t.Errorf("GetSandbox name = %q, want legacy -opencode suffix", looked)
			}
		})
	}
}

// TestStopKillRequireExplicitAgentForRemovedAgentSelector pins that the
// containment commands do not silently target the default agent when the removed
// OPENCODE_SANDBOX_AGENT selected another VM: they refuse without an explicit
// --agent, and succeed with it.
func TestStopKillRequireExplicitAgentForRemovedAgentSelector(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_AGENT", "")
	t.Setenv("OPENCODE_SANDBOX_AGENT", "codex")

	for _, tc := range []struct {
		command    string
		infoPrefix string
	}{
		{cmdStop, "stopped project VM: "},
		{cmdKill, "killed project VM: "},
	} {
		t.Run(tc.command+" refuses without --agent", func(t *testing.T) {
			cmd, _ := setupStopKillConfig(t, []string{tc.command}, nil)

			err := cmd.Execute()
			if err == nil {
				t.Fatal("expected the removed agent selector to require --agent")
			}
			assertErrContains(t, err, `--agent "codex"`)
		})

		t.Run(tc.command+" refuses an empty --agent even with the canonical selector", func(t *testing.T) {
			t.Setenv("AGENTS_SANDBOX_AGENT", "pi")
			cmd, _ := setupStopKillConfig(t, []string{tc.command, "--agent", ""}, nil)

			err := cmd.Execute()
			if err == nil {
				t.Fatal("expected an empty --agent to keep the removed agent selector guard")
			}
			assertErrContains(t, err, `--agent "codex"`)
		})

		t.Run(tc.command+" accepts an explicit --agent", func(t *testing.T) {
			initTestProjectDir(t)
			ui := runStopKill(t, []string{tc.command, "--agent", "codex"}, func(m *msbtest.MockMsbClient) {
				m.SetGotSandbox(&msbtest.MockSandboxHandle{Status_: sandboxmsb.SandboxStatusRunning})
			})

			assertInfoHasPrefix(t, ui, tc.infoPrefix)
		})
	}
}

func TestStopKillLifecycle(t *testing.T) {
	t.Run("no project VM found", func(t *testing.T) {
		for _, tc := range []struct {
			cmd        string
			wantPrefix string
		}{
			{cmdStop, "no project VM found: "},
			{cmdKill, "no project VM found: "},
		} {
			for _, flags := range stopKillFlags {
				t.Run(strings.Join(append([]string{tc.cmd}, flags...), " "), func(t *testing.T) {
					ui := runStopKill(t, append([]string{tc.cmd}, flags...), func(m *msbtest.MockMsbClient) {
						m.SetGetSandboxErr(notFoundErr())
					})

					assertInfoHasPrefix(t, ui, tc.wantPrefix)
				})
			}
		}
	})

	// dry-run stop/kill, both with and without persisted state removal
	for _, tc := range []struct {
		name       string
		cmd        string
		infoPrefix string
	}{
		{"dry-run stop", cmdStop, "dry-run: Would stop"},
		{"dry-run kill", cmdKill, "dry-run: Would kill "},
		{"dry-run stop removes persisted state", cmdStop, "(also would remove persisted state)"},
		{"dry-run kill removes persisted state", cmdKill, "(also would remove persisted state)"},
	} {
		for _, flags := range stopKillFlags {
			t.Run(tc.name+" "+strings.Join(flags, " "), func(t *testing.T) {
				initTestProjectDir(t)
				ui := runStopKill(t, append([]string{tc.cmd}, flags...), func(m *msbtest.MockMsbClient) {
					m.SetGotSandbox(&msbtest.MockSandboxHandle{Status_: sandboxmsb.SandboxStatusRunning})
				})

				assertInfoHasPrefix(t, ui, tc.infoPrefix)
			})
		}
	}

	for _, tc := range []struct {
		cmd        string
		spinner    string
		infoPrefix string
	}{
		{cmdStop, "Stopping project VM", "stopped project VM: "},
		{cmdKill, "Force-killing project VM", "killed project VM: "},
	} {
		t.Run(tc.cmd+" with --force", func(t *testing.T) {
			initTestProjectDir(t)
			ui := runStopKill(t, []string{tc.cmd, "--force"}, func(m *msbtest.MockMsbClient) {
				m.SetGotSandbox(&msbtest.MockSandboxHandle{Status_: sandboxmsb.SandboxStatusRunning})
			})

			assertSpinnerHas(t, ui, tc.spinner)
			assertInfoHasPrefix(t, ui, tc.infoPrefix)
		})

		t.Run(tc.cmd+" with -f", func(t *testing.T) {
			initTestProjectDir(t)
			ui := runStopKill(t, []string{tc.cmd, "-f"}, func(m *msbtest.MockMsbClient) {
				m.SetGotSandbox(&msbtest.MockSandboxHandle{Status_: sandboxmsb.SandboxStatusRunning})
			})

			assertInfoHasPrefix(t, ui, tc.infoPrefix)
		})
	}

	for _, cmd := range []string{cmdStop, cmdKill} {
		t.Run(cmd+" --force removes persisted state", func(t *testing.T) {
			initTestProjectDir(t)
			ui := runStopKill(t, []string{cmd, "--force"}, func(m *msbtest.MockMsbClient) {
				m.SetGotSandbox(&msbtest.MockSandboxHandle{Status_: sandboxmsb.SandboxStatusRunning})
			})

			assertVerboseHasPrefix(t, ui, "persisted state removed: ")
		})
	}

	for _, tc := range []struct {
		cmd        string
		infoPrefix string
	}{
		{cmdStop, "dry-run: Would stop"},
		{cmdKill, "dry-run: Would kill "},
	} {
		for _, flags := range stopKillFlags {
			t.Run("dry-run "+tc.cmd+" ignores state removal failure "+strings.Join(flags, " "), func(t *testing.T) {
				initTestProjectDir(t)
				ui := runStopKill(t, append([]string{tc.cmd}, flags...), func(m *msbtest.MockMsbClient) {
					m.SetGotSandbox(&msbtest.MockSandboxHandle{
						Status_:   sandboxmsb.SandboxStatusRunning,
						RemoveErr: errBoom,
					})
				})

				assertInfoHasPrefix(t, ui, tc.infoPrefix)
				assertNoWarn(t, ui)
			})
		}
	}

	for _, cmd := range []string{cmdStop, cmdKill} {
		t.Run(cmd+" --force warns on state removal failure", func(t *testing.T) {
			initTestProjectDir(t)
			ui := runStopKill(t, []string{cmd, "--force"}, func(m *msbtest.MockMsbClient) {
				m.SetGotSandbox(&msbtest.MockSandboxHandle{
					Status_:   sandboxmsb.SandboxStatusRunning,
					RemoveErr: errBoom,
				})
			})

			assertWarnContains(t, ui, "failed to remove sandbox state")
		})
	}
}

// TestStopKillAlreadyStopped covers stop/kill on an inactive VM: the action is
// always skipped, the user is told the VM is already stopped/killed, and
// persisted state is removed only with --force and outside --dry-run.
func TestStopKillAlreadyStopped(t *testing.T) {
	for _, tc := range []struct {
		cmd        string
		infoPrefix string
		action     func(h *msbtest.MockSandboxHandle) bool
	}{
		{cmdStop, "project VM already stopped: ", func(h *msbtest.MockSandboxHandle) bool { return h.DidStop }},
		{cmdKill, "project VM already killed: ", func(h *msbtest.MockSandboxHandle) bool { return h.DidKill }},
	} {
		t.Run(tc.cmd+" without --force", func(t *testing.T) {
			initTestProjectDir(t)
			handle := &msbtest.MockSandboxHandle{Status_: sandboxmsb.SandboxStatusStopped}
			ui := runStopKill(t, []string{tc.cmd}, func(m *msbtest.MockMsbClient) {
				m.SetGotSandbox(handle)
			})

			assertInfoHasPrefix(t, ui, tc.infoPrefix)
			if tc.action(handle) {
				t.Errorf("expected no stop/kill action on already-stopped VM; got action")
			}
			if handle.DidRemove() {
				t.Errorf("expected no state removal on already-stopped VM without --force; got removal")
			}
		})

		for _, forceFlag := range []string{"--force", "-f"} {
			t.Run(tc.cmd+" "+forceFlag+" removes state without acting", func(t *testing.T) {
				initTestProjectDir(t)
				handle := &msbtest.MockSandboxHandle{Status_: sandboxmsb.SandboxStatusStopped}
				ui := runStopKill(t, []string{tc.cmd, forceFlag}, func(m *msbtest.MockMsbClient) {
					m.SetGotSandbox(handle)
				})

				assertInfoHasPrefix(t, ui, tc.infoPrefix)
				if tc.action(handle) {
					t.Errorf("expected no stop/kill action on already-stopped VM; got action")
				}
				if !handle.DidRemove() {
					t.Errorf("expected --force to remove state on already-stopped VM; got none")
				}
				assertVerboseHasPrefix(t, ui, "persisted state removed: ")
			})
		}

		for _, flags := range stopKillFlags {
			t.Run(tc.cmd+" "+strings.Join(flags, " ")+" removes nothing", func(t *testing.T) {
				initTestProjectDir(t)
				handle := &msbtest.MockSandboxHandle{Status_: sandboxmsb.SandboxStatusStopped}
				ui := runStopKill(t, append([]string{tc.cmd}, flags...), func(m *msbtest.MockMsbClient) {
					m.SetGotSandbox(handle)
				})

				assertInfoHasPrefix(t, ui, tc.infoPrefix)
				assertInfoHasPrefix(t, ui, "dry-run: Would remove persisted state")
				if tc.action(handle) {
					t.Errorf("expected no stop/kill action on already-stopped VM; got action")
				}
				if handle.DidRemove() {
					t.Errorf("expected --dry-run to remove nothing; got removal")
				}
			})
		}
	}
}

// assertErrContains reports whether err is non-nil and contains wantPart.
func assertErrContains(t *testing.T, err error, wantPart string) {
	t.Helper()
	if err == nil {
		t.Errorf("expected error containing %q, got none", wantPart)
		return
	}
	if !strings.Contains(err.Error(), wantPart) {
		t.Errorf("expected error containing %q, got: %v", wantPart, err)
	}
}

// TestStopKillGetSandboxError covers a non-not-found GetSandbox failure, which
// is distinct from the "no project VM found" nil-return path.
func TestStopKillGetSandboxError(t *testing.T) {
	for _, tc := range []struct {
		cmd     string
		wantErr string
	}{
		{cmdStop, "get sandbox"},
		{cmdKill, "get sandbox"},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			initTestProjectDir(t)
			cmd, _ := setupStopKillConfig(t, []string{tc.cmd}, func(m *msbtest.MockMsbClient) {
				m.SetGetSandboxErr(errBoom)
			})
			assertErrContains(t, cmd.Execute(), tc.wantErr)
		})
	}
}

// TestStopCommandHasAgentFlag asserts the stop command exposes the --agent flag
// defaulting to defaultAgentName.
func TestStopCommandHasAgentFlag(t *testing.T) {
	ui := &termiotest.Mock{}
	root := buildRootCmd(ui)
	cmd, _, err := root.Find([]string{cmdStop})
	if err != nil {
		t.Fatalf("stop command not found: %v", err)
	}
	flag := cmd.Flags().Lookup(flagAgent)
	if flag == nil {
		t.Fatal("stop command missing --agent flag")
	}
	if got := flag.DefValue; got != defaultAgentName {
		t.Errorf("--agent default = %q, want %q", got, defaultAgentName)
	}
}

// TestKillCommandHasAgentFlag asserts the kill command exposes the --agent flag
// defaulting to defaultAgentName.
func TestKillCommandHasAgentFlag(t *testing.T) {
	ui := &termiotest.Mock{}
	root := buildRootCmd(ui)
	cmd, _, err := root.Find([]string{cmdKill})
	if err != nil {
		t.Fatalf("kill command not found: %v", err)
	}
	flag := cmd.Flags().Lookup(flagAgent)
	if flag == nil {
		t.Fatal("kill command missing --agent flag")
	}
	if got := flag.DefValue; got != defaultAgentName {
		t.Errorf("--agent default = %q, want %q", got, defaultAgentName)
	}
}

// TestStopKillAgentPassThrough asserts that --agent <name> is forwarded to the
// StopProjectVM/KillProjectVM seam by capturing the VM name passed to
// GetSandbox and checking the agent suffix.
func TestStopKillAgentPassThrough(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		flag string
	}{
		{cmdStop, "--agent"},
		{cmdKill, "--agent"},
	} {
		for _, agentName := range []string{"pi", "opencode2"} {
			t.Run(tc.cmd+" "+agentName, func(t *testing.T) {
				initTestProjectDir(t)
				cmd, _ := setupStopKillConfig(
					t,
					[]string{tc.cmd, tc.flag, agentName},
					func(m *msbtest.MockMsbClient) {
						m.GetSandboxFn = func(_ context.Context, name string) (sandboxmsb.SandboxHandle, error) {
							if !strings.HasSuffix(name, "-"+agentName) {
								t.Errorf("GetSandbox name %q does not carry agent suffix %q", name, agentName)
							}
							return &msbtest.MockSandboxHandle{Status_: sandboxmsb.SandboxStatusRunning}, nil
						}
					},
				)
				if err := cmd.Execute(); err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			})
		}
	}
}

// TestStopKillUnknownAgent asserts that stop/kill reject an unknown --agent.
func TestStopKillUnknownAgent(t *testing.T) {
	for _, cmd := range []string{cmdStop, cmdKill} {
		t.Run(cmd, func(t *testing.T) {
			initTestProjectDir(t)
			cmd, _ := setupStopKillConfig(t, []string{cmd, "--agent", "bogus"}, nil)
			assertErrContains(t, cmd.Execute(), `unknown agent "bogus"`)
		})
	}
}

// TestStopKillActionError covers the Stop/Kill call itself failing.
func TestStopKillActionError(t *testing.T) {
	for _, tc := range []struct {
		cmd     string
		sbErr   func(*msbtest.MockSandboxHandle)
		wantErr string
	}{
		{cmdStop, func(h *msbtest.MockSandboxHandle) { h.StopErr = errBoom }, "stop sandbox"},
		{cmdKill, func(h *msbtest.MockSandboxHandle) { h.KillErr = errBoom }, "kill sandbox"},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			initTestProjectDir(t)
			cmd, _ := setupStopKillConfig(t, []string{tc.cmd}, func(m *msbtest.MockMsbClient) {
				handle := &msbtest.MockSandboxHandle{Status_: sandboxmsb.SandboxStatusRunning}
				tc.sbErr(handle)
				m.SetGotSandbox(handle)
			})
			assertErrContains(t, cmd.Execute(), tc.wantErr)
		})
	}
}

// writeUnparsableLegacyState seeds a corrupt legacy state file at the key's
// directory, the shape a fail-closed adoption must refuse to interpret.
func writeUnparsableLegacyState(t *testing.T, key state.Key) {
	t.Helper()
	dir := state.KeyDir(key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create legacy state dir: %v", err)
	}
	testutil.WriteFile(t, dir, "state.yaml", `": [`)
}

// TestStopKillAdoptionFailureFailsClosed pins the fail-closed adoption wiring:
// an unreadable legacy state aborts stop/kill before they look up the VM, so a
// first post-upgrade stop cannot act on a half-understood identity.
func TestStopKillAdoptionFailureFailsClosed(t *testing.T) {
	for _, cmdName := range []string{cmdStop, cmdKill} {
		t.Run(cmdName, func(t *testing.T) {
			// An origin-holding clone gives distinct repo and checkout slugs, so the
			// corrupt document is a *legacy* state, whose unreadable read still fails
			// closed (a corrupt checkout state is skipped so recovery can repair it).
			t.Chdir(newOriginClone(t))
			// setupStopKillConfig installs the config-paths mock, so the seed
			// and the command resolve the same isolated state root.
			cmd, _ := setupStopKillConfig(t, []string{cmdName}, nil)
			identity := mustIdentity(t, ".")
			if identity.RepoSlug == identity.CheckoutSlug {
				t.Fatalf("fixture must have distinct repo and checkout slugs")
			}
			writeUnparsableLegacyState(t, state.Key{Slug: identity.RepoSlug, Agent: defaultAgentName})

			assertErrContains(t, cmd.Execute(), "check for a pending legacy identity")
		})
	}
}

// TestStopKillUseTheConfiguredAgent pins that stop and kill act on the agent the
// launcher config or AGENTS_SANDBOX_AGENT names, as run does, and that an
// explicit --agent still wins over both.
func TestStopKillUseTheConfiguredAgent(t *testing.T) {
	for _, command := range []string{cmdStop, cmdKill} {
		for name, tc := range map[string]struct {
			config, env string
			flagArgs    []string
			want        string
		}{
			"config key":           {config: "agent: pi\n", want: "pi"},
			"environment variable": {env: "pi", want: "pi"},
			"flag over both":       {config: "agent: pi\n", env: "pi", flagArgs: []string{"--agent", "codex"}, want: "codex"},
		} {
			t.Run(command+" "+name, func(t *testing.T) {
				initTestProjectDir(t)
				if tc.env != "" {
					t.Setenv("AGENTS_SANDBOX_AGENT", tc.env)
				}
				var looked []string
				cmd, _ := setupStopKillConfig(t, append([]string{command}, tc.flagArgs...),
					func(m *msbtest.MockMsbClient) {
						m.GetSandboxFn = func(_ context.Context, name string) (sandboxmsb.SandboxHandle, error) {
							looked = append(looked, name)
							return &msbtest.MockSandboxHandle{Status_: sandboxmsb.SandboxStatusRunning}, nil
						}
					})
				if tc.config != "" {
					testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", tc.config)
				}

				if err := cmd.Execute(); err != nil {
					t.Fatalf("%s: %v", command, err)
				}
				if len(looked) == 0 || !strings.HasSuffix(looked[0], "-"+tc.want) {
					t.Errorf("looked up %v, want the %s project VM", looked, tc.want)
				}
			})
		}
	}
}
