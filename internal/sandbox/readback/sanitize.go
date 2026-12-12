package readback

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

// SanitizeParams configures SanitizeConfig.
type SanitizeParams struct {
	// Path names the document, so its format is chosen for the decoded checks.
	Path string
	// Credentials are the static credentials whose values are replaced.
	Credentials []Credential
	// AllCredentials is every credential whose value must be absent from the
	// result — the caller's whole static set, when a value classified from
	// another file could appear verbatim here. It may be empty.
	AllCredentials []Credential
	// AllowedEnvVars gates substitution: a credential whose env-var name is not
	// in the set is refused, so no placeholder is emitted without a matching
	// secret. A nil set allows every name.
	AllowedEnvVars map[string]bool
	// IndirectionKey is the harness's native env-indirection key. When set, an
	// assignment holding a value is rewritten to that key with the env-var name
	// as its value; when empty, the value becomes its ${ENVVAR} placeholder.
	IndirectionKey string
	// RefuseUndeclaredSecretKeys additionally refuses content that still holds a
	// secret the credential walk did not name: a non-reference string under a
	// secret-shaped key, a secret-shaped value under any key, or an env-table
	// entry not known to be configuration. The host seed and the write-back both
	// set it.
	RefuseUndeclaredSecretKeys bool
}

// SanitizeConfig replaces every credential's value in content with its
// ${ENVVAR} placeholder, or the harness's native indirection form under
// IndirectionKey. ok is false when a credential cannot be substituted — it has
// no env-var name, or a name AllowedEnvVars does not allow — or when any
// AllCredentials value survives the substitution, so the caller refuses the
// file rather than copy a raw value or an orphan placeholder. With
// RefuseUndeclaredSecretKeys set, it is also false when the decoded document
// still holds a secret the credential walk did not name (see the field).
//
// The substitution is longest-value-first, so a value that is a prefix of
// another does not corrupt the longer one. The value-remains check is literal
// and, for a known format, decoded: a value stored in its escaped form is
// missed by the literal search even though the harness reads it, and a
// known-format document that no longer parses is refused because that escaped
// form cannot be ruled out.
func SanitizeConfig(content []byte, params SanitizeParams) (string, bool) {
	sanitized, ok := replaceCredentialValues(content, params)
	if !ok {
		return "", false
	}
	if retainsCredentialValue(params.Path, sanitized, params.AllCredentials) {
		return "", false
	}
	if params.RefuseUndeclaredSecretKeys && holdsUndeclaredSecretValue(params.Path, sanitized) {
		return "", false
	}
	return sanitized, true
}

// replaceCredentialValues rewrites each credential at its classified document
// location when every credential carries one; otherwise it keeps the text
// substitution, so a dotenv, a command string, and a native-indirection harness
// are unchanged.
func replaceCredentialValues(content []byte, params SanitizeParams) (string, bool) {
	if canReplaceCredentialPaths(params) {
		return replaceCredentialPaths(content, params)
	}
	return substituteCredentialValues(
		string(content),
		params.Credentials,
		params.IndirectionKey,
		params.AllowedEnvVars,
	)
}

// canReplaceCredentialPaths reports whether every credential names a path into a
// JSON or YAML document. Native indirection edits the assignment key, which a
// scalar replacement cannot do, so it keeps the text path.
func canReplaceCredentialPaths(params SanitizeParams) bool {
	if len(params.Credentials) == 0 || params.IndirectionKey != "" {
		return false
	}
	format, ok := configdecode.FormatFor(params.Path)
	if !ok || (format != configdecode.FormatJSON && format != configdecode.FormatYAML) {
		return false
	}
	for _, credential := range params.Credentials {
		if len(credential.Path) == 0 {
			return false
		}
	}
	return true
}

