package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
	"github.com/inoio/agents-sandbox/internal/maintenance"
	"github.com/inoio/agents-sandbox/internal/runoptions"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/doctor"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/interceptconflict"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/lifecycle"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/pruning"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtimemigration"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/sandbox/session"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/upgrade"
	launcherconfig "github.com/inoio/agents-sandbox/internal/viperconfig"
)

const (
	minUsagePadding = 25
	flagSetup       = runoptions.FlagSetup
)

// setupStateKey carries the review target from validation to reservation.
type setupStateKey struct{}

// autoPrune is the startup-prune seam: a variable so a test can assert the run
// path invokes the prune without consuming the pruning package's process-wide
// once (which other run tests in this binary may already have used).
var autoPrune = pruning.AutoPrune

// showRuntimeNotice is the deferred legacy-runtime notice seam: a variable so a
// cmd test can assert the post-session call without reading root state.
var showRuntimeNotice = runtimemigration.ShowNotice

// pruneLearnArtefacts is the learn-artefact sweep seam: a variable so a test can
// assert the startup stage sweeps abandoned observation artefacts without
// touching the state dir.
var pruneLearnArtefacts = learn.PruneArtefacts

// loggerPrompterUI is the role set a flow needs when it logs and prompts.
type loggerPrompterUI interface {
	termio.Logger
	termio.Prompter
}

// interactiveUI is the role set a flow needs when it checks whether the
// terminal can answer prompts. HasTerminal tells a missing terminal apart from
// --yes, which clears IsInteractive but not the terminal.
type interactiveUI interface {
	HasTerminal() bool
	IsInteractive() bool
}

// firstRunMenu is the first-run setup seam: a variable so a test can drive the
// run path without a host config or a state dir. Production gathers the
// first-run facts, offers the menu, seeds the per-slug scope for the host-seed
// choice, and applies the outcome to opts (including the manual choice's
// provisioned host config, gated by the menu's warning). An explicit --learn
// (UC2) is left alone: the menu must not override the user's flag. It applies
// only to a full `run` attach (see offerFirstRunMenu).
var firstRunMenu = func(ui loggerPrompterUI, opts *options.RunOptions, slug, agentName string) (learn.SetupReservation, error) {
	// The gate off means no menu and no first-run work at all: return before
	// probing the host home or reading facts, so a disabled feature cannot
	// surface a setup warning.
	if !opts.LearnModeEnabled || opts.Learn {
		return learn.SetupReservation{}, nil
	}
	identity, err := resolveIdentity(".")
	if err != nil {
		return learn.SetupReservation{}, err
	}
	// An ordinary run must be able to resolve a pending session's home
	// without first starting a new setup or importing host config.
	key := state.Key{Slug: identity.CheckoutSlug, Agent: agentName}
	_, pending, err := learn.ReadSession(key)
	if err != nil || pending {
		return learn.SetupReservation{}, err
	}
	return runSetupMenu(ui, opts, key, slug, false)
}

func runSetupMenu(
	ui loggerPrompterUI,
	opts *options.RunOptions,
	key state.Key,
	slug string,
	rawProvisioning bool,
) (learn.SetupReservation, error) {
	paths := configpaths.Get()
	hostHome, err := paths.UserHomeDir()
	if err != nil {
		return learn.SetupReservation{}, fmt.Errorf("resolve the host home for the first-run menu: %w", err)
	}
	gates := firstrun.Gates{
		Learn:          opts.LearnModeEnabled || opts.Setup,
		StrictTransfer: opts.StrictConfigTransferEnabled,
	}
	facts, err := firstrun.BuildFacts(key.Agent, slug, hostHome, gates, paths)
	if err != nil {
		return learn.SetupReservation{}, err
	}
	if opts.Setup {
		facts.ReopenSetup(paths, hostHome, rawProvisioning)
	}
	outcome, offered := firstrun.Prompt(ui, facts)
	if !offered {
		if opts.Setup {
			return learn.SetupReservation{}, errors.New("setup ended without a choice")
		}
		return learn.SetupReservation{}, nil
	}
	if outcome.Learn && !learningRequiresHostCopyOff(ui, opts, slug, key.Agent) {
		return learn.SetupReservation{}, nil
	}
	// A "no" to the host config stands even if the menu cannot finish.
	outcome.ApplyRefusal(opts)
	identity, err := resolveIdentity(".")
	if err != nil {
		return learn.SetupReservation{}, err
	}
	if identity.CheckoutSlug != key.Slug || effectiveConfigSlug(identity) != slug {
		return learn.SetupReservation{}, errors.New(
			"the project identity changed while setup was open; run setup again",
		)
	}
	reservation, err := learn.ReserveSetup(key)
	if err != nil {
		return learn.SetupReservation{}, err
	}
	if outcome.Choice == firstrun.ChoiceLearnFromHost {
		seedSetupFromHost(ui, facts, paths, hostHome, *opts)
	}
	if err := outcome.Apply(opts, slug, key.Agent); err != nil {
		if !state.WriteInstalled(err) {
			reservation.Release()
			return learn.SetupReservation{}, err
		}
		ui.Warnf("first-run setup: using your choice for this run, but could not confirm its durability: %v", err)
	}
	return reservation, nil
}

func seedSetupFromHost(
	ui loggerPrompterUI,
	facts firstrun.Facts,
	paths configpaths.ConfigPaths,
	hostHome string,
	opts options.RunOptions,
) {
	node := newNodeAddition(paths)
	seeded, err := firstrun.SeedFromHost(facts, paths, hostHome, seedOptions(ui, paths, facts.Slug, facts.Agent, node))
	switch {
	case err != nil:
		ui.Warnf("first-run setup: seeding from your host config was incomplete: %v", err)
		if opts.Setup {
			ui.Warn("The learning session will start with the configuration in place after the import attempt.")
		} else if facts.StrictTransfer {
			ui.Warnf("To try the host import again, run: agents-sandbox run --agent %s --setup", facts.Agent)
		}
	case seeded.Secrets > 0:
		ui.Infof("first-run setup: seeded %d secret(s) from your host config", seeded.Secrets)
	}
	addNode(ui, node, seeded)
	for _, secret := range seeded.HeaderSecrets {
		ui.Infof("first-run setup: stored the token of %s as a secret for %s",
			strings.Join(secret.Path, "."), secret.Host)
	}
	reportLeftOutSettings(ui, facts.Agent, opts.Setup, seeded)
	if len(seeded.DroppedState) > 0 {
		ui.Infof("first-run setup: left out what %s recorded about its own use on your host: %s",
			facts.Agent, strings.Join(seeded.DroppedState, ", "))
	}
	for _, hook := range seeded.LeftOutHooks {
		ui.Infof("first-run setup: left out the %s hook `%s`: %s", hook.Event, hook.Shown, hook.Reason)
	}
	reportCodexHooks(ui, seeded.CodexHooks)
	for _, plugin := range seeded.LeftOutPlugins {
		ui.Infof("first-run setup: left out the plugin `%s`", plugin)
	}
	for _, name := range seeded.CreatedSecrets {
		ui.Infof("first-run setup: created the secret %s", name)
	}
	for _, warning := range seeded.ProjectReferenceWarnings {
		ui.Warnf("first-run setup: %s", termio.EscapeControl(warning))
	}
	if seeded.Secrets > 0 || len(seeded.CreatedSecrets) > 0 {
		launch := interceptconflict.Launch{Paths: paths, Slug: facts.Slug, Agent: facts.Agent, Policy: opts.Network}
		if warning := launch.SavedSecretWarning(); warning != "" {
			ui.Warnf("first-run setup: %s", warning)
		}
	}
	if seeded.InstructionFiles != 0 {
		ui.Infof(
			"first-run setup: copied %d instruction file(s) into %s",
			seeded.InstructionFiles,
			seeded.InstructionDir,
		)
	}
	for _, kept := range seeded.KeptInstructions {
		ui.Infof("first-run setup: kept your managed %s instead of the host copy", termio.EscapeControl(kept))
	}
	for _, path := range seeded.SymlinkedInstructions {
		ui.Infof("first-run setup: agents-sandbox did not copy the host instruction file or skill to %s because its "+
			"managed destination path goes through a symlink", termio.EscapeControl(path))
	}
	for _, skill := range seeded.DeclinedSkills {
		ui.Infof("first-run setup: left out the skill `%s`; it stays on your host", termio.EscapeControl(skill))
	}
	for _, file := range seeded.UnreviewedInstructions {
		ui.Infof("first-run setup: %s declares %s in its frontmatter; it was copied unchanged and not reviewed",
			termio.EscapeControl(file.Path), strings.Join(file.Keys, ", "))
	}
}

