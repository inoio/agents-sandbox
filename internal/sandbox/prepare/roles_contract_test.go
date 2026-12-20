package prepare

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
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
}
