package transfer

import (
	"slices"
	"strings"
	"unicode"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

const (
	piNeverCopiedHeader = "agents-sandbox never copies this header"
	piHeaderShape       = "hold one token or one reference, optionally after Bearer, Basic, or Token"
	// piHeaderPlaintextToken is what a plain header's value must not be: a run
	// that reads as a token is never copied as plain text, whatever column pi
	// names it for.
	piHeaderPlaintextToken = "may hold a token, which agents-sandbox does not copy as plain text; " +
		"set it in the sandbox"
	// piModelHeaderCredential is what a header of one model that holds a
	// credential needs: the provider's headers, which a secret can be stored for.
	piModelHeaderCredential = "a header that holds a credential is copied for a whole provider only; " +
		"set it in the provider's headers"
)

// piHeaderRefusal refuses what no header table of pi's may hold: a name that is
// never copied or no HTTP token, and a value that is no non-empty string or
// that pi runs.
func piHeaderRefusal(header string, node *configdecode.TransferValue) (Decision, bool) {
	switch {
	case !httpHeaderName.MatchString(header), slices.Contains(mcpNeverCopiedHeaders, strings.ToLower(header)):
		return refuseOutsideDomain(piNeverCopiedHeader), true
	case node.Kind != configdecode.TransferString || node.Scalar == "":
		return refuse(ReasonValueOutsideDomain), true
	case readback.ParsePiConfigValue(node.Scalar).Command:
		return refuseOutsideDomain(piRunsCommandMeaning), true
	}
	return Decision{}, false
}

// piHeaderValueOf classifies one header entry's value once, the way both
// header tables read it: the refusal any pi header shares, and the plain value
// a plain header travels as — one that holds no reference and no token run. A
// header off the plain list carries a credential, which the endpoint rules
// scope for a provider and a model rejects.
func piHeaderValueOf(header string, node *configdecode.TransferValue) (Decision, piHeaderKind) {
	if decision, refused := piHeaderRefusal(header, node); refused {
		// gomutants:disable-next-line RETURN_ZERO reason="piHeaderRefused is the zero piHeaderKind"
		return decision, piHeaderRefused
	}
	if !readback.IsPlainPiHeaderName(header) {
		return Decision{}, piHeaderCredential
	}
	if len(readback.ParsePiConfigValue(node.Scalar).Refs) > 0 {
		// gomutants:disable-next-line RETURN_ZERO reason="piHeaderRefused is the zero piHeaderKind"
		return refuseOutsideDomain(piModelHeaderCredential), piHeaderRefused
	}
	if holdsOpaqueRun(node.Scalar) {
		// gomutants:disable-next-line RETURN_ZERO reason="piHeaderRefused is the zero piHeaderKind"
		return refuseOutsideDomain(piHeaderPlaintextToken), piHeaderRefused
	}
	return Decision{}, piHeaderPlain
}

// piHeaderKind is what one pi header entry's value is, which the two header
// table decisions read differently off.
type piHeaderKind int

const (
	// piHeaderRefused is a value the header table refuses as it stands: a name
	// or value pi never takes, a plain header carrying a reference, or one
	// carrying what reads as a token.
	piHeaderRefused piHeaderKind = iota
	// piHeaderPlain is a plain header whose single plain value travels as
	// written.
	piHeaderPlain
	// piHeaderCredential is anything off the plain list: on a provider the
	// credential the header holds, on a model the header the provider takes
	// instead.
	piHeaderCredential
)

// piModelHeaderDecision judges a header of one model or model override: only a
// reviewed plain header holding nothing that reads as a credential travels.
func piModelHeaderDecision(keyPath []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
	if decision, kind := piHeaderValueOf(keyPath[len(keyPath)-1], node); kind != piHeaderCredential {
		return decision
	}
	return refuseOutsideDomain(piModelHeaderCredential)
}

// piProviderHeaderDecision judges a provider's or MCP server's header: a
// reviewed plain header travels as a model's does, and every other one holds a
// credential for the endpoint host, limited to that header. A literal is stored
// as a secret under the name its own pair derives, and one reference uses a
// declaration or the secret offer.
func piProviderHeaderDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	owner, header := keyPath[1], keyPath[len(keyPath)-1]
	if decision, kind := piHeaderValueOf(header, node); kind != piHeaderCredential {
		return decision
	}
	mcp := keyPath[0] == piMCPServersKey
	var endpoint piCredentialEndpoint
	var refusal *Decision
	if mcp {
		endpoint, refusal = piMCPEndpointOf(ctx, owner)
	} else {
		endpoint, refusal = piCredentialEndpointOf(ctx, owner)
	}
	if refusal != nil {
		return *refusal
	}
	switch endpoint.kind {
	case piEndpointLoopback:
		return refuseOutsideDomain(piLoopbackKey)
	case piEndpointGateway:
		return refuseOutsideDomain(piLocalKey)
	case piEndpointRemote:
		// The header decision names the plaintext endpoint itself, so the
		// refusal no longer waits on the baseUrl row's own one.
		if endpoint.url.Scheme != schemeHTTPS {
			return refuseOutsideDomain(piPlaintext)
		}
	}
	binding := piKeyBinding(owner, endpoint)
	if mcp {
		binding.Provider = "mcp-" + owner
	}
	binding.HeaderField = strings.ToLower(header)
	if decision, refused := piPortRefusal(ctx, keyPath, node, binding.HeaderFields()); refused {
		return decision
	}
	prefix, token := mcpSplitScheme(node.Scalar)
	credential := piHeaderCredentialOf(token)
	binding.Prefix = prefix
	switch {
	case credential.several:
		return refuseOutsideDomain(piSeveralVariables)
	case token == "", strings.ContainsFunc(token, unicode.IsSpace),
		credential.ref != "" && credential.literal != "":
		return refuseOutsideDomain(piHeaderShape)
	case credential.ref != "":
		binding.EnvVar, binding.Form = credential.ref, ReferenceEnv
		return piKeyReference(ctx, binding)
	}
	// As for an apiKey, the secret holds the value pi composes from its escapes.
	node.Scalar = prefix + credential.literal
	if mcp {
		binding.EnvVar = readback.DerivedPiMCPHeaderEnvVarName(owner, header)
	} else {
		binding.EnvVar = readback.DerivedPiHeaderEnvVarName(owner, header)
	}
	return Decision{Disposition: StaticCredential, Reason: "", Binding: &binding}
}

// piHeaderCredentialOf lexes the token a header's scheme split frees the way
// pi holds template text: no leading "!" is a command, for pi runs the first
// character of a whole value only and the header refusal already turned a
// whole-value command away. What pi composes of the token is what it sends
// behind the prefix.
func piHeaderCredentialOf(token string) piKeyCredential {
	return piKeyCredentialOfParsed(readback.ParsePiTemplateText(token))
}