// reportLeftOutSettings names what of the host config the user left out.
func reportLeftOutSettings(ui termio.Logger, agentName string, setup bool, seeded firstrun.SeedResult) {
	for _, setting := range seeded.LeftOutSettings {
		ui.Infof("first-run setup: left out %s of your host config; it is not part of the import", setting)
	}
	for _, provider := range seeded.PlainTextProviders {
		ui.Infof("first-run setup: %s", transfer.ProviderNameNote(provider))
	}
	if seeded.PlainTextLeftOutHint != "" {
		ui.Infof("first-run setup: %s", seeded.PlainTextLeftOutHint)
	}
	if seeded.ImportDeclined {
		ui.Infof("first-run setup: imported nothing of your %s config; it stays on your host", agentName)
		if !setup {
			ui.Infof("first-run setup: to import it later, run: agents-sandbox run --agent %s --setup", agentName)
		}
	}
}

func reportCodexHooks(ui termio.Logger, hooks firstrun.HookImport) {
	for _, problem := range hooks.Problems {
		ui.Warnf("first-run setup: %s", termio.EscapeControl(problem))
	}
	if hooks.Imported > 0 {
		ui.Infof("first-run setup: imported %d codex hook(s). When codex shows \"Hooks need review\", choose "+
			"\"Trust all and continue\", or review them with /hooks. Until then they do not run.", hooks.Imported)
	}
	if hooks.Declined {
		ui.Info("first-run setup: no codex hooks were imported; they stay in your host config. " +
			"Hooks of an earlier import still run in the sandbox: delete ~/.codex/hooks.json there or reset the " +
			"home volume.")
	}
}

// seedOptions loads the user path tier the first-run seed applies and, on an
// interactive terminal, its questions. A tier entry that authorizes nothing is reported by scope.
func seedOptions(
	ui loggerPrompterUI, paths configpaths.ConfigPaths, slug, agentName string, node *nodeAddition,
) firstrun.SeedOptions {
	tier := learnpatterns.Load(paths, slug, agentName)
	for _, diagnostic := range tier.Diagnostics {
		ui.Warnf("first-run setup: %s in the %s config: %s", diagnostic.Key, diagnostic.Scope, diagnostic.Reason)
	}
	options := firstrun.SeedOptions{
		Patterns:           tier.Patterns,
		ChooseSettings:     nil,
		SelectHooks:        nil,
		SelectCommands:     nil,
		ImportNodeHooks:    nil,
		ImportNodeSettings: nil,
		CreateSecrets:      nil,
		SelectPlugin:       nil,
		ImportSkill:        nil,
		LookupEnv:          nil,
		OnLockWait:         func() { ui.Info(secretbinding.LockWaitNotice(slug)) },
	}
	if ui.IsInteractive() {
		options.ChooseSettings = func(offer firstrun.SummaryOffer) firstrun.SummaryAnswer {
			return chooseImportSettings(ui, offer)
		}
		options.ImportNodeHooks = func(hooks []transfer.Hook) bool {
			return node.offer(ui, hooks)
		}
		options.ImportNodeSettings = func(settings []string) bool {
			return node.offerSettings(ui, settings)
		}
		options.SelectHooks = func(offer firstrun.HookOffer) ([]transfer.Hook, bool) {
			return selectRunnableHooks(ui, offer)
		}
		options.SelectCommands = func(offer firstrun.CommandOffer) ([]transfer.Command, bool) {
			return selectRunnableCommands(ui, offer)
		}
		options.SelectPlugin = func(offer firstrun.PluginOffer) firstrun.PluginDecision {
			return choosePlugin(ui, offer)
		}
		options.ImportSkill = func(offer firstrun.SkillOffer) bool {
			return importSkill(ui, offer)
		}
		options.CreateSecrets = func(offer firstrun.SecretOffer) bool {
			return createReferencedSecrets(ui, offer)
		}
	}
	return options
}

// importSkill asks whether to copy a skill that holds more than Markdown. It
// names every file, so consent covers the files shown and nothing else, and
// quotes the names, so that no two look the same.
func importSkill(ui termio.Confirmer, offer firstrun.SkillOffer) bool {
	lines := []string{fmt.Sprintf("Copy the skill %q from your host? It holds more than Markdown:", offer.Name)}
	for _, file := range offer.Files {
		lines = append(lines, "  "+strconv.Quote(file))
	}
	lines = append(lines, "The agent can run its scripts in the sandbox; agents-sandbox has not reviewed them. "+
		"No leaves the skill on your host.")
	accepted, err := ui.Confirm(strings.Join(lines, "\n"), false)
	return err == nil && accepted
}

// choosePlugin asks about one plugin of a host file: whether to import it
// unchanged, or, when it cannot be imported, whether to go on without it.
func choosePlugin(ui termio.Confirmer, offer firstrun.PluginOffer) firstrun.PluginDecision {
	const lost = "a check it performs, such as before a tool call, is then missing there"
	plugin := offer.Plugin
	var lines []string
	question := fmt.Sprintf("`%s`: import the plugin `%s`? opencode2 then downloads it and runs it in the sandbox; "+
		"agents-sandbox has not reviewed it.", offer.HostPath, plugin.Shown)
	answerNo := "No leaves it out of the sandbox: " + lost + ". It stays in your host config."
	if plugin.Kind != transfer.PluginImportable {
		reason, hint := pluginRefusal(offer)
		question = fmt.Sprintf("`%s`: the plugin `%s` cannot be imported: %s.", offer.HostPath, plugin.Shown, reason)
		lines = append(lines, hint)
		answerNo = "Import the rest without it? It stays in your host config; " + lost + "."
	}
	if plugin.Notifier {
		lines = append(
			lines,
			"It is a desktop notification plugin. You likely do not need it: agents-sandbox can alert "+
				"you itself when a session needs input, finishes or fails. Turn that on with `--notify desktop` or the "+
				"`notify` setting.",
		)
	}
	lines = append([]string{question}, append(lines, answerNo)...)
	accepted, err := ui.Confirm(strings.Join(lines, "\n"), false)
	switch {
	case err != nil:
		// gomutants:disable-next-line RETURN_ZERO reason="PluginStop is the zero PluginDecision"
		return firstrun.PluginStop
	case plugin.Kind != transfer.PluginImportable && !accepted:
		// gomutants:disable-next-line RETURN_ZERO reason="PluginStop is the zero PluginDecision"
		return firstrun.PluginStop
	case plugin.Kind == transfer.PluginImportable && accepted:
		return firstrun.PluginImport
	default:
		return firstrun.PluginLeaveOut
	}
}

// pluginRefusal says why a plugin cannot be imported and how to use it anyway.
func pluginRefusal(offer firstrun.PluginOffer) (string, string) {
	byHand := fmt.Sprintf("To use it, add it to `%s` yourself after the import; "+
		"learn mode then refuses to save changes to that file",
		filepath.Join(offer.ScopeDir, filepath.Base(offer.HostPath)))
	switch offer.Plugin.Kind {
	case transfer.PluginLocalPath:
		return "it is a local path, and only the config is imported, not the plugin's file",
			fmt.Sprintf("To use it, copy the plugin file or directory into `%s/` on your host; that directory is "+
				"copied into the sandbox, where opencode2 loads it.", filepath.Join(offer.ScopeDir, "plugins"))
	case transfer.PluginWithOptions:
		return "it carries options, which are not imported", byHand + "."
	case transfer.PluginImportable, transfer.PluginOtherSource:
		fallthrough
	default:
		return "only a package name or an exact version such as `name@1.2.3` is imported, " +
				"and none that is very long or looks like a secret",
			byHand + "; a plain package name needs `" + offer.Plugin.List + ".**` in `learn.safe-key-patterns`."
	}
}

