package vm

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

type minimalLifecycleUI struct {
	termio.Logger
	termio.SpinnerFactory
}

var (
	_ RemoveUI = struct {
		termio.Confirmer
		termio.Logger
	}{}
	_ LifecycleUI = minimalLifecycleUI{}
	_ SetUpUI     = struct {
		termio.Logger
		termio.Streams
	}{}
	_ = ProjectVMCreation{UI: minimalLifecycleUI{}}
)

// TestNarrowRoleSurfaces pins the vm package's narrowed roles: widening any
// surface back to termio.UI or termio.Prompter breaks compilation.
func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(context.Context, string, bool, RemoveUI) error](RemoveSandbox)
	assertAssignable[func(context.Context, msb.SandboxHandle, string, termio.Confirmer) error](removeTaskSandbox)
	assertAssignable[func(
		context.Context, configpaths.ConfigPaths, msb.Client, bool, bool, LifecycleUI, string,
	) error](StopProjectVM)
	assertAssignable[func(
		context.Context, configpaths.ConfigPaths, msb.Client, CopyDirection, string, string, string,
	) (CopyResult, error)](CopyProjectFile)
	assertAssignable[func(
		context.Context, state.Key, msb.Sandbox, agent.Resolved, options.RunOptions, options.Seams,
		*reprovision.ConfigFiles, SetUpUI, bool, VMBoot, string, string, ProvisionGuard,
	) (string, error)](SetUpSandbox)
	assertAssignable[func(
		context.Context, configpaths.ConfigPaths, msb.Client, bool, bool, LifecycleUI, string,
	) error](KillProjectVM)
	assertAssignable[func(
		context.Context, bool, bool, LifecycleUI, state.Key, string, string, msb.Client,
		func(msb.SandboxHandle, context.Context) error,
	) error](stopOrKillProjectVM)
	assertAssignable[func(
		context.Context, msb.Sandbox, []homeconfig.HookSpec, homeconfig.HookPhase, SetUpUI, bool,
	) bool](runHooksInPhase)
	assertAssignable[func(
		context.Context, msb.Sandbox, homeconfig.HookPhase, string, string, []string, string, string,
		termio.Logger,
	)](runDetachedHook)
	assertAssignable[func(
		context.Context, msb.Sandbox, homeconfig.HookPhase, hookLaunch, bool, SetUpUI,
	) bool](runBlockingHook)
	assertAssignable[func(
		context.Context, msb.Sandbox, homeconfig.HookPhase, hookLaunch, SetUpUI,
	) bool](runBlockingHookInteractive)
	assertAssignable[func([]homeconfig.HookSpec, termio.Logger)](warnDockerHooksWithoutEngine)
}
