package secretshape

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// tokenChars is the character class of a credential token in a header, a query,
// or a command-line flag.
//
//nolint:gosec // a regexp character class, not a credential
const tokenChars = `[A-Za-z0-9._~+/=-]`

// secretValuePatterns match a credential by the shape of the value itself, so a
// secret is caught even under a key that names none. Each pattern requires a
// literal token where a placeholder could stand, so a correctly placeholdered
// value ("Authorization=Bearer ${TOKEN}") is not a secret.
var secretValuePatterns = []*regexp.Regexp{
	// A credential header: authorization (any scheme), an API key, an auth token.
	regexp.MustCompile(`(?i)\b(proxy-)?authorization\s*[:=]\s*((bearer|basic|token)\s+)?` + tokenChars + `{8,}`),
	regexp.MustCompile(`(?i)\b(x-)?api[_-]?key\s*[:=]\s*` + tokenChars + `{8,}`),
	regexp.MustCompile(`(?i)\bx-auth-token\s*[:=]\s*` + tokenChars + `{8,}`),
	// A URL with userinfo: a password (possibly with an empty user or a '/'), or
	// a long token as the user name.
	regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s@?#'"]*:[^\s@?#'"$\{][^\s@?#'"]*@`),
	regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[A-Za-z0-9._~-]{12,}@`),
	// A credential in a query string or a key=value connection string.
	regexp.MustCompile(
		`(?i)[?&;](api[_-]?key|apikey|access[_-]?token|auth[_-]?token|token|key|secret|client[_-]?secret|` +
			`password|passwd|pwd|auth|sig|signature)=[^&\s'"$\{]`,
	),
	regexp.MustCompile(`(?i)(^|[\s;])(password|passwd|pwd)\s*=\s*[^\s;'"$\{]`),
	// A credential passed as a command-line flag value in the same string. The
	// flag name may spell a separator as '-' or '_' (--api_key), so the prefix
	// and the api-key alternative both span underscores and digits.
	regexp.MustCompile(`(?i)(^|\s)--?[a-z0-9_-]*(token|password|passwd|api[-_]?key|secret|auth)(=|\s+)[^\s'"$\{\\-]`),
	// Well-known vendor token prefixes, also inside a command ("echo sk-...").
	regexp.MustCompile(`\b(sk|rk)_(live|test)_[A-Za-z0-9]{10,}`),
	regexp.MustCompile(`\b(ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}`),
	regexp.MustCompile(`\bxai-[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\b(hf|gsk|npm)_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bpypi-[A-Za-z0-9_-]{20,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.`),
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
}

