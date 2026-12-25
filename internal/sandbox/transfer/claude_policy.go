package transfer

// gomutants:disable-regexp ^\s*return\s(allow\(\)|CompareNone)$ RETURN_ZERO reason="allow() is the zero Decision and CompareNone the zero CompareMode, so RETURN_ZERO compiles to the identical value"

import (
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
)

const (
	claudeCodePolicyName = "claude-code"
	// claudeCodeReviewedVersion marks the policy as reviewed from claude-code's
	// documented settings, not against a release.
	claudeCodeReviewedVersion = "unverified"
	// claudeCodeAPIHost is where claude-code sends its credentials unless a
	// base URL says otherwise; the policy admits no other base URL.
	claudeCodeAPIHost  = "api.anthropic.com"
	claudeHTTPSScheme  = "https"
	claudeCodeProvider = "anthropic"

	keyEnv = "env"
	//nolint:gosec // G101: an env-var name, not a credential
	keyAnthropicAPIKey = "ANTHROPIC_API_KEY"
	//nolint:gosec // G101: an env-var name, not a credential
	keyAnthropicAuthToken   = "ANTHROPIC_AUTH_TOKEN"
	keyAnthropicBaseURL     = "ANTHROPIC_BASE_URL"
	keyAnthropicCustomHeads = "ANTHROPIC_CUSTOM_HEADERS"
	keyDefaultMode          = "defaultMode"
	claudePermissionAllow   = "allow"
	claudePermissionAsk     = "ask"
	claudePermissionDeny    = "deny"
	claudeDefaultMode       = "default"
	claudeStrictDefaultMode = "plan"
	maxPermissionRuneCount  = 200
	maxClaudeCleanupDays    = 3650
	claudeAPIKeyHeader      = "x-api-key"
	claudeAuthTokenHeader   = "authorization"
)

var (
	claudeModelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/\[\]-]{0,99}$`)
	// claudeSecretRun is an assignment followed by a long token, which a
	// permission rule has no reason to carry.
	// claudeEndpointHost is a plain lowercase DNS name with at least two labels
	// and a top label that starts with a letter, so a bare label and an address
	// never match.
	claudeEndpointHost = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]([a-z0-9-]*[a-z0-9])?$`)
	claudeSecretRun    = regexp.MustCompile(`=\s*['"]?[A-Za-z0-9/+_-]{20,}`)
	// claudeOpaqueModel is a model name that is one long hex or base64 run
	// rather than a model id (ids carry hyphens or dots).
	claudeOpaqueModel = regexp.MustCompile(`^[A-Za-z0-9+/]{32,}$`)
	claudeThemeName   = regexp.MustCompile(`^[a-z][a-z-]{1,30}$`)
	// claudeDefaultModes are the permission modes a seed may carry:
	// bypassPermissions is left to the user tier.
	claudeDefaultModes = []string{"default", "acceptEdits", "plan"}
	// claudeOmittableTopLevel are the top-level entries that run a command for a
	// credential; the policy refuses them and the seed may leave them out.
	claudeOmittableTopLevel = []string{"apiKeyHelper", "awsAuthRefresh", "awsCredentialExport"}
	// claudeUnreviewedTopLevel are the top-level entries that run commands or
	// start servers; the user tier may authorize them, and the seed may leave them out.
	claudeUnreviewedTopLevel = []string{"hooks", "statusLine"}
	claudeMCPServers         = "mcpServers"
)

// claudeCodeConfigUnit is the profile's statement of the file claude-code
// reads; the policy only decides what to do with each entry.
var claudeCodeConfigUnit = sync.OnceValue(func() agent.ConfigUnit { return configUnitOf(claudeCodePolicyName) })

// claudeCodePolicy is the reviewed strict-transfer policy for claude-code's
// ~/.claude/settings.json. It decides the seed only: the rows admit plain
// settings and turn an Anthropic key in the env table into a scoped secret.
type claudeCodePolicy struct{}

func claudeCodeTransferPolicy() TransferPolicy { return claudeCodePolicy{} }

func (claudeCodePolicy) Name() string           { return claudeCodePolicyName }
func (claudeCodePolicy) HarnessVersion() string { return claudeCodeReviewedVersion }

// FileSupported admits the files the profile's unit says the transfer copies.
func (claudeCodePolicy) FileSupported(filePath string) bool {
	return claudeCodeConfigUnit().Copies(path.Base(filePath))
}

