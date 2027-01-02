package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/agent"
	config "github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/runoptions"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/learnapply"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

func buildConfigCmd(ui termio.UI) *cobra.Command {
	cmd := &cobra.Command{
		Use:     cmdConfig,
		Aliases: cmdConfigAliases,
		Short:   "Inspect agent and home configuration",
	}

	cmd.AddCommand(buildConfigAgentCmd(ui))

	cmd.AddCommand(buildConfigProvisionCmd(ui))

	cmd.AddCommand(buildConfigPathsCmd(ui))

	cmd.AddCommand(buildConfigLearnCmd(ui))

	cmd.AddCommand(buildConfigHardenCmd(ui))

	cmd.AddCommand(&cobra.Command{
		Use:   cmdHome,
		Args:  cobra.NoArgs,
		Short: "List home-file mappings from the config home: key",
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, _ := agent.Lookup("")
			r := resolverFromContext(cmd.Context())
			layers, has := r.Home()
			if !has {
				ui.Out("No home configuration found.")
				return nil
			}
			pairs, err := homeconfig.DescribeLayers(
				layers,
				"/home/dev",
				reservedHomeConfigTargets(a, "/home/dev"),
			)
			if err != nil {
				return err
			}
			if len(pairs) == 0 {
				ui.Out("No home mappings.")
				return nil
			}
			for _, p := range pairs {
				ui.Outf("%s  <-  %s", p[0], p[1])
			}
			return nil
		},
	})

	return cmd
}

type configHardenUI interface {
	termio.Logger
	termio.Prompter
	termio.Output
}

// buildConfigPathsCmd returns the config paths subcommand: it prints the
// launcher-config layers in precedence order and names the resolved repo slug.
// The per-slug user config dir is keyed by the repo slug, so every clone of one
// origin shares it; the hint explains where repo-wide settings belong.
func buildConfigPathsCmd(ui terminalOutputLoggerUI) *cobra.Command {
	return &cobra.Command{
		Use:   cmdPaths,
		Args:  cobra.NoArgs,
		Short: "Print the config layers in precedence order",
		RunE: func(_ *cobra.Command, _ []string) error {
			identity, err := git.ResolveIdentity(".")
			if err != nil {
				return err
			}
			layers := viperconfig.ConfigLayers(configpaths.Get(), effectiveConfigSlug(identity))
			// The layer block goes through Outf, which the quiet printer
			// suppresses; the hint goes through Infof so it survives --quiet.
			if !ui.Quiet() {
				printConfigLayers(ui, layers, identity.RepoSlug)
			}
			ui.Infof("%s", configPathsHint(layers))
			return nil
		},
	}
}

// projectConfigDisplayPath is the committed project config the hint names.
const projectConfigDisplayPath = ".agents-sandbox/config.yaml"

// configPathsHint returns the launcher-config guidance sentence: where repo-wide
// and machine-specific settings belong, plus the group sentence when any
// supplied layer is a project-group config layer.
func configPathsHint(layers []viperconfig.ConfigLayer) string {
	hint := fmt.Sprintf(
		"Repo-wide settings belong in the committed project config (%s) so every clone shares them; "+
			"machine-specific settings belong in the generic user config (%s).",
		projectConfigDisplayPath,
		configpaths.Get().UserConfigDir(),
	)
	hasGroups := slices.ContainsFunc(layers, func(layer viperconfig.ConfigLayer) bool {
		return layer.Name == viperconfig.LayerNameGroupConfig
	})
	if hasGroups {
		hint += " Directory-group settings belong in that group's .agents-sandbox/config.yaml."
	}
	return hint
}

// printConfigLayers writes the supplied launcher-config layers lowest precedence
// first, naming the resolved dir of each file layer and flagging the missing
// ones. It labels repoSlug separately from the per-slug layer dir, so a bare
// root's pre-migration layer dir is not misread as the repo slug.
func printConfigLayers(ui termio.Output, layers []viperconfig.ConfigLayer, repoSlug string) {
	ui.Outf("config layers (lowest to highest precedence):")
	for _, layer := range layers {
		if layer.Path == "" {
			ui.Outf("  %s%s", layer.Name, envLayerGlob(layer.Name))
			continue
		}
		missing := ""
		if !layer.Present {
			missing = "  (missing)"
		}
		ui.Outf("  %s  %s%s", layer.Name, layer.Path, missing)
	}
	ui.Outf("repo slug:  %s", repoSlug)
}

