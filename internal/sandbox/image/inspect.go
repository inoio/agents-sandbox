package image

import (
	"context"
	"fmt"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
)

// runnerImageState is the inspected state of an existing runner image,
// carrying both the identity labels the build decision compares and the image
// data ImageInfo is built from.
type runnerImageState struct {
	Present      bool
	DockerfileID string
	Labels       map[string]string
	ImageID      string
	Env          map[string]string
}

// inspectRunnerImage reads the runner image's identity labels and config,
// treating any inspection error as an absent image so planning can rebuild.
func inspectRunnerImage(ctx context.Context, dclient docker.Client, rTag string) runnerImageState {
	state, _ := inspectRunnerImageChecked(ctx, dclient, rTag)
	return state
}

// inspectRunnerImageChecked reads the runner image's identity labels and
// config. A not-found image or one without config is reported as absent; any
// other inspection error is returned wrapped so callers that must not overwrite
// a tag fail closed.
func inspectRunnerImageChecked(
	ctx context.Context,
	dclient docker.Client,
	rTag string,
) (runnerImageState, error) {
	inspect, err := dclient.ImageInspect(ctx, rTag)
	if err != nil {
		if docker.IsNotFound(err) {
			return runnerImageState{}, nil
		}
		return runnerImageState{}, fmt.Errorf("inspect runner image %s: %w", rTag, err)
	}
	if inspect.Config == nil {
		return runnerImageState{}, nil
	}
	labels := inspect.Config.Labels
	return runnerImageState{
		Present:      true,
		DockerfileID: labels[dockerfileIDLabelKey],
		Labels:       labels,
		ImageID:      inspect.ID,
		Env:          parseImageEnv(inspect.Config.Env),
	}, nil
}

// ExistingAgentVersion reports the agent release baked into an existing runner
// image for the project, read from its identity label. It is a local, no-network
// probe used to recover the upgrade baseline when the project's recorded
// agent_version is missing (e.g. the run after the updater.yaml migration
// dropped the global current_version). It returns false when the image is
// absent, predates the label, or carries a non-release sentinel
// (none / user-provided).
func ExistingAgentVersion(ctx context.Context, dclient docker.Client, projectSlug, agentName string) (string, bool) {
	state := inspectRunnerImage(ctx, dclient, runnerTag(projectSlug, agentName))
	if !state.Present {
		return "", false
	}
	version := agentReleaseFromLabels(state.Labels)
	return version, version != ""
}

// RunnerImagePresent reports whether the project's runner image tag exists
// locally, independent of whether it carries a release version label.
func RunnerImagePresent(ctx context.Context, dclient docker.Client, projectSlug, agentName string) bool {
	return inspectRunnerImage(ctx, dclient, runnerTag(projectSlug, agentName)).Present
}

// agentReleaseFromLabels returns the release the image labels report, or "" for
// a missing or non-release sentinel.
func agentReleaseFromLabels(labels map[string]string) string {
	version := labels[agentVersionLabelKey]
	if version == identityNone || version == userProvidedImageIdentity {
		return ""
	}
	return version
}

// buildDecision decides whether the runner image must be rebuilt, and the
// reasons it is out of date. A forced build short-circuits so no image inspect
// is made. Under NoRebuild a present image is reused, and the reasons that
// would have rebuilt it are still returned so the caller can name them. The
// inspected state is returned so callers describing the existing image use the
// same read as the decision instead of inspecting the tag again. Inspection
// errors are treated as an absent image; use buildDecisionChecked when the
// decision gates publication.
func buildDecision(
	ctx context.Context,
	dclient docker.Client,
	rTag string,
	buildOpts BuildOptions,
	dockerfileID string,
	identity imageIdentity,
) (bool, []string, runnerImageState) {
	if buildOpts.Force {
		return true, []string{"forced by --rebuild"}, runnerImageState{}
	}
	state := inspectRunnerImage(ctx, dclient, rTag)
	needsBuild, reasons := buildDecisionFromState(state, buildOpts, dockerfileID, identity)
	return needsBuild, reasons, state
}

// buildDecisionChecked is buildDecision with inspection errors returned rather
// than treated as an absent image, for callers that must not publish over a tag
// whose current state they could not establish.
func buildDecisionChecked(
	ctx context.Context,
	dclient docker.Client,
	rTag string,
	buildOpts BuildOptions,
	dockerfileID string,
	identity imageIdentity,
) (bool, []string, runnerImageState, error) {
	if buildOpts.Force {
		return true, []string{"forced by --rebuild"}, runnerImageState{}, nil
	}
	state, err := inspectRunnerImageChecked(ctx, dclient, rTag)
	if err != nil {
		return false, nil, runnerImageState{}, err
	}
	needsBuild, reasons := buildDecisionFromState(state, buildOpts, dockerfileID, identity)
	return needsBuild, reasons, state, nil
}