// codexAgent is the agent whose hooks have their own review.
const codexAgent = "codex"

// failureBlocksCall is hookTexts.failedCheck for a hook that blocks on failure,
// which only codex's review admits.
const failureBlocksCall = "codex blocks the tool call."

// The answers to the hook question, and to the one that decides about a script
// the screen is unsure of.
const (
	importAllHooks    = "a"
	chooseHooks       = "c"
	importNoHooks     = "n"
	copyUnsureScript  = "y"
	leaveUnsureScript = "n"
	showUnsureLine    = "s"
)

// selectRunnableHooks asks which of the hooks that can run in the sandbox to
// import. It names every hook, so consent covers the commands shown and nothing
// else. Where none can run, it asks whether to import the file without them.
const (
	importAllCommands = "a"
	chooseCommands    = "c"
	importNoCommands  = "n"
)

// selectRunnableCommands asks which local MCP server commands that can run in
// the sandbox to import. It names every command, so consent covers the commands
// shown and nothing else.
func selectRunnableCommands(ui termio.Prompter, offer firstrun.CommandOffer) ([]transfer.Command, bool) {
	lines := []string{commandSources(offer)}
	if len(offer.Blocked) > 0 {
		lines = append(lines, "These cannot run in the sandbox and are left out:")
		for _, command := range offer.Blocked {
			lines = append(lines, "  "+commandLine(command)+" ("+command.Reason+")")
		}
	}
	if len(offer.Runnable) == 0 {
		lines = append(lines, "Import the rest of the file without them? They stay in your host config.")
		accepted, err := ui.Confirm(strings.Join(lines, "\n"), false)
		return nil, err == nil && accepted
	}
	lines = append(lines, "These can run there:")
	var needs []hookcheck.Needs
	for _, command := range offer.Runnable {
		lines = append(lines, runnableCommandLines(offer, command)...)
		if need, found := offer.Needs[command]; found {
			needs = append(needs, need)
		}
	}
	lines = append(lines, needHints(needs)...)
	if slices.ContainsFunc(offer.Runnable, func(command transfer.Command) bool { return command.Disabled }) {
		lines = append(lines, "An imported command marked as switched off stays off in the config, but another "+
			"config layer, such as a project config in the checkout, can switch it on.")
	}
	lines = append(lines, fmt.Sprintf("Import these commands? The agent runs them in the sandbox without asking; "+
		"%s starts an imported server and connects to it when the server connects. They see only the sandbox's "+
		"environment, not your host's variables.", offer.Agent))
	answer, err := ui.Select(strings.Join(lines, "\n"), []termio.Choice{
		{Key: importAllCommands, Label: "Import all", Description: "every command that can run there"},
		{Key: chooseCommands, Label: "Choose", Description: "decide command by command"},
		{Key: importNoCommands, Label: "Import none", Description: "leave them on your host; the checks they " +
			"perform are then missing in the sandbox"},
	}, importNoCommands)
	if err != nil {
		return nil, false
	}
	var chosen []transfer.Command
	switch answer {
	case importAllCommands:
		chosen = offer.Runnable
	case chooseCommands:
		chosen = chooseEachCommand(ui, offer)
	}
	return chosen, len(chosen) > 0
}

func commandSources(offer firstrun.CommandOffer) string {
	if len(offer.MoreHostPaths) == 0 {
		return fmt.Sprintf("%s holds commands for %s.", offer.HostPath, offer.Agent)
	}
	paths := append([]string{offer.HostPath}, offer.MoreHostPaths...)
	return fmt.Sprintf("%s hold commands for %s.", strings.Join(paths, " and "), offer.Agent)
}

func chooseEachCommand(ui termio.Confirmer, offer firstrun.CommandOffer) []transfer.Command {
	var chosen []transfer.Command
	for _, command := range offer.Runnable {
		lines := append([]string{"Import this command?"}, runnableCommandLines(offer, command)...)
		accepted, err := ui.Confirm(strings.Join(lines, "\n"), false)
		if err != nil {
			return nil
		}
		if accepted {
			chosen = append(chosen, command)
		}
	}
	return chosen
}

func commandLine(command transfer.Command) string {
	line := command.Slot + ": " + command.Shown
	if command.Disabled {
		line += " (imported switched off)"
	}
	return line
}

func runnableCommandLines(offer firstrun.CommandOffer, command transfer.Command) []string {
	lines := []string{"  " + commandLine(command)}
	if command.NeedsNode {
		lines = append(lines, "    "+nodeCommandNeedLine(command))
	}
	if need, found := offer.Needs[command]; found {
		lines = append(lines, commandNeedLines(need)...)
	}
	return lines
}

func nodeCommandNeedLine(command transfer.Command) string {
	const base = "needs node, which the default sandbox image lacks"
	switch command.Program {
	case "npx":
		return base + "; an npm package installs there when the server connects"
	case "npm":
		return base + "; its package scripts run there when the server connects"
	default:
		return base + "; the command runs there when the server connects"
	}
}

func commandNeedLines(need hookcheck.Needs) []string {
	var lines []string
	if len(need.Variables) > 0 {
		lines = append(lines, "    reads "+termio.EscapeControl(strings.Join(need.Variables, ", "))+
			", which the sandbox will not have")
	}
	if len(need.Programs) > 0 {
		lines = append(lines, "    calls "+termio.EscapeControl(strings.Join(need.Programs, ", "))+
			", which the default sandbox image lacks")
	}
	return lines
}

func selectRunnableHooks(ui termio.Prompter, offer firstrun.HookOffer) ([]transfer.Hook, bool) {
	texts := hookTextsOf(offer.Agent)
	lines := []string{hookSources(offer)}
	if len(offer.Blocked) > 0 {
		lines = append(lines, "These cannot run in the sandbox and are left out:")
		guards := false
		scriptKeptOut := false
		for _, hook := range offer.Blocked {
			lines = append(lines, "  "+hookLine(hook)+" ("+hook.Reason+")")
			guards = guards || hook.Event == "PreToolUse" || hook.Event == "PermissionRequest"
			scriptKeptOut = scriptKeptOut || strings.HasPrefix(hook.Reason, firstrun.ScriptSecretRefusal)
		}
		if guards {
			lines = append(lines, "A check before a tool call that you rely on is then not active in the sandbox.")
		}
		if scriptKeptOut {
			lines = append(lines, scriptSecretHint(""))
		}
	}
	if len(offer.Runnable) == 0 {
		lines = append(lines, "Import the rest of the file without them? They stay in your host config.")
		accepted, err := ui.Confirm(strings.Join(lines, "\n"), false)
		return nil, err == nil && accepted
	}
	lines = append(lines, "These can run there:")
	scripts := false
	var needs []hookcheck.Needs
	for _, hook := range offer.Runnable {
		lines = append(lines, runnableHookLines(offer, hook)...)
		scripts = scripts || hook.Script != ""
		if needed, found := offer.Needs[hook]; found {
			needs = append(needs, needed)
		}
	}
	lines = append(lines, needHints(needs)...)
	if scripts {
		lines = append(lines, "The scripts they call are copied from ~/"+texts.scriptsDir+"/. "+
			"Their content is not shown, and only common needs of shell scripts are checked: "+
			"no warning does not mean a script works there.")
	}
	if offer.TurnedOffOnHost {
		lines = append(lines, "Some hooks are turned off on your host; the import does not keep that.")
	}
	lines = append(lines, "Import these hooks? "+texts.consent)
	answer, err := ui.Select(strings.Join(lines, "\n"), []termio.Choice{
		{Key: importAllHooks, Label: "Import all", Description: "every hook that can run there"},
		{Key: chooseHooks, Label: "Choose", Description: "decide hook by hook"},
		{Key: importNoHooks, Label: "Import none", Description: "leave them on your host"},
	}, importNoHooks)
	if err != nil {
		return nil, false
	}
	chosen := []transfer.Hook(nil)
	switch answer {
	case importAllHooks:
		chosen = offer.Runnable
	case chooseHooks:
		chosen = chooseEachHook(ui, offer)
	}
	chosen = answersToUnsureScripts(ui, offer, chosen)
	return chosen, len(chosen) > 0
}

