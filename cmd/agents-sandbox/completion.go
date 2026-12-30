package main

import (
	"context"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/pruning"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
)

// Dynamic listing seams let tests simulate a listing that returns both
// candidates and an error, which the real adapters normalize to nil, so the
// best-effort error branches are observable.
var (
	listCompletionSandboxes               = sandbox.ListSandboxes
	listCompletionVolumes                 = volume.ListVolumes
	listCompletionImages                  = completionImages
	listCompletionReadOnlyImages          = image.ListImagesReadOnly
	listCompletionReadOnlySandboxes       = sandbox.ListSandboxesReadOnly
	listCompletionReadOnlyVolumes         = volume.ListVolumesReadOnly
	listCompletionProjectTargets          = completionProjectTargets
	enumerateCompletionCandidatesReadOnly = pruning.EnumerateCandidatesReadOnly
	loadCompletionFFILibrary              = msb.LoadCachedFFILibrary
	completionSDKReady                    = func() bool {
		return !msb.IsRealClient() || loadCompletionFFILibrary()
	}
)

func completionImages(ctx context.Context) ([]image.Info, error) {
	if msb.IsRealClient() {
		return listCompletionReadOnlyImages(ctx)
	}
	return image.ListImages(ctx)
}

func completionProjectTargets(ctx context.Context) ([]pruning.Candidate, error) {
	if !msb.IsRealClient() {
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="completion reads only candidate slugs and keys, while the age only affects retirement liveness fields it never emits"
		return pruning.EnumerateCandidates(ctx, 0)
	}
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="completion reads only candidate slugs and keys, while the age only affects retirement liveness fields it never emits"
	return enumerateCompletionCandidatesReadOnly(ctx, 0)
}

func completionSandboxes(
	ctx context.Context,
	opt sandbox.ListOption,
) ([]sandbox.Info, error) {
	if msb.IsRealClient() {
		return listCompletionReadOnlySandboxes(ctx, opt)
	}
	return listCompletionSandboxes(ctx, opt)
}

func completionVolumes(ctx context.Context) ([]volume.VolumeInfo, error) {
	if msb.IsRealClient() {
		return listCompletionReadOnlyVolumes(ctx)
	}
	return listCompletionVolumes(ctx)
}

func isCompletionCommand(cmd *cobra.Command) bool {
	for current := cmd; current != nil; current = current.Parent() {
		switch current.Name() {
		case cmdCompletion, cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
			return true
		}
	}
	return false
}

func commandPath(cmd *cobra.Command) string {
	var parts []string
	for current := cmd; current.Parent() != nil; current = current.Parent() {
		parts = append(parts, current.Name())
	}
	slices.Reverse(parts)
	return strings.Join(parts, " ")
}

func registerCompletionFunctions(rootCmd *cobra.Command) {
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		registerFlagCompletion(cmd, pFlagLogLevel, completeFixed("error", "warning", "info", "verbose"))
		registerFlagCompletion(cmd, flagFormat, completeFixed("json"))
		registerFlagCompletion(
			cmd,
			flagNetwork,
			completeCommaSeparatedFlag(flagNetwork, []string{"public", "private", "host", "none"}),
		)
		registerFlagCompletion(cmd, flagNotify, completeFixed("on", "off", "desktop", "audio"))
		registerFlagCompletion(cmd, flagChannel, completeFixed("stable", "canary"))
		if cmd.LocalFlags().Lookup(flagAgent) != nil {
			completer := completeAgentProfiles
			if cmd.Name() == cmdStop || cmd.Name() == cmdKill {
				completer = completeLifecycleAgentProfiles
			}
			registerFlagCompletion(cmd, flagAgent, completeFlagIgnoringArgs(completer))
		}
		switch commandPath(cmd) {
		case "config agent":
			cmd.ValidArgsFunction = completeSingle(completeAgentProfiles)
		case "config provision":
			cmd.ValidArgsFunction = completeSingle(completeAgentProfiles)
			registerFlagCompletion(cmd, flagTarget, completeDirectoryValue)
		case "prune", "storage prune":
			registerFlagCompletion(cmd, flagPurge, completeProjectTargets)
			cmd.ValidArgsFunction = completePruneTarget
		case "sandbox inspect":
			cmd.ValidArgsFunction = completeSingle(completeSandboxNames(true))
		case "sandbox compact":
			cmd.ValidArgsFunction = completeSingle(completeSandboxNames(false))
			registerFlagCompletion(cmd, flagDisk, completeCompactDisk)
		case "sandbox remove":
			cmd.ValidArgsFunction = completeSandboxRemoveArg
		case "copy", "sandbox copy":
			cmd.ValidArgsFunction = completeCopyOperand
		case "volume inspect", "volume migrate", "volume reset", "volume edit":
			cmd.ValidArgsFunction = completeSingle(completeVolumeNames)
		case "volume remove":
			cmd.ValidArgsFunction = completeVolumeNames
		case "image inspect":
			cmd.ValidArgsFunction = completeSingle(completeImageRefs)
		case "image remove":
			cmd.ValidArgsFunction = completeImageRefs
		}
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(rootCmd)
}

func registerFlagCompletion(cmd *cobra.Command, flagName string, fn cobra.CompletionFunc) {
	_ = cmd.RegisterFlagCompletionFunc(flagName, fn)
}

// completeFlagIgnoringArgs drops the command's positional arguments before
// delegating, so flag values are not mistaken for already-selected positionals
// with the same name.
func completeFlagIgnoringArgs(fn cobra.CompletionFunc) cobra.CompletionFunc {
	return func(cmd *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return fn(cmd, nil, toComplete)
	}
}