// UnitMember admits every file claude-code reads from its config directory.
func (claudeCodePolicy) UnitMember(filePath string) bool {
	return claudeCodeConfigUnit().Reads(path.Base(filePath))
}

// SpellingPairs is empty: settings.json has no second spelling of a setting.
func (claudeCodePolicy) SpellingPairs() [][2]string { return nil }

// Compare is the row's comparison of keyPath.
func (claudeCodePolicy) Compare(keyPath []string) CompareMode {
	return claudeCodeTable.compareMode(keyPath)
}

// Consent is the consent a write-back addition at keyPath needs.
func (claudeCodePolicy) Consent(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	return claudeCodeTable.consentFor(claudeCodeTable.receiver, keyPath, node, ctx)
}

// UnitFiles lists the files claude-code reads: settings.json.
func (claudeCodePolicy) UnitFiles() []string { return claudeCodeConfigUnit().HomePaths() }

// ManagedFile is the file the launcher merges its config into.
func (claudeCodePolicy) ManagedFile() string { return claudeCodeConfigUnit().ManagedPath() }

// ProviderEntry is nil: claude-code has no provider entries.
func (claudeCodePolicy) ProviderEntry(string) []string { return nil }

// StaticSegment reports whether a row spells the last segment of keyPath.
func (claudeCodePolicy) StaticSegment(keyPath []string) bool {
	return claudeCodeTable.staticSegment(keyPath)
}

func (p claudeCodePolicy) DecidesContainer(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	return p.Decides(keyPath, node, ctx)
}

// Decides finds the first row that decides keyPath; a path no row matches is
// unreviewed.
func (claudeCodePolicy) Decides(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	return claudeCodeTable.decide(keyPath, node, ctx)
}

// claudeCodeRows is the reviewed claude-code policy: plain settings, the
// permission lists, and the Anthropic credentials of the env table. The
// commands claude-code runs (hooks, status line, credential helpers) and the
// custom auth headers are refused or left to the user tier.
var claudeCodeRows = []policyRow{
	row(valueRow(claudeModelDecision), named("model")),
	row(valueRow(claudeThemeDecision), named("theme")),
	row(boolRow, named("includeCoAuthoredBy", "verbose")),
	row(numberRow(0, maxClaudeCleanupDays, true), named("cleanupPeriodDays")),

	row(objectRow, named("permissions")),
	row(inSetRow(claudeDefaultModes), named("permissions"), named(keyDefaultMode)).
		comparing(CompareHeld).consenting(claudeDefaultModeConsent),
	// A rule the session adds to allow widens what the agent may do without
	// asking, so it needs consent; a rule added to ask or deny only narrows it,
	// and the baseline's rules there must stay.
	rowAndBelow(pathRow(claudePermissionRuleDecision), named("permissions"), named(claudePermissionAllow)).
		comparing(CompareElements).consenting(claudeAllowRuleConsent),
	rowAndBelow(
		pathRow(claudePermissionRuleDecision),
		named("permissions"),
		named(claudePermissionAsk, claudePermissionDeny),
	).
		comparing(CompareAppend),

	row(valueRow(claudeEnvTableDecision), named(keyEnv)),
	row(pathRow(claudeAPIKeyDecision), named(keyEnv), named(keyAnthropicAPIKey)).comparingExactly(),
	row(pathRow(claudeAuthTokenDecision), named(keyEnv), named(keyAnthropicAuthToken)).comparingExactly(),
	row(valueRow(claudeBaseURLDecision), named(keyEnv), named(keyAnthropicBaseURL)).comparingExactly(),
	row(excluded, named(keyEnv), named(keyAnthropicCustomHeads)),

	rowAndBelow(excluded, named(claudeOmittableTopLevel...)),
	rowAndBelow(nil, named(slices.Concat(claudeUnreviewedTopLevel, []string{claudeMCPServers})...)),
}

// claudeAllowRuleConsent is the consent a rule added to the allow list needs.
func claudeAllowRuleConsent(
	_ opencode2Policy, _ []string, node *configdecode.TransferValue, _ *PolicyContext,
) (Consent, bool) {
	if node.Kind != configdecode.TransferString {
		return Consent{}, false
	}
	return Consent{Kind: ConsentPermission, Provider: "", Host: "", EnvVar: "", Integration: node.Scalar}, true
}

