package image

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/moby/moby/client"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// nodeExtraCACertsEnv is set in tests that would otherwise inherit a developer's
// ambient value. Discovery must not read it: only build-ca-certificates and the
// active runtime's files grant build trust.
const nodeExtraCACertsEnv = "NODE_EXTRA_CA_CERTS"

func TestBuildDockerImageReturnsBuildFailure(t *testing.T) {
	a := agentOpencode(t)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{}, errors.New("build boom")
		},
	})
	err := buildDockerImage(
		context.Background(), docker.Get(), a,
		testBuildRequest([]byte("FROM debian:trixie-slim\n"), "v", "base", "id", imageIdentity{}),
		"tag", "label", false, &termiotest.Mock{},
	)
	if err == nil {
		t.Fatal("expected buildDockerImage to return an error when the build fails")
	}
}

func TestBuildDockerImageForwardsBuildOutputToVerbose(t *testing.T) {
	a := agentOpencode(t)
	ui := &termiotest.Mock{}
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{
				Body: io.NopCloser(strings.NewReader("{\"stream\":\"Step 1/1 : FROM debian\\n\"}\n")),
			}, nil
		},
	})
	if err := buildDockerImage(
		context.Background(), docker.Get(), a,
		testBuildRequest([]byte("FROM debian:trixie-slim\n"), "v", "base", "id", imageIdentity{}),
		"tag", "label", false, ui,
	); err != nil {
		t.Fatalf("buildDockerImage: %v", err)
	}
	var found bool
	for _, c := range ui.VerboseCalls {
		if c == "Step 1/1 : FROM debian" {
			found = true
		}
	}
	if !found {
		t.Errorf("build output stream line not forwarded to verbose output; got %v", ui.VerboseCalls)
	}
}

func TestBuildDockerImageSetsHostUserBuildArgs(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3129")
	dockerfile := []byte("FROM debian:trixie-slim\nRUN echo hi\n")
	m := &dockertest.MockDockerClient{}
	var capturedBuildArgs map[string]*string
	m.ImageBuildFn = func(_ context.Context, _ io.Reader, opts client.ImageBuildOptions) (client.ImageBuildResult, error) {
		capturedBuildArgs = opts.BuildArgs
		return client.ImageBuildResult{Body: io.NopCloser(bytes.NewReader(nil))}, nil
	}
	dockertest.WithDockerMock(t, m)

	a, _ := agent.Lookup("opencode2")
	if err := buildImage(
		context.Background(),
		docker.Get(),
		a,
		testBuildRequest(dockerfile, "", "debian:trixie-slim", "", imageIdentity{}),
		"tag",
		false,
		func(string) {},
	); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	wantUID := strconv.Itoa(os.Getuid())
	wantGID := strconv.Itoa(os.Getgid())
	if v := capturedBuildArgs["USER_UID"]; v == nil || *v != wantUID {
		t.Errorf("USER_UID: want %q, got %v", wantUID, v)
	}
	if v := capturedBuildArgs["USER_GID"]; v == nil || *v != wantGID {
		t.Errorf("USER_GID: want %q, got %v", wantGID, v)
	}
	if v := capturedBuildArgs["HTTPS_PROXY"]; v == nil || *v != "http://proxy.example:3129" {
		t.Errorf("HTTPS_PROXY: want the host's proxy, got %v", v)
	}
}

// TestBuildImageClassifiesBuildFailures pins the error a failed build reports.
// A missing or private base gets the login hint. An image name with no registry,
// which podman refuses to resolve without search registries, points at the
// troubleshooting section naming that fix whether the engine streams the error
// or returns it from the build call. Anything else wraps the engine's message
// without a hint.
func TestBuildImageClassifiesBuildFailures(t *testing.T) {
	a := agentOpencode(t)
	const unresolvedName = "short-name debian:trixie-slim did not resolve to an alias and no " +
		"unqualified search registries are defined in /etc/containers/registries.conf"
	streamed := func(message string) func() (client.ImageBuildResult, error) {
		return func() (client.ImageBuildResult, error) {
			return client.ImageBuildResult{
				Body: io.NopCloser(strings.NewReader(`{"errorDetail":{"message":"` + message + `"}}`)),
			}, nil
		}
	}
	returned := func(message string) func() (client.ImageBuildResult, error) {
		return func() (client.ImageBuildResult, error) {
			return client.ImageBuildResult{}, errors.New(message)
		}
	}
	for _, tc := range []struct {
		name       string
		build      func() (client.ImageBuildResult, error)
		want       []string
		wantAbsent string
	}{
		{
			name:  "build call error",
			build: returned("image build failed"),
			want:  []string{"docker image build failed", "image build failed"},
		},
		{
			name:  "pull access denied",
			build: streamed("pull access denied for base"),
			want:  []string{"base image not found or not logged in"},
		},
		{
			name:  "registry unauthorized",
			build: streamed("unauthorized: The client does not have permission for manifest"),
			want: []string{
				"base image not found or not logged in",
				"troubleshooting.html#the-base-image-cannot-be-found",
			},
		},
		{
			name:  "registry denied",
			build: returned("denied: requested access to the resource is denied"),
			want: []string{
				"base image not found or not logged in",
				"troubleshooting.html#the-base-image-cannot-be-found",
			},
		},
		{
			name:  "no basic auth credentials",
			build: returned(`Error response from daemon: Get "https://private.example.com/v2/": no basic auth credentials`),
			want: []string{
				"base image not found or not logged in",
				"troubleshooting.html#the-base-image-cannot-be-found",
			},
		},
		{
			name:       "local permission denied",
			build:      returned("permission denied while trying to connect to the docker API"),
			want:       []string{"docker image build failed"},
			wantAbsent: "not found or not logged in",
		},
		{
			name:       "other streamed error",
			build:      streamed("some other failure"),
			want:       []string{"some other failure"},
			wantAbsent: "not found or not logged in",
		},
		{
			name:  "unresolved name streamed",
			build: streamed(unresolvedName),
			want:  []string{"troubleshooting.html#the-base-image-cannot-be-found"},
		},
		{
			name:  "unresolved name returned",
			build: returned(unresolvedName),
			want:  []string{"troubleshooting.html#the-base-image-cannot-be-found"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
				ImageBuildFn: func(
					_ context.Context, _ io.Reader, _ client.ImageBuildOptions,
				) (client.ImageBuildResult, error) {
					return tc.build()
				},
			})
			err := buildImage(
				context.Background(), docker.Get(), a,
				testBuildRequest([]byte("FROM debian:trixie-slim\n"), "v", "base", "id", imageIdentity{}),
				"tag", false, func(string) {},
			)
			if err == nil {
				t.Fatal("buildImage error = nil, want a build failure")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("buildImage error = %v, want it to contain %q", err, want)
				}
			}
			if tc.wantAbsent != "" && strings.Contains(err.Error(), tc.wantAbsent) {
				t.Errorf("buildImage error = %v, must not contain %q", err, tc.wantAbsent)
			}
		})
	}
}

// TestBuildImageSurfacesTheBuilderSelectionFailure pins that a ping failure
// during builder selection is returned to the caller, so a build on an
// unreachable engine never silently assumes a builder.
func TestBuildImageSurfacesTheBuilderSelectionFailure(t *testing.T) {
	wantErr := errors.New("ping boom")
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		PingFn: func(context.Context, client.PingOptions) (client.PingResult, error) {
			return client.PingResult{}, wantErr
		},
	})

	err := buildImage(
		context.Background(), docker.Get(), agentOpencode(t),
		testBuildRequest([]byte("FROM debian:trixie-slim\n"), "", "debian:trixie-slim", "", imageIdentity{}),
		"tag", false, func(string) {},
	)
	if !errors.Is(err, wantErr) {
		t.Fatalf("buildImage error = %v, want %v", err, wantErr)
	}
}

// TestBuildImageSendsTheRenderedDockerfileAsBuildContext pins that the engine
// receives a tar build context whose Dockerfile is the rendered one.
func TestBuildImageSendsTheRenderedDockerfileAsBuildContext(t *testing.T) {
	rendered := []byte("FROM debian:trixie-slim\nRUN echo context\n")
	var dockerfile []byte
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, buildContext io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			tr := tar.NewReader(buildContext)
			for header, err := tr.Next(); err == nil; header, err = tr.Next() {
				if header.Name == "Dockerfile" {
					dockerfile, _ = io.ReadAll(tr)
				}
			}
			return client.ImageBuildResult{Body: io.NopCloser(bytes.NewReader(nil))}, nil
		},
	})
	if err := buildImage(
		context.Background(), docker.Get(), agentOpencode(t),
		testBuildRequest(rendered, "", "debian:trixie-slim", "", imageIdentity{}),
		"tag", false, func(string) {},
	); err != nil {
		t.Fatalf("buildImage: %v", err)
	}
	if !bytes.Equal(dockerfile, rendered) {
		t.Errorf("build context Dockerfile = %q, want the rendered %q", dockerfile, rendered)
	}
}

func TestBuildImageNoCacheFollowsParameter(t *testing.T) {
	dockerfile := []byte("FROM debian:trixie-slim\nRUN echo hi\n")
	a, _ := agent.Lookup("opencode2")

	for _, noCache := range []bool{true, false} {
		t.Run(strconv.FormatBool(noCache), func(t *testing.T) {
			m := &dockertest.MockDockerClient{}
			var capturedNoCache bool
			m.ImageBuildFn = func(
				_ context.Context, _ io.Reader, opts client.ImageBuildOptions,
			) (client.ImageBuildResult, error) {
				capturedNoCache = opts.NoCache
				return client.ImageBuildResult{Body: io.NopCloser(bytes.NewReader(nil))}, nil
			}
			dockertest.WithDockerMock(t, m)

			if err := buildImage(
				context.Background(), docker.Get(), a,
				testBuildRequest(dockerfile, "", "debian:trixie-slim", "", imageIdentity{}),
				"tag",
				noCache, func(string) {},
			); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if capturedNoCache != noCache {
				t.Errorf("NoCache = %v, want %v", capturedNoCache, noCache)
			}
		})
	}
}

