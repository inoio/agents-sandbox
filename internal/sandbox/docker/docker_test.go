package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
)

// TestRealClientDialHijackConstructionFailure pins the shared-client construction
// failure branch the DialHijack method guards on, via the ensureMobyClient seam.
func TestRealClientDialHijackConstructionFailure(t *testing.T) {
	wantErr := errors.New("no docker")
	orig := ensureMobyClient
	ensureMobyClient = func() error { return wantErr }
	t.Cleanup(func() { ensureMobyClient = orig })

	_, err := (realDockerClient{}).DialHijack(context.Background(), "/grpc", "h2c", nil)
	if !errors.Is(err, wantErr) {
		t.Fatalf("DialHijack error = %v, want %v", err, wantErr)
	}
}

// TestRealClientImageListClientError pins the shared-client construction failure
// branch every real-client method guards on: when the moby client cannot be
// created, ImageList surfaces the error instead of dereferencing a nil client.
// The ensureMobyClient seam lets the branch be reached without a daemon.
func TestRealClientImageListClientError(t *testing.T) {
	wantErr := errors.New("no docker")
	orig := ensureMobyClient
	ensureMobyClient = func() error { return wantErr }
	t.Cleanup(func() { ensureMobyClient = orig })

	_, err := (realDockerClient{}).ImageList(context.Background(), client.ImageListOptions{})
	if !errors.Is(err, wantErr) {
		t.Fatalf("ImageList error = %v, want %v", err, wantErr)
	}
}

// TestRealClientImageListSuccess pins the delegation line: with a usable client,
// ImageList returns the daemon's response. A stub HTTP server stands in for the
// daemon so the success path is covered without a real Docker install.
func TestRealClientImageListSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(server.Close)

	mobyClientForTest, err := client.New(client.WithHost(server.URL))
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	origEnsure := ensureMobyClient
	origClient := mobyClient
	ensureMobyClient = func() error {
		mobyClient = mobyClientForTest
		return nil
	}
	t.Cleanup(func() {
		ensureMobyClient = origEnsure
		mobyClient = origClient
	})

	result, err := (realDockerClient{}).ImageList(context.Background(), client.ImageListOptions{})
	if err != nil {
		t.Fatalf("ImageList: %v", err)
	}
	if len(result.Items) != 0 {
		t.Errorf("ImageList items = %v, want none", result.Items)
	}
}

// TestRealClientImageRemoveSuccess pins the deletion delegation: the image id
// reaches the daemon as the request path, PruneChildren is forwarded as the
// absence of noprune, and the daemon's delete records come back in the result.
func TestRealClientImageRemoveSuccess(t *testing.T) {
	recorded := &http.Request{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*recorded = *r.Clone(r.Context())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"Untagged":"example/project:latest"},{"Deleted":"sha256:removeme"}]`))
	}))
	t.Cleanup(server.Close)

	mobyClientForTest, err := client.New(client.WithHost(server.URL))
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	origEnsure := ensureMobyClient
	origClient := mobyClient
	ensureMobyClient = func() error {
		mobyClient = mobyClientForTest
		return nil
	}
	t.Cleanup(func() {
		ensureMobyClient = origEnsure
		mobyClient = origClient
	})

	result, err := (realDockerClient{}).ImageRemove(
		context.Background(), "sha256:removeme", client.ImageRemoveOptions{PruneChildren: true},
	)
	if err != nil {
		t.Fatalf("ImageRemove: %v", err)
	}
	if recorded.Method != http.MethodDelete || recorded.URL.Path != "/v1.57/images/sha256:removeme" {
		t.Errorf("request = %s %s, want DELETE /v1.57/images/sha256:removeme", recorded.Method, recorded.URL.Path)
	}
	if _, noprune := recorded.URL.Query()["noprune"]; noprune {
		t.Errorf("query = %v, want no noprune with PruneChildren", recorded.URL.Query())
	}
	if len(result.Items) != 2 {
		t.Fatalf("ImageRemove items = %v, want the daemon's two delete records", result.Items)
	}
	if result.Items[0].Untagged != "example/project:latest" || result.Items[1].Deleted != "sha256:removeme" {
		t.Errorf("ImageRemove items = %+v, want the untag and delete records", result.Items)
	}
}

// TestRealClientImageRemoveDaemonErrorIsPropagated pins that a daemon refusal
// surfaces as the call's error instead of an empty success.
func TestRealClientImageRemoveDaemonErrorIsPropagated(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"message":"conflict: unable to delete sha256:removeme"}`))
	}))
	t.Cleanup(server.Close)

	mobyClientForTest, err := client.New(client.WithHost(server.URL))
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	origEnsure := ensureMobyClient
	origClient := mobyClient
	ensureMobyClient = func() error {
		mobyClient = mobyClientForTest
		return nil
	}
	t.Cleanup(func() {
		ensureMobyClient = origEnsure
		mobyClient = origClient
	})

	result, err := (realDockerClient{}).ImageRemove(
		context.Background(), "sha256:removeme", client.ImageRemoveOptions{},
	)
	if err == nil || !strings.Contains(err.Error(), "conflict: unable to delete") {
		t.Fatalf("ImageRemove error = %v, want the daemon's conflict", err)
	}
	if len(result.Items) != 0 {
		t.Errorf("ImageRemove items = %v, want none on error", result.Items)
	}
}

