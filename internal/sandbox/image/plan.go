package image

import (
	"context"
	"fmt"
	"slices"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// ImagePlan is the snapshot of one runner-image plan: the desired tag, agent
// version, and source signature, the local build decision, and the current
// image when the tag exists. The unexported snapshot fields carry the approved
// build inputs so BuildImage can materialize the planned image without
// re-reading caller-supplied inputs.
type ImagePlan struct {
	Tag          string
	AgentName    string
	AgentVersion string
	DockerfileID string
	NeedsBuild   bool
	Reasons      []string
	Current      ImageInfo
	HasCurrent   bool

	buildPlan   buildPlan
	buildOpts   BuildOptions
	agent       agent.Agent
	projectSlug string
}

// PlanImage resolves or defer-resolves the target agent version, renders the
// runner Dockerfile, computes its source signature and content identity, and
// inspects the local Docker tag. It performs no build and no network access
// unless a build is required for a deferred version resolution. Current carries
// the existing image when the tag is present, even if it is stale.
func PlanImage(
	ctx context.Context,
	dclient docker.Client,
	a agent.Agent,
	projectDockerfile []byte,
	projectSlug string,
	buildOpts BuildOptions,
	ui termio.Logger,
) (ImagePlan, error) {
	project := parseProjectDockerfile(projectDockerfile)
	EmitDockerfileDiagnostics(ui, project.diagnostics(buildOpts.Docker))

	agentVersion, identityVersion, deferResolve := initialBuildVersions(buildOpts)
	if !deferResolve {
		resolved, err := buildOpts.resolveAgentVersion(ctx, a, agentVersion)
		if err != nil {
			return ImagePlan{}, fmt.Errorf("resolve agent version: %w", err)
		}
		agentVersion, identityVersion = resolved, resolved
	}

	plan, rTag, needsBuild, reasons, err := planRunnerImage(
		ctx, dclient, a, project, projectSlug, agentVersion, identityVersion, buildOpts,
	)
	if err != nil {
		return ImagePlan{}, fmt.Errorf("render Dockerfile: %w", err)
	}

	if needsBuild && deferResolve {
		resolved, resolveErr := buildOpts.resolveAgentVersion(ctx, a, "")
		if resolveErr != nil {
			return ImagePlan{}, fmt.Errorf("resolve agent version: %w", resolveErr)
		}
		agentVersion, identityVersion = resolved, resolved
		// Re-render so the resolved version becomes the agent stage's ARG
		// default (the deferred render above had no version).
		plan = validBuildPlan(a, project, buildOpts.Docker, agentVersion, identityVersion)
	}
	plan.rendered = slices.Clone(plan.rendered)
	logBuildDecision(ui, rTag, needsBuild, reasons, a.Name(), agentVersion, buildOpts.AgentVersion)

	current, hasCurrent := inspectCurrentImage(ctx, dclient, rTag, projectSlug, a.Name())
	return ImagePlan{
		Tag:          rTag,
		AgentName:    a.Name(),
		AgentVersion: agentVersion,
		DockerfileID: plan.dockerfileID,
		NeedsBuild:   needsBuild,
		Reasons:      reasons,
		Current:      current,
		HasCurrent:   hasCurrent,
		buildPlan:    plan,
		buildOpts:    cloneBuildOptions(buildOpts),
		agent:        a,
		projectSlug:  projectSlug,
	}, nil
}

// BuildImage materializes plan under the key's runner-image build lock. It
// re-runs the build decision against the snapshot's tag, source signature, and
// identity so a concurrent builder that already made the image current is
// reused instead of built again; otherwise it builds the snapshot and returns
// the inspected ImageInfo.
func BuildImage(ctx context.Context, dclient docker.Client, plan ImagePlan, ui termio.Progress) (ImageInfo, error) {
	release, err := state.AcquireImageBuildLock(state.Key{Slug: plan.projectSlug, Agent: plan.AgentName})
	if err != nil {
		return ImageInfo{}, fmt.Errorf("acquire image build lock: %w", err)
	}
	defer release()

	needsBuild, _ := buildDecision(
		ctx,
		dclient,
		plan.Tag,
		plan.buildOpts,
		plan.buildPlan.dockerfileID,
		plan.buildPlan.identity,
	)
	if needsBuild {
		if buildErr := buildFromPlan(
			ctx, dclient, plan.agent, plan.buildPlan, plan.Tag, plan.buildOpts, ui,
		); buildErr != nil {
			return ImageInfo{}, buildErr
		}
	}
	return inspectBuiltImage(ctx, dclient, plan.Tag, plan.projectSlug, plan.AgentName, plan.DockerfileID, ui)
}

// inspectCurrentImage reads the existing runner image's ImageInfo without
// treating an absent or unreadable tag as an error, matching the build
// decision's local probe.
func inspectCurrentImage(
	ctx context.Context,
	dclient docker.Client,
	rTag, projectSlug, agentName string,
) (ImageInfo, bool) {
	inspect, err := dclient.ImageInspect(ctx, rTag)
	if err != nil || inspect.Config == nil {
		return ImageInfo{}, false
	}
	labels := inspect.Config.Labels
	identity := naming.ImageIdentity{
		Slug:      projectSlug,
		Agent:     agentName,
		ContentID: imageContentID(inspect.ID),
	}
	return ImageInfo{
		DockerTag:    rTag,
		Ref:          identity.Ref(),
		Identity:     identity,
		Digest:       inspect.ID,
		DockerfileID: labels[dockerfileIDLabelKey],
		Env:          parseImageEnv(inspect.Config.Env),
		AgentVersion: agentReleaseFromLabels(labels),
	}, true
}

// inspectBuiltImage inspects the materialized runner image and builds its
// ImageInfo from the Docker image config and labels.
func inspectBuiltImage(
	ctx context.Context,
	dclient docker.Client,
	rTag, projectSlug, agentName, dockerfileID string,
	ui termio.Logger,
) (ImageInfo, error) {
	inspect, err := dclient.ImageInspect(ctx, rTag)
	if err != nil {
		return ImageInfo{}, fmt.Errorf("cannot inspect built image: %w", err)
	}
	imageDigest := inspect.ID
	ui.Verbosef("image %s (digest %s)", rTag, imageDigest)

	var bakedVersion string
	if inspect.Config != nil {
		bakedVersion = agentReleaseFromLabels(inspect.Config.Labels)
	}
	env, err := readImageInfoFromDocker(ctx, dclient, rTag)
	if err != nil {
		return ImageInfo{}, fmt.Errorf("inspect built image: %w", err)
	}
	identity := naming.ImageIdentity{
		Slug:      projectSlug,
		Agent:     agentName,
		ContentID: imageContentID(imageDigest),
	}
	return ImageInfo{
		DockerTag:    rTag,
		Ref:          identity.Ref(),
		Identity:     identity,
		Digest:       imageDigest,
		DockerfileID: dockerfileID,
		Env:          env,
		AgentVersion: bakedVersion,
	}, nil
}

// cloneBuildOptions copies a plan's build options so later caller mutation
// cannot change the approved build snapshot.
func cloneBuildOptions(buildOpts BuildOptions) BuildOptions {
	buildOpts.CacheFrom = slices.Clone(buildOpts.CacheFrom)
	buildOpts.CacheTo = slices.Clone(buildOpts.CacheTo)
	buildOpts.BuildCACertificates = slices.Clone(buildOpts.BuildCACertificates)
	return buildOpts
}
