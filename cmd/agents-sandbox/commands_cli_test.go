package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func chooseFirstRunMenu(t *testing.T, ui loggerPrompterUI, opts *options.RunOptions, agentName string) error {
	t.Helper()
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))
	reservation, err := firstRunMenu(ui, opts, slug, agentName)
	reservation.Release()
	return err
}

// copyOffMenuOptions returns the seam tests' run options with the resolved raw
// host copy off, as runoptions.Build materializes a launcher-config false.
func copyOffMenuOptions(t *testing.T, base options.RunOptions) *options.RunOptions {
	t.Helper()
	off := false
	base.ProvisionHostConfig = &off
	return &base
}

// TestFirstRunMenuNoopWhenLearnAlreadySet pins that an explicit --learn is left
// alone: the menu must not override the user's flag, so it returns before any
// config or host probing.
func TestFirstRunMenuNoopWhenLearnAlreadySet(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Error("Select must not be called when --learn is already set")
		return "", nil
	}

	_, err := firstRunMenu(ui, &options.RunOptions{Learn: true}, "widget-abc", "pi")

	require.NoError(t, err)
}

// TestFirstRunMenuReportsHostHomeResolutionFailure pins that a host home the
// resolver cannot produce is surfaced rather than silently skipping setup, and
// its cause stays reachable through the wrapper.
func TestFirstRunMenuReportsHostHomeResolutionFailure(t *testing.T) {
	homeErr := errors.New("no home")
	configpathstest.WithMockConfigPathsHomeError(t, homeErr)

	_, err := firstRunMenu(&termiotest.Mock{}, &options.RunOptions{LearnModeEnabled: true}, "widget-abc", "pi")

	require.Error(t, err)
	require.Contains(t, err.Error(), "resolve the host home")
	require.ErrorIs(t, err, homeErr, "the host-home cause must stay reachable through the wrapper")
}

// TestFirstRunMenuSkipsAllWorkWhenGateOff pins that with the experimental gate
// off the menu does no first-run work at all: it returns before resolving the
// host home or reading facts, so a broken host home or an unreadable prior
// decision cannot surface a warning for a disabled feature.
func TestFirstRunMenuSkipsAllWorkWhenGateOff(t *testing.T) {
	configpathstest.WithMockConfigPathsHomeError(t, errors.New("no home"))

	_, err := firstRunMenu(&termiotest.Mock{}, &options.RunOptions{}, "widget-abc", "pi")

	require.NoError(t, err, "the gate off must skip the host-home and build-facts work")
}

// TestFirstRunMenuReportsBuildFactsError pins that a failed fact assembly (an
// unknown agent name) reaches the caller, so offerFirstRunMenu can warn.
func TestFirstRunMenuReportsBuildFactsError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	_, err := firstRunMenu(
		&termiotest.Mock{},
		&options.RunOptions{LearnModeEnabled: true},
		"widget-abc",
		"not-a-registered-agent",
	)

	require.Error(t, err)
}

// TestReportCodexSignInOnlyWhenASuccessfulImportBroughtInNoKey pins when the
// sign-in notice appears: only for codex after a successful import that
// brought in no secret.
func TestReportCodexSignInOnlyWhenASuccessfulImportBroughtInNoKey(t *testing.T) {
	t.Parallel()
	const notice = "first-run setup: no key was imported; codex may ask for a sign-in when it starts"
	for name, test := range map[string]struct {
		agent        string
		seeded       firstrun.SeedResult
		importFailed bool
		want         bool
	}{
		"codex without a key": {agent: "codex", want: true},
		"another agent":       {agent: "opencode2"},
		"import failed":       {agent: "codex", importFailed: true},
		"import declined":     {agent: "codex", seeded: firstrun.SeedResult{ImportDeclined: true}},
		"seeded secret":       {agent: "codex", seeded: firstrun.SeedResult{Secrets: 1}},
		"created secret":      {agent: "codex", seeded: firstrun.SeedResult{CreatedSecrets: []string{"KEY"}}},
		"header secret": {
			agent:  "codex",
			seeded: firstrun.SeedResult{HeaderSecrets: []transfer.HeaderSecret{{Path: []string{"mcp", "h"}}}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ui := &termiotest.Mock{}

			reportCodexSignIn(ui, test.agent, test.seeded, test.importFailed)

			require.Equal(t, test.want, slices.Contains(ui.InfoCalls, notice), "info = %v", ui.InfoCalls)
		})
	}
}