func TestBuildImagePassesAgentVersionBuildArg(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	configpathstest.WithMockConfigPaths(t)
	orig := defaultAgentVersionResolver
	defaultAgentVersionResolver = func(_ context.Context, _ agent.Agent, requested string) (string, error) {
		return requested, nil
	}
	t.Cleanup(func() { defaultAgentVersionResolver = orig })

	m := &dockertest.MockDockerClient{}
	var captured map[string]*string
	m.ImageInspectFn = func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
		return client.ImageInspectResult{ID: "sha256:base"}, nil
	}
	m.ImageBuildFn = func(_ context.Context, _ io.Reader, opts client.ImageBuildOptions) (client.ImageBuildResult, error) {
		captured = opts.BuildArgs
		return client.ImageBuildResult{Body: io.NopCloser(bytes.NewReader(nil))}, nil
	}
	dockertest.WithDockerMock(t, m)

	_, err := EnsureImageWithClient(context.Background(), docker.Get(), a,
		[]byte("FROM debian:trixie-slim\nRUN echo hi\n"),
		"test-project",
		BuildOptions{Force: true, AgentVersion: "1.2.3"},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if captured == nil {
		t.Fatal("expected build args to be captured")
	}
	v := captured["OPENCODE2_VERSION"]
	if v == nil || *v != "1.2.3" {
		t.Errorf("OPENCODE2_VERSION build arg = %v, want %q", v, "1.2.3")
	}
	if base := captured["BASE_IMAGE"]; base == nil || *base != "debian:trixie-slim@sha256:base" {
		t.Errorf("BASE_IMAGE build arg = %v, want %q", base, "debian:trixie-slim@sha256:base")
	}
}

func TestScanBuildOutputRejectsNonJSONOutput(t *testing.T) {
	err := scanBuildOutput(strings.NewReader("{not json"), func(string) {}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "unexpected Docker build output") {
		t.Errorf("scanBuildOutput error = %v, want an unexpected-output error", err)
	}
}

// TestScanBuildOutputRecordsTheRawChunk pins that the recorder sees a chunk's
// raw bytes, so a line split across two stream messages can be rejoined.
func TestScanBuildOutputRecordsTheRawChunk(t *testing.T) {
	body := strings.NewReader(`{"stream":"Temporary fail"}` + "\n" + `{"stream":"ure resolving\n"}`)

	var raw []string
	if err := scanBuildOutput(body, func(string) {}, func(s string) { raw = append(raw, s) }); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if diff := cmp.Diff([]string{"Temporary fail", "ure resolving\n"}, raw); diff != "" {
		t.Errorf(
			"recorded chunks = %q, want the raw chunks %q (-want +got):\n%s",
			raw,
			[]string{"Temporary fail", "ure resolving\n"},
			diff,
		)
	}
}

func TestScanBuildOutputForwardsStreamLines(t *testing.T) {
	body := strings.NewReader(`{"stream":"Step 1/1 : FROM debian\n"}
{"stream":"\n"}
{"stream":"Successfully built abc123\n"}`)

	var got []string
	if err := scanBuildOutput(body, func(s string) { got = append(got, s) }, func(string) {}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := []string{"Step 1/1 : FROM debian", "Successfully built abc123"}
	if diff := cmp.Diff(got, want); diff != "" {
		t.Errorf("expected lines %q, got %q (-want +got):\n%s", want, got, diff)
	}
}

func TestScanBuildOutputReturnsErrorMessage(t *testing.T) {
	body := strings.NewReader(
		`{"errorDetail":{"message":"pull access denied for base"},"error":"pull access denied for base"}`,
	)

	err := scanBuildOutput(body, func(string) {}, func(string) {})
	if err == nil {
		t.Fatal("expected scanBuildOutput to return an error")
	}
	if !strings.Contains(err.Error(), "pull access denied") {
		t.Errorf("expected error to mention the build failure, got %q", err)
	}
}

func TestWriteDockerfileTarOmitsRemovedHostOpenerShimScript(t *testing.T) {
	var buildContext bytes.Buffer
	if err := writeDockerfileTar(&buildContext, []byte("FROM scratch\n"), ""); err != nil {
		t.Fatalf("writeDockerfileTar: %v", err)
	}
	entries, _ := readTarEntries(t, &buildContext)
	if _, ok := entries["xdg-open.sh"]; ok {
		t.Error("build context still carries the removed xdg-open.sh shim script")
	}
}

// TestBuildContextCarriesGuestHelperSources pins that the classic build context
// ships every guest helper production .go file under guestcmd/ at mode 0644,
// and leaves the helper's test files out of the image build.
func TestBuildContextCarriesGuestHelperSources(t *testing.T) {
	var buildContext bytes.Buffer
	if err := writeDockerfileTar(&buildContext, []byte("FROM scratch\n"), ""); err != nil {
		t.Fatalf("writeDockerfileTar: %v", err)
	}
	entries, modes := readTarEntries(t, &buildContext)
	names := guestHelperProductionSourceNames(t)
	if len(names) == 0 {
		t.Fatal("guestcmd has no production .go sources to ship")
	}
	for _, name := range names {
		asset := "guestcmd/" + name
		want, err := os.ReadFile(filepath.Join("guestcmd", name))
		if err != nil {
			t.Fatalf("read guestcmd/%s: %v", name, err)
		}
		got, ok := entries[asset]
		if !ok {
			t.Errorf("build context lacks %s", asset)
			continue
		}
		if got != string(want) {
			t.Errorf("build context entry %s = %d bytes, want %d", asset, len(got), len(want))
		}
		if modes[asset] != 0o644 {
			t.Errorf("build context entry %s mode = %o, want 644", asset, modes[asset])
		}
	}
	for asset := range entries {
		if strings.HasPrefix(asset, "guestcmd/") && strings.HasSuffix(asset, "_test.go") {
			t.Errorf("build context carries guest helper test file %s", asset)
		}
	}
}

func TestDockerfileTarContents(t *testing.T) {
	dockerfile := []byte("FROM debian:trixie-slim\nRUN echo hi\n")
	var tarBuf bytes.Buffer
	if err := writeDockerfileTar(&tarBuf, dockerfile, ""); err != nil {
		t.Fatalf("writeDockerfileTar failed: %v", err)
	}

	entries := map[string]string{}
	var names []string
	tr := tar.NewReader(&tarBuf)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read tar: %v", err)
		}
		content, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read tar entry: %v", err)
		}
		names = append(names, header.Name)
		entries[header.Name] = string(content)
	}
	if len(names) == 0 || names[0] != "Dockerfile" {
		t.Errorf("first tar entry = %v, want Dockerfile first", names)
	}
	if !bytes.Equal([]byte(entries["Dockerfile"]), dockerfile) {
		t.Error("Dockerfile tar content does not match")
	}
	if got := entries[pathMergeAsset]; got != string(pathMergeScript()) {
		t.Errorf("tar entry %q = %q, want embedded script", pathMergeAsset, got)
	}
}