// claudeDefaultModeConsent is the consent any default mode that asks less than
// plan needs.
func claudeDefaultModeConsent(
	_ opencode2Policy, _ []string, node *configdecode.TransferValue, _ *PolicyContext,
) (Consent, bool) {
	if node.Kind != configdecode.TransferString || node.Scalar == claudeStrictDefaultMode {
		return Consent{}, false
	}
	return Consent{Kind: ConsentPermissionMode, Provider: "", Host: "", EnvVar: "", Integration: node.Scalar}, true
}

// claudeEnvTableDecision admits the env table as a container whose entries the
// rows below decide one by one, so the table-wide shape rule that refuses a
// table holding a key does not apply.
func claudeEnvTableDecision(node *configdecode.TransferValue) Decision {
	if node.Kind != configdecode.TransferObject {
		return refuse(ReasonValueOutsideDomain)
	}
	return Decision{Disposition: Allow, Reason: "", Binding: nil, ChildrenDecided: true}
}

func claudeModelDecision(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferString && claudeModelName.MatchString(node.Scalar) &&
		!claudeOpaqueModel.MatchString(node.Scalar) {
		return allow()
	}
	return refuseNonString(node)
}

func claudeThemeDecision(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferString && claudeThemeName.MatchString(node.Scalar) {
		return allow()
	}
	return refuseNonString(node)
}

// claudePermissionRuleDecision admits the rule lists and their printable rule
// strings; a rule's content is shape-checked like any value.
func claudePermissionRuleDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	// A rule list is a flat array of strings: a string or a nested array in its
	// place is no rule list claude-code reads, and the write-back could not
	// name what it grants.
	list := lookupMember(ctx.Document, keyPath...)
	if list == nil || list.Kind != configdecode.TransferArray {
		return refuse(ReasonValueOutsideDomain)
	}
	if node.Kind == configdecode.TransferArray {
		if node != list || slices.ContainsFunc(node.Elements, func(element *configdecode.TransferValue) bool {
			return element.Kind != configdecode.TransferString
		}) {
			return refuse(ReasonValueOutsideDomain)
		}
		return allow()
	}
	if node.Kind != configdecode.TransferString || utf8.RuneCountInString(node.Scalar) > maxPermissionRuneCount ||
		strings.ContainsFunc(node.Scalar, func(r rune) bool { return !unicode.IsPrint(r) }) ||
		claudeSecretRun.MatchString(node.Scalar) {
		return refuse(ReasonValueOutsideDomain)
	}
	return allow()
}

// claudeBaseURLDecision admits a base URL claude-code can send a scoped key to
// (see claudeEndpointHostOf); any other URL is the user tier's.
func claudeBaseURLDecision(node *configdecode.TransferValue) Decision {
	if _, ok := claudeEndpointHostOf(node); ok {
		return allow()
	}
	return unreviewed()
}

// claudeEndpointHostOf returns the host of a base URL a key may be scoped to:
// an https URL with no userinfo, port, query or fragment, no path beyond a
// slash, and a public-looking lowercase DNS name. The runtime substitutes a
// secret only for a host it is scoped to, and its HTTPS route to a local
// gateway delivers the placeholder unsubstituted, so a local name or an
// address would never authenticate.
func claudeEndpointHostOf(node *configdecode.TransferValue) (string, bool) {
	endpoint, err := url.Parse(node.Scalar)
	if err != nil || !claudeEndpointHost.MatchString(endpoint.Hostname()) {
		return "", false
	}
	// A non-string node has no scalar and parses to no host. Rebuilding the URL
	// from its host rejects any other scheme, userinfo, port (also an empty one),
	// query, fragment (also a bare "?" or "#"), and path beyond a slash.
	rebuilt := claudeHTTPSScheme + "://" + endpoint.Hostname()
	if trimmed := strings.TrimSuffix(node.Scalar, "/"); !strings.EqualFold(trimmed, rebuilt) {
		return "", false
	}
	return endpoint.Hostname(), true
}

func claudeAPIKeyDecision(_ []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	return claudeCredentialDecision(node, ctx, keyAnthropicAPIKey, claudeAPIKeyHeader)
}