// TestRealClientImageRemoveConstructionFailure pins the shared-client
// construction failure branch ImageRemove guards on.
func TestRealClientImageRemoveConstructionFailure(t *testing.T) {
	wantErr := errors.New("no docker")
	orig := ensureMobyClient
	ensureMobyClient = func() error { return wantErr }
	t.Cleanup(func() { ensureMobyClient = orig })

	_, err := (realDockerClient{}).ImageRemove(context.Background(), "sha256:removeme", client.ImageRemoveOptions{})
	if !errors.Is(err, wantErr) {
		t.Fatalf("ImageRemove error = %v, want %v", err, wantErr)
	}
}

// TestRealClientDialHijackSuccess pins the delegation line: with a usable
// client, DialHijack returns the negotiated connection. A stub HTTP server
// upgrades the connection in place of a real daemon.
func TestRealClientDialHijackSuccess(t *testing.T) {
	var serverConn net.Conn
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		conn, buf, err := hijacker.Hijack()
		if err != nil {
			return
		}
		serverConn = conn
		_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: h2c\r\nConnection: Upgrade\r\n\r\n")
		_ = buf.Flush()
	}))
	t.Cleanup(func() {
		if serverConn != nil {
			_ = serverConn.Close()
		}
		server.Close()
	})

	mobyClientForTest, err := client.New(client.WithHost("tcp://" + strings.TrimPrefix(server.URL, "http://")))
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	origEnsure := ensureMobyClient
	origClient := mobyClient
	ensureMobyClient = func() error {
		mobyClient = mobyClientForTest
		return nil
	}
	t.Cleanup(func() {
		ensureMobyClient = origEnsure
		mobyClient = origClient
	})

	conn, err := (realDockerClient{}).DialHijack(context.Background(), "/grpc", "h2c", nil)
	if err != nil {
		t.Fatalf("DialHijack: %v", err)
	}
	_ = conn.Close()
}