// envLayerGlob returns the variable-name glob shown as the second column of an
// env layer, or "" for the flags layer.
func envLayerGlob(name string) string {
	switch name {
	case viperconfig.LayerNameEnv:
		return "  AGENTS_SANDBOX_*"
	default:
		return ""
	}
}

// reservedHomeConfigTargets returns the home-relative VM paths the agent
// reserves for its merged config, or nil for an agent without a ConfigMerger.
func reservedHomeConfigTargets(a agent.Agent, home string) []string {
	cm, ok := agent.AsConfigMerger(a)
	if !ok {
		return nil
	}
	rel, err := filepath.Rel(home, cm.VMConfigPath(home))
	if err != nil {
		return nil
	}
	return []string{rel}
}

// buildConfigAgentCmd returns the config agent subcommand, which prints the
// agent's merged snippet config, the host drop-in files, and the verbatim
// mirror files that provisioning would copy into the VM.
func buildConfigAgentCmd(ui outputLoggerUI) *cobra.Command {
	cmd := &cobra.Command{
		Use:   cmdAgent,
		Args:  cobra.MaximumNArgs(1),
		Short: "Show the merged agent config and the host files provisioned into the VM",
		RunE: func(c *cobra.Command, args []string) error {
			a, err := configAgentFor(c, args)
			if err != nil {
				return err
			}
			provision := provisionHostConfigEnabled(c)
			hostHome, _ := configpaths.Get().UserHomeDir()
			merged, sources, hostFiles, mirrorFiles, skipped, source, err := reprovision.Describe(
				a,
				configSlugFromContext(c.Context()),
				hostHome,
				reprovision.VMHomeDir,
				ui,
				provision,
			)
			if err != nil {
				return err
			}
			printConfigAgent(ui, a, source, merged, sources, skipped, hostFiles, mirrorFiles, provision)
			return nil
		},
	}
	cmd.Flags().String(flagAgent, defaultAgentName, "Coding agent profile")
	return cmd
}

// buildConfigProvisionCmd returns the config provision subcommand: it
// materializes the exact config the launcher would provision into a sandbox for
// the selected agent into a host directory. It is for host-side tooling that
// needs the provisioned config without a VM, such as seeding a host directory.
func buildConfigProvisionCmd(ui termio.Logger) *cobra.Command {
	cmd := &cobra.Command{
		Use:   cmdProvision,
		Args:  cobra.MaximumNArgs(1),
		Short: "Materialize the agent's provisioned config into a host directory",
		RunE: func(c *cobra.Command, args []string) error {
			a, err := configAgentFor(c, args)
			if err != nil {
				return err
			}
			target, _ := c.Flags().GetString(flagTarget)
			if target == "" {
				return fmt.Errorf("--%s is required: name the host directory to materialize into", flagTarget)
			}
			provision := provisionHostConfigEnabled(c)
			hostHome, _ := configpaths.Get().UserHomeDir()
			cf, err := reprovision.LoadConfigFilesForHost(
				agent.Resolve(a),
				configSlugFromContext(c.Context()),
				hostHome,
				reprovision.VMHomeDir,
				ui,
				provision,
			)
			if err != nil {
				return err
			}
			if err := reprovision.Materialize(cf, reprovision.VMHomeDir, target); err != nil {
				return err
			}
			ui.Infof("Provisioned config for agent %s into %s.", a.Name(), target)
			return nil
		},
	}
	cmd.Flags().String(flagAgent, defaultAgentName, "Coding agent profile")
	cmd.Flags().String(flagTarget, "", "Host directory to materialize the provisioned config into")
	return cmd
}

// configAgentFor resolves the agent for the config agent command, or errors if
// the resolved name is unknown.
func configAgentFor(c *cobra.Command, args []string) (agent.Agent, error) {
	name, err := resolveConfigAgentName(c, args)
	if err != nil {
		return nil, err
	}
	a, ok := agent.Lookup(name)
	if !ok {
		return nil, agent.SelectionError(name)
	}
	return a, nil
}

// provisionHostConfigEnabled reports whether host config provisioning is on.
// Without a resolver it reports false, matching the documented
// `provision-host-config: false` default.
func provisionHostConfigEnabled(c *cobra.Command) bool {
	if r := resolverFromContext(c.Context()); r != nil {
		return r.ProvisionHostConfig()
	}
	return false
}

