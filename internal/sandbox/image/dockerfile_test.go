package image

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestComputeImageIdentityNormalizesAbsentInputs(t *testing.T) {
	id := computeImageIdentity(nil, "", false, false)
	if id.ProjectDockerfileHash != identityNone {
		t.Errorf("ProjectDockerfileHash = %q, want %q", id.ProjectDockerfileHash, identityNone)
	}
	if id.AgentVersion != identityNone {
		t.Errorf("AgentVersion = %q, want %q", id.AgentVersion, identityNone)
	}
	if id.Docker != "false" {
		t.Errorf("Docker = %q, want false", id.Docker)
	}
	if id.Compose != "false" {
		t.Errorf("Compose = %q, want false", id.Compose)
	}
}

func TestComputeImageIdentityRecordsInputs(t *testing.T) {
	id := computeImageIdentity([]byte("FROM ubuntu:24.04\n"), "1.2.3", true, false)
	if id.ProjectDockerfileHash == "" || id.ProjectDockerfileHash == identityNone {
		t.Errorf("ProjectDockerfileHash = %q, want a content hash", id.ProjectDockerfileHash)
	}
	if id.AgentVersion != "1.2.3" {
		t.Errorf("AgentVersion = %q, want 1.2.3", id.AgentVersion)
	}
	if id.Docker != "true" {
		t.Errorf("Docker = %q, want true", id.Docker)
	}
	if id.Compose != "false" {
		t.Errorf("Compose = %q, want false", id.Compose)
	}
}

// TestComputeImageIdentityChangesOnComposeToggle pins that Compose is a recorded
// identity component: toggling it changes the identity even when Docker and all
// other inputs stay identical.
func TestComputeImageIdentityChangesOnComposeToggle(t *testing.T) {
	project := []byte("FROM ubuntu:24.04\n")
	off := computeImageIdentity(project, "1.2.3", true, false)
	on := computeImageIdentity(project, "1.2.3", true, true)
	if off == on {
		t.Fatal("toggling Compose did not change the image identity")
	}
	if off.Docker != on.Docker || off.Docker != "true" {
		t.Errorf("Docker = %q/%q, want both true", off.Docker, on.Docker)
	}
	if off.Compose != "false" || on.Compose != "true" {
		t.Errorf("Compose = %q/%q, want false/true", off.Compose, on.Compose)
	}
}

// TestComputeImageIdentityRecordsDockerOffComposeOff pins the normalized values
// when both capabilities are off.
func TestComputeImageIdentityRecordsDockerOffComposeOff(t *testing.T) {
	id := computeImageIdentity(nil, "1.2.3", false, false)
	if id.Docker != "false" || id.Compose != "false" {
		t.Errorf("Docker/Compose = %q/%q, want false/false", id.Docker, id.Compose)
	}
}

func TestHostUserIdentityJoinsUIDAndGID(t *testing.T) {
	if got := hostUserIdentity(1001, 50); got != "1001:50" {
		t.Errorf("hostUserIdentity = %q, want 1001:50", got)
	}
}

// TestComputeDockerfileIDFoldsMergeScript asserts the identity is stable for
// identical inputs and changes when the embedded profile.d merge script changes,
// so editing the shipped script invalidates existing runner images.
func TestComputeDockerfileIDFoldsMergeScript(t *testing.T) {
	rendered := []byte("FROM scratch\n")
	original := embeddedPathMergeScript
	t.Cleanup(func() { embeddedPathMergeScript = original })

	before := computeDockerfileID(rendered, "1.2.3")
	if again := computeDockerfileID(rendered, "1.2.3"); again != before {
		t.Fatalf("computeDockerfileID not stable for identical inputs: %q vs %q", before, again)
	}

	embeddedPathMergeScript = append(append([]byte(nil), original...), []byte("\n# changed\n")...)
	if after := computeDockerfileID(rendered, "1.2.3"); after == before {
		t.Error("computeDockerfileID did not change after the merge script changed")
	}
}

// TestDockerfileIDChangesWhenGuestHelperSourceChanges pins that the guest
// helper source travels in the image identity: editing it must invalidate a warm
// runner image.
func TestDockerfileIDChangesWhenGuestHelperSourceChanges(t *testing.T) {
	rendered := []byte("FROM scratch\n")
	original := guestHelperSources
	t.Cleanup(func() { guestHelperSources = original })

	before := computeDockerfileID(rendered, "1.2.3")
	sources := guestHelperSourceFiles()
	if len(sources) == 0 {
		t.Fatal("guest helper has no embedded production sources")
	}
	changed := fstest.MapFS{}
	for _, file := range sources {
		changed[file.name] = &fstest.MapFile{Data: file.content}
	}
	changed[sources[0].name] = &fstest.MapFile{
		Data: append(append([]byte(nil), sources[0].content...), []byte("\n// changed\n")...),
	}
	guestHelperSources = changed
	if after := computeDockerfileID(rendered, "1.2.3"); after == before {
		t.Error("computeDockerfileID did not change after the guest helper source changed")
	}
}

// TestComputeDockerfileIDFoldsTrustHelper asserts editing the vendored CA-trust
// helper invalidates existing runner images, the same guarantee the merge-script
// fold has: the helper travels in the build context under an invariant COPY, so
// only its bytes in the identity can force a warm image to be rebuilt.
func TestComputeDockerfileIDFoldsTrustHelper(t *testing.T) {
	rendered := []byte("FROM scratch\n")
	original := embeddedTrustHelperScript
	t.Cleanup(func() { embeddedTrustHelperScript = original })

	before := computeDockerfileID(rendered, "1.2.3")
	embeddedTrustHelperScript = append(append([]byte(nil), original...), []byte("\n# changed\n")...)
	if after := computeDockerfileID(rendered, "1.2.3"); after == before {
		t.Error("computeDockerfileID did not change after the trust helper changed")
	}
}

// TestComputeDockerfileIDFoldsTrustHelperLicense asserts the vendored license is
// part of the image identity like the helper beside it: the final stage installs
// it under an invariant COPY, so only its bytes in the identity can force a warm
// image to be rebuilt after the license text changes.
func TestComputeDockerfileIDFoldsTrustHelperLicense(t *testing.T) {
	rendered := []byte("FROM scratch\n")
	original := embeddedTrustHelperLicense
	t.Cleanup(func() { embeddedTrustHelperLicense = original })

	before := computeDockerfileID(rendered, "1.2.3")
	embeddedTrustHelperLicense = append(append([]byte(nil), original...), []byte("\n# changed\n")...)
	if after := computeDockerfileID(rendered, "1.2.3"); after == before {
		t.Error("computeDockerfileID did not change after the trust helper license changed")
	}
}

// TestDiagnoseDockerfile verifies the classified result for one project
// Dockerfile: the effective capability and its source, plus one message per
// offending line. It covers the two content signals, config suppression, the
// earlier-stage marker, near-miss case handling, and the removed legacy spellings.
func TestDiagnoseDockerfile(t *testing.T) {
	earlierWarn := "project Dockerfile has a docker marker outside the final stage; it is ignored — move it into the final stage (after the last FROM)"
	earlierComposeWarn := "project Dockerfile has a docker-compose marker outside the final stage; it is ignored — move it into the final stage (after the last FROM)"
	earlierNodeWarn := "project Dockerfile has a node marker outside the final stage; it is ignored — move it into the final stage (after the last FROM)"
	nearMissWarn := `project Dockerfile has a near-miss docker marker "# Agents-Sandbox:docker"; use "# agents-sandbox:docker"`
	nearMissComposeWarn := `project Dockerfile has a near-miss docker-compose marker "# Agents-Sandbox:docker-compose"; use "# agents-sandbox:docker-compose"`
	legacyMarkerWarn := `project Dockerfile has a near-miss docker marker "# agents-sandbox:dind"; use "# agents-sandbox:docker"`
	dockerExplicitOff := options.DockerSetting{Enabled: false, Explicit: true}
	dockerExplicitOn := options.DockerSetting{Enabled: true, Explicit: true}
	composeExplicitOff := options.DockerSetting{Compose: false, ComposeExplicit: true, ComposeSource: "config"}
	composeExplicitOn := options.DockerSetting{Compose: true, ComposeExplicit: true, ComposeSource: "config"}
	composeExplicitOnDockerOff := options.DockerSetting{
		Enabled: false, Explicit: true, Source: "config",
		Compose: true, ComposeExplicit: true, ComposeSource: "flag",
	}
	overrideWarn := "docker-compose: on (flag); overrides docker: off (config)"
	cases := []struct {
		name          string
		project       string
		setting       options.DockerSetting
		enabled       bool
		source        string
		compose       bool
		composeSource string
		want          []string
	}{
		{name: "empty", setting: dockerOff},
		{name: "plain body", project: "FROM debian:trixie-slim\nRUN echo hi\n", setting: dockerOff},
		{
			name: "marker enables", project: "FROM debian:trixie-slim\n# agents-sandbox:docker\nRUN echo hi\n",
			setting: dockerOff, enabled: true, source: "Dockerfile marker",
			want: []string{"docker: on (project Dockerfile marker)"},
		},
		{
			name: "managed base enables", project: "FROM agents-sandbox/runner-base-docker\nRUN echo hi\n",
			setting: dockerOff, enabled: true, source: "Dockerfile base",
			want: []string{"docker: on (project Dockerfile base)"},
		},
		{
			name:    "config suppresses marker",
			project: "FROM debian:trixie-slim\n# agents-sandbox:docker\nRUN echo hi\n",
			setting: dockerExplicitOff,
			enabled: false,
			source:  "config",
			want:    []string{"docker: off (config); project Dockerfile asks for docker"},
		},
		{
			name:    "config suppresses docker base",
			project: "FROM agents-sandbox/runner-base-docker\nRUN echo hi\n",
			setting: dockerExplicitOff,
			enabled: false,
			source:  "config",
			want:    []string{"docker: off (config); project Dockerfile asks for docker"},
		},
		{
			name:    "explicit on wins with content",
			project: "FROM debian:trixie-slim\n# agents-sandbox:docker\nRUN echo hi\n",
			setting: dockerExplicitOn,
			enabled: true,
			source:  "config",
		},
		{
			name:    "explicit off without content",
			project: "FROM debian:trixie-slim\nRUN echo hi\n",
			setting: dockerExplicitOff,
			enabled: false,
			source:  "config",
		},
		{
			name:    "earlier-stage marker ignored",
			project: "FROM debian:trixie-slim AS x\n# agents-sandbox:docker\nFROM debian:trixie-slim\nRUN echo hi\n",
			setting: dockerOff,
			want:    []string{earlierWarn},
		},
		{
			name:    "former dind marker warns as a near miss",
			project: "FROM debian:trixie-slim\n# agents-sandbox:dind\nRUN echo hi\n",
			setting: dockerOff,
			enabled: false,
			want:    []string{legacyMarkerWarn},
		},
		{
			name:    "earlier-stage marker does not stop the scan",
			project: "FROM debian:trixie-slim AS x\n# agents-sandbox:docker\nFROM debian:trixie-slim\n# agents-sandbox:dind\nRUN echo hi\n",
			setting: dockerOff,
			enabled: false,
			want:    []string{earlierWarn, legacyMarkerWarn},
		},
		{
			name:    "final marker does not stop the scan",
			project: "FROM debian:trixie-slim\n# agents-sandbox:docker\n# Agents-Sandbox:docker\nRUN echo hi\n",
			setting: dockerOff,
			enabled: true,
			source:  "Dockerfile marker",
			want:    []string{"docker: on (project Dockerfile marker)", nearMissWarn},
		},
		{
			name:    "namespace without docker is not a near miss",
			project: "FROM debian:trixie-slim\n# agents-sandbox:network\nRUN echo hi\n",
			setting: dockerOff,
		},
		{
			name:    "node marker outside the final stage is ignored",
			project: "FROM debian:trixie-slim AS x\n# agents-sandbox:node\nFROM debian:trixie-slim\nRUN echo hi\n",
			setting: dockerOff,
			want:    []string{earlierNodeWarn},
		},
		{
			name:    "final-stage node marker emits no diagnostic",
			project: "FROM debian:trixie-slim\n# agents-sandbox:node\nRUN echo hi\n",
			setting: dockerOff,
		},
		{
			name:    "node marker case variant reports nothing",
			project: "FROM debian:trixie-slim\n# Agents-Sandbox:node\nRUN echo hi\n",
			setting: dockerOff,
		},
		{
			name:    "backslash comment does not swallow the next marker",
			project: "FROM debian:trixie-slim\n# note \\\n# agents-sandbox:docker\nRUN echo hi\n",
			setting: dockerOff,
			enabled: true,
			source:  "Dockerfile marker",
			want:    []string{"docker: on (project Dockerfile marker)"},
		},
		{
			name:    "near miss warns",
			project: "FROM debian:trixie-slim\n# Agents-Sandbox:docker\nRUN echo hi\n",
			setting: dockerOff,
			enabled: false,
			want:    []string{nearMissWarn},
		},
		{
			name:    "heredoc marker is inert",
			project: "FROM debian:trixie-slim\nCOPY <<EOF /tmp/example.Dockerfile\n# agents-sandbox:docker\nEOF\nRUN echo hi\n",
			setting: dockerOff,
		},
		{
			name:    "heredoc near miss is inert",
			project: "FROM debian:trixie-slim\nCOPY <<EOF /tmp/example.Dockerfile\n# Agents-Sandbox:docker\nEOF\nRUN echo hi\n",
			setting: dockerOff,
		},
		{
			name:          "compose marker enables both",
			project:       "FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n",
			setting:       dockerOff,
			enabled:       true,
			source:        "Dockerfile marker",
			compose:       true,
			composeSource: "Dockerfile marker",
			want: []string{
				"docker: on (project Dockerfile marker)",
				"docker-compose: on (project Dockerfile marker)",
			},
		},
		{
			name:          "both markers are congruent",
			project:       "FROM debian:trixie-slim\n# agents-sandbox:docker-compose\n# agents-sandbox:docker\nRUN echo hi\n",
			setting:       dockerOff,
			enabled:       true,
			source:        "Dockerfile marker",
			compose:       true,
			composeSource: "Dockerfile marker",
			want: []string{
				"docker: on (project Dockerfile marker)",
				"docker-compose: on (project Dockerfile marker)",
			},
		},
		{
			name:          "explicit docker false suppresses compose marker",
			project:       "FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n",
			setting:       dockerExplicitOff,
			enabled:       false,
			source:        "config",
			composeSource: "config",
			want: []string{
				"docker-compose: off (docker: off (config)); project Dockerfile asks for docker-compose",
			},
		},
		{
			name:          "explicit compose true overrides explicit docker false",
			project:       "FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n",
			setting:       composeExplicitOnDockerOff,
			enabled:       true,
			source:        "config",
			compose:       true,
			composeSource: "config",
			want:          []string{overrideWarn},
		},
		{
			name:    "resolver override warning is not duplicated",
			project: "FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n",
			setting: options.DockerSetting{
				Enabled:         false,
				Explicit:        true,
				Source:          "config",
				Compose:         true,
				ComposeExplicit: true,
				ComposeSource:   "flag",
				Warnings:        []string{overrideWarn},
			},
			enabled:       true,
			source:        "config",
			compose:       true,
			composeSource: "config",
			want:          []string{overrideWarn},
		},
		{
			name:    "resolved override shape keeps both on with warning",
			project: "FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n",
			setting: options.DockerSetting{
				Enabled:         true,
				Explicit:        true,
				Source:          "flag",
				Compose:         true,
				ComposeExplicit: true,
				ComposeSource:   "flag",
				Warnings:        []string{overrideWarn},
			},
			enabled:       true,
			source:        "config",
			compose:       true,
			composeSource: "config",
			want:          []string{overrideWarn},
		},
		{
			name:    "flag source appears in docker suppression warning",
			project: "FROM debian:trixie-slim\n# agents-sandbox:docker\nRUN echo hi\n",
			setting: options.DockerSetting{Enabled: false, Explicit: true, Source: "flag"},
			source:  "config",
			want:    []string{"docker: off (flag); project Dockerfile asks for docker"},
		},
		{
			name:          "env source appears in compose suppression warning",
			project:       "FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n",
			setting:       options.DockerSetting{Compose: false, ComposeExplicit: true, ComposeSource: "env"},
			composeSource: "config",
			want:          []string{"docker-compose: off (env); project Dockerfile asks for docker-compose"},
		},
		{
			name:          "flag source appears in docker-off compose suppression warning",
			project:       "FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n",
			setting:       options.DockerSetting{Enabled: false, Explicit: true, Source: "flag"},
			source:        "config",
			composeSource: "config",
			want: []string{
				"docker-compose: off (docker: off (flag)); project Dockerfile asks for docker-compose",
			},
		},
		{
			name:          "explicit compose false suppresses compose marker",
			project:       "FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n",
			setting:       composeExplicitOff,
			enabled:       false,
			source:        "",
			composeSource: "config",
			want:          []string{"docker-compose: off (config); project Dockerfile asks for docker-compose"},
		},
		{
			name:          "explicit compose false leaves docker marker on",
			project:       "FROM debian:trixie-slim\n# agents-sandbox:docker\n# agents-sandbox:docker-compose\nRUN echo hi\n",
			setting:       composeExplicitOff,
			enabled:       true,
			source:        "Dockerfile marker",
			composeSource: "config",
			want: []string{
				"docker: on (project Dockerfile marker)",
				"docker-compose: off (config); project Dockerfile asks for docker-compose",
			},
		},
		{
			name:          "explicit compose false leaves managed docker base on",
			project:       "FROM agents-sandbox/runner-base-docker\n# agents-sandbox:docker-compose\nRUN echo hi\n",
			setting:       composeExplicitOff,
			enabled:       true,
			source:        "Dockerfile base",
			composeSource: "config",
			want: []string{
				"docker: on (project Dockerfile base)",
				"docker-compose: off (config); project Dockerfile asks for docker-compose",
			},
		},
		{
			name:          "explicit compose false without compose marker emits no compose warning",
			project:       "FROM debian:trixie-slim\n# agents-sandbox:docker\nRUN echo hi\n",
			setting:       composeExplicitOff,
			enabled:       true,
			source:        "Dockerfile marker",
			composeSource: "config",
			want:          []string{"docker: on (project Dockerfile marker)"},
		},
		{
			name:          "explicit docker true plus compose marker enables both",
			project:       "FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n",
			setting:       dockerExplicitOn,
			enabled:       true,
			source:        "config",
			compose:       true,
			composeSource: "Dockerfile marker",
			want:          []string{"docker-compose: on (project Dockerfile marker)"},
		},
		{
			name:          "explicit compose true implies docker without marker",
			project:       "FROM debian:trixie-slim\nRUN echo hi\n",
			setting:       composeExplicitOn,
			enabled:       true,
			source:        "config",
			compose:       true,
			composeSource: "config",
		},
		{
			name:    "earlier-stage compose marker ignored",
			project: "FROM debian:trixie-slim AS x\n# agents-sandbox:docker-compose\nFROM debian:trixie-slim\nRUN echo hi\n",
			setting: dockerOff,
			want:    []string{earlierComposeWarn},
		},
		{
			name:    "compose near miss warns once as a compose near miss",
			project: "FROM debian:trixie-slim\n# Agents-Sandbox:docker-compose\nRUN echo hi\n",
			setting: dockerOff,
			want:    []string{nearMissComposeWarn},
		},
		{
			name:    "heredoc compose marker is inert",
			project: "FROM debian:trixie-slim\nCOPY <<EOF /tmp/example.Dockerfile\n# agents-sandbox:docker-compose\nEOF\nRUN echo hi\n",
			setting: dockerOff,
		},
		{
			name:    "continuation compose marker is inert",
			project: "FROM debian:trixie-slim\nRUN echo hi \\\n# agents-sandbox:docker-compose\nRUN echo bye\n",
			setting: dockerOff,
		},
		{
			name:    "messages order capability lines then resolver warnings then per-line markers",
			project: "FROM debian:trixie-slim AS build\n# agents-sandbox:docker-compose\nFROM debian:trixie-slim\n# agents-sandbox:docker\n# agents-sandbox:docker-compose\n# Agents-Sandbox:docker-compose\nRUN echo hi\n",
			setting: options.DockerSetting{
				Compose:         false,
				ComposeExplicit: true,
				ComposeSource:   "config",
				Warnings:        []string{"warn-a", "warn-b"},
			},
			enabled:       true,
			source:        "Dockerfile marker",
			composeSource: "config",
			want: []string{
				"docker: on (project Dockerfile marker)",
				"docker-compose: off (config); project Dockerfile asks for docker-compose",
				"warn-a",
				"warn-b",
				earlierComposeWarn,
				nearMissComposeWarn,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DiagnoseDockerfile([]byte(tc.project), tc.setting)
			if got.Enabled != tc.enabled || got.Source != tc.source ||
				got.Compose != tc.compose || got.ComposeSource != tc.composeSource {
				t.Errorf(
					"Enabled/Source/Compose/ComposeSource = %v/%q/%v/%q, want %v/%q/%v/%q",
					got.Enabled, got.Source, got.Compose, got.ComposeSource,
					tc.enabled, tc.source, tc.compose, tc.composeSource,
				)
			}
			if strings.Join(got.Messages, "|") != strings.Join(tc.want, "|") {
				t.Errorf("Messages = %q, want %q", got.Messages, tc.want)
			}
		})
	}
}

