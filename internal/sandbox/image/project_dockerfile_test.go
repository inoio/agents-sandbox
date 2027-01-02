package image

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/inoio/agents-sandbox/internal/sandbox/options"
)

// TestParseProjectDockerfileSplitsTheFinalStage pins how a project Dockerfile
// splits into the stages before the final one, the final stage's FROM, and its
// body. No file, or a managed base, yields the embedded tools block as the base.
// A file without a FROM instruction is all base. FROM matches in any case, but
// not as a prefix of another word.
func TestParseProjectDockerfileSplitsTheFinalStage(t *testing.T) {
	tools := string(embeddedBaseToolsBlock)
	for _, tc := range []struct {
		name                     string
		project                  string
		earlier, finalBase, body string
	}{
		{name: "no project Dockerfile", finalBase: tools},
		{name: "no FROM", project: "RUN echo hi\n", finalBase: "RUN echo hi\n"},
		{
			name:      "FROMAGE is no FROM",
			project:   "FROMAGE debian:trixie-slim\nRUN echo hi\n",
			finalBase: "FROMAGE debian:trixie-slim\nRUN echo hi\n",
		},
		{
			name:      "managed base",
			project:   "FROM agents-sandbox/runner-base:latest\nRUN echo managed\n",
			finalBase: tools,
			body:      "RUN echo managed\n",
		},
		{
			name:      "custom base",
			project:   "FROM ubuntu:24.04\nRUN echo custom\n",
			finalBase: "FROM ubuntu:24.04\n",
			body:      "RUN echo custom\n",
		},
		{
			name:      "lowercase FROM",
			project:   "from debian:trixie-slim\nRUN echo hi\n",
			finalBase: "from debian:trixie-slim\n",
			body:      "RUN echo hi\n",
		},
		{
			name:      "mixed-case FROM",
			project:   "From debian:trixie-slim\nRUN echo hi\n",
			finalBase: "From debian:trixie-slim\n",
			body:      "RUN echo hi\n",
		},
		{
			name:      "multi-stage",
			project:   "FROM golang:1.24 AS build\nRUN go build\nFROM debian:trixie-slim AS final\nCOPY --from=build /app /app\n",
			earlier:   "FROM golang:1.24 AS build\nRUN go build\n",
			finalBase: "FROM debian:trixie-slim AS final\n",
			body:      "COPY --from=build /app /app\n",
		},
		{
			name:      "lowercase multi-stage",
			project:   "from golang:1.24 as build\nRUN go build\nfrom debian:trixie-slim as final\nCOPY --from=build /app /app\n",
			earlier:   "from golang:1.24 as build\nRUN go build\n",
			finalBase: "from debian:trixie-slim as final\n",
			body:      "COPY --from=build /app /app\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var project []byte
			if tc.project != "" {
				project = []byte(tc.project)
			}
			p := parseProjectDockerfile(project)
			if p.earlier != tc.earlier {
				t.Errorf("earlier = %q, want %q", p.earlier, tc.earlier)
			}
			if p.finalBase != tc.finalBase {
				t.Errorf("finalBase = %q, want %q", p.finalBase, tc.finalBase)
			}
			if p.body != tc.body {
				t.Errorf("body = %q, want %q", p.body, tc.body)
			}
		})
	}
}

// TestParseProjectDockerfileNoFromMarkerIsNotABodyMarker pins that a marker with
// no final FROM is not a body marker: without a final stage there is no body to
// inject into, so the content signal must stay off.
func TestParseProjectDockerfileNoFromMarkerIsNotABodyMarker(t *testing.T) {
	for _, marker := range []string{dockerMarker, dockerComposeMarker, NodeMarker} {
		project := []byte("RUN echo hi\n" + marker + "\n")
		p := parseProjectDockerfile(project)
		if p.marker != "" {
			t.Errorf("marker = %q, want none (a no-FROM file has no final-stage body)", p.marker)
		}
		if p.hasNodeMarker || p.nodeMarkerAt >= 0 {
			t.Errorf("hasNodeMarker/nodeMarkerAt = %v/%d, want none (a no-FROM marker is not a body marker)",
				p.hasNodeMarker, p.nodeMarkerAt)
		}
		if p.asksDocker() || p.asksCompose() {
			t.Error("asksDocker/asksCompose = true, want false: a no-FROM marker is not a body marker")
		}
		if p.effectiveDocker(dockerOff) || p.effectiveCompose(dockerOff) {
			t.Error("effectiveDocker/effectiveCompose = true, want false: a no-FROM marker must not enable anything")
		}
	}
}

