package readback

import (
	"bytes"
	"encoding/hex"
	"hash/fnv"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/inoio/agents-sandbox/internal/modelsdev"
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
	// interpolation matches the references and escapes the harness expands
	// inside a value; nil for a harness that reads a value whole.
	interpolation *regexp.Regexp
	classify      func(piFamilyWalk, map[string]any)
	// headerEnvVar is the env-var name a credential header's secret takes.
	headerEnvVar func(owner, header string) string
	// keepsProviderWalk adds what the provider walk of every other harness
	// finds, for a file that walk already classified.
	keepsProviderWalk bool
}

var piFamilyFiles = []piFamilyFile{
	{
		pathTails:     []string{"pi/agent/models.json", "pi/models.json"},
		isReference:   piIsReference,
		interpolation: piReferenceToken,
		classify:      piFamilyWalk.providers,
		headerEnvVar:  DerivedPiHeaderEnvVarName,

		keepsProviderWalk: false,
	},
	{
		pathTails:     []string{"pi/agent/mcp.json", "pi/mcp.json"},
		isReference:   piIsReference,
		interpolation: piReferenceToken,
		classify:      piFamilyWalk.mcpServers,
		headerEnvVar:  DerivedPiMCPHeaderEnvVarName,

		keepsProviderWalk: false,
	},
	{
		// omp reads a bare environment-variable name as a reference, pi does
		// not, and omp expands nothing inside a value.
		pathTails:     []string{"omp/agent/models.yml", "oh-my-pi/models.yml"},
		isReference:   secretshape.IsReferenceValue,
		interpolation: nil,
		classify:      piFamilyWalk.providers,
		headerEnvVar:  DerivedPiHeaderEnvVarName,

		keepsProviderWalk: true,
	},
}

// PiFamilyFile reports whether path names a config file pi or its fork reads
// by its own reference grammar — its provider and MCP files, which interpolate
// `$NAME` spelled bare beside the closed `${NAME}`. The values these files
// name a variable in, no other harness reads that form.
func PiFamilyFile(path string) bool {
	_, ok := piFamilyFileFor(path)
	return ok
}

// piFamilyFileFor resolves path against the pi-family file table.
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

// withoutByteOrderMark drops the UTF-8 byte order mark pi and oh-my-pi strip
// from their provider and MCP files before reading them.
func withoutByteOrderMark(path string, content []byte) []byte {
	if _, ok := piFamilyFileFor(path); !ok {
		return content
	}
	return bytes.TrimPrefix(content, []byte("\ufeff"))
}

// authSchemes are the words that may stand before a header's credential.
var authSchemes = []string{"bearer", "basic", "token", "key", "apikey"}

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
	// name is the key or header the value stands under.
	name  string
	hosts []string
	path  []string
	// headerFields are the headers a listed provider's own key is sent in.
	headerFields []string
}

// add records the literal in value as a credential of site, if it holds one. A
// literal mixed with references or escapes cannot be moved into a secret, so it
// carries no env-var name: nothing is proposed for it, and a file copy holding
// it is refused. So is a copy holding one of its fragments.
func (w piFamilyWalk) add(site credentialSite, value string) {
	literal := w.literalPart(value)
	// A value spelling the name its secret would get holds no secret, and the
	// proposal would print it.
	if literal == "" || literal == site.envVar {
		return
	}
	if w.isInterpolated(literal) {
		site.envVar = ""
	}
	w.record(site, literal)
	w.recordFragments(site, w.fragments(site, literal))
}

// recordFragments records parts of a literal, which refuse copies only.
func (w piFamilyWalk) recordFragments(site credentialSite, fragments []string) {
	site.envVar, site.field = "", ""
	for _, fragment := range fragments {
		w.record(site, fragment)
	}
}

func (w piFamilyWalk) isInterpolated(literal string) bool {
	return w.file.interpolation != nil && w.file.interpolation.MatchString(literal)
}

// record appends value as a credential of site.
func (w piFamilyWalk) record(site credentialSite, value string) {
	*w.found = append(*w.found, Credential{
		Kind:         CredentialStatic,
		Source:       w.source,
		Provider:     site.provider,
		EnvVar:       site.envVar,
		Field:        site.field,
		HeaderFields: site.headerFields,
		Hosts:        site.hosts,
		Value:        value,
		Path:         site.path,
	})
}