// scriptSecretHint says where a script's value goes instead of its line: it is
// an env.secret.yaml entry the script reads by name, and the sandbox holds only
// a placeholder for it, which the requests to the allowed hosts substitute, so
// a check that needs the value itself, to sign say, cannot use it. A variable
// that names none names $NAME.
func scriptSecretHint(variable string) string {
	name := "$NAME"
	if variable != "" {
		name = "$" + termio.EscapeControl(variable)
	}
	return "The value can go into .agents-sandbox/env.secret.yaml, and the script reads it by name, " +
		name + ": the sandbox then holds a placeholder for it, which the requests to the allowed " +
		"hosts substitute, so a check that needs the value itself, to sign say, does not work there."
}

// answersToUnsureScripts decides about each script of the chosen hooks that
// may hold a secret. A no answer, and a question that fails, decide like a no
// answer: every hook that calls the script stays out, its line named.
func answersToUnsureScripts(ui termio.Prompter, offer firstrun.HookOffer, chosen []transfer.Hook) []transfer.Hook {
	asked := map[string]bool{}
	for _, hook := range offer.Runnable {
		if !slices.Contains(chosen, hook) {
			continue
		}
		secret, unsure := offer.Unsure[hook]
		if !unsure || asked[hook.Script] {
			continue
		}
		copied := askAboutUnsureScript(ui, hook.Script, secret)
		asked[hook.Script] = true
		if copied {
			continue
		}
		for _, scriptHook := range chosen {
			if scriptHook.Script == hook.Script && offer.DeclinedUnsure != nil {
				offer.DeclinedUnsure[scriptHook] = true
			}
		}
		chosen = withoutScript(chosen, hook.Script)
	}
	return chosen
}

// askAboutUnsureScript asks whether to copy a script the screen is unsure of.
// It reports whether the answer copies it; a failed question copies nothing,
// and the line is shown only on request.
func askAboutUnsureScript(ui termio.Prompter, script string, secret firstrun.UnsureSecret) bool {
	question := fmt.Sprintf("`%s` from line %d may contain a secret. Copy it anyway? %s",
		termio.EscapeControl(script), secret.Line, scriptSecretHint(secret.Variable))
	shown := ""
	for {
		answer, err := ui.Select(question+shown, []termio.Choice{
			{Key: copyUnsureScript, Label: "Copy anyway", Description: "the sandbox runs the script despite the line"},
			{Key: leaveUnsureScript, Label: "Leave out", Description: "the hook and its script stay on your host"},
			{Key: showUnsureLine, Label: "Show the line", Description: "to decide about it, the line is printed"},
		}, leaveUnsureScript)
		if err != nil {
			return false
		}
		if answer == showUnsureLine {
			shown = "\n" + termio.EscapeControl(secret.Text)
			continue
		}
		return answer == copyUnsureScript
	}
}

// withoutScript keeps the hooks that call another script.
func withoutScript(hooks []transfer.Hook, script string) []transfer.Hook {
	return slices.DeleteFunc(slices.Clone(hooks), func(hook transfer.Hook) bool {
		return hook.Script == script
	})
}

func hookSources(offer firstrun.HookOffer) string {
	if len(offer.MoreHostPaths) == 0 {
		return fmt.Sprintf("`%s` defines hooks for %s.", offer.HostPath, offer.Agent)
	}
	paths := append([]string{offer.HostPath}, offer.MoreHostPaths...)
	return fmt.Sprintf("`%s` define hooks for %s.", strings.Join(paths, "` and `"), offer.Agent)
}

// hookTexts are the parts of the hook question that depend on the agent.
type hookTexts struct {
	scriptsDir string
	// consent says when an imported hook runs.
	consent string
	// failedCheck says what happens to a tool call whose check cannot do its work.
	failedCheck string
}

func hookTextsOf(agentName string) hookTexts {
	if agentName == codexAgent {
		return hookTexts{
			scriptsDir: hookcheck.Codex.ScriptsDir,
			consent: "codex asks you to review them when it first starts in the sandbox. " +
				"They do not run until you trust them there.",
			failedCheck: "the tool call still runs, unless the hook itself then denies the call or exits with code 2 " +
				"and a message on stderr.",
		}
	}
	return hookTexts{
		scriptsDir:  hookcheck.ClaudeCode.ScriptsDir,
		consent:     "The agent runs them in the sandbox without asking.",
		failedCheck: "the tool call still runs, unless the hook itself then exits with code 2 or denies the call.",
	}
}

// chooseEachHook asks about one runnable hook at a time. A question that fails
// selects nothing.
func chooseEachHook(ui termio.Confirmer, offer firstrun.HookOffer) []transfer.Hook {
	var chosen []transfer.Hook
	for _, hook := range offer.Runnable {
		lines := append([]string{"Import this hook?"}, runnableHookLines(offer, hook)...)
		accepted, err := ui.Confirm(strings.Join(lines, "\n"), false)
		if err != nil {
			return nil
		}
		if accepted {
			chosen = append(chosen, hook)
		}
	}
	return chosen
}

// runnableHookLines name a hook that can run and what it will miss.
func runnableHookLines(offer firstrun.HookOffer, hook transfer.Hook) []string {
	lines := []string{"  " + hookLine(hook)}
	lines = append(lines, groupOnlyVariableLines(offer.GroupOnlyVariables[hook])...)
	if secret, unsure := offer.Unsure[hook]; unsure {
		lines = append(
			lines,
			fmt.Sprintf("    its script `%s` from line %d may contain a secret; the question below decides about it",
				termio.EscapeControl(hook.Script), secret.Line),
		)
	}
	if needed, found := offer.Needs[hook]; found {
		lines = append(lines, needLines(hook, needed, hookTextsOf(offer.Agent))...)
	}
	if slices.Contains(offer.NeedsNode, hook) {
		lines = append(lines, "    needs node, which the default sandbox image lacks")
	}
	return lines
}

func hookLine(hook transfer.Hook) string {
	event := hook.Event
	if hook.Matcher != "" {
		event += " [" + hook.Matcher + "]"
	}
	return event + ": " + hook.Shown
}

// needLines say under a hook what it uses that the sandbox will not have.
func needLines(hook transfer.Hook, needs hookcheck.Needs, texts hookTexts) []string {
	var lines []string
	if len(needs.Variables) > 0 {
		lines = append(lines, "    reads "+termio.EscapeControl(strings.Join(needs.Variables, ", "))+
			", which the sandbox will not have")
	}
	if len(needs.Programs) > 0 {
		lines = append(lines, "    calls "+termio.EscapeControl(strings.Join(needs.Programs, ", "))+
			", which the default sandbox image lacks")
	}
	if hook.Event == "PreToolUse" && !hook.Background {
		consequence := texts.failedCheck
		if hook.BlocksOnFailure {
			consequence = failureBlocksCall
		}
		lines = append(lines, "    If the check fails for lack of it, "+consequence)
	}
	return lines
}

// needHints say once how to provide what the warnings name.
func needHints(needs []hookcheck.Needs) []string {
	var hints []string
	if slices.ContainsFunc(needs, func(needed hookcheck.Needs) bool { return len(needed.Variables) > 0 }) {
		hints = append(hints, "Set a variable in your project's .agents-sandbox/env, a secret in "+
			".agents-sandbox/env.secret.yaml.")
	}
	if slices.ContainsFunc(needs, func(needed hookcheck.Needs) bool { return len(needed.Programs) > 0 }) {
		hints = append(hints, "Install a program in your project's .agents-sandbox/Dockerfile.")
	}
	return hints
}

