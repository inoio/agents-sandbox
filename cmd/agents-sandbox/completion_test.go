package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	_ "modernc.org/sqlite" // seeds the private-core catalog for read-only completion tests

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/pruning"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func completionUI(t *testing.T) *termiotest.Mock {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	return &ui
}

func parseCompletionOutput(t *testing.T, out string) ([]string, cobra.ShellCompDirective) {
	t.Helper()
	trimmed := strings.TrimSuffix(out, "\n")
	if trimmed == "" {
		t.Fatal("empty completion output")
	}
	lines := strings.Split(trimmed, "\n")
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, ":") {
		t.Fatalf("completion output last line = %q, want :<directive>", last)
	}
	value, err := strconv.Atoi(strings.TrimPrefix(last, ":"))
	if err != nil {
		t.Fatalf("parse completion directive %q: %v", last, err)
	}
	candidates := lines[:len(lines)-1]
	return candidates, cobra.ShellCompDirective(value)
}

func runCompletionWithUI(
	t *testing.T,
	ui *termiotest.Mock,
	args ...string,
) ([]string, cobra.ShellCompDirective, error) {
	t.Helper()
	root := buildRootCmd(ui)
	root.SetArgs(append([]string{cobra.ShellCompRequestCmd}, args...))
	err := root.Execute()
	candidates, directive := parseCompletionOutput(t, ui.StdOutBuffer.String())
	return candidates, directive, err
}

func runCompletion(t *testing.T, args ...string) ([]string, cobra.ShellCompDirective) {
	t.Helper()
	ui := completionUI(t)
	candidates, directive, err := runCompletionWithUI(t, ui, args...)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	return candidates, directive
}

func runCompletionThroughExecute(t *testing.T, args ...string) ([]string, cobra.ShellCompDirective) {
	t.Helper()
	ui := completionUI(t)
	if err := execute(append([]string{cobra.ShellCompRequestCmd}, args...), ui); err != nil {
		t.Fatalf("execute() error = %v", err)
	}
	return parseCompletionOutput(t, ui.StdOutBuffer.String())
}

func assertCompletions(t *testing.T, got []string, want ...string) {
	t.Helper()
	gotSorted := slices.Clone(got)
	wantSorted := slices.Clone(want)
	slices.Sort(gotSorted)
	slices.Sort(wantSorted)
	if !slices.Equal(gotSorted, wantSorted) {
		t.Errorf("completions = %v, want %v", got, want)
	}
}

func TestCompletionPreflightIsolation(t *testing.T) {
	stubPrepare := func(t *testing.T) {
		t.Helper()
		old := prepareMSBRuntime
		prepareMSBRuntime = func(context.Context, termio.Logger, string) error {
			t.Fatal("completion must not prepare the msb runtime")
			return nil
		}
		t.Cleanup(func() { prepareMSBRuntime = old })
	}

	assertNoLauncherOutput := func(t *testing.T, ui *termiotest.Mock) {
		t.Helper()
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
		}
		if len(ui.InfoCalls) != 0 {
			t.Errorf("InfoCalls = %v, want none", ui.InfoCalls)
		}
		if len(ui.OutCalls) != 0 {
			t.Errorf("OutCalls = %v, want none", ui.OutCalls)
		}
		if len(ui.ConfirmCalls) != 0 {
			t.Errorf("ConfirmCalls = %v, want none", ui.ConfirmCalls)
		}
	}
	rejectPrompt := func(t *testing.T, ui *termiotest.Mock) {
		t.Helper()
		ui.ConfirmFn = func(string) bool {
			t.Fatal("completion must not prompt")
			return false
		}
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
			t.Fatal("completion must not prompt")
			return "", nil
		}
	}

	t.Run("__complete works outside a git checkout with an untrusted project config", func(t *testing.T) {
		ui := completionUI(t)
		writeProjectConfig(t, earlyActingProjectConfig)
		t.Chdir(t.TempDir())
		stubPrepare(t)
		rejectPrompt(t, ui)

		candidates, directive, err := runCompletionWithUI(t, ui, "--log-level", "")
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		assertCompletions(t, candidates, "error", "warning", "info", "verbose")
		if directive != cobra.ShellCompDirectiveNoFileComp {
			t.Errorf("directive = %v, want NoFileComp", directive)
		}
		if got, want := ui.StdOutBuffer.String(), "error\nwarning\ninfo\nverbose\n:4\n"; got != want {
			t.Errorf("stdout = %q, want %q", got, want)
		}
		assertNoLauncherOutput(t, ui)
	})

	for _, shell := range []string{"bash", "zsh"} {
		t.Run("completion "+shell, func(t *testing.T) {
			ui := completionUI(t)
			writeProjectConfig(t, earlyActingProjectConfig)
			t.Chdir(t.TempDir())
			stubPrepare(t)
			rejectPrompt(t, ui)

			root := buildRootCmd(ui)
			root.SetArgs([]string{"completion", shell})
			if err := root.Execute(); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if !strings.Contains(ui.StdOutBuffer.String(), cobra.ShellCompRequestCmd) {
				t.Error("rendered completion script must reference __complete")
			}
			if ui.StdErrBuffer.Len() != 0 {
				t.Errorf("stderr = %q, want empty", ui.StdErrBuffer.String())
			}
			assertNoLauncherOutput(t, ui)
		})
	}
}

