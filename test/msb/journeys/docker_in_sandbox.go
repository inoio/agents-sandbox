package journeys

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

const (
	dockerBuildScriptFile  = ".agents-sandbox-docker-build.sh"
	dockerBuildResultFile  = ".agents-sandbox-docker-build-result"
	dockerCLIProbeLogFile  = ".docker-cli-probes"
	dockerBuildPrompt      = "journeys build and run Docker inside the sandbox"
	dockerBuildResultLimit = 1024
)

// dockerProbeShadowScript renders the shadowing /usr/local/bin/docker shim. It
// records and refuses the CLI probe shapes the launcher used to run
// (`docker info` readiness and `docker ps -q`/`--quiet` on the last-client
// detach, including combined short flags such as `-aq`). Other invocations pass
// through to the real Docker CLI, so the journey's own build and run still
// exercise the engine.
func dockerProbeShadowScript(realDockerPath, logPath string) string {
	return `#!/bin/sh
probe=
case "$1" in
  info) probe=1 ;;
  ps)
    for arg in "$@"; do
      case "$arg" in
        -q*|--quiet|-[!-]*q*) probe=1 ;;
      esac
    done
    ;;
esac
if [ -n "$probe" ]; then
  printf '%s\n' "$*" >> ` + shellQuote(logPath) + `
  exit 97
fi
exec ` + shellQuote(realDockerPath) + ` "$@"
`
}

// dockerProbeShadowDockerfile embeds the shim as one printf line per script
// line so the Dockerfile stays a single portable RUN instruction.
func dockerProbeShadowDockerfile(realDockerPath, logPath string) []byte {
	scriptLines := strings.Split(strings.TrimSuffix(dockerProbeShadowScript(realDockerPath, logPath), "\n"), "\n")
	quotedLines := make([]string, len(scriptLines))
	for index, line := range scriptLines {
		quotedLines[index] = shellQuote(line)
	}
	return []byte(
		"FROM agents-sandbox/runner-base-docker:latest\n" +
			"LABEL " + driver.TestImageLabelKey + "=" + driver.TestImageLabelValue + "\n" +
			"USER root\n" +
			"RUN printf '%s\\n' " + strings.Join(quotedLines, " ") +
			" > /usr/local/bin/docker && chmod 0755 /usr/local/bin/docker\n",
	)
}

// dockerProbeShadowProjectDockerfile is the Docker-in-sandbox journey's project
// image: the managed Docker base with the shadowing /usr/local/bin/docker shim.
var dockerProbeShadowProjectDockerfile = dockerProbeShadowDockerfile(
	"/opt/agents-sandbox/bin/docker",
	"/workspace/"+dockerCLIProbeLogFile,
)

var dockerInSandboxJourney = Journey{
	Name:              "docker-in-sandbox",
	Harnesses:         []string{opencode2AgentName},
	Network:           hostNetwork,
	ProjectDockerfile: dockerProbeShadowProjectDockerfile,
	Steps: []Step{
		Given(StepOwnDockerProject("docker")),
		And(StepClearProjectFixture(dockerCLIProbeLogFile)),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepConfigureLauncherEnv()),
		And(StepPrepareDockerBuild()),
		When(StepLaunch("run", "--docker")),
		Then(StepWaitReady()),
		When(StepArmDockerBuildToolCall()),
		And(StepSendPrompt(dockerBuildPrompt)),
		Then(StepAssertStubServed()),
		And(StepAssertReplyShown()),
		And(StepAssertDockerBuildResult()),
		When(StepQuitToExit()),
		Then(StepAssertDockerCLINotProbed()),
	},
}