// TestFirstRunMenuWarnsWhenSeedingIsIncomplete pins the host-seed failure path:
// the choice is still applied, but a seed the agent cannot sanitize is surfaced
// as a warning rather than blocking the run.
func TestFirstRunMenuWarnsWhenSeedingIsIncomplete(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writeFirstRunHostConfig(t, "hermes", "config.yaml", "model:\n  provider: moonshot\n  api_key: sk-inline\n")

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "learn-from-host", nil
	}

	err := chooseFirstRunMenu(t, ui, copyOffMenuOptions(t, options.RunOptions{LearnModeEnabled: true}), "hermes")

	require.NoError(t, err)
	require.True(
		t,
		containsSubstring(ui.WarnCalls, "seeding from your host config was incomplete"),
		"warnings = %v, want the incomplete seed surfaced",
		ui.WarnCalls,
	)
}

// TestFirstRunMenuLogsSeededSecrets pins the successful host-seed path: the
// seeding of secrets from the host is reported, so the user can see the
// seed worked.
func TestFirstRunMenuLogsSeededSecrets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writeFirstRunHostConfig(
		t,
		"hermes",
		"config.yaml",
		"model:\n  provider: moonshot\n  api_key: sk-inline\n  base_url: https://api.custom.example/v1\n",
	)

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "learn-from-host", nil
	}

	err := chooseFirstRunMenu(t, ui, copyOffMenuOptions(t, options.RunOptions{LearnModeEnabled: true}), "hermes")

	require.NoError(t, err)
	require.True(
		t,
		containsSubstring(ui.InfoCalls, "seeded secrets from your host"),
		"info messages = %v, want the seeded secrets reported",
		ui.InfoCalls,
	)
}

// TestFirstRunMenuWarnsOfASeededSecretWhileInterceptionIsOff pins that a seed
// that stored a secret says the agent will not start with it outside learn mode
// when interception is off, and says nothing when it is not or no secret was
// stored.
func TestFirstRunMenuWarnsOfASeededSecretWhileInterceptionIsOff(t *testing.T) {
	const withSecret = "model:\n  provider: moonshot\n  api_key: sk-inline\n  base_url: https://api.custom.example/v1\n"
	const withoutSecret = "model:\n  provider: moonshot\n"
	for name, test := range map[string]struct {
		config string
		mode   network.InterceptMode
		warns  bool
	}{
		"secret and off":  {withSecret, network.InterceptOff, true},
		"secret and auto": {withSecret, network.InterceptAuto, false},
		"no secret":       {withoutSecret, network.InterceptOff, false},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			writeFirstRunHostConfig(t, "hermes", "config.yaml", test.config)
			ui := &termiotest.Mock{IsInteractiveResult: true}
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				return "learn-from-host", nil
			}
			opts := &options.RunOptions{LearnModeEnabled: true, Network: network.Policy{InterceptTLS: test.mode}}

			require.NoError(t, chooseFirstRunMenu(t, ui, copyOffMenuOptions(t, *opts), "hermes"))

			require.Equal(t, test.warns, containsSubstring(ui.WarnCalls,
				"first-run setup: TLS interception is off for hermes in this checkout"), "warnings = %v", ui.WarnCalls)
			require.False(t, containsSubstring(ui.WarnCalls, "sk-inline"), "warnings = %v", ui.WarnCalls)
		})
	}
}

// TestFirstRunMenuLogsCopiedInstructionFiles pins that an instruction-only seed
// (a claude-code host with a CLAUDE.md and a skill) says how many instruction
// files it copied and where, though it migrates no secret.
func TestFirstRunMenuLogsCopiedInstructionFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writeFirstRunHostConfig(t, "claude", "CLAUDE.md", "# rules\n")
	writeFirstRunHostConfig(t, "claude/skills/deploy", "SKILL.md", "# deploy\n")

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "learn-from-host", nil
	}

	err := chooseFirstRunMenu(t, ui, copyOffMenuOptions(t, options.RunOptions{LearnModeEnabled: true}), "claude-code")

	require.NoError(t, err)
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))
	managedDir := filepath.Join(configpaths.Get().UserSlugConfigDir(slug), "claude")
	require.Contains(t, ui.InfoCalls, "first-run setup: copied 2 instruction file(s) into "+managedDir)
	require.False(t, containsSubstring(ui.InfoCalls, "secret"), "info messages = %v, want no secret note", ui.InfoCalls)
}