// TestNearMissDockerMarker pins the detection rule: a comment naming the
// sandbox namespace and docker/dind is a near miss unless it is the exact
// marker, and the detection is case-insensitive even though enablement is not.
// The removed dind marker is a near miss too, so a stale marker still warns.
func TestNearMissDockerMarker(t *testing.T) {
	cases := []struct {
		name string
		line string
		want bool
	}{
		{name: "exact current marker", line: dockerMarker, want: false},
		{name: "exact compose marker", line: dockerComposeMarker, want: false},
		{name: "former dind marker", line: "# agents-sandbox:dind", want: true},
		{name: "case variant", line: "# Agents-Sandbox:docker", want: true},
		{name: "legacy case variant", line: "# agents-sandbox:DIND", want: true},
		{name: "compose case variant is a compose near miss", line: "# Agents-Sandbox:docker-compose", want: false},
		{name: "plain comment", line: "# just a comment", want: false},
		{name: "not a comment", line: "RUN agents-sandbox:docker", want: false},
		{name: "other namespace", line: "# other:docker", want: false},
		{name: "namespace without docker", line: "# agents-sandbox:network", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nearMissDockerMarker(tc.line); got != tc.want {
				t.Errorf("nearMissDockerMarker(%q) = %v, want %v", tc.line, got, tc.want)
			}
		})
	}
}

// TestNearMissDockerComposeMarker pins that a case variant of the Compose
// marker is detected as a Compose near miss, while the exact markers and other
// comments are not.
func TestNearMissDockerComposeMarker(t *testing.T) {
	cases := []struct {
		name string
		line string
		want bool
	}{
		{name: "exact compose marker", line: dockerComposeMarker, want: false},
		{name: "exact docker marker", line: dockerMarker, want: false},
		{name: "case variant", line: "# Agents-Sandbox:docker-compose", want: true},
		{name: "plain comment", line: "# just a comment", want: false},
		{name: "not a comment", line: "RUN agents-sandbox:docker-compose", want: false},
		{name: "other namespace", line: "# other:docker-compose", want: false},
		{name: "namespace without compose", line: "# agents-sandbox:network", want: false},
		{name: "dind marker is not compose", line: "# agents-sandbox:dind", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nearMissDockerComposeMarker(tc.line); got != tc.want {
				t.Errorf("nearMissDockerComposeMarker(%q) = %v, want %v", tc.line, got, tc.want)
			}
		})
	}
}

// TestEmitProjectDockerfileDiagnostics verifies the diagnostics emitter routes a
// caller-read project Dockerfile's diagnostics to the UI's warn channel.
func TestEmitProjectDockerfileDiagnostics(t *testing.T) {
	dir := t.TempDir()
	projectFile := filepath.Join(dir, configpaths.DockerFileName)
	if err := os.WriteFile(
		projectFile,
		[]byte("FROM debian:trixie-slim\n# agents-sandbox:docker\nRUN echo hi\n"),
		0o644,
	); err != nil {
		t.Fatalf("write project Dockerfile: %v", err)
	}
	orig := configpaths.Get
	configpaths.Get = func() configpaths.ConfigPaths { return &projectDockerfilePaths{dir: dir} }
	t.Cleanup(func() { configpaths.Get = orig })

	ui := &termiotest.Mock{}
	EmitProjectDockerfileDiagnostics(ui, ReadProjectDockerfile(configpaths.Get()), dockerOff)

	joined := strings.Join(ui.WarnCalls, "\n")
	for _, want := range []string{"docker: on (project Dockerfile marker)"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected a diagnostic mentioning %q, got %v", want, ui.WarnCalls)
		}
	}
}

// TestRenderDockerfileInstallsHostOpenerShim covers the final-stage wiring: the
// shim names are symlinks to the compiled guest helper in /usr/local/bin, which
// precedes /usr/bin on PATH so it shadows a real xdg-open a custom base might
// ship, and BROWSER points at xdg-open so claude-code skips its headless
// no_display guard.
func TestRenderDockerfileInstallsHostOpenerShim(t *testing.T) {
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	final := finalStage(t, mustRender(t, a, nil, dockerOn))
	target := guest.HelperPath
	for _, want := range []string{
		"RUN " + guest.HelperPath + " ln " + target + " /usr/local/bin/xdg-open",
		guest.HelperPath + " ln " + target + " /usr/local/bin/notify-send",
		target + " ln " + target + " /usr/local/bin/x-www-browser",
		target + " ln " + target + " /usr/local/bin/sensible-browser",
		`ENV BROWSER="xdg-open"`,
	} {
		if !strings.Contains(final, want) {
			t.Errorf("final stage lacks %q; got:\n%s", want, final)
		}
	}
	if strings.Contains(final, "xdg-open.sh") {
		t.Errorf("final stage still installs the removed shell shim; got:\n%s", final)
	}
}

func TestRenderDockerfileManagedComposition(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	s := mustRender(t, a, nil, dockerOff)
	for _, want := range []string{
		"FROM docker.io/library/debian:trixie-slim AS agents-sandbox-base",
		"FROM docker.io/library/debian:trixie-slim AS agents-sandbox-toolbase",
		"FROM agents-sandbox-toolbase AS agents-sandbox-agent",
		"FROM agents-sandbox-base AS agents-sandbox-runner",
		"ARG OPENCODE2_VERSION",
		"ARG DOCKERFILE_ID",
		"LABEL org.agents-sandbox.dockerfile-id=$DOCKERFILE_ID",
		"ARG IDENTITY_PROJECT_DOCKERFILE_HASH",
		"ARG IDENTITY_AGENT_VERSION",
		"ARG IDENTITY_DOCKER",
		"ARG IDENTITY_DOCKER_COMPOSE",
		"LABEL org.agents-sandbox.identity.dockerfile-hash=$IDENTITY_PROJECT_DOCKERFILE_HASH",
		"LABEL org.agents-sandbox.identity.agent-version=$IDENTITY_AGENT_VERSION",
		"LABEL org.agents-sandbox.identity.docker=$IDENTITY_DOCKER",
		"LABEL org.agents-sandbox.identity.docker-compose=$IDENTITY_DOCKER_COMPOSE",
		"LABEL org.agents-sandbox.identity.user=$IDENTITY_USER",
		"> /etc/agents-sandbox/agent-source",
		"COPY --from=agents-sandbox-agent /opt/agents-sandbox /opt/agents-sandbox",
		`ENV PATH="${PATH}:/opt/agents-sandbox/bin"`,
		"groupadd -f -g \"$USER_GID\" dev",
		"LABEL org.agents-sandbox.managed=true",
		"LABEL " + guestHelperLabelKey + "=" + guestHelperLabelValue,
		"WORKDIR /workspace",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rendered Dockerfile missing %q", want)
		}
	}
	if strings.Contains(s, "agents-sandbox-docker") {
		t.Error("docker stage must be absent when docker is disabled")
	}
}

// TestRenderDockerfileQualifiesDistroBase pins that the embedded managed-base
// tools block and the tool base pull the distro image by its fully qualified
// reference, so the build never depends on the engine's short-name resolution
// configuration.
func TestRenderOpenCode2AliasesOpenCode(t *testing.T) {
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	rendered := mustRender(t, a, nil, dockerOff)
	if !strings.Contains(rendered, "ln -s opencode2 /opt/agents-sandbox/bin/opencode") {
		t.Errorf("opencode2 image must alias opencode to opencode2; got:\n%s", rendered)
	}
	if !strings.Contains(rendered, `command -v opencode2`) {
		t.Errorf("agent adoption must still probe opencode2, not the opencode alias; got:\n%s", rendered)
	}
}

func TestRenderDockerfileQualifiesDistroBase(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	s := mustRender(t, a, nil, dockerOff)
	for _, want := range []string{
		"FROM " + distroBaseRef + " AS " + baseStageAlias,
		"FROM " + distroBaseRef + " AS " + toolbaseStageAlias,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rendered Dockerfile missing %q; got:\n%s", want, s)
		}
	}
	if strings.Contains(s, "FROM debian:trixie-slim") {
		t.Error("the distro base must be pulled by its qualified reference")
	}
}

// TestRenderDockerfileOmitsNodeStageForNodeFreeAgent guards #133: an agent that
// does not need node (opencode) must not emit the node stage at all, the agent
// stage must start from the base stage, and the agent stage must create
// /opt/agents-sandbox/bin itself since it no longer inherits the node stage.
func TestRenderDockerfileOmitsNodeStageForNodeFreeAgent(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	s := mustRender(t, a, nil, dockerOff)
	if strings.Contains(s, "AS "+nodeStageAlias) || strings.Contains(s, "nodejs.org/dist") {
		t.Errorf("a node-free agent must not emit the node stage; got:\n%s", s)
	}
	if !strings.Contains(s, "FROM agents-sandbox-toolbase AS "+agentStageAlias) {
		t.Errorf("agent stage must start from the tool base without node; got:\n%s", s)
	}
	if !strings.Contains(s, "mkdir -p "+toolBin) {
		t.Errorf("agent stage must create %s so the tool COPY source exists; got:\n%s", toolBin, s)
	}
}

// TestRenderDockerfileEmitsNodeStageForPi guards that the one node-dependent
// agent (pi, an npm-installed node bundle) still gets the node stage and that
// its agent stage starts from it.
func TestRenderDockerfileEmitsNodeStageForPi(t *testing.T) {
	a, ok := agent.Lookup("pi")
	if !ok {
		t.Fatal("pi agent not registered")
	}
	s := mustRender(t, a, nil, dockerOff)
	for _, want := range []string{
		"FROM agents-sandbox-toolbase AS " + nodeStageAlias,
		"FROM " + nodeStageAlias + " AS " + agentStageAlias,
		"ARG NODE_VERSION=" + nodeVersion,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("pi render missing %q; got:\n%s", want, s)
		}
	}
}

// TestRenderDockerfileAgentConfigInFinalStage guards the multistage regression
// where the agent ENV and label were emitted into a non-final stage: Docker
// drops config directives not reachable from the final FROM, so agent env (read
// back from image inspect) and provenance must live in the runner stage.
// TestRenderDockerfileToolVersionsInContent guards that every tool stage carries
// its pinned version as an ARG default in the rendered Dockerfile content. A
// bump then changes the build's content identity and Docker invalidates that
// stage's install layer from the ARG line, independent of whether the builder
// tracks the version build arg.
func TestRenderDockerfileToolVersionsInContent(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	s := mustRender(t, a, nil, dockerOn)
	for _, want := range []string{
		"ARG OPENCODE2_VERSION=" + testAgentVersion,
		"ARG DOCKER_VERSION=" + dockerVersion,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rendered Dockerfile missing %q; got:\n%s", want, s)
		}
	}
}

// TestRenderDockerfileAgentVersionChangesContent guards the fix for the
// stale-agent-layer bug: changing the agent version must change the rendered
// Dockerfile content, so the agent install layer is invalidated even when the
// builder does not put the OPENCODE_VERSION build arg into the cache key.
func TestRenderDockerfileAgentVersionChangesContent(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	first := string(renderBytesVersion(t, a, "1.0.0", nil, dockerOff))
	second := string(renderBytesVersion(t, a, "2.0.0", nil, dockerOff))
	if first == second {
		t.Error("changing the agent version must change the rendered Dockerfile content")
	}
	if !strings.Contains(second, "ARG OPENCODE2_VERSION=2.0.0") {
		t.Errorf("rendered Dockerfile must carry the pinned agent version; got:\n%s", second)
	}
}

func TestRenderDockerfileAgentConfigInFinalStage(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	s := mustRender(t, a, nil, dockerOff)
	final := finalStage(t, s)
	spec := a.ImageSpec()
	for _, want := range []string{
		"LABEL org.agents-sandbox.agent=" + a.Name(),
	} {
		if !strings.Contains(final, want) {
			t.Errorf("final runner stage missing %q; got:\n%s", want, final)
		}
	}
	if len(spec.AgentEnv) == 0 {
		t.Fatal("test agent has no AgentEnv to assert")
	}
	for k, v := range spec.AgentEnv {
		want := "ENV " + k + "=" + v
		if !strings.Contains(final, want) {
			t.Errorf("final runner stage missing %q; got:\n%s", want, final)
		}
	}
	if !strings.Contains(final, "OPENCODE_DISABLE_AUTOUPDATE=true") {
		t.Errorf("final runner stage missing OPENCODE_DISABLE_AUTOUPDATE=true; got:\n%s", final)
	}
}

// TestRenderDockerfileFinalStageUsesAppendingPath guards requirement 2: the
// runner appends /opt/agents-sandbox/bin so a base-provided binary keeps
// precedence. The node stage may still prepend internally.
func TestRenderDockerfileFinalStageUsesAppendingPath(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	s := mustRender(t, a, nil, dockerOff)
	final := finalStage(t, s)
	if !strings.Contains(final, `ENV PATH="${PATH}:/opt/agents-sandbox/bin"`) {
		t.Errorf("final runner stage must append toolBin to PATH; got:\n%s", final)
	}
	if strings.Contains(final, `ENV PATH="/opt/agents-sandbox/bin:${PATH}"`) {
		t.Errorf("final runner stage must not prepend toolBin to PATH; got:\n%s", final)
	}
}

// TestRenderDockerfileSetsAuthoritativeImagePath guards that the composed PATH
// is recorded for the profile.d merge, after the final PATH directive so it
// captures every ENV PATH contribution.
func TestRenderDockerfileSetsAuthoritativeImagePath(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	final := finalStage(t, mustRender(t, a, nil, dockerOn))
	pathIdx := strings.Index(final, `ENV PATH="/home/dev/.local/bin:${PATH}"`)
	imgIdx := strings.Index(final, `ENV AGENTS_SANDBOX_IMAGE_PATH="${PATH}"`)
	if imgIdx < 0 {
		t.Fatalf("final stage must record AGENTS_SANDBOX_IMAGE_PATH; got:\n%s", final)
	}
	if pathIdx < 0 || imgIdx < pathIdx {
		t.Errorf("AGENTS_SANDBOX_IMAGE_PATH must be set after the final PATH directive; got:\n%s", final)
	}
}

// TestRenderDockerfileInstallsProfilePathScript guards that the merge script is
// installed into /etc/profile.d so login shells (which source it after the PATH
// reset) pick up the image's entries.
func TestRenderDockerfileInstallsProfilePathScript(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	final := finalStage(t, mustRender(t, a, nil, dockerOn))
	if !strings.Contains(final, "COPY "+pathMergeAsset+" "+pathMergeDest) {
		t.Errorf("final stage must COPY %s to %s; got:\n%s", pathMergeAsset, pathMergeDest, final)
	}
}

// TestRenderDockerfileIncludesGuestHelperStage pins that every agent's runner
// image compiles the static guest helper in a cached tool stage and copies the
// binary under the root-owned helper directory.
func TestRenderDockerfileIncludesGuestHelperStage(t *testing.T) {
	for _, name := range []string{"opencode2", "pi", "claude-code"} {
		t.Run(name, func(t *testing.T) {
			a, ok := agent.Lookup(name)
			if !ok {
				t.Fatalf("%s agent not registered", name)
			}
			rendered := mustRender(t, a, nil, dockerOn)
			for _, want := range []string{
				"FROM agents-sandbox-toolbase AS agents-sandbox-guest",
				"ARG GUEST_HELPER_GO_VERSION=1.27.5",
				"COPY guestcmd /src/guestcmd",
				"CGO_ENABLED=0 GOOS=linux GOTOOLCHAIN=local GOPROXY=off",
				`/usr/local/go/bin/go build -trimpath -ldflags="-s -w" -o /out/agents-sandbox-guest .`,
				"COPY --from=agents-sandbox-guest /out/agents-sandbox-guest " + guest.HelperPath,
			} {
				if !strings.Contains(rendered, want) {
					t.Errorf("rendered Dockerfile missing %q; got:\n%s", want, rendered)
				}
			}
			guestLoc := stageFromLine("agents-sandbox-guest").FindStringIndex(rendered)
			runnerLoc := stageFromLine(runnerStageAlias).FindStringIndex(rendered)
			if guestLoc == nil || runnerLoc == nil {
				t.Fatalf("rendered Dockerfile missing guest or runner stage; got:\n%s", rendered)
			}
			if guestLoc[0] > runnerLoc[0] {
				t.Errorf("guest helper stage must be emitted before the runner stage; got:\n%s", rendered)
			}
			if final := finalStage(t, rendered); !strings.Contains(
				final,
				"COPY --from=agents-sandbox-guest /out/agents-sandbox-guest "+guest.HelperPath,
			) {
				t.Errorf("runner stage does not copy the guest helper binary; got:\n%s", final)
			}
		})
	}
}