func claudeAuthTokenDecision(_ []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	return claudeCredentialDecision(node, ctx, keyAnthropicAuthToken, claudeAuthTokenHeader)
}

// claudeCredentialDecision turns the literal credential of an env-table entry
// into a secret scoped to Anthropic's API host and the one header claude-code
// sends it in. claude-code has no reference form, so a host file that holds one
// is refused as unauthorized; the write-back accepts the placeholder the seed
// wrote for the entry's own declared secret.
func claudeCredentialDecision(
	node *configdecode.TransferValue, ctx *PolicyContext, envVar, header string,
) Decision {
	// gomutants:disable-next-line BRANCH_IF reason="replaceTransferNode refuses a non-string value with the same reason"
	if node.Kind != configdecode.TransferString {
		return refuse(ReasonCredentialUnclassified)
	}
	switch {
	case node.Scalar == "":
		return allow()
	case holdsReference(node.Scalar):
		return claudePlaceholderDecision(node, ctx, envVar, header)
	}
	host, ok := claudeKeyHost(ctx.Document)
	if !ok {
		return refuse(ReasonCredentialUnclassified)
	}
	return Decision{Disposition: StaticCredential, Reason: "", Binding: &CredentialBinding{
		Provider: claudeCodeProvider, EnvVar: envVar, Hosts: []string{host}, Host: host,
		Prefix: "", HeaderField: header,
	}}
}

// claudePlaceholderDecision authorizes the `${NAME}` placeholder of the entry's
// own declared secret in a write-back, when the declaration covers the host and
// the header the key is sent to; any other reference is unauthorized.
func claudePlaceholderDecision(
	node *configdecode.TransferValue, ctx *PolicyContext, envVar, header string,
) Decision {
	// A value that is no authorizable reference yields no name, which no entry owns.
	form, name, _ := authorizableReference(node.Scalar)
	scopes, declared := scopesFor(ctx.DeclaredEnvVars, ctx.HeaderScopes, name, []string{header})
	if ctx.Direction != TransferWriteBack || form != ReferenceDollar || name != envVar ||
		!declared || !ctx.LiteralPlaceholders[name] {
		return refuse(ReasonUnauthorizedReference)
	}
	host, ok := claudeKeyHost(ctx.Document)
	if !ok {
		return refuse(ReasonCredentialUnclassified)
	}
	covering := coveringScopes(scopes, host)
	if len(covering) == 0 {
		return refuse(ReasonWriteBackChanged)
	}
	return Decision{Disposition: AuthorizedReference, Reason: "", Binding: &CredentialBinding{
		Provider: claudeCodeProvider, EnvVar: name, Hosts: covering, Host: host, Prefix: "", HeaderField: header,
	}}
}

// claudeKeyHost is the host a key of the document is scoped to: its base URL's,
// or Anthropic's when the env table sets none. ok is false for a base URL no
// scope can name.
func claudeKeyHost(document *configdecode.TransferDocument) (string, bool) {
	baseURL := lookupMember(document, keyEnv, keyAnthropicBaseURL)
	if baseURL == nil {
		return claudeCodeAPIHost, true
	}
	return claudeEndpointHostOf(baseURL)
}

// OmittableEntries names the entries a seed may leave out so the rest of the
// file imports: the ones the policy refuses outright (credential helpers, custom
// auth headers) and the ones it leaves to the user tier (hooks, the status
// line, each MCP server).
func (claudeCodePolicy) OmittableEntries(document *configdecode.TransferDocument) [][]string {
	var entries [][]string
	for _, name := range slices.Concat(claudeOmittableTopLevel, claudeUnreviewedTopLevel) {
		if lookupMember(document, name) != nil {
			entries = append(entries, []string{name})
		}
	}
	if servers := lookupMember(document, claudeMCPServers); servers != nil {
		for _, server := range servers.Members {
			entries = appendEntry(entries, server, claudeMCPServers)
		}
	}
	if lookupMember(document, keyEnv, keyAnthropicCustomHeads) != nil {
		entries = append(entries, []string{keyEnv, keyAnthropicCustomHeads})
	}
	return entries
}

// claudeCodeTable is the claude-code rows; they read nothing from the opencode2
// policy value a decision is called with.
var claudeCodeTable = rowTable{rows: claudeCodeRows, receiver: opencode2Policy{catalogue: nil, providers: nil}}