func TestWriteDockerfileTarWriteErrors(t *testing.T) {
	dockerfile := []byte("FROM debian:trixie-slim\nRUN echo hi\n")

	counter := &callCounter{}
	if err := writeDockerfileTar(counter, dockerfile, ""); err != nil {
		t.Fatalf("baseline writeDockerfileTar: %v", err)
	}

	// A tar header is 512 bytes and the content is padded to a block boundary,
	// so the first build-context file starts at this offset. Failing there
	// exercises the per-file error path, which the Dockerfile cases below do not
	// reach.
	assetOffset := 512 + (len(dockerfile)+511)/512*512

	cases := []struct {
		name    string
		writer  io.Writer
		wantErr string
	}{
		{"header write fails", &failAfterBytes{limit: 0}, "tar write header"},
		{"content write fails", &failAfterBytes{limit: 512}, "tar write Dockerfile"},
		{"asset header write fails", &failAfterBytes{limit: assetOffset}, "tar write header"},
		{"asset content write fails", &failAfterBytes{limit: assetOffset + 512}, "tar write " + pathMergeAsset},
		{"close write fails", &failOnCall{failOn: counter.calls}, "tar close"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := writeDockerfileTar(tc.writer, dockerfile, "")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("writeDockerfileTar error = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

// TestWriteDockerfileTarShipsTrustHelperExecutable covers the synthetic build
// context the image build consumes. The final stage COPYs the helper into the
// image and takes the executable bit from the context, so the file has to
// travel as a regular file with mode 755; a context entry the COPY cannot
// resolve fails the whole build.
func TestWriteDockerfileTarShipsTrustHelperExecutable(t *testing.T) {
	var context bytes.Buffer
	if err := writeDockerfileTar(&context, []byte("FROM scratch\n"), ""); err != nil {
		t.Fatalf("writeDockerfileTar: %v", err)
	}

	entries, modes := readTarEntries(t, &context)

	want, err := os.ReadFile(vendoredTrustHelperPath)
	if err != nil {
		t.Fatalf("read vendored trust helper: %v", err)
	}
	if got := entries[trustHelperAsset]; got != string(want) {
		t.Errorf("tar entry %q carries %d bytes, want the vendored script's %d", trustHelperAsset, len(got), len(want))
	}
	if got := modes[trustHelperAsset]; got != 0o755 {
		t.Errorf("tar entry %q mode = %o, want 755 so the installed command is executable", trustHelperAsset, got)
	}
	if got := modes[pathMergeAsset]; got != 0o644 {
		t.Errorf("tar entry %q mode = %o, want 644 (only the helper is a command)", pathMergeAsset, got)
	}
}

// TestWriteDockerfileTarShipsTrustHelperLicense covers the license asset in the
// synthetic build context. The helper is upstream's Apache-2.0 work, so whoever
// receives it — a built runner image, or the release binary that embeds the same
// bytes — must also receive the license copy section 4(a) requires. The final
// stage COPYs the context entry, so it travels as a non-executable regular file.
func TestWriteDockerfileTarShipsTrustHelperLicense(t *testing.T) {
	var context bytes.Buffer
	if err := writeDockerfileTar(&context, []byte("FROM scratch\n"), ""); err != nil {
		t.Fatalf("writeDockerfileTar: %v", err)
	}

	entries, modes := readTarEntries(t, &context)

	want, err := os.ReadFile(vendoredTrustHelperLicensePath)
	if err != nil {
		t.Fatalf("read vendored trust helper license: %v", err)
	}
	if got := entries[trustHelperLicenseAsset]; got != string(want) {
		t.Errorf(
			"tar entry %q carries %d bytes, want the vendored license's %d",
			trustHelperLicenseAsset,
			len(got),
			len(want),
		)
	}
	if got := modes[trustHelperLicenseAsset]; got != 0o644 {
		t.Errorf("tar entry %q mode = %o, want 644 (the license is not a command)", trustHelperLicenseAsset, got)
	}
}

// TestUserBuildArgsKeepsResolvedBaseOutOfIdentityBase pins the naming split the
// build request introduces: BASE_IMAGE carries the resolved base digest, while
// the identity's cached base (a different concept) is never used as the label.
func TestUserBuildArgsKeepsResolvedBaseOutOfIdentityBase(t *testing.T) {
	req := buildRequest{
		plan:       buildPlan{identity: imageIdentity{BaseImage: "debian:trixie-slim@sha256:cached"}},
		baseDigest: "debian:trixie-slim@sha256:resolved",
	}
	args := userBuildArgs(1000, 1000, agentOpencode(t).ImageSpec(), req, nil)
	if got := args["BASE_IMAGE"]; got == nil || *got != "debian:trixie-slim@sha256:resolved" {
		t.Errorf("BASE_IMAGE = %v, want the resolved base digest", got)
	}
}

// TestUserBuildArgsDockerVersionFollowsRequestSetting pins that the
// DOCKER_VERSION arg is driven by the request's resolved docker setting alone.
func TestUserBuildArgsDockerVersionFollowsRequestSetting(t *testing.T) {
	spec := agentOpencode(t).ImageSpec()
	off := userBuildArgs(1000, 1000, spec, buildRequest{docker: options.DockerSetting{}}, nil)
	if off["DOCKER_VERSION"] != nil {
		t.Errorf("DOCKER_VERSION = %v, want absent when the request disables docker", off["DOCKER_VERSION"])
	}
	on := userBuildArgs(
		1000,
		1000,
		spec,
		buildRequest{docker: options.DockerSetting{Enabled: true, Explicit: true}},
		nil,
	)
	if v := on["DOCKER_VERSION"]; v == nil || *v != dockerVersion {
		t.Errorf("DOCKER_VERSION = %v, want %q", v, dockerVersion)
	}
}

// TestUserBuildArgsPluginVersionsFollowRequestSetting pins that the buildx arg
// follows the raw Docker setting like DOCKER_VERSION and the Compose arg follows
// the raw Compose setting, so a content-only capability leaves the rendered ARG
// default authoritative.
func TestUserBuildArgsPluginVersionsFollowRequestSetting(t *testing.T) {
	spec := agentOpencode(t).ImageSpec()
	for _, tc := range []struct {
		name        string
		setting     options.DockerSetting
		wantBuildx  bool
		wantCompose bool
	}{
		{"docker off compose off", options.DockerSetting{}, false, false},
		{"docker on compose off", options.DockerSetting{Enabled: true, Explicit: true}, true, false},
		{
			"docker on compose on",
			options.DockerSetting{Enabled: true, Explicit: true, Compose: true, ComposeExplicit: true},
			true,
			true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := userBuildArgs(1000, 1000, spec, buildRequest{docker: tc.setting}, nil)
			if got := args["DOCKER_VERSION"]; (got != nil) != tc.setting.Enabled {
				t.Errorf("DOCKER_VERSION present = %v, want %v", got != nil, tc.setting.Enabled)
			}
			if got := args["BUILDX_VERSION"]; (got != nil) != tc.wantBuildx {
				t.Errorf("BUILDX_VERSION present = %v, want %v", got != nil, tc.wantBuildx)
			} else if got != nil && *got != buildxVersion {
				t.Errorf("BUILDX_VERSION = %q, want %q", *got, buildxVersion)
			}
			if got := args["COMPOSE_VERSION"]; (got != nil) != tc.wantCompose {
				t.Errorf("COMPOSE_VERSION present = %v, want %v", got != nil, tc.wantCompose)
			} else if got != nil && *got != composeVersion {
				t.Errorf("COMPOSE_VERSION = %q, want %q", *got, composeVersion)
			}
		})
	}
}

// TestProxyBuildArgsForwardsProxyEnvironment pins the proxy settings the
// launcher must send itself: BuildKit and Buildah inject proxy variables into
// RUN steps only as build args, and the launcher calls the engine API directly
// where the docker and podman CLIs would forward their own environment. Every
// standard spelling is forwarded unchanged, a value containing "=" survives the
// split, and unrelated or malformed entries are ignored.
func TestProxyBuildArgsForwardsProxyEnvironment(t *testing.T) {
	environ := []string{
		"HTTP_PROXY=http://proxy.example:3128",
		"http_proxy=http://proxy.example:3128",
		"HTTPS_PROXY=http://alice:p=ss@proxy.example:3129",
		"https_proxy=http://alice:p=ss@proxy.example:3129",
		"FTP_PROXY=http://proxy.example:3130",
		"ftp_proxy=http://proxy.example:3130",
		"NO_PROXY=localhost,127.0.0.1",
		"no_proxy=localhost,127.0.0.1",
		"ALL_PROXY=socks5://proxy.example:1080",
		"all_proxy=socks5://proxy.example:1080",
		"PATH=/usr/bin",
		"HTTP_PROXY_SUFFIX=http://ignored.example",
		"MALFORMED",
	}
	want := map[string]string{
		"HTTP_PROXY":  "http://proxy.example:3128",
		"http_proxy":  "http://proxy.example:3128",
		"HTTPS_PROXY": "http://alice:p=ss@proxy.example:3129",
		"https_proxy": "http://alice:p=ss@proxy.example:3129",
		"FTP_PROXY":   "http://proxy.example:3130",
		"ftp_proxy":   "http://proxy.example:3130",
		"NO_PROXY":    "localhost,127.0.0.1",
		"no_proxy":    "localhost,127.0.0.1",
		"ALL_PROXY":   "socks5://proxy.example:1080",
		"all_proxy":   "socks5://proxy.example:1080",
	}
	if got := proxyBuildArgs(environ); !reflect.DeepEqual(got, want) {
		t.Errorf("proxyBuildArgs = %v, want %v", got, want)
	}
}

// TestUserBuildArgsCarryProxyEnvironment pins that the proxy args reach the
// build args both builder paths read.
func TestUserBuildArgsCarryProxyEnvironment(t *testing.T) {
	args := userBuildArgs(
		1000, 1000, agentOpencode(t).ImageSpec(), buildRequest{},
		[]string{"HTTPS_PROXY=http://proxy.example:3129"},
	)
	if got := args["HTTPS_PROXY"]; got == nil || *got != "http://proxy.example:3129" {
		t.Errorf("HTTPS_PROXY = %v, want the host's proxy", got)
	}
}

func TestUserBuildArgsCarryIdentityComponents(t *testing.T) {
	id := imageIdentity{
		ProjectDockerfileHash: "hash",
		AgentVersion:          "1.2.3",
		Docker:                "false",
		Compose:               "false",
		User:                  "1000:1000",
	}
	args := userBuildArgs(
		1000, 1000, agentOpencode(t).ImageSpec(),
		testBuildRequest(nil, "1.2.3", "base", "id", id),
		nil,
	)
	for key, want := range map[string]string{
		projectDockerfileHashArg: "hash",
		agentVersionArg:          "1.2.3",
		dockerArg:                "false",
		composeArg:               "false",
		userArg:                  "1000:1000",
	} {
		if args[key] == nil || *args[key] != want {
			t.Errorf("build arg %s = %v, want %q", key, args[key], want)
		}
	}
}

// failAfterBytes fails the first write once limit bytes have already been
// written, reaching the header and content write error paths in
// writeDockerfileTar (a bytes.Buffer never fails). A tar header block is 512
// bytes, so limit 0 fails the header and limit 512 the content.
type failAfterBytes struct {
	limit int
	seen  int
}

func (w *failAfterBytes) Write(p []byte) (int, error) {
	if w.seen >= w.limit {
		return 0, errors.New("synthetic write failure")
	}
	w.seen += len(p)
	return len(p), nil
}

// failOnCall fails the nth write, reaching the tar close (trailer) error path.
type failOnCall struct {
	failOn int
	calls  int
}

func (w *failOnCall) Write(p []byte) (int, error) {
	w.calls++
	if w.calls == w.failOn {
		return 0, errors.New("synthetic write failure")
	}
	return len(p), nil
}

// callCounter records how many write calls a tar stream makes.
type callCounter struct{ calls int }

func (w *callCounter) Write(p []byte) (int, error) {
	w.calls++
	return len(p), nil
}

// readTarEntries returns the tar's entry contents and modes keyed by name.
func readTarEntries(t *testing.T, r io.Reader) (map[string]string, map[string]int64) {
	t.Helper()
	entries := map[string]string{}
	modes := map[string]int64{}
	tr := tar.NewReader(r)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return entries, modes
		}
		if err != nil {
			t.Fatalf("read tar: %v", err)
		}
		content, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read tar entry %q: %v", header.Name, err)
		}
		entries[header.Name] = string(content)
		modes[header.Name] = header.Mode
	}
}

func TestMustWriteBuildContextPanicsOnAWriteError(t *testing.T) {
	defer func() {
		if recovered := recover(); recovered == nil || !strings.Contains(fmt.Sprint(recovered), "disk full") {
			t.Errorf("recovered %v, want a panic naming the write error", recovered)
		}
	}()
	mustWriteBuildContext(errors.New("disk full"))
}