// TestFirstRunMenuNamesCopiedFilesWithUnreviewedFrontmatter pins that the seed
// report names each such file and its keys, never a value, with the file name
// escaped for the terminal.
func TestFirstRunMenuNamesCopiedFilesWithUnreviewedFrontmatter(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writeFirstRunHostConfig(t, "claude/agents", "de\x1bploy.md",
		"---\nhooks: {}\npermissionMode: bypassPermissions\n---\n")

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "learn-from-host", nil
	}

	err := chooseFirstRunMenu(t, ui, copyOffMenuOptions(t, options.RunOptions{LearnModeEnabled: true}), "claude-code")

	require.NoError(t, err)
	require.Contains(t, ui.InfoCalls, "first-run setup: agents/de\\x1bploy.md declares hooks, permissionMode in its "+
		"frontmatter; it was copied unchanged and not reviewed")
	require.False(t, containsSubstring(ui.InfoCalls, "bypassPermissions"), "info messages = %v", ui.InfoCalls)
}

// TestFirstRunMenuDoesNotRecordWhenNotOffered pins that a menu the user was not
// shown leaves no decision behind: a non-interactive run that skips the prompt
// must not record a first-run choice (which would suppress a future prompt).
func TestFirstRunMenuDoesNotRecordWhenNotOffered(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	_, err := firstRunMenu(&termiotest.Mock{}, &options.RunOptions{LearnModeEnabled: true}, "widget-abc", "pi")

	require.NoError(t, err)
	_, ok, readErr := firstrun.ReadFirstRun("widget-abc", "pi")
	require.NoError(t, readErr)
	require.False(t, ok, "a menu that was not offered must not record a decision")
}

// TestFirstRunMenuDoesNotLogAZeroSeed pins that the seeded-secret count is
// reported only when a secret was migrated: a clean host config seeds zero, so
// no "seeded" note is printed.
func TestFirstRunMenuDoesNotLogAZeroSeed(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writeFirstRunHostConfig(t, "hermes", "config.yaml", "model:\n  provider: moonshot\n")

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "learn-from-host", nil
	}

	err := chooseFirstRunMenu(t, ui, copyOffMenuOptions(t, options.RunOptions{LearnModeEnabled: true}), "hermes")

	require.NoError(t, err)
	require.False(
		t,
		containsSubstring(ui.InfoCalls, "seeded"),
		"info messages = %v, want no seeded-secret note for a zero seed",
		ui.InfoCalls,
	)
}

// TestOfferFirstRunMenuWarnsOnMenuError pins that a first-run setup error guides
// the run without blocking it: offerFirstRunMenu surfaces it as a warning.
func TestOfferFirstRunMenuWarnsOnMenuError(t *testing.T) {
	original := firstRunMenu
	firstRunMenu = func(loggerPrompterUI, *options.RunOptions, string, string) (learn.SetupReservation, error) {
		return learn.SetupReservation{}, errors.New("boom")
	}
	t.Cleanup(func() { firstRunMenu = original })

	ui := &termiotest.Mock{}

	offerFirstRunMenu(ui, &options.RunOptions{}, options.ModeRun)

	require.True(
		t,
		containsSubstring(ui.WarnCalls, "first-run setup"),
		"warnings = %v, want the menu error surfaced",
		ui.WarnCalls,
	)
}

// writeFirstRunHostConfig writes an agent host config under the mock host home.
func writeFirstRunHostConfig(t *testing.T, agentDir, name, content string) {
	t.Helper()
	hostHome, err := configpaths.Get().UserHomeDir()
	require.NoError(t, err)
	dir := filepath.Join(hostHome, "."+agentDir)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
}

func containsSubstring(haystack []string, needle string) bool {
	return strings.Contains(strings.Join(haystack, "\n"), needle)
}

