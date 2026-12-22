package main

import (
	"context"

	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// projectImageOperation ensures or builds the runner image for the resolved
// project key. bindRoot is the host directory bound at /workspace, which the
// image build needs so a configured CA file inside the agent-writable tree is
// rejected.
type projectImageOperation func(ctx context.Context, key state.Key, bindRoot string) (image.ImageInfo, error)

// prepareProjectImage resolves the project identity, runs the caller's image
// operation for the checkout key, and records the agent release the image bakes.
// A dry run returns the key without touching the image, since ensuring one could
// build it. A failed version record only warns: the next run reconciles from the
// image label.
func prepareProjectImage(
	ctx context.Context,
	agentName string,
	dryRun bool,
	ui termio.Logger,
	prepareImage projectImageOperation,
) (state.Key, image.ImageInfo, error) {
	identity, err := git.ResolveIdentity(".")
	if err != nil {
		return state.Key{}, image.ImageInfo{}, err
	}
	key := state.Key{Slug: identity.CheckoutSlug, Agent: agentName}
	if dryRun {
		return key, image.ImageInfo{}, nil
	}
	info, err := prepareImage(ctx, key, identity.BindRoot)
	if err != nil {
		return state.Key{}, image.ImageInfo{}, err
	}
	if err := state.RecordAgentVersion(key, info.AgentVersion); err != nil {
		ui.Warnf("could not persist the agent version: %v (continuing)", err)
	}
	return key, info, nil
}