func TestCompletionEnumFlags(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "root log level",
			args: []string{"--log-level", ""},
			want: []string{"error", "warning", "info", "verbose"},
		},
		{
			name: "run inherited log level",
			args: []string{"run", "--log-level", ""},
			want: []string{"error", "warning", "info", "verbose"},
		},
		{
			name: "sandbox run inherited log level",
			args: []string{"sandbox", "run", "--log-level", ""},
			want: []string{"error", "warning", "info", "verbose"},
		},
		{
			name: "format json",
			args: []string{"list", "--format", ""},
			want: []string{"json"},
		},
		{
			name: "network values",
			args: []string{"run", "--network", ""},
			want: []string{"public", "private", "host", "none"},
		},
		{
			name: "network comma continuation",
			args: []string{"run", "--network", "public,pr"},
			want: []string{"public,private"},
		},
		{
			name: "network repeated excludes selected",
			args: []string{"run", "--network", "public", "--network", ""},
			want: []string{"private", "host", "none"},
		},
		{
			name: "notify values",
			args: []string{"run", "--notify="},
			want: []string{"on", "off", "desktop", "audio"},
		},
		{
			name: "upgrade channel values",
			args: []string{"upgrade", "--channel", ""},
			want: []string{"stable", "canary"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidates, directive := runCompletion(t, test.args...)
			assertCompletions(t, candidates, test.want...)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}

	t.Run("notify space-form partial value completes through execute", func(t *testing.T) {
		candidates, directive := runCompletionThroughExecute(t, "run", "--notify", "of")
		assertCompletions(t, candidates, "off")
		if directive != cobra.ShellCompDirectiveNoFileComp {
			t.Errorf("directive = %v, want NoFileComp", directive)
		}
	})

	t.Run("notify complete space-form value still parses through execute", func(t *testing.T) {
		candidates, directive := runCompletionThroughExecute(t, "run", "--notify", "on", "--network", "")
		assertCompletions(t, candidates, "public", "private", "host", "none")
		if directive != cobra.ShellCompDirectiveNoFileComp {
			t.Errorf("directive = %v, want NoFileComp", directive)
		}
	})
}

func TestCompletionAgentProfiles(t *testing.T) {
	flagCommands := [][]string{
		{"--agent", ""},
		{"run", "--agent", ""},
		{"sandbox", "run", "--agent", ""},
		{"shell", "--agent", ""},
		{"sandbox", "shell", "--agent", ""},
		{"build", "--agent", ""},
		{"image", "build", "--agent", ""},
		{"build", "dockerfile", "--agent", ""},
		{"image", "build", "dockerfile", "--agent", ""},
		{"config", "agent", "--agent", ""},
		{"config", "provision", "--agent", ""},
		{"config", "learn", "--agent", ""},
		{"volume", "migrate", "--agent", ""},
		{"volume", "reset", "--agent", ""},
		{"volume", "edit", "--agent", ""},
		{"copy", "--agent", ""},
		{"sandbox", "copy", "--agent", ""},
	}
	for _, args := range flagCommands {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			candidates, directive := runCompletion(t, args...)
			assertCompletions(t, candidates, agent.Names()...)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}

	lifecycleCommands := [][]string{
		{"stop", "--agent", ""},
		{"sandbox", "stop", "--agent", ""},
		{"kill", "--agent", ""},
		{"sandbox", "kill", "--agent", ""},
	}
	for _, args := range lifecycleCommands {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			candidates, directive := runCompletion(t, args...)
			assertCompletions(t, candidates, agent.LifecycleNames()...)
			if !slices.Contains(candidates, "opencode") {
				t.Errorf("completions = %v, want removed opencode included", candidates)
			}
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}

	for _, args := range [][]string{
		{"config", "agent", ""},
		{"config", "provision", ""},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			candidates, directive := runCompletion(t, args...)
			assertCompletions(t, candidates, agent.Names()...)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}

	t.Run("flag completion ignores matching positional arguments", func(t *testing.T) {
		for _, test := range []struct {
			args []string
			want []string
		}{
			{args: []string{"config", "provision", "pi", "--agent", ""}, want: agent.Names()},
			{args: []string{"config", "agent", "pi", "--agent", ""}, want: agent.Names()},
			{args: []string{"stop", "opencode", "--agent", ""}, want: agent.LifecycleNames()},
		} {
			candidates, directive := runCompletion(t, test.args...)
			assertCompletions(t, candidates, test.want...)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		}
	})
}

