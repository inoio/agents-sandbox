package journeys

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

const dockerTestRunID = "0123456789abcdef0123456789abcdef"

func TestDockerBuildRunIDIsAFreshImageNameComponent(t *testing.T) {
	t.Parallel()
	first, second := dockerBuildRunID(), dockerBuildRunID()
	if !dockerRunIDPattern.MatchString(first) {
		t.Errorf("dockerBuildRunID() = %q, want lowercase base32 text", first)
	}
	if first == second {
		t.Errorf("dockerBuildRunID() returned %q twice, want a fresh ID per run", first)
	}
}

var dockerRunIDPattern = regexp.MustCompile(`^[a-z2-7]{26}$`)

func TestDockerBuildScriptRunsDockerBeforeWritingItsResult(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		buildOutput  string
		buildxOutput string
		buildExit    int
		buildxExit   int
		runExit      int
		wantError    bool
	}{
		{name: "build and run succeed"},
		{name: "build fails", buildExit: 17, wantError: true},
		{name: "container fails", runExit: 19, wantError: true},
		{
			name:        "legacy builder warning fails the journey",
			buildOutput: "DEPRECATED: The legacy builder is deprecated and will be removed in a future release\n",
			wantError:   true,
		},
		{name: "buildx failure fails the journey", buildxExit: 13, wantError: true},
		{name: "unexpected buildx output fails the journey", buildxOutput: "not buildx\n", wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			workspace := t.TempDir()
			bin := t.TempDir()
			tmpDir := filepath.Join(workspace, "tmp")
			if err := os.Mkdir(tmpDir, 0o750); err != nil {
				t.Fatal(err)
			}
			callsPath := filepath.Join(t.TempDir(), "docker-calls")
			writeDockerScriptTool(t, filepath.Join(bin, "dockerd"), "#!/bin/sh\nexit 0\n")
			writeDockerScriptTool(t, filepath.Join(bin, "docker"), `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$DOCKER_CALLS"
case "$1" in
  build)
    context="$4"
    test -f "$context/Dockerfile"
    test -f "$context/dockerd"
    test -f "$context/extra"
    printf '%s' "${DOCKER_BUILD_OUTPUT:-}"
    exit "$DOCKER_BUILD_EXIT"
    ;;
  buildx)
    test "$2" = version
    if test "${DOCKER_BUILDX_EXIT:-0}" -ne 0; then
      exit "$DOCKER_BUILDX_EXIT"
    fi
    printf '%s\n' "${DOCKER_BUILDX_OUTPUT:-github.com/docker/buildx v0.39.1 unit-test}"
    ;;
  run)
    test "$2" = --rm
    test "$4" = /dockerd
    test "$5" = --version
    if test "$DOCKER_RUN_EXIT" -ne 0; then
      exit "$DOCKER_RUN_EXIT"
    fi
    printf 'Docker version 29.7.2, build unit-test\n'
    ;;
  *)
    printf 'unexpected docker command: %s\n' "$*" >&2
    exit 91
    ;;
esac
`)

			buildxOutput := test.buildxOutput
			if buildxOutput == "" {
				buildxOutput = "github.com/docker/buildx v0.39.1 unit-test\n"
			}
			//testenv:allow executes the guest script with fake tools in a temporary workspace
			command := exec.Command("/bin/sh", "-c", dockerBuildScript(dockerTestRunID, workspace))
			command.Env = []string{
				"PATH=" + bin + ":/usr/bin:/bin",
				"TMPDIR=" + tmpDir,
				"DOCKER_CALLS=" + callsPath,
				"DOCKER_BUILD_OUTPUT=" + test.buildOutput,
				"DOCKER_BUILDX_OUTPUT=" + buildxOutput,
				"DOCKER_BUILD_EXIT=" + strconv.Itoa(test.buildExit),
				"DOCKER_BUILDX_EXIT=" + strconv.Itoa(test.buildxExit),
				"DOCKER_RUN_EXIT=" + strconv.Itoa(test.runExit),
			}
			output, err := command.CombinedOutput()
			if (err != nil) != test.wantError {
				t.Fatalf("script error = %v, wantError %t; output:\n%s", err, test.wantError, output)
			}
			if entries, err := os.ReadDir(tmpDir); err != nil || len(entries) != 0 {
				t.Errorf("guest script left build-context entries %v (read error %v)", entries, err)
			}

			resultPath := filepath.Join(workspace, dockerBuildResultFile)
			result, readErr := os.ReadFile(resultPath)
			if test.wantError {
				if !os.IsNotExist(readErr) {
					t.Fatalf("result read error = %v, want no result file", readErr)
				}
				return
			}
			if readErr != nil {
				t.Fatalf("read Docker result: %v", readErr)
			}
			if got, want := string(result), dockerTestRunID+"\nDocker version 29.7.2, build unit-test\n"; got != want {
				t.Errorf("Docker result = %q, want %q", got, want)
			}
			if err := dockerResultProblem(result, dockerTestRunID); err != nil {
				t.Errorf("dockerResultProblem(valid result) = %v", err)
			}
			calls, err := os.ReadFile(callsPath)
			if err != nil {
				t.Fatalf("read Docker calls: %v", err)
			}
			lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
			if len(lines) != 3 || lines[0] != "buildx version" ||
				!strings.HasPrefix(lines[1], "build -t agents-sandbox-docker-"+dockerTestRunID+" ") ||
				lines[2] != "run --rm agents-sandbox-docker-"+dockerTestRunID+" /dockerd --version" {
				t.Errorf("Docker calls = %q, want buildx version, one build, then one container run", lines)
			}
		})
	}
}

