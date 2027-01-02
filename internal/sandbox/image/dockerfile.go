package image

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// managedBaseRef and managedBaseDockerRef are the base image references
// recognized in a project Dockerfile's final stage. They are replaced with the
// embedded base tools block; the docker variant also implies docker support.
const (
	managedBaseRef       = "agents-sandbox/runner-base"
	managedBaseDockerRef = "agents-sandbox/runner-base-docker"
	// removedManagedBaseDindRef is the removed dind base reference. A final FROM
	// using it is refused rather than treated as an ordinary custom base.
	removedManagedBaseDindRef = "agents-sandbox/runner-base-dind"
)

// distroBaseRef is the distro image the managed base builds on, rendered into
// both the embedded managed-base tools block (data/Dockerfile) and the tool base
// the node, agent, docker, buildx, compose, and guest stages build on. It is
// registry-qualified so a build never depends on the engine's short-name
// resolution configuration.
const distroBaseRef = "docker.io/library/debian:trixie-slim"

// Fixed, reserved stage aliases the renderer emits. They are deterministic
// (never uuid/hash-suffixed) because dockerfile-id is a content hash of the
// rendered Dockerfile. A project Dockerfile declaring one is a hard error.
const (
	baseStageAlias     = "agents-sandbox-base"
	toolbaseStageAlias = "agents-sandbox-toolbase"
	nodeStageAlias     = "agents-sandbox-node"
	agentStageAlias    = "agents-sandbox-agent"
	dockerStageAlias   = "agents-sandbox-docker"
	buildxStageAlias   = "agents-sandbox-buildx"
	composeStageAlias  = "agents-sandbox-compose"
	guestStageAlias    = "agents-sandbox-guest"
	runnerStageAlias   = "agents-sandbox-runner"
)

// reservedStageAliases is the set of stage aliases the renderer owns.
var reservedStageAliases = []string{
	baseStageAlias, toolbaseStageAlias, nodeStageAlias, agentStageAlias, dockerStageAlias,
	buildxStageAlias, composeStageAlias, guestStageAlias, runnerStageAlias,
}

// Tool artifact contract: every tool lands under toolDir and is exposed through
// toolBin, which the runner appends to PATH so a base-provided binary keeps
// precedence.
const (
	toolDir = "/opt/agents-sandbox"
	toolBin = "/opt/agents-sandbox/bin"
)

// Docker CLI plugins are discovered from the standard plugin directory, not
// PATH. Each bundled plugin binary lives at one stable path under
// stagedPluginDir, copied into the final stage once; the runner links it into
// pluginDir only when no working base- or user-provided plugin exists. A custom
// base's own toolBin plugin target is never touched.
const (
	pluginDir       = "/usr/libexec/docker/cli-plugins"
	stagedPluginDir = "/opt/agents-sandbox/staged-plugins"
	buildxBinary    = stagedPluginDir + "/docker-buildx"
	composeBinary   = stagedPluginDir + "/docker-compose"
)

// pathMergeAsset is the build-context file carrying the profile.d merge script;
// pathMergeDest is where the final stage installs it inside the image.
const (
	pathMergeAsset = "agents-sandbox-path.sh"
	pathMergeDest  = "/etc/profile.d/agents-sandbox-path.sh"
)

// trustHelperAsset is the build-context file carrying the CA-trust helper;
// trustHelperDest is where the final stage installs it inside the image.
// /usr/local/bin is on the PATH of the standard bases, so the helper runs
// without a shell; a custom base that drops it needs the absolute path.
const (
	trustHelperAsset = "msb-trust.sh"
	trustHelperDest  = "/usr/local/bin/msb-trust"
)

// trustHelperLicenseAsset is the build-context file carrying the license of the
// vendored CA-trust helper; trustHelperLicenseDest installs it inside the image.
// Apache-2.0 section 4(a) requires a copy of the license to travel with the
// helper, and /usr/share/licenses is the conventional home for it.
const (
	trustHelperLicenseAsset = "msb-trust.LICENSE"
	trustHelperLicenseDest  = "/usr/share/licenses/msb-trust/LICENSE"
)

// hostOpenerShimDest is the in-VM xdg-open entry. It is installed in
// /usr/local/bin, which precedes /usr/bin on PATH on standard bases, so it
// shadows a real xdg-open there; a base or project ENV PATH that lists another
// directory with an xdg-open first keeps that opener for non-login commands,
// while a login shell's reset PATH merge restores reachability, not position.
// The VM has no desktop, and links must reach the host instead. The shim names
// are symlinks to the
// compiled guest helper, whose argv0 dispatch runs its open verb without any
// guest shell or coreutils.
// hostOpenerShimAliases are the other names agents and libraries invoke to open
// a browser.
const (
	hostOpenerShimDest   = "/usr/local/bin/xdg-open"
	hostOpenerShimTarget = guest.HelperPath
)

var hostOpenerShimAliases = []string{"x-www-browser", "sensible-browser"}

// hostNotifyShimDest is the in-VM notify-send: the guest helper under that name
// forwards the notification to the host.
const hostNotifyShimDest = "/usr/local/bin/notify-send"

// hostOpenerBlock links the xdg-open shim names to the guest helper and points
// BROWSER at xdg-open. claude-code consults BROWSER before its headless check,
// which otherwise refuses to open anything when DISPLAY is unset; codex's
// opener also tries BROWSER first. Setting BROWSER rather than DISPLAY keeps X
// clients in the VM from trying to reach a display that does not exist.
func hostOpenerBlock() string {
	var block strings.Builder
	links := []string{fmt.Sprintf("%s ln %s %s", guest.HelperPath, hostOpenerShimTarget, hostOpenerShimDest)}
	for _, alias := range hostOpenerShimAliases {
		links = append(links, fmt.Sprintf(
			"%s ln %s %s",
			guest.HelperPath,
			hostOpenerShimTarget,
			path.Join(path.Dir(hostOpenerShimDest), alias),
		))
	}
	links = append(links, fmt.Sprintf("%s ln %s %s", guest.HelperPath, hostOpenerShimTarget, hostNotifyShimDest))
	fmt.Fprintf(&block, "RUN %s\n", strings.Join(links, " && "))
	block.WriteString("ENV BROWSER=\"xdg-open\"\n")
	return block.String()
}

// agentLabelKey is the image label carrying the baked agent name.
const agentLabelKey = "org.agents-sandbox.agent"

// managedLabelKey and managedLabelValue are the image label a launcher-built
// runner image carries to record launcher ownership. A destructive cache
// operation requires it as proof the launcher owns the entry.
const (
	managedLabelKey   = "org.agents-sandbox.managed"
	managedLabelValue = "true"
)

