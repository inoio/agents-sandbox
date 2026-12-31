package image

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// ErrBackgroundImageSuperseded reports that a deferred background materializer
// declined to publish its captured plan because the stable Docker tag changed
// to another image after the plan was made.
var ErrBackgroundImageSuperseded = errors.New("background image target superseded by a newer published image")

// errBuiltImageInspectionFailed marks a failure after the Docker build itself
// completed and moved the stable tag: the completed build must be preserved for
// adoption rather than treated as a failed build.
var errBuiltImageInspectionFailed = errors.New("built image inspection failed")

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
	// deferred marks a background materializer plan, whose publication must not
	// overwrite a tag another builder changed after this plan was captured.
	deferred bool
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

	plan, rTag, needsBuild, reasons, inspected, err := planRunnerImage(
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

	// A forced decision short-circuits before inspecting; read the current tag
	// only to describe an existing image. Every other path uses the decision's
	// own inspect, so a reuse decision and its Current image are one read.
	currentState := inspected
	if buildOpts.Force {
		currentState = inspectRunnerImage(ctx, dclient, rTag)
	}
	var current ImageInfo
	if currentState.Present {
		current = imageInfoFromInspection(
			rTag,
			projectSlug,
			a.Name(),
			currentState.DockerfileID,
			currentState.ImageID,
			currentState.Labels,
			currentState.Env,
		)
	}
	return ImagePlan{
		Tag:          rTag,
		AgentName:    a.Name(),
		AgentVersion: agentVersion,
		DockerfileID: plan.dockerfileID,
		NeedsBuild:   needsBuild,
		Reasons:      reasons,
		Current:      current,
		HasCurrent:   currentState.Present,
		buildPlan:    plan,
		buildOpts:    cloneBuildOptions(buildOpts),
		agent:        a,
		projectSlug:  projectSlug,
		deferred:     false,
	}, nil
}

// BuildImage materializes plan under the key's runner-image build lock. It
// re-runs the build decision against the snapshot's tag, source signature, and
// identity so a concurrent builder that already made the image current is
// reused instead of built again; otherwise it builds the snapshot and returns
// the inspected ImageInfo.
func BuildImage(ctx context.Context, dclient docker.Client, plan ImagePlan, ui termio.Progress) (ImageInfo, error) {
	release, err := state.AcquireImageBuildLock(ctx, state.Key{Slug: plan.projectSlug, Agent: plan.AgentName})
	if err != nil {
		return ImageInfo{}, fmt.Errorf("acquire image build lock: %w", err)
	}
	defer release()

	// Refresh base provenance under the lock so the recheck sees the current
	// local base rather than the one captured when the plan was made. The
	// approved rendered Dockerfile stays unchanged.
	plan.buildPlan.identity.BaseImage = localBaseImage(
		ctx, dclient, baseImageRef(plan.buildPlan.rendered),
	)
	needsBuild, reasons, current, decisionErr := buildDecisionChecked(
		ctx,
		dclient,
		plan.Tag,
		plan.buildOpts,
		plan.buildPlan.dockerfileID,
		plan.buildPlan.identity,
	)
	if decisionErr != nil {
		return ImageInfo{}, fmt.Errorf("recheck runner image %s: %w", plan.Tag, decisionErr)
	}
	if needsBuild && plan.deferred && tagChangedSincePlan(plan, current) {
		return ImageInfo{}, fmt.Errorf("build background image %s: %w", plan.Tag, ErrBackgroundImageSuperseded)
	}
	logBuildDecision(ui, plan.Tag, needsBuild, reasons, plan.AgentName, plan.AgentVersion, plan.buildOpts.AgentVersion)
	if needsBuild {
		if buildErr := buildFromPlan(
			ctx, dclient, plan.agent, plan.buildPlan, plan.Tag, plan.buildOpts, ui,
		); buildErr != nil {
			return ImageInfo{}, buildErr
		}
	}
	info, inspectErr := inspectBuiltImage(
		ctx, dclient, plan.Tag, plan.projectSlug, plan.AgentName, plan.DockerfileID, ui,
	)
	if inspectErr != nil {
		if needsBuild {
			return ImageInfo{}, fmt.Errorf("%w: %w", errBuiltImageInspectionFailed, inspectErr)
		}
		return ImageInfo{}, inspectErr
	}
	return info, nil
}

// tagChangedSincePlan reports whether the local tag now holds an image other
// than the one the deferred plan recorded as current. A concurrent build moved
// the tag, so publishing this older plan would overwrite that newer target.
func tagChangedSincePlan(plan ImagePlan, current runnerImageState) bool {
	if !current.Present {
		return false
	}
	baseline := plan.Current.Digest
	if baseline == "" {
		baseline = plan.Current.DockerfileID
	}
	if baseline == "" {
		// The plan had no baseline tag; a tag present now was published after
		// the plan was captured, so publishing this older target would overwrite it.
		return true
	}
	published := current.ImageID
	if published == "" {
		published = current.DockerfileID
	}
	return published != "" && published != baseline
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

	env, err := readImageInfoFromDocker(ctx, dclient, rTag)
	if err != nil {
		return ImageInfo{}, fmt.Errorf("inspect built image: %w", err)
	}
	var labels map[string]string
	if inspect.Config != nil {
		labels = inspect.Config.Labels
	}
	return imageInfoFromInspection(
		rTag, projectSlug, agentName, dockerfileID, imageDigest, labels, env,
	), nil
}

// imageInfoFromInspection assembles ImageInfo from the inspected Docker image
// fields, deriving the content-addressed identity and baked release label.
func imageInfoFromInspection(
	rTag, projectSlug, agentName, dockerfileID, imageID string,
	labels, env map[string]string,
) ImageInfo {
	identity := naming.ImageIdentity{
		Slug:      projectSlug,
		Agent:     agentName,
		ContentID: imageContentID(imageID),
	}
	return ImageInfo{
		DockerTag:            rTag,
		Ref:                  identity.Ref(),
		Identity:             identity,
		Digest:               imageID,
		DockerfileID:         dockerfileID,
		Env:                  env,
		AgentVersion:         agentReleaseFromLabels(labels),
		GuestHelperSupported: guestHelperSupported(labels),
	}
}

// guestHelperSupported reports whether the image labels mark the protected guest
// helper with the filesystem verbs, Unix-socket HTTP probes, JSON-array
// counting, and home manifest generation.
func guestHelperSupported(labels map[string]string) bool {
	return labels[guestHelperLabelKey] == guestHelperLabelValue
}

// cloneBuildOptions copies a plan's build options so later caller mutation
// cannot change the approved build snapshot.
func cloneBuildOptions(buildOpts BuildOptions) BuildOptions {
	buildOpts.CacheFrom = slices.Clone(buildOpts.CacheFrom)
	buildOpts.CacheTo = slices.Clone(buildOpts.CacheTo)
	buildOpts.BuildCACertificates = slices.Clone(buildOpts.BuildCACertificates)
	return buildOpts
}
