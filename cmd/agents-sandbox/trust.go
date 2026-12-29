package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/projecttrust"
	"github.com/inoio/agents-sandbox/internal/runoptions"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// gateProjectConfig decides whether this command may use the checkout's
// project config layer and installs the decision into configpaths.Get, which
// every config reader derives its project inputs from. projectPaths is the
// process's path factory with the project layer; an earlier exclusion it may
// carry is undone first, so each command decides afresh.
//
// An approved (or empty) layer is used, and every later read of it must return
// exactly the bytes approved (projectguard). A changed layer is approved
// interactively by the commands that turn it into VM or image state, which
// refuse without a terminal; a dry run reports it, and every other command
// warns. A layer that ends up unapproved is left out of the run.
func gateProjectConfig(
	cmd *cobra.Command,
	ui loggerPrompterUI,
	identity git.Identity,
	projectPaths func() configpaths.ConfigPaths,
) error {
	// Resolve the base factory before installing the wrapper: configpaths.Use
	// makes the wrapper the process factory, so reading it again here would
	// recurse.
	base := projectPaths()
	withProject := func() configpaths.ConfigPaths { return configpaths.WithProjectLayer(base) }
	configpaths.Use(withProject)

	decision, err := evaluateProjectConfig(withProject(), identity)
	if err != nil {
		return err
	}
	projectApproved := decision.Approved
	if !decision.Approved {
		switch {
		case !commandAppliesProjectConfig(cmd):
			ui.Warn(projecttrust.IgnoredWarning(decision))
		case runoptions.ResolveMode(cmd).Previews():
			ui.Warn(projecttrust.RenderChanges(decision) +
				"\nIt needs your approval before a run uses it; this preview leaves it out.")
		default:
			if approveErr := projecttrust.Approve(ui, identity.CheckoutSlug, decision); approveErr != nil {
				return approveErr
			}
			projectApproved = true
		}
	}
	groupLayers, err := gateGroupConfig(cmd, ui, withProject())
	if err != nil {
		return err
	}

	final := withProject()
	if !projectApproved {
		final = configpaths.WithoutProjectLayer(final)
	}
	approvedGroups := make(map[string]bool, len(groupLayers))
	for _, layer := range groupLayers {
		approvedGroups[layer.Dir] = true
	}
	configpaths.Use(func() configpaths.ConfigPaths {
		return configpaths.WithApprovedGroupDirs(final, func(dir string) bool {
			return approvedGroups[dir]
		})
	})
	var guardLayers []projecttrust.GuardLayer
	if projectApproved {
		guardLayers = append(guardLayers, projecttrust.GuardLayer{
			Projection:     decision.Current,
			Roots:          []string{withProject().ProjectConfigDirAbs()},
			ExactFileRoots: nil,
			GroupDirs:      nil,
			GroupLocations: nil,
		})
	}
	for _, layer := range groupLayers {
		guardLayers = append(guardLayers, projecttrust.GroupGuardLayer(layer.Dir, layer.Projection))
	}
	projecttrust.GuardLayers(guardLayers...)
	return nil
}

type approvedGroupLayer struct {
	Dir        string
	Projection projecttrust.Projection
}

// gateGroupConfig evaluates every ancestor project group and keeps only the
// approved layers in effect; an unapproved group is approved interactively by
// applying commands, reported and left out by previews and other commands.
func gateGroupConfig(
	cmd *cobra.Command,
	ui loggerPrompterUI,
	paths configpaths.ConfigPaths,
) ([]approvedGroupLayer, error) {
	var layers []approvedGroupLayer
	for _, scope := range configpaths.ConfigScopesWithGroups(paths, "") {
		if scope.Kind != configpaths.ScopeGroup {
			continue
		}
		layer, keep, err := resolveGroupLayer(cmd, ui, scope.Dir)
		if err != nil {
			return nil, err
		}
		if keep {
			layers = append(layers, layer)
		}
	}
	return layers, nil
}

// resolveGroupLayer evaluates one ancestor project group and reports whether
// it stays in effect. An unapproved group is approved interactively by
// applying commands, reported and left out by previews and other commands.
func resolveGroupLayer(
	cmd *cobra.Command,
	ui loggerPrompterUI,
	groupDir string,
) (approvedGroupLayer, bool, error) {
	projection, err := projecttrust.ComputeGroup(groupDir)
	if err != nil {
		if commandAppliesProjectConfig(cmd) {
			return approvedGroupLayer{}, false, err
		}
		ui.Warn(fmt.Sprintf(
			"the project group config (%s) could not be read and is ignored for this command: %s",
			termio.EscapeControl(groupDir), termio.EscapeControl(err.Error()),
		))
		return approvedGroupLayer{}, false, nil
	}
	approval, _, _ := projecttrust.LoadGroupApproval(groupDir)
	decision := projecttrust.Evaluate(projection, approval)
	if decision.Approved {
		return approvedGroupLayer{Dir: groupDir, Projection: decision.Current}, true, nil
	}
	switch {
	case !commandAppliesProjectConfig(cmd):
		ui.Warn(projecttrust.IgnoredGroupWarning(decision, groupDir))
	case runoptions.ResolveMode(cmd).Previews():
		ui.Warn(projecttrust.RenderGroupChanges(decision, groupDir) +
			"\nIt needs your approval before a run uses it; this preview leaves it out.")
	default:
		if err := projecttrust.ApproveGroup(ui, groupDir, decision); err != nil {
			return approvedGroupLayer{}, false, err
		}
		return approvedGroupLayer{Dir: groupDir, Projection: decision.Current}, true, nil
	}
	return approvedGroupLayer{}, false, nil
}

// evaluateProjectConfig computes the project layer's projection and compares it
// with the checkout's approval.
func evaluateProjectConfig(paths configpaths.ConfigPaths, identity git.Identity) (projecttrust.Decision, error) {
	projection, err := projecttrust.Compute(projecttrust.Sources{
		ProjectConfigDir:    paths.ProjectConfigDirAbs(),
		CheckoutRoot:        identity.BindRoot,
		AgentConfigDirNames: allAgentConfigDirNames(),
	})
	if err != nil {
		return projecttrust.Decision{}, err
	}
	// An unreadable approval reads as none, so the change is asked for again.
	approval, _, _ := projecttrust.LoadApproval(identity.CheckoutSlug)
	return projecttrust.Evaluate(projection, approval), nil
}

// allAgentConfigDirNames lists every config dir name a registered agent reads
// from the project config dir, primary names and aliases.
func allAgentConfigDirNames() []string {
	var names []string
	for _, name := range agent.Names() {
		profile, _ := agent.Lookup(name)
		// A registered profile's names are valid by construction; an invalid one
		// fails the run where the agent config is resolved.
		dirNames, _ := agent.ConfigDirNames(profile)
		names = append(names, dirNames...)
	}
	return names
}

// commandAppliesProjectConfig reports whether cmd turns the project config into
// VM or image state: the root command (a run), run, shell, and the image build.
func commandAppliesProjectConfig(cmd *cobra.Command) bool {
	if !cmd.HasParent() {
		return true
	}
	switch cmd.Name() {
	case cmdRun, cmdShell, cmdBuild:
		return true
	default:
		return false
	}
}
