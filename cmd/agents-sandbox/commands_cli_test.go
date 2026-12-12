package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestFirstRunMenuNoopWhenLearnAlreadySet pins that an explicit --learn is left
// alone: the menu must not override the user's flag, so it returns before any
// config or host probing.
func TestFirstRunMenuNoopWhenLearnAlreadySet(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Error("Select must not be called when --learn is already set")
		return "", nil
	}

	err := firstRunMenu(ui, &options.RunOptions{Learn: true}, "widget-abc", "pi")

	require.NoError(t, err)
}

// TestFirstRunMenuReportsHostHomeResolutionFailure pins that a host home the
// resolver cannot produce is surfaced rather than silently skipping setup, and
// its cause stays reachable through the wrapper.
func TestFirstRunMenuReportsHostHomeResolutionFailure(t *testing.T) {
	homeErr := errors.New("no home")
	configpathstest.WithMockConfigPathsHomeError(t, homeErr)

	err := firstRunMenu(&termiotest.Mock{}, &options.RunOptions{LearnModeEnabled: true}, "widget-abc", "pi")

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

	err := firstRunMenu(&termiotest.Mock{}, &options.RunOptions{}, "widget-abc", "pi")

	require.NoError(t, err, "the gate off must skip the host-home and build-facts work")
}

// TestFirstRunMenuReportsBuildFactsError pins that a failed fact assembly (an
// unknown agent name) reaches the caller, so offerFirstRunMenu can warn.
func TestFirstRunMenuReportsBuildFactsError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	err := firstRunMenu(
		&termiotest.Mock{},
		&options.RunOptions{LearnModeEnabled: true},
		"widget-abc",
		"not-a-registered-agent",
	)

	require.Error(t, err)
}

// TestFirstRunMenuWarnsWhenSeedingIsIncomplete pins the host-seed failure path:
// the choice is still applied, but a seed the agent cannot sanitize is surfaced
// as a warning rather than blocking the run.
func TestFirstRunMenuWarnsWhenSeedingIsIncomplete(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writeFirstRunHostConfig(t, "config/opencode", "opencode.jsonc",
		`{"mcp":{"github":{"headers":{"Authorization":"Bearer sk-mcp-secret"}}}}`)

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "learn-from-host", nil
	}

	err := firstRunMenu(ui, &options.RunOptions{LearnModeEnabled: true}, "widget-abc", "opencode2")

	require.NoError(t, err)
	require.True(
		t,
		containsSubstring(ui.WarnCalls, "seeding from your host config was incomplete"),
		"warnings = %v, want the incomplete seed surfaced",
		ui.WarnCalls,
	)
}

// TestFirstRunMenuLogsSeededSecrets pins the successful host-seed path: the
// count of migrated secrets is reported, so the user can see the seed worked.
func TestFirstRunMenuLogsSeededSecrets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writeFirstRunHostConfig(
		t,
		"config/opencode",
		"opencode.jsonc",
		`{"provider":{"provider":{"options":{"apiKey":"sk-seed-value",`+
			`"baseURL":"https://api.provider.example/v1"}}}}`,
	)

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "learn-from-host", nil
	}

	err := firstRunMenu(ui, &options.RunOptions{LearnModeEnabled: true}, "widget-abc", "opencode2")

	require.NoError(t, err)
	require.True(
		t,
		containsSubstring(ui.InfoCalls, "seeded 1 secret"),
		"info messages = %v, want the seeded-secret count reported",
		ui.InfoCalls,
	)
}

// TestFirstRunMenuLogsSeededSecretsDespiteASiblingSkip pins that a per-file
// error does not hide the count when the unit itself installed: the json5
// sibling is reported, and the seeded secret is still named.
func TestFirstRunMenuLogsSeededSecretsDespiteASiblingSkip(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writeFirstRunHostConfig(
		t,
		"config/opencode",
		"opencode.jsonc",
		`{"provider":{"provider":{"options":{"apiKey":"sk-seed-value",`+
			`"baseURL":"https://api.provider.example/v1"}}}}`,
	)
	writeFirstRunHostConfig(t, "config/opencode", "opencode.json5", "{}")

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "learn-from-host", nil
	}

	err := firstRunMenu(ui, &options.RunOptions{LearnModeEnabled: true}, "widget-abc", "opencode2")

	require.NoError(t, err)
	require.True(t, containsSubstring(ui.InfoCalls, "seeded 1 secret"), "info messages = %v", ui.InfoCalls)
	require.True(t, containsSubstring(ui.WarnCalls, "opencode.json5"), "warnings = %v", ui.WarnCalls)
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

	err := firstRunMenu(ui, &options.RunOptions{LearnModeEnabled: true}, "widget-abc", "claude-code")

	require.NoError(t, err)
	managedDir := filepath.Join(configpaths.Get().UserSlugConfigDir("widget-abc"), "claude")
	require.Contains(t, ui.InfoCalls, "first-run setup: copied 2 instruction file(s) into "+managedDir)
	require.False(t, containsSubstring(ui.InfoCalls, "secret"), "info messages = %v, want no secret note", ui.InfoCalls)
}