// digitTokenPatterns match a token only when it carries a digit or base64
// padding, so a word in prose ("bearer authentication", "basic functionality",
// "sk-learn-benchmarks") is not a secret.
var digitTokenPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bbearer\s+(` + tokenChars + `{8,})`),
	regexp.MustCompile(`(?i)\bbasic\s+([A-Za-z0-9+/]{12,}={0,2})`),
	regexp.MustCompile(`\bsk-([A-Za-z0-9_-]{8,})`),
}

// LooksLikeSecretValue reports whether value has the shape of a credential
// regardless of the key it sits under. A placeholder or reference matches none
// of the shapes, so it needs no separate test (and a bare upper-case token such
// as an AWS key id would otherwise pass as an env-var reference).
func LooksLikeSecretValue(value string) bool {
	// Every credential shape needs a separator/punctuation byte or a digit or
	// an upper-case letter; lower-case prose with none of them cannot match.
	// gomutants:disable-next-line BRANCH_IF reason="only skips work the shape regexes would do for nothing"
	if !mightHoldSecretShape(value) {
		return false
	}
	for _, pattern := range secretValuePatterns {
		if pattern.MatchString(value) {
			return true
		}
	}
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="the command reading checks each word for the same pairs; the text rule is stated here on its own"
	if commandStringLeaksValue(value) || schemelessUserinfoLeaks(value) {
		return true
	}
	for _, pattern := range digitTokenPatterns {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="FindAll* treats any negative limit as all matches, and the increment turns the literal 1 into 2, so -1 becomes -2"
		for _, match := range pattern.FindAllStringSubmatch(value, -1) {
			// gomutants:disable-next-line INTEGER_DECREMENT reason="the whole match adds only the scheme word or sk- prefix, which holds no digit or '='"
			if strings.ContainsAny(match[1], "0123456789=") {
				return true
			}
		}
	}
	return false
}

// mightHoldSecretShape reports whether value contains a byte any credential
// shape requires: one of ':', '=', '@', '-', '_', a digit, or an upper-case
// letter (vendor prefixes, base64/JWT prefixes and AWS key ids need the case).
func mightHoldSecretShape(value string) bool {
	if strings.ContainsAny(value, ":@=-_") {
		return true
	}
	for index := range len(value) {
		character := value[index]
		if character >= '0' && character <= '9' || character >= 'A' && character <= 'Z' {
			return true
		}
	}
	return false
}

// flagNamesASecret reports whether a flag name names a secret itself, not a
// place one is read from.
func flagNamesASecret(name string) bool {
	if !looksLikeSecretShapedKey(name) && !leafMarkerName(name) {
		return false
	}
	segments := keySegments(name)
	last := segments[len(segments)-1]
	return !slices.Contains([]string{"FILE", "PATH", "ENV", "STDIN", "DIR", "NAME", "HELPER", "COMMAND", "CMD"}, last)
}

func leafMarkerName(name string) bool {
	return slices.ContainsFunc(keySegments(name), func(segment string) bool {
		return slices.Contains(leafSecretKeyMarkers, segment)
	})
}

// literalCredential reports whether value would be a literal credential: not
// empty, not another flag, not a filesystem path, and not a reference. Any
// surrounding quotes or JSON escapes are removed first, so a shell-quoted
// placeholder ("${X_API_KEY}", or the escaped \"${X_API_KEY}\" of raw JSON text)
// is a reference like the unquoted form, and a path ("--key
// /home/dev/.ssh/id_ed25519") names where a credential lives, not the value.
func literalCredential(value string) bool {
	trimmed := strings.Trim(strings.TrimSpace(value), "\"'\\")
	if trimmed == "" || strings.HasPrefix(trimmed, "-") || IsFilesystemPath(trimmed) {
		return false
	}
	return !isPlaceholderReference(trimmed)
}

// assignmentPattern matches an environment assignment NAME=value.
var assignmentPattern = regexp.MustCompile(`(?s)^([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)

// AssignmentLeaksValue reports whether node is a NAME=value string (an env
// array entry, a docker "-e" argument) whose value the env-table rule does not
// clear.
func AssignmentLeaksValue(node any) bool {
	text, _ := node.(string)
	match := assignmentPattern.FindStringSubmatch(text)
	return match != nil && !envEntryIsSafe(match[1], match[2])
}

// isEnvironmentFlag reports whether a dedashed and '='-split flag name
// introduces an environment assignment NAME=value: "-e" or "--env", whose name
// is "e" or "env". The assignment may be a following token ("-e API_KEY=abc")
// or joined ("--env=API_KEY=abc").
func isEnvironmentFlag(name string) bool {
	return name == "e" || name == EnvTableKey
}

// schemelessUserinfo matches a user:password@host pair outside a URL scheme
// (curl accepts "alice:pass@api.example.com"). The host is a domain whose last
// label is letters only, an IPv4 address, or localhost, each with an optional
// port, or a single label with a port (a compose service, "db:5432"). A digest
// ("nginx:1.25@sha256:…") and a package version ("npm:preact@10.19.3",
// "x@1.2.3-rc1") name no host, and a slash in the password would read
// "github:org/repo@feature.branch" as one. The password is captured, a {file:/…}
// reference in it included, since one that is a whole reference is no literal.
var schemelessUserinfo = regexp.MustCompile(
	userinfoBoundary + `[A-Za-z0-9._~%+-]+:((?:` + fileReference + `|[^\s/@'"` + "`" + `])+)@` +
		`(?:(?:(?:[A-Za-z0-9-]+\.)+[A-Za-z]{2,}|\d{1,3}(?:\.\d{1,3}){3}|localhost)(?::\d{1,5})?|` +
		`[A-Za-z0-9-]+:\d{1,5})` +
		`(?:[^A-Za-z0-9.:-]|\.(?:\s|$)|$)`,
)

// fileReference is opencode's {env:…} or {file:…} reference, which may hold a
// slash.
const fileReference = `\{(?:env|file):[^{}\s]+\}`

// userinfoBoundary is what may precede a user name: the start, a space, a
// quote, an assignment, or an opening bracket, inline-code mark, or comma.
const userinfoBoundary = "(?:^|[\\s'\"=(<,`\\[])"

// schemesWithoutAuthority match the schemes written scheme:user@host
// ("mailto:dev@example.com"), which name a user, not a user:password pair. A
// scheme opens a value, so one inside a password ("alice:tel:pw@host") is not
// one.
var schemesWithoutAuthority = regexp.MustCompile(`(` + userinfoBoundary + `)(?i:mailto|sips?|xmpp|im|pres|tel):`)

// schemelessUserinfoLeaks reports whether value holds a user:password@host pair
// outside a URL scheme.
func schemelessUserinfoLeaks(value string) bool {
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="only skips work the pattern would do for nothing; it requires the '@'"
	// gomutants:disable-next-line BRANCH_IF reason="only skips work the pattern would do for nothing; it requires the '@'"
	if !strings.Contains(value, "@") {
		return false
	}
	text := schemesWithoutAuthority.ReplaceAllString(value, "$1 ")
	// Each search resumes at the '@' after the last password, which no user
	// name contains, so a pair whose boundary the last match consumed is found.
	for rest := text; ; {
		match := schemelessUserinfo.FindStringSubmatchIndex(rest)
		if match == nil {
			return false
		}
		password := rest[match[2]:match[3]]
		if !exactPlaceholder.MatchString(password) && !bareVariable.MatchString(password) {
			return true
		}
		// gomutants:disable-next-line INTEGER_DECREMENT reason="resuming at the password re-reads only a whole reference, where no user name can start"
		rest = rest[match[3]:]
	}
}

// bareVariable is a whole $NAME reference.
var bareVariable = regexp.MustCompile(`^\$[A-Za-z_][A-Za-z0-9_]*$`)

// NameValuePairLeaksValue reports whether a mapping is a {name, value} env
// entry (the Kubernetes-style list form) whose value the env-table rule does
// not clear. The value is judged on its raw form: a numeric scalar is a stored
// secret under a secret-named key, so the string rule alone would clear it.
func NameValuePairLeaksValue(entry map[string]any) bool {
	name, hasName := entry["name"].(string)
	if !hasName {
		return false
	}
	if value, isString := entry["value"].(string); isString {
		return !envEntryIsSafe(name, value)
	}
	return holdsRawSecretString(entry["value"], !NamesAStoredSecret(name))
}

// isPlaceholderReference reports whether value is, as a whole, an explicit
// reference to a secret held elsewhere: a ${NAME} placeholder, or opencode's
// {env:NAME} and {file:path} forms, which the launcher or the agent substitutes
// before use. Text after a reference is a literal, so "${KEY}hunter2" is no
// reference; only the quotes and closing punctuation of the text it was read
// from may follow (a raw config line ends "${KEY}\"}"). A table that sets
// variables holds literals, so a bare upper-case word there is a value, not a
// variable name.
func isPlaceholderReference(value string) bool {
	return wholePlaceholder.MatchString(strings.TrimSpace(value))
}

// placeholderForm is a ${NAME} placeholder, also as ${env:NAME} or with an
// empty default (${NAME:-}), or opencode's {env:NAME} and {file:path} form.
const placeholderForm = `(?:\$\{(?:env:)?[A-Za-z_][A-Za-z0-9_]*(?::-)?\}|\{(?:env|file):[^{}]+\})`

var wholePlaceholder = regexp.MustCompile(`^` + placeholderForm + `["'\\,;)\]}]*$`)

// exactPlaceholder matches a value that is one placeholder and nothing else,
// for a value already parsed out of its text, such as a shell word.
var exactPlaceholder = regexp.MustCompile(`^` + placeholderForm + `$`)

// EnvTableKey is the config key whose table sets environment variables for the
// agent or a server it starts (Claude Code's and Qwen Code's top-level table, an
// MCP server's nested one).
const EnvTableKey = "env"

// envTableKeys are the keys whose table sets environment variables for the
// agent or a server it starts. Such a table is the usual place for a key,
// under names no rule can enumerate, so its entries are secret by default.
var envTableKeys = []string{EnvTableKey, "environment"}

// headerTableKeys are the keys whose table sets HTTP headers (an MCP server's
// "headers", codex's "http_headers"). A header can carry a credential under
// any name, so its entries are secret by default too.
var headerTableKeys = []string{"headers", "http_headers"}

// queryTableKeys are the keys whose table sets URL query parameters (codex's
// "query_params"). A query parameter can carry a credential under any name
// (Azure's "sig"), so its entries are secret by default too.
var queryTableKeys = []string{"query_params"}

// safeQueryNames are query parameters that carry no credential.
var safeQueryNames = []string{"api-version", "version", "format"}

// safeHeaderNames are headers that carry no credential.
var safeHeaderNames = []string{
	"accept", "accept-encoding", "accept-language", "content-type", "user-agent", "anthropic-beta",
	"anthropic-version", "openai-beta", "x-request-id", "cache-control", "content-length",
	"content-encoding", "content-language", "accept-charset", "connection", "pragma",
}

// IsPlainHeaderName reports whether a header is known to carry no credential.
func IsPlainHeaderName(name string) bool {
	return keyIsOneOf(name, safeHeaderNames)
}

// IsConfigEnvEntry reports whether an env-table entry is configuration rather
// than a credential, by the env-table rule.
func IsConfigEnvEntry(key, value string) bool {
	return envEntryIsSafe(key, value)
}

func keyIsOneOf(key string, names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(key, name) })
}