func TestCompletionDynamicObjectNames(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = append(mock.Sandboxes, mkStoppedVM(purgeTestSlug))
	volumeName := homeVolumeNameFor(purgeTestSlug)
	mock.Volumes = append(mock.Volumes, homeVol(volumeName))
	imageRef := purgeTestSlug + ":" + purgeTestAgent + "-latest"
	mock.Images = append(mock.Images, msbImg(imageRef))
	msbtest.WithMsbMock(t, mock)

	sandboxName := "agents-sandbox-vm-" + purgeTestSlug
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{"sandbox inspect", []string{"sandbox", "inspect", ""}, []string{sandboxName}},
		{"sandbox remove", []string{"sandbox", "remove", ""}, []string{sandboxName}},
		{"sandbox compact", []string{"sandbox", "compact", ""}, []string{sandboxName}},
		{"volume inspect", []string{"volume", "inspect", ""}, []string{volumeName}},
		{"volume remove", []string{"volume", "remove", ""}, []string{volumeName}},
		{"volume migrate", []string{"volume", "migrate", ""}, []string{volumeName}},
		{"volume reset", []string{"volume", "reset", ""}, []string{volumeName}},
		{"volume edit", []string{"volume", "edit", ""}, []string{volumeName}},
		{"image inspect", []string{"image", "inspect", ""}, []string{imageRef}},
		{"image remove", []string{"image", "remove", ""}, []string{imageRef}},
		{"volume remove dedupes", []string{"volume", "remove", volumeName, ""}, nil},
		{"image remove dedupes", []string{"image", "remove", imageRef, ""}, nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidates, directive := runCompletion(t, test.args...)
			assertCompletions(t, candidates, test.want...)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}
}

func TestCompletionListingFailureIsBestEffort(t *testing.T) {
	tests := []struct {
		name string
		args []string
		set  func(*msbtest.MockMsbClient)
	}{
		{
			name: "sandbox listing fails",
			args: []string{"sandbox", "inspect", ""},
			set:  func(m *msbtest.MockMsbClient) { m.ListSandboxesErr = errors.New("boom") },
		},
		{
			name: "volume listing fails",
			args: []string{"volume", "inspect", ""},
			set:  func(m *msbtest.MockMsbClient) { m.ListVolumesErr = errors.New("boom") },
		},
		{
			name: "image listing fails",
			args: []string{"image", "inspect", ""},
			set:  func(m *msbtest.MockMsbClient) { m.ListImagesErr = errors.New("boom") },
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ui := completionUI(t)
			mock := &msbtest.MockMsbClient{}
			test.set(mock)
			msbtest.WithMsbMock(t, mock)

			candidates, directive, err := runCompletionWithUI(t, ui, test.args...)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			assertCompletions(t, candidates)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
			if len(ui.WarnCalls) != 0 {
				t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
			}
		})
	}
}

func TestCompletionProjectTargets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	volumeName := homeVolumeNameFor(purgeTestSlug)
	if err := seedHomeState(
		state.Key{Slug: purgeTestSlug, Agent: purgeTestAgent},
		state.HomeState{HomeVolume: volumeName},
	); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = append(mock.Sandboxes, mkStoppedVM(purgeTestSlug))
	msbtest.WithMsbMock(t, mock)

	target := purgeTestSlug + "-" + purgeTestAgent
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{"flag value", []string{"prune", "--purge="}, []string{purgeTestSlug, target}},
		{"positional target", []string{"prune", "--purge", ""}, []string{purgeTestSlug, target}},
		{"storage prune flag value", []string{"storage", "prune", "--purge="}, []string{purgeTestSlug, target}},
		{
			"storage prune positional target",
			[]string{"storage", "prune", "--purge", ""},
			[]string{purgeTestSlug, target},
		},
		{
			"prune explicit purge value stops positional completion",
			[]string{"prune", "--purge=" + purgeTestSlug, ""},
			nil,
		},
		{
			"storage prune explicit purge value stops positional completion",
			[]string{"storage", "prune", "--purge=" + purgeTestSlug, ""},
			nil,
		},
		{"storage prune without purge", []string{"storage", "prune", ""}, nil},
		{"sandbox remove purge", []string{"sandbox", "remove", "--purge", ""}, []string{purgeTestSlug, target}},
		{"prune without purge", []string{"prune", ""}, nil},
		{
			"sandbox remove without purge",
			[]string{"sandbox", "remove", ""},
			[]string{"agents-sandbox-vm-" + purgeTestSlug},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			candidates, directive, err := runCompletionWithUI(t, ui, test.args...)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			assertCompletions(t, candidates, test.want...)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}

	t.Run("listing failure is best effort", func(t *testing.T) {
		failing := &msbtest.MockMsbClient{ListSandboxesErr: errors.New("boom")}
		msbtest.WithMsbMock(t, failing)
		ui := &termiotest.Mock{}
		candidates, directive, err := runCompletionWithUI(t, ui, "prune", "--purge=")
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		assertCompletions(t, candidates)
		if directive != cobra.ShellCompDirectiveNoFileComp {
			t.Errorf("directive = %v, want NoFileComp", directive)
		}
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
		}
	})
}

