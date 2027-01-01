package image

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/moby/moby/client"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/docslink"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// buildRequest is the single description of one runner-image build: the rendered
// plan (Dockerfile, content identity, dockerfile-id, and the resolved agent
// release baked as the installer ARG default), the resolved base digest recorded
// as provenance, and the resolved docker setting. Every build arg is derived from
// this one object instead of parallel positional values.
//
// The one resolved options.DockerSetting feeds two deliberate, different
// derivations, and they must not be "simplified" into each other: the
// DOCKER_VERSION and BUILDX_VERSION args (userBuildArgs) read the raw
// docker.Enabled, and COMPOSE_VERSION reads raw docker.Compose, while the
// IDENTITY_DOCKER and IDENTITY_DOCKER_COMPOSE labels read the effective values
// (effectiveDocker / effectiveCompose, recorded in plan.identity). They diverge
// whenever the setting is not explicit but the project Dockerfile's final-stage
// marker or managed docker base implies a capability: then the version arg is
// absent while the identity label is "true". Unifying them would change the
// build args.
//
// baseDigest and plan.identity.BaseImage are deliberately named apart: the former
// is the resolved `<ref>@<image id>` the build records, the latter is the locally
// cached base the build decision compares against.
type buildRequest struct {
	plan       buildPlan
	baseDigest string
	docker     options.DockerSetting
	// buildCACertificates is the PEM bundle the tool stages trust when the build
	// runs inside a TLS-intercepting environment. It travels as a context file,
	// so its size is not bounded by the per-variable environment limit; the
	// installed trust and CA-only env stay in the tool stages, which are not part
	// of the final image. It is a host-dependent input like the dev user's
	// uid/gid and is deliberately outside the content identity.
	buildCACertificates string
	// cacheFrom and cacheTo forward the build cache configuration to the
	// selected builder path: the classic builder ignores them, the BuildKit
	// builder consumes them as cache-from/cache-to.
	cacheFrom []string
	cacheTo   []string
}

// buildDockerImage builds the described image as a tag, wrapping the build with a
// spinner and verbose output. noCache bypasses Docker's layer cache; it is
// independent of whether a build is needed at all.
func buildDockerImage(
	ctx context.Context,
	dclient docker.Client,
	a agent.Agent,
	req buildRequest,
	tag, label string,
	noCache bool,
	ui BuildUI,
) error {
	spinner := ui.Spinner(label)
	line := func(s string) { ui.Verbose(s) }
	ui.Verbosef("Building Docker image (noCache=%v)", noCache)
	if err := buildImage(ctx, dclient, a, req, tag, noCache, line); err != nil {
		spinner.StopError(err)
		return err
	}
	spinner.Stop()
	return nil
}

// buildImage builds the described image, dispatching to the engine builder the
// daemon advertises: BuildKit for the dockerd family, which reports
// Builder-Version "2", and classic for podman's compat /ping ("1") and any
// engine that omits the header. noCache bypasses the engine's layer cache; it
// is independent of whether a build is needed at all.
func buildImage(
	ctx context.Context,
	dclient docker.Client,
	a agent.Agent,
	req buildRequest,
	tag string,
	noCache bool,
	line func(string),
) error {
	// A project input that changed since its approval was read as unapproved;
	// nothing built from this run's inputs may reach the image.
	if err := projectguard.Violation(); err != nil {
		return err
	}
	builder, err := selectBuilder(ctx, dclient)
	if err != nil {
		return err
	}
	if builder == builderBuildKit {
		return buildImageBuildKit(ctx, dclient, a, req, tag, noCache, line)
	}
	return buildImageClassic(ctx, dclient, a, req, tag, noCache, line)
}