func writeDockerScriptTool(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o700); err != nil {
		t.Fatalf("write fake tool %s: %v", path, err)
	}
}

func TestDockerResultProblemRejectsStaleAndMalformedResults(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		content     string
		wantErrText string
	}{
		{name: "current Docker version", content: dockerTestRunID + "\nDocker version 29.7.2, build unit-test\n"},
		{
			name:        "stale run",
			content:     "ffffffffffffffffffffffffffffffff\nDocker version 29.7.2, build unit-test\n",
			wantErrText: `run ID "ffffffffffffffffffffffffffffffff" does not match`,
		},
		{
			name:        "not a Docker version",
			content:     dockerTestRunID + "\nversion unknown\n",
			wantErrText: `"version unknown" does not contain a Docker version`,
		},
		{name: "extra lines", content: dockerTestRunID + "\nDocker version 29.7.2\nextra\n", wantErrText: "has 3 lines"},
		{name: "missing version", content: dockerTestRunID + "\n", wantErrText: "has 1 lines"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			err := dockerResultProblem([]byte(test.content), dockerTestRunID)
			if test.wantErrText == "" && err != nil {
				t.Errorf("dockerResultProblem() = %v, want none", err)
			}
			if test.wantErrText != "" && (err == nil || !strings.Contains(err.Error(), test.wantErrText)) {
				t.Errorf("dockerResultProblem() = %v, want it to contain %q", err, test.wantErrText)
			}
		})
	}
	if err := dockerResultProblem(
		[]byte(dockerTestRunID+"\nDocker version 29.7.2\n"),
		"",
	); err == nil ||
		err.Error() != "expected Docker run ID is empty" {
		t.Fatalf("empty expected run ID error = %v, want the empty-ID refusal", err)
	}
}