func TestCompletionPathValues(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		want      []string
		directive cobra.ShellCompDirective
	}{
		{
			name:      "config provision target directory",
			args:      []string{"config", "provision", "--target", ""},
			directive: cobra.ShellCompDirectiveFilterDirs,
		},
		{
			name:      "copy first operand host path",
			args:      []string{"copy", ""},
			directive: cobra.ShellCompDirectiveDefault,
		},
		{
			name:      "copy second operand guest path after host",
			args:      []string{"copy", "existing-host-path", ""},
			directive: cobra.ShellCompDirectiveNoFileComp,
		},
		{
			name:      "copy second operand host path after vm",
			args:      []string{"copy", "vm:/inside/sandbox", ""},
			directive: cobra.ShellCompDirectiveDefault,
		},
		{
			name:      "copy vm prefix suppresses host files",
			args:      []string{"copy", "vm:"},
			directive: cobra.ShellCompDirectiveNoFileComp,
		},
		{
			name:      "copy third operand after vm source suppresses host files",
			args:      []string{"copy", "vm:/inside/sandbox", "existing-host-path", ""},
			directive: cobra.ShellCompDirectiveNoFileComp,
		},
		{
			name:      "sandbox compact disk",
			args:      []string{"sandbox", "compact", "--disk", ""},
			want:      []string{"/"},
			directive: cobra.ShellCompDirectiveNoFileComp,
		},
		{
			name:      "sandbox copy first operand host path",
			args:      []string{"sandbox", "copy", ""},
			directive: cobra.ShellCompDirectiveDefault,
		},
		{
			name:      "sandbox copy second operand guest path after host",
			args:      []string{"sandbox", "copy", "existing-host-path", ""},
			directive: cobra.ShellCompDirectiveNoFileComp,
		},
		{
			name:      "sandbox copy second operand host path after vm",
			args:      []string{"sandbox", "copy", "vm:/inside/sandbox", ""},
			directive: cobra.ShellCompDirectiveDefault,
		},
		{
			name:      "sandbox copy vm prefix suppresses host files",
			args:      []string{"sandbox", "copy", "vm:"},
			directive: cobra.ShellCompDirectiveNoFileComp,
		},
		{
			name:      "sandbox copy third operand after vm source suppresses host files",
			args:      []string{"sandbox", "copy", "vm:/inside/sandbox", "existing-host-path", ""},
			directive: cobra.ShellCompDirectiveNoFileComp,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidates, directive := runCompletion(t, test.args...)
			assertCompletions(t, candidates, test.want...)
			if directive != test.directive {
				t.Errorf("directive = %v, want %v", directive, test.directive)
			}
		})
	}
}

func TestCompletionContext(t *testing.T) {
	cmd := &cobra.Command{}
	if got := completionContext(cmd); got != context.Background() {
		t.Errorf("completionContext() = %v, want context.Background()", got)
	}
	ctx := t.Context()
	cmd.SetContext(ctx)
	if got := completionContext(cmd); got != ctx {
		t.Errorf("completionContext() = %v, want the command context", got)
	}
}