// guestHelperLabelKey and guestHelperLabelValue mark a runner image that carries
// the protected guest helper with the filesystem verbs, Unix-socket HTTP probes,
// JSON array counting, and home manifest generation at guest.HelperPath. The
// value names the required capability set, so an image carrying an earlier
// helper (such as one that rejects --unix-socket or --json-array-count, or
// lacks the home-manifest verb) is treated as incompatible and rebuilt rather
// than run.
const (
	guestHelperLabelKey   = "org.agents-sandbox.guest-helper"
	guestHelperLabelValue = "filesystem-unix-socket-json-array-count-home-manifest"
)

// dockerfileIDLabelKey is the image label carrying the content identity of the
// baked runner image, used to skip rebuilds when nothing that affects the
// image has changed.
const dockerfileIDLabelKey = "org.agents-sandbox.dockerfile-id"

// baseLabelKey is the image label recording the base image the runner was built
// from, as "<ref>@<image id>" (resolveBaseDigest).
const baseLabelKey = "org.agents-sandbox.base"

// Image identity labels record the individual inputs that determine the content
// identity, so a rebuild can name which input changed. Tool-owned render
// templates are intentionally not represented: a mismatch with matching
// components is reported as a generic content change. The user label records a
// host-dependent input that the dockerfile-id deliberately leaves out (see
// computeDockerfileID); it is compared on its own.
const (
	projectDockerfileHashLabelKey = "org.agents-sandbox.identity.dockerfile-hash"
	agentVersionLabelKey          = "org.agents-sandbox.identity.agent-version"
	dockerLabelKey                = "org.agents-sandbox.identity.docker"
	composeLabelKey               = "org.agents-sandbox.identity.docker-compose"
	userLabelKey                  = "org.agents-sandbox.identity.user"
)

// Build args carrying the identity components to the finalization block.
const (
	projectDockerfileHashArg = "IDENTITY_PROJECT_DOCKERFILE_HASH"
	agentVersionArg          = "IDENTITY_AGENT_VERSION"
	dockerArg                = "IDENTITY_DOCKER"
	composeArg               = "IDENTITY_DOCKER_COMPOSE"
	userArg                  = "IDENTITY_USER"
)

// buildCACertificatesAsset is the build-time CA bundle's name in the synthetic
// build context, buildCACertificatesTemp is where the tool base COPYs it, and
// buildCACertificatesFile is where the tool base installs it before updating the
// system bundle. The bundle travels as a context file rather than a build arg so
// its size is not bounded by the per-variable environment limit. The installed
// trust store and the CA-only env stay out of the final image because the tool
// stages are not in its FROM lineage. The public bundle file itself sits in the
// synthetic build context, so a project body that copies the context can copy it
// without installing or trusting it.
const (
	buildCACertificatesAsset = "agents-sandbox-build-ca.crt"
	buildCACertificatesTemp  = "/tmp/" + buildCACertificatesAsset
	buildCACertificatesFile  = "/usr/local/share/ca-certificates/agents-sandbox-build-ca.crt"
)

// identityNone normalizes an absent identity input (e.g. no project Dockerfile
// or no recorded agent version) so it round-trips through an image label.
const identityNone = "none"

// imageIdentity holds the individual inputs baked into the runner image. Values
// are normalized strings so they can be recorded as labels and compared back.
type imageIdentity struct {
	ProjectDockerfileHash string
	AgentVersion          string
	Docker                string
	Compose               string
	// User is the host "uid:gid" the dev user is created with (hostUserIdentity).
	User string
	// BaseImage is the locally cached base as "<ref>@<image id>", compared with
	// the base label; empty when the base is not present locally.
	BaseImage string
}

// computeImageIdentity derives the identity components from the build inputs.
func computeImageIdentity(projectDockerfile []byte, agentVersion string, docker, compose bool) imageIdentity {
	return imageIdentity{
		ProjectDockerfileHash: hashOrNone(projectDockerfile),
		AgentVersion:          valueOrNone(agentVersion),
		Docker:                strconv.FormatBool(docker),
		Compose:               strconv.FormatBool(compose),
		User:                  "", // host-dependent; set by withHostUser
		BaseImage:             "", // host-dependent; set by planRunnerImage
	}
}

// hostUserIdentity renders the host user's uid and gid as the identity value
// recorded in the user label, e.g. "1000:1000".
func hostUserIdentity(uid, gid int) string {
	return strconv.Itoa(uid) + ":" + strconv.Itoa(gid)
}