// TestRenderDockerfileSecuresGuestHelperAncestors pins that the runner enforces
// the helper's root-owned, dev-unwritable ancestor chain after the user body
// and before any build step invokes the helper as root, while keeping it
// traversable by dev.
func TestRenderDockerfileSecuresGuestHelperAncestors(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	bodyLine := "RUN chmod 0777 /opt/agents-sandbox /opt/agents-sandbox/libexec"
	project := []byte("FROM debian:trixie-slim\n" + bodyLine + "\n")
	final := finalStage(t, mustRender(t, a, project, dockerOff))

	directories := "/ /opt /opt/agents-sandbox /opt/agents-sandbox/libexec"
	ancestorCheck := "RUN set -e; for d in " + directories + "; do"
	bodyIndex := strings.Index(final, bodyLine)
	copyIndex := strings.Index(
		final,
		"COPY --from=agents-sandbox-guest /out/agents-sandbox-guest "+guest.HelperPath,
	)
	checkIndex := strings.Index(final, ancestorCheck)
	adoptionIndex := strings.Index(final, guest.HelperPath+" mkdir /etc/agents-sandbox")
	if bodyIndex < 0 || copyIndex < 0 || checkIndex < 0 || adoptionIndex < 0 {
		t.Fatalf(
			"final stage missing helper chain step (body=%d copy=%d check=%d adoption=%d); got:\n%s",
			bodyIndex, copyIndex, checkIndex, adoptionIndex, final,
		)
	}
	if bodyIndex > copyIndex || copyIndex > checkIndex || checkIndex > adoptionIndex {
		t.Errorf(
			"helper protection must run after the body and helper copy, before adoption; got:\n%s",
			final,
		)
	}
	for _, want := range []string{
		`[ -d "$d" ] && [ ! -L "$d" ]`,
		`guest helper ancestor $d must be a real directory`,
		`[ -f ` + guest.HelperPath + ` ] && [ ! -L ` + guest.HelperPath + ` ]`,
		`guest helper ` + guest.HelperPath + ` must be a regular file`,
		guest.HelperPath + " chown 0:0 " + directories + " " + guest.HelperPath,
		guest.HelperPath + " chmod go-w " + directories,
		guest.HelperPath + " chmod a+x " + directories,
		guest.HelperPath + " chmod 0755 " + guest.HelperPath,
	} {
		if !strings.Contains(final, want) {
			t.Errorf("final stage lacks %q; got:\n%s", want, final)
		}
	}
}

// TestRenderDockerfileGuestHelperStageIsReserved pins that a project Dockerfile
// cannot declare the guest helper stage or reach it with FROM or COPY --from.
func TestRenderDockerfileGuestHelperStageIsReserved(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, tc := range []struct {
		name    string
		project string
	}{
		{"declares alias", "FROM ubuntu:24.04 AS agents-sandbox-guest\nRUN echo hi\n"},
		{"uses as final base", "FROM agents-sandbox-guest\nRUN echo hi\n"},
		{
			"copies from stage",
			"FROM alpine:3.20\nCOPY --from=agents-sandbox-guest /out/agents-sandbox-guest /tmp/helper\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := RenderDockerfile(a, testAgentVersion, []byte(tc.project), dockerOff)
			if err == nil || !strings.Contains(err.Error(), "reserved stage") {
				t.Errorf("RenderDockerfile() = %v, want the reserved-stage rejection", err)
			}
		})
	}
}

func TestRenderDockerfileStageOrder(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	s := mustRender(t, a, nil, dockerOn)
	order := []string{
		"FROM docker.io/library/debian:trixie-slim AS agents-sandbox-toolbase",
		"FROM agents-sandbox-toolbase AS agents-sandbox-agent",
		"FROM agents-sandbox-toolbase AS agents-sandbox-docker",
		"FROM agents-sandbox-toolbase AS agents-sandbox-buildx",
		"FROM docker.io/library/debian:trixie-slim AS agents-sandbox-base",
		"FROM agents-sandbox-base AS agents-sandbox-runner",
	}
	prev := -1
	for _, stage := range order {
		idx := strings.Index(s, stage)
		if idx < 0 {
			t.Fatalf("rendered Dockerfile missing stage %q", stage)
		}
		if idx < prev {
			t.Errorf("stage %q out of order", stage)
		}
		prev = idx
	}
}

func TestRenderDockerfileDockerStage(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	s := mustRender(t, a, nil, dockerOn)
	for _, want := range []string{
		"FROM agents-sandbox-toolbase AS agents-sandbox-docker",
		"ARG DOCKER_VERSION=29.10.2",
		"for archive in docker docker-rootless-extras; do",
		"download.docker.com/linux/static/stable/$(uname -m)/${archive}-${DOCKER_VERSION}.tgz",
		"COPY --from=agents-sandbox-docker /opt/agents-sandbox /opt/agents-sandbox",
		"> /etc/agents-sandbox/docker-source",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rendered Dockerfile missing %q", want)
		}
	}
	if strings.Contains(s, "daemon.json") {
		t.Error("the vfs storage driver must not be written to daemon.json at build time")
	}
}

// TestRenderDockerfileDockerAdoptionGrantsNoDockerGroup guards the rootless
// engine (#487): membership in the docker group reaches a rootful socket and is
// root-equivalent, so the adoption block must not grant it.
func TestRenderDockerfileDockerAdoptionGrantsNoDockerGroup(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	final := finalStage(t, mustRender(t, a, nil, dockerOn))
	for _, grant := range []string{"usermod -aG docker", "groupadd -f docker"} {
		if strings.Contains(final, grant) {
			t.Errorf("the final stage must not grant the docker group (%q); got:\n%s", grant, final)
		}
	}
}

// TestRenderDockerfileDockerChecksRootlessPrereqs pins the rootless runtime's
// build-time contract: the final stage verifies the rootless prerequisites after
// the user body for every engine source (a base-provided dockerd runs rootless
// too), and gives dev subordinate id ranges.
func TestRenderDockerfileDockerChecksRootlessPrereqs(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM fedora:latest\nRUN dnf install -y shadow-utils slirp4netns iproute\n")
	final := finalStage(t, mustRender(t, a, project, dockerOn))

	bodyIdx := strings.Index(final, "RUN dnf install")
	checkIdx := strings.Index(final, "rootless docker prerequisite missing")
	if checkIdx < 0 {
		t.Fatalf("the final stage must check the rootless prerequisites; got:\n%s", final)
	}
	if bodyIdx < 0 || checkIdx < bodyIdx {
		t.Errorf("the rootless check must run after the user body; got:\n%s", final)
	}
	for _, want := range []string{
		"newuidmap newgidmap slirp4netns ip rootlesskit dockerd-rootless.sh",
		`for f in /etc/subuid /etc/subgid; do grep -q '^dev:' "$f" || echo 'dev:100000:65536' >> "$f"; done`,
	} {
		if !strings.Contains(final, want) {
			t.Errorf("the final stage is missing %q; got:\n%s", want, final)
		}
	}
	// The tool-only static prerequisites close their guard with "fi;"; the
	// rootless check must follow it, not sit inside it.
	guardEnd := strings.Index(final, "fi;")
	if guardEnd < 0 || checkIdx < guardEnd {
		t.Errorf("the rootless check must not be limited to the tool-installed engine; got:\n%s", final)
	}
}

// TestRenderDockerfileDockerPrereqsCheckedInFinalStage guards the custom-base
// regression where the runtime prerequisite check (iptables, git, ps, xz) lived
// in the download stage, which starts from the raw base image and so cannot see
// prerequisites a project body installs later. The check must run in the final
// stage, after the user body; the download stage must not reject a base that
// only gains the runtime prerequisites in the body.
func TestRenderDockerfileDockerPrereqsCheckedInFinalStage(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM fedora:latest\nRUN dnf install -y iptables git procps-ng xz curl tar\n")
	s := mustRender(t, a, project, dockerOn)

	docker := stageBlock(t, s, dockerStageAlias)
	if strings.Contains(docker, "docker prerequisite missing") {
		t.Errorf("the docker install stage must not check runtime prerequisites; got:\n%s", docker)
	}

	final := finalStage(t, s)
	bodyIdx := strings.Index(final, "RUN dnf install")
	checkIdx := strings.Index(final, "docker prerequisite missing")
	if checkIdx < 0 {
		t.Fatalf("the final stage must check docker runtime prerequisites; got:\n%s", final)
	}
	if bodyIdx < 0 || checkIdx < bodyIdx {
		t.Errorf("the prerequisite check must run after the user body; got:\n%s", final)
	}
	// A base that ships its own engine must not be forced to carry the static
	// tarball prerequisites, so the check is guarded by the tool provenance.
	guardIdx := strings.Index(final, `"$(cat /etc/agents-sandbox/docker-source)" = tool`)
	if guardIdx < 0 || guardIdx > checkIdx {
		t.Errorf("the prerequisite check must be guarded by the docker-source=tool provenance; got:\n%s", final)
	}
}

// TestRenderDockerfileDockerPrereqsExcludeDownloadTools guards #143: the docker
// runtime prerequisite check must not require curl or tar, which are needed only
// by the download (now in the tool base), not at runtime.
func TestRenderDockerfileDockerPrereqsExcludeDownloadTools(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	final := finalStage(t, mustRender(t, a, nil, dockerOn))
	if !strings.Contains(final, "iptables git ps xz") {
		t.Errorf("the docker prerequisite check must keep the runtime prerequisites; got:\n%s", final)
	}
	if strings.Contains(final, "iptables git ps xz curl tar") {
		t.Errorf("the docker prerequisite check must not require curl/tar; got:\n%s", final)
	}
}

// TestRenderDockerfileHasNoGuestToolRequirerBlock guards that no runner image
// emits the retired per-agent guest runtime tool check: the launcher's in-VM
// HTTP calls run through the bundled agents-sandbox-guest helper, not a
// base-provided curl.
func TestRenderDockerfileHasNoGuestToolRequirerBlock(t *testing.T) {
	for _, name := range agent.Names() {
		a, ok := agent.Lookup(name)
		if !ok {
			t.Fatalf("agent %q not registered", name)
		}
		final := finalStage(t, mustRender(t, a, nil, dockerOff))
		if strings.Contains(final, "agent runtime tool missing") {
			t.Errorf("%s: final stage must not emit a guest-tool-requirer check; got:\n%s", name, final)
		}
	}
}

// TestRenderDockerfilePointsQwenAtItsSystemSettings guards that qwen reads the
// system settings file the launcher ships: it is copied after the tool tree that
// holds its directory, and the final stage names it in
// QWEN_CODE_SYSTEM_SETTINGS_PATH.
func TestRenderDockerfilePointsQwenAtItsSystemSettings(t *testing.T) {
	a, _ := agent.Lookup("qwen-code")
	rendered := mustRender(t, a, nil, dockerOff)

	const settings = "/opt/agents-sandbox/qwen-code/system-settings.json"
	final := finalStage(t, rendered)
	treeCopy := strings.Index(final, "COPY --from="+agentStageAlias)
	settingsCopy := strings.Index(final, "COPY hooks-qwen-code.json "+settings)
	if treeCopy < 0 || settingsCopy < treeCopy {
		t.Errorf("tool tree copied at %d, settings at %d, want the settings after the tree", treeCopy, settingsCopy)
	}
	if !strings.Contains(final, "ENV QWEN_CODE_SYSTEM_SETTINGS_PATH="+settings) {
		t.Errorf("the final stage must point qwen at the system settings file; got:\n%s", final)
	}
	if strings.Contains(rendered, "/etc/qwen-code") {
		t.Errorf("rendered Dockerfile must not name the default /etc/qwen-code path; got:\n%s", rendered)
	}
}

// TestRenderDockerfileChecksAgentRuntimeLibs guards the custom-base contract for
// an agent whose provisioned runtime links a system library: hermes's managed
// Node.js needs libatomic.so.1, so the final stage must verify it after the user
// body, glibc-only, and an agent that declares no library must emit no check.
// The check resolves ldconfig from PATH and the standard sbin locations, so a
// base that narrows PATH to /usr/bin still verifies the library.
func TestRenderDockerfileChecksAgentRuntimeLibs(t *testing.T) {
	hermes, _ := agent.Lookup("hermes")
	final := finalStage(t, mustRender(t, hermes, nil, dockerOff))

	if !strings.Contains(final, "agent runtime library missing") {
		t.Fatalf("the final stage must verify hermes's runtime library; got:\n%s", final)
	}
	for _, want := range []string{
		"for lib in libatomic.so.1;",
		`"$ldconfig_bin" -p`,
		"command -v ldconfig",
		"/sbin/ldconfig",
		"/usr/sbin/ldconfig",
		"getconf GNU_LIBC_VERSION",
	} {
		if !strings.Contains(final, want) {
			t.Errorf("the runtime-library check must contain %q; got:\n%s", want, final)
		}
	}

	opencode, _ := agent.Lookup("opencode2")
	other := finalStage(t, mustRender(t, opencode, nil, dockerOff))
	if strings.Contains(other, "agent runtime library missing") {
		t.Errorf("opencode declares no runtime library, so no check is expected; got:\n%s", other)
	}
}

// TestRenderDockerfileManagedBaseInstallsLibatomic pins the managed base's
// provisioned packages: hermes's managed Node.js links libatomic.so.1 on glibc,
// and the agent stage that installs libatomic1 is discarded, so the embedded
// managed base must install it for the runner image to carry it.
func TestRenderDockerfileManagedBaseInstallsLibatomic(t *testing.T) {
	if !strings.Contains(string(embeddedBaseToolsBlock), "libatomic1") {
		t.Errorf("the managed base must install libatomic1; got:\n%s", embeddedBaseToolsBlock)
	}
}

// TestRenderDockerfileManagedBaseInstallsFuseOverlayfs pins the managed base's
// docker system packages: the docker stage installs only the static tarballs
// into toolDir, which is all the runner copies from it, so system packages must
// come from the base. fuse-overlayfs is what detached/dockerd.go probes for to select
// fuse-overlayfs over vfs (#489); uidmap, slirp4netns, and iproute2 are the
// rootless engine's runtime (#487). libfuse3-4 is not pinned: fuse-overlayfs
// depends on it, so apt installs it with the driver.
func TestRenderDockerfileManagedBaseInstallsFuseOverlayfs(t *testing.T) {
	base := string(embeddedBaseToolsBlock)
	for _, pkg := range []string{"fuse-overlayfs", "uidmap", "slirp4netns", "iproute2"} {
		if !strings.Contains(base, pkg) {
			t.Errorf("the managed base must install %s; got:\n%s", pkg, base)
		}
	}
}

// TestRenderDockerfileManagedBaseInstallsGitFromBackports pins the managed
// base's git source: trixie's git 2.47 refuses a repository whose host git
// (>= 2.48) recorded relative worktrees, so git comes from trixie-backports.
func TestRenderDockerfileManagedBaseInstallsGitFromBackports(t *testing.T) {
	base := string(embeddedBaseToolsBlock)
	for _, want := range []string{"Suites: trixie-backports", "install -y --no-install-recommends -t trixie-backports git"} {
		if !strings.Contains(base, want) {
			t.Errorf("the managed base must contain %q; got:\n%s", want, base)
		}
	}
}

// TestRenderDockerfileOwnsAgentToolTreeAtCopy guards the ownership handover:
// Hermes declares its checkout and tool store as owned paths, so the runner
// copies those with --chown=dev:dev while keeping bin and its launcher
// root-owned. There is no follow-up chown, no whole-tree copy, and the copies
// run before the image switches to USER dev.
func TestRenderDockerfileOwnsAgentToolTreeAtCopy(t *testing.T) {
	a, _ := agent.Lookup("hermes")
	final := finalStage(t, mustRender(t, a, nil, dockerOff))

	binCopy := "COPY --from=agents-sandbox-agent /opt/agents-sandbox/bin /opt/agents-sandbox/bin"
	binIdx := strings.Index(final, binCopy)
	if binIdx < 0 {
		t.Fatalf("the final stage must copy bin root-owned; got:\n%s", final)
	}
	if strings.Contains(
		final,
		"COPY --chown=dev:dev --from=agents-sandbox-agent /opt/agents-sandbox /opt/agents-sandbox",
	) {
		t.Errorf("the whole tool tree must not be dev-owned; got:\n%s", final)
	}
	if strings.Contains(final, "COPY --from=agents-sandbox-agent /opt/agents-sandbox /opt/agents-sandbox") {
		t.Errorf("the tool tree must not also be copied whole; got:\n%s", final)
	}
	agentCopies := 0
	for line := range strings.SplitSeq(final, "\n") {
		if strings.HasPrefix(line, "COPY --from=agents-sandbox-agent ") ||
			strings.HasPrefix(line, "COPY --chown=dev:dev --from=agents-sandbox-agent ") {
			agentCopies++
		}
	}
	if agentCopies != 3 {
		t.Errorf(
			"want one root bin copy and two owned copies from the agent stage, got %d; stage:\n%s",
			agentCopies,
			final,
		)
	}
	for _, owned := range []string{"/opt/agents-sandbox/hermes", "/opt/agents-sandbox/hermes-home"} {
		want := "COPY --chown=dev:dev --from=agents-sandbox-agent " + owned + " " + owned
		if !strings.Contains(final, want) {
			t.Errorf("the final stage must copy %s dev-owned; got:\n%s", owned, final)
		}
	}
	if strings.Contains(final, "chown -R") {
		t.Errorf("ownership must not be a separate chown layer; got:\n%s", final)
	}
	if strings.Contains(final, "/opt/agents-sandbox/bin/agents-sandbox-guest") {
		t.Errorf("the dev-owned tool bin must not contain the root-run guest helper; got:\n%s", final)
	}
	helperCopy := "COPY --from=agents-sandbox-guest /out/agents-sandbox-guest " + guest.HelperPath
	helperCopyIdx := strings.Index(final, helperCopy)
	if helperCopyIdx < 0 {
		t.Errorf("hermes runner stage must install the helper under the root-owned path; got:\n%s", final)
	}
	protectionIdx := strings.Index(final, "guest helper ancestor $d must be a real directory")
	if protectionIdx < 0 || protectionIdx < helperCopyIdx {
		t.Errorf("helper ancestor protection must run after the helper copy; got:\n%s", final)
	}
	devIdx := strings.LastIndex(final, "USER dev")
	if devIdx < 0 || binIdx > devIdx {
		t.Errorf("the ownership copies must run before the image switches to USER dev; got:\n%s", final)
	}
}

// stubOwnedToolPathAgent is a node-less stub agent that declares owned paths,
// so ownership validation can be exercised against RenderDockerfile.
type stubOwnedToolPathAgent struct {
	agent.Agent

	owned   []string
	require bool
}

func (stubOwnedToolPathAgent) Name() string { return "stub-owned" }

func (s stubOwnedToolPathAgent) ImageSpec() agent.ImageSpec {
	return agent.ImageSpec{
		VersionArg:     "STUB_VERSION",
		InstallCommand: "true",
		RequiresNode:   s.require,
		OwnedToolPaths: s.owned,
	}
}

