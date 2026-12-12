package readback

import (
	"strconv"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// SanitizeBaseline produces the recordable snapshot of the launcher content a
// learning run provisioned as the agent's main config, before attach. It
// replaces every path the harness policy classifies as a credential with its
// env-var placeholder, then applies the transfer's shape rules to the whole
// document: a remaining secret-shaped literal — a path the policy excludes, or
// any raw credential under a harness with no reviewed policy — makes the
// snapshot unrecordable, so a caller records that state and writes nothing.
//
// A document the transfer parser cannot decode is also unrecordable: the shape
// rules cannot run, so no raw content may be persisted. A harness with no
// reviewed policy has no path classification and is checked by the shape rules
// alone.
func SanitizeBaseline(path, agentName string, content []byte) ([]byte, bool) {
	format, knownFormat := configdecode.FormatFor(path)
	if !knownFormat {
		return nil, false
	}

	sanitized := content
	var replaced []Credential
	if policy, hasPolicy := resolveTransferPolicy(agentName); hasPolicy {
		document, err := configdecode.ParseTransfer(format, content, MaxHashedBytes)
		if err != nil {
			return nil, false
		}
		walker := transferWalker{ //nolint:exhaustruct_v5 // the walk's result slices and counters start empty
			request: TransferRequest{ //nolint:exhaustruct_v5 // no tier, declarations, or unit inspection in a baseline capture
				Path:      path,
				Content:   content,
				Agent:     agentName,
				Direction: TransferWriteBack,
			},
			policy:    policy,
			hasPolicy: true,
			ctx: &PolicyContext{
				Direction:       TransferWriteBack,
				Document:        document,
				DeclaredEnvVars: nil,
			},
			credentialsByPath: map[string]Credential{},
			credentialValues:  map[string]struct{}{},
			referenceKeys:     map[string]struct{}{},
		}
		if !walker.replaceBaselineCredentials(document.Root, nil) {
			return nil, false
		}
		encoded, err := configdecode.Encode(document)
		if err != nil {
			return nil, false
		}
		sanitized = encoded
		replaced = walker.credentials
	}

	snapshot, ok := SanitizeConfig(sanitized, SanitizeParams{
		Path:                       path,
		Credentials:                nil,
		AllCredentials:             replaced,
		AllowedEnvVars:             nil,
		IndirectionKey:             "",
		RefuseUndeclaredSecretKeys: true,
	})
	if !ok {
		return nil, false
	}
	return []byte(snapshot), true
}

// replaceBaselineCredentials walks the document and replaces each credential
// path's literal with its placeholder. It reports false when a policy-named
// credential cannot be scoped to a provider endpoint, so the caller refuses the
// snapshot rather than leave the literal in it. A container the policy names as
// a credential is refused the same way: only a value leaf has a placeholder.
func (w *transferWalker) replaceBaselineCredentials(node *configdecode.TransferValue, path []string) bool {
	switch node.Kind {
	case configdecode.TransferObject:
		for index := range node.Members {
			member := &node.Members[index]
			if !w.replaceBaselineMember(appendTransferPath(path, member.Key), member.Value) {
				return false
			}
		}
		return true
	case configdecode.TransferArray:
		for index, element := range node.Elements {
			if !w.replaceBaselineMember(appendTransferPath(path, strconv.Itoa(index)), element) {
				return false
			}
		}
		return true
	case configdecode.TransferString, configdecode.TransferNumber,
		configdecode.TransferBool, configdecode.TransferNull:
		return true
	}
	return true
}

// replaceBaselineMember handles one member: a policy-credential leaf is
// replaced, and every other value is walked.
func (w *transferWalker) replaceBaselineMember(path []string, node *configdecode.TransferValue) bool {
	if w.decide(path, node).Disposition == StaticCredential {
		if node.Kind == configdecode.TransferObject || node.Kind == configdecode.TransferArray {
			w.refuse(ReasonCredentialUnclassified, path, path)
			return false
		}
		refusedBefore := len(w.refusals)
		w.replaceStaticCredential(node, path, path)
		return len(w.refusals) == refusedBefore
	}
	return w.replaceBaselineCredentials(node, path)
}
