package channel

import (
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
)

// StartObservation binds a proxy and hands back the Observer a run consults. The
// overlay it returns is what makes the session observable: interception forced
// on, the sandbox pointed at our proxy, and the channel CA projected as a path
// the runtime trusts upstream (R1: UpstreamCACerts takes paths, not PEM).
func TestObserverSetCredentialsDelegatesToHandle(t *testing.T) {
	handle := Handle{state: &proxyState{}}
	observer := observer{handle: handle, overlay: network.Policy{}}
	observer.SetCredentials([]CredentialIdentity{{
		EnvVar: "TOKEN", HeaderFields: []string{"authorization"}, Value: "secret", Placeholder: "${TOKEN}",
	}})
	handle.state.mu.Lock()
	got := handle.state.credentials
	handle.state.mu.Unlock()
	if len(got) != 1 || got[0].EnvVar != "TOKEN" {
		t.Fatalf("observer credentials = %+v, want TOKEN", got)
	}
}

func TestObserverSetHomeKeysDelegatesToHandle(t *testing.T) {
	handle := Handle{state: &proxyState{}}
	observer := observer{handle: handle, overlay: network.Policy{}}
	observer.SetHomeKeys(func() []CredentialIdentity {
		return []CredentialIdentity{{EnvVar: "OPENROUTER_API_KEY", Value: "home-key-value"}}
	})
	handle.state.mu.Lock()
	lookup := handle.state.homeKeys
	handle.state.mu.Unlock()
	if lookup == nil {
		t.Fatal("observer installed no home key lookup")
	}
	if got := lookup(); len(got) != 1 || got[0].EnvVar != "OPENROUTER_API_KEY" {
		t.Fatalf("home key lookup = %+v, want OPENROUTER_API_KEY", got)
	}
}

func TestStartObservation(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	base := network.Policy{Profiles: []network.Profile{network.ProfileNone}}

	const bindHost = "127.0.0.1"
	observer, err := StartObservation(bindHost, base, time.Unix(1, 0))
	if err != nil {
		t.Fatalf("StartObservation: %v", err)
	}
	defer observer.Stop()

	overlay := observer.Overlay()

	if overlay.InterceptTLS != network.InterceptOn {
		t.Errorf("overlay InterceptTLS = %q, want %q", overlay.InterceptTLS, network.InterceptOn)
	}
	if overlay.Proxy.Protocol != network.ProxyHTTPConnect {
		t.Errorf("overlay proxy protocol = %q, want %q", overlay.Proxy.Protocol, network.ProxyHTTPConnect)
	}
	assertProxyAddress(t, overlay.Proxy.Address, bindHost)

	certs := overlay.UpstreamCACerts()
	if len(certs) == 0 {
		t.Fatal("overlay carries no upstream CA paths, want the channel CA file")
	}
	for _, path := range certs {
		if !strings.Contains(path, ".pem") {
			t.Errorf("UpstreamCACerts entry %q does not look like a CA bundle path", path)
		}
	}

	if overlay.Fingerprint() == base.Fingerprint() {
		t.Error("the overlay must change the fingerprint, so the VM is recreated for a learning session")
	}
}

// StartObservation forwards network.observe.skip-upstream-verify to the proxy's
// origin transport: with it set, a self-signed upstream round-trips through the
// channel; without it, the same upstream is rejected.
func TestStartObservationForwardsSkipUpstreamVerify(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	cases := []struct {
		name               string
		skipUpstreamVerify bool
		wantServed         bool
	}{
		{name: "verify by default", skipUpstreamVerify: false, wantServed: false},
		{name: "skip when configured", skipUpstreamVerify: true, wantServed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			observer, err := StartObservation("127.0.0.1", network.Policy{
				Profiles: []network.Profile{network.ProfileNone},
				Observe:  network.ObserveConfig{SkipUpstreamVerify: tc.skipUpstreamVerify},
			}, time.Unix(1, 0))
			if err != nil {
				t.Fatalf("StartObservation: %v", err)
			}
			defer observer.Stop()

			served := requestThroughObserver(t, observer, upstream.URL)
			if served != tc.wantServed {
				t.Errorf("upstream served = %v, want %v", served, tc.wantServed)
			}
		})
	}
}