// StepAssertDockerCLINotProbed fails when the shadowing docker shim recorded a
// launcher probe call (`docker info` or `docker ps -q`) in the project.
func StepAssertDockerCLINotProbed() Step {
	return AsCheck(Step{
		Name: "the launcher never ran the guest docker CLI for its probes",
		Run: func(c *Context) error {
			//testenv:allow the host reads a bounded probe log from its project bind mount
			data, _, err := readProjectFixture(
				c.Root,
				c.ProjectDir(),
				dockerCLIProbeLogFile,
				projectFixtureReadLimit,
			)
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("read the docker CLI probe log: %w", err)
			}
			return fmt.Errorf("the launcher ran the guest docker CLI: %s", strings.TrimSpace(string(data)))
		},
	})
}

// dockerBuildScript builds a registry-free image containing the guest's own
// dockerd binary, runs it in a container, and writes a per-run result to the
// project only after the buildx plugin check, the BuildKit plain-build check,
// and both Docker operations succeed.
func dockerBuildScript(runID, guestProject string) string {
	image := "agents-sandbox-docker-" + runID
	resultPath := path.Join(guestProject, dockerBuildResultFile)
	return `#!/bin/sh
set -eu

build_context=$(mktemp -d)
trap 'rm -rf "$build_context"' EXIT
image=` + shellQuote(image) + `
legacy_warning=$(printf 'DEPRECATED: The legacy%s builder' '')

buildx_version=$(docker buildx version)
case "$buildx_version" in
  github.com/docker/buildx*) ;;
  *) printf 'unexpected docker buildx version output: %s\n' "$buildx_version" >&2; exit 1 ;;
esac

printf 'FROM scratch\nLABEL ` + driver.TestImageLabelKey + `=` + driver.TestImageLabelValue + `\nCOPY dockerd /dockerd\nCOPY extra /extra\n' > "$build_context/Dockerfile"
cp "$(command -v dockerd)" "$build_context/dockerd"
touch "$build_context/extra"
if ! build_output=$(docker build -t "$image" "$build_context" 2>&1); then
  printf '%s\n' "$build_output" >&2
  exit 1
fi
case "$build_output" in
  *"$legacy_warning"*) printf 'plain docker build used the legacy builder\n' >&2; exit 1 ;;
esac
version=$(docker run --rm "$image" /dockerd --version)
case "$version" in
  'Docker version '*) ;;
  *) printf 'unexpected Docker version output: %s\n' "$version" >&2; exit 1 ;;
esac
printf '%s\n%s\n' ` + shellQuote(runID) + ` "$version" > ` + shellQuote(resultPath) + `
printf '%s\n' "$version"
`
}

// StepPrepareDockerBuild removes any prior result and places a guest script in
// the host project. The run ID makes a previous VM result unable to satisfy the
// current journey.
func StepPrepareDockerBuild() Step {
	return Step{Name: "the host prepares a fresh Docker run ID and guest script", Run: func(c *Context) error {
		runID := dockerBuildRunID()
		if err := clearProjectFixture(c.Root, c.ProjectDir(), dockerBuildResultFile); err != nil {
			return err
		}
		guestProject, err := dockerGuestProjectPath(c)
		if err != nil {
			return err
		}
		if err := writeProjectFixture(
			c.Root,
			c.ProjectDir(),
			dockerBuildScriptFile,
			[]byte(dockerBuildScript(runID, guestProject)),
		); err != nil {
			return fmt.Errorf("write Docker build script into the project: %w", err)
		}
		c.dockerBuildRunID = runID
		return nil
	}}
}

// dockerBuildRunID is a random, lowercase run ID that is valid in a Docker image
// name.
func dockerBuildRunID() string {
	return strings.ToLower(rand.Text())
}