// TestSeedOptionsWarnsByTheMalformedKey pins that a tier diagnostic names the
// key it is about: a malformed parent mapping is reported by its own key, not
// by the harness's tier key it hides.
func TestSeedOptionsWarnsByTheMalformedKey(t *testing.T) {
	for content, want := range map[string]string{
		"learn: enabled\n":                                     "first-run setup: learn in the user config: is not a mapping",
		"learn:\n  safe-key-patterns: share\n":                 "first-run setup: learn.safe-key-patterns in the user config: is not a mapping",
		"learn:\n  safe-key-patterns:\n    opencode2: share\n": "first-run setup: learn.safe-key-patterns.opencode2 in the user config: is not a list of strings",
	} {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		require.NoError(t, os.MkdirAll(paths.UserConfigDir(), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(paths.UserConfigDir(), "config.yaml"), []byte(content), 0o600))
		ui := &termiotest.Mock{}

		seedOptions(ui, paths, "widget-abc", "opencode2", newNodeAddition(configpaths.Get()))

		require.Equal(t, []string{want}, ui.WarnCalls, content)
	}
}

// TestSeedOptionsSaysWhyTheSeedWaits pins that a seed waiting for the per-slug
// lock another launcher holds names the config it waits for.
func TestSeedOptionsSaysWhyTheSeedWaits(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}

	seedOptions(ui, configpaths.Get(), "widget-abc", "opencode2", newNodeAddition(configpaths.Get())).OnLockWait()

	require.Equal(t, []string{secretbinding.LockWaitNotice("widget-abc")}, ui.InfoCalls)
}

// TestOfferRunLearningMarksOnlyChosenLearningAsImplicit pins which learning
// runs may not replace a saved review: one a first-run choice started, but not
// an explicit --learn, and a continued session only if its capture is lost.
func TestOfferRunLearningMarksOnlyChosenLearningAsImplicit(t *testing.T) {
	for name, testCase := range map[string]struct {
		explicit, continues, menuChooses bool
		refused                          bool
	}{
		"first-run choice":  {menuChooses: true, refused: true},
		"continued session": {continues: true},
		"explicit learning": {explicit: true, menuChooses: true},
		"no learning":       {},
	} {
		t.Run(name, func(t *testing.T) {
			initTestProjectDir(t)
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: mustIdentity(t, ".").CheckoutSlug, Agent: "opencode2"}
			seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-1"})
			home := t.TempDir()
			msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
				GetVolumeFn: func(context.Context, string) (msb.VolumeHandle, error) {
					return msbtest.MockVolumeHandle{Name_: "vol-1", Path_: home}, nil
				},
			})
			stubOfferUnfinishedLearn(t, testCase.continues)
			original := firstRunMenu
			t.Cleanup(func() { firstRunMenu = original })
			firstRunMenu = func(_ loggerPrompterUI, opts *options.RunOptions, _, _ string) (learn.SetupReservation, error) {
				opts.Learn = opts.Learn || testCase.menuChooses
				return learn.SetupReservation{}, nil
			}
			//exhaustruct:ignore // only the gate, the flag, the agent, and the
			// copy-off the gate reads matter here
			hostCopyOff := false
			opts := options.RunOptions{
				LearnModeEnabled:    true,
				Learn:               testCase.explicit,
				Agent:               key.Agent,
				ProvisionHostConfig: &hostCopyOff,
			}

			ctx, _ := offerRunLearning(t.Context(), &termiotest.Mock{}, &opts, options.ModeRun)
			run := learn.Passive(network.Policy{})
			t.Cleanup(run.Close)
			_, err := run.CaptureBaseline(ctx, key, key.Agent)

			if testCase.refused {
				require.ErrorIs(t, err, learn.ErrPendingReview)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestFirstRunMenuReportsWhatKeepsItFromCheckingForAReview(t *testing.T) {
	t.Run("no identity", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		dir := t.TempDir()
		t.Chdir(dir)
		require.NoError(t, os.RemoveAll(dir))

		_, err := firstRunMenu(&termiotest.Mock{}, &options.RunOptions{LearnModeEnabled: true}, "widget-abc", "pi")

		require.Error(t, err)
	})
	t.Run("unreadable state", func(t *testing.T) {
		initTestProjectDir(t)
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: mustIdentity(t, ".").CheckoutSlug, Agent: "pi"}
		require.NoError(t, os.MkdirAll(filepath.Join(state.KeyDir(key), "state.yaml"), 0o700))
		ui := &termiotest.Mock{IsInteractiveResult: true}
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
			t.Error("setup must not be offered while the pending review is unknown")
			return "", nil
		}

		err := chooseFirstRunMenu(t, ui, &options.RunOptions{LearnModeEnabled: true}, "pi")

		require.Error(t, err)
	})
}

