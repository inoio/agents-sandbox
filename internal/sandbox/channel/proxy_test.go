package channel

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elazarl/goproxy"
)

// errChannelSeam is the failure a substituted seam returns, so an error branch
// is exercised without a real IO or crypto failure.
var errChannelSeam = errors.New("channel seam failure")

// sortedResolution resolves a request's credentials in a stable order, because
// headers iterate in random order.
func sortedResolution(header http.Header, credentials ...CredentialIdentity) []observedCredential {
	resolved := resolveCredentials(header, credentials)
	slices.SortStableFunc(resolved, func(a, b observedCredential) int {
		return strings.Compare(a.HeaderName, b.HeaderName)
	})
	return resolved
}

func TestResolveCredentials(t *testing.T) {
	token := CredentialIdentity{
		EnvVar: "TOKEN", HeaderFields: []string{"Authorization"}, Value: "token-value", Placeholder: "${TOKEN}",
	}
	anyHeader := CredentialIdentity{EnvVar: "ANY", Value: "any-header-value", Placeholder: "${ANY}"}
	short := CredentialIdentity{EnvVar: "SHORT", Value: "15-chars-value!", Placeholder: "${SHORT}"}
	tests := map[string]struct {
		header      http.Header
		credentials []CredentialIdentity
		want        []observedCredential
	}{
		"embedded real value": {
			header:      http.Header{"Authorization": {"Bearer token-value"}},
			credentials: []CredentialIdentity{token},
			want:        []observedCredential{{HeaderName: "authorization", EnvVar: "TOKEN", SawReal: true}},
		},
		"embedded placeholder": {
			header:      http.Header{"Authorization": {"Bearer ${TOKEN}"}},
			credentials: []CredentialIdentity{token},
			want:        []observedCredential{{HeaderName: "authorization", EnvVar: "TOKEN", SawPlaceholder: true}},
		},
		"both in one value": {
			header:      http.Header{"Authorization": {"${TOKEN} token-value"}},
			credentials: []CredentialIdentity{token},
			want: []observedCredential{
				{HeaderName: "authorization", EnvVar: "TOKEN", SawReal: true, SawPlaceholder: true},
			},
		},
		"each repeated value resolves": {
			header:      http.Header{"Authorization": {"unrelated", "${TOKEN}", "token-value"}},
			credentials: []CredentialIdentity{token},
			want: []observedCredential{
				{HeaderName: "authorization", EnvVar: "TOKEN", SawPlaceholder: true},
				{HeaderName: "authorization", EnvVar: "TOKEN", SawReal: true},
			},
		},
		"a short value in a credential header": {
			header:      http.Header{"Authorization": {"15-chars-value!"}},
			credentials: []CredentialIdentity{short},
			want:        []observedCredential{{HeaderName: "authorization", EnvVar: "SHORT", SawReal: true}},
		},
		"a short value in any other header is a coincidence": {
			header:      http.Header{"User-Agent": {"15-chars-value!/1.2"}},
			credentials: []CredentialIdentity{short},
			want:        nil,
		},
		"a short value in a custom header it is scoped to": {
			header: http.Header{"X-Custom": {"dummy"}},
			credentials: []CredentialIdentity{
				{EnvVar: "SHORT", HeaderFields: []string{"x-custom"}, Value: "dummy"},
			},
			want: []observedCredential{{HeaderName: "x-custom", EnvVar: "SHORT", SawReal: true}},
		},
		"part of an out-of-scope secret's value is ambiguous": {
			header: http.Header{"Authorization": {"prefix-any-header-value"}},
			credentials: []CredentialIdentity{
				{EnvVar: "OTHER", HeaderFields: []string{"x-other"}, Value: "prefix-any-header-value"},
				anyHeader,
			},
			want: []observedCredential{{HeaderName: "authorization"}},
		},
		"part of an out-of-scope secret's placeholder is not real": {
			header: http.Header{"Authorization": {"${any-header-value}"}},
			credentials: []CredentialIdentity{
				{EnvVar: "OTHER", HeaderFields: []string{"x-other"}, Placeholder: "${any-header-value}"},
				anyHeader,
			},
			want: []observedCredential{{HeaderName: "authorization"}},
		},
		"every occurrence of a placeholder is removed": {
			header:      http.Header{"Authorization": {"${TOKEN} ${TOKEN}"}},
			credentials: []CredentialIdentity{{EnvVar: "TOKEN", Value: "TOKEN", Placeholder: "${TOKEN}"}},
			want:        []observedCredential{{HeaderName: "authorization", EnvVar: "TOKEN", SawPlaceholder: true}},
		},
		"header outside the secret's scope": {
			header:      http.Header{"X-Api-Key": {"token-value"}},
			credentials: []CredentialIdentity{token},
			want:        []observedCredential{{HeaderName: "x-api-key"}},
		},
		"unmatched known header keeps its name": {
			header:      http.Header{"Cookie": {"session"}},
			credentials: []CredentialIdentity{anyHeader},
			want:        []observedCredential{{HeaderName: "cookie"}},
		},
		"unmatched scoped custom header keeps its name": {
			header: http.Header{"X-Custom": {"other"}},
			credentials: []CredentialIdentity{
				{EnvVar: "CUSTOM", HeaderFields: []string{"x-other", "x-custom"}, Value: "custom-value"},
			},
			want: []observedCredential{{HeaderName: "x-custom"}},
		},
		"unmatched unrelated header is ignored": {
			header:      http.Header{"User-Agent": {"client"}},
			credentials: []CredentialIdentity{anyHeader, token},
			want:        nil,
		},
		"a secret without a header scope matches a custom header": {
			header:      http.Header{"X-Goog-Api-Key": {"any-header-value"}},
			credentials: []CredentialIdentity{anyHeader},
			want:        []observedCredential{{HeaderName: "x-goog-api-key", EnvVar: "ANY", SawReal: true}},
		},
		"a secret without a header scope matches a custom header's placeholder": {
			header:      http.Header{"X-Goog-Api-Key": {"${ANY}"}},
			credentials: []CredentialIdentity{anyHeader},
			want:        []observedCredential{{HeaderName: "x-goog-api-key", EnvVar: "ANY", SawPlaceholder: true}},
		},
		"headers resolve independently": {
			header:      http.Header{"Authorization": {"token-value"}, "X-Api-Key": {"any-header-value"}},
			credentials: []CredentialIdentity{token, anyHeader},
			want: []observedCredential{
				{HeaderName: "authorization", EnvVar: "TOKEN", SawReal: true},
				{HeaderName: "x-api-key", EnvVar: "ANY", SawReal: true},
			},
		},
		"two secrets in one value are ambiguous": {
			header:      http.Header{"Authorization": {"${TOKEN} any-header-value"}},
			credentials: []CredentialIdentity{token, anyHeader},
			want:        []observedCredential{{HeaderName: "authorization"}},
		},
		"a value that is part of the placeholder is not real": {
			header:      http.Header{"Authorization": {"Bearer ${TOKEN}"}},
			credentials: []CredentialIdentity{{EnvVar: "TOKEN", Value: "TOKEN", Placeholder: "${TOKEN}"}},
			want:        []observedCredential{{HeaderName: "authorization", EnvVar: "TOKEN", SawPlaceholder: true}},
		},
		"a value that is part of another secret's placeholder is not real": {
			header: http.Header{"Authorization": {"Bearer ${TOKEN}"}},
			credentials: []CredentialIdentity{
				{EnvVar: "OTHER", Value: "TOKEN", Placeholder: "${OTHER}"},
				token,
			},
			want: []observedCredential{{HeaderName: "authorization", EnvVar: "TOKEN", SawPlaceholder: true}},
		},
		"removing a placeholder does not join its neighbours": {
			header: http.Header{"Authorization": {"token-${TOKEN}value", "two${TOKEN}words", "xx${TOKEN}y"}},
			credentials: []CredentialIdentity{
				token,
				{EnvVar: "SPACED", Value: "two words"},
				{EnvVar: "LETTER", Value: "xxxy"},
			},
			want: []observedCredential{
				{HeaderName: "authorization", EnvVar: "TOKEN", SawPlaceholder: true},
				{HeaderName: "authorization", EnvVar: "TOKEN", SawPlaceholder: true},
				{HeaderName: "authorization", EnvVar: "TOKEN", SawPlaceholder: true},
			},
		},
		"an empty placeholder never matches": {
			header:      http.Header{"Authorization": {"token-value"}},
			credentials: []CredentialIdentity{{EnvVar: "TOKEN", Value: "token-value"}},
			want:        []observedCredential{{HeaderName: "authorization", EnvVar: "TOKEN", SawReal: true}},
		},
		"an empty value never matches": {
			header:      http.Header{"Authorization": {"other"}},
			credentials: []CredentialIdentity{{EnvVar: "TOKEN", Placeholder: "${TOKEN}"}},
			want:        []observedCredential{{HeaderName: "authorization"}},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if got := sortedResolution(tc.header, tc.credentials...); !slices.Equal(got, tc.want) {
				t.Fatalf("resolved = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestZeroHandleSetCredentialsIsNoOp(t *testing.T) {
	Handle{}.SetCredentials([]CredentialIdentity{{
		EnvVar: "TOKEN", HeaderFields: []string{"authorization"}, Value: "secret", Placeholder: "${TOKEN}",
	}})
}

// A handle holds only the identities it was last given, and none once stopped.
func TestHandleSetCredentialsReplacesAndForgetsOnStop(t *testing.T) {
	handle, err := Start("127.0.0.1", true, nil)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	held := func() []string {
		handle.state.mu.Lock()
		defer handle.state.mu.Unlock()
		var names []string
		for _, credential := range handle.state.credentials {
			names = append(names, credential.EnvVar)
		}
		return names
	}
	handle.SetCredentials([]CredentialIdentity{{EnvVar: "FIRST", Value: "first"}})
	handle.SetCredentials([]CredentialIdentity{{EnvVar: "SECOND", Value: "second"}})
	if got := held(); !slices.Equal(got, []string{"SECOND"}) {
		t.Fatalf("held credentials = %v, want [SECOND]", got)
	}
	handle.Stop()
	if got := held(); len(got) != 0 {
		t.Fatalf("stopped handle holds %v, want none", got)
	}
	handle.SetCredentials([]CredentialIdentity{{EnvVar: "AFTER_STOP", Value: "after"}})
	if got := held(); len(got) != 0 {
		t.Fatalf("stopped handle accepted %v, want none", got)
	}
}

// SetCredentials races with requests in flight: the race job fails if either
// side touches the identities unguarded.
func TestSetCredentialsDuringRequests(t *testing.T) {
	state := &proxyState{recorder: new(recorder)}
	var wait sync.WaitGroup
	wait.Go(func() {
		for range 50 {
			Handle{state: state}.SetCredentials([]CredentialIdentity{{EnvVar: "TOKEN", Value: "secret"}})
		}
	})
	for range 50 {
		state.onRequest(&http.Request{
			URL:    &url.URL{Scheme: "https", Host: "api.example"},
			Header: http.Header{"Authorization": {"secret"}},
		}, &goproxy.ProxyCtx{})
	}
	wait.Wait()
}

// withSwap replaces a package-level seam for one test and restores it with
// t.Cleanup, matching the seam-restoration contract (no t.Parallel).
func withSwap[T any](t *testing.T, seam *T, replacement T) {
	t.Helper()

	original := *seam
	*seam = replacement
	t.Cleanup(func() { *seam = original })
}

// proxyClient returns a client that routes HTTPS through the observation proxy
// and trusts its freshly generated CA, so the proxy terminates the connection.
func proxyClient(t *testing.T, handle Handle) *http.Client {
	t.Helper()

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(handle.CAPEM())) {
		t.Fatal("the proxy CA did not parse")
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(&url.URL{Scheme: "http", Host: handle.Addr}),
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		},
	}
}

func TestProxyRecordsDestinationAndCredentialHeaderName(t *testing.T) {
	// The upstream is httptest's self-signed TLS server; skip upstream
	// verification so the test exercises observation, not certificate trust.
	handle, err := Start("127.0.0.1", true, nil)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer handle.Stop()

	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	upstreamURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}

	const secret = "channel-test-secret-value"
	req, err := http.NewRequest(http.MethodGet, upstream.URL+"/v1/chat", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)

	resp, err := proxyClient(t, handle).Do(req)
	if err != nil {
		t.Fatalf("request through proxy: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	observation := handle.Stop()
	if len(observation.Destinations) != 2 {
		t.Fatalf("destinations = %+v, want a connect and an https entry", observation.Destinations)
	}
	connectDestination := destinationFor(t, observation.Destinations, "connect")
	if !connectDestination.Success || connectDestination.Denied {
		t.Errorf("connect destination = %+v, want success and not denied", connectDestination)
	}
	if connectDestination.Path != "" {
		t.Errorf("connect path = %q, want empty", connectDestination.Path)
	}
	destination := destinationFor(t, observation.Destinations, "https")
	if destination.Host != upstreamURL.Hostname() {
		t.Errorf("host = %q, want %q", destination.Host, upstreamURL.Hostname())
	}
	if destination.IP != upstreamURL.Hostname() {
		t.Errorf("ip = %q, want %q", destination.IP, upstreamURL.Hostname())
	}
	wantPort, err := strconv.ParseUint(upstreamURL.Port(), 10, 16)
	if err != nil {
		t.Fatalf("upstream port %q: %v", upstreamURL.Port(), err)
	}
	if destination.Port != uint16(wantPort) {
		t.Errorf("port = %d, want %d", destination.Port, wantPort)
	}
	if destination.Protocol != "https" {
		t.Errorf("protocol = %q, want https", destination.Protocol)
	}
	if destination.Path != "/v1/chat" {
		t.Errorf("path = %q, want /v1/chat", destination.Path)
	}
	if !destination.Success {
		t.Errorf("success = false, want true")
	}
	if destination.Denied {
		t.Errorf("denied = true, want false")
	}
	if destination.Count != 1 {
		t.Errorf("count = %d, want 1", destination.Count)
	}
	if destination.Channel != observedViaProxy {
		t.Errorf("channel = %q, want %q", destination.Channel, observedViaProxy)
	}

	if len(observation.Attribution) != 1 {
		t.Fatalf("attribution = %+v, want exactly one", observation.Attribution)
	}
	attribution := observation.Attribution[0]
	if attribution.Host != destination.Host || attribution.Path != "/v1/chat" {
		t.Errorf("attribution = %+v, want host %q path /v1/chat", attribution, destination.Host)
	}
	if !reflect.DeepEqual(attribution.HeaderNames, []string{"authorization"}) {
		t.Errorf("header names = %v, want [authorization]", attribution.HeaderNames)
	}

	encoded, err := json.Marshal(observation)
	if err != nil {
		t.Fatalf("marshal observation: %v", err)
	}
	if strings.Contains(string(encoded), secret) {
		t.Fatalf("the artefact carries the header value: %s", encoded)
	}
}

func TestProxyStreamsSSEResponseIncrementally(t *testing.T) {
	// A plain-HTTP upstream keeps the test on the default (verifying) origin
	// transport: streaming is transport-agnostic, and httptest's TLS server is
	// self-signed, which the default transport now rejects.
	handle, err := Start("127.0.0.1", false, nil)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer handle.Stop()

	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			return
		}
		io.WriteString(w, "data: first\n\n")
		flusher.Flush()
		// Block until the client has received the first event, so a buffering
		// proxy can never deliver it before the response completes.
		<-release
		io.WriteString(w, "data: second\n\n")
		flusher.Flush()
	}))
	defer upstream.Close()
	defer unblock()

	resp, err := proxyClient(t, handle).Get(upstream.URL)
	if err != nil {
		t.Fatalf("request through proxy: %v", err)
	}
	defer resp.Body.Close()

	firstEvent := make(chan string, 1)
	readErr := make(chan error, 1)
	go func() {
		line, err := bufio.NewReader(resp.Body).ReadString('\n')
		if err != nil {
			readErr <- err
			return
		}
		firstEvent <- line
	}()

	select {
	case line := <-firstEvent:
		if !strings.Contains(line, "data: first") {
			t.Fatalf("first event = %q, want a \"data: first\" line", line)
		}
		unblock()
	case err := <-readErr:
		t.Fatalf("read the first event: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the proxy buffered the streaming response: the first event never arrived")
	}
}