// useStubDaemon points the shared moby client at a stub HTTP daemon that
// records each request and answers with an empty JSON stream.
func useStubDaemon(t *testing.T) *http.Request {
	t.Helper()
	recorded := &http.Request{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*recorded = *r.Clone(r.Context())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(server.Close)

	mobyClientForTest, err := client.New(client.WithHost(server.URL))
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	origEnsure := ensureMobyClient
	origClient := mobyClient
	ensureMobyClient = func() error {
		mobyClient = mobyClientForTest
		return nil
	}
	t.Cleanup(func() {
		ensureMobyClient = origEnsure
		mobyClient = origClient
	})
	return recorded
}

// TestRealClientImagePullSendsRegistryCredentials pins that a pull carries the
// docker CLI credentials for the image's registry, so a private base image
// pulls without a prior manual docker pull.
func TestRealClientImagePullSendsRegistryCredentials(t *testing.T) {
	useDockerConfig(t, `{"auths":{"registry.example.com":{"auth":"`+basicAuth("user", "secret")+`"}}}`)
	recorded := useStubDaemon(t)

	pull, err := (realDockerClient{}).ImagePull(
		context.Background(), "registry.example.com/team/base:1.0", client.ImagePullOptions{},
	)
	if err != nil {
		t.Fatalf("ImagePull: %v", err)
	}
	_ = pull.Close()

	auth := decodeRegistryAuth(t, recorded.Header.Get("X-Registry-Auth"))
	if auth.Username != "user" || auth.Password != "secret" {
		t.Errorf("X-Registry-Auth credentials = %q/%q, want user/secret", auth.Username, auth.Password)
	}
}

// TestRealClientImageBuildSendsRegistryCredentials pins that a classic build
// carries every registry's docker CLI credentials, so a FROM naming a private
// registry resolves.
func TestRealClientImageBuildSendsRegistryCredentials(t *testing.T) {
	useDockerConfig(t, `{"auths":{"registry.example.com":{"auth":"`+basicAuth("user", "secret")+`"}}}`)
	recorded := useStubDaemon(t)

	build, err := (realDockerClient{}).ImageBuild(
		context.Background(), strings.NewReader(""), client.ImageBuildOptions{},
	)
	if err != nil {
		t.Fatalf("ImageBuild: %v", err)
	}
	_ = build.Body.Close()

	data, err := base64.URLEncoding.DecodeString(recorded.Header.Get("X-Registry-Config"))
	if err != nil {
		t.Fatalf("decode X-Registry-Config: %v", err)
	}
	var auths map[string]registry.AuthConfig
	if err := json.Unmarshal(data, &auths); err != nil {
		t.Fatalf("unmarshal X-Registry-Config: %v", err)
	}
	if got := auths["registry.example.com"]; got.Username != "user" || got.Password != "secret" {
		t.Errorf("X-Registry-Config[registry.example.com] = %q/%q, want user/secret", got.Username, got.Password)
	}
}

// useMobyStubServer points the shared moby client at an httptest server running
// handler for the duration of the test.
func useMobyStubServer(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_ping" {
			w.Header().Set("Api-Version", "1.57")
			w.WriteHeader(http.StatusOK)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)

	mobyClientForTest, err := client.New(client.WithHost(server.URL))
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	origEnsure := ensureMobyClient
	origClient := mobyClient
	ensureMobyClient = func() error {
		mobyClient = mobyClientForTest
		return nil
	}
	t.Cleanup(func() {
		ensureMobyClient = origEnsure
		mobyClient = origClient
	})
}

type recordedDockerRequest struct {
	method   string
	path     string
	copyPath string
	force    string
	volumes  string
	body     string
}