func TestStartObservationSendsPlainHTTPThroughConfiguredProxyInAbsoluteForm(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	const (
		passwordEnv   = "AGENTS_SANDBOX_TEST_PROXY_PASSWORD"
		password      = "proxy-password"
		proxyUsername = "proxy-user"
		targetURL     = "http://127.0.0.1:1/observed"
	)
	t.Setenv(passwordEnv, password)

	type outboundProxyRequest struct {
		method             string
		requestURI         string
		host               string
		proxyAuthorization string
	}
	requests := make(chan outboundProxyRequest, 1)
	outboundProxy := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests <- outboundProxyRequest{
			method:             request.Method,
			requestURI:         request.RequestURI,
			host:               request.Host,
			proxyAuthorization: request.Header.Get("Proxy-Authorization"),
		}
		writer.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer outboundProxy.Close()
	proxyURL, err := url.Parse(outboundProxy.URL)
	if err != nil {
		t.Fatalf("parse outbound proxy URL: %v", err)
	}

	observation, err := StartObservation("127.0.0.1", network.Policy{
		Profiles: []network.Profile{network.ProfileNone},
		Proxy: network.Proxy{
			Protocol:    network.ProxyHTTPConnect,
			Address:     proxyURL.Host,
			Username:    proxyUsername,
			PasswordEnv: passwordEnv,
		},
	}, time.Unix(1, 0))
	if err != nil {
		t.Fatalf("StartObservation: %v", err)
	}
	defer observation.Stop()

	concrete := observation.(observer)
	response, err := proxyClient(t, concrete.handle).Get(targetURL)
	if err != nil {
		t.Fatalf("request through observation proxy: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf(
			"response status = %d, want %d from the configured proxy",
			response.StatusCode,
			http.StatusMethodNotAllowed,
		)
	}
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read configured proxy response: %v", err)
	}
	if len(responseBody) != 0 {
		t.Errorf("configured proxy response body = %q, want empty", responseBody)
	}

	proxyRequest := <-requests
	if proxyRequest.method != http.MethodGet {
		t.Errorf("configured proxy method = %q, want GET", proxyRequest.method)
	}
	if proxyRequest.requestURI != targetURL {
		t.Errorf("configured proxy request URI = %q, want absolute form %q", proxyRequest.requestURI, targetURL)
	}
	if proxyRequest.host != "127.0.0.1:1" {
		t.Errorf("configured proxy host = %q, want 127.0.0.1:1", proxyRequest.host)
	}
	wantAuthorization := "Basic " + base64.StdEncoding.EncodeToString([]byte(proxyUsername+":"+password))
	if proxyRequest.proxyAuthorization != wantAuthorization {
		t.Error("configured proxy request did not carry the configured credentials")
	}
}

