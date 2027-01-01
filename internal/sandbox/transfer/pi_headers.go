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

// piProviderHeaderDecision judges a provider's header: a reviewed plain header
// travels as a model's does, and every other one holds a credential for the
// provider's endpoint host, limited to that header. A literal is stored as a
// secret, and one reference uses a declaration or the secret offer.
func piProviderHeaderDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	provider, header := keyPath[1], keyPath[len(keyPath)-1]
	if decision, kind := piHeaderValueOf(header, node); kind != piHeaderCredential {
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
		// The header decision names the plaintext endpoint itself, so the
		// refusal no longer waits on the baseUrl row's own one.
		if endpoint.url.Scheme != schemeHTTPS {
			return refuseOutsideDomain(piPlaintext)
		}
	}
	binding := piKeyBinding(provider, endpoint)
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
	binding.EnvVar = piHeaderEnvNameOf(provider, header)
	if decision, refused := piRefusesHeaderEnvName(ctx, binding.EnvVar); refused {
		return decision
	}
	return Decision{Disposition: StaticCredential, Reason: "", Binding: &binding}
}

// piHeaderEnvNameOf derives the name the secret of provider's header holds:
// <PROVIDER>_<HEADER>, upper-cased with every character that is no letter or
// digit an underscore.
func piHeaderEnvNameOf(provider, header string) string {
	return envVarSegment(provider) + "_" + envVarSegment(header)
}

// piHeaderCredentialOf lexes the token a header's scheme split frees the way
// pi holds template text: no leading "!" is a command, for pi runs the first
// character of a whole value only and the header refusal already turned a
// whole-value command away. What pi composes of the token is what it sends
// behind the prefix.
func piHeaderCredentialOf(token string) piKeyCredential {
	return piKeyCredentialOfParsed(readback.ParsePiTemplateText(token))
}

// piRefusesHeaderEnvName refuses a header credential's derived name when the
// unit already stores a credential under it — a second header of one provider
// or of another, or the literal apiKey of a provider id folding to the name
// (a header named api-key without an apiKey keeps the conventional name) — or
// when the name shadows a variable the sandbox owns (NODE_OPTIONS,
// SSH_AUTH_SOCK, ...). Refusing the one header, with credential-conflict,
// keeps the rest of the file.
func piRefusesHeaderEnvName(ctx *PolicyContext, name string) (Decision, bool) {
	if systemVariableName(name) {
		return refuse(ReasonCredentialConflict), true
	}
	// The count holds the caller's own pair once, so a second owner of the
	// name is a collision.
	if piDerivedNameOwners(ctx, name) > 1 {
		return refuse(ReasonCredentialConflict), true
	}
	// gomutants:disable-next-line RETURN_ZERO reason="no collision leaves the header to the caller's credential"
	return Decision{}, false
}

// piDerivedNameOwners counts the credentials of the unit that store under
// name: a provider's literal apiKey under the key name pi derives of its
// provider, and each literal credential header under the name pi derives of
// its header. A reference keeps the name it offers or declares and claims
// none, key or header, so the count is of the names actually stored.
func piDerivedNameOwners(ctx *PolicyContext, name string) int {
	owners := 0
	for _, id := range piProviderIDs(ctx.Document) {
		apiKey := lookupMember(ctx.Document, piUnitProviderKey, id, keyAPIKey)
		if piKeyStoresUnderDerivedName(apiKey) && readback.DerivedEnvVarName(id) == name {
			owners++
		}
		for _, header := range piCredentialHeaderNames(ctx.Document, id) {
			if piHeaderEnvNameOf(id, header) == name {
				owners++
			}
		}
	}
	return owners
}

// piKeyStoresUnderDerivedName reports whether the unit stores the apiKey's
// secret under the key name pi derives of its provider: one literal does. A
// reference keeps the name it offers or declares, and a command, a value that
// is no string, or one of the shapes piAPIKeyDecision refuses stores nothing
// under it. pi takes the key value as it stands, so unlike a header's one
// token a literal of several words stores too.
func piKeyStoresUnderDerivedName(node *configdecode.TransferValue) bool {
	if node == nil || node.Kind != configdecode.TransferString {
		return false
	}
	credential := piKeyCredentialOf(node.Scalar)
	return !credential.command && credential.literal != "" &&
		credential.ref == "" && !credential.several
}

// piCredentialHeaderNames lists the header names of id's entry whose secret
// stores under the name piHeaderEnvNameOf derives: every credential name
// whose value is one literal token. A reference keeps the name it offers or
// declares, and a value pi refuses or one that is no string stores nothing,
// so the count of owners of a derived name counts the names actually derived.
func piCredentialHeaderNames(document *configdecode.TransferDocument, id string) []string {
	table := lookupMember(document, piUnitProviderKey, id, keyHeaders)
	if table == nil {
		return nil
	}
	var names []string
	for _, member := range table.Members {
		if !readback.IsPlainPiHeaderName(member.Key) &&
			!slices.Contains(mcpNeverCopiedHeaders, strings.ToLower(member.Key)) &&
			httpHeaderName.MatchString(member.Key) &&
			piHeaderStoresUnderDerivedName(member.Value) {
			names = append(names, member.Key)
		}
	}
	return names
}

// piHeaderStoresUnderDerivedName reports whether a header entry's value
// stores its secret under the name piHeaderEnvNameOf derives of the header:
// one literal token does. A reference keeps the name it offers or declares,
// and a command, a value that is no string, or one of the shapes
// piProviderHeaderDecision refuses stores nothing under it.
func piHeaderStoresUnderDerivedName(node *configdecode.TransferValue) bool {
	if node.Kind != configdecode.TransferString {
		return false
	}
	if readback.ParsePiConfigValue(node.Scalar).Command {
		return false
	}
	_, token := mcpSplitScheme(node.Scalar)
	credential := piHeaderCredentialOf(token)
	return !credential.several && credential.ref == "" &&
		token != "" && !strings.ContainsFunc(token, unicode.IsSpace)
}