//testenv:allow the journey prepares only its temporary project and HOME
func TestStepPrepareDockerBuildCreatesFreshScriptAndRunID(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	resultPath := filepath.Join(project, dockerBuildResultFile)
	if err := os.WriteFile(resultPath, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := &Context{TB: t, Root: project, Project: project}

	if err := StepPrepareDockerBuild().Run(ctx); err != nil {
		t.Fatalf("StepPrepareDockerBuild: %v", err)
	}
	if !dockerRunIDPattern.MatchString(ctx.dockerBuildRunID) {
		t.Fatalf("docker build run ID %q is not a fresh lowercase run ID", ctx.dockerBuildRunID)
	}
	if _, err := os.Stat(resultPath); !os.IsNotExist(err) {
		t.Fatalf("prior Docker result still exists (stat error %v)", err)
	}
	script, err := os.ReadFile(filepath.Join(project, dockerBuildScriptFile))
	if err != nil {
		t.Fatalf("read Docker script: %v", err)
	}
	if got, want := string(script), dockerBuildScript(ctx.dockerBuildRunID, guestWorkspace); got != want {
		t.Errorf("prepared script = %q, want %q", got, want)
	}
}

func TestStepPrepareDockerBuildDoesNotFollowAStaleScriptSymlink(t *testing.T) {
	t.Parallel()
	outer := t.TempDir()
	project := filepath.Join(outer, "project")
	if err := os.Mkdir(project, 0o750); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(outer, "outside.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(project, dockerBuildScriptFile)); err != nil {
		t.Fatal(err)
	}

	if err := StepPrepareDockerBuild().Run(&Context{TB: t, Root: outer, Project: project}); err != nil {
		t.Fatalf("StepPrepareDockerBuild: %v", err)
	}
	if content, err := os.ReadFile(outside); err != nil || string(content) != "keep" {
		t.Fatalf("symlink target = %q, %v; want unchanged host file", content, err)
	}
	info, err := os.Lstat(filepath.Join(project, dockerBuildScriptFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("prepared Docker script is still a symlink")
	}
}

func TestStepPrepareDockerBuildReportsProjectFixtureFailures(t *testing.T) {
	t.Parallel()
	outer := t.TempDir()
	missingProject := filepath.Join(outer, "missing")
	if err := StepPrepareDockerBuild().Run(&Context{TB: t, Root: outer, Project: missingProject}); !errors.Is(
		err,
		fs.ErrNotExist,
	) {
		t.Fatalf("StepPrepareDockerBuild error = %v, want missing project cause preserved", err)
	}

	for _, fixture := range []string{dockerBuildResultFile, dockerBuildScriptFile} {
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			fixtureDir := filepath.Join(project, fixture)
			if err := os.Mkdir(fixtureDir, 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(fixtureDir, "child"), []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			err := StepPrepareDockerBuild().Run(&Context{TB: t, Root: project, Project: project})
			wantContext := "clear the previous project fixture"
			if fixture == dockerBuildScriptFile {
				wantContext = "remove previous project fixture"
			}
			if err == nil || !strings.Contains(err.Error(), wantContext) || errors.Unwrap(err) == nil {
				t.Fatalf("StepPrepareDockerBuild error = %v, want wrapped %q error", err, wantContext)
			}
			if content, err := os.ReadFile(
				filepath.Join(fixtureDir, "child"),
			); err != nil ||
				string(content) != "keep" {
				t.Fatalf("fixture child = %q, %v; want it preserved", content, err)
			}
		})
	}
}

func TestStepPrepareDockerBuildPreservesProjectIdentityFailures(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	gitPointer := "gitdir: " + filepath.Join(project, "missing.git") + "\n"
	if err := os.WriteFile(filepath.Join(project, ".git"), []byte(gitPointer), 0o600); err != nil {
		t.Fatal(err)
	}

	err := StepPrepareDockerBuild().Run(&Context{TB: t, Root: project, Project: project})
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "resolve checkout identity") {
		t.Fatalf("StepPrepareDockerBuild error = %v, want the missing git-dir cause preserved", err)
	}
	if _, statErr := os.Stat(filepath.Join(project, dockerBuildScriptFile)); !os.IsNotExist(statErr) {
		t.Errorf("Docker script was written after project identity failed (stat error %v)", statErr)
	}
}