// TestProxyTerminatesForTheSNIHostnameOfAnIPConnect mirrors the msb runtime
// under T2: it opens the tunnel by IP (CONNECT 127.0.0.1:<port>) but verifies the
// proxy's certificate against the hostname it sends as SNI. The leaf must be
// issued for that hostname, or the runtime rejects the handshake and the
// agent's request never leaves the VM.
func TestProxyTerminatesForTheSNIHostnameOfAnIPConnect(t *testing.T) {
	handle, err := Start("127.0.0.1", true, nil)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer handle.Stop()

	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	upstreamURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}
	const sniHostname = "localhost"

	//testenv:allow dials the test's own loopback proxy, which Start bound a moment ago
	conn, err := net.Dial("tcp", handle.Addr)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer conn.Close()
	connectTarget := upstreamURL.Host // 127.0.0.1:<port>, an IP like the runtime sends
	if _, err := io.WriteString(
		conn,
		"CONNECT "+connectTarget+" HTTP/1.1\r\nHost: "+connectTarget+"\r\n\r\n",
	); err != nil {
		t.Fatalf("write CONNECT: %v", err)
	}
	reader := bufio.NewReader(conn)
	connectResponse, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatalf("read CONNECT response: %v", err)
	}
	if connectResponse.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT status = %d, want 200", connectResponse.StatusCode)
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(handle.CAPEM())) {
		t.Fatal("the proxy CA did not parse")
	}
	tlsConn := tls.Client(conn, &tls.Config{ServerName: sniHostname, RootCAs: pool, MinVersion: tls.VersionTLS12})
	if err := tlsConn.Handshake(); err != nil {
		t.Fatalf("handshake with SNI %q over an IP CONNECT: %v", sniHostname, err)
	}

	request := "GET /v1/messages HTTP/1.1\r\nHost: " + sniHostname + ":" + upstreamURL.Port() + "\r\nConnection: close\r\n\r\n"
	if _, err := io.WriteString(tlsConn, request); err != nil {
		t.Fatalf("write request: %v", err)
	}
	response, err := http.ReadResponse(bufio.NewReader(tlsConn), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusOK)
	}

	observation := handle.Stop()
	destination := destinationFor(t, observation.Destinations, "https")
	if destination.Host != sniHostname {
		t.Errorf("https destination host = %q, want the SNI hostname %q", destination.Host, sniHostname)
	}
	tunnel := destinationFor(t, observation.Destinations, "connect")
	if tunnel.Host != sniHostname || tunnel.IP != upstreamURL.Hostname() {
		t.Errorf("connect destination = %+v, want host %q with IP %q", tunnel, sniHostname, upstreamURL.Hostname())
	}
}