// buildDecisionFromState applies the NoRebuild reuse rule to an inspected
// runner image state and returns whether a build is needed and why.
func buildDecisionFromState(
	state runnerImageState,
	buildOpts BuildOptions,
	dockerfileID string,
	identity imageIdentity,
) (bool, []string) {
	needsBuild, reasons := buildReasons(state, dockerfileID, identity)
	if buildOpts.NoRebuild && state.Present {
		return false, reasons
	}
	return needsBuild, reasons
}

// buildReasons explains why the runner image must be rebuilt. A differing
// dockerfile-id names the changed source components; host-dependent components,
// which the dockerfile-id leaves out, are compared on their own. No reasons
// means the current inputs are already baked, so no build is needed.
func buildReasons(state runnerImageState, dockerfileID string, identity imageIdentity) (bool, []string) {
	if !state.Present {
		return true, []string{"runner image not present locally"}
	}
	var reasons []string
	if state.DockerfileID != dockerfileID {
		reasons = changedIdentityReasons(state.Labels, identity)
		if len(reasons) == 0 {
			reasons = []string{"runner image content changed (tool version or legacy image)"}
		}
	}
	reasons = append(reasons, changedHostReasons(state.Labels, identity)...)
	return len(reasons) > 0, reasons
}

// changedHostReasons lists the host-dependent identity components that differ
// from the image's recorded labels. An unknown value on either side is not a
// change: an image without the label has nothing to compare against, and a
// base image that is not cached locally (e.g. pruned) says nothing about a
// newer base, so the decision must not pull to find out.
func changedHostReasons(labels map[string]string, identity imageIdentity) []string {
	var reasons []string
	if recorded, ok := labels[userLabelKey]; ok && recorded != identity.User {
		reasons = append(reasons, "host user uid/gid changed")
	}
	if recorded, ok := labels[baseLabelKey]; ok && identity.BaseImage != "" && recorded != identity.BaseImage {
		reasons = append(reasons, "base image updated")
	}
	return reasons
}

// changedIdentityReasons lists the identity components that differ from the
// image's recorded labels. It returns nil when the image predates the component
// labels, leaving the caller to report a generic content change.
func changedIdentityReasons(labels map[string]string, identity imageIdentity) []string {
	if !hasIdentityLabels(labels) {
		return nil
	}
	var reasons []string
	if labels[projectDockerfileHashLabelKey] != identity.ProjectDockerfileHash {
		reasons = append(reasons, "project Dockerfile changed")
	}
	if labels[agentVersionLabelKey] != identity.AgentVersion {
		reasons = append(reasons, "agent version changed")
	}
	if labels[dockerLabelKey] != identity.Docker {
		reasons = append(reasons, "docker-in-docker changed")
	}
	if recordedComposeLabel(labels) != identity.Compose {
		reasons = append(reasons, "docker-compose changed")
	}
	return reasons
}

// recordedComposeLabel returns the image's Compose capability label, treating a
// missing label as the pre-label image's Compose-off state.
func recordedComposeLabel(labels map[string]string) string {
	value, ok := labels[composeLabelKey]
	if !ok {
		return "false"
	}
	return value
}

// hasIdentityLabels reports whether the image carries any identity component
// labels, distinguishing a legacy image from one with changed components.
func hasIdentityLabels(labels map[string]string) bool {
	for _, key := range []string{
		projectDockerfileHashLabelKey, agentVersionLabelKey, dockerLabelKey, composeLabelKey,
	} {
		if _, ok := labels[key]; ok {
			return true
		}
	}
	return false
}

// readImageInfoFromDocker returns the image env map by inspecting the Docker
// image. The loaded microsandbox image is a passthrough of the Docker image, so
// reading from Docker is equivalent to reading from microsandbox and avoids
// requiring the image to be loaded first.
func readImageInfoFromDocker(ctx context.Context, dclient docker.Client, rTag string) (map[string]string, error) {
	inspect, err := dclient.ImageInspect(ctx, rTag)
	if err != nil {
		return nil, err
	}
	if inspect.Config == nil {
		//nolint:nilnil // a missing config means no env, which is not an error
		return nil, nil
	}
	return parseImageEnv(inspect.Config.Env), nil
}

func parseImageEnv(envs []string) map[string]string {
	out := make(map[string]string, len(envs))
	for _, e := range envs {
		if i := strings.Index(e, "="); i > 0 {
			out[e[:i]] = e[i+1:]
		}
	}
	return out
}
