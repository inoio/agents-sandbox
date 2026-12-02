package main

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/runoptions"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// resolveNestedVirt parses args on the named command (run or shell) with a real
// resolver and returns the resolved NestedVirt option.
func resolveNestedVirt(t *testing.T, commandName string, args ...string) bool {
	t.Helper()
	ui := &termiotest.Mock{}
	root := buildRootCmd(ui)
	command, _, err := root.Find([]string{commandName})
	if err != nil {
		t.Fatalf("Find %q: %v", commandName, err)
	}
	if err := command.ParseFlags(args); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	command.SetContext(context.WithValue(context.Background(), (*launcherConfigKey)(nil), mustResolver(t, command)))
	opts, err := runoptions.Build(resolverFromContext(command.Context()).Config(), command, ui)
	if err != nil {
		t.Fatalf("runoptions.Build: %v", err)
	}
	return opts.NestedVirt
}

func TestNestedVirtDefaultsOffForRunAndShell(t *testing.T) {
	for _, commandName := range []string{cmdRun, cmdShell} {
		t.Run(commandName, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			if resolveNestedVirt(t, commandName) {
				t.Fatal("NestedVirt = true, want off by default")
			}
		})
	}
}

func TestNestedVirtFlagEnables(t *testing.T) {
	for _, commandName := range []string{cmdRun, cmdShell} {
		t.Run(commandName, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			if !resolveNestedVirt(t, commandName, "--nested-virt") {
				t.Fatal("NestedVirt = false, want --nested-virt to enable")
			}
		})
	}
}

func TestNestedVirtEnvEnables(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NESTED_VIRT", "true")
	if !resolveNestedVirt(t, cmdRun) {
		t.Fatal("NestedVirt = false, want AGENTS_SANDBOX_NESTED_VIRT=true to enable")
	}
}

func TestNestedVirtConfigEnablesAndFlagOverrides(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{"nested-virt": true})
	if !resolveNestedVirt(t, cmdRun) {
		t.Fatal("NestedVirt = false, want the config file to enable")
	}
	if resolveNestedVirt(t, cmdRun, "--nested-virt=false") {
		t.Fatal("NestedVirt = true, want --nested-virt=false to override the config file")
	}
}