func TestProxyRecordsDeniedDestination(t *testing.T) {
	handle, err := Start("127.0.0.1", false, nil)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer handle.Stop()

	port := unusedLoopbackPort(t)
	req, err := http.NewRequest(http.MethodGet, "https://127.0.0.1:"+port+"/v1/chat", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	resp, err := proxyClient(t, handle).Do(req)
	if err == nil {
		resp.Body.Close()
	}

	observation := handle.Stop()
	if len(observation.Destinations) != 2 {
		t.Fatalf("destinations = %+v, want a connect and an https entry", observation.Destinations)
	}
	destination := destinationFor(t, observation.Destinations, "https")
	if !destination.Denied {
		t.Errorf("denied = false, want true for an unreachable upstream")
	}
	if destination.Success {
		t.Errorf("success = true, want false for an unreachable upstream")
	}
	if destination.Host != "127.0.0.1" {
		t.Errorf("host = %q, want 127.0.0.1", destination.Host)
	}
	if destination.Path != "/v1/chat" {
		t.Errorf("path = %q, want /v1/chat", destination.Path)
	}
	if destination.Protocol != "https" {
		t.Errorf("protocol = %q, want https", destination.Protocol)
	}
}

// The origin transport verifies the upstream certificate by default, so an
// upstream whose certificate the proxy's roots do not contain (httptest's
// self-signed one) is rejected and the request is recorded as a denial — a
// forwarded credential can never reach an impostor.
func TestProxyVerifiesUpstreamCertificateByDefault(t *testing.T) {
	handle, err := Start("127.0.0.1", false, nil)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer handle.Stop()

	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	resp, err := proxyClient(t, handle).Get(upstream.URL)
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatal("an untrusted upstream certificate was accepted, want a failed request")
		}
	}

	observation := handle.Stop()
	destination := destinationFor(t, observation.Destinations, "https")
	if !destination.Denied {
		t.Errorf("denied = false, want true for an untrusted upstream certificate")
	}
	if destination.Success {
		t.Errorf("success = true, want false for an untrusted upstream certificate")
	}
}

// skip-upstream-verify lets the same self-signed upstream round-trip, proving
// the opt-out reaches the origin dial rather than only the constructor.
func TestProxySkipsUpstreamVerificationWhenConfigured(t *testing.T) {
	handle, err := Start("127.0.0.1", true, nil)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer handle.Stop()

	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	resp, err := proxyClient(t, handle).Get(upstream.URL)
	if err != nil {
		t.Fatalf("request through proxy with verification skipped: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
}

func TestProxyRecordsConnectTunnelWhenMitmHandshakeFails(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "proxy.log")
	handle, err := Start("127.0.0.1", false, func() (*os.File, error) {
		return os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY, 0o600)
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer handle.Stop()

	upstream := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer upstream.Close()
	upstreamURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}

	// A client that does not trust the proxy CA: the CONNECT is accepted, but
	// the MITM handshake fails, so no inner request is ever observed.
	client := &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: handle.Addr}),
		},
	}
	handshakeFailed := make(chan struct{}, 1)
	recordFailure := handle.state.logger().onHandshakeFailure
	handle.state.logger().onHandshakeFailure = func(sessionID uint16, target string) bool {
		attributed := recordFailure(sessionID, target)
		handshakeFailed <- struct{}{}
		return attributed
	}
	if _, err := client.Get(upstream.URL); err == nil {
		t.Fatal("the untrusted proxy CA should have failed the handshake")
	}
	// goproxy logs the failure on its own goroutine once the client's alert
	// arrives; wait for it, as the after-run does by running long after.
	<-handshakeFailed

	observation := handle.Stop()
	if len(observation.Destinations) != 1 {
		t.Fatalf("destinations = %+v, want one connect entry and no https entry", observation.Destinations)
	}
	destination := observation.Destinations[0]
	if destination.Protocol != "connect" {
		t.Errorf("protocol = %q, want connect", destination.Protocol)
	}
	if !destination.Success {
		t.Errorf("success = false, want true: the tunnel was accepted")
	}
	if destination.Denied {
		t.Errorf("denied = true, want false")
	}
	if destination.Host != upstreamURL.Hostname() {
		t.Errorf("host = %q, want %q", destination.Host, upstreamURL.Hostname())
	}
	if destination.Path != "" {
		t.Errorf("path = %q, want empty", destination.Path)
	}
	if len(observation.Attribution) != 0 {
		t.Errorf("attribution = %+v, want none for an un-terminated tunnel", observation.Attribution)
	}
	if destination.Failed != 1 || !destination.HandshakeFailed() {
		t.Errorf("destination = %+v, want its one handshake failed", destination)
	}
	if observation.UnattributedHandshakes != 0 {
		t.Errorf(
			"UnattributedHandshakes = %d, want the session-correlated failure attributed",
			observation.UnattributedHandshakes,
		)
	}
	if observation.ProxyLogTruncated || observation.ProxyLogWriteFailed {
		t.Errorf(
			"log status = truncated:%v write-failed:%v, want a complete log",
			observation.ProxyLogTruncated,
			observation.ProxyLogWriteFailed,
		)
	}
	if observation.ProxyWarnings == 0 || observation.ProxyLog == "" {
		t.Fatalf("observation = %+v, want the handshake failure logged", observation)
	}
	logged, err := os.ReadFile(observation.ProxyLog)
	if err != nil {
		t.Fatalf("read the proxy log: %v", err)
	}
	if !strings.Contains(string(logged), "TLS handshake failed") ||
		strings.Contains(string(logged), "bad certificate") {
		t.Errorf("proxy log = %q, want the safe handshake category and no raw cause", logged)
	}
	info, err := os.Stat(observation.ProxyLog)
	if err == nil && info.Mode().Perm() != 0o600 {
		t.Errorf("proxy log mode = %o, want 0600", info.Mode().Perm())
	}
	if observation.ProxyLog != logPath {
		t.Errorf("ProxyLog = %q, want %q", observation.ProxyLog, logPath)
	}
}

