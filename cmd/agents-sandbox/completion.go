package main

import (
	"context"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/pruning"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
)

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
	for current := cmd; current != nil && current.Parent() != nil; current = current.Parent() {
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
			registerFlagCompletion(cmd, flagAgent, completer)
		}
		switch commandPath(cmd) {
		case "config agent":
			cmd.ValidArgsFunction = completeAgentProfiles
		case "config provision":
			cmd.ValidArgsFunction = completeAgentProfiles
			registerFlagCompletion(cmd, flagTarget, completeDirectoryValue)
		case "prune", "storage prune":
			registerFlagCompletion(cmd, flagPurge, completeProjectTargets)
			cmd.ValidArgsFunction = completePruneTarget
		case "sandbox inspect":
			cmd.ValidArgsFunction = completeSandboxNames
		case "sandbox compact":
			cmd.ValidArgsFunction = completeSandboxNames
			registerFlagCompletion(cmd, flagDisk, completeCompactDisk)
		case "sandbox remove":
			cmd.ValidArgsFunction = completeSandboxRemoveArg
		case "copy", "sandbox copy":
			cmd.ValidArgsFunction = completeCopyOperand
		case "volume inspect", "volume remove", "volume migrate", "volume reset", "volume edit":
			cmd.ValidArgsFunction = completeVolumeNames
		case "image inspect", "image remove":
			cmd.ValidArgsFunction = completeImageRefs
		}
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(rootCmd)
}

func registerFlagCompletion(cmd *cobra.Command, flagName string, fn cobra.CompletionFunc) {
	if cmd.LocalFlags().Lookup(flagName) == nil {
		return
	}
	_ = cmd.RegisterFlagCompletionFunc(flagName, fn)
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

func completeSandboxNames(
	cmd *cobra.Command,
	args []string,
	toComplete string,
) ([]string, cobra.ShellCompDirective) {
	sandboxes, err := sandbox.ListSandboxes(completionContext(cmd), sandbox.ListOption{})
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	names := make([]string, 0, len(sandboxes))
	for _, item := range sandboxes {
		names = append(names, item.Name)
	}
	return completeNames(names, args, toComplete)
}

func completeVolumeNames(
	cmd *cobra.Command,
	args []string,
	toComplete string,
) ([]string, cobra.ShellCompDirective) {
	volumes, err := volume.ListVolumes(completionContext(cmd))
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
	images, err := image.ListImages(completionContext(cmd))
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
	candidates, err := pruning.EnumerateCandidates(completionContext(cmd), 0)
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
	if !cmd.Flags().Changed(flagPurge) {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return completeProjectTargets(cmd, args, toComplete)
}

func completeSandboxRemoveArg(
	cmd *cobra.Command,
	args []string,
	toComplete string,
) ([]string, cobra.ShellCompDirective) {
	if purge, _ := cmd.Flags().GetBool(flagPurge); purge {
		return completeProjectTargets(cmd, args, toComplete)
	}
	return completeSandboxNames(cmd, args, toComplete)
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
	if strings.HasPrefix(toComplete, copyVMOperandPrefix) {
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
