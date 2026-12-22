package main

import (
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func commandOut(t *testing.T, args ...string) string {
	t.Helper()
	cmd, ui := setupCommandFixtures(t, args...)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute '%v': %v", strings.Join(args, " "), err)
	}
	return ui.StdOutBuffer.String()
}

func TestRootHelpListsAvailableCommands(t *testing.T) {
	out := commandOut(t, "--help")

	if !strings.Contains(out, "Available Commands:") {
		t.Fatalf("expected 'Available Commands:' section in root help output:\n%s", out)
	}
	for _, cmd := range []string{"build", "doctor", "kill", "list", "prune", "run", "shell", "stop", "version"} {
		if !strings.Contains(out, cmd) {
			t.Errorf("expected root help output to list %q command:\n%s", cmd, out)
		}
	}
}

func TestRootHelpListsGroupCommands(t *testing.T) {
	out := commandOut(t, "--help")

	for _, cmd := range []string{"config", "image", "sandbox", "volume"} {
		if !strings.Contains(out, cmd) {
			t.Errorf("expected root help output to list group command %q:\n%s", cmd, out)
		}
	}
}

func TestRootHelpDescribesImpliedRun(t *testing.T) {
	out := commandOut(t, "--help")

	if !strings.Contains(out, `When invoked without a subcommand, the "run" command is implied.`) {
		t.Errorf("expected root help to explain the implied run command:\n%s", out)
	}
}

func TestRootHelpListsGlobalFlags(t *testing.T) {
	out := commandOut(t, "--help")

	for _, flag := range []string{"--yes", "--quiet", "--log-level", "--dry-run"} {
		if !strings.Contains(out, flag) {
			t.Errorf("expected root help to list flag %q:\n%s", flag, out)
		}
	}
}

func TestEveryLeafCommandHelpRenders(t *testing.T) {
	for _, path := range [][]string{
		{"run"},
		{"shell"},
		{"stop"},
		{"kill"},
		{"doctor"},
		{"build"},
		{"list"},
		{"tree"},
		{"version"},
		{"prune"},
		{"config", "show"},
		{"config", "home"},
		{"image", "list"},
		{"image", "inspect"},
		{"image", "build"},
		{"volume", "list"},
		{"volume", "inspect"},
		{"volume", "migrate"},
		{"volume", "reset"},
		{"volume", "edit"},
		{"volume", "remove"},
		{"sandbox", "list"},
		{"sandbox", "inspect"},
		{"sandbox", "shell"},
		{"sandbox", "run"},
		{"sandbox", "stop"},
		{"sandbox", "kill"},
	} {
		t.Run(strings.Join(path, "_"), func(t *testing.T) {
			out := commandOut(t, append(path, "--help")...)
			leaf := path[len(path)-1]
			if !strings.Contains(out, leaf) {
				t.Errorf("expected help for %q to reference command name %q:\n%s", leaf, leaf, out)
			}
		})
	}
}

func TestGroupCommandHelpListsSubcommands(t *testing.T) {
	for _, tc := range []struct {
		path []string
		subs []string
	}{
		{path: []string{"config"}, subs: []string{"show", "home"}},
		{path: []string{"image"}, subs: []string{"list", "inspect", "build"}},
		{path: []string{"volume"}, subs: []string{"list", "inspect", "migrate", "reset", "edit", "remove"}},
		{path: []string{"sandbox"}, subs: []string{"list", "inspect", "shell", "run", "stop", "kill"}},
	} {
		t.Run(strings.Join(tc.path, "_"), func(t *testing.T) {
			out := commandOut(t, append(tc.path, "--help")...)
			for _, sub := range tc.subs {
				if !strings.Contains(out, sub) {
					t.Errorf("expected %q help to list subcommand %q:\n%s", strings.Join(tc.path, " "), sub, out)
				}
			}
		})
	}
}

func TestVolumeSubcommandsDoNotExposeRebuild(t *testing.T) {
	for _, sub := range []string{"migrate", "reset", "edit", "remove"} {
		t.Run(sub, func(t *testing.T) {
			out := commandOut(t, "volume", sub, "--help")
			if strings.Contains(out, "--rebuild") {
				t.Errorf("volume %s must not expose --rebuild:\n%s", sub, out)
			}
		})
	}
}

func TestHelpCommandShowsHelp(t *testing.T) {
	for _, args := range [][]string{
		{"help"},
		{"help", "run"},
		{"run", "-h"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			out := commandOut(t, args...)

			if len(out) == 0 {
				t.Errorf("%v: expected help output, got none", args)
			}
		})
	}
}

// TestBuildRunShellHelpListDockerFlag pins that the docker capabilities are
// advertised as --docker and --docker-compose on all four commands and that the
// removed --dind alias is absent.
func TestBuildRunShellHelpListDockerFlag(t *testing.T) {
	for _, path := range [][]string{{"build"}, {"build", "dockerfile"}, {"run"}, {"shell"}} {
		t.Run(strings.Join(path, "_"), func(t *testing.T) {
			out := commandOut(t, append(path, "--help")...)
			for _, want := range []string{"--docker", "--docker-compose"} {
				if !strings.Contains(out, want) {
					t.Errorf("expected %q help to list %s flag:\n%s", strings.Join(path, " "), want, out)
				}
			}
			if strings.Contains(out, "--dind") {
				t.Errorf("removed --dind flag must not appear in %q help:\n%s", strings.Join(path, " "), out)
			}
		})
	}
}

// TestVolumeRemoveHelpNamesUnifiedOwnershipGuard pins that `volume remove` help
// names every ownership kind the guard refuses: project state, adoption claims,
// and malformed claims.
func TestVolumeRemoveHelpNamesUnifiedOwnershipGuard(t *testing.T) {
	out := commandOut(t, "volume", "remove", "--help")
	for _, want := range []string{"project state", "adoption claim", "malformed"} {
		if !strings.Contains(out, want) {
			t.Errorf("volume remove help missing %q:\n%s", want, out)
		}
	}
}

// TestCommandFlagShorthands pins the single-letter shorthands that the tree and
// help surface advertise.
func TestCommandFlagShorthands(t *testing.T) {
	ui := &termiotest.Mock{}
	if got := buildBuildCmd(ui).Flags().Lookup(flagRebuild).Shorthand; got != "r" {
		t.Errorf("--%s shorthand = %q, want %q", flagRebuild, got, "r")
	}
	if got := buildImageRemoveCmd(ui).Flags().Lookup(flagForce).Shorthand; got != "f" {
		t.Errorf("image remove --%s shorthand = %q, want %q", flagForce, got, "f")
	}
	if got := buildVolumeRemoveCmd(ui).Flags().Lookup(flagForce).Shorthand; got != "f" {
		t.Errorf("volume remove --%s shorthand = %q, want %q", flagForce, got, "f")
	}
}