func TestStartObservationForwardsInterceptedHTTPSThroughConfiguredProxy(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	const (
		passwordEnv   = "AGENTS_SANDBOX_TEST_PROXY_PASSWORD"
		password      = "proxy-password"
		proxyUsername = "proxy-user"
	)
	t.Setenv(passwordEnv, password)

	upstream := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Connection", "close")
		writer.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	type proxyExchange struct {
		method        string
		target        string
		authorization string
		err           error
	}
	exchanges := make(chan proxyExchange, 1)
	outboundProxy := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		hijacker, ok := writer.(http.Hijacker)
		if !ok {
			exchanges <- proxyExchange{err: io.ErrUnexpectedEOF}
			return
		}
		client, buffered, err := hijacker.Hijack()
		if err != nil {
			exchanges <- proxyExchange{err: err}
			return
		}
		defer client.Close()

		//testenv:allow the fake proxy tunnels to an in-process TLS upstream
		upstreamConnection, err := net.Dial("tcp", request.Host)
		if err != nil {
			exchanges <- proxyExchange{err: err}
			return
		}
		defer upstreamConnection.Close()
		exchanges <- proxyExchange{
			method:        request.Method,
			target:        request.Host,
			authorization: request.Header.Get("Proxy-Authorization"),
		}

		if _, err := buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		if err := buffered.Flush(); err != nil {
			return
		}
		go func() { _, _ = io.Copy(upstreamConnection, buffered.Reader) }()
		_, _ = io.Copy(client, upstreamConnection)
	}))
	defer outboundProxy.Close()

	proxyURL, err := url.Parse(outboundProxy.URL)
	if err != nil {
		t.Fatalf("parse outbound proxy URL: %v", err)
	}
	observer, err := StartObservation("127.0.0.1", network.Policy{
		Profiles: []network.Profile{network.ProfileNone},
		Observe:  network.ObserveConfig{SkipUpstreamVerify: true},
		Proxy: network.Proxy{
			Protocol:    network.ProxyHTTPConnect,
			Address:     proxyURL.Host,
			Username:    proxyUsername,
			PasswordEnv: passwordEnv,
		},
	}, time.Unix(1, 0))
	if err != nil {
		t.Fatalf("StartObservation: %v", err)
	}
	defer observer.Stop()

	if !requestThroughObserver(t, observer, upstream.URL) {
		t.Fatal("intercepted HTTPS request through observation proxy failed")
	}

	var exchange proxyExchange
	select {
	case exchange = <-exchanges:
	default:
		t.Fatal("configured outbound proxy received no CONNECT request")
	}
	if exchange.err != nil {
		t.Fatalf("configured proxy exchange failed: %v", exchange.err)
	}
	if exchange.method != http.MethodConnect {
		t.Errorf("configured proxy method = %q, want CONNECT", exchange.method)
	}
	if exchange.target != strings.TrimPrefix(upstream.URL, "https://") {
		t.Errorf("configured proxy CONNECT target = %q, want upstream host", exchange.target)
	}
	wantAuthorization := "Basic " + base64.StdEncoding.EncodeToString([]byte(proxyUsername+":"+password))
	if exchange.authorization != wantAuthorization {
		t.Error("configured proxy CONNECT did not carry the configured credentials")
	}
}

func TestStartObservationRequiresConfiguredProxyPassword(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const passwordEnv = "AGENTS_SANDBOX_TEST_UNSET_PROXY_PASSWORD"
	t.Setenv(passwordEnv, "temporary-password")
	if err := os.Unsetenv(passwordEnv); err != nil { //testenv:allow this test verifies a missing host proxy password
		t.Fatalf("unset proxy password environment variable: %v", err)
	}

	observer, err := StartObservation("127.0.0.1", network.Policy{
		Profiles: []network.Profile{network.ProfileNone},
		Proxy: network.Proxy{
			Protocol:    network.ProxyHTTPConnect,
			Address:     "127.0.0.1:3128",
			Username:    "proxy-user",
			PasswordEnv: passwordEnv,
		},
	}, time.Unix(1, 0))
	if observer != nil {
		observer.Stop()
		t.Fatal("StartObservation returned an observer without the configured proxy password")
	}
	if err == nil || err.Error() != "network.proxy password environment variable is not set" {
		t.Fatalf("StartObservation error = %v, want a fixed missing-password message", err)
	}
	if strings.Contains(err.Error(), passwordEnv) {
		t.Errorf("StartObservation error exposed the configured environment variable name: %v", err)
	}
}