// printConfigAgent renders the merged config, mirror files, and drop-in host
// files that provisioning would copy into the VM. Each user dir is labelled
// group or user from the parallel Source.UserDirKinds entry, defaulting to user
// when kinds are absent.
func printConfigAgent(
	ui outputLoggerUI,
	a agent.Agent,
	source reprovision.ConfigSource,
	merged []byte,
	sources []string,
	skipped []config.SkippedSnippet,
	hostFiles []reprovision.HostFile,
	mirrorFiles []reprovision.MirrorFile,
	provision bool,
) {
	for _, s := range skipped {
		ui.Errorf("skipping agent config snippet %s: %v", s.Path, s.Err)
	}
	userDirs, projectDir := reprovision.SourceDirs(source)
	sourceKind := "primary"
	if source.Fallback != "" {
		sourceKind = fmt.Sprintf("legacy fallback %q", source.Fallback)
	}
	ui.Outf("agent: %s", a.Name())
	ui.Outf("config dirs (%s):", sourceKind)
	for i, dir := range userDirs {
		ui.Outf("  %s: %s", configDirLabel(source.UserDirKinds, i), describeConfigDir(dir))
	}
	ui.Outf("  project: %s", describeConfigDir(projectDir))
	if len(sources) == 0 {
		if len(skipped) > 0 {
			ui.Out(
				"No snippet file could be merged; every matching snippet failed to read or parse (see the errors above).",
			)
		} else {
			ui.Out("No snippet files found; no snippets are merged into the agent's main config.")
		}
	} else {
		ui.Out("merged files:")
		for _, src := range sources {
			ui.Outf("  %s", src)
		}
		ui.Out("merged agent config:")
		for line := range strings.SplitSeq(string(merged), "\n") {
			ui.Outf("  %s", line)
		}
	}
	if len(mirrorFiles) > 0 {
		ui.Out("mirror files:")
		for _, mf := range mirrorFiles {
			ui.Outf("  %s  ->  %s", mf.HostPath, mf.VMPath)
		}
	}
	ui.Outf("host files (drop-in, provision-host-config=%v):", provision)
	for _, hf := range hostFiles {
		status := "not merged"
		switch {
		case hf.Skipped:
			status = "skipped"
		case hf.Merged:
			status = "merged"
		}
		ui.Outf("  %-9s %s  ->  %s", status, hf.HostPath, hf.VMPath)
	}
}

// configDirLabel returns the provenance label for a user dir, defaulting to
// user when the parallel kinds list is absent or short.
func configDirLabel(kinds []configpaths.ScopeKind, index int) string {
	if index < len(kinds) && kinds[index] == configpaths.ScopeGroup {
		return "group"
	}
	return "user"
}

// resolveConfigAgentName resolves the agent name for the config agent command:
// --agent flag, then the positional arg, then the resolver, then the default.
// An explicit --agent that conflicts with a positional arg is ambiguous.
func resolveConfigAgentName(c *cobra.Command, args []string) (string, error) {
	name := defaultAgentName
	flagName, _ := c.Flags().GetString(flagAgent)
	if c.Flags().Changed(flagAgent) {
		if len(args) > 0 && args[0] != flagName {
			return "", fmt.Errorf("ambiguous agent: --agent %q conflicts with positional %q", flagName, args[0])
		}
		return flagName, nil
	}
	if len(args) > 0 {
		return args[0], nil
	}
	if r := resolverFromContext(c.Context()); r != nil {
		if rn := r.Agent(); rn != "" {
			return rn, nil
		}
	}
	return name, nil
}

// describeConfigDir quotes dir and marks it "(missing)" when it does not exist,
// so a fresh install shows where launcher config would go.
func describeConfigDir(dir string) string {
	if reprovision.IsDir(dir) {
		return fmt.Sprintf("%q", dir)
	}
	return fmt.Sprintf("%q (missing)", dir)
}

// Learn-mode seams: the config learn command reads launcher state, resolves the
// home volume, and runs the same analysis the live after-run does. They are
// package variables so a test drives the command without a live VM.
var (
	learnReadSession    = learn.ReadSession
	learnClearSession   = learn.ClearReviewedSession
	learnHomeVolume     = readback.VolumePath
	learnDeleteArtefact = channel.Delete
	learnAnalyse        = learn.Analyse
)

