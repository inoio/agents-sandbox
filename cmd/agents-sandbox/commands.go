package main

import (
	"context"
	"fmt"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/runoptions"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/prepare"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	msbruntime "github.com/inoio/agents-sandbox/internal/sandbox/runtime"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/upgrade"
	launcherconfig "github.com/inoio/agents-sandbox/internal/viperconfig"
	"github.com/inoio/agents-sandbox/internal/workspaceguard"
)

// launcherConfigKey is the context key type for storing the built
// viperconfig.Resolver between PersistentPreRunE and command RunE.
type launcherConfigKey struct{}

// resolverFromContext returns the viperconfig.Resolver stored on the context,
// or nil if absent.
func resolverFromContext(ctx context.Context) *launcherconfig.Resolver {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value((*launcherConfigKey)(nil)).(*launcherconfig.Resolver)
	return r
}

// configSlugFromContext returns the resolver's effective per-slug config slug, or
// "" when no resolver is present.
func configSlugFromContext(ctx context.Context) string {
	if r := resolverFromContext(ctx); r != nil {
		return r.Config().ConfigSlug
	}
	return ""
}

// defaultAgentName is the fallback agent used when --agent is not provided.
const defaultAgentName = agent.DefaultAgentName

// effectiveConfigSlug returns the slug whose per-slug user config directory the
// launcher should read at the CLI boundary. It is the repo slug — shared by
// every clone of a remote — except for a bare root whose config only lives under
// its path-derived legacy slug, which is never renamed. The fallback is
// read-only, so a dry run stays side-effect-free.
func effectiveConfigSlug(identity git.Identity) string {
	return reprovision.EffectiveConfigSlug(identity.RepoSlug, identity.LegacyRepoSlugs)
}

// resolveAgent validates a resolved agent name (from flag, env, or config)
// against the registered agents, returning the matching agent and rejecting
// unknown names.
func resolveAgent(name string) (agent.Agent, error) {
	if !slices.Contains(agent.Names(), name) {
		return nil, agent.SelectionError(name)
	}
	a, _ := agent.Lookup(name)
	return a, nil
}

// bindAgentFlag registers the shared --agent flag on the given command.
func bindAgentFlag(cmd *cobra.Command) {
	cmd.Flags().String(flagAgent, defaultAgentName, "Coding agent profile to run")
}

// resolveAgentFlag resolves the agent a command acts on, as run does: an
// explicit --agent, else the launcher config's agent (the agent key or
// AGENTS_SANDBOX_AGENT), else the flag's default. It rejects unknown names.
func resolveAgentFlag(cmd *cobra.Command) (agent.Agent, error) {
	name, _ := cmd.Flags().GetString(flagAgent)
	// The resolver binds --agent, so it already ranks an explicit flag over the
	// config and the environment, and an unset one as the last resort.
	if r := resolverFromContext(cmd.Context()); r != nil {
		name = r.Agent()
	}
	// An empty agent (an `agent: ""` config entry) means the default, as for run.
	if name == "" {
		name = defaultAgentName
	}
	return resolveAgent(name)
}

// resolveLifecycleAgentName resolves the target of stop/kill: a live profile
// name or a removed profile name whose legacy VM may still exist, without
// resolving a profile.
func resolveLifecycleAgentName(cmd *cobra.Command) (string, error) {
	name, _ := cmd.Flags().GetString(flagAgent)
	if r := resolverFromContext(cmd.Context()); r != nil {
		name = r.Agent()
	}
	return agent.ResolveLifecycleName(name)
}

func buildMinimalRootFlagsCmd() *cobra.Command {
	rootFlagsCmd := &cobra.Command{
		Use:   naming.Prefix,
		Short: "Run a coding agent inside an ephemeral microsandbox VM",
		Long: "Run a coding agent inside an ephemeral microsandbox VM.\n\n" +
			"When invoked without a subcommand, the \"run\" command is implied.",
	}

	rootFlagsCmd.PersistentFlags().BoolP(pFlagYes, pFlagYes[:1], false, "Assume yes to all prompts")
	rootFlagsCmd.PersistentFlags().
		BoolP(pFlagQuiet, pFlagQuiet[:1], false, "Suppress stdout; on list commands print identifiers only")
	rootFlagsCmd.PersistentFlags().
		StringP(pFlagLogLevel, pFlagLogLevel[:1], "info", "Minimum log level to show (error, warning, info, verbose)")

	return rootFlagsCmd
}