func TestStartObservationDoesNotExposeConfiguredProxyCredentials(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		passwordEnv   = "AGENTS_SANDBOX_TEST_PROXY_PASSWORD"
		password      = "proxy-password"
		proxyUsername = "proxy-user"
	)
	t.Setenv(passwordEnv, password)

	observationProxy, err := StartObservation("127.0.0.1", network.Policy{
		Profiles: []network.Profile{network.ProfileNone},
		Proxy: network.Proxy{
			Protocol:    network.ProxyHTTPConnect,
			Address:     net.JoinHostPort("127.0.0.1", unusedLoopbackPort(t)),
			Username:    proxyUsername,
			PasswordEnv: passwordEnv,
		},
	}, time.Unix(1, 0))
	if err != nil {
		t.Fatalf("StartObservation: %v", err)
	}
	defer observationProxy.Stop()

	concrete := observationProxy.(observer)
	encodedCredentials := base64.StdEncoding.EncodeToString([]byte(proxyUsername + ":" + password))
	credentials := []string{proxyUsername, password, encodedCredentials}
	response, requestErr := proxyClient(t, concrete.handle).Get("http://target.example/observed")
	if requestErr != nil {
		assertNoProxyCredentials(t, "request error", requestErr.Error(), credentials...)
	} else {
		responseBody, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if readErr != nil {
			t.Errorf("read error response: %v", readErr)
		}
		if !strings.Contains(string(responseBody), errConfiguredProxyRequest.Error()) {
			t.Errorf("guest-facing proxy error = %q, want the fixed upstream failure message", responseBody)
		}
		assertNoProxyCredentials(t, "proxy error response", string(responseBody), credentials...)
	}

	observation := observationProxy.Stop()
	if observation.ProxyLog != "" {
		logContents, err := os.ReadFile(observation.ProxyLog)
		if err != nil {
			t.Errorf("read proxy log: %v", err)
		} else {
			assertNoProxyCredentials(t, "proxy log", string(logContents), credentials...)
		}
	}
}

func TestStartObservationRedactsConfiguredProxyCONNECTFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	const (
		passwordEnv   = "AGENTS_SANDBOX_TEST_PROXY_PASSWORD"
		password      = "proxy-password"
		proxyUsername = "proxy-user"
		proxyResponse = "private proxy response text"
	)
	t.Setenv(passwordEnv, password)

	type outboundProxyRequest struct {
		method             string
		proxyAuthorization string
	}
	requests := make(chan outboundProxyRequest, 1)
	outboundProxy := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests <- outboundProxyRequest{
			method:             request.Method,
			proxyAuthorization: request.Header.Get("Proxy-Authorization"),
		}
		writer.Header().Set("Proxy-Authenticate", `Basic realm="`+proxyResponse+`"`)
		writer.WriteHeader(http.StatusProxyAuthRequired)
		_, _ = io.WriteString(writer, proxyResponse)
	}))
	defer outboundProxy.Close()
	proxyURL, err := url.Parse(outboundProxy.URL)
	if err != nil {
		t.Fatalf("parse outbound proxy URL: %v", err)
	}

	observation, err := StartObservation("127.0.0.1", network.Policy{
		Profiles: []network.Profile{network.ProfileNone},
		Proxy: network.Proxy{
			Protocol:    network.ProxyHTTPConnect,
			Address:     proxyURL.Host,
			Username:    proxyUsername,
			PasswordEnv: passwordEnv,
		},
	}, time.Unix(1, 0))
	if err != nil {
		t.Fatalf("StartObservation: %v", err)
	}
	defer observation.Stop()

	concrete := observation.(observer)
	response, err := proxyClient(t, concrete.handle).Get("https://target.example/observed")
	if err == nil {
		if response != nil {
			_ = response.Body.Close()
		}
		t.Fatal("request through observation proxy succeeded after the configured proxy rejected CONNECT")
	}
	responseText := err.Error()
	for _, sensitiveText := range []string{
		proxyUsername,
		password,
		base64.StdEncoding.EncodeToString([]byte(proxyUsername + ":" + password)),
		proxyResponse,
	} {
		if strings.Contains(responseText, sensitiveText) {
			t.Errorf("guest-facing proxy error exposed sensitive text %q", sensitiveText)
		}
	}
	var proxyRequest outboundProxyRequest
	select {
	case proxyRequest = <-requests:
	case <-time.After(5 * time.Second):
		t.Fatal("configured proxy received no CONNECT request")
	}
	if proxyRequest.method != http.MethodConnect {
		t.Errorf("configured proxy method = %q, want CONNECT", proxyRequest.method)
	}
	wantAuthorization := "Basic " + base64.StdEncoding.EncodeToString([]byte(proxyUsername+":"+password))
	if proxyRequest.proxyAuthorization != wantAuthorization {
		t.Error("configured proxy CONNECT did not carry the configured credentials")
	}
}