// groupOnlyVariableLines warn that an imported hook's variable comes from the
// initiating clone's group, but the hook is saved for every clone of the slug.
func groupOnlyVariableLines(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	return []string{"    reads " + termio.EscapeControl(strings.Join(names, ", ")) +
		", which only a project group of this project supplies; other projects of this repo get the same hook without it"}
}

// createReferencedSecrets asks, in one confirmation prompt, whether to create
// each secret the host config references, by {env:NAME} or a codex provider's
// env_key, from the host variable of that name. The prompt names the variable, the host, and the header limit,
// never a value.
func createReferencedSecrets(ui termio.Confirmer, offer firstrun.SecretOffer) bool {
	lines := []string{offer.Agent + "'s host config references secrets that nothing declares:"}
	for _, secret := range offer.Secrets {
		line := "  " + secret.EnvVar + " -> " + secret.Host
		switch len(secret.HeaderFields) {
		case 0:
		case 1:
			line += " (" + secret.HeaderFields[0] + " header only)"
		default:
			line += " (authentication headers only)"
		}
		lines = append(lines, line)
	}
	lines = append(lines,
		"Create them from the environment variables of the same name? They are stored as secrets for this "+
			"repository and sent only to the named host; the value is never copied into the VM, but a "+
			"variable of that name exists there holding a placeholder, so other tools reading it see the "+
			"placeholder. Declining stores nothing; a setting that needs one of them is then left out, or the import is refused.")
	accepted, err := ui.Confirm(strings.Join(lines, "\n"), false)
	return err == nil && accepted
}

// sessionRun is the session-start seam: a variable so a cmd test can capture the
// resolved options the session actually consumes without starting a VM.
var sessionRun = session.Run

// sessionShell is the shell-start seam, mirroring sessionRun.
var sessionShell = session.Shell

// newLifecycleTrace creates the trace a run or shell records its lifecycle
// stages into (specs/vm/lifecycle.md). It is a seam so a test can keep the trace it
// hands out and assert the recorded stage order.
var newLifecycleTrace = func() *lifecycle.Trace { return &lifecycle.Trace{} }

// runSeams carries the run's behavior test seams (options.Seams) from the
// command boundary into the run/shell stages. Production leaves it zero (every
// stage uses its package default); tests set a field to stub a behavior.
var runSeams options.Seams

// withRunSeams sets opts.Seams for a run/shell from the boundary seam var so the
// stages receive the injected behavior seams the command was built with.
func withRunSeams(opts options.RunOptions) options.RunOptions {
	opts.Seams = runSeams
	return opts
}

func buildRunCmd(ui termio.UI) *cobra.Command {
	cmd := &cobra.Command{
		Use:   cmdRun,
		Short: "Run coding agents in a microsandbox VM",
	}
	return extendRunCmd(ui, cmd)
}

func extendRunCmd(ui termio.UI, cmd *cobra.Command) *cobra.Command {
	cmd.Args = cobra.ArbitraryArgs
	cmd.Annotations = map[string]string{
		annotationArgs:   `[{"name":"[-- AGENT_ARG...]","help":"Arguments forwarded to agent (use -- to separate from launcher flags)"}]`,
		annotationAlsoAs: "sandbox run",
	}
	cmd.RunE = runFunc(ui)
	cmd.SetUsageFunc(runUsageFunc)

	registerRunFlags(cmd)

	return cmd
}

func runUsageFunc(cmd *cobra.Command) error {
	var out strings.Builder

	out.WriteString("Usage:\n  ")
	out.WriteString(cmd.UseLine())

	// Compute max width for alignment.
	maxLen := minUsagePadding
	args := argsFromAnnotations(cmd)
	for _, a := range args {
		fmt.Fprintf(&out, " %s", a.Name)
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="maxLen = len(a.Name) is idempotent when the lengths are equal, so >= assigns the same value"
		if len(a.Name) > maxLen {
			maxLen = len(a.Name)
		}
	}
	out.WriteString("\n")

	for _, a := range args {
		out.WriteString("\n  ")
		out.WriteString(a.Name)
		out.WriteString(strings.Repeat(" ", maxLen-len(a.Name)+2))
		out.WriteString(a.Help)
	}
	if len(args) > 0 {
		out.WriteString("\n")
	}

	if cmd.HasAvailableSubCommands() {
		out.WriteString("\nAvailable Commands:")
		for _, subcmd := range cmd.Commands() {
			out.WriteString("\n  ")
			out.WriteString(rpad(subcmd.Name(), minUsagePadding))
			out.WriteString(subcmd.Short)
		}
	}

	if cmd.Flags().HasFlags() {
		out.WriteString("\n\nFlags:\n")
		out.WriteString(cmd.Flags().FlagUsages())
	}

	// Additional help topics.
	for _, subcmd := range cmd.Commands() {
		if subcmd.IsAdditionalHelpTopicCommand() {
			out.WriteString("\n\nAdditional help topics:")
			out.WriteString("\n  ")
			out.WriteString(rpad(subcmd.CommandPath(), minUsagePadding))
			out.WriteString(" ")
			out.WriteString(subcmd.Short)
		}
	}

	if cmd.HasAvailableSubCommands() {
		out.WriteString("\n\nUse \"")
		out.WriteString(cmd.CommandPath())
		out.WriteString(" [command] --help\" for more information about a command.")
	}
	out.WriteString("\n")

	_, err := io.WriteString(cmd.OutOrStdout(), out.String())
	return err
}

func rpad(s string, padding int) string {
	return s + strings.Repeat(" ", padding-len(s))
}

func runFunc(ui termio.UI) func(cmd *cobra.Command, args []string) error {
	return func(cmd *cobra.Command, args []string) error {
		r := resolverFromContext(cmd.Context())
		opts, err := runoptions.Build(r.Config(), cmd, ui)
		if err != nil {
			return err
		}
		opts.Args = args
		opts.Trace = newLifecycleTrace()
		opts.WorkspaceBind = workspaceBindFromContext(cmd.Context())
		opts = withRunSeams(opts)

		ctx := cmd.Context()
		if opts.ServeOnly {
			var stdin io.Reader
			opts, stdin = withServeOnlyStdin(opts)
			var release func()
			ctx, release = serveOnlyContext(ctx, stdin)
			defer release()
			// gomutants:disable-next-line STATEMENT_REMOVE reason="a CLI-side test cannot read the session package's unexported handoff key; the registration's effect is covered by session's handoff tests, and dropping it only loses the pre-prompt release"
			ctx = session.WithServeOnlyTerminalHandoff(ctx, release)
		}
		mode := runoptions.ResolveMode(cmd)
		exit, err := runStartupStages(ctx, cmd, mode, opts, ui)
		if err != nil || exit {
			return err
		}
		var reservation learn.SetupReservation
		if opts.Setup {
			// Setup validation has stored the same key used for the pending-review check.
			key, _ := ctx.Value(setupStateKey{}).(state.Key)
			reservation, err = runSetupMenu(ui, &opts, key, opts.ConfigSlug, r.ProvisionHostConfig())
			if err != nil {
				return err
			}
		} else {
			ctx, reservation = offerRunLearning(ctx, ui, &opts, mode)
		}
		defer reservation.Release()
		ctx = reservation.Context(ctx)
		group := maintenance.New(ui)
		registerRunMaintenance(group, cmd, mode, opts)
		opts.StartMaintenance = maintenanceAfterPrepare(opts, reservation, group.Start)
		opts.RegisterMaintenance = group.RegisterOutliving
		if mode.Previews() {
			group.Start(ctx)
			group.Drain(ctx)
		}
		runErr := sessionRun(ctx, opts, mode, ui)
		if !mode.Previews() {
			drainMaintenance(group)
			if group.Started() {
				showRuntimeNotice(ui)
			}
		}
		return runErr
	}
}