func TestCompletionSingletonPositionalsStopAfterOneArgument(t *testing.T) {
	sandboxName := "agents-sandbox-vm-" + purgeTestSlug
	volumeName := homeVolumeNameFor(purgeTestSlug)
	imageRef := purgeTestSlug + ":" + purgeTestAgent + "-latest"
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = append(mock.Sandboxes, mkStoppedVM(purgeTestSlug))
	mock.Volumes = append(mock.Volumes, homeVol(volumeName))
	mock.Images = append(mock.Images, msbImg(imageRef))
	msbtest.WithMsbMock(t, mock)

	tests := [][]string{
		{"config", "agent", "pi", ""},
		{"config", "provision", "pi", ""},
		{"sandbox", "inspect", sandboxName, ""},
		{"sandbox", "compact", sandboxName, ""},
		{"sandbox", "remove", sandboxName, ""},
		{"sandbox", "remove", "--force", sandboxName, ""},
		{"sandbox", "remove", "--purge", purgeTestSlug, ""},
		{"prune", "--purge", purgeTestSlug, ""},
		{"storage", "prune", "--purge", purgeTestSlug, ""},
		{"volume", "inspect", volumeName, ""},
		{"volume", "migrate", volumeName, ""},
		{"volume", "reset", volumeName, ""},
		{"volume", "edit", volumeName, ""},
		{"image", "inspect", imageRef, ""},
		{"copy", "host-path", "vm:/guest", ""},
		{"sandbox", "copy", "host-path", "vm:/guest", ""},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			candidates, directive := runCompletion(t, args...)
			assertCompletions(t, candidates)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}

	t.Run("flag values still complete after a positional", func(t *testing.T) {
		candidates, directive := runCompletion(t, "config", "agent", "not-an-agent", "--agent", "")
		assertCompletions(t, candidates, agent.Names()...)
		if directive != cobra.ShellCompDirectiveNoFileComp {
			t.Errorf("directive = %v, want NoFileComp", directive)
		}
	})

	t.Run("directory flag value still completes after a positional", func(t *testing.T) {
		candidates, directive := runCompletion(t, "config", "provision", "not-an-agent", "--target", "")
		assertCompletions(t, candidates)
		if directive != cobra.ShellCompDirectiveFilterDirs {
			t.Errorf("directive = %v, want FilterDirs", directive)
		}
	})
}

func TestCompletionTaskSandboxesFollowCommandCapability(t *testing.T) {
	projectName := "agents-sandbox-vm-" + purgeTestSlug
	taskName := naming.TaskSandboxName(purgeTestSlug, purgeTestAgent, 1729000000000000000)
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = append(mock.Sandboxes,
		mkStoppedVM(purgeTestSlug),
		&msbtest.MockSandboxHandle{Name_: taskName, Status_: msb.SandboxStatusStopped},
	)
	msbtest.WithMsbMock(t, mock)

	tests := []struct {
		name string
		args []string
		want []string
	}{
		{"inspect includes tasks", []string{"sandbox", "inspect", ""}, []string{projectName, taskName}},
		{"compact excludes tasks", []string{"sandbox", "compact", ""}, []string{projectName}},
		{"remove excludes tasks without force", []string{"sandbox", "remove", ""}, []string{projectName}},
		{
			"remove includes tasks with force",
			[]string{"sandbox", "remove", "--force", ""},
			[]string{projectName, taskName},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidates, directive := runCompletion(t, test.args...)
			assertCompletions(t, candidates, test.want...)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}
}

func TestCompletionMultiNameRemovalsKeepDeduplicatingAndContinuing(t *testing.T) {
	firstVolume := homeVolumeNameFor(purgeTestSlug)
	secondVolume := homeVolumeNameFor("otherproj-1mjusbm3wikhb0")
	prefixVolume := homeVolumeNameFor("alpha-1mjusbm3wikhb0")
	firstImage := purgeTestSlug + ":" + purgeTestAgent + "-latest"
	secondImage := "otherproj-1mjusbm3wikhb0:opencode-latest"
	mock := &msbtest.MockMsbClient{}
	mock.Volumes = append(mock.Volumes,
		homeVol(firstVolume),
		homeVol(secondVolume),
		homeVol(prefixVolume),
	)
	mock.Images = append(mock.Images, msbImg(firstImage), msbImg(secondImage))
	msbtest.WithMsbMock(t, mock)

	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			"volume remove skips the first selection and returns the rest",
			[]string{"volume", "remove", firstVolume, ""},
			[]string{secondVolume, prefixVolume},
		},
		{
			"image remove skips the first selection and returns the rest",
			[]string{"image", "remove", firstImage, ""},
			[]string{secondImage},
		},
		{"volume inspect filters by prefix", []string{"volume", "inspect", "alpha"}, []string{prefixVolume}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidates, directive := runCompletion(t, test.args...)
			assertCompletions(t, candidates, test.want...)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}
}

func TestCompletionCommaSeparatedFlagTracksEveryPriorToken(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "second prior token is excluded",
			args: []string{"run", "--network", "public,private,"},
			want: []string{"public,private,host", "public,private,none"},
		},
		{
			name: "non-empty prior token stops matching the partial",
			args: []string{"run", "--network", "public,p"},
			want: []string{"public,private"},
		},
		{
			name: "empty prior token is ignored",
			args: []string{"run", "--network", ",h"},
			want: []string{",host"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidates, directive := runCompletion(t, test.args...)
			assertCompletions(t, candidates, test.want...)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}
}

