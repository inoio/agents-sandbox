package channel

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elazarl/goproxy"

	"github.com/inoio/agents-sandbox/internal/sandbox/network"
)

// Crypto and CA-file IO seams. Generating an EC key fails when the entropy
// source does not, and the certificate and file operations fail on situations
// (an unsupported template, a full disk) a test's filesystem cannot produce, so
// tests substitute them to exercise the error handling.
var (
	generateECKey     = ecdsa.GenerateKey
	randomSerial      = rand.Int
	createCertificate = x509.CreateCertificate
	parseCertificate  = x509.ParseCertificate
	writeCATempFile   = (*os.File).WriteString
	closeCATempFile   = (*os.File).Close
)

var errRawTunnelUnsupported = errors.New("observation proxy does not forward raw CONNECT tunnels")

var errConfiguredProxyRequest = errors.New("observation proxy upstream request failed")

const proxyAuthenticationFailureBody = "observation proxy: configured proxy authentication failed\n"

const httpScheme = "http"

// credentialHeaderNames are the request headers that can carry a credential, by
// lower-case name. Only their names are ever recorded; their values never leave
// the transport (hub invariant 3).
var credentialHeaderNames = map[string]bool{
	"authorization":  true,
	"x-api-key":      true,
	"api-key":        true,
	"x-goog-api-key": true,
	"cookie":         true,
}

// removedPlaceholder stands in for a placeholder cut from a header value. A
// header value cannot carry a NUL, so it neither matches a secret nor joins the
// text around it into one.
const removedPlaceholder = "\x00"

// minIncidentalValueLength is the shortest secret value recognised in a header
// that neither is a known credential header nor is named by the secret's scope.
// API keys are longer.
const minIncidentalValueLength = 16

// CredentialIdentity is one configured secret as the transport recognises it.
// Empty HeaderFields name no particular header; an empty Value or Placeholder
// matches nothing. Value and Placeholder are compared in flight and never
// recorded.
type CredentialIdentity struct {
	EnvVar       string
	HeaderFields []string
	Value        string
	Placeholder  string
}

// observedCredential is the resolved identity for one credential-bearing header.
// It carries no header value to the recorder or on-disk artefact.
type observedCredential struct {
	HeaderName     string
	EnvVar         string
	SawReal        bool
	SawPlaceholder bool
}

// Handle is a running observation proxy. Addr is the host:port a sandbox's
// proxy setting points at. The CA behind CAPEM and CAFile is the upstream CA the
// runtime must trust under the settled T2 topology.
type Handle struct {
	Addr   string
	caPEM  string
	caFile string
	state  *proxyState
}

// proxyState is a running proxy's mutable state, held behind a pointer so a
// Handle stays copyable: the exported methods use value receivers.
type proxyState struct {
	server   *http.Server
	recorder *recorder
	caFile   string

	log                        *proxyLog
	connections                *proxyConnections
	requestContext             context.Context
	cancelRequests             context.CancelFunc
	transport                  *http.Transport
	httpConnectProxyConfigured bool
	stopOnce                   sync.Once
	observation                Observation

	mu          sync.Mutex
	credentials []CredentialIdentity
	// homeKeys looks up the keys the agent's home holds now; nil when the run
	// has none to resolve.
	homeKeys func() []CredentialIdentity
	stopped  bool
}

type proxyRequest struct {
	destination               *Destination
	proxyAuthenticationFailed bool
	upgrade                   bool
	sessionID                 uint16
	remoteAddress             string
}

// ValidateObservationProxy rejects outbound proxy protocols the observation
// channel cannot carry for a learning session.
func ValidateObservationProxy(outboundProxy network.Proxy) error {
	protocol := network.ProxyProtocol(strings.TrimSpace(string(outboundProxy.Protocol)))
	if protocol != network.ProxySOCKS4 {
		return nil
	}
	return unsupportedObservationProxyError(protocol)
}

func unsupportedObservationProxyError(protocol network.ProxyProtocol) error {
	return fmt.Errorf("learn mode does not support network.proxy protocol %q; use http-connect or socks5", protocol)
}