// replaceCredentialPaths parses content once, rewrites the scalar at each
// credential's path, and encodes the tree. Identical records for one path — the
// same value and binding reached through two classifications — are coalesced, so
// only one replacement is attempted. A conflicting record for one path, a path
// that does not hold the credential's value, a refused document, or an encode
// failure reports false: the caller refuses the file rather than substitute
// elsewhere.
func replaceCredentialPaths(content []byte, params SanitizeParams) (string, bool) {
	credentials, ok := coalesceCredentialsByPath(params.Credentials)
	if !ok {
		return "", false
	}
	format, _ := configdecode.FormatFor(params.Path)
	document, err := configdecode.ParseTransfer(format, content, len(content))
	if err != nil {
		return "", false
	}
	for _, credential := range credentials {
		if credential.EnvVar == "" || (params.AllowedEnvVars != nil && !params.AllowedEnvVars[credential.EnvVar]) {
			return "", false
		}
		placeholder := envsecret.PlaceholderFor(credential.EnvVar)
		if !replaceTransferScalar(document.Root, credential.Path, credential.Value, placeholder) {
			return "", false
		}
	}
	encoded, err := configdecode.Encode(document)
	return string(encoded), err == nil
}

// coalesceCredentialsByPath groups credentials by decoded path. One record per
// path is kept; a second record for the same path is accepted only when its
// value and binding match, so repeated classification of one node replaces it
// once. A path with conflicting records reports false, and the caller refuses.
func coalesceCredentialsByPath(credentials []Credential) ([]Credential, bool) {
	coalesced := make([]Credential, 0, len(credentials))
	indexByPath := make(map[string]int, len(credentials))
	for _, credential := range credentials {
		key := credentialPathKey(credential.Path)
		index, seen := indexByPath[key]
		if !seen {
			indexByPath[key] = len(coalesced)
			coalesced = append(coalesced, credential)
			continue
		}
		if !sameCredentialBinding(coalesced[index], credential) {
			return nil, false
		}
	}
	return coalesced, true
}

// credentialPathKey encodes a path unambiguously: a length prefix per segment
// keeps a segment containing a separator from colliding with another path.
func credentialPathKey(path []string) string {
	var builder strings.Builder
	for _, segment := range path {
		builder.WriteString(strconv.Itoa(len(segment)))
		builder.WriteByte(':')
		builder.WriteString(segment)
	}
	return builder.String()
}

// sameCredentialBinding reports whether two records at one path name the same
// replacement: the value it holds, the env-var name, and the hosts and header
// field the credential is scoped by.
func sameCredentialBinding(a, b Credential) bool {
	return a.Value == b.Value &&
		a.EnvVar == b.EnvVar &&
		a.Field == b.Field &&
		slices.Equal(a.Hosts, b.Hosts)
}

// replaceTransferScalar sets the string at path to replacement when it currently
// holds value. A path segment is a member key in an object or a decimal index in
// an array; a missing path, a wrong node kind, or a mismatched value reports
// false.
func replaceTransferScalar(
	node *configdecode.TransferValue,
	path []string,
	value, replacement string,
) bool {
	if len(path) == 0 {
		if node.Kind != configdecode.TransferString || node.Scalar != value {
			return false
		}
		node.Scalar = replacement
		return true
	}
	switch node.Kind {
	case configdecode.TransferObject:
		for index := range node.Members {
			member := &node.Members[index]
			if member.Key == path[0] {
				return replaceTransferScalar(member.Value, path[1:], value, replacement)
			}
		}
	case configdecode.TransferArray:
		index, err := strconv.Atoi(path[0])
		if err != nil || index < 0 || index >= len(node.Elements) {
			return false
		}
		return replaceTransferScalar(node.Elements[index], path[1:], value, replacement)
	case configdecode.TransferString, configdecode.TransferNumber,
		configdecode.TransferBool, configdecode.TransferNull:
		return false
	}
	return false
}