// TestBuildDockerImageRefusesAfterAnUnapprovedRead pins the build-side stop: a
// project input read as changed since its approval keeps anything from being
// built from this run's inputs.
func TestBuildDockerImageRefusesAfterAnUnapprovedRead(t *testing.T) {
	a := agentOpencode(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "Dockerfile")
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		path: projectguard.ApprovalOf([]byte("FROM approved\n")),
	}))
	if err := os.WriteFile(path, []byte("FROM changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := projectguard.ReadFile(path, os.ReadFile); err == nil {
		t.Fatal("the changed Dockerfile read as approved")
	}
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			t.Fatal("built an image after an unapproved read")
			return client.ImageBuildResult{}, nil
		},
	})
	err := buildDockerImage(
		context.Background(), docker.Get(), a,
		testBuildRequest([]byte("FROM debian:trixie-slim\n"), "v", "base", "id", imageIdentity{}),
		"tag", "label", false, &termiotest.Mock{},
	)
	if !errors.Is(err, projectguard.ErrNotApproved) {
		t.Errorf("buildDockerImage = %v, want ErrNotApproved", err)
	}
}

func TestBuildOutputTailKeepsTheLastLines(t *testing.T) {
	var tail buildOutputTail
	for i := range 25 {
		tail.add(fmt.Sprintf("line %d\n", i))
	}
	// The cap is 20, so 25 recorded lines leave line 5 through line 24. The
	// bounds are literals: an expectation written against the constant would move
	// with a mutated cap and never fail.
	var wantLines []string
	for i := 5; i < 25; i++ {
		wantLines = append(wantLines, fmt.Sprintf("line %d", i))
	}
	if got, want := tail.String(), strings.Join(wantLines, "\n"); got != want {
		t.Errorf("String() = %q, want the last 20 lines %q", got, want)
	}
}

func TestBuildOutputTailIgnoresBlankLines(t *testing.T) {
	var tail buildOutputTail
	tail.add("\n")
	tail.add("kept\n\n")
	if got := tail.String(); got != "kept" {
		t.Errorf("String() = %q, want %q", got, "kept")
	}
	if got := (&buildOutputTail{}).String(); got != "" {
		t.Errorf("empty tail String() = %q, want %q", got, "")
	}
}

// TestBuildOutputTailJoinsALineSplitAcrossChunks pins that a chunk boundary in
// the middle of a line does not turn one line into two, so a DNS signal split
// across two log chunks still reaches the classifier and the tail.
func TestBuildOutputTailJoinsALineSplitAcrossChunks(t *testing.T) {
	var tail buildOutputTail
	tail.add("Temporary fail")
	tail.add("ure resolving 'deb.debian.org'\n")
	if got, want := tail.String(), "Temporary failure resolving 'deb.debian.org'"; got != want {
		t.Errorf("String() = %q, want the rejoined line %q", got, want)
	}
}

// TestBuildOutputTailStripsCarriageReturns pins that a CRLF line loses its
// trailing carriage return, so the tail never renders a stray \r.
func TestBuildOutputTailStripsCarriageReturns(t *testing.T) {
	var tail buildOutputTail
	tail.add("line one\r\nline two\r\n")
	if got, want := tail.String(), "line one\nline two"; got != want {
		t.Errorf("String() = %q, want the CR-stripped lines %q", got, want)
	}
}

// TestBuildOutputTailBoundsALineWithoutNewlines pins that a stream that never
// emits a newline (carriage-return progress, a very long line) cannot grow the
// recorder without bound: the unfinished line is capped at 4096 bytes.
func TestBuildOutputTailBoundsALineWithoutNewlines(t *testing.T) {
	var tail buildOutputTail
	for range 100 {
		tail.add(strings.Repeat("x", 1000))
	}
	if got := tail.String(); len(got) != 4096 {
		t.Errorf("tail rendered %d bytes, want the 4096-byte cap", len(got))
	}
}

// TestBuildOutputTailBoundsARecordedLine pins the same cap on a complete line.
func TestBuildOutputTailBoundsARecordedLine(t *testing.T) {
	var tail buildOutputTail
	tail.add(strings.Repeat("y", 10000) + "\n")
	if got := tail.String(); len(got) != 4096 {
		t.Errorf("tail rendered %d bytes, want the 4096-byte cap", len(got))
	}
}

func TestBuildOutputTailKeepsAnUnterminatedFinalLine(t *testing.T) {
	var single buildOutputTail
	single.add("only")
	if got, want := single.String(), "only"; got != want {
		t.Errorf("single-chunk String() = %q, want %q", got, want)
	}

	var tail buildOutputTail
	tail.add("first\nsecond")
	if got, want := tail.String(), "first\nsecond"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}

// TestBuildFailureErrorClassifiesNetworkDownloadFailure pins that a failure whose
// error or streamed output names a download/DNS problem gets the troubleshooting
// link and carries the captured output.
func TestBuildFailureErrorClassifiesNetworkDownloadFailure(t *testing.T) {
	err := buildFailureError(
		errors.New("The command '/bin/sh -c apt-get update' returned a non-zero code: 100"),
		"W: Failed to fetch http://deb.debian.org/debian/dists/trixie/InRelease\n"+
			"W: Temporary failure resolving 'deb.debian.org'",
	)
	for _, want := range []string{
		"troubleshooting.html#image-build-fails",
		"Last build output:",
		"Temporary failure resolving 'deb.debian.org'",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to contain %q", err, want)
		}
	}
}

// TestBuildFailureErrorAppendsBuildOutputWithoutANetworkHint pins that a
// non-network failure still reports its output, without the network link.
func TestBuildFailureErrorAppendsBuildOutputWithoutANetworkHint(t *testing.T) {
	err := buildFailureError(errors.New("some other failure"), "E: step exited 2")
	for _, want := range []string{"Last build output:", "E: step exited 2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to contain %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "image-build-fails") {
		t.Errorf("error = %v, must not carry the network hint", err)
	}
}

func TestBuildFailureErrorOmitsEmptyBuildOutput(t *testing.T) {
	err := buildFailureError(errors.New("some other failure"), "")
	if strings.Contains(err.Error(), "Last build output") {
		t.Errorf("error = %v, must not add a block for empty output", err)
	}
}

// TestBuildFailureErrorKeepsTheBaseImageCaseFirst pins that a base-image failure
// wins over a network signal the stream also happens to carry.
func TestBuildFailureErrorKeepsTheBaseImageCaseFirst(t *testing.T) {
	err := buildFailureError(
		errors.New("pull access denied for private-base"),
		"W: Temporary failure resolving 'deb.debian.org'",
	)
	if !strings.Contains(err.Error(), "base image not found or not logged in") {
		t.Errorf("error = %v, want the base-image hint", err)
	}
	if strings.Contains(err.Error(), "image-build-fails") {
		t.Errorf("error = %v, want no network hint for a base-image failure", err)
	}
}