// configureOutboundProxy configures net/http to use the requested proxy. Ambient
// proxy environment variables are ignored, and the raw CONNECT path always fails
// closed rather than dialing directly.
func configureOutboundProxy(proxy *goproxy.ProxyHttpServer, outboundProxy network.Proxy, password string) error {
	proxy.Tr.Proxy = nil
	proxy.Tr.DialContext = nil
	proxy.ConnectDial = func(string, string) (net.Conn, error) {
		return nil, errRawTunnelUnsupported
	}
	if outboundProxy.Empty() {
		return nil
	}
	protocol := network.ProxyProtocol(strings.TrimSpace(string(outboundProxy.Protocol)))
	if err := ValidateObservationProxy(outboundProxy); err != nil {
		return err
	}
	if err := (network.Policy{Proxy: outboundProxy}).Validate(); err != nil { //nolint:exhaustruct_v5 // only the proxy is validated here
		return err
	}

	proxyScheme := httpScheme
	if protocol == network.ProxySOCKS5 {
		proxyScheme = "socks5"
	}
	proxyURL, err := url.Parse((&url.URL{
		Scheme: proxyScheme,
		Host:   strings.TrimSpace(outboundProxy.Address),
	}).String())
	if err != nil {
		return fmt.Errorf("invalid network.proxy address for %s", protocol)
	}
	if outboundProxy.Username != "" {
		proxyURL.User = url.UserPassword(outboundProxy.Username, password)
	}
	proxy.Tr.Proxy = http.ProxyURL(proxyURL)
	return nil
}

func start(
	bindHost string,
	skipUpstreamVerify bool,
	outboundProxy network.Proxy,
	proxyPassword string,
	openLog func() (*os.File, error),
) (Handle, error) {
	if bindHost == "" {
		bindHost = "127.0.0.1"
	}
	ca, caPEM, err := generateCA()
	if err != nil {
		return Handle{}, err
	}
	caFile, err := writeCAFile(caPEM)
	if err != nil {
		return Handle{}, err
	}

	state := new(proxyState)
	state.recorder = new(recorder)
	state.caFile = caFile
	state.requestContext, state.cancelRequests = context.WithCancel(context.Background())
	//exhaustruct:ignore // zero-valued counters and status flags are the initial logger state
	state.log = &proxyLog{
		openLog:            openLog,
		onHandshakeFailure: state.failTunnel,
	}
	observerProxy, err := terminateProxy(ca, state, skipUpstreamVerify, outboundProxy, proxyPassword)
	if err != nil {
		_ = os.Remove(caFile)
		return Handle{}, err
	}
	listener, err := new(net.ListenConfig).Listen(context.Background(), "tcp", net.JoinHostPort(bindHost, "0"))
	if err != nil {
		_ = os.Remove(caFile)
		return Handle{}, err
	}
	//exhaustruct:ignore // accepted connections are registered lazily
	state.connections = &proxyConnections{Listener: listener}
	state.server = &http.Server{
		ConnState: func(connection net.Conn, connState http.ConnState) {
			if tracked, ok := connection.(*proxyConnection); ok {
				tracked.trackHandOver(connState)
			}
		},
		// A defensive ceiling on reading a request's headers; the value is not
		// a contract and a local test server answers before it can fire.
		// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT,ARITHMETIC_BASE reason="a defensive ReadHeaderTimeout cannot be observed by a local test server and the value is not a contract"
		ReadHeaderTimeout: 30 * time.Second,
	}
	state.server.Handler = proxyHandler{Handler: observerProxy}
	go func() {
		_ = state.server.Serve(state.connections)
	}()

	return Handle{
		Addr:   listener.Addr().String(),
		caPEM:  caPEM,
		caFile: caFile,
		state:  state,
	}, nil
}