// hashOrNone returns the SHA-256 of data, or identityNone when data is empty.
func hashOrNone(data []byte) string {
	if len(bytes.TrimSpace(data)) == 0 {
		return identityNone
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// valueOrNone returns s, or identityNone when s is empty.
func valueOrNone(s string) string {
	if s == "" {
		return identityNone
	}
	return s
}

// computeDockerfileID returns the source signature of the synthetic build
// context — the rendered runner Dockerfile and every build-context file — plus
// the pinned agent version. It covers every tool- and project-controlled input
// and deliberately excludes host-dependent ones (the dev user's uid/gid), so the
// value is reproducible from the project alone (RunnerDockerfileID) and stable
// across machines. Host-dependent inputs are recorded in their own identity
// labels and compared separately by the build decision (changedHostReasons).
// The files travel under invariant COPY lines, so their bytes and modes must be
// part of the signature for an edit to invalidate an existing image. The file
// list is shared with the tar writer so a new asset cannot be missed here.
func computeDockerfileID(rendered []byte, agentVersion string) string {
	h := sha256.New()
	h.Write(rendered)
	for _, file := range buildContextFiles() {
		h.Write([]byte(file.name))
		h.Write([]byte(strconv.FormatInt(file.mode, 8)))
		h.Write(file.content)
	}
	h.Write([]byte(agentVersion))
	return hex.EncodeToString(h.Sum(nil))
}

// Pinned third-party versions baked into the image. Node stays on the v24 line:
// the v26 tarballs gained a hard libatomic.so.1 dependency the managed base does
// not provide, while v24 (no libatomic on x86_64/arm64) satisfies every npm
// agent.
const (
	nodeVersion          = "v24.24.0"
	dockerVersion        = "29.10.2"
	buildxVersion        = "v0.39.1"
	composeVersion       = "v5.8.1"
	guestHelperGoVersion = "1.27.5"
)

// dockerMarker and dockerComposeMarker are the comment lines a project
// Dockerfile can place in its final stage. The first recognized one controls
// where the thin docker copy/adopt block runs; the Compose marker additionally
// requests the Compose capability. NodeMarker is the comment line that controls
// where the pinned node tool tree is copied into the final stage; it follows the
// same mechanics without a capability that config can turn off.
const (
	dockerMarker        = "# agents-sandbox:docker"
	dockerComposeMarker = "# agents-sandbox:docker-compose"
)

// markerKind reports whether line, ignoring surrounding whitespace, is a
// recognized injection marker (Docker, Compose, or node), returning the matched
// marker. It is the single place the exact marker comparison lives, shared by
// the diagnostic scan and scanFinalMarkers so the two cannot drift.
func markerKind(line string) (string, bool) {
	marker := strings.TrimSpace(line)
	switch marker {
	case dockerMarker, dockerComposeMarker, NodeMarker:
		return marker, true
	}
	return "", false
}

// DockerfileDiagnostics is the classified result for one project Dockerfile:
// the effective capabilities, their sources, and the capability lines, resolver
// warnings, and at most one per-line marker message. Pure; no ui.
type DockerfileDiagnostics struct {
	Enabled       bool
	Source        string // "" | "config" | "Dockerfile marker" | "Dockerfile base"
	Compose       bool
	ComposeSource string   // "" | "config" | "Dockerfile marker"
	Messages      []string // capability/suppression notices and warnings in deterministic order
}

// DiagnoseDockerfile classifies a project Dockerfile against the resolved
// docker setting. The messages are the Docker capability line, the Compose
// capability/suppression line, the setting's resolver warnings in order, and
// then one message per offending marker line in file order; a marker line
// yields exactly one message, so a legacy marker outside the final stage
// reports only the ignored-marker notice, never the deprecation spelling.
func DiagnoseDockerfile(project []byte, setting options.DockerSetting) DockerfileDiagnostics {
	return parseProjectDockerfile(project).diagnostics(setting)
}

// nearMissDockerMarker reports whether a trimmed line looks like the Docker
// injection marker but is not an exact recognized marker: a comment naming the
// sandbox namespace and docker/dind. The "dind" token also catches the removed
// legacy marker, so a stale "# agents-sandbox:dind" warns instead of being
// silently ignored. Compose- and node-marker lines are left to their own kinds
// so a case variant does not produce a second, wrong advice message.
// Exact match enables (case-sensitive); lenient detection warns
// (case-insensitive), so a case variant is still surfaced.
func nearMissDockerMarker(line string) bool {
	if !strings.HasPrefix(line, "#") {
		return false
	}
	if _, ok := markerKind(line); ok {
		return false
	}
	lower := strings.ToLower(line)
	if strings.Contains(lower, "docker-compose") {
		return false
	}
	return strings.Contains(lower, "agents-sandbox:") &&
		(strings.Contains(lower, "docker") || strings.Contains(lower, "dind"))
}

// nearMissDockerComposeMarker reports whether a trimmed line looks like the
// Compose injection marker but is not the exact spelling, using the same
// case-insensitive near-miss rule as the Docker marker.
func nearMissDockerComposeMarker(line string) bool {
	if !strings.HasPrefix(line, "#") {
		return false
	}
	if strings.TrimSpace(line) == dockerComposeMarker {
		return false
	}
	lower := strings.ToLower(line)
	return strings.Contains(lower, "agents-sandbox:") && strings.Contains(lower, "docker-compose")
}

// EmitDockerfileDiagnostics writes every diagnostic message to the warn channel,
// keeping stdout free for the rendered Dockerfile.
func EmitDockerfileDiagnostics(ui termio.Logger, d DockerfileDiagnostics) {
	for _, msg := range d.Messages {
		ui.Warn(msg)
	}
}

// EmitProjectDockerfileDiagnostics emits a project Dockerfile's diagnostics.
// The caller reads the bytes (see ReadProjectDockerfile) so this stays a pure
// classifier over an explicit input.
func EmitProjectDockerfileDiagnostics(ui termio.Logger, project []byte, setting options.DockerSetting) {
	EmitDockerfileDiagnostics(ui, DiagnoseDockerfile(project, setting))
}

// finalMarkers is the recognized marker content of the final-stage body: the
// position in the body's lines of the first docker/compose marker (the block
// the injector places, -1 when none) and of the first node marker, with which
// kinds the stage carries.
type finalMarkers struct {
	dockerAt   int
	nodeAt     int
	hasDocker  bool
	hasCompose bool
	hasNode    bool
}

// scanFinalMarkers scans the top-level lines at or after bodyStart and returns
// the positions above. Heredoc bodies are skipped, so marker text copied into a
// file is not read as a marker. It reads the one shared walk's top-level
// indices instead of re-lexing the body, translating each marker's file index
// into the body's line space (body line i is file line bodyStart+i).
func scanFinalMarkers(lines [][]byte, topLevelLines []int, bodyStart int) finalMarkers {
	found := finalMarkers{
		dockerAt: -1, nodeAt: -1, hasDocker: false, hasCompose: false, hasNode: false,
	}
	for _, i := range topLevelLines {
		if i < bodyStart {
			continue
		}
		marker, ok := markerKind(lineText(lines[i]))
		if !ok {
			continue
		}
		switch marker {
		case dockerMarker:
			if found.dockerAt < 0 {
				found.dockerAt = i - bodyStart
			}
			found.hasDocker = true
		case dockerComposeMarker:
			if found.dockerAt < 0 {
				found.dockerAt = i - bodyStart
			}
			found.hasCompose = true
		case NodeMarker:
			if found.nodeAt < 0 {
				found.nodeAt = i - bodyStart
			}
			found.hasNode = true
		}
	}
	return found
}

// RenderDockerfile composes the per-project runner Dockerfile from a project
// Dockerfile's bytes. It parses the bytes once (parseProjectDockerfile) and
// renders from the resulting value, so the renderer cannot re-derive the docker
// signals the diagnostics and identity already read.
//
// It renders the runner Dockerfile exactly as it would be built for a project:
// the agent profile, the pinned agent version, the project Dockerfile's bytes
// (see ReadProjectDockerfile), and the docker switch. It is the single source
// of truth for previewing and building the image. An empty version renders the
// agent instance stage without a pinned default.
//
// It returns an error when the project Dockerfile declares a reserved stage
// alias, builds its final stage on a reserved stage, or uses the removed dind
// managed base.
func RenderDockerfile(
	a agent.Agent,
	agentVersion string,
	projectDockerfile []byte,
	docker options.DockerSetting,
) ([]byte, error) {
	return parseProjectDockerfile(projectDockerfile).render(a, agentVersion, docker)
}

// managedBaseStage renders the embedded tools block with its FROM given the
// reserved base alias. The first-line check matches the FROM keyword
// case-insensitively.
func managedBaseStage() string {
	block := string(embeddedBaseToolsBlock)
	lines := strings.SplitAfter(block, "\n")
	if keyword, _ := instruction(lines[0]); keyword == fromInstruction {
		lines[0] = strings.TrimRight(lines[0], "\n") + " AS " + baseStageAlias + "\n"
	}
	return strings.Join(lines, "")
}

// customBaseStage gives the user's final FROM the base stage alias, reusing an
// alias the user already declared. It returns the stage and the alias the tool
// stages must start from.
func customBaseStage(fromLine string) (string, string) {
	line := strings.TrimRight(fromLine, "\n")
	_, alias := parseFrom(line)
	if alias == "" {
		return line + " AS " + baseStageAlias + "\n", baseStageAlias
	}
	return line + "\n", alias
}

// toolbaseStage renders the tool-owned stage the tool stages (node, agent,
// docker, buildx, compose, guest) build on. It carries only what the tool
// downloads need (curl, ca-certificates, tar) and is never part of the runner's
// lineage, so the tool layers need neither curl nor tar from a custom base and
// cache across bases. It shares the distroBaseRef layer with the managed base
// block.
func toolbaseStage() string {
	return fmt.Sprintf(`FROM %s AS %s
USER root
COPY %s %s
RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl tar && \
    if [ -s %s ]; then \
      cp %s %s && \
      update-ca-certificates; \
    fi && \
    rm -f %s && \
    rm -rf /var/lib/apt/lists/*
# Node and uv keep their own trust stores, so trusting the system bundle is not
# enough for their installers. The context file is empty on a host without
# interception, which Node tolerates; UV_NATIVE_TLS selects the system store.
ENV SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt \
    CURL_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt \
    NODE_EXTRA_CA_CERTS=%s \
    UV_NATIVE_TLS=1
`, distroBaseRef, toolbaseStageAlias,
		buildCACertificatesAsset, buildCACertificatesTemp,
		buildCACertificatesTemp, buildCACertificatesTemp, buildCACertificatesFile,
		buildCACertificatesTemp,
		buildCACertificatesFile)
}

// nodeStage renders the Node.js tool stage on the tool base. It installs Node
// into toolDir unconditionally: the fixed tool base never carries node, and a
// base-provided node is handled by the runner's PATH precedence and recorded by
// adoption. The tarball provides node, npm, and npx; the stage links nodejs to
// node beside them, so the tree also offers the nodejs name the host import
// lists as a Node program. It is emitted when the agent needs node, or when the
// project's final stage asks for it with the NodeMarker, and is never part of
// the runner's lineage: the runner copies the tree from it only through the
// agent tool tree, or at the marker through nodeMergeBlock. The pinned version
// is the ARG default so a bump changes the rendered content and invalidates this
// stage.
func nodeStage() string {
	return fmt.Sprintf(`FROM %s AS %s
USER root
ARG NODE_VERSION=%s
RUN mkdir -p %s && \
    case "$(uname -m)" in \
      x86_64) NODE_ARCH=x64 ;; \
      aarch64) NODE_ARCH=arm64 ;; \
      *) echo "error: unsupported architecture: $(uname -m)" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://nodejs.org/dist/${NODE_VERSION}/node-${NODE_VERSION}-linux-${NODE_ARCH}.tar.gz" \
      | tar -xz -C %s --strip-components=1 && \
    ln -s node %s/nodejs
ENV PATH="%s:${PATH}"
`, toolbaseStageAlias, nodeStageAlias, nodeVersion, toolDir, toolDir, toolBin, toolBin)
}

// agentStage renders the agent tool stage on parentAlias (the node stage when
// the agent needs node, otherwise the tool base). It installs the agent into
// toolDir unconditionally: the fixed parent never carries the agent, and a
// base-provided agent is handled by the runner's PATH precedence and recorded by
// adoption. It creates toolBin itself so the runner's COPY source exists without
// the node stage. The agent ENV and label are not set here: this stage is not in
// the final image's FROM lineage, so Docker would drop them. They are emitted by
// agentImageConfigBlock in the runner stage instead.
//
// The resolved version is the install ARG's default, so a version bump changes
// the rendered content and invalidates the install layer even when the builder
// does not fold the version build arg into the cache key. An empty version
// (e.g. a preview) leaves the ARG without a default.
func agentStage(a agent.Agent, parentAlias, agentVersion string) string {
	spec := a.ImageSpec()
	versionArg := fmt.Sprintf("ARG %s", spec.VersionArg)
	if agentVersion != "" {
		versionArg = fmt.Sprintf("ARG %s=%s", spec.VersionArg, agentVersion)
	}
	return fmt.Sprintf(`FROM %s AS %s
USER root
%s
RUN mkdir -p %s && %s
`,
		parentAlias, agentStageAlias,
		versionArg,
		toolBin,
		spec.InstallCommand,
	)
}

// dockerStage renders the optional Docker tool stage on the tool base. It
// installs the static Docker binaries and the rootless extras (rootlesskit and
// dockerd-rootless.sh) into toolBin unconditionally: the fixed tool base never
// carries dockerd, and a base-provided engine is handled by the runner's PATH
// precedence and recorded by adoption. The rootless extras run a base-provided
// dockerd too, so no base has to ship them. It does not check the
// runtime prerequisites (iptables, git, ps, xz): the check runs in the final
// stage instead (dockerAdoptionBlock), after the user body, so a body that
// installs them is accepted.
//
// It deliberately installs no system package: only toolDir is copied into the
// runner (dockerMergeBlock), so a package installed here would not reach the
// image. The storage driver's copy-on-write runtime (fuse-overlayfs + libfuse3)
// and the rootless runtime (uidmap, slirp4netns, iproute2) are system packages,
// so the embedded managed base installs them instead; a custom base must
// provide them. See specs/runner-image/image-composition.md.
func dockerStage() string {
	return fmt.Sprintf(`FROM %s AS %s
USER root
ARG DOCKER_VERSION=%s
RUN set -e; mkdir -p %s && \
    for archive in docker docker-rootless-extras; do \
      curl -fsSL "https://download.docker.com/linux/static/stable/$(uname -m)/${archive}-${DOCKER_VERSION}.tgz" \
        | tar -xz -C %s --strip-components=1; \
    done
`, toolbaseStageAlias, dockerStageAlias, dockerVersion, toolBin, toolBin)
}

// buildxStage renders the buildx tool stage on the tool base and installs the
// pinned binary once under stagedPluginDir. It is emitted with every
// docker-enabled image so plain `docker build` uses BuildKit; the buildx release
// assets follow the amd64/arm64 Go architecture naming rather than uname -m.
func buildxStage() string {
	return fmt.Sprintf(`FROM %s AS %s
USER root
ARG BUILDX_VERSION=%s
RUN set -e; mkdir -p %s && \
    case "$(uname -m)" in \
      x86_64) BUILDX_ARCH=amd64 ;; \
      aarch64) BUILDX_ARCH=arm64 ;; \
      *) echo "error: unsupported architecture: $(uname -m)" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://github.com/docker/buildx/releases/download/${BUILDX_VERSION}/buildx-${BUILDX_VERSION}.linux-${BUILDX_ARCH}" \
      -o %s && \
    chmod +x %s
`, toolbaseStageAlias, buildxStageAlias, buildxVersion, stagedPluginDir, buildxBinary, buildxBinary)
}

// composeStage renders the optional Compose tool stage on the tool base and
// installs the pinned binary once under stagedPluginDir. The Compose release
// assets use the uname -m spelling (x86_64/aarch64), so only those
// architectures are accepted.
func composeStage() string {
	return fmt.Sprintf(`FROM %s AS %s
USER root
ARG COMPOSE_VERSION=%s
RUN set -e; mkdir -p %s && \
    case "$(uname -m)" in \
      x86_64|aarch64) ;; \
      *) echo "error: unsupported architecture: $(uname -m)" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://github.com/docker/compose/releases/download/${COMPOSE_VERSION}/docker-compose-linux-$(uname -m)" \
      -o %s && \
    chmod +x %s
`, toolbaseStageAlias, composeStageAlias, composeVersion, stagedPluginDir, composeBinary, composeBinary)
}

// guestStage renders the cached Go build stage for the static guest helper. It
// builds on the tool base so build-time CA trust is inherited and no base
// dependency is added; the runner copies only the compiled binary.
func guestStage() string {
	return fmt.Sprintf(`FROM %s AS %s
USER root
ARG GUEST_HELPER_GO_VERSION=%s
RUN set -e; case "$(uname -m)" in \
      x86_64) goarch=amd64 ;; \
      aarch64) goarch=arm64 ;; \
      *) echo "error: unsupported architecture: $(uname -m)" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://go.dev/dl/go${GUEST_HELPER_GO_VERSION}.linux-${goarch}.tar.gz" \
      | tar -C /usr/local -xzf -
COPY guestcmd /src/guestcmd
RUN set -e; cd /src/guestcmd; \
    printf 'module agents-sandbox-guest\n\ngo 1.27\n' > go.mod; \
    CGO_ENABLED=0 GOOS=linux GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-tags=gueststandalone \
      /usr/local/go/bin/go build -trimpath -ldflags="-s -w" -o /out/agents-sandbox-guest .
`, toolbaseStageAlias, guestStageAlias, guestHelperGoVersion)
}

// runnerStage renders the final image stage: it creates the dev user, runs the
// user body without the tool trees available, merges the tool trees with COPY,
// records provenance, and finalizes the image contract.
func runnerStage(a agent.Resolved, baseAlias, body string, docker, compose, dockerInjected bool) string {
	parts := []string{
		fmt.Sprintf("FROM %s AS %s\n", baseAlias, runnerStageAlias),
		devUserBlock(),
		fmt.Sprintf("ENV PATH=\"${PATH}:%s\"\n", toolBin),
		body,
	}
	if docker && !dockerInjected {
		parts = append(parts, dockerMergeBlock(compose))
	}
	parts = append(parts,
		agentToolTreeCopy(a.Profile),
		guestHelperCopyBlock(),
		guestHelperAncestorBlock(),
		agentAdoptionBlock(a),
		agentImageConfigBlock(a.Profile),
		hookBlock(a.Profile),
		finalizationBlock(),
		homeManifestBlock(),
		runtimeLibsBlock(a.Profile),
		launcherToolsBlock(),
	)
	return joinBlocks(parts...)
}

// validateOwnedToolPaths rejects an agent whose OwnedToolPaths would make the
// render drop non-owned files or hand launcher binaries to dev: each path must
// be a clean absolute path strictly below toolDir, must not be toolBin or an
// ancestor of it, and paths must not duplicate or nest. Owned paths are only
// supported for agents that bring no node stage, whose extra top-level
// directories the renderer does not copy.
func validateOwnedToolPaths(a agent.Agent) error {
	owned := a.ImageSpec().OwnedToolPaths
	if len(owned) == 0 {
		return nil
	}
	if a.ImageSpec().RequiresNode {
		return fmt.Errorf("agent %s: OwnedToolPaths is not supported with RequiresNode", a.Name())
	}
	prefix := toolDir + "/"
	for i, ownedPath := range owned {
		if ownedPath != path.Clean(ownedPath) || !strings.HasPrefix(ownedPath, prefix) || ownedPath == toolBin {
			return fmt.Errorf("agent %s: owned tool path %q must be a clean path strictly below %s other than %s",
				a.Name(), ownedPath, toolDir, toolBin)
		}
		if strings.HasPrefix(ownedPath, toolBin+"/") {
			return fmt.Errorf("agent %s: owned tool path %q is inside the root-owned %s",
				a.Name(), ownedPath, toolBin)
		}
		for _, other := range owned[:i] {
			if other == ownedPath || strings.HasPrefix(ownedPath, other+"/") ||
				strings.HasPrefix(other, ownedPath+"/") {
				return fmt.Errorf("agent %s: owned tool paths %q and %q overlap", a.Name(), other, ownedPath)
			}
		}
	}
	return nil
}

// agentToolTreeCopy copies the agent's tool tree into the runner as root-owned,
// except the paths the agent declares in ImageSpec.OwnedToolPaths, which are
// copied --chown=dev:dev. For an agent with owned paths the renderer copies
// toolBin root-owned and each owned path dev-owned, so launcher binaries stay
// root-owned while the agent's writable subtrees belong to dev. Each file is
// read from the agent stage once; no follow-up chown would record a second
// copy in a layer. The dev group is guaranteed by devUserBlock for every base,
// which makes the --chown name resolvable on the production classic builder.
// Agents that declare no owned paths get the plain, root-owned copy.
func agentToolTreeCopy(a agent.Agent) string {
	owned := a.ImageSpec().OwnedToolPaths
	if len(owned) == 0 {
		return fmt.Sprintf("COPY --from=%s %s %s\n", agentStageAlias, toolDir, toolDir)
	}
	var block strings.Builder
	fmt.Fprintf(&block, "COPY --from=%s %s %s\n", agentStageAlias, toolBin, toolBin)
	for _, ownedPath := range owned {
		fmt.Fprintf(&block, "COPY --chown=dev:dev --from=%s %s %s\n", agentStageAlias, ownedPath, ownedPath)
	}
	return block.String()
}

// guestHelperCopyBlock installs the static guest helper from its build stage
// under the root-owned libexec directory of the tool tree. The absolute path
// keeps a base-provided command from shadowing it, and the libexec directory
// stays outside the dev-owned tool bins so the dev user cannot replace a binary
// the launcher runs as root.
func guestHelperCopyBlock() string {
	return fmt.Sprintf("COPY --from=%s /out/agents-sandbox-guest %s\n", guestStageAlias, guest.HelperPath)
}

// guestHelperAncestorDirectories returns the helper's ancestors from / downwards,
// so the block enforces the whole chain a custom base or Dockerfile body could
// have left writable by dev. The root path ends the traversal explicitly because
// path.Dir("/") returns "/".
func guestHelperAncestorDirectories() []string {
	var reversed []string
	for dir := path.Dir(guest.HelperPath); ; dir = path.Dir(dir) {
		reversed = append(reversed, dir)
		if dir == "/" {
			break
		}
	}
	ancestors := make([]string, 0, len(reversed))
	for _, dir := range slices.Backward(reversed) {
		ancestors = append(ancestors, dir)
	}
	return ancestors
}

// guestHelperAncestorBlock enforces the root-owned, dev-unwritable ancestor
// chain the helper runs under after the user body has had its chance to alter
// it, while ensuring dev can traverse it. It uses the helper's own chown/chmod
// verbs so a custom base without coreutils can still be normalized, and rejects
// a symlinked or non-directory ancestor rather than following it.
func guestHelperAncestorBlock() string {
	directories := strings.Join(guestHelperAncestorDirectories(), " ")
	return fmt.Sprintf(`USER root
RUN set -e; for d in %s; do \
      [ -d "$d" ] && [ ! -L "$d" ] || \
        { echo "error: guest helper ancestor $d must be a real directory" >&2; exit 1; }; \
    done; \
    [ -f %s ] && [ ! -L %s ] || \
      { echo "error: guest helper %s must be a regular file" >&2; exit 1; }; \
    %s chown 0:0 %s %s; \
    %s chmod go-w %s; \
    %s chmod a+x %s; \
    %s chmod 0755 %s
`, directories,
		guest.HelperPath, guest.HelperPath, guest.HelperPath,
		guest.HelperPath, directories, guest.HelperPath,
		guest.HelperPath, directories,
		guest.HelperPath, directories,
		guest.HelperPath, guest.HelperPath)
}

// injectMarkerBlock replaces the marker line at index in bodyLines with block
// when want, and otherwise leaves the bodyLines untouched. index is that
// marker's position in bodyLines (see finalMarkers), or -1 when none; a marker
// inside a heredoc body is never index and is left untouched. It reports
// whether the block was injected at a marker.
func injectMarkerBlock(bodyLines [][]byte, index int, block string, want bool) ([][]byte, bool) {
	if !want || index < 0 {
		return bodyLines, false
	}
	// Appended, so no length or capacity hint: only the elements' order matters,
	// and a spliced copy grows as it fills.
	var spliced [][]byte
	spliced = append(spliced, bodyLines[:index]...)
	spliced = append(spliced, []byte(block))
	spliced = append(spliced, bodyLines[index+1:]...)
	return spliced, true
}

// nodeMergeBlock copies the pinned node tool tree (node, npm, npx, and nodejs)
// from the node stage into the final stage at the marker's place. It is the same
// root copy the agent tool tree uses; the runner's PATH already exposes toolBin,
// so steps after the marker see node, npm, npx, and nodejs.
func nodeMergeBlock() string {
	return fmt.Sprintf("COPY --from=%s %s %s\n", nodeStageAlias, toolDir, toolDir)
}

// dockerMergeBlock installs the protected guest helper, copies the docker tool
// tree and each enabled plugin binary into its stable location, links the
// plugins into the standard plugin directory, and records the docker provenance,
// so steps after the marker see docker, buildx, and (when enabled) compose. The
// helper and its ancestors are hardened before the dev probes run, and the
// plugin binaries never enter toolBin, so a custom base's own toolBin targets
// are untouched.
func dockerMergeBlock(compose bool) string {
	var block strings.Builder
	block.WriteString(guestHelperCopyBlock())
	block.WriteString(guestHelperAncestorBlock())
	fmt.Fprintf(&block, "COPY --from=%s %s %s\n", dockerStageAlias, toolDir, toolDir)
	fmt.Fprintf(&block, "COPY --from=%s %s %s\n", buildxStageAlias, buildxBinary, buildxBinary)
	if compose {
		fmt.Fprintf(&block, "COPY --from=%s %s %s\n", composeStageAlias, composeBinary, composeBinary)
	}
	block.WriteString(dockerPluginLinkBlock(compose))
	block.WriteString(dockerAdoptionBlock())
	return block.String()
}

// dockerPluginLinkBlock probes each shipped plugin as dev before linking it
// into the standard plugin directory, then probes again as dev after the root
// link step. Both probes point DOCKER_CONFIG at a fresh empty temporary
// directory, so Docker CLI ignores a home-local plugin under
// /home/dev/.docker/cli-plugins that a retained home volume would hide at
// runtime; only a plugin at the system plugin path counts. A working
// base-provided system plugin that dev can execute wins and its entry and
// target are untouched; an entry dev cannot execute or that is otherwise broken
// fails naming the path instead of being replaced. Otherwise the stable bundled
// binary is linked into pluginDir, and the post-link probe fails when the
// linked binary is unavailable to the runtime user.
func dockerPluginLinkBlock(compose bool) string {
	type plugin struct {
		name   string
		binary string
		marker string
	}
	plugins := []plugin{{
		name:   "buildx",
		binary: buildxBinary,
		marker: pluginProbeMarker("buildx"),
	}}
	if compose {
		plugins = append(plugins, plugin{
			name:   "compose",
			binary: composeBinary,
			marker: pluginProbeMarker("compose"),
		})
	}
	var markers []string
	for _, plugin := range plugins {
		markers = append(markers, plugin.marker)
	}

	var block strings.Builder
	fmt.Fprintf(&block, "USER root\nRUN set -e; install -d %s; rm -f %s\n",
		pluginDir, strings.Join(markers, " "))
	// The probes run with an empty DOCKER_CONFIG so a home-local plugin cannot
	// satisfy them and suppress the system link that survives a fresh home volume.
	const isolatedConfig = `config="$(mktemp -d)"; trap 'rm -rf "$config"' EXIT; \
    export DOCKER_CONFIG="$config"; \
    `

	block.WriteString("USER dev\n")
	for i, plugin := range plugins {
		if i == 0 {
			block.WriteString("RUN set -e; " + isolatedConfig)
		} else {
			block.WriteString("; \\\n    ")
		}
		fmt.Fprintf(&block,
			"if docker %s version >/dev/null 2>&1; then : > %s; fi",
			plugin.name, plugin.marker)
	}
	block.WriteString("\nUSER root\nRUN set -e")
	for _, plugin := range plugins {
		dest := path.Join(pluginDir, "docker-"+plugin.name)
		fmt.Fprintf(&block, `; \
    if [ -e %s ]; then \
      rm -f %s; \
    else \
      if [ -e %s ] || [ -L %s ]; then \
        echo "error: pre-existing docker %s plugin is not working: %s" >&2; exit 1; \
      fi; \
      %s ln %s %s; \
    fi`,
			plugin.marker, plugin.marker, dest, dest, plugin.name, dest,
			guest.HelperPath, plugin.binary, dest)
	}
	block.WriteString("\nUSER dev\n")
	for i, plugin := range plugins {
		dest := path.Join(pluginDir, "docker-"+plugin.name)
		if i == 0 {
			block.WriteString("RUN set -e; " + isolatedConfig)
		} else {
			block.WriteString("; \\\n    ")
		}
		fmt.Fprintf(&block, `docker %s version >/dev/null 2>&1 || \
      { echo "error: docker %s plugin is unavailable after linking %s" >&2; exit 1; }`,
			plugin.name, plugin.name, dest)
	}
	block.WriteString("\n")
	return block.String()
}

func pluginProbeMarker(name string) string {
	return "/tmp/agents-sandbox-plugin-" + name + "-probe-ok"
}

// dockerAdoptionBlock records whether dockerd came from the base (user) or the
// tool, checks the static-install prerequisites when the tool installed it, and
// checks the rootless prerequisites for every engine source, since the launcher
// runs a base-provided dockerd rootless too. It runs as root after the user
// body, so a body ending in a non-root USER cannot break it and a base may
// install the prerequisites in the body. dev joins no docker group: the engine
// runs as dev and owns its socket.
func dockerAdoptionBlock() string {
	return fmt.Sprintf(`USER root
RUN set -e; %s mkdir /etc/agents-sandbox; \
    bin="$(command -v dockerd 2>/dev/null || true)"; \
    case "$bin" in %s/*) echo tool ;; *) echo user ;; esac \
      > /etc/agents-sandbox/docker-source; \
    if [ "$(cat /etc/agents-sandbox/docker-source)" = tool ]; then \
      for p in iptables git ps xz; do \
        command -v "$p" >/dev/null 2>&1 || \
          { echo "error: docker prerequisite missing: $p" >&2; exit 1; }; \
      done; \
    fi; \
    for p in newuidmap newgidmap slirp4netns ip rootlesskit dockerd-rootless.sh; do \
      command -v "$p" >/dev/null 2>&1 || \
        { echo "error: rootless docker prerequisite missing: $p" >&2; exit 1; }; \
    done; \
    for f in /etc/subuid /etc/subgid; do grep -q '^dev:' "$f" || echo 'dev:100000:65536' >> "$f"; done
`, guest.HelperPath, toolDir)
}

// agentAdoptionBlock records whether the agent was provided by the base (user)
// or the tool. It resets to root so a project body ending in a non-root USER
// cannot break the block. PATH prefers base binaries, so a base-provided agent
// resolves outside toolDir.
func agentAdoptionBlock(a agent.Resolved) string {
	return fmt.Sprintf(`USER root
RUN set -e; %s mkdir /etc/agents-sandbox; \
    bin="$(command -v %s 2>/dev/null || true)"; \
    case "$bin" in %s/*) echo tool ;; *) echo user ;; esac \
      > /etc/agents-sandbox/agent-source
`, guest.HelperPath, agentBinary(a), toolDir)
}

// launcherGuestTool is an in-VM tool one of the launcher's own features invokes,
// independent of the agent, with the feature named in the missing-tool error.
type launcherGuestTool struct {
	name   string
	reason string
}

// launcherGuestTools are verified in every runner image, so a custom base that
// lacks one fails the image build naming the tool instead of failing when the
// feature runs: tar both creates a fresh home volume from the image and copies
// the old volume onto the new one on migrate (volume.copyVolumeScript), and sh
// on PATH runs the volume scripts (volume.throwaway). The managed base provides
// both.
var launcherGuestTools = []launcherGuestTool{
	{name: "tar", reason: "required to create and migrate a home volume"},
	{name: "sh", reason: "required on PATH by the volume scripts"},
}

// launcherToolsBlock verifies the in-VM tools the launcher's own features need.
// It runs last, as the runtime user and after finalizationBlock finalizes the
// image PATH (which adds ~/.local/bin), so it sees the same PATH the launcher's
// commands will; a tool installed only there is still found. It fails the build
// naming the missing tool instead of failing at runtime.
func launcherToolsBlock() string {
	var blocks strings.Builder
	blocks.WriteString(`RUN set -e; [ -x /bin/sh ] || \
      { echo "error: launcher runtime tool missing: /bin/sh (required as the default shell, shebang interpreter, and login-shell fallback)" >&2; exit 1; }
`)
	for _, tool := range launcherGuestTools {
		blocks.WriteString(guestToolCheck([]string{tool.name}, "launcher runtime tool missing", tool.reason))
	}
	return blocks.String()
}

// guestToolCheck renders the RUN loop that fails the build when any of tools is
// absent from the image, naming the missing tool and why it is needed.
func guestToolCheck(tools []string, missing, reason string) string {
	if len(tools) == 0 {
		return ""
	}
	return fmt.Sprintf(`RUN set -e; for p in %s; do \
      command -v "$p" >/dev/null 2>&1 || \
        { echo "error: %s: $p (%s)" >&2; exit 1; }; \
    done
`, strings.Join(tools, " "), missing, reason)
}

// runtimeLibsBlock verifies that the shared libraries an agent's provisioned
// runtime links are resolvable in the final image, failing the build naming the
// library otherwise. It is the shared-library counterpart of launcherToolsBlock:
// the agent's runtime is installed in the agent stage on the tool base, while
// the runner copies only the tool tree into the project's base, so a system
// library the runtime links is absent unless the base provides it. It runs after
// the body, so a base that installs the library in the body is accepted, and it
// is glibc-only because the requirement is a glibc one, so a musl base is
// skipped rather than failed. Agents that declare no libraries emit nothing.
//
// It resolves ldconfig from PATH first and then the standard sbin locations,
// because a custom base may narrow PATH to /usr/bin while ldconfig lives in
// /sbin; a missing ldconfig is reported as such rather than as a missing
// library.
func runtimeLibsBlock(a agent.Agent) string {
	libs := a.ImageSpec().RuntimeLibs
	if len(libs) == 0 {
		return ""
	}
	return fmt.Sprintf(`RUN set -e; if getconf GNU_LIBC_VERSION >/dev/null 2>&1; then \
      ldconfig_bin="$(command -v ldconfig 2>/dev/null || true)"; \
      for candidate in /sbin/ldconfig /usr/sbin/ldconfig; do \
        [ -n "$ldconfig_bin" ] && break; \
        [ -x "$candidate" ] && ldconfig_bin="$candidate"; \
      done; \
      [ -n "$ldconfig_bin" ] || { echo "error: cannot resolve ldconfig to verify the agent runtime library (required by %s; install libc-bin in the base image)" >&2; exit 1; }; \
      for lib in %s; do \
        "$ldconfig_bin" -p 2>/dev/null | grep -q "$lib" || \
          { echo "error: agent runtime library missing: $lib (required by %s; the base image must provide it)" >&2; exit 1; }; \
      done; \
    fi
`, a.Name(), strings.Join(libs, " "), a.Name())
}

// agentImageConfigBlock renders the sorted ENV lines for the agent's ImageSpec
// AgentEnv plus the agent provenance LABEL. It is emitted in the final runner
// stage because Docker drops config directives set in non-final stages.
func agentImageConfigBlock(a agent.Agent) string {
	spec := a.ImageSpec()
	envKeys := make([]string, 0, len(spec.AgentEnv))
	for k := range spec.AgentEnv {
		envKeys = append(envKeys, k)
	}
	sort.Strings(envKeys)
	var block strings.Builder
	for _, k := range envKeys {
		fmt.Fprintf(&block, "ENV %s=%s\n", k, spec.AgentEnv[k])
	}
	fmt.Fprintf(&block, "LABEL %s=%s\n", agentLabelKey, a.Name())
	return block.String()
}

// agentBinary returns the command name the agent installs.
func agentBinary(a agent.Resolved) string {
	if name := a.Profile.ImageSpec().BinaryName; name != "" {
		return name
	}
	return a.Profile.Name()
}

// joinBlocks concatenates non-empty blocks with a newline between them, so empty
// segments (earlier stages or the body) leave no blank lines.
func joinBlocks(blocks ...string) string {
	nonEmpty := blocks[:0]
	for _, block := range blocks {
		if strings.TrimSpace(block) != "" {
			nonEmpty = append(nonEmpty, block)
		}
	}
	return strings.Join(nonEmpty, "\n")
}

// devUserBlock creates the dev user as root, leaving the shell as root. It
// creates the dev group for every base, including a custom base that already
// provides a dev user without one, so the group name resolves wherever the
// runtime hands the tool tree to dev: groupadd -f is a no-op when the group
// exists and otherwise creates it at USER_GID, or the next free GID when that
// GID is taken (e.g. macOS staff/20 vs dialout), so useradd references it by
// name. The login shell prefers bash, then zsh, then sh, so a custom base need
// only provide a POSIX shell.
func devUserBlock() string {
	return `USER root
ARG USER_UID=1000
ARG USER_GID=1000
RUN groupadd -f -g "$USER_GID" dev; \
    id -u dev >/dev/null 2>&1 || \
      { p=/bin/sh; for sh in bash zsh sh; do q="$(command -v "$sh" 2>/dev/null)" && { p="$q"; break; }; done; \
        useradd -m -u "$USER_UID" -g dev -s "$p" dev; }
`
}

// homeManifestBlock records the image's home-directory manifest for the
// launcher's per-file home merge. It runs as root after finalizationBlock, which
// leaves USER dev, and restores USER dev for the following blocks. The shell's
// umask makes the redirect create the file readable by dev without requiring a
// chmod binary on a custom base.
func homeManifestBlock() string {
	return fmt.Sprintf(`USER root
RUN set -e; umask 022; %s home-manifest /home/dev > %s
USER dev
`, guest.HelperPath, HomeManifestPath)
}

// finalizationBlock records the image contract labels and makes dev the runtime
// user. The dev user itself is created earlier by devUserBlock. The
// dockerfile-id label lives here, after the agent install, so an agent upgrade
// does not invalidate the cached node and agent install layers.
func finalizationBlock() string {
	return fmt.Sprintf(`USER root
COPY %s %s
COPY %s %s
COPY %s %s
%sARG BASE_IMAGE
ARG DOCKERFILE_ID
ARG IDENTITY_PROJECT_DOCKERFILE_HASH
ARG IDENTITY_AGENT_VERSION
ARG IDENTITY_DOCKER
ARG IDENTITY_DOCKER_COMPOSE
ARG IDENTITY_USER

USER dev
# extend PATH with ~/.local/bin
ENV PATH="/home/dev/.local/bin:${PATH}"
ENV AGENTS_SANDBOX_IMAGE_PATH="${PATH}"
WORKDIR /workspace
LABEL %s=%s
LABEL %s=%s
LABEL org.agents-sandbox.base=$BASE_IMAGE
LABEL org.agents-sandbox.dockerfile-id=$DOCKERFILE_ID
LABEL org.agents-sandbox.identity.dockerfile-hash=$IDENTITY_PROJECT_DOCKERFILE_HASH
LABEL org.agents-sandbox.identity.agent-version=$IDENTITY_AGENT_VERSION
LABEL org.agents-sandbox.identity.docker=$IDENTITY_DOCKER
LABEL org.agents-sandbox.identity.docker-compose=$IDENTITY_DOCKER_COMPOSE
LABEL org.agents-sandbox.identity.user=$IDENTITY_USER
`, pathMergeAsset, pathMergeDest, trustHelperAsset, trustHelperDest, trustHelperLicenseAsset, trustHelperLicenseDest,
		hostOpenerBlock(), managedLabelKey, managedLabelValue, guestHelperLabelKey, guestHelperLabelValue)
}

// ReadProjectDockerfile returns the project Dockerfile bytes, or nil when none
// exists. It is the single reader of the on-disk project Dockerfile: the CLI
// and the run/shell boundary resolve the path resolver once and call it once,
// then thread the bytes into the image entry points, so no lower layer reaches
// for a process-global path.
func ReadProjectDockerfile(paths configpaths.ConfigPaths) []byte {
	if data, err := projectguard.ReadFile(paths.ProjectDockerfile(), os.ReadFile); err == nil {
		return data
	}
	return nil
}