// TestMissingRootlessPrerequisite pins the classifier that lifts the named
// prerequisite out of the injected docker adoption block's stderr line, so a
// failed custom-base build can report the missing package as the leading line
// and drop the duplicate tail block.
func TestMissingRootlessPrerequisite(t *testing.T) {
	for _, tc := range []struct {
		name        string
		buildOutput string
		want        string
		wantFound   bool
	}{
		{
			name: "names the missing package",
			buildOutput: "Step 5/5 : RUN /bin/sh -c set -e; mkdir -p /etc/agents-sandbox; \\\n" +
				"    bin=\"$(command -v dockerd 2>/dev/null || true)\"; \\\n" +
				"    error: rootless docker prerequisite missing: newuidmap",
			want:      "newuidmap",
			wantFound: true,
		},
		{
			name:        "carriage returns around the line",
			buildOutput: "error: rootless docker prerequisite missing: slirp4netns\r\n",
			want:        "slirp4netns",
			wantFound:   true,
		},
		{
			name: "colorized classic stream",
			// The classic builder colorizes a failing step's stderr; the
			// ESC[91m red opener sits before the marker on the same line.
			buildOutput: "\x1b[91merror: rootless docker prerequisite missing: newuidmap\n\x1b[0m",
			want:        "newuidmap",
			wantFound:   true,
		},
		{
			name:        "no marker",
			buildOutput: "E: step exited 2",
			wantFound:   false,
		},
		{
			name:        "tool-only prerequisite is not the rootless marker",
			buildOutput: "error: docker prerequisite missing: iptables",
			wantFound:   false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, found := missingRootlessPrerequisite(tc.buildOutput)
			if found != tc.wantFound {
				t.Errorf("missingRootlessPrerequisite() found = %v, want %v", found, tc.wantFound)
			}
			if got != tc.want {
				t.Errorf("missingRootlessPrerequisite() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestBuildFailureErrorNamesRootlessPrerequisiteAndDropsTheTailBlock pins the
// real contract of the prerequisite branch: the missing package leads the
// message, and the duplicate "Last build output" tail block is dropped. The
// engine's own error still echoes the injected command inside the %w wrap; only
// the redundant tail block is removed.
func TestBuildFailureErrorNamesRootlessPrerequisiteAndDropsTheTailBlock(t *testing.T) {
	err := buildFailureError(
		errors.New("The command '/bin/sh -c set -e; mkdir -p /etc/agents-sandbox; \\\n"+
			"    bin=\"$(command -v dockerd 2>/dev/null || true)\"; ...' returned a non-zero code: 1"),
		"Step 5/5 : RUN /bin/sh -c set -e; mkdir -p /etc/agents-sandbox; ...\n"+
			"error: rootless docker prerequisite missing: newuidmap",
	)
	for _, want := range []string{"newuidmap", "rootless docker prerequisite"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to contain %q", err, want)
		}
	}
	if !strings.HasPrefix(err.Error(), "docker image build failed (the base image is missing") {
		t.Errorf("error = %v, want the missing package to lead the message", err)
	}
	if strings.Contains(err.Error(), "Last build output") {
		t.Errorf("error = %v, want the duplicate tail block dropped when the marker names the prerequisite", err)
	}
}

// TestBuildDockerImageReportsTheMissingRootlessPrerequisite pins the F24
// scenario end to end: a custom base that omits a rootless prerequisite fails
// the build, and the error names the missing package as the leading line,
// without the duplicate tail block, at the default log level. The engine's own
// error still echoes the injected command within the wrapped cause. The cases
// cover the plain stream and the colorized classic stream, where the ESC[91m
// red opener prefixes the marker on the same stderr line.
func TestBuildDockerImageReportsTheMissingRootlessPrerequisite(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "plain stream",
			body: `{"stream":"Step 5/5 : RUN /bin/sh -c set -e; mkdir -p /etc/agents-sandbox; ...\n"}` + "\n" +
				`{"stream":"error: rootless docker prerequisite missing: newuidmap\n"}` + "\n" +
				`{"errorDetail":{"message":"The command '/bin/sh -c set -e; mkdir -p /etc/agents-sandbox; ...' returned a non-zero code: 1"}}`,
		},
		{
			name: "colorized classic stream",
			// The engine JSON-encodes the ESC byte as \u001b; the decoded
			// stream value carries the raw 0x1b before the marker.
			body: `{"stream":"\u001b[91merror: rootless docker prerequisite missing: newuidmap\n\u001b[0m"}` + "\n" +
				`{"errorDetail":{"message":"The command '/bin/sh -c set -e; mkdir -p /etc/agents-sandbox; ...' returned a non-zero code: 1"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := agentOpencode(t)
			dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
				ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
					return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(tc.body))}, nil
				},
			})
			err := buildDockerImage(
				context.Background(), docker.Get(), a,
				testBuildRequest([]byte("FROM debian:trixie-slim\n"), "v", "base", "id", imageIdentity{}),
				"tag", "label", false, &termiotest.Mock{},
			)
			if err == nil {
				t.Fatal("expected buildDockerImage to return an error when the build fails")
			}
			if !strings.HasPrefix(err.Error(), "docker image build failed (the base image is missing") {
				t.Errorf("error = %v, want the missing package to lead the message", err)
			}
			if !strings.Contains(err.Error(), "newuidmap") {
				t.Errorf("error = %v, want it to name the missing prerequisite", err)
			}
			if strings.Contains(err.Error(), "Last build output") {
				t.Errorf(
					"error = %v, want the duplicate tail block dropped when the marker names the prerequisite",
					err,
				)
			}
		})
	}
}

// TestBuildFailureErrorPreservesTheCause pins that every classification branch,
// and the appended output block, wrap the engine error with %w so errors.Is
// still reaches the cause.
func TestBuildFailureErrorPreservesTheCause(t *testing.T) {
	sentinel := errors.New("engine boom")
	for _, tc := range []struct {
		name        string
		message     string
		buildOutput string
	}{
		{name: "default", message: "boom", buildOutput: "step output"},
		{name: "base image", message: "pull access denied for private-base", buildOutput: "step output"},
		{
			name:        "unresolved name",
			message:     "short-name x did not resolve to an alias and no unqualified search registries are defined",
			buildOutput: "step output",
		},
		{name: "network", message: "Temporary failure resolving 'deb.debian.org'", buildOutput: "step output"},
		{
			name:        "missing rootless prerequisite",
			message:     "The command '/bin/sh -c set -e; ...' returned a non-zero code: 1",
			buildOutput: "error: rootless docker prerequisite missing: newuidmap",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := buildFailureError(fmt.Errorf("%s: %w", tc.message, sentinel), tc.buildOutput)
			if !errors.Is(err, sentinel) {
				t.Errorf("errors.Is(%v, sentinel) = false, want true", err)
			}
		})
	}
}

// TestBuildDockerImageReportsTheStreamedOutputOnFailure pins that a classic
// build failure carries the lines the failing step streamed, so the apt/DNS
// message is visible without --log-level verbose.
func TestBuildDockerImageReportsTheStreamedOutputOnFailure(t *testing.T) {
	a := agentOpencode(t)
	body := `{"stream":"W: Temporary failure resolving 'deb.debian.org'\n"}` + "\n" +
		`{"errorDetail":{"message":"The command '/bin/sh -c apt-get update' returned a non-zero code: 100"}}`
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(body))}, nil
		},
	})
	err := buildDockerImage(
		context.Background(), docker.Get(), a,
		testBuildRequest([]byte("FROM debian:trixie-slim\n"), "v", "base", "id", imageIdentity{}),
		"tag", "label", false, &termiotest.Mock{},
	)
	if err == nil {
		t.Fatal("expected buildDockerImage to return an error when the build fails")
	}
	for _, want := range []string{"Temporary failure resolving 'deb.debian.org'", "image-build-fails"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to contain %q", err, want)
		}
	}
}

// TestBuildFailureErrorClassifiesResolverFailures pins that the resolver
// wordings a base-image pull, npm, or glibc emit are classified as network
// failures, and that the hint does not claim the failure downloaded packages.
func TestBuildFailureErrorClassifiesResolverFailures(t *testing.T) {
	for _, message := range []string{
		"npm ERR! network getaddrinfo EAI_AGAIN registry.npmjs.org",
		"dial tcp: lookup registry-1.docker.io: Temporary failure in name resolution",
		"npm ERR! network getaddrinfo ENOTFOUND registry.npmjs.org",
	} {
		err := buildFailureError(errors.New(message), "")
		if !strings.Contains(err.Error(), "image-build-fails") {
			t.Errorf("error for %q = %v, want the network hint", message, err)
		}
	}
	err := buildFailureError(errors.New("npm ERR! network getaddrinfo EAI_AGAIN registry.npmjs.org"), "")
	if !strings.Contains(err.Error(), "could not reach the network") {
		t.Errorf("error = %v, want the network hint worded for any download, not only packages", err)
	}
}

// TestBuildFailureErrorIgnoresANonNetworkResolveError pins that a bundler's
// module-resolution error is not misreported as a network failure.
func TestBuildFailureErrorIgnoresANonNetworkResolveError(t *testing.T) {
	err := buildFailureError(
		errors.New(`error during build: RollupError: Could not resolve "./module" from "src/main.js"`), "",
	)
	if strings.Contains(err.Error(), "image-build-fails") {
		t.Errorf("error = %v, must not carry the network hint for a module-resolution error", err)
	}
}

// TestBuildOutputTailSplitsMultiLineChunks pins that a chunk carrying several
// lines records each of them, so the cap counts lines rather than chunks.
func TestBuildOutputTailSplitsMultiLineChunks(t *testing.T) {
	var tail buildOutputTail
	tail.add("first\nsecond\n")
	tail.add("third\n\nfourth")
	if got, want := tail.String(), "first\nsecond\nthird\nfourth"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}

// writeCertificatePEM writes one or more CERTIFICATE blocks to a file and
// returns its path. The DER payload is arbitrary: the assembly validates the PEM
// block type and identity, not the X.509 content.
func writeCertificatePEM(t *testing.T, dir, name string, labels ...string) string {
	t.Helper()
	var buf bytes.Buffer
	for _, label := range labels {
		if err := pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: testCertificateDER(t, label)}); err != nil {
			t.Fatalf("encode certificate %q: %v", label, err)
		}
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// testCertificateDER returns a deterministic self-signed certificate for label,
// so the same label in a configured and a discovered source deduplicates by DER.
func testCertificateDER(t *testing.T, label string) []byte {
	t.Helper()
	seed := sha256.Sum256([]byte(label))
	key := ed25519.NewKeyFromSeed(seed[:])
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: label},
		NotBefore:    time.Unix(0, 0),
		NotAfter:     time.Unix(1<<31, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatalf("create certificate %q: %v", label, err)
	}
	return der
}

// certificatePayloads returns each certificate's subject CN in the assembled
// bundle, in order.
func certificatePayloads(t *testing.T, bundle string) []string {
	t.Helper()
	var payloads []string
	data := []byte(bundle)
	for {
		block, rest := pem.Decode(data)
		if block == nil {
			return payloads
		}
		data = rest
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatalf("parse assembled certificate: %v", err)
		}
		payloads = append(payloads, cert.Subject.CommonName)
	}
}

// stubBuildCASources replaces discovery for one test and restores the previous
// override.
func stubBuildCASources(t *testing.T, paths []string) {
	t.Helper()
	previous := buildCASourcePathsOverride
	t.Cleanup(func() { buildCASourcePathsOverride = previous })
	buildCASourcePathsOverride = func() []string { return paths }
}

// TestProductionBuildCASourcePaths pins the launcher's discovery default and the
// resolver wiring. The bundle may get broader only by editing this function, so
// adding or dropping a runtime source is a visible change.
func TestProductionBuildCASourcePaths(t *testing.T) {
	want := []string{"/.msb/tls/host-cas.pem", "/.msb/tls/ca.pem"}
	if got := productionBuildCASourcePaths(); !reflect.DeepEqual(got, want) {
		t.Errorf("productionBuildCASourcePaths() = %v, want %v", got, want)
	}

	previous := buildCASourcePathsOverride
	t.Cleanup(func() { buildCASourcePathsOverride = previous })
	buildCASourcePathsOverride = nil
	if got := buildCASourcePaths(); !reflect.DeepEqual(got, want) {
		t.Errorf("buildCASourcePaths() = %v, want the production set %v", got, want)
	}
}

// TestAssembleBuildCACertificatesUnionsConfiguredAndDiscovered pins the bundle's
// order: the configured files first, then the runtime sources. It also proves a
// missing discovered path is skipped.
func TestAssembleBuildCACertificatesUnionsConfiguredAndDiscovered(t *testing.T) {
	dir := t.TempDir()
	configured := writeCertificatePEM(t, dir, "configured.pem", "configured")
	discovered := writeCertificatePEM(t, dir, "discovered.pem", "discovered")

	bundle, err := assembleBuildCACertificates(
		[]string{configured},
		t.TempDir(),
		[]string{filepath.Join(dir, "missing.pem"), discovered},
	)
	if err != nil {
		t.Fatalf("assembleBuildCACertificates: %v", err)
	}
	want := []string{"configured", "discovered"}
	if got := certificatePayloads(t, bundle); !reflect.DeepEqual(got, want) {
		t.Errorf("bundle payloads = %v, want %v", got, want)
	}
}

// TestAssembleBuildCACertificatesIgnoresAmbientNodeExtraCACerts pins that
// discovery trusts only the files the active runtime publishes. An inherited
// NODE_EXTRA_CA_CERTS is a Node-only pointer, not an operator decision to widen
// every installer's trust, so it must not add a certificate on its own; the
// explicit build-ca-certificates list is the route for any other CA.
func TestAssembleBuildCACertificatesIgnoresAmbientNodeExtraCACerts(t *testing.T) {
	dir := t.TempDir()
	environment := writeCertificatePEM(t, dir, "environment.pem", "environment")
	t.Setenv(nodeExtraCACertsEnv, environment)

	bundle, err := assembleBuildCACertificates(nil, "", nil)
	if err != nil {
		t.Fatalf("assembleBuildCACertificates: %v", err)
	}
	if bundle != "" {
		t.Errorf("bundle = %q, want empty so an inherited Node pointer adds no trust", bundle)
	}
}

// TestAssembleBuildCACertificatesDeduplicates pins that the same certificate in
// a configured file and a discovered source is encoded once.
func TestAssembleBuildCACertificatesDeduplicates(t *testing.T) {
	dir := t.TempDir()
	configured := writeCertificatePEM(t, dir, "configured.pem", "same", "unique")
	discovered := writeCertificatePEM(t, dir, "discovered.pem", "same")
	t.Setenv(nodeExtraCACertsEnv, "")

	bundle, err := assembleBuildCACertificates([]string{configured}, t.TempDir(), []string{discovered})
	if err != nil {
		t.Fatalf("assembleBuildCACertificates: %v", err)
	}
	if got, want := certificatePayloads(t, bundle), []string{"same", "unique"}; !reflect.DeepEqual(got, want) {
		t.Errorf("bundle payloads = %v, want %v", got, want)
	}
}

// TestAssembleBuildCACertificatesRejectsConfiguredPathInsideBindRoot pins the
// operator-controlled-source rule: a configured CA must resolve outside the bind
// root, including through a symlink, a parent traversal, or a trailing separator.
// A symlink inside the bind root is rejected even when it targets a file outside
// it, and a symlink outside it that targets a file inside is rejected too. A
// missing file keeps today's read error so a typo is reported the same way.
//
// The containment check compares os.SameFile inodes rather than path strings, so
// a case-insensitive filesystem (APFS) cannot bypass it by naming the root with
// different case. No Linux test can reproduce that case difference; the inode
// comparison is the portable mechanism, and the APFS behaviour is reviewed rather
// than exercised here.
func TestAssembleBuildCACertificatesRejectsConfiguredPathInsideBindRoot(t *testing.T) {
	projectRoot := t.TempDir()
	outsideRoot := t.TempDir()
	insideCertificate := writeCertificatePEM(t, projectRoot, "inside.pem", "inside")
	outsideCertificate := writeCertificatePEM(t, outsideRoot, "outside.pem", "outside")
	symlinkIntoProject := filepath.Join(outsideRoot, "linked.pem")
	if err := os.Symlink(insideCertificate, symlinkIntoProject); err != nil {
		t.Fatalf("symlink %s: %v", symlinkIntoProject, err)
	}
	symlinkOutOfProject := filepath.Join(projectRoot, "linked-out.pem")
	if err := os.Symlink(outsideCertificate, symlinkOutOfProject); err != nil {
		t.Fatalf("symlink %s: %v", symlinkOutOfProject, err)
	}
	symlinkedAncestor := filepath.Join(outsideRoot, "ancestor")
	if err := os.Symlink(projectRoot, symlinkedAncestor); err != nil {
		t.Fatalf("symlink %s: %v", symlinkedAncestor, err)
	}
	symlinkedRoot := filepath.Join(outsideRoot, "root-link")
	if err := os.Symlink(projectRoot, symlinkedRoot); err != nil {
		t.Fatalf("symlink %s: %v", symlinkedRoot, err)
	}
	subdirectory := filepath.Join(projectRoot, "sub")
	if err := os.Mkdir(subdirectory, 0o755); err != nil {
		t.Fatalf("create %s: %v", subdirectory, err)
	}
	missing := filepath.Join(outsideRoot, "missing.pem")
	separator := string(os.PathSeparator)

	tests := []struct {
		name    string
		root    string
		path    string
		wantSub string
	}{
		{name: "outside root accepted", path: outsideCertificate},
		{name: "outside root with trailing separator accepted", path: outsideCertificate + separator},
		{name: "inside root rejected", path: insideCertificate, wantSub: insideBindRootMessage},
		{
			name:    "inside root with trailing separator rejected",
			path:    insideCertificate + separator,
			wantSub: insideBindRootMessage,
		},
		{name: "root itself rejected", path: projectRoot, wantSub: insideBindRootMessage},
		{
			name:    "parent traversal into root rejected",
			path:    subdirectory + separator + "..",
			wantSub: insideBindRootMessage,
		},
		{name: "symlink into root rejected", path: symlinkIntoProject, wantSub: insideBindRootMessage},
		{
			name:    "symlink inside root pointing out of it rejected",
			path:    symlinkOutOfProject,
			wantSub: insideBindRootMessage,
		},
		{
			name:    "symlinked ancestor of the path rejected",
			path:    filepath.Join(symlinkedAncestor, "inside.pem"),
			wantSub: insideBindRootMessage,
		},
		{
			name:    "symlinked root rejected",
			root:    symlinkedRoot,
			path:    insideCertificate,
			wantSub: insideBindRootMessage,
		},
		{name: "missing file errors as before", path: missing, wantSub: readBuildCAMessage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := tt.root
			if root == "" {
				root = projectRoot
			}
			_, err := assembleBuildCACertificates([]string{tt.path}, root, nil)
			if tt.wantSub == "" {
				if err != nil {
					t.Fatalf("assembleBuildCACertificates: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("assembleBuildCACertificates(%s) = nil error, want %q", tt.path, tt.wantSub)
			}
			if !strings.Contains(err.Error(), tt.wantSub) || !strings.Contains(err.Error(), tt.path) {
				t.Errorf("error = %v, want it to name %s and contain %q", err, tt.path, tt.wantSub)
			}
			if tt.wantSub == readBuildCAMessage && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("error = %v, want it to wrap os.ErrNotExist", err)
			}
		})
	}
}

// Error-message fragments the CA tests assert on.
const (
	insideBindRootMessage = "inside the /workspace bind root"
	readBuildCAMessage    = "read build CA certificate"
)

// TestReadBuildCACertificateReadsTheResolvedTarget pins that the bytes come from
// the path the containment check resolved, not from the configured spelling, so
// a symlink cannot be repointed between the check and the read to supply a
// different file.
func TestReadBuildCACertificateReadsTheResolvedTarget(t *testing.T) {
	projectRoot := t.TempDir()
	outsideRoot := t.TempDir()
	outsideCertificate := writeCertificatePEM(t, outsideRoot, "outside.pem", "outside")
	link := filepath.Join(outsideRoot, "linked.pem")
	if err := os.Symlink(outsideCertificate, link); err != nil {
		t.Fatalf("symlink %s: %v", link, err)
	}

	data, err := readBuildCACertificate(projectRoot, link)
	if err != nil {
		t.Fatalf("readBuildCACertificate: %v", err)
	}
	want, err := os.ReadFile(outsideCertificate)
	if err != nil {
		t.Fatalf("read %s: %v", outsideCertificate, err)
	}
	if !bytes.Equal(data, want) {
		t.Errorf("bytes = %q, want the resolved target %q", data, want)
	}
}

// TestAssembleBuildCACertificatesRejectsRelativePathInsideBindRoot pins that a
// relative configured path, resolved against the process working directory like
// any other config path, is still recognised as inside the checkout.
func TestAssembleBuildCACertificatesRejectsRelativePathInsideBindRoot(t *testing.T) {
	projectRoot := t.TempDir()
	writeCertificatePEM(t, projectRoot, "corp.pem", "inside")
	t.Chdir(projectRoot)

	_, err := assembleBuildCACertificates([]string{"corp.pem"}, projectRoot, nil)
	if err == nil || !strings.Contains(err.Error(), insideBindRootMessage) {
		t.Errorf("error = %v, want the inside-checkout rejection", err)
	}
}

// TestAssembleBuildCACertificatesRelativePathsFromASubdirectory pins both
// directions of the relative-path rule when the launcher runs in a
// subdirectory: a relative entry inside the bind root is rejected, and one that
// climbs out of it is accepted. Resolving only the cleaned spelling would stop
// the ancestor walk at "." and accept the first, and would refuse the second.
func TestAssembleBuildCACertificatesRelativePathsFromASubdirectory(t *testing.T) {
	bindRoot := t.TempDir()
	subdirectory := filepath.Join(bindRoot, "sub")
	if err := os.Mkdir(subdirectory, 0o755); err != nil {
		t.Fatalf("create %s: %v", subdirectory, err)
	}
	writeCertificatePEM(t, subdirectory, "inside.pem", "inside")
	outsideRoot := t.TempDir()
	writeCertificatePEM(t, outsideRoot, "outside.pem", "outside")

	outsidePrefix, err := filepath.Rel(subdirectory, outsideRoot)
	if err != nil {
		t.Fatalf("rel: %v", err)
	}
	outsideRelative := filepath.Join(outsidePrefix, "outside.pem")
	t.Chdir(subdirectory)

	tests := []struct {
		name    string
		path    string
		wantSub string
		wantPEM bool
	}{
		{name: "relative inside entry rejected", path: "inside.pem", wantSub: insideBindRootMessage},
		{name: "relative outside entry accepted", path: outsideRelative, wantPEM: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bundle, err := assembleBuildCACertificates([]string{tt.path}, bindRoot, nil)
			if tt.wantSub != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantSub) {
					t.Fatalf("error = %v, want it to contain %q", err, tt.wantSub)
				}
				return
			}
			if err != nil {
				t.Fatalf("assembleBuildCACertificates: %v", err)
			}
			if !tt.wantPEM || !strings.Contains(bundle, "-----BEGIN CERTIFICATE-----") {
				t.Errorf("bundle = %q, want the outside certificate", bundle)
			}
		})
	}
}

// TestPathWithinRootRejectsRelativeInput pins that the ancestor walk refuses a
// relative path instead of stopping at "." and reporting it outside the root.
func TestPathWithinRootRejectsRelativeInput(t *testing.T) {
	root := t.TempDir()
	inside, err := pathWithinRoot(root, "corp.pem")
	if err == nil || !strings.Contains(err.Error(), "is not absolute") {
		t.Fatalf("pathWithinRoot error = %v, want the not-absolute rejection", err)
	}
	if inside {
		t.Error("pathWithinRoot reported a relative path inside the root")
	}
}

// TestReadBuildCACertificateDoesNotReadAnUnresolvablePath pins that a path that
// cannot be resolved fails without a second read of the unchecked spelling,
// which could race a symlink created between the two calls.
func TestReadBuildCACertificateDoesNotReadAnUnresolvablePath(t *testing.T) {
	bindRoot := t.TempDir()
	missing := filepath.Join(bindRoot, "missing.pem")

	_, err := readBuildCACertificate(bindRoot, missing)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error = %v, want it to wrap os.ErrNotExist", err)
	}
	if !strings.HasPrefix(err.Error(), readBuildCAMessage) {
		t.Errorf("error = %v, want the read-error prefix %q", err, readBuildCAMessage)
	}
}

// TestAssembleBuildCACertificatesFailsOnUnreadableConfiguredFile pins that an
// explicit CA the user named must be readable; a typo must not silently produce
// an untrusted image. errors.Is on the wrapped error kills the mutant that
// ignores the read error and reports "no certificate" instead.
func TestAssembleBuildCACertificatesFailsOnUnreadableConfiguredFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.pem")
	_, err := assembleBuildCACertificates([]string{path}, t.TempDir(), nil)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error = %v, want it to wrap os.ErrNotExist", err)
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error = %v, want it to name %s", err, path)
	}
}

// TestAssembleBuildCACertificatesFailsOnConfiguredDirectory pins that an
// explicit CA path that is a directory is rejected, naming the path, rather than
// read as an empty/odd file.
func TestAssembleBuildCACertificatesFailsOnConfiguredDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca-directory")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}

	_, err := assembleBuildCACertificates([]string{dir}, t.TempDir(), nil)
	if err == nil || !strings.Contains(err.Error(), dir) {
		t.Errorf("error = %v, want a read error naming the directory %s", err, dir)
	}
}

// TestAssembleBuildCACertificatesRejectsAnEmptyEntry pins that a trailing comma
// in AGENTS_SANDBOX_BUILD_CA_CERTIFICATES (or an empty list item) is named as
// such, instead of resolving the empty path to the working directory and
// failing with a confusing read error.
func TestAssembleBuildCACertificatesRejectsAnEmptyEntry(t *testing.T) {
	_, err := assembleBuildCACertificates([]string{""}, t.TempDir(), nil)
	if err == nil {
		t.Fatal("assembleBuildCACertificates accepted an empty entry")
	}
	for _, want := range []string{"entry is empty", "build-ca-certificates", "AGENTS_SANDBOX_BUILD_CA_CERTIFICATES"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to contain %q", err, want)
		}
	}
}

// TestAssembleBuildCACertificatesRequiresAProjectRootForConfiguredFiles pins the
// guard for a direct call with configured entries but no bind root.
func TestAssembleBuildCACertificatesRequiresAProjectRootForConfiguredFiles(t *testing.T) {
	_, err := assembleBuildCACertificates([]string{"corp.pem"}, "", nil)
	if err == nil || !strings.Contains(err.Error(), "project root is unknown") {
		t.Fatalf("error = %v, want the missing-project-root error", err)
	}
}

// TestAssembleBuildCACertificatesFailsOnUnresolvableProjectRoot pins that a bind
// root that cannot be resolved fails before any configured entry is read.
func TestAssembleBuildCACertificatesFailsOnUnresolvableProjectRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing")
	_, err := assembleBuildCACertificates([]string{"corp.pem"}, root, nil)
	if err == nil || !strings.Contains(err.Error(), "resolve project root") {
		t.Fatalf("error = %v, want the resolve-project-root error", err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("error = %v, want it to preserve the stat failure", err)
	}
}

// TestReadBuildCACertificateReportsAWorkingDirectoryFailure pins that a
// relative entry whose absolute form cannot be computed reports the Getwd
// failure, not a later read of a wrong spelling.
func TestReadBuildCACertificateReportsAWorkingDirectoryFailure(t *testing.T) {
	getwdErr := errors.New("getwd boom")
	previous := workingDirectory
	t.Cleanup(func() { workingDirectory = previous })
	workingDirectory = func() (string, error) { return "", getwdErr }

	_, err := readBuildCACertificate(t.TempDir(), "corp.pem")
	if !errors.Is(err, getwdErr) || !strings.HasPrefix(err.Error(), readBuildCAMessage) {
		t.Fatalf("error = %v, want the wrapped Getwd failure with the read prefix", err)
	}
}

// TestReadBuildCACertificateReportsAnOpenFailure pins that an open failure is
// returned before the descriptor is classified.
func TestReadBuildCACertificateReportsAnOpenFailure(t *testing.T) {
	openErr := errors.New("open boom")
	previous := openBuildCAFile
	t.Cleanup(func() { openBuildCAFile = previous })
	openBuildCAFile = func(string, int, os.FileMode) (*os.File, error) { return nil, openErr }

	caPath := writeCertificatePEM(t, t.TempDir(), "ca.pem", "outside")
	_, err := readBuildCACertificate(t.TempDir(), caPath)
	if !errors.Is(err, openErr) || !strings.HasPrefix(err.Error(), readBuildCAMessage) {
		t.Fatalf("error = %v, want the wrapped open failure with the read prefix", err)
	}
}

// TestReadBuildCACertificateReportsAStatFailure pins that a descriptor stat
// failure is returned instead of being read as an unclassifiable file.
func TestReadBuildCACertificateReportsAStatFailure(t *testing.T) {
	statErr := errors.New("fstat boom")
	previous := statBuildCAFile
	t.Cleanup(func() { statBuildCAFile = previous })
	statBuildCAFile = func(*os.File) (os.FileInfo, error) { return nil, statErr }

	caPath := writeCertificatePEM(t, t.TempDir(), "ca.pem", "outside")
	_, err := readBuildCACertificate(t.TempDir(), caPath)
	if !errors.Is(err, statErr) || !strings.HasPrefix(err.Error(), readBuildCAMessage) {
		t.Fatalf("error = %v, want the wrapped stat failure with the read prefix", err)
	}
}

// TestTrimTrailingSeparators pins the loop's root guard and multi-separator
// handling.
func TestTrimTrailingSeparators(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{path: "", want: ""},
		{path: "/", want: "/"},
		{path: "//", want: "/"},
		{path: "///", want: "/"},
		{path: "a/", want: "a"},
		{path: "a//", want: "a"},
		{path: "/a/", want: "/a"},
		{path: "/a//", want: "/a"},
		{path: "a", want: "a"},
	}
	for _, tt := range tests {
		if got := trimTrailingSeparators(tt.path); got != tt.want {
			t.Errorf("trimTrailingSeparators(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}

// TestAppendCACertificateBlocksSkipsNonCertificateBlocks pins that a PEM block
// with a certificate's DER but another type is not installed.
func TestAppendCACertificateBlocksSkipsNonCertificateBlocks(t *testing.T) {
	data := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: testCertificateDER(t, "typed")})
	blocks, found := appendCACertificateBlocks(nil, data, map[string]struct{}{})
	if found || len(blocks) != 0 {
		t.Fatalf("blocks = %d, found = %v, want the non-CERTIFICATE block skipped", len(blocks), found)
	}
}

// TestAssembleBuildCACertificatesFailsWhenTheWorkingDirectoryIsGone pins that a
// relative configured path whose absolute form cannot be computed fails as a
// read error instead of reading an unresolved spelling.
func TestAssembleBuildCACertificatesFailsWhenTheWorkingDirectoryIsGone(t *testing.T) {
	projectRoot := t.TempDir()
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Remove(dir); err != nil {
		t.Skipf("cannot remove cwd: %v", err)
	}

	_, err := assembleBuildCACertificates([]string{"corp.pem"}, projectRoot, nil)
	if err == nil || !strings.Contains(err.Error(), readBuildCAMessage) {
		t.Fatalf("error = %v, want the read error from the failed absolute path", err)
	}
}

// TestPathWithinRootReportsStatFailures pins the stat-error branches of the
// containment walk through the statPath seam, without depending on a filesystem
// race.
func TestPathWithinRootReportsStatFailures(t *testing.T) {
	root := t.TempDir()
	candidate := filepath.Join(root, "ca.pem")
	statErr := errors.New("stat boom")

	t.Run("project root", func(t *testing.T) {
		previous := statPath
		t.Cleanup(func() { statPath = previous })
		statPath = func(name string) (os.FileInfo, error) {
			if name == root {
				return nil, statErr
			}
			return os.Stat(name)
		}

		inside, err := pathWithinRoot(root, candidate)
		if !errors.Is(err, statErr) || !strings.Contains(err.Error(), "stat project root") {
			t.Fatalf("error = %v, want the root stat failure", err)
		}
		if inside {
			t.Error("pathWithinRoot reported the root inside despite the stat failure")
		}
	})

	t.Run("candidate", func(t *testing.T) {
		previous := statPath
		t.Cleanup(func() { statPath = previous })
		statPath = func(name string) (os.FileInfo, error) {
			if name == candidate {
				return nil, statErr
			}
			return os.Stat(name)
		}

		inside, err := pathWithinRoot(root, candidate)
		if !errors.Is(err, statErr) || !strings.Contains(err.Error(), "stat "+candidate) {
			t.Fatalf("error = %v, want the candidate stat failure", err)
		}
		if inside {
			t.Error("pathWithinRoot reported the candidate inside despite the stat failure")
		}
	})
}

// TestReadBuildCACertificateReportsAContainmentCheckError pins that a stat
// failure during the containment walk is reported by the reader, not ignored.
func TestReadBuildCACertificateReportsAContainmentCheckError(t *testing.T) {
	projectRoot := t.TempDir()
	caPath := writeCertificatePEM(t, t.TempDir(), "ca.pem", "outside")
	realPath, err := filepath.EvalSymlinks(caPath)
	if err != nil {
		t.Fatalf("resolve %s: %v", caPath, err)
	}
	statErr := errors.New("stat boom")
	previous := statPath
	t.Cleanup(func() { statPath = previous })
	statPath = func(name string) (os.FileInfo, error) {
		if name == realPath {
			return nil, statErr
		}
		return os.Stat(name)
	}

	_, err = readBuildCACertificate(projectRoot, caPath)
	if !errors.Is(err, statErr) || !strings.Contains(err.Error(), "check build CA certificate") {
		t.Fatalf("error = %v, want the containment check error", err)
	}
}

// TestAssembleBuildCACertificatesResolvesParentTraversalAfterSymlinks pins
// that a ".." after a symlinked directory is applied to the link target, not to
// the lexical spelling: cleaning before EvalSymlinks would resolve the wrong
// file (or a missing one).
func TestAssembleBuildCACertificatesResolvesParentTraversalAfterSymlinks(t *testing.T) {
	base := t.TempDir()
	deep := filepath.Join(base, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatalf("create %s: %v", deep, err)
	}
	writeCertificatePEM(t, filepath.Join(base, "a"), "corp.pem", "resolved")
	live := filepath.Join(base, "live")
	if err := os.Symlink(deep, live); err != nil {
		t.Fatalf("symlink %s: %v", live, err)
	}
	configured := live + string(filepath.Separator) + ".." + string(filepath.Separator) + "corp.pem"

	bundle, err := assembleBuildCACertificates([]string{configured}, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("assembleBuildCACertificates: %v", err)
	}
	if got, want := certificatePayloads(t, bundle), []string{"resolved"}; !reflect.DeepEqual(got, want) {
		t.Errorf("bundle payloads = %v, want %v", got, want)
	}
}

// TestReadBuildCACertificateRejectsAFIFO pins that a configured FIFO outside the
// bind root cannot block the build: the descriptor is opened non-blocking and
// classified before any read.
func TestReadBuildCACertificateRejectsAFIFO(t *testing.T) {
	projectRoot := t.TempDir()
	fifo := filepath.Join(t.TempDir(), "ca.pem")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("cannot create a FIFO: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := readBuildCACertificate(projectRoot, fifo)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("error = %v, want the non-regular-file rejection", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("readBuildCACertificate blocked on a FIFO")
	}
}

// TestReadBuildCACertificateRejectsASocket pins that opening a configured Unix
// socket fails instead of treating it as a readable CA file.
func TestReadBuildCACertificateRejectsASocket(t *testing.T) {
	projectRoot := t.TempDir()
	socketPath := filepath.Join(t.TempDir(), "ca.sock")
	listener, err := net.Listen("unix", socketPath) //testenv:allow creates the local socket the reader must refuse
	if err != nil {
		t.Skipf("cannot create a Unix socket: %v", err)
	}
	defer listener.Close()

	if _, err := readBuildCACertificate(projectRoot, socketPath); err == nil {
		t.Fatal("readBuildCACertificate accepted a Unix socket")
	}
}

// TestAssembleBuildCACertificatesSkipsInvalidCertificateBlocks pins that a
// CERTIFICATE PEM block whose body is not valid X.509 is not trusted, and that a
// configured file with only such blocks reports the filename.
func TestAssembleBuildCACertificatesSkipsInvalidCertificateBlocks(t *testing.T) {
	dir := t.TempDir()
	var invalidPEM bytes.Buffer
	if err := pem.Encode(
		&invalidPEM,
		&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not a certificate")},
	); err != nil {
		t.Fatalf("encode invalid certificate: %v", err)
	}
	mixed := filepath.Join(dir, "mixed.pem")
	if err := os.WriteFile(
		mixed,
		append(mustCertificatePEM(t, "valid"), invalidPEM.Bytes()...),
		0o644,
	); err != nil {
		t.Fatalf("write %s: %v", mixed, err)
	}
	invalidOnly := filepath.Join(dir, "invalid.pem")
	if err := os.WriteFile(invalidOnly, invalidPEM.Bytes(), 0o644); err != nil {
		t.Fatalf("write %s: %v", invalidOnly, err)
	}

	bundle, err := assembleBuildCACertificates([]string{mixed}, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("assembleBuildCACertificates: %v", err)
	}
	if got, want := certificatePayloads(t, bundle), []string{"valid"}; !reflect.DeepEqual(got, want) {
		t.Errorf("bundle payloads = %v, want %v", got, want)
	}

	_, err = assembleBuildCACertificates([]string{invalidOnly}, t.TempDir(), nil)
	if err == nil || !strings.Contains(err.Error(), invalidOnly) ||
		!strings.Contains(err.Error(), "contains no certificate") {
		t.Fatalf("error = %v, want a no-certificate error naming %s", err, invalidOnly)
	}
}

// mustCertificatePEM returns one real self-signed certificate encoded as PEM.
func mustCertificatePEM(t *testing.T, label string) []byte {
	t.Helper()
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: testCertificateDER(t, label)})
}

// TestAssembleBuildCACertificatesFailsOnConfiguredFileWithoutCertificate pins
// that an explicit CA file holding no certificate is an error naming the file.
func TestAssembleBuildCACertificatesFailsOnConfiguredFileWithoutCertificate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(
		path,
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")}),
		0o644,
	); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}

	_, err := assembleBuildCACertificates([]string{path}, t.TempDir(), nil)
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "contains no certificate") {
		t.Errorf("error = %v, want it to name %s and the missing certificate", err, path)
	}
}

// TestAssembleBuildCACertificatesSkipsDiscoveredFileWithoutCertificate pins that
// a discovered source holding no certificate is skipped, not treated as a
// configured file and failed.
func TestAssembleBuildCACertificatesSkipsDiscoveredFileWithoutCertificate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(
		path,
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")}),
		0o644,
	); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	t.Setenv(nodeExtraCACertsEnv, "")

	bundle, err := assembleBuildCACertificates(nil, "", []string{path})
	if err != nil {
		t.Fatalf("assembleBuildCACertificates: %v", err)
	}
	if bundle != "" {
		t.Errorf("bundle = %q, want empty for a discovered file without a certificate", bundle)
	}
}

// TestAssembleBuildCACertificatesSkipsAbsentDiscoveredSource pins that a host
// with no interception and no configuration passes no CA at all, so the build
// trusts only the image's normal roots.
func TestAssembleBuildCACertificatesSkipsAbsentDiscoveredSource(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(nodeExtraCACertsEnv, "")

	bundle, err := assembleBuildCACertificates(nil, "", []string{filepath.Join(dir, "missing.pem")})
	if err != nil {
		t.Fatalf("assembleBuildCACertificates: %v", err)
	}
	if bundle != "" {
		t.Errorf("bundle = %q, want empty when no CA is configured or discovered", bundle)
	}
}

// TestBuildContextCarriesALargeBuildCACertificate pins that the CA bundle
// travels as a build-context file rather than a build arg: a bundle larger than
// the ~128 KiB per-variable environment limit must reach the context intact. The
// tool base's COPY depends on the entry existing even when no CA is configured,
// so the empty case is pinned too.
func TestBuildContextCarriesALargeBuildCACertificate(t *testing.T) {
	bundle := strings.Repeat("-----BEGIN CERTIFICATE-----\nYWJj\n-----END CERTIFICATE-----\n", 3000)
	if len(bundle) <= 128*1024 {
		t.Fatalf("test bundle = %d bytes, want it above the 128 KiB environment limit", len(bundle))
	}

	var buildContext bytes.Buffer
	if err := writeDockerfileTar(&buildContext, []byte("FROM scratch\n"), bundle); err != nil {
		t.Fatalf("writeDockerfileTar: %v", err)
	}
	entries, modes := readTarEntries(t, &buildContext)
	if got := entries[buildCACertificatesAsset]; got != bundle {
		t.Errorf(
			"tar entry %q carries %d bytes, want the %d-byte bundle",
			buildCACertificatesAsset,
			len(got),
			len(bundle),
		)
	}
	if got := modes[buildCACertificatesAsset]; got != 0o644 {
		t.Errorf("tar entry %q mode = %o, want 644", buildCACertificatesAsset, got)
	}

	var empty bytes.Buffer
	if err := writeDockerfileTar(&empty, []byte("FROM scratch\n"), ""); err != nil {
		t.Fatalf("writeDockerfileTar with no CA: %v", err)
	}
	emptyEntries, _ := readTarEntries(t, &empty)
	if got, ok := emptyEntries[buildCACertificatesAsset]; !ok || got != "" {
		t.Errorf(
			"entry %q = %q (present %t), want an empty file so the COPY resolves",
			buildCACertificatesAsset,
			got,
			ok,
		)
	}
}

// TestBuildContextCarriesALargeBuildCACertificateForBuildKit pins the same
// large-bundle delivery on the BuildKit filesync path.
func TestBuildContextCarriesALargeBuildCACertificateForBuildKit(t *testing.T) {
	bundle := strings.Repeat("-----BEGIN CERTIFICATE-----\nYWJj\n-----END CERTIFICATE-----\n", 3000)
	if len(bundle) <= 128*1024 {
		t.Fatalf("test bundle = %d bytes, want it above the 128 KiB environment limit", len(bundle))
	}

	dir := t.TempDir()
	if err := writeBuildKitContext(dir, []byte("FROM scratch\n"), bundle); err != nil {
		t.Fatalf("writeBuildKitContext: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, buildCACertificatesAsset))
	if err != nil {
		t.Fatalf("read %s: %v", buildCACertificatesAsset, err)
	}
	if string(got) != bundle {
		t.Errorf("%s carries %d bytes, want the %d-byte bundle", buildCACertificatesAsset, len(got), len(bundle))
	}
}

func TestDiscoversBuildCAOnlyWithACertificateAtADiscoveredSource(t *testing.T) {
	directory := t.TempDir()
	empty := filepath.Join(directory, "empty.pem")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	certificate := writeCertificatePEM(t, directory, "ca.pem", "discovered")

	stubBuildCASources(t, []string{filepath.Join(directory, "absent.pem"), empty})
	if DiscoversBuildCA() {
		t.Error("DiscoversBuildCA() = true without a certificate at any source")
	}

	stubBuildCASources(t, []string{certificate})
	if !DiscoversBuildCA() {
		t.Error("DiscoversBuildCA() = false with a certificate at a source")
	}
}