func TestCompletionProjectTargetsDedupeNameCollisions(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	collisionSlug := purgeTestSlug + "-" + purgeTestAgent
	if err := seedHomeState(state.Key{Slug: purgeTestSlug, Agent: purgeTestAgent}, state.HomeState{}); err != nil {
		t.Fatalf("seed first state: %v", err)
	}
	if err := seedHomeState(state.Key{Slug: collisionSlug, Agent: "x"}, state.HomeState{}); err != nil {
		t.Fatalf("seed collision state: %v", err)
	}

	ui := termiotest.NewTestMock(t)
	candidates, directive, err := runCompletionWithUI(t, &ui, "prune", "--purge=")
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	assertCompletions(t, candidates, purgeTestSlug, collisionSlug, collisionSlug+"-x")
	if directive != cobra.ShellCompDirectiveNoFileComp {
		t.Errorf("directive = %v, want NoFileComp", directive)
	}
}

func TestCompletionListingErrorBranchesDropPartialCandidates(t *testing.T) {
	boom := errors.New("listing failed")
	swapCompletionSeam(t, &listCompletionSandboxes, func(context.Context, sandbox.ListOption) ([]sandbox.Info, error) {
		return []sandbox.Info{{Name: "ghost-vm"}}, boom
	})
	swapCompletionSeam(t, &listCompletionVolumes, func(context.Context) ([]volume.VolumeInfo, error) {
		return []volume.VolumeInfo{{Name: "ghost-volume"}}, boom
	})
	swapCompletionSeam(t, &listCompletionImages, func(context.Context) ([]image.Info, error) {
		return []image.Info{{Reference: "ghost-1mjusbm3wikhb0:opencode-latest"}}, boom
	})
	swapCompletionSeam(t, &listCompletionProjectTargets, func(context.Context) ([]pruning.Candidate, error) {
		return []pruning.Candidate{{Slug: "ghost-1mjusbm3wikhb0"}}, boom
	})

	tests := [][]string{
		{"sandbox", "inspect", ""},
		{"volume", "inspect", ""},
		{"image", "inspect", ""},
		{"prune", "--purge="},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			candidates, directive := runCompletion(t, args...)
			assertCompletions(t, candidates)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}
}

func TestCompletionMockProjectTargetsUseRuntimeListing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	volumeName := homeVolumeNameFor(purgeTestSlug)
	mock := &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{homeVol(volumeName)},
	}
	msbtest.WithMsbMock(t, mock)

	candidates, directive := runCompletion(t, "prune", "--purge=")
	assertCompletions(t, candidates, purgeTestSlug, purgeTestSlug+"-"+purgeTestAgent)
	if directive != cobra.ShellCompDirectiveNoFileComp {
		t.Errorf("directive = %v, want NoFileComp", directive)
	}
}

func TestCompletionRealProjectTargetsUseReadOnlyCatalog(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	originalGet := msb.Get
	msb.Get = msb.RealClient
	t.Cleanup(func() { msb.Get = originalGet })
	enumerationCalled := false
	swapCompletionSeam(
		t,
		&enumerateCompletionCandidatesReadOnly,
		func(_ context.Context, age time.Duration) ([]pruning.Candidate, error) {
			enumerationCalled = true
			if age != 0 {
				t.Errorf("age = %v, want 0", age)
			}
			return []pruning.Candidate{{
				Slug: purgeTestSlug,
				Keys: []state.Key{{Slug: purgeTestSlug, Agent: purgeTestAgent}},
			}}, nil
		},
	)

	ui := termiotest.NewTestMock(t)
	candidates, directive, err := runCompletionWithUI(t, &ui, "prune", "--purge=")
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	assertCompletions(t, candidates, purgeTestSlug, purgeTestSlug+"-"+purgeTestAgent)
	if directive != cobra.ShellCompDirectiveNoFileComp {
		t.Errorf("directive = %v, want NoFileComp", directive)
	}
	if !enumerationCalled {
		t.Error("read-only project-target enumeration was not called")
	}
}

func TestCompletionRealProjectTargetsErrorDropsCandidates(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	originalGet := msb.Get
	msb.Get = msb.RealClient
	t.Cleanup(func() { msb.Get = originalGet })
	swapCompletionSeam(
		t,
		&enumerateCompletionCandidatesReadOnly,
		func(context.Context, time.Duration) ([]pruning.Candidate, error) {
			return []pruning.Candidate{{Slug: purgeTestSlug}}, errors.New("catalog failed")
		},
	)

	ui := termiotest.NewTestMock(t)
	candidates, directive, err := runCompletionWithUI(t, &ui, "prune", "--purge=")
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	assertCompletions(t, candidates)
	if directive != cobra.ShellCompDirectiveNoFileComp {
		t.Errorf("directive = %v, want NoFileComp", directive)
	}
}

func TestCompletionProjectTargetsPropagatesReadOnlyError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	originalGet := msb.Get
	msb.Get = msb.RealClient
	t.Cleanup(func() { msb.Get = originalGet })
	sentinel := errors.New("catalog failed")
	swapCompletionSeam(
		t,
		&enumerateCompletionCandidatesReadOnly,
		func(context.Context, time.Duration) ([]pruning.Candidate, error) {
			return nil, sentinel
		},
	)

	_, err := completionProjectTargets(context.Background())
	if !errors.Is(err, sentinel) {
		t.Fatalf("completionProjectTargets() error = %v, want wrapped %v", err, sentinel)
	}
}