// holdsUndeclaredSecretValue reports whether content still holds a non-reference
// string — directly or inside a collection — under a secret-shaped key the
// credential walk did not name. A known format that does not decode reports
// true, so a secret cannot hide behind an undecodable document; an unknown
// format reports false.
func holdsUndeclaredSecretValue(path, content string) bool {
	// The raw text is scanned for secret-shaped values too: a comment never
	// reaches the decoded walk but is copied verbatim.
	if looksLikeSecretValue(content) {
		return true
	}
	format, ok := configdecode.FormatFor(path)
	if !ok {
		return false
	}
	// The decoder reads only a YAML stream's first document, so a later one
	// cannot be checked and the file is refused.
	if format == configdecode.FormatYAML && holdsLaterYAMLDocument(content) {
		return true
	}
	switch format {
	case configdecode.FormatJSON, configdecode.FormatYAML:
		if format == configdecode.FormatYAML && yamlStreamIsEmpty(content) {
			// An empty stream has no document to check; the map decoder below
			// accepts it, as it did before.
			break
		}
		// A strict transfer parse refuses a duplicate member, trailing data, or
		// any other ambiguity the ordinary decoder would resolve silently.
		if _, err := configdecode.ParseTransfer(format, []byte(content), len(content)); err != nil {
			return true
		}
	case configdecode.FormatTOML:
		// Slice C owns the TOML transfer policy; TOML keeps the map walk below.
	}
	decoded, err := configdecode.Decode(format, []byte(content))
	if err != nil {
		return true
	}
	return decodedHoldsUndeclaredSecretValue(decoded)
}

// yamlDocumentMarker matches a line that opens or closes a YAML document.
var yamlDocumentMarker = regexp.MustCompile(`^(---|\.\.\.)(\s|$)`)

// isYAMLLineBreak reports whether r terminates a line in a YAML stream. It is
// the break set go-yaml honours — LF, CR, NEL, LS, PS — so a stream whose lines
// end in a lone CR (or one of the others) is split the same way the decoder
// splits it. Splitting on "\n" alone would leave such a stream as one line and
// hide a later document's marker from the scan.
func isYAMLLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\u0085', '\u2028', '\u2029':
		return true
	}
	return false
}

// holdsLaterYAMLDocument reports whether content holds a YAML document after its
// first one. A '---' line on its own only opens the first document as long as
// nothing precedes it but blank lines and comments, and the opening '---' is
// consumed once: a second one is followed by a document the caller's
// first-document decode cannot check, as is a '...' after any content. A '---'
// inside a block scalar is indented or a plain scalar's continuation, so it
// opens no line of its own. Lines are split on every break the decoder honours
// (see isYAMLLineBreak), so a CR-delimited stream's markers are seen.
func holdsLaterYAMLDocument(content string) bool {
	seenContent := false
	seenMarker := false
	for _, line := range strings.FieldsFunc(content, isYAMLLineBreak) {
		switch {
		case yamlDocumentMarker.MatchString(line):
			if seenContent || seenMarker || strings.HasPrefix(line, "...") {
				return true
			}
			seenMarker = true
		case strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#"):
			// A blank line or a comment may precede the first document marker.
		default:
			seenContent = true
		}
	}
	return false
}

// yamlStreamIsEmpty reports whether content holds no YAML document: only blank
// lines, comments, and document markers. Such a stream decodes to nothing, so
// there is no document for the strict transfer parse to check; the ordinary
// decoder accepts it as the empty document.
func yamlStreamIsEmpty(content string) bool {
	for _, line := range strings.FieldsFunc(content, isYAMLLineBreak) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || yamlDocumentMarker.MatchString(line) {
			continue
		}
		return false
	}
	return true
}

// permissionEffectValues are the one-word effects a permission rule may hold.
var permissionEffectValues = []string{"allow", "ask", "deny"}

// isPermissionEffectValue reports whether value is a permission effect rather
// than a credential value. A text substitution must not rewrite one, because the
// same word can be a permission mapping's key or another rule's effect.
func isPermissionEffectValue(value string) bool {
	return slices.Contains(permissionEffectValues, strings.ToLower(strings.TrimSpace(value)))
}