// invalidOwnedToolPathsTestCases is the shared table of OwnedToolPaths values
// that must be refused by both RenderDockerfile and PlanImage: paths that
// would hand launcher binaries to dev, escape the tool dir, overlap, or
// combine with the node stage.
func invalidOwnedToolPathsTestCases() []struct {
	name  string
	owned []string
	node  bool
} {
	return []struct {
		name  string
		owned []string
		node  bool
	}{
		{name: "tool dir itself", owned: []string{"/opt/agents-sandbox"}},
		{name: "tool bin", owned: []string{"/opt/agents-sandbox/bin"}},
		{name: "under tool bin", owned: []string{"/opt/agents-sandbox/bin/hermes"}},
		{name: "outside tool dir", owned: []string{"/opt/other"}},
		{name: "relative", owned: []string{"agents-sandbox/hermes"}},
		{name: "unclean", owned: []string{"/opt/agents-sandbox/../hermes"}},
		{name: "duplicate", owned: []string{"/opt/agents-sandbox/hermes", "/opt/agents-sandbox/hermes"}},
		{name: "nested", owned: []string{"/opt/agents-sandbox/hermes", "/opt/agents-sandbox/hermes/sub"}},
		{
			name:  "nested in reverse order",
			owned: []string{"/opt/agents-sandbox/hermes/sub", "/opt/agents-sandbox/hermes"},
		},
		{name: "with node", owned: []string{"/opt/agents-sandbox/hermes"}, node: true},
	}
}

// TestRenderDockerfileRejectsInvalidOwnedToolPaths guards the ownership
// contract on OwnedToolPaths at the render entry point.
func TestRenderDockerfileRejectsInvalidOwnedToolPaths(t *testing.T) {
	for _, tc := range invalidOwnedToolPathsTestCases() {
		t.Run(tc.name, func(t *testing.T) {
			stub := stubOwnedToolPathAgent{owned: tc.owned, require: tc.node}
			if _, err := RenderDockerfile(stub, testAgentVersion, nil, dockerOff); err == nil {
				t.Errorf("RenderDockerfile accepted OwnedToolPaths %v; want an error", tc.owned)
			}
		})
	}
}

// TestRenderDockerfileNoChownForStatelessAgents guards that an agent which never
// writes into its installation gets no ownership handover.
func TestRenderDockerfileNoChownForStatelessAgents(t *testing.T) {
	for _, name := range []string{"opencode2", "pi", "claude-code", "codex"} {
		a, _ := agent.Lookup(name)
		final := finalStage(t, mustRender(t, a, nil, dockerOff))
		if strings.Contains(final, "chown -R") {
			t.Errorf("%s must not emit a tool-tree chown; got:\n%s", name, final)
		}
		if strings.Contains(final, "--chown=dev:dev") {
			t.Errorf("%s must not tag the tool-tree copy with --chown; got:\n%s", name, final)
		}
	}
}

// TestRenderDockerfileChecksLauncherTools guards the launcher's custom-base
// contract: migrates and home-volume prefill copy the home volume with tar, so
// every runner image must verify tar in the final stage, including the
// daemonless agents (pi, claude-code) that declare no agent tools. The host
// opener and daemon calls run through the bundled guest helper, so curl is not
// a launcher runtime tool.
func TestRenderDockerfileChecksLauncherTools(t *testing.T) {
	for _, name := range []string{"opencode2", "pi", "claude-code"} {
		a, ok := agent.Lookup(name)
		if !ok {
			t.Fatalf("agent %q not registered", name)
		}
		final := finalStage(t, mustRender(t, a, nil, dockerOff))
		if !strings.Contains(final, "for p in tar;") {
			t.Errorf("%s: the final stage must verify the launcher's tar; got:\n%s", name, final)
		}
		if !strings.Contains(
			final,
			"launcher runtime tool missing: $p (required to create and migrate a home volume)",
		) {
			t.Errorf("%s: the missing-tar error must name its launcher feature; got:\n%s", name, final)
		}
		if strings.Contains(final, "curl") {
			t.Errorf("%s: the final stage must not require or mention curl; got:\n%s", name, final)
		}
	}
}

// TestRenderDockerfileChecksPosixShellFloor guards the unconditional /bin/sh
// floor: launcher commands use /bin/sh as their default shell, shebang scripts
// and the login-shell fallback rely on it, and the volume scripts run `sh -c`,
// so every runner image must verify both /bin/sh and sh on PATH without
// requiring bash.
func TestRenderDockerfileChecksPosixShellFloor(t *testing.T) {
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("agent opencode2 not registered")
	}
	for _, tc := range []struct {
		name    string
		project []byte
	}{
		{name: "managed base"},
		{name: "custom base", project: []byte("FROM ubuntu:24.04\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			final := finalStage(t, mustRender(t, a, tc.project, dockerOff))
			if !strings.Contains(final, "[ -x /bin/sh ]") {
				t.Errorf("the final stage must verify /bin/sh; got:\n%s", final)
			}
			if !strings.Contains(final, "launcher runtime tool missing: /bin/sh") {
				t.Errorf("the missing-/bin/sh error must name the tool; got:\n%s", final)
			}
			if !strings.Contains(final, "for p in sh;") {
				t.Errorf("the final stage must verify sh on PATH; got:\n%s", final)
			}
			if !strings.Contains(
				final,
				"launcher runtime tool missing: $p (required on PATH by the volume scripts)",
			) {
				t.Errorf("the missing-sh error must name the volume scripts; got:\n%s", final)
			}
			if strings.Contains(final, "for p in bash;") {
				t.Errorf("the final stage must not require bash; got:\n%s", final)
			}
		})
	}
}

// TestRenderDockerfilePostBodyBlocksResetUserRoot guards I2: a user body ending
// in a non-root USER must not leak into the tool-owned adoption RUN blocks.
func TestRenderDockerfilePostBodyBlocksResetUserRoot(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM ubuntu:24.04\nRUN echo custom\nUSER 1000\n")

	// The agent adoption block is isolated by slicing from its preceding COPY
	// (which resets the copy context, not the user) up to the agent-source RUN.
	// The docker merge block sits in between when docker is enabled, so slicing
	// from the body would pick up docker's own USER root and make the agent
	// assertion vacuous.
	t.Run("agent block with docker enabled", func(t *testing.T) {
		s := mustRender(t, a, project, dockerOn)
		agentCopyIdx := strings.Index(s, "COPY --from="+agentStageAlias)
		agentIdx := strings.Index(s, "> /etc/agents-sandbox/agent-source")
		if agentCopyIdx < 0 || agentIdx < 0 || agentCopyIdx > agentIdx {
			t.Fatalf("rendered Dockerfile missing expected agent markers; got:\n%s", s)
		}
		agentBlock := s[agentCopyIdx:agentIdx]
		if !strings.Contains(agentBlock, "USER root") {
			t.Errorf("agent adoption block must reset to USER root after a non-root body; got:\n%s", agentBlock)
		}
	})

	t.Run("agent block with docker disabled", func(t *testing.T) {
		s := mustRender(t, a, project, dockerOff)
		bodyIdx := strings.Index(s, "RUN echo custom")
		agentIdx := strings.Index(s, "> /etc/agents-sandbox/agent-source")
		if bodyIdx < 0 || agentIdx < 0 || bodyIdx > agentIdx {
			t.Fatalf("rendered Dockerfile missing expected markers; got:\n%s", s)
		}
		agentBlock := s[bodyIdx:agentIdx]
		if strings.Contains(agentBlock, dockerAdoptionBlock()) {
			t.Fatalf("agent block slice unexpectedly contains the docker block; got:\n%s", agentBlock)
		}
		if !strings.Contains(agentBlock, "USER root") {
			t.Errorf("agent adoption block must reset to USER root after a non-root body; got:\n%s", agentBlock)
		}
	})

	// The docker adoption block follows the docker merge COPY, which is the
	// nearest preceding reset; slice from the body through the docker-source RUN.
	s := mustRender(t, a, project, dockerOn)
	bodyIdx := strings.Index(s, "RUN echo custom")
	dockerIdx := strings.Index(s, "> /etc/agents-sandbox/docker-source")
	if bodyIdx < 0 || dockerIdx < 0 || bodyIdx > dockerIdx {
		t.Fatalf("rendered Dockerfile missing expected docker markers; got:\n%s", s)
	}
	dockerBlock := s[bodyIdx:dockerIdx]
	if !strings.Contains(dockerBlock, "USER root") {
		t.Errorf("docker adoption block must reset to USER root after a non-root body; got:\n%s", dockerBlock)
	}
}

func TestRenderDockerfileOpencode2(t *testing.T) {
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	s := mustRender(t, a, nil, dockerOff)
	for _, want := range []string{
		"ARG OPENCODE2_VERSION",
		"LABEL org.agents-sandbox.agent=opencode2",
		"https://opencode.ai/v2/install",
		`cp /root/.opencode/bin/opencode /opt/agents-sandbox/bin/opencode2`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rendered opencode2 Dockerfile missing %q", want)
		}
	}
	if strings.Contains(s, "AS "+nodeStageAlias) || strings.Contains(s, "nodejs.org/dist") {
		t.Errorf("opencode2 must not emit the node stage; got:\n%s", s)
	}
}

// TestRenderDockerfileClaudeCodeNodeFree guards that claude-code renders its
// native installer and, like opencode/opencode2, emits no node stage.
func TestRenderDockerfileClaudeCodeNodeFree(t *testing.T) {
	a, ok := agent.Lookup("claude-code")
	if !ok {
		t.Fatal("claude-code agent not registered")
	}
	s := mustRender(t, a, nil, dockerOff)
	for _, want := range []string{
		"ARG CLAUDE_CODE_VERSION",
		"https://claude.ai/install.sh",
		`cp -L /root/.local/bin/claude /opt/agents-sandbox/bin/claude`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rendered claude-code Dockerfile missing %q; got:\n%s", want, s)
		}
	}
	if strings.Contains(s, "AS "+nodeStageAlias) || strings.Contains(s, "nodejs.org/dist") {
		t.Errorf("claude-code must not emit the node stage; got:\n%s", s)
	}
}

// TestRenderDockerfileCodexNodeFree guards that codex renders its GitHub
// release download into the tool bin and emits no node stage.
func TestRenderDockerfileCodexNodeFree(t *testing.T) {
	a, ok := agent.Lookup("codex")
	if !ok {
		t.Fatal("codex agent not registered")
	}
	s := mustRender(t, a, nil, dockerOff)
	for _, want := range []string{
		"ARG CODEX_VERSION",
		"https://github.com/openai/codex/releases/download/",
		"/opt/agents-sandbox/codex",
		"/opt/agents-sandbox/bin/codex",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rendered codex Dockerfile missing %q; got:\n%s", want, s)
		}
	}
	if strings.Contains(s, "AS "+nodeStageAlias) || strings.Contains(s, "nodejs.org/dist") {
		t.Errorf("codex must not emit the node stage; got:\n%s", s)
	}
}

// TestRenderDockerfileToolStagesBuildOnToolbase is the red test for #143: the
// node, agent, docker, buildx, compose, and guest stages must build on the
// tool-owned agents-sandbox-toolbase, never on the user's custom base, so a
// custom base needs neither curl nor tar.
func TestRenderDockerfileToolStagesBuildOnToolbase(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM ubuntu:24.04\n")
	s := mustRender(t, a, project, dockerOn)

	if !strings.Contains(s, "FROM docker.io/library/debian:trixie-slim AS agents-sandbox-toolbase") {
		t.Errorf("render must emit the tool-owned tool base; got:\n%s", s)
	}
	if !strings.Contains(s, "apt-get install -y --no-install-recommends ca-certificates curl tar") {
		t.Errorf("the tool base must carry exactly the download tools; got:\n%s", s)
	}
	for _, want := range []string{
		"FROM agents-sandbox-toolbase AS agents-sandbox-agent",
		"FROM agents-sandbox-toolbase AS agents-sandbox-docker",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("tool stage must build on the tool base (%q); got:\n%s", want, s)
		}
	}
	if strings.Contains(s, "FROM agents-sandbox-base AS agents-sandbox-agent") ||
		strings.Contains(s, "FROM agents-sandbox-base AS agents-sandbox-docker") {
		t.Errorf("tool stages must not build on the user's base; got:\n%s", s)
	}
}

// TestRenderDockerfileToolStagesInstallUnconditionally guards that the tool
// stages no longer probe the base for the tool: they build on the fixed tool
// base, which never carries it, so the install runs unconditionally.
func TestRenderDockerfileToolStagesInstallUnconditionally(t *testing.T) {
	a, ok := agent.Lookup("pi")
	if !ok {
		t.Fatal("pi agent not registered")
	}
	s := mustRender(t, a, nil, dockerOn)
	for _, stage := range []string{nodeStageAlias, agentStageAlias, dockerStageAlias} {
		block := stageBlock(t, s, stage)
		if strings.Contains(block, "command -v") {
			t.Errorf("tool stage %q must not probe the base for the tool; got:\n%s", stage, block)
		}
	}
}

func TestRenderDockerfileCustomBase(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM ubuntu:24.04\nRUN apt-get update && apt-get install -y curl bash\n")
	s := mustRender(t, a, project, dockerOff)
	if !strings.Contains(s, "FROM ubuntu:24.04 AS agents-sandbox-base") {
		t.Errorf("custom base must be given the reserved base alias; got:\n%s", s)
	}
	if strings.Contains(s, "iptables") {
		t.Error("custom base must not get the apt base tools block")
	}
	bodyIdx := strings.Index(s, "apt-get install -y curl bash")
	runnerIdx := strings.Index(s, "FROM ubuntu:24.04 AS agents-sandbox-base")
	devIdx := strings.Index(s, `groupadd -f -g "$USER_GID" dev`)
	copyIdx := strings.Index(s, "COPY --from=agents-sandbox-agent")
	if bodyIdx < 0 || devIdx < 0 || copyIdx < 0 {
		t.Fatalf("rendered Dockerfile missing expected markers; got:\n%s", s)
	}
	if runnerIdx > devIdx {
		t.Error("runner stage FROM must precede the dev user block")
	}
	if devIdx > bodyIdx {
		t.Error("dev user must be created before the user-provided body")
	}
	if bodyIdx > copyIdx {
		t.Error("the tool COPY must run after the user body")
	}
}

func TestRenderDockerfileCustomBaseReusesAlias(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte(
		"FROM golang:1.24 AS build\nRUN go build -o /app .\nFROM debian:trixie-slim AS final\nCOPY --from=build /app /app\n",
	)
	s := mustRender(t, a, project, dockerOff)
	for _, want := range []string{
		"FROM golang:1.24 AS build",
		"FROM debian:trixie-slim AS final",
		"FROM agents-sandbox-toolbase AS agents-sandbox-agent",
		"FROM final AS agents-sandbox-runner",
		"COPY --from=build /app /app",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rendered Dockerfile missing %q; got:\n%s", want, s)
		}
	}
	if strings.Contains(s, "agents-sandbox-base") {
		t.Error("a user-declared final alias must be reused as the base alias")
	}
}

func TestRenderDockerfileManagedBaseFrom(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM agents-sandbox/runner-base:latest\nRUN apt-get install -y tree\n")
	s := mustRender(t, a, project, dockerOff)
	if !strings.Contains(s, "FROM docker.io/library/debian:trixie-slim AS agents-sandbox-base") {
		t.Error("managed FROM must be replaced with the embedded base tools block")
	}
	if strings.Contains(s, "agents-sandbox/runner-base") {
		t.Error("managed base reference must be replaced, not kept")
	}
	if !strings.Contains(s, "RUN apt-get install -y tree") {
		t.Error("user body must be preserved after the managed FROM")
	}
}

func TestRenderDockerfileDockerFromImpliesDocker(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM agents-sandbox/runner-base-docker:latest\nRUN echo hi\n")
	s := mustRender(t, a, project, dockerOff)
	if !strings.Contains(s, "agents-sandbox-docker") {
		t.Error("a runner-base-docker FROM must imply docker")
	}
	// The docker base is a managed base, so its final FROM must resolve to the
	// embedded base tools block, not be kept as a custom base.
	if !strings.Contains(s, "FROM "+distroBaseRef+" AS "+baseStageAlias) {
		t.Errorf("a managed docker base must be replaced with the embedded base tools block; got:\n%s", s)
	}
	if strings.Contains(s, "agents-sandbox/runner-base-docker") {
		t.Errorf("the managed docker base reference must be replaced, not kept; got:\n%s", s)
	}
}

func TestRenderDockerfileDockerMarkerInjection(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte(
		"FROM ubuntu:24.04\n" +
			"RUN apt-get install -y iptables\n" +
			"# agents-sandbox:docker\n" +
			"RUN echo post-docker\n",
	)
	s := mustRender(t, a, project, dockerOn)
	if strings.Contains(s, "# agents-sandbox:docker") {
		t.Error("the docker marker must be replaced in the rendered Dockerfile")
	}
	prereqIdx := strings.Index(s, "RUN apt-get install -y iptables")
	copyIdx := strings.Index(s, "COPY --from=agents-sandbox-docker")
	tailIdx := strings.Index(s, "RUN echo post-docker")
	if prereqIdx < 0 || copyIdx < 0 || tailIdx < 0 {
		t.Fatalf("rendered Dockerfile missing expected markers; got:\n%s", s)
	}
	if prereqIdx >= copyIdx || copyIdx >= tailIdx {
		t.Error("the docker copy must be injected at the marker, after prerequisites and before the tail")
	}
}

// TestRenderDockerfileComposeMarkerPositionsDockerBlock pins that a Compose
// marker enables Docker and positions the docker block like a Docker marker;
// when both marker lines appear, the first positions the block and later marker
// lines stay inert comments.
func TestRenderDockerfileComposeMarkerPositionsDockerBlock(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte(
		"FROM ubuntu:24.04\n" +
			"RUN apt-get install -y iptables\n" +
			"# agents-sandbox:docker-compose\n" +
			"RUN echo post-compose\n" +
			"# agents-sandbox:docker\n",
	)
	s := mustRender(t, a, project, dockerOff)
	if !strings.Contains(s, " AS "+dockerStageAlias) {
		t.Error("a compose marker must enable the docker stage")
	}
	prereqIdx := strings.Index(s, "RUN apt-get install -y iptables")
	copyIdx := strings.Index(s, "COPY --from=agents-sandbox-docker")
	tailIdx := strings.Index(s, "RUN echo post-compose")
	if prereqIdx < 0 || copyIdx < 0 || tailIdx < 0 {
		t.Fatalf("rendered Dockerfile missing expected markers; got:\n%s", s)
	}
	if prereqIdx >= copyIdx || copyIdx >= tailIdx {
		t.Error("the docker copy must be injected at the first marker, after prerequisites and before the tail")
	}
	if !strings.Contains(s, "# agents-sandbox:docker\n") {
		t.Error("a later marker line must remain a harmless comment")
	}
	if strings.Contains(s, "# agents-sandbox:docker-compose") {
		t.Error("the first marker line must be replaced in the rendered Dockerfile")
	}
}