func completeSingle(fn cobra.CompletionFunc) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return fn(cmd, args, toComplete)
	}
}

func completeAgentProfiles(
	_ *cobra.Command,
	args []string,
	toComplete string,
) ([]string, cobra.ShellCompDirective) {
	return completeNames(agent.Names(), args, toComplete)
}

func completeLifecycleAgentProfiles(
	_ *cobra.Command,
	args []string,
	toComplete string,
) ([]string, cobra.ShellCompDirective) {
	return completeNames(agent.LifecycleNames(), args, toComplete)
}

func completionContext(cmd *cobra.Command) context.Context {
	if ctx := cmd.Context(); ctx != nil {
		return ctx
	}
	return context.Background()
}

func completeSandboxNames(includeTasks bool) cobra.CompletionFunc {
	return func(
		cmd *cobra.Command,
		args []string,
		toComplete string,
	) ([]string, cobra.ShellCompDirective) {
		if !completionSDKReady() {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		sandboxes, err := completionSandboxes(
			completionContext(cmd),
			sandbox.ListOption{IncludeTasks: includeTasks},
		)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		names := make([]string, 0, len(sandboxes))
		for _, item := range sandboxes {
			names = append(names, item.Name)
		}
		return completeNames(names, args, toComplete)
	}
}

func completeVolumeNames(
	cmd *cobra.Command,
	args []string,
	toComplete string,
) ([]string, cobra.ShellCompDirective) {
	if !completionSDKReady() {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	volumes, err := completionVolumes(completionContext(cmd))
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	names := make([]string, 0, len(volumes))
	for _, item := range volumes {
		names = append(names, item.Name)
	}
	return completeNames(names, args, toComplete)
}

func completeImageRefs(
	cmd *cobra.Command,
	args []string,
	toComplete string,
) ([]string, cobra.ShellCompDirective) {
	images, err := listCompletionImages(completionContext(cmd))
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	names := make([]string, 0, len(images))
	for _, item := range images {
		names = append(names, item.Reference)
	}
	return completeNames(names, args, toComplete)
}

func completeProjectTargets(
	cmd *cobra.Command,
	args []string,
	toComplete string,
) ([]string, cobra.ShellCompDirective) {
	if !completionSDKReady() {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	candidates, err := listCompletionProjectTargets(completionContext(cmd))
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	seen := map[string]struct{}{}
	var names []string
	add := func(name string) {
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	for _, candidate := range candidates {
		add(candidate.Slug)
		for _, key := range candidate.Keys {
			if key.Agent != "" {
				add(candidate.Slug + "-" + key.Agent)
			}
		}
	}
	return completeNames(names, args, toComplete)
}

func completePruneTarget(
	cmd *cobra.Command,
	args []string,
	toComplete string,
) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 || !cmd.Flags().Changed(flagPurge) {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return completeProjectTargets(cmd, args, toComplete)
}

func completeSandboxRemoveArg(
	cmd *cobra.Command,
	args []string,
	toComplete string,
) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	if purge, _ := cmd.Flags().GetBool(flagPurge); purge {
		return completeProjectTargets(cmd, args, toComplete)
	}
	force, _ := cmd.Flags().GetBool(flagForce)
	return completeSandboxNames(force)(cmd, args, toComplete)
}

func completeDirectoryValue(
	_ *cobra.Command,
	_ []string,
	_ string,
) ([]string, cobra.ShellCompDirective) {
	return nil, cobra.ShellCompDirectiveFilterDirs
}

func completeCopyOperand(
	_ *cobra.Command,
	args []string,
	toComplete string,
) ([]string, cobra.ShellCompDirective) {
	if strings.HasPrefix(toComplete, copyVMOperandPrefix) || len(args) >= 2 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	if len(args) == 0 {
		return nil, cobra.ShellCompDirectiveDefault
	}
	if strings.HasPrefix(args[0], copyVMOperandPrefix) {
		return nil, cobra.ShellCompDirectiveDefault
	}
	return nil, cobra.ShellCompDirectiveNoFileComp
}

func completeCompactDisk(
	_ *cobra.Command,
	_ []string,
	toComplete string,
) ([]string, cobra.ShellCompDirective) {
	return completeNames([]string{"/"}, nil, toComplete)
}

func completeNames(names, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	var out []string
	for _, name := range names {
		if slices.Contains(args, name) {
			continue
		}
		if !strings.HasPrefix(name, toComplete) {
			continue
		}
		out = append(out, name)
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

func completeFixed(values ...string) cobra.CompletionFunc {
	return func(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		var out []string
		for _, value := range values {
			if strings.HasPrefix(value, toComplete) {
				out = append(out, value)
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}

func completeCommaSeparatedFlag(flagName string, values []string) cobra.CompletionFunc {
	return func(cmd *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		selected := map[string]struct{}{}
		if existing, err := cmd.Flags().GetStringSlice(flagName); err == nil {
			for _, value := range existing {
				selected[value] = struct{}{}
			}
		}

		tokens := strings.Split(toComplete, ",")
		prior := tokens[:len(tokens)-1]
		partial := tokens[len(tokens)-1]
		for _, token := range prior {
			if token != "" {
				selected[token] = struct{}{}
			}
		}
		prefix := ""
		if len(prior) > 0 {
			prefix = strings.Join(prior, ",") + ","
		}

		var out []string
		for _, value := range values {
			if _, ok := selected[value]; ok {
				continue
			}
			if !strings.HasPrefix(value, partial) {
				continue
			}
			out = append(out, prefix+value)
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}