// substituteCredentialValues replaces each credential's value in content. The
// default form replaces every occurrence of the value with its ${ENVVAR}
// placeholder; a harness with a native indirection key rewrites the whole
// assignment instead (its key becomes the indirection key and its value becomes
// the env-var name). ok is false when a credential cannot be substituted — it
// has no env-var name, or its name is not one the caller will propose as a
// secret (so its placeholder would have no env.secret.yaml entry). The
// value-remains check is the caller's. Credentials are substituted longest value
// first, so a value that is a prefix of another does not corrupt the longer one.
func substituteCredentialValues(
	content string,
	credentials []Credential,
	indirectionKey string,
	allowedEnvVars map[string]bool,
) (string, bool) {
	sanitized := content
	for _, credential := range longestValueFirst(credentials) {
		if credential.EnvVar == "" || (allowedEnvVars != nil && !allowedEnvVars[credential.EnvVar]) {
			return "", false
		}
		if isPermissionEffectValue(credential.Value) {
			// A permission effect is a one-word domain value. Replacing it
			// wherever its spelling occurs would rewrite a rule and silently
			// change an effective permission, so the whole file is refused
			// instead of substituting the word.
			return "", false
		}
		if indirectionKey != "" {
			sanitized = rewriteNativeAssignments(sanitized, credential, indirectionKey)
			continue
		}
		sanitized = strings.ReplaceAll(sanitized, credential.Value, envsecret.PlaceholderFor(credential.EnvVar))
	}
	return sanitized, true
}

// longestValueFirst orders credentials so a longer value is substituted before a
// shorter one that is its prefix: replacing "sk-abc" first would corrupt a
// sibling "sk-abcdef" into the placeholder for "sk-abc" followed by "def".
func longestValueFirst(credentials []Credential) []Credential {
	ordered := slices.Clone(credentials)
	slices.SortStableFunc(ordered, func(a, b Credential) int {
		return len(b.Value) - len(a.Value)
	})
	return ordered
}

// retainsCredentialValue reports whether content may still hold any of the
// credentials' values after substitution. It tests the literal content and,
// when the path's format decodes, every string the decoded document holds: a
// config file may store a value in its escaped form (JSON's \" and \\), which a
// literal search misses even though the harness reads the value. A literal hit
// is deliberately kept as well, so a value left in a comment is still caught. A
// known format that does not parse is reported as retaining a value: the decoded
// walk cannot run, so an escaped form cannot be ruled out.
func retainsCredentialValue(path, content string, credentials []Credential) bool {
	if containsCredentialValue(content, credentials) {
		return true
	}
	format, ok := configdecode.FormatFor(path)
	if !ok {
		return false
	}
	decoded, err := configdecode.Decode(format, []byte(content))
	if err != nil {
		return true
	}
	return decodedHoldsCredentialValue(decoded, credentials)
}

// decodedHoldsCredentialValue reports whether any string a decoded document
// holds — a key or a leaf value — contains one of the credentials' values. A
// YAML mapping with a non-string key decodes to map[any]any rather than
// map[string]any, so both shapes are walked; a non-string key is not a value.
func decodedHoldsCredentialValue(node any, credentials []Credential) bool {
	switch typed := node.(type) {
	case map[string]any:
		for key, child := range typed {
			if containsCredentialValue(key, credentials) || decodedHoldsCredentialValue(child, credentials) {
				return true
			}
		}
	case map[any]any:
		return anyMapHoldsCredentialValue(typed, credentials)
	case []any:
		for _, child := range typed {
			if decodedHoldsCredentialValue(child, credentials) {
				return true
			}
		}
	case string:
		return containsCredentialValue(typed, credentials)
	}
	return false
}

// anyMapHoldsCredentialValue walks a mapping that decoded to map[any]any (a YAML
// mapping with a non-string key): a string key or any descendant holds a value.
func anyMapHoldsCredentialValue(document map[any]any, credentials []Credential) bool {
	for key, child := range document {
		if keyString, ok := key.(string); ok {
			if containsCredentialValue(keyString, credentials) {
				return true
			}
		}
		if decodedHoldsCredentialValue(child, credentials) {
			return true
		}
	}
	return false
}

