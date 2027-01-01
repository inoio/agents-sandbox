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

// piModelHeaderDecision judges a header of one model or model override: only a
// reviewed plain header holding no reference travels, and the shape rules still
// judge its value.
func piModelHeaderDecision(keyPath []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
	header := keyPath[len(keyPath)-1]
	if decision, refused := piHeaderRefusal(header, node); refused {
		return decision
	}
	if !readback.IsPlainPiHeaderName(header) || len(readback.ParsePiConfigValue(node.Scalar).Refs) > 0 {
		return refuseOutsideDomain(piModelHeaderCredential)
	}
	return allow()
}

// piProviderHeaderDecision judges a provider's header: a reviewed plain header
// travels as a model's does, and every other one holds a credential for the
// provider's endpoint host, limited to that header. A literal is stored as a
// secret, and one reference uses a declaration or the secret offer.
func piProviderHeaderDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	provider, header := keyPath[1], keyPath[len(keyPath)-1]
	if readback.IsPlainPiHeaderName(header) {
		return piModelHeaderDecision(keyPath, node, ctx)
	}
	if decision, refused := piHeaderRefusal(header, node); refused {
		return decision
	}
	endpoint, refusal := piCredentialEndpointOf(ctx, provider)
	if refusal != nil {
		return *refusal
	}
	switch endpoint.kind {
	case piEndpointLoopback:
		return refuseOutsideDomain(piLoopbackKey)
	case piEndpointGateway:
		return refuseOutsideDomain(piLocalKey)
	case piEndpointRemote:
		if decision, refused := piPortRefusal(ctx, keyPath, node); refused {
			return decision
		}
	}
	prefix, token := mcpSplitScheme(node.Scalar)
	credential := piKeyCredentialOf(token)
	binding := piKeyBinding(provider, endpoint)
	binding.Prefix, binding.HeaderField = prefix, strings.ToLower(header)
	switch {
	case credential.several:
		return refuseOutsideDomain(piSeveralVariables)
	case token == "", strings.ContainsFunc(token, unicode.IsSpace), credential.command,
		credential.ref != "" && credential.literal != "":
		return refuseOutsideDomain(piHeaderShape)
	case credential.ref != "":
		binding.EnvVar, binding.Form = credential.ref, ReferenceEnv
		return piKeyReference(ctx, binding)
	}
	// As for an apiKey, the secret holds the value pi composes from its escapes.
	node.Scalar = prefix + credential.literal
	binding.EnvVar = envVarSegment(provider) + "_" + envVarSegment(header)
	// An api-key header derives the name the provider's apiKey is stored
	// under, limited differently: refusing it here keeps the rest of the file.
	if binding.EnvVar == readback.DerivedEnvVarName(provider) &&
		lookupMember(ctx.Document, piUnitProviderKey, provider, keyAPIKey) != nil {
		return refuse(ReasonCredentialConflict)
	}
	return Decision{Disposition: StaticCredential, Reason: "", Binding: &binding}
}