func TestStartObservationReplacesConfiguredProxy407Body(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	const (
		passwordEnv           = "AGENTS_SANDBOX_TEST_PROXY_PASSWORD"
		password              = "proxy-password"
		proxyUsername         = "proxy-user"
		proxyResponse         = "private proxy response text"
		destinationCredential = "destination-secret"
	)
	t.Setenv(passwordEnv, password)

	type outboundProxyRequest struct {
		method             string
		requestURI         string
		proxyAuthorization string
	}
	requests := make(chan outboundProxyRequest, 1)
	outboundProxy := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests <- outboundProxyRequest{
			method:             request.Method,
			requestURI:         request.RequestURI,
			proxyAuthorization: request.Header.Get("Proxy-Authorization"),
		}
		writer.Header().Set("Proxy-Authenticate", `Basic realm="`+proxyResponse+`"`)
		writer.Header().Set("X-Proxy-Details", proxyResponse)
		writer.WriteHeader(http.StatusProxyAuthRequired)
		_, _ = io.WriteString(writer, proxyResponse+" "+proxyUsername+" "+password)
	}))
	defer outboundProxy.Close()
	proxyURL, err := url.Parse(outboundProxy.URL)
	if err != nil {
		t.Fatalf("parse outbound proxy URL: %v", err)
	}

	observation, err := StartObservation("127.0.0.1", network.Policy{
		Profiles: []network.Profile{network.ProfileNone},
		Proxy: network.Proxy{
			Protocol:    network.ProxyHTTPConnect,
			Address:     proxyURL.Host,
			Username:    proxyUsername,
			PasswordEnv: passwordEnv,
		},
	}, time.Unix(1, 0))
	if err != nil {
		t.Fatalf("StartObservation: %v", err)
	}
	defer observation.Stop()

	concrete := observation.(observer)
	concrete.handle.SetCredentials([]CredentialIdentity{{EnvVar: "TARGET_KEY", Value: destinationCredential}})
	request, err := http.NewRequest(http.MethodGet, "http://target.example/observed", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+destinationCredential)
	response, err := proxyClient(t, concrete.handle).Do(request)
	if err != nil {
		t.Fatalf("request through observation proxy: %v", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read proxy authentication response: %v", err)
	}
	if response.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("response status = %d, want %d", response.StatusCode, http.StatusProxyAuthRequired)
	}
	const wantBody = "observation proxy: configured proxy authentication failed\n"
	if string(responseBody) != wantBody {
		t.Errorf("guest-facing 407 body = %q, want fixed body %q", responseBody, wantBody)
	}
	if response.Header.Get("Proxy-Authenticate") != "" {
		t.Error("guest-facing 407 included the proxy's Proxy-Authenticate header")
	}
	if response.Header.Get("X-Proxy-Details") != "" {
		t.Error("guest-facing 407 included a proxy response header")
	}
	responseText := response.Status + "\n" + strings.Join(response.Header.Values("Proxy-Authenticate"), "\n") +
		strings.Join(response.Header.Values("X-Proxy-Details"), "\n") + string(responseBody)
	for _, sensitiveText := range []string{
		proxyUsername,
		password,
		proxyResponse,
	} {
		if strings.Contains(responseText, sensitiveText) {
			t.Errorf("guest-facing 407 exposed proxy text %q", sensitiveText)
		}
	}

	proxyRequest := <-requests
	if proxyRequest.method != http.MethodGet || proxyRequest.requestURI != "http://target.example/observed" {
		t.Errorf(
			"configured proxy request = %s %q, want GET in absolute form",
			proxyRequest.method,
			proxyRequest.requestURI,
		)
	}
	wantAuthorization := "Basic " + base64.StdEncoding.EncodeToString([]byte(proxyUsername+":"+password))
	if proxyRequest.proxyAuthorization != wantAuthorization {
		t.Error("configured proxy request did not carry the configured credentials")
	}

	result := observation.Stop()
	if len(result.Attribution) != 0 {
		t.Errorf("407 response attribution = %+v, want none because the target did not answer", result.Attribution)
	}
	destination := destinationByHost(t, result.Destinations, "target.example")
	if destination.Success || !destination.Denied {
		t.Errorf("407 destination = %+v, want denied and unsuccessful", destination)
	}
}