// buildImageClassic builds the image via the daemon's classic builder
// (dclient.ImageBuild) and reports each decoded build output line to the given
// callback.
func buildImageClassic(
	ctx context.Context,
	dclient docker.Client,
	a agent.Agent,
	req buildRequest,
	tag string,
	noCache bool,
	line func(string),
) error {
	tail := new(buildOutputTail)
	buildResp, err := dclient.ImageBuild(
		ctx,
		buildContextTar(req.plan.rendered, req.buildCACertificates),
		client.ImageBuildOptions{
			Tags:      []string{tag},
			Remove:    true,
			NoCache:   noCache,
			BuildArgs: userBuildArgs(os.Getuid(), os.Getgid(), a.ImageSpec(), req, os.Environ()),
		},
	)
	if err != nil {
		return buildFailureError(err, tail.String())
	}
	defer buildResp.Body.Close()

	buildErr := scanBuildOutput(buildResp.Body, line, tail.add)
	if buildErr != nil {
		return buildFailureError(buildErr, tail.String())
	}

	return nil
}

// rootlessPrerequisiteSignal prefixes the stderr line the injected docker
// adoption block emits when a base omits a rootless runtime prerequisite, so a
// failed build can name the missing package as the leading line instead of
// duplicating the injected RUN script in the tail block.
const rootlessPrerequisiteSignal = "error: rootless docker prerequisite missing: "