func TestRenderDockerfileDockerMarkerAbsent(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM ubuntu:24.04\nRUN echo custom\n")
	s := mustRender(t, a, project, dockerOn)
	bodyIdx := strings.Index(s, "RUN echo custom")
	copyIdx := strings.Index(s, "COPY --from=agents-sandbox-docker")
	if bodyIdx < 0 || copyIdx < 0 || copyIdx < bodyIdx {
		t.Error("without a marker the docker copy must be appended after the user body")
	}
}

// TestRenderDockerfileBuildxStageAlwaysWithDocker pins that every
// docker-enabled image carries the buildx tool stage, whether docker came from
// a flag or a project marker, and that a docker-off image carries neither plugin
// stage, binary, version, or plugin directory reference.
func TestRenderDockerfileBuildxStageAlwaysWithDocker(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, tc := range []struct {
		name    string
		project []byte
		setting options.DockerSetting
	}{
		{"docker flag", nil, dockerOn},
		{"docker marker", []byte("FROM debian:trixie-slim\n# agents-sandbox:docker\nRUN echo hi\n"), dockerOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := mustRender(t, a, tc.project, tc.setting)
			if !strings.Contains(s, "FROM "+toolbaseStageAlias+" AS "+buildxStageAlias) {
				t.Errorf("render must emit FROM %s AS %s; got:\n%s", toolbaseStageAlias, buildxStageAlias, s)
			}
			stage := stageBlock(t, s, buildxStageAlias)
			for _, want := range []string{
				"ARG BUILDX_VERSION=" + buildxVersion,
				`case "$(uname -m)" in`,
				"x86_64) BUILDX_ARCH=amd64 ;;",
				"aarch64) BUILDX_ARCH=arm64 ;;",
				`*) echo "error: unsupported architecture: $(uname -m)" >&2; exit 1 ;;`,
				`https://github.com/docker/buildx/releases/download/${BUILDX_VERSION}/buildx-${BUILDX_VERSION}.linux-${BUILDX_ARCH}`,
				"-o " + buildxBinary,
				"chmod +x " + buildxBinary,
			} {
				if !strings.Contains(stage, want) {
					t.Errorf("buildx stage missing %q; got:\n%s", want, stage)
				}
			}
		})
	}

	off := mustRender(t, a, []byte("FROM debian:trixie-slim\nRUN echo hi\n"), dockerOff)
	for _, unwanted := range []string{
		" AS " + buildxStageAlias, " AS " + composeStageAlias,
		buildxVersion, composeVersion, buildxBinary, composeBinary, stagedPluginDir, pluginDir,
	} {
		if strings.Contains(off, unwanted) {
			t.Errorf("docker-off render must not contain %q; got:\n%s", unwanted, off)
		}
	}
}

// TestRenderDockerfileComposeStageOptional pins that the Compose tool stage is
// emitted only when effective Compose is on, from either the project marker or
// an explicit setting, and that Docker-only images omit it.
func TestRenderDockerfileComposeStageOptional(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	composeMarker := []byte("FROM debian:trixie-slim\n# agents-sandbox:docker-compose\nRUN echo hi\n")
	composeExplicit := options.DockerSetting{Compose: true, ComposeExplicit: true}
	for _, tc := range []struct {
		name    string
		project []byte
		setting options.DockerSetting
	}{
		{"compose marker", composeMarker, dockerOff},
		{"explicit compose", []byte("FROM debian:trixie-slim\nRUN echo hi\n"), composeExplicit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := mustRender(t, a, tc.project, tc.setting)
			if !strings.Contains(s, "FROM "+toolbaseStageAlias+" AS "+composeStageAlias) {
				t.Errorf("render must emit FROM %s AS %s; got:\n%s", toolbaseStageAlias, composeStageAlias, s)
			}
			stage := stageBlock(t, s, composeStageAlias)
			for _, want := range []string{
				"ARG COMPOSE_VERSION=" + composeVersion,
				"x86_64|aarch64) ;;",
				`*) echo "error: unsupported architecture: $(uname -m)" >&2; exit 1 ;;`,
				`https://github.com/docker/compose/releases/download/${COMPOSE_VERSION}/docker-compose-linux-$(uname -m)`,
				"-o " + composeBinary,
				"chmod +x " + composeBinary,
			} {
				if !strings.Contains(stage, want) {
					t.Errorf("compose stage missing %q; got:\n%s", want, stage)
				}
			}
		})
	}

	dockerOnly := mustRender(t, a, []byte("FROM debian:trixie-slim\n# agents-sandbox:docker\nRUN echo hi\n"), dockerOff)
	for _, unwanted := range []string{
		" AS " + composeStageAlias, composeVersion, composeBinary, "docker compose version",
	} {
		if strings.Contains(dockerOnly, unwanted) {
			t.Errorf("docker-only render must not contain %q; got:\n%s", unwanted, dockerOnly)
		}
	}
}

// TestRenderDockerfilePluginStageOrder pins the tool-stage order: the plugin
// stages follow the docker stage on the shared tool base and precede the base
// and runner stages, keeping node, agent, docker, buildx, compose, and guest
// caches independent.
func TestRenderDockerfilePluginStageOrder(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	s := mustRender(t, a, nil, options.DockerSetting{Compose: true, ComposeExplicit: true})
	order := []string{
		"FROM docker.io/library/debian:trixie-slim AS " + toolbaseStageAlias,
		"FROM " + toolbaseStageAlias + " AS " + agentStageAlias,
		"FROM " + toolbaseStageAlias + " AS " + dockerStageAlias,
		"FROM " + toolbaseStageAlias + " AS " + buildxStageAlias,
		"FROM " + toolbaseStageAlias + " AS " + composeStageAlias,
		"FROM docker.io/library/debian:trixie-slim AS " + baseStageAlias,
		"FROM " + baseStageAlias + " AS " + runnerStageAlias,
	}
	prev := -1
	for _, stage := range order {
		idx := strings.Index(s, stage)
		if idx < 0 {
			t.Fatalf("rendered Dockerfile missing stage %q; got:\n%s", stage, s)
		}
		if idx < prev {
			t.Errorf("stage %q out of order; got:\n%s", stage, s)
		}
		prev = idx
	}
}

const isolatedPluginProbeConfig = `config="$(mktemp -d)"; trap 'rm -rf "$config"' EXIT; \
    export DOCKER_CONFIG="$config"; \
    `

// TestRenderDockerfilePluginMergeBlock pins the runner merge order (docker tree,
// buildx binary, optional compose binary, dev probes before and after linking,
// then adoption checks), the single-copy invariant, and the probe/no-overwrite
// rules.
func TestRenderDockerfilePluginMergeBlock(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	final := finalStage(t, mustRender(t, a, nil, options.DockerSetting{Compose: true, ComposeExplicit: true}))
	buildxMarker := "/tmp/agents-sandbox-plugin-buildx-probe-ok"
	composeMarker := "/tmp/agents-sandbox-plugin-compose-probe-ok"
	for _, want := range []string{
		"COPY --from=" + guestStageAlias + " /out/agents-sandbox-guest " + guest.HelperPath,
		"COPY --from=" + dockerStageAlias + " " + toolDir + " " + toolDir,
		"COPY --from=" + buildxStageAlias + " " + buildxBinary + " " + buildxBinary,
		"COPY --from=" + composeStageAlias + " " + composeBinary + " " + composeBinary,
		"install -d " + pluginDir,
		"USER dev\nRUN set -e; " + isolatedPluginProbeConfig + "if docker buildx version >/dev/null 2>&1; then : > " + buildxMarker + "; fi",
		"if docker compose version >/dev/null 2>&1; then : > " + composeMarker + "; fi",
		"if [ -e " + buildxMarker + " ]; then \\\n      rm -f " + buildxMarker + ";",
		"if [ -e " + composeMarker + " ]; then \\\n      rm -f " + composeMarker + ";",
		"if [ -e " + pluginDir + "/docker-buildx ] || [ -L " + pluginDir + "/docker-buildx ]; then",
		"if [ -e " + pluginDir + "/docker-compose ] || [ -L " + pluginDir + "/docker-compose ]; then",
		guest.HelperPath + " ln " + buildxBinary + " " + pluginDir + "/docker-buildx",
		guest.HelperPath + " ln " + composeBinary + " " + pluginDir + "/docker-compose",
		"pre-existing docker buildx plugin is not working: " + pluginDir + "/docker-buildx",
		"pre-existing docker compose plugin is not working: " + pluginDir + "/docker-compose",
		"USER dev\nRUN set -e; " + isolatedPluginProbeConfig + "docker buildx version >/dev/null 2>&1 ||",
		"docker buildx plugin is unavailable after linking " + pluginDir + "/docker-buildx",
		"docker compose plugin is unavailable after linking " + pluginDir + "/docker-compose",
	} {
		if !strings.Contains(final, want) {
			t.Errorf("final stage missing %q; got:\n%s", want, final)
		}
	}
	if strings.Contains(final, "mv ") {
		t.Errorf("plugin binaries must be linked in place, never moved across layers; got:\n%s", final)
	}

	dockerCopy := strings.Index(final, "COPY --from="+dockerStageAlias)
	buildxCopy := strings.Index(final, "COPY --from="+buildxStageAlias)
	composeCopy := strings.Index(final, "COPY --from="+composeStageAlias)
	initialProbeIdx := strings.Index(
		final,
		"USER dev\nRUN set -e; "+isolatedPluginProbeConfig+"if docker buildx version",
	)
	linkIdx := strings.Index(final, "if [ -e "+buildxMarker+" ]; then")
	postProbeIdx := strings.Index(final, "USER dev\nRUN set -e; "+isolatedPluginProbeConfig+"docker buildx version")
	adoptIdx := strings.Index(final, "> /etc/agents-sandbox/docker-source")
	if dockerCopy < 0 || buildxCopy < 0 || composeCopy < 0 ||
		initialProbeIdx < 0 || linkIdx < 0 || postProbeIdx < 0 || adoptIdx < 0 {
		t.Fatalf("final stage missing expected merge/probe/link/adopt markers; got:\n%s", final)
	}
	assertDockerMergeHelperProtection(t, final, initialProbeIdx)
	if dockerCopy >= buildxCopy || buildxCopy >= composeCopy ||
		composeCopy >= initialProbeIdx || initialProbeIdx >= linkIdx ||
		linkIdx >= postProbeIdx || postProbeIdx >= adoptIdx {
		t.Errorf("merge/probe/link/adopt order is wrong; got:\n%s", final)
	}
	if got := strings.Count(final, "docker buildx version >/dev/null 2>&1"); got != 2 {
		t.Errorf("buildx must be probed as dev once before and once after linking, got %d; got:\n%s", got, final)
	}
	if got := strings.Count(final, "docker compose version >/dev/null 2>&1"); got != 2 {
		t.Errorf("compose must be probed as dev once before and once after linking, got %d; got:\n%s", got, final)
	}

	if got := strings.Count(final, "COPY --from="+buildxStageAlias); got != 1 {
		t.Errorf("buildx binary must be copied once, got %d COPY lines; got:\n%s", got, final)
	}
	if got := strings.Count(final, "COPY --from="+composeStageAlias); got != 1 {
		t.Errorf("compose binary must be copied once, got %d COPY lines; got:\n%s", got, final)
	}
	for line := range strings.SplitSeq(final, "\n") {
		if !strings.HasPrefix(line, "COPY ") {
			continue
		}
		if strings.Contains(line, pluginDir) {
			t.Errorf("plugin directory must be linked, not copied: %q", line)
		}
		fields := strings.Fields(line)
		if dest := fields[len(fields)-1]; dest == toolBin+"/docker-buildx" || dest == toolBin+"/docker-compose" {
			t.Errorf("bundled plugin binary must not overwrite a base toolBin target: %q", line)
		}
	}
}

func assertDockerMergeHelperProtection(t *testing.T, final string, initialProbeIdx int) {
	t.Helper()
	helperCopyIdx := strings.Index(
		final,
		"COPY --from="+guestStageAlias+" /out/agents-sandbox-guest "+guest.HelperPath,
	)
	ancestorIdx := strings.Index(
		final,
		"RUN set -e; for d in / /opt /opt/agents-sandbox /opt/agents-sandbox/libexec; do",
	)
	if helperCopyIdx < 0 || ancestorIdx < 0 {
		t.Fatalf("final stage missing helper copy or ancestor protection; got:\n%s", final)
	}
	if helperCopyIdx >= ancestorIdx || ancestorIdx >= initialProbeIdx {
		t.Errorf("helper protection must precede the dev plugin probes; got:\n%s", final)
	}
	if strings.Contains(final, "/tmp/agents-sandbox-guest") {
		t.Errorf("docker merge must run the protected helper path, not a /tmp copy; got:\n%s", final)
	}
}

// TestRenderDockerfilePluginMergeBlockWithoutCompose pins that a Docker-only
// image links buildx only and carries no Compose copy, probe, or symlink.
func TestRenderDockerfilePluginMergeBlockWithoutCompose(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	final := finalStage(t, mustRender(t, a, nil, dockerOn))
	for _, want := range []string{
		"COPY --from=" + buildxStageAlias + " " + buildxBinary + " " + buildxBinary,
		"USER dev\nRUN set -e; " + isolatedPluginProbeConfig + "if docker buildx version >/dev/null 2>&1",
		"USER dev\nRUN set -e; " + isolatedPluginProbeConfig + "docker buildx version >/dev/null 2>&1 ||",
		guest.HelperPath + " ln " + buildxBinary + " " + pluginDir + "/docker-buildx",
	} {
		if !strings.Contains(final, want) {
			t.Errorf("final stage missing %q; got:\n%s", want, final)
		}
	}
	for _, unwanted := range []string{
		composeStageAlias, composeBinary, "docker compose version", pluginDir + "/docker-compose",
	} {
		if strings.Contains(final, unwanted) {
			t.Errorf("docker-only final stage must not contain %q; got:\n%s", unwanted, final)
		}
	}
}

// TestRenderDockerfilePluginLinkPreservesBaseTargets pins that the bundled
// plugin binaries live only at their stable path, never in the base-visible
// toolBin, and that the root link step symlinks directly to that stable path
// only when the pre-link dev probe failed.
func TestRenderDockerfilePluginLinkPreservesBaseTargets(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	final := finalStage(t, mustRender(t, a, nil, options.DockerSetting{Compose: true, ComposeExplicit: true}))
	for _, plugin := range []struct {
		name   string
		binary string
		marker string
	}{
		{"docker-buildx", buildxBinary, pluginProbeMarker("buildx")},
		{"docker-compose", composeBinary, pluginProbeMarker("compose")},
	} {
		preserveIdx := strings.Index(final, "if [ -e "+plugin.marker+" ]; then")
		linkIdx := strings.Index(
			final,
			guest.HelperPath+" ln "+plugin.binary+" "+pluginDir+"/"+plugin.name+";",
		)
		if preserveIdx < 0 || linkIdx < 0 {
			t.Fatalf("final stage missing preserve/link step for %s; got:\n%s", plugin.name, final)
		}
		if preserveIdx >= linkIdx {
			t.Errorf("link of %s must only run in the failed-probe branch; got:\n%s", plugin.name, final)
		}
		preserveBranch := final[preserveIdx:linkIdx]
		if !strings.Contains(preserveBranch, "rm -f "+plugin.marker+";") {
			t.Errorf(
				"preserve branch for %s must remove only the probe marker; got:\n%s",
				plugin.name,
				preserveBranch,
			)
		}
		if strings.Contains(final, "mv -f "+plugin.binary) ||
			strings.Contains(final, "rm -f "+plugin.marker+" "+plugin.binary) {
			t.Errorf(
				"bundled plugin %s must stay at its stable path and be linked in place; got:\n%s",
				plugin.name,
				final,
			)
		}
		for line := range strings.SplitSeq(final, "\n") {
			if strings.HasPrefix(line, "COPY ") && strings.HasSuffix(line, " "+toolBin+"/"+plugin.name) {
				t.Errorf("COPY must not target the base plugin path: %q", line)
			}
		}
	}
}

// TestDockerPluginLinkBlockExact pins the exact generated plugin-link shell
// block, including the combined probe scripts, separators, root/user resets,
// marker cleanup, link targets, and trailing newline.
func TestDockerPluginLinkBlockExact(t *testing.T) {
	buildxMarker := pluginProbeMarker("buildx")
	composeMarker := pluginProbeMarker("compose")

	wantCompose := fmt.Sprintf(`USER root
RUN set -e; install -d %[1]s; rm -f %[2]s %[3]s
USER dev
RUN set -e; config="$(mktemp -d)"; trap 'rm -rf "$config"' EXIT; \
    export DOCKER_CONFIG="$config"; \
    if docker buildx version >/dev/null 2>&1; then : > %[2]s; fi; \
    if docker compose version >/dev/null 2>&1; then : > %[3]s; fi
USER root
RUN set -e; \
    if [ -e %[2]s ]; then \
      rm -f %[2]s; \
    else \
      if [ -e %[1]s/docker-buildx ] || [ -L %[1]s/docker-buildx ]; then \
        echo "error: pre-existing docker buildx plugin is not working: %[1]s/docker-buildx" >&2; exit 1; \
      fi; \
      %[6]s ln %[4]s %[1]s/docker-buildx; \
    fi; \
    if [ -e %[3]s ]; then \
      rm -f %[3]s; \
    else \
      if [ -e %[1]s/docker-compose ] || [ -L %[1]s/docker-compose ]; then \
        echo "error: pre-existing docker compose plugin is not working: %[1]s/docker-compose" >&2; exit 1; \
      fi; \
      %[6]s ln %[5]s %[1]s/docker-compose; \
    fi
USER dev
RUN set -e; config="$(mktemp -d)"; trap 'rm -rf "$config"' EXIT; \
    export DOCKER_CONFIG="$config"; \
    docker buildx version >/dev/null 2>&1 || \
      { echo "error: docker buildx plugin is unavailable after linking %[1]s/docker-buildx" >&2; exit 1; }; \
    docker compose version >/dev/null 2>&1 || \
      { echo "error: docker compose plugin is unavailable after linking %[1]s/docker-compose" >&2; exit 1; }
`, pluginDir, buildxMarker, composeMarker, buildxBinary, composeBinary, guest.HelperPath)
	if got := dockerPluginLinkBlock(true); got != wantCompose {
		t.Errorf("dockerPluginLinkBlock(true) =\n%q\nwant:\n%q", got, wantCompose)
	}

	wantDockerOnly := fmt.Sprintf(`USER root
RUN set -e; install -d %[1]s; rm -f %[2]s
USER dev
RUN set -e; config="$(mktemp -d)"; trap 'rm -rf "$config"' EXIT; \
    export DOCKER_CONFIG="$config"; \
    if docker buildx version >/dev/null 2>&1; then : > %[2]s; fi
USER root
RUN set -e; \
    if [ -e %[2]s ]; then \
      rm -f %[2]s; \
    else \
      if [ -e %[1]s/docker-buildx ] || [ -L %[1]s/docker-buildx ]; then \
        echo "error: pre-existing docker buildx plugin is not working: %[1]s/docker-buildx" >&2; exit 1; \
      fi; \
      %[4]s ln %[3]s %[1]s/docker-buildx; \
    fi
USER dev
RUN set -e; config="$(mktemp -d)"; trap 'rm -rf "$config"' EXIT; \
    export DOCKER_CONFIG="$config"; \
    docker buildx version >/dev/null 2>&1 || \
      { echo "error: docker buildx plugin is unavailable after linking %[1]s/docker-buildx" >&2; exit 1; }
`, pluginDir, buildxMarker, buildxBinary, guest.HelperPath)
	if got := dockerPluginLinkBlock(false); got != wantDockerOnly {
		t.Errorf("dockerPluginLinkBlock(false) =\n%q\nwant:\n%q", got, wantDockerOnly)
	}
}