// terminateProxy builds the goproxy server: it terminates TLS with our CA,
// records every request's destination and credential-bearing header names,
// records success on a response, and records a denial when this proxy's own
// dial to the upstream fails. Under T2 the runtime enforces the guest's egress
// before our proxy is consulted, so a policy-denied destination never reaches
// the request hook at all; the denial this records is our proxy's dial error,
// not a sandbox-policy denial.
func terminateProxy(
	ca tls.Certificate,
	state *proxyState,
	skipUpstreamVerify bool,
	outboundProxy network.Proxy,
	proxyPassword string,
) (*goproxy.ProxyHttpServer, error) {
	proxy := goproxy.NewProxyHttpServer()
	// goproxy's own logger warns unconditionally; route it to the session log
	// so it cannot interleave with the agent's TUI during a learning session.
	proxy.Logger = state.logger()
	proxy.TLSHandshakeErrorHandler = state.logger().handshakeFailed
	// Ignore ambient proxy environment variables; only the configured network
	// proxy is an upstream hop for the observation channel. The transport handles
	// HTTP requests, while raw CONNECT tunnels always fail closed.
	if err := configureOutboundProxy(proxy, outboundProxy, proxyPassword); err != nil {
		return nil, err
	}
	configuredProxyProtocol := network.ProxyProtocol(strings.TrimSpace(string(outboundProxy.Protocol)))
	state.httpConnectProxyConfigured = configuredProxyProtocol == network.ProxyHTTPConnect
	state.transport = proxy.Tr
	// goproxy's origin transport verifies upstream certificates by default;
	// keep that unless the operator opted out for a host whose egress is
	// transparently intercepted. Verification is what stops a forwarded
	// credential reaching an impostor.
	if skipUpstreamVerify {
		//nolint:gosec,exhaustruct_v5 // deliberate opt-out: only InsecureSkipVerify describes the intent, and the rest of the TLS config keeps the library defaults
		proxy.Tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}

	mitm := &goproxy.ConnectAction{
		Action:    goproxy.ConnectMitm,
		Hijack:    nil,
		TLSConfig: mitmTLSConfig(ca, state.nameTunnel),
	}
	proxy.OnRequest().HandleConnect(goproxy.FuncHttpsHandler(
		func(host string, ctx *goproxy.ProxyCtx) (*goproxy.ConnectAction, string) {
			state.observeConnect(host, ctx.Session)
			return mitm, host
		},
	))
	proxy.OnRequest().DoFunc(state.onRequest)
	proxy.OnResponse().DoFunc(state.onResponse)
	return proxy, nil
}

// observeConnect records a CONNECT target as a value-free "connect" destination
// and marks it successful, because the proxy accepts the tunnel. A client that
// pins certificates or speaks a non-HTTP protocol never produces an inner
// request, but the tunnel it opened is still visible. It carries no attribution:
// the request inside the tunnel is never seen (nil header names). A host that
// also terminates appears twice — once here as "connect" and once as its own
// "https" destination with attribution.
func (s *proxyState) observeConnect(host string, session int64) {
	hostname, port := splitHostPort(host)
	ip := ""
	if parsed := net.ParseIP(hostname); parsed != nil {
		// The canonical form, so nameTunnel matches the same address however
		// the client spelled it.
		ip = parsed.String()
		hostname = ip
	}

	s.mu.Lock()
	s.recorder.observeTunnel(session, hostname, ip, port)
	s.mu.Unlock()
}

// nameTunnel records the SNI hostname a client sent through a tunnel it opened
// by IP, so the tunnel is attributed to the host rather than the address. A
// tunnel opened by hostname, or a handshake without SNI, needs no naming.
func (s *proxyState) nameTunnel(connectTarget, serverName string, session int64) {
	targetHost, port := splitHostPort(connectTarget)
	parsed := net.ParseIP(targetHost)
	if serverName == "" || parsed == nil || serverName == parsed.String() {
		return
	}
	connectIP := parsed.String()
	s.mu.Lock()
	s.recorder.nameTunnel(session, connectIP, port, serverName)
	s.mu.Unlock()
}

// proxySessionID returns the 16-bit session number goproxy writes in warnings,
// which the upgrade relay groups use to join a warning to its relay.
func proxySessionID(session int64) uint16 { return uint16(session & 0xFFFF) }