// piecesBesideReferences are what stands between the interpolations of literal,
// without a path that continues below a reference ("${HOME}/projects").
func (w piFamilyWalk) piecesBesideReferences(literal string) []string {
	// gomutants:disable-next-line INTEGER_INCREMENT reason="any negative limit splits at every match"
	pieces := w.file.interpolation.Split(literal, -1)
	// gomutants:disable-next-line INTEGER_INCREMENT reason="any negative limit finds every match"
	matches := w.file.interpolation.FindAllString(literal, -1)
	var kept []string
	for index, piece := range pieces {
		followsReference := index > 0 && matches[index-1] != "$$" && matches[index-1] != "$!"
		if followsReference && secretshape.IsPlainPathTail(piece) {
			continue
		}
		kept = append(kept, strings.Trim(piece, fragmentSeparators))
	}
	return kept
}

// fragments are the parts of literal that may be the secret by themselves, so a
// copy that holds only such a part is refused too: what stands beside an
// interpolation and the unescaped value, the value of a name=value pair, and
// the token after a scheme that is not known.
func (w piFamilyWalk) fragments(site credentialSite, literal string) []string {
	var candidates []string
	if w.isInterpolated(literal) {
		candidates = w.piecesBesideReferences(literal)
		candidates = append(candidates, PiUnescape(literal))
	}
	words := strings.Fields(literal)
	if len(words) == 2 && !strings.Contains(words[0], "=") && isSchemeToken(site.name, words[1]) {
		candidates = append(candidates, words[1])
	}
	for _, word := range words {
		for pair := range strings.SplitSeq(word, ";") {
			if _, assigned, ok := strings.Cut(pair, "="); ok {
				candidates = append(candidates, strings.Trim(assigned, assignedValueWrapping))
			}
		}
	}
	var fragments []string
	for _, candidate := range candidates {
		if candidate != literal && !slices.Contains(fragments, candidate) && looksSecret(site.provider, "", candidate) {
			fragments = append(fragments, candidate)
		}
	}
	return fragments
}

// isSchemeToken reports whether the second of two words under name is a token.
// Under a name that marks no credential, a word needs a digit or a capital
// inside it; anything else is taken for prose.
func isSchemeToken(name, word string) bool {
	return secretshape.NamesAStoredSecret(strings.ToUpper(name)) ||
		strings.ContainsAny(word, "0123456789") ||
		strings.IndexFunc(word[1:], unicode.IsUpper) >= 0
}

// fragmentSeparators join a literal to the reference beside it.
const fragmentSeparators = " \t\r\n-_.:;,/="

// assignedValueWrapping surrounds the value of a name=value pair: quotes, and
// the comma between the pairs of a list.
const assignedValueWrapping = `"',`

// literalPart is the part of value that would be a credential: the value
// without surrounding space and an authorization scheme, and nothing for a
// reference.
func (w piFamilyWalk) literalPart(value string) string {
	value = strings.TrimSpace(value)
	if w.file.isReference(value) {
		return ""
	}
	words := strings.Fields(value)
	if len(words) > 1 && slices.Contains(authSchemes, strings.ToLower(words[0])) {
		value = strings.TrimSpace(strings.TrimPrefix(value, words[0]))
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
				provider: provider, envVar: DerivedEnvVarName(provider), field: "", name: key,
				hosts: hosts, path: childPath, headerFields: modelsdev.Pin().ListedKeyHeadersFor(provider, hosts),
			}, value)
		}
	}
}

// plainHeaderNames are the attribution headers pi's providers ask for, beside
// the headers that are known to carry no credential anywhere.
var plainHeaderNames = []string{"http-referer", "referer", "x-title"}

// IsPlainPiHeaderName reports whether a header of a pi provider or model is
// known to carry no credential.
func IsPlainPiHeaderName(name string) bool {
	return secretshape.IsPlainHeaderName(name) || slices.Contains(plainHeaderNames, strings.ToLower(name))
}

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
		if IsPlainPiHeaderName(name) && !secretshape.LooksLikeSecretValue(literal) ||
			!looksSecret(owner, name, literal) {
			continue
		}
		site := credentialSite{
			provider: provider, envVar: "", field: "", name: name, hosts: hosts,
			path: appendPathSegment(path, name), headerFields: nil,
		}
		if headerName.MatchString(name) {
			site.envVar = w.file.headerEnvVar(owner, name)
			site.field = strings.ToLower(name)
		}
		w.add(site, value)
	}
}