// TestFirstRunMenuDoesNotRecordWhenNotOffered pins that a menu the user was not
// shown leaves no decision behind: a non-interactive run that skips the prompt
// must not record a first-run choice (which would suppress a future prompt).
func TestFirstRunMenuDoesNotRecordWhenNotOffered(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	err := firstRunMenu(&termiotest.Mock{}, &options.RunOptions{LearnModeEnabled: true}, "widget-abc", "pi")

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
	writeFirstRunHostConfig(t, "config/opencode", "opencode.jsonc", `{"permission":{"bash":"allow"}}`)

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "learn-from-host", nil
	}

	err := firstRunMenu(ui, &options.RunOptions{LearnModeEnabled: true}, "widget-abc", "opencode2")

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
	firstRunMenu = func(termio.UI, *options.RunOptions, string, string) error {
		return errors.New("boom")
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

// TestCLISeedRunsTheDeclareOfferOnlyInteractively pins that the point-of-refusal
// offer is part of the interactive first run and absent from a non-interactive
// one.
func TestCLISeedRunsTheDeclareOfferOnlyInteractively(t *testing.T) {
	t.Run("interactive", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		writeFirstRunHostConfig(t, "config/opencode", "opencode.jsonc", `{"mcp":{"srv":{}}}`)
		ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
			return "learn-from-host", nil
		}

		err := firstRunMenu(ui, &options.RunOptions{LearnModeEnabled: true}, "widget-abc", "opencode2")

		require.NoError(t, err)
		require.Len(t, ui.ConfirmCalls, 1, "the declare offer prompts once")
	})

	t.Run("non-interactive", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		writeFirstRunHostConfig(t, "config/opencode", "opencode.jsonc", `{"mcp":{"srv":{}}}`)
		ui := &termiotest.Mock{ConfirmResult: true}

		err := firstRunMenu(ui, &options.RunOptions{LearnModeEnabled: true}, "widget-abc", "opencode2")

		require.NoError(t, err)
		require.Empty(t, ui.ConfirmCalls, "a non-interactive run never offers")
	})
}

// TestCLISeedPrintsTheUnsupportedHarnessReportOnce pins the per-run report: a
// harness without a policy prints one line naming it and no per-file skip.
func TestCLISeedPrintsTheUnsupportedHarnessReportOnce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writeFirstRunHostConfig(t, "hermes", "config.yaml", "model:\n  provider: moonshot\n")
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "learn-from-host", nil
	}

	err := firstRunMenu(ui, &options.RunOptions{LearnModeEnabled: true}, "widget-abc", "hermes")

	require.NoError(t, err)
	reports := 0
	for _, call := range append(append([]string(nil), ui.InfoCalls...), ui.WarnCalls...) {
		if strings.Contains(call, "automatic config transfer is not available") {
			reports++
		}
	}
	require.Equal(t, 1, reports, "one harness report: info %v, warn %v", ui.InfoCalls, ui.WarnCalls)
	require.False(t, containsSubstring(ui.WarnCalls, "config.yaml"),
		"no per-file skip: %v", ui.WarnCalls)
}

// TestCLISeedReportsTheInspectedUnitMember pins that a benign inspect-only
// config.json is reported once and the seedable sibling still installs.
func TestCLISeedReportsTheInspectedUnitMember(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writeFirstRunHostConfig(t, "config/opencode", "config.json", `{"$schema":"https://opencode.ai/config.json"}`)
	writeFirstRunHostConfig(t, "config/opencode", "opencode.jsonc",
		`{"provider":{"provider":{"options":{"apiKey":"sk-seed-value",`+
			`"baseURL":"https://api.provider.example/v1"}}}}`)
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "learn-from-host", nil
	}

	err := firstRunMenu(ui, &options.RunOptions{LearnModeEnabled: true}, "widget-abc", "opencode2")

	require.NoError(t, err)
	inspected := 0
	for _, call := range ui.InfoCalls {
		if strings.Contains(call, "inspected") && strings.Contains(call, "config.json") {
			inspected++
		}
	}
	require.Equal(t, 1, inspected, "one inspected-but-not-seeded line: %v", ui.InfoCalls)
	require.True(t, containsSubstring(ui.InfoCalls, "seeded 1 secret"), "info messages = %v", ui.InfoCalls)
}