// containsCredentialValue reports whether any of the credentials' values appears
// in text.
func containsCredentialValue(text string, credentials []Credential) bool {
	for _, credential := range credentials {
		if credential.Value != "" && strings.Contains(text, credential.Value) {
			return true
		}
	}
	return false
}

// rewriteNativeAssignments rewrites each assignment holding credential's value
// so the harness reads credential.EnvVar through indirectionKey: the key that
// introduces the value becomes indirectionKey, and the value becomes the
// env-var name. An occurrence whose key is already the env-var name — an
// env-table entry such as `KIMI_API_KEY = "…"` — keeps its key and takes the
// ${ENVVAR} placeholder instead, because that name is what the harness reads.
// An occurrence with no recognizable assignment key before it is left untouched,
// so the caller's value-remains check refuses the file rather than emitting the
// value.
func rewriteNativeAssignments(content string, credential Credential, indirectionKey string) string {
	value := credential.Value
	if value == "" {
		return content
	}
	var builder strings.Builder
	remaining := content
	for {
		index := strings.Index(remaining, value)
		if index < 0 {
			builder.WriteString(remaining)
			return builder.String()
		}
		keyStart, keyEnd, ok := assignmentKeyRange(remaining, index)
		if !ok {
			builder.WriteString(remaining[:index+len(value)])
			remaining = remaining[index+len(value):]
			continue
		}
		if unquotedKey(remaining[keyStart:keyEnd]) == credential.EnvVar {
			builder.WriteString(remaining[:index])
			builder.WriteString(envsecret.PlaceholderFor(credential.EnvVar))
			remaining = remaining[index+len(value):]
			continue
		}
		builder.WriteString(remaining[:keyStart])
		builder.WriteString(indirectionKey)
		builder.WriteString(remaining[keyEnd:index])
		builder.WriteString(credential.EnvVar)
		remaining = remaining[index+len(value):]
	}
}

// unquotedKey returns a key token without its surrounding quotes, if any.
func unquotedKey(key string) string {
	if len(key) >= 2 && isQuote(key[0]) && isQuote(key[len(key)-1]) {
		return key[1 : len(key)-1]
	}
	return key
}

// assignmentKeyRange returns the half-open range of the key token that
// introduces the value starting at valueStart, when that value sits on the
// right-hand side of a '=' or ':' assignment. The range includes the key's
// quotes, if any. It reports false when no key token precedes the value.
func assignmentKeyRange(content string, valueStart int) (int, int, bool) {
	separator := skipSpaceBackward(content, valueStart)
	// endsWithQuote carries the bounds check, so stepping back over a quote needs
	// no index bound comparison here.
	if endsWithQuote(content[:separator]) {
		separator--
	}
	separator = skipSpaceBackward(content, separator)
	if separator == 0 || (content[separator-1] != '=' && content[separator-1] != ':') {
		return 0, 0, false
	}
	end := skipSpaceBackward(content, separator-1)
	if endsWithQuote(content[:end]) {
		end--
	}
	start := end
	for start > 0 && isKeyChar(content[start-1]) {
		start--
	}
	if start == end {
		return 0, 0, false
	}
	if start > 0 && isQuote(content[start-1]) {
		start--
		// The key token is quoted; consume its closing quote so replacing the
		// whole token does not leave a dangling quote behind. end is in range
		// here: it was bounded by the separator guard above.
		if isQuote(content[end]) {
			end++
		}
	}
	return start, end, true
}

// skipSpaceBackward returns index moved left past any ASCII whitespace.
func skipSpaceBackward(content string, index int) int {
	for index > 0 && isSpaceByte(content[index-1]) {
		index--
	}
	return index
}

// isSpaceByte reports whether b is ASCII whitespace.
func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