func TestCompletionWithMissingCatalogWritesNoLibraryFiles(t *testing.T) {
	base := t.TempDir()
	privateHome := filepath.Join(base, "data", "msb")
	dummyLibrary := filepath.Join(base, "libmicrosandbox_go_ffi.so")
	if err := os.WriteFile(dummyLibrary, []byte("not a real library"), 0o700); err != nil {
		t.Fatalf("write dummy library: %v", err)
	}
	t.Setenv("MSB_HOME", privateHome)
	t.Setenv("MICROSANDBOX_FFI_PATH", dummyLibrary)
	configpathstest.WithMockConfigPathsMSBHomeFromEnv(t)
	originalGet := msb.Get
	msb.Get = msb.RealClient
	t.Cleanup(func() { msb.Get = originalGet })

	for _, args := range [][]string{
		{"sandbox", "inspect", ""},
		{"volume", "inspect", ""},
		{"image", "inspect", ""},
		{"prune", "--purge="},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			candidates, directive, err := runCompletionWithUI(t, &ui, args...)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			assertCompletions(t, candidates)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}
	if _, err := os.Stat(privateHome); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("completion created private home %s (stat error = %v), want no library files", privateHome, err)
	}
}

func TestCompletionImageRefsUseOnlyPrivateHomeCache(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	privateHome := configpaths.MSBHome()
	hostHome, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	defaultHome := filepath.Join(hostHome, ".microsandbox")
	privateRef := purgeTestSlug + ":" + purgeTestAgent + "-latest"
	defaultRef := "otherproj-1mjusbm3wikhb0:opencode-latest"
	seedImageCatalog(t, privateHome, []string{privateRef})
	seedImageCatalog(t, defaultHome, []string{defaultRef})
	t.Setenv("MSB_HOME", defaultHome)
	originalGet := msb.Get
	msb.Get = msb.RealClient
	t.Cleanup(func() { msb.Get = originalGet })

	for _, args := range [][]string{
		{"image", "inspect", ""},
		{"image", "remove", ""},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			candidates, directive, err := runCompletionWithUI(t, &ui, args...)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			assertCompletions(t, candidates, privateRef)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}
}

func TestCompletionWithMissingCatalogCreatesNoCatalogFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	privateHome := configpaths.MSBHome()
	originalGet := msb.Get
	msb.Get = msb.RealClient
	t.Cleanup(func() { msb.Get = originalGet })

	for _, args := range [][]string{
		{"sandbox", "inspect", ""},
		{"volume", "inspect", ""},
		{"prune", "--purge="},
		{"image", "inspect", ""},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			candidates, directive, err := runCompletionWithUI(t, &ui, args...)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			assertCompletions(t, candidates)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}
	for _, relative := range []string{
		"db/msb.db",
		"db/msb.db-wal",
		"db/msb.db-shm",
		"db/msb.db.migration.lock",
	} {
		if _, err := os.Stat(filepath.Join(privateHome, relative)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("completion created %s (stat error = %v), want not-exist", relative, err)
		}
	}
}

func TestCompletionRealReadOnlyListsSeededCatalogWithoutCachedLibrary(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	privateHome := configpaths.MSBHome()
	if _, err := os.Stat(filepath.Join(privateHome, "lib")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cached library directory stat error = %v, want not-exist", err)
	}
	seedReadOnlyCatalog(t, privateHome)
	originalGet := msb.Get
	msb.Get = msb.RealClient
	t.Cleanup(func() { msb.Get = originalGet })

	projectName := "agents-sandbox-vm-" + purgeTestSlug
	taskName := naming.TaskSandboxName(purgeTestSlug, purgeTestAgent, 1729000000000000000)
	volumeName := homeVolumeNameFor(purgeTestSlug)
	imageRef := purgeTestSlug + ":" + purgeTestAgent + "-latest"
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{"sandbox inspect includes tasks", []string{"sandbox", "inspect", ""}, []string{projectName, taskName}},
		{"sandbox compact excludes tasks", []string{"sandbox", "compact", ""}, []string{projectName}},
		{"volume inspect reads catalog", []string{"volume", "inspect", ""}, []string{volumeName}},
		{"image inspect reads catalog", []string{"image", "inspect", ""}, []string{imageRef}},
		{
			"project targets read catalog",
			[]string{"prune", "--purge="},
			[]string{purgeTestSlug, purgeTestSlug + "-" + purgeTestAgent},
		},
	}
	dbDir := filepath.Join(privateHome, "db")
	before := catalogFileNames(t, dbDir)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			candidates, directive, err := runCompletionWithUI(t, &ui, test.args...)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			assertCompletions(t, candidates, test.want...)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Errorf("directive = %v, want NoFileComp", directive)
			}
		})
	}
	if after := catalogFileNames(t, dbDir); !slices.Equal(before, after) {
		t.Errorf("catalog entries after completion = %v, want unchanged %v", after, before)
	}
}