// A "no" to provisioning the host config holds even when the menu cannot finish.
func TestSetupMenuAppliesTheProvisioningAnswerWhenOwnershipIsRefused(t *testing.T) {
	initTestProjectDir(t)
	configpathstest.WithMockConfigPaths(t)
	identity := mustIdentity(t, ".")
	key := state.Key{Slug: identity.CheckoutSlug, Agent: "pi"}
	release, err := learn.ClaimSession(key)
	require.NoError(t, err)
	t.Cleanup(release)
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return string(firstrun.ChoiceManual), nil
	}
	opts := &options.RunOptions{LearnModeEnabled: true}

	_, err = runSetupMenu(ui, opts, key, effectiveConfigSlugForTest(t, identity), false)

	require.ErrorIs(t, err, learn.ErrSessionOwned)
	require.NotNil(t, opts.ProvisionHostConfig)
	require.False(t, *opts.ProvisionHostConfig)
}

// Once the VM is prepared, only a run that learns or reopened setup still has a
// session to protect with learn ownership.
func TestMaintenanceAfterPrepareReleasesOwnershipOnlyWhenNothingLearns(t *testing.T) {
	for name, testCase := range map[string]struct {
		opts  options.RunOptions
		owned bool
	}{
		"plain run": {opts: options.RunOptions{}},
		"learning":  {opts: options.RunOptions{Learn: true}, owned: true},
		"setup":     {opts: options.RunOptions{Setup: true}, owned: true},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "proj", Agent: "pi"}
			reservation, err := learn.ReserveSetup(key)
			require.NoError(t, err)
			t.Cleanup(reservation.Release)
			started := false

			maintenanceAfterPrepare(testCase.opts, reservation, func(context.Context) { started = true })(t.Context())

			require.True(t, started)
			release, err := learn.ClaimSession(key)
			if testCase.owned {
				require.ErrorIs(t, err, learn.ErrSessionOwned)
				return
			}
			require.NoError(t, err)
			release()
		})
	}
}

// TestOfferRunLearningSkipsTheCopyGateOnServeOnly pins that the wrapper's
// serve-only run never asks about the raw copy: --learn cannot combine with
// --serve-only at flag resolution, so the gate's guard is only reachable on
// the seam and must not ask there either.
func TestOfferRunLearningSkipsTheCopyGateOnServeOnly(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	copyOn := true
	opts := &options.RunOptions{Learn: true, ServeOnly: true, ProvisionHostConfig: &copyOn}
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.ConfirmFn = func(string) bool {
		t.Error("a serve-only run must not be asked about the raw copy")
		return false
	}
	writes := stubCopyOffWrite(t, nil)

	offerRunLearning(t.Context(), ui, opts, options.ModeRun)

	require.Zero(t, writes.calls)
	require.True(t, opts.Learn, "the run keeps the learning flag the user asked for")
}

// contextProbe marks the running context the wrapper must carry through a
// gate refusal, so a mutated return cannot swap it for an empty context.
type contextProbe struct{}

// TestOfferRunLearningRefusalKeepsTheRunContext pins that the gate's refusal
// hands the caller's context on: the learning flag and the reservation are
// what the refusal drops, never the context the run lives in.
func TestOfferRunLearningRefusalKeepsTheRunContext(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	copyOn := true
	opts := &options.RunOptions{Learn: true, ProvisionHostConfig: &copyOn}
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.ConfirmFn = func(prompt string) bool {
		return strings.Contains(prompt, "Set provision-host-config: false in the per-repository agents-sandbox config?")
	}
	base := context.WithValue(t.Context(), contextProbe{}, true)

	ctx, reservation := offerRunLearning(base, ui, opts, options.ModeRun)

	require.True(t, ctx.Value(contextProbe{}).(bool), "the refused run keeps the caller's context")
	reservation.Release()
	require.False(t, opts.Learn, "the refusal keeps learning off")
}