func TestDockerGuestProjectPathUsesTheBindRoot(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		bindRoot    string
		project     string
		want        string
		wantErrText string
		wantWrapped bool
	}{
		{
			name:     "project at bind root",
			bindRoot: "/repo",
			project:  "/repo",
			want:     "/workspace",
		},
		{
			name:     "suite root inside checkout",
			bindRoot: "/repo",
			project:  "/repo/.worktrees/asb/projects/opencode2-docker",
			want:     "/workspace/.worktrees/asb/projects/opencode2-docker",
		},
		{
			name:     "spaces in relative path",
			bindRoot: "/repo root",
			project:  "/repo root/asb smoke/project",
			want:     "/workspace/asb smoke/project",
		},
		{
			name:        "project outside bind root",
			bindRoot:    "/repo",
			project:     "/tmp/project",
			wantErrText: "is outside bind root",
		},
		{
			name:        "relative bind root",
			bindRoot:    "repo",
			project:     "/repo/project",
			wantErrText: "relate Docker journey project",
			wantWrapped: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := dockerGuestProjectPathFor(test.bindRoot, test.project)
			if test.wantErrText != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErrText) {
					t.Fatalf("dockerGuestProjectPath() error = %v, want it to contain %q", err, test.wantErrText)
				}
				if test.wantWrapped && errors.Unwrap(err) == nil {
					t.Fatalf("dockerGuestProjectPath() error = %v, want its cause preserved", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("dockerGuestProjectPath() error = %v", err)
			}
			if got != test.want {
				t.Errorf("dockerGuestProjectPath() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestStepArmDockerBuildToolCallUsesOpencode2BashSchema(t *testing.T) {
	t.Parallel()
	stub := &armingStub{}
	ctx := &Context{
		TB: t, Agent: opencode2AgentName, Stub: stub, Project: t.TempDir(), dockerBuildRunID: dockerTestRunID,
	}

	if err := StepArmDockerBuildToolCall().Run(ctx); err != nil {
		t.Fatalf("StepArmDockerBuildToolCall: %v", err)
	}
	var arguments struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal([]byte(stub.call.Arguments), &arguments); err != nil {
		t.Fatalf("decode bash tool arguments %q: %v", stub.call.Arguments, err)
	}
	if stub.call.Name != "bash" || arguments.Command != "sh "+shellQuote("/workspace/"+dockerBuildScriptFile) ||
		arguments.Description == "" {
		t.Errorf("tool call = %s(%+v), want opencode2 bash to run the guest script", stub.call.Name, arguments)
	}
}

func TestStepArmDockerBuildToolCallRejectsInvalidContext(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		agent string
		runID string
		stub  StubProvider
	}{
		{name: "no stub", agent: opencode2AgentName, runID: dockerTestRunID},
		{name: "unsupported agent", agent: codexAgentName, runID: dockerTestRunID, stub: &armingStub{}},
		{name: "missing run ID", agent: opencode2AgentName, stub: &armingStub{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := &Context{
				TB: t, Agent: test.agent, Project: t.TempDir(), Stub: test.stub, dockerBuildRunID: test.runID,
			}
			if err := StepArmDockerBuildToolCall().Run(ctx); err == nil {
				t.Fatal("StepArmDockerBuildToolCall accepted an invalid context")
			}
		})
	}

	t.Run("unresolvable project", func(t *testing.T) {
		t.Parallel()
		ctx := &Context{
			TB: t, Agent: opencode2AgentName, Project: filepath.Join(t.TempDir(), "missing"),
			Stub: &armingStub{}, dockerBuildRunID: dockerTestRunID,
		}
		if err := StepArmDockerBuildToolCall().Run(ctx); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("StepArmDockerBuildToolCall error = %v, want missing project cause preserved", err)
		}
	})
}

func TestDockerGuestProjectPathReturnsIdentityFailures(t *testing.T) {
	t.Parallel()
	project := filepath.Join(t.TempDir(), "missing")
	if _, err := dockerGuestProjectPath(
		&Context{Project: project},
	); !errors.Is(err, fs.ErrNotExist) ||
		!strings.Contains(err.Error(), "resolve checkout identity") {
		t.Fatalf("dockerGuestProjectPath error = %v, want the identity-resolution cause and context", err)
	}
}

func TestDockerInSandboxJourneyIsRegisteredForOpencode2(t *testing.T) {
	t.Parallel()
	if !slices.ContainsFunc(
		Journeys,
		func(journey Journey) bool { return journey.Name == dockerInSandboxJourney.Name },
	) {
		t.Fatalf("%q is not in Journeys", dockerInSandboxJourney.Name)
	}
	if diff := cmp.Diff([]string{opencode2AgentName}, dockerInSandboxJourney.Harnesses); diff != "" {
		t.Errorf("harnesses (-want +got):\n%s", diff)
	}
	if _, ok := Exemptions[dockerInSandboxJourney.Name]; !ok {
		t.Errorf("%q has no exemptions for the other registered harnesses", dockerInSandboxJourney.Name)
	}
	if len(dockerInSandboxJourney.ProjectDockerfile) == 0 {
		t.Fatal("docker journey does not shadow the guest docker CLI")
	}
	steps := make([]string, 0, len(dockerInSandboxJourney.Steps))
	for _, step := range dockerInSandboxJourney.Steps {
		steps = append(steps, step.Name)
	}
	joined := strings.Join(steps, "\n")
	for _, want := range []string{
		"Docker-enabled project", "--docker", "fresh Docker run ID", "Docker image ran",
		"never ran the guest docker CLI",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("journey steps do not contain %q:\n%s", want, joined)
		}
	}
}