// isQuote reports whether b opens or closes a quoted config value or key.
func isQuote(b byte) bool { return b == '"' || b == '\'' }

// endsWithQuote reports whether s ends with a double or single quote. It is the
// slice form of isQuote, so a caller can step an index back over a just-passed
// quote without a separate bounds check.
func endsWithQuote(s string) bool {
	return strings.HasSuffix(s, `"`) || strings.HasSuffix(s, `'`)
}

// isKeyChar reports whether b is part of a config key token. A '.' is excluded,
// so a dotted key's final segment is the token that is rewritten.
func isKeyChar(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	case b == '_' || b == '-':
		return true
	default:
		return false
	}
}

// secretShapedKeyMarkers are the whole key segments that mark a value as a
// secret, so a non-reference string under one is refused as an undeclared
// secret. Each marker matches both the singular and the plural segment, because
// a secret list is routinely spelled in the plural (tokens, apiKeys).
var secretShapedKeyMarkers = []string{
	"KEY", tokenCountMarker, "SECRET", "PASSWORD", "PASS", "PASSWD", "PWD", "AUTHORIZATION", "CREDENTIAL",
	"APIKEY", "ACCESSKEY", "PRIVATEKEY", "AUTHTOKEN", "PIN",
}

// tokenCountMarker is the one marker that also names a count (max tokens), so a
// number under it is not a secret.
const tokenCountMarker = "TOKEN"

// leafSecretKeyMarkers mark a key as secret only when it holds a string
// directly: "auth", "cookie" or "session" also name tables of settings (Qwen
// Code's security.auth.selectedType), whose values are not credentials.
var leafSecretKeyMarkers = []string{"AUTH", "COOKIE", "SESSION"}

// namesAStoredSecret reports whether key names a secret that can be a number
// (a token, password, PIN, or key) rather than only a token count: every secret
// marker except TOKEN, and a TOKEN marker only when it does not name a count.
// An access_token or apiToken names a stored secret, so a number under it is not
// cleared; a maxTokens, MAX_THINKING_TOKENS, tokenCount, or max_output_tokens
// names a count.
func namesAStoredSecret(key string) bool {
	segments := keySegments(key)
	for _, segment := range segments {
		singular := strings.TrimSuffix(segment, "S")
		if !slices.Contains(secretShapedKeyMarkers, segment) &&
			!slices.Contains(secretShapedKeyMarkers, singular) {
			continue
		}
		if singular == tokenCountMarker && tokenSegmentNamesACount(segments, segment) {
			continue
		}
		return true
	}
	return false
}

// tokenSegmentNamesACount reports whether a TOKEN/TOKENS segment names a count
// rather than a token credential: a plural TOKENS (maxTokens, max_tokens,
// tokens) names a count, and a singular TOKEN does only when it is the bare key
// or sits beside a MAX or COUNT word (token, tokenCount). A singular TOKEN with
// any other qualifier (access_token, apiToken) names a stored secret.
func tokenSegmentNamesACount(segments []string, segment string) bool {
	if segment != tokenCountMarker {
		return true
	}
	return len(segments) == 1 || slices.ContainsFunc(segments, isTokenCountWord)
}

// isTokenCountWord reports whether a key segment names a count of tokens.
func isTokenCountWord(segment string) bool {
	return segment == "MAX" || segment == "COUNT"
}

// leafSecretKeyLeaksValue reports whether a key with a leaf-only marker holds a
// raw string directly.
func leafSecretKeyLeaksValue(key string, value any) bool {
	text, _ := value.(string)
	if !slices.ContainsFunc(keySegments(key), func(segment string) bool {
		return slices.Contains(leafSecretKeyMarkers, segment)
	}) {
		return false
	}
	return isUndeclaredSecretValue(text, false)
}