// TestRenderDockerfileComposeMarkerPositionsCombinedBlock pins that the first
// recognized marker positions the combined docker/buildx/compose merge block and
// leaves later marker lines as inert comments.
func TestRenderDockerfileComposeMarkerPositionsCombinedBlock(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, tc := range []struct {
		name         string
		project      string
		wantInert    string
		wantReplaced string
	}{
		{
			name: "compose marker first",
			project: "FROM ubuntu:24.04\n" +
				"RUN apt-get install -y iptables\n" +
				"# agents-sandbox:docker-compose\n" +
				"RUN echo after-first\n" +
				"# agents-sandbox:docker\n",
			wantInert:    "# agents-sandbox:docker\n",
			wantReplaced: "# agents-sandbox:docker-compose",
		},
		{
			name: "docker marker first",
			project: "FROM ubuntu:24.04\n" +
				"RUN apt-get install -y iptables\n" +
				"# agents-sandbox:docker\n" +
				"RUN echo after-first\n" +
				"# agents-sandbox:docker-compose\n",
			wantInert:    "# agents-sandbox:docker-compose\n",
			wantReplaced: "# agents-sandbox:docker\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := mustRender(t, a, []byte(tc.project), dockerOff)
			prereqIdx := strings.Index(s, "RUN apt-get install -y iptables")
			buildxCopyIdx := strings.Index(s, "COPY --from="+buildxStageAlias)
			composeCopyIdx := strings.Index(s, "COPY --from="+composeStageAlias)
			linkIdx := strings.Index(s, "install -d "+pluginDir)
			tailIdx := strings.Index(s, "RUN echo after-first")
			if prereqIdx < 0 || buildxCopyIdx < 0 || composeCopyIdx < 0 || linkIdx < 0 || tailIdx < 0 {
				t.Fatalf("rendered Dockerfile missing expected markers; got:\n%s", s)
			}
			if prereqIdx >= buildxCopyIdx || buildxCopyIdx >= composeCopyIdx ||
				composeCopyIdx >= linkIdx || linkIdx >= tailIdx {
				t.Errorf("combined block must be injected at the first marker; got:\n%s", s)
			}
			if !strings.Contains(s, tc.wantInert) {
				t.Errorf("a later marker must remain a harmless comment (%q); got:\n%s", tc.wantInert, s)
			}
			if strings.Contains(s, tc.wantReplaced) {
				t.Errorf("the first marker must be replaced (%q); got:\n%s", tc.wantReplaced, s)
			}
		})
	}
}

func TestRenderDockerfileReservedAliasCollision(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, alias := range []string{
		baseStageAlias, toolbaseStageAlias, nodeStageAlias, agentStageAlias, dockerStageAlias,
		buildxStageAlias, composeStageAlias, guestStageAlias, runnerStageAlias,
	} {
		project := []byte("FROM ubuntu:24.04 AS " + alias + "\nRUN echo hi\n")
		if _, err := RenderDockerfile(a, testAgentVersion, project, dockerOff); err == nil {
			t.Errorf("declaring reserved alias %q must be a hard error", alias)
		}
	}
}

// TestRenderDockerfileReservedAliasCaseInsensitive guards the minor finding:
// Docker lower-cases stage names, so an upper-case reserved alias collides too.
func TestRenderDockerfileReservedAliasCaseInsensitive(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM ubuntu:24.04 AS AGENTS-SANDBOX-BASE\nRUN echo hi\n")
	_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
	if err == nil {
		t.Fatal("declaring reserved alias AGENTS-SANDBOX-BASE must be a hard error")
	}
	if !strings.Contains(err.Error(), "AGENTS-SANDBOX-BASE") {
		t.Errorf("error must report the alias spelling from the Dockerfile; got %q", err)
	}
}

// TestRenderDockerfileReservedAliasLowercaseFrom guards that a lowercase FROM
// line still reaches checkReservedAliases, so a lowercase reserved alias is a
// hard error rather than a silent collision.
func TestRenderDockerfileReservedAliasLowercaseFrom(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("from ubuntu:24.04 as agents-sandbox-base\nRUN echo hi\n")
	_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
	if err == nil {
		t.Fatal("declaring reserved alias agents-sandbox-base with a lowercase FROM must be a hard error")
	}
	if !strings.Contains(err.Error(), "agents-sandbox-base") {
		t.Errorf("error must report the alias spelling from the Dockerfile; got %q", err)
	}
}

// TestRenderDockerfileRejectsReservedStageAsFinalBase pins that a project
// final FROM cannot name a tool stage: the tool stages are emitted before the
// custom base stage, so that base would inherit the tool-stage CA trust and the
// CA-only env.
func TestRenderDockerfileRejectsReservedStageAsFinalBase(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, alias := range reservedStageAliases {
		project := []byte("FROM " + alias + "\nRUN echo hi\n")
		_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
		if err == nil || !strings.Contains(err.Error(), "reserved stage") {
			t.Errorf("final FROM %q = %v, want the reserved-stage rejection", alias, err)
		}
	}
}

// TestRenderDockerfileRejectsReservedStageThroughProjectAlias pins that
// resolving the project's own aliases cannot hide a reserved stage as the final
// base.
func TestRenderDockerfileRejectsReservedStageThroughProjectAlias(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM " + toolbaseStageAlias + " AS mybase\nFROM mybase\nRUN echo hi\n")
	_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
	if err == nil || !strings.Contains(err.Error(), "reserved stage") {
		t.Fatalf("error = %v, want the reserved-stage rejection", err)
	}
}

// TestRenderDockerfileCustomBaseAncestry pins that an ordinary custom base is
// still accepted and remains the runner's ancestry, never a tool stage.
func TestRenderDockerfileCustomBaseAncestry(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	rendered := mustRender(t, a, []byte("FROM alpine:3.20\nRUN echo hi\n"), dockerOff)
	if got := baseImageRef([]byte(rendered)); got != "alpine:3.20" {
		t.Errorf("runner base ancestry = %q, want the custom base alpine:3.20", got)
	}
	if !strings.Contains(rendered, "FROM alpine:3.20 AS "+baseStageAlias) {
		t.Errorf("rendered Dockerfile lacks the custom base stage:\n%s", rendered)
	}
	if strings.Contains(rendered, "FROM "+toolbaseStageAlias+" AS "+baseStageAlias) {
		t.Errorf("custom base must not build on the tool base:\n%s", rendered)
	}
}

// TestRenderDockerfileRejectsReservedStageThroughBuildArg pins that a final
// FROM cannot hide a reserved stage behind a build-argument reference, whose
// value the launcher cannot resolve before rendering.
func TestRenderDockerfileRejectsReservedStageThroughBuildArg(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, project := range []string{
		"ARG BASE=" + toolbaseStageAlias + "\nFROM ${BASE}\nRUN echo hi\n",
		"ARG BASE=" + toolbaseStageAlias + "\nFROM $BASE\nRUN echo hi\n",
	} {
		_, err := RenderDockerfile(a, testAgentVersion, []byte(project), dockerOff)
		if err == nil || !strings.Contains(err.Error(), "build argument") {
			t.Errorf("project %q = %v, want the build-argument rejection", project, err)
		}
	}
}

// TestRenderDockerfileRejectsQualifiedReservedStage pins that a registry- or
// namespace-qualified spelling of a reserved stage is still refused.
func TestRenderDockerfileRejectsQualifiedReservedStage(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, base := range []string{
		"docker.io/library/" + toolbaseStageAlias + ":latest",
		strings.ToUpper(toolbaseStageAlias),
	} {
		project := []byte("FROM " + base + "\nRUN echo hi\n")
		_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
		if err == nil || !strings.Contains(err.Error(), "reserved stage") {
			t.Errorf("FROM %s = %v, want the reserved-stage rejection", base, err)
		}
	}
}

// TestRenderDockerfileRejectsCopyFromReservedStage pins that a final-stage copy
// cannot pull the tool stage's installed CA trust store into the runner.
func TestRenderDockerfileRejectsCopyFromReservedStage(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, instruction := range []string{
		"COPY --from=" + toolbaseStageAlias + " /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/",
		"ADD --from=" + toolbaseStageAlias + " /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/",
		"COPY --chown=dev:dev --from=" + toolbaseStageAlias + " /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/",
		"COPY --from=\"" + toolbaseStageAlias + "\" /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/",
		"COPY --from='" + toolbaseStageAlias + "' /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/",
		"COPY --from=" + strings.ToUpper(toolbaseStageAlias) + " /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/",
		"COPY --from=docker.io/library/" + toolbaseStageAlias + ":latest /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/",
		"COPY \\\n  --from=" + toolbaseStageAlias + " /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/",
	} {
		project := []byte("FROM alpine:3.20\n" + instruction + "\n")
		_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
		if err == nil || !strings.Contains(err.Error(), "reserved stage") {
			t.Errorf("%s = %v, want the reserved-stage rejection", instruction, err)
		}
	}
}

// TestRenderDockerfileRejectsRunMountFromReservedStage pins that a BuildKit RUN
// mount cannot reach a tool stage either.
func TestRenderDockerfileRejectsRunMountFromReservedStage(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, mount := range []string{
		"type=bind,from=" + toolbaseStageAlias,
		"type=bind,from=\"" + toolbaseStageAlias + "\"",
		"type=bind,from=" + strings.ToUpper(toolbaseStageAlias),
	} {
		project := []byte("FROM alpine:3.20\nRUN --mount=" + mount + " /bin/true\n")
		_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
		if err == nil || !strings.Contains(err.Error(), "reserved stage") {
			t.Errorf("RUN --mount=%s = %v, want the reserved-stage rejection", mount, err)
		}
	}
}

// TestRenderDockerfileAllowsRunMountFromProjectStage pins that a RUN mount from
// the project's own stage or an external image stays valid.
func TestRenderDockerfileAllowsRunMountFromProjectStage(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, mount := range []string{
		"type=bind,from=build",
		"type=bind,from=0",
		"type=bind,from=alpine:3.20",
	} {
		project := []byte(
			"FROM alpine:3.20 AS build\nRUN echo hi\nFROM alpine:3.20\nRUN --mount=" + mount + " /bin/true\n",
		)
		if _, err := RenderDockerfile(a, testAgentVersion, project, dockerOff); err != nil {
			t.Errorf("RUN --mount=%s of a project stage: %v", mount, err)
		}
	}
	project := []byte("FROM alpine:3.20\nRUN --network=none /bin/true\nWORKDIR /src\nWORKDIR --x\nRUN echo hi\n")
	if _, err := RenderDockerfile(a, testAgentVersion, project, dockerOff); err != nil {
		t.Errorf("RUN --network=none and WORKDIR: %v", err)
	}
}

// TestRenderDockerfileRejectsReservedStageInEarlierStage pins that an earlier
// project stage cannot launder the tool-stage trust store into the final stage.
func TestRenderDockerfileRejectsReservedStageInEarlierStage(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, earlier := range []string{
		"COPY --from=" + toolbaseStageAlias + " /etc/ssl/certs/ca-certificates.crt /ca.crt",
		"RUN --mount=type=bind,from=" + toolbaseStageAlias + " /bin/true",
	} {
		project := []byte(
			"FROM alpine:3.20 AS build\n" + earlier + "\nFROM alpine:3.20\nCOPY --from=build /ca.crt /ca.crt\n",
		)
		_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
		if err == nil || !strings.Contains(err.Error(), "reserved stage") {
			t.Errorf("earlier %s = %v, want the reserved-stage rejection", earlier, err)
		}
	}
}

// TestRenderDockerfileAllowsEarlierStageProjectReference pins that an earlier
// project stage may still copy from another project stage.
func TestRenderDockerfileAllowsEarlierStageProjectReference(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte(
		"FROM alpine:3.20 AS build\nRUN echo hi\nFROM alpine:3.20 AS package\nCOPY --from=build /hi /hi\nFROM alpine:3.20\nCOPY --from=package /hi /hi\n",
	)
	if _, err := RenderDockerfile(a, testAgentVersion, project, dockerOff); err != nil {
		t.Fatalf("RenderDockerfile: %v", err)
	}
}

// TestRenderDockerfileIgnoresAnEscapeDirectiveAfterFrom pins that only a
// leading parser directive selects the escape token, so a body comment cannot
// hide a continued COPY from the reserved-stage scan.
func TestRenderDockerfileIgnoresAnEscapeDirectiveAfterFrom(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte(
		"FROM alpine:3.20\n# escape=`\nCOPY \\\n  --from=" + toolbaseStageAlias + " /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/\n",
	)
	_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
	if err == nil || !strings.Contains(err.Error(), "reserved stage") {
		t.Fatalf("error = %v, want the reserved-stage rejection", err)
	}
}

// TestRenderDockerfileRejectsCSVQuotedRunMountFromReservedStage pins that CSV
// quoting inside a RUN --mount value is decoded before the from= check.
func TestRenderDockerfileRejectsCSVQuotedRunMountFromReservedStage(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, mount := range []string{
		"type=bind,\\\"from=" + toolbaseStageAlias + "\\\"",
		"'type=bind,from=" + toolbaseStageAlias + "'",
	} {
		project := []byte("FROM alpine:3.20\nRUN --mount=" + mount + " /bin/true\n")
		_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
		if err == nil || !strings.Contains(err.Error(), "reserved stage") {
			t.Errorf("RUN --mount=%s = %v, want the reserved-stage rejection", mount, err)
		}
	}
}

// TestRenderDockerfileAllowsCSVQuotedRunMountFromProjectStage pins that the CSV
// decoding keeps a project-stage mount valid.
func TestRenderDockerfileAllowsCSVQuotedRunMountFromProjectStage(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte(
		"FROM alpine:3.20 AS build\nRUN echo hi\nFROM alpine:3.20\nRUN --mount=type=bind,\\\"from=build\\\" /bin/true\n",
	)
	if _, err := RenderDockerfile(a, testAgentVersion, project, dockerOff); err != nil {
		t.Fatalf("RenderDockerfile: %v", err)
	}
}

// TestRenderDockerfileRejectsOnbuildReservedStage pins that ONBUILD-wrapped
// COPY/ADD/RUN instructions are checked like their bare forms.
func TestRenderDockerfileRejectsOnbuildReservedStage(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, instruction := range []string{
		"ONBUILD COPY --from=" + toolbaseStageAlias + " /etc/ssl/certs/ca-certificates.crt /ca.crt",
		"ONBUILD ADD --from=" + toolbaseStageAlias + " /etc/ssl/certs/ca-certificates.crt /ca.crt",
		"ONBUILD RUN --mount=type=bind,from=" + toolbaseStageAlias + " /bin/true",
	} {
		project := []byte("FROM alpine:3.20\n" + instruction + "\n")
		_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
		if err == nil || !strings.Contains(err.Error(), "reserved stage") {
			t.Errorf("%s = %v, want the reserved-stage rejection", instruction, err)
		}
	}
}

// TestRenderDockerfileAllowsOnbuildProjectStageReference pins that an
// ONBUILD-wrapped copy from a project stage stays valid.
func TestRenderDockerfileAllowsOnbuildProjectStageReference(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM alpine:3.20 AS build\nRUN echo hi\nFROM alpine:3.20\nONBUILD COPY --from=build /hi /hi\n")
	if _, err := RenderDockerfile(a, testAgentVersion, project, dockerOff); err != nil {
		t.Fatalf("RenderDockerfile: %v", err)
	}
}

// TestRenderDockerfileRejectsCopyFromReservedStageAfterOtherInstructions pins
// that a non-COPY instruction before the copy does not end the scan early.
func TestRenderDockerfileRejectsCopyFromReservedStageAfterOtherInstructions(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte(
		"FROM alpine:3.20\nRUN echo --from=" + toolbaseStageAlias + "\nCOPY --from=" + toolbaseStageAlias + " /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/\n",
	)
	_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
	if err == nil || !strings.Contains(err.Error(), "reserved stage") {
		t.Fatalf("error = %v, want the reserved-stage rejection", err)
	}
}

// TestRenderDockerfileAllowsCopyFromProjectStage pins that a cross-stage copy
// from the project's own earlier stage stays valid, by name and by index.
func TestRenderDockerfileAllowsCopyFromProjectStage(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, from := range []string{"build", "0"} {
		project := []byte(
			"FROM alpine:3.20 AS build\nRUN echo hi\nFROM alpine:3.20\nCOPY --from=" + from + " /hi /hi\n",
		)
		if _, err := RenderDockerfile(a, testAgentVersion, project, dockerOff); err != nil {
			t.Errorf("COPY --from=%s of a project stage: %v", from, err)
		}
	}
}

// TestRenderDockerfileAllowsCopyFromExternalImageAndNonFlagFields pins that an
// image reference and a plain source name are not read as stage indexes.
func TestRenderDockerfileAllowsCopyFromExternalImageAndNonFlagFields(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, instruction := range []string{
		"COPY --from=alpine:3.20 /hi /hi",
		"COPY 0 /hi",
		"RUN echo --from=" + toolbaseStageAlias,
	} {
		project := []byte("FROM alpine:3.20\n" + instruction + "\n")
		if _, err := RenderDockerfile(a, testAgentVersion, project, dockerOff); err != nil {
			t.Errorf("%s: %v", instruction, err)
		}
	}
}

// TestRenderDockerfileRejectsCopyFromRendererStageIndex pins that a numeric
// stage index cannot reach a renderer-owned stage either.
func TestRenderDockerfileRejectsCopyFromRendererStageIndex(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	for _, from := range []string{"1", "\"1\""} {
		project := []byte(
			"FROM alpine:3.20 AS build\nRUN echo hi\nFROM alpine:3.20\nCOPY --from=" + from + " /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/\n",
		)
		_, err := RenderDockerfile(a, testAgentVersion, project, dockerOff)
		if err == nil || !strings.Contains(err.Error(), "renderer-owned stage") {
			t.Errorf("COPY --from=%s = %v, want the renderer-owned-stage rejection", from, err)
		}
	}
}

func TestRenderDockerfileDeterministic(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM ubuntu:24.04\n# agents-sandbox:docker\nRUN echo hi\n")
	first := mustRender(t, a, project, dockerOn)
	second := mustRender(t, a, project, dockerOn)
	if first != second {
		t.Error("rendered Dockerfile must be deterministic")
	}
}

func TestRenderDockerfileLowercaseFrom(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("from debian:trixie-slim\nRUN echo hi\n")
	s := mustRender(t, a, project, dockerOff)
	if !strings.Contains(s, "from debian:trixie-slim AS "+baseStageAlias) {
		t.Errorf("rendered Dockerfile must alias the lowercase base FROM; got:\n%s", s)
	}
}