// TestParseProjectDockerfileMarkerKinds pins that the parser records the
// recognized final-stage marker kinds, positions each marker's block at the
// first line of its kind, and ignores near-misses, earlier stages, heredocs,
// and continuations.
func TestParseProjectDockerfileMarkerKinds(t *testing.T) {
	cases := []struct {
		name        string
		project     string
		wantMarker  string
		wantAt      int
		wantDocker  bool
		wantCompose bool
		wantNode    bool
		wantNodeAt  int
	}{
		{
			name:       "docker marker",
			project:    "FROM debian:trixie-slim\nRUN echo hi\n# agents-sandbox:docker\n",
			wantMarker: dockerMarker,
			wantAt:     1,
			wantDocker: true,
			wantNodeAt: -1,
		},
		{
			name:        "compose marker",
			project:     "FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n",
			wantMarker:  dockerComposeMarker,
			wantAt:      0,
			wantCompose: true,
			wantNodeAt:  -1,
		},
		{
			name:        "compose marker first positions the block",
			project:     "FROM debian:trixie-slim\nRUN echo hi\n# agents-sandbox:docker-compose\nRUN echo mid\n# agents-sandbox:docker\n",
			wantMarker:  dockerComposeMarker,
			wantAt:      1,
			wantDocker:  true,
			wantCompose: true,
			wantNodeAt:  -1,
		},
		{
			name:        "docker marker first positions the block",
			project:     "FROM debian:trixie-slim\n# agents-sandbox:docker\n# agents-sandbox:docker-compose\n",
			wantMarker:  dockerMarker,
			wantAt:      0,
			wantDocker:  true,
			wantCompose: true,
			wantNodeAt:  -1,
		},
		{
			name:        "both marker kinds are recorded from any final-stage position",
			project:     "FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo mid\n# agents-sandbox:docker\nRUN echo tail\n",
			wantMarker:  dockerComposeMarker,
			wantAt:      0,
			wantDocker:  true,
			wantCompose: true,
			wantNodeAt:  -1,
		},
		{
			name:       "node marker",
			project:    "FROM debian:trixie-slim\nRUN echo hi\n# agents-sandbox:node\n",
			wantAt:     -1,
			wantNode:   true,
			wantNodeAt: 1,
		},
		{
			name:       "node marker first keeps the docker marker's own position",
			project:    "FROM debian:trixie-slim\nRUN echo hi\n# agents-sandbox:node\nRUN echo mid\n# agents-sandbox:docker\n",
			wantMarker: dockerMarker,
			wantAt:     3,
			wantDocker: true,
			wantNode:   true,
			wantNodeAt: 1,
		},
		{
			name:       "first of repeated node markers positions the block",
			project:    "FROM debian:trixie-slim\n# agents-sandbox:node\nRUN node --version\n# agents-sandbox:node\n",
			wantAt:     -1,
			wantNode:   true,
			wantNodeAt: 0,
		},
		{
			name:        "node marker with a compose marker keeps each position",
			project:     "FROM debian:trixie-slim\n# agents-sandbox:node\n# agents-sandbox:docker-compose\n",
			wantMarker:  dockerComposeMarker,
			wantAt:      1,
			wantCompose: true,
			wantNode:    true,
			wantNodeAt:  0,
		},
		{
			name:       "earlier-stage node marker is not a final-stage marker",
			project:    "FROM debian:trixie-slim AS x\n# agents-sandbox:node\nFROM debian:trixie-slim\nRUN echo hi\n",
			wantAt:     -1,
			wantNodeAt: -1,
		},
		{
			name:       "heredoc node marker is inert",
			project:    "FROM debian:trixie-slim\nCOPY <<EOF /tmp/example.Dockerfile\n# agents-sandbox:node\nEOF\n",
			wantAt:     -1,
			wantNodeAt: -1,
		},
		{
			name:       "continuation swallows node marker",
			project:    "FROM debian:trixie-slim\nRUN echo hi \\\n# agents-sandbox:node\nRUN echo bye\n",
			wantAt:     -1,
			wantNodeAt: -1,
		},
		{
			name:       "case variant node marker is not a marker",
			project:    "FROM debian:trixie-slim\n# Agents-Sandbox:node\n",
			wantAt:     -1,
			wantNodeAt: -1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := parseProjectDockerfile([]byte(tc.project))
			if p.marker != tc.wantMarker || p.markerAt != tc.wantAt {
				t.Errorf("marker/markerAt = %q/%d, want %q/%d", p.marker, p.markerAt, tc.wantMarker, tc.wantAt)
			}
			if p.hasDockerMarker != tc.wantDocker || p.hasComposeMarker != tc.wantCompose {
				t.Errorf("hasDockerMarker/hasComposeMarker = %v/%v, want %v/%v",
					p.hasDockerMarker, p.hasComposeMarker, tc.wantDocker, tc.wantCompose)
			}
			if p.hasNodeMarker != tc.wantNode || p.nodeMarkerAt != tc.wantNodeAt {
				t.Errorf("hasNodeMarker/nodeMarkerAt = %v/%d, want %v/%d",
					p.hasNodeMarker, p.nodeMarkerAt, tc.wantNode, tc.wantNodeAt)
			}
			if got := p.asksDocker(); got != tc.wantDocker {
				t.Errorf("asksDocker() = %v, want %v", got, tc.wantDocker)
			}
			if got := p.asksCompose(); got != tc.wantCompose {
				t.Errorf("asksCompose() = %v, want %v", got, tc.wantCompose)
			}
		})
	}
}