// StepArmDockerBuildToolCall makes the next model turn ask opencode2's bash
// tool to run the guest script.
func StepArmDockerBuildToolCall() Step {
	return Step{Name: "the stub asks opencode2 to run the guest Docker script", Run: func(c *Context) error {
		if c.Stub == nil {
			return errors.New("no stub provider on the context; seed it first")
		}
		if c.Agent != opencode2AgentName {
			return fmt.Errorf("the Docker journey has no tool-call adapter for %s", c.Agent)
		}
		if c.dockerBuildRunID == "" {
			return errors.New("no Docker run ID; prepare the guest script first")
		}
		guestProject, err := dockerGuestProjectPath(c)
		if err != nil {
			return err
		}
		c.Stub.ScriptToolCall(ToolCall{
			Name: "bash",
			Arguments: mustJSON(map[string]string{
				"command":     "sh " + shellQuote(path.Join(guestProject, dockerBuildScriptFile)),
				"description": "Build and run the Docker smoke image inside the VM",
			}),
		})
		return nil
	}}
}

func dockerGuestProjectPath(c *Context) (string, error) {
	identity, err := journeyIdentity(c)
	if err != nil {
		return "", err
	}
	projectDir, err := filepath.EvalSymlinks(c.ProjectDir())
	// gomutants:disable-next-line BRANCH_IF reason="journeyIdentity just resolved the same path, so only a concurrent removal fails here"
	if err != nil {
		return "", fmt.Errorf("resolve Docker journey project %s: %w", c.ProjectDir(), err)
	}
	return dockerGuestProjectPathFor(identity.BindRoot, projectDir)
}

func dockerGuestProjectPathFor(bindRoot, projectDir string) (string, error) {
	relativeProject, err := filepath.Rel(bindRoot, projectDir)
	if err != nil {
		return "", fmt.Errorf("relate Docker journey project %s to bind root %s: %w", projectDir, bindRoot, err)
	}
	if !filepath.IsLocal(relativeProject) {
		return "", fmt.Errorf("docker journey project %s is outside bind root %s", projectDir, bindRoot)
	}
	return path.Join(guestWorkspace, filepath.ToSlash(relativeProject)), nil
}

// StepAssertDockerBuildResult waits for the VM's script to report a Docker
// version on the host bind mount, then checks that the result belongs to this
// run.
func StepAssertDockerBuildResult() Step {
	return stepAssertDockerBuildResult(scaled(stubTurnTimeout))
}

func stepAssertDockerBuildResult(budget time.Duration) Step {
	return AsCheck(Step{
		Name: "the guest Docker image ran and reported its version to the host",
		Run: func(c *Context) error {
			if c.dockerBuildRunID == "" {
				return errors.New("no Docker run ID; prepare the guest script first")
			}
			resultPath := filepath.Join(c.ProjectDir(), dockerBuildResultFile)
			var result []byte
			if err := pollUntil(budget, stubPollInterval, func() (bool, error) {
				//testenv:allow the host reads a bounded result from its project bind mount
				data, _, err := readProjectFixture(
					c.Root,
					c.ProjectDir(),
					dockerBuildResultFile,
					dockerBuildResultLimit,
				)
				if errors.Is(err, os.ErrNotExist) {
					return false, nil
				}
				if err != nil {
					// gomutants:disable-next-line RETURN_TRUE reason="pollUntil returns a check error whatever done reports"
					return false, fmt.Errorf("read Docker result from the project: %w", err)
				}
				result = data
				return true, nil
			}, func() error {
				return fmt.Errorf("the VM wrote no Docker result to %s within %s", resultPath, budget)
			}); err != nil {
				return err
			}
			return dockerResultProblem(result, c.dockerBuildRunID)
		},
	})
}

func dockerResultProblem(result []byte, expectedRunID string) error {
	lines := strings.Split(strings.TrimSpace(string(result)), "\n")
	if expectedRunID == "" {
		return errors.New("expected Docker run ID is empty")
	}
	if len(lines) != 2 {
		return fmt.Errorf("docker result has %d lines, want the run ID and version", len(lines))
	}
	if lines[0] != expectedRunID {
		return fmt.Errorf("docker result run ID %q does not match current run %q", lines[0], expectedRunID)
	}
	if !strings.HasPrefix(lines[1], "Docker version ") {
		return fmt.Errorf("docker result %q does not contain a Docker version", lines[1])
	}
	return nil
}