func tarWithFile(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	if err := writer.WriteHeader(&tar.Header{
		Name:     name,
		Mode:     0o644,
		Size:     int64(len(content)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatalf("WriteHeader: %v", err)
	}
	if _, err := writer.Write(content); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return archive.Bytes()
}

func TestContainerRemoveTimeoutIsTenSeconds(t *testing.T) {
	if containerRemoveTimeout != 10*time.Second {
		t.Errorf("containerRemoveTimeout = %v, want 10s", containerRemoveTimeout)
	}
}

// TestRealClientReadImageFile pins the no-start container flow: create from the
// image, copy the requested path out as a tar entry, and force-remove the
// container after reading the file.
func TestRealClientReadImageFile(t *testing.T) {
	const imageRef = "agents-sandbox/example:latest"
	const filePath = "/etc/agents-sandbox/home-manifest.json"
	wantData := []byte(`{"v":1}`)

	var mu sync.Mutex
	var requests []recordedDockerRequest
	useMobyStubServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, recordedDockerRequest{
			method:   r.Method,
			path:     r.URL.Path,
			copyPath: r.URL.Query().Get("path"),
			force:    r.URL.Query().Get("force"),
			volumes:  r.URL.Query().Get("v"),
			body:     string(body),
		})
		mu.Unlock()

		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1.57/containers/create":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":"container-123","Warnings":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1.57/containers/container-123/archive":
			w.Header().Set("X-Docker-Container-Path-Stat", "e30=")
			w.Header().Set("Content-Type", "application/x-tar")
			_, _ = w.Write(tarWithFile(t, "home-manifest.json", wantData))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1.57/containers/container-123":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})

	got, err := (realDockerClient{}).ReadImageFile(context.Background(), imageRef, filePath)
	if err != nil {
		t.Fatalf("ReadImageFile: %v", err)
	}
	if !bytes.Equal(got, wantData) {
		t.Errorf("ReadImageFile = %q, want %q", got, wantData)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 3 {
		t.Fatalf("recorded %d requests (%+v), want create, copy, remove", len(requests), requests)
	}
	if requests[0].method != http.MethodPost || requests[0].path != "/v1.57/containers/create" {
		t.Errorf("first request = %s %s, want POST /v1.57/containers/create", requests[0].method, requests[0].path)
	}
	if !strings.Contains(requests[0].body, imageRef) {
		t.Errorf("create body = %s, want image %q", requests[0].body, imageRef)
	}
	if !strings.Contains(requests[0].body, `"Cmd":["/"]`) {
		t.Errorf(
			"create body = %s, want placeholder Cmd [\"/\"] so images without CMD/ENTRYPOINT can be inspected",
			requests[0].body,
		)
	}
	if requests[1].method != http.MethodGet || requests[1].copyPath != filePath {
		t.Errorf("second request = %s path %q, want GET copy of %q", requests[1].method, requests[1].copyPath, filePath)
	}
	if requests[2].method != http.MethodDelete || requests[2].force != "1" || requests[2].volumes != "1" {
		t.Errorf("third request = %s force %q volumes %q, want DELETE force=1 volumes=1",
			requests[2].method, requests[2].force, requests[2].volumes)
	}
}

// TestRealClientReadImageFileMissingPath pins that a missing file surfaces as a
// Docker not-found error and the temporary container is still removed.
func TestRealClientReadImageFileMissingPath(t *testing.T) {
	var mu sync.Mutex
	removed := false
	useMobyStubServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1.57/containers/create":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":"container-123"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1.57/containers/container-123/archive":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such file"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1.57/containers/container-123":
			mu.Lock()
			removed = true
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})

	_, err := (realDockerClient{}).ReadImageFile(
		context.Background(), "agents-sandbox/example:latest", "/missing",
	)
	if err == nil {
		t.Fatal("ReadImageFile = nil error for missing path")
	}
	if !IsNotFound(err) {
		t.Errorf("ReadImageFile error = %v, want a Docker not-found error", err)
	}
	if errors.Is(err, ErrImageNotFound) {
		t.Errorf("ReadImageFile error = %v, must not be ErrImageNotFound for a missing file", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !removed {
		t.Error("temporary container was not removed after the copy failure")
	}
}

// TestRealClientReadImageFileArchiveMissingEntry pins that an archive without
// the requested path surfaces as a Docker not-found error.
func TestRealClientReadImageFileArchiveMissingEntry(t *testing.T) {
	useMobyStubServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1.57/containers/create":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":"container-123"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1.57/containers/container-123/archive":
			w.Header().Set("X-Docker-Container-Path-Stat", "e30=")
			w.Header().Set("Content-Type", "application/x-tar")
			_, _ = w.Write(tarWithFile(t, "other.json", []byte("{}")))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1.57/containers/container-123":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})

	_, err := (realDockerClient{}).ReadImageFile(
		context.Background(), "agents-sandbox/example:latest", "/etc/agents-sandbox/home-manifest.json",
	)
	if err == nil {
		t.Fatal("ReadImageFile = nil error when the archive lacks the path")
	}
	if !IsNotFound(err) {
		t.Errorf("ReadImageFile error = %v, want a Docker not-found error", err)
	}
	if errors.Is(err, ErrImageNotFound) {
		t.Errorf("ReadImageFile error = %v, must not be ErrImageNotFound for a missing archive entry", err)
	}
}

// TestRealClientReadImageFileFullPathTarHeader pins that an archive entry
// spelled with the full requested path, with or without a leading slash, still
// matches the requested file.
func TestRealClientReadImageFileFullPathTarHeader(t *testing.T) {
	const filePath = "/etc/agents-sandbox/home-manifest.json"
	wantData := []byte(`{"v":1}`)
	for _, headerName := range []string{
		filePath,
		"etc/agents-sandbox/home-manifest.json",
	} {
		t.Run(headerName, func(t *testing.T) {
			useMobyStubServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1.57/containers/create":
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"Id":"container-123"}`))
				case r.Method == http.MethodGet && r.URL.Path == "/v1.57/containers/container-123/archive":
					w.Header().Set("X-Docker-Container-Path-Stat", "e30=")
					w.Header().Set("Content-Type", "application/x-tar")
					_, _ = w.Write(tarWithFile(t, headerName, wantData))
				case r.Method == http.MethodDelete && r.URL.Path == "/v1.57/containers/container-123":
					w.WriteHeader(http.StatusNoContent)
				default:
					http.NotFound(w, r)
				}
			})

			got, err := (realDockerClient{}).ReadImageFile(
				context.Background(),
				"agents-sandbox/example:latest",
				filePath,
			)
			if err != nil {
				t.Fatalf("ReadImageFile: %v", err)
			}
			if !bytes.Equal(got, wantData) {
				t.Errorf("ReadImageFile = %q, want %q", got, wantData)
			}
		})
	}
}

// TestRealClientReadImageFileMissingImage pins that an absent image is
// distinguishable from a missing file inside a present image.
func TestRealClientReadImageFileMissingImage(t *testing.T) {
	useMobyStubServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1.57/containers/create" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"No such image"}`))
			return
		}
		http.NotFound(w, r)
	})

	_, err := (realDockerClient{}).ReadImageFile(
		context.Background(), "agents-sandbox/missing:latest", "/etc/agents-sandbox/home-manifest.json",
	)
	if err == nil {
		t.Fatal("ReadImageFile = nil error for a missing image")
	}
	if !errors.Is(err, ErrImageNotFound) {
		t.Errorf("ReadImageFile error = %v, want ErrImageNotFound", err)
	}
	if !IsNotFound(err) {
		t.Errorf("ReadImageFile error = %v, want it to remain a Docker not-found error", err)
	}
}