func TestStartObservationPreservesOrigin407WithoutConfiguredProxy(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	const originResponse = "origin proxy authentication response"
	origin := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("X-Origin-Details", originResponse)
		writer.WriteHeader(http.StatusProxyAuthRequired)
		_, _ = io.WriteString(writer, originResponse)
	}))
	defer origin.Close()

	observation, err := StartObservation("127.0.0.1", network.Policy{
		Profiles: []network.Profile{network.ProfileNone},
	}, time.Unix(1, 0))
	if err != nil {
		t.Fatalf("StartObservation: %v", err)
	}
	defer observation.Stop()

	concrete := observation.(observer)
	response, err := proxyClient(t, concrete.handle).Get(origin.URL)
	if err != nil {
		t.Fatalf("request through observation proxy: %v", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read origin response: %v", err)
	}
	if response.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("response status = %d, want %d", response.StatusCode, http.StatusProxyAuthRequired)
	}
	if string(responseBody) != originResponse || response.Header.Get("X-Origin-Details") != originResponse {
		t.Errorf("origin 407 was altered: body=%q header=%q", responseBody, response.Header.Get("X-Origin-Details"))
	}
}

func assertNoProxyCredentials(t *testing.T, source, value string, credentials ...string) {
	t.Helper()
	for _, credential := range credentials {
		if strings.Contains(value, credential) {
			t.Errorf("%s exposed configured proxy credentials", source)
			return
		}
	}
}

func TestStartObservationRejectsSOCKS4(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const passwordEnv = "AGENTS_SANDBOX_TEST_SOCKS4_PROXY_PASSWORD"
	t.Setenv(passwordEnv, "temporary-password")
	if err := os.Unsetenv(
		passwordEnv,
	); err != nil { //testenv:allow the unsupported-proxy error must precede password lookup
		t.Fatalf("unset proxy password environment variable: %v", err)
	}
	observer, err := StartObservation("127.0.0.1", network.Policy{
		Profiles: []network.Profile{network.ProfileNone},
		Proxy: network.Proxy{
			Protocol:    network.ProxySOCKS4,
			Address:     "127.0.0.1:1080",
			PasswordEnv: passwordEnv,
		},
	}, time.Unix(1, 0))
	if observer != nil {
		observer.Stop()
		t.Fatal("StartObservation returned an observer with a SOCKS4 proxy")
	}
	if err == nil || !strings.Contains(err.Error(), "socks4") ||
		!strings.Contains(err.Error(), "use http-connect or socks5") {
		t.Errorf("StartObservation error = %v, want the unsupported protocol and supported alternative", err)
	}
}

func TestStartObservationRejectsInvalidProxyAndRemovesCAFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	caDirectory := t.TempDir()
	t.Setenv("TMPDIR", caDirectory)

	observer, err := StartObservation("127.0.0.1", network.Policy{
		Proxy: network.Proxy{
			Protocol: network.ProxyProtocol("unknown"),
			Address:  "127.0.0.1:3128",
		},
	}, time.Unix(1, 0))
	if observer != nil {
		observer.Stop()
		t.Fatal("StartObservation returned an observer with an invalid outbound proxy")
	}
	if err == nil || err.Error() != "learn mode observation proxy failed to start" {
		t.Fatalf("StartObservation error = %v, want a fixed proxy startup message", err)
	}
	assertNoCAFiles(t, caDirectory)
}

