package journeys

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// StubProvider is a host-side destination a journey's agent sends its turns to,
// so a journey needs no real model or egress. The config that points a harness at it is the harness
// adapter's (Harness.Stub.HomeFiles).
type StubProvider interface {
	// Addr is the advertised origin the VM should target, scheme://host:port,
	// carrying the listener's own ephemeral port. The agent's provider baseURL
	// is Addr()+"/v1".
	Addr() string
	// Replies returns the main-model text replies the stub sent so far, in
	// order.
	Replies() []string
	// ScriptToolCall makes the stub answer the next main-model turn with call
	// instead of its text reply, once; the turn after it gets the text reply.
	ScriptToolCall(call ToolCall)
	// ScriptTurnFailure makes the stub answer main-model turns with a client
	// error until EndTurnFailures, because a harness may retry a failed turn.
	ScriptTurnFailure()
	// EndTurnFailures lets turns succeed again.
	EndTurnFailures()
	// Requests returns the requests the stub served so far, in arrival order,
	// so a journey can assert that a turn reached it.
	Requests() []StubRequest
	// CAPEM returns the test CA for an HTTPS stub, nil for HTTP.
	CAPEM() []byte
	// SentToModel reports whether the body of a turn request held text, so a
	// journey can assert what reached the model. Text that JSON escapes does
	// not match.
	SentToModel(text string) bool
	// Stop closes the listener. It is idempotent.
	Stop()
}

// StubRequest is one request the stub served.
type StubRequest struct {
	Method string
	Path   string
	// Model is the request body's model, empty for a request without one.
	Model string
	// Side marks a side request (a title), not a turn (chatRequest.side).
	Side bool
	// DecodeError is why the request body did not decode, empty when it did.
	DecodeError string
	// TLS records the actual incoming transport, not the advertised scheme.
	TLS bool
	// Host and ServerName are the request's Host header and, over TLS, the name
	// the client's handshake asked for.
	Host       string
	ServerName string
	// Credential digests allow exact assertions without retaining header values
	// in request diagnostics. Only a single, non-empty header value is accepted.
	authorization [sha256.Size]byte
	apiKey        [sha256.Size]byte
}

// HasCredential reports whether the request carried exactly value in the named
// Authorization or X-Api-Key header (case-insensitive name). Empty, absent,
// duplicate, and unsupported headers never match: credentialDigest stores no
// digest for them, and an empty value can never equal a real header's digest.
func (r StubRequest) HasCredential(header, value string) bool {
	digest := sha256.Sum256([]byte(value))
	switch {
	case strings.EqualFold(header, "Authorization"):
		return r.authorization == digest
	case strings.EqualFold(header, "X-Api-Key"):
		return r.apiKey == digest
	default:
		return false
	}
}

func credentialDigest(header http.Header, name string) [sha256.Size]byte {
	values := header.Values(name)
	if len(values) != 1 || values[0] == "" {
		return [sha256.Size]byte{}
	}
	return sha256.Sum256([]byte(values[0]))
}

// The synthetic provider the seeded config declares: an OpenAI-compatible
// provider whose baseURL is the stub, plus the model selection that uses it.
const (
	stubProviderID    = "stub"
	stubProviderModel = "stub"
	// stubTitleModel is the provider's small model, which opencode uses for
	// side requests such as the session title. Keeping it apart from
	// stubProviderModel lets a journey tell its turn from those requests.
	stubTitleModel = "stub-title"
	// stubProviderAPIKey is the provider's inline credential. The read-back
	// classifies a literal options.apiKey as a static secret and derives its
	// env-var name as derivedEnvVarName(stubProviderID); a journey asserts the
	// saved env.secret.yaml scopes that name to the provider's baseURL host. It
	// is a dummy value: the stub never checks it.
	stubProviderAPIKey = "sk-stub-not-a-real-key"
	// stubCredentialEnvVar is the env-var name the read-back derives for
	// stubProviderAPIKey: <PROVIDERID>_API_KEY, i.e. derivedEnvVarName("stub").
	// Kept here beside the provider so a lifecycle change to the id cannot leave
	// a journey asserting a name the read-back no longer derives.
	stubCredentialEnvVar = "STUB_API_KEY"
)

// stubReadHeaderTimeout is a defensive ceiling on reading a request's headers;
// the value is not a contract and a local stub answers well within it.
const stubReadHeaderTimeout = 30 * time.Second

// StartStubProvider binds a host-side HTTP listener on an ephemeral loopback
// port and returns the StubProvider whose ProviderConfig points an agent at it.
// The advertised origin is stubOriginEnv (default stubOriginDefault); the port
// is always the listener's. The listener is closed by tb.Cleanup as well as by
// Stop.
func StartStubProvider(tb driver.TB) (StubProvider, error) {
	return startStubProvider(tb, stubLoopback, stubOrigin(), nil)
}