// TestRealClientReadImageFileRemoveSurvivesContextCancel pins that the deferred
// container removal attempt uses a non-cancelled bounded context, so cancelling
// the read still attempts to remove the temporary container (the attempt is
// best-effort, and its error is discarded).
func TestRealClientReadImageFileRemoveSurvivesContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	removed := make(chan struct{})
	useMobyStubServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1.57/containers/create":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":"container-123"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1.57/containers/container-123/archive":
			cancel()
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"read interrupted"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1.57/containers/container-123":
			close(removed)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})

	_, err := (realDockerClient{}).ReadImageFile(
		ctx, "agents-sandbox/example:latest", "/etc/agents-sandbox/home-manifest.json",
	)
	if err == nil {
		t.Fatal("ReadImageFile = nil error after cancelling the read")
	}
	select {
	case <-removed:
	case <-time.After(2 * time.Second):
		t.Fatal("temporary container was not removed after context cancellation")
	}
}

// TestRealClientReadImageFileDiscardsRemoveError pins that the best-effort
// container cleanup discards a daemon removal failure and still returns the
// file bytes.
func TestRealClientReadImageFileDiscardsRemoveError(t *testing.T) {
	const wantData = `{"v":1}`
	useMobyStubServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1.57/containers/create":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":"container-123"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1.57/containers/container-123/archive":
			w.Header().Set("X-Docker-Container-Path-Stat", "e30=")
			w.Header().Set("Content-Type", "application/x-tar")
			_, _ = w.Write(tarWithFile(t, "home-manifest.json", []byte(wantData)))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1.57/containers/container-123":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"remove failed"}`))
		default:
			http.NotFound(w, r)
		}
	})

	got, err := (realDockerClient{}).ReadImageFile(
		context.Background(),
		"agents-sandbox/example:latest",
		"/etc/agents-sandbox/home-manifest.json",
	)
	if err != nil {
		t.Fatalf("ReadImageFile: %v", err)
	}
	if string(got) != wantData {
		t.Errorf("ReadImageFile = %q, want %q", got, wantData)
	}
}

// TestRealClientReadImageFileConstructionFailure pins the shared-client
// construction failure branch ReadImageFile guards on.
func TestRealClientReadImageFileConstructionFailure(t *testing.T) {
	wantErr := errors.New("no docker")
	orig := ensureMobyClient
	ensureMobyClient = func() error { return wantErr }
	t.Cleanup(func() { ensureMobyClient = orig })

	_, err := (realDockerClient{}).ReadImageFile(
		context.Background(), "agents-sandbox/example:latest", "/etc/agents-sandbox/home-manifest.json",
	)
	if !errors.Is(err, wantErr) {
		t.Fatalf("ReadImageFile error = %v, want %v", err, wantErr)
	}
}

