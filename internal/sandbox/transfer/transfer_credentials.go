package transfer

import (
	"slices"
	"strings"
	"unicode"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// The openings of the three reference forms.
const (
	referenceOpenDollar = "${"
	referenceOpenEnv    = "{env:"
	referenceOpenFile   = "{file:"
)

// ReferenceForm is the lexical form of a config reference.
type ReferenceForm int

const (
	// ReferenceDollar is ${NAME}, the launcher's placeholder form.
	ReferenceDollar ReferenceForm = iota
	// ReferenceEnv is opencode's {env:NAME}.
	ReferenceEnv
	// ReferenceFile is opencode's {file:PATH}.
	ReferenceFile
	// ReferenceUnterminated is an opening of one of the forms without its
	// closing brace.
	ReferenceUnterminated
	// ReferenceVariable is a bare environment-variable name, a reference only in
	// a setting that holds nothing else.
	ReferenceVariable
)

// referenceName lexes a whole value as one of the three reference forms or an
// unterminated opening; every other string is a literal (ok false). name is
// the env-var name or file path inside a terminated form.
func referenceName(value string) (ReferenceForm, string, bool) {
	for opening, form := range map[string]ReferenceForm{
		referenceOpenDollar: ReferenceDollar, referenceOpenEnv: ReferenceEnv, referenceOpenFile: ReferenceFile,
	} {
		inner, opened := strings.CutPrefix(value, opening)
		if !opened {
			continue
		}
		name, closed := strings.CutSuffix(inner, "}")
		if !closed || strings.Contains(name, "}") {
			return ReferenceUnterminated, "", true
		}
		return form, name, true
	}
	return 0, "", false
}

// bindingOf returns a credential decision's binding, empty when the policy
// left it unset.
func bindingOf(decision Decision) CredentialBinding {
	if decision.Binding == nil {
		// gomutants:disable-next-line RETURN_ZERO reason="the literal is the zero CredentialBinding"
		return CredentialBinding{Provider: "", EnvVar: "", Hosts: nil, Host: ""}
	}
	return *decision.Binding
}

// replaceStaticCredentials replaces each accepted literal with its secret's
// placeholder and returns the credentials. A literal that still appears
// anywhere else in the document after the replacement would leak there, so it
// refuses the candidate.
func replaceStaticCredentials(
	document *configdecode.TransferDocument, source string, statics []staticLocation,
) ([]readback.Credential, TransferRefusal, bool) {
	credentials := make([]readback.Credential, 0, len(statics))
	for _, static := range statics {
		value := static.binding.Prefix + envsecret.PlaceholderFor(static.binding.EnvVar)
		if static.binding.RenamedTo != "" {
			value = static.binding.EnvVar
		}
		if static.binding.EnvVar == "" || !replaceTransferNode(document, static.path, value) {
			return nil, FileRefusal(ReasonCredentialUnclassified), false
		}
		if static.binding.RenamedTo != "" {
			renameMember(document, static.path, static.binding.RenamedTo)
		}
		credentials = append(credentials, credentialForNode(static, source))
	}
	for _, static := range statics {
		if transferTreeContains(document.Root, static.value) {
			return nil, FileRefusal(ReasonExcludedPath), false
		}
	}
	return credentials, TransferRefusal{}, true
}

// credentialForNode returns the credential a replaced literal names.
func credentialForNode(static staticLocation, source string) readback.Credential {
	//exhaustruct:ignore // the rest of a credential is read-back state
	return readback.Credential{
		Field:        static.binding.HeaderField,
		HeaderFields: static.binding.HeaderFields(),
		Kind:         readback.CredentialStatic,
		Source:       source,
		Provider:     secretshape.NormalizeToken(static.binding.Provider),
		EnvVar:       static.binding.EnvVar,
		Hosts:        slices.Clone(static.binding.Hosts),
		Value:        static.value,
		Path:         slices.Clone(static.path),
	}
}

// replaceTransferNode sets the string at keyPath, following object members
// from the root, to placeholder; false when keyPath does not name a string.
func replaceTransferNode(document *configdecode.TransferDocument, keyPath []string, placeholder string) bool {
	node := lookupMember(document, keyPath...)
	if node == nil || node.Kind != configdecode.TransferString {
		return false
	}
	node.Scalar = placeholder
	return true
}

// renameMember renames the member at keyPath, which exists.
func renameMember(document *configdecode.TransferDocument, keyPath []string, name string) {
	last := len(keyPath) - 1
	parent := lookupMember(document, keyPath[:last]...)
	index := slices.IndexFunc(parent.Members, func(member configdecode.TransferMember) bool {
		return member.Key == keyPath[last]
	})
	parent.Members[index].Key = name
}

// DocumentContains reports whether any decoded scalar or member name in
// document contains value; false for a nil document.
func DocumentContains(document *configdecode.TransferDocument, value string) bool {
	return document != nil && transferTreeContains(document.Root, value)
}

// transferTreeContains reports whether any scalar or member name in the tree
// contains value. Every scalar keeps its source text in the output, so a
// number, boolean, or null can carry a literal key too.
func transferTreeContains(node *configdecode.TransferValue, value string) bool {
	// Every kind but the two containers is a scalar.
	//exhaustive:ignore
	switch node.Kind {
	case configdecode.TransferObject:
		return slices.ContainsFunc(node.Members, func(member configdecode.TransferMember) bool {
			return strings.Contains(member.Key, value) || transferTreeContains(member.Value, value)
		})
	case configdecode.TransferArray:
		return slices.ContainsFunc(node.Elements, func(element *configdecode.TransferValue) bool {
			return transferTreeContains(element, value)
		})
	default:
		return strings.Contains(node.Scalar, value)
	}
}

// cloneTransferDocument deep-copies a document so the replacement leaves the
// original intact.
func cloneTransferDocument(document *configdecode.TransferDocument) *configdecode.TransferDocument {
	clone := *document
	clone.Root = CloneTransferValue(document.Root)
	return &clone
}

// CloneTransferValue deep-copies a transfer value.
func CloneTransferValue(node *configdecode.TransferValue) *configdecode.TransferValue {
	clone := *node
	clone.Members = nil
	clone.Elements = nil
	for _, member := range node.Members {
		member.Value = CloneTransferValue(member.Value)
		clone.Members = append(clone.Members, member)
	}
	for _, element := range node.Elements {
		clone.Elements = append(clone.Elements, CloneTransferValue(element))
	}
	return &clone
}

// scopesFor returns the host scopes under which the declaration of name reaches
// every header of wanted, which is empty for a value that may be sent in any;
// declared is false when no usable declaration does.
func scopesFor(
	hosts map[string][]string, headers map[string]envsecret.HeaderScope, name string, wanted []string,
) ([]string, bool) {
	if scopes, declared := hosts[name]; declared {
		return scopes, true
	}
	bound := headers[name]
	uncovered := func(header string) bool {
		return !slices.ContainsFunc(bound.Fields, func(field string) bool { return strings.EqualFold(field, header) })
	}
	if len(wanted) == 0 || slices.ContainsFunc(wanted, uncovered) {
		return nil, false
	}
	return bound.Hosts, true
}

// declaredReference decides a reference to the secret binding.EnvVar: it is
// authorized when a declaration reaches binding.HeaderFields(), has the placeholder
// a ${NAME} reference needs, and covers binding.Host.
func declaredReference(ctx *PolicyContext, binding CredentialBinding) Decision {
	scopes, declared := scopesFor(ctx.DeclaredEnvVars, ctx.HeaderScopes, binding.EnvVar, binding.HeaderFields())
	covering := coveringScopes(scopes, binding.Host)
	switch {
	case !declared:
		return missingSecret(ctx, binding)
	case binding.Form == ReferenceDollar && !ctx.LiteralPlaceholders[binding.EnvVar]:
		return refuse(ReasonUnauthorizedReference)
	case len(covering) == 0 && ctx.Direction == TransferWriteBack:
		decision := refuse(ReasonWriteBackChanged)
		decision.Meaning = uncoveredSecretMeaning
		return decision
	case len(covering) == 0:
		return refuse(ReasonCredentialConflict)
	}
	binding.Hosts = covering
	return Decision{Disposition: AuthorizedReference, Reason: "", Binding: &binding}
}

// authorizableReference returns the form and name of a whole-value ${NAME}
// or {env:NAME} reference.
func authorizableReference(value string) (ReferenceForm, string, bool) {
	// A value that is no reference yields no form and no name.
	form, name, _ := referenceName(value)
	if (form == ReferenceDollar || form == ReferenceEnv) && isEnvVarName(name) {
		return form, name, true
	}
	// gomutants:disable-next-line RETURN_ZERO reason="the caller reads the form only of an authorizable reference"
	return form, "", false
}

func isEnvVarName(name string) bool {
	if name == "" || unicode.IsDigit(rune(name[0])) {
		return false
	}
	return !strings.ContainsFunc(name, func(r rune) bool {
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="MaxASCII is DEL, which is neither a letter nor a digit"
		return r != '_' && (r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r))
	})
}