func TestReferencesImageIgnoresFromWithoutImage(t *testing.T) {
	if parseProjectDockerfile([]byte("FROM --platform=linux/amd64\n")).referencesImage("debian") {
		t.Error("expected referencesImage=false for a FROM line carrying only flags")
	}
}

func TestReferencesImageFalseForUnparseableRef(t *testing.T) {
	if parseProjectDockerfile([]byte("FROM INVALIDREF\n")).referencesImage("anything") {
		t.Error("expected referencesImage=false when the FROM reference cannot be parsed")
	}
}

func TestReferencesImageTerminatesOnCyclicStageAlias(t *testing.T) {
	// The project Dockerfile controls its own stage aliases, so it can name a
	// stage after its own base token or make two stages alias each other.
	// Resolving the final stage to its underlying image must terminate rather
	// than follow the cycle forever.
	for _, dockerfile := range []string{
		"FROM 0 AS 0\n",
		"FROM base AS builder\nFROM builder AS base\n",
	} {
		if parseProjectDockerfile([]byte(dockerfile)).referencesImage("agents-sandbox/runner-base") {
			t.Errorf("referencesImage(%q) = true, want false", dockerfile)
		}
	}
}

func TestReferencesImageDetectsBaseImage(t *testing.T) {
	dockerfile := []byte("FROM agents-sandbox/runner-base:latest\nRUN echo hi\n")
	if !parseProjectDockerfile(dockerfile).referencesImage("agents-sandbox/runner-base") {
		t.Error("expected referencesImage=true for Dockerfile with base image")
	}
}

func TestReferencesImageReturnsFalseForOtherImage(t *testing.T) {
	dockerfile := []byte("FROM debian:trixie-slim\nRUN echo hi\n")
	if parseProjectDockerfile(dockerfile).referencesImage("agents-sandbox/runner-base") {
		t.Error("expected referencesImage=false for non-base Dockerfile")
	}
}

func TestReferencesImageIgnoresComments(t *testing.T) {
	dockerfile := []byte("# FROM agents-sandbox/runner-base:latest\nFROM debian:trixie-slim\n")
	if parseProjectDockerfile(dockerfile).referencesImage("agents-sandbox/runner-base") {
		t.Error("expected referencesImage=false for commented FROM")
	}
}

func TestReferencesImageMatchesImageIdentifierRegardlessOfTag(t *testing.T) {
	dockerfile := []byte("FROM agents-sandbox/runner-base:custom\nRUN echo hi\n")
	if !parseProjectDockerfile(dockerfile).referencesImage("agents-sandbox/runner-base") {
		t.Error("expected referencesImage=true for base image with a non-default tag")
	}
}

func TestReferencesImageMatchesMainImageWithStageAlias(t *testing.T) {
	dockerfile := []byte("FROM agents-sandbox/runner-base:latest AS builder\nRUN echo hi\n")
	if !parseProjectDockerfile(dockerfile).referencesImage("agents-sandbox/runner-base") {
		t.Error("expected referencesImage=true for base image declared as a stage")
	}
}

func TestReferencesImageIgnoresStageReference(t *testing.T) {
	dockerfile := []byte("FROM debian:trixie-slim AS base\nFROM base AS builder\n")
	if parseProjectDockerfile(dockerfile).referencesImage("agents-sandbox/runner-base") {
		t.Error("expected referencesImage=false when base image is used as a stage reference")
	}
}

func TestReferencesImageIgnoresBuildFlag(t *testing.T) {
	dockerfile := []byte("FROM --platform=linux/amd64 agents-sandbox/runner-base:latest\nRUN echo hi\n")
	if !parseProjectDockerfile(dockerfile).referencesImage("agents-sandbox/runner-base") {
		t.Error("expected referencesImage=true for base image after build flag")
	}
}

func TestReferencesImageFalseWhenBaseNotLastStage(t *testing.T) {
	dockerfile := []byte("FROM agents-sandbox/runner-base:latest AS base\nFROM debian:trixie-slim AS final\n")
	if parseProjectDockerfile(dockerfile).referencesImage("agents-sandbox/runner-base") {
		t.Error("expected referencesImage=false when base image is not the last stage")
	}
}

func TestReferencesImageTrueWhenBaseIsLastStageViaAlias(t *testing.T) {
	dockerfile := []byte(
		"FROM debian:trixie-slim AS base\nFROM agents-sandbox/runner-base:latest AS builder\nFROM builder\n",
	)
	if !parseProjectDockerfile(dockerfile).referencesImage("agents-sandbox/runner-base") {
		t.Error("expected referencesImage=true when base image backs the final stage through an alias")
	}
}

func TestReferencesImageIgnoresIntermediateStage(t *testing.T) {
	dockerfile := []byte("FROM agents-sandbox/runner-base:latest AS base\nFROM debian:trixie-slim AS final\n")
	if parseProjectDockerfile(dockerfile).referencesImage("agents-sandbox/runner-base") {
		t.Error("expected referencesImage=false for base image used only as an intermediate stage")
	}
}

func TestReferencesImageTrueWhenLastStageReusesAliasOfBase(t *testing.T) {
	dockerfile := []byte("FROM agents-sandbox/runner-base:latest AS base\nFROM base\n")
	if !parseProjectDockerfile(dockerfile).referencesImage("agents-sandbox/runner-base") {
		t.Error("expected referencesImage=true when the last stage reuses an alias of the base image")
	}
}