// runTogetherSecretKeyNames are compound secret spellings written without a
// separator, so the segment walk sees one word and its markers never split:
// accesstoken, clientsecret, and secretkey. A finite list keeps the match from
// treating an ordinary word that merely contains a marker substring as a
// secret. The plural is included where a secret list is routinely plural.
var runTogetherSecretKeyNames = []string{
	"apikey", "apikeys",
	"accesstoken", "accesstokens",
	"clientsecret", "clientsecrets",
	"secretkey", "secretkeys",
	"authtoken", "authtokens",
}

// looksLikeSecretShapedKey reports whether key names a secret, matching the
// markers against the key's camelCase- and separator-aware segments: accessToken
// matches TOKEN, apiKey matches KEY, and apiKeys matches the plural KEYS. A key
// with no marker segment, such as maxSize, is not secret-shaped. A run-together
// compound spelling has no segment boundary, so the finite name list matches it
// whole.
func looksLikeSecretShapedKey(key string) bool {
	if slices.Contains(runTogetherSecretKeyNames, normalizeToken(key)) {
		return true
	}
	return slices.ContainsFunc(keySegments(key), isSecretShapedSegment)
}

// isSecretShapedSegment reports whether an uppercased key segment is a marker,
// accepting the plural form as well: TOKENS matches TOKEN, so a plural secret
// list key such as tokens or refresh_tokens is secret-shaped. Trimming one
// trailing S folds the plural to its marker; the singular markers carry no
// trailing S, so a singular segment is unchanged.
func isSecretShapedSegment(segment string) bool {
	return slices.Contains(secretShapedKeyMarkers, segment) ||
		slices.Contains(secretShapedKeyMarkers, strings.TrimSuffix(segment, "S"))
}

// keySegments splits key into its uppercased word segments on separators and
// camelCase boundaries, so accessToken yields ACCESS and TOKEN and api_key
// yields API and KEY.
func keySegments(key string) []string {
	var segments []string
	var current strings.Builder
	flush := func() {
		if current.Len() > 0 {
			segments = append(segments, current.String())
			current.Reset()
		}
	}
	var previous rune
	for _, r := range key {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && unicode.IsLower(previous):
			flush()
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			current.WriteRune(unicode.ToUpper(r))
		}
		previous = r
	}
	flush()
	return segments
}

// decodedHoldsUndeclaredSecretValue reports whether a decoded document holds a
// secret-shaped key whose string value is neither empty nor a reference: a
// secret the credential walk did not name, which would otherwise be copied
// verbatim. A numeric value (a token count) and a reference (`${…}`, a leading
// `!` command, or a bare env-var identifier) are not leaks.
func decodedHoldsUndeclaredSecretValue(node any) bool {
	switch typed := node.(type) {
	case map[string]any:
		if nameValuePairLeaksValue(typed) {
			return true
		}
		for key, child := range typed {
			if entryLeaksValue(key, child) {
				return true
			}
		}
	case map[any]any:
		for key, child := range typed {
			keyString, _ := key.(string)
			if entryLeaksValue(keyString, child) {
				return true
			}
		}
	case []any:
		return argumentsLeakValue(typed) || slices.ContainsFunc(typed, assignmentLeaksValue) ||
			slices.ContainsFunc(typed, decodedHoldsUndeclaredSecretValue)
	case string:
		return looksLikeSecretValue(typed)
	}
	return false
}

// entryLeaksValue reports whether one mapping entry leaks a raw secret: a
// secret-shaped key holding one, an env table holding an entry not known to be
// configuration, or a secret-shaped value anywhere below it.
func entryLeaksValue(key string, child any) bool {
	if isSecretTable(key, child) {
		// An env or header table's entries are judged by its own rule alone.
		return tableLeaksValue(key, child)
	}
	return secretKeyLeaksValue(key, child) || leafSecretKeyLeaksValue(key, child) ||
		decodedHoldsUndeclaredSecretValue(child)
}

// secretKeyLeaksValue reports whether a secret-shaped key holds a raw secret
// value rather than a placeholder, a reference, an empty string, or a non-string
// scalar. An array or object under the key leaks when any descendant string is a
// raw secret, so a list such as {"apiKeys":["sk-raw"]} is refused.
func secretKeyLeaksValue(key string, value any) bool {
	return looksLikeSecretShapedKey(key) && holdsRawSecretString(value, !namesAStoredSecret(key))
}