type autoPruneOutToVerboseRedirect struct {
	termio.Reporter
}

func (v *autoPruneOutToVerboseRedirect) Out(msg string) {
	v.Verbose(msg)
}

func (v *autoPruneOutToVerboseRedirect) Outf(format string, args ...any) {
	v.Verbosef(format, args...)
}

func buildRootCmd(ui termio.UI) *cobra.Command {
	rootCmd := buildMinimalRootFlagsCmd()
	// Read the factory when the gate runs, not when the tree is built: the gate
	// installs its own working-copy factory with configpaths.Use, so a caller
	// that swaps the process factory after building (the bare-checkout CLI tests
	// opt into the real resolver) must still be honoured.
	projectPaths := func() configpaths.ConfigPaths { return configpaths.Get() }

	rootCmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		return runRootPreflight(cmd, args, ui, projectPaths)
	}
	extendRunCmd(ui, rootCmd)

	rootCmd.AddCommand(buildRunCmd(ui))
	rootCmd.AddCommand(buildTreeCmd(rootCmd, ui))
	rootCmd.AddCommand(buildVersionCmd(rootCmd, ui))
	rootCmd.AddCommand(buildUpgradeCmd(ui))
	rootCmd.AddCommand(buildDoctorCmd(ui))
	rootCmd.AddCommand(buildBuildCmd(ui))
	rootCmd.AddCommand(buildListCmd(ui))
	rootCmd.AddCommand(buildShellCmd(ui))
	rootCmd.AddCommand(buildConfigCmd(ui))
	rootCmd.AddCommand(buildImageCmd(ui))
	rootCmd.AddCommand(buildVolumeCmd(ui))
	rootCmd.AddCommand(buildSandboxCmd(ui))
	rootCmd.AddCommand(buildStopCmd(ui))
	rootCmd.AddCommand(buildKillCmd(ui))
	rootCmd.AddCommand(buildCopyCmd(ui))
	rootCmd.AddCommand(buildPruneCmd(ui))
	rootCmd.AddCommand(buildDFCmd(ui))
	rootCmd.AddCommand(buildStorageCmd(ui))
	rootCmd.AddCommand(buildStateCmd(ui))

	registerCompletionFunctions(rootCmd)

	rootCmd.SetOut(ui.StdOut())
	rootCmd.SetErr(ui.StdErr())

	return rootCmd
}

func runRootPreflight(
	cmd *cobra.Command,
	_ []string,
	ui termio.UI,
	projectPaths func() configpaths.ConfigPaths,
) error {
	if isCompletionCommand(cmd) {
		return nil
	}
	// Config stays on the repo slug: the per-slug user config dir is shared by
	// every clone of one origin, so it must not follow the checkout slug. A
	// bare root before its config migration is the one exception, resolved by
	// effectiveConfigSlug.
	identity, err := resolveIdentity(".")
	if err != nil {
		return fmt.Errorf("resolve project identity: %w", err)
	}
	if launchCommand(cmd) {
		if refuseErr := prepare.RefuseOutsideWorktree(identity); refuseErr != nil {
			return refuseErr
		}
	}
	if socketErr := refuseLongSocketPath(cmd); socketErr != nil {
		return socketErr
	}
	if gateErr := gateProjectConfig(cmd, ui, identity, projectPaths); gateErr != nil {
		return gateErr
	}
	r, err := launcherconfig.NewResolver(cmd, configpaths.Get(), effectiveConfigSlug(identity))
	if err != nil {
		return err
	}
	cmd.SetContext(context.WithValue(cmd.Context(), (*launcherConfigKey)(nil), r))
	if settingsErr := applyCLISettings(cmd, ui, r); settingsErr != nil {
		return settingsErr
	}
	if err := ensureWorkspaceBind(cmd, ui, identity, projectPaths(), r); err != nil {
		return err
	}
	if setupErr := validateExplicitSetup(cmd, ui, identity.CheckoutSlug); setupErr != nil {
		return setupErr
	}
	if !commandNeedsMSBRuntime(cmd) {
		return nil
	}
	// A dry-run preview is documented to make no network request and no
	// runtime download/install, so it must not provision the runtime. It still
	// points the SDK at the private home so its read-only inspection
	// (volumes, sandboxes) reports the objects a real run would use.
	if runoptions.ResolveMode(cmd).Previews() {
		return applyPreviewHome()
	}
	if err := prepareMSBRuntime(cmd.Context(), ui, version); err != nil {
		return err
	}
	if commandRefreshesImageCache(cmd) {
		runImageCacheRefresh(cmd.Context(), ui)
	}
	return nil
}

