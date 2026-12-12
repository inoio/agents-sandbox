package readback

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
)

// credentialForNode builds the static credential a policy's StaticCredential
// decision names: the literal at path, its provider, the env-var name derived
// from that provider, and the hosts the provider endpoint scopes it to. The
// value stays on the credential in memory only; the source file is set by the
// caller.
func credentialForNode(
	path []string,
	node *configdecode.TransferValue,
	provider string,
	hosts []string,
) Credential {
	return Credential{
		Kind:     CredentialStatic,
		Source:   "",
		Provider: normalizeToken(provider),
		EnvVar:   derivedEnvVarName(provider),
		Field:    "",
		Hosts:    append([]string(nil), hosts...),
		Value:    node.Scalar,
		Path:     append([]string(nil), path...),
	}
}

// replaceTransferNode overwrites the string node at path with placeholder,
// mutating the decoded tree in place so every sibling keeps its member order.
// It reports false when path names no node; a caller that recorded a credential
// for that path must then refuse the document rather than leave the literal in
// the encoded content.
func replaceTransferNode(root *configdecode.TransferValue, path []string, placeholder string) bool {
	node := transferNodeAt(root, path)
	if node == nil {
		return false
	}
	*node = configdecode.TransferValue{
		Kind:     configdecode.TransferString,
		Scalar:   placeholder,
		Tag:      "",
		Members:  nil,
		Elements: nil,
		Offset:   node.Offset,
	}
	return true
}

// transferNodeAt resolves path from root: an object segment selects the member
// of that name, and an array segment its decimal index. It returns nil when any
// segment does not resolve.
func transferNodeAt(root *configdecode.TransferValue, path []string) *configdecode.TransferValue {
	node := root
	for _, segment := range path {
		if node == nil {
			return nil
		}
		switch node.Kind {
		case configdecode.TransferObject:
			node = transferObjectMember(node, segment)
		case configdecode.TransferArray:
			index, err := strconv.Atoi(segment)
			if err != nil || index < 0 || index >= len(node.Elements) {
				return nil
			}
			node = node.Elements[index]
		case configdecode.TransferString, configdecode.TransferNumber,
			configdecode.TransferBool, configdecode.TransferNull:
			return nil
		}
	}
	return node
}

// transferObjectMember returns node's member value for key, or nil when node is
// not an object or names no such member.
func transferObjectMember(node *configdecode.TransferValue, key string) *configdecode.TransferValue {
	if node == nil || node.Kind != configdecode.TransferObject {
		return nil
	}
	for _, member := range node.Members {
		if member.Key == key {
			return member.Value
		}
	}
	return nil
}

// hostsForProvider returns the endpoint host a provider's credential travels to:
// the host its entry's options.baseURL (or baseURL) declares, else the pinned
// catalogue's published API host. An entry with neither yields no host, and the
// caller refuses the credential as unclassified rather than guess a scope.
func hostsForProvider(
	node *configdecode.TransferValue,
	provider string,
	catalogue *modelsdev.Catalogue,
) []string {
	if host := transferProviderBaseURLHost(node); host != "" {
		return []string{host}
	}
	if catalogue != nil {
		if entry, known := catalogue.ProviderFor(provider); known && entry.APIHost != "" {
			if host := normalizeHostScope(entry.APIHost); host != "" {
				return []string{host}
			}
		}
	}
	return nil
}

// transferProviderBaseURLHost returns the host a provider entry's baseURL
// declares. The nested options object is where opencode keeps it; the direct
// member form is accepted for the same reason.
func transferProviderBaseURLHost(node *configdecode.TransferValue) string {
	for _, candidate := range []*configdecode.TransferValue{
		transferObjectMember(transferObjectMember(node, "options"), "baseURL"),
		transferObjectMember(node, "baseURL"),
	} {
		if candidate == nil || candidate.Kind != configdecode.TransferString {
			continue
		}
		if host := endpointHost(candidate.Scalar); host != "" {
			return host
		}
	}
	return ""
}

// hostScopeCovers reports whether a declaration's hosts cover every host the
// credential reaches. An empty host list is not a scope, and "*" covers every
// host. Both sides are compared in normalized form so a declared `host:port`
// and a provider host without a port name the same host.
func hostScopeCovers(declaredHosts, hosts []string) bool {
	if len(hosts) == 0 {
		return false
	}
	for _, host := range hosts {
		if host == "" {
			return false
		}
		normalizedHost := normalizeHostScope(host)
		covered := slices.ContainsFunc(declaredHosts, func(declared string) bool {
			if declared == "*" {
				return true
			}
			return normalizedHost != "" && normalizeHostScope(declared) == normalizedHost
		})
		if !covered {
			return false
		}
	}
	return true
}

// normalizeHostScope folds a host or host:port scope to its comparable form:
// lowercased, with any port removed and an IPv6 literal kept bracketed. "*" is
// the wildcard and is returned unchanged.
func normalizeHostScope(raw string) string {
	host := strings.TrimSpace(raw)
	if host == "" || host == "*" {
		return host
	}
	parsed, err := url.Parse("//" + bracketedHost(host))
	if err != nil {
		return strings.ToLower(host)
	}
	name := parsed.Hostname()
	if name == "" {
		return strings.ToLower(host)
	}
	if strings.Contains(name, ":") {
		return "[" + strings.ToLower(name) + "]"
	}
	return strings.ToLower(name)
}

// bracketedHost folds a host into the one spelling url.Parse reads without
// losing a colons-only address: a bare "::1" parses as host ":" and port "1",
// so its colons cannot be told apart from a port separator. A host that starts
// with "[" is already bracketed and is left for the parser to split its port.
// So is a host with no more than one colon: that colon separates a port, as in
// "localhost:1234", and bracketing it would parse neither the host nor the
// port.
func bracketedHost(host string) string {
	if strings.HasPrefix(host, "[") || strings.Count(host, ":") < 2 {
		return host
	}
	return "[" + host + "]"
}

// equalCredentials reports whether two records for one path agree on every field
// the replacement records, so a repeated decision can coalesce.
func equalCredentials(first, second Credential) bool {
	return first.Kind == second.Kind &&
		first.Source == second.Source &&
		first.Provider == second.Provider &&
		first.EnvVar == second.EnvVar &&
		first.Field == second.Field &&
		first.Value == second.Value &&
		slices.Equal(first.Hosts, second.Hosts) &&
		slices.Equal(first.Path, second.Path)
}

// referenceKey identifies a reference binding for deduplication: one secret name
// at one provider and host scope, regardless of the path that carries it. Two
// providers on one host therefore keep two bindings, while a name repeated at
// one provider and scope coalesces.
func referenceKey(reference CredentialReference) string {
	hosts := append([]string(nil), reference.Hosts...)
	slices.Sort(hosts)
	return strings.Join([]string{reference.Provider, reference.EnvVar, strings.Join(hosts, ",")}, "\x00")
}