// buildConfigLearnCmd returns the config learn subcommand: it replays the last
// recorded learning session for this checkout and agent, when the owning process
// is gone.
func buildConfigLearnCmd(ui loggerPrompterUI) *cobra.Command {
	cmd := &cobra.Command{
		Use:   cmdLearn,
		Args:  cobra.NoArgs,
		Short: "Review what the last learning session needed",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runConfigLearn(cmd, ui)
		},
	}
	cmd.Flags().String(flagAgent, defaultAgentName, "Coding agent profile to review")
	return cmd
}

func runConfigLearn(cmd *cobra.Command, ui loggerPrompterUI) error {
	r := resolverFromContext(cmd.Context())
	identity, err := git.ResolveIdentity(".")
	if err != nil {
		return err
	}
	agentName, err := configLearnAgent(cmd, identity.CheckoutSlug)
	if err != nil {
		return err
	}
	key := state.Key{Slug: identity.CheckoutSlug, Agent: agentName}

	// Owning the session before reading it, and for the whole review, keeps a
	// learning run from changing the record under the review or recording a
	// session this review would then clear.
	release, err := learn.ClaimSession(key)
	if errors.Is(err, learn.ErrSessionOwned) {
		ui.Infof(
			"The %s learning session is still running in another launcher; its after-run reviews it when it ends.",
			agentName,
		)
		return nil
	}
	if err != nil {
		return err
	}
	defer release()
	record, ok, err := learnReadSession(key)
	if err != nil {
		return err
	}
	if !ok {
		ui.Infof("No learning session to review for %s.", agentName)
		return nil
	}

	homeState, err := state.ReadState(key)
	if err != nil {
		return fmt.Errorf("read state for %s/%s: %w", key.Slug, key.Agent, err)
	}
	if !learn.SessionIsCurrent(homeState, record) {
		ui.Infof(
			"The learning session's home volume is unresolved; the session is kept. %s",
			learn.HomeResolutionHint(agentName),
		)
		return nil
	}
	// A review applies nothing without a terminal, so it keeps the record and
	// its capture for a later interactive run instead of analysing an
	// interactive proposal into a no-op and consuming it unsaved.
	if !ui.IsInteractive() {
		ui.Infof(
			"The terminal is not interactive, so this review saves nothing; the session is kept. "+
				"Review it in an interactive terminal with:\n  %s",
			learn.ReviewCommand(agentName),
		)
		return nil
	}

	return reviewLearnedSession(cmd, ui, r, identity, key, record, agentName)
}

// reviewLearnedSession replays the recorded session against its home volume,
// prints the review, and consumes the record and its capture so a second run
// does not re-prompt.
func reviewLearnedSession(
	cmd *cobra.Command,
	ui loggerPrompterUI,
	r *viperconfig.Resolver,
	identity git.Identity,
	key state.Key,
	record state.LearnSession,
	agentName string,
) error {
	home, err := learnHomeVolume(cmd.Context(), record.HomeVolume)
	if msb.IsVolumeNotFound(err) {
		ui.Infof("The learning session's home volume %q was not found; the session is kept. %s",
			record.HomeVolume, learn.HomeResolutionHint(agentName))
		return nil
	}
	if err != nil {
		return err
	}
	// Volume resolution can repair or replace the home independently of the
	// learning owner lock. Check again after the runtime lookup before replay.
	homeState, err := state.ReadState(key)
	if err != nil {
		return fmt.Errorf("read state for %s/%s: %w", key.Slug, key.Agent, err)
	}
	if !learn.SessionIsCurrent(homeState, record) {
		return errors.New("the learning session's home volume changed while opening it; retry after resolving the home")
	}

	observation, err := loadRecordedObservation(ui, record, agentName)
	if err != nil {
		return err
	}
	learn.PrintProxyDiagnostics(ui, observation)

	//exhaustruct:ignore // the zero policy resolves to the default (public) profile
	current := network.Policy{}
	strictTransfer, provisionHostConfig := false, false
	if r != nil {
		provisionHostConfig = r.ProvisionHostConfig()
		current = r.Config().NetworkFor(agentName).Effective()
		strictTransfer = r.Config().Experimental.StrictConfigTransfer
	}

	//exhaustruct:ignore // ReadBack is filled by the analysis from the home volume
	analysis := learn.Analysis{
		Key:          key,
		Slug:         identity.RepoSlug,
		CheckoutSlug: identity.CheckoutSlug,
		Agent:        agentName,
		Paths:        configpaths.Get(),
		Home:         home,
		Baseline:     learn.ManifestFromState(record.Baseline),
		Observation:  observation,
		Current:      current,

		StrictTransfer: strictTransfer,

		ProvisionHostConfig: provisionHostConfig,
	}
	summary, err := learnAnalyse(cmd.Context(), analysis, ui, options.ModeRun, nil)
	if err != nil {
		return err
	}
	printReview(ui, summary)
	// A finding whose write failed is retryable against the recorded session, so
	// keep the record and its capture for the next review instead of consuming
	// the only copy of the observation.
	if learn.ApplyFailed(summary.Results) {
		ui.Warnf(
			"A finding could not be applied; keeping the learning session and its capture so the review can be retried.",
		)
		return nil
	}
	// The replay is the after-run for a dead process: consume the record and its
	// capture, so a second run does not re-prompt.
	cleared, clearErr := learnClearSession(key, record)
	if clearErr != nil {
		ui.Warnf("config learn: clearing the session record failed: %v", clearErr)
	}
	if cleared && record.ArtefactPath != "" {
		if delErr := learnDeleteArtefact(record.ArtefactPath); delErr != nil {
			ui.Warnf("config learn: deleting the capture failed: %v", delErr)
		}
	}
	return nil
}