func TestProxyStateStopReturnsAllProxyLogStatus(t *testing.T) {
	state := &proxyState{
		server:   new(http.Server),
		recorder: new(recorder),
		log: &proxyLog{
			warnings: 1, unattributed: 2, truncated: true, writeFailed: true,
		},
	}

	observation := state.stop()
	if observation.ProxyWarnings != 1 || observation.UnattributedHandshakes != 2 ||
		!observation.ProxyLogTruncated || !observation.ProxyLogWriteFailed {
		t.Errorf("Stop observation = %+v, want all proxy log status copied", observation)
	}
}

func TestProxyStateFailTunnelReturnsWhetherItMatchedTheSession(t *testing.T) {
	state := &proxyState{recorder: new(recorder)}
	state.observeConnect("203.0.113.7:443", 1)

	if !state.failTunnel(1, "203.0.113.7:443") {
		t.Fatal("failTunnel did not report the matching session")
	}
	if state.failTunnel(2, "203.0.113.7:443") {
		t.Fatal("failTunnel reported a missing session as attributed")
	}
}

func TestProxyConnectHostnameRecordsEmptyIP(t *testing.T) {
	state := &proxyState{recorder: new(recorder)}

	state.observeConnect("api.example:443", 1)

	observation := state.recorder.result(Observation{})
	if len(observation.Destinations) != 1 {
		t.Fatalf("destinations = %+v, want one", observation.Destinations)
	}
	destination := observation.Destinations[0]
	if destination.Host != "api.example" {
		t.Errorf("host = %q, want api.example", destination.Host)
	}
	if destination.Port != 443 {
		t.Errorf("port = %d, want 443", destination.Port)
	}
	if destination.IP != "" {
		t.Errorf("ip = %q, want empty for a hostname target", destination.IP)
	}
	if destination.Protocol != "connect" {
		t.Errorf("protocol = %q, want connect", destination.Protocol)
	}
	if !destination.Success {
		t.Errorf("success = false, want true")
	}
}

func TestProxyHandleExposesCAAndStopsIdempotently(t *testing.T) {
	handle, err := Start("127.0.0.1", false, nil)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	if handle.CAFile() == "" {
		t.Fatal("CAFile is empty")
	}
	info, err := os.Stat(handle.CAFile())
	if err != nil {
		t.Fatalf("stat CA file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("CA file mode = %o, want 600", info.Mode().Perm())
	}

	block, _ := pem.Decode([]byte(handle.CAPEM()))
	if block == nil {
		t.Fatal("CAPEM is not PEM")
	}
	certificate, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse CA certificate: %v", err)
	}
	if !certificate.IsCA || !certificate.BasicConstraintsValid {
		t.Errorf("CA certificate is not a valid CA: isCA=%v basicConstraintsValid=%v",
			certificate.IsCA, certificate.BasicConstraintsValid)
	}
	if license := certificate.KeyUsage&x509.KeyUsageCertSign != 0; !license {
		t.Error("CA certificate lacks KeyUsageCertSign")
	}
	if revoke := certificate.KeyUsage&x509.KeyUsageCRLSign != 0; !revoke {
		t.Error("CA certificate lacks KeyUsageCRLSign")
	}
	if window := certificate.NotAfter.Sub(certificate.NotBefore); window != 25*time.Hour {
		t.Errorf("CA validity window = %v, want 25h (one hour before to 24 hours after now)", window)
	}

	caFile := handle.CAFile()
	first := handle.Stop()
	second := handle.Stop()
	if !reflect.DeepEqual(first, second) {
		t.Errorf("Stop is not idempotent: %+v vs %+v", first, second)
	}
	if _, err := os.Stat(caFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("CA file %s still present after Stop: %v", caFile, err)
	}
}