// StartProxiedStubProvider serves the stub on an address of the host that a VM
// reaches through the learn observation proxy (see proxiedStubAddress).
func StartProxiedStubProvider(tb driver.TB) (StubProvider, error) {
	address, err := proxiedStubAddress()
	if err != nil {
		return nil, err
	}
	return startStubProvider(tb, address.String(), "http://"+address.String(), nil)
}

// stubLoopback is the host address the stub listens on for the gateway route.
const stubLoopback = "127.0.0.1"

// StartTLSStubProvider serves HTTPS on the host gateway with a fresh test CA.
// The client must trust CAPEM; trusting it proves transport only, not that msb
// intercepted the connection or substituted a secret.
func StartTLSStubProvider(tb driver.TB) (StubProvider, error) {
	certificates, err := newStubTLS(stubGatewayHost)
	// gomutants:disable-next-line BRANCH_IF reason="newStubTLS fails only on a broken system random source, which a test cannot provoke"
	if err != nil {
		return nil, err
	}
	return startStubProvider(tb, stubLoopback, "https://"+stubGatewayHost, certificates)
}

// startStubProvider listens on an ephemeral port of the bind address and
// advertises origin with that port.
func startStubProvider(tb driver.TB, bind, origin string, certificates *stubTLS) (StubProvider, error) {
	tb.Helper()

	//testenv:allow the stub is a real host-side listener the terminating proxy dials
	listener, err := new(net.ListenConfig).Listen(context.Background(), "tcp", net.JoinHostPort(bind, "0"))
	if err != nil {
		return nil, fmt.Errorf("start stub provider listener: %w", err)
	}
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("resolve stub provider port: %w", err)
	}

	provider := &stubProvider{
		listener: listener,
		addr:     origin + ":" + port,
		tls:      certificates,
	}
	provider.server = &http.Server{
		Handler: provider,
		// A defensive ceiling on reading a request's headers; the value is
		// not a contract.
		ReadHeaderTimeout: stubReadHeaderTimeout,
	}
	tb.Cleanup(provider.Stop)
	if certificates == nil {
		go func() { _ = provider.server.Serve(listener) }()
	} else {
		provider.server.TLSConfig = &tls.Config{
			Certificates: []tls.Certificate{certificates.server}, MinVersion: tls.VersionTLS12,
		}
		go func() { _ = provider.server.ServeTLS(listener, "", "") }()
	}
	return provider, nil
}

// stubProvider is the StubProvider a StartStubProvider call returns.
type stubProvider struct {
	server   *http.Server
	listener net.Listener
	addr     string
	once     sync.Once
	tls      *stubTLS

	mu       sync.Mutex
	requests []StubRequest
	toolCall *ToolCall
	failTurn bool
	replies  []string
	turns    bytes.Buffer
}

// Addr returns the advertised origin, scheme://host:port.
func (p *stubProvider) Addr() string { return p.addr }

// CAPEM returns the test CA for an HTTPS stub, nil for HTTP.
func (p *stubProvider) CAPEM() []byte {
	if p.tls == nil {
		return nil
	}
	return append([]byte(nil), p.tls.caPEM...)
}

// Stop closes the listener. It is idempotent, so tb.Cleanup may run it after a
// test already did.
func (p *stubProvider) Stop() {
	p.once.Do(func() { _ = p.server.Close() })
}

// ServeHTTP records the request and answers it by its path: the model list, an
// Anthropic token count, an Anthropic Messages turn, an OpenAI Responses turn,
// or an OpenAI chat completion; anything else is not found. A turn whose body
// does not decode (a compressed or unexpected body) is answered 400 and recorded
// with its error, so a protocol mismatch shows in the request log instead of
// passing as a tool-less side request.
func (p *stubProvider) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	var completion chatRequest
	var body bytes.Buffer
	read := io.TeeReader(request.Body, &body)
	decodeErr := json.NewDecoder(read).Decode(&completion)
	// The decoder stops at the end of the value; the rest belongs to the body.
	_, _ = io.Copy(io.Discard, read)
	if errors.Is(decodeErr, io.EOF) {
		decodeErr = nil
	}
	decodeError := ""
	if decodeErr != nil {
		decodeError = decodeErr.Error()
	}
	recorded := StubRequest{
		Method: request.Method, Path: request.URL.Path, Model: completion.Model, Side: completion.side(),
		DecodeError:   decodeError,
		TLS:           request.TLS != nil,
		Host:          request.Host,
		ServerName:    serverName(request.TLS),
		authorization: credentialDigest(request.Header, "Authorization"),
		apiKey:        credentialDigest(request.Header, "X-Api-Key"),
	}
	p.record(recorded)
	if decodeErr != nil && isTurnPath(request.URL.Path) {
		http.Error(response, "stub: undecodable request body: "+decodeErr.Error(), http.StatusBadRequest)
		return
	}
	path := request.URL.Path
	if protocol, ok := turnProtocolFor(path); ok {
		if p.turnFails(completion.side()) {
			serveTurnFailure(response)
			return
		}
		p.recordTurnBody(completion.side(), body.Bytes())
		call, reply := p.answerFor(completion.side())
		protocol.serve(response, completion, call, reply)
		return
	}
	switch {
	case strings.HasSuffix(path, "/models"):
		response.Header().Set("Content-Type", "application/json")
		_, _ = response.Write([]byte(`{"object":"list","data":[{"id":"` + stubProviderModel + `","object":"model"}]}`))
	case strings.HasSuffix(path, stubCountTokenPath):
		serveTokenCount(response)
	default:
		http.NotFound(response, request)
	}
}