func TestEffectiveDockerImpliedByManagedDockerBase(t *testing.T) {
	project := []byte("FROM agents-sandbox/runner-base-docker:latest\n")
	if !parseProjectDockerfile(project).effectiveDocker(dockerOff) {
		t.Error("expected docker to be implied by the managed docker base")
	}
	if parseProjectDockerfile(nil).effectiveDocker(dockerOff) {
		t.Error("expected docker to be off without a flag or managed docker base")
	}
	if !parseProjectDockerfile(nil).effectiveDocker(dockerOn) {
		t.Error("expected docker to be on when the flag is set")
	}
}

// TestRenderDockerfileRejectsRemovedDindBase pins that the removed
// runner-base-dind base is refused before the build is handed to the engine,
// naming the replacement, rather than silently treated as an ordinary custom
// base.
func TestRenderDockerfileRejectsRemovedDindBase(t *testing.T) {
	a := agentOpencode(t)
	project := []byte("FROM agents-sandbox/runner-base-dind:latest\nRUN echo hi\n")

	_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
	if err == nil {
		t.Fatal("RenderDockerfile must reject the removed runner-base-dind base")
	}
	for _, want := range []string{removedManagedBaseDindRef, managedBaseDockerRef} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestRenderDockerfileManagedDockerBaseStaysManaged is the control beside the
// removed dind base: runner-base-docker is still a managed base that enables
// docker.
func TestRenderDockerfileManagedDockerBaseStaysManaged(t *testing.T) {
	a := agentOpencode(t)
	project := []byte("FROM agents-sandbox/runner-base-docker:latest\nRUN echo hi\n")

	rendered, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
	if err != nil {
		t.Fatalf("RenderDockerfile: %v", err)
	}
	if !strings.Contains(string(rendered), " AS "+dockerStageAlias) {
		t.Errorf("rendered Dockerfile lacks the docker stage for the managed docker base:\n%s", rendered)
	}
}

// TestRenderDockerfileRejectsRemovedDindBaseThroughAlias pins that resolving the
// project's own alias cannot hide the removed dind base as the final stage's
// ancestry.
func TestRenderDockerfileRejectsRemovedDindBaseThroughAlias(t *testing.T) {
	a := agentOpencode(t)
	project := []byte(
		"FROM agents-sandbox/runner-base-dind AS base\nFROM base\nRUN echo hi\n",
	)

	_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
	if err == nil || !strings.Contains(err.Error(), managedBaseDockerRef) {
		t.Fatalf("error = %v, want the removed-base rejection naming %q", err, managedBaseDockerRef)
	}
}

// TestRenderDockerfileAllowsRemovedDindBaseInEarlierStage pins that the removed
// base is refused only for the final stage: an earlier stage may still build on
// it without affecting the runner's ancestry.
func TestRenderDockerfileAllowsRemovedDindBaseInEarlierStage(t *testing.T) {
	a := agentOpencode(t)
	project := []byte(
		"FROM agents-sandbox/runner-base-dind AS tools\nRUN echo hi\nFROM debian:trixie-slim\nRUN echo final\n",
	)

	if _, err := RenderDockerfile(a, testAgentVersion, project, dockerOff); err != nil {
		t.Fatalf("RenderDockerfile: %v", err)
	}
}

func TestEffectiveDockerContentSignals(t *testing.T) {
	finalMarker := []byte("FROM debian:trixie-slim\n# agents-sandbox:docker\nRUN echo hi\n")
	customBase := []byte("FROM debian:trixie-slim\nRUN echo hi\n")
	cases := []struct {
		name    string
		project []byte
		setting options.DockerSetting
		want    bool
	}{
		{"marker enables with no config", finalMarker, dockerOff, true},
		{"managed docker base enables", []byte("FROM agents-sandbox/runner-base-docker\n"), dockerOff, true},
		{"no signal stays off", customBase, dockerOff, false},
		{"explicit off beats marker", finalMarker, options.DockerSetting{Enabled: false, Explicit: true}, false},
		{
			"explicit off beats managed base",
			[]byte("FROM agents-sandbox/runner-base-docker\n"),
			options.DockerSetting{Enabled: false, Explicit: true},
			false,
		},
		{"explicit on without content", customBase, options.DockerSetting{Enabled: true, Explicit: true}, true},
		{
			"earlier-stage marker does not enable",
			[]byte("FROM debian:trixie-slim AS x\n# agents-sandbox:docker\nFROM debian:trixie-slim\nRUN echo hi\n"),
			dockerOff,
			false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseProjectDockerfile(tc.project).effectiveDocker(tc.setting); got != tc.want {
				t.Errorf("effectiveDocker = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestEffectiveComposeResolution covers the enablement and implication table
// for both capabilities: content signals, explicit precedence, Compose
// implying Docker, explicit Docker false suppressing content, and explicit
// Compose false suppressing only the Compose marker.
func TestEffectiveComposeResolution(t *testing.T) {
	dockerMarkerProject := []byte("FROM debian:trixie-slim\n# agents-sandbox:docker\nRUN echo hi\n")
	composeMarkerProject := []byte("FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n")
	bothMarkersProject := []byte(
		"FROM debian:trixie-slim\n# agents-sandbox:docker\n# agents-sandbox:docker-compose\nRUN echo hi\n",
	)
	dockerBaseProject := []byte("FROM agents-sandbox/runner-base-docker\n")
	customBaseProject := []byte("FROM debian:trixie-slim\nRUN echo hi\n")
	dockerExplicitOff := options.DockerSetting{Enabled: false, Explicit: true}
	dockerExplicitOn := options.DockerSetting{Enabled: true, Explicit: true}
	composeExplicitOff := options.DockerSetting{Compose: false, ComposeExplicit: true}
	composeExplicitOn := options.DockerSetting{Compose: true, ComposeExplicit: true}
	composeExplicitOnDockerOff := options.DockerSetting{
		Enabled: false, Explicit: true, Compose: true, ComposeExplicit: true,
	}
	cases := []struct {
		name        string
		project     []byte
		setting     options.DockerSetting
		wantDocker  bool
		wantCompose bool
	}{
		{"no signals", customBaseProject, dockerOff, false, false},
		{"docker marker enables docker only", dockerMarkerProject, dockerOff, true, false},
		{"compose marker alone enables both", composeMarkerProject, dockerOff, true, true},
		{"both markers congruent", bothMarkersProject, dockerOff, true, true},
		{"managed docker base enables docker only", dockerBaseProject, dockerOff, true, false},
		{"explicit docker true without marker enables docker only", customBaseProject, dockerExplicitOn, true, false},
		{"explicit docker true with compose marker enables both", composeMarkerProject, dockerExplicitOn, true, true},
		{"explicit docker false suppresses docker marker", dockerMarkerProject, dockerExplicitOff, false, false},
		{"explicit docker false suppresses compose marker", composeMarkerProject, dockerExplicitOff, false, false},
		{"explicit docker false suppresses managed docker base", dockerBaseProject, dockerExplicitOff, false, false},
		{"explicit docker false suppresses both markers", bothMarkersProject, dockerExplicitOff, false, false},
		{"explicit compose true implies docker", customBaseProject, composeExplicitOn, true, true},
		{
			"explicit compose true overrides explicit docker false",
			composeMarkerProject,
			composeExplicitOnDockerOff,
			true,
			true,
		},
		{
			"explicit compose true overrides docker false without marker",
			customBaseProject,
			composeExplicitOnDockerOff,
			true,
			true,
		},
		{
			"explicit compose false suppresses compose marker only",
			composeMarkerProject,
			composeExplicitOff,
			false,
			false,
		},
		{"explicit compose false leaves docker marker on", dockerMarkerProject, composeExplicitOff, true, false},
		{"explicit compose false leaves managed docker base on", dockerBaseProject, composeExplicitOff, true, false},
		{
			"explicit compose false with explicit docker true leaves docker on",
			composeMarkerProject,
			options.DockerSetting{Enabled: true, Explicit: true, Compose: false, ComposeExplicit: true},
			true,
			false,
		},
		{
			"explicit compose true with explicit docker true enables both",
			composeMarkerProject,
			options.DockerSetting{Enabled: true, Explicit: true, Compose: true, ComposeExplicit: true},
			true,
			true,
		},
		{
			"explicit compose false with explicit docker false leaves both off",
			composeMarkerProject,
			options.DockerSetting{Enabled: false, Explicit: true, Compose: false, ComposeExplicit: true},
			false,
			false,
		},
		{
			"earlier-stage compose marker does not enable",
			[]byte(
				"FROM debian:trixie-slim AS x\n# agents-sandbox:docker-compose\nFROM debian:trixie-slim\nRUN echo hi\n",
			),
			dockerOff,
			false,
			false,
		},
		{
			"heredoc compose marker does not enable",
			[]byte(
				"FROM debian:trixie-slim\nCOPY <<EOF /tmp/example.Dockerfile\n# agents-sandbox:docker-compose\nEOF\n",
			),
			dockerOff,
			false,
			false,
		},
		{
			"continuation compose marker does not enable",
			[]byte("FROM debian:trixie-slim\nRUN echo hi \\\n# agents-sandbox:docker-compose\nRUN echo bye\n"),
			dockerOff,
			false,
			false,
		},
		{
			"non-explicit compose value defers to content",
			customBaseProject,
			options.DockerSetting{Compose: true},
			false,
			false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := parseProjectDockerfile(tc.project)
			if got := p.effectiveDocker(tc.setting); got != tc.wantDocker {
				t.Errorf("effectiveDocker = %v, want %v", got, tc.wantDocker)
			}
			if got := p.effectiveCompose(tc.setting); got != tc.wantCompose {
				t.Errorf("effectiveCompose = %v, want %v", got, tc.wantCompose)
			}
			if tc.wantCompose && !tc.wantDocker {
				t.Error("test case violates Compose-implies-Docker: effective compose on requires docker on")
			}
		})
	}
}

// TestParsedProjectDockerfileSignalsAgree pins the single-parse contract: the
// diagnostic enablement, the rendered enablement, and the image identity's
// docker field all derive from one parsedProjectDockerfile, so for the same
// input they cannot disagree.
func TestParsedProjectDockerfileSignalsAgree(t *testing.T) {
	a := agentOpencode(t)
	cases := []struct {
		name    string
		project []byte
		setting options.DockerSetting
	}{
		{"no content, no config", []byte("FROM debian:trixie-slim\nRUN echo hi\n"), dockerOff},
		{"docker marker enables", []byte("FROM debian:trixie-slim\n# agents-sandbox:docker\nRUN echo hi\n"), dockerOff},
		{
			"compose marker enables both",
			[]byte("FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n"),
			dockerOff,
		},
		{"managed docker base enables", []byte("FROM agents-sandbox/runner-base-docker\n"), dockerOff},
		{
			"explicit off beats docker marker",
			[]byte("FROM debian:trixie-slim\n# agents-sandbox:docker\n"),
			options.DockerSetting{Enabled: false, Explicit: true},
		},
		{
			"explicit off beats compose marker",
			[]byte("FROM debian:trixie-slim\n# agents-sandbox:docker-compose\n"),
			options.DockerSetting{Enabled: false, Explicit: true},
		},
		{
			"explicit compose false leaves docker marker on",
			[]byte("FROM debian:trixie-slim\n# agents-sandbox:docker\n# agents-sandbox:docker-compose\n"),
			options.DockerSetting{Compose: false, ComposeExplicit: true},
		},
		{
			"explicit compose true overrides docker false",
			[]byte("FROM debian:trixie-slim\n# agents-sandbox:docker-compose\n"),
			options.DockerSetting{Enabled: false, Explicit: true, Compose: true, ComposeExplicit: true},
		},
		{"explicit on without content", []byte("FROM debian:trixie-slim\n"), dockerOn},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			project := parseProjectDockerfile(tc.project)
			diagnostics := project.diagnostics(tc.setting)

			plan, err := renderBuildPlan(a, project, tc.setting, testAgentVersion, testAgentVersion)
			if err != nil {
				t.Fatalf("renderBuildPlan: %v", err)
			}
			identityDocker, err := strconv.ParseBool(plan.identity.Docker)
			if err != nil {
				t.Fatalf("identity Docker = %q: %v", plan.identity.Docker, err)
			}

			if identityDocker != diagnostics.Enabled {
				t.Errorf("identity docker = %v, diagnostics Enabled = %v", identityDocker, diagnostics.Enabled)
			}
			identityCompose, err := strconv.ParseBool(plan.identity.Compose)
			if err != nil {
				t.Fatalf("identity Compose = %q: %v", plan.identity.Compose, err)
			}
			if identityCompose != diagnostics.Compose {
				t.Errorf("identity compose = %v, diagnostics Compose = %v", identityCompose, diagnostics.Compose)
			}
			if got := project.effectiveDocker(tc.setting); got != diagnostics.Enabled {
				t.Errorf("render enablement = %v, diagnostics Enabled = %v", got, diagnostics.Enabled)
			}
			if got := project.effectiveCompose(tc.setting); got != diagnostics.Compose {
				t.Errorf("effectiveCompose = %v, diagnostics Compose = %v", got, diagnostics.Compose)
			}
			rendered := string(plan.rendered)
			if hasStage := strings.Contains(rendered, " AS "+dockerStageAlias); hasStage != identityDocker {
				t.Errorf("rendered docker stage present = %v, identity docker = %v", hasStage, identityDocker)
			}
			if hasStage := strings.Contains(rendered, " AS "+buildxStageAlias); hasStage != identityDocker {
				t.Errorf("rendered buildx stage present = %v, identity docker = %v", hasStage, identityDocker)
			}
			if hasStage := strings.Contains(rendered, " AS "+composeStageAlias); hasStage != diagnostics.Compose {
				t.Errorf("rendered compose stage present = %v, diagnostics compose = %v", hasStage, diagnostics.Compose)
			}
		})
	}
}

// TestReservedAliasErrorSortsCollisions pins that the reported alias list is
// sorted rather than left in Go's randomized map-iteration order: the same
// sorted message must come out of every call.
func TestReservedAliasErrorSortsCollisions(t *testing.T) {
	p := parsedProjectDockerfile{stageBase: map[string]string{
		"agents-sandbox-runner": "image",
		"agents-sandbox-base":   "image",
		"agents-sandbox-agent":  "image",
	}}
	want := "project Dockerfile declares reserved stage alias(es): " +
		"agents-sandbox-agent, agents-sandbox-base, agents-sandbox-runner"
	for range 200 {
		if got := p.reservedAliasError(); got == nil || got.Error() != want {
			t.Fatalf("reservedAliasError() = %v, want %q", got, want)
		}
	}
}

func TestDockerDiagnostic(t *testing.T) {
	dockerMarkerProject := []byte("FROM debian:trixie-slim\n# agents-sandbox:docker\nRUN echo hi\n")
	composeMarkerProject := []byte("FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n")
	dockerBaseProject := []byte("FROM agents-sandbox/runner-base-docker\n")
	customBaseProject := []byte("FROM debian:trixie-slim\nRUN echo hi\n")

	for _, tc := range []struct {
		name           string
		project        []byte
		setting        options.DockerSetting
		enabled        bool
		composeEnabled bool
		wantSource     string
		wantMessages   []string
	}{
		{
			name:       "explicit off suppresses docker request",
			project:    dockerMarkerProject,
			setting:    options.DockerSetting{Enabled: false, Explicit: true, Source: "flag"},
			wantSource: diagnosticSourceConfig,
			wantMessages: []string{
				"docker: off (flag); project Dockerfile asks for docker",
			},
		},
		{
			name:       "explicit off without docker request is silent",
			project:    customBaseProject,
			setting:    options.DockerSetting{Enabled: false, Explicit: true, Source: "flag"},
			wantSource: diagnosticSourceConfig,
		},
		{
			name:       "non-explicit disabled with docker request stays silent",
			project:    dockerMarkerProject,
			setting:    options.DockerSetting{},
			enabled:    false,
			wantSource: "",
		},
		{
			name:           "explicit compose reports config source",
			project:        customBaseProject,
			setting:        options.DockerSetting{Compose: true, ComposeExplicit: true, ComposeSource: "flag"},
			enabled:        true,
			composeEnabled: true,
			wantSource:     diagnosticSourceConfig,
		},
		{
			name:         "enabled docker marker reports marker",
			project:      dockerMarkerProject,
			setting:      options.DockerSetting{},
			enabled:      true,
			wantSource:   diagnosticSourceMarker,
			wantMessages: []string{"docker: on (project Dockerfile marker)"},
		},
		{
			name:           "enabled compose marker reports marker",
			project:        composeMarkerProject,
			setting:        options.DockerSetting{},
			enabled:        true,
			composeEnabled: true,
			wantSource:     diagnosticSourceMarker,
			wantMessages:   []string{"docker: on (project Dockerfile marker)"},
		},
		{
			name:           "disabled compose-enabled marker stays silent",
			project:        composeMarkerProject,
			setting:        options.DockerSetting{},
			enabled:        false,
			composeEnabled: true,
			wantSource:     "",
		},
		{
			name:           "enabled compose-enabled without compose marker stays silent",
			project:        customBaseProject,
			setting:        options.DockerSetting{},
			enabled:        true,
			composeEnabled: true,
			wantSource:     "",
		},
		{
			name:         "enabled docker base reports base",
			project:      dockerBaseProject,
			setting:      options.DockerSetting{},
			enabled:      true,
			wantSource:   diagnosticSourceBase,
			wantMessages: []string{"docker: on (project Dockerfile base)"},
		},
		{
			name:       "disabled docker base stays silent",
			project:    dockerBaseProject,
			setting:    options.DockerSetting{},
			enabled:    false,
			wantSource: "",
		},
		{
			name:       "enabled custom base stays silent",
			project:    customBaseProject,
			setting:    options.DockerSetting{},
			enabled:    true,
			wantSource: "",
		},
		{
			name:       "default stays silent",
			project:    customBaseProject,
			setting:    options.DockerSetting{},
			enabled:    false,
			wantSource: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, messages := parseProjectDockerfile(tc.project).dockerDiagnostic(
				tc.setting,
				tc.enabled,
				tc.composeEnabled,
			)
			if source != tc.wantSource {
				t.Errorf("source = %q, want %q", source, tc.wantSource)
			}
			if diff := cmp.Diff(tc.wantMessages, messages); diff != "" {
				t.Errorf("messages = %v, want %v (-want +got):\n%s", messages, tc.wantMessages, diff)
			}
		})
	}
}

func TestComposeDiagnostic(t *testing.T) {
	composeMarkerProject := []byte("FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n")
	customBaseProject := []byte("FROM debian:trixie-slim\nRUN echo hi\n")

	for _, tc := range []struct {
		name           string
		project        []byte
		setting        options.DockerSetting
		composeEnabled bool
		wantSource     string
		wantMessages   []string
	}{
		{
			name:           "explicit off suppresses compose request",
			project:        composeMarkerProject,
			setting:        options.DockerSetting{Compose: false, ComposeExplicit: true, ComposeSource: "flag"},
			composeEnabled: false,
			wantSource:     diagnosticSourceConfig,
			wantMessages: []string{
				"docker-compose: off (flag); project Dockerfile asks for docker-compose",
			},
		},
		{
			name:           "explicit off without compose request is silent",
			project:        customBaseProject,
			setting:        options.DockerSetting{Compose: false, ComposeExplicit: true, ComposeSource: "flag"},
			composeEnabled: false,
			wantSource:     diagnosticSourceConfig,
		},
		{
			name:           "explicit compose on reports config source",
			project:        customBaseProject,
			setting:        options.DockerSetting{Compose: true, ComposeExplicit: true, ComposeSource: "flag"},
			composeEnabled: true,
			wantSource:     diagnosticSourceConfig,
		},
		{
			name:           "compose marker enabled reports marker",
			project:        composeMarkerProject,
			setting:        options.DockerSetting{},
			composeEnabled: true,
			wantSource:     diagnosticSourceMarker,
			wantMessages:   []string{"docker-compose: on (project Dockerfile marker)"},
		},
		{
			name:           "compose marker suppressed by docker off reports config",
			project:        composeMarkerProject,
			setting:        options.DockerSetting{Explicit: true, Enabled: false, Source: "flag"},
			composeEnabled: false,
			wantSource:     diagnosticSourceConfig,
			wantMessages: []string{
				"docker-compose: off (docker: off (flag)); project Dockerfile asks for docker-compose",
			},
		},
		{
			name:           "no compose request stays silent",
			project:        customBaseProject,
			setting:        options.DockerSetting{},
			composeEnabled: false,
			wantSource:     "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, messages := parseProjectDockerfile(tc.project).composeDiagnostic(
				tc.setting,
				tc.composeEnabled,
			)
			if source != tc.wantSource {
				t.Errorf("source = %q, want %q", source, tc.wantSource)
			}
			if diff := cmp.Diff(tc.wantMessages, messages); diff != "" {
				t.Errorf("messages = %v, want %v (-want +got):\n%s", messages, tc.wantMessages, diff)
			}
		})
	}
}