// missingRootlessPrerequisite extracts the prerequisite a captured build output
// names, matching the adoption block's stderr line. It scans lines rather than
// the whole output, so the signal inside a logged Dockerfile or script echo
// cannot be mistaken for the check's verdict. The output is stripped of ANSI
// escapes first: the classic builder colorizes a failing step's stderr, which
// would otherwise prefix the marker and defeat the match.
func missingRootlessPrerequisite(buildOutput string) (string, bool) {
	for line := range strings.SplitSeq(termio.StripANSICodes(buildOutput), "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, rootlessPrerequisiteSignal); ok {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}

// buildFailureError classifies an engine build failure and tailors the message
// for the cases a user can act on: a base image the registry refused (Docker
// Engine reports "pull access denied" or "no basic auth credentials", a registry
// "unauthorized" or "denied"),
// an image name with no registry that the engine refused to resolve at all —
// podman does this when it has no unqualified-search-registries, which Docker
// Engine never needs because it assumes Docker Hub — a network/DNS failure
// while downloading packages, and a base that omits a rootless docker
// prerequisite. The prerequisite case names the missing package as the leading
// line and drops the duplicated tail block; each other case points at the
// troubleshooting section naming its remedy. Any other failure stays a plain
// wrap. The captured build output is appended last, so the failing step's own
// message is visible.
func buildFailureError(err error, buildOutput string) error {
	prereq, isPrereqFailure := missingRootlessPrerequisite(buildOutput)
	var failure error
	switch msg := err.Error(); {
	case isPrereqFailure:
		// Name the prerequisite as the leading line and drop the duplicate
		// tail block, which only re-dumps the injected script the wrapped
		// engine error already echoes.
		return fmt.Errorf(
			"docker image build failed (the base image is missing the rootless docker prerequisite %q; install it in the project Dockerfile): %w",
			prereq,
			err,
		)
	case isRegistryAccessDenied(msg):
		failure = fmt.Errorf(
			"docker image build failed (base image not found or not logged in): %w\n  Docs: %s",
			err,
			docslink.SectionURL("troubleshooting", "the-base-image-cannot-be-found"),
		)
	case isUnresolvedImageName(msg):
		failure = fmt.Errorf(
			"docker image build failed (the engine could not resolve an image name that has no registry): %w\n  Docs: %s",
			err,
			docslink.SectionURL("troubleshooting", "the-base-image-cannot-be-found"),
		)
	case isNetworkDownloadFailure(msg, buildOutput):
		failure = fmt.Errorf(
			"docker image build failed (the build could not reach the network; check the host resolver and the build's network settings): %w\n  Docs: %s",
			err,
			docslink.SectionURL("troubleshooting", "image-build-fails"),
		)
	default:
		failure = fmt.Errorf("docker image build failed: %w", err)
	}
	if buildOutput == "" {
		return failure
	}
	return fmt.Errorf(
		"%w\n  Last build output:\n    %s",
		failure,
		strings.ReplaceAll(buildOutput, "\n", "\n    "),
	)
}

// networkDownloadFailureSignals are the resolver-level messages that identify a
// download that failed on DNS resolution rather than on the request. They are
// deliberately resolver-specific: apt's "Failed to fetch" also appears for a
// 404 from a reachable mirror, which is not a network problem. "Could not
// resolve host" is curl/git's wording; a bundler's bare "Could not resolve" is a
// module-resolution error, not a network one.
var networkDownloadFailureSignals = []string{
	"Temporary failure resolving",
	"Temporary failure in name resolution",
	"Could not resolve host",
	"getaddrinfo",
	"EAI_AGAIN",
	"ENOTFOUND",
	"server misbehaving",
	"no such host",
}

// isNetworkDownloadFailure reports whether any message names a network or DNS
// download failure. It matches on the failure text rather than on apt's exit
// code alone, so a user step that exits non-zero for another reason is not
// misreported as a network problem.
func isNetworkDownloadFailure(messages ...string) bool {
	for _, signal := range networkDownloadFailureSignals {
		for _, message := range messages {
			if strings.Contains(message, signal) {
				return true
			}
		}
	}
	return false
}

// isRegistryAccessDenied reports whether a registry refused the image: the
// engine's "pull access denied", a registry error code such as
// "unauthorized: ..." or "denied: ...", or the HTTP 401 the engine reports
// when the client holds no credentials. A local "permission denied" (the
// engine socket) carries no error code and does not match.
func isRegistryAccessDenied(msg string) bool {
	return strings.Contains(msg, "pull access denied") ||
		strings.Contains(msg, "no basic auth credentials") ||
		strings.Contains(msg, "unauthorized") ||
		strings.Contains(msg, "denied: ")
}

// buildOutputTailMaxLines bounds how much engine build output a failure reports.
const buildOutputTailMaxLines = 20

// buildOutputTail records the most recent lines of engine build output, so a
// build failure can report what the failing step printed and not only its exit
// status.
type buildOutputTail struct {
	lines   []string
	pending string
}

// buildOutputTailMaxLineBytes bounds one retained line and the unfinished line,
// so a build streaming a very long line or carriage-return progress cannot grow
// the recorder without bound.
const buildOutputTailMaxLineBytes = 4096

// clampLine keeps at most buildOutputTailMaxLineBytes of one line.
func clampLine(line string) string {
	// At len == buildOutputTailMaxLineBytes the guard's body keeps the same bytes,
	// so the > to >= boundary cannot change behaviour.
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="at len == max the slice keeps the same bytes, so > and >= are equivalent"
	if len(line) > buildOutputTailMaxLineBytes {
		return line[:buildOutputTailMaxLineBytes]
	}
	return line
}

// add records one raw streamed chunk. A chunk is an arbitrary byte boundary, so
// a line may be split across two chunks; the trailing partial line is held in
// pending until the next chunk completes it, rather than counted as a line of
// its own. Blank lines are dropped and at most buildOutputTailMaxLines complete
// lines are kept. The unfinished line is bounded so a stream without newlines
// cannot grow it without bound.
func (t *buildOutputTail) add(chunk string) {
	parts := strings.Split(t.pending+chunk, "\n")
	t.pending = clampLine(parts[len(parts)-1])
	for _, line := range parts[:len(parts)-1] {
		t.record(line)
	}
}

// record keeps one complete line, dropping a blank one.
func (t *buildOutputTail) record(line string) {
	line = clampLine(strings.TrimSuffix(line, "\r"))
	if line == "" {
		return
	}
	t.lines = append(t.lines, line)
	// At len == buildOutputTailMaxLines the guard's body keeps the same lines, so
	// the > to >= boundary cannot change behaviour.
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="at len == max the trim keeps the same lines, so > and >= are equivalent"
	if len(t.lines) > buildOutputTailMaxLines {
		t.lines = t.lines[len(t.lines)-buildOutputTailMaxLines:]
	}
}

// String renders the recorded lines, keeping an unterminated final line, or the
// empty string when nothing was kept.
func (t *buildOutputTail) String() string {
	rendered := strings.Join(t.lines, "\n")
	if t.pending == "" {
		return rendered
	}
	if rendered == "" {
		return t.pending
	}
	return rendered + "\n" + t.pending
}

// isUnresolvedImageName reports whether the engine refused an unqualified image
// name for want of a registry to resolve it against.
func isUnresolvedImageName(msg string) bool {
	return strings.Contains(msg, "short-name") || strings.Contains(msg, "unqualified search registries")
}

// scanBuildOutput decodes the Docker build API stream and returns errors,
// forwarding each non-empty line of output to line for display and each raw
// chunk to record, so a recorder can rejoin a line split across chunks.
func scanBuildOutput(r io.Reader, line, record func(string)) error {
	dec := json.NewDecoder(r)
	for {
		var msg dockerBuildMessage
		if err := dec.Decode(&msg); err != nil {
			if err == io.EOF {
				return nil
			}
			return fmt.Errorf("unexpected Docker build output: %w", err)
		}
		if msg.Error != "" {
			return fmt.Errorf("%s", msg.Error)
		}
		if msg.ErrorDetail.Message != "" {
			return fmt.Errorf("%s", msg.ErrorDetail.Message)
		}
		record(msg.Stream)
		trimmedMsg := strings.Trim(msg.Stream, " \n")
		if trimmedMsg != "" {
			line(trimmedMsg)
		}
	}
}

const dockerfileMode = 0o644

// executableFileMode marks a build-context file that the image installs as a
// runnable command. Docker's COPY takes the installed file's permission bits
// from the context entry, so the mode has to be set here.
const executableFileMode = 0o755

// buildContextFile is one non-Dockerfile file in the synthetic build context.
type buildContextFile struct {
	name    string
	content []byte
	mode    int64
}

// buildContextFiles returns the synthetic build context's files in write order.
// It is the single source of truth for the context tar and the image identity,
// so a new asset is both shipped and identity-invalidating.
func buildContextFiles() []buildContextFile {
	files := []buildContextFile{
		{pathMergeAsset, pathMergeScript(), dockerfileMode},
		{trustHelperAsset, trustHelperScript(), executableFileMode},
		{trustHelperLicenseAsset, trustHelperLicense(), dockerfileMode},
	}
	files = append(files, hookFiles()...)
	return append(files, guestHelperSourceFiles()...)
}

// buildCACertificatesContextFile returns the request-scoped build-context entry
// that carries the CA bundle. It is kept out of buildContextFiles so the
// host-dependent bytes stay out of the content identity, and it is always
// present — empty when no CA was configured — so the tool base's COPY always has
// a source.
func buildCACertificatesContextFile(bundle string) buildContextFile {
	return buildContextFile{name: buildCACertificatesAsset, content: []byte(bundle), mode: dockerfileMode}
}

// writeDockerfileTar writes the synthetic build context — the rendered
// Dockerfile, the build-context files, and the request's CA bundle — to w as a
// tar stream.
func writeDockerfileTar(w io.Writer, dockerfile []byte, buildCACertificates string) error {
	tw := tar.NewWriter(w)
	if err := writeTarEntry(tw, "Dockerfile", dockerfile, dockerfileMode); err != nil {
		_ = tw.Close()
		return err
	}
	files := append(buildContextFiles(), buildCACertificatesContextFile(buildCACertificates))
	for _, file := range files {
		if err := writeTarEntry(tw, file.name, file.content, file.mode); err != nil {
			_ = tw.Close()
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("tar close: %w", err)
	}
	return nil
}

// buildContextTar returns the build context for dockerfile as an in-memory tar.
// Writing the fixed entries into a bytes.Buffer cannot fail, so a failure is a
// programming error.
func buildContextTar(dockerfile []byte, buildCACertificates string) *bytes.Buffer {
	var buildContext bytes.Buffer
	mustWriteBuildContext(writeDockerfileTar(&buildContext, dockerfile, buildCACertificates))
	return &buildContext
}

// mustWriteBuildContext panics on an in-memory build-context write error.
func mustWriteBuildContext(err error) {
	if err != nil {
		panic(fmt.Sprintf("write in-memory build context: %v", err))
	}
}

// writeTarEntry writes one regular file to the context tar.
func writeTarEntry(tw *tar.Writer, name string, content []byte, mode int64) error {
	if err := tw.WriteHeader(&tar.Header{
		Name: name,
		Mode: mode,
		Size: int64(len(content)),
	}); err != nil {
		return fmt.Errorf("tar write header: %w", err)
	}
	if _, err := io.Copy(tw, bytes.NewReader(content)); err != nil {
		return fmt.Errorf("tar write %s: %w", name, err)
	}
	return nil
}

// productionBuildCASourcePaths is the discovery set the launcher ships: the host
// trust store when host-CA shipping is enabled, and the active interception CA.
// Both are runtime state, and an absent file means this build is not intercepted.
// No ambient environment variable widens the set: a CA inherited from the host
// must be named in build-ca-certificates. A test pins this function, so adding or
// dropping a source is a deliberate change.
func productionBuildCASourcePaths() []string {
	return []string{
		"/.msb/tls/host-cas.pem",
		"/.msb/tls/ca.pem",
	}
}

// buildCASourcePathsOverride replaces discovery in tests. A nil override means
// the production set; a test substitutes non-host paths so no unit test reads a
// dev VM's /.msb/tls/*.
var buildCASourcePathsOverride func() []string

// buildCASourcePaths resolves the paths discovery reads.
func buildCASourcePaths() []string {
	if buildCASourcePathsOverride != nil {
		return buildCASourcePathsOverride()
	}
	return productionBuildCASourcePaths()
}

// DiscoversBuildCA reports whether a discovered source holds a certificate, which
// a build trusts in its tool stages without any configuration.
func DiscoversBuildCA() bool {
	// Without configured files assembly skips what it cannot read, so it cannot
	// fail and an error would leave the bundle empty anyway.
	bundle, _ := assembleBuildCACertificates(nil, "", buildCASourcePaths())
	return bundle != ""
}

// assembleBuildCACertificates returns the PEM bundle the runner-image tool
// stages trust: the configured extra CA files in order, then the discovered
// sources. A configured file that is unreadable or holds no certificate fails
// the build; an absent discovered source is skipped. The caller supplies the
// discovered set — production resolves it with buildCASourcePaths — so assembly
// itself reads no ambient state.
//
// A configured file must resolve outside projectRoot, the host directory bound
// at /workspace. That tree is writable by the agent, so a CA file inside it
// could change between the operator's approval and the build and make installers
// trust bytes nobody approved. The check resolves symlinks before reading, so a
// link outside the bind root that targets a file inside it is rejected too. It
// is a containment rule, not a writability proof: other agent-reachable mounts
// (configured read-write mounts) are not checked.
func assembleBuildCACertificates(configured []string, projectRoot string, discovered []string) (string, error) {
	var realProjectRoot string
	if len(configured) > 0 {
		if projectRoot == "" {
			return "", fmt.Errorf("build CA certificates: project root is unknown")
		}
		root, err := filepath.EvalSymlinks(projectRoot)
		if err != nil {
			return "", fmt.Errorf("resolve project root %s: %w", projectRoot, err)
		}
		realProjectRoot = root
	}

	var blocks []*pem.Block
	seen := make(map[string]struct{})
	for _, path := range configured {
		if strings.TrimSpace(path) == "" {
			return "", fmt.Errorf(
				"build CA certificate entry is empty; remove it from build-ca-certificates (AGENTS_SANDBOX_BUILD_CA_CERTIFICATES)",
			)
		}
		// The bytes come from the path this check resolved, not the configured
		// spelling, so a repointed symlink cannot swap in a different file.
		data, err := readBuildCACertificate(realProjectRoot, path)
		if err != nil {
			return "", err
		}
		var found bool
		blocks, found = appendCACertificateBlocks(blocks, data, seen)
		if !found {
			return "", fmt.Errorf("build CA certificate %s contains no certificate", path)
		}
	}
	for _, path := range discovered {
		data, err := os.ReadFile(path)
		// gomutants:disable-next-line BRANCH_IF reason="a failed os.ReadFile yields nil bytes, so dropping the continue decodes nothing and produces the same bundle"
		if err != nil {
			continue
		}
		blocks, _ = appendCACertificateBlocks(blocks, data, seen)
	}

	var bundle strings.Builder
	for _, block := range blocks {
		bundle.Write(pem.EncodeToMemory(block))
	}
	return bundle.String(), nil
}

// readBuildCACertificate resolves a configured path once and reads exactly the
// resolved file. Resolution happens on the preserved spelling, so a ".." after a
// symlinked directory follows the link before stepping to its parent. Reading
// the resolved path keeps the containment check and the bytes consistent for a
// symlink repointed before resolution; it cannot stop the resolved file or an
// ancestor being replaced before the read opens it.
//
// A relative entry is made absolute against the working directory without
// cleaning it first, so its ".." is resolved by EvalSymlinks. A path that cannot
// be resolved fails as a read error naming the configured spelling; nothing is
// read.
func readBuildCACertificate(projectRoot, path string) ([]byte, error) {
	lexicalPath, rawPath, err := configuredBuildCAPath(path)
	if err != nil {
		return nil, fmt.Errorf("read build CA certificate %s: %w", path, err)
	}
	realPath, err := filepath.EvalSymlinks(rawPath)
	if err != nil {
		return nil, fmt.Errorf("read build CA certificate %s: %w", path, err)
	}
	if rejectErr := rejectBuildCAPathInsideRoot(projectRoot, path, lexicalPath, realPath); rejectErr != nil {
		return nil, rejectErr
	}
	data, err := readRegularBuildCAFile(realPath)
	if err != nil {
		return nil, fmt.Errorf("read build CA certificate %s: %w", path, err)
	}
	return data, nil
}

// configuredBuildCAPath returns the configured path as a cleaned absolute
// spelling (lexicalPath) and as an absolute but uncleaned spelling (rawPath).
// rawPath keeps a ".." for EvalSymlinks to apply after resolving a symlinked
// directory; filepath.Abs would clean it first and resolve the wrong target.
func configuredBuildCAPath(path string) (string, string, error) {
	rawPath := path
	if !filepath.IsAbs(path) {
		cwd, err := workingDirectory()
		if err != nil {
			return "", "", err
		}
		rawPath = cwd + string(filepath.Separator) + path
	}
	rawPath = trimTrailingSeparators(rawPath)
	return filepath.Clean(rawPath), rawPath, nil
}

// trimTrailingSeparators removes trailing path separators while preserving the
// ".." components EvalSymlinks must apply after a symlinked directory. Cleaning
// would collapse those components lexically before symlink resolution.
func trimTrailingSeparators(path string) string {
	for len(path) > 1 && os.IsPathSeparator(path[len(path)-1]) {
		path = path[:len(path)-1]
	}
	return path
}

// rejectBuildCAPathInsideRoot refuses a configured CA path that resolves inside
// the bind root, and a configured spelling that lives inside it even when it
// points outside (an agent-writable link could be repointed). The resolved-path
// check is authoritative; the lexical check is skipped when the cleaned spelling
// does not exist, which a ".." across a symlink can produce.
func rejectBuildCAPathInsideRoot(projectRoot, configuredPath, lexicalPath, realPath string) error {
	inside, err := pathWithinRoot(projectRoot, realPath)
	if err != nil {
		return fmt.Errorf("check build CA certificate %s: %w", configuredPath, err)
	}
	if inside {
		return fmt.Errorf(
			"build CA certificate %s resolves to %s inside the /workspace bind root %s; use a CA file outside the bind root",
			configuredPath,
			realPath,
			projectRoot,
		)
	}
	// gomutants:disable-next-line BRANCH_IF reason="the fallthrough repeats the same containment check on the identical path"
	if lexicalPath == realPath {
		return nil
	}
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="inside is false whenever err is non-nil, so dropping err == nil cannot change the result"
	if inside, err := pathWithinRoot(projectRoot, lexicalPath); err == nil && inside {
		return fmt.Errorf(
			"build CA certificate %s is inside the /workspace bind root %s; use a CA file outside the bind root",
			configuredPath,
			projectRoot,
		)
	}
	return nil
}

// buildCAFileFlags opens a configured CA non-blocking, so a FIFO outside the
// bind root cannot block the build before the descriptor is classified.
const buildCAFileFlags = os.O_RDONLY | syscall.O_NONBLOCK

// readRegularBuildCAFile opens and reads path, refusing anything but a regular
// file. The check runs on the opened descriptor, so a replacement between the
// open and the stat cannot turn it into another file type.
func readRegularBuildCAFile(path string) ([]byte, error) {
	// gomutants:disable-next-line INTEGER_INCREMENT reason="the mode argument is ignored without O_CREATE"
	f, err := openBuildCAFile(path, buildCAFileFlags, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, statErr := statBuildCAFile(f)
	if statErr != nil {
		return nil, statErr
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	return io.ReadAll(f)
}

// statPath is os.Stat, a package var so a test can drive pathWithinRoot's
// stat-failure branches without relying on a filesystem race.
var statPath = os.Stat

// workingDirectory is os.Getwd, a package var so a test can drive the relative
// path's absolute-form failure without removing the process working directory.
var workingDirectory = os.Getwd

// openBuildCAFile and statBuildCAFile are os.OpenFile and (*os.File).Stat, a
// package var pair so a test can drive the regular-file read's failure branches.
var (
	openBuildCAFile = os.OpenFile
	statBuildCAFile = (*os.File).Stat
)

// pathWithinRoot reports whether path is root or lies below it, comparing real
// filesystem identity rather than path strings. The inode comparison keeps the
// check correct on a case-insensitive filesystem (APFS), where
// "/Users/x/Project" and "/Users/x/project" name one directory but differ as
// strings. Both arguments must be absolute; walking the path's ancestors also
// accepts a root reached through a symlinked ancestor and handles a trailing
// separator and ".." after cleaning. A relative path is refused, because its
// ancestor walk would stop at "." and never reach the root.
func pathWithinRoot(root, path string) (bool, error) {
	if !filepath.IsAbs(path) {
		return false, fmt.Errorf("path %s is not absolute", path)
	}
	rootInfo, err := statPath(root)
	if err != nil {
		return false, fmt.Errorf("stat project root %s: %w", root, err)
	}
	current := filepath.Clean(path)
	for {
		currentInfo, err := statPath(current)
		if err != nil {
			return false, fmt.Errorf("stat %s: %w", current, err)
		}
		if os.SameFile(rootInfo, currentInfo) {
			return true, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return false, nil
		}
		current = parent
	}
}

// appendCACertificateBlocks decodes every certificate block in data and appends
// each distinct valid one, in order, reporting whether data held a certificate.
// A CERTIFICATE block that does not parse as X.509 is skipped rather than
// installed in the build's trust store.
func appendCACertificateBlocks(blocks []*pem.Block, data []byte, seen map[string]struct{}) ([]*pem.Block, bool) {
	found := false
	for {
		block, rest := pem.Decode(data)
		if block == nil {
			return blocks, found
		}
		data = rest
		if block.Type != "CERTIFICATE" {
			continue
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			continue
		}
		found = true
		key := string(block.Bytes)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		blocks = append(blocks, block)
	}
}

// proxyEnvironmentVariableNames are the proxy settings engines inject into RUN
// steps when they arrive as build args. The docker and podman CLIs forward their
// own environment under these names; the launcher reaches the engine API
// directly, so it forwards them itself.
var proxyEnvironmentVariableNames = map[string]struct{}{
	"HTTP_PROXY":  {},
	"http_proxy":  {},
	"HTTPS_PROXY": {},
	"https_proxy": {},
	"FTP_PROXY":   {},
	"ftp_proxy":   {},
	"NO_PROXY":    {},
	"no_proxy":    {},
	"ALL_PROXY":   {},
	"all_proxy":   {},
}

// proxyBuildArgs returns the proxy settings present in environ, keyed by their
// environment name. Engines read proxies for RUN steps only from build args, so
// without these a build behind a proxy has no route to its package mirrors. The
// value is kept verbatim, including a proxy URL's credentials and any "=" in it.
func proxyBuildArgs(environ []string) map[string]string {
	args := map[string]string{}
	for _, entry := range environ {
		name, value, found := strings.Cut(entry, "=")
		if _, isProxy := proxyEnvironmentVariableNames[name]; found && isProxy {
			args[name] = value
		}
	}
	return args
}

// userBuildArgs returns Docker build arguments that align the in-image dev
// user with the host user that owns the bind-mounted /workspace, pin the agent
// version, record the base image provenance label, carry the identity
// components recorded as image labels, and forward the proxy settings in
// environ. Every value comes from the request or environ. The DOCKER_VERSION
// and BUILDX_VERSION args deliberately follow the request's raw docker.Enabled,
// and COMPOSE_VERSION follows raw docker.Compose, not the identity's effective
// values (see buildRequest): they differ for a non-explicit setting that the
// project Dockerfile nonetheless enables, and switching to the effective values
// would change the build args.
func userBuildArgs(uid, gid int, spec agent.ImageSpec, req buildRequest, environ []string) map[string]*string {
	u := strconv.Itoa(uid)
	g := strconv.Itoa(gid)
	identity := req.plan.identity
	version := req.plan.agentVersion
	args := map[string]*string{
		"USER_UID":               &u,
		"USER_GID":               &g,
		spec.VersionArg:          &version,
		"BASE_IMAGE":             &req.baseDigest,
		"DOCKERFILE_ID":          &req.plan.dockerfileID,
		projectDockerfileHashArg: &identity.ProjectDockerfileHash,
		agentVersionArg:          &identity.AgentVersion,
		dockerArg:                &identity.Docker,
		composeArg:               &identity.Compose,
		userArg:                  &identity.User,
	}
	if req.docker.Enabled {
		docker := dockerVersion
		args["DOCKER_VERSION"] = &docker
		buildx := buildxVersion
		args["BUILDX_VERSION"] = &buildx
	}
	if req.docker.Compose {
		compose := composeVersion
		args["COMPOSE_VERSION"] = &compose
	}
	for name, value := range proxyBuildArgs(environ) {
		args[name] = &value
	}
	return args
}

// dockerBuildMessage represents a single line from the Docker build API
// streaming response, decoding both progress and error output.
// Docker returns either an ErrorDetail with a Message or an Error.
type dockerBuildMessage struct {
	ErrorDetail struct {
		Message string `json:"message"`
	} `json:"errorDetail"`
	Error  string `json:"error"`
	Stream string `json:"stream"`
}