func validateExplicitSetup(cmd *cobra.Command, ui interactiveUI, checkoutSlug string) error {
	setup, _ := cmd.Flags().GetBool(flagSetup)
	if !setup {
		return nil
	}
	learnRequested, _ := cmd.Flags().GetBool(flagLearn)
	serveOnly, _ := cmd.Flags().GetBool(flagServeOnly)
	switch {
	case learnRequested:
		return errors.New("--setup opens the setup menu and cannot be combined with --learn")
	case runoptions.ResolveMode(cmd).SkipsVM() || serveOnly:
		return errors.New("--setup requires a run that attaches to the agent")
	case !ui.IsInteractive():
		if ui.HasTerminal() {
			return errors.New("--setup cannot be combined with --yes: setup asks questions that --yes does not answer")
		}
		return errors.New("--setup requires an interactive terminal")
	}
	profile, err := resolveAgentFlag(cmd)
	if err != nil {
		return err
	}
	key := state.Key{Slug: checkoutSlug, Agent: profile.Name()}
	if err := learn.CheckSetupReview(key); err != nil {
		return err
	}
	cmd.SetContext(context.WithValue(cmd.Context(), setupStateKey{}, key))
	return nil
}

// maintenanceAfterPrepare is what runs once the run's VM is prepared. A run
// that neither learns nor reopened setup has no session left to protect then,
// so it also gives up learn ownership: keeping it would refuse learning in
// every other launcher.
func maintenanceAfterPrepare(
	opts options.RunOptions, reservation learn.SetupReservation, start func(context.Context),
) func(context.Context) {
	if opts.Setup || opts.Learn {
		return start
	}
	return func(ctx context.Context) {
		reservation.Release()
		start(ctx)
	}
}

// offerUnfinishedLearn is the unfinished-learning-session seam: a variable so
// a cmd test can assert the run path asks and applies the answer without a
// recorded session.
var offerUnfinishedLearn = learn.OfferUnfinished

func offerRunLearning(
	ctx context.Context, ui loggerPrompterUI, opts *options.RunOptions, mode options.Mode,
) (context.Context, learn.SetupReservation) {
	explicitLearn := opts.Learn
	continueUnfinishedLearning(ctx, ui, opts, mode)
	// Learning on this run requires the raw host-config copy off: the gate asks
	// while the resolved setting is on, and a refusal keeps learning off and
	// returns before the menu, which would otherwise re-offer a learning
	// choice and re-ask the question.
	if opts.Learn && !mode.SkipsVM() && !opts.ServeOnly &&
		!learningRequiresHostCopyOff(ui, opts, opts.ConfigSlug, opts.Agent) {
		return ctx, learn.SetupReservation{}
	}
	continuing := opts.Learn && !explicitLearn
	reservation := offerFirstRunMenu(ui, opts, mode)
	if opts.Learn && !explicitLearn {
		ctx = learn.WithImplicitLearning(ctx, continuing)
	}
	return ctx, reservation
}

// continueUnfinishedLearning handles this checkout's and agent's unfinished
// learning session before the first-run menu, and turns the run into a learning
// run when the user continues it, so the first-run menu then stays quiet. It
// runs on the runs that can show the first-run menu (see offerFirstRunMenu),
// with or without experimental.learn-mode, since --learn records sessions while
// it is off. An unresolvable identity skips it: the run then fails
// later with the real error.
func continueUnfinishedLearning(ctx context.Context, ui learn.PromptUI, opts *options.RunOptions, mode options.Mode) {
	if mode.SkipsVM() || opts.ServeOnly {
		return
	}
	identity, err := git.ResolveIdentity(".")
	if err != nil {
		return
	}
	// Only the checkout slug: legacy pre-split state is not migrated.
	key := state.Key{Slug: identity.CheckoutSlug, Agent: opts.Agent}
	if offerUnfinishedLearn(ctx, ui, key, opts.Learn) {
		opts.Learn = true
	}
}

// offerFirstRunMenu runs the first-run setup before a full `run` attach. It is
// skipped on any non-attach mode (preview, dry-run-vm) and on a serve-only run:
// those paths return before the learning after-run, so a learning choice would
// be recorded while the observation is dropped. `shell` does not call it at all:
// session.Shell starts neither the agent serve daemon nor a learning session, so
// the menu can only record a decision with no session behind it. A menu error is
// surfaced as a warning: setup guides the run, it never blocks it.
func offerFirstRunMenu(ui loggerPrompterUI, opts *options.RunOptions, mode options.Mode) learn.SetupReservation {
	if mode.SkipsVM() || opts.ServeOnly {
		return learn.SetupReservation{}
	}
	reservation, err := firstRunMenu(ui, opts, opts.ConfigSlug, opts.Agent)
	if err != nil {
		ui.Warnf("first-run setup: %v", err)
	}
	return reservation
}

// runStartupStages runs the stages run and shell share before the session,
// recording each into opts.Trace as it is reached: the doctor preflight and the
// self-upgrade check (both skipped on a preview), then the startup auto-prune
// (report-only on a preview), which retains the current invocation's
// runner-image keys. It reports exit when an upgrade was performed and the
// command must stop. upgradeCtx is the context the upgrade check runs under
// (run's serve-only context, so an interrupt cancels it).
func runStartupStages(
	upgradeCtx context.Context,
	cmd *cobra.Command,
	mode options.Mode,
	opts options.RunOptions,
	ui termio.UI,
) (bool, error) {
	r := resolverFromContext(cmd.Context())
	isDryRun := mode.Previews()
	opts.Trace.Record(lifecycle.Preflight)
	if !isDryRun && !doctor.CheckAll(cmd.Context(), docker.Get(), ui) {
		return false, errors.New("preflight failed")
	}
	opts.Trace.Record(lifecycle.UpgradeCheck)
	if !isDryRun {
		exit, err := checkForUpgrade(upgradeCtx, r, ui)
		if err != nil || exit {
			return exit, err
		}
	}
	opts.Trace.Record(lifecycle.Prune)
	// Sweep abandoned learn artefacts (a session whose process died) so they do
	// not accumulate. A failure is a verbose warning, never a run failure.
	if !isDryRun {
		if removed, err := pruneLearnArtefacts(time.Now()); err != nil {
			ui.Verbosef("learn artefact prune: %v", err)
		} else if removed > 0 {
			ui.Verbosef("pruned %d abandoned learn artefact(s)", removed)
		}
	}
	return false, nil
}

// registerRunMaintenance is the startup-maintenance registration seam: a
// variable so a cmd test can register an outliving task stub behind run and
// shell without being limited to the built-in sweeps.
var registerRunMaintenance = registerStartupMaintenance

// notifyMaintenanceContext is the post-session drain signal-context seam: a
// variable so a cmd test can exercise Ctrl-C cancellation without signalling
// the test process.
var notifyMaintenanceContext = signal.NotifyContext

// drainMaintenance waits for post-session maintenance, cancelling outliving
// tasks on SIGINT/SIGTERM without changing the session's exit status.
func drainMaintenance(group *maintenance.Group) {
	ctx, stop := notifyMaintenanceContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	group.Drain(ctx)
}

// registerStartupMaintenance registers the startup sweeps that run behind the
// session. Registration is what records the lifecycle stage; the work starts
// once the session's VM exists.
func registerStartupMaintenance(
	group *maintenance.Group,
	cmd *cobra.Command,
	mode options.Mode,
	opts options.RunOptions,
) {
	r := resolverFromContext(cmd.Context())
	if r == nil {
		return
	}
	group.Register("prune", func(ctx context.Context, reporter termio.Reporter) error {
		autoPrune(
			ctx,
			docker.Get(),
			r.AutoPruneAge(),
			mode.Previews(),
			&autoPruneOutToVerboseRedirect{Reporter: reporter},
			currentRunImageKeys(opts.Agent)...,
		)
		return ctx.Err()
	})
}