// safeEnvKeySuffixes, safeEnvKeyPrefixes, and safeEnvKeys name environment
// variables that carry configuration, not a credential: endpoints, model and
// region choices, limits, switches, search paths. A value shaped like a secret
// is never safe under them.
var (
	safeEnvKeySuffixes = []string{
		"_URL", "_ENDPOINT", "_HOST", "_PORT", "_MODEL", "_REGION", "_VERSION", "_TIMEOUT", "_TIMEOUT_MS",
		"_LEVEL", "_MODE", "_DIR", "PATH", "_HOME", "_LOCALE", "_FORMAT", "_ENABLED", "_DISABLED",
		"_OPTIONS", "_PROFILE", "_PROJECT", "_PROJECT_ID", "_NAME", "_PROTOCOL", "_EXPORTER", "_TOOLSETS",
	}
	safeEnvKeyPrefixes = []string{"DISABLE_", "ENABLE_", "NO_", "USE_", "SKIP_"}
	safeEnvKeys        = []string{
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "TZ", "LANG", "DEBUG", "NODE_ENV", "HOME",
	}
)

// envEntryIsSafe reports whether an env-table entry is configuration rather than
// a credential: an explicit reference, empty, a filesystem path, a number or
// boolean word under a key that names no stored secret (MAX_THINKING_TOKENS), or
// a value under a key known to carry configuration. A secret-shaped value is
// never safe, and neither is any other value under a secret-named key.
func envEntryIsSafe(key, value string) bool {
	if LooksLikeSecretValue(value) {
		return false
	}
	if strings.TrimSpace(value) == "" || IsFilesystemPath(value) || onlyPlaceholdersCarrySecrets(value) {
		return true
	}
	if IsNonSecretScalar(value) && !NamesAStoredSecret(key) {
		return true
	}
	if looksLikeSecretShapedKey(key) {
		return false
	}
	upper := strings.ToUpper(key)
	if slices.Contains(safeEnvKeys, upper) {
		return true
	}
	for _, suffix := range safeEnvKeySuffixes {
		if strings.HasSuffix(upper, suffix) {
			return true
		}
	}
	for _, prefix := range safeEnvKeyPrefixes {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

// headerEntryIsSafe reports whether a header-table entry carries no credential:
// a value carried by placeholders only, empty, or a header known to carry none (a number is a
// credential under any other header: an API key can be numeric).
func headerEntryIsSafe(name, value string) bool {
	return namedEntryIsSafe(name, value, safeHeaderNames)
}

// queryEntryIsSafe reports whether a query-parameter entry carries no
// credential, by the header rule with the query's own safe names.
func queryEntryIsSafe(name, value string) bool {
	return namedEntryIsSafe(name, value, safeQueryNames)
}

// namedEntryIsSafe reports whether an entry of a secret-by-default table is
// safe: no secret-shaped value, and an empty value, one whose secrets are all
// placeholders, or a name the table knows to carry configuration.
func namedEntryIsSafe(name, value string, safeNames []string) bool {
	if LooksLikeSecretValue(value) {
		return false
	}
	if strings.TrimSpace(value) == "" || onlyPlaceholdersCarrySecrets(value) {
		return true
	}
	return keyIsOneOf(name, safeNames)
}

// placeholder matches an explicit reference inside a longer value.
var placeholder = regexp.MustCompile(`\$\{[^}]*\}|\{(env|file):[^}]*\}`)

// tokenRun matches a run of token characters long enough to be a credential.
var tokenRun = regexp.MustCompile(`[A-Za-z0-9_-]{8,}`)

// literalSecretLength is the length from which a token run left beside a
// placeholder counts as a literal secret even without a digit.
const literalSecretLength = 16

// onlyPlaceholdersCarrySecrets reports whether value holds a placeholder and,
// with every placeholder removed, no token-like run with a digit, and none of
// literalSecretLength or more, is left: a
// header line built around a placeholder ("x-api-key: ${X_API_KEY}") carries
// its credential only through the reference.
func onlyPlaceholdersCarrySecrets(value string) bool {
	if !placeholder.MatchString(value) {
		return false
	}
	// gomutants:disable-next-line INTEGER_INCREMENT reason="FindAll* treats any negative limit as all matches, and the increment turns the literal 1 into 2, so -1 becomes -2"
	for _, run := range tokenRun.FindAllString(placeholder.ReplaceAllString(value, ""), -1) {
		if strings.ContainsAny(run, "0123456789") || len(run) >= literalSecretLength {
			return false
		}
	}
	return true
}

// IsSecretTable reports whether key names an env, header, or query table holding
// a mapping, which its own rule judges.
func IsSecretTable(key string, value any) bool {
	return (keyIsOneOf(key, envTableKeys) || keyIsOneOf(key, headerTableKeys) || keyIsOneOf(key, queryTableKeys)) &&
		StringKeyedEntries(value) != nil
}

// IsFilesystemPath reports whether value is an absolute or home-relative path:
// configuration (a key file's location), never the key itself.
func IsFilesystemPath(value string) bool {
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "~/") {
		return false
	}
	// A path has at least two components and path characters only; base64
	// (which can start with '/') carries '+' or '=' or has a single slash.
	return strings.Count(trimmed, "/") >= 2 && filesystemPathChars.MatchString(trimmed)
}

var filesystemPathChars = regexp.MustCompile(`^[A-Za-z0-9._~/-]+$`)

// longTokenRun matches a run of token characters that counts as a literal
// secret even without a digit.
var longTokenRun = regexp.MustCompile(`[A-Za-z0-9_-]{` + strconv.Itoa(literalSecretLength) + `,}`)

// IsPlainPathTail reports whether text continues a path below a directory
// ("/projects"): path characters only, no digit, and no run long enough to be a
// token.
func IsPlainPathTail(text string) bool {
	return strings.HasPrefix(text, "/") && filesystemPathChars.MatchString(text) &&
		!strings.ContainsAny(text, "0123456789") && !longTokenRun.MatchString(text)
}

// IsNonSecretScalar reports whether value is a number or a boolean word, which
// config files hold as strings (Claude Code requires env values to be strings).
func IsNonSecretScalar(value string) bool {
	trimmed := strings.TrimSpace(value)
	// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="the bit size only bounds precision; any number parses at both sizes"
	if _, err := strconv.ParseFloat(trimmed, 64); err == nil {
		return true
	}
	switch strings.ToLower(trimmed) {
	case "true", "false", "yes", "no", "on", "off":
		return true
	}
	return false
}

// TableLeaksValue reports whether key names an env, header, or query table that holds
// an entry its rule does not clear. A nested table or list under it holds no
// configuration names, so any raw value inside it is a credential.
func TableLeaksValue(key string, value any) bool {
	var entryIsSafe func(name, value string) bool
	switch {
	case keyIsOneOf(key, envTableKeys):
		entryIsSafe = envEntryIsSafe
	case keyIsOneOf(key, headerTableKeys):
		entryIsSafe = headerEntryIsSafe
	case keyIsOneOf(key, queryTableKeys):
		entryIsSafe = queryEntryIsSafe
	default:
		return false
	}
	for entryKey, entryValue := range StringKeyedEntries(value) {
		switch typed := entryValue.(type) {
		case string:
			if !entryIsSafe(entryKey, typed) {
				return true
			}
		default:
			// A nested table or list holds no configuration names, so any raw
			// value inside it is a credential — a bare upper-case word included,
			// which a reference-shaped key would otherwise clear.
			if holdsBareLiteralSecret(typed) {
				return true
			}
		}
	}
	return false
}

// StringKeyedEntries returns a decoded table's entries with string keys, for
// both decoded mapping shapes; anything else has none.
func StringKeyedEntries(node any) map[string]any {
	switch typed := node.(type) {
	case map[string]any:
		return typed
	case map[any]any:
		entries := map[string]any{}
		for key, child := range typed {
			if keyString, ok := key.(string); ok {
				entries[keyString] = child
			}
		}
		return entries
	}
	return nil
}