func seedReadOnlyCatalog(t *testing.T, home string) {
	t.Helper()
	databasePath := filepath.Join(home, "db", "msb.db")
	if err := os.MkdirAll(filepath.Dir(databasePath), 0o700); err != nil {
		t.Fatalf("create catalog directory: %v", err)
	}
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatalf("open seeded catalog: %v", err)
	}
	defer func() { _ = db.Close() }()
	statements := []string{
		`CREATE TABLE sandbox (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL UNIQUE,
			config TEXT NOT NULL,
			status TEXT NOT NULL,
			created_at TEXT,
			updated_at TEXT
		)`,
		`CREATE TABLE sandbox_labels (
			sandbox_id INTEGER NOT NULL,
			key TEXT NOT NULL,
			value TEXT NOT NULL,
			PRIMARY KEY (sandbox_id, key)
		)`,
		`CREATE TABLE volume (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL UNIQUE,
			quota_mib INTEGER,
			capacity_bytes INTEGER,
			created_at TEXT,
			kind TEXT NOT NULL DEFAULT 'dir'
		)`,
		`CREATE TABLE image_ref (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			reference TEXT NOT NULL UNIQUE
		)`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("create catalog table: %v", err)
		}
	}
	projectName := "agents-sandbox-vm-" + purgeTestSlug
	taskName := naming.TaskSandboxName(purgeTestSlug, purgeTestAgent, 1729000000000000000)
	insertSandbox := func(name, status string, labels map[string]string) {
		result, err := db.Exec(
			`INSERT INTO sandbox (name, config, status, created_at, updated_at) VALUES (?, '{}', ?, ?, ?)`,
			name,
			status,
			"2026-12-01 00:00:00",
			"2026-12-01 00:00:00",
		)
		if err != nil {
			t.Fatalf("insert sandbox %q: %v", name, err)
		}
		id, err := result.LastInsertId()
		if err != nil {
			t.Fatalf("sandbox id: %v", err)
		}
		for key, value := range labels {
			if _, err := db.Exec(
				`INSERT INTO sandbox_labels (sandbox_id, key, value) VALUES (?, ?, ?)`,
				id,
				key,
				value,
			); err != nil {
				t.Fatalf("insert sandbox label: %v", err)
			}
		}
	}
	insertSandbox(projectName, "Running", map[string]string{
		naming.LabelType:  naming.SandboxTypeProject,
		naming.LabelSlug:  purgeTestSlug,
		naming.LabelAgent: purgeTestAgent,
	})
	insertSandbox(taskName, "Stopped", map[string]string{
		naming.LabelType:  naming.SandboxTypeTask,
		naming.LabelSlug:  purgeTestSlug,
		naming.LabelAgent: purgeTestAgent,
	})
	if _, err := db.Exec(
		`INSERT INTO volume (name, quota_mib, capacity_bytes, created_at, kind) VALUES (?, ?, ?, ?, ?)`,
		homeVolumeNameFor(purgeTestSlug),
		nil,
		nil,
		"2026-12-01 00:00:00",
		"dir",
	); err != nil {
		t.Fatalf("insert volume: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO image_ref (reference) VALUES (?)`,
		purgeTestSlug+":"+purgeTestAgent+"-latest",
	); err != nil {
		t.Fatalf("insert image ref: %v", err)
	}
}

func catalogFileNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read catalog directory: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return names
}

func seedImageCatalog(t *testing.T, home string, references []string) {
	t.Helper()
	databasePath := filepath.Join(home, "db", "msb.db")
	if err := os.MkdirAll(filepath.Dir(databasePath), 0o700); err != nil {
		t.Fatalf("create catalog directory: %v", err)
	}
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatalf("open seeded catalog: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(
		`CREATE TABLE image_ref (id INTEGER PRIMARY KEY AUTOINCREMENT, reference TEXT NOT NULL UNIQUE)`,
	); err != nil {
		t.Fatalf("create image_ref table: %v", err)
	}
	for _, ref := range references {
		if _, err := db.Exec(`INSERT INTO image_ref (reference) VALUES (?)`, ref); err != nil {
			t.Fatalf("insert image ref %q: %v", ref, err)
		}
	}
}

func swapCompletionSeam[T any](t *testing.T, seam *T, replacement T) {
	t.Helper()
	original := *seam
	*seam = replacement
	t.Cleanup(func() { *seam = original })
}
