package prepare

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtimemigration"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

var (
	_ UI = struct {
		termio.Logger
		termio.Prompter
		termio.SpinnerFactory
		termio.Streams
	}{}
	_ promptUI = struct {
		termio.Logger
		termio.Prompter
	}{}
	_ opsUI = struct {
		termio.Logger
		termio.SpinnerFactory
	}{}
	_ homeUI = struct {
		termio.Logger
		termio.SpinnerFactory
		termio.Prompter
	}{}
)

func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(context.Context, options.RunOptions, bool, UI) (*Session, error)](PrepareSandbox)
	assertAssignable[func(
		context.Context, docker.Client, configpaths.ConfigPaths, sessionIdentity, versionDecision, options.RunOptions, opsUI,
	) (image.ImageInfo, error)](ensureImageStage)
	assertAssignable[func(
		context.Context, sessionIdentity, msb.Sandbox, sandbox.VMBoot, reconfigPlan, image.ImageInfo, options.RunOptions, sandbox.SetUpUI,
	) (string, uint64, error)](setupSandboxStage)
	assertAssignable[func(promptUI, agent.Agent, string, string) (bool, error)](promptUpgrade)
	assertAssignable[func(
		context.Context, sessionIdentity, image.ImageInfo, preparedHome, reconfigPlan, bool, options.RunOptions, opsUI,
	) (msb.Sandbox, sandbox.VMBoot, func() error, error)](ensureVMStageWithKeepAlive)
	assertAssignable[func(
		context.Context, docker.Client, sessionIdentity, options.RunOptions, promptUI,
	) (versionDecision, error)](resolveVersionStage)
	assertAssignable[func(
		context.Context, msb.Client, docker.Client, state.Key, image.ImageInfo, string, bool, options.RunOptions, homeUI,
	) (preparedHome, error)](ensureHomeStage)
	assertAssignable[func(
		context.Context, configpaths.ConfigPaths, sessionIdentity, image.ImageInfo, preparedHome, bool, options.RunOptions, homeUI,
	) (reconfigPlan, error)](planReconfigStage)
	assertAssignable[func(
		context.Context, sessionIdentity, image.ImageInfo, preparedHome, reconfigPlan, bool, options.RunOptions, opsUI,
	) (msb.Sandbox, sandbox.VMBoot, error)](ensureVMStage)
	assertAssignable[func(
		context.Context, msb.Client, docker.Client, state.Key, image.ImageInfo, bool, state.Fingerprints, homeUI,
		func(context.Context, msb.Client, runtimemigration.UI) error,
	) (*volume.Manager, string, state.HomeState, error)](prepareHomeVolume)
	assertAssignable[func(
		context.Context, *volume.Manager, state.Key, options.RunOptions, image.ImageInfo, string, state.HomeState,
		*reprovision.ConfigFiles, envsecret.EnvSecrets, liveProjectVM, volume.ImageChangePolicy, promptUI,
	) (reconfigDecision, error)](resolveReconfigDecision)
	assertAssignable[func(
		context.Context, liveProjectVM, state.Key, options.RunOptions, state.HomeState, configpaths.ConfigPaths, promptUI,
	) (string, bool, string)](detectAndOfferMemoryRaise)
	assertAssignable[func(
		context.Context, msb.Client, *volume.Manager, state.Key, string, image.ImageInfo, bool, reconfigDecision, opsUI,
	) (string, error)](applyReconfigHomeAction)
	assertAssignable[func(
		state.Key, options.RunOptions, state.HomeState, configpaths.ConfigPaths, promptUI,
	) options.RunOptions](detectAndOfferDiskRaise)
	assertAssignable[func(
		context.Context, docker.Client, state.Key, agent.Resolved, promptUI, options.RunOptions,
	) (string, bool, string, error)](resolveBuildVersion)
	assertAssignable[func(options.Seams) func(context.Context, msb.Client, runtimemigration.UI) error](
		runtimeHomeMigrationOffer,
	)
	assertAssignable[func(context.Context, msb.Client, runtimemigration.UI) error](offerRuntimeHomeMigration)
}