func TestWarningMessages(t *testing.T) {
	const crossWarning = "docker-compose: on (config); overrides docker: off (flag)"
	for _, tc := range []struct {
		name    string
		setting options.DockerSetting
		want    []string
	}{
		{
			name:    "no warnings",
			setting: options.DockerSetting{},
			want:    nil,
		},
		{
			name:    "existing warnings preserved",
			setting: options.DockerSetting{Warnings: []string{"first", "second"}},
			want:    []string{"first", "second"},
		},
		{
			name: "adds cross-capability warning",
			setting: options.DockerSetting{
				Explicit: true, Enabled: false, Source: "flag",
				Compose: true, ComposeExplicit: true, ComposeSource: "config",
			},
			want: []string{crossWarning},
		},
		{
			name: "does not duplicate an existing cross-capability warning",
			setting: options.DockerSetting{
				Explicit: true, Enabled: false, Source: "flag",
				Compose: true, ComposeExplicit: true, ComposeSource: "config",
				Warnings: []string{"earlier", crossWarning},
			},
			want: []string{"earlier", crossWarning},
		},
		{
			name: "non-explicit compose true adds no warning",
			setting: options.DockerSetting{
				Explicit: true, Enabled: false, Source: "flag",
				Compose: true, ComposeExplicit: false, ComposeSource: "config",
			},
			want: nil,
		},
		{
			name: "explicit compose false adds no warning",
			setting: options.DockerSetting{
				Explicit: true, Enabled: false, Source: "flag",
				Compose: false, ComposeExplicit: true, ComposeSource: "flag",
			},
			want: nil,
		},
		{
			name: "empty labels fall back to config",
			setting: options.DockerSetting{
				Explicit: true, Enabled: false,
				Compose: true, ComposeExplicit: true,
			},
			want: []string{"docker-compose: on (config); overrides docker: off (config)"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := parseProjectDockerfile(nil).warningMessages(tc.setting)
			if diff := cmp.Diff(tc.want, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("warningMessages(%+v) = %v, want %v (-want +got):\n%s", tc.setting, got, tc.want, diff)
			}
		})
	}
}