// DerivedPiHeaderEnvVarName returns the env-var name a pi provider's credential
// header stores under: <PROVIDER>_<HEADER>_<pair tag>, upper-cased with every
// character that is no letter or digit an underscore and the tag the 8-digit
// upper-case hex of the exact (provider id, header name) pair. Nothing else
// derives the same name — another header of any provider, the provider's own
// apiKey, or a variable the sandbox and its tools own — so the transfer stores
// under it without a collision check.
func DerivedPiHeaderEnvVarName(provider, header string) string {
	return envVarSegment(provider) + "_" + envVarSegment(header) + "_" + piHeaderPairTag(provider, header)
}

// DerivedPiMCPHeaderEnvVarName returns the env-var name a pi MCP server's
// credential header stores under: MCP_<SERVER>_<TOKEN|API_KEY|HEADER>_<pair
// tag>, with TOKEN for Authorization, API_KEY for X-API-Key, and the upper-cased
// header otherwise, and the tag the upper-case hex of the exact (server name,
// header name) pair, so folding server names or header names keep their own
// name.
func DerivedPiMCPHeaderEnvVarName(server, header string) string {
	suffix := envVarSegment(header)
	switch strings.ToLower(header) {
	case "authorization":
		suffix = "TOKEN"
	case "x-api-key":
		suffix = "API_KEY"
	}
	return "MCP_" + envVarSegment(server) + "_" + suffix + "_" + piHeaderPairTag(server, header)
}

// piHeaderPairTag is the upper-case hex of the pair's digest's low-order four
// bytes, hashed over the pair separated by a NUL that neither a provider id
// nor a header name spells.
func piHeaderPairTag(provider, header string) string {
	digest := fnv.New64a()
	// A memory hasher reports no write error.
	_, _ = digest.Write([]byte(provider))
	_, _ = digest.Write([]byte{0})
	_, _ = digest.Write([]byte(header))
	sum := digest.Sum(nil)
	return strings.ToUpper(hex.EncodeToString(sum[4:]))
}

// envVarName is a name a secret can be declared under.
var envVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// mcpServers walks an MCP file: each server's headers, env table, and OAuth
// client secret, the first two scoped to the host of its url. A stdio server has
// none.
func (w piFamilyWalk) mcpServers(document map[string]any) {
	servers := secretshape.StringKeyedEntries(document["mcpServers"])
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		server := secretshape.StringKeyedEntries(servers[name])
		hosts := endpointHosts(server)
		provider, owner := "mcp-"+name, name
		path := []string{"mcpServers", name}
		w.headers(provider, owner, hosts, secretshape.StringKeyedEntries(server["headers"]),
			appendPathSegment(path, "headers"))

		w.env(provider, name, hosts, secretshape.StringKeyedEntries(server[secretshape.EnvTableKey]),
			appendPathSegment(path, secretshape.EnvTableKey))

		oauth := secretshape.StringKeyedEntries(server["oauth"])
		if secret, ok := oauth["clientSecret"].(string); ok {
			// pi sends it to the token endpoint that fetched metadata names,
			// so no host is known for it: without an env-var name it only refuses
			// copies.
			w.add(credentialSite{
				provider: provider, envVar: "", field: "", name: "clientSecret", hosts: hosts,
				path: appendPathSegment(appendPathSegment(path, "oauth"), "clientSecret"), headerFields: nil,
			}, secret)
		}
	}
}

// env classifies an MCP server's env table by the env-table rule. A value read
// as configuration can still splice a token beside a reference, so its
// fragments are judged by the rule on their own.
func (w piFamilyWalk) env(provider, owner string, hosts []string, table map[string]any, path []string) {
	for _, key := range slices.Sorted(maps.Keys(table)) {
		value, _ := table[key].(string)
		literal := w.literalPart(value)
		site := credentialSite{
			provider: provider, envVar: "", field: "", name: key, hosts: hosts,
			path: appendPathSegment(path, key), headerFields: nil,
		}
		if envVarName.MatchString(key) {
			site.envVar = key
		}
		if !secretshape.IsConfigEnvEntry(key, literal) && looksSecret(owner, key, literal) {
			w.add(site, value)
			continue
		}
		if w.isInterpolated(literal) {
			w.recordFragments(site, slices.DeleteFunc(w.fragments(site, literal), func(fragment string) bool {
				return secretshape.IsConfigEnvEntry(key, fragment)
			}))
		}
	}
}