// commandBindsWorkspace reports whether cmd mounts the host workspace at
// /workspace: the implied root run, run, shell, and their sandbox aliases.
func commandBindsWorkspace(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	if !cmd.HasParent() {
		return true
	}
	switch cmd.Name() {
	case cmdRun, cmdShell:
		return true
	default:
		return false
	}
}

// assessWorkspaceBind is the preflight's assessment seam.
var assessWorkspaceBind = workspaceguard.Assess

// workspaceBindKey is the context key carrying the preflight's sensitive-bind
// assessment to the run/shell command so prepare can recheck the resolved bind
// root before creating a VM.
type workspaceBindKey struct{}

// workspaceBindFromContext returns the preflight's assessed bind root, or nil
// when the preflight did not assess this command or the command does not bind
// /workspace.
func workspaceBindFromContext(ctx context.Context) *options.AssessedWorkspaceBind {
	if ctx == nil {
		return nil
	}
	assessment, ok := ctx.Value(workspaceBindKey{}).(workspaceguard.Assessment)
	if !ok {
		return nil
	}
	return &options.AssessedWorkspaceBind{BindRoot: assessment.BindRoot}
}

// ensureWorkspaceBind applies the configured sensitive-bind policy before any
// run or shell side effect. Previews warn only and never prompt.
func ensureWorkspaceBind(
	cmd *cobra.Command,
	ui termio.UI,
	identity git.Identity,
	paths configpaths.ConfigPaths,
	r *launcherconfig.Resolver,
) error {
	if !commandBindsWorkspace(cmd) {
		return nil
	}
	mode := runoptions.ResolveMode(cmd)
	preview := mode.Previews()
	assessment := assessWorkspaceBind(identity, paths, os.Getenv)
	var remember workspaceguard.RememberFunc
	if !preview && !mode.SkipsVM() {
		remember = func(answer string) (string, error) {
			return workspaceguard.Remember(paths, effectiveConfigSlug(identity), identity.CheckoutSlug, answer)
		}
	}
	if err := workspaceguard.Ensure(
		assessment,
		workspaceguard.ParsePolicy(r.WorkspaceOnSensitiveBind()),
		preview,
		ui,
		remember,
	); err != nil {
		return err
	}
	cmd.SetContext(context.WithValue(cmd.Context(), workspaceBindKey{}, assessment))
	return nil
}

var prepareMSBRuntime = msbruntime.PrepareRuntime

var checkRuntimeSocketPath = msbruntime.CheckSocketPathLength

// refuseLongSocketPath fails a command that would create a sandbox when none can
// start, before it asks anything. Dry runs create no sandbox and stay usable, as
// do the other commands.
func refuseLongSocketPath(cmd *cobra.Command) error {
	if !commandNeedsMSBRuntime(cmd) || !commandRefreshesImageCache(cmd) || runoptions.ResolveMode(cmd).SkipsVM() {
		return nil
	}
	return checkRuntimeSocketPath()
}

// applyPreviewHome is the preview path's home redirection, a seam so a test can
// drive its error branch.
var applyPreviewHome = msbruntime.ApplyPreviewHome

// resolveIdentity derives the preflight's project identity. It is a var so the
// cmd tests can install a cwd-keyed memo; production uses git.ResolveIdentity.
var resolveIdentity = git.ResolveIdentity

// refreshImageCache is the preflight's runner-image-cache refresh, a seam so the
// cmd tests never reach the real marker, lock, or cache walk.
var refreshImageCache = image.EnsureCacheFresh

