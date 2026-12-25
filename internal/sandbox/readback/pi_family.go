package readback

import (
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// piFamilyFile is a provider or MCP file of pi or oh-my-pi. Their headers can
// carry a token under any name, so these files are walked by their own rules.
type piFamilyFile struct {
	// pathTails are the trailing path elements that name the file, in the
	// sandbox home and in a launcher config scope.
	pathTails []string
	// isReference reports whether a value names a secret held elsewhere rather
	// than holding one, in the harness's own grammar.
	isReference func(value string) bool
	classify    func(piFamilyWalk, map[string]any)
}

var piFamilyFiles = []piFamilyFile{
	{
		pathTails:   []string{"pi/agent/models.json", "pi/models.json"},
		isReference: piIsReference,
		classify:    piFamilyWalk.providers,
	},
	{
		pathTails:   []string{"pi/agent/mcp.json", "pi/mcp.json"},
		isReference: piIsReference,
		classify:    piFamilyWalk.mcpServers,
	},
	{
		// omp reads a bare environment-variable name as a reference, pi does not.
		pathTails:   []string{"omp/agent/models.yml", "oh-my-pi/models.yml"},
		isReference: secretshape.IsReferenceValue,
		classify:    piFamilyWalk.providers,
	},
}

func piFamilyFileFor(path string) (piFamilyFile, bool) {
	segments := strings.Split(filepath.ToSlash(path), "/")
	for _, file := range piFamilyFiles {
		for _, tail := range file.pathTails {
			if matchesStoreTail(strings.Split(tail, "/"), segments) {
				return file, true
			}
		}
	}
	return piFamilyFile{}, false
}

// piReferenceToken matches pi's interpolation: the "$$" and "$!" escapes, which
// stay literal, and the ${NAME} and $NAME references.
var piReferenceToken = regexp.MustCompile(`\$\$|\$!|\$\{[A-Za-z_][A-Za-z0-9_]*\}|\$[A-Za-z_][A-Za-z0-9_]*`)

// authSchemes are the words that may stand before a header's credential.
var authSchemes = []string{"bearer", "basic", "token", "key", "apikey"}

// piLiteralPart returns what a pi value holds beside its references and an
// authorization scheme. It is empty for a "!" command, which pi runs.
func piLiteralPart(value string) string {
	if strings.HasPrefix(value, "!") {
		return ""
	}
	literal := piReferenceToken.ReplaceAllStringFunc(value, func(token string) string {
		if token == "$$" || token == "$!" {
			return token
		}
		return ""
	})
	literal = strings.TrimSpace(literal)
	if literal != value && slices.Contains(authSchemes, strings.ToLower(literal)) {
		return ""
	}
	return literal
}

// piIsReference reports whether pi reads value without it holding a literal.
func piIsReference(value string) bool {
	return piLiteralPart(value) == ""
}

// minUnnamedSecretLength is the length below which a value under a name that
// marks no secret, and of no secret shape, is taken for a setting or a dummy
// key ("ollama") rather than a token.
const minUnnamedSecretLength = 8

// piFamilyWalk collects the literal credentials of one pi-family document.
type piFamilyWalk struct {
	file   piFamilyFile
	source string
	found  *[]Credential
}

// piFamilyCredentials returns the static credentials of a pi-family document.
func piFamilyCredentials(file piFamilyFile, source string, document map[string]any) []Credential {
	var found []Credential
	file.classify(piFamilyWalk{file: file, source: source, found: &found}, document)
	return found
}

// credentialSite is one place a credential can sit.
type credentialSite struct {
	provider string
	envVar   string
	field    string
	hosts    []string
	path     []string
}

// add records the literal in value as a credential of site, if it holds one. A
// literal mixed with references or escapes cannot be moved into a secret, so it
// carries no env-var name: nothing is proposed for it, and a file copy holding
// it is refused.
func (w piFamilyWalk) add(site credentialSite, value string) {
	literal := w.literalPart(value)
	if literal == "" {
		return
	}
	if piReferenceToken.MatchString(literal) {
		site.envVar = ""
	}
	*w.found = append(*w.found, Credential{
		Kind:     CredentialStatic,
		Source:   w.source,
		Provider: secretshape.NormalizeToken(site.provider),
		EnvVar:   site.envVar,
		Field:    site.field,
		Hosts:    site.hosts,
		Value:    literal,
		Path:     site.path,
	})
}

// literalPart is the part of value that would be a credential: the value
// without an authorization scheme, and nothing for a reference.
func (w piFamilyWalk) literalPart(value string) string {
	if w.file.isReference(value) {
		return ""
	}
	if scheme, token, ok := strings.Cut(value, " "); ok && slices.Contains(authSchemes, strings.ToLower(scheme)) {
		value = strings.TrimSpace(token)
		if w.file.isReference(value) {
			return ""
		}
	}
	return value
}

// looksSecret reports whether a value under name is a credential rather than a
// setting or a placeholder dummy: it has a secret's shape, its name marks a
// secret, or it is long enough to be a token and not just the owner's id.
func looksSecret(owner, name, value string) bool {
	if secretshape.LooksLikeSecretValue(value) || secretshape.NamesAStoredSecret(strings.ToUpper(name)) {
		return true
	}
	return len(value) >= minUnnamedSecretLength &&
		secretshape.NormalizeToken(value) != secretshape.NormalizeToken(owner)
}

// providers walks every entry of a models file's providers.
func (w piFamilyWalk) providers(document map[string]any) {
	providers := secretshape.StringKeyedEntries(document["providers"])
	for _, id := range slices.Sorted(maps.Keys(providers)) {
		w.providerNode(id, providers[id], nil, []string{"providers", id})
	}
}

// providerNode classifies the apiKey and headers of a provider entry and of
// everything below it (models and the override maps). A node with its own
// baseUrl scopes its credentials and those below to it; others inherit.
func (w piFamilyWalk) providerNode(provider string, node any, hosts, path []string) {
	if list, ok := node.([]any); ok {
		for index, child := range list {
			w.providerNode(provider, child, hosts, appendPathSegment(path, strconv.Itoa(index)))
		}
		return
	}
	entry := secretshape.StringKeyedEntries(node)
	if slices.ContainsFunc(slices.Collect(maps.Keys(entry)), isEndpointKey) {
		hosts = endpointHosts(entry)
	}
	for _, key := range slices.Sorted(maps.Keys(entry)) {
		childPath := appendPathSegment(path, key)
		if key == "headers" {
			w.headers(provider, provider, hosts, secretshape.StringKeyedEntries(entry[key]), childPath)
			continue
		}
		value, isString := entry[key].(string)
		if !isString {
			w.providerNode(provider, entry[key], hosts, childPath)
			continue
		}
		if slices.Contains(inlineCredentialKeys, secretshape.NormalizeToken(key)) &&
			looksSecret(provider, "", value) {
			w.add(credentialSite{
				provider: provider, envVar: DerivedEnvVarName(provider), field: "", hosts: hosts, path: childPath,
			}, value)
		}
	}
}

// plainHeaderNames are the attribution headers pi's providers ask for, beside
// the headers that are known to carry no credential anywhere.
var plainHeaderNames = []string{"http-referer", "referer", "x-title"}

// headerName is an HTTP field name. Anything else comes from the sandbox and
// names neither a secret nor a header to scope it to.
var headerName = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")

// headers classifies a header table: every literal is a credential unless the
// header is known to carry none and the value has no secret's shape.
func (w piFamilyWalk) headers(provider, owner string, hosts []string, table map[string]any, path []string) {
	for _, name := range slices.Sorted(maps.Keys(table)) {
		// A value that is no string reads as "", which add ignores.
		value, _ := table[name].(string)
		literal := w.literalPart(value)
		isPlain := secretshape.IsPlainHeaderName(name) || slices.Contains(plainHeaderNames, strings.ToLower(name))
		if isPlain && !secretshape.LooksLikeSecretValue(literal) || !looksSecret(owner, name, literal) {
			continue
		}
		site := credentialSite{
			provider: provider, envVar: "", field: "", hosts: hosts, path: appendPathSegment(path, name),
		}
		if headerName.MatchString(name) {
			site.envVar = envVarSegment(owner) + "_" + envVarSegment(name)
			site.field = strings.ToLower(name)
		}
		w.add(site, value)
	}
}

// envVarName is a name a secret can be declared under.
var envVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// mcpServers walks an MCP file: each server's headers, env table, and OAuth
// client secret, scoped to the host of its url. A stdio server has none.
func (w piFamilyWalk) mcpServers(document map[string]any) {
	servers := secretshape.StringKeyedEntries(document["mcpServers"])
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		server := secretshape.StringKeyedEntries(servers[name])
		hosts := endpointHosts(server)
		provider, owner := "mcp-"+name, "MCP_"+name
		path := []string{"mcpServers", name}
		w.headers(provider, owner, hosts, secretshape.StringKeyedEntries(server["headers"]),
			appendPathSegment(path, "headers"))

		env := secretshape.StringKeyedEntries(server[secretshape.EnvTableKey])
		for _, key := range slices.Sorted(maps.Keys(env)) {
			value, _ := env[key].(string)
			literal := w.literalPart(value)
			if secretshape.IsConfigEnvEntry(key, literal) || !looksSecret(name, key, literal) {
				continue
			}
			site := credentialSite{
				provider: provider, envVar: "", field: "", hosts: hosts,
				path: appendPathSegment(appendPathSegment(path, secretshape.EnvTableKey), key),
			}
			if envVarName.MatchString(key) {
				site.envVar = key
			}
			w.add(site, value)
		}

		oauth := secretshape.StringKeyedEntries(server["oauth"])
		if secret, ok := oauth["clientSecret"].(string); ok {
			w.add(credentialSite{
				provider: provider, envVar: envVarSegment(owner) + "_CLIENT_SECRET", field: "", hosts: hosts,
				path: appendPathSegment(appendPathSegment(path, "oauth"), "clientSecret"),
			}, secret)
		}
	}
}
