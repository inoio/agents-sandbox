package vm

import (
	"context"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// Provenance files baked into the image by the agent and docker blocks.
const (
	agentSourcePath  = "/etc/agents-sandbox/agent-source"
	dockerSourcePath = "/etc/agents-sandbox/docker-source"
)

// recordImageProvenance reads the image's install-provenance files on first
// boot and writes them into the project's HomeState, detecting and recording
// the installed agent version as the upgrade baseline for a tool-installed
// agent. It is a read-modify-write so the project's fingerprints and offered
// set survive, and a no-op when no state file exists: at that point home
// resolution has not landed, so creating a document here would persist
// home_volume: "". Failures are logged, never fatal.
//
// imageDigest is the digest of the image this boot runs. When the recorded
// state already describes that image and holds a version, the version command
// is skipped: the installed version cannot change without the image digest
// changing, and prepare persists the image label's release on every run.
func recordImageProvenance(
	ctx context.Context,
	k state.Key,
	a agent.Resolved,
	sb msb.Sandbox,
	imageDigest string,
	ui termio.Logger,
) {
	agentSource, err := sb.FS().ReadString(ctx, agentSourcePath)
	if err != nil {
		ui.Verbosef("no agent-source file in image (pre-provenance image); skipping")
		return
	}
	agentSource = strings.TrimSpace(agentSource)

	dockerSource, _ := sb.FS().ReadString(ctx, dockerSourcePath)
	dockerSource = strings.TrimSpace(dockerSource)

	detectedVersion, hasVersion := "", false
	if agentSource == state.AgentSourceTool && agentVersionNeedsDetection(k, imageDigest, ui) {
		detectedVersion, hasVersion = detectToolAgentVersion(ctx, a, sb, ui)
	}

	if writeErr := state.WithHomeState(k, func(hs *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		hs.AgentSource = agentSource
		hs.DockerSource = dockerSource
		if hasVersion {
			hs.AgentVersion = detectedVersion
		}
		return true, nil
	}); writeErr != nil {
		ui.Warnf("could not persist project state: %v (continuing)", writeErr)
	}
}

// agentVersionNeedsDetection reports whether this boot must run the profile's
// version command. A recorded version for the same image digest is reused: the
// tool-installed agent lives in the image, so its version cannot change without
// the image changing. An unreadable state is treated as needing detection, and
// its later write reports the error.
func agentVersionNeedsDetection(k state.Key, imageDigest string, ui termio.Logger) bool {
	if imageDigest == "" {
		return true
	}
	needed := true
	err := state.WithHomeState(k, func(hs *state.HomeState, exists bool) (bool, error) {
		if exists && hs.ImageDigest == imageDigest && hs.AgentVersion != "" {
			needed = false
		}
		return false, nil
	})
	if err != nil {
		return true
	}
	if !needed {
		ui.Verbosef("reusing recorded agent version for unchanged image")
	}
	return needed
}

// detectToolAgentVersion detects the installed agent version via the agent's
// VersionProvider. The bool reports success; on failure the caller keeps any
// previously recorded version. Failures are logged, never fatal.
func detectToolAgentVersion(ctx context.Context, a agent.Resolved, sb msb.Sandbox, ui termio.Logger) (string, bool) {
	provider := a.Version
	if provider == nil {
		return "", false
	}
	out, runErr := sb.Shell(ctx, provider.VersionCmd(), msb.ExecRequest{User: guest.DefaultUser})
	if runErr != nil {
		ui.Warnf("could not detect agent version: %v (continuing)", runErr)
		return "", false
	}
	version, parseErr := provider.ParseVersion(out.Stdout())
	if parseErr != nil {
		ui.Warnf("could not parse agent version: %v (continuing)", parseErr)
		return "", false
	}
	return version, true
}