func configLearnAgent(cmd *cobra.Command, checkoutSlug string) (string, error) {
	if cmd.Flags().Changed(flagAgent) {
		profile, err := resolveAgentFlag(cmd)
		if err != nil {
			return "", err
		}
		return profile.Name(), nil
	}

	var pending []string
	for _, name := range agent.Names() {
		_, exists, err := learnReadSession(state.Key{Slug: checkoutSlug, Agent: name})
		if err != nil {
			return "", fmt.Errorf("read learning session for %s: %w", name, err)
		}
		if exists {
			pending = append(pending, name)
		}
	}
	switch len(pending) {
	case 0:
		if name := resolverFromContext(cmd.Context()).Agent(); name != "" {
			return name, nil
		}
		return defaultAgentName, nil
	case 1:
		return pending[0], nil
	default:
		return "", fmt.Errorf(
			"learning sessions are pending for %s; use --agent to choose one", strings.Join(pending, ", "))
	}
}

// loadRecordedObservation loads the session's saved network observation. A
// session whose launcher ended before saving it has none, and one whose saved
// capture has since been swept has none left: both are said, with the run that
// learns the network again, and the review covers the home only. A capture that
// exists but cannot be read is reported.
func loadRecordedObservation(
	ui termio.Logger,
	record state.LearnSession,
	agentName string,
) (channel.Observation, error) {
	if record.ArtefactPath != "" {
		observation, err := channel.Load(record.ArtefactPath)
		if err == nil {
			return observation, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return channel.Observation{}, err
		}
		reportLostObservation(ui, "The session's saved capture is gone", agentName)
		//exhaustruct:ignore // a session with no saved capture has an empty observation
		return channel.Observation{}, nil
	}
	reportLostObservation(
		ui,
		"The session's network observation was not saved: its launcher ended before the after-run",
		agentName,
	)
	//exhaustruct:ignore // a session with no saved artefact has an empty observation
	return channel.Observation{}, nil
}

// reportLostObservation says the session's network observation is unavailable
// and that the review covers the agent's home only.
func reportLostObservation(ui termio.Logger, reason, agentName string) {
	ui.Infof("%s. Reviewing only the changes in the agent's home. To learn the network again, run:\n  %s",
		reason, learn.RelearnCommand(agentName))
}

// printReview prints what the review left for the user, or that it found
// nothing, so an empty review is not silent.
func printReview(ui termio.Logger, summary learn.Summary) {
	learn.PrintReported(ui, summary.Results)
	learn.PrintUndetermined(ui, summary.Undetermined)
	if len(summary.Results) == 0 && len(summary.Undetermined) == 0 {
		ui.Infof("The learning session found nothing to review.")
	}
}

// buildConfigHardenCmd returns the config harden subcommand: it audits the
// effective configuration and applies the config-only proposals interactively.
// It needs no sandbox — it edits host files only — and is re-runnable.
func buildConfigHardenCmd(ui configHardenUI) *cobra.Command {
	cmd := &cobra.Command{
		Use:   cmdHarden,
		Args:  cobra.NoArgs,
		Short: "Audit the configuration and tighten the risky parts",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runConfigHarden(cmd, ui)
		},
	}
	cmd.Flags().BoolP(flagDryRun, flagDryRunShort, false, "Show what would change without writing")
	return cmd
}