// currentRunImageKeys returns the runner-image keys the current run may reuse, so
// its own startup auto-prune never reclaims the image it is about to import: the
// prebuild's image on a project with no VM yet, or one whose stale VM the same
// prune sweeps away. The runner image is keyed by the checkout slug; a
// pre-migration project's images still live under its legacy repo slugs, so both
// are returned. It is best-effort: when identity cannot be resolved the run fails
// later with the real error, and the prune simply retains nothing.
func currentRunImageKeys(agentName string) []state.Key {
	identity, err := git.ResolveIdentity(".")
	if err != nil {
		return nil
	}
	slugs := append([]string{identity.CheckoutSlug}, identity.LegacyRepoSlugs...)
	keys := make([]state.Key, 0, len(slugs))
	for _, slug := range slugs {
		keys = append(keys, state.Key{Slug: slug, Agent: agentName})
	}
	return keys
}

var upgradeCheck = upgrade.Check

// upgradeAnyVersionEnv is the undocumented lever that lets a locally built dev
// binary exercise the real upgrade path: with it set, an unparseable current
// version (empty, "dev", or garbage) counts as older than any release. Any
// non-empty value enables it. It is deliberately absent from --help and docs.
const upgradeAnyVersionEnv = "AGENTS_SANDBOX_UPGRADE_ANY"

// upgradeAnyVersionEnabled reports whether the dev-build upgrade lever is set.
func upgradeAnyVersionEnabled() bool {
	return os.Getenv(upgradeAnyVersionEnv) != ""
}

// checkForUpgrade runs the self-upgrade check for the current version and
// returns whether the caller should exit (an upgrade-and-exit was performed).
func checkForUpgrade(ctx context.Context, r *launcherconfig.Resolver, ui termio.UI) (bool, error) {
	if r == nil {
		return false, nil
	}
	res, err := upgradeCheck(ctx, upgrade.Options{
		CurrentVersion:  version,
		Mode:            r.UpgradeMode(),
		Interval:        r.UpgradeInterval(),
		Channel:         r.UpgradeChannel(),
		AllowAnyVersion: upgradeAnyVersionEnabled(),
		UI:              ui,
		Store:           launcherStore{},
	})
	if err != nil {
		return false, err
	}
	return res.Exit, nil
}

// serveOnlyIsTerminal reports whether stdin is an interactive terminal. It is a
// seam (mirroring termio's isTerminal) so the reader below can be exercised
// without a real TTY.
var serveOnlyIsTerminal = term.IsTerminal

// serveOnlyStdinReader returns the reader whose EOF stops serve-only mode, or
// nil when stdin must not be watched. Only an interactive terminal can deliver
// a deliberate Ctrl-D; a non-TTY stdin (CI, `< /dev/null`, a background job) is
// already at EOF, so watching it would cancel the run immediately.
var serveOnlyStdinReader = func() io.Reader {
	if serveOnlyIsTerminal(int(os.Stdin.Fd())) {
		return os.Stdin
	}
	return nil
}

// withServeOnlyStdin resolves the stdin reader the serve-only context watches
// for EOF (Ctrl-D) and records on opts whether it is watched, so the connect
// message can offer a stop key that works: Ctrl-D when watched, else Ctrl-C. A
// nil reader is a non-terminal stdin (serveOnlyStdinReader's contract).
func withServeOnlyStdin(opts options.RunOptions) (options.RunOptions, io.Reader) {
	stdin := serveOnlyStdinReader()
	opts.ServeOnlyStdinWatched = stdin != nil
	return opts, stdin
}

// serveOnlyStdinPollInterval is how often the stdin watcher checks whether the
// serve has ended. Releases wait at most a few intervals, so shutdown cannot
// hang on a terminal that stays open.
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="a default poll interval the tests substitute, so its exact value is not an asserted contract"
const serveOnlyStdinPollInterval = 100 * time.Millisecond

// serveOnlyContext builds a cancellable context for the serve-only path.
// It wires SIGINT/SIGTERM — and, when stdin is non-nil, EOF (Ctrl-D) — to
// cancel the context, so runServeOnly can exit cleanly and trigger proper
// teardown (lease release, keeper cancel, reaping, exit code 0). A nil stdin
// (a non-terminal, per serveOnlyStdinReader) is not watched: it relies on
// SIGINT/SIGTERM for shutdown.
//
// The returned release cancels the context, restores the default signal
// behavior, and stops the stdin watcher, waiting (bounded) for its exit. The
// serve path calls it before its post-serve prompts so they read the terminal
// without a second reader competing for keystrokes. It is idempotent.
func serveOnlyContext(base context.Context, stdin io.Reader) (context.Context, func()) {
	ctx, stop := signal.NotifyContext(base, os.Interrupt, syscall.SIGTERM)
	stopWatcher := func() {}
	if stdin != nil {
		// Ctrl-D reaches the same teardown as a signal.
		stopWatcher = watchServeOnlyStdin(stdin, stop)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			stopWatcher()
			stop()
		})
	}
	return ctx, release
}

// serveOnlyInputFD is what a reader that owns an operating-system file
// descriptor exposes; *os.File is the one production stdin uses.
type serveOnlyInputFD interface {
	Fd() uintptr
}

// watchServeOnlyStdin discards terminal input for the whole serve and calls
// onEOF on Ctrl-D. Polling a file-descriptor reader keeps the read from blocking
// indefinitely, so release stops the watcher within a poll interval instead of
// leaking a goroutine that would compete with a prompt for terminal input.
// A reader without an fd is read directly; it is close- or EOF-driven, as the
// CLI only passes an interactive terminal.
func watchServeOnlyStdin(stdin io.Reader, onEOF func()) func() {
	stopped := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		discardServeOnlyInput(stdin, stopped, onEOF)
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stopped)
			select {
			case <-done:
			// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="the release grace window is a default bound the tests substitute, so 5 and its arithmetic are not an asserted contract"
			case <-time.After(5 * serveOnlyStdinPollInterval):
			}
		})
	}
}

func discardServeOnlyInput(stdin io.Reader, stopped <-chan struct{}, onEOF func()) {
	fdReader, pollable := stdin.(serveOnlyInputFD)
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the discard buffer size is unobservable; any non-zero size discards the same input"
	buffer := make([]byte, 256)
	for {
		select {
		case <-stopped:
			return
		default:
		}
		if pollable {
			readable, err := waitForServeOnlyInput(fdReader.Fd())
			if err != nil {
				onEOF()
				return
			}
			if !readable {
				continue
			}
		}
		n, err := stdin.Read(buffer)
		if n > 0 {
			continue
		}
		if err != nil {
			onEOF()
			return
		}
	}
}

// pollServeOnlyInput is the poll seam. Production uses unix.Poll; a test
// substitutes it to drive the interrupted and failed poll paths.
var pollServeOnlyInput = unix.Poll

// waitForServeOnlyInput reports whether fd has input to read or has reached its
// end, waiting at most one poll interval. A hang-up counts as readable so the
// caller's Read observes the EOF.
func waitForServeOnlyInput(fd uintptr) (bool, error) {
	pollFDs := []unix.PollFd{{
		Fd:     int32(fd), //nolint:gosec // G115: an operating-system fd is a small non-negative int
		Events: unix.POLLIN,
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="Revents is an output field that poll overwrites, so its initial value is unobservable"
		Revents: 0,
	}}
	ready, err := pollServeOnlyInput(pollFDs, int(serveOnlyStdinPollInterval/time.Millisecond))
	if err != nil {
		if errors.Is(err, syscall.EINTR) {
			return false, nil
		}
		return false, err
	}
	if ready == 0 {
		return false, nil
	}
	return true, nil
}

