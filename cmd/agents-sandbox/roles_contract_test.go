package main

import (
	"testing"

	"github.com/spf13/cobra"

	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

var (
	_ volumeRemoveUI = struct {
		termio.Confirmer
		termio.Logger
	}{}
	_ purgeUI = struct {
		termio.Confirmer
		termio.Output
		termio.Logger
	}{}
	_ buildUI = struct {
		termio.Logger
		termio.SpinnerFactory
		termio.Streams
	}{}
	_ dockerfileUI = struct {
		termio.Logger
		termio.Streams
	}{}
	_ pruneUI = struct {
		termio.TerminalState
		termio.Confirmer
		termio.Output
		termio.Logger
	}{}
	_ inspectUI = struct {
		termio.TerminalState
		termio.Output
	}{}
	_ configLearnUI = struct {
		termio.Logger
		termio.Prompter
	}{}
	_ configHardenUI = struct {
		termio.Logger
		termio.Prompter
		termio.Output
	}{}
	_ terminalOutputLoggerUI = struct {
		termio.TerminalState
		termio.Output
		termio.Logger
	}{}
	_ outputLoggerUI = struct {
		termio.Output
		termio.Logger
	}{}
)

// TestCommandBuildersUseNarrowRoles pins each command builder to the narrowest
// role set it uses: it fails to compile if a builder widens back to termio.UI.
func TestCommandBuildersUseNarrowRoles(_ *testing.T) {
	assertAssignable[func(*cobra.Command, termio.Logger) *cobra.Command](buildTreeCmd)
	assertAssignable[func(*cobra.Command, termio.Output) *cobra.Command](buildVersionCmd)
	assertAssignable[func(termio.Logger) *cobra.Command](buildUpgradeCmd)
	assertAssignable[func(termio.Logger) *cobra.Command](buildDoctorCmd)
	assertAssignable[func(termio.Logger) *cobra.Command](buildConfigProvisionCmd)
	assertAssignable[func(termio.Output) *cobra.Command](buildStateCmd)
	assertAssignable[func(termio.Output) *cobra.Command](buildStateRepairCmd)
	assertAssignable[func(termio.Confirmer) *cobra.Command](buildImageRemoveCmd)
	assertAssignable[func(volumeRemoveUI) *cobra.Command](buildVolumeRemoveCmd)
	assertAssignable[func(purgeUI) *cobra.Command](buildSandboxRemoveCmd)
	assertAssignable[func(termio.Confirmer, bool) error](confirmPrune)
	assertAssignable[func(buildUI) *cobra.Command](buildBuildCmd)
	assertAssignable[func(dockerfileUI) *cobra.Command](buildDockerfileCmd)
	assertAssignable[func(terminalOutputLoggerUI) *cobra.Command](buildCopyCmd)
	assertAssignable[func(terminalOutputLoggerUI) *cobra.Command](buildListCmd)
	assertAssignable[func(sandbox.LifecycleUI) *cobra.Command](buildStopCmd)
	assertAssignable[func(sandbox.LifecycleUI) *cobra.Command](buildKillCmd)
	assertAssignable[func(volume.EditUI, volumeOp) *cobra.Command](buildVolumeOpsCmd)
	assertAssignable[func(pruneUI) *cobra.Command](buildPruneCmd)
	assertAssignable[func(pruneUI) *cobra.Command](buildImagePruneCmd)
	assertAssignable[func(pruneUI) *cobra.Command](buildVolumePruneCmd)
	assertAssignable[func(pruneUI) *cobra.Command](buildSandboxPruneCmd)
	assertAssignable[func(terminalOutputLoggerUI) *cobra.Command](buildSandboxCompactCmd)
	assertAssignable[func(inspectUI) *cobra.Command](buildImageInspectCmd)
	assertAssignable[func(inspectUI) *cobra.Command](buildVolumeInspectCmd)
	assertAssignable[func(inspectUI) *cobra.Command](buildSandboxInspectCmd)
	assertAssignable[func(inspectUI) *cobra.Command](buildDFCmd)
	assertAssignable[func(pruneUI) *cobra.Command](buildStorageCmd)
	assertAssignable[func(terminalOutputLoggerUI) *cobra.Command](buildConfigPathsCmd)
	assertAssignable[func(outputLoggerUI) *cobra.Command](buildConfigAgentCmd)
	assertAssignable[func(configLearnUI) *cobra.Command](buildConfigLearnCmd)
	assertAssignable[func(configHardenUI) *cobra.Command](buildConfigHardenCmd)
}