func TestStepAssertDockerCLINotProbed(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	ctx := &Context{TB: t, Root: project, Project: project}
	if err := StepAssertDockerCLINotProbed().Run(ctx); err != nil {
		t.Fatalf("absent probe log: %v", err)
	}

	logPath := filepath.Join(project, dockerCLIProbeLogFile)
	if err := os.WriteFile(logPath, []byte("info\nps -q\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := StepAssertDockerCLINotProbed().Run(ctx); err == nil ||
		!strings.Contains(err.Error(), "info\nps -q") {
		t.Fatalf("probe log error = %v, want the recorded CLI calls", err)
	}
}

func TestStepAssertDockerCLINotProbedRejectsNonRegularLogs(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		setup func(t *testing.T, logPath string)
	}{
		{
			name: "directory",
			setup: func(t *testing.T, logPath string) {
				t.Helper()
				if err := os.Mkdir(logPath, 0o700); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "symlink",
			setup: func(t *testing.T, logPath string) {
				t.Helper()
				target := filepath.Join(t.TempDir(), "outside")
				if err := os.WriteFile(target, []byte("info\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, logPath); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			ctx := &Context{TB: t, Root: project, Project: project}
			test.setup(t, filepath.Join(project, dockerCLIProbeLogFile))
			err := StepAssertDockerCLINotProbed().Run(ctx)
			if err == nil ||
				!errors.Is(err, fs.ErrInvalid) ||
				!strings.Contains(err.Error(), "read the docker CLI probe log") ||
				!strings.Contains(err.Error(), "not a regular file") {
				t.Fatalf("probe log error = %v, want a non-regular rejection", err)
			}
		})
	}
}

func TestStepAssertDockerCLINotProbedRejectsOversizedLog(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	ctx := &Context{TB: t, Root: project, Project: project}
	logPath := filepath.Join(project, dockerCLIProbeLogFile)
	oversized := strings.Repeat("x", projectFixtureReadLimit+1)
	if err := os.WriteFile(logPath, []byte(oversized), 0o600); err != nil {
		t.Fatal(err)
	}
	err := StepAssertDockerCLINotProbed().Run(ctx)
	if err == nil ||
		!errors.Is(err, fs.ErrInvalid) ||
		!strings.Contains(err.Error(), "read the docker CLI probe log") ||
		!strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("probe log error = %v, want the size-limit refusal", err)
	}
}

func TestDockerProbeShadowDockerfileWritesTheShimBeforeTheDockerBlock(t *testing.T) {
	t.Parallel()
	dockerfile := string(dockerProbeShadowProjectDockerfile)
	for _, want := range []string{
		"FROM agents-sandbox/runner-base-docker:latest",
		"LABEL " + driver.TestImageLabelKey + "=" + driver.TestImageLabelValue,
		"-q*|--quiet|-[!-]*q*)",
		"RUN printf '%s\\n' '#!/bin/sh' 'probe=' ",
		"> /usr/local/bin/docker",
	} {
		if !strings.Contains(dockerfile, want) {
			t.Errorf("shadow Dockerfile lacks %q:\n%s", want, dockerfile)
		}
	}

	profile, ok := agent.Lookup(opencode2AgentName)
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	rendered, err := image.RenderDockerfile(
		profile,
		"1.2.3",
		dockerProbeShadowProjectDockerfile,
		options.DockerSetting{},
	)
	if err != nil {
		t.Fatalf("render the shadow Dockerfile: %v", err)
	}
	out := string(rendered)
	if strings.Contains(out, "FROM agents-sandbox/runner-base") {
		t.Errorf("rendered Dockerfile builds on the managed reference:\n%s", out)
	}
	if !strings.Contains(out, "> /usr/local/bin/docker") {
		t.Errorf("rendered Dockerfile lost the docker shim:\n%s", out)
	}
}

func TestDockerProbeShadowScriptRecordsEquivalentProbeShapes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		args       []string
		wantLog    string
		wantExit   int
		wantStdout string
	}{
		{name: "info", args: []string{"info"}, wantLog: "info", wantExit: 97},
		{name: "ps short quiet", args: []string{"ps", "-q"}, wantLog: "ps -q", wantExit: 97},
		{name: "ps long quiet", args: []string{"ps", "--quiet"}, wantLog: "ps --quiet", wantExit: 97},
		{name: "ps combined quiet", args: []string{"ps", "-aq"}, wantLog: "ps -aq", wantExit: 97},
		{name: "ps combined quiet first", args: []string{"ps", "-qa"}, wantLog: "ps -qa", wantExit: 97},
		{name: "ps combined quiet first long", args: []string{"ps", "-qal"}, wantLog: "ps -qal", wantExit: 97},
		{name: "ps unquiet passes through", args: []string{"ps", "-a"}, wantStdout: "real:ps -a\n"},
		{name: "build passes through", args: []string{"build", "-t", "x", "."}, wantStdout: "real:build -t x .\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			realDocker := filepath.Join(dir, "docker-real")
			writeDockerScriptTool(t, realDocker, "#!/bin/sh\nprintf 'real:%s\\n' \"$*\"\n")
			logPath := filepath.Join(dir, "probes.log")
			shimPath := filepath.Join(dir, "docker")
			writeDockerScriptTool(t, shimPath, dockerProbeShadowScript(realDocker, logPath))

			//testenv:allow executes the journey's shim against a fake real docker in a temporary directory
			command := exec.Command("/bin/sh", append([]string{shimPath}, tc.args...)...)
			output, err := command.CombinedOutput()
			exit := 0
			if err != nil {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatalf("run shim: %v; output: %s", err, output)
				}
				exit = exitErr.ExitCode()
			}
			if exit != tc.wantExit {
				t.Fatalf("exit = %d, want %d; output: %s", exit, tc.wantExit, output)
			}
			if string(output) != tc.wantStdout {
				t.Errorf("stdout = %q, want %q", output, tc.wantStdout)
			}
			logged, readErr := os.ReadFile(logPath)
			if tc.wantLog == "" {
				if !errors.Is(readErr, os.ErrNotExist) {
					t.Errorf("probe log read error = %v (content %q), want no log", readErr, logged)
				}
				return
			}
			if readErr != nil {
				t.Fatalf("read probe log: %v", readErr)
			}
			if string(logged) != tc.wantLog+"\n" {
				t.Errorf("probe log = %q, want %q", logged, tc.wantLog+"\n")
			}
		})
	}
}