// runConfigHarden audits the effective config: it derives the config-only
// findings at the effective slug's scopes and applies them through the same
// applier a learning session uses. It reads the project layer only when the
// trust gate left it in effect — the gate already reports an unapproved layer
// once and excludes it — so an unapproved project secret is never read or
// moved.
func runConfigHarden(cmd *cobra.Command, ui configHardenUI) error {
	identity, err := git.ResolveIdentity(".")
	if err != nil {
		return err
	}
	slug := configSlugFromContext(cmd.Context())
	if slug == "" {
		slug = effectiveConfigSlug(identity)
	}
	paths := configpaths.Get()
	scopes := configpaths.ConfigScopes(paths, slug)

	//exhaustruct:ignore // a config-only run carries no session or read-back
	facts := analyser.ConfigFacts{
		Paths:  paths,
		Slug:   slug,
		Config: resolverConfig(cmd),
		Scopes: scopes,
		Logger: ui,
	}
	findings := analyser.ConfigFindings(facts)
	// A clean configuration is quiet: the applier prints a notice even with no
	// findings, so it is not reached here.
	if len(findings) == 0 {
		return nil
	}

	//exhaustruct:ignore // SecretValue and SecretPlaceholder are set below; a config-only run accepts no --yes
	opts := learnapply.ApplyOptions{
		Paths:             paths,
		Slug:              slug,
		CheckoutSlug:      identity.CheckoutSlug,
		UI:                ui,
		Logger:            ui,
		Mode:              runoptions.ResolveMode(cmd),
		SetByFlag:         func(string) bool { return false },
		SecretValue:       hardenSecretValue(scopes, agentNameForHarden(cmd), ui),
		SecretPlaceholder: hardenSecretPlaceholder(scopes, ui),
	}
	results := learnapply.Apply(findings, opts)
	switch {
	case opts.Mode.Previews():
		// A dry run previews each finding's proposed change without writing; the
		// applier already reported that it made no change.
		printHardenPreview(ui, results)
	case ui.IsInteractive():
		printHardenSummary(ui, results)
	}
	return nil
}

// resolverConfig returns the effective launcher config, or nil when no resolver
// is present (a bare command); the finder then skips the policy and inline
// findings and audits the secret scopes alone.
func resolverConfig(cmd *cobra.Command) *viperconfig.Config {
	if r := resolverFromContext(cmd.Context()); r != nil {
		return r.Config()
	}
	return nil
}

// agentNameForHarden returns the agent whose config dirs the finder and the
// secret-value lookup scan, defaulting like config learn.
func agentNameForHarden(cmd *cobra.Command) string {
	if r := resolverFromContext(cmd.Context()); r != nil && r.Agent() != "" {
		return r.Agent()
	}
	return defaultAgentName
}

// hardenSecretValue resolves a proposed static secret's value in memory, from
// both places harden reads a secret it is about to re-write: the scopes'
// env.secret.yaml files (a scope secret that is re-scoped) and the agent config
// files under each scope's agent config dir (an inline config secret, C7). The
// value is returned to the writer and never logged, carried in a finding, or
// persisted anywhere else.
func hardenSecretValue(
	scopes []configpaths.ConfigScope,
	agentName string,
	ui termio.Logger,
) func(analyser.SecretWrite) (string, bool) {
	dirNames := agentConfigDirNames(agentName)
	return func(write analyser.SecretWrite) (string, bool) {
		if value, ok := secretValueFromSource(write.Source, write.EnvVar, ui); ok {
			return value, true
		}
		if value, ok := secretValueFromScopes(scopes, write.EnvVar, ui); ok {
			return value, true
		}
		return secretValueFromAgentConfigs(scopes, dirNames, write.EnvVar)
	}
}

// hardenSecretPlaceholder resolves the placeholder a rewritten secret keeps,
// following the same rule as hardenSecretValue so token and value stay one
// declaration's: a declaration at the finding's source is authoritative, its
// absent placeholder included (the env-var default applies), and only when the
// source declares nothing does the scope walk resolve one.
func hardenSecretPlaceholder(
	scopes []configpaths.ConfigScope,
	ui termio.Logger,
) func(analyser.SecretWrite) (string, bool) {
	return func(write analyser.SecretWrite) (string, bool) {
		if placeholder, declared := declaredPlaceholderFromSource(write.Source, write.EnvVar, ui); declared {
			return placeholder, placeholder != ""
		}
		return placeholderFromScopes(scopes, write.EnvVar, ui)
	}
}

