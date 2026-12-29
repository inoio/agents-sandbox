package main

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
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