// TestRealClientReadImageFileCreateError pins that a non-not-found container
// creation failure is returned as a create error and not as ErrImageNotFound.
func TestRealClientReadImageFileCreateError(t *testing.T) {
	useMobyStubServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1.57/containers/create" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"daemon exploded"}`))
			return
		}
		http.NotFound(w, r)
	})

	_, err := (realDockerClient{}).ReadImageFile(
		context.Background(), "agents-sandbox/example:latest", "/etc/agents-sandbox/home-manifest.json",
	)
	if err == nil {
		t.Fatal("ReadImageFile = nil error for a failed create")
	}
	if errors.Is(err, ErrImageNotFound) {
		t.Errorf("ReadImageFile error = %v, must not be ErrImageNotFound", err)
	}
	if !strings.Contains(err.Error(), "create container for image agents-sandbox/example:latest") {
		t.Errorf("ReadImageFile error = %v, want create failure detail", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("ReadImageFile error = %v, want the daemon failure wrapped", err)
	}
}

// TestReadFileFromTarErrors pins the archive corruption and non-regular entry
// branches of readFileFromTar.
func TestReadFileFromTarErrors(t *testing.T) {
	t.Run("malformed archive", func(t *testing.T) {
		_, err := readFileFromTar(strings.NewReader("not a tar archive"), "/file")
		if err == nil || !strings.Contains(err.Error(), "read archive for /file") {
			t.Fatalf("readFileFromTar error = %v, want archive read failure", err)
		}
		if errors.Unwrap(err) == nil {
			t.Errorf("readFileFromTar error = %v, want the archive failure wrapped", err)
		}
	})

	t.Run("truncated file payload", func(t *testing.T) {
		complete := tarWithFile(t, "file.json", bytes.Repeat([]byte("a"), 100))
		if len(complete) <= 522 {
			t.Fatalf("tar archive length = %d, want more than one header plus a short payload", len(complete))
		}
		truncated := complete[:522]
		_, err := readFileFromTar(bytes.NewReader(truncated), "/file.json")
		if err == nil || !strings.Contains(err.Error(), "read /file.json from archive") {
			t.Fatalf("readFileFromTar error = %v, want payload read failure", err)
		}
		if errors.Unwrap(err) == nil {
			t.Errorf("readFileFromTar error = %v, want the payload read failure wrapped", err)
		}
	})

	t.Run("skips non-regular and non-matching entries before the match", func(t *testing.T) {
		var archive bytes.Buffer
		writer := tar.NewWriter(&archive)
		if err := writer.WriteHeader(&tar.Header{
			Name: "file.json", Mode: 0o755, Typeflag: tar.TypeDir,
		}); err != nil {
			t.Fatalf("WriteHeader dir: %v", err)
		}
		for _, entry := range []struct {
			name    string
			content string
		}{
			{name: "other.json", content: "other"},
			{name: "file.json", content: "wanted"},
		} {
			if err := writer.WriteHeader(&tar.Header{
				Name:     entry.name,
				Mode:     0o644,
				Size:     int64(len(entry.content)),
				Typeflag: tar.TypeReg,
			}); err != nil {
				t.Fatalf("WriteHeader %s: %v", entry.name, err)
			}
			if _, err := writer.Write([]byte(entry.content)); err != nil {
				t.Fatalf("Write %s: %v", entry.name, err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		got, err := readFileFromTar(bytes.NewReader(archive.Bytes()), "/file.json")
		if err != nil {
			t.Fatalf("readFileFromTar: %v", err)
		}
		if string(got) != "wanted" {
			t.Errorf("readFileFromTar = %q, want %q", got, "wanted")
		}
	})

	t.Run("non-regular entry is skipped", func(t *testing.T) {
		var archive bytes.Buffer
		writer := tar.NewWriter(&archive)
		if err := writer.WriteHeader(&tar.Header{
			Name: "file.json", Mode: 0o755, Typeflag: tar.TypeDir,
		}); err != nil {
			t.Fatalf("WriteHeader: %v", err)
		}
		if err := writer.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		_, err := readFileFromTar(bytes.NewReader(archive.Bytes()), "/file.json")
		if err == nil || !strings.Contains(err.Error(), "read image file /file.json") {
			t.Fatalf("readFileFromTar error = %v, want not-found error", err)
		}
	})
}