// requestThroughObserver issues one GET for target through the observer's proxy
// with a client that trusts the channel CA, and reports whether the upstream
// answered with 200.
func requestThroughObserver(t *testing.T, obs Observer, target string) bool {
	t.Helper()

	concrete, ok := obs.(observer)
	if !ok {
		t.Fatalf("obs = %T, want the concrete observer", obs)
	}
	resp, err := proxyClient(t, concrete.handle).Get(target)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// Stop tears the proxy down and returns the artefact, and a second call is a
// no-op that returns the same artefact. The default-verify origin transport
// rejects the self-signed upstream, so the artefact carries a proxy log; the
// identical-return assertion therefore covers the log path, which a plain-HTTP
// request (no warning) would leave untested.
func TestObserverStopIsIdempotent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	observer, err := StartObservation(
		"127.0.0.1",
		network.Policy{Profiles: []network.Profile{network.ProfileNone}},
		time.Unix(1, 0),
	)
	if err != nil {
		t.Fatalf("StartObservation: %v", err)
	}

	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	if requestThroughObserver(t, observer, upstream.URL) {
		t.Fatal("the self-signed upstream was served, want the default verification to reject it")
	}

	first := observer.Stop()
	if len(first.Destinations) == 0 {
		t.Fatalf("Stop returned no destinations, want the recorded request: %+v", first)
	}
	if first.ProxyLog == "" || first.ProxyWarnings == 0 {
		t.Fatalf("Stop returned no proxy log, want the rejected upstream's warning: %+v", first)
	}
	second := observer.Stop()
	if diff := cmp.Diff(second, first); diff != "" {
		t.Errorf(
			"second Stop returned a different artefact:\n first %+v\nsecond %+v (-want +got):\n%s",
			first,
			second,
			diff,
		)
	}
	if second.ProxyLog == "" {
		t.Errorf("second Stop cleared ProxyLog: %+v", second)
	}
}

// StartObservation returns a fixed error when startup fails after resolving the
// configured proxy password.
func TestStartObservationSanitizesStartFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		passwordEnv = "AGENTS_SANDBOX_TEST_PROXY_PASSWORD"
		password    = "proxy-password"
	)
	t.Setenv(passwordEnv, password)

	observer, err := StartObservation(
		"[::1]",
		network.Policy{
			Profiles: []network.Profile{network.ProfileNone},
			Proxy: network.Proxy{
				Protocol:    network.ProxyHTTPConnect,
				Address:     "127.0.0.1:3128",
				Username:    "proxy-user",
				PasswordEnv: passwordEnv,
			},
		},
		time.Unix(1, 0),
	)
	if observer != nil {
		observer.Stop()
		t.Fatal("StartObservation returned an observer after a bind failure")
	}
	if err == nil {
		t.Fatal("StartObservation returned no error after a bind failure")
	}
	if err.Error() != "learn mode observation proxy failed to start" {
		t.Fatalf("StartObservation error = %v, want a fixed startup message", err)
	}
	assertNoProxyCredentials(t, "StartObservation error", err.Error(), passwordEnv, password)
}

// assertProxyAddress asserts the overlay's proxy address is a bound host:port on
// the expected bind host.
func assertProxyAddress(t *testing.T, address, bindHost string) {
	t.Helper()

	if address == "" {
		t.Error("overlay proxy address is empty, want the bound proxy address")
		return
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Errorf("split overlay proxy address %q: %v", address, err)
		return
	}
	if host != bindHost {
		t.Errorf("overlay proxy host = %q, want the bind host %q", host, bindHost)
	}
	if port == "" || port == "0" {
		t.Errorf("overlay proxy address = %q, want a bound port", address)
	}
}
