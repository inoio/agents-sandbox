package main

import (
	"context"
	"testing"

	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/agent"
	config "github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/learnapply"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// minimalConfirmLogger implements only the confirmation and logging roles, not
// the full Prompter or UI.
type minimalConfirmLogger struct{}

func (minimalConfirmLogger) Confirm(string, bool) (bool, error) { return true, nil }
func (minimalConfirmLogger) Info(string)                        {}
func (minimalConfirmLogger) Infof(string, ...any)               {}
func (minimalConfirmLogger) Warn(string)                        {}
func (minimalConfirmLogger) Warnf(string, ...any)               {}
func (minimalConfirmLogger) Error(string, error)                {}
func (minimalConfirmLogger) Errorf(string, ...any)              {}
func (minimalConfirmLogger) Verbose(string)                     {}
func (minimalConfirmLogger) Verbosef(string, ...any)            {}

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
	_ loggerPrompterUI = struct {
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
	// interactiveUI must be exactly the HasTerminal/IsInteractive role: widening
	// it (e.g. to termio.UI) fails the first assignment and narrowing it fails
	// the second.
	_ interactiveUI = interface {
		HasTerminal() bool
		IsInteractive() bool
	}(nil)
	_ interface {
		HasTerminal() bool
		IsInteractive() bool
	} = interactiveUI(nil)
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
	assertAssignable[volumeRemoveUI](minimalConfirmLogger{})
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
	assertAssignable[func(loggerPrompterUI) *cobra.Command](buildConfigLearnCmd)
	assertAssignable[func(configHardenUI) *cobra.Command](buildConfigHardenCmd)
	assertAssignable[func(*cobra.Command, loggerPrompterUI) error](runConfigLearn)
	assertAssignable[func(loggerPrompterUI, *options.RunOptions, string, string) (learn.SetupReservation, error)](
		firstRunMenu,
	)
	assertAssignable[func(loggerPrompterUI, configpaths.ConfigPaths, string, string, *nodeAddition) firstrun.SeedOptions](
		seedOptions,
	)
	assertAssignable[func(importSummaryUI, firstrun.SummaryOffer) firstrun.SummaryAnswer](chooseImportSettings)
	assertAssignable[func(loggerPrompterUI, *options.RunOptions, options.Mode) learn.SetupReservation](
		offerFirstRunMenu,
	)
	assertAssignable[func(context.Context, learn.PromptUI, *options.RunOptions, options.Mode)](
		continueUnfinishedLearning,
	)
	assertAssignable[func(
		*cobra.Command, loggerPrompterUI, git.Identity, func() configpaths.ConfigPaths,
	) error](gateProjectConfig)
	assertAssignable[func(
		loggerPrompterUI, *options.RunOptions, state.Key, string, bool,
	) (learn.SetupReservation, error)](runSetupMenu)
	assertAssignable[func(
		loggerPrompterUI, firstrun.Facts, configpaths.ConfigPaths, string, options.RunOptions,
	) string](seedSetupFromHost)
	assertAssignable[func(*cobra.Command, interactiveUI, string) error](validateExplicitSetup)
	assertAssignable[func(
		context.Context, loggerPrompterUI, *options.RunOptions, options.Mode,
	) (context.Context, learn.SetupReservation)](offerRunLearning)
	assertAssignable[func(
		outputLoggerUI, agent.Agent, reprovision.ConfigSource, []byte, []string,
		[]config.SkippedSnippet, []reprovision.HostFile, []reprovision.MirrorFile, bool,
	)](printConfigAgent)
	assertAssignable[func(
		*cobra.Command, loggerPrompterUI, *viperconfig.Resolver, git.Identity, state.Key,
		state.LearnSession, string,
	) error](reviewLearnedSession)
	assertAssignable[func(
		termio.Logger, state.LearnSession, string,
	) (channel.Observation, error)](loadRecordedObservation)
	assertAssignable[func(termio.Logger, string, string)](reportLostObservation)
	assertAssignable[func(termio.Logger, learn.Summary)](printReview)
	assertAssignable[func(*cobra.Command, configHardenUI) error](runConfigHarden)
	assertAssignable[func(termio.Logger, []learnapply.ApplyResult)](printHardenSummary)
	assertAssignable[func(termio.Output, []learnapply.ApplyResult)](printHardenPreview)
	assertAssignable[func(
		sandbox.LifecycleUI,
		func(context.Context, configpaths.ConfigPaths, msb.Client, bool, bool, sandbox.LifecycleUI, string) error,
	) func(*cobra.Command, []string) error](projectVMControlRunE)
}