func TestMarkerDiagnosticMessagesKeepsReportingAfterNearMiss(t *testing.T) {
	project := parseProjectDockerfile([]byte(
		"FROM debian:trixie-slim\n" +
			"# Agents-Sandbox:docker-compose\n" +
			"# Agents-Sandbox:docker\n" +
			"RUN echo hi\n",
	))
	want := []string{
		`project Dockerfile has a near-miss docker-compose marker "# Agents-Sandbox:docker-compose"; use "# agents-sandbox:docker-compose"`,
		`project Dockerfile has a near-miss docker marker "# Agents-Sandbox:docker"; use "# agents-sandbox:docker"`,
	}
	if got := project.markerDiagnosticMessages(); !slices.Equal(got, want) {
		t.Errorf("markerDiagnosticMessages() = %v, want %v", got, want)
	}
}

func TestMarkerDiagnosticMessagesEarlierStageThenNearMiss(t *testing.T) {
	project := parseProjectDockerfile([]byte(
		"FROM debian:trixie-slim AS build\n" +
			"# agents-sandbox:docker\n" +
			"FROM debian:trixie-slim\n" +
			"# Agents-Sandbox:docker\n" +
			"RUN echo hi\n",
	))
	want := []string{
		"project Dockerfile has a docker marker outside the final stage; it is ignored — move it into the final stage (after the last FROM)",
		`project Dockerfile has a near-miss docker marker "# Agents-Sandbox:docker"; use "# agents-sandbox:docker"`,
	}
	if got := project.markerDiagnosticMessages(); !slices.Equal(got, want) {
		t.Errorf("markerDiagnosticMessages() = %v, want %v", got, want)
	}
}