// declaredPlaceholderFromSource returns the placeholder declared at a finding's
// source and whether that source declares env var at all. A source that is not a
// scope directory declares nothing: prompt text and guidance never name an inline
// credential's env var as a reference macro, so the site-controlled file is not
// parsed that way.
func declaredPlaceholderFromSource(source, envVar string, ui termio.Logger) (string, bool) {
	if source == "" {
		return "", false
	}
	if info, err := os.Stat(source); err != nil || !info.IsDir() {
		return "", false
	}
	declaration, declared := secretDeclarationAtSource(source, envVar, ui)
	return declaration.Placeholder, declared
}

// placeholderFromScopes returns the placeholder of the highest-precedence per-slug
// or project scope whose env.secret.yaml declares envVar with one, project first,
// with the same read guard as secretValueFromScopes. The generic user scope is
// excluded: harden rewrites only the per-slug or project scope, and a generic
// declaration's token would name a secret the rewrite does not write.
func placeholderFromScopes(scopes []configpaths.ConfigScope, envVar string, ui termio.Logger) (string, bool) {
	for _, kind := range []configpaths.ScopeKind{configpaths.ScopeProject, configpaths.ScopePerSlugUser} {
		for _, scope := range slices.Backward(scopes) {
			if scope.Kind != kind {
				continue
			}
			specs := envsecret.ParseSecretSpecYAML(scope.EnvSecretYAMLFile(), ui)
			if spec := specs[envVar]; spec.Placeholder != "" {
				return spec.Placeholder, true
			}
		}
	}
	return "", false
}

// secretValueFromSource resolves envVar from the exact location a finding came
// from: a scope directory's env.secret.yaml, or an agent config file's inline
// credential. Resolving from the source rather than by precedence keeps a move's
// value with its own entry when the same env var is declared in another scope. A
// declaration with an empty value resolves as an empty value: the empty value is
// valid and passed through unchanged, so it is never filled in from elsewhere.
func secretValueFromSource(source, envVar string, ui termio.Logger) (string, bool) {
	info, err := os.Stat(source)
	if err != nil {
		return "", false
	}
	if !info.IsDir() {
		return inlineCredentialValueInFile(source, envVar)
	}
	spec, declared := secretDeclarationAtSource(source, envVar, ui)
	if !declared {
		return "", false
	}
	return spec.Value, true
}

// secretDeclarationAtSource returns the spec a scope directory's env.secret.yaml
// declares for envVar and whether it declares the name, so a value and a
// placeholder resolve from one parse with the same presence rule.
func secretDeclarationAtSource(source, envVar string, ui termio.Logger) (envsecret.SecretSpec, bool) {
	specs := envsecret.ParseSecretSpecYAML(filepath.Join(source, configpaths.EnvSecretFileName+".yaml"), ui)
	spec, declared := specs[envVar]
	return spec, declared
}

// secretValueFromScopes returns the literal value of envVar from the highest-
// precedence scope whose env.secret.yaml declares it, preferring a non-empty
// value. It walks the scopes in reverse (project → per-slug → generic), matching
// the effective-config precedence, so a same-named lower-scope key does not
// supply the wrong value. Each file is read through envsecret, which routes the
// project scope through the project guard, so an unapproved project secret is
// never read.
func secretValueFromScopes(
	scopes []configpaths.ConfigScope,
	envVar string,
	ui termio.Logger,
) (string, bool) {
	for _, scope := range slices.Backward(scopes) {
		specs := envsecret.ParseSecretSpecYAML(scope.EnvSecretYAMLFile(), ui)
		// An absent env var yields the zero spec, whose value is empty.
		if spec := specs[envVar]; spec.Value != "" {
			return spec.Value, true
		}
	}
	return "", false
}

// secretValueFromAgentConfigs returns the literal value of envVar from the
// highest-precedence scope whose agent config dir declares it inline. It walks
// the scopes in reverse, matching the effective-config precedence. A login store
// or the dotenv is skipped, and the read goes through the project guard, so an
// unapproved project file is not read.
func secretValueFromAgentConfigs(
	scopes []configpaths.ConfigScope,
	dirNames []string,
	envVar string,
) (string, bool) {
	for _, scope := range slices.Backward(scopes) {
		for _, name := range dirNames {
			if value, ok := inlineCredentialValue(scope.AgentConfigDir(name), envVar); ok {
				return value, true
			}
		}
	}
	return "", false
}