// TestRenderDockerfileCRLFProjectDockerfile pins that a CRLF project Dockerfile
// still composes: customBaseStage reads raw lines (which keep the CR), while the
// stage-alias scan uses a line-buffered reader (which drops it), so a leaked CR
// in the alias would make the runner reference a stage that was never declared.
func TestRenderDockerfileCRLFProjectDockerfile(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM ubuntu:24.04 AS base\r\nRUN echo hi\r\n")
	s := mustRender(t, a, project, dockerOff)
	if strings.Contains(s, "\r AS "+runnerStageAlias) {
		t.Errorf("runner stage must not reference an alias with a trailing CR; got:\n%s", s)
	}
	if !strings.Contains(s, "FROM base AS "+runnerStageAlias) {
		t.Errorf("runner stage must reference the declared base alias; got:\n%s", s)
	}
}

// TestRenderDockerfileHeredocBodyIsNotAStage pins that a RUN heredoc body is not
// scanned for stage headers: a lowercase "from pathlib import Path" inside the
// body must not be split out and rewritten as the base stage.
func TestRenderDockerfileHeredocBodyIsNotAStage(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM debian:trixie-slim\n" +
		"RUN python3 - <<'PY'\n" +
		"from pathlib import Path\n" +
		"print(Path.cwd())\n" +
		"PY\n")
	s := mustRender(t, a, project, dockerOff)
	if strings.Contains(s, "from pathlib import Path AS ") {
		t.Errorf("a heredoc body must not be rewritten as a stage header; got:\n%s", s)
	}
	if !strings.Contains(s, "RUN python3 - <<'PY'\nfrom pathlib import Path\n") {
		t.Errorf("the heredoc must be preserved verbatim; got:\n%s", s)
	}
	if !strings.Contains(s, "FROM debian:trixie-slim AS "+baseStageAlias) {
		t.Errorf("the real base FROM must be composed; got:\n%s", s)
	}
}

// TestRenderDockerfileHeredocMarkerIsInert pins that a docker marker inside a
// heredoc body neither enables docker nor is replaced: it is text copied into a
// file, not a marker.
func TestRenderDockerfileHeredocMarkerIsInert(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM debian:trixie-slim\n" +
		"COPY <<EOF /tmp/example.Dockerfile\n" +
		"# agents-sandbox:docker\n" +
		"EOF\n" +
		"RUN echo hi\n")
	s := mustRender(t, a, project, dockerOff)
	if strings.Contains(s, "agents-sandbox-docker") {
		t.Errorf("a heredoc marker must not enable docker; got:\n%s", s)
	}
	if !strings.Contains(s, "COPY <<EOF /tmp/example.Dockerfile\n# agents-sandbox:docker\nEOF\n") {
		t.Errorf("the heredoc must be preserved verbatim; got:\n%s", s)
	}
}

// TestRenderDockerfileEscapeContinuationSwallowsMarker pins that the marker scan
// reads the file-level lex: under a file-level `# escape=` (backtick), a backtick
// line continuation swallows the following marker line as instruction content, so
// the marker neither enables nor positions docker. The removed body-level re-lex
// re-derived the escape from the body (defaulting to backslash), read the comment
// as a top-level marker, and enabled docker.
func TestRenderDockerfileEscapeContinuationSwallowsMarker(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("# escape=`\n" +
		"FROM debian:trixie-slim\n" +
		"RUN echo hi `\n" +
		"# agents-sandbox:docker\n" +
		"RUN echo bye\n")
	p := parseProjectDockerfile(project)
	if p.marker != "" || p.asksDocker() {
		t.Errorf("marker = %q, asksDocker = %v, want none: a backtick continuation swallows the marker",
			p.marker, p.asksDocker())
	}
	s := mustRender(t, a, project, dockerOff)
	if strings.Contains(s, " AS "+dockerStageAlias) {
		t.Errorf("a marker swallowed by a backtick continuation must not enable docker; got:\n%s", s)
	}
	if !strings.Contains(s, "# agents-sandbox:docker") {
		t.Errorf("the swallowed marker must stay verbatim in the body; got:\n%s", s)
	}
}

// TestRenderDockerfileFromContinuationSwallowsMarker pins the same file-level lex
// for a final FROM whose own line continuation consumes the following marker
// comment: the walk reads the comment as instruction content, not a top-level
// line, so it never enables docker. The removed body-level re-lex started after
// the FROM line and read the comment fresh as a marker.
func TestRenderDockerfileFromContinuationSwallowsMarker(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM debian:trixie-slim \\\n" +
		"# agents-sandbox:docker\n" +
		"RUN echo hi\n")
	p := parseProjectDockerfile(project)
	if p.marker != "" || p.asksDocker() {
		t.Errorf("marker = %q, asksDocker = %v, want none: the FROM continuation swallows the marker",
			p.marker, p.asksDocker())
	}
	s := mustRender(t, a, project, dockerOff)
	if strings.Contains(s, " AS "+dockerStageAlias) {
		t.Errorf("a marker swallowed by the FROM continuation must not enable docker; got:\n%s", s)
	}
}

// TestRenderDockerfileNodeMarkerCopiesNodeAtItsPlace pins the node marker's
// mechanics: the node stage is emitted independent of the agent, the marker
// line is replaced with the copy, and the steps after the marker follow it.
func TestRenderDockerfileNodeMarkerCopiesNodeAtItsPlace(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM agents-sandbox/runner-base:latest\nRUN prereq\n# agents-sandbox:node\nRUN probe\n")
	s := mustRender(t, a, project, dockerOff)
	if !strings.Contains(s, " AS "+nodeStageAlias) {
		t.Errorf("the node marker must emit the node stage; got:\n%s", s)
	}
	if strings.Contains(s, " AS "+dockerStageAlias) {
		t.Errorf("a node marker must not enable docker; got:\n%s", s)
	}
	final := finalStage(t, s)
	prereq := strings.Index(final, "RUN prereq\n")
	nodeAt := strings.Index(final, nodeMergeBlock())
	probe := strings.Index(final, "RUN probe\n")
	if prereq < 0 || nodeAt < 0 || probe < 0 || prereq > nodeAt || nodeAt > probe {
		t.Errorf("the node block must sit at the marker, between the steps around it; got:\n%s", final)
	}
	if strings.Contains(s, NodeMarker) {
		t.Errorf("the marker line must be replaced with the node block; got:\n%s", s)
	}
	agentStage := stageFromLine(agentStageAlias).FindString(s)
	if !strings.Contains(agentStage, "FROM "+toolbaseStageAlias+" AS "+agentStageAlias) {
		t.Errorf("an agent that needs no node must stay on the tool base; got %q", agentStage)
	}
}

// TestRenderDockerfileNodeAndDockerMarkersEachPositionTheirBlock pins that the
// first recognized marker line of each kind holds its own place and neither
// displaces the other.
func TestRenderDockerfileNodeAndDockerMarkersEachPositionTheirBlock(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte(
		"FROM agents-sandbox/runner-base:latest\n" +
			"RUN prereq\n" +
			NodeMarker + "\n" +
			"RUN mid\n" +
			"# agents-sandbox:docker\n" +
			"RUN tail\n")
	s := mustRender(t, a, project, dockerOff)
	final := finalStage(t, s)
	positions := []struct{ name, text string }{
		{"prereq", "RUN prereq\n"},
		{"node block", nodeMergeBlock()},
		{"mid", "RUN mid\n"},
		{"docker block", dockerMergeBlock(false)},
		{"tail", "RUN tail\n"},
	}
	var last int
	for _, position := range positions {
		at := strings.Index(final, position.text)
		if at < 0 {
			t.Fatalf("final stage is missing the %s; got:\n%s", position.name, final)
		}
		if at < last && last != 0 {
			t.Errorf("the %s sits at %d, before the previous block at %d; got:\n%s",
				position.name, at, last, final)
		}
		last = at
	}
	if strings.Contains(final, NodeMarker) {
		t.Errorf("the node marker line must be replaced; got:\n%s", final)
	}
}

// TestRenderDockerfileNodeMarkerBesideANodeAgent pins pi, whose image installs
// node with the agent: the node stage exists once and the marker's copy joins
// the same tree, so nothing is asked for twice.
func TestRenderDockerfileNodeMarkerBesideANodeAgent(t *testing.T) {
	a, _ := agent.Lookup("pi")
	project := []byte("FROM agents-sandbox/runner-base:latest\n# agents-sandbox:node\n")
	s := mustRender(t, a, project, dockerOff)
	if got := len(stageFromLine(nodeStageAlias).FindAllString(s, -1)); got != 1 {
		t.Errorf("the node stage is emitted %d times, want once; got:\n%s", got, s)
	}
	agentStage := stageFromLine(agentStageAlias).FindString(s)
	if !strings.Contains(agentStage, "FROM "+nodeStageAlias+" AS "+agentStageAlias) {
		t.Errorf("the agent stage must still start from the node stage; got %q", agentStage)
	}
	final := finalStage(t, s)
	if !strings.Contains(final, "COPY --from="+nodeStageAlias) {
		t.Errorf("the marker must still copy the node tree into the runner; got:\n%s", final)
	}
}

// TestRenderDockerfileNodeMarkerStageProvidesNodejsName pins that the node stage
// the marker emits links nodejs to node beside it in the tool bin. The host
// import lists nodejs as a Node program that adding node provides
// (internal/firstrun nodePrograms), so the marker's copy must offer the nodejs
// name too, not only node, npm, and npx.
func TestRenderDockerfileNodeMarkerStageProvidesNodejsName(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	s := mustRender(t, a, []byte("FROM agents-sandbox/runner-base:latest\n"+NodeMarker+"\n"), dockerOff)
	got := strings.TrimSpace(stageBlock(t, s, nodeStageAlias))
	want := strings.TrimSpace(`
USER root
ARG NODE_VERSION=v24.24.0
RUN mkdir -p /opt/agents-sandbox && \
    case "$(uname -m)" in \
      x86_64) NODE_ARCH=x64 ;; \
      aarch64) NODE_ARCH=arm64 ;; \
      *) echo "error: unsupported architecture: $(uname -m)" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://nodejs.org/dist/${NODE_VERSION}/node-${NODE_VERSION}-linux-${NODE_ARCH}.tar.gz" \
      | tar -xz -C /opt/agents-sandbox --strip-components=1 && \
    ln -s node /opt/agents-sandbox/bin/nodejs
ENV PATH="/opt/agents-sandbox/bin:${PATH}"
`)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("the node stage must link nodejs to node (-want +got):\n%s", diff)
	}
}

// TestRenderDockerfileNodeMarkerInEarlierStageIsInert pins that an earlier-stage
// node marker neither injects nor is touched: the project stage is kept verbatim.
func TestRenderDockerfileNodeMarkerInEarlierStageIsInert(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte(
		"FROM ubuntu:24.04 AS extra\n" +
			"# agents-sandbox:node\n" +
			"FROM agents-sandbox/runner-base:latest\n" +
			"RUN keep\n")
	s := mustRender(t, a, project, dockerOff)
	if strings.Contains(s, "COPY --from="+nodeStageAlias) {
		t.Errorf("an earlier-stage node marker must not inject; got:\n%s", s)
	}
	if !strings.Contains(s, "# agents-sandbox:node\n") {
		t.Errorf("the project stage must be kept verbatim; got:\n%s", s)
	}
}

// TestRenderDockerfileKeepsAnOldOfferedNodeInstall pins that a Dockerfile
// holding the retired offered RUN install keeps building: the block is project
// text the marker scan leaves alone, and the marker after it joins the same tool
// tree without removing it.
func TestRenderDockerfileKeepsAnOldOfferedNodeInstall(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	project := []byte("FROM agents-sandbox/runner-base:latest\n" +
		"RUN command -v node >/dev/null && command -v npm >/dev/null && command -v npx >/dev/null || { \\\n" +
		"    NODE_VERSION=v24.24.0; \\\n" +
		"    case \"$(uname -m)\" in \\\n" +
		"      x86_64) NODE_ARCH=x64 ;; \\\n" +
		"      aarch64) NODE_ARCH=arm64 ;; \\\n" +
		"      *) echo \"error: unsupported architecture: $(uname -m)\" >&2; exit 1 ;; \\\n" +
		"    esac; \\\n" +
		"    apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && \\\n" +
		"    rm -rf /var/lib/apt/lists/* && \\\n" +
		"    curl -fsSL \"https://nodejs.org/dist/${NODE_VERSION}/node-${NODE_VERSION}-linux-${NODE_ARCH}.tar.gz\" \\\n" +
		"      | tar -xz -C /usr/local --strip-components=1; }\n" +
		NodeMarker + "\n")
	s := mustRender(t, a, project, dockerOff)
	final := finalStage(t, s)
	oldInstallAt := strings.Index(final, "apt-get update && apt-get install")
	nodeAt := strings.Index(final, nodeMergeBlock())
	if oldInstallAt < 0 || nodeAt < 0 || oldInstallAt > nodeAt {
		t.Errorf("the old RUN install must stay before the marker's copy; got:\n%s", final)
	}
}

// TestRenderDockerfileInstallsTrustHelper covers the runner-stage wiring: a
// build-context asset changes nothing until the final stage copies it into the
// image, and a path outside the composed PATH would not be runnable by name.
func TestRenderDockerfileInstallsTrustHelper(t *testing.T) {
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	final := finalStage(t, mustRender(t, a, nil, dockerOn))
	if !strings.Contains(final, "COPY "+trustHelperAsset+" "+trustHelperDest) {
		t.Errorf("final stage must COPY %s to %s; got:\n%s", trustHelperAsset, trustHelperDest, final)
	}
}

// TestRenderDockerfileInstallsTrustHelperLicense covers the runner-stage wiring
// for the license. Shipping it in the build context changes nothing until the
// final stage installs it; a helper present without the license copy is exactly
// the packaging Apache-2.0 section 4(a) forbids.
func TestRenderDockerfileInstallsTrustHelperLicense(t *testing.T) {
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	final := finalStage(t, mustRender(t, a, nil, dockerOn))
	if !strings.Contains(final, "COPY "+trustHelperLicenseAsset+" "+trustHelperLicenseDest) {
		t.Errorf("final stage must COPY %s to %s; got:\n%s", trustHelperLicenseAsset, trustHelperLicenseDest, final)
	}
}

func TestCustomBaseStageAddsAlias(t *testing.T) {
	stage, alias := customBaseStage("FROM ubuntu:24.04\n")
	if alias != baseStageAlias {
		t.Errorf("alias = %q, want %q", alias, baseStageAlias)
	}
	if !strings.Contains(stage, "AS "+baseStageAlias) {
		t.Errorf("stage = %q, want reserved alias", stage)
	}
}

func TestCustomBaseStageReusesDeclaredAlias(t *testing.T) {
	stage, alias := customBaseStage("FROM ubuntu:24.04 AS base\n")
	if alias != "base" {
		t.Errorf("alias = %q, want %q", alias, "base")
	}
	if stage != "FROM ubuntu:24.04 AS base\n" {
		t.Errorf("stage = %q, want the line unchanged", stage)
	}
}

// injectMarkerBlockForTest is the body-level convenience the injection tests
// use: it lexes the body with the same shared walk parseProjectDockerfile uses,
// finds the line the marker names on, and injects the block there when want.
func injectMarkerBlockForTest(body, marker, block string, want bool) (string, bool) {
	lines := dockerfileLines([]byte(body))
	_, topLevelLines := dockerfileLineIndices(lines)
	index := -1
	for _, i := range topLevelLines {
		if strings.TrimSpace(lineText(lines[i])) == marker {
			index = i
			break
		}
	}
	out, injected := injectMarkerBlock(lines, index, block, want)
	return string(bytes.Join(out, nil)), injected
}

func TestInjectDockerBlockMarkerWithoutTrailingNewline(t *testing.T) {
	got, injected := injectMarkerBlockForTest("RUN prereq\n"+dockerMarker, dockerMarker, dockerMergeBlock(false), true)
	if !injected {
		t.Fatal("expected injection at the docker marker")
	}
	want := "RUN prereq\n" + dockerMergeBlock(false)
	if got != want {
		t.Errorf("injectMarkerBlock = %q, want %q", got, want)
	}
}

func TestInjectDockerBlockAtMarker(t *testing.T) {
	body := "RUN install-prereqs\n# agents-sandbox:docker\nRUN configure\n"
	got, injected := injectMarkerBlockForTest(body, dockerMarker, dockerMergeBlock(false), true)
	if !injected {
		t.Fatal("expected injection at the marker")
	}
	want := "RUN install-prereqs\n" + dockerMergeBlock(false) + "RUN configure\n"
	if got != want {
		t.Errorf("injectMarkerBlock = %q, want %q", got, want)
	}
}

// TestInjectDockerBlockAtFirstBodyLine pins markerAt == 0: a marker that is the
// very first body line must still inject, so the guard rejects only a position
// below zero (a concrete sentinel, not "the first line").
func TestInjectDockerBlockAtFirstBodyLine(t *testing.T) {
	body := dockerMarker + "\nRUN configure\n"
	got, injected := injectMarkerBlockForTest(body, dockerMarker, dockerMergeBlock(false), true)
	if !injected {
		t.Fatal("expected injection at a marker that is the first body line")
	}
	want := dockerMergeBlock(false) + "RUN configure\n"
	if got != want {
		t.Errorf("injectMarkerBlock = %q, want %q", got, want)
	}
}

// TestInjectDockerBlockDisabledWithMarkerLeavesBody pins that a present marker
// does not inject when docker is disabled: the body must be returned untouched.
func TestInjectDockerBlockDisabledWithMarkerLeavesBody(t *testing.T) {
	body := "RUN install-prereqs\n# agents-sandbox:docker\nRUN configure\n"
	got, injected := injectMarkerBlockForTest(body, dockerMarker, dockerMergeBlock(false), false)
	if injected || got != body {
		t.Errorf("injectMarkerBlock = %q (injected=%v), want the body unchanged", got, injected)
	}
}

func TestInjectDockerBlockAppendsWithoutMarker(t *testing.T) {
	got, injected := injectMarkerBlockForTest("RUN install-prereqs\n", dockerMarker, dockerMergeBlock(false), true)
	if injected {
		t.Error("expected append, not marker injection")
	}
	if got != "RUN install-prereqs\n" {
		t.Errorf("injectMarkerBlock = %q, want the body unchanged", got)
	}
}

// TestInjectDockerBlockSkipsHeredocMarker pins that marker text inside a
// heredoc body is not an injection point: the block is appended after the body
// instead of overwriting the copied file.
func TestInjectDockerBlockSkipsHeredocMarker(t *testing.T) {
	body := "COPY <<EOF /tmp/example.Dockerfile\n# agents-sandbox:docker\nEOF\n"
	got, injected := injectMarkerBlockForTest(body, dockerMarker, dockerMergeBlock(false), true)
	if injected {
		t.Error("a marker inside a heredoc body must not be an injection point")
	}
	if got != body {
		t.Errorf("injectMarkerBlock = %q, want the body unchanged", got)
	}
}