func TestStepAssertDockerBuildResultChecksTheHostMarker(t *testing.T) {
	t.Parallel()
	missingProject := t.TempDir()
	missing := &Context{TB: t, Root: missingProject, Project: missingProject, dockerBuildRunID: dockerTestRunID}
	if err := stepAssertDockerBuildResult().Run(missing); err == nil ||
		!strings.Contains(err.Error(), "the VM wrote no Docker result") {
		t.Fatalf("missing result error = %v, want the marker timeout", err)
	}

	project := t.TempDir()
	ctx := &Context{TB: t, Root: project, Project: project, dockerBuildRunID: dockerTestRunID}
	if err := os.WriteFile(filepath.Join(project, dockerBuildResultFile),
		[]byte(dockerTestRunID+"\nDocker version 29.7.2, build unit-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stepAssertDockerBuildResult().Run(ctx); err != nil {
		t.Fatalf("a current Docker marker: %v", err)
	}
	ctx.dockerBuildRunID = "ffffffffffffffffffffffffffffffff"
	if err := stepAssertDockerBuildResult().Run(ctx); err == nil {
		t.Fatal("a result from an earlier run passed")
	}
	resultPath := filepath.Join(project, dockerBuildResultFile)
	if err := os.Remove(resultPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(resultPath, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := stepAssertDockerBuildResult().Run(ctx); err == nil ||
		!strings.Contains(err.Error(), "read Docker result from the project") ||
		errors.Unwrap(err) == nil {
		t.Fatalf("directory result error = %v, want the wrapped read error", err)
	}
}

func TestStepAssertDockerBuildResultReadsResultsUpToItsLimit(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	ctx := &Context{TB: t, Root: project, Project: project, dockerBuildRunID: dockerTestRunID}
	resultPath := filepath.Join(project, dockerBuildResultFile)
	prefix := dockerTestRunID + "\nDocker version "
	const resultLimit = 1024
	atLimit := prefix + strings.Repeat("x", resultLimit-len(prefix)-1) + "\n"
	if err := os.WriteFile(resultPath, []byte(atLimit), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stepAssertDockerBuildResult().Run(ctx); err != nil {
		t.Errorf("a %d-byte result: %v, want it accepted", len(atLimit), err)
	}
	if err := os.WriteFile(resultPath, []byte("x"+atLimit), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stepAssertDockerBuildResult().Run(ctx); err == nil ||
		!strings.Contains(err.Error(), "exceeds") {
		t.Errorf("a %d-byte result: %v, want the read limit to refuse it", len(atLimit)+1, err)
	}
}

func TestStepAssertDockerBuildResultRequiresARunID(t *testing.T) {
	t.Parallel()
	ctx := &Context{TB: t, Project: t.TempDir()}
	err := stepAssertDockerBuildResult().Run(ctx)
	if err == nil || err.Error() != "no Docker run ID; prepare the guest script first" {
		t.Errorf("empty run ID error = %v, want the immediate missing-ID refusal", err)
	}
}

func stepAssertDockerBuildResult() Step {
	return AsCheck(Step{
		Name: "the guest Docker image ran and reported its version to the host",
		Run: func(c *Context) error {
			return assertDockerBuildResult(c, time.Millisecond)
		},
	})
}