// coveringScopes returns the host scopes that cover host.
func coveringScopes(scopes []string, host string) []string {
	return slices.DeleteFunc(slices.Clone(scopes), func(scope string) bool { return !hostScopeCovers(scope, host) })
}

// hostScopeCovers reports whether a declared host scope covers host: the same
// host, or a "*." pattern matching it as a subdomain.
func hostScopeCovers(scope, host string) bool {
	if suffix, wildcard := strings.CutPrefix(scope, "*."); wildcard {
		return strings.HasSuffix(strings.ToLower(host), "."+strings.ToLower(suffix))
	}
	return strings.EqualFold(scope, host)
}

// mcpAuthSchemes are the scheme words kept in front of a stored credential.
var mcpAuthSchemes = []string{"bearer ", "basic ", "token "}

// mcpSplitScheme separates a leading scheme word (Bearer, Basic, Token, in any
// case) from the credential, keeping it as written.
func mcpSplitScheme(value string) (string, string) {
	lowered := strings.ToLower(value)
	for _, scheme := range mcpAuthSchemes {
		// The schemes are ASCII and no other character lowercases into them, so
		// the lowered text has the original's byte offsets there.
		if strings.HasPrefix(lowered, scheme) {
			return value[:len(scheme)], value[len(scheme):]
		}
	}
	return "", value
}