func buildShellCmd(ui termio.UI) *cobra.Command {
	cmd := &cobra.Command{
		Use:     cmdShell,
		Aliases: cmdShellAliases,
		Short:   "Start sandbox and open a shell (debug)",
		Annotations: map[string]string{
			annotationAlsoAs: "sandbox shell",
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			r := resolverFromContext(cmd.Context())
			opts, err := runoptions.Build(r.Config(), cmd, ui)
			if err != nil {
				return err
			}
			opts.Trace = newLifecycleTrace()
			opts.WorkspaceBind = workspaceBindFromContext(cmd.Context())
			opts = withRunSeams(opts)
			mode := runoptions.ResolveMode(cmd)
			exit, err := runStartupStages(cmd.Context(), cmd, mode, opts, ui)
			if err != nil || exit {
				return err
			}
			ctx := cmd.Context()
			group := maintenance.New(ui)
			registerRunMaintenance(group, cmd, mode, opts)
			opts.StartMaintenance = group.Start
			opts.RegisterMaintenance = group.RegisterOutliving
			if mode.Previews() {
				group.Start(ctx)
				group.Drain(ctx)
			}
			runErr := sessionShell(ctx, opts, mode, ui)
			if !mode.Previews() {
				drainMaintenance(group)
				if group.Started() {
					showRuntimeNotice(ui)
				}
			}
			return runErr
		},
	}
	registerSharedRunShellFlags(cmd)
	cmd.Flags().Bool(flagRoot, false, "Attach the shell as root (debug/maintenance)")
	return cmd
}

// registerRunFlags registers run-specific flags, then the shared run/shell flags,
// on the given command.
func registerRunFlags(cmd *cobra.Command) {
	cmd.Flags().
		StringP(flagWorktree, "w", "", "(opencode2) Run in an isolated worktree named <name>, optionally starting from the local base ref <name>:<base>")
	cmd.Flags().
		BoolP(flagServeOnly, "s", false, "(opencode2) Serve on a dynamically allocated host port (http://127.0.0.1:<port>) for clients like Opencode Desktop, without attaching the TUI")
	cmd.Flags().
		Bool(flagLearn, false, "let agents-sandbox learn your config from this session")
	cmd.Flags().Bool(flagSetup, false, "Open the sandbox setup menu again")
	cmd.Flags().
		String(flagNotify, "", `Notification channels: "on", "off", "desktop", or "audio", for session status (opencode2, claude-code, codex, grok-build, kimi-code, mistral-vibe, qwen-code) and notify-send in the sandbox (every agent); --notify <mode> or --notify=<mode>, bare --notify = on`)
	if notifyFlag := cmd.Flags().Lookup(flagNotify); notifyFlag != nil {
		notifyFlag.NoOptDefVal = "on"
	}
	registerSharedRunShellFlags(cmd)
}

func registerSharedRunShellFlags(cmd *cobra.Command) {
	cmd.Flags().BoolP(flagRebuild, flagRebuild[:1], false, "Rebuild the runner image before starting")
	cmd.Flags().
		Bool(flagNoRebuild, false, "Reuse the existing runner image even if its inputs changed (skips the agent upgrade check)")
	cmd.Flags().
		String(flagAgentVersion, "", "Pin the agent version baked into the runner image (default: latest release)")
	cmd.MarkFlagsMutuallyExclusive(flagNoRebuild, flagRebuild)
	cmd.MarkFlagsMutuallyExclusive(flagNoRebuild, flagAgentVersion)
	cmd.Flags().BoolP(flagDryRun, flagDryRunShort, false, "Dry run without starting anything")
	cmd.Flags().Bool(flagDryRunVM, false, "Skip VM lifecycle but prepare everything else")
	cmd.Flags().Uint8P(flagCpus, flagCpus[:1], 0, "Number of CPUs (default: all)")
	cmd.Flags().StringP(flagMemory, flagMemory[:1], "4G", "Memory limit")
	cmd.Flags().String(flagTmpSize, "", "Size of the /tmp tmpfs in the sandbox (default: min(2G, memory/2))")
	cmd.Flags().String(flagDiskSize, "", "Size of the project VM root disk (e.g. 16G)")
	cmd.Flags().String(flagWorkspaceQuota, "16G", "Guest-write quota for the /workspace bind mount (e.g. 32G)")
	cmd.Flags().Duration(flagDockerReadyTimeout, 0, "Readiness timeout for the in-VM Docker engine (default 30s)")
	cmd.Flags().Duration(flagDaemonReadyTimeout, 0, "Readiness timeout for the agent's serve daemon (default 60s)")
	cmd.Flags().
		StringSlice(flagNetwork, nil, "Network egress profile(s) for the VM: public, private, host, or none (default public); comma-separated or repeated")
	cmd.Flags().
		StringSlice(flagDNSServers, nil, "DNS upstream resolvers for the VM: IP (e.g. 1.1.1.1) or host:port (e.g. 1.1.1.1:53); comma-separated or repeated")
	cmd.Flags().
		String(flagProxy, "", "Outbound proxy for VM egress (protocol://host:port; "+msb.ProxyProtocolsHint+"); overrides the network.proxy block for this run")
	cmd.Flags().
		StringSliceP(flagPort, "p", nil, "Publish a VM port on the host loopback: <port> or <host>:<guest> (TCP; e.g. 3000 or 8080:3000); comma-separated or repeated. Applied at VM creation; a change triggers recreation.")
	cmd.Flags().String(flagAgent, defaultAgentName, "Coding agent profile to run")
	cmd.Flags().
		Bool(flagOpenLinks, true, "Open links from the VM (xdg-open) on the host; --open-links false or --open-links=false disables it")
	cmd.Flags().
		Bool(flagNestedVirt, false, "Enable nested virtualization (guest KVM), so the VM can run its own VMs; applied at VM creation")
	registerDockerFlags(cmd)
}

// registerDockerFlags registers the --docker and --docker-compose flags on cmd.
func registerDockerFlags(cmd *cobra.Command) {
	cmd.Flags().Bool(flagDocker, false, "Bake the Docker engine into the runner image")
	cmd.Flags().
		Bool(flagDockerCompose, false, "Install the Docker Compose plugin (implies Docker)")
}

func buildStopCmd(ui sandbox.LifecycleUI) *cobra.Command {
	cmd := &cobra.Command{
		Use:   cmdStop,
		Args:  cobra.NoArgs,
		Short: "Stop the project VM",
		Annotations: map[string]string{
			annotationAlsoAs: "sandbox stop",
			launcherconfig.AnnotationAllowsRemovedEnv: "true",
		},
		RunE: projectVMControlRunE(ui, sandbox.StopProjectVM),
	}
	bindAgentFlag(cmd)
	cmd.Flags().
		BoolP(flagForce, flagForce[:1], false, "Remove the VM's persisted state (also a stopped or never-started VM)")
	cmd.Flags().BoolP(flagDryRun, flagDryRunShort, false, "Show what would be stopped without stopping")
	return cmd
}

func buildKillCmd(ui sandbox.LifecycleUI) *cobra.Command {
	cmd := &cobra.Command{
		Use:   cmdKill,
		Args:  cobra.NoArgs,
		Short: "Force-kill the project VM",
		Annotations: map[string]string{
			annotationAlsoAs: "sandbox kill",
			launcherconfig.AnnotationAllowsRemovedEnv: "true",
		},
		RunE: projectVMControlRunE(ui, sandbox.KillProjectVM),
	}
	bindAgentFlag(cmd)
	cmd.Flags().
		BoolP(flagForce, flagForce[:1], false, "Remove the VM's persisted state (also a stopped or never-started VM)")
	cmd.Flags().BoolP(flagDryRun, flagDryRunShort, false, "Show what would be killed without killing")
	return cmd
}

// projectVMControlRunE builds the shared run body of the stop and kill commands:
// it reads the force/dry-run flags, resolves the agent, then applies the action
// with the msb client resolved once at this command boundary.
func projectVMControlRunE(
	ui sandbox.LifecycleUI,
	apply func(context.Context, configpaths.ConfigPaths, msb.Client, bool, bool, sandbox.LifecycleUI, string) error,
) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		force, _ := cmd.Flags().GetBool(flagForce)
		dryRun, _ := cmd.Flags().GetBool(flagDryRun)
		name, err := resolveLifecycleAgentName(cmd)
		if err != nil {
			return err
		}
		return apply(cmd.Context(), configpaths.Get(), msb.Get(), force, dryRun, ui, name)
	}
}