// serverName is the name a TLS handshake asked for, empty without TLS.
func serverName(state *tls.ConnectionState) string {
	if state == nil {
		return ""
	}
	return state.ServerName
}

// turnProtocol is one model protocol the stub speaks: the path suffix of its
// turn request and how it serves a turn's answer.
type turnProtocol struct {
	suffix string
	serve  func(response http.ResponseWriter, request chatRequest, call *ToolCall, reply string)
}

// turnProtocols are the protocols the stub answers turns in.
var turnProtocols = []turnProtocol{
	{suffix: stubCompletionPath, serve: serveChatCompletion},
	{suffix: stubMessagesPath, serve: serveMessages},
	{suffix: stubResponsesPath, serve: serveResponses},
}

// turnProtocolFor returns the protocol whose turn path path is, if any; an
// Anthropic token count ends in its own suffix, so it is not a Messages turn.
func turnProtocolFor(path string) (turnProtocol, bool) {
	for _, protocol := range turnProtocols {
		if strings.HasSuffix(path, protocol.suffix) {
			return protocol, true
		}
	}
	return turnProtocol{}, false
}

// isTurnPath reports whether path is one of the protocols' turn paths.
func isTurnPath(path string) bool {
	_, ok := turnProtocolFor(path)
	return ok
}

// answerFor decides a completion's answer: the title reply for a side
// request, else the armed tool call (disarming it), else the next numbered text
// reply, which it records.
func (p *stubProvider) answerFor(side bool) (*ToolCall, string) {
	if side {
		return nil, stubTitleReply
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if call := p.toolCall; call != nil {
		p.toolCall = nil
		return call, ""
	}
	reply := stubReply(len(p.replies) + 1)
	p.replies = append(p.replies, reply)
	return nil, reply
}

// Replies returns a copy of the main-model text replies sent so far.
func (p *stubProvider) Replies() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.replies...)
}

// ScriptToolCall arms call for the next main-model turn.
func (p *stubProvider) ScriptToolCall(call ToolCall) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.toolCall = &call
}

// ScriptTurnFailure makes main-model turns fail until EndTurnFailures.
func (p *stubProvider) ScriptTurnFailure() { p.setTurnFailure(true) }

// EndTurnFailures lets main-model turns succeed again.
func (p *stubProvider) EndTurnFailures() { p.setTurnFailure(false) }

func (p *stubProvider) setTurnFailure(fail bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failTurn = fail
}

// turnFails reports whether a turn (not a side request) is to fail. A harness
// may retry a failed turn, so the failure stays until it is ended.
func (p *stubProvider) turnFails(side bool) bool {
	if side {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.failTurn
}

// stubTurnFailureMessage is the error a scripted turn failure carries.
const stubTurnFailureMessage = "stub: scripted turn failure"

// serveTurnFailure answers a turn with an OpenAI-shaped invalid-request error,
// whichever protocol the turn used. A 400 is a client error, so a harness
// reports it instead of retrying.
func serveTurnFailure(response http.ResponseWriter) {
	response.Header().Set("Content-Type", "application/json")
	response.WriteHeader(http.StatusBadRequest)
	_, _ = response.Write([]byte(mustJSON(map[string]any{
		"error": map[string]string{"message": stubTurnFailureMessage, "type": "invalid_request_error"},
	})))
}

// recordTurnBody keeps the body of a turn; a side request is not one.
func (p *stubProvider) recordTurnBody(side bool, body []byte) {
	if side {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _ = p.turns.Write(body)
}

// SentToModel reports whether a turn's body held text.
func (p *stubProvider) SentToModel(text string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return bytes.Contains(p.turns.Bytes(), []byte(text))
}

func (p *stubProvider) record(request StubRequest) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, request)
}

// Requests returns a copy of the requests served so far.
func (p *stubProvider) Requests() []StubRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]StubRequest(nil), p.requests...)
}