// holdsRawSecretString reports whether node is, or contains at any depth, a raw
// secret rather than a reference: a non-empty string, or any other decoded
// scalar (a number, or a timestamp the parser resolved from an unquoted date).
// It threads the secret-shaped key's context through its descendants so a
// collection under the key is inspected, not only a direct string value. A
// boolean or a null is never a secret.
func holdsRawSecretString(node any, allowNumbers bool) bool {
	return holdsRawSecret(
		node,
		allowNumbers,
		func(value string) bool { return isUndeclaredSecretValue(value, allowNumbers) },
	)
}

// holdsBareLiteralSecret reports whether node is, or contains at any depth, a
// raw secret, judging every string as a bare literal: only an explicit
// placeholder or reference (`${…}`, `{env:…}`, `{file:…}`, a leading `!`) is
// cleared, never a bare upper-case word. A nested table or list under an env or
// header table holds no configuration names, so a bare word there is a value,
// not a variable name.
func holdsBareLiteralSecret(node any) bool {
	return holdsRawSecret(node, false, isBareLiteralSecretValue)
}

// holdsRawSecret reports whether node is, or contains at any depth, a leaf the
// predicate judges a raw secret. It recurses through every decoded collection
// shape; a non-string scalar (a number, or a timestamp the parser resolved from
// an unquoted date) is a raw value unless allowNumbers, and a boolean or a null
// never is.
func holdsRawSecret(node any, allowNumbers bool, leafIsRawSecret func(value string) bool) bool {
	switch typed := node.(type) {
	case []any:
		return slices.ContainsFunc(
			typed,
			func(child any) bool { return holdsRawSecret(child, allowNumbers, leafIsRawSecret) },
		)
	case map[string]any:
		for _, child := range typed {
			if holdsRawSecret(child, allowNumbers, leafIsRawSecret) {
				return true
			}
		}
		return false
	case map[any]any:
		for _, child := range typed {
			if holdsRawSecret(child, allowNumbers, leafIsRawSecret) {
				return true
			}
		}
		return false
	case string:
		return leafIsRawSecret(typed)
	case bool, nil:
		// A switch or a bare key is never a secret.
		return false
	}
	// A non-string scalar that is not a number — a timestamp the parser
	// resolved from an unquoted date (time.Time, toml.LocalDate and its
	// siblings) — is always a raw value, so the numeric exemption cannot
	// swallow it. A numeric scalar is a raw value unless allowNumbers. Every
	// container shape is handled above, so this recurses into nothing.
	if !isNumericScalar(node) {
		return true
	}
	return !allowNumbers
}

// isNumericScalar reports whether node is a decoded number. A decoded document
// holds numbers as int or float64 (and their sized variants across the decoders),
// so a scalar that is none of these — a timestamp in particular — is not a number.
func isNumericScalar(node any) bool {
	switch node.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return true
	}
	return false
}

// isUndeclaredSecretValue reports whether value is a non-empty string that is
// not a reference, so it would be a raw secret under a secret-shaped key. With
// allowNumbers, a number or boolean word is not one either: under a token count
// (MAX_THINKING_TOKENS: "31999"), never under a password, PIN, or key.
func isUndeclaredSecretValue(value string, allowNumbers bool) bool {
	if strings.TrimSpace(value) == "" || (allowNumbers && isNonSecretScalar(value)) {
		return false
	}
	return !isReferenceValue(value)
}

// isBareLiteralSecretValue reports whether value is a non-empty string that is
// not an explicit placeholder or reference: a bare upper-case word counts,
// because a table that sets variables holds literals, not variable names.
func isBareLiteralSecretValue(value string) bool {
	if strings.TrimSpace(value) == "" {
		return false
	}
	return !isExplicitReference(value)
}