func TestInjectDockerBlockNoopWhenDisabled(t *testing.T) {
	got, injected := injectMarkerBlockForTest("RUN x\n", dockerMarker, dockerMergeBlock(false), false)
	if injected || got != "RUN x\n" {
		t.Errorf("injectMarkerBlock = %q (injected=%v), want unchanged", got, injected)
	}
}

func TestInjectDockerBlockWithCompose(t *testing.T) {
	body := "RUN prereq\n# agents-sandbox:docker-compose\nRUN configure\n"
	got, injected := injectMarkerBlockForTest(body, dockerComposeMarker, dockerMergeBlock(true), true)
	if !injected {
		t.Fatal("expected injection at the compose marker")
	}
	want := "RUN prereq\n" + dockerMergeBlock(true) + "RUN configure\n"
	if got != want {
		t.Errorf("injectMarkerBlock = %q, want %q", got, want)
	}
	if !strings.Contains(got, pluginDir+"/docker-compose") {
		t.Errorf("compose-enabled injection must link docker-compose; got:\n%s", got)
	}
}

// TestInjectDockerBlockDisabledComposeIgnoresCompose pins that Compose cannot
// inject a block without Docker, even when its flag is set.
func TestInjectDockerBlockDisabledComposeIgnoresCompose(t *testing.T) {
	body := "RUN prereq\n# agents-sandbox:docker-compose\nRUN configure\n"
	got, injected := injectMarkerBlockForTest(body, dockerComposeMarker, dockerMergeBlock(true), false)
	if injected || got != body {
		t.Errorf("injectMarkerBlock = %q (injected=%v), want the body unchanged", got, injected)
	}
}

func TestInjectNodeMarkerBlockAtMarker(t *testing.T) {
	body := "RUN prereq\n" + NodeMarker + "\nRUN probe\n"
	got, injected := injectMarkerBlockForTest(body, NodeMarker, nodeMergeBlock(), true)
	if !injected {
		t.Fatal("expected injection at the node marker")
	}
	want := "RUN prereq\n" + nodeMergeBlock() + "RUN probe\n"
	if got != want {
		t.Errorf("injectMarkerBlock = %q, want %q", got, want)
	}
}

// TestInjectNodeMarkerBlockAtFirstBodyLine pins that a node marker that is the
// first body line still injects, so node is there before any step that needs it.
func TestInjectNodeMarkerBlockAtFirstBodyLine(t *testing.T) {
	body := NodeMarker + "\nRUN probe\n"
	got, injected := injectMarkerBlockForTest(body, NodeMarker, nodeMergeBlock(), true)
	if !injected {
		t.Fatal("expected injection at a node marker that is the first body line")
	}
	want := nodeMergeBlock() + "RUN probe\n"
	if got != want {
		t.Errorf("injectMarkerBlock = %q, want %q", got, want)
	}
}

// TestInjectNodeMarkerBlockOnALineWithoutTrailingNewline pins the last-line case
// the previous marker's injection had.
func TestInjectNodeMarkerBlockOnALineWithoutTrailingNewline(t *testing.T) {
	got, injected := injectMarkerBlockForTest("RUN prereq\n"+NodeMarker, NodeMarker, nodeMergeBlock(), true)
	if !injected {
		t.Fatal("expected injection at the node marker")
	}
	want := "RUN prereq\n" + nodeMergeBlock()
	if got != want {
		t.Errorf("injectMarkerBlock = %q, want %q", got, want)
	}
}

func TestAgentImageConfigBlock(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	block := agentImageConfigBlock(a)
	for _, want := range []string{
		"ENV OPENCODE_DISABLE_AUTOUPDATE=true",
		"ENV OPENCODE_SERVER_PASSWORD=opencode",
		"LABEL org.agents-sandbox.agent=opencode2",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("agentImageConfigBlock missing %q; got:\n%s", want, block)
		}
	}
	if strings.Index(block, "OPENCODE_DISABLE_AUTOUPDATE") > strings.Index(block, "OPENCODE_SERVER_PASSWORD") {
		t.Errorf("ENV keys must be sorted; got:\n%s", block)
	}
}

func TestAgentBinaryUsesProfileBinaryName(t *testing.T) {
	withProbe := agent.Resolve(imageSpecAgent{
		name:       "probe-profile",
		spec:       agent.ImageSpec{BinaryName: "agent-bin"},
		versionCmd: "agent-bin --version",
	})
	changedProbe := agent.Resolve(imageSpecAgent{
		name:       "probe-profile",
		spec:       agent.ImageSpec{BinaryName: "agent-bin"},
		versionCmd: "agent-bin --probe",
	})
	if got := agentBinary(withProbe); got != "agent-bin" {
		t.Errorf("agentBinary = %q, want profile BinaryName %q", got, "agent-bin")
	}
	block := agentAdoptionBlock(withProbe)
	if !strings.Contains(block, "command -v agent-bin") {
		t.Errorf("agentAdoptionBlock missing %q; got:\n%s", "command -v agent-bin", block)
	}
	if changed := agentAdoptionBlock(changedProbe); changed != block {
		t.Errorf("agentAdoptionBlock changed with VersionCmd; got:\n%s\nwant:\n%s", changed, block)
	}
}

func TestAgentBinaryIgnoresVersionCommand(t *testing.T) {
	a := agent.Resolve(imageSpecAgent{
		name:       "binaryless-profile",
		spec:       agent.ImageSpec{},
		versionCmd: "foo --version",
	})
	if got := agentBinary(a); got != "binaryless-profile" {
		t.Errorf("agentBinary = %q, want profile name %q", got, "binaryless-profile")
	}
	block := agentAdoptionBlock(a)
	if !strings.Contains(block, "command -v binaryless-profile") {
		t.Errorf("agentAdoptionBlock missing %q; got:\n%s", "command -v binaryless-profile", block)
	}
	if strings.Contains(block, "command -v foo") {
		t.Errorf("agentAdoptionBlock used VersionCmd binary; got:\n%s", block)
	}
}

func TestJoinBlocksSkipsEmpty(t *testing.T) {
	got := joinBlocks("", "FROM debian\n", "", "RUN x\n")
	want := "FROM debian\n\nRUN x\n"
	if got != want {
		t.Errorf("joinBlocks = %q, want %q", got, want)
	}
}

func TestDevUserBlockCreatesDevGroupUnconditionally(t *testing.T) {
	block := devUserBlock()
	groupIdx := strings.Index(block, `groupadd -f -g "$USER_GID" dev`)
	guardIdx := strings.Index(block, "id -u dev")
	if groupIdx < 0 {
		t.Fatalf("devUserBlock must create the dev group regardless of a pre-created user; got:\n%s", block)
	}
	if guardIdx < 0 || groupIdx > guardIdx {
		t.Errorf("the dev group must be created before the id -u dev guard; got:\n%s", block)
	}
}

// TestRenderDockerfileRendersProjectFile pins that the caller-read project
// Dockerfile bytes reach the rendered output: the reader is the boundary, and
// RenderDockerfile renders only what it is given.
func TestRenderDockerfileRendersProjectFile(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	dir := t.TempDir()
	projectFile := filepath.Join(dir, configpaths.DockerFileName)
	if err := os.WriteFile(projectFile, []byte("FROM ubuntu:24.04\nRUN echo custom\n"), 0o644); err != nil {
		t.Fatalf("write project dockerfile: %v", err)
	}

	orig := configpaths.Get
	configpaths.Get = func() configpaths.ConfigPaths { return &projectDockerfilePaths{dir: dir} }
	t.Cleanup(func() { configpaths.Get = orig })

	out, err := RenderDockerfile(a, testAgentVersion, ReadProjectDockerfile(configpaths.Get()), dockerOff)
	if err != nil {
		t.Fatalf("RenderDockerfile: %v", err)
	}
	for _, want := range []string{"FROM ubuntu:24.04 AS agents-sandbox-base", "RUN echo custom"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("rendered project Dockerfile missing %q; got:\n%s", want, out)
		}
	}
	if strings.Contains(string(out), "agents-sandbox-docker") {
		t.Errorf("project Dockerfile without --docker must not contain the docker stage")
	}
}

func TestRenderDockerfileNoProjectFile(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	dir := t.TempDir()

	orig := configpaths.Get
	configpaths.Get = func() configpaths.ConfigPaths { return &projectDockerfilePaths{dir: dir} }
	t.Cleanup(func() { configpaths.Get = orig })

	out, err := RenderDockerfile(a, testAgentVersion, ReadProjectDockerfile(configpaths.Get()), dockerOff)
	if err != nil {
		t.Fatalf("RenderDockerfile: %v", err)
	}
	if !strings.Contains(string(out), "FROM docker.io/library/debian:trixie-slim AS agents-sandbox-base") {
		t.Errorf("without a project Dockerfile the embedded debian base is used; got:\n%s", out)
	}
}

// TestReadProjectDockerfileBareWorktree pins the image path to the bare-root
// project config: ReadProjectDockerfile must read the bare root's Dockerfile and
// ignore the worktree copy, which the resolver reports as ignored.
func TestReadProjectDockerfileBareWorktree(t *testing.T) {
	worktree := synthesizeBareWorktree(t, false)
	root := filepath.Dir(worktree)
	writeFileAt(t, filepath.Join(root, ".agents-sandbox", "Dockerfile"), "FROM bare-root\n")
	writeFileAt(t, filepath.Join(worktree, ".agents-sandbox", "Dockerfile"), "FROM worktree\n")

	if got := string(ReadProjectDockerfile(configpaths.Get())); got != "FROM bare-root\n" {
		t.Errorf("ReadProjectDockerfile(configpaths.Get()) = %q, want %q", got, "FROM bare-root\n")
	}
}

// TestReadProjectDockerfileWithoutProjectLayerReadsNothing pins that an
// excluded project layer contributes no Dockerfile, even when one exists.
func TestReadProjectDockerfileWithoutProjectLayerReadsNothing(t *testing.T) {
	worktree := synthesizeBareWorktree(t, false)
	writeFileAt(t, filepath.Join(filepath.Dir(worktree), ".agents-sandbox", "Dockerfile"), "FROM bare-root\n")

	if got := ReadProjectDockerfile(configpaths.WithoutProjectLayer(configpaths.Get())); got != nil {
		t.Errorf("ReadProjectDockerfile(without project layer) = %q, want nil", got)
	}
}

var runnerStageFromLine = regexp.MustCompile(`(?m)^FROM \S+ AS ` + regexp.QuoteMeta(runnerStageAlias) + `$`)

func mustRender(t *testing.T, a agent.Agent, project []byte, docker options.DockerSetting) string {
	t.Helper()
	return string(renderBytes(t, a, project, docker))
}

// finalStage returns the text after the last "FROM ... AS agents-sandbox-runner"
// line, so a test can assert on the final image stage only. Docker drops ENV,
// LABEL, and other config directives set in non-final stages, so regressions
// that move them out of the final stage must not be visible here.
func finalStage(t *testing.T, rendered string) string {
	t.Helper()
	matches := runnerStageFromLine.FindAllStringIndex(rendered, -1)
	if len(matches) == 0 {
		t.Fatalf("rendered Dockerfile missing runner stage FROM line; got:\n%s", rendered)
	}
	return rendered[matches[len(matches)-1][1]:]
}

// stageFromLine matches a stage's "FROM <image> AS <alias>" line for an alias.
func stageFromLine(alias string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^FROM \S+ AS ` + regexp.QuoteMeta(alias) + `$`)
}

// stageBlock returns the text of the named stage: from its FROM line up to the
// next FROM line (or the end of the render). It lets a test assert that an
// instruction lives in one stage and not another.
func stageBlock(t *testing.T, rendered, alias string) string {
	t.Helper()
	loc := stageFromLine(alias).FindStringIndex(rendered)
	if loc == nil {
		t.Fatalf("rendered Dockerfile missing stage %q; got:\n%s", alias, rendered)
	}
	rest := rendered[loc[1]:]
	if next := regexp.MustCompile(`(?m)^FROM `).FindStringIndex(rest); next != nil {
		return rest[:next[0]]
	}
	return rest
}

// imageSpecAgent pins a profile's ImageSpec and version command independently
// so tests can exercise image provenance without a built-in profile.
type imageSpecAgent struct {
	agent.Agent

	name       string
	spec       agent.ImageSpec
	versionCmd string
}

func (a imageSpecAgent) Name() string { return a.name }

func (a imageSpecAgent) ImageSpec() agent.ImageSpec { return a.spec }

func (a imageSpecAgent) VersionCmd() string { return a.versionCmd }

func (imageSpecAgent) ParseVersion(string) (string, error) { return "", nil }

// projectDockerfilePaths is a minimal configpaths.ConfigPaths pointing at a
// temp project dir so tests can exercise on-disk Dockerfile reading.
type projectDockerfilePaths struct {
	dir string
}

func (p *projectDockerfilePaths) ProjectDockerfile() string {
	return filepath.Join(p.dir, configpaths.DockerFileName)
}

func (p *projectDockerfilePaths) UserConfigDir() string { return "" }

func (p *projectDockerfilePaths) UserSlugConfigDir(string) string { return "" }

func (p *projectDockerfilePaths) UserCacheDir() string { return "" }

func (p *projectDockerfilePaths) UserStateDir() string { return "" }

func (p *projectDockerfilePaths) UserDataDir() string { return "" }

func (p *projectDockerfilePaths) UserHomeDir() (string, error) { return "", nil }

func (p *projectDockerfilePaths) ProjectConfigDir() string { return "" }

func (p *projectDockerfilePaths) ProjectConfigDirAbs() string { return "" }

func (p *projectDockerfilePaths) IgnoredWorktreeConfigDir() string { return "" }

func (p *projectDockerfilePaths) WorkspaceRoot() string { return "" }

// TestReadProjectDockerfileReadsOnlyTheApprovedBytes pins that the project
// Dockerfile is read through the approval.
func TestReadProjectDockerfileReadsOnlyTheApprovedBytes(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeFileAt(t, paths.ProjectDockerfile(), "FROM changed\n")
	t.Cleanup(projectguard.Install([]string{paths.ProjectConfigDirAbs()}, map[string]projectguard.Approval{
		filepath.Join(paths.ProjectConfigDirAbs(), "Dockerfile"): projectguard.ApprovalOf([]byte("FROM approved\n")),
	}))
	if got := ReadProjectDockerfile(paths); got != nil {
		t.Errorf("ReadProjectDockerfile = %q, want nothing from a changed Dockerfile", got)
	}
	if !errors.Is(projectguard.Violation(), projectguard.ErrNotApproved) {
		t.Errorf("Violation() = %v, want the change recorded", projectguard.Violation())
	}
}

// TestRenderDockerfileToolbaseTrustsTheBuildCACertificates pins the build-time CA
// trust: the tool base every HTTPS tool stage builds on COPYs the sandbox CA from
// the build context, adds it to the system bundle, and points the runtimes that
// keep their own store (Node, uv) at it. The bundle is outside the rendered
// Dockerfile, so the rendered recipe stays constant even though its bytes are
// host-dependent.
func TestRenderDockerfileToolbaseTrustsTheBuildCACertificates(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	toolbase := stageBlock(t, mustRender(t, a, nil, dockerOff), toolbaseStageAlias)
	for _, want := range []string{
		"COPY " + buildCACertificatesAsset + " " + buildCACertificatesTemp,
		"if [ -s " + buildCACertificatesTemp + " ]",
		"update-ca-certificates",
		"NODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/agents-sandbox-build-ca.crt",
		"UV_NATIVE_TLS=1",
		"SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt",
	} {
		if !strings.Contains(toolbase, want) {
			t.Errorf("tool base lacks %q; got:\n%s", want, toolbase)
		}
	}
}

// TestRenderDockerfileKeepsBuildCATrustOutOfTheRunner pins that the installed
// trust and CA-only env stay out of the final image: the runner does not inherit
// the tool base, so its stage must carry neither the CA file nor the CA-only
// runtime env. The public bundle file is still in the build context, so a body
// that copies the context can copy it without installing or trusting it.
func TestRenderDockerfileKeepsBuildCATrustOutOfTheRunner(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	runner := finalStage(t, mustRender(t, a, nil, dockerOff))
	for _, unwanted := range []string{
		"agents-sandbox-build-ca",
		"NODE_EXTRA_CA_CERTS",
		"SSL_CERT_FILE",
		"CURL_CA_BUNDLE",
		"UV_NATIVE_TLS",
	} {
		if strings.Contains(runner, unwanted) {
			t.Errorf("runner stage carries %q; the build CA must stay in the tool stages:\n%s", unwanted, runner)
		}
	}
}

// TestGuestHelperLabelValueNamesHomeManifest pins the exact capability label
// value so an image carrying a helper with the home-manifest verb is required
// to be rebuilt when the helper is older.
func TestGuestHelperLabelValueNamesHomeManifest(t *testing.T) {
	const want = "filesystem-unix-socket-json-array-count-home-manifest"
	if guestHelperLabelValue != want {
		t.Errorf("guestHelperLabelValue = %q, want %q", guestHelperLabelValue, want)
	}
}

// TestRunnerImageWritesHomeManifest pins the build-time manifest recording: the
// runner writes the image's home manifest as root after the project body and
// helper protection, after finalization, and before the runtime-library and
// launcher-tool checks, restoring USER dev for the later blocks.
func TestRunnerImageWritesHomeManifest(t *testing.T) {
	a, ok := agent.Lookup("hermes")
	if !ok {
		t.Fatal("hermes agent not registered")
	}
	const bodyLine = "RUN echo home-manifest-body"
	project := []byte("FROM debian:trixie-slim\n" + bodyLine + "\n")
	final := finalStage(t, mustRender(t, a, project, dockerOff))

	command := guest.HelperPath + " home-manifest /home/dev > " + HomeManifestPath
	wantBlock := "USER root\nRUN set -e; umask 022; " + command + "\nUSER dev\n"
	if !strings.Contains(final, wantBlock) {
		t.Errorf("final stage missing home manifest block %q; got:\n%s", wantBlock, final)
	}
	if strings.Contains(homeManifestBlock(), "chmod") {
		t.Errorf("home manifest block must not require chmod; got %q", homeManifestBlock())
	}

	markers := []struct {
		name string
		text string
	}{
		{"project body", bodyLine},
		{"helper protection", "guest helper ancestor $d must be a real directory"},
		{"finalization", "LABEL org.agents-sandbox.identity.user=$IDENTITY_USER"},
		{"home manifest", command},
		{"runtime libraries", "agent runtime library missing"},
		{"launcher tools", "launcher runtime tool missing: /bin/sh"},
	}
	index := make(map[string]int, len(markers))
	for _, marker := range markers {
		at := strings.Index(final, marker.text)
		if at < 0 {
			t.Fatalf("final stage missing %s marker %q; got:\n%s", marker.name, marker.text, final)
		}
		index[marker.name] = at
	}
	for i := 1; i < len(markers); i++ {
		previous, current := markers[i-1].name, markers[i].name
		if index[previous] >= index[current] {
			t.Errorf("%s must run before %s; got:\n%s", previous, current, final)
		}
	}
}