// splitHostPort returns a CONNECT target's host and port, leaving the port zero
// when the target carries none.
func splitHostPort(host string) (string, uint16) {
	hostname, rawPort, err := net.SplitHostPort(host)
	if err != nil {
		return host, 0
	}
	port, err := strconv.ParseUint(rawPort, 10, 16)
	if err != nil {
		// ParseUint returns a clamped maximum on a range error, so the port
		// must be discarded rather than used.
		return hostname, 0
	}
	return hostname, uint16(port)
}

// onRequest records one request's destination and installs a round-trip hook
// that attributes the forwarded credentials once the upstream answers, or records
// a denial when this proxy's own dial to the upstream fails. The request is
// returned unchanged.
func (s *proxyState) onRequest(req *http.Request, ctx *goproxy.ProxyCtx) (*http.Request, *http.Response) {
	host := req.URL.Hostname()
	path := req.URL.Path
	protocol := req.URL.Scheme
	if protocol == "" {
		protocol = httpScheme
	}
	ip := ""
	if parsed := net.ParseIP(host); parsed != nil {
		ip = parsed.String()
	}

	port := requestPort(req.URL)
	s.mu.Lock()
	credentials := s.credentials
	homeKeys := s.homeKeys
	destination := s.recorder.observe(host, ip, path, protocol, port)
	s.mu.Unlock()

	requestData := &proxyRequest{
		destination:               destination,
		proxyAuthenticationFailed: false,
		upgrade:                   isProtocolUpgrade(req.Header),
		sessionID:                 proxySessionID(ctx.Session),
		remoteAddress:             req.RemoteAddr,
	}
	ctx.UserData = requestData
	ctx.RoundTripper = goproxy.RoundTripperFunc(
		func(roundTripReq *http.Request, roundTripCtx *goproxy.ProxyCtx) (*http.Response, error) {
			if s.requestContext != nil {
				requestContext, cancel := context.WithCancel(roundTripReq.Context())
				stopCancellation := context.AfterFunc(s.requestContext, cancel)
				context.AfterFunc(requestContext, func() { stopCancellation() })
				roundTripReq = roundTripReq.Clone(requestContext)
			}
			// goproxy has removed the hop-by-hop proxy headers by now, so these are
			// the headers the destination receives.
			carried := resolveCredentials(roundTripReq.Header, credentials, homeKeys)
			response, err := roundTripCtx.Proxy.Tr.RoundTrip(roundTripReq)
			configuredProxy := roundTripCtx.Proxy.Tr.Proxy != nil
			proxyAuthenticationFailed := s.httpConnectProxyConfigured &&
				roundTripReq.URL.Scheme == httpScheme && response != nil &&
				response.StatusCode == http.StatusProxyAuthRequired
			if proxyAuthenticationFailed {
				replaceProxyAuthenticationResponse(response)
				requestData.proxyAuthenticationFailed = true
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			switch {
			case proxyAuthenticationFailed:
				s.recorder.deny(host, ip, path, protocol, port)
			case err == nil:
				s.recorder.attribute(host, path, carried)
			case !s.cancelledRequest(err):
				s.recorder.deny(host, ip, path, protocol, port)
			}
			if err != nil && configuredProxy {
				return nil, errConfiguredProxyRequest
			}
			return response, err
		},
	)
	return req, nil
}

func replaceProxyAuthenticationResponse(response *http.Response) *http.Response {
	if response.Body != nil {
		_ = response.Body.Close()
	}
	response.Status = "407 Proxy Authentication Required"
	response.Header = make(http.Header)
	response.Header.Set("Content-Type", "text/plain; charset=utf-8")
	response.Body = io.NopCloser(strings.NewReader(proxyAuthenticationFailureBody))
	response.ContentLength = int64(len(proxyAuthenticationFailureBody))
	response.TransferEncoding = nil
	response.Trailer = nil
	response.Close = true
	return response
}

func (s *proxyState) cancelledRequest(err error) bool {
	return s.requestContext != nil && s.requestContext.Err() != nil && errors.Is(err, context.Canceled)
}

// onResponse marks the destination of a completed request successful. A nil
// response — a round-trip error already recorded as a denial — is returned
// unchanged.
func (s *proxyState) onResponse(resp *http.Response, ctx *goproxy.ProxyCtx) *http.Response {
	if resp == nil {
		return resp
	}
	requestData, ok := ctx.UserData.(*proxyRequest)
	if !ok {
		return resp
	}
	if destination := requestData.destination; destination != nil && !requestData.proxyAuthenticationFailed {
		s.mu.Lock()
		destination.Success = true
		s.mu.Unlock()
	}
	if !requestData.upgrade || resp.StatusCode != http.StatusSwitchingProtocols ||
		!isProtocolUpgrade(resp.Header) {
		return resp
	}
	upstream, ok := resp.Body.(io.ReadWriteCloser)
	if !ok || s.connections == nil || s.log == nil {
		return resp
	}
	relay := newUpgradeRelay(requestData.sessionID, s.log)
	relay.setUpstream(upstream)
	if !s.connections.attachUpgrade(requestData.remoteAddress, relay) {
		relay.shutdown()
		return rejectUntrackableUpgrade(resp)
	}
	resp.Body = trackedUpgradeBody{body: upstream, relay: relay}
	return resp
}

// isProtocolUpgrade matches the upgrades goproxy relays: any non-empty Upgrade
// header with an Upgrade connection token, WebSocket or not.
func isProtocolUpgrade(header http.Header) bool {
	return containsHeaderToken(header, "Connection", "Upgrade") && hasNonEmptyHeader(header, "Upgrade")
}

func hasNonEmptyHeader(header http.Header, name string) bool {
	for key, values := range header {
		if !strings.EqualFold(key, name) {
			continue
		}
		for _, value := range values {
			if strings.TrimSpace(value) != "" {
				return true
			}
		}
	}
	return false
}

func containsHeaderToken(header http.Header, name, want string) bool {
	for key, values := range header {
		if !strings.EqualFold(key, name) {
			continue
		}
		for _, value := range values {
			for token := range strings.SplitSeq(value, ",") {
				if strings.EqualFold(strings.TrimSpace(token), want) {
					return true
				}
			}
		}
	}
	return false
}

func rejectUntrackableUpgrade(response *http.Response) *http.Response {
	const message = "observation proxy could not track this upgraded connection\n"
	if response.Body != nil {
		_ = response.Body.Close()
	}
	response.StatusCode = http.StatusBadGateway
	response.Status = "502 Bad Gateway"
	response.Header.Del("Connection")
	response.Header.Del("Upgrade")
	response.Header.Set("Content-Type", "text/plain; charset=utf-8")
	response.Body = io.NopCloser(strings.NewReader(message))
	response.ContentLength = int64(len(message))
	response.Close = true
	return response
}

// Stop tears the proxy down, removes its CA file, and returns the scrubbed
// artefact. It is idempotent: a second call returns the same artefact.
func (h Handle) Stop() Observation {
	if h.state == nil {
		// gomutants:disable-next-line RETURN_ZERO reason="an empty Observation is the zero value, so zeroing the literal is the identical value"
		//exhaustruct:ignore // the empty handle has no destination, attribution, or diagnostic state
		return Observation{}
	}
	return h.state.stop()
}

// CAPEM returns the PEM-encoded CA certificate the runtime must trust as an
// upstream CA (R1). It is empty only on a zero Handle.
func (h Handle) CAPEM() string { return h.caPEM }

// CAFile returns the path to the 0600 host file holding the CA PEM, because the
// runtime's TLSConfig.UpstreamCACerts takes paths, not PEM contents (R1). Stop
// removes the file.
func (h Handle) CAFile() string { return h.caFile }

// SetCredentials replaces the secret identities the transport can resolve for
// subsequent requests; the caller must not modify them afterwards. It is a no-op
// on a stopped handle.
func (h Handle) SetCredentials(credentials []CredentialIdentity) {
	if h.state == nil {
		return
	}
	h.state.mu.Lock()
	defer h.state.mu.Unlock()
	if !h.state.stopped {
		h.state.credentials = credentials
	}
}

// SetHomeKeys gives the proxy the lookup of the keys the agent's home holds,
// called again for each request whose credential header no configured secret
// resolves: a key stored mid-session is not known when the session starts. It
// is a no-op on a stopped handle.
func (h Handle) SetHomeKeys(lookup func() []CredentialIdentity) {
	if h.state == nil {
		return
	}
	h.state.mu.Lock()
	defer h.state.mu.Unlock()
	if !h.state.stopped {
		h.state.homeKeys = lookup
	}
}

// stop closes the server, removes the CA file, closes the session log, and
// returns the artefact naming the log when it holds anything. It is idempotent.
func (s *proxyState) stop() Observation {
	s.stopOnce.Do(s.finish)
	return s.observation
}

func (s *proxyState) finish() {
	s.mu.Lock()
	s.stopped = true
	s.credentials = nil
	s.homeKeys = nil
	s.mu.Unlock()
	if s.log != nil {
		s.log.beginShutdown()
	}
	if s.connections != nil {
		s.connections.abort()
	}
	if s.cancelRequests != nil {
		s.cancelRequests()
	}
	_ = s.server.Close()
	if s.connections != nil {
		s.connections.wait()
	}
	if s.transport != nil {
		s.transport.CloseIdleConnections()
	}
	var logResult proxyLogResult
	if s.log != nil {
		logResult = s.log.close()
	}
	s.mu.Lock()
	//exhaustruct:ignore // the recorder fills destinations and attribution; Stop sets diagnostic fields below
	observation := s.recorder.result(Observation{})
	s.recorder.releaseTunnels()
	s.mu.Unlock()

	_ = os.Remove(s.caFile)
	observation.ProxyLog = logResult.Path
	observation.ProxyWarnings = logResult.Warnings
	observation.UnattributedHandshakes = logResult.UnattributedHandshakes
	observation.ProxyLogTruncated = logResult.Truncated
	observation.ProxyLogWriteFailed = logResult.WriteFailed
	s.observation = observation
}

// logger returns the state's session log, or a counting-only one when no log
// was installed at startup.
func (s *proxyState) logger() *proxyLog {
	if s.log == nil {
		//exhaustruct:ignore // counting-only logger starts with zero counters and no file
		s.log = &proxyLog{
			onHandshakeFailure: s.failTunnel,
		}
	}
	return s.log
}

// failTunnel records a handshake the client aborted on the tunnel it belongs to.
func (s *proxyState) failTunnel(session int64, connectTarget string) bool {
	s.mu.Lock()
	attributed := s.recorder.failTunnel(session, connectTarget)
	s.mu.Unlock()
	return attributed
}

// generateCA creates a fresh self-signed CA for one proxy, returned parsed (for
// goproxy's per-host leaf signing) and PEM-encoded (for the runtime to trust).
//
//nolint:exhaustruct_v5 // a throwaway session CA sets only the fields it needs; the rest stay zero
func generateCA() (tls.Certificate, string, error) {
	key, err := generateECKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(now.UnixNano()),
		Subject:               pkix.Name{CommonName: "agents-sandbox observation CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := createCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	leaf, err := parseCertificate(der)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, string(pemBytes), nil
}

// writeCAFile writes the CA PEM to a per-handle 0600 host file and returns its
// path.
func writeCAFile(caPEM string) (string, error) {
	file, err := os.CreateTemp("", "agents-sandbox-channel-ca-*.pem")
	if err != nil {
		return "", err
	}
	if _, err := writeCATempFile(file, caPEM); err != nil {
		_ = closeCATempFile(file)
		_ = os.Remove(file.Name())
		return "", err
	}
	if err := closeCATempFile(file); err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

// resolveCredentials resolves the credentials a request's headers carry, one
// entry per matching header value. A credential-bearing header's value no
// configured secret identifies is resolved again with the home keys, which
// homeKeys (nil when the run has none) looks up at most once per request; a
// value a configured secret identifies keeps that identity. A credential-bearing
// header with no unique match is returned by name only. No header value is
// returned.
func resolveCredentials(
	header http.Header, credentials []CredentialIdentity, homeKeys func() []CredentialIdentity,
) []observedCredential {
	withHomeKeys := sync.OnceValue(func() []CredentialIdentity {
		return slices.Concat(credentials, unclaimedHomeKeys(homeKeys(), credentials))
	})
	var resolved []observedCredential
	for name, values := range header {
		headerName := strings.ToLower(name)
		expected := expectsCredential(headerName, credentials)
		identified := false
		for _, value := range values {
			credential, ok := resolveCredential(headerName, value, credentials)
			if !ok && expected && homeKeys != nil {
				credential, ok = resolveCredential(headerName, value, withHomeKeys())
			}
			if ok {
				resolved = append(resolved, credential)
				identified = true
			}
		}
		if !identified && expected {
			//exhaustruct:ignore // only the name is known
			resolved = append(resolved, observedCredential{HeaderName: headerName})
		}
	}
	return resolved
}

// unclaimedHomeKeys drops each home key whose env var a configured secret
// names: the configured identity stands for that name, and a second identity of
// it would make the configured value ambiguous.
func unclaimedHomeKeys(homeKeys, credentials []CredentialIdentity) []CredentialIdentity {
	return slices.DeleteFunc(slices.Clone(homeKeys), func(homeKey CredentialIdentity) bool {
		return slices.ContainsFunc(credentials, func(configured CredentialIdentity) bool {
			return configured.EnvVar == homeKey.EnvVar
		})
	})
}

// resolveCredential identifies the one secret a header value contains. It
// reports false when none or several match, or when the match is not a secret
// the header may carry. Every secret takes part in the search, whatever its
// header scope, so one secret's text inside another's is never misread; and
// placeholders are removed before the values are searched, so a value that
// happens to be part of a placeholder's text is not mistaken for the real one.
func resolveCredential(headerName, value string, credentials []CredentialIdentity) (observedCredential, bool) {
	withoutPlaceholders := value
	for _, credential := range credentials {
		if credential.Placeholder != "" {
			withoutPlaceholders = strings.ReplaceAll(withoutPlaceholders, credential.Placeholder, removedPlaceholder)
		}
	}
	var matches []CredentialIdentity
	for _, credential := range credentials {
		if credential.sawReal(withoutPlaceholders) || credential.sawPlaceholder(value) {
			matches = append(matches, credential)
		}
	}
	if len(matches) != 1 || !matches[0].recognisableIn(headerName) {
		//exhaustruct:ignore // no unique match
		return observedCredential{}, false
	}
	return observedCredential{
		HeaderName:     headerName,
		EnvVar:         matches[0].EnvVar,
		SawReal:        matches[0].sawReal(withoutPlaceholders),
		SawPlaceholder: matches[0].sawPlaceholder(value),
	}, true
}

func (c CredentialIdentity) sawReal(value string) bool {
	return c.Value != "" && strings.Contains(value, c.Value)
}

func (c CredentialIdentity) sawPlaceholder(value string) bool {
	return c.Placeholder != "" && strings.Contains(value, c.Placeholder)
}

// recognisableIn reports whether the secret may be recognised in a header: one
// its scope names, or, for a secret with no scope, a credential header. Any other
// header counts only for a value too long to be there by coincidence, such as a
// local provider's dummy key in User-Agent.
func (c CredentialIdentity) recognisableIn(headerName string) bool {
	if len(c.HeaderFields) > 0 {
		return c.scopedTo(headerName)
	}
	return credentialHeaderNames[headerName] || len(c.Value) >= minIncidentalValueLength
}

func (c CredentialIdentity) scopedTo(headerName string) bool {
	return slices.ContainsFunc(c.HeaderFields, func(field string) bool {
		return strings.EqualFold(field, headerName)
	})
}

// expectsCredential reports whether a header is a known credential header or one
// a secret is scoped to.
func expectsCredential(headerName string, credentials []CredentialIdentity) bool {
	return credentialHeaderNames[headerName] || slices.ContainsFunc(credentials, func(c CredentialIdentity) bool {
		return c.scopedTo(headerName)
	})
}

// requestPort returns the port the request used, defaulting by scheme when the
// URL carries none.
func requestPort(u *url.URL) uint16 {
	if raw := u.Port(); raw != "" {
		if port, err := strconv.ParseUint(raw, 10, 16); err == nil {
			return uint16(port)
		}
	}
	if u.Scheme == "https" {
		return 443
	}
	return 80
}