// runImageCacheRefresh refreshes the runner image cache for the microsandbox
// update after a successful runtime preparation. A refresh failure is a warning,
// never fatal: the command's own work can still proceed against the existing
// cache.
func runImageCacheRefresh(ctx context.Context, ui image.CacheRefreshUI) {
	if _, err := refreshImageCache(ctx, ui); err != nil {
		ui.Warnf("could not refresh the runner image cache for the microsandbox update: %v", err)
	}
}

// launchCommand reports whether cmd starts a run or shell session (the bare
// root command implies run), the commands an outside worktree refuses.
func launchCommand(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	switch cmd.Name() {
	case naming.Prefix, cmdRun, cmdShell:
		return true
	default:
		return false
	}
}

// commandRefreshesImageCache reports whether the command can create a sandbox,
// and so should refresh the launcher-owned runner image cache before running
// against microsandbox state a previous runtime may have written under an older
// manifest scheme. The root command carries the implied run, so it is a
// sandbox-creating command too. The `sandbox run`/`shell` and
// `volume migrate`/`reset`/`edit` subcommands carry the bare command names, so a
// Name switch covers them.
func commandRefreshesImageCache(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	if cmd.Name() == naming.Prefix {
		return true
	}
	switch cmd.Name() {
	case cmdRun, cmdShell, cmdMigrate, cmdReset, cmdEdit:
		return true
	default:
		return false
	}
}

// commandNeedsMSBRuntime reports whether the root preflight should provision the
// microsandbox runtime before the command body runs. Commands that only inspect
// launcher state must remain usable when the runtime is broken; that includes
// `state repair`, the recovery path for a corrupt launcher state file. `doctor` is
// included among those: it runs the runtime check itself, so an install failure
// is reported with its troubleshooting link alongside the KVM and Docker results
// instead of aborting the preflight with a raw error.
func commandNeedsMSBRuntime(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	// config learn inspects a home volume, so unlike its config siblings it needs
	// the microsandbox runtime.
	if cmd.Name() == cmdLearn {
		return true
	}
	for current := cmd; current != nil; current = current.Parent() {
		if current.Name() == cmdConfig || current.Name() == cmdCompletion || current.Name() == cmdState {
			return false
		}
	}
	switch cmd.Name() {
	case cmdVersion, cmdUpgrade, cmdTree, cmdHelp, cmdDockerfile, cmdDoctor:
		return false
	default:
		return true
	}
}

func buildTreeCmd(rootCmd *cobra.Command, ui termio.Logger) *cobra.Command {
	cmd := &cobra.Command{
		Use:   cmdTree,
		Args:  cobra.NoArgs,
		Short: "Print the full command tree",
		Run: func(_ *cobra.Command, _ []string) {
			printTree(rootCmd, ui)
		},
	}
	return cmd
}

func buildVersionCmd(rootCmd *cobra.Command, ui termio.Output) *cobra.Command {
	cmd := &cobra.Command{
		Use:   cmdVersion,
		Args:  cobra.NoArgs,
		Short: "Print version",
		Run: func(_ *cobra.Command, _ []string) {
			ui.Outf("%s %s\n", rootCmd.Name(), version)
		},
	}
	return cmd
}

func buildUpgradeCmd(ui termio.Logger) *cobra.Command {
	var channelFlag string
	cmd := &cobra.Command{
		Use:   cmdUpgrade,
		Args:  cobra.NoArgs,
		Short: "Check for and install the latest release",
		RunE: func(cmd *cobra.Command, _ []string) error {
			channel := upgrade.ChannelStable
			if r := resolverFromContext(cmd.Context()); r != nil {
				channel = r.UpgradeChannel()
			}
			if cmd.Flags().Changed(flagChannel) {
				parsed, err := upgrade.ParseChannel(channelFlag)
				if err != nil {
					return err
				}
				channel = parsed
			}
			return upgrade.Upgrade(cmd.Context(), ui, upgrade.UpgradeOptions{
				CurrentVersion:  version,
				Channel:         channel,
				AllowAnyVersion: upgradeAnyVersionEnabled(),
				// Only an explicit --channel may move a prerelease install to an
				// older stable release; a configured channel never downgrades.
				AllowChannelSwitch: cmd.Flags().Changed(flagChannel),
			})
		},
	}
	cmd.Flags().StringVar(&channelFlag, flagChannel, "", "release channel to upgrade from (stable or canary)")
	return cmd
}
