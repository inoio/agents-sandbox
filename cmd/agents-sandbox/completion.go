package main

import (
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/agent"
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
		case "config agent", "config provision":
			cmd.ValidArgsFunction = completeAgentProfiles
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