// inlineCredentialValue returns envVar's inline value from the agent config
// files directly under dir.
func inlineCredentialValue(dir, envVar string) (string, bool) {
	entries, err := os.ReadDir(dir)
	// gomutants:disable-next-line BRANCH_IF reason="a failed ReadDir leaves entries nil, so the loop finds no file and the fall-through returns the same empty result"
	if err != nil {
		return "", false
	}
	for _, entry := range entries {
		// gomutants:disable-next-line BRANCH_IF reason="a directory reaching the file read fails to open, so the fall-through returns no value either"
		if entry.IsDir() {
			continue
		}
		if value, ok := inlineCredentialValueInFile(filepath.Join(dir, entry.Name()), envVar); ok {
			return value, true
		}
	}
	return "", false
}

// inlineCredentialValueInFile returns envVar's inline value from one agent
// config file, skipping a login store or the dotenv and reading through the
// project guard.
func inlineCredentialValueInFile(path, envVar string) (string, bool) {
	if readback.SkipsInlineCredentials(path) {
		return "", false
	}
	data, err := projectguard.ReadFile(path, configread.ReadFile)
	// gomutants:disable-next-line BRANCH_IF reason="a read failure leaves data nil, which decodes to no credentials through the same path, so the early return changes nothing"
	if err != nil {
		return "", false
	}
	for _, credential := range readback.InlineCredentialsIn(path, data) {
		if credential.EnvVar == envVar && credential.Value != "" {
			return credential.Value, true
		}
	}
	return "", false
}

// agentConfigDirNames returns the agent's config dir names, or nil for an agent
// without a resolved name; the finder and the value lookup then scan no dirs.
// A registered profile's dir names are validated at registration, so the error
// is unreachable here (see allAgentConfigDirNames); the names are dropped on it
// the same way a nil name is.
func agentConfigDirNames(agentName string) []string {
	profile, ok := agent.Lookup(agentName)
	if !ok {
		return nil
	}
	dirNames, _ := agent.ConfigDirNames(profile)
	return dirNames
}

// printHardenSummary reports a one-line outcome summary — how many findings
// were applied, declined, reported, or skipped — and a line for each finding
// that was not applied, so an interactive run shows what it wrote and why a
// finding stayed.
func printHardenSummary(ui termio.Logger, results []learnapply.ApplyResult) {
	var applied, declined, skipped, notApplicable, failed int
	for _, result := range results {
		switch result.Outcome {
		case learnapply.OutcomeApplied:
			applied++
		case learnapply.OutcomeDeclined:
			declined++
		case learnapply.OutcomeSkipped:
			skipped++
		case learnapply.OutcomeFailed:
			failed++
		case learnapply.OutcomeNotApplicable:
			notApplicable++
		}
	}
	ui.Infof("config harden: %d findings: %d applied, %d declined, %d skipped, %d reported, %d failed.",
		len(results), applied, declined, skipped, notApplicable, failed)
	for _, result := range results {
		switch result.Outcome {
		case learnapply.OutcomeSkipped:
			ui.Infof("config harden: skipped %s: %s", findingNoun(result.Finding), result.Note)
		case learnapply.OutcomeNotApplicable:
			ui.Infof("config harden: reported %s: %s", findingNoun(result.Finding), result.Note)
		case learnapply.OutcomeFailed:
			ui.Warnf("config harden: %s failed: %s", findingNoun(result.Finding), result.Err)
		case learnapply.OutcomeApplied, learnapply.OutcomeDeclined:
		}
	}
}

// printHardenPreview renders each finding's proposed change under --dry-run: its
// evidence summary and every write's Text, which carries no secret value. The
// applier writes nothing and asks nothing, so this is what a preview shows.
func printHardenPreview(ui termio.Output, results []learnapply.ApplyResult) {
	for _, result := range results {
		ui.Outf("config harden: would change %s", findingNoun(result.Finding))
		for _, write := range result.Finding.Writes {
			if write.Text != "" {
				ui.Outf("  %s", write.Text)
			}
		}
	}
}

// findingNoun names a finding by its evidence summary, so the summary line says
// what was written without repeating the proposed change.
func findingNoun(finding analyser.Finding) string {
	if finding.Evidence.Summary != "" {
		return finding.Evidence.Summary
	}
	return string(finding.Kind)
}