func TestStopCancelsAStalledUpstreamRequest(t *testing.T) {
	started := make(chan struct{})
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		close(started)
		<-request.Context().Done()
	}))
	defer upstream.Close()
	handle, err := Start("127.0.0.1", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Stop()
	client := proxyClient(t, handle)
	done := make(chan struct{})
	go func() {
		defer close(done)
		response, err := client.Get(upstream.URL)
		if err == nil {
			_ = response.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("request never reached upstream")
	}
	stopped := make(chan Observation, 1)
	go func() { stopped <- handle.Stop() }()
	select {
	case observation := <-stopped:
		if observation.ProxyWarnings != 0 {
			t.Errorf("Stop logged its own upstream cancellation: %+v", observation)
		}
		for _, destination := range observation.Destinations {
			if destination.Denied {
				t.Errorf("Stop turned its own cancellation into a denial: %+v", destination)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not cancel the stalled upstream request")
	}
	<-done
}

// A session that never warns reports no warnings and leaves no log, so the
// after-run's summary does not claim a problem the clean session never had.
func TestProxyCleanSessionReportsNoWarnings(t *testing.T) {
	opened := false
	handle, err := Start("127.0.0.1", false, func() (*os.File, error) {
		opened = true
		return nil, errChannelSeam
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	observation := handle.Stop()
	if observation.ProxyWarnings != 0 || observation.ProxyLog != "" {
		t.Errorf("clean session artefact = %+v, want no warnings and no log", observation)
	}
	if opened {
		t.Error("a clean session opened a proxy log, want no file until the first warning")
	}
}

// An empty bindHost must mean loopback: the proxy is never bound to every
// interface, so a blank value cannot expose it on the network.
func TestStartEmptyBindHostIsLoopback(t *testing.T) {
	handle, err := Start("", false, nil)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer handle.Stop()

	host, _, err := net.SplitHostPort(handle.Addr)
	if err != nil {
		t.Fatalf("split bound address %q: %v", handle.Addr, err)
	}
	if parsed := net.ParseIP(host); parsed == nil || !parsed.IsLoopback() {
		t.Errorf("empty bindHost bound %q, want a loopback address", handle.Addr)
	}
}

// destinationFor returns the recorded destination with the given protocol.
func destinationFor(t *testing.T, destinations []Destination, protocol string) Destination {
	t.Helper()

	for _, destination := range destinations {
		if destination.Protocol == protocol {
			return destination
		}
	}
	t.Fatalf("no %q destination in %+v", protocol, destinations)
	return Destination{}
}

// A CONNECT target without a port, or with a non-numeric one, leaves the port
// zero rather than failing the observation: the tunnel is still visible.
func TestSplitHostPortHandlesPortlessAndBadPortTargets(t *testing.T) {
	cases := []struct {
		target string
		host   string
		port   uint16
	}{
		{"api.example:443", "api.example", 443},
		{"api.example", "api.example", 0},
		{"api.example:notaport", "api.example", 0},
		{"api.example:0", "api.example", 0},
		{"api.example:65535", "api.example", 65535},
		{"api.example:65536", "api.example", 0},
		{"api.example:70000", "api.example", 0},
	}
	for _, tc := range cases {
		host, port := splitHostPort(tc.target)
		if host != tc.host || port != tc.port {
			t.Errorf("splitHostPort(%q) = (%q, %d), want (%q, %d)", tc.target, host, port, tc.host, tc.port)
		}
	}
}

// requestPort uses the URL's port, falls back to the scheme's default, and
// treats an out-of-range port as absent so it falls back too.
func TestRequestPortDefaultsByScheme(t *testing.T) {
	cases := []struct {
		name string
		url  *url.URL
		want uint16
	}{
		{"explicit port", &url.URL{Scheme: "https", Host: "api.example:8443"}, 8443},
		{"https default", &url.URL{Scheme: "https", Host: "api.example"}, 443},
		{"http default", &url.URL{Scheme: "http", Host: "api.example"}, 80},
		{"out-of-range port", &url.URL{Scheme: "https", Host: "api.example:99999"}, 443},
	}
	for _, tc := range cases {
		if got := requestPort(tc.url); got != tc.want {
			t.Errorf("%s: requestPort = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// A request URL with no scheme is recorded as "http" rather than an empty
// protocol, so a plain-HTTP request keeps a protocol the analyser can read.
func TestOnRequestDefaultsEmptySchemeToHTTP(t *testing.T) {
	state := &proxyState{recorder: new(recorder)}
	req := &http.Request{URL: &url.URL{Host: "api.example", Path: "/v1/chat"}, Header: http.Header{}}

	returned, response := state.onRequest(req, &goproxy.ProxyCtx{})
	if returned != req || response != nil {
		t.Fatalf("onRequest = (%v, %v), want the request unchanged and no response", returned, response)
	}
	destinations := state.recorder.result(Observation{}).Destinations
	if len(destinations) != 1 || destinations[0].Protocol != "http" {
		t.Fatalf("destinations = %+v, want one http entry", destinations)
	}
}

// A credential is attributed once the upstream answered, whatever the status, and
// only in the headers it was forwarded in: goproxy strips the proxy headers.
func TestProxyAttributesForwardedCredentialsOnceAnswered(t *testing.T) {
	handle, err := Start("127.0.0.1", true, nil)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer handle.Stop()
	handle.SetCredentials([]CredentialIdentity{{EnvVar: "TOKEN", Value: "forwarded-secret-value"}})

	duringRequest := make(chan int, 1)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handle.state.mu.Lock()
		attributed := len(handle.state.recorder.attribution)
		handle.state.mu.Unlock()
		duringRequest <- attributed
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer upstream.Close()
	upstreamURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}
	req, err := http.NewRequest(http.MethodGet, upstream.URL+"/v1/chat", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer forwarded-secret-value")
	req.Header.Set("Proxy-Authorization", "Bearer forwarded-secret-value")
	resp, err := proxyClient(t, handle).Do(req)
	if err != nil {
		t.Fatalf("request through proxy: %v", err)
	}
	resp.Body.Close()

	if got := <-duringRequest; got != 0 {
		t.Errorf("attributions before the answer = %d, want 0", got)
	}
	want := []Attribution{{
		Host: upstreamURL.Hostname(), Path: "/v1/chat", Credential: "TOKEN",
		HeaderNames: []string{"authorization"}, SawReal: true,
	}}
	if got := handle.Stop().Attribution; !reflect.DeepEqual(got, want) {
		t.Fatalf("attribution = %+v, want %+v", got, want)
	}
}

// A request the upstream never answered attributes nothing.
func TestProxyAttributesNothingToAnUnreachableDestination(t *testing.T) {
	handle, err := Start("127.0.0.1", true, nil)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer handle.Stop()
	handle.SetCredentials([]CredentialIdentity{{EnvVar: "TOKEN", Value: "forwarded-secret-value"}})
	upstream := httptest.NewServer(http.NotFoundHandler())
	upstream.Close()

	req, err := http.NewRequest(http.MethodGet, upstream.URL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer forwarded-secret-value")
	if resp, err := proxyClient(t, handle).Do(req); err == nil {
		resp.Body.Close()
	}
	observation := handle.Stop()
	if len(observation.Destinations) != 1 || !observation.Destinations[0].Denied || len(observation.Attribution) != 0 {
		t.Fatalf("observation = %+v, want one denied destination and no attribution", observation)
	}
}

// A nil response is returned unchanged: a round-trip failure is already recorded
// as a denial by the request hook, so there is nothing to mark successful.
func TestOnResponsePassesNilThrough(t *testing.T) {
	state := &proxyState{recorder: new(recorder)}

	if got := state.onResponse(nil, &goproxy.ProxyCtx{}); got != nil {
		t.Errorf("onResponse(nil) = %v, want nil", got)
	}
}

// A zero Handle has no proxy state, so Stop returns an empty artefact instead of
// dereferencing nil.
func TestHandleZeroValueStopIsEmpty(t *testing.T) {
	observation := Handle{}.Stop()
	if len(observation.Destinations) != 0 || len(observation.Attribution) != 0 ||
		observation.ProxyLog != "" || observation.ProxyWarnings != 0 {
		t.Errorf("zero Handle Stop = %+v, want an empty artefact", observation)
	}
}

// Start propagates a CA-generation failure (the key generator cannot produce a
// key), so a broken entropy source surfaces to the caller rather than yielding a
// proxy with no CA.
func TestStartFailsWhenCAKeyGenerationFails(t *testing.T) {
	withSwap(t, &generateECKey, func(elliptic.Curve, io.Reader) (*ecdsa.PrivateKey, error) {
		return nil, errChannelSeam
	})

	if _, err := Start("127.0.0.1", false, nil); err == nil {
		t.Error("Start with a failing key generator returned no error")
	}
}

// Start propagates a CA-file write failure: with TMPDIR pointing at a regular
// file, os.CreateTemp cannot create the CA file.
func TestStartFailsWhenCAFileCannotBeWritten(t *testing.T) {
	notADirectory := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(notADirectory, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Setenv("TMPDIR", notADirectory)

	if _, err := Start("127.0.0.1", false, nil); err == nil {
		t.Error("Start with an unwritable CA temp dir returned no error")
	}
}

// Start propagates a bind failure: an unparseable bind host fails before any
// request can be observed, and the CA file it already wrote is removed.
func TestStartFailsWhenListenFails(t *testing.T) {
	caDir := t.TempDir()
	t.Setenv("TMPDIR", caDir)

	if _, err := Start("[::1]", false, nil); err == nil {
		t.Error("Start with an unparseable bind host returned no error")
	}
	assertNoCAFiles(t, caDir)
}

// generateCA propagates a certificate-creation failure and an unexpected parse
// failure, so a caller never receives a half-built CA.
func TestGenerateCAPropagatesCryptoErrors(t *testing.T) {
	t.Run("create certificate", func(t *testing.T) {
		withSwap(
			t,
			&createCertificate,
			func(io.Reader, *x509.Certificate, *x509.Certificate, any, any) ([]byte, error) {
				return nil, errChannelSeam
			},
		)

		_, _, err := generateCA()
		if !errors.Is(err, errChannelSeam) {
			t.Errorf("generateCA with a failing certificate creator: err = %v, want %v", err, errChannelSeam)
		}
	})

	t.Run("parse certificate", func(t *testing.T) {
		withSwap(t, &parseCertificate, func([]byte) (*x509.Certificate, error) {
			return nil, errChannelSeam
		})

		if _, _, err := generateCA(); err == nil {
			t.Error("generateCA with a failing certificate parser returned no error")
		}
	})
}

// writeCAFile propagates a write and a close failure, removing the temp file it
// created before returning.
func TestWriteCAFilePropagatesWriteAndCloseErrors(t *testing.T) {
	t.Run("write", func(t *testing.T) {
		caDir := t.TempDir()
		t.Setenv("TMPDIR", caDir)
		withSwap(t, &writeCATempFile, func(*os.File, string) (int, error) {
			return 0, errChannelSeam
		})

		if _, err := writeCAFile("pem"); !errors.Is(err, errChannelSeam) {
			t.Errorf("writeCAFile with a failing write: err = %v, want %v", err, errChannelSeam)
		}
		assertNoCAFiles(t, caDir)
	})

	t.Run("close", func(t *testing.T) {
		caDir := t.TempDir()
		t.Setenv("TMPDIR", caDir)
		withSwap(t, &closeCATempFile, func(*os.File) error {
			return errChannelSeam
		})

		if _, err := writeCAFile("pem"); !errors.Is(err, errChannelSeam) {
			t.Errorf("writeCAFile with a failing close: err = %v, want %v", err, errChannelSeam)
		}
		assertNoCAFiles(t, caDir)
	})
}

// assertNoCAFiles fails when writeCAFile's temp CA file survives a failure, so a
// missing cleanup is caught rather than only the error.
func assertNoCAFiles(t *testing.T, dir string) {
	t.Helper()

	matches, err := filepath.Glob(filepath.Join(dir, "agents-sandbox-channel-ca-*"))
	if err != nil {
		t.Fatalf("glob CA temp files: %v", err)
	}
	if len(matches) != 0 {
		t.Errorf("leftover CA temp files = %v, want none", matches)
	}
}

// unusedLoopbackPort binds a loopback port and releases it, giving a port that
// an upstream dial will refuse.
func unusedLoopbackPort(t *testing.T) string {
	t.Helper()

	listener, err := net.Listen(
		"tcp",
		"127.0.0.1:0",
	) //testenv:allow the deny test needs a loopback port that refuses connections
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return strconv.Itoa(port)
}

// terminateProxy configures a quiet proxy that dials upstream directly: the
// discard logger keeps goproxy's output off the agent's TUI, and a nil
// transport proxy and ConnectDial stop it reaching upstream through a host
// proxy environment variable.
func TestTerminateProxyIsQuietAndDialsDirectly(t *testing.T) {
	ca, _, err := generateCA()
	if err != nil {
		t.Fatalf("generateCA: %v", err)
	}
	state := &proxyState{recorder: new(recorder)}

	proxy := terminateProxy(ca, state, false)
	if log, ok := proxy.Logger.(*proxyLog); !ok || log == nil {
		t.Errorf("proxy.Logger = %#v, want the session proxy log", proxy.Logger)
	}
	if proxy.Tr == nil || proxy.Tr.Proxy != nil {
		t.Error("the observation proxy must dial upstream directly, not via a host proxy env var")
	}
	if proxy.ConnectDial != nil {
		t.Error("ConnectDial must be nil so the proxy dials upstream directly")
	}
	if proxy.Tr.TLSClientConfig != nil && proxy.Tr.TLSClientConfig.InsecureSkipVerify {
		t.Error("the origin transport must verify upstream certificates by default")
	}
}

// terminateProxy forwards skipUpstreamVerify to the origin transport's TLS
// config, so the network.observe.skip-upstream-verify opt-out actually reaches
// the dial that carries a forwarded credential.
func TestTerminateProxyForwardsSkipUpstreamVerify(t *testing.T) {
	ca, _, err := generateCA()
	if err != nil {
		t.Fatalf("generateCA: %v", err)
	}

	proxy := terminateProxy(ca, &proxyState{recorder: new(recorder)}, true)
	if proxy.Tr == nil || proxy.Tr.TLSClientConfig == nil || !proxy.Tr.TLSClientConfig.InsecureSkipVerify {
		t.Errorf("origin transport TLS config = %+v, want InsecureSkipVerify set", proxy.Tr.TLSClientConfig)
	}
}

// A CONNECT target that is a literal IP records that IP, so an analyser can name
// the destination a pinned or non-HTTP client reached.
// TestProxyStateNamesOnlyIPTunnelsWithAnSNI: a tunnel opened by hostname is
// already named, and a handshake without SNI (or naming its own IP) carries no
// better name, so only an IP tunnel with a distinct SNI is renamed.
func TestProxyStateNamesOnlyIPTunnelsWithAnSNI(t *testing.T) {
	state := &proxyState{recorder: new(recorder)}
	state.observeConnect("203.0.113.7:443", 1)
	state.observeConnect("api.example:443", 2)

	state.nameTunnel("api.example:443", "other.example", 2)
	state.nameTunnel("203.0.113.7:443", "", 1)
	state.nameTunnel("203.0.113.7:443", "203.0.113.7", 1)

	hosts := map[string]bool{}
	for _, destination := range state.recorder.result(Observation{}).Destinations {
		hosts[destination.Host] = true
	}
	if len(hosts) != 2 || !hosts["203.0.113.7"] || !hosts["api.example"] {
		t.Fatalf("hosts = %v, want both tunnels unchanged", hosts)
	}

	state.nameTunnel("203.0.113.7:443", "named.example", 1)
	destinations := state.recorder.result(Observation{}).Destinations
	if destinationByHost(t, destinations, "named.example").IP != "203.0.113.7" {
		t.Errorf("destinations = %+v, want the IP tunnel named named.example", destinations)
	}
}

func TestProxyConnectIPHostRecordsIP(t *testing.T) {
	state := &proxyState{recorder: new(recorder)}

	state.observeConnect("203.0.113.7:443", 1)

	destinations := state.recorder.result(Observation{}).Destinations
	if len(destinations) != 1 {
		t.Fatalf("destinations = %+v, want one", destinations)
	}
	if destinations[0].Host != "203.0.113.7" {
		t.Errorf("host = %q, want 203.0.113.7", destinations[0].Host)
	}
	if destinations[0].IP != "203.0.113.7" {
		t.Errorf("ip = %q, want the literal target 203.0.113.7", destinations[0].IP)
	}
}

// Two CONNECT tunnels to one host on different ports are two destinations: the
// port is part of the identity, so neither entry's port is overwritten and each
// keeps its own count.
func TestProxyConnectTunnelsOnDifferentPortsStayDistinct(t *testing.T) {
	state := &proxyState{recorder: new(recorder)}

	state.observeConnect("api.example:443", 1)
	state.observeConnect("api.example:8443", 2)

	destinations := state.recorder.result(Observation{}).Destinations
	if len(destinations) != 2 {
		t.Fatalf("destinations = %+v, want two (one per port)", destinations)
	}
	if destinations[0].Port != 443 || destinations[1].Port != 8443 {
		t.Errorf("ports = %d, %d, want 443 then 8443", destinations[0].Port, destinations[1].Port)
	}
	for _, destination := range destinations {
		if destination.Count != 1 {
			t.Errorf("count = %d for %+v, want 1", destination.Count, destination)
		}
	}
}

// A nil response is a round-trip failure already recorded as a denial, so the
// response hook must not also mark its destination successful.
func TestOnResponseNilDoesNotMarkDestination(t *testing.T) {
	state := &proxyState{recorder: new(recorder)}
	destination := &Destination{}
	ctx := &goproxy.ProxyCtx{UserData: destination}

	if got := state.onResponse(nil, ctx); got != nil {
		t.Fatalf("onResponse(nil) = %v, want nil", got)
	}
	if destination.Success {
		t.Error("a nil response marked the destination successful")
	}
}

// Stop closes the proxy's listener, so a learning session's proxy does not keep
// accepting connections after teardown. Serve closes a listener it has not yet
// registered when it observes the shutdown, so allow a brief window for that
// goroutine to run before declaring the listener still open.
func TestStopClosesProxyListener(t *testing.T) {
	handle, err := Start("127.0.0.1", false, nil)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	handle.Stop()

	deadline := time.Now().Add(time.Second)
	for {
		conn, err := net.DialTimeout(
			"tcp",
			handle.Addr,
			time.Second,
		) //testenv:allow the Stop test dials the just-closed loopback listener to prove it refuses
		if err != nil {
			return
		}
		conn.Close()
		if time.Now().After(deadline) {
			t.Fatalf("the proxy still accepts connections at %s after Stop", handle.Addr)
		}
		time.Sleep(10 * time.Millisecond) //testenv:allow a negative assertion: the proxy must accept nothing after Stop
	}
}

func openProxyTunnel(t *testing.T, handle Handle, target string) net.Conn {
	t.Helper()
	//testenv:allow the test dials only the proxy's freshly bound loopback listener
	connection, err := net.DialTimeout("tcp", handle.Addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	if err := connection.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(connection, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(connection), nil)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT response = %v, %v", response, err)
	}
	return connection
}

func TestStopClosesAnEstablishedTunnelAndFreezesObservation(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	handle, err := Start("127.0.0.1", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Stop()
	target := strings.TrimPrefix(upstream.URL, "https://")
	connection := openProxyTunnel(t, handle, target)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(handle.CAPEM()))
	secure := tls.Client(connection, &tls.Config{RootCAs: pool, ServerName: "localhost", MinVersion: tls.VersionTLS12})
	if err := secure.Handshake(); err != nil {
		t.Fatal(err)
	}

	first := handle.Stop()
	_, writeErr := io.WriteString(secure, "GET /after-stop HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
	if first.ProxyWarnings != 0 {
		t.Errorf("Stop turned a healthy idle tunnel into a proxy problem: %+v", first)
	}
	if writeErr == nil {
		if response, err := http.ReadResponse(bufio.NewReader(secure), nil); err == nil {
			_ = response.Body.Close()
			t.Errorf("the stopped proxy still served a request: %s", response.Status)
		}
	}
	if second := handle.Stop(); !reflect.DeepEqual(first, second) {
		t.Errorf("Stop changed its snapshot: first=%+v second=%+v", first, second)
	}
	results := make(chan Observation, 4)
	for range 4 {
		go func() { results <- handle.Stop() }()
	}
	for range 4 {
		if result := <-results; !reflect.DeepEqual(first, result) {
			t.Errorf("concurrent Stop returned a different snapshot: %+v", result)
		}
	}
}

func TestStopWaitsForPendingHandshakeDiagnostics(t *testing.T) {
	handle, err := Start("127.0.0.1", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	proxy := handle.state.server.Handler.(proxyHandler).Handler.(*goproxy.ProxyHttpServer)
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer func() { unblock(); handle.Stop() }()
	recordFailure := proxy.TLSHandshakeErrorHandler
	proxy.TLSHandshakeErrorHandler = func(target string, err error, ctx *goproxy.ProxyCtx) {
		close(started)
		<-release
		recordFailure(target, err, ctx)
	}
	connection := openProxyTunnel(t, handle, "127.0.0.1:443")
	secure := tls.Client(connection, &tls.Config{ServerName: "localhost", MinVersion: tls.VersionTLS12})
	if err := secure.Handshake(); err == nil {
		t.Fatal("an untrusted client unexpectedly accepted the proxy CA")
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the failed handshake never reached the handshake error handler")
	}
	stopped := make(chan Observation, 1)
	go func() { stopped <- handle.Stop() }()
	select {
	case result := <-stopped:
		unblock()
		t.Fatalf("Stop returned before pending handshake diagnostics: %+v", result)
	case <-time.After(50 * time.Millisecond):
	}
	unblock()
	select {
	case observation := <-stopped:
		if observation.ProxyWarnings != 1 || destinationFor(t, observation.Destinations, ConnectProtocol).Failed != 1 {
			t.Errorf("Stop lost the pending handshake: %+v", observation)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not complete after the handshake diagnostic was released")
	}
}

func TestStopClosesADirectWebSocketUpgrade(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		connection, buffered, err := writer.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer connection.Close()
		_, _ = buffered.WriteString(
			"HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n",
		)
		_ = buffered.Flush()
		_, _ = io.Copy(connection, buffered)
	}))
	defer upstream.Close()
	handle, err := Start("127.0.0.1", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	//testenv:allow the test dials its own loopback proxy to exercise a direct WebSocket upgrade
	connection, err := net.DialTimeout("tcp", handle.Addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
	_, err = io.WriteString(connection, "GET "+upstream.URL+"/socket HTTP/1.1\r\nHost: "+
		strings.TrimPrefix(upstream.URL, "http://")+"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, nil)
	if err != nil || response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade response = %v, %v", response, err)
	}
	if _, err := io.WriteString(connection, "ping"); err != nil {
		t.Fatal(err)
	}
	echo := make([]byte, 4)
	if _, err := io.ReadFull(reader, echo); err != nil || string(echo) != "ping" {
		t.Fatalf("upgrade relay = %q, %v", echo, err)
	}
	stopped := make(chan Observation, 1)
	go func() { stopped <- handle.Stop() }()
	select {
	case first := <-stopped:
		if second := handle.Stop(); !reflect.DeepEqual(first, second) {
			t.Errorf("Stop changed its WebSocket snapshot: first=%+v second=%+v", first, second)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop did not join the direct WebSocket upgrade")
	}
}

func TestDirectUpgradeRelaysTheReplyAfterTheClientHalfCloses(t *testing.T) {
	for _, protocol := range upgradeProtocols {
		t.Run(protocol, func(t *testing.T) { assertDirectUpgradeRelaysTheReplyAfterTheClientHalfCloses(t, protocol) })
	}
}

// assertDirectUpgradeRelaysTheReplyAfterTheClientHalfCloses drives an upstream
// that answers only once the client's stream ends, so the relay must forward
// the client's half-close and keep the reverse direction open.
func assertDirectUpgradeRelaysTheReplyAfterTheClientHalfCloses(t *testing.T, protocol string) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		connection, buffered, err := writer.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer connection.Close()
		_, _ = buffered.WriteString(
			"HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + protocol + "\r\n\r\n",
		)
		_ = buffered.Flush()
		request, _ := io.ReadAll(buffered)
		_, _ = connection.Write(append([]byte("reply to "), request...))
	}))
	defer upstream.Close()
	handle, err := Start("127.0.0.1", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Stop()
	//testenv:allow the test dials its own freshly bound loopback proxy
	connection, err := net.DialTimeout("tcp", handle.Addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
	_, err = io.WriteString(connection, "GET "+upstream.URL+"/socket HTTP/1.1\r\nHost: "+
		strings.TrimPrefix(upstream.URL, "http://")+"\r\nConnection: Upgrade\r\nUpgrade: "+protocol+"\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, nil)
	if err != nil || response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade response = %v, %v", response, err)
	}
	if _, err := io.WriteString(connection, "ping"); err != nil {
		t.Fatal(err)
	}
	if err := connection.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}

	reply, err := io.ReadAll(reader)
	if err != nil || string(reply) != "reply to ping" {
		t.Errorf("reply after the client's half-close = %q, %v, want %q", reply, err, "reply to ping")
	}
}

type gatedCopyLogger struct {
	next    goproxy.Logger
	started chan struct{}
	release <-chan struct{}
	once    *sync.Once
}

func (l gatedCopyLogger) Printf(format string, arguments ...any) {
	if format == upgradeCopyWarning {
		l.once.Do(func() {
			close(l.started)
			<-l.release
		})
	}
	l.next.Printf(format, arguments...)
}

// upgradeProtocols are the Upgrade tokens the relay tracks alike: goproxy
// relays every valid 101, not only a WebSocket's.
var upgradeProtocols = []string{"websocket", "example-protocol"}

func TestStopWaitsForADirectUpgradeResetWarning(t *testing.T) {
	for _, protocol := range upgradeProtocols {
		t.Run(protocol, func(t *testing.T) { assertStopWaitsForADirectUpgradeResetWarning(t, protocol) })
	}
}

func assertStopWaitsForADirectUpgradeResetWarning(t *testing.T, protocol string) {
	t.Helper()
	upgraded := make(chan struct{})
	reset := make(chan struct{})
	var resetOnce sync.Once
	triggerReset := func() { resetOnce.Do(func() { close(reset) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		connection, buffered, err := writer.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = buffered.WriteString(
			"HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + protocol + "\r\n\r\n",
		)
		_ = buffered.Flush()
		close(upgraded)
		<-reset
		if tcpConnection, ok := connection.(*net.TCPConn); ok {
			_ = tcpConnection.SetLinger(0)
		}
		_ = connection.Close()
	}))
	defer upstream.Close()
	defer triggerReset()
	logPath := filepath.Join(t.TempDir(), "proxy.log")
	handle, err := Start("127.0.0.1", false, func() (*os.File, error) {
		return os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Stop()
	proxy := handle.state.server.Handler.(proxyHandler).Handler.(*goproxy.ProxyHttpServer)
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblockLogger := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblockLogger()
	proxy.Logger = gatedCopyLogger{next: proxy.Logger, started: started, release: release, once: new(sync.Once)}

	//testenv:allow the test dials its own freshly bound loopback proxy
	client, err := net.DialTimeout("tcp", handle.Addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	_, err = io.WriteString(client, "GET "+upstream.URL+"/socket HTTP/1.1\r\nHost: "+
		strings.TrimPrefix(upstream.URL, "http://")+"\r\nConnection: Upgrade\r\nUpgrade: "+protocol+"\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil || response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade response = %v, %v", response, err)
	}
	select {
	case <-upgraded:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream did not establish the upgrade")
	}
	triggerReset()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream reset did not reach goproxy's relay warning")
	}

	stopped := make(chan Observation, 1)
	go func() { stopped <- handle.Stop() }()
	select {
	case observation := <-stopped:
		unblockLogger()
		t.Fatalf("Stop returned before the reset warning was recorded: %+v", observation)
	case <-time.After(50 * time.Millisecond):
	}
	unblockLogger()
	select {
	case observation := <-stopped:
		if observation.ProxyWarnings == 0 || observation.ProxyLog != logPath {
			t.Errorf("Stop observation = %+v, want the reset warning and its log", observation)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not finish after recording the reset warning")
	}
}

func assertOnResponseLeavesUntrackedUpgradeResponsesUnchanged(t *testing.T) {
	t.Helper()
	response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header)}
	if got := (&proxyState{}).onResponse(response, &goproxy.ProxyCtx{UserData: &Destination{}}); got != response {
		t.Fatal("onResponse replaced a response without proxy request data")
	}

	destination := &Destination{}
	response = &http.Response{
		StatusCode: http.StatusSwitchingProtocols,
		Header: http.Header{
			"Connection": {"Upgrade"},
			"Upgrade":    {"websocket"},
		},
		Body: io.NopCloser(strings.NewReader("upstream response")),
	}
	state := &proxyState{
		log:         &proxyLog{},
		connections: &proxyConnections{},
	}
	requestData := &proxyRequest{destination: destination, upgrade: true}
	if got := state.onResponse(response, &goproxy.ProxyCtx{UserData: requestData}); got != response {
		t.Fatal("onResponse replaced an upgrade response without a read-write body")
	}
	if !destination.Success {
		t.Error("an upstream upgrade response did not mark the destination successful")
	}
}

func assertOnResponseRejectsAnUntrackableUpgrade(t *testing.T) {
	t.Helper()
	upstream, peer := net.Pipe()
	defer peer.Close()
	destination := &Destination{}
	response := &http.Response{
		Status:     "101 Switching Protocols",
		StatusCode: http.StatusSwitchingProtocols,
		Header: http.Header{
			"Connection": {"Upgrade"},
			"Upgrade":    {"websocket"},
		},
		Body: upstream,
	}
	state := &proxyState{
		log:         &proxyLog{},
		connections: &proxyConnections{stopping: true},
	}
	requestData := &proxyRequest{
		destination:   destination,
		upgrade:       true,
		sessionID:     7,
		remoteAddress: "pipe",
	}

	got := state.onResponse(response, &goproxy.ProxyCtx{UserData: requestData})
	if got.StatusCode != http.StatusBadGateway || got.Status != "502 Bad Gateway" {
		t.Fatalf("upgrade response = %q (%d), want 502 Bad Gateway", got.Status, got.StatusCode)
	}
	if got.Header.Get("Connection") != "" || got.Header.Get("Upgrade") != "" || !got.Close {
		t.Errorf(
			"rejected response headers/close = %v/%v, want upgrade headers cleared and connection closed",
			got.Header,
			got.Close,
		)
	}
	body, err := io.ReadAll(got.Body)
	if err != nil {
		t.Fatalf("read rejection body: %v", err)
	}
	if string(body) != "observation proxy could not track this upgraded connection\n" {
		t.Errorf("rejection body = %q", body)
	}
	if !destination.Success {
		t.Error("accepted upstream upgrade did not retain its destination success evidence")
	}
}

func TestOnResponseLeavesUntrackedUpgradeResponsesUnchanged(t *testing.T) {
	assertOnResponseLeavesUntrackedUpgradeResponsesUnchanged(t)
}

func TestOnResponseRejectsAnUntrackableUpgrade(t *testing.T) {
	assertOnResponseRejectsAnUntrackableUpgrade(t)
}

func TestIsProtocolUpgradeMatchesTheUpgradesGoproxyRelays(t *testing.T) {
	cases := map[string]struct {
		header http.Header
		want   bool
	}{
		"websocket":             {http.Header{"Connection": {"Upgrade"}, "Upgrade": {"websocket"}}, true},
		"other protocol":        {http.Header{"Connection": {"keep-alive, upgrade"}, "Upgrade": {"h2c"}}, true},
		"later non-empty value": {http.Header{"Connection": {"Upgrade"}, "Upgrade": {" ", "h2c"}}, true},
		"non-canonical key":     {http.Header{"Connection": {"Upgrade"}, "upgrade": {"h2c"}}, true},
		"blank upgrade":         {http.Header{"Connection": {"Upgrade"}, "Upgrade": {"  "}}, false},
		"no upgrade header":     {http.Header{"Connection": {"Upgrade"}}, false},
		"no upgrade token":      {http.Header{"Connection": {"keep-alive"}, "Upgrade": {"websocket"}}, false},
		"no connection header":  {http.Header{"Upgrade": {"websocket"}}, false},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			if got := isProtocolUpgrade(testCase.header); got != testCase.want {
				t.Errorf("isProtocolUpgrade(%v) = %v, want %v", testCase.header, got, testCase.want)
			}
		})
	}
}
